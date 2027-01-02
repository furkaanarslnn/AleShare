package main

import (
	"fmt"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"hotspot/core/internal/vpnclient"
)

// The guard (see guard.go) as filters of the Windows Filtering Platform. They belong to a dynamic session of this
// process: Windows removes them when the session is closed or the process ends, however it ends.

var (
	fwpuclnt       = windows.NewLazySystemDLL("fwpuclnt.dll")
	fwpmEngineOpen = fwpuclnt.NewProc("FwpmEngineOpen0")
	fwpmEngineEnd  = fwpuclnt.NewProc("FwpmEngineClose0")
	fwpmBegin      = fwpuclnt.NewProc("FwpmTransactionBegin0")
	fwpmCommit     = fwpuclnt.NewProc("FwpmTransactionCommit0")
	fwpmSubLayer   = fwpuclnt.NewProc("FwpmSubLayerAdd0")
	fwpmFilter     = fwpuclnt.NewProc("FwpmFilterAdd0")
)

// From fwpmu.h, fwpmtypes.h and fwptypes.h; the layouts are those of 64-bit Windows.
var (
	layerConnectV4 = mustGUID("{c38d57d1-05a7-4c33-904f-7fbceee60e82}")
	layerConnectV6 = mustGUID("{4a72393b-319f-44bc-84c3-ba54dcb3b6b4}")
	layerAcceptV4  = mustGUID("{e1cd9fe7-f4b5-4273-96c0-592e487b8650}")
	layerAcceptV6  = mustGUID("{a3b42c97-9f04-4672-b87e-cee9c483257f}")

	condInterface  = mustGUID("{4cd62a49-59c3-4969-b7f3-bda5d32890a4}")
	condRemote     = mustGUID("{b235ae9a-1d64-49b8-a44c-5ff3d9095045}")
	condProtocol   = mustGUID("{3971ef2b-623e-4f9a-8cb1-6e79b806b9a7}")
	condLocalPort  = mustGUID("{0c1ba1af-5765-453f-af22-a8f791ac775b}")
	condRemotePort = mustGUID("{c35a604d-d22b-4e1a-91b4-68f674ee674b}")
	condFlags      = mustGUID("{632ce23b-5167-435c-86d7-e903684aa80c}")
)

func mustGUID(s string) windows.GUID {
	g, err := windows.GUIDFromString(s)
	if err != nil {
		panic(err)
	}
	return g
}

const (
	fwpUint8  = 1
	fwpUint16 = 2
	fwpUint32 = 3
	fwpUint64 = 4  // by pointer
	fwpBytes  = 11 // 16 bytes, by pointer

	fwpMatchEqual  = 0
	fwpMatchAllSet = 6
	fwpIsLoopback  = 1

	fwpActionBlock  = 0x1001
	fwpActionPermit = 0x1002
	fwpFinal        = 8 // no filter of another program can let through what this one blocks
	fwpDynamic      = 1
	fwpAuthnDefault = 0xffffffff
)

type fwpmDisplay struct{ name, description *uint16 }

type fwpBlob struct {
	size uint32
	data uintptr
}

type fwpValue struct {
	typ uint32
	val uintptr // the value, or the address of one that the caller keeps alive
}

type fwpmCondition struct {
	field windows.GUID
	match uint32
	value fwpValue
}

type fwpmSession struct {
	key      windows.GUID
	display  fwpmDisplay
	flags    uint32
	txnWait  uint32
	process  uint32
	sid      uintptr
	username uintptr
	kernel   int32
}

type fwpmSubLayer0 struct {
	key      windows.GUID
	display  fwpmDisplay
	flags    uint32
	provider uintptr
	data     fwpBlob
	weight   uint16
}

type fwpmFilter0 struct {
	key           windows.GUID
	display       fwpmDisplay
	flags         uint32
	provider      uintptr
	data          fwpBlob
	layer         windows.GUID
	subLayer      windows.GUID
	weight        fwpValue
	numConditions uint32
	conditions    *fwpmCondition
	action        uint32
	actionFilter  windows.GUID
	context       [2]uint64
	reserved      uintptr
	id            uint64
	effective     fwpValue
}

// fwpCall calls one of the functions above, which return their error.
func fwpCall(proc *windows.LazyProc, args ...uintptr) error {
	if r, _, _ := proc.Call(args...); r != 0 {
		return fmt.Errorf("%s: %w", proc.Name, syscall.Errno(r))
	}
	return nil
}

// conditions turns a rule into filter conditions; what they point to is in keep.
func (r guardRule) conditions() (conds []fwpmCondition, keep []any) {
	add := func(field windows.GUID, match, typ uint32, val uintptr) {
		conds = append(conds, fwpmCondition{field: field, match: match, value: fwpValue{typ: typ, val: val}})
	}
	if r.loopback {
		add(condFlags, fwpMatchAllSet, fwpUint32, fwpIsLoopback)
	}
	if r.iface != 0 {
		luid := new(uint64)
		*luid = r.iface
		keep = append(keep, luid)
		add(condInterface, fwpMatchEqual, fwpUint64, uintptr(unsafe.Pointer(luid)))
	}
	if r.proto != 0 {
		add(condProtocol, fwpMatchEqual, fwpUint8, uintptr(r.proto))
	}
	switch {
	case r.remote.Is4():
		a := r.remote.As4()
		add(condRemote, fwpMatchEqual, fwpUint32, uintptr(a[0])<<24|uintptr(a[1])<<16|uintptr(a[2])<<8|uintptr(a[3]))
	case r.remote.Is6():
		a := new([16]byte)
		*a = r.remote.As16()
		keep = append(keep, a)
		add(condRemote, fwpMatchEqual, fwpBytes, uintptr(unsafe.Pointer(a)))
	}
	if r.localPort != 0 {
		add(condLocalPort, fwpMatchEqual, fwpUint16, uintptr(r.localPort))
	}
	if r.remotePort != 0 {
		add(condRemotePort, fwpMatchEqual, fwpUint16, uintptr(r.remotePort))
	}
	return conds, keep
}

// openGuard puts the filters for spec up, all at once, and returns the session that holds them.
func openGuard(spec guardSpec) (session windows.Handle, err error) {
	name := windows.StringToUTF16Ptr("AleShare")
	s := fwpmSession{display: fwpmDisplay{name: name}, flags: fwpDynamic, txnWait: 5000}
	if err := fwpCall(fwpmEngineOpen, 0, fwpAuthnDefault, 0, uintptr(unsafe.Pointer(&s)), uintptr(unsafe.Pointer(&session))); err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			closeGuard(session)
			session = 0
		}
	}()
	if err := fwpCall(fwpmBegin, uintptr(session), 0); err != nil {
		return session, err // closing the session gives up what was begun
	}
	sub := fwpmSubLayer0{display: fwpmDisplay{name: name}, weight: 0xffff}
	if sub.key, err = windows.GenerateGUID(); err != nil {
		return session, err
	}
	if err := fwpCall(fwpmSubLayer, uintptr(session), uintptr(unsafe.Pointer(&sub)), 0); err != nil {
		return session, err
	}
	filter := func(layer windows.GUID, action, flags uint32, weight uintptr, conds []fwpmCondition) error {
		f := fwpmFilter0{display: fwpmDisplay{name: name}, flags: flags, layer: layer, subLayer: sub.key,
			weight: fwpValue{typ: fwpUint8, val: weight}, numConditions: uint32(len(conds)), action: action}
		if len(conds) > 0 {
			f.conditions = &conds[0]
		}
		return fwpCall(fwpmFilter, uintptr(session), uintptr(unsafe.Pointer(&f)), 0, 0)
	}
	for _, r := range spec.rules() {
		conds, keep := r.conditions()
		var layers []windows.GUID
		if r.v4 {
			layers = append(layers, layerConnectV4, layerAcceptV4)
		}
		if r.v6 {
			layers = append(layers, layerConnectV6, layerAcceptV6)
		}
		for _, layer := range layers {
			if err := filter(layer, fwpActionPermit, 0, 15, conds); err != nil {
				return session, err
			}
		}
		runtime.KeepAlive(keep)
	}
	for _, layer := range []windows.GUID{layerConnectV4, layerAcceptV4, layerConnectV6, layerAcceptV6} {
		if err := filter(layer, fwpActionBlock, fwpFinal, 0, nil); err != nil {
			return session, err
		}
	}
	return session, fwpCall(fwpmCommit, uintptr(session))
}

func closeGuard(session windows.Handle) {
	if session != 0 {
		_ = fwpCall(fwpmEngineEnd, uintptr(session))
	}
}

// currentGuard is the guard this computer needs now; ok is false while the tunnel is down.
func currentGuard() (spec guardSpec, ok bool, err error) {
	if running, err := tunnelRunning(); err != nil || !running {
		return spec, false, nil // no tunnel, or none installed
	}
	set, err := loadSettings()
	if err != nil {
		return spec, false, err
	}
	eachAdapter(func(a *windows.IpAdapterAddresses) bool {
		switch description := windows.UTF16PtrToString(a.Description); {
		case windows.UTF16PtrToString(a.FriendlyName) == tunnelName && strings.HasPrefix(description, "WireGuard"):
			spec.tunnel = a.Luid
		case set.Emulator && machineNetwork(description, a.FirstGatewayAddress != nil):
			spec.machines = append(spec.machines, a.Luid)
		}
		return true
	})
	if spec.tunnel == 0 {
		return spec, false, nil // still opening
	}
	slices.Sort(spec.machines)
	conf, err := os.ReadFile(confPath())
	if err != nil {
		return spec, false, err
	}
	cfg, err := vpnclient.Parse(string(conf))
	if err != nil {
		return spec, false, err
	}
	spec.phone, err = netip.ParseAddrPort(cfg.Endpoint)
	return spec, err == nil, err
}

// machineNetwork tells whether an adapter is this computer's end of a network it makes for its virtual machines.
// Hyper-V's adapter with a way out (a gateway) is the computer's own connection, shared with them.
func machineNetwork(description string, gateway bool) bool {
	return strings.HasPrefix(description, "Hyper-V Virtual Ethernet Adapter") && !gateway
}

const guardEvery = 2 * time.Second // a look costs about 5 ms

// keepGuard keeps the guard as the tunnel, the setting and the virtual machines' networks are, until stop is closed.
func keepGuard(stop <-chan struct{}) {
	var (
		session windows.Handle
		up      guardSpec
		said    string
	)
	defer func() { closeGuard(session) }()
	tick := time.NewTicker(guardEvery)
	defer tick.Stop()
	for {
		spec, want, err := currentGuard()
		switch {
		case err != nil: // what is up stays up
		case !want && session != 0:
			closeGuard(session)
			session = 0
		case want && (session == 0 || !spec.equal(up)):
			var next windows.Handle
			if next, err = openGuard(spec); err == nil {
				closeGuard(session) // after the new one is there: no moment without
				session, up = next, spec
			}
		}
		if err == nil {
			said = ""
		} else if msg := err.Error(); msg != said {
			said = msg
			logf("tünel dışı koruma kurulamadı: %v", err)
		}
		select {
		case <-stop:
			return
		case <-tick.C:
		}
	}
}

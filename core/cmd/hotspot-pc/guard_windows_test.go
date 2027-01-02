package main

import (
	"net/netip"
	"testing"
	"unsafe"
)

// The structures must have the sizes and offsets that 64-bit Windows reads them with.
func TestGuardLayouts(t *testing.T) {
	var f fwpmFilter0
	for what, v := range map[string][2]uintptr{
		"FWPM_SESSION0":          {unsafe.Sizeof(fwpmSession{}), 72},
		"FWPM_SUBLAYER0":         {unsafe.Sizeof(fwpmSubLayer0{}), 72},
		"FWPM_FILTER_CONDITION0": {unsafe.Sizeof(fwpmCondition{}), 40},
		"FWPM_FILTER0":           {unsafe.Sizeof(f), 200},
		"filter.layerKey":        {unsafe.Offsetof(f.layer), 64},
		"filter.weight":          {unsafe.Offsetof(f.weight), 96},
		"filter.conditions":      {unsafe.Offsetof(f.conditions), 120},
		"filter.action":          {unsafe.Offsetof(f.action), 128},
		"filter.context":         {unsafe.Offsetof(f.context), 152},
		"filter.effectiveWeight": {unsafe.Offsetof(f.effective), 184},
	} {
		if v[0] != v[1] {
			t.Errorf("%s: %d, want %d", what, v[0], v[1])
		}
	}
}

// What the guard lets through: never a whole protocol or address without the interface or the ports that bound it.
func TestGuardRules(t *testing.T) {
	spec := guardSpec{tunnel: 7, phone: netip.MustParseAddrPort("192.168.49.1:51820")}
	plain := spec.rules()
	for _, r := range plain {
		bounded := r.loopback || r.iface != 0 || r.proto == protoICMPv6 && r.localPort != 0 ||
			r.proto == protoUDP && r.remotePort != 0 && (r.localPort != 0 || r.remote.IsValid())
		if !bounded || !r.v4 && !r.v6 {
			t.Errorf("too wide, or for nothing: %+v", r)
		}
		if r.iface != 0 && r.iface != spec.tunnel {
			t.Errorf("another interface is open: %+v", r)
		}
		if conds, _ := r.conditions(); len(conds) == 0 {
			t.Errorf("no conditions: %+v", r)
		}
	}
	spec.machines = []uint64{8, 9}
	with := spec.rules()
	if len(with) != len(plain)+2 || with[len(with)-1].iface != 9 || with[len(with)-2].iface != 8 {
		t.Errorf("the virtual machines' networks are not the only difference: %+v", with[len(plain):])
	}
	conds, _ := guardRule{remote: netip.MustParseAddr("192.168.49.1")}.conditions()
	if len(conds) != 1 || conds[0].value.val != 0xc0a83101 {
		t.Errorf("the phone's address: %+v", conds)
	}
	if spec.equal(guardSpec{tunnel: 7, phone: spec.phone}) || !spec.equal(guardSpec{7, spec.phone, []uint64{8, 9}}) {
		t.Error("a change of the networks goes unseen, or none is taken for one")
	}
}

func TestMachineNetwork(t *testing.T) {
	for _, c := range []struct {
		description   string
		gateway, want bool
	}{
		{"Hyper-V Virtual Ethernet Adapter", false, true},
		{"Hyper-V Virtual Ethernet Adapter #2", false, true},
		{"Hyper-V Virtual Ethernet Adapter #3", true, false}, // the computer's own cable or Wi-Fi, shared
		{"WireGuard Tunnel", false, false},
		{"Realtek PCIe GbE Family Controller", false, false},
	} {
		if got := machineNetwork(c.description, c.gateway); got != c.want {
			t.Errorf("%s, gateway %v: %v", c.description, c.gateway, got)
		}
	}
}

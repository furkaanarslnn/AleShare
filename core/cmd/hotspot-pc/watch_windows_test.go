package main

import (
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestReconcileRunsOneAtATime(t *testing.T) {
	dir := t.TempDir()
	lockDir = func() string { return dir }
	unlock := lockReconcile()
	got := make(chan time.Time)
	go func() {
		u := lockReconcile()
		got <- time.Now()
		u()
	}()
	time.Sleep(300 * time.Millisecond)
	released := time.Now()
	unlock()
	select {
	case at := <-got:
		if at.Before(released) {
			t.Fatal("the second run did not wait for the first")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second run never started")
	}
}

func TestWlanStatesIsCheapAndSteady(t *testing.T) {
	start := time.Now()
	a, b := wlanStates(), wlanStates()
	if a != b {
		t.Fatalf("nothing changed, yet %q became %q", a, b)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("two looks took %v", d)
	}
}

// While a setup holds its mark, a look at it finds it; afterwards it is gone.
func TestSetupMark(t *testing.T) {
	dir := t.TempDir()
	lockDir = func() string { return dir }
	if setupRunning() {
		t.Fatal("a setup is said to run before any began")
	}
	resume := holdSetup()
	if !setupRunning() {
		t.Fatal("the setup's mark is not seen")
	}
	resume()
	resume() // a second call does nothing
	if setupRunning() {
		t.Fatal("the mark outlived the setup")
	}
}

// The structure goes to Windows as it is: every field must sit where Windows reads it (64-bit).
func TestConnectionParametersLayout(t *testing.T) {
	var p wlanConnectionParameters
	if s := unsafe.Sizeof(p); s != 40 {
		t.Errorf("size %d", s)
	}
	if a, b, c, d := unsafe.Offsetof(p.profile), unsafe.Offsetof(p.ssid), unsafe.Offsetof(p.bssType), unsafe.Offsetof(p.flags); a != 8 || b != 16 || c != 32 || d != 36 {
		t.Errorf("offsets %d %d %d %d", a, b, c, d)
	}
}

// Windows refuses a network it has no profile for, and the refusal is passed on.
func TestConnectProfileRefused(t *testing.T) {
	if err := connectProfile("AleShare test: no such network"); err == nil {
		t.Fatal("a network that does not exist was accepted")
	}
	if err := connectProfile("a\x00b"); err == nil {
		t.Fatal("a name with a zero in it was accepted")
	}
}

// While Windows joins a network nobody else may ask for one: that would cut the join off.
func TestJoiningState(t *testing.T) {
	// WLAN_INTERFACE_STATE: not ready, connected, ad hoc, disconnecting, disconnected, associating, discovering,
	// authenticating.
	for state, want := range []bool{false, false, false, false, false, true, true, true, false} {
		if got := joiningState(uint32(state)); got != want {
			t.Errorf("state %d: %v", state, got)
		}
	}
}

// The gateways the watcher looks at are the ones isGateway finds.
func TestGatewaysAreFoundAgain(t *testing.T) {
	var gateways []string
	eachAdapter(func(a *windows.IpAdapterAddresses) bool {
		for g := a.FirstGatewayAddress; g != nil; g = g.Next {
			gateways = append(gateways, g.Address.IP().String())
		}
		return true
	})
	for _, g := range gateways {
		if !isGateway(g) {
			t.Errorf("gateway %s is not found", g)
		}
	}
	if isGateway("192.0.2.1") || isGateway("") {
		t.Error("a gateway that is not there was found")
	}
}

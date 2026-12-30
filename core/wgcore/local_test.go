package wgcore

import (
	"context"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"

	"hotspot/core/internal/wgkey"
)

// What the app tells of the phone's Wi-Fi decides which addresses count as local; a new network replaces the old.
func TestSetLocalNetworks(t *testing.T) {
	c, err := NewCore("")
	if err != nil {
		t.Fatal(err)
	}
	check := func(when string, want map[string]bool) {
		t.Helper()
		for addr, local := range want {
			if got := c.local.contains(netip.MustParseAddr(addr)); got != local {
				t.Errorf("%s: %s local %v, want %v", when, addr, got, local)
			}
		}
	}
	check("before anything was told", map[string]bool{"2001:db8:1:2::50": false, "1.1.1.1": false})

	// As Android writes them: the phone's own address with the length, a route, a way to the internet in two
	// halves, and lines that are no networks.
	c.SetLocalNetworks("2001:db8:1:2:0:0:0:23/64\n203.0.113.9/24\nfe80:0:0:0:0:0:0:1/64\n2000:0:0:0:0:0:0:0/3\n0.0.0.0/1\n128.0.0.0/1\n0.0.0.0/0\nbroken\n1.2.3.4/99\n2001:db8:9:0:0:0:0:7/128")
	check("at home", map[string]bool{
		"2001:db8:1:2::50":     true,
		"2001:db8:1:3::50":     false,
		"203.0.113.77":         true,
		"::ffff:203.0.113.77":  true,
		"203.0.114.1":          false,
		"2001:db8:9::7":        true,
		"2001:db8:9::8":        false,
		"1.1.1.1":              false,
		"2606:4700:4700::1111": false,
	})

	c.SetLocalNetworks("2001:db8:5:6::1/64")
	check("on another network", map[string]bool{"2001:db8:1:2::50": false, "203.0.113.77": false, "2001:db8:5:6::9": true})
	c.SetLocalNetworks("")
	check("on mobile data", map[string]bool{"2001:db8:5:6::9": false})
}

// The rule holds from the start of sharing on, through a real tunnel: a device's flow to the phone's own network is
// refused before any socket is opened for it, TCP and UDP alike, and one to the internet is not.
func TestLocalNetworksAreClosedToDevices(t *testing.T) {
	c, err := NewCore("")
	if err != nil {
		t.Fatal(err)
	}
	port := freeUDPPort(t)
	conf, err := c.AddPeer("laptop", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	c.SetLocalNetworks("2001:db8:1:2::23/64")
	var opened fakeProtector // lets no socket out: the test sends nothing to the internet
	if err := c.Start(port, &opened); err != nil {
		t.Fatal(err)
	}
	defer c.Stop()

	var key wgkey.Key
	if err := key.UnmarshalText([]byte(privateKeyOf(conf))); err != nil {
		t.Fatal(err)
	}
	ctun, tnet, err := netstack.CreateNetTUN([]netip.Addr{c.state.Peers[0].IPv4, c.state.Peers[0].IPv6}, nil, 1420)
	if err != nil {
		t.Fatal(err)
	}
	dev := device.NewDevice(ctun, conn.NewDefaultBind(), device.NewLogger(device.LogLevelError, "client: "))
	defer dev.Close()
	if err := dev.IpcSet(fmt.Sprintf("private_key=%s\npublic_key=%s\npreshared_key=%s\nendpoint=127.0.0.1:%d\nallowed_ip=0.0.0.0/0\nallowed_ip=::/0\n",
		key.Hex(), c.state.ServerKey.Public().Hex(), c.state.Peers[0].PresharedKey.Hex(), port)); err != nil {
		t.Fatal(err)
	}
	if err := dev.Up(); err != nil {
		t.Fatal(err)
	}
	try := func(addr string) (tcp, udp int32) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		dst := netip.MustParseAddrPort(addr)
		before := opened.calls.Load()
		if flow, err := tnet.DialContextTCPAddrPort(ctx, dst); err == nil {
			flow.Close()
			t.Fatalf("%s took a connection", addr)
		} else if ctx.Err() != nil {
			t.Fatalf("%s: no answer: %v", addr, err)
		}
		tcp = opened.calls.Load() - before
		u, err := tnet.DialUDPAddrPort(netip.AddrPort{}, dst)
		if err != nil {
			t.Fatal(err)
		}
		defer u.Close()
		u.Write([]byte("hello"))
		time.Sleep(300 * time.Millisecond)
		return tcp, opened.calls.Load() - before - tcp
	}
	if tcp, udp := try("[2001:db8:1:2::50]:8080"); tcp != 0 || udp != 0 {
		t.Errorf("sockets opened for a neighbour of the phone: %d TCP, %d UDP", tcp, udp)
	}
	if tcp, udp := try("[2001:db8:1:3::50]:8080"); tcp == 0 || udp == 0 {
		t.Errorf("sockets opened for the internet: %d TCP, %d UDP", tcp, udp)
	}
}

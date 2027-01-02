package main

import (
	"net/netip"
	"slices"
)

// While the tunnel is up nothing of this computer goes past it, whatever other network it is on: the watcher service
// keeps Windows' filtering platform at that (see guard_windows.go). WireGuard for Windows can do this itself (see
// routesGuarded), but it knows no exception and no change while the tunnel is up. Its firewall also stops what
// Windows answers to the virtual machines of this computer, their addresses and names, so that an emulator that
// runs in one (GameLoop) has no network at all. Here the switch "Emülatör desteği" lets the virtual machines'
// networks through, without touching the tunnel, and the rest of the guard stays.

// guardSpec is what the guard depends on.
type guardSpec struct {
	tunnel   uint64         // the tunnel's interface (its LUID)
	phone    netip.AddrPort // where the tunnel's own packets go
	machines []uint64       // the interfaces of virtual machines' networks that are let through, sorted
}

func (s guardSpec) equal(o guardSpec) bool {
	return s.tunnel == o.tunnel && s.phone == o.phone && slices.Equal(s.machines, o.machines)
}

const (
	protoUDP    = 17
	protoICMPv6 = 58
)

// guardRule lets through what matches all of its fields that are set.
type guardRule struct {
	v4, v6                bool
	loopback              bool
	iface                 uint64
	proto                 uint8
	remote                netip.Addr
	localPort, remotePort uint16 // for ICMP the type and the code
}

// rules is what the guard lets through, in both directions; everything else is stopped.
func (s guardSpec) rules() []guardRule {
	r := []guardRule{
		{v4: true, v6: true, loopback: true},
		{v4: true, v6: true, iface: s.tunnel},
		{v4: s.phone.Addr().Is4(), v6: s.phone.Addr().Is6(), proto: protoUDP, remote: s.phone.Addr(), remotePort: s.phone.Port()},
		// The networks the computer is on keep their addresses.
		{v4: true, proto: protoUDP, localPort: 68, remotePort: 67},
		{v6: true, proto: protoUDP, localPort: 546, remotePort: 547},
	}
	for typ := uint16(133); typ <= 137; typ++ { // neighbour discovery
		r = append(r, guardRule{v6: true, proto: protoICMPv6, localPort: typ})
	}
	for _, m := range s.machines {
		r = append(r, guardRule{v4: true, v6: true, iface: m})
	}
	return r
}

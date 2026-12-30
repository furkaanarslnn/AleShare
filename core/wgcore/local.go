package wgcore

import (
	"net/netip"
	"strings"
	"sync/atomic"
)

// localNetworks are the networks the phone is on right now, beyond the private ranges every client is kept out of
// anyway. The gateway asks for every new flow, so reading them takes no lock.
type localNetworks struct {
	list atomic.Pointer[[]netip.Prefix]
}

// The shortest prefixes that count as a network around the phone. A shorter one is a way to the internet written
// as a route of its own (2000::/3, or 0.0.0.0/1 with its other half), and taking it for a neighbourhood would cut
// the devices off.
const (
	minLocal4 = 8
	minLocal6 = 32
)

// SetLocalNetworks tells the core the networks around the phone on the Wi-Fi it shares, one per line, as an
// address with its prefix length ("2001:db8:1:2::23/64"); an empty text means none. Devices cannot reach them, just
// as they cannot reach private addresses: IPv6 gives every device at home a public address, which looks like one
// of the internet. It takes effect for the flows that start after the call, while sharing runs or before. Lines
// that name no network are left out.
func (c *Core) SetLocalNetworks(text string) {
	var list []netip.Prefix
	for _, line := range strings.Fields(text) {
		p, err := netip.ParsePrefix(line)
		if err != nil {
			continue
		}
		shortest := minLocal6
		if p.Addr().Is4() {
			shortest = minLocal4
		}
		if p.Bits() < shortest {
			continue
		}
		list = append(list, p.Masked())
	}
	c.local.list.Store(&list)
}

func (l *localNetworks) contains(a netip.Addr) bool {
	list := l.list.Load()
	if list == nil {
		return false
	}
	a = a.Unmap()
	for _, p := range *list {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

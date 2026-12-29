package gateway

import (
	"net/netip"
	"testing"
)

// Clients reach the internet, not the phone's own addresses or the networks around it.
func TestAllowed(t *testing.T) {
	type rule struct{ plain, lan bool } // without and with AllowLAN
	for addr, want := range map[string]rule{
		"1.1.1.1":              {true, true},
		"100.63.255.255":       {true, true},
		"100.128.0.1":          {true, true},
		"198.20.0.1":           {true, true},
		"2606:4700:4700::1111": {true, true},
		"64:ff9b::101:101":     {true, true}, // 1.1.1.1 through NAT64
		"192.168.1.1":          {false, true},
		"fd00::1":              {false, true},
		"100.64.0.1":           {false, true}, // the operator's network, the phone's own address often among it
		"100.127.255.254":      {false, true},
		"64:ff9b::c0a8:101":    {false, true}, // 192.168.1.1 through NAT64
		"64:ff9b::6440:1":      {false, true}, // 100.64.0.1 through NAT64
		"64:ff9b:1::1":         {false, true},
		"64:ff9b::7f00:1":      {false, false}, // 127.0.0.1 through NAT64
		"127.0.0.1":            {false, false},
		"0.0.0.0":              {false, false},
		"0.1.2.3":              {false, false},
		"169.254.1.1":          {false, false},
		"192.0.0.4":            {false, false},
		"198.18.0.1":           {false, false},
		"224.0.0.1":            {false, false},
		"240.0.0.1":            {false, false},
		"255.255.255.255":      {false, false},
		"::":                   {false, false},
		"::1":                  {false, false},
		"fe80::1":              {false, false},
	} {
		a := netip.MustParseAddr(addr)
		if got := (&Gateway{}).allowed(a); got != want.plain {
			t.Errorf("%s: %v", addr, got)
		}
		if got := (&Gateway{opts: Options{AllowLAN: true}}).allowed(a); got != want.lan {
			t.Errorf("%s with the LAN allowed: %v", addr, got)
		}
	}
}

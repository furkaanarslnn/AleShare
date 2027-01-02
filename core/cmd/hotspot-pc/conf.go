package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"hotspot/core/internal/pairing"
)

// What goes into the tunnel: everything. Written as one range (/0), WireGuard for Windows adds a firewall of its own
// that lets nothing past the tunnel, for as long as the tunnel is up. Written as halves the routes are the same and
// that firewall stays away (WireGuard's docs/netquirk.md): an installation has the program's own instead, which can
// make exceptions (see guard.go). A configuration handed out without the program keeps WireGuard's.
const (
	routesGuarded = "AllowedIPs = 0.0.0.0/0, ::/0"
	routesOpen    = "AllowedIPs = 0.0.0.0/1, 128.0.0.0/1, ::/1, 8000::/1"
)

// openRoutes gives the installed configuration the routes as halves, for installations older than 1.2.20, and reports
// whether it had to change it. The tunnel reads the file as it starts.
func openRoutes() (changed bool, err error) {
	conf, err := os.ReadFile(confPath())
	if err != nil {
		return false, err
	}
	if strings.Contains(string(conf), "\n"+routesOpen) {
		return false, nil
	}
	if strings.Count(string(conf), "\n"+routesGuarded) != 1 {
		return false, errors.New("AllowedIPs satırı beklendiği gibi değil")
	}
	return true, writeFileAtomic(confPath(), []byte(strings.Replace(string(conf), routesGuarded, routesOpen, 1)), 0o600)
}

// buildConf renders the WireGuard configuration of this computer. Its private
// key was generated here and is written only to a file nobody but the system
// and administrators can read. There is no pre-shared key: it would have had to
// cross the network.
func buildConf(res *pairing.Result, phoneIP, routes string) string {
	var b strings.Builder
	b.WriteString("[Interface]\n")
	fmt.Fprintf(&b, "PrivateKey = %s\n", res.Private.Base64())
	addrs := []string{res.Grant.IPv4.String() + "/32"}
	if res.Grant.IPv6.IsValid() {
		addrs = append(addrs, res.Grant.IPv6.String()+"/128")
	}
	fmt.Fprintf(&b, "Address = %s\n", strings.Join(addrs, ", "))
	var dns []string
	for _, d := range res.Grant.DNS {
		dns = append(dns, d.String())
	}
	if len(dns) > 0 {
		fmt.Fprintf(&b, "DNS = %s\n", strings.Join(dns, ", "))
	}
	if res.Grant.MTU > 0 {
		fmt.Fprintf(&b, "MTU = %d\n", res.Grant.MTU)
	}
	b.WriteString("\n[Peer]\n")
	fmt.Fprintf(&b, "PublicKey = %s\n", res.Server.Base64())
	fmt.Fprintf(&b, "Endpoint = %s\n", net.JoinHostPort(phoneIP, strconv.Itoa(res.Grant.Port)))
	b.WriteString(routes + "\n")
	return b.String()
}

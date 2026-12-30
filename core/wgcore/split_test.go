package wgcore

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"

	"hotspot/core/internal/gateway"
	"hotspot/core/internal/server"
	"hotspot/core/internal/wgkey"
)

// siteDialer reaches the one site there is, whatever address is asked for.
type siteDialer string

func (d siteDialer) DialContext(ctx context.Context, network, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, string(d))
}

// The app's switch, over a real tunnel and a real TLS connection: what was opened with the splitting on is ended
// the moment it is switched off, not when the browser lets go of it, and the device's next connection works.
func TestSwitchingSplitOffEndsItsConnections(t *testing.T) {
	site, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer site.Close()
	go func() {
		for {
			c, err := site.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()

	c, err := NewCore("")
	if err != nil {
		t.Fatal(err)
	}
	c.SetSplitTLS(true)
	client := netip.MustParseAddr("10.8.0.2")
	serverKey, clientKey, port := wgkey.Generate(), wgkey.Generate(), freeUDPPort(t)
	srv, err := server.Start(server.Config{
		PrivateKey: serverKey,
		ListenPort: uint16(port),
		Peers:      []server.Peer{{PublicKey: clientKey.Public(), IPv4: client, IPv6: netip.MustParseAddr("fd42:42:42::2")}},
		Gateway:    gateway.Options{Dialer: siteDialer(site.Addr().String()), Split: c.split.Load},
		LogLevel:   device.LogLevelError,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	c.mu.Lock()
	c.srv = srv
	c.mu.Unlock()

	ctun, tnet, err := netstack.CreateNetTUN([]netip.Addr{client}, nil, 1420)
	if err != nil {
		t.Fatal(err)
	}
	dev := device.NewDevice(ctun, conn.NewDefaultBind(), device.NewLogger(device.LogLevelError, "client: "))
	defer dev.Close()
	if err := dev.IpcSet(fmt.Sprintf("private_key=%s\npublic_key=%s\nendpoint=127.0.0.1:%d\nallowed_ip=0.0.0.0/0\n",
		clientKey.Hex(), serverKey.Public().Hex(), port)); err != nil {
		t.Fatal(err)
	}
	if err := dev.Up(); err != nil {
		t.Fatal(err)
	}
	// open sends the start of a TLS handshake and waits for the site to have had it.
	open := func() net.Conn {
		t.Helper()
		flow, err := tnet.DialTCPAddrPort(netip.MustParseAddrPort("203.0.113.5:443"))
		if err != nil {
			t.Fatal(err)
		}
		flow.SetDeadline(time.Now().Add(5 * time.Second))
		// The echo is no TLS server, so the handshake fails as soon as the hello has come back.
		tls.Client(keepOpen{flow}, &tls.Config{ServerName: "example.com"}).Handshake()
		return flow
	}

	flow := open()
	defer flow.Close()
	if n := srv.Stats().TCPSplit; n != 1 {
		t.Fatalf("%d flows split, want 1", n)
	}
	c.SetSplitTLS(false)
	flow.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err = io.Copy(io.Discard, flow)
	var ne net.Error
	if err == nil || errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("the connection outlived the switch: %v", err)
	}
	next := open()
	defer next.Close()
	if n := srv.Stats().TCPSplit; n != 1 {
		t.Fatalf("%d flows split after the switch, want still 1", n)
	}
	if n := srv.CutSplit(); n != 0 {
		t.Fatalf("%d flows count as split after the switch", n)
	}
}

// keepOpen keeps a connection open when the TLS client is done with it.
type keepOpen struct{ net.Conn }

func (keepOpen) Close() error { return nil }

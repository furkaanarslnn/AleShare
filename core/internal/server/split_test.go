package server_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"hotspot/core/internal/gateway"
)

// tlsHello is what a real TLS client sends first when it wants to reach host.
func tlsHello(t *testing.T, host string) []byte {
	t.Helper()
	client, server := net.Pipe()
	defer server.Close()
	go func() {
		defer client.Close()
		tls.Client(client, &tls.Config{ServerName: host}).Handshake()
	}()
	server.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 16384)
	n, err := server.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	return buf[:n]
}

// With the splitting on, a handshake still arrives whole and in order at the far end, and what follows it too;
// the gateway counts the flow. With it off, nothing is counted. The switch is looked at for every new flow.
func TestSplitKeepsTheStreamIntact(t *testing.T) {
	var on atomic.Bool
	dialer := &fakeDialer{tcpAddr: startTCPEcho(t), seen: make(chan string, 16)}
	tn := newTunnel(t, dialer, gateway.Options{Split: on.Load})
	hello := tlsHello(t, "discord.com")
	more := bytes.Repeat([]byte("after the handshake "), 200)

	run := func(label string) {
		c, err := tn.tnet.DialTCPAddrPort(netip.MustParseAddrPort("203.0.113.9:443"))
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		go func() {
			c.Write(hello)
			c.Write(more)
		}()
		got := make([]byte, len(hello)+len(more))
		if _, err := io.ReadFull(c, got); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if !bytes.Equal(got, append(append([]byte(nil), hello...), more...)) {
			t.Fatalf("%s: the echo differs from what was sent", label)
		}
	}

	run("off")
	if n := tn.srv.Stats().TCPSplit; n != 0 {
		t.Fatalf("counted %d splits while off", n)
	}
	on.Store(true)
	run("on")
	if n := tn.srv.Stats().TCPSplit; n != 1 {
		t.Fatalf("counted %d splits while on", n)
	}
	on.Store(false)
	run("off again")
	if n := tn.srv.Stats().TCPSplit; n != 1 {
		t.Fatalf("counted %d splits after switching off", n)
	}
}

// Switched off, the splitting is over at once: a connection that began in pieces ends (it would go on opening the
// site for hours otherwise), one that did not is left alone, and what starts afterwards goes out whole.
func TestSplitSwitchedOffEndsWhatItOpened(t *testing.T) {
	echo := startTCPEcho(t)
	var on atomic.Bool
	on.Store(true)
	tn := newTunnel(t, &fakeDialer{tcpAddr: echo, seen: make(chan string, 16)}, gateway.Options{Split: on.Load})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	open := func(first []byte) net.Conn {
		t.Helper()
		c, err := tn.tnet.DialContextTCPAddrPort(ctx, netip.MustParseAddrPort("203.0.113.5:443"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		c.SetDeadline(time.Now().Add(5 * time.Second))
		exchange(t, c, first)
		return c
	}
	split := open(tlsHello(t, "example.com"))
	plain := open([]byte("GET / HTTP/1.1\r\n\r\n"))
	if n := tn.srv.Stats().TCPSplit; n != 1 {
		t.Fatalf("%d flows split, want 1", n)
	}

	on.Store(false)
	if n := tn.srv.CutSplit(); n != 1 {
		t.Errorf("cut %d flows, want the one that was split", n)
	}
	split.SetReadDeadline(time.Now().Add(time.Second))
	_, err := split.Read(make([]byte, 1))
	var ne net.Error
	if err == nil || errors.As(err, &ne) && ne.Timeout() {
		t.Errorf("the split flow goes on: %v", err)
	}
	exchange(t, plain, []byte("still here"))
	open(tlsHello(t, "example.com"))
	if n := tn.srv.Stats().TCPSplit; n != 1 {
		t.Errorf("%d flows split after the switch, want still 1", n)
	}
}

// exchange sends b over a flow to an echo and waits for all of it to come back.
func exchange(t *testing.T, c net.Conn, b []byte) {
	t.Helper()
	if _, err := c.Write(b); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(b))
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, b) {
		t.Fatalf("%d bytes did not come back as sent: %v", len(b), err)
	}
}

package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// site is a server that is reached over pipes, where each write of the client arrives as one segment. handle gets
// every connection with its number (from 1).
type site struct {
	dials  atomic.Int64
	handle func(n int64, c net.Conn)
}

func (s *site) dial(context.Context) (net.Conn, error) {
	near, far := net.Pipe()
	go s.handle(s.dials.Add(1), far)
	return near, nil
}

// flow opens a connection to s the way the gateway does while the splitting is on.
func (s *site) flow(t *testing.T, whole *wholeSet) *splitConn {
	t.Helper()
	first, _ := s.dial(context.Background())
	c := &splitConn{Conn: first, count: new(atomic.Int64), whole: whole, addr: "203.0.113.7:443", redial: s.dial}
	t.Cleanup(func() { c.Close() })
	return c
}

// judging answers like PUBG's anti-cheat server: it closes a connection whose first segment is shorter than a TLS
// record header, and otherwise sends back everything it gets.
func judging(_ int64, c net.Conn) {
	defer c.Close()
	buf := make([]byte, 16384)
	n, err := c.Read(buf)
	for first := true; err == nil; first = false {
		if first && n < 5 {
			return
		}
		if _, err = c.Write(buf[:n]); err == nil {
			n, err = c.Read(buf)
		}
	}
}

// echoed writes b and expects it back.
func echoed(t *testing.T, c net.Conn, b []byte) {
	t.Helper()
	wrote := make(chan error, 1)
	go func() {
		n, err := c.Write(b)
		if err == nil && n != len(b) {
			err = fmt.Errorf("wrote %d of %d", n, len(b))
		}
		wrote <- err
	}()
	got := make([]byte, len(b))
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, b) {
		t.Fatalf("%d bytes did not come back as sent: %v", len(b), err)
	}
	if err := <-wrote; err != nil {
		t.Fatal(err)
	}
}

// within fails the test when f takes longer than it ever should.
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not end", what)
	}
}

// A server that refuses a start in pieces gets the same bytes whole over a second connection, the flow goes on as
// if nothing had happened, and the next flow to the same name goes whole at once.
func TestRefusedSplitStartsAgainWhole(t *testing.T) {
	s := &site{handle: judging}
	var whole wholeSet
	hello := clientHello(t, "Game.Example.com")

	c := s.flow(t, &whole)
	echoed(t, c, hello)
	echoed(t, c, []byte("what follows the handshake"))
	if n := s.dials.Load(); n != 2 {
		t.Fatalf("%d connections, want 2", n)
	}
	if c.split.Load() {
		t.Error("a flow that went whole in the end still counts as split")
	}

	next := s.flow(t, &whole)
	echoed(t, next, clientHello(t, "game.example.com"))
	if n := s.dials.Load(); n != 3 || next.count.Load() != 0 || next.split.Load() {
		t.Fatalf("the next flow: %d connections in all, want 3; counted %d", n, next.count.Load())
	}
	// Another name, even at the same address, is still cut first.
	other := s.flow(t, &whole)
	echoed(t, other, clientHello(t, "other.example.com"))
	if other.count.Load() != 1 {
		t.Error("another name was not cut")
	}
}

// A hello that comes in several writes (big ones do) is sent again with all of them.
func TestSecondStartHasEverythingSentSoFar(t *testing.T) {
	gate := make(chan struct{})
	got := make(chan []byte, 1)
	hello := clientHello(t, "example.com")
	rest := []byte("the rest of the hello")
	s := &site{handle: func(n int64, c net.Conn) {
		defer c.Close()
		if n == 1 {
			io.ReadFull(c, make([]byte, len(hello)+len(rest)))
			<-gate
			return
		}
		b := make([]byte, len(hello)+len(rest))
		io.ReadFull(c, b)
		got <- b
		c.Write([]byte("hi"))
	}}
	c := s.flow(t, nil)
	go func() {
		c.Write(hello)
		c.Write(rest)
		close(gate)
	}()
	within(t, "the flow", func() {
		buf := make([]byte, 8)
		if n, err := c.Read(buf); err != nil || string(buf[:n]) != "hi" {
			t.Errorf("read %q, %v", buf[:n], err)
		}
	})
	if b := <-got; !bytes.Equal(b, append(append([]byte(nil), hello...), rest...)) {
		t.Errorf("the second connection got %d bytes, not the ones that were sent", len(b))
	}
}

// A site that ends the whole start as well (a filter that sees the name) is left at that: one second try, the end
// passed on, nothing remembered.
func TestASecondRefusalIsPassedOn(t *testing.T) {
	s := &site{handle: func(_ int64, c net.Conn) { c.Read(make([]byte, 16384)); c.Close() }}
	var whole wholeSet
	c := s.flow(t, &whole)
	go c.Write(clientHello(t, "blocked.example.com"))
	within(t, "the flow", func() {
		if n, err := c.Read(make([]byte, 8)); n != 0 || err == nil {
			t.Errorf("read %d, %v", n, err)
		}
	})
	if n := s.dials.Load(); n != 2 || len(whole.m) != 0 {
		t.Errorf("%d connections, want 2; remembered %v", n, whole.m)
	}
}

// What does not look like a refusal of the pieces is passed on as it is, without a second connection.
func TestNoSecondStart(t *testing.T) {
	hello := clientHello(t, "example.com")
	closes := func(_ int64, c net.Conn) { io.ReadFull(c, make([]byte, len(hello))); c.Close() }
	for name, tc := range map[string]struct {
		handle  func(int64, net.Conn)
		prepare func(*splitConn)
		first   []byte
		reads   int // successful reads before the end
	}{
		"the server answered first": {handle: func(_ int64, c net.Conn) {
			io.ReadFull(c, make([]byte, len(hello)))
			c.Write([]byte("x"))
			c.Close()
		}, first: hello, reads: 1},
		"not a handshake": {handle: func(_ int64, c net.Conn) { c.Read(make([]byte, 100)); c.Close() }, first: []byte("GET / HTTP/1.1\r\n\r\n")},
		"switched off meanwhile": {handle: closes, first: hello,
			prepare: func(c *splitConn) { c.on = func() bool { return false } }},
		"no way to dial again": {handle: closes, first: hello, prepare: func(c *splitConn) { c.redial = nil }},
		"nothing sent":         {handle: func(_ int64, c net.Conn) { c.Close() }},
	} {
		t.Run(name, func(t *testing.T) {
			s := &site{handle: tc.handle}
			c := s.flow(t, nil)
			if tc.prepare != nil {
				tc.prepare(c)
			}
			if tc.first != nil {
				go c.Write(tc.first)
			}
			within(t, "the flow", func() {
				buf := make([]byte, 8)
				for i := 0; i < tc.reads; i++ {
					if _, err := c.Read(buf); err != nil {
						t.Errorf("read %d: %v", i, err)
					}
				}
				if n, err := c.Read(buf); n != 0 || err == nil {
					t.Errorf("read %d, %v; want the end", n, err)
				}
			})
			if n := s.dials.Load(); n != 1 {
				t.Errorf("%d connections, want 1", n)
			}
		})
	}
}

// Too late, too much, or after the client said it was done: no second connection either.
func TestNoSecondStartOnceItIsOver(t *testing.T) {
	hello := clientHello(t, "example.com")
	for name, prepare := range map[string]func(*splitConn){
		"late":        func(c *splitConn) { c.since = c.since.Add(-resendWithin - time.Second) },
		"much":        func(c *splitConn) { c.Write(make([]byte, resendLimit)) },
		"client done": func(c *splitConn) { c.CloseWrite() },
	} {
		t.Run(name, func(t *testing.T) {
			s := &site{}
			c := s.flow0(t)
			c.Write(hello)
			prepare(c)
			c.Conn.Close()
			within(t, "the flow", func() {
				if n, err := c.Read(make([]byte, 8)); n != 0 || err == nil {
					t.Errorf("read %d, %v; want the end", n, err)
				}
			})
			if n := s.dials.Load(); n != 0 {
				t.Errorf("dialed again %d times", n)
			}
		})
	}
}

// flow0 opens a connection whose far end takes everything and says nothing.
func (s *site) flow0(t *testing.T) *splitConn {
	near, far := net.Pipe()
	go io.Copy(io.Discard, far)
	t.Cleanup(func() { far.Close() })
	s.handle = func(int64, net.Conn) {}
	return &splitConn{Conn: near, count: new(atomic.Int64), redial: s.dial}
}

// Ending the flow (a pause, the switch, sharing that stops) while the second connection is being opened ends that
// at once; one that came just then is not left open.
func TestCloseEndsTheSecondDial(t *testing.T) {
	for _, late := range []bool{false, true} {
		near, far := net.Pipe()
		go judging(1, far)
		dialing := make(chan struct{})
		second := &recorder{}
		c := &splitConn{Conn: near, count: new(atomic.Int64), redial: func(ctx context.Context) (net.Conn, error) {
			close(dialing)
			<-ctx.Done()
			if late {
				return second, nil
			}
			return nil, ctx.Err()
		}}
		go c.Write(clientHello(t, "example.com"))
		ended := make(chan error, 1)
		go func() { _, err := c.Read(make([]byte, 8)); ended <- err }()
		<-dialing
		c.Close()
		within(t, "the flow", func() {
			if err := <-ended; err == nil {
				t.Error("no error after Close")
			}
		})
		if late && !second.closed {
			t.Error("the second connection was left open")
		}
	}
}

// When the second connection cannot be opened the first one's end is what the flow reports, and a later write
// fails instead of vanishing.
func TestSecondDialFails(t *testing.T) {
	near, far := net.Pipe()
	go judging(1, far)
	c := &splitConn{Conn: near, count: new(atomic.Int64), redial: func(context.Context) (net.Conn, error) {
		return nil, errors.New("no network")
	}}
	go c.Write(clientHello(t, "example.com"))
	within(t, "the flow", func() {
		if n, err := c.Read(make([]byte, 8)); n != 0 || err == nil {
			t.Errorf("read %d, %v", n, err)
		}
		if _, err := c.Write([]byte("more")); err == nil {
			t.Error("a write after the end succeeded")
		}
	})
}

// A remembered server that ends a whole start without an answer is forgotten: the next flow is cut again.
func TestRememberedServerIsForgottenWhenWholeFails(t *testing.T) {
	var whole wholeSet
	whole.add("example.com", time.Now())
	s := &site{handle: func(_ int64, c net.Conn) { c.Read(make([]byte, 16384)); c.Close() }}
	c := s.flow(t, &whole)
	go c.Write(clientHello(t, "example.com"))
	within(t, "the flow", func() { c.Read(make([]byte, 8)) })
	if whole.has("example.com", time.Now()) {
		t.Error("still remembered")
	}

	// Ended from this side it says nothing about the server.
	whole.add("example.com", time.Now())
	s = &site{handle: func(_ int64, c net.Conn) { io.Copy(io.Discard, c) }}
	c = s.flow(t, &whole)
	c.Write(clientHello(t, "example.com"))
	c.Close()
	c.Read(make([]byte, 8))
	if !whole.has("example.com", time.Now()) {
		t.Error("forgotten though the client ended the flow")
	}
}

func TestWholeSetForgets(t *testing.T) {
	var w wholeSet
	now := time.Now()
	for i := range wholeLimit + 10 {
		w.add(fmt.Sprint(i), now.Add(time.Duration(i)*time.Second))
	}
	if len(w.m) != wholeLimit {
		t.Errorf("%d servers remembered", len(w.m))
	}
	if w.has("0", now) || !w.has(fmt.Sprint(wholeLimit+9), now) {
		t.Error("it was not the oldest that made room")
	}
	if w.has(fmt.Sprint(wholeLimit), now.Add(wholeFor+time.Hour)) {
		t.Error("remembered for too long")
	}
	var none *wholeSet // a connection without one
	none.add("x", now)
	none.drop("x")
	if none.has("x", now) {
		t.Error("nothing remembers nothing")
	}
}

// Reading, writing and ending at the same time, many times over: for the race detector and for deadlocks.
func TestSecondStartUnderConcurrentUse(t *testing.T) {
	hello := clientHello(t, "example.com")
	var whole wholeSet
	within(t, "the flows", func() {
		var wg sync.WaitGroup
		for i := range 200 {
			s := &site{handle: judging}
			c := s.flow(t, &whole)
			whole.drop("example.com")
			wg.Add(3)
			go func() {
				defer wg.Done()
				for _, b := range [][]byte{hello, hello[:50], hello[:20]} {
					if _, err := c.Write(b); err != nil {
						return
					}
				}
				c.CloseWrite()
			}()
			go func() { defer wg.Done(); io.Copy(io.Discard, c) }()
			go func() {
				defer wg.Done()
				time.Sleep(time.Duration(i%8) * time.Millisecond / 2)
				c.Unwrap()
				c.Close()
			}()
		}
		wg.Wait()
	})
}

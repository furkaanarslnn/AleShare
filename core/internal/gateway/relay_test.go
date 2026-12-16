package gateway

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

var errReset = errors.New("connection reset")

// halfConn is one end of a connection in memory whose directions close one by one, as TCP's do. Closed after
// SetLinger(0), it breaks for the other end instead of ending.
type halfConn struct {
	net.Conn // the methods that the relay does not use
	r        *io.PipeReader
	w        *io.PipeWriter
	reset    bool
}

func halfConnPair() (a, b *halfConn) {
	ra, wb := io.Pipe()
	rb, wa := io.Pipe()
	return &halfConn{r: ra, w: wa}, &halfConn{r: rb, w: wb}
}

func (c *halfConn) Read(b []byte) (int, error)  { return c.r.Read(b) }
func (c *halfConn) Write(b []byte) (int, error) { return c.w.Write(b) }
func (c *halfConn) CloseWrite() error           { return c.w.Close() }
func (c *halfConn) SetLinger(sec int) error     { c.reset = sec == 0; return nil }

func (c *halfConn) Close() error {
	if c.reset {
		c.w.CloseWithError(errReset)
	} else {
		c.w.Close()
	}
	return c.r.Close()
}

// relay starts a flow between a client and a server; done is closed when it is over.
func relay() (client, server *halfConn, done chan struct{}) {
	g := &Gateway{prio: &priority{}}
	client, in := halfConnPair()
	out, server := halfConnPair()
	done = make(chan struct{})
	go func() {
		defer close(done)
		g.relayTCP(in, out, netip.MustParseAddr("10.8.0.2"))
	}()
	return client, server, done
}

// A client that has sent all it had still gets its whole answer, however long that takes, while it keeps coming.
func TestHalfClosedFlowLastsWhileItCarries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server, done := relay()
		client.CloseWrite()
		const pieces = 20
		go func() {
			for range pieces {
				time.Sleep(tcpDrainTimeout / 2)
				if _, err := server.Write([]byte("piece")); err != nil {
					break
				}
			}
			server.Close()
		}()
		got, err := io.ReadAll(client)
		if err != nil || len(got) != pieces*len("piece") {
			t.Errorf("got %d of %d bytes, %v", len(got), pieces*len("piece"), err)
		}
		client.Close()
		<-done
	})
}

// A half-closed flow that has gone quiet ends, and the side that still waited for data sees it break: what it got
// must not pass for the whole. The other side, which got everything, sees a plain end.
func TestQuietHalfClosedFlowBreaks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server, done := relay()
		client.CloseWrite()
		if got, err := io.ReadAll(server); err != nil || len(got) != 0 {
			t.Errorf("the server got %q, %v", got, err)
		}
		const quietFrom = time.Minute
		start := time.Now()
		go func() {
			time.Sleep(quietFrom)
			server.Write([]byte("part"))
		}()
		got, err := io.ReadAll(client)
		if string(got) != "part" || !errors.Is(err, errReset) {
			t.Errorf("the client got %q, %v", got, err)
		}
		if took := time.Since(start); took != quietFrom+tcpDrainTimeout {
			t.Errorf("ended after %v", took)
		}
		<-done
		client.Close()
		server.Close()
	})
}

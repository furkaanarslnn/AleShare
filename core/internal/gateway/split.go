package gateway

import (
	"context"
	"hash/maphash"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// splitPause is how long the pieces of a split start are held apart, so that the kernel sends each as a segment
// of its own instead of merging two that are written back to back (it may, to save packets).
var splitPause = time.Millisecond

const (
	// How much of what the client sent is kept to send again (see splitConn); a hello with everything that browsers
	// put in it today is about 2 KB.
	resendLimit = 16 << 10
	// A server that ends a connection later than this after its start did not do so over how it began.
	resendWithin = 10 * time.Second
	// How long, and for how many servers, the gateway remembers that they want the start in one piece.
	wholeFor   = time.Hour
	wholeLimit = 256
)

// splitConn is the outgoing end of a TCP flow whose first bytes, if they open a TLS handshake, go out in pieces.
// Some networks' filters read the name of the site from the first segment of the handshake and cut the
// connection; one that does not find a whole handshake there lets it pass. Everything after the first write, and
// every flow that does not start with a handshake, goes through unchanged.
//
// A few servers judge the first segment too and close a connection that starts with a single byte (an anti-cheat
// server of a game does). No way of cutting was found that both they and the filters take, so a flow that began in
// pieces and was ended before the server sent a single byte is dialed once more and gets the same bytes whole. The
// client notices nothing. If that brings an answer, the server is remembered and gets its next flows whole at once.
//
// One goroutine reads and another writes, as in relayTCP; Close and Unwrap may be called from anywhere. The
// connection underneath is replaced only by the reader, holding both locks.
type splitConn struct {
	net.Conn
	on     func() bool                                 // whether the splitting is still on when the first write comes; nil means yes
	count  *atomic.Int64                               // flows that were split
	redial func(ctx context.Context) (net.Conn, error) // opens the connection anew; nil: a flow gets one chance
	whole  *wholeSet                                   // servers that want the start in one piece; nil: none are remembered
	addr   string                                      // the server's address, its key in whole when the hello has no name

	split   atomic.Bool // the flow began in pieces; read by flowSet.cutSplit
	known   atomic.Bool // the start went whole because the server was in whole
	settled atomic.Bool // the server answered, or the flow ended: nothing is sent again from here on

	// Of the reader.
	again bool // the connection underneath is the second one

	wmu   sync.Mutex // held while writing and while the connection is being replaced
	begun bool       // the first write has been seen
	key   string     // what the server is called in whole; set by the first write, before split or known
	since time.Time  // when the first write came
	sent  []byte     // what the client sent so far, while it may have to be sent again
	lost  bool       // sent is not all of it, or the client is done: no second try

	mu     sync.Mutex // guards what Close needs; never held while waiting
	closed bool
	cancel context.CancelFunc // ends a dial under way
}

// Unwrap gives the connection underneath (see abort).
func (c *splitConn) Unwrap() net.Conn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Conn
}

func (c *splitConn) Close() error {
	c.mu.Lock()
	c.closed = true
	if c.cancel != nil {
		c.cancel()
	}
	conn := c.Conn
	c.mu.Unlock()
	return conn.Close()
}

// ended tells whether the flow was closed from this side.
func (c *splitConn) ended() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *splitConn) Write(b []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.begun {
		return c.send(b, nil)
	}
	c.begun = true
	cuts := splitPoints(b)
	if len(cuts) == 0 {
		return c.Conn.Write(b)
	}
	c.since = time.Now()
	c.key = c.addr
	if start, end, ok := serverName(b); ok {
		c.key = strings.ToLower(string(b[start:end]))
	}
	if c.whole.has(c.key, c.since) {
		c.known.Store(true)
		return c.Conn.Write(b)
	}
	// Marked before the switch is looked at: a flow that begins while the splitting is being switched off either
	// sees that here or is seen by cutSplit.
	c.split.Store(true)
	if c.on != nil && !c.on() {
		c.split.Store(false)
		return c.Conn.Write(b)
	}
	c.count.Add(1)
	return c.send(b, cuts)
}

// send writes b, cut at cuts, and keeps it for a second try as long as there may be one. In that case a failure is
// not the writer's to report: the reader sees the connection end, and sends what was kept over a new one.
// Callers hold c.wmu.
func (c *splitConn) send(b []byte, cuts []int) (int, error) {
	kept := c.redial != nil && c.split.Load() && !c.lost && !c.settled.Load()
	if kept && len(c.sent)+len(b) > resendLimit {
		kept, c.lost = false, true
	}
	if kept {
		c.sent = append(c.sent, b...)
	} else {
		c.sent = nil
	}
	written, from := 0, 0
	for i, to := range append(cuts, len(b)) {
		if i > 0 {
			time.Sleep(splitPause)
		}
		n, err := c.Conn.Write(b[from:to])
		written += n
		if err != nil {
			if kept && !c.settled.Load() {
				c.Conn.Close() // so that the reader sees it, whatever the error was
				return len(b), nil
			}
			return written, err
		}
		from = to
	}
	return written, nil
}

func (c *splitConn) Read(b []byte) (int, error) {
	for {
		n, err := c.Conn.Read(b)
		if c.settled.Load() || (n == 0 && err == nil) {
			return n, err
		}
		if n == 0 && c.startWhole() {
			continue
		}
		c.settle(n > 0)
		return n, err
	}
}

// startWhole replaces a connection that began in pieces and ended without an answer by a new one that begins with
// the same bytes whole. It reports whether there is now a new connection to read from. Called by the reader.
func (c *splitConn) startWhole() bool {
	if c.redial == nil || c.again || !c.split.Load() {
		return false
	}
	c.again = true
	c.Conn.Close() // it has ended; a writer still waiting on it lets go
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.lost || len(c.sent) == 0 || time.Since(c.since) > resendWithin {
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.mu.Lock()
	if c.closed { // the flow was ended from this side
		c.mu.Unlock()
		return false
	}
	c.cancel = cancel
	c.mu.Unlock()

	conn, err := c.redial(ctx)
	if err != nil {
		return false
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		conn.Close()
		return false
	}
	c.Conn = conn
	c.mu.Unlock()
	c.split.Store(false) // it is a flow like any other now: switching the splitting off need not end it
	// A failure shows when the new connection is read.
	conn.Write(c.sent)
	c.sent = nil
	return true
}

// settle notes that the server answered, or that the flow ended without an answer, and what that says about the
// server. Called by the reader, once.
func (c *splitConn) settle(answered bool) {
	c.settled.Store(true)
	switch {
	case answered && c.again:
		c.whole.add(c.key, time.Now())
	case !answered && c.known.Load() && !c.ended():
		c.whole.drop(c.key) // whole does not work (any more, or on this network): cut the next one again
	}
	// The writer may be waiting for a server that itself waits to be read: do not wait for it. It drops what was
	// kept with its next write.
	if c.wmu.TryLock() {
		c.sent = nil
		c.wmu.Unlock()
	}
}

// CloseWrite half-closes the flow like the connection underneath does; one that cannot is closed whole, which is
// what the relay does for connections without CloseWrite.
func (c *splitConn) CloseWrite() error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.sent, c.lost = nil, true
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}

// wholeSet remembers the servers that answered only when a flow began whole, by name or else by address. It keeps no
// list of names: only their hashes, under a seed of this run of the app.
type wholeSet struct {
	mu   sync.Mutex
	seed maphash.Seed
	m    map[uint64]time.Time // until when
}

func (w *wholeSet) has(key string, now time.Time) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.m) > 0 && now.Before(w.m[maphash.String(w.seed, key)])
}

func (w *wholeSet) add(key string, now time.Time) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.m == nil {
		w.m, w.seed = map[uint64]time.Time{}, maphash.MakeSeed()
	}
	h := maphash.String(w.seed, key)
	if _, there := w.m[h]; !there && len(w.m) >= wholeLimit {
		var oldest uint64
		first := true
		for k, until := range w.m {
			if first || until.Before(w.m[oldest]) {
				oldest, first = k, false
			}
		}
		delete(w.m, oldest)
	}
	w.m[h] = now.Add(wholeFor)
}

func (w *wholeSet) drop(key string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.m) > 0 {
		delete(w.m, maphash.String(w.seed, key))
	}
}

// splitPoints says where to cut the first bytes of a flow: after the first byte, and in the middle of the site's
// name when the name is among those bytes. No points for anything that is not the start of a TLS handshake
// (a ClientHello), so that other protocols are left alone.
func splitPoints(b []byte) []int {
	// TLS record: type 22 (handshake), version 3.x; handshake message: type 1 (ClientHello).
	if len(b) < 6 || b[0] != 0x16 || b[1] != 0x03 || b[5] != 0x01 {
		return nil
	}
	cuts := []int{1}
	if start, end, ok := serverName(b); ok && end-start >= 2 {
		cuts = append(cuts, start+(end-start)/2)
	}
	return cuts
}

// serverName finds the host name of the server_name extension in a ClientHello that begins b, which may stop short
// of the extension (the first segment is all there is); b[start:end] is the name.
func serverName(b []byte) (start, end int, ok bool) {
	// Record header (5) and handshake header (4), client version (2), random (32).
	p := 5 + 4 + 2 + 32
	skip := func(lenBytes int) bool { // a length-prefixed field
		if p+lenBytes > len(b) {
			return false
		}
		n := 0
		for _, v := range b[p : p+lenBytes] {
			n = n<<8 | int(v)
		}
		p += lenBytes + n
		return p <= len(b)
	}
	if !skip(1) || !skip(2) || !skip(1) { // session id, cipher suites, compression methods
		return 0, 0, false
	}
	if p+2 > len(b) {
		return 0, 0, false
	}
	p += 2 // total length of the extensions
	for p+4 <= len(b) {
		typ := int(b[p])<<8 | int(b[p+1])
		size := int(b[p+2])<<8 | int(b[p+3])
		p += 4
		if typ != 0 { // not server_name
			p += size
			continue
		}
		// List length (2), then entries: name type (1, 0 = host name), length (2), name.
		if p+5 > len(b) || b[p+2] != 0 {
			return 0, 0, false
		}
		n := int(b[p+3])<<8 | int(b[p+4])
		start, end = p+5, p+5+n
		return start, end, end <= len(b) && n > 0
	}
	return 0, 0, false
}

// CutSplit ends the flows under way that began in pieces and returns how many. Call it once Options.Split says no:
// a site opened through the splitting would otherwise go on over the connection it has, which browsers keep for
// hours, as if the splitting were still on.
func (g *Gateway) CutSplit() int { return g.flows.cutSplit() }

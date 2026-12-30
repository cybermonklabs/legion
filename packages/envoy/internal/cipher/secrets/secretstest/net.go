package secretstest

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"golang.org/x/net/http2"
)

// Net is a network in the test's memory, whose waits run on the clock of a synctest bubble. A test starts each
// of its servers (Serve, RefuseStreams) before it dials.
type Net struct {
	// Delays is how long each connection to an address takes, in their order; one beyond them takes no time.
	Delays map[string][]time.Duration
	// FirstBreaksAfter has the first connection fail at the second thing written to it, this long after the
	// write began, with nothing sent.
	FirstBreaksAfter time.Duration

	mu        sync.Mutex
	listeners map[string]chan net.Conn
	dials     int
}

func (n *Net) listen(address string) chan net.Conn {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.listeners == nil {
		n.listeners = map[string]chan net.Conn{}
	}
	n.listeners[address] = make(chan net.Conn, 8)
	return n.listeners[address]
}

// Dial is an http.Transport's DialContext. Like a kernel that has begun to connect, it does not give up when
// ctx ends.
func (n *Net) Dial(_ context.Context, _, address string) (net.Conn, error) {
	n.mu.Lock()
	accepted := n.listeners[address]
	var delay time.Duration
	if delays := n.Delays[address]; len(delays) > 0 {
		delay, n.Delays[address] = delays[0], delays[1:]
	}
	n.dials++
	breaks := n.dials == 1 && n.FirstBreaksAfter > 0
	n.mu.Unlock()
	time.Sleep(delay)
	client, server := net.Pipe()
	accepted <- server
	if breaks {
		return &secondWriteFails{Conn: client, after: n.FirstBreaksAfter}, nil
	}
	return client, nil
}

// Serve serves handler at address until stop.
func (n *Net) Serve(address string, handler http.Handler) (stop func()) {
	listener := netListener{conns: n.listen(address), closed: make(chan struct{})}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	return func() { _ = server.Close() }
}

// RefuseStreams serves one HTTP/2 connection at address. It refuses the first streams, each after its wait in
// refusals, which has the client send the request again, and answers the next ones 200. got counts them all.
// served closes once the client has closed the connection.
func (n *Net) RefuseStreams(address string, got *Arrivals, refusals []time.Duration) (served <-chan struct{}) {
	conns, done := n.listen(address), make(chan struct{})
	go func() {
		defer close(done)
		refuseStreams(<-conns, got, refusals)
	}()
	return done
}

type secondWriteFails struct {
	net.Conn
	after  time.Duration
	writes int
}

func (c *secondWriteFails) Write(b []byte) (int, error) {
	if c.writes++; c.writes > 1 {
		time.Sleep(c.after)
		return 0, io.ErrClosedPipe
	}
	return c.Conn.Write(b)
}

type netListener struct {
	conns  chan net.Conn
	closed chan struct{}
}

func (l netListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l netListener) Close() error { close(l.closed); return nil }

func (l netListener) Addr() net.Addr { return &net.TCPAddr{} }

// Arrivals is when each request reached a server.
type Arrivals struct {
	start time.Time

	mu sync.Mutex
	at []time.Duration
}

// CountFromNow answers an Arrivals whose times count from now.
func CountFromNow() *Arrivals { return &Arrivals{start: time.Now()} }

// Note adds an arrival at this moment.
func (a *Arrivals) Note() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.at = append(a.at, a.Elapsed())
}

// Taken is the arrivals until now.
func (a *Arrivals) Taken() []time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.at)
}

// Elapsed is the time since the count began.
func (a *Arrivals) Elapsed() time.Duration { return time.Since(a.start) }

func refuseStreams(conn net.Conn, got *Arrivals, refusals []time.Duration) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	if _, err := io.ReadFull(reader, make([]byte, len(http2.ClientPreface))); err != nil {
		return
	}
	framer := http2.NewFramer(conn, reader)
	writes := make(chan func() error, 16)
	defer close(writes)
	go func() {
		for write := range writes {
			_ = write()
		}
	}()
	writes <- func() error { return framer.WriteSettings() }
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			return
		}
		switch frame := frame.(type) {
		case *http2.SettingsFrame:
			if !frame.IsAck() {
				writes <- framer.WriteSettingsAck
			}
		case *http2.PingFrame:
			if !frame.IsAck() {
				writes <- func() error { return framer.WritePing(true, frame.Data) }
			}
		case *http2.HeadersFrame:
			got.Note()
			stream := frame.StreamID
			if len(refusals) == 0 {
				writes <- func() error {
					return framer.WriteHeaders(http2.HeadersFrameParam{StreamID: stream, BlockFragment: []byte{0x88}, EndStream: true, EndHeaders: true})
				}
				continue
			}
			wait := refusals[0]
			refusals = refusals[1:]
			writes <- func() error {
				time.Sleep(wait)
				return framer.WriteRSTStream(stream, http2.ErrCodeRefusedStream)
			}
		}
	}
}

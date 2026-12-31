// Package dialobserve records the harness's literal-IP NATS authorization windows.
// Go's internal boundary prevents cmd/envoy-infra from supplying this capability.
package dialobserve

import (
	"bytes"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
)

// DialKind is the connection an authorization window's dial is for.
type DialKind string

const (
	OperatorInitial   DialKind = "operator-initial"
	OperatorReconnect DialKind = "operator-reconnect"
	Probe             DialKind = "probe"
)

// EventKind is a connection's lifecycle event outside any authorization window.
type EventKind string

const (
	EventConnectReturned EventKind = "connect-returned"
	EventDisconnect      EventKind = "disconnect"
	EventReconnect       EventKind = "reconnect"
	EventOutsideTopology EventKind = "outside-topology"
)

// Reason is why a window cannot attribute its authorization; empty when it can.
type Reason string

const (
	ReasonInitialURLsOutside   Reason = "initial URLs outside declared literal-IP topology"
	ReasonConnectionUnobserved Reason = "connection unobserved"
	ReasonDialOutside          Reason = "dial outside declared literal-IP topology"
	ReasonReconnectURLOutside  Reason = "reconnect URL outside declared literal-IP topology"
	ReasonDialFailed           Reason = "dial failed before CONNECT"
	ReasonEndedBeforeConnect   Reason = "connection ended before CONNECT"
	ReasonClosedBeforeAnswer   Reason = "connection closed before authorization answer"
	ReasonCompletionTimeout    Reason = "authorization completion timeout"
	ReasonNextDial             Reason = "next dial before authorization completed"
)

const (
	AnswerPONG  = "PONG"
	AnswerError = "-ERR"
)

// Provider is an optional, per-host capability. Production hosts cannot name Observer.
type Provider interface{ DialObserver() *Observer }

type Attempt struct {
	Connection   uint64   `json:"connection"`
	Dial         uint64   `json:"dial"`
	Kind         DialKind `json:"kind"`
	Address      string   `json:"address"`
	Unattributed Reason   `json:"unattributed,omitempty"`
}

type Result struct {
	Answer       string `json:"answer,omitempty"`
	Error        string `json:"error,omitempty"`
	Unattributed Reason `json:"unattributed,omitempty"`
}

type Event struct {
	Connection uint64
	Kind       EventKind
	Error      error
}

// Observer callbacks must not call any *nats.Conn method: Dial runs under nc.mu.
// Start may acquire the harness's window semaphore; its result releases it after
// the after-counter read. No callback can replace a dial, a connection or a result.
type Observer struct {
	Addresses map[string]struct{}
	Start     func(Attempt) func(Result)
	Notify    func(Event)
	next      atomic.Uint64
}

// LiteralAddress accepts an explicit literal-IP TCP endpoint, never DNS or a zone.
func LiteralAddress(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || net.ParseIP(host) == nil {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n > 0 && n <= 65535 && strconv.Itoa(n) == port
}

func (o *Observer) Declared(addr string) bool {
	if !LiteralAddress(addr) {
		return false
	}
	_, ok := o.Addresses[addr]
	return ok
}

func (o *Observer) URLs(urls []string) bool {
	if len(urls) == 0 {
		return false
	}
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "nats" || raw != "nats://"+u.Host || !o.Declared(u.Host) {
			return false
		}
	}
	return true
}

// Options adds observation only when every initial URL is declared plain TCP.
// Otherwise the caller retains its original options and actual nats.Connect call.
func (o *Observer) Options(kind DialKind, urls []string, timeout time.Duration) (*Dialer, []nats.Option) {
	if o == nil {
		return nil, nil
	}
	id := o.next.Add(1)
	if !o.URLs(urls) {
		if o.Start != nil {
			end := o.Start(Attempt{Connection: id, Kind: kind, Unattributed: ReasonInitialURLsOutside})
			end(Result{Unattributed: ReasonConnectionUnobserved})
		}
		return nil, nil
	}
	d := &Dialer{observer: o, id: id, kind: kind, timeout: timeout}
	opts := []nats.Option{nats.SetCustomDialer(d), nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
		d.notify(EventDisconnect, err)
	}), nats.ReconnectHandler(func(_ *nats.Conn) { d.notify(EventReconnect, nil) })}
	if kind == OperatorInitial {
		// Only this call site's MaxReconnects(-1) avoids nats.go's callback
		// prefilter. Returning nil leaves server selection and backoff unchanged.
		// Inspect the URL before nats.go's DNS lookup can hide a hostname behind
		// a declared IP. The probe has NoReconnect and never gets this callback.
		opts = append(opts, nats.ReconnectToServer(func(servers []nats.Server, _ nats.ServerInfo) (*nats.Server, time.Duration) {
			for _, server := range servers {
				u := server.URL
				if u == nil || u.Scheme != "nats" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || !o.Declared(u.Host) {
					d.outside.Store(true)
					d.notify(EventOutsideTopology, nil)
					break
				}
			}
			return nil, 0
		}))
	}
	return d, opts
}

type Dialer struct {
	observer  *Observer
	id        uint64
	kind      DialKind
	timeout   time.Duration
	connected atomic.Bool
	outside   atomic.Bool
	mu        sync.Mutex
	dials     uint64
	pending   *window
}

func (d *Dialer) notify(kind EventKind, err error) {
	if d.observer.Notify != nil {
		d.observer.Notify(Event{Connection: d.id, Kind: kind, Error: err})
	}
}

// Connected records the constructor's result, outside any authorization window.
func (d *Dialer) Connected(err error) {
	if d == nil {
		return
	}
	if err == nil {
		d.connected.Store(true)
	}
	d.notify(EventConnectReturned, err)
}

func (d *Dialer) Dial(network, addr string) (net.Conn, error) {
	d.mu.Lock()
	old := d.pending
	d.mu.Unlock()
	if old != nil {
		old.finish(Result{Unattributed: ReasonNextDial})
	}
	d.mu.Lock()
	d.dials++
	a := Attempt{Connection: d.id, Dial: d.dials, Kind: d.kind, Address: addr}
	if d.kind == OperatorInitial && d.connected.Load() {
		a.Kind = OperatorReconnect
	}
	// Check before dialing, not after a hostname has already been resolved.
	if !d.observer.Declared(addr) {
		a.Unattributed = ReasonDialOutside
	}
	if d.outside.Load() {
		a.Unattributed = ReasonReconnectURLOutside
	}
	// Start is optional. Without it the window still bounds the dial and ends
	// with no result to deliver.
	w := &window{end: func(Result) {}}
	d.pending = w
	d.mu.Unlock()
	if d.observer.Start != nil {
		w.end = d.observer.Start(a)
	}
	// A TCP dial and its subsequent handshake each have nats.Timeout. One extra
	// second lets a deadline error finish first; it is not extra socket time.
	w.arm(d.timeout)
	// Both real call sites leave AllowMultipathTCP unset. For literal IPs nats.go
	// has exactly one host, and uses this same zero-value dialer with timeout T.
	conn, err := (&net.Dialer{Timeout: d.timeout}).Dial(network, addr)
	if err != nil {
		w.finish(Result{Error: err.Error(), Unattributed: ReasonDialFailed})
		return conn, err
	}
	return &observedConn{Conn: conn, window: w}, nil
}

type window struct {
	once    sync.Once
	timer   *time.Timer
	timerMu sync.Mutex
	done    atomic.Bool
	end     func(Result)
}

func (w *window) arm(timeout time.Duration) {
	w.timerMu.Lock()
	w.timer = time.AfterFunc(2*timeout+time.Second, func() {
		w.finish(Result{Unattributed: ReasonCompletionTimeout})
	})
	w.timerMu.Unlock()
}

func (w *window) finish(result Result) {
	w.once.Do(func() {
		w.timerMu.Lock()
		if w.timer != nil {
			w.timer.Stop()
		}
		w.timerMu.Unlock()
		w.end(result)
		w.done.Store(true)
	})
}

const (
	prefixBytes  = 8
	refusalBytes = 256
)

// line keeps only a protocol prefix, never CONNECT's credential or INFO's body. A refusal is kept
// with its text, which is the server's own.
type line struct {
	kept []byte
}

func (l *line) add(b byte) (string, bool) {
	if b == '\n' {
		s := string(bytes.TrimSuffix(l.kept, []byte{'\r'}))
		l.kept = l.kept[:0]
		return s, true
	}
	if len(l.kept) < prefixBytes || len(l.kept) < refusalBytes && bytes.HasPrefix(l.kept, []byte(AnswerError)) {
		l.kept = append(l.kept, b)
	}
	return "", false
}

type observedConn struct {
	net.Conn
	window        *window
	mu            sync.Mutex
	written, read line
	connect       bool
}

func (c *observedConn) Write(p []byte) (int, error) {
	if c.window.done.Load() {
		return c.Conn.Write(p)
	}
	n, err := c.Conn.Write(p)
	c.mu.Lock()
	for _, b := range p[:n] {
		if prefix, done := c.written.add(b); done && strings.HasPrefix(prefix, "CONNECT ") {
			c.connect = true
		}
	}
	connected := c.connect
	c.mu.Unlock()
	if err != nil {
		c.failed(err, connected)
	}
	return n, err
}

func (c *observedConn) Read(p []byte) (int, error) {
	if c.window.done.Load() {
		return c.Conn.Read(p)
	}
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	var r Result
	for _, b := range p[:n] {
		if kept, done := c.read.add(b); done && c.connect {
			if kept == AnswerPONG {
				r.Answer = AnswerPONG
				break
			}
			if strings.HasPrefix(kept, AnswerError) {
				r = Result{Answer: AnswerError, Error: "server refused CONNECT: " + kept}
				break
			}
		}
	}
	connected := c.connect
	c.mu.Unlock()
	if r.Answer != "" {
		c.window.finish(r)
	} else if err != nil {
		c.failed(err, connected)
	}
	return n, err
}

func (c *observedConn) failed(err error, connected bool) {
	r := Result{Error: err.Error()}
	if !connected {
		r.Unattributed = ReasonEndedBeforeConnect
	}
	c.window.finish(r)
}

func (c *observedConn) Close() error {
	err := c.Conn.Close()
	result := Result{Unattributed: ReasonClosedBeforeAnswer}
	if err != nil {
		result.Error = err.Error()
	}
	c.window.finish(result)
	return err
}

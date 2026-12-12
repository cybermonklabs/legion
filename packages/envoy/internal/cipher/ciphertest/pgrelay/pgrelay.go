// Package pgrelay is a PostgreSQL wire relay a test puts between a broker binary and its database:
// it forwards the real protocol, byte for byte, and can be armed to lose an answer the way a network
// loses one, so a test can drive the broker through a COMMIT whose answer never came back, and
// through a read whose answer never came back, without a hook inside the broker.
//
// Start reads only the framing of the server's messages (a type byte and a length) and the payloads of
// three of them: BackendKeyData, for the backend process id that names each connection, so a test
// that found a backend in pg_stat_activity (behind a lock it holds, for instance) can arm a cut on
// that one connection; CommandComplete, for the tag COMMIT of the answer a cut drops; and DataRow,
// whose length it records. It parses no SQL. The client's bytes are forwarded as they come, but for
// the first packet of a connection: an SSLRequest or a GSSENCRequest is answered N (no encryption),
// so the client goes on in the clear, which a relay that reads the server's framing needs.
//
// StartCapture is explicitly opt-in: it captures the SQL protocol and rejects encryption startup
// requests instead of answering N. The framing-only, no-SQL behavior above applies to Start.
//
// A test-support package: only tests import it.
package pgrelay

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
)

// Request codes in a connection's first packet (PostgreSQL's protocol documentation,
// "Message Formats"). Start answers encryption requests itself; StartCapture rejects them.
// StartupMessage and CancelRequest packets are forwarded unchanged.
const (
	cancelRequestCode = 80877102
	sslRequestCode    = 80877103
	gssEncRequestCode = 80877104
)

// maxStartupPacket bounds the first packet a client sends, as the server bounds it
// (MAX_STARTUP_PACKET_LENGTH, 10000 bytes).
const maxStartupPacket = 10000

// CutKind is what an armed cut loses.
type CutKind string

const (
	// CommitAnswer loses the answer to the next COMMIT on the connection: the server has applied
	// the COMMIT, its CommandComplete and everything after it are dropped, and the connection is
	// closed both ways, so the client's COMMIT ends in a lost connection.
	CommitAnswer CutKind = "commit-answer"
	// NextAnswer loses everything the server sends on the connection from the moment the cut is
	// armed to the end of that answer (its ReadyForQuery), and then closes the connection both
	// ways: the statement in flight when it was armed ends in a lost connection.
	NextAnswer CutKind = "next-answer"
	// NextDataRows suppresses DataRows of one row-bearing response. Preparations
	// and other responses without rows pass unchanged. CommandComplete and
	// ReadyForQuery still arrive and both sockets remain usable, so QueryRow.Scan
	// reports no rows without pgx or the relay disposing the backend itself.
	NextDataRows CutKind = "next-data-rows"
)

// Cut is one armed cut that happened: the backend whose answer was lost, what was lost, and how
// many bytes of it the relay dropped.
type Cut struct {
	PID     uint32
	Kind    CutKind
	Dropped int64
}

// DataRow is one DataRow message the relay forwarded or dropped: the backend it came from and its
// whole length on the wire, its type byte and length word included.
type DataRow struct {
	PID   uint32
	Bytes int64
}

// Relay is one relay: a listener on loopback that forwards each connection it accepts to the
// server, and the record of what it saw.
type Relay struct {
	server   string
	listener net.Listener

	mu      sync.Mutex
	conns   map[*relayConn]struct{}
	rows    []DataRow
	done    bool
	capture *captureLedger
	wg      sync.WaitGroup
}

// relayConn is one client connection and the server connection it is forwarded to.
type relayConn struct {
	client, server net.Conn
	// pid is the backend the server named in BackendKeyData, 0 until it has.
	pid uint32
	// armed is the cut waiting on this connection, "" for none, and cut where to report it.
	armed            CutKind
	cut              chan Cut
	commits          int
	afterCommitReady bool
	ledger           *connectionLedger

	// Statement cuts use capture's existing Parse/Query and execution associations.
	matchStatement func(string) bool
	cutStatement   *descriptor
	cutExecution   *Execution
}

// Start listens on a loopback address of its own at a port the kernel picks and forwards every
// connection to server, a host:port, until t ends, when it closes every connection and the listener.
func Start(t testing.TB, server string) *Relay {
	t.Helper()
	return start(t, server, nil)
}

func start(t testing.TB, server string, capture *captureLedger) *Relay {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("pgrelay: listen: %v", err)
	}
	r := &Relay{server: server, listener: listener, conns: map[*relayConn]struct{}{}, capture: capture}
	r.wg.Add(1)
	go r.accept()
	t.Cleanup(r.close)
	return r
}

// Addr is the relay's own host:port.
func (r *Relay) Addr() string { return r.listener.Addr().String() }

// URL is databaseURL, a postgres:// URL naming the relay's server, with its host and port the
// relay's, and every other part kept: the client connects to the relay as it would to the server.
// The relay answers an SSLRequest N, so a URL that requires TLS cannot connect through it.
func (r *Relay) URL(databaseURL string) (string, error) {
	u, err := url.Parse(databaseURL)
	if err != nil {
		// url.Parse's error quotes the URL, which carries a credential.
		return "", errors.New("pgrelay: the database URL does not parse")
	}
	if r.capture != nil {
		cfg, err := CaptureConfig(databaseURL, r.capture.database)
		if err != nil {
			return "", err
		}
		if net.JoinHostPort(cfg.Host, portString(cfg.Port)) != r.server {
			return "", fmt.Errorf("pgrelay: the database URL names another server than the relay's %s", r.server)
		}
	} else if u.Host != r.server {
		return "", fmt.Errorf("pgrelay: the database URL names another server than the relay's %s", r.server)
	}
	u.Host = r.Addr()
	return u.String(), nil
}

// Arm arms a cut of kind on the connection whose backend is pid, and answers the channel the cut
// is reported on once it happens. It fails when no open connection of the relay has that backend,
// or when one cut is already armed on it.
func (r *Relay) Arm(pid uint32, kind CutKind) (<-chan Cut, error) {
	return r.ArmAfterCommits(pid, kind, 0)
}

// ArmAfterCommits forwards commits whole before activating the one-response
// fault, counting CommandComplete COMMIT and its ReadyForQuery, not parsing SQL.
// A test can arm during a held transaction and skip a known number of commits.
func (r *Relay) ArmAfterCommits(pid uint32, kind CutKind, commits int) (<-chan Cut, error) {
	return r.arm(pid, kind, commits, nil)
}

// ArmOnStatement requires StartCapture and selects the first statement matched
// on this backend's client Parse/Query frames, before forwarding them. Cached
// statements are also matched on Execute. Only the selected execution activates
// the cut. With NextDataRows, earlier and later executions keep their rows, even
// in a pipeline.
// match runs under the relay mutex and must not call back into the relay.
func (r *Relay) ArmOnStatement(pid uint32, kind CutKind, match func(string) bool) (<-chan Cut, error) {
	if r.capture == nil {
		return nil, fmt.Errorf("pgrelay: statement cuts require StartCapture")
	}
	if match == nil {
		return nil, fmt.Errorf("pgrelay: statement cut requires a matcher")
	}
	return r.arm(pid, kind, 0, match)
}

func (r *Relay) arm(pid uint32, kind CutKind, commits int, match func(string) bool) (<-chan Cut, error) {
	if kind != CommitAnswer && kind != NextAnswer && kind != NextDataRows {
		return nil, fmt.Errorf("pgrelay: no cut %q", kind)
	}
	if commits < 0 {
		return nil, fmt.Errorf("pgrelay: negative commit count")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for c := range r.conns {
		if c.pid != pid {
			continue
		}
		if c.armed != "" {
			return nil, fmt.Errorf("pgrelay: backend %d already has a %s cut armed", pid, c.armed)
		}
		c.armed, c.cut, c.commits = kind, make(chan Cut, 1), commits
		c.matchStatement = match
		return c.cut, nil
	}
	return nil, fmt.Errorf("pgrelay: no open connection of the relay has backend %d", pid)
}

// DataRows is every DataRow the relay has seen, in the order it read them.
func (r *Relay) DataRows() []DataRow {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]DataRow(nil), r.rows...)
}

func (r *Relay) close() {
	r.mu.Lock()
	r.done = true
	conns := make([]*relayConn, 0, len(r.conns))
	for c := range r.conns {
		conns = append(conns, c)
	}
	r.mu.Unlock()
	_ = r.listener.Close()
	for _, c := range conns {
		c.closeBoth()
	}
	r.wg.Wait()
}

func (r *Relay) accept() {
	defer r.wg.Done()
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		c := &relayConn{client: client}
		r.mu.Lock()
		if r.done {
			r.mu.Unlock()
			_ = client.Close()
			return
		}
		if r.capture != nil {
			r.capture.nextConnection++
			c.ledger = newConnectionLedger(r.capture.nextConnection)
		}
		r.conns[c] = struct{}{}
		r.mu.Unlock()
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			r.serve(c)
		}()
	}
}

// serve answers the client's first packets until its startup packet, opens the server connection,
// and forwards both ways until either side ends.
func (r *Relay) serve(c *relayConn) {
	client := c.client
	defer func() {
		r.mu.Lock()
		if r.capture != nil {
			r.capture.disconnected(c)
		}
		delete(r.conns, c)
		r.mu.Unlock()
		c.closeBoth()
	}()
	in := bufio.NewReader(client)
	var startup []byte
	for {
		packet, code, err := readStartupPacket(in)
		if err != nil {
			_ = client.Close()
			return
		}
		if code == sslRequestCode || code == gssEncRequestCode {
			if r.capture != nil {
				r.recordCaptureIssue(c, "encryption request rejected")
				return
			}
			if _, err := client.Write([]byte{'N'}); err != nil {
				_ = client.Close()
				return
			}
			continue
		}
		startup = packet
		break
	}
	server, err := net.Dial("tcp", r.server)
	if err != nil {
		_ = client.Close()
		return
	}
	r.mu.Lock()
	if r.done {
		r.mu.Unlock()
		_ = server.Close()
		return
	}
	c.server = server
	// Protocol 3.2 permits a 4..256-byte secret after the request code and PID.
	// Record only the PID, without decoding or retaining the secret.
	if r.capture != nil && len(startup) >= 16 && len(startup) <= 268 && binary.BigEndian.Uint32(startup[4:8]) == cancelRequestCode {
		r.capture.cancel(c, binary.BigEndian.Uint32(startup[8:12]))
	}
	r.mu.Unlock()
	if _, err := server.Write(startup); err != nil {
		return
	}
	// The client's bytes go on as they come. A CancelRequest's connection carries that one
	// packet, and the server closes it.
	go func() {
		if r.capture == nil {
			_, _ = io.Copy(server, in)
		} else {
			r.forwardCapturedClient(c, in)
		}
		if half, ok := server.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		}
	}()
	r.forwardServer(c)
}

// readStartupPacket reads one length-prefixed packet a connection starts with and answers it
// whole and its request code (or protocol version).
func readStartupPacket(in *bufio.Reader) ([]byte, uint32, error) {
	var head [8]byte
	if _, err := io.ReadFull(in, head[:]); err != nil {
		return nil, 0, err
	}
	length := binary.BigEndian.Uint32(head[:4])
	if length < 8 || length > maxStartupPacket {
		return nil, 0, fmt.Errorf("pgrelay: a startup packet of %d bytes", length)
	}
	packet := make([]byte, length)
	copy(packet, head[:])
	if _, err := io.ReadFull(in, packet[8:]); err != nil {
		return nil, 0, err
	}
	return packet, binary.BigEndian.Uint32(head[4:]), nil
}

// forwardServer reads the server's messages and writes each to the client, recording the backend
// and each DataRow, until the server ends, the client goes or an armed cut closes both.
func (r *Relay) forwardServer(c *relayConn) {
	in := bufio.NewReaderSize(c.server, 64<<10)
	out := bufio.NewWriterSize(c.client, 64<<10)
	var header [5]byte
	var dropped int64
	dropping := false
	suppressingRows := false
	for {
		if _, err := io.ReadFull(in, header[:]); err != nil {
			_ = out.Flush()
			return
		}
		kind := header[0]
		length := int64(binary.BigEndian.Uint32(header[1:]))
		if length < 4 || r.capture != nil && length > maxCaptureFrameLength {
			r.recordCaptureIssue(c, "invalid server frame length")
			return
		}
		body := length - 4
		var payload []byte
		if r.capture != nil || kind == 'K' || kind == 'C' {
			payload = make([]byte, body)
			if _, err := io.ReadFull(in, payload); err != nil {
				r.recordCaptureIssue(c, "truncated server frame")
				return
			}
		}
		r.mu.Lock()
		if kind == 'K' && len(payload) >= 4 {
			c.pid = binary.BigEndian.Uint32(payload[:4])
		}
		var responding *Execution
		if c.matchStatement != nil && len(c.ledger.queue) > 0 {
			responding = c.ledger.queue[0].execution
		}
		if r.capture != nil {
			r.capture.server(c, kind, payload)
		}
		if kind == 'D' {
			r.rows = append(r.rows, DataRow{PID: c.pid, Bytes: 1 + length})
		}
		armed, report := c.armed, c.cut
		if c.matchStatement != nil && !dropping {
			target := c.cutExecution
			if target == nil || responding != target && (kind != 'Z' || target.Ready != r.capture.seq) {
				armed = ""
			}
		}
		if c.commits > 0 {
			armed = ""
			if kind == 'C' && string(payload) == "COMMIT\x00" {
				c.commits--
				if c.commits == 0 {
					c.afterCommitReady = true
				}
			}
		}
		if c.afterCommitReady {
			armed = ""
			if kind == 'Z' {
				c.afterCommitReady = false
			}
		}
		r.mu.Unlock()
		switch armed {
		case CommitAnswer:
			if kind == 'C' && string(payload) == "COMMIT\x00" {
				dropping = true
			}
		case NextAnswer:
			dropping = true
		}
		if armed == NextDataRows && kind == 'D' {
			suppressingRows = true
		}
		if dropping || armed == NextDataRows && kind == 'D' {
			dropped += 1 + length
			if payload == nil {
				if _, err := io.CopyN(io.Discard, in, body); err != nil {
					return
				}
			}
			// The answer ends at its ReadyForQuery; both closing cuts end there.
			if kind == 'Z' {
				c.closeBoth()
				report <- Cut{PID: c.pid, Kind: armed, Dropped: dropped}
				close(report)
				return
			}
			continue
		}
		if _, err := out.Write(header[:]); err != nil {
			return
		}
		if payload != nil {
			if _, err := out.Write(payload); err != nil {
				return
			}
		} else if _, err := io.CopyN(out, in, body); err != nil {
			return
		}
		// Flush whenever the server has sent nothing more yet, so the client reads each answer
		// when the server finished it and not when a buffer fills.
		if in.Buffered() == 0 || kind == 'Z' && armed == NextDataRows && suppressingRows {
			if err := out.Flush(); err != nil {
				return
			}
		}
		if kind == 'Z' && armed == NextDataRows && suppressingRows {
			r.mu.Lock()
			c.armed, c.cut = "", nil
			c.matchStatement, c.cutStatement, c.cutExecution = nil, nil, nil
			r.mu.Unlock()
			report <- Cut{PID: c.pid, Kind: armed, Dropped: dropped}
			close(report)
			dropped = 0
			suppressingRows = false
		}
	}
}

func (c *relayConn) closeBoth() {
	_ = c.client.Close()
	if c.server != nil {
		_ = c.server.Close()
	}
}

// Package pgrelay is a PostgreSQL wire relay a test puts between a broker binary and its database:
// it forwards the real protocol, byte for byte, and can be armed to lose an answer the way a network
// loses one, so a test can drive the broker through a COMMIT whose answer never came back, and
// through a read whose answer never came back, without a hook inside the broker.
//
// It reads the framing of every message both ways (a type byte and a length) and the payloads of a
// few. From the server: BackendKeyData, for the backend process id that names each connection, so a
// test that found a backend in pg_stat_activity (behind a lock it holds, for instance) can arm a cut
// on that one connection; CommandComplete, for its tag; ErrorResponse, for its SQLSTATE;
// ReadyForQuery, for the transaction status; and DataRow, whose whole length it records. From the
// client: Query, Parse, Bind, Execute, Close and Sync, so that it can name the statement each answer
// belongs to (the Query's text, or the text of the Parse an Execute's portal was bound from) and
// when the client sent it. It records the statement text only, never a Bind's parameter values, and
// it parses no SQL. A CancelRequest packet is recorded with the backend it names and forwarded.
//
// A test reads what the relay saw (Statements, Transactions, Connections, Cancels, DataRows,
// HeldAnswers) and can steer one statement's answer (Steer): hold the statement at the relay, hold
// its answer at its first DataRow over heldAnswerRowBytes, answer it with an error of its own,
// rewrite its answer's messages, or lose its client in one of three ways. Each is the way a
// network or a server can behave, so the broker under test runs unchanged.
//
// The client's first packets are answered by the relay itself only where a relay that reads the
// framing must: an SSLRequest or a GSSENCRequest is answered N (no encryption), so the client goes
// on in the clear.
//
// StartCapture is explicitly opt-in: it captures the SQL protocol and rejects encryption startup
// requests instead of answering N. Its client messages feed the capture ledger rather than the
// statement record and Steer hooks, which the paragraphs above describe for Start.
//
// A test-support package: only tests import it.
package pgrelay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
)

// The request codes of a connection's first packet (PostgreSQL's protocol documentation, "Message
// Formats"). Start answers the two that ask for encryption itself and StartCapture rejects them;
// the relay records a CancelRequest and forwards every other first packet, a StartupMessage or a
// CancelRequest, to the server as it came.
const (
	sslRequestCode    = 80877103
	gssEncRequestCode = 80877104
	cancelRequestCode = 80877102
)

// maxStartupPacket bounds the first packet a client sends, as the server bounds it
// (MAX_STARTUP_PACKET_LENGTH, 10000 bytes).
const maxStartupPacket = 10000

// FaultCode is the SQLSTATE of the error a Fault answers when it names none: class 58, an error
// outside PostgreSQL, subclass R01, which no PostgreSQL release defines, so a test can tell the
// relay's error from every error the server sends.
const FaultCode = "58R01"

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

// Action names what a Steer hook did to a statement.
type Action string

const (
	// ActionHold is a Steering with Hold or HoldAnswer: Hold kept the statement at the relay until
	// its hold was released; HoldAnswer holds its answer only at a DataRow over
	// heldAnswerRowBytes, so a statement whose answer has none is never held (HeldAnswers lists
	// the holds that happened).
	ActionHold Action = "hold"
	// ActionFail answered the statement with the relay's own ErrorResponse (Fault).
	ActionFail Action = "fail"
	// ActionRewrite passed the statement's answer through the hook's Rewrite.
	ActionRewrite Action = "rewrite"
	// ActionLoseAfter forwarded the statement and then closed both sockets.
	ActionLoseAfter Action = "lose-after"
	// ActionLoseBefore closed both sockets instead of forwarding the statement.
	ActionLoseBefore Action = "lose-before"
	// ActionLoseSilently closed the client's socket alone and left the server's open and silent.
	ActionLoseSilently Action = "lose-silently"
)

// Statement is one statement a client ran through the relay: a simple Query, or an Execute of a
// portal. Its SQL is the Query's text or the text of the Parse the portal was bound from; the
// relay never records a parameter's value.
type Statement struct {
	// Conn is the serial of the relay connection it ran on, from 1 in the order the relay
	// accepted them, and PID the backend the server named on that connection (0 before it had).
	Conn int
	PID  uint32
	// Ordinal is its place among its connection's statements, from 0.
	Ordinal int
	SQL     string
	// Start is when its Query or Execute reached the relay, End when its answer ended (an
	// Execute's CommandComplete, EmptyQueryResponse, PortalSuspended or ErrorResponse, a Query's
	// last CommandComplete or ErrorResponse), zero when no end ever came, and Ready when the
	// ReadyForQuery after it arrived, zero when none did.
	Start, End, Ready time.Time
	// Tag is its CommandComplete tag without the terminating NUL (a Query's last), "" for none.
	Tag string
	// Code is the SQLSTATE of the ErrorResponse that ended it, "" for none.
	Code string
	// Rows counts the DataRows of its answer, MaxRow is the largest one's whole length on the
	// wire, type byte and length word included, and Bytes is the sum of those whole lengths.
	Rows   int
	MaxRow int64
	Bytes  int64
	// Formats are the result-format codes the portal's Bind asked for; nil for a simple Query,
	// whose results are text.
	Formats []int16
	// Status is the transaction status of the ReadyForQuery that followed it: 'I', 'T' or 'E', as
	// the server sent it; 0 when none arrived.
	Status byte
	// Steered is what a Steer hook did to it, "" for nothing.
	Steered Action
	// Heads holds the first bytes of each DataRow's payload, at most KeepRowHeads' count, in order,
	// once a test has asked for them.
	Heads [][]byte
}

// Transaction is one explicit transaction on one connection: the statements from the one after
// which the server reported a transaction open (status T or E) to the one after which it reported
// it closed (status I), both included.
type Transaction struct {
	Conn int
	PID  uint32
	// Begin is its first statement's Start. End is the Ready of the statement that closed it, zero
	// while it is open or when its connection was lost before it closed.
	Begin, End time.Time
	Statements []Statement
}

// Connection is one connection the relay accepted.
type Connection struct {
	Serial int
	PID    uint32
	// Opened is when the relay accepted it and Closed when both its sockets were closed, zero
	// while it is open.
	Opened, Closed time.Time
	// Cancel is set when the connection carried a CancelRequest rather than a session.
	Cancel bool
}

// CancelRequest is one cancel request a client sent through the relay: the backend it named and
// when it reached the relay.
type CancelRequest struct {
	PID               uint32
	At                time.Time
	Forwarded, Closed time.Time
}

// SocketObservation records effective Linux socket buffers, negotiated MSS and queued receive
// bytes. It contains no packet data or cancellation secret.
type SocketObservation struct{ ReceiveBuffer, SendBuffer, MSS, Queued int }

// heldAnswerRowBytes is the body size a DataRow must pass for HoldAnswer to hold the answer there.
const heldAnswerRowBytes = 64 << 10

// AnswerHold is one answer HoldAnswer held: the statement's connection, backend and ordinal, the
// rows of its answer forwarded before the held DataRow, that row's encoded bytes, when the hold
// began, and the relay's server socket then (Socket, or SocketError when it could not be read)
// with the bytes the relay had read from it but not yet forwarded (Buffered).
type AnswerHold struct {
	Conn                int
	PID                 uint32
	Ordinal, RowsBefore int
	RowBytes            int64
	At                  time.Time
	Socket              SocketObservation
	Buffered            int
	SocketError         bool
}

// StatementStart is what a Steer hook is shown of a statement as it reaches the relay, before the
// relay forwards it.
type StatementStart struct {
	Conn    int
	PID     uint32
	SQL     string
	Ordinal int
	// Status is the connection's transaction status before it, as the server's last
	// ReadyForQuery reported it ('I' before the first one).
	Status byte
}

// Loss is how a steered statement loses its client.
type Loss uint8

const (
	// LoseAfterSend forwards the statement and closes both sockets once the first message of its
	// answer arrives: the backend loses its client while it runs the statement, and its next write
	// to the socket fails.
	LoseAfterSend Loss = iota + 1
	// LoseBeforeSend closes both sockets instead of forwarding the statement: a backend idle in its
	// transaction reads the end of its client's stream.
	LoseBeforeSend
	// LoseSilently forwards nothing more either way and closes only the client's socket: the
	// backend keeps a socket whose peer never closed, as when a client's host is lost.
	LoseSilently
)

// Fault is the error a steered statement is answered with: the relay forwards the first Rows
// DataRows of its answer, drops the rest of that answer, sends an ErrorResponse of severity ERROR
// with Code (FaultCode when empty) and Message in place of its end, and reports the transaction
// failed (status E) in the ReadyForQuery after it where the server reported it open (T). The
// connection stays usable: the client's ROLLBACK reaches the server, which ends the transaction the
// statement in fact ran in.
type Fault struct {
	Rows    int
	Code    string
	Message string
}

// Steering is what a Steer hook asks of one statement. The zero Steering asks nothing.
type Steering struct {
	// Hold, when not nil, keeps the statement, and every byte its client sends after it, from the
	// server until the channel is closed or the relay stops.
	Hold <-chan struct{}
	// HoldAnswer, when not nil, holds the statement's answer at its first DataRow whose body is over
	// heldAnswerRowBytes, before the relay reads that row's body, until the channel closes or the
	// relay stops; an answer with no such row is not held. Unlike Hold, the statement has reached
	// the backend and can be observed executing or blocked in ClientWrite.
	HoldAnswer <-chan struct{}
	// Fail, when not nil, answers the statement with the relay's error.
	Fail *Fault
	// Rewrite, when not nil and Fail is nil, is called with each message of the statement's
	// answer before its ReadyForQuery (RowDescription, DataRow, CommandComplete, ErrorResponse and
	// the like) and forwards what it returns, or nothing when drop is true. The payload is the
	// relay's own copy.
	Rewrite func(kind byte, payload []byte) (newKind byte, newPayload []byte, drop bool)
	// Lose, when not zero, loses the statement's client.
	Lose Loss
}

// IsZero reports whether s asks for no steering.
func (s Steering) IsZero() bool {
	return s.Hold == nil && s.HoldAnswer == nil && s.Fail == nil && s.Rewrite == nil && s.Lose == 0
}

func (s Steering) action() Action {
	switch {
	case s.Lose == LoseBeforeSend:
		return ActionLoseBefore
	case s.Lose == LoseSilently:
		return ActionLoseSilently
	case s.Lose == LoseAfterSend:
		return ActionLoseAfter
	case s.Fail != nil:
		return ActionFail
	case s.Rewrite != nil:
		return ActionRewrite
	case s.Hold != nil || s.HoldAnswer != nil:
		return ActionHold
	}
	return ""
}

// Relay is one relay: a listener on loopback that forwards each connection it accepts to the
// server, and the record of what it saw.
type Relay struct {
	server   string
	dial     string
	bounded  bool
	held     []AnswerHold
	listener net.Listener
	stopped  chan struct{}
	stopOnce sync.Once

	mu         sync.Mutex
	conns      map[*relayConn]struct{}
	serial     int
	rows       []DataRow
	statements []*Statement
	records    []*Connection
	cancels    []CancelRequest
	hooks      []*hook
	heads      int
	done       bool
	capture    *captureLedger
	wg         sync.WaitGroup
}

type hook struct {
	fn func(StatementStart) Steering
}

// relayConn is one client connection and the server connection it is forwarded to.
type relayConn struct {
	client, server net.Conn
	record         *Connection
	// pid is the backend the server named in BackendKeyData, 0 until it has, and secret its whole
	// cancel key: 4 bytes under protocol 3.0, longer under 3.2.
	pid         uint32
	secret      []byte
	cancelIndex int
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

	// The statement record, guarded by the relay's mu: the statements and portals the client
	// prepared and bound, the answers it waits for in order, the last transaction status, and
	// whether a lost client left the server's socket open and silent; lastFaulted is set when a
	// Fault answered a statement since the last ReadyForQuery, whose status it then reports failed.
	prepared    map[string]string
	portals     map[string]portal
	pending     []*entry
	status      byte
	ordinal     int
	silent      bool
	lastFaulted bool
}

type portal struct {
	sql     string
	formats []int16
}

// entry is one answer the client waits for: an Execute's, a simple Query's (which ends at its
// ReadyForQuery) or a Sync's ReadyForQuery.
type entry struct {
	kind  byte
	stmt  *Statement
	steer Steering
	// done is set when an Execute's answer ended; a Query is done at its ReadyForQuery.
	done bool
	// forwarded counts the DataRows a Fault let through; faulted is set once its error was sent.
	forwarded  int
	faulted    bool
	answerHeld bool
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
	r := &Relay{server: server, dial: server, listener: listener, conns: map[*relayConn]struct{}{}, stopped: make(chan struct{}), capture: capture}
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

// KeepRowHeads makes the relay keep the first n bytes of each later DataRow's payload in its
// statement's Heads: the column count and the leading columns, which a test decodes for the fixed
// width fields a row starts with. n <= 0 stops it.
func (r *Relay) KeepRowHeads(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.heads = max(n, 0)
}

// Statements is every statement the relay has seen, in the order they reached it.
func (r *Relay) Statements() []Statement {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Statement, len(r.statements))
	for i, s := range r.statements {
		out[i] = s.copy()
	}
	return out
}

// Steered is every statement a Steer hook acted on, in the order they reached the relay.
func (r *Relay) Steered() []Statement {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Statement
	for _, s := range r.statements {
		if s.Steered != "" {
			out = append(out, s.copy())
		}
	}
	return out
}

func (s *Statement) copy() Statement {
	c := *s
	c.Formats = append([]int16(nil), s.Formats...)
	c.Heads = append([][]byte(nil), s.Heads...)
	return c
}

// Transactions is every explicit transaction the relay has seen, connection by connection in the
// order of each connection's first statement, each connection's in order. A statement the server
// answered with status I and that opened no transaction is in none.
func (r *Relay) Transactions() []Transaction {
	statements := r.Statements()
	byConn := map[int][]Statement{}
	var order []int
	for _, s := range statements {
		if _, seen := byConn[s.Conn]; !seen {
			order = append(order, s.Conn)
		}
		byConn[s.Conn] = append(byConn[s.Conn], s)
	}
	var out []Transaction
	for _, conn := range order {
		var open *Transaction
		for _, s := range byConn[conn] {
			switch {
			case open == nil && (s.Status == 'T' || s.Status == 'E'):
				out = append(out, Transaction{Conn: s.Conn, PID: s.PID, Begin: s.Start, Statements: []Statement{s}})
				open = &out[len(out)-1]
			case open != nil:
				open.Statements = append(open.Statements, s)
				if s.Status == 'I' {
					open.End = s.Ready
					open = nil
				} else if s.Status == 0 {
					// The connection was lost before the server answered: the transaction never
					// closed on this connection, and nothing after it belongs to it.
					open = nil
				}
			}
		}
	}
	return out
}

// Connections is every connection the relay accepted, in the order it accepted them.
func (r *Relay) Connections() []Connection {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Connection, len(r.records))
	for i, c := range r.records {
		out[i] = *c
	}
	return out
}

// Cancels is every cancel request a client sent through the relay, in order.
func (r *Relay) Cancels() []CancelRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]CancelRequest(nil), r.cancels...)
}

// RouteDirect bypasses a published-port proxy for later connections. address must be the real
// PostgreSQL service container's IP:port. On Linux each later connection's server socket is
// bounded before connect (projectionSocketControl); off Linux the bound cannot be set, so every
// later connection's dial fails and the relay closes its client.
func (r *Relay) RouteDirect(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil || net.ParseIP(host) == nil {
		return errors.New("pgrelay: direct route needs an IP:port")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.conns) != 0 {
		return errors.New("pgrelay: set the direct route before opening connections")
	}
	r.dial, r.bounded = address, true
	return nil
}

// HeldAnswers is every answer a HoldAnswer held, in the order the holds began.
func (r *Relay) HeldAnswers() []AnswerHold {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]AnswerHold(nil), r.held...)
}

// Cancel sends a real PostgreSQL CancelRequest for pid through this relay. Its secret comes only
// from BackendKeyData and is never returned or recorded.
func (r *Relay) Cancel(ctx context.Context, pid uint32) error {
	r.mu.Lock()
	var secret []byte
	found := false
	for c := range r.conns {
		if c.pid == pid {
			secret, found = c.secret, true
			break
		}
	}
	r.mu.Unlock()
	if !found {
		return fmt.Errorf("pgrelay: backend %d has no open connection", pid)
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", r.Addr())
	if err != nil {
		return err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return err
		}
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	packet := make([]byte, 12+len(secret))
	binary.BigEndian.PutUint32(packet[:4], uint32(len(packet)))
	binary.BigEndian.PutUint32(packet[4:8], cancelRequestCode)
	binary.BigEndian.PutUint32(packet[8:12], pid)
	copy(packet[12:], secret)
	if _, err := conn.Write(packet); err != nil {
		return err
	}
	var one [1]byte
	_, err = conn.Read(one[:])
	if err == io.EOF {
		return nil
	}
	if err == nil {
		return errors.New("pgrelay: cancel request received an unexpected answer")
	}
	return err
}

// Steer installs fn, which the relay calls for every simple Query and every Execute a client
// sends, before forwarding it, on that connection's own goroutine and outside the relay's lock. A
// statement takes the first Steering that is not zero among the hooks installed, oldest first.
// stop removes fn; a statement already steered keeps its Steering.
func (r *Relay) Steer(fn func(StatementStart) Steering) (stop func()) {
	h := &hook{fn: fn}
	r.mu.Lock()
	r.hooks = append(r.hooks, h)
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		for i, other := range r.hooks {
			if other == h {
				r.hooks = append(r.hooks[:i:i], r.hooks[i+1:]...)
				return
			}
		}
	}
}

func (r *Relay) close() {
	r.stopOnce.Do(func() { close(r.stopped) })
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
		r.mu.Lock()
		if r.done {
			r.mu.Unlock()
			_ = client.Close()
			return
		}
		r.serial++
		record := &Connection{Serial: r.serial, Opened: time.Now()}
		c := &relayConn{client: client, record: record, prepared: map[string]string{}, portals: map[string]portal{}, status: 'I'}
		r.records = append(r.records, record)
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
		c.record.Closed = time.Now()
		if c.record.Cancel && c.cancelIndex < len(r.cancels) {
			r.cancels[c.cancelIndex].Closed = time.Now()
		}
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
		if code == cancelRequestCode && len(packet) >= 12 {
			r.mu.Lock()
			c.record.Cancel = true
			c.cancelIndex = len(r.cancels)
			r.cancels = append(r.cancels, CancelRequest{PID: binary.BigEndian.Uint32(packet[8:12]), At: time.Now()})
			r.mu.Unlock()
		}
		startup = packet
		break
	}
	r.mu.Lock()
	address, bounded := r.dial, r.bounded
	r.mu.Unlock()
	dialer := net.Dialer{}
	if bounded {
		dialer.Control = projectionSocketControl
	}
	server, err := dialer.Dial("tcp", address)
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
	r.mu.Lock()
	if c.record.Cancel && c.cancelIndex < len(r.cancels) {
		r.cancels[c.cancelIndex].Forwarded = time.Now()
	}
	r.mu.Unlock()
	// The client's messages go on as they come, each read for the statement record, or for the
	// capture ledger under StartCapture. A CancelRequest's connection carries that one packet, and
	// the server closes it. close waits for this goroutine as for the connection's own.
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		if r.capture != nil {
			r.forwardCapturedClient(c, in)
		} else {
			r.forwardClient(c, in, server)
		}
		r.mu.Lock()
		silent := c.silent
		r.mu.Unlock()
		if !silent {
			if half, ok := server.(interface{ CloseWrite() error }); ok {
				_ = half.CloseWrite()
			}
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

// forwardClient reads the client's messages after its startup packet and writes each to the
// server, recording each statement and the answers it waits for, and applying a Steer hook's
// hold or loss, until the client ends, the server goes or a loss ends both.
func (r *Relay) forwardClient(c *relayConn, in *bufio.Reader, server net.Conn) {
	out := bufio.NewWriterSize(server, 64<<10)
	var header [5]byte
	for {
		if _, err := io.ReadFull(in, header[:]); err != nil {
			_ = out.Flush()
			return
		}
		kind := header[0]
		length := int64(binary.BigEndian.Uint32(header[1:]))
		if length < 4 {
			return
		}
		body := length - 4
		switch kind {
		case 'Q', 'P', 'B', 'E', 'C', 'S':
			payload := make([]byte, body)
			if _, err := io.ReadFull(in, payload); err != nil {
				return
			}
			steer := r.clientMessage(c, kind, payload)
			if steer.HoldAnswer != nil {
				// Bound only this test relay's receive window. Otherwise host TCP autotuning can
				// accept an entire bounded FETCH before a held read creates real backpressure.
				if tcp, ok := server.(*net.TCPConn); ok {
					if err := tcp.SetReadBuffer(32 << 10); err != nil {
						c.closeBoth()
						return
					}
				}
			}
			switch steer.Lose {
			case LoseBeforeSend:
				_ = out.Flush()
				c.closeBoth()
				return
			case LoseSilently:
				_ = out.Flush()
				_ = c.client.Close()
				return
			}
			if steer.Hold != nil {
				if err := out.Flush(); err != nil {
					return
				}
				// The statement reaches the server only now; its Start keeps when it reached the
				// relay, which is what a measure of the hold needs.
				select {
				case <-steer.Hold:
				case <-r.stopped:
					return
				}
			}
			if _, err := out.Write(header[:]); err != nil {
				return
			}
			if _, err := out.Write(payload); err != nil {
				return
			}
		default:
			if _, err := out.Write(header[:]); err != nil {
				return
			}
			if _, err := io.CopyN(out, in, body); err != nil {
				return
			}
		}
		if in.Buffered() == 0 {
			if err := out.Flush(); err != nil {
				return
			}
		}
	}
}

// clientMessage records one client message the statement record reads, and answers the Steering
// of the statement it starts: the zero Steering for a message that starts none.
func (r *Relay) clientMessage(c *relayConn, kind byte, payload []byte) Steering {
	arrived := time.Now()
	r.mu.Lock()
	switch kind {
	case 'P':
		if name, rest, ok := cstring(payload); ok {
			if query, _, ok := cstring(rest); ok {
				c.prepared[name] = query
			}
		}
		r.mu.Unlock()
		return Steering{}
	case 'B':
		if portalName, rest, ok := cstring(payload); ok {
			if statementName, rest, ok := cstring(rest); ok {
				formats, _ := bindResultFormats(rest)
				c.portals[portalName] = portal{sql: c.prepared[statementName], formats: formats}
			}
		}
		r.mu.Unlock()
		return Steering{}
	case 'C':
		if len(payload) > 0 {
			if name, _, ok := cstring(payload[1:]); ok {
				if payload[0] == 'S' {
					delete(c.prepared, name)
				} else {
					delete(c.portals, name)
				}
			}
		}
		r.mu.Unlock()
		return Steering{}
	case 'S':
		c.pending = append(c.pending, &entry{kind: 'S'})
		r.mu.Unlock()
		return Steering{}
	}
	// A Query or an Execute: a statement.
	var sql string
	var formats []int16
	if kind == 'Q' {
		sql, _, _ = cstring(payload)
	} else {
		name, _, _ := cstring(payload)
		bound := c.portals[name]
		sql, formats = bound.sql, bound.formats
	}
	start := StatementStart{Conn: c.record.Serial, PID: c.pid, SQL: sql, Ordinal: c.ordinal, Status: c.status}
	c.ordinal++
	hooks := append([]*hook(nil), r.hooks...)
	r.mu.Unlock()
	var steer Steering
	for _, h := range hooks {
		if s := h.fn(start); !s.IsZero() {
			steer = s
			break
		}
	}
	stmt := &Statement{Conn: start.Conn, PID: start.PID, Ordinal: start.Ordinal, SQL: sql, Start: arrived, Formats: formats, Steered: steer.action()}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, stmt)
	switch steer.Lose {
	case LoseBeforeSend:
	case LoseSilently:
		c.silent = true
	default:
		c.pending = append(c.pending, &entry{kind: kind, stmt: stmt, steer: steer})
	}
	return steer
}

// cstring splits a NUL-terminated string off the front of b.
func cstring(b []byte) (string, []byte, bool) {
	i := bytes.IndexByte(b, 0)
	if i < 0 {
		return "", nil, false
	}
	return string(b[:i]), b[i+1:], true
}

// bindResultFormats reads the result-format codes at the end of a Bind's payload, past its
// parameter formats and values, which it skips without keeping.
func bindResultFormats(b []byte) ([]int16, bool) {
	read16 := func() (int, bool) {
		if len(b) < 2 {
			return 0, false
		}
		v := int(int16(binary.BigEndian.Uint16(b)))
		b = b[2:]
		return v, true
	}
	n, ok := read16()
	if !ok || n < 0 || len(b) < 2*n {
		return nil, false
	}
	b = b[2*n:]
	params, ok := read16()
	if !ok || params < 0 {
		return nil, false
	}
	for range params {
		if len(b) < 4 {
			return nil, false
		}
		size := int32(binary.BigEndian.Uint32(b))
		b = b[4:]
		if size > 0 {
			if int64(len(b)) < int64(size) {
				return nil, false
			}
			b = b[size:]
		}
	}
	results, ok := read16()
	if !ok || results < 0 || len(b) < 2*results {
		return nil, false
	}
	formats := make([]int16, results)
	for i := range formats {
		formats[i] = int16(binary.BigEndian.Uint16(b[2*i:]))
	}
	return formats, true
}

// answerKinds are the server's messages that belong to the answer of the statement the client
// waits on: what a Rewrite sees and a Fault replaces.
func answerKind(kind byte) bool {
	switch kind {
	case 'T', 'D', 'C', 'I', 's', 'E', 'G', 'H', 'W', 'd', 'c':
		return true
	}
	return false
}

// current is the statement entry the server's next answer message belongs to, nil for none.
func (c *relayConn) current() *entry {
	for _, e := range c.pending {
		if e.kind == 'S' {
			return nil
		}
		if !e.done {
			return e
		}
	}
	return nil
}

// forwardServer reads the server's messages and writes each to the client, recording the backend,
// each statement's answer and each DataRow, and applying an armed cut or a Steer hook's answer,
// until the server ends, the client goes or a cut closes both.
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
		r.mu.Lock()
		silent := c.silent
		var cur *entry
		if answerKind(kind) {
			cur = c.current()
		}
		heads := r.heads
		r.mu.Unlock()
		if silent {
			// A client lost without a close: the server's socket stays open, and what it sends
			// reaches no one.
			if _, err := io.CopyN(io.Discard, in, body); err != nil {
				return
			}
			continue
		}
		var steer Steering
		if cur != nil {
			steer = cur.steer
		}
		if kind == 'D' && body > heldAnswerRowBytes && steer.HoldAnswer != nil && !cur.answerHeld {
			cur.answerHeld = true
			if err := out.Flush(); err != nil {
				return
			}
			socket, socketErr := projectionSocketObservation(c.server)
			r.mu.Lock()
			r.held = append(r.held, AnswerHold{Conn: cur.stmt.Conn, PID: c.pid, Ordinal: cur.stmt.Ordinal, RowsBefore: cur.stmt.Rows, RowBytes: 1 + length, At: time.Now(), Socket: socket, Buffered: in.Buffered(), SocketError: socketErr != nil})
			r.mu.Unlock()
			select {
			case <-steer.HoldAnswer:
			case <-r.stopped:
				return
			}
		}
		var payload []byte
		if r.capture != nil || kind == 'K' || kind == 'C' || kind == 'E' || kind == 'Z' || cur != nil && (steer.Rewrite != nil || steer.Fail != nil) {
			payload = make([]byte, body)
			if _, err := io.ReadFull(in, payload); err != nil {
				r.recordCaptureIssue(c, "truncated server frame")
				return
			}
		}
		var head []byte
		if kind == 'D' && heads > 0 && cur != nil {
			if payload != nil {
				head = append([]byte(nil), payload[:min(int64(heads), body)]...)
			} else {
				head = make([]byte, min(int64(heads), body))
				if _, err := io.ReadFull(in, head); err != nil {
					return
				}
			}
		}
		now := time.Now()
		r.mu.Lock()
		if kind == 'K' && len(payload) >= 8 {
			c.pid = binary.BigEndian.Uint32(payload[:4])
			if r.capture == nil {
				c.secret = append([]byte(nil), payload[4:]...)
			}
			c.record.PID = c.pid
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
		r.answer(c, cur, kind, payload, head, length, now)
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
		if cur != nil && cur.steer.Lose == LoseAfterSend {
			// The backend is running the statement: its client goes now, with the answer unread,
			// so the backend's next write to the socket fails.
			c.closeBoth()
			return
		}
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
			if err := discardRest(in, payload, head, body); err != nil {
				return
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
		forward, err := r.steerMessage(c, cur, kind, payload, out)
		if err != nil {
			return
		}
		if !forward {
			if err := discardRest(in, payload, head, body); err != nil {
				return
			}
		} else if err := writeMessage(out, in, kind, header, payload, head, body); err != nil {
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

// discardRest drops what is left of a message the relay does not forward.
func discardRest(in *bufio.Reader, payload, head []byte, body int64) error {
	if payload != nil {
		return nil
	}
	_, err := io.CopyN(io.Discard, in, body-int64(len(head)))
	return err
}

// writeMessage writes one message the relay forwards: its payload when the relay read it whole,
// otherwise the head it read and the rest copied from in.
func writeMessage(out *bufio.Writer, in *bufio.Reader, kind byte, header [5]byte, payload, head []byte, body int64) error {
	if payload != nil {
		binary.BigEndian.PutUint32(header[1:], uint32(len(payload)+4))
		header[0] = kind
		if _, err := out.Write(header[:]); err != nil {
			return err
		}
		_, err := out.Write(payload)
		return err
	}
	if _, err := out.Write(header[:]); err != nil {
		return err
	}
	if _, err := out.Write(head); err != nil {
		return err
	}
	_, err := io.CopyN(out, in, body-int64(len(head)))
	return err
}

// answer records one server message in the statement record, under the relay's lock: the
// statement it answers, and at a ReadyForQuery the entries it settles.
func (r *Relay) answer(c *relayConn, cur *entry, kind byte, payload, head []byte, length int64, now time.Time) {
	if cur != nil {
		s := cur.stmt
		switch kind {
		case 'D':
			s.Rows++
			s.MaxRow = max(s.MaxRow, 1+length)
			s.Bytes += 1 + length
			if head != nil {
				s.Heads = append(s.Heads, head)
			}
		case 'C':
			s.Tag = string(bytes.TrimRight(payload, "\x00"))
			s.End = now
			if cur.kind == 'E' {
				cur.done = true
			}
		case 'I', 's':
			s.End = now
			if cur.kind == 'E' {
				cur.done = true
			}
		case 'E':
			s.Code = errorField(payload, 'C')
			s.End = now
			if cur.kind == 'E' {
				cur.done = true
			}
		}
	}
	if kind != 'Z' || len(payload) < 1 {
		return
	}
	status := payload[0]
	c.status = status
	for len(c.pending) > 0 {
		e := c.pending[0]
		c.pending = c.pending[1:]
		if e.stmt != nil {
			e.stmt.Status = status
			e.stmt.Ready = now
			e.done = true
		}
		if e.kind == 'S' || e.kind == 'Q' {
			break
		}
	}
}

// steerMessage applies the Steering of the statement a server message answers, writing any message
// of the relay's own to out, and answers whether the server's message itself goes on. A Rewrite
// changes payload in place of the server's.
func (r *Relay) steerMessage(c *relayConn, cur *entry, kind byte, payload []byte, out *bufio.Writer) (bool, error) {
	if kind == 'Z' {
		r.mu.Lock()
		faulted := c.lastFaulted
		c.lastFaulted = false
		r.mu.Unlock()
		if faulted && len(payload) == 1 && payload[0] == 'T' {
			payload[0] = 'E'
		}
		return true, nil
	}
	if cur == nil {
		return true, nil
	}
	steer := cur.steer
	switch {
	case steer.Fail != nil:
		r.mu.Lock()
		forward, fault := false, false
		switch kind {
		case 'T':
			forward = true
		case 'D':
			if cur.forwarded < steer.Fail.Rows {
				cur.forwarded++
				forward = true
			}
		case 'C', 'I', 's', 'E':
			if !cur.faulted {
				cur.faulted, c.lastFaulted, fault = true, true, true
			}
		}
		code := steer.Fail.Code
		if code == "" {
			code = FaultCode
		}
		if fault {
			cur.stmt.Code = code
		}
		r.mu.Unlock()
		if fault {
			_, err := out.Write(ErrorResponse(code, steer.Fail.Message))
			return false, err
		}
		return forward, nil
	case steer.Rewrite != nil:
		newKind, newPayload, drop := steer.Rewrite(kind, payload)
		if drop {
			return false, nil
		}
		var header [5]byte
		header[0] = newKind
		binary.BigEndian.PutUint32(header[1:], uint32(len(newPayload)+4))
		if _, err := out.Write(header[:]); err != nil {
			return false, err
		}
		_, err := out.Write(newPayload)
		return false, err
	}
	return true, nil
}

// errorField reads one field of an ErrorResponse or NoticeResponse payload, "" when absent.
func errorField(payload []byte, field byte) string {
	for len(payload) > 0 && payload[0] != 0 {
		code := payload[0]
		value, rest, ok := cstring(payload[1:])
		if !ok {
			return ""
		}
		if code == field {
			return value
		}
		payload = rest
	}
	return ""
}

// ErrorResponse is a whole ErrorResponse message of severity ERROR with code and message.
func ErrorResponse(code, message string) []byte {
	var fields []byte
	for _, f := range []struct {
		code  byte
		value string
	}{{'S', "ERROR"}, {'V', "ERROR"}, {'C', code}, {'M', message}} {
		fields = append(fields, f.code)
		fields = append(append(fields, f.value...), 0)
	}
	fields = append(fields, 0)
	out := make([]byte, 5, 5+len(fields))
	out[0] = 'E'
	binary.BigEndian.PutUint32(out[1:], uint32(4+len(fields)))
	return append(out, fields...)
}

// DataRowColumns splits a DataRow's payload into its column values, nil for SQL NULL. The values
// alias payload.
func DataRowColumns(payload []byte) ([][]byte, error) {
	if len(payload) < 2 {
		return nil, errors.New("pgrelay: a DataRow without its column count")
	}
	n := int(int16(binary.BigEndian.Uint16(payload)))
	if n < 0 {
		return nil, errors.New("pgrelay: a DataRow with a negative column count")
	}
	payload = payload[2:]
	cols := make([][]byte, n)
	for i := range cols {
		if len(payload) < 4 {
			return nil, fmt.Errorf("pgrelay: a DataRow that ends before column %d", i)
		}
		size := int32(binary.BigEndian.Uint32(payload))
		payload = payload[4:]
		if size < 0 {
			continue
		}
		if int64(len(payload)) < int64(size) {
			return nil, fmt.Errorf("pgrelay: a DataRow whose column %d runs past its end", i)
		}
		cols[i] = payload[:size:size]
		payload = payload[size:]
	}
	if len(payload) != 0 {
		return nil, errors.New("pgrelay: a DataRow with bytes after its last column")
	}
	return cols, nil
}

// EncodeDataRow is the payload of a DataRow holding cols, nil for SQL NULL.
func EncodeDataRow(cols [][]byte) []byte {
	size := 2
	for _, col := range cols {
		size += 4 + len(col)
	}
	out := make([]byte, 2, size)
	binary.BigEndian.PutUint16(out, uint16(len(cols)))
	for _, col := range cols {
		if col == nil {
			out = binary.BigEndian.AppendUint32(out, ^uint32(0))
			continue
		}
		out = binary.BigEndian.AppendUint32(out, uint32(len(col)))
		out = append(out, col...)
	}
	return out
}

func (c *relayConn) closeBoth() {
	_ = c.client.Close()
	if c.server != nil {
		_ = c.server.Close()
	}
}

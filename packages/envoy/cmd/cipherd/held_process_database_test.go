//go:build heldreadsprocess

package main

// The test-owned proxy forwards the real PostgreSQL protocol unchanged, apart from a
// deliberately dropped notification or a released causal gate. It counts Execute, not
// Parse: pgx's prepared-statement cache must not hide repeated reads. No SQL or parameter
// bytes, passwords, BackendKeyData secrets or arbitrary server messages enter evidence.
import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/internal/cipher/requestwake"
	"github.com/sjawhar/envoy/internal/cipher/reread"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

var heldReadRelation = regexp.MustCompile(`(?i)\b(?:from|join)\s+(?:"?[a-z_][a-z_0-9]*"?\s*\.\s*)?"?requests"?\b`)
var heldSecretReadRelation = regexp.MustCompile(`(?i)\bfrom\s+"?request_secrets"?\b`)

const heldBarrierChannel = "broker_held_process_barrier"

type heldPGRead struct {
	ID              string              `json:"request_id"`
	PID             uint32              `json:"backend_pid"`
	At              time.Time           `json:"sent_at"`
	Done            time.Time           `json:"completed_at"`
	Secret          bool                `json:"secret_read"`
	Failed          bool                `json:"failed"`
	Status          *heldStatusSnapshot `json:"status_snapshot,omitempty"`
	SnapshotUnknown string              `json:"snapshot_unknown,omitempty"`
}

type heldPGCommit struct {
	PID       uint32    `json:"backend_pid"`
	Entered   time.Time `json:"before_commit"`
	Released  time.Time `json:"commit_forwarded"`
	Completed time.Time `json:"commit_completed"`
	Committed bool      `json:"committed"`
}

type heldPGWrite struct {
	PID  uint32    `json:"backend_pid"`
	At   time.Time `json:"completed_at"`
	Rows int       `json:"rows_affected"`
}

type heldPGGate struct {
	entered    chan struct{}
	release    chan struct{}
	done       chan struct{}
	once       sync.Once
	mu         sync.Mutex
	commit     heldPGCommit
	readID     string
	afterRead  bool
	claimed    bool
	disconnect bool
}

func newHeldPGGate() *heldPGGate {
	return &heldPGGate{entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
}

func (g *heldPGGate) open() { g.once.Do(func() { close(g.release) }) }

func (g *heldPGGate) snapshot() heldPGCommit {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.commit
}

func (g *heldPGGate) block(ctx context.Context, pid uint32) {
	g.mu.Lock()
	g.commit = heldPGCommit{PID: pid, Entered: time.Now()}
	g.mu.Unlock()
	close(g.entered)
	select {
	case <-g.release:
	case <-ctx.Done():
	}
	g.mu.Lock()
	g.commit.Released = time.Now()
	g.mu.Unlock()
}

type heldPGProxy struct {
	listener    net.Listener
	upstream    string
	url         string
	ctx         context.Context
	cancel      context.CancelFunc
	mu          sync.Mutex
	connections map[*heldPGConn]bool
	reads       map[string][]*heldPGRead
	gate        *heldPGGate
	sweepGate   *heldPGGate
	drop        bool
	dropped     int
	bad         bool
	zeroWrites  []heldPGWrite
	wg          sync.WaitGroup
}

// heldPGClass is what the observer reads from one statement's text. Parse classifies
// a prepared statement once; each Bind copies that immutable class beside its own
// request ID, and a simple Query classifies its own text.
type heldPGClass struct {
	read, secret, mutation, commit bool
	sweep, pendingExpiry, status   bool
}

type heldPGStatement struct {
	heldPGClass
	id              string
	readEvent       *heldPGRead
	gate            *heldPGGate
	rows            int
	resultFormats   []int16
	statusRows      int
	statusSnapshot  *heldStatusSnapshot
	snapshotUnknown string
}

type heldPGConn struct {
	proxy          *heldPGProxy
	client, server net.Conn
	mu             sync.Mutex
	pid            uint32
	listening      bool
	listenPending  bool
	changed        bool
	prepared       map[string]heldPGClass
	portals        map[string]heldPGStatement
	pending        []*heldPGStatement
}

func heldDatabaseProxy(t *testing.T, ctx context.Context, databaseURL string) *heldPGProxy {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil || parsed.Scheme != "postgres" && parsed.Scheme != "postgresql" || parsed.Hostname() == "" {
		t.Fatal("owned PostgreSQL URL is not a TCP PostgreSQL URL")
	}
	ip := net.ParseIP(parsed.Hostname())
	if ip == nil || !ip.IsLoopback() || parsed.Query().Get("sslmode") != "disable" {
		t.Fatal("held database tracing requires owned loopback PostgreSQL with sslmode=disable; it never downgrades a remote TLS connection")
	}
	port := parsed.Port()
	if port == "" {
		port = "5432"
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal("cannot bind test database observer")
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	p := &heldPGProxy{listener: listener, upstream: net.JoinHostPort(parsed.Hostname(), port), ctx: ctx, cancel: cancel,
		connections: map[*heldPGConn]bool{}, reads: map[string][]*heldPGRead{}}
	parsed.Host = listener.Addr().String()
	p.url = parsed.String()
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := (&net.Dialer{}).DialContext(ctx, "tcp", p.upstream)
			if err != nil {
				_ = client.Close()
				p.mu.Lock()
				p.bad = true
				p.mu.Unlock()
				continue
			}
			c := &heldPGConn{proxy: p, client: client, server: server, prepared: map[string]heldPGClass{}, portals: map[string]heldPGStatement{}}
			p.mu.Lock()
			p.connections[c] = true
			p.mu.Unlock()
			p.wg.Add(1)
			go func() { defer p.wg.Done(); c.run() }()
		}
	}()
	t.Cleanup(p.close)
	return p
}

func (p *heldPGProxy) close() {
	p.cancel()
	_ = p.listener.Close()
	p.mu.Lock()
	if p.gate != nil {
		p.gate.open()
	}
	if p.sweepGate != nil {
		p.sweepGate.open()
	}
	for c := range p.connections {
		_ = c.client.Close()
		_ = c.server.Close()
	}
	p.mu.Unlock()
	p.wg.Wait()
}

func (p *heldPGProxy) armCommit() *heldPGGate {
	p.mu.Lock()
	defer p.mu.Unlock()
	g := newHeldPGGate()
	p.gate = g
	return g
}

// Pause before PostgreSQL binds the real sweep's first selector: Bind starts
// its SELECT portal and fixes the snapshot, before Execute arrives. A boot
// writer can finish startup before any measured hold; other processes resume
// their unchanged sweep after the held observation.
func (p *heldPGProxy) armSweep() *heldPGGate {
	p.mu.Lock()
	defer p.mu.Unlock()
	g := newHeldPGGate()
	p.sweepGate = g
	return g
}

func (p *heldPGProxy) claimSweep() *heldPGGate {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sweepGate == nil || p.sweepGate.claimed {
		return nil
	}
	p.sweepGate.claimed = true
	return p.sweepGate
}

func (p *heldPGProxy) zeroRows() []heldPGWrite {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]heldPGWrite(nil), p.zeroWrites...)
}

func (p *heldPGProxy) zeroRowCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.zeroWrites)
}

func (p *heldPGProxy) awaitSweep(t *testing.T, ctx context.Context) {
	t.Helper()
	heldAwait(t, ctx, "this process's initial request sweep completion", func() bool {
		return p.zeroRowCount() != 0
	})
}

func (p *heldPGProxy) ready(staged bool) bool {
	return len(p.listeners()) == 1 && (staged || p.zeroRowCount() != 0)
}

func (p *heldPGProxy) awaitReady(t *testing.T, ctx context.Context, staged bool) {
	t.Helper()
	heldAwait(t, ctx, "this process's shared LISTEN and initial request sweep", func() bool {
		return p.ready(staged)
	})
}

func TestHeldReplacementReadinessRejectsPredecessorObservations(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	databaseURL := storetest.URL(t, "sslmode=disable")
	predecessor := heldDatabaseProxy(t, ctx, databaseURL)
	stack := &heldStack{ctx: ctx, databaseURL: databaseURL, processes: []*heldProcess{{proxy: predecessor}}}
	connect := func(proxy *heldPGProxy) *pgx.Conn {
		t.Helper()
		conn, err := pgx.Connect(ctx, proxy.url)
		if err != nil {
			t.Fatal("cannot connect through the readiness observer")
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	listen := "listen " + requestwake.Channel + "; listen " + reread.Channel
	sweep := func(conn *pgx.Conn) {
		t.Helper()
		heldSQL(t, ctx, conn, `update requests set state='expired' where state='pending' and pending_expires_at < $1`, time.Now())
	}
	old := connect(predecessor)
	heldSQL(t, ctx, old, listen)
	sweep(old)
	predecessor.awaitReady(t, ctx, false)

	// Keep the predecessor's real LISTEN socket and completed sweep observable.
	// The replacement must still wait for both of its own observations.
	replacement := stack.peerDatabase(t, predecessor)
	if replacement.ready(false) || replacement.ready(true) {
		t.Fatal("retained predecessor observations satisfied replacement readiness")
	}
	current := connect(replacement)
	if _, err := current.Exec(ctx, listen+"; select 1/0"); err == nil {
		t.Fatal("the deliberately refused LISTEN transaction succeeded")
	}
	if replacement.ready(true) {
		t.Fatal("an uncommitted LISTEN satisfied replacement readiness")
	}
	heldSQL(t, ctx, current, "begin; "+listen+"; rollback")
	if replacement.ready(true) {
		t.Fatal("an explicitly rolled-back LISTEN satisfied replacement readiness")
	}
	heldSQL(t, ctx, current, "begin")
	heldSQL(t, ctx, current, listen)
	if replacement.ready(true) {
		t.Fatal("a LISTEN in an open transaction satisfied replacement readiness")
	}
	heldSQL(t, ctx, current, "commit")
	if !replacement.ready(true) {
		t.Fatal("the replacement's explicitly committed LISTEN was not observed")
	}
	if replacement.ready(false) {
		t.Fatal("the replacement's LISTEN borrowed the predecessor's completed sweep")
	}
	sweep(current)
	replacement.awaitReady(t, ctx, false)
	heldSQL(t, ctx, current, "begin; "+listen+"; rollback")
	if !replacement.ready(false) {
		t.Fatal("a later rollback discarded the replacement's committed LISTEN")
	}
	if err := current.Close(ctx); err != nil {
		t.Fatal("cannot close the replacement's LISTEN connection")
	}
	testwait.Until(t, "the replacement's LISTEN socket to close", func() (int, bool) {
		count := len(replacement.listeners())
		return count, count == 0
	})
	if replacement.ready(false) || replacement.ready(true) {
		t.Fatal("a completed sweep without a current LISTEN satisfied readiness")
	}

	// A deliberately staged boot retains its supplied observer and can become
	// LISTEN-ready while its first real sweep selector is still held.
	staged := heldDatabaseProxy(t, ctx, databaseURL)
	gate := staged.armSweep()
	defer gate.open()
	staged = stack.peerDatabase(t, staged)
	boot := connect(staged)
	heldSQL(t, ctx, boot, listen)
	finished := make(chan error, 1)
	go func() {
		_, err := boot.Exec(ctx, `select id from enrollments
			where revoked_at is null and lease_expires_at <= now() and not enrollment_lease_live(lease_expires_at)`)
		finished <- err
	}()
	heldReceive(t, ctx, "the staged boot's real sweep selector", gate.entered)
	staged.awaitReady(t, ctx, true)
	if staged.ready(false) {
		t.Fatal("the staged selector was treated as a completed sweep")
	}
	gate.open()
	if err := heldReceive(t, ctx, "the released boot sweep selector", finished); err != nil {
		t.Fatal("the released boot sweep selector failed")
	}
}

func TestHeldDatabaseObserverCancelsInFlightStatement(t *testing.T) {
	t.Parallel()
	server := os.Getenv("LEGION_TEST_PG_DSN")
	if server == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for the owned PostgreSQL cancellation proof")
	}
	databaseURL := testdb.DatabaseOn(t, server, "", "broker_held_cancel", "sslmode=disable")
	ctx := testwait.Context(t)
	proxy := heldDatabaseProxy(t, ctx, databaseURL)
	connect := func(databaseURL string) *pgx.Conn {
		t.Helper()
		conn, err := pgx.Connect(ctx, databaseURL)
		if err != nil {
			t.Fatal("cannot connect to the owned cancellation fixture")
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	holder := connect(databaseURL)
	target := connect(proxy.url)
	backend := target.PgConn()
	pid := backend.PID()
	var actualPID uint32
	if err := target.QueryRow(ctx, "select pg_backend_pid()").Scan(&actualPID); err != nil || actualPID != pid {
		t.Fatal("the observer did not preserve the target's authenticated backend identity")
	}

	heldSQL(t, ctx, holder, "create table requests (id uuid primary key)")
	id := uuid.NewString()
	heldSQL(t, ctx, holder, "insert into requests (id) values ($1)", id)
	heldSQL(t, ctx, holder, "begin")
	const statement = "select id from requests where id=$1 for update"
	heldSQL(t, ctx, holder, statement, id)
	gate := proxy.armCommit()
	finished := make(chan error, 1)
	go func() {
		defer close(finished)
		_, err := target.Exec(ctx, statement, id)
		finished <- err
	}()
	t.Cleanup(func() {
		// A broken cancellation must still release the row lock and join the
		// target before its connection and owned database are torn down.
		_ = holder.Close(context.Background())
		testwait.Receive(t, "the cancellation target to stop", finished)
	})
	testwait.Until(t, "the identified request statement to wait behind its owned row lock", func() (bool, bool) {
		select {
		case <-finished:
			t.Fatal("the target statement ended before cancellation")
		default:
		}
		var waiting bool
		if err := holder.QueryRow(ctx, "select $1::integer = any(pg_blocking_pids($2::integer))",
			holder.PgConn().PID(), pid).Scan(&waiting); err != nil {
			t.Fatal("cannot identify the target backend's real lock wait")
		}
		reads := proxy.count(id)
		return waiting, waiting && len(reads) == 1 && reads[0].PID == pid && reads[0].Done.IsZero()
	})

	// pgx dials the observer again and sends the backend's private cancellation
	// key. Keep the row lock held until PostgreSQL itself reports query_canceled.
	if err := backend.CancelRequest(ctx); err != nil {
		t.Fatal("cannot send the real PostgreSQL cancellation through the observer")
	}
	err := testwait.Receive(t, "PostgreSQL to cancel the identified in-flight statement", finished)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "57014" {
		t.Fatal("the identified statement did not return PostgreSQL query_canceled")
	}
	reads := proxy.count(id)
	if len(reads) != 1 || reads[0].PID != pid || reads[0].Done.IsZero() || !reads[0].Failed {
		t.Fatal("the observer did not attribute the cancelled execution to its original backend")
	}
	proxy.mu.Lock()
	unchanged := len(proxy.reads) == 1 && len(proxy.zeroWrites) == 0 && !gate.claimed && !proxy.bad
	proxy.mu.Unlock()
	if !unchanged {
		t.Fatal("cancellation was counted as another request read or a request transition")
	}
	if err := target.QueryRow(ctx, "select pg_backend_pid()").Scan(&actualPID); err != nil || actualPID != pid {
		t.Fatal("cancellation disposed of the target backend instead of cancelling its statement")
	}
	heldSQL(t, ctx, holder, "rollback")
	var returnedID string
	if err := target.QueryRow(ctx, statement, id).Scan(&returnedID); err != nil || returnedID != id {
		t.Fatal("the cancelled connection could not execute its request statement again")
	}
	reads = proxy.count(id)
	if len(reads) != 2 || reads[1].PID != pid || reads[1].Done.IsZero() || reads[1].Failed {
		t.Fatal("cancellation changed the accounting of the next real request execution")
	}
}

func (p *heldPGProxy) armRead(id string, after bool) *heldPGGate {
	p.mu.Lock()
	defer p.mu.Unlock()
	g := newHeldPGGate()
	g.readID, g.afterRead = id, after
	p.gate = g
	return g
}

func (p *heldPGProxy) claim(id string, commit, after bool) *heldPGGate {
	p.mu.Lock()
	defer p.mu.Unlock()
	g := p.gate
	if g == nil || g.claimed || (commit && g.readID != "") || (!commit && (g.readID == "" || g.readID != id || g.afterRead != after)) {
		return nil
	}
	g.claimed = true
	return g
}

func (p *heldPGProxy) count(id string) []heldPGRead {
	p.mu.Lock()
	defer p.mu.Unlock()
	reads := make([]heldPGRead, 0, len(p.reads[id]))
	for _, read := range p.reads[id] {
		reads = append(reads, *read)
	}
	return reads
}

func (p *heldPGProxy) listeners() []uint32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	var pids []uint32
	for c := range p.connections {
		c.mu.Lock()
		if c.listening {
			pids = append(pids, c.pid)
		}
		c.mu.Unlock()
	}
	return pids
}

func (p *heldPGProxy) reconnect() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	found := 0
	for c := range p.connections {
		c.mu.Lock()
		if c.listening {
			found++
			_ = c.server.Close()
		}
		c.mu.Unlock()
	}
	return found == 1
}

func (c *heldPGConn) run() {
	defer func() {
		_ = c.client.Close()
		_ = c.server.Close()
		c.proxy.mu.Lock()
		delete(c.proxy.connections, c)
		c.proxy.mu.Unlock()
	}()
	// A length-prefixed StartupMessage or CancelRequest has no type byte.
	// Refuse SSL/GSS requests rather than downgrading an encrypted connection.
	var length [4]byte
	if _, err := io.ReadFull(c.client, length[:]); err != nil {
		return
	}
	n := int(binary.BigEndian.Uint32(length[:]))
	if n < 8 || n > 1<<20 {
		return
	}
	startup := make([]byte, n)
	copy(startup, length[:])
	if _, err := io.ReadFull(c.client, startup[4:]); err != nil {
		return
	}
	const cancelRequestCode = 80877102
	code := binary.BigEndian.Uint32(startup[4:8])
	switch code {
	case 196608: // StartupMessage, protocol 3.0.
	case cancelRequestCode:
		if n != 16 {
			return
		}
	default:
		return
	}
	if _, err := c.server.Write(startup); err != nil {
		return
	}
	if code == cancelRequestCode {
		// PostgreSQL closes this one-packet connection after handling the
		// cancellation. Relay that EOF, without parsing authentication or
		// statement frames and without retaining the private key bytes.
		_, _ = io.Copy(c.client, c.server)
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.serverFrames()
		_ = c.client.Close()
		_ = c.server.Close()
	}()
	c.clientFrames()
	_ = c.client.Close()
	_ = c.server.Close()
	<-done
}

func heldPGFrame(reader io.Reader) (byte, []byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return 0, nil, nil, err
	}
	n := int(binary.BigEndian.Uint32(header[1:]))
	if n < 4 || n > 64<<20 {
		return 0, nil, nil, errors.New("unobservable PostgreSQL frame")
	}
	raw := make([]byte, n+1)
	copy(raw, header[:])
	_, err := io.ReadFull(reader, raw[5:])
	return header[0], raw[5:], raw, err
}

func (c *heldPGConn) clientFrames() {
	// After run reads the startup packet, only this loop reads the client. Buffering
	// those reads changes no order: each frame is still forwarded on its own write,
	// after any gate it waits at.
	reader := bufio.NewReader(c.client)
	for {
		kind, payload, raw, err := heldPGFrame(reader)
		if err != nil {
			return
		}
		var statement *heldPGStatement
		sweep := false
		c.mu.Lock()
		switch kind {
		case 'P':
			var message pgproto3.Parse
			if message.Decode(payload) == nil {
				c.prepared[message.Name] = heldClassify(message.Query)
			}
		case 'B':
			var message pgproto3.Bind
			if message.Decode(payload) == nil {
				value := heldPGStatement{heldPGClass: c.prepared[message.PreparedStatement],
					resultFormats: message.ResultFormatCodes}
				if value.status {
					var valid bool
					value.id, valid = heldStatusBoundID(&message)
					if !valid {
						value.snapshotUnknown = "Status Bind does not have exactly one valid request UUID"
					}
				}
				if value.id == "" && len(message.Parameters) != 0 {
					// Preserve lenient request attribution even when strict Status
					// validation fails; that execution must not disappear from count.
					format := int16(0)
					if len(message.Parameters[0]) == 16 {
						format = 1
					}
					value.id, _ = heldPGUUID(message.Parameters[0], format)
				}
				sweep = value.sweep
				c.portals[message.DestinationPortal] = value
			}
		case 'E':
			var message pgproto3.Execute
			if message.Decode(payload) == nil {
				value := c.portals[message.Portal]
				statement = &value
			}
		case 'Q':
			var message pgproto3.Query
			if message.Decode(payload) == nil {
				value := heldPGStatement{heldPGClass: heldClassify(message.String)}
				// Simple queries have no bound UUID or Bind result-format contract.
				value.status = false
				statement = &value
				sweep = value.sweep
			}
		}
		if statement != nil {
			c.pending = append(c.pending, statement)
		}
		changed, pid := c.changed, c.pid
		c.mu.Unlock()
		if sweep {
			if gate := c.proxy.claimSweep(); gate != nil {
				gate.block(c.proxy.ctx, pid)
			}
		}
		if statement != nil {
			if statement.read || statement.secret {
				read := &heldPGRead{ID: statement.id, PID: pid, At: time.Now(), Secret: statement.secret,
					SnapshotUnknown: statement.snapshotUnknown}
				c.mu.Lock()
				statement.readEvent = read
				c.mu.Unlock()
				c.proxy.mu.Lock()
				c.proxy.reads[statement.id] = append(c.proxy.reads[statement.id], read)
				c.proxy.mu.Unlock()
				if gate := c.proxy.claim(statement.id, false, false); gate != nil {
					gate.block(c.proxy.ctx, pid)
				}
			}
			if statement.commit && changed {
				if gate := c.proxy.claim("", true, false); gate != nil {
					c.mu.Lock()
					statement.gate = gate
					c.mu.Unlock()
					if gate.disconnect {
						// Keep the real upstream transaction and its locks until release,
						// but let the judge observe a lost COMMIT answer immediately.
						_ = c.client.Close()
					}
					gate.block(c.proxy.ctx, pid)
					if gate.disconnect {
						return // Closing upstream rolls back; COMMIT was never forwarded.
					}
				}
			}
		}
		if _, err := c.server.Write(raw); err != nil {
			return
		}
	}
}

func heldClassify(sql string) heldPGClass {
	text := strings.ToLower(sql)
	lower := strings.TrimSpace(text)
	read := heldReadRelation.MatchString(sql)
	return heldPGClass{read: read, secret: !read && heldSecretReadRelation.MatchString(sql),
		sweep:         strings.Contains(lower, "lease_expires_at <= now() and not enrollment_lease_live(lease_expires_at)"),
		mutation:      strings.Contains(lower, "update requests") || strings.Contains(lower, "insert into audit") || strings.Contains(lower, "update enrollments"),
		commit:        lower == "commit",
		pendingExpiry: strings.Contains(text, "where state='pending' and pending_expires_at < $1"),
		status:        heldIsStatusQuery(sql)}
}

func (c *heldPGConn) serverFrames() {
	// Only this loop reads the server; as in clientFrames, each frame keeps its own write.
	reader := bufio.NewReader(c.server)
	for {
		kind, payload, raw, err := heldPGFrame(reader)
		if err != nil {
			return
		}
		if kind == 'A' {
			var note pgproto3.NotificationResponse
			if note.Decode(payload) == nil && note.Channel == requestwake.Channel {
				c.proxy.mu.Lock()
				drop := c.proxy.drop
				if drop {
					c.proxy.dropped++
				}
				c.proxy.mu.Unlock()
				if drop {
					continue
				}
			}
		}
		c.mu.Lock()
		if kind == 'K' && len(payload) == 8 {
			c.pid = binary.BigEndian.Uint32(payload[:4])
		}
		var statement *heldPGStatement
		if kind == 'D' && len(c.pending) != 0 {
			current := c.pending[0]
			if current.status {
				current.observeStatus(payload)
			}
		}
		if (kind == 'C' || kind == 'E') && len(c.pending) != 0 {
			statement = c.pending[0]
			c.pending = c.pending[1:]
			if statement.mutation && kind == 'C' {
				text := strings.TrimRight(string(payload), "\x00")
				fields := strings.Fields(text)
				if len(fields) != 0 {
					rows, _ := strconv.Atoi(fields[len(fields)-1])
					statement.rows = rows
					c.changed = c.changed || rows > 0
				}
			}
		}
		if kind == 'C' {
			// Simple queries can contain several statements, so follow each
			// actual command tag rather than the query's first pending statement.
			switch string(payload) {
			case "LISTEN\x00":
				c.listenPending = true
			case "COMMIT\x00":
				c.listening = c.listening || c.listenPending
				c.listenPending = false
			case "ROLLBACK\x00":
				c.listenPending = false
			}
		}
		if kind == 'E' {
			c.listenPending = false
		}
		if kind == 'Z' && len(payload) == 1 && payload[0] == 'I' {
			// An implicit transaction commits at idle ReadyForQuery. Explicit
			// COMMIT and ROLLBACK tags above settle their own LISTEN changes.
			c.listening = c.listening || c.listenPending
			c.listenPending = false
			c.changed = false
			// ErrorResponse aborts a pipeline: ReadyForQuery drains skipped executes.
			c.pending = nil
		}
		pid := c.pid
		c.mu.Unlock()
		if statement != nil {
			if statement.mutation && statement.rows == 0 && kind == 'C' && statement.pendingExpiry {
				c.proxy.mu.Lock()
				c.proxy.zeroWrites = append(c.proxy.zeroWrites, heldPGWrite{PID: pid, At: time.Now(), Rows: statement.rows})
				c.proxy.mu.Unlock()
			}
			if read := statement.readEvent; read != nil {
				c.proxy.mu.Lock()
				read.Done, read.Failed = time.Now(), kind == 'E'
				if statement.status && kind == 'C' {
					if statement.statusRows == 1 && statement.snapshotUnknown == "" && string(payload) == "SELECT 1\x00" {
						// Assign once, with this execution's completion, before
						// forwarding CommandComplete to the broker.
						read.Status = statement.statusSnapshot
					} else {
						read.SnapshotUnknown = statement.snapshotUnknown
						if read.SnapshotUnknown == "" {
							read.SnapshotUnknown = "Status execution did not return exactly one complete row"
						}
					}
				}
				c.proxy.mu.Unlock()
				if gate := c.proxy.claim(statement.id, false, true); gate != nil {
					gate.block(c.proxy.ctx, pid)
				}
			}
			if gate := statement.gate; gate != nil {
				gate.mu.Lock()
				gate.commit.Completed = time.Now()
				gate.commit.Committed = kind == 'C' && string(payload) == "COMMIT\x00"
				gate.mu.Unlock()
				close(gate.done)
			}
		}
		if _, err := c.client.Write(raw); err != nil {
			return
		}
	}
}

type heldNotification struct {
	ID  string    `json:"request_id"`
	PID uint32    `json:"backend_pid"`
	At  time.Time `json:"observed_at"`
}

type heldNotificationCapture struct {
	conn   *pgx.Conn
	notes  chan heldNotification
	cancel context.CancelFunc
	done   chan struct{}
}

func heldCaptureNotifications(t *testing.T, ctx context.Context, databaseURL string) *heldNotificationCapture {
	t.Helper()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal("cannot open real notification observer")
	}
	if _, err := conn.Exec(ctx, "listen "+requestwake.Channel+"; listen "+heldBarrierChannel); err != nil {
		t.Fatal("cannot LISTEN for request commit evidence")
	}
	ctx, cancel := context.WithCancel(ctx)
	capture := &heldNotificationCapture{conn: conn, notes: make(chan heldNotification, 4096), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(capture.done)
		for {
			note, err := conn.WaitForNotification(ctx)
			if err != nil {
				return
			}
			select {
			case capture.notes <- heldNotification{ID: note.Payload, PID: note.PID, At: time.Now()}:
			case <-ctx.Done():
				return
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-capture.done; _ = conn.Close(context.Background()) })
	return capture
}

func (c *heldNotificationCapture) drain(t *testing.T, ctx context.Context, db *pgx.Conn) []heldNotification {
	t.Helper()
	marker := uuid.NewString()
	if _, err := db.Exec(ctx, `select pg_notify($1,$2)`, heldBarrierChannel, marker); err != nil {
		t.Fatal("notification barrier could not commit")
	}
	var notes []heldNotification
	for {
		select {
		case note := <-c.notes:
			if note.ID == marker {
				return notes
			}
			notes = append(notes, note)
		case <-c.done:
			t.Fatal("notification observer ended before its barrier")
		case <-ctx.Done():
			t.Fatal("notification barrier did not arrive")
		}
	}
}

// These waits retain the scenario's cancellation and shorter deadline. testwait's
// Receive/Until take the binary deadline, not a caller context.
func heldAwait(t *testing.T, ctx context.Context, what string, ready func() bool) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal("UNKNOWN: " + what + " did not finish")
		case <-tick.C:
		}
	}
}

func heldReceive[T any](t *testing.T, ctx context.Context, what string, channel <-chan T) T {
	t.Helper()
	select {
	case value := <-channel:
		return value
	case <-ctx.Done():
		t.Fatal("UNKNOWN: " + what + " did not finish")
		var zero T
		return zero
	}
}

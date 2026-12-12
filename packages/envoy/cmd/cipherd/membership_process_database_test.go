//go:build hotreadsprocess

package main

// This private observer forwards authenticated PostgreSQL connections. Gates stop
// a Bind before PostgreSQL fixes its portal snapshot, not after the command reports
// its result. Retained fields are fingerprints, classes, PIDs, SQLSTATEs,
// reconciliation cursors and validated opaque IDs of recognized source writes.
// No SQL text or other Bind value is published; failed source-ID decodes retain none.
import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type membershipStatement struct {
	Class     string    `json:"class"`
	SHA256    string    `json:"sha256"`
	PID       uint32    `json:"backend_pid"`
	At        time.Time `json:"at"`
	Isolation string    `json:"isolation,omitempty"`
	ReadOnly  bool      `json:"read_only,omitempty"`
	Cursor    string    `json:"cursor,omitempty"`
	SQLState  string    `json:"sqlstate,omitempty"`
	SourceID  string    `json:"source_id,omitempty"`
}

type membershipGate struct {
	class     string
	remaining int
	entered   chan membershipStatement
	release   chan struct{}
	once      sync.Once
}

func (g *membershipGate) open() { g.once.Do(func() { close(g.release) }) }

type membershipProxy struct {
	listener     net.Listener
	upstream     string
	ctx          context.Context
	cancel       context.CancelFunc
	mu           sync.Mutex
	gates        []*membershipGate
	statements   []membershipStatement
	selector     string // private exact SQL; evidence keeps only its fingerprint
	selectorArgs []any
	sockets      map[net.Conn]bool
	wg           sync.WaitGroup
}

func membershipDatabaseProxy(t *testing.T, dsn string) *membershipProxy {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid disposable database URL")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	p := &membershipProxy{listener: listener, upstream: parsed.Host, ctx: ctx, cancel: cancel, sockets: map[net.Conn]bool{}}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			p.sockets[client] = true
			p.mu.Unlock()
			p.wg.Add(1)
			go p.serve(client)
		}
	}()
	t.Cleanup(p.close)
	return p
}
func (p *membershipProxy) url(t *testing.T, dsn string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid disposable URL")
	}
	u.Host = p.listener.Addr().String()
	q := u.Query()
	q.Set("sslmode", "disable")
	u.RawQuery = q.Encode()
	return u.String()
}
func (p *membershipProxy) close() {
	p.cancel()
	_ = p.listener.Close()
	p.mu.Lock()
	for c := range p.sockets {
		_ = c.Close()
	}
	p.mu.Unlock()
	p.wg.Wait()
}
func (p *membershipProxy) arm(class string, n int) *membershipGate {
	g := &membershipGate{class: class, remaining: n, entered: make(chan membershipStatement, 1), release: make(chan struct{})}
	p.mu.Lock()
	p.gates = append(p.gates, g)
	p.mu.Unlock()
	return g
}
func (p *membershipProxy) snapshot() []membershipStatement {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]membershipStatement(nil), p.statements...)
}
func (p *membershipProxy) statement(class, sql string, pid uint32, cursor, sourceID, iso string, ro bool) bool {
	s := membershipStatement{Class: class, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(sql))), PID: pid, At: time.Now().UTC(), Isolation: iso, ReadOnly: ro, Cursor: cursor, SourceID: sourceID}
	p.mu.Lock()
	p.statements = append(p.statements, s)
	var gate *membershipGate
	for _, g := range p.gates {
		if g.class == s.Class && g.remaining > 0 {
			g.remaining--
			if g.remaining == 0 {
				gate = g
				// Other ordinal gates still count this same statement.
			}
		}
	}
	p.mu.Unlock()
	if s.Class == "page_selection" {
		p.mu.Lock()
		p.selector = sql
		p.mu.Unlock()
	}
	if gate == nil {
		return true
	}
	gate.entered <- s
	select {
	case <-gate.release:
		return true
	case <-p.ctx.Done():
		return false
	}
}
func membershipClass(sql string) string {
	q := strings.ToLower(strings.Join(strings.Fields(pgmigrate.WithoutComments(sql)), " "))
	if strings.Contains(q, "set failing_stage=$2") {
		return "stage"
	}
	switch {
	case strings.Contains(q, "with page as materialized") && strings.Contains(q, "from pending_memberships where record_id>"):
		return "reconcile_anchors"
	case strings.Contains(q, "with page as materialized") && strings.Contains(q, "from credential_requests where id>"):
		return "reconcile_sources"
	case strings.Contains(q, "with page as materialized") && strings.Contains(q, "from pending_membership_entries where record_id>"):
		return "reconcile_entries"
	case strings.Contains(q, "from pg_trigger") && strings.Contains(q, "tgname='pending_membership_entry'"):
		return "active_exists"
	case strings.Contains(q, "lock table pending_memberships in share row exclusive mode"):
		return "active_lock"
	case strings.Contains(q, "select pending_membership_install_entries()"):
		return "active_install"
	case strings.Contains(q, "pg_try_advisory_lock(hashtextextended('cipher-migration-runner:'"):
		return "runner_lock"
	case strings.Contains(q, "pg_advisory_unlock(hashtextextended('cipher-migration-runner:'"):
		return "runner_unlock"
	case strings.Contains(q, "select id from credential_requests where id>"):
		return "seed_select"
	case strings.Contains(q, "insert into pending_memberships(record_id,approver,created_at)") && strings.Contains(q, "select id,approver,created_at"):
		return "seed_insert"
	case strings.Contains(q, "set seed_cursor="):
		return "seed_checkpoint"
	case strings.Contains(q, "select record_id from pending_memberships where not computed"):
		return "backfill_select"
	case strings.Contains(q, "update pending_memberships a set stored_pending=d.stored_pending"):
		return "backfill_update"
	case strings.Contains(q, "backfilled_rows=backfilled_rows+"):
		return "backfill_checkpoint"
	case strings.Contains(q, "lock table credential_requests,requests,"):
		return "cutover_lock"
	case strings.Contains(q, "lock table credential_requests in share row exclusive mode"):
		return "seed_lock"
	case strings.Contains(q, "select pending_membership_install_seed()"):
		return "seed_install"
	case strings.Contains(q, "select pending_membership_install_tracking()"):
		return "tracking_install"
	case strings.Contains(q, "ready=true,completed_at="):
		return "ready_commit"
	case strings.Contains(q, "with pending_generation as materialized"):
		return "page_selection"
	case strings.Contains(q, "where cr.id = any($1::text[])"):
		return "page_load"
	case strings.Contains(q, "select cr.id, cr.kind, cr.approver, cr.body") && strings.Contains(q, "where (cr.approver = $1"):
		return "legacy_list"
	case strings.Contains(q, "from pending_memberships"):
		return "anchor_read"
	// pgmigrate.Record quotes the version table's name.
	case strings.Contains(strings.ReplaceAll(q, `"`, ""), "insert into broker_schema_migrations"):
		return "migration_record"
	case strings.Contains(q, "create index concurrently"):
		return "concurrent_index"
	case strings.HasPrefix(q, "begin"):
		return "begin"
	case q == "commit":
		return "commit"
	case q == "rollback":
		return "rollback"
	case strings.HasPrefix(q, "insert into credential_requests ") || strings.HasPrefix(q, "insert into credential_requests("):
		return "source_record_insert"
	case strings.Contains(q, "update requests set state=") || strings.Contains(q, "update requests set state ="):
		return "source_request_update"
	case strings.Contains(q, "pending_membership_generations") || strings.Contains(q, "pending_membership_version(") || strings.Contains(q, "pending_membership_entries"):
		// Keep a separate readiness/schema query visible beside the guarded selector.
		// Classify after every specific runner, page and concurrent-index statement.
		return "membership_probe"
	default:
		return "other"
	}
}

// membershipTransaction labels a transaction from its BEGIN text. A bare BEGIN takes
// the session's default isolation, which the observer does not read: "default".
func membershipTransaction(sql string) (isolation string, readOnly bool) {
	q := strings.ToLower(strings.Join(strings.Fields(sql), " "))
	isolation = "default"
	for _, level := range []string{"serializable", "repeatable read", "read committed", "read uncommitted"} {
		if strings.Contains(q, "isolation level "+level) {
			isolation = level
			break
		}
	}
	return isolation, strings.Contains(q, "read only")
}

// Wire frames are bounded as PostgreSQL's int32 framing is. Raw SQL and Bind
// values stay private in memory; only an immutable-id reconciliation cursor is
// copied into evidence. Authentication and CancelRequest packets pass unchanged.
func membershipFrame(r io.Reader) (byte, []byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, nil, err
	}
	n := int(binary.BigEndian.Uint32(header[1:]))
	if n < 4 || n > 64<<20 {
		return 0, nil, nil, fmt.Errorf("invalid PostgreSQL frame length")
	}
	raw := make([]byte, n+1)
	copy(raw, header[:])
	_, err := io.ReadFull(r, raw[5:])
	return header[0], raw[5:], raw, err
}
func (p *membershipProxy) serve(client net.Conn) {
	defer p.wg.Done()
	defer client.Close()
	defer func() { p.mu.Lock(); delete(p.sockets, client); p.mu.Unlock() }()
	input := bufio.NewReader(client)
	var startup []byte
	for {
		var h [8]byte
		if _, err := io.ReadFull(input, h[:]); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint32(h[:4]))
		if n < 8 || n > 10000 {
			return
		}
		code := binary.BigEndian.Uint32(h[4:])
		if code == 80877103 || code == 80877104 {
			if _, err := client.Write([]byte{'N'}); err != nil {
				return
			}
			continue
		}
		startup = make([]byte, n)
		copy(startup, h[:])
		if _, err := io.ReadFull(input, startup[8:]); err != nil {
			return
		}
		break
	}
	server, err := net.Dial("tcp", p.upstream)
	if err != nil {
		return
	}
	defer server.Close()
	p.mu.Lock()
	p.sockets[server] = true
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.sockets, server); p.mu.Unlock() }()
	if _, err := server.Write(startup); err != nil {
		return
	}
	var stateMu sync.Mutex
	var pid uint32
	var activeClass string
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer client.Close()
		for {
			kind, payload, raw, err := membershipFrame(server)
			if err != nil {
				return
			}
			if kind == 'K' && len(payload) == 8 {
				stateMu.Lock()
				pid = binary.BigEndian.Uint32(payload)
				stateMu.Unlock()
			}
			if kind == 'D' {
				stateMu.Lock()
				class, backend := activeClass, pid
				stateMu.Unlock()
				var row pgproto3.DataRow
				if class == "page_selection" && row.Decode(payload) == nil && len(row.Values) == 5 {
					observed := "page_empty"
					if row.Values[2] != nil {
						observed = "page_candidate"
					}
					p.mu.Lock()
					p.statements = append(p.statements, membershipStatement{Class: observed, PID: backend, At: time.Now().UTC()})
					p.mu.Unlock()
				}
			}
			if kind == 'E' {
				var e pgproto3.ErrorResponse
				if e.Decode(payload) == nil {
					p.mu.Lock()
					p.statements = append(p.statements, membershipStatement{Class: "error", PID: pid, At: time.Now().UTC(), SQLState: e.Code})
					p.mu.Unlock()
				}
			}
			if _, err = client.Write(raw); err != nil {
				return
			}
		}
	}()
	defer func() { _ = server.Close(); _ = client.Close(); <-done }()
	prepared := map[string]string{}
	types := pgtype.NewMap()
	iso := ""
	ro := false
	for {
		kind, payload, raw, err := membershipFrame(input)
		if err != nil {
			return
		}
		sql, cursor, sourceID, class := "", "", "", ""
		switch kind {
		case 'P':
			var m pgproto3.Parse
			if m.Decode(payload) != nil {
				return
			}
			prepared[m.Name] = m.Query
		case 'B':
			var m pgproto3.Bind
			if m.Decode(payload) != nil {
				return
			}
			sql = prepared[m.PreparedStatement]
			format := func(i int) int16 {
				if len(m.ParameterFormatCodes) == 1 {
					return m.ParameterFormatCodes[0]
				}
				if len(m.ParameterFormatCodes) > i {
					return m.ParameterFormatCodes[i]
				}
				return 0
			}
			class = membershipClass(sql)
			if class == "page_selection" && len(m.Parameters) == 3 {
				var identities []string
				var size, generation int64
				if types.Scan(pgtype.TextArrayOID, format(0), m.Parameters[0], &identities) == nil &&
					types.Scan(pgtype.Int8OID, format(1), m.Parameters[1], &size) == nil &&
					types.Scan(pgtype.Int8OID, format(2), m.Parameters[2], &generation) == nil {
					p.mu.Lock()
					p.selectorArgs = []any{identities, size, generation}
					p.mu.Unlock()
				}
			}
			if class == "stage" && len(m.Parameters) > 1 {
				stage := string(m.Parameters[1])
				class := ""
				switch stage {
				case "cutover":
					class = "cutover_stage"
				case "reconciliation":
					class = "reconcile_stage"
				case "backfill":
					class = "backfill_stage"
				}
				if class != "" {
					stateMu.Lock()
					backend := pid
					stateMu.Unlock()
					if !p.statement(class, sql, backend, "", "", iso, ro) {
						return
					}
				}
			}
			if len(m.Parameters) > 0 {
				sourceID = membershipSourceIdentity(types, class, format(0), m.Parameters[0])
			}
			if (class == "reconcile_anchors" || class == "reconcile_sources" || class == "reconcile_entries") && len(m.Parameters) > 0 {
				cursor = string(m.Parameters[0])
			}
		case 'Q':
			var m pgproto3.Query
			if m.Decode(payload) != nil {
				return
			}
			sql = m.String
		}
		if sql != "" {
			if class == "" {
				class = membershipClass(sql)
			}
			if class == "begin" {
				iso, ro = membershipTransaction(sql)
			}
			stateMu.Lock()
			backend := pid
			activeClass = class
			stateMu.Unlock()
			if !p.statement(class, sql, backend, cursor, sourceID, iso, ro) {
				return
			}
			// COMMIT and ROLLBACK carry the label of the transaction they end.
			if class == "commit" || class == "rollback" {
				iso, ro = "", false
			}
		}
		if _, err := server.Write(raw); err != nil {
			return
		}
	}
}

func membershipSourceIdentity(types *pgtype.Map, class string, format int16, raw []byte) string {
	if raw == nil {
		return ""
	}
	var id string
	switch class {
	case "source_record_insert":
		if types.Scan(pgtype.TextOID, format, raw, &id) != nil || len(id) != 64 {
			return ""
		}
		for _, c := range id {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return ""
			}
		}
		return id
	case "source_request_update":
		if types.Scan(pgtype.UUIDOID, format, raw, &id) != nil {
			return ""
		}
		parsed, err := uuid.Parse(id)
		if err != nil {
			return ""
		}
		return parsed.String()
	default:
		return ""
	}
}

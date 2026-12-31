package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/logindb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func seedEnrollmentSessionName(t *testing.T, db *pgxpool.Pool, name string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	runtimeID := "box-" + id.String()
	if _, err := db.Exec(t.Context(), `with credential as (
		insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'devbox-test', $2, '{}'::jsonb, now() + interval '30 days')
		returning id
	)
	insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at, session_id)
	select id, 'session', $2, 'ada@example.com', $2, id, now() + interval '1 hour', $3 from credential`, id, runtimeID, name); err != nil {
		t.Fatal(err)
	}
	return id
}

func countUnusable(t *testing.T, db *pgxpool.Pool) (int, error) {
	t.Helper()
	n, _, err := countUnusableStoredSessions(t.Context(), storedSessions{db, storedSessionColumns})
	return n, err
}

func loginIn(db *pgxpool.Pool) *loginDatabase {
	login := &loginDatabase{Database: &logindb.Database{Pool: db}, ready: make(chan struct{})}
	close(login.ready)
	return login
}

func TestCountUnusableStoredSessionsCountsOnlyNamesTheRuleRefuses(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t).Pool
	seedEnrollmentSessionName(t, db, "ada-devbox")
	seedEnrollmentSessionName(t, db, "pod/0f7d3c2a-uid")
	if n, err := countUnusable(t, db); err != nil || n != 0 {
		t.Fatalf("readUnusableStoredSessions(a clean store) counts %d, %v; want 0", n, err)
	}
	const invalid = "session\u202eb"
	seedEnrollmentSessionName(t, db, invalid)
	seedEnrollmentSessionName(t, db, invalid)
	if n, err := countUnusable(t, db); err != nil || n != 1 {
		t.Fatalf("readUnusableStoredSessions(one distinct planted name) counts %d, %v; want 1", n, err)
	}
	if _, err := db.Exec(t.Context(), `insert into oauth_session_bindings (session, principal, expires_at) values ($1, 'account:example', now() + interval '1 hour')`, invalid); err != nil {
		t.Fatal(err)
	}
	if n, err := countUnusable(t, db); err != nil || n != 2 {
		t.Fatalf("readUnusableStoredSessions(the name in two columns) counts %d, %v; want 2", n, err)
	}
}

func TestTheStoredSessionCensusReadsTheSessionPaths(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t).Pool
	const invalid = "session\u202eb"
	if _, err := db.Exec(t.Context(), `with path as (
		insert into session_paths (session, path, link, set_at, used_at) values ($1, 'legacy', repeat('ab', 32), '2026-01-02T03:04:05Z', '2026-01-03T03:04:05Z')
	), refusal as (
		insert into session_path_refusals (session, transfer, to_path, error, at, asked_by)
			values ($1, repeat('ef', 16), 'native', 'not_offered', '2026-01-02T03:04:05Z', 'example-operator')
	)
	insert into session_path_changes (session, place, transfer, from_path, to_path, link, at, from_path_ends, changed_by)
		values ($1, 2, repeat('cd', 16), 'native', 'legacy', repeat('ab', 32), '2026-01-02T03:04:05Z', '2026-01-02T03:16:05Z', 'example-operator')`, invalid); err != nil {
		t.Fatal(err)
	}
	_, refused, err := countUnusableStoredSessions(t.Context(), storedSessions{db, loginStoredSessionColumns})
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]string{}
	for _, r := range refused {
		d, err := describeUnusableStoredSession(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		rows[d.table+"."+d.column] = strings.Join(d.rows, ", ")
	}
	if want := map[string]string{
		"session_paths.session":         "path=legacy used=2026-01-03T03:04:05Z",
		"session_path_changes.session":  "place=2 transfer=cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd at=2026-01-02T03:04:05Z",
		"session_path_refusals.session": "transfer=efefefefefefefefefefefefefefefef to=native error=not_offered at=2026-01-02T03:04:05Z",
	}; !maps.Equal(rows, want) {
		t.Fatalf("the census describes %v, want %v", rows, want)
	}
}

func TestLogUnusableStoredSessionsLogsTheCountAlone(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t).Pool
	seedEnrollmentSessionName(t, db, "session\u202eb")
	capture := &logtest.Recorder{}
	registry := metrics.New()
	logUnusableStoredSessions(t.Context(), db, loginIn(db), registry, slog.New(capture))
	const gauge = "broker_unusable_stored_session_names"
	testwait.Until(t, "the startup count to appear in the gauge", func() (string, bool) {
		text := string(registry.Text(gauge))
		return text, strings.Contains(text, gauge+" 1\n")
	})
	var counts []int64
	for _, record := range capture.Records() {
		if record.Message != unusableStoredSessionsMessage {
			continue
		}
		record.Attrs(func(a slog.Attr) bool {
			if a.Key != "count" {
				t.Errorf("the count line includes an unexpected attribute %q", a.Key)
				return true
			}
			counts = append(counts, a.Value.Int64())
			return true
		})
	}
	if len(counts) != 1 || counts[0] != 1 {
		t.Fatalf("the start-up count logged counts %v, want one line with count=1", counts)
	}
}

func TestTheCensusOfTheBrokersOwnTablesDoesNotWaitForTheLoginsDatabase(t *testing.T) {
	t.Parallel()
	broker, loginPool := storetest.Open(t).Pool, storetest.Open(t).Pool
	seedEnrollmentSessionName(t, broker, "session\u202eb")
	if _, err := loginPool.Exec(t.Context(), `insert into session_paths (session, path, link, set_at, used_at) values ('not usable', 'legacy', repeat('ab', 32), now(), now())`); err != nil {
		t.Fatal(err)
	}
	capture, registry := &logtest.Recorder{}, metrics.New()
	login := &loginDatabase{Database: &logindb.Database{Pool: loginPool}, ready: make(chan struct{})}
	logUnusableStoredSessions(t.Context(), broker, login, registry, slog.New(capture))
	const gauge = "broker_unusable_stored_session_names"
	awaitCount := func(when string, want int) {
		t.Helper()
		testwait.Until(t, "the count "+when, func() (string, bool) {
			text := string(registry.Text(gauge))
			return text, strings.Contains(text, fmt.Sprintf("%s %d\n", gauge, want))
		})
	}
	awaitCount("of the broker's own tables while the login's database is away", 1)
	close(login.ready)
	awaitCount("of all tables once the login's database is there", 2)
	var counts []int64
	for _, record := range capture.Records() {
		if record.Message == unusableStoredSessionsMessage {
			record.Attrs(func(a slog.Attr) bool {
				counts = append(counts, a.Value.Int64())
				return true
			})
		}
	}
	if want := []int64{1, 2}; !slices.Equal(counts, want) {
		t.Errorf("the census logged the counts %v, want %v", counts, want)
	}
}

// queryArgs records the arguments of every query a pool sends.
type queryArgs struct {
	mu   sync.Mutex
	args []any
}

func (q *queryArgs) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.args = append(q.args, data.Args...)
	return ctx
}

func (q *queryArgs) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (q *queryArgs) all() []any {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]any(nil), q.args...)
}

// Each refused name gets a line that says where it is stored, why it is refused, and which rows
// hold it, so the rows can be cleaned up. Neither the line nor any query the census sends, whose
// parameters the database's own log can print, carries the name. A binding that never expires
// (expires_at infinity) is described too, and leaves the count standing.
func TestLogUnusableStoredSessionsDescribesEachNameWithoutIt(t *testing.T) {
	t.Parallel()
	stored := storetest.Open(t).Pool
	const invalid, unbound = "session\u202eb", "bound session"
	id := seedEnrollmentSessionName(t, stored, invalid)
	seedEnrollmentSessionName(t, stored, "ada-devbox")
	if _, err := stored.Exec(t.Context(), `insert into oauth_session_bindings (session, principal, expires_at) values ($1, 'account:example', 'infinity')`, unbound); err != nil {
		t.Fatal(err)
	}
	traced := &queryArgs{}
	config := stored.Config()
	config.ConnConfig.Tracer = traced
	db, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	capture := &logtest.Recorder{}
	logUnusableStoredSessions(t.Context(), db, loginIn(db), metrics.New(), slog.New(capture))
	const message = "broker: a stored session name the session rule refuses"
	lines := map[string]map[string]slog.Value{}
	testwait.Until(t, "a line that describes each refused name", func() (string, bool) {
		for _, record := range capture.Records() {
			if record.Message != message {
				continue
			}
			line := map[string]slog.Value{}
			record.Attrs(func(a slog.Attr) bool {
				line[a.Key] = a.Value
				return true
			})
			lines[line["table"].String()] = line
		}
		return fmt.Sprintf("%d records, %d describing lines", len(capture.Records()), len(lines)), len(lines) == 2
	})
	digest := func(name string) string {
		sum := sha256.Sum256([]byte(name))
		return hex.EncodeToString(sum[:])[:12]
	}
	for table, want := range map[string]map[string]string{
		"enrollments": {"column": "session_id", "reason": "holds a character that does not print",
			"bytes": "11", "runes": "9", "rows": "1", "sha256": digest(invalid)},
		"oauth_session_bindings": {"column": "session", "reason": "holds white space",
			"bytes": "13", "runes": "13", "rows": "1", "sha256": digest(unbound)},
	} {
		for key, value := range want {
			if got := lines[table][key].String(); got != value {
				t.Errorf("the %s line's %s is %q, want %q", table, key, got, value)
			}
		}
	}
	if examples, ok := lines["enrollments"]["examples"].Any().([]string); !ok || len(examples) != 1 ||
		!strings.HasPrefix(examples[0], "id="+id.String()+" revoked=- lease_expires=") || !strings.Contains(examples[0], " created=") {
		t.Errorf("the enrollments line's examples are %#v, want the one enrollment %s, not revoked, with its lease end and creation", lines["enrollments"]["examples"].Any(), id)
	}
	if examples, ok := lines["oauth_session_bindings"]["examples"].Any().([]string); !ok || len(examples) != 1 || examples[0] != "expires=infinity" {
		t.Errorf("the oauth_session_bindings line's examples are %#v, want [expires=infinity]", lines["oauth_session_bindings"]["examples"].Any())
	}
	for _, record := range capture.Records() {
		if record.Message == unusableStoredSessionsMessage {
			record.Attrs(func(a slog.Attr) bool {
				if a.Key == "count" && a.Value.Int64() != 2 {
					t.Errorf("the count line says %d, want 2", a.Value.Int64())
				}
				return true
			})
		}
		record.Attrs(func(a slog.Attr) bool {
			if text := fmt.Sprint(a.Value.Any()); strings.Contains(text, "session\u202e") || strings.Contains(text, unbound) {
				t.Errorf("the line %q carries a refused name in %s", record.Message, a.Key)
			}
			return true
		})
	}
	args := traced.all()
	if len(args) == 0 {
		t.Fatal("the tracer saw no query argument, so it cannot show that none carries a name")
	}
	for _, arg := range args {
		if text := fmt.Sprint(arg); strings.Contains(text, "session\u202e") || strings.Contains(text, unbound) {
			t.Errorf("a census query sent a refused name as a parameter: %q", text)
		}
	}
}

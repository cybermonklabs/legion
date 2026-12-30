package store

import (
	"context"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func migrationFile(sql string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(sql)} }

func recordedVersions(t *testing.T, s *Store) (versions []int) {
	t.Helper()
	if err := s.Pool.QueryRow(t.Context(), `select coalesce(array_agg(version order by version), '{}') from broker_schema_migrations`).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	return versions
}

type sentStatements struct {
	mu   sync.Mutex
	sent []string
}

func (s *sentStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, data.SQL)
	return ctx
}

func (*sentStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTheRunnersTransactionsLimitTheirSilenceBeforeTheirFirstLock(t *testing.T) {
	t.Parallel()
	for param, want := range map[string]string{"": "1min", "idle_in_transaction_session_timeout=90s": "90s"} {
		first := emptySchemaStore(t)
		sent := &sentStatements{}
		s, err := Open(t.Context(), first.Pool.Config().ConnString(), func(config *pgxpool.Config) {
			config.ConnConfig.Tracer = sent
			if name, value, set := strings.Cut(param, "="); set {
				config.ConnConfig.RuntimeParams[name] = value
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Pool.Close()
		if err := withTestDeadline(t, s).migrate(testwait.Context(t), fstest.MapFS{
			"migrations/0001_first.up.sql":  migrationFile("create table limits as select current_setting('idle_in_transaction_session_timeout') as silence"),
			"migrations/0002_second.up.sql": migrationFile(pgmigrate.OneQueryMarker + "\nalter table limits add column other text"),
			"migrations/0003_index.up.sql":  migrationFile("-- pgmigrate:non-transactional\ncreate index concurrently if not exists limits_other on limits (other)"),
			"migrations/0004_last.up.sql":   migrationFile("alter table limits add column another text"),
		}); err != nil {
			t.Fatal(err)
		}
		var silence string
		if err := s.Pool.QueryRow(t.Context(), `select silence from limits where other is null and another is null`).Scan(&silence); err != nil || silence != want {
			t.Errorf("a migration's transaction ends after a silence of %q (%v), want %q with the setting %q", silence, err, want, param)
		}
		transactions := 0
		for i, statement := range sent.sent {
			if strings.HasPrefix(statement, "begin") && !strings.Contains(statement, ";") {
				transactions++
				if sent.sent[i+1] != EndSilentTransaction {
					t.Errorf("a transaction of several trips begins with %q, want the limit of its silence before any lock", sent.sent[i+1])
				}
			}
		}
		if transactions == 0 {
			t.Error("the run began no transaction of several trips, so this test saw nothing")
		}
	}
}

func TestAWrongMigrationInOneQueryEndsTheRun(t *testing.T) {
	t.Parallel()
	s := emptySchemaStore(t)
	set := fstest.MapFS{
		"migrations/0001_first.up.sql":  migrationFile("create table examples (id integer)"),
		"migrations/0002_wrong.up.sql":  migrationFile(pgmigrate.OneQueryMarker + "\nalter table examples add column id integer"),
		"migrations/0003_behind.up.sql": migrationFile("create table behind (id integer)"),
	}
	if err := s.migrate(testwait.Context(t), set); err == nil || !strings.Contains(err.Error(), "0002_wrong.up.sql") {
		t.Fatalf("the run = %v, want the wrong migration's name", err)
	}
	if got := recordedVersions(t, s); len(got) != 1 || got[0] != 1 {
		t.Errorf("the versions %v are recorded after the refused run, want 1 alone", got)
	}
	set["migrations/0002_wrong.up.sql"] = migrationFile(pgmigrate.OneQueryMarker + "\nalter table examples add column name text")
	if err := s.migrate(testwait.Context(t), set); err != nil {
		t.Fatal(err)
	}
	if got := recordedVersions(t, s); len(got) != 3 {
		t.Errorf("the versions %v are recorded, want each of the 3", got)
	}
}

func TestAMigrationThatWorksForLongKeepsItsConnection(t *testing.T) {
	t.Parallel()
	s := emptySchemaStore(t)
	if err := s.migrate(testwait.Context(t), fstest.MapFS{
		"migrations/0001_long.up.sql": migrationFile("create table long as select pg_backend_pid() as pid; select pg_sleep(23)"),
	}); err != nil {
		t.Fatal(err)
	}
	if got := recordedVersions(t, s); len(got) != 1 {
		t.Errorf("the versions %v are recorded, want the one that took 23 seconds", got)
	}
}

func TestASilentConnectionIsEndedByItsStartAndNotByItsProcessNumberAlone(t *testing.T) {
	t.Parallel()
	s := emptySchemaStore(t)
	idle, err := s.ConnectApart(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idle.Close(testwait.Context(t)) }()
	var own session
	if err := idle.QueryRow(t.Context(), `select pid, backend_start from pg_stat_activity where pid = pg_backend_pid()`).Scan(&own.process, &own.began); err != nil {
		t.Fatal(err)
	}
	if !s.endIdle(testwait.Context(t), session{own.process, own.began.Add(-time.Second)}, 0) {
		t.Fatal("a connection that is gone counts as one that is still there")
	}
	if err := idle.Ping(t.Context()); err != nil {
		t.Fatalf("a connection that took the process number of a lost one was ended for it: %v", err)
	}
	if !s.endIdle(testwait.Context(t), own, 0) {
		t.Fatal("the lost connection is still there")
	}
	if err := idle.Ping(t.Context()); err == nil {
		t.Error("the lost connection still answers after it was ended")
	}
}

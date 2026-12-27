package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const recordedOpeningBytes = 8 << 10

// recordedOpening is a client's connection to a countingRelay that keeps the first bytes it sent.
type recordedOpening struct {
	net.Conn
	mu   sync.Mutex
	sent []byte
}

func (o *recordedOpening) Read(b []byte) (int, error) {
	n, err := o.Conn.Read(b)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sent = append(o.sent, b[:min(n, recordedOpeningBytes-len(o.sent))]...)
	return n, err
}

type openedSession struct {
	parameters map[string]string
	statements []string
}

// session answers how the connection opened, and false for one that carried a cancel request or
// ended before its first statement. It reads the frames themselves, since a password exchange's
// messages have no shape of their own that a reader could tell without the server's side.
func (o *recordedOpening) session(t *testing.T) (openedSession, bool) {
	t.Helper()
	const sslRequest, cancelRequest, gssEncryptionRequest = 80877103, 80877102, 80877104
	o.mu.Lock()
	rest := bytes.Clone(o.sent)
	o.mu.Unlock()
	frame := func(header int) ([]byte, bool) {
		if len(rest) < header+4 {
			return nil, false
		}
		end := header + int(binary.BigEndian.Uint32(rest[header:]))
		if end < header+4 || end > len(rest) {
			return nil, false
		}
		body := rest[header+4 : end]
		rest = rest[end:]
		return body, true
	}
	var startup pgproto3.StartupMessage
	for startup.Parameters == nil {
		body, whole := frame(0)
		if !whole || len(body) < 4 {
			return openedSession{}, false
		}
		switch binary.BigEndian.Uint32(body) {
		case sslRequest, gssEncryptionRequest:
		case cancelRequest:
			return openedSession{}, false
		default:
			if err := startup.Decode(body); err != nil {
				t.Fatalf("read a connection's startup message: %v", err)
			}
		}
	}
	opened := openedSession{parameters: startup.Parameters}
	for len(rest) > 0 {
		kind := rest[0]
		body, whole := frame(1)
		if !whole {
			break
		}
		switch kind {
		case 'Q':
			opened.statements = append(opened.statements, string(bytes.TrimRight(body, "\x00")))
		case 'P':
			opened.statements = append(opened.statements, string(bytes.Split(body, []byte{0})[1]))
		}
	}
	return opened, len(opened.statements) > 0
}

func (r *countingRelay) sessions(t *testing.T) []openedSession {
	t.Helper()
	r.mu.Lock()
	openings := slices.Clone(r.openings)
	r.mu.Unlock()
	var sessions []openedSession
	for _, opening := range openings {
		if session, ok := opening.session(t); ok {
			sessions = append(sessions, session)
		}
	}
	return sessions
}

func requireMarkedOpenings(t *testing.T, sessions []openedSession) {
	t.Helper()
	for _, session := range sessions {
		name := session.parameters["application_name"]
		if got := session.parameters["dispatch.request_key_holder"]; got != "on" {
			t.Errorf("a session of %q started with dispatch.request_key_holder %q, want on", name, got)
		}
		if first := session.statements[0]; first != store.OpenSessionQuery {
			t.Errorf("a session of %q sent %q first, want the statement that takes the marker's lock", name, first)
		}
	}
}

// unmarkedSessions names each other session of the database that lacks the marker's lock, as the
// migration that refuses an older build reads them.
const unmarkedSessions = `
	select a.application_name || ' (last statement: ' || a.query || ')'
	from pg_stat_activity a
	where a.datname = current_database() and a.pid <> pg_backend_pid() and a.backend_type = 'client backend'
	  and not exists (select from pg_locks l where l.pid = a.pid and l.locktype = 'advisory' and l.granted
	    and l.classid = 20261224 and l.objid = 3158 and l.objsubid = 2)
	order by 1`

func readUnmarkedSessions(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), unmarkedSessions)
	if err != nil {
		t.Fatalf("read the sessions without the marker: %v", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the sessions without the marker: %v", err)
	}
	return names
}

// Every session that a serving process opens, on any pool or connection of its own, starts with the
// setting and the lock that mark a build which knows request_keys.holder, and holds the lock for as
// long as it stands. The start's migration step resets a pooled session, which frees its locks.
func TestEverySessionOfAServingProcessShowsItsBuild(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	direct := database.Pool.Config().ConnString()
	relay := startCountingRelay(t, direct)
	_, natsURL := testnats.Start(t)
	process := startDispatchProcessWith(t, direct, dispatchOptions{NATSURL: natsURL, Env: map[string]string{"DATABASE_URL": relay.url}})
	process.waitHealthy(t)
	opened := func() map[string]int {
		names := map[string]int{}
		for _, session := range relay.sessions(t) {
			names[session.parameters["application_name"]]++
		}
		return names
	}
	for _, sender := range []string{hnswfreeze.ApplicationName, "dispatch-relay"} {
		testwait.Eventually(t, "a session of "+sender, func() bool { return opened()[sender] > 0 })
	}
	testwait.Eventually(t, "a session that listens", func() bool {
		var listens bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and query ilike 'listen %')`).Scan(&listens); err != nil {
			t.Fatal(err)
		}
		return listens
	})
	testwait.Eventually(t, "every standing session to hold the marker", func() bool { return len(readUnmarkedSessions(t, database)) == 0 })
	requireMarkedOpenings(t, relay.sessions(t))
	t.Logf("sessions opened, by application name: %v", opened())
}

// Each subcommand marks every session that it opens, and the ones named here open none. migrate runs
// as the program, since it judges the settings of its own process.
func TestEverySubcommandsSessionsShowTheirBuild(t *testing.T) {
	t.Parallel()
	withoutDatabase := []string{"carries", "config", "settings", "routes", "mounted-paths", "operating-limits", "openapi"}
	file := func(name, text string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	arguments := map[string][]string{
		"ci-purge":              {"--all", "--token-file", unauthenticatedToken(t)},
		"ci-backfill":           {"--steady-hour", "example=1"},
		"ci-lane":               {"status"},
		"restore-answered-asks": {"--project", "CORE"},
		"convert-decisions":     {"--project", "CORE"},
		"redeliver-webhooks":    {"--since", "1h", "--dry-run"},
		"census":                {"--store"},
		"lens-kind-add":         {"--id", "example", "--words", "An example", "--source", "example", "--reference", "example"},
		"premortem-convert":     {"--issue", "CORE-1", "--artifact", "premortem", "--prevented-by", file("map.txt", "")},
		"load-card-corpus":      {file("plan.json", "")},
		"delivery-audit":        {"trace", "--comment", "00000000-0000-4000-8000-000000000001"},
		"project-owner":         {"CORE", "alice@example.com"},
		"merge-window-tail":     {"example/acme"},
	}
	database := storetest.Open(t)
	for _, sub := range subcommands {
		t.Run(sub.name, func(t *testing.T) {
			relay := startCountingRelay(t, database.Pool.Config().ConnString())
			env := envGetter(map[string]string{
				"DATABASE_URL":                relay.url,
				"NATS_URLS":                   "nats://127.0.0.1:1",
				"DISPATCH_SERVER_URL":         "https://dispatch.example.com",
				"DISPATCH_FILE_STORE_BUCKET":  t.TempDir(),
				"DISPATCH_MERGE_WINDOW_REPOS": "example/acme",
			})
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			var output bytes.Buffer
			var code int
			if sub.name == "migrate" {
				var out, errOut string
				code, out, errOut = runReleaseCommand(t, migrateEnv(t, relay.url), "migrate")
				output.WriteString(out + errOut)
			} else {
				code = sub.run(ctx, arguments[sub.name], env, &output, &output)
			}
			sessions := relay.sessions(t)
			if slices.Contains(withoutDatabase, sub.name) {
				if len(sessions) != 0 {
					t.Errorf("it opened %d sessions, so give it a row that names its arguments", len(sessions))
				}
				return
			}
			if len(sessions) == 0 {
				t.Fatalf("it exited %d and opened no session, so this shows nothing:\n%s", code, output.String())
			}
			requireMarkedOpenings(t, sessions)
		})
	}
}

// The marker's lock travels with the statement that a pooled and a single connection sent as it
// opened already, so it adds no round trip to either. Connect sent none, and sends one.
func TestAConnectionOpensInOneStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	relay := startCountingRelay(t, database.Pool.Config().ConnString())
	const probe = "select 42"
	query := func(conn *pgx.Conn) {
		if _, err := conn.Exec(t.Context(), probe, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Errorf("send the probe: %v", err)
		}
	}
	for _, opener := range []struct {
		name string
		open func() error
	}{
		{"PoolConfig", func() error {
			config, err := store.PoolConfig(relay.url)
			if err != nil {
				return err
			}
			config.MinConns, config.MinIdleConns = 0, 0
			pool, err := pgxpool.NewWithConfig(t.Context(), config)
			if err != nil {
				return err
			}
			defer pool.Close()
			return pool.AcquireFunc(t.Context(), func(conn *pgxpool.Conn) error { query(conn.Conn()); return nil })
		}},
		{"ConnConfig", func() error {
			config, err := store.ConnConfig(relay.url)
			if err != nil {
				return err
			}
			conn, err := pgx.ConnectConfig(t.Context(), config)
			if err != nil {
				return err
			}
			query(conn)
			return conn.Close(t.Context())
		}},
		{"Connect", func() error {
			conn, err := store.Connect(t.Context(), relay.url, "opening-test")
			if err != nil {
				return err
			}
			query(conn)
			return conn.Close(t.Context())
		}},
	} {
		before := len(relay.sessions(t))
		if err := opener.open(); err != nil {
			t.Fatalf("%s: %v", opener.name, err)
		}
		sessions := relay.sessions(t)[before:]
		if len(sessions) != 1 {
			t.Fatalf("%s opened %d sessions, want 1", opener.name, len(sessions))
		}
		requireMarkedOpenings(t, sessions)
		if want := []string{store.OpenSessionQuery, probe}; !slices.Equal(sessions[0].statements, want) {
			t.Errorf("a connection of %s sent %q, want %q", opener.name, sessions[0].statements, want)
		}
	}
}

func TestCarriesSaysWhichMigrationsABuildHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		args []string
		code int
		says string
	}{
		{[]string{"20261224003158"}, 0, "has each of the 1 migrations named"},
		{[]string{"20261224003158", "20991231235959"}, 1, "no migration 20991231235959"},
		{[]string{"request_keys.holder"}, 2, `"request_keys.holder" is not a migration version`},
		{nil, 2, "name at least one migration version"},
	} {
		var output bytes.Buffer
		code := runSubcommand(t.Context(), append([]string{"carries"}, row.args...), envGetter(nil), &output, &output)
		if code != row.code || !strings.Contains(output.String(), row.says) {
			t.Errorf("carries %q exited %d and said %q, want %d and %q", row.args, code, output.String(), row.code, row.says)
		}
	}
}

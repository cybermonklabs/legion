//go:build eventstorelive

package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg"
)

// The history acceptance's fixture: its replicas, its Dispatch database and seed, and what it reads
// as the rows the copy must store (history_acceptance_test.go runs the phases).

func newHistoryFixture(t *testing.T) *historyFixture {
	project := os.Getenv("EVENTSTORE_COMPOSE_PROJECT")
	if project == "" {
		t.Fatal("EVENTSTORE_COMPOSE_PROJECT is required")
	}
	first, second := composeReplica(t, project, "first"), composeReplica(t, project, "second")
	f := &historyFixture{t: t, ctx: context.Background(), start: time.Now(), first: first, second: second,
		client: &http.Client{Timeout: time.Minute}, times: newHistoryTimes(), logDir: os.Getenv("EVENTSTORE_LOG_DIR")}
	if f.logDir == "" {
		f.logDir = t.TempDir()
	}
	f.loadStore()
	f.migrateAndSeedDispatch()
	f.readExpected()
	f.startDoor()
	return f
}

// composeReplica starts a replica's compose service, which the writer's acceptance can leave
// stopped, and answers its URL, read from compose, since a start can move its port.
func composeReplica(t *testing.T, project, service string) string {
	t.Helper()
	compose := func(args ...string) string {
		out, err := exec.Command("docker", append([]string{"compose", "-p", project, "-f", "testdata/compose.yaml"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("compose %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	compose("start", service)
	endpoint := "http://" + compose("port", service, "8123")
	client := &http.Client{Timeout: 10 * time.Second}
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(time.Second) {
		if _, err := clickhouseAs(context.Background(), client, endpoint, "test", "test", "SELECT 1"); err == nil {
			return endpoint
		} else if time.Now().After(deadline) {
			t.Fatalf("the %s replica does not answer at %s: %v", service, endpoint, err)
		}
	}
}

func (f *historyFixture) as(endpoint, user, password, sql string) (string, error) {
	b, err := clickhouseAs(f.ctx, f.client, endpoint, user, password, sql)
	return strings.TrimSpace(string(b)), err
}

// clickhouseAs runs sql on the one replica at endpoint as user, over ClickHouse's HTTP interface,
// and answers its body, or an error naming the status and the body for any status but 200. The
// test reads and administers each replica as a client does, apart from the writer's own client,
// which identifies each replica before any statement.
func clickhouseAs(ctx context.Context, client *http.Client, endpoint, user, password, sql string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/", strings.NewReader(sql))
	if err != nil {
		return nil, err
	}
	request.SetBasicAuth(user, password)
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", response.Status, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func (f *historyFixture) admin(endpoint, sql string) string {
	f.t.Helper()
	out, err := f.as(endpoint, "test", "test", sql)
	if err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	return out
}

func (f *historyFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.dispatch.Exec(f.ctx, sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

// loadStore loads the store's own schema file and then the history table and the store's credit
// view (testdata/history_schema.sql) as ts_schema with its grants, and the history login with its
// profile and grants, on both replicas.
func (f *historyFixture) loadStore() {
	schemaFiles := []string{"testdata/events_0001_bus.sql", "testdata/history_schema.sql"}
	if files := os.Getenv("EVENTSTORE_SCHEMA_FILES"); files != "" {
		schemaFiles = strings.Split(files, ",")
	}
	for _, endpoint := range []string{f.first, f.second} {
		for _, sql := range []string{
			"CREATE DATABASE IF NOT EXISTS events",
			"CREATE USER IF NOT EXISTS ts_schema IDENTIFIED BY 'schema'",
			"GRANT SELECT, CREATE TABLE, CREATE VIEW, DROP VIEW ON events.* TO ts_schema",
			"GRANT INSERT ON events.bus_items TO ts_schema",
			// The store's schema file drops a table an older form of it made.
			"GRANT DROP TABLE ON events.writer_checkpoint TO ts_schema",
			// The refresh of events.pull_request_links, which events.pull_request_issue reads.
			"GRANT INSERT ON events.pull_request_links TO ts_schema",
		} {
			f.admin(endpoint, sql)
		}
		for _, file := range schemaFiles {
			schema, err := os.ReadFile(file)
			if err != nil {
				f.t.Fatal(err)
			}
			for _, sql := range strings.Split(string(schema), ";") {
				if strings.TrimSpace(sql) == "" {
					continue
				}
				if _, err := f.as(endpoint, "ts_schema", "schema", sql); err != nil {
					f.t.Fatalf("%s as ts_schema: %v", file, err)
				}
			}
		}
	}
	// The history table merges nothing while the test runs, so a row stored twice counts twice in
	// its physical rows (doubledRows) rather than being collapsed before the count.
	for _, endpoint := range []string{f.first, f.second} {
		f.admin(endpoint, "SYSTEM STOP MERGES "+historyTarget)
	}
	f.historyLogin("events_history", "24000000000")
	f.admin(f.first, "TRUNCATE TABLE events.bus SYNC")
	f.admin(f.first, "TRUNCATE TABLE events.bus_items SYNC")
	f.admin(f.first, "TRUNCATE TABLE events.pull_request_links SYNC")
	f.admin(f.first, "TRUNCATE TABLE "+historyTarget+" SYNC")
}

func (f *historyFixture) historyLogin(user, memory string) {
	f.t.Helper()
	for _, endpoint := range []string{f.first, f.second} {
		for _, sql := range []string{
			"CREATE SETTINGS PROFILE OR REPLACE " + user + " SETTINGS max_threads = 4 CONST, max_execution_time = 300 CONST, " +
				"max_memory_usage = " + memory + " CONST, log_comment = 'events_history' CONST, replace_running_query CONST, " +
				"apply_patch_parts CONST, apply_deleted_mask CONST, use_query_cache CONST",
			"CREATE USER OR REPLACE " + user + " IDENTIFIED BY 'history' SETTINGS PROFILE '" + user + "'",
			"GRANT SELECT ON events.bus TO " + user,
			"GRANT SELECT, INSERT ON " + historyTarget + " TO " + user,
		} {
			f.admin(endpoint, sql)
		}
	}
}

// migrateAndSeedDispatch makes Dispatch's database, CI's PostgreSQL with every migration, the
// seed and the daemons' history (seedLegion), and a login with the read-only login's settings and
// connection limit.
func (f *historyFixture) migrateAndSeedDispatch() {
	t := f.t
	databaseURL := testpg.URL(t)
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	database := strings.TrimPrefix(parsed.Path, "/")
	f.reader = "history_reader_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	migrated, err := store.Open(f.ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	migrateStart := time.Now()
	if err := migrated.Migrate(f.ctx); err != nil {
		t.Fatal(err)
	}
	migrated.Pool.Close()
	t.Logf("Dispatch's migrations took %s", time.Since(migrateStart).Round(time.Millisecond))
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.RuntimeParams["timezone"] = "UTC"
	if f.dispatch, err = pgx.ConnectConfig(f.ctx, config); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.dispatch.Close(context.Background()) })
	seed, err := os.ReadFile("testdata/history-seed.sql")
	if err != nil {
		t.Fatal(err)
	}
	dispatchCut := f.times.dispatchPublished.Add(historyMargin)
	seedSQL := strings.NewReplacer(":'base'", "'"+f.times.base.Format(time.RFC3339Nano)+"'",
		":'dispatch_cut'", "'"+dispatchCut.Add(-time.Microsecond).Format(time.RFC3339Nano)+"'").Replace(string(seed))
	if _, err := f.dispatch.Exec(f.ctx, seedSQL); err != nil {
		t.Fatalf("seed: %v", err)
	}
	f.seedLegion()
	f.seedBuildAnnouncements()
	for _, sql := range []string{
		"CREATE ROLE " + f.reader + " LOGIN PASSWORD 'reader' CONNECTION LIMIT 2",
		"ALTER ROLE " + f.reader + " SET default_transaction_read_only = on",
		"ALTER ROLE " + f.reader + " SET statement_timeout = '30s'",
		"ALTER ROLE " + f.reader + " SET lock_timeout = '1s'",
		"ALTER ROLE " + f.reader + " SET idle_in_transaction_session_timeout = '60s'",
		"ALTER ROLE " + f.reader + " SET idle_session_timeout = '300s'",
		"GRANT CONNECT ON DATABASE " + pgx.Identifier{database}.Sanitize() + " TO " + f.reader,
		"GRANT USAGE ON SCHEMA public TO " + f.reader,
		"GRANT SELECT ON ALL TABLES IN SCHEMA public TO " + f.reader,
	} {
		f.exec(sql)
	}
	// The role is the server's, not the database's: it goes before the database does.
	t.Cleanup(func() {
		conn, err := pgx.Connect(context.Background(), databaseURL)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close(context.Background()) }()
		for _, sql := range []string{"DROP OWNED BY " + f.reader, "DROP ROLE " + f.reader} {
			if _, err := conn.Exec(context.Background(), sql); err != nil {
				t.Error(err)
			}
		}
	})
	readerLogin := *parsed
	readerLogin.User = url.UserPassword(f.reader, "reader")
	f.readerURL = readerLogin.String()
}

// seedLegion writes the daemons' field changes after the seed's, its whole reads and the intake's
// transactions, each in a transaction of its own and in the order Dispatch writes them: a whole
// read's rows and its legion_reads row in one transaction, stamped as recordObservations stamps
// them, the greater of the read's time and the project's newest observation plus 1 µs; an intake
// transaction's rows at its message's commit time, with its legion_reads row of kind 'events'.
func (f *historyFixture) seedLegion() {
	at := f.times
	series := func(from, to time.Time) {
		f.exec(`INSERT INTO legion_observations (project, issue_key, field, value, observed_at)
			SELECT 'HIST', CASE WHEN n % 10 = 0 THEN '' ELSE 'HIST-' || (n % 50 + 1) END, 'phase', to_jsonb('phase-' || n), at
			FROM (SELECT n, $1::timestamptz + n * interval '14 minutes 23.333333 seconds' AS at FROM generate_series(0, 2999) n) series
			WHERE at >= $2 AND at < $3 ORDER BY at`, at.base, from, to)
	}
	type observation struct {
		issue, value string
		at           time.Time
	}
	// write is one of Dispatch's transactions: project's rows, and the legion_reads row of kind
	// that records them, read at readAt.
	write := func(project, kind string, readAt time.Time, ok bool, rows ...observation) {
		f.t.Helper()
		readError := any(nil)
		if !ok {
			readError = "timeout"
		}
		if err := pgx.BeginFunc(f.ctx, f.dispatch, func(tx pgx.Tx) error {
			for _, row := range rows {
				if _, err := tx.Exec(f.ctx, `INSERT INTO legion_observations (project, issue_key, field, value, observed_at)
					VALUES ($1, $2, 'phase', to_jsonb($3::text), $4)`, project, row.issue, row.value, row.at); err != nil {
					return err
				}
			}
			_, err := tx.Exec(f.ctx, `INSERT INTO legion_reads (project, read_at, ok, error, bytes, kind) VALUES ($1, $2, $3, $4, 100, $5)`,
				project, readAt, ok, readError, kind)
			return err
		}); err != nil {
			f.t.Fatalf("a %s transaction of %s at %s: %v", kind, project, readAt, err)
		}
	}
	read := func(project string, readAt time.Time, ok bool, rows ...observation) {
		f.t.Helper()
		write(project, "read", readAt, ok, rows...)
	}
	intake := func(project string, row observation) {
		f.t.Helper()
		write(project, "events", row.at, true, row)
	}
	// HIST. A whole read on day 19 writes HIST-5's phase at its time, past every observation
	// before it.
	read("HIST", at.wholeRead19, true, observation{"HIST-5", "planning", at.wholeRead19})
	series(at.wholeRead19, at.stateCommit)
	// The intake applies HIST's oldest stored state message, a whole read fails, and the intake
	// applies the message committed 20 minutes in: its ok row of kind 'events' lies between HIST's
	// oldest stored state message and its first good whole read, and is no whole read.
	intake("HIST", observation{"HIST-1", "implement", at.stateCommit})
	read("HIST", at.failedRead, false)
	series(at.stateCommit, at.stateCommit.Add(29*time.Minute))
	intake("HIST", observation{"HIST-2", "review", at.lateCommit})
	// A message the daemon committed a minute ahead of Dispatch's clock, then two whole reads while
	// Dispatch's clock is behind it: the first writes nothing, the second writes HIST-4's phase,
	// stamped 1 µs past that newest observation.
	intake("HIST", observation{"HIST-3", "review", at.daemonAhead})
	read("HIST", at.emptyRead, true)
	read("HIST", at.behindRead, true, observation{"HIST-4", "testing", at.behindStamp})
	// The intake then applies a message the daemon committed at that very stamp: its row lies above
	// the read's run and carries the read's stamp, but another transaction wrote it, so it is no
	// row of the read and carries no mark.
	intake("HIST", observation{"HIST-9", "review", at.behindStamp})
	series(at.stateCommit.Add(29*time.Minute), at.base.Add(31*24*time.Hour))
	// HOLD: one whole read on day 21, before HOLD's oldest stored state message, writing two rows,
	// then the intake's.
	read("HOLD", at.holdRead, true, observation{"HOLD-1", "planning", at.holdRead}, observation{"HOLD-2", "planning", at.holdRead})
	for _, row := range []observation{
		{"HOLD-1", "implementing", at.base.Add(22*24*time.Hour + 12*time.Hour)},
		{"HOLD-1", "testing", at.base.Add(23 * 24 * time.Hour)},
		{"HOLD-1", "reviewing", at.base.Add(28 * 24 * time.Hour)},
		{"HOLD-1", "merging", at.base.Add(29 * 24 * time.Hour)},
	} {
		intake("HOLD", row)
	}
}

// seededAnnouncement is one row of server_build_announcements the seed writes.
type seededAnnouncement struct {
	commit    string
	seq       int64
	at        time.Time
	published time.Time
}

// seedBuildAnnouncements writes the announcements Dispatch made, in the order it made them, as
// rows of server_build_announcements, each with the event types its build publishes: two builds
// whose rows list none (written before the column), one whose row lists step.recorded alone, the
// build whose row lists both, a next one whose row lists both, the old one again (a rollback), and
// the one after whose row lists both. Their stored messages come later (refusesUntilEveryCutSourceIsStored), so a refusal is read
// before any of them is on the bus. Dispatch published each when it announced it, but the build's
// announcement, which it published an hour later (buildPublished), as a NATS outage would delay it.
//
// The column emits is cybermonklabs/legion#9599's (its round 2), not yet in this branch's
// migrations; the seed adds it, as text[] as tuple_kinds is, and IF NOT EXISTS makes that a no-op
// once the migration is here.
func (f *historyFixture) seedBuildAnnouncements() {
	at := f.times
	f.exec(`ALTER TABLE server_build_announcements ADD COLUMN IF NOT EXISTS emits text[]`)
	both := []string{"issue.created", stepRecorded, planRecorded}
	f.announced = map[time.Time]seededAnnouncement{}
	for _, a := range []struct {
		commit               string
		announced, published time.Time
		emits                []string
	}{
		{olderBuildCommit, at.olderAnnounced, at.olderAnnounced, nil},
		{oldBuildCommit, at.oldAnnounced, at.oldAnnounced, nil},
		{halfBuildCommit, at.halfAnnounced, at.halfAnnounced, []string{"issue.created", stepRecorded}},
		{stepEventsBuild, at.buildAnnounced, at.buildPublished, both},
		{nextBuildCommit, at.nextAnnounced, at.nextAnnounced, both},
		{oldBuildCommit, at.rollbackAnnounced, at.rollbackAnnounced, nil},
		{rolledForwardBuild, at.rolledForwardAnnounced, at.rolledForwardAnnounced, both},
	} {
		var seq int64
		if err := f.dispatch.QueryRow(f.ctx, `INSERT INTO server_build_announcements (commit, announced_at, published_at, emits)
			VALUES ($1, $2, $3, $4) RETURNING seq`, a.commit, a.announced, a.published, a.emits).Scan(&seq); err != nil {
			f.t.Fatal(err)
		}
		f.announced[a.announced] = seededAnnouncement{commit: a.commit, seq: seq, at: a.announced, published: a.published}
	}
}

// buildCut is the step, run and plan tables' cut, and inWindow whether at falls in the window the
// rollback opened, each read here from the seed's times rather than from the copy. The cut is the
// later of the build's announcement and its publish, which the seed puts an hour apart.
func (f *historyFixture) buildCut() time.Time {
	return f.times.buildPublished.Add(historyMargin)
}

func (f *historyFixture) inWindow(at time.Time) bool {
	opens := f.times.nextAnnounced.Add(-historyMargin)
	if opens.Before(f.buildCut()) {
		opens = f.buildCut()
	}
	return !at.Before(opens) && at.Before(f.times.rolledForwardAnnounced.Add(historyMargin))
}

// nodeCutOf is the cut of the node source_id names, from the time it was made, which readExpected
// read before the copy ran.
func (f *historyFixture) nodeCutOf(node string) (time.Time, bool) {
	// A tuple of a node no row holds has no node's cut; the tuple's own time decides it.
	made, held := f.nodeMade[node]
	if !held {
		return time.Time{}, false
	}
	return f.nodeCut(made)
}

// nodeCut is the cut of a step, run or plan row written at: the build cut for a row before it, the
// close of the rollback's window for a row inside it, and none for any other row, which the bus
// carries.
func (f *historyFixture) nodeCut(at time.Time) (time.Time, bool) {
	if at.Before(f.buildCut()) {
		return f.buildCut(), true
	}
	if f.inWindow(at) {
		return f.times.rolledForwardAnnounced.Add(historyMargin), true
	}
	return time.Time{}, false
}

// readExpected reads what the copy must store: each row written before its cut that a reader
// beyond its parties may read, read here by key and time and compared at the nanosecond; and what
// it must not, the party-scoped rows before the cut. The copy starts after this reading, so a row
// before now is before the copy's start. It also names each whole read's rows and the two times
// their rows carry.
func (f *historyFixture) readExpected() {
	t, at := f.t, f.times
	f.rowCuts = map[string]time.Time{"dispatch": at.dispatchPublished.Add(historyMargin),
		"obs_hist": at.emptyRead.Add(historyMargin), "start": time.Now()}
	f.want, f.scoped = map[string][]string{}, map[string][]string{}
	f.nodeMade = map[string]time.Time{}
	nodes, err := f.dispatch.Query(f.ctx, "SELECT kind || '/' || id, made_at FROM workflow_nodes")
	if err != nil {
		t.Fatal(err)
	}
	for nodes.Next() {
		var node string
		var made time.Time
		if err := nodes.Scan(&node, &made); err != nil {
			t.Fatal(err)
		}
		f.nodeMade[node] = made
	}
	if err := nodes.Err(); err != nil {
		t.Fatal(err)
	}
	total, after, scopedTotal := 0, 0, 0
	for _, table := range historyTablesCopied {
		rows, err := f.dispatch.Query(f.ctx, table.keyTimeSharedCut)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var key, cutName string
			var written time.Time
			var shared bool
			if err := rows.Scan(&key, &written, &shared, &cutName); err != nil {
				t.Fatal(err)
			}
			cut, named := f.rowCuts[cutName]
			if cutName == "nodes" {
				// A step, run or plan row is cut by the build announcements, not by one time: a row
				// the bus carries has no cut here, and `written` is its own, so it counts as after.
				named = true
				if cut, named = f.nodeCut(written); !named {
					cut, named = written, true
				}
			}
			if !named {
				t.Fatalf("%s %s: no cut named %q", table.name, key, cutName)
			}
			switch {
			case !written.Before(cut):
				after++
			case shared:
				f.want[table.name] = append(f.want[table.name], key)
				total++
			default:
				f.scoped[table.name] = append(f.scoped[table.name], key)
				scopedTotal++
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(f.want[table.name])
	}
	// The credit tables are copied whole at every run; every other table once.
	f.physical = total - len(f.want["pull_request_heads"]) - len(f.want["delivery_pull_requests"])
	t.Logf("the seed holds %d rows before their cuts, %d party-scoped rows before them and %d rows at or after them", total, scopedTotal, after)
	if total < 10000 || after == 0 || len(f.scoped["events"]) == 0 || len(f.scoped["artifact_versions"]) == 0 {
		t.Fatalf("the seed holds %d rows before their cuts, %d after, and %d party-scoped events and %d party-scoped versions before them: want at least 10,000, some after and some of each party-scoped kind",
			total, after, len(f.scoped["events"]), len(f.scoped["artifact_versions"]))
	}
	// The rows of the whole reads that wrote any, with the times, as Postgres writes a timestamp in
	// JSON: HIST's day-19 read and HOLD's, the first of their projects; and the read behind the
	// daemon's clock, whose good whole read before it is the one that wrote nothing.
	f.marks = map[string]map[string]any{}
	for _, m := range []struct {
		project, issue string
		stamp, readAt  time.Time
		previous       *time.Time
	}{
		{"HIST", "HIST-5", at.wholeRead19, at.wholeRead19, nil},
		{"HIST", "HIST-4", at.behindStamp, at.behindRead, &at.emptyRead},
		{"HOLD", "HOLD-1", at.holdRead, at.holdRead, nil},
		{"HOLD", "HOLD-2", at.holdRead, at.holdRead, nil},
	} {
		var id, readAt string
		var previous *string
		if err := f.dispatch.QueryRow(f.ctx, `SELECT o.id::text, to_jsonb($4::timestamptz) #>> '{}', to_jsonb($5::timestamptz) #>> '{}'
			FROM legion_observations o WHERE o.project = $1 AND o.issue_key = $2 AND o.observed_at = $3`,
			m.project, m.issue, m.stamp, m.readAt, m.previous).Scan(&id, &readAt, &previous); err != nil {
			t.Fatalf("the row of %s's whole read at %s: %v", m.project, m.readAt, err)
		}
		mark := map[string]any{"whole_read_at": readAt, "previous_whole_read_at": nil}
		if previous != nil {
			mark["previous_whole_read_at"] = *previous
		}
		f.marks[id] = mark
	}
}

//go:build eventstorelive

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg"
)

// historyTablesCopied are the source tables, each with the SQL of its key, its write time, whether
// a reader beyond its parties may read it, and the name of the cut that bounds it, read
// independently of the copy's own statements. A document a session owns, with its versions and
// events, and an event with no owner (a session's message or state) are Dispatch's for their
// parties alone, and the bus never carries them. Three kinds of event with no owner belong to no
// party: a priority's change, a group's change, and the published references of a document that
// no session owns; the bus never carries them either, so their cut is the copy's start. A step's
// node and tuples are cut at the first stored step.recorded and a plan's at the first stored
// plan.recorded, each plus the margin.
var historyTablesCopied = []struct{ name, keyTimeSharedCut string }{
	{"events", `SELECT e.id::text, e.created_at, CASE
		WHEN e.issue_key IS NOT NULL OR e.project_key IS NOT NULL THEN true
		WHEN e.artifact_id IS NOT NULL THEN a.session_id IS NULL
		WHEN e.type IN ('priority.updated', 'access_group.changed') THEN true
		WHEN e.type = 'references.published' THEN coalesce((SELECT r.session_id IS NULL FROM artifacts r WHERE r.id::text = e.payload ->> 'artifact_id'), false)
		ELSE false END,
		CASE WHEN e.issue_key IS NULL AND e.project_key IS NULL AND e.artifact_id IS NULL THEN 'start' ELSE 'dispatch' END
		FROM events e LEFT JOIN artifacts a ON a.id = e.artifact_id`},
	// HIST's observations are cut at its first good whole read after its oldest stored state
	// message; HOLD, with no such read, at the copy's start.
	{"legion_observations", "SELECT id::text, observed_at, true, CASE project WHEN 'HIST' THEN 'obs_hist' ELSE 'start' END FROM legion_observations"},
	{"handoffs", "SELECT id::text, created_at, true, 'dispatch' FROM handoffs"},
	{"workflow_nodes", "SELECT kind || '/' || id, made_at, true, kind FROM workflow_nodes"},
	{"workflow_tuples", "SELECT seq::text, at, true, from_kind FROM workflow_tuples"},
	{"artifact_versions", `SELECT v.id::text, v.created_at, a.session_id IS NULL, 'dispatch'
		FROM artifact_versions v JOIN artifacts a ON a.id = v.artifact_id`},
	// Every pull request of either table, once, as it stands at the copy, so before every cut.
	{"pull_requests", `SELECT DISTINCT lower(repo) || '#' || number, timestamptz '2000-01-01', true, 'start'
		FROM (SELECT repo, number FROM pull_request_heads UNION ALL SELECT repo, number FROM delivery_pull_requests) p`},
}

// The history copy against Dispatch's migrated schema in PostgreSQL, read through a login that
// holds the read-only login's settings, and the replicated store behind the stand-in door, signed
// in as the history login with the history profile's fixed limits and its grants. It refuses to
// start while a lane that carries a table's writes has no stored message, older messages on lanes
// that carry none notwithstanding, while its clocks disagree, and while its login cannot read a
// table; it is killed after ClickHouse stored an insert and before the copy heard back, and again
// before an insert reached ClickHouse; its token expires once with no refresh; and every row
// written before its cut that a reader beyond its parties may read is stored once, with its JSON,
// its project and its issue, and no other, a row whose message expired before the writer started
// among them. A copied observation matches a stored state item by content within the window the
// run records. A credit that moves before the next run is read from the newer row. Then a login
// whose profile holds a smaller memory limit makes ClickHouse stop the copy's inserts, and the copy
// stores every row anyway.
func TestHistoryAcceptance(t *testing.T) {
	first, second := os.Getenv("EVENTSTORE_FIRST_URL"), os.Getenv("EVENTSTORE_SECOND_URL")
	if first == "" || second == "" {
		t.Fatal("EVENTSTORE_FIRST_URL and EVENTSTORE_SECOND_URL are required")
	}
	ctx := context.Background()
	start := time.Now()
	logDir := os.Getenv("EVENTSTORE_LOG_DIR")
	if logDir == "" {
		logDir = t.TempDir()
	}

	client := &http.Client{Timeout: time.Minute}
	as := func(endpoint, user, password, sql string) (string, error) {
		c := clickhouse{urls: []string{endpoint}, user: user, password: password, client: client}
		b, err := c.query(ctx, sql)
		return strings.TrimSpace(string(b)), err
	}
	admin := func(endpoint, sql string) string {
		t.Helper()
		out, err := as(endpoint, "test", "test", sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return out
	}

	// The store: the schema loaded by ts_schema with its grants, and the history login with its
	// profile and grants, on both replicas.
	schemaFiles := []string{"testdata/schema.sql"}
	if files := os.Getenv("EVENTSTORE_SCHEMA_FILES"); files != "" {
		schemaFiles = strings.Split(files, ",")
	}
	for _, endpoint := range []string{first, second} {
		for _, sql := range []string{
			"CREATE DATABASE IF NOT EXISTS events",
			"CREATE USER IF NOT EXISTS ts_schema IDENTIFIED BY 'schema'",
			"GRANT SELECT, CREATE TABLE, CREATE VIEW, DROP VIEW ON events.* TO ts_schema",
			"GRANT INSERT ON events.bus_items TO ts_schema",
		} {
			admin(endpoint, sql)
		}
		for _, file := range schemaFiles {
			schema, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, sql := range strings.Split(string(schema), ";") {
				if strings.TrimSpace(sql) == "" {
					continue
				}
				if _, err := as(endpoint, "ts_schema", "schema", sql); err != nil {
					t.Fatalf("%s as ts_schema: %v", file, err)
				}
			}
		}
	}
	historyLogin := func(user, memory string) {
		t.Helper()
		for _, endpoint := range []string{first, second} {
			for _, sql := range []string{
				"CREATE SETTINGS PROFILE OR REPLACE " + user + " SETTINGS max_threads = 4 CONST, max_execution_time = 300 CONST, " +
					"max_memory_usage = " + memory + " CONST, log_comment = 'events_history' CONST, replace_running_query CONST, " +
					"apply_patch_parts CONST, apply_deleted_mask CONST, use_query_cache CONST",
				"CREATE USER OR REPLACE " + user + " IDENTIFIED BY 'history' SETTINGS PROFILE '" + user + "'",
				"GRANT SELECT ON events.bus TO " + user,
				"GRANT SELECT, INSERT ON " + historyTarget + " TO " + user,
			} {
				admin(endpoint, sql)
			}
		}
	}
	historyLogin("events_history", "24000000000")
	admin(first, "TRUNCATE TABLE events.bus SYNC")
	admin(first, "TRUNCATE TABLE "+historyTarget+" SYNC")

	// Dispatch's database, CI's PostgreSQL with every migration and the seed, and a login with the
	// read-only login's settings and connection limit.
	databaseURL := testpg.URL(t)
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	database := strings.TrimPrefix(parsed.Path, "/")
	reader := "history_reader_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	migrated, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	migrateStart := time.Now()
	if err := migrated.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	migrated.Pool.Close()
	t.Logf("Dispatch's migrations took %s", time.Since(migrateStart).Round(time.Millisecond))
	dispatchConfig, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	dispatchConfig.RuntimeParams["timezone"] = "UTC"
	dispatch, err := pgx.ConnectConfig(ctx, dispatchConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dispatch.Close(ctx) }()

	// The cuts: each the publish time of the oldest stored message on the subjects that carry a
	// table's writes, plus the 10-minute margin. The oldest message on Dispatch's lanes carries
	// HIST-1 999, written at t0, 25 days and 0.654321 s into the seed's 30, and published 90 s later;
	// the first plan.recorded is published 25 days 12 hours in and the first step.recorded 27 days
	// in. legion_observations is cut per project: HIST 10 minutes after its first good whole read
	// after its oldest stored state message, HOLD, which has no such read, at the copy's start.
	// Older messages on lanes that carry no write, a listener's wake report, a hand-off and
	// Dispatch's start, cut nothing.
	const margin = 10 * time.Minute
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	days := func(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }
	t0 := base.Add(days(25) + 654321*time.Microsecond)
	dispatchPublished := t0.Add(90 * time.Second)
	dispatchCut := dispatchPublished.Add(margin)
	planPublished := base.Add(days(25) + 12*time.Hour)
	stepPublished := base.Add(days(27))
	stateCommit := base.Add(days(20))
	lateCommit := stateCommit.Add(20 * time.Minute)
	goodRead := stateCommit.Add(30 * time.Minute)
	observationCut := goodRead.Add(margin)
	seed, err := os.ReadFile("testdata/history-seed.sql")
	if err != nil {
		t.Fatal(err)
	}
	seedSQL := strings.NewReplacer(":'base'", "'"+base.Format(time.RFC3339Nano)+"'",
		":'dispatch_cut'", "'"+dispatchCut.Add(-time.Microsecond).Format(time.RFC3339Nano)+"'").Replace(string(seed))
	if _, err := dispatch.Exec(ctx, seedSQL); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, sql := range []string{
		"CREATE ROLE " + reader + " LOGIN PASSWORD 'reader' CONNECTION LIMIT 2",
		"ALTER ROLE " + reader + " SET default_transaction_read_only = on",
		"ALTER ROLE " + reader + " SET statement_timeout = '30s'",
		"ALTER ROLE " + reader + " SET lock_timeout = '1s'",
		"ALTER ROLE " + reader + " SET idle_in_transaction_session_timeout = '60s'",
		"ALTER ROLE " + reader + " SET idle_session_timeout = '300s'",
		"GRANT CONNECT ON DATABASE " + pgx.Identifier{database}.Sanitize() + " TO " + reader,
		"GRANT USAGE ON SCHEMA public TO " + reader,
		"GRANT SELECT ON ALL TABLES IN SCHEMA public TO " + reader,
	} {
		if _, err := dispatch.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	// The role is the server's, not the database's: it goes before the database does.
	t.Cleanup(func() {
		conn, err := pgx.Connect(context.Background(), databaseURL)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close(context.Background()) }()
		for _, sql := range []string{"DROP OWNED BY " + reader, "DROP ROLE " + reader} {
			if _, err := conn.Exec(context.Background(), sql); err != nil {
				t.Error(err)
			}
		}
	})
	readerLogin := *parsed
	readerLogin.User = url.UserPassword(reader, "reader")
	readerURL := readerLogin.String()

	// What the copy must store: each row written before its cut that a reader beyond its parties
	// may read, read here by key and time and compared at the nanosecond; and what it must not, the
	// party-scoped rows before the cut. The copy starts after this reading, so a row before now is
	// before the copy's start.
	rowCuts := map[string]time.Time{"dispatch": dispatchCut, "step": stepPublished.Add(margin), "plan": planPublished.Add(margin),
		"obs_hist": observationCut, "start": time.Now()}
	want, scoped := map[string][]string{}, map[string][]string{}
	total, after, scopedTotal := 0, 0, 0
	for _, table := range historyTablesCopied {
		rows, err := dispatch.Query(ctx, table.keyTimeSharedCut)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var key, cutName string
			var at time.Time
			var shared bool
			if err := rows.Scan(&key, &at, &shared, &cutName); err != nil {
				t.Fatal(err)
			}
			cut, named := rowCuts[cutName]
			if !named {
				t.Fatalf("%s %s: no cut named %q", table.name, key, cutName)
			}
			switch {
			case !at.Before(cut):
				after++
			case shared:
				want[table.name] = append(want[table.name], key)
				total++
			default:
				scoped[table.name] = append(scoped[table.name], key)
				scopedTotal++
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(want[table.name])
	}
	// The pull requests are copied whole at every run; every other table once.
	physical := total - len(want["pull_requests"])
	t.Logf("the seed holds %d rows before their cuts, %d party-scoped rows before them and %d rows at or after them", total, scopedTotal, after)
	if total < 10000 || after == 0 || len(scoped["events"]) == 0 || len(scoped["artifact_versions"]) == 0 {
		t.Fatalf("the seed holds %d rows before their cuts, %d after, and %d party-scoped events and %d party-scoped versions before them: want at least 10,000, some after and some of each party-scoped kind",
			total, after, len(scoped["events"]), len(scoped["artifact_versions"]))
	}

	// The door, and the command behind it: `event-store history`, built from this package, so the
	// child is the binary a deployment runs.
	proxy := func(endpoint string) http.Handler {
		target, err := url.Parse(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		return httputil.NewSingleHostReverseProxy(target)
	}
	door := newStandInDoor(t, proxy(first), "events_history", "history")
	door.step = 250 * time.Second
	tokens := newKubelet(t, door)
	// The kubelet refreshes the token from the first request on; the expiry case below turns that
	// off.
	door.setHooks(nil, tokens.refresh)
	doorServer := httptest.NewServer(door)
	defer doorServer.Close()
	binary := cmdtest.Build(t, "event-store")

	// A stored message as the writer stores it: raw is the message, an envelope whose payload is a
	// JSON string where its lane has one.
	insertRaw := func(subject string, published time.Time, raw map[string]any) {
		t.Helper()
		text, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		admin(first, fmt.Sprintf("INSERT INTO events.bus (stream, stream_seq, subject, published_at, written_at, raw) VALUES "+
			"('%s', 1, '%s', fromUnixTimestamp64Nano(%d, 'UTC'), now64(3), '%s')", streamName, subject, published.UnixNano(),
			strings.ReplaceAll(strings.ReplaceAll(string(text), `\`, `\\`), "'", `\'`)))
	}
	insertBus := func(subject string, published time.Time, payload map[string]any) {
		t.Helper()
		inner, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		insertRaw(subject, published, map[string]any{"payload": string(inner)})
	}
	// While fresh is set, each run is preceded by a listener's wake report published now, as a live
	// stream holds one every few minutes, so the copy's clocks agree.
	fresh := false
	wake := func(at time.Time) map[string]any {
		return map[string]any{"type": "listener_ready", "at": at.UnixMilli(), "host": "listener-1"}
	}

	var mu sync.Mutex
	var child *exec.Cmd
	var exited chan struct{}
	runCopy := func(name string, server *httptest.Server, tokenFile string) (string, error) {
		t.Helper()
		if fresh {
			insertBus("notifications.legion.wake", time.Now(), wake(time.Now()))
		}
		var output bytes.Buffer
		cmd := exec.Command(binary, "history")
		cmd.Env = append(os.Environ(), "DISPATCH_DATABASE_URL="+readerURL, "HISTORY_URL="+server.URL+"/history/", "HISTORY_TOKEN_FILE="+tokenFile)
		cmd.Stdout, cmd.Stderr = &output, &output
		done := make(chan struct{})
		mu.Lock()
		child, exited = cmd, done
		mu.Unlock()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		err := cmd.Wait()
		close(done)
		if werr := os.WriteFile(filepath.Join(logDir, "history-"+name+".log"), output.Bytes(), 0o644); werr != nil {
			t.Error(werr)
		}
		return output.String(), err
	}
	kill := func() {
		mu.Lock()
		cmd, done := child, exited
		mu.Unlock()
		_ = cmd.Process.Kill()
		<-done
	}
	insertsSeen := 0
	killAt := func(n int, afterStore bool) {
		insertsSeen = 0
		door.setHooks(func(w http.ResponseWriter, forward *http.Request) bool {
			if !strings.HasPrefix(forward.URL.Query().Get("query"), "INSERT") {
				return false
			}
			insertsSeen++
			if insertsSeen != n {
				return false
			}
			if afterStore {
				recorder := httptest.NewRecorder()
				door.next.ServeHTTP(recorder, forward)
				if recorder.Code != http.StatusOK {
					t.Errorf("the insert the copy is killed after was refused: %d %s", recorder.Code, recorder.Body)
				}
			}
			kill()
			return true
		}, tokens.refresh)
	}
	stored := func(endpoint, final string) map[string][]string {
		t.Helper()
		out := admin(endpoint, "SELECT source_table, source_id FROM "+historyTarget+" "+final+" ORDER BY source_table, source_id FORMAT TSV")
		got := map[string][]string{}
		for line := range strings.SplitSeq(out, "\n") {
			if table, id, ok := strings.Cut(line, "\t"); ok {
				got[table] = append(got[table], id)
			}
		}
		return got
	}
	// storedCount counts the rows of the tables copied once, as they are stored, every duplicate
	// included.
	storedCount := func() int {
		n, _ := strconv.Atoi(admin(first, "SELECT count() FROM "+historyTarget+" WHERE source_table NOT IN ('copy_runs', 'pull_requests')"))
		return n
	}
	anyStored := func() int {
		n, _ := strconv.Atoi(admin(first, "SELECT count() FROM "+historyTarget))
		return n
	}

	// The refusals. Each names exactly the cut sources that hold no message.
	refuses := func(name string, lacking ...string) {
		t.Helper()
		out, err := runCopy(name, doorServer, tokens.path)
		if err == nil {
			t.Fatalf("%s: the copy ran, want a refusal naming %q:\n%s", name, lacking, out)
		}
		for _, source := range cutSources {
			if named := strings.Contains(out, "no "+source.lacking); named != slices.Contains(lacking, source.name) {
				t.Fatalf("%s: the refusal names %s %t, want %t:\n%s", name, source.name, named, !named, out)
			}
		}
	}
	var every []string
	for _, source := range cutSources {
		every = append(every, source.name)
	}
	refuses("refusal-empty", every...)
	// Messages on lanes that carry no write, older than every message that does: a listener's wake
	// report, whose `at` is a number; a hand-off to a session, which has no payload; and Dispatch's
	// start, whose payload is no event. And GitHub's family. The copy still waits for the lanes that
	// carry writes, and takes no cut from these.
	insertBus("notifications.legion.wake", base.Add(days(15)), wake(base.Add(days(15))))
	insertRaw("notifications.legion.HIST.agents.session-1", base.Add(days(15)+time.Hour), map[string]any{
		"original_topic": "notifications.role.HIST.reviewer", "target_session": "session-1", "role_token": "legion-HIST-reviewer",
		"project": "HIST", "envelope": map[string]any{"event_id": "handoff-1"}})
	insertBus("notifications.dispatch.server.started", base.Add(days(15)+2*time.Hour), map[string]any{"commit": "abc123",
		"started_at": base.Add(days(15) + 2*time.Hour).Format(time.RFC3339Nano)})
	insertBus("notifications.github.acme.widgets.pull_request", base.Add(days(26)), map[string]any{"kind": "review", "action": "submitted",
		"repo": "acme/widgets", "number": "7", "head_ref": "legion/HIST-3"})
	refuses("refusal-no-carrying-lane", "state_lane", dispatchLanesCut, stepRecordedCut, planRecordedCut)

	// The daemons' state lanes (packages/contracts' legionStateMessage), each message's `at` its
	// commit time: HIST's oldest, published 30 s after its commit; one published 15 minutes after
	// its commit, the largest lag the copy measures; and HOLD's.
	change := func(issue, field, value string) map[string]any {
		return map[string]any{"seq": 1, "kind": "change", "issue": issue, "changes": []map[string]any{{"field": field, "new": value}}}
	}
	state := func(project string, seq int, commit time.Time, events ...map[string]any) map[string]any {
		return map[string]any{"project": project, "run": "r1", "stateId": "s1", "firstSeq": seq, "seq": seq,
			"at": commit.Format(time.RFC3339Nano), "events": events}
	}
	insertBus("notifications.legion.legion-hist.state", stateCommit.Add(30*time.Second), state("HIST", 1, stateCommit, change("HIST-1", "phase", "implement")))
	insertBus("notifications.legion.legion-hist.state", lateCommit.Add(15*time.Minute), state("HIST", 2, lateCommit, change("HIST-2", "phase", "review")))
	insertBus("notifications.legion.legion-hold.state", base.Add(days(22)+time.Minute), state("HOLD", 1, base.Add(days(22)), change("HOLD-1", "phase", "planning")))
	// Dispatch's events as its outbox publishes them: the event log's row, with its id and created_at.
	dispatchEvent := func(id int64, issue, eventType string, written time.Time, payload map[string]any) map[string]any {
		return map[string]any{"id": id, "issue_key": issue, "project": strings.Split(issue, "-")[0], "type": eventType,
			"actor": map[string]string{"kind": "system", "id": "test"}, "created_at": written.Format(time.RFC3339Nano), "payload": payload, "quiet": false}
	}
	eventID := func(issue string, seq int) int64 {
		t.Helper()
		var id int64
		if err := dispatch.QueryRow(ctx, "SELECT id FROM events WHERE issue_key = $1 AND seq = $2", issue, seq).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// The oldest message on Dispatch's lanes, HIST-1 999's, published 90 s after its write; and
	// HIST-3 2000's, written inside the margin and stored too. HIST-2 2000's message expired.
	oldestID, marginID := eventID("HIST-1", 999), eventID("HIST-3", 2000)
	insertBus("notifications.dispatch.issue.HIST-1.comment.created", dispatchPublished, dispatchEvent(oldestID, "HIST-1", "comment.created", t0, nil))
	insertBus("notifications.dispatch.issue.HIST.HIST-3.comment.created", dispatchPublished.Add(6*time.Minute),
		dispatchEvent(marginID, "HIST-3", "comment.created", dispatchPublished.Add(5*time.Minute), nil))
	refuses("refusal-nodes", stepRecordedCut, planRecordedCut)
	// Dispatch's event of a step's write, carrying the step's record and its id.
	insertBus("notifications.dispatch.issue.HIST-4.step.recorded", stepPublished,
		dispatchEvent(1_000_001, "HIST-4", stepRecorded, stepPublished.Add(-time.Second), map[string]any{"id": "HIST-4/overlap", "issue": "HIST-4"}))
	refuses("refusal-plans", planRecordedCut)
	// Dispatch's event of a plan's write, in the other subject form of an issue's lane, with the
	// project before the key, its payload the record the plan route answers.
	insertBus("notifications.dispatch.issue.HIST.HIST-5.plan.recorded", planPublished,
		dispatchEvent(1_000_002, "HIST-5", planRecorded, planPublished.Add(-time.Second), map[string]any{"id": "HIST-5/plan", "issue": "HIST-5", "generation": 1,
			"source": "owner", "artifact_id": nil, "version": 1, "tasks": []string{}, "changed": true}))
	// The newest stored message was published weeks before Dispatch's clock: the copy refuses.
	out, err := runCopy("refusal-skew", doorServer, tokens.path)
	if err == nil || !strings.Contains(out, "more than half the 10m0s margin") {
		t.Fatalf("copy whose newest stored message is weeks old = %v, want the refusal for the clocks' skew:\n%s", err, out)
	}
	fresh = true
	// A Dispatch login that cannot read the table a pull request's credit comes from: the copy
	// refuses before it copies anything, naming the table and asking for the reader role.
	if _, err := dispatch.Exec(ctx, "REVOKE SELECT ON pull_request_heads FROM "+reader); err != nil {
		t.Fatal(err)
	}
	out, err = runCopy("refusal-grant", doorServer, tokens.path)
	if err == nil || !strings.Contains(out, "cannot read pull_request_heads") || !strings.Contains(out, "ask for the reader role") {
		t.Fatalf("copy whose login cannot read pull_request_heads = %v, want the refusal naming it and the reader role:\n%s", err, out)
	}
	if n := anyStored(); n != 0 {
		t.Fatalf("the refused copies stored %d rows", n)
	}
	if _, err := dispatch.Exec(ctx, "GRANT SELECT ON pull_request_heads TO "+reader); err != nil {
		t.Fatal(err)
	}

	// Killed after its second insert, its first page of events after the run's record, was stored
	// and before it heard back.
	killAt(2, true)
	if _, err := runCopy("killed-after-store", doorServer, tokens.path); err == nil {
		t.Fatal("the copy killed after an insert was stored exited cleanly")
	}
	afterFirstKill := storedCount()
	// Killed again, as its third insert reached the door and before it reached ClickHouse.
	killAt(3, false)
	if _, err := runCopy("killed-before-store", doorServer, tokens.path); err == nil {
		t.Fatal("the copy killed before an insert was stored exited cleanly")
	}
	afterSecondKill := storedCount()
	if afterFirstKill == 0 || afterSecondKill <= afterFirstKill || afterSecondKill >= physical {
		t.Fatalf("stored %d rows after the first kill and %d after the second, of %d: want each kill mid-copy", afterFirstKill, afterSecondKill, physical)
	}
	// With no refresh, the token held at the start expires during the copy and the door refuses it.
	door.setHooks(nil, nil)
	door.step = 120 * time.Second
	tokens.write(door.clock())
	refusedBefore := len(door.refused())
	out, err = runCopy("expired-token", doorServer, tokens.path)
	if err == nil || !strings.Contains(out, "HTTP 403") {
		t.Fatalf("copy with a token never refreshed = %v, want the door's refusal:\n%s", err, out)
	}
	if refusals := door.refused()[refusedBefore:]; len(refusals) != 1 || refusals[0] != "the token's time does not cover now" {
		t.Fatalf("door refusals %q, want one for the expired token", refusals)
	}
	if afterExpiry := storedCount(); afterExpiry < afterSecondKill || afterExpiry >= physical {
		t.Fatalf("stored %d rows when the token expired, after %d: want it mid-copy", afterExpiry, afterSecondKill)
	}
	// The kubelet refreshes it, and the copy finishes, spanning several token lifetimes.
	door.step = 250 * time.Second
	door.setHooks(nil, tokens.refresh)
	tokens.write(door.clock())
	writesBefore := tokens.writes
	if out, err := runCopy("finished", doorServer, tokens.path); err != nil {
		t.Fatalf("copy: %v\n%s", err, out)
	}
	if rotations := tokens.writes - writesBefore; rotations < 2 {
		t.Fatalf("the kubelet replaced the token %d times during the last copy, want it to outlive at least two tokens", rotations)
	} else {
		t.Logf("the last copy outlived %d tokens", rotations)
	}

	checkStored := func(label string) {
		t.Helper()
		got := stored(first, "FINAL")
		for _, table := range historyTablesCopied {
			if !slices.Equal(got[table.name], want[table.name]) {
				t.Errorf("%s: %s holds %d rows, want the %d written before its cut that its parties do not alone read", label, table.name, len(got[table.name]), len(want[table.name]))
			}
			for _, key := range scoped[table.name] {
				if _, found := slices.BinarySearch(got[table.name], key); found {
					t.Errorf("%s: %s %s is its parties' alone and is stored", label, table.name, key)
				}
			}
		}
		if n := storedCount(); n != physical {
			t.Errorf("%s: %d physical rows of the tables copied once, want %d: none lost or doubled", label, n, physical)
		}
	}
	checkStored("after the kills and the expiry")
	checkRows(t, dispatch, rowCuts, func(sql string) string { return admin(first, sql) })
	// By name, the rows each cut and a string attribute's text decide: the run whose end was written
	// after the Dispatch lanes' cut and before the steps' holds its end; the plan written as version
	// 2 after the Dispatch lanes' cut and before the plans' is stored as version 2, its summary's text
	// with its quotes; of the two events with no owner after the dispatch cut, the one before the
	// copy's start is stored and the one after it is not; and the row written after the oldest
	// Dispatch message's write, whose own message expired before the writer started, is stored.
	attribute := func(node, name string) string {
		t.Helper()
		return admin(first, "SELECT JSONExtractRaw(row, 'attributes', '"+name+"') FROM "+historyTarget+
			" FINAL WHERE source_table = 'workflow_nodes' AND source_id = '"+node+"' FORMAT TSVRaw")
	}
	if got := attribute("step/HIST-2/late-end", "ended_at"); got != `"2026-11-27T00:00:00Z"` {
		t.Errorf("the run that ended before the steps' cut holds ended_at %s, want \"2026-11-27T00:00:00Z\"", got)
	}
	if got := attribute("plan/HIST-1/plan", "version"); got != "2" {
		t.Errorf("the plan written as version 2 before the plans' cut is stored as version %q, want 2", got)
	}
	if got := attribute("plan/HIST-1/plan", "summary"); got != `"\"draft\""` {
		t.Errorf("the plan's summary as it stood at the cut is %s, want the text \"draft\" with its quotes", got)
	}
	ownerless := admin(first, "SELECT arrayStringConcat(arraySort(groupArray(JSONExtractString(row, 'type') || ':' || "+
		"JSONExtractString(row, 'payload', 'id') || JSONExtractString(row, 'payload', 'name'))), ',') FROM "+historyTarget+
		" FINAL WHERE source_table = 'events' AND JSONExtractString(row, 'type') IN ('priority.updated', 'access_group.changed') "+
		"AND JSONExtractString(row, 'actor', 'kind') = 'person' FORMAT TSVRaw")
	if ownerless != "priority.updated:priority-2" {
		t.Errorf("the events with no owner a person wrote after the dispatch cut stored as %q, want priority.updated:priority-2 alone", ownerless)
	}
	if got := admin(first, "SELECT count() FROM "+historyTarget+" FINAL WHERE source_table = 'events' AND JSONExtractString(row, 'payload', 'message') = 'expired'"); got != "1" {
		t.Errorf("the row whose message expired before the writer started is stored %s times, want once", got)
	}
	// A write both the copy and the bus hold carries the id a reader takes it once by: each event
	// whose message is stored and which the copy holds is stored under the event's id, and the step
	// whose step.recorded is stored carries that record's id.
	if got := admin(first, "SELECT arrayStringConcat(arraySort(groupArray(source_id)), ',') FROM "+historyTarget+" FINAL WHERE source_table = 'events' AND source_id IN ("+
		"SELECT toString(JSONExtractUInt(JSONExtractString(raw, 'payload'), 'id')) FROM events.bus WHERE startsWith(subject, 'notifications.dispatch.issue.') "+
		"AND NOT endsWith(subject, '.recorded'))"); got != strings.Join(slices.Sorted(slices.Values([]string{fmt.Sprint(oldestID), fmt.Sprint(marginID)})), ",") {
		t.Errorf("the events both the copy and the bus hold are stored under %q, want the ids %d and %d their messages carry", got, oldestID, marginID)
	}
	if got := admin(first, "SELECT JSONExtractString(row, 'id') FROM "+historyTarget+" FINAL WHERE source_table = 'workflow_nodes' AND source_id = 'step/HIST-4/overlap' FORMAT TSVRaw"); got != "HIST-4/overlap" {
		t.Errorf("the step whose step.recorded is stored carries id %q, want HIST-4/overlap, the record's", got)
	}
	// Each pull request once, credited as Dispatch's issue read credits it: the head row's issue
	// where a head row exists, matched without case, the newest-heard head row among several, else
	// the merged population row's; stamped at the copy's start.
	credits := admin(first, "SELECT source_id, issue_key, project, JSONExtractString(row, 'credited_by'), at >= toDateTime64('"+
		rowCuts["start"].UTC().Truncate(time.Millisecond).Format("2006-01-02 15:04:05.000")+"', 3, 'UTC') FROM "+historyTarget+
		" FINAL WHERE source_table = 'pull_requests' ORDER BY source_id FORMAT TSVRaw")
	if want := "acme/gadgets#3\tHIST-2\tHIST\tpull_request_heads\t1\n" +
		"acme/tools#5\tHIST-5\tHIST\tpull_request_heads\t1\n" +
		"acme/widgets#1\tHIST-1\tHIST\tpull_request_heads\t1\n" +
		"acme/widgets#2\t\t\tpull_request_heads\t1\n" +
		"acme/widgets#4\tHIST-3\tHIST\tdelivery_pull_requests\t1"; credits != want {
		t.Errorf("pull requests stored as\n%s\nwant\n%s", credits, want)
	}

	// The run's record: the largest commit-to-publish lag over the stored state messages, 15
	// minutes, and the match window's tail it sets.
	var tail time.Duration
	for line := range strings.SplitSeq(admin(first, "SELECT JSONExtractInt(row, 'state_publish_lag_ms'), JSONExtractInt(row, 'window_tail_ms'), "+
		"JSONExtractInt(row, 'margin_ms') FROM "+historyTarget+" FINAL WHERE source_table = 'copy_runs' FORMAT TSVRaw"), "\n") {
		if line != "900000\t900000\t600000" {
			t.Errorf("a run's record holds lag, tail and margin %q, want 900000, 900000 and 600000", line)
			continue
		}
		tail = 15 * time.Minute
	}
	if tail == 0 {
		t.Fatal("no run recorded its window's tail")
	}
	// The timeline's content match (plan v82) over the copied observations: one is read once when a
	// stored state item of its project with the same issue, field and value was published from the
	// project's oldest stored state message to its observed_at plus the tail. An intake observation
	// is stamped with its message's commit time, before the publish; a whole read's after it.
	type stateItem struct {
		project, issue, field, value string
		published                    time.Time
	}
	var items []stateItem
	oldestState := map[string]time.Time{}
	for line := range strings.SplitSeq(admin(first, "SELECT toString(toUnixTimestamp64Nano(published_at)), JSONExtractString(raw, 'payload') FROM events.bus "+
		"WHERE match(subject, '^notifications\\\\.legion\\\\.[^.]+\\\\.state$') FORMAT TSVRaw"), "\n") {
		nanos, payload, _ := strings.Cut(line, "\t")
		published, err := nanoseconds(nanos)
		if err != nil {
			t.Fatal(err)
		}
		var message struct {
			Project string
			Events  []struct {
				Issue   string
				Changes []struct {
					Field string
					New   json.RawMessage
				}
			}
		}
		if err := json.Unmarshal([]byte(payload), &message); err != nil {
			t.Fatal(err)
		}
		if held, ok := oldestState[message.Project]; !ok || published.Before(held) {
			oldestState[message.Project] = published
		}
		for _, event := range message.Events {
			for _, change := range event.Changes {
				items = append(items, stateItem{message.Project, event.Issue, change.Field, string(change.New), published})
			}
		}
	}
	type observation struct {
		Project  string          `json:"project"`
		Issue    string          `json:"issue_key"`
		Field    string          `json:"field"`
		Value    json.RawMessage `json:"value"`
		Observed string          `json:"observed_at"`
	}
	copiedObservation := func(issue string, at time.Time) observation {
		t.Helper()
		var found observation
		for line := range strings.SplitSeq(admin(first, "SELECT row FROM "+historyTarget+" FINAL WHERE source_table = 'legion_observations' AND issue_key = '"+issue+"' FORMAT TSVRaw"), "\n") {
			var o observation
			if err := json.Unmarshal([]byte(line), &o); err != nil {
				t.Fatal(err)
			}
			if observed, err := time.Parse(time.RFC3339Nano, o.Observed); err == nil && observed.Equal(at) {
				found = o
			}
		}
		if found.Project == "" {
			t.Fatalf("no copied observation of %s at %s", issue, at)
		}
		return found
	}
	matched := func(o observation, from, to time.Time) bool {
		for _, item := range items {
			if item.project == o.Project && item.issue == o.Issue && item.field == o.Field && item.value == string(o.Value) &&
				!item.published.Before(from) && !item.published.After(to) {
				return true
			}
		}
		return false
	}
	hist := oldestState["HIST"]
	for _, c := range []struct {
		name           string
		o              observation
		control        string
		from, to       time.Time
		controlMatches bool
	}{
		{"the intake observation of HIST's oldest state message", copiedObservation("HIST-1", stateCommit),
			"a window ending at its observed_at", hist, stateCommit, false},
		{"the whole read's observation of the same value", copiedObservation("HIST-1", goodRead),
			"a window of the margin around its observed_at", goodRead.Add(-margin), goodRead.Add(margin), false},
		{"the intake observation of the message published 15 minutes after its commit", copiedObservation("HIST-2", lateCommit),
			"a tail of the margin alone", hist, lateCommit.Add(margin), false},
	} {
		observed, _ := time.Parse(time.RFC3339Nano, c.o.Observed)
		if !matched(c.o, hist, observed.Add(tail)) {
			t.Errorf("%s is read twice: no stored state item matches it within the window", c.name)
		}
		if matched(c.o, c.from, c.to) != c.controlMatches {
			t.Errorf("control: %s under %s matches %t, want %t", c.name, c.control, !c.controlMatches, c.controlMatches)
		}
	}

	// A credit that moves before the copy runs again: the new run writes the pull request again,
	// dated with its own start, and the newest row names the issue it moved to.
	if _, err := dispatch.Exec(ctx, "UPDATE pull_request_heads SET issue_key = 'HIST-6' WHERE repo = 'acme/gadgets' AND number = 3"); err != nil {
		t.Fatal(err)
	}
	if out, err := runCopy("credit-moved", doorServer, tokens.path); err != nil {
		t.Fatalf("copy after a credit moved: %v\n%s", err, out)
	}
	if got := admin(first, "SELECT argMax(issue_key, at), count() FROM "+historyTarget+" FINAL WHERE source_table = 'pull_requests' AND source_id = 'acme/gadgets#3' FORMAT TSVRaw"); got != "HIST-6\t2" {
		t.Errorf("the pull request whose credit moved reads, newest first, %q, want HIST-6 over two rows", got)
	}

	// Every stored row reaches the other replica.
	deadline := time.Now().Add(2 * time.Minute)
	for !reflect.DeepEqual(stored(second, "FINAL"), stored(first, "FINAL")) {
		if time.Now().After(deadline) {
			t.Fatal("the second replica does not hold the rows the first holds")
		}
		time.Sleep(time.Second)
	}

	// The history profile is the one in force: a setting it fixes is refused through the door,
	// and the login reads no other table.
	for _, sql := range []string{"SELECT 1 SETTINGS log_comment = 'other'", "SELECT 1 SETTINGS max_execution_time = 301", "SELECT count() FROM events.gaps"} {
		h := newHistory(doorServer.URL+"/history/", tokens.path)
		if _, err := h.door.query(ctx, sql); err == nil {
			t.Errorf("%s through the door: answered, want refused", sql)
		}
	}

	// A login whose profile holds a smaller memory limit: ClickHouse stops the inserts over it, and
	// the copy sends each again as halves until every row is stored. The Postgres login's idle
	// timeout is a second here and each insert takes longer, so the server ends the copy's session
	// while a page's inserts run, and the copy connects again and loses nothing.
	tightMemory := os.Getenv("EVENTSTORE_HISTORY_TIGHT_MEMORY")
	if tightMemory == "" {
		tightMemory = "12000000"
	}
	historyLogin("events_history_tight", tightMemory)
	admin(first, "TRUNCATE TABLE "+historyTarget+" SYNC")
	if _, err := dispatch.Exec(ctx, "ALTER ROLE "+reader+" SET idle_session_timeout = '1s'"); err != nil {
		t.Fatal(err)
	}
	tight := newStandInDoor(t, proxy(first), "events_history_tight", "history")
	tightTokens := newKubelet(t, tight)
	tight.setHooks(func(http.ResponseWriter, *http.Request) bool {
		time.Sleep(1500 * time.Millisecond)
		return false
	}, tightTokens.refresh)
	tightServer := httptest.NewServer(tight)
	defer tightServer.Close()
	out, err = runCopy("bounded-idle", tightServer, tightTokens.path)
	if err != nil {
		t.Fatalf("copy under the smaller limit and the idle timeout: %v\n%s", err, out)
	}
	if codes := tight.exceptionCodes(); !slices.Contains(codes, "241") {
		t.Fatalf("ClickHouse answered codes %q under the smaller limit, want 241 (MEMORY_LIMIT_EXCEEDED) for an insert over it", codes)
	}
	if !strings.Contains(out, "Dispatch's database ended the session; connecting again") {
		t.Fatalf("the server never ended the copy's idle session, so the case tested nothing:\n%s", out)
	}
	checkStored("under the smaller limit and the idle timeout")
	t.Logf("history acceptance took %s", time.Since(start).Round(time.Second))
}

// checkRows compares every stored row with its source: the row's JSON, less the body columns of a
// document version and an event's published_at at or after its cut, and with a node's attributes
// as they stood at its cut, each read here from its value tuples; its write time at milliseconds;
// and its project and issue, derived here from the source rows by the copy's rules.
func checkRows(t *testing.T, dispatch *pgx.Conn, cuts map[string]time.Time, query func(string) string) {
	t.Helper()
	ctx := context.Background()
	lookup := func(sql string) map[string][2]string {
		rows, err := dispatch.Query(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string][2]string{}
		for rows.Next() {
			var key, a, b string
			if err := rows.Scan(&key, &a, &b); err != nil {
				t.Fatal(err)
			}
			found[key] = [2]string{a, b}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return found
	}
	issues := lookup("SELECT key, project_key, '' FROM issues")
	artifacts := lookup("SELECT id::text, coalesce(project_key, ''), coalesce(issue_key, '') FROM artifacts")
	nodes := lookup("SELECT kind || '/' || id, coalesce(attributes ->> 'project', ''), coalesce(attributes ->> 'issue', '') FROM workflow_nodes")
	// Each node attribute's settings, from its value tuples: whether one is at or after the cut,
	// and the text of the newest before it.
	type setting struct {
		late   bool
		before bool
		at     time.Time
		seq    int64
		text   string
	}
	settings := map[string]map[string]*setting{}
	setAt, err := dispatch.Query(ctx, "SELECT from_kind || '/' || from_id, kind, at, seq, to_id FROM workflow_tuples WHERE to_kind = 'value'")
	if err != nil {
		t.Fatal(err)
	}
	for setAt.Next() {
		var node, attribute, text string
		var at time.Time
		var seq int64
		if err := setAt.Scan(&node, &attribute, &at, &seq, &text); err != nil {
			t.Fatal(err)
		}
		if settings[node] == nil {
			settings[node] = map[string]*setting{}
		}
		s := settings[node][attribute]
		if s == nil {
			s = &setting{}
			settings[node][attribute] = s
		}
		cut := cuts["step"]
		if strings.HasPrefix(node, "plan/") {
			cut = cuts["plan"]
		}
		switch {
		case !at.Before(cut):
			s.late = true
		case !s.before || at.After(s.at) || at.Equal(s.at) && seq > s.seq:
			s.before, s.at, s.seq, s.text = true, at, seq, text
		}
	}
	if err := setAt.Err(); err != nil {
		t.Fatal(err)
	}
	lateCompared := 0
	sources := map[string]string{
		"events":              "SELECT id::text, row_to_json(e)::text FROM events e",
		"legion_observations": "SELECT id::text, row_to_json(o)::text FROM legion_observations o",
		"handoffs":            "SELECT id::text, row_to_json(h)::text FROM handoffs h",
		"workflow_nodes":      "SELECT kind || '/' || id, row_to_json(n)::text FROM workflow_nodes n",
		"workflow_tuples":     "SELECT seq::text, row_to_json(t)::text FROM workflow_tuples t",
		"artifact_versions":   "SELECT id::text, row_to_json(v)::text FROM artifact_versions v",
	}
	compared := 0
	for table, sql := range sources {
		rows, err := dispatch.Query(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		source, dropped := map[string]map[string]any{}, map[string]int{}
		for rows.Next() {
			var key, text string
			if err := rows.Scan(&key, &text); err != nil {
				t.Fatal(err)
			}
			var row map[string]any
			if err := json.Unmarshal([]byte(text), &row); err != nil {
				t.Fatal(err)
			}
			switch table {
			case "artifact_versions":
				for _, column := range []string{"markdown", "content", "search"} {
					delete(row, column)
				}
			case "events":
				// The outbox's delivery state is left out of every event.
				for _, column := range []string{"attempt_count", "next_attempt_at", "published_destinations", "refused_destinations",
					"publish_error", "owed_keys", "owed_seq"} {
					delete(row, column)
				}
				// An event with no owner is cut at the copy's start, after every time the seed
				// writes; an owned one at the dispatch cut.
				owned := row["issue_key"] != nil || row["project_key"] != nil || row["artifact_id"] != nil
				if published, err := time.Parse(time.RFC3339Nano, jsonText(row["published_at"])); err == nil && owned && !published.Before(cuts["dispatch"]) {
					delete(row, "published_at")
					dropped[key]++
				}
			case "workflow_nodes":
				attributes, _ := row["attributes"].(map[string]any)
				for attribute, value := range attributes {
					s := settings[key][attribute]
					switch {
					case s == nil || !s.late:
						continue
					case !s.before:
						delete(attributes, attribute)
					default:
						attributes[attribute] = asStoodAtTheCut(s.text, value)
					}
					dropped[key]++
				}
			}
			source[key] = row
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		out := query("SELECT source_id, toString(at) AS at_text, project, issue_key, row FROM " + historyTarget + " FINAL WHERE source_table = '" + table + "' FORMAT JSONEachRow")
		decoder := json.NewDecoder(strings.NewReader(out))
		for decoder.More() {
			var got struct {
				SourceID string `json:"source_id"`
				At       string `json:"at_text"`
				Project  string `json:"project"`
				IssueKey string `json:"issue_key"`
				Row      string `json:"row"`
			}
			if err := decoder.Decode(&got); err != nil {
				t.Fatal(err)
			}
			var row map[string]any
			if err := json.Unmarshal([]byte(got.Row), &row); err != nil {
				t.Fatalf("%s %s: the stored row is no JSON: %v", table, got.SourceID, err)
			}
			want := source[got.SourceID]
			if !reflect.DeepEqual(row, want) {
				t.Errorf("%s %s: stored row %v, want %v", table, got.SourceID, row, want)
				continue
			}
			project, issue := "", ""
			switch table {
			case "events":
				owner := artifacts[jsonText(want["artifact_id"])]
				issue = firstNonEmpty(jsonText(want["issue_key"]), owner[1])
				project = firstNonEmpty(jsonText(want["project_key"]), issues[jsonText(want["issue_key"])][0], owner[0])
			case "legion_observations":
				project, issue = jsonText(want["project"]), jsonText(want["issue_key"])
			case "handoffs":
				project, issue = issues[jsonText(want["issue_key"])][0], jsonText(want["issue_key"])
			case "workflow_nodes":
				project, issue = nodes[got.SourceID][0], nodes[got.SourceID][1]
			case "workflow_tuples":
				node := nodes[jsonText(want["from_kind"])+"/"+jsonText(want["from_id"])]
				project, issue = node[0], node[1]
				if issue == "" && want["to_kind"] == "issue" {
					issue = jsonText(want["to_id"])
				}
			case "artifact_versions":
				owner := artifacts[jsonText(want["artifact_id"])]
				project, issue = owner[0], owner[1]
			}
			if got.Project != project || got.IssueKey != issue {
				t.Errorf("%s %s: stored project %q and issue %q, want %q and %q", table, got.SourceID, got.Project, got.IssueKey, project, issue)
			}
			written, err := time.Parse(time.RFC3339Nano, jsonText(firstField(want, "created_at", "observed_at", "made_at", "at")))
			if err != nil {
				t.Fatalf("%s %s: %v", table, got.SourceID, err)
			}
			if wantAt := written.UTC().Truncate(time.Millisecond).Format("2006-01-02 15:04:05.000"); got.At != wantAt {
				t.Errorf("%s %s: stored at %s, want %s", table, got.SourceID, got.At, wantAt)
			}
			compared++
			lateCompared += dropped[got.SourceID]
		}
	}
	t.Logf("compared %d stored rows with their sources, %d fields set after their cut left out or taken as they stood at it", compared, lateCompared)
	if compared == 0 || lateCompared == 0 {
		t.Fatalf("compared %d stored rows and %d fields set after their cut: want some of each", compared, lateCompared)
	}
}

// asStoodAtTheCut is an attribute's value from the text of its value tuple, as Dispatch's writer
// makes the text: the text itself for a string attribute, and the JSON the text holds for any
// other.
func asStoodAtTheCut(text string, now any) any {
	if _, isString := now.(string); isString {
		return text
	}
	var decoded any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		return text
	}
	return decoded
}

func jsonText(v any) string {
	s, _ := v.(string)
	return s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstField(row map[string]any, names ...string) any {
	for _, name := range names {
		if v, ok := row[name]; ok {
			return v
		}
	}
	return nil
}

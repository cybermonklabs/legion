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

// historyTablesCopied are the source tables, each with the SQL of its key, its write time and
// whether a reader beyond its parties may read it, and the family whose cut bounds it, read
// independently of the copy's own statements. A document a session owns, with its versions and
// events, and an event with no owner (a session's message or state) are Dispatch's for their
// parties alone, and the bus never carries them. Three kinds of event with no owner belong to no
// party: a priority's change, a group's change, and the published references of a document that
// no session owns.
//
// The fourth column marks a step's row, its node or a tuple of it, whose cut is the first stored
// step.recorded rather than its family's.
var historyTablesCopied = []struct{ name, keyTimeSharedStep, family string }{
	{"events", `SELECT e.id::text, e.created_at, CASE
		WHEN e.issue_key IS NOT NULL OR e.project_key IS NOT NULL THEN true
		WHEN e.artifact_id IS NOT NULL THEN a.session_id IS NULL
		WHEN e.type IN ('priority.updated', 'access_group.changed') THEN true
		WHEN e.type = 'references.published' THEN coalesce((SELECT r.session_id IS NULL FROM artifacts r WHERE r.id::text = e.payload ->> 'artifact_id'), false)
		ELSE false END, false
		FROM events e LEFT JOIN artifacts a ON a.id = e.artifact_id`, dispatchFamily},
	{"legion_observations", "SELECT id::text, observed_at, true, false FROM legion_observations", legionFamily},
	{"handoffs", "SELECT id::text, created_at, true, false FROM handoffs", dispatchFamily},
	{"workflow_nodes", "SELECT kind || '/' || id, made_at, true, kind = 'step' FROM workflow_nodes", legionFamily},
	{"workflow_tuples", "SELECT seq::text, at, true, from_kind = 'step' FROM workflow_tuples", legionFamily},
	{"artifact_versions", `SELECT v.id::text, v.created_at, a.session_id IS NULL, false
		FROM artifact_versions v JOIN artifacts a ON a.id = v.artifact_id`, dispatchFamily},
}

// The history copy against Dispatch's migrated schema in PostgreSQL, read through a login that
// holds the read-only login's settings, and the replicated store behind the stand-in door, signed
// in as the history login with the history profile's fixed limits and its grants. It refuses to
// start while a family has no stored message; it is killed after ClickHouse stored an insert and
// before the copy heard back, and again before an insert reached ClickHouse; its token expires
// once with no refresh; and every row written before its cut that a reader beyond its parties may
// read is stored once, with its JSON, its project and its issue, and no other. Then a login whose
// profile holds a smaller memory limit makes ClickHouse stop the copy's inserts, and the copy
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

	// The legion cut is 20 days into the seed's 30, the dispatch cut 25 days in at a nanosecond
	// past the microsecond the seed's edge rows straddle, and the steps' cut, the first
	// step.recorded, 27 days in.
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	legionCut := base.Add(20 * 24 * time.Hour).Add(123456789 * time.Nanosecond)
	dispatchEdge := base.Add(25*24*time.Hour + 654321*time.Microsecond)
	dispatchCut := dispatchEdge.Add(789 * time.Nanosecond)
	githubCut := base.Add(26 * 24 * time.Hour)
	stepCut := base.Add(27 * 24 * time.Hour)
	seed, err := os.ReadFile("testdata/history-seed.sql")
	if err != nil {
		t.Fatal(err)
	}
	seedSQL := strings.NewReplacer(":'base'", "'"+base.Format(time.RFC3339Nano)+"'", ":'dispatch_cut'", "'"+dispatchEdge.Format(time.RFC3339Nano)+"'").Replace(string(seed))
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

	// What the copy must store: each row written before its table's cut that a reader beyond its
	// parties may read, read here by key and time and compared at the nanosecond; and what it must
	// not, the party-scoped rows before the cut.
	cuts := map[string]time.Time{legionFamily: legionCut, dispatchFamily: dispatchCut, githubFamily: githubCut, stepRecorded: stepCut}
	want, scoped := map[string][]string{}, map[string][]string{}
	total, after, scopedTotal := 0, 0, 0
	for _, table := range historyTablesCopied {
		rows, err := dispatch.Query(ctx, table.keyTimeSharedStep)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var key string
			var at time.Time
			var shared, step bool
			if err := rows.Scan(&key, &at, &shared, &step); err != nil {
				t.Fatal(err)
			}
			cut := cuts[table.family]
			if step {
				cut = cuts[stepRecorded]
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
	doorServer := httptest.NewServer(door)
	defer doorServer.Close()
	binary := cmdtest.Build(t, "event-store")

	var mu sync.Mutex
	var child *exec.Cmd
	var exited chan struct{}
	runCopy := func(name string, server *httptest.Server, tokenFile string) (string, error) {
		t.Helper()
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
	storedCount := func() int {
		n, _ := strconv.Atoi(admin(first, "SELECT count() FROM "+historyTarget))
		return n
	}

	// The refusal: on an empty bus, and with the GitHub family alone missing.
	if out, err := runCopy("refusal-empty", doorServer, tokens.path); err == nil || !strings.Contains(out, "events.bus holds no message of "+strings.Join(captureFilters, ", ")) {
		t.Fatalf("copy on an empty bus = %v, want the refusal naming every family:\n%s", err, out)
	}
	insertBus := func(subject string, published time.Time, raw string) {
		t.Helper()
		admin(first, fmt.Sprintf("INSERT INTO events.bus (stream, stream_seq, subject, published_at, written_at, raw) VALUES "+
			"('%s', 1, '%s', fromUnixTimestamp64Nano(%d, 'UTC'), now64(3), '%s')", streamName, subject, published.UnixNano(), strings.ReplaceAll(raw, "'", "\\'")))
	}
	// Messages in the shapes of a daemon state transaction and of the Dispatch and GitHub events of
	// packages/contracts/fixtures/classification; the copy reads only their subjects and times.
	insertBus("notifications.legion.example.state", legionCut, `{"payload":{"project":"HIST","run":"r1","events":[{"kind":"phase","issue":"HIST-1","value":"implement"}]}}`)
	insertBus("notifications.legion.example.state", legionCut.Add(time.Hour), `{"payload":{"project":"HIST","run":"r1","events":[]}}`)
	insertBus("notifications.dispatch.HIST.issue.HIST-2.issue.updated", dispatchCut, `{"payload":{"key":"HIST-2","project":"HIST","issue_key":"HIST-2","type":"issue.updated","seq":3}}`)
	if out, err := runCopy("refusal-github", doorServer, tokens.path); err == nil || !strings.Contains(out, "events.bus holds no message of "+githubFamily) || strings.Contains(out, "message of "+legionFamily) {
		t.Fatalf("copy with no GitHub message = %v, want the refusal naming that family alone:\n%s", err, out)
	}
	insertBus("notifications.github.example.pr", githubCut, `{"payload":{"kind":"review","action":"submitted","repo":"acme/widgets","number":"7","head_ref":"legion/HIST-3"}}`)
	if out, err := runCopy("refusal-steps", doorServer, tokens.path); err == nil || !strings.Contains(out, "events.bus holds no "+stepRecorded) {
		t.Fatalf("copy with no %s = %v, want the refusal naming it:\n%s", stepRecorded, err, out)
	}
	if n := storedCount(); n != 0 {
		t.Fatalf("the refused copies stored %d rows", n)
	}
	// Dispatch's event of a step's write, on its issue's lane, in the subject form Dispatch gives
	// an issue's events, ending in the event's type.
	insertBus("notifications.dispatch.issue.HIST-4.step.recorded", stepCut, `{"payload":{"issue_key":"HIST-4","project":"HIST","type":"step.recorded"}}`)
	// The three refusals spent the first token's life on the door's clock; the kubelet holds a new
	// one, and refreshes it from here on.
	tokens.write(door.clock())

	// Killed after its second insert was stored and before it heard back.
	killAt(2, true)
	if _, err := runCopy("killed-after-store", doorServer, tokens.path); err == nil {
		t.Fatal("the copy killed after an insert was stored exited cleanly")
	}
	afterFirstKill := storedCount()
	// Killed again, as its second insert reached the door and before it reached ClickHouse.
	killAt(2, false)
	if _, err := runCopy("killed-before-store", doorServer, tokens.path); err == nil {
		t.Fatal("the copy killed before an insert was stored exited cleanly")
	}
	afterSecondKill := storedCount()
	if afterFirstKill == 0 || afterSecondKill <= afterFirstKill || afterSecondKill >= total {
		t.Fatalf("stored %d rows after the first kill and %d after the second, of %d: want each kill mid-copy", afterFirstKill, afterSecondKill, total)
	}
	// With no refresh, the token held at the start expires during the copy and the door refuses it.
	door.setHooks(nil, nil)
	door.step = 120 * time.Second
	tokens.write(door.clock())
	refusedBefore := len(door.refused())
	out, err := runCopy("expired-token", doorServer, tokens.path)
	if err == nil || !strings.Contains(out, "HTTP 403") {
		t.Fatalf("copy with a token never refreshed = %v, want the door's refusal:\n%s", err, out)
	}
	if refusals := door.refused()[refusedBefore:]; len(refusals) != 1 || refusals[0] != "the token's time does not cover now" {
		t.Fatalf("door refusals %q, want one for the expired token", refusals)
	}
	if afterExpiry := storedCount(); afterExpiry < afterSecondKill || afterExpiry >= total {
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
		if n := storedCount(); n != total {
			t.Errorf("%s: %d physical rows, want %d: none lost or doubled", label, n, total)
		}
	}
	checkStored("after the kills and the expiry")
	checkRows(t, dispatch, cuts, func(sql string) string { return admin(first, sql) })
	// By name, the two rows the steps' own cut and a string attribute's text decide: the run whose
	// end was written after the legion cut and before the first step.recorded holds its end, and the
	// plan's summary holds its text with its quotes.
	attribute := func(node, name string) string {
		t.Helper()
		return admin(first, "SELECT JSONExtractString(row, 'attributes', '"+name+"') FROM "+historyTarget+
			" FINAL WHERE source_table = 'workflow_nodes' AND source_id = '"+node+"' FORMAT TSVRaw")
	}
	if got := attribute("step/HIST-2/late-end", "ended_at"); got != "2026-11-23T00:00:00Z" {
		t.Errorf("the run that ended before the steps' cut holds ended_at %q, want 2026-11-23T00:00:00Z", got)
	}
	if got := attribute("plan/HIST-1/plan", "summary"); got != `"draft"` {
		t.Errorf("the plan's summary as it stood at the cut is %s, want the text \"draft\" with its quotes", got)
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
		cut := cuts[legionFamily]
		if strings.HasPrefix(node, "step/") {
			cut = cuts[stepRecorded]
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
				if published, err := time.Parse(time.RFC3339Nano, jsonText(row["published_at"])); err == nil && !published.Before(cuts[dispatchFamily]) {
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

// asStoodAtTheCut is an attribute's value from the text of its value tuple: the text itself for a
// string attribute, whose text is its value; for another, the JSON the text holds where it holds
// JSON of that attribute's kind, and the text otherwise.
func asStoodAtTheCut(text string, now any) any {
	var decoded any
	if _, isString := now.(string); !isString && json.Unmarshal([]byte(text), &decoded) == nil && fmt.Sprintf("%T", decoded) == fmt.Sprintf("%T", now) {
		return decoded
	}
	return text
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

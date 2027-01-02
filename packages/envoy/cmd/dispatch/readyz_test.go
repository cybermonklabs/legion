package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type readyzObservation struct {
	Status  int
	Ready   bool
	Missing []string
	Err     error
}

func readReadyz(t *testing.T, baseURL string, bound time.Duration) readyzObservation {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), bound)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/readyz", nil)
	if err != nil {
		return readyzObservation{Err: err}
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return readyzObservation{Err: err}
	}
	defer func() { _ = res.Body.Close() }()
	var got readyzObservation
	got.Status = res.StatusCode
	got.Err = json.NewDecoder(res.Body).Decode(&got)
	return got
}

func (got readyzObservation) matches(missing []string) bool {
	ready := len(missing) == 0
	status := http.StatusServiceUnavailable
	if ready {
		status = http.StatusOK
	}
	return got.Err == nil && got.Status == status && got.Ready == ready && got.Missing != nil && slices.Equal(got.Missing, missing)
}

func requireReadyz(t *testing.T, baseURL string, bound time.Duration, missing ...string) {
	t.Helper()
	if got := readReadyz(t, baseURL, bound); !got.matches(missing) {
		t.Fatalf("/readyz = %+v, want missing %v", got, missing)
	}
}

func waitReadyz(t *testing.T, p *dispatchProcess, missing ...string) {
	t.Helper()
	p.waitForLoggedLine(t, time.Minute, p.listeningWant())
	var last readyzObservation
	defer func() {
		if !last.matches(missing) {
			t.Logf("/readyz last answered %+v; Dispatch wrote:\n%s", last, p.Output)
		}
	}()
	testwait.Eventually(t, "readyz to report the expected prerequisites", func() bool {
		select {
		case <-p.Exited:
			return true
		default:
		}
		last = readReadyz(t, p.url(""), 2*time.Second)
		return last.matches(missing)
	})
	if !last.matches(missing) {
		t.Fatalf("Dispatch exited while waiting for /readyz to report %v", missing)
	}
}

const releaseAssetPath = "/assets/main.js"

func requireStartingRoutes(t *testing.T, p *dispatchProcess) {
	t.Helper()
	if body := p.call(t, http.MethodGet, "/livez", "", http.StatusNoContent); len(body) != 0 {
		t.Fatalf("/livez body = %q, want no content", body)
	}
	p.call(t, http.MethodGet, "/metrics", "", http.StatusOK)
	body := p.call(t, http.MethodGet, releaseAssetPath, "", http.StatusServiceUnavailable)
	var refusal struct{ Code string }
	if err := json.Unmarshal(body, &refusal); err != nil || refusal.Code != "NOT_READY" {
		t.Fatalf("starting response = %s (%v), want code NOT_READY", body, err)
	}
}

func stepProcess(t *testing.T, db *store.Store, env map[string]string) *dispatchProcess {
	t.Helper()
	return startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{
		WebDist: env["DISPATCH_WEB_DIST"], Env: env,
	})
}

func stepEnvironment(t *testing.T, db *store.Store) map[string]string {
	t.Helper()
	return map[string]string{
		"DISPATCH_WEB_DIST": migrateDashboard(t), "DISPATCH_MIGRATE_STEP": "on",
		"DATABASE_URL": db.Pool.Config().ConnString(),
	}
}

func stepPostgresProxy(t *testing.T, env map[string]string, blocked *outage) {
	t.Helper()
	dsn, err := url.Parse(env["DATABASE_URL"])
	if err != nil {
		t.Fatal("the test database URL does not parse")
	}
	dsn.Host = blackholePostgres(t, dsn.Host, blocked)
	env["DATABASE_URL"] = releaseDSN(t, dsn.String(), "connect_timeout", "2")
	t.Cleanup(func() { blocked.Store(false) })
}

func TestReadyzNamesTheDatabaseWhileItIsUnreachableAndRecovers(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	var blocked outage
	blocked.Store(true)
	stepPostgresProxy(t, env, &blocked)
	p := stepProcess(t, db, env)
	waitReadyz(t, p, "database")
	requireStartingRoutes(t, p)
	p.awaitLoggedLine(t, logLine("dispatch: open database; retrying"))
	blocked.Store(false)
	waitReadyz(t, p)
	p.waitHealthy(t)
}

func TestReadyzNamesAMiddleMigrationBelowTheHighest(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	missing := removeMiddleMigration(t, db)
	p := stepProcess(t, db, env)
	waitReadyz(t, p, missing)
	requireStartingRoutes(t, p)
	p.Terminate(t)
	releaseProcessExit(t, p.Process, 0)
}

func TestReadyzNamesAnIncompletePassOrAbsentAssets(t *testing.T) {
	t.Parallel()
	for _, pass := range []string{"moved-post-writers-copy", "read-replies-fold", "workflow-step-order-fill", "workflow-task-attempt-keys-fill", "person-nodes-fill", "dashboard-assets"} {
		t.Run(pass, func(t *testing.T) {
			db := storetest.Open(t)
			env := stepEnvironment(t, db)
			releaseResult(t, env, 0, "", "migrate")
			row := releasePassFixtureFor(t, pass)
			migrateSQL(t, db, row.change)
			p := stepProcess(t, db, env)
			waitReadyz(t, p, row.missing)
			requireStartingRoutes(t, p)
			releaseResult(t, env, 0, "", "migrate")
			waitReadyz(t, p)
			if pass == readiness.PassDashboardAssets {
				const notFound = "{\"code\":\"STATIC_NOT_FOUND\",\"error\":\"not found\"}\n"
				body, err := p.tryCallWithin(testwait.Context(t), http.MethodGet, "/assets/unpublished.js", "", http.StatusNotFound)
				if err != nil || string(body) != notFound {
					t.Errorf("an asset no build published answers %q, %v, want %q", body, err, notFound)
				}
			}
		})
	}
}

// A process of each role waits for the copy of the messages: `api` and `rooms` would show a person
// a database without its old posts, and `worker` would relay an attempt whose post has no comment
// yet. It joins no registry before the copy's record reads done.
func TestNoRoleIsReadyBeforeTheMessagesAreCopied(t *testing.T) {
	t.Parallel()
	row := releasePassFixtureFor(t, readiness.PassMovedPostsCopy)
	for _, role := range []string{"api", "rooms", "worker"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			env := stepEnvironment(t, db)
			releaseResult(t, env, 0, "", "migrate")
			migrateSQL(t, db, row.change)
			env["DISPATCH_ROLES"] = role
			p := stepProcess(t, db, env)
			waitReadyz(t, p, row.missing)
			requireStartingRoutes(t, p)
			if p.loggedLine(logLine("dispatch: registered this server process")) {
				t.Errorf("a process of role %s joined the registry before the messages were copied:\n%s", role, p.Output)
			}
			releaseResult(t, env, 0, "", "migrate")
			waitReadyz(t, p)
		})
	}
}

func TestAStepOnServerListsWhatTheReleasePassFilledForAPerson(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	migrateSQL(t, db, migrateProject+`
		insert into comments (id, issue_key, author, body) values ('00000000-0000-4000-8000-000000000002', 'REL-1', '{"kind":"user","id":"operator@example.com"}', 'A remark');
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('person', 'operator@example.com', 'person', 'project', 'live', '{}', now(), '{"kind":"user","id":"operator@example.com"}', 0),
			('comment', '00000000-0000-4000-8000-000000000002', 'comment', 'project', 'live', '{}', now(), '{"kind":"user","id":"operator@example.com"}', 0)
		on conflict (kind, id) do nothing;
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('comment', '00000000-0000-4000-8000-000000000002', 'authored_by', 'person', 'operator@example.com', now(), '{"kind":"user","id":"operator@example.com"}', 0, true);
		set constraints all immediate;
		delete from person_nodes;
		delete from person_node_hours;
		delete from release_pass_receipts where pass = 'person-nodes-fill';`)
	p := stepProcess(t, db, env)
	waitReadyz(t, p, "pass person-nodes-fill")
	releaseResult(t, env, 0, "", "migrate")
	waitReadyz(t, p)
	answer := p.send(t, http.MethodGet, "/api/v1/people/operator@example.com/nodes", "", asUser("operator@example.com"))
	var listed struct {
		Total int
		Rows  []struct {
			ID string `json:"id"`
		}
	}
	if err := json.Unmarshal(answer.body, &listed); err != nil {
		t.Fatalf("decode the person's list %d %s: %v", answer.status, answer.body, err)
	}
	if listed.Total != 1 || len(listed.Rows) != 1 || listed.Rows[0].ID != "00000000-0000-4000-8000-000000000002" {
		t.Errorf("the person's list after migrate is %d %s, want the one comment stored before the triggers", answer.status, answer.body)
	}

	migrateSQL(t, db, `
		delete from person_nodes;
		delete from person_node_hours;
		update release_pass_receipts set build = 'the-release-before' where pass = 'person-nodes-fill';`)
	releaseResult(t, env, 0, "", "migrate")
	if receipts := migrateRead[int](t, db, `select count(*) from release_pass_receipts where pass = 'person-nodes-fill'`); receipts != 2 {
		t.Errorf("migrate left %d receipts of person-nodes-fill, want the earlier release's and its own", receipts)
	}
	if written := migrateRead[int](t, db, `select count(*) from person_nodes`); written != 0 {
		t.Errorf("migrate wrote %d rows of person_nodes after an earlier release had filled the table, want none: the triggers alone write it from then on", written)
	}
}

// TestTheFoldPassRunsOnceForADatabase: the first release that holds the pass moves the time of a conversation as far as the
// list of read replies reaches. A later one moves nothing and writes its own receipt, and so does one without the list.
func TestTheFoldPassRunsOnceForADatabase(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	const (
		moved    = `select count(*) from user_threads where login = 'operator@example.com' and read_through = '2026-12-01T09:01:00Z'`
		receipts = `select count(*) from release_pass_receipts where pass = 'read-replies-fold'`
	)
	want := func(when string, conversations, written int) {
		t.Helper()
		releaseResult(t, env, 0, "", "migrate")
		if got := migrateRead[int](t, db, moved); got != conversations {
			t.Errorf("%s, migrate left %d conversations at the time of the reply, want %d", when, got, conversations)
		}
		if got := migrateRead[int](t, db, receipts); got != written {
			t.Errorf("%s, migrate left %d receipts, want %d", when, got, written)
		}
	}
	migrateSQL(t, db, `
		insert into comments (id, direct_session_id, author, body, created_at)
		values ('00000000-0000-4000-8000-000000000011', 's1', '{"kind":"user","id":"operator@example.com"}', 'Is it lit?', '2026-12-01T09:00:00Z');
		insert into comments (id, direct_session_id, reply_to, author, body, created_at)
		values ('00000000-0000-4000-8000-000000000012', 's1', '00000000-0000-4000-8000-000000000011', '{"kind":"session","id":"s1"}', 'It is.', '2026-12-01T09:01:00Z');
		insert into user_agent_reply_read (login, session_id, reply_id) values ('operator@example.com', 's1', '00000000-0000-4000-8000-000000000012');
		delete from release_pass_receipts where pass = 'read-replies-fold';`)
	want("with no receipt", 1, 1)
	migrateSQL(t, db, `
		delete from user_threads where login = 'operator@example.com';
		update release_pass_receipts set build = 'the-release-before' where pass = 'read-replies-fold';`)
	want("with the receipt of an earlier release", 0, 2)
	migrateSQL(t, db, `
		drop table user_agent_reply_read cascade;
		delete from release_pass_receipts where pass = 'read-replies-fold';`)
	want("without the list", 0, 1)
}

const (
	attemptKeyCutoverRows = 258
	attemptKeyCutoverGate = 729012
)

func TestAttemptKeyListsWaitForMigrateAndStepOffToFinishTheFill(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	env["DISPATCH_SIGNING_KEY"] = "attempt-key-cutover-fixture-signing-key"
	releaseResult(t, env, 0, "", "migrate")
	seedAttemptKeyCutover(t, db)
	migrateSQL(t, db, fmt.Sprintf(`
		create function hold_attempt_key_cutover() returns trigger language plpgsql as $$
		begin
			perform set_config('lock_timeout', '0', true);
			perform pg_advisory_xact_lock(%d::bigint);
			return null;
		end $$;
		create trigger hold_attempt_key_cutover after insert on workflow_task_attempt_keys
			for each row when (new.id = '%s') execute function hold_attempt_key_cutover()`,
		attemptKeyCutoverGate, attemptKeyCutoverID(257)))
	ctx := testwait.Context(t)
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, int64(attemptKeyCutoverGate)); err != nil {
		t.Fatal(err)
	}

	on := stepProcess(t, db, env)
	const missing = "pass workflow-task-attempt-keys-fill"
	on.awaitLoggedLine(t, on.listeningWant())
	testwait.Eventually(t, "/readyz to name the owed attempt key fill", func() bool {
		got := readReadyz(t, on.url(""), 2*time.Second)
		if got.matches(nil) {
			t.Fatal("step-on reported ready before migrate ran the attempt key fill")
		}
		return got.matches([]string{missing})
	})
	runner := startReleaseCommand(t, env, "migrate")
	const insert = "%insert into public.workflow_task_attempt_keys%"
	waitForReleaseLock(t, db, "advisory", insert, 1, runner)
	firstBatch := func() {
		t.Helper()
		if !migrateRead[bool](t, db, `select not done and after_issue_key = 'REL-1' and after_id = $1::text::uuid
			and ceiling_issue_key = 'REL-1' and ceiling_id = $2::text::uuid
			and (select count(*) from workflow_task_attempt_keys) = 256
			from workflow_task_attempt_keys_fill where singleton`, attemptKeyCutoverID(256), attemptKeyCutoverID(attemptKeyCutoverRows)) {
			t.Fatal("only the first 256 keys and their cursor must be committed while the later batch is held")
		}
	}
	firstBatch()
	requireAttemptKeyListsStarting(t, on)
	waitReadyz(t, on, missing)

	fillPID := migrateRead[int32](t, db, `select pid from pg_stat_activity where datname = current_database()
		and query like $1 and $2::integer = any(pg_blocking_pids(pid))`, insert, storetest.ConnOf(holder).PgConn().PID())
	if err := runner.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	releaseProcessExit(t, runner, -1)
	if !migrateRead[bool](t, db, `select not exists (select from pg_stat_activity where pid = $1
		and datname = current_database() and $2::integer = any(pg_blocking_pids(pid)))
		or pg_terminate_backend($1, 5000)`, fillPID, storetest.ConnOf(holder).PgConn().PID()) {
		t.Fatal("the stopped migrate process still holds its uncommitted batch")
	}
	firstBatch()
	migrateSQL(t, db, fmt.Sprintf(`
		create function refuse_attempt_key_replay() returns trigger language plpgsql as $$
		begin
			raise exception 'resumed fill replayed a committed attempt key';
		end $$;
		create trigger refuse_attempt_key_replay before insert on workflow_task_attempt_keys
			for each row when (new.id <= '%s') execute function refuse_attempt_key_replay()`, attemptKeyCutoverID(256)))

	offEnv := maps.Clone(env)
	offEnv["DISPATCH_MIGRATE_STEP"] = "off"
	off := stepProcess(t, db, offEnv)
	testwait.Eventually(t, "step-off to resume at the held attempt key batch", func() bool {
		if off.listening() {
			t.Fatalf("step-off listened before completing the attempt key fill:\n%s", off.Output)
		}
		select {
		case <-off.Exited:
			t.Fatalf("step-off exited before resuming the attempt key fill:\n%s", off.Output)
		default:
		}
		return migrateRead[bool](t, db, `select exists (select from pg_stat_activity where datname = current_database()
			and query like $1 and $2::integer = any(pg_blocking_pids(pid)))`, insert, storetest.ConnOf(holder).PgConn().PID())
	})
	firstBatch()
	if got := readReadyz(t, off.url(""), 250*time.Millisecond); got.Err == nil || off.listening() {
		t.Fatalf("step-off served before the attempt key fill committed: %+v\n%s", got, off.Output)
	}
	requireAttemptKeyListsStarting(t, on)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitReadyz(t, off)
	waitReadyz(t, on)
	requireAttemptKeyListsReady(t, on)
	requireAttemptKeyListsReady(t, off)
}

func attemptKeyCutoverID(n int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
}

func seedAttemptKeyCutover(t *testing.T, db *store.Store) {
	t.Helper()
	migrateSQL(t, db, migrateProject)
	const planID = "00000000-0000-4000-9000-000000000001"
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		_, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
			ID: planID, Issue: "REL-1", Generation: new(int64(1)), Source: new(workflowstore.PlanSourceDefault),
			Tasks: []workflowstore.PlanTask{{ID: "work", Role: "implementer"}},
		}, model.Actor{Kind: "session", ID: "legacy-writer", Proven: true}, time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
		return err
	}); err != nil {
		t.Fatalf("seed the attempt issue's plan: %v", err)
	}
	migrateSQL(t, db, `insert into workflow_task_slots (issue_key, task_key, task_id)
		values ('REL-1', 'default/work', 'work') on conflict (issue_key, task_key) do nothing`)
	migrateSQL(t, db, `
		with copies as (
			select n, ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid as id
			from generate_series(1, $2::int) n
		), attempts as (
			insert into workflow_task_attempts
				(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
			select 'REL-1', id, 'default/work', 'work', gen_random_uuid(), 'REL', $1, 0,
			       '{"id":"work","role":"implementer","type":"implementer"}'::jsonb,
			       '2026-01-02 UTC'::timestamptz + ($2::int - n) * interval '1 second'
			from copies returning id
		)
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		select 'REL-1', a.id, 1, 'work', 'step', 1, c.n, 'worker-' || c.n, gen_random_uuid()
		from attempts a join copies c on c.id = a.id`, planID, attemptKeyCutoverRows)
	migrateSQL(t, db, `truncate workflow_task_attempt_keys, workflow_task_attempt_keys_fill;
		insert into workflow_task_attempt_keys_fill default values`)
}

var attemptKeyListPaths = [...]string{
	"/api/v2/issues?key=REL-1&include=steps",
	"/api/v2/projects/REL/issues?key=REL-1&include=steps",
}

func requireAttemptKeyListsStarting(t *testing.T, p *dispatchProcess) {
	t.Helper()
	for _, path := range attemptKeyListPaths {
		answer := p.send(t, http.MethodGet, path, "", asUser("operator@example.com"))
		var body map[string]json.RawMessage
		if err := json.Unmarshal(answer.body, &body); err != nil || answer.status != http.StatusServiceUnavailable ||
			string(body["code"]) != `"NOT_READY"` || body["items"] != nil || body["steps"] != nil ||
			body["step_count"] != nil || body["total"] != nil || body["limit"] != nil || body["offset"] != nil {
			t.Fatalf("%s during attempt key fill = %s, want 503 NOT_READY without a page: %v", path, answer, err)
		}
	}
}

func requireAttemptKeyListsReady(t *testing.T, p *dispatchProcess) {
	t.Helper()
	login := asUser("operator@example.com")
	dedicated := p.send(t, http.MethodGet, "/api/v2/issues/REL-1/steps?limit=200", "", login)
	var steps struct {
		Items []json.RawMessage `json:"items"`
		Total int               `json:"total"`
	}
	if err := json.Unmarshal(dedicated.body, &steps); err != nil ||
		dedicated.status != http.StatusOK || steps.Total != attemptKeyCutoverRows || len(steps.Items) != 200 {
		t.Fatalf("dedicated steps after fill = %s, want 200 of %d records: %v", dedicated, attemptKeyCutoverRows, err)
	}
	for i, item := range steps.Items {
		var step struct{ ID string }
		want := attemptKeyCutoverID(attemptKeyCutoverRows - i)
		if err := json.Unmarshal(item, &step); err != nil || step.ID != want {
			t.Fatalf("dedicated step at %d = %s, want %s: %v", i, item, want, err)
		}
	}
	for _, path := range attemptKeyListPaths {
		answer := p.send(t, http.MethodGet, path, "", login)
		var page struct {
			Items []struct {
				Key       string
				Steps     []json.RawMessage
				StepCount int `json:"step_count"`
			}
		}
		if err := json.Unmarshal(answer.body, &page); err != nil || answer.status != http.StatusOK ||
			len(page.Items) != 1 || page.Items[0].Key != "REL-1" || page.Items[0].StepCount != steps.Total ||
			!slices.EqualFunc(page.Items[0].Steps, steps.Items, func(a, b json.RawMessage) bool { return string(a) == string(b) }) {
			t.Fatalf("%s after fill = %s, want REL-1 with the dedicated ordered prefix and total %d: %v", path, answer, steps.Total, err)
		}
	}
}

func TestReadyzNamesEveryMissingPrerequisiteAtOnce(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	listRepairProject(t, db, env)
	releaseResult(t, env, 0, "", "migrate")
	missing := []string{removeMiddleMigration(t, db)}
	for _, pass := range releasePasses {
		row := releasePassFixtureFor(t, pass.Name)
		migrateSQL(t, db, row.change)
		missing = append(missing, row.missing)
	}
	p := stepProcess(t, db, env)
	waitReadyz(t, p, missing...)
	requireStartingRoutes(t, p)
}

var refreshTokensRetiredLine = logLine("dispatch: retired the refresh tokens stored in plain text")

//nolint:paralleltest // requireReadyz must read /readyz within one second.
func TestReadyzWaitsForThisProcessToJoinTheRegistry(t *testing.T) {
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	unlock := holdServingRegistry(t, db)
	p := stepProcess(t, db, env)
	waitReadyz(t, p, "registry")
	requireStartingRoutes(t, p)
	releaseWaitSnapshot(t, env, 0, "")
	requireReadyz(t, p.url(""), time.Second, "registry")
	if p.loggedLine(refreshTokensRetiredLine) {
		t.Fatal("a boot repair ran before registration")
	}
	unlock()
	waitReadyz(t, p)
	p.awaitLoggedLine(t, refreshTokensRetiredLine)
}

func TestReadyzNamesTheDatabaseWhileItWaitsToRegister(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	unlock := holdServingRegistry(t, db)
	var blocked outage
	stepPostgresProxy(t, env, &blocked)
	p := stepProcess(t, db, env)
	waitReadyz(t, p, "registry")
	waitForReleaseLock(t, db, "advisory", "%pg_advisory_xact_lock($1)%", 1, p.Process)

	blocked.Store(true)
	waitReadyz(t, p, "registry", "database")
	blocked.Store(false)
	waitReadyz(t, p, "registry")
	unlock()
	waitReadyz(t, p)
}

func TestAStepOnProcessWhoseRegistrationConnectionDropsRegistersOnceTheDatabaseIsBack(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	unlock := holdServingRegistry(t, db)
	link := cuttablePostgres(t, env)
	p := stepProcess(t, db, env)
	waitReadyz(t, p, "registry")
	waitForReleaseLock(t, db, "advisory", "%pg_advisory_xact_lock($1)%", 1, p.Process)

	link.cut()
	waitReadyz(t, p, "registry", "database")
	link.restore()
	waitReadyz(t, p, "registry")
	unlock()
	waitReadyz(t, p)
}

//nolint:paralleltest // each of its reads of /readyz is held to requireReadyz's one second, a wall-clock bound the parallel tests' load could break.
func TestAStepOnProcessWithoutADashboardKeepsTheDatabaseDiagnosticUntilItsRegistrationConnectionRecovers(t *testing.T) {
	db := storetest.Open(t)
	env := map[string]string{
		"DISPATCH_WEB_DIST": t.TempDir(), "DISPATCH_MIGRATE_STEP": "on",
		"DATABASE_URL": db.Pool.Config().ConnString(),
	}
	releaseResult(t, env, 0, "", "migrate")
	unlock := holdServingRegistry(t, db)
	dsn, err := url.Parse(env["DATABASE_URL"])
	if err != nil {
		t.Fatal("the test database URL does not parse")
	}
	upstream := dsn.Host
	link := &postgresLink{open: map[net.Conn]struct{}{}}
	var blocked outage
	var healthDials atomic.Int64
	release := make(chan struct{})
	var once sync.Once
	restore := func() {
		link.restore()
		blocked.Store(false)
		once.Do(func() { close(release) })
	}
	defer restore()
	dsn.Host = listenPostgresProxy(t, func(client net.Conn) {
		defer func() { _ = client.Close() }()
		if !blocked.Load() {
			link.serve(client, upstream)
			return
		}
		first := readPostgresFirstMessage(client)
		switch slowPostgresFirstMessage(first) {
		case postgresDelay:
			healthDials.Add(1)
		case postgresRejectSSL, postgresInvalid:
			return
		}
		select {
		case <-release:
		case <-t.Context().Done():
			return
		}
		link.serve(client, upstream, first...)
	})
	env["DATABASE_URL"] = releaseDSN(t, dsn.String(), "connect_timeout", fmt.Sprint(readinessPollTimeout.Seconds()))
	p := stepProcess(t, db, env)
	waitReadyz(t, p, "registry")
	waitForReleaseLock(t, db, "advisory", "%pg_advisory_xact_lock($1)%", 1, p.Process)

	blocked.Store(true)
	link.cut()
	p.awaitLoggedLine(t, logLine("dispatch: database connection failed during registration; retrying"))
	waitReadyz(t, p, "registry", "database")
	dialled := healthDials.Load()
	testwait.Until(t, "three more dials for the health pool's one connection, each held until it times out: the registration sleeps between two of its own, so one is a readiness poll's, and it has ended", func() (int64, bool) {
		requireReadyz(t, p.url(""), time.Second, "registry", "database")
		dials := healthDials.Load() - dialled
		return dials, dials >= 3
	})
	requireStartingRoutes(t, p)
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 0 {
		t.Fatalf("%d processes registered during the outage, want 0", n)
	}

	restore()
	waitReadyz(t, p, "registry")
	unlock()
	waitReadyz(t, p)
	p.waitHealthy(t)
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 1 {
		t.Fatalf("%d processes registered after recovery, want 1", n)
	}
}

type postgresLink struct {
	mu     sync.Mutex
	cutOff bool
	open   map[net.Conn]struct{}
}

func cuttablePostgres(t *testing.T, env map[string]string) *postgresLink {
	t.Helper()
	dsn, err := url.Parse(env["DATABASE_URL"])
	if err != nil {
		t.Fatal("the test database URL does not parse")
	}
	upstream := dsn.Host
	link := &postgresLink{open: map[net.Conn]struct{}{}}
	dsn.Host = listenPostgresProxy(t, func(client net.Conn) { link.serve(client, upstream) })
	env["DATABASE_URL"] = releaseDSN(t, dsn.String(), "connect_timeout", "2")
	t.Cleanup(link.restore)
	return link
}

func (l *postgresLink) serve(client net.Conn, upstream string, read ...byte) {
	server, err := net.Dial("tcp", upstream)
	if err != nil {
		_ = client.Close()
		return
	}
	if !l.hold(client, server) {
		_ = client.Close()
		_ = server.Close()
		return
	}
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(server, io.MultiReader(bytes.NewReader(read), client))
		done <- struct{}{}
	}()
	go func() { _, _ = io.Copy(client, server); done <- struct{}{} }()
	<-done
	l.drop(client, server)
}

func (l *postgresLink) hold(conns ...net.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cutOff {
		return false
	}
	for _, conn := range conns {
		l.open[conn] = struct{}{}
	}
	return true
}

func (l *postgresLink) drop(conns ...net.Conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, conn := range conns {
		delete(l.open, conn)
		_ = conn.Close()
	}
}

func (l *postgresLink) cut() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cutOff = true
	for conn := range l.open {
		_ = conn.Close()
	}
	clear(l.open)
}

func (l *postgresLink) restore() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cutOff = false
}

func TestReadyzNamesThisBuildsAssetsPrunedWhileItWaitsToRegister(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	unlock := holdServingRegistry(t, db)
	p := stepProcess(t, db, env)
	waitReadyz(t, p, "registry")
	migrateSQL(t, db, `delete from dashboard_builds`)
	waitReadyz(t, p, "registry", "assets")
	requireStartingRoutes(t, p)
	if _, err := dashboard.Publish(t.Context(), db.Pool, env["DISPATCH_WEB_DIST"]); err != nil {
		t.Fatal(err)
	}
	waitReadyz(t, p, "registry")
	unlock()
	waitReadyz(t, p)
}

func TestAProcessDoesNotRegisterWhileItsAssetsAreGone(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	seedReleaseFill(t, db, 1)
	migrateSQL(t, db, `update search_items_bm25_terms_fill set kind = '', id = '', done = false, completed_at = null`)
	unlock := holdServingRegistry(t, db)
	p := stepProcess(t, db, env)
	waitForReleaseLock(t, db, "advisory", "%pg_advisory_xact_lock($1)%", 1, p.Process)
	waitReadyz(t, p, "registry")
	migrateSQL(t, db, `delete from dashboard_builds`)
	waitReadyz(t, p, "registry", "assets")
	unlock()

	testwait.Eventually(t, "admission to refuse while the assets are absent", func() bool {
		if p.Output.Lines("dispatch: registered this server process") != "" {
			t.Fatal("the candidate registered while its assets were absent")
		}
		return p.Output.Lines("dispatch: waiting for this build's dashboard assets to register") != ""
	})
	requireReadyz(t, p.url(""), time.Second, "registry", "assets")
	requireStartingRoutes(t, p)
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 0 {
		t.Fatalf("%d processes registered without their build's assets", n)
	}
	if p.loggedLine(refreshTokensRetiredLine) {
		t.Error("a boot repair ran while the assets were absent")
	}
	if migrateRead[bool](t, db, `select done from search_items_bm25_terms_fill`) {
		t.Error("the BM25 counts fill ran while the assets were absent")
	}

	releaseResult(t, env, 0, "", "migrate")
	waitReadyz(t, p)
	requireServedAsset(t, p)
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 1 {
		t.Errorf("registered processes after publish = %d, want 1", n)
	}
	testwait.Eventually(t, "the repairs and the BM25 counts fill to run after registration", func() bool {
		return migrateRead[bool](t, db, `select done from search_items_bm25_terms_fill`) && p.loggedLine(refreshTokensRetiredLine)
	})
}

func TestAProcessRollsBackRegistrationWhenAnOlderPruneDeletesItsBuild(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	ctx := testwait.Context(t)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `delete from dashboard_builds`); err != nil {
		t.Fatal(err)
	}
	var blocker int
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	p := stepProcess(t, db, env)
	testwait.Eventually(t, "the registration stamp to wait on the older prune's row lock", func() bool {
		if p.Output.Lines("dispatch: registered this server process") != "" {
			t.Fatal("the candidate registered before updating its build's serving start")
		}
		return migrateRead[bool](t, db, `select exists (
			select from pg_stat_activity where datname = current_database()
			  and query like '%update dashboard_builds%last_started_at%'
			  and $1 = any(pg_blocking_pids(pid)))`, blocker)
	})
	requireStartingRoutes(t, p)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	p.WaitForOutput(t, "dispatch: waiting for this build's dashboard assets to register")
	waitReadyz(t, p, "registry", "assets")
	requireStartingRoutes(t, p)
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 0 {
		t.Fatalf("registration committed %d process rows after the build disappeared", n)
	}
	releaseResult(t, env, 0, "", "migrate")
	waitReadyz(t, p)
	requireServedAsset(t, p)
	if n := migrateRead[int](t, db, `select count(*) from server_processes`); n != 1 {
		t.Errorf("registered processes after publish = %d, want 1", n)
	}
}

//nolint:paralleltest // it holds steps to wall-clock bounds load could break: the /healthz client's 5 s timeout around the held bucket's two-second file-store probe, and requireReadyz's one second while that probe is held.
func TestReadyzAnswersWithinASecondWhileTheFileStoreProbeIsHeld(t *testing.T) {
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	var calls atomic.Int64
	started := make(chan struct{})
	bucket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if calls.Add(1) == 1 {
			close(started)
		}
		<-r.Context().Done()
	}))
	t.Cleanup(bucket.Close)
	env["DISPATCH_FILE_STORE_BUCKET"] = "test-probe"
	env["AWS_ENDPOINT_URL_S3"] = bucket.URL
	env["AWS_REGION"] = "us-east-1"
	env["AWS_ACCESS_KEY_ID"] = "test-access-key"
	env["AWS_SECRET_ACCESS_KEY"] = "test-secret-key"
	env["AWS_EC2_METADATA_DISABLED"] = "true"
	env["DISPATCH_TEST_EMBEDDER_OFF"] = "1"
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	if n := calls.Load(); n != 0 {
		t.Fatalf("/readyz made %d bucket calls before /healthz", n)
	}
	type healthResult struct {
		Status int
		Body   map[string]any
		Err    error
	}
	health := make(chan healthResult, 1)
	go func() {
		res, err := (&http.Client{Timeout: 5 * time.Second}).Get(p.url("/healthz"))
		if err != nil {
			health <- healthResult{Err: err}
			return
		}
		defer func() { _ = res.Body.Close() }()
		var body map[string]any
		err = json.NewDecoder(res.Body).Decode(&body)
		health <- healthResult{res.StatusCode, body, err}
	}()
	testwait.Receive(t, "the file-store probe to reach HeadBucket", started)
	requireReadyz(t, p.url(""), time.Second)
	if n := calls.Load(); n != 1 {
		t.Errorf("bucket calls = %d, want only the outstanding /healthz call", n)
	}
	if got := testwait.Receive(t, "the held health probe to answer", health); got.Err != nil || got.Status != http.StatusOK || got.Body["files"] != false || got.Body["db"] != true {
		t.Fatalf("/healthz with a stalled bucket = %+v, want 200 with files false and db true", got)
	}
}

func TestReadyzAnswersWhileEveryPooledConnectionIsHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := storetest.Open(t).Pool.Config().Copy()
	config.MaxConns = 4
	shared, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a four-connection shared pool: %v", err)
	}
	database := &store.Store{Pool: store.NewPool(shared)}
	t.Cleanup(database.Pool.Close)
	for held := int32(0); held < database.Pool.Config().MaxConns; held++ {
		connection, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("hold pooled connection %d: %v", held, err)
		}
		defer connection.Release()
	}

	server := httptest.NewServer(dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, issuers{}, nil))
	defer server.Close()
	requireReadyz(t, server.URL, time.Second)
}

//nolint:paralleltest // the prerequisite read must end inside /readyz's one-second bound (readyzTimeout) after a lock it waits for is released: a wall-clock bound load could break.
func TestAProbeWhoseClientLeavesKeepsThePrerequisiteReadsConnection(t *testing.T) {
	ctx := context.Background()
	watch := storetest.Open(t)
	config := watch.Pool.Config().Copy()
	config.MaxConns = 1
	shared, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a one-connection shared pool: %v", err)
	}
	database := &store.Store{Pool: store.NewPool(shared)}
	t.Cleanup(database.Pool.Close)
	backend := func() (pid uint32) {
		t.Helper()
		if err := shared.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatalf("read the shared pool's backend: %v", err)
		}
		return pid
	}
	read, dialed := backend(), shared.Stat().NewConnsCount()

	held, err := watch.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the lock: %v", err)
	}
	defer func() { _ = held.Rollback(ctx) }()
	if _, err := held.Exec(ctx, `lock table schema_migrations in access exclusive mode`); err != nil {
		t.Fatalf("hold the table the prerequisite read waits for: %v", err)
	}
	probe, leave := context.WithCancel(ctx)
	defer leave()
	answer := httptest.NewRecorder()
	answered := make(chan struct{}, 1)
	go func() {
		readyzHandler(database, &readiness.Build{}, nil, nil)(answer, httptest.NewRequestWithContext(probe, http.MethodGet, "/readyz", nil))
		answered <- struct{}{}
	}()
	testwait.UntilBeforeAnswer(t, "the prerequisite read waits for the held table", "the probe", answered, func() (bool, bool) {
		var waiting bool
		if err := watch.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = $1 and not granted)`, read).Scan(&waiting); err != nil {
			t.Fatalf("read the prerequisite read's locks: %v", err)
		}
		return waiting, waiting
	})
	leave()
	if err := held.Rollback(ctx); err != nil {
		t.Fatalf("release the held table: %v", err)
	}
	testwait.Receive(t, "the probe's answer", answered)

	if after := backend(); after != read {
		t.Errorf("the shared pool's next statement ran on backend %d, want %d, the one the probe read on", after, read)
	}
	if after := shared.Stat().NewConnsCount(); after != dialed {
		t.Errorf("the shared pool dialed %d connections after the client left, want none", after-dialed)
	}
	if strings.Contains(answer.Body.String(), `"database"`) {
		t.Errorf("the probe answered %s, want the prerequisites it read: its read ended with the client's connection", answer.Body.String())
	}
}

//nolint:paralleltest // the held probe must end at /readyz's one-second health bound (readyzTimeout) inside requireReadyz's two seconds, and the next probe must answer within one second while the first probe's connection is still held: wall-clock bounds load could break.
func TestReadyzRecoversOnTheNextProbeWhileTheTimedOutConnectionIsHeld(t *testing.T) {
	gate := storetest.NewStatementGate()
	database, link := storetest.LinkedStore(t, storetest.Open(t), gate)
	server := httptest.NewServer(dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, issuers{}, nil))
	defer server.Close()
	requireReadyz(t, server.URL, time.Second)

	connections := make(chan *pgx.Conn, 1)
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "select 1" }, func(_ context.Context, conn *pgx.Conn) {
		t.Cleanup(link.Hold(t, conn))
		connections <- conn
	})
	requireReadyz(t, server.URL, 2*time.Second, "database")
	testwait.Receive(t, "the failed readiness probe's health connection", connections)
	requireReadyz(t, server.URL, time.Second)
}

func TestReadyzIsReadyOverADatabaseANewerBuildMigratedFurther(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	migrateSQL(t, db, `insert into schema_migrations (version) select max(version) + 1 from schema_migrations`)
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	requireServedAsset(t, p)
}

//nolint:paralleltest // it holds a step to a wall-clock bound load could break: checkReadyzDatabaseLoss's 1200 ms for /readyz around the server's one-second health ping (readyzTimeout) while the database is black-holed.
func TestAReadyServerTurnsNotReadyWhileTheDatabaseIsUnreachable(t *testing.T) {
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	releaseResult(t, env, 0, "", "migrate")
	var blocked outage
	stepPostgresProxy(t, env, &blocked)
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	checkReadyzDatabaseLoss(t, p, &blocked)
}

func checkReadyzDatabaseLoss(t *testing.T, p *dispatchProcess, blocked *outage) {
	t.Helper()
	blocked.Store(true)
	requireReadyz(t, p.url(""), 1200*time.Millisecond, "database")
	blocked.Store(false)
	waitReadyz(t, p)
}

func TestAStepOffServerAnswersReadyzOnceItListens(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	p := startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{WebDist: migrateDashboard(t)})
	waitReadyz(t, p)
	requireServedAsset(t, p)
	p.call(t, http.MethodGet, "/livez", "", http.StatusNoContent)
}

//nolint:paralleltest // it holds /readyz to 1200 ms around the server's one-second health ping (checkReadyzDatabaseLoss); load could break that bound.
func TestAReadyServerReadsNoReleasePrerequisiteAgain(t *testing.T) {
	db := storetest.Open(t)
	env := stepEnvironment(t, db)
	listRepairProject(t, db, env)
	releaseResult(t, env, 0, "", "migrate")
	nameServerConnections(t, env)
	var blocked outage
	stepPostgresProxy(t, env, &blocked)
	env["DISPATCH_PPROF_PORT"] = "0"
	p := stepProcessThatPolledUntilReady(t, db, env)

	tables := []string{"release_pass_receipts", "dashboard_build_assets"}
	readScans := func() map[string]int64 {
		return postgresTableStats(t, db, `seq_scan + coalesce(idx_scan, 0)`, tables)
	}
	endServerConnectionsToReportStats(t, db)
	before := readScans()
	for _, table := range tables {
		if before[table] == 0 {
			t.Fatalf("%s: no scans recorded for prerequisite read", table)
		}
	}
	awaitNoReleaseWork(t, p)
	waitReadyz(t, p)
	for range 20 {
		requireReadyz(t, p.url(""), time.Second)
	}
	checkReadyzDatabaseLoss(t, p, &blocked)
	awaitNoReleaseWork(t, p)
	stopToReportStats(t, db, p)
	after := readScans()
	t.Logf("Postgres release prerequisite scans: before %v; after %v", before, after)
	assertTableStatsUnchanged(t, before, after)
}

func requireServedAsset(t *testing.T, p *dispatchProcess) {
	t.Helper()
	if body := p.call(t, http.MethodGet, releaseAssetPath, "", http.StatusOK); string(body) != "console.log('release');" {
		t.Fatalf("served asset = %q", body)
	}
}

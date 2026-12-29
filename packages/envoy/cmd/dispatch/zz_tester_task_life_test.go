package main

// The INFRA-7307 tester's served drive of one task's life over HTTP, with no fence and across raises.
// Scratch: never committed.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TestZZTesterTaskLife takes, launches, observes and reports a task as P's daemon, first with no
// fence raised and no Legion-Epoch, then across raises. Below the fence every write is refused and
// stores nothing; the new leader's repeat of it is taken. A raise that commits while a report's kept
// refusal, or a checked admission, is being stored refuses it and leaves nothing under its key.
func TestZZTesterTaskLife(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	issue, _ := p.createIssueIn(t, P, "Tester: an issue whose tasks a daemon runs", "Body.\n")
	pool := s.database.Pool
	base := "/api/v2/issues/" + issue
	send := func(method, path, key, epoch string, body any) httpAnswer {
		bare := path
		for i := range path {
			if path[i] == '?' {
				bare = path[:i]
				break
			}
		}
		signed := s.daemon.Signed(t, method, servedFenceOrigin+bare, servedDaemonToken(P))
		header := http.Header{}
		header.Set("Authorization", signed.Header.Get("Authorization"))
		header.Set("DPoP", signed.Header.Get("DPoP"))
		if key != "" {
			header.Set("Idempotency-Key", key)
		}
		if epoch != "" {
			header.Set(contracts.LegionEpochHeader, epoch)
		}
		return p.send(t, method, path, tJSON(t, body), header)
	}
	count := func(q string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	kept := func(key string) int {
		return count(`select count(*) from request_keys where idempotency_key = $1`, key) +
			count(`select count(*) from workflow_run_report_refusals where request_key = $1`, key) +
			count(`select count(*) from workflow_run_report_acceptances where request_key = $1`, key)
	}
	refusals := func(key string) int {
		return count(`select count(*) from workflow_run_report_refusals where request_key = $1`, key)
	}
	want := func(what string, got httpAnswer, status int, code string) {
		t.Helper()
		t.Logf("OBS %s -> %d %s replayed %q", what, got.status, got.code(), got.header.Get("Idempotency-Replayed"))
		if got.status != status || got.code() != code {
			t.Fatalf("FAIL %s answered %s, want %d %q", what, got, status, code)
		}
	}
	person := asUser(dispatchTestLogin)
	want("a person hands the issue over", p.send(t, http.MethodPatch, "/api/v1/issues/"+issue, tJSON(t, map[string]any{"labels_add": []string{"legion"}, "status": "in_progress"}), person), 200, "")
	want("the plan, no fence", send(http.MethodPut, base+"/plans/"+uuid.NewString(), "", "", map[string]any{
		"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "first", "role": "implementer"}, {"id": "second", "role": "implementer"}},
	}), 200, "")
	revision := func(task string) int64 {
		t.Helper()
		answer := p.send(t, http.MethodGet, base+"/workflow", "", person)
		var state struct {
			Tasks []struct {
				ID       string `json:"id"`
				Key      string `json:"key"`
				Revision int64  `json:"readiness_revision"`
			} `json:"tasks"`
		}
		if err := json.Unmarshal(answer.body, &state); err != nil {
			t.Fatalf("read the workflow: %s: %v", answer, err)
		}
		for _, slot := range state.Tasks {
			if slot.ID == task || slot.Key == task {
				return slot.Revision
			}
		}
		t.Fatalf("no task %s in %s", task, answer)
		return 0
	}
	const head = "0123456789abcdef0123456789abcdef01234567"
	facts := func(binding, session string) map[string]any {
		return map[string]any{"launch": 1, "binding_id": binding, "session": session, "summary": "Finished", "commit": head, "body": "{}"}
	}
	field := func(got httpAnswer, name string) string {
		t.Helper()
		var all map[string]any
		if err := json.Unmarshal(got.body, &all); err != nil {
			t.Fatal(err)
		}
		value, _ := all[name].(string)
		return value
	}

	// One task with no fence raised and no header, as a daemon of today sends it.
	team, session, binding := uuid.NewString(), "session-"+uuid.NewString(), uuid.NewString()
	grant := send(http.MethodPost, base+"/tasks/first/take", "", "", map[string]any{"team_run": team, "request_id": uuid.NewString(), "readiness_revision": revision("first")})
	want("take, no fence", grant, 200, "")
	attempt := field(grant, "attempt")
	launch := base + "/runs/" + attempt + "/launches/1"
	bound := send(http.MethodPut, launch+"?report_write_route=reports", "", "", map[string]any{"team_run": team, "session": session, "binding_id": binding, "readiness_revision": revision("first")})
	want("launch, no fence", bound, 200, "")
	if field(bound, "report_write_route") != "reports" {
		t.Fatalf("FAIL the launch answered %s, want the report route reports", bound)
	}
	want("execution, no fence", send(http.MethodPut, launch+"/execution", "", "", map[string]any{"team_run": team, "binding_id": binding, "execution_model": "anthropic/claude-opus-5-5"}), 200, "")
	key := "tester-report-" + uuid.NewString()
	first := send(http.MethodPut, base+"/runs/"+attempt+"/reports", key, "", facts(binding, session))
	want("report, no fence", first, 200, "")
	again := send(http.MethodPut, base+"/runs/"+attempt+"/reports", key, "", facts(binding, session))
	want("the report's repeat, no fence", again, 200, "")
	if field(first, "status") != "accepted" || field(first, "id") == "" || field(again, "id") != field(first, "id") || again.header.Get("Idempotency-Replayed") == "" {
		t.Fatalf("FAIL the report answered %s and its repeat %s, want one accepted receipt, the second replayed", first, again)
	}

	// The second task across a raise: each write is refused at P/1 with nothing stored, then taken at P/2.
	s.raise(t, P, 2)
	across := func(what, method, path, key string, body any) httpAnswer {
		t.Helper()
		before := tSettled(t, s.database)
		want(what+" at P/1", send(method, path, key, P+"/1", body), 409, "STALE_EPOCH")
		judged, _, detail := tDiff(before, tSnap(t, s.database))
		if len(judged) != 0 || key != "" && kept(key) != 0 {
			t.Fatalf("FAIL %s at P/1 changed %v and kept %d rows of its key\n%s", what, judged, kept(key), detail)
		}
		got := send(method, path, key, P+"/2", body)
		want(what+" at P/2", got, 200, "")
		return got
	}
	team, session, binding = uuid.NewString(), "session-"+uuid.NewString(), uuid.NewString()
	attempt = field(across("take", http.MethodPost, base+"/tasks/second/take", "", map[string]any{"team_run": team, "request_id": uuid.NewString(), "readiness_revision": revision("second")}), "attempt")
	launch = base + "/runs/" + attempt + "/launches/1"
	reports := base + "/runs/" + attempt + "/reports"
	across("launch", http.MethodPut, launch+"?report_write_route=reports", "", map[string]any{"team_run": team, "session": session, "binding_id": binding, "readiness_revision": revision("second")})
	across("execution", http.MethodPut, launch+"/execution", "", map[string]any{"team_run": team, "binding_id": binding, "execution_model": "anthropic/claude-opus-5-5"})

	// cut holds a lock the write waits on, raises the fence while it waits, and lets it go on.
	cut := func(what, hold string, args []any, epoch int64, write func() httpAnswer) httpAnswer {
		t.Helper()
		ctx := context.WithoutCancel(t.Context())
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, hold, args...); err != nil {
			t.Fatal(err)
		}
		answered := make(chan httpAnswer, 1)
		go func() { answered <- write() }()
		for deadline := time.Now().Add(4 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if count(`select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`) > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("INCONCLUSIVE %s never waited on the held lock", what)
			}
		}
		s.raise(t, P, epoch)
		select {
		case early := <-answered:
			t.Fatalf("INCONCLUSIVE %s answered %s before the lock was released", what, early)
		default:
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		return <-answered
	}

	// A report the route itself refuses, and keeps that refusal of, under one key.
	wrong := facts(uuid.NewString(), session)
	key = "tester-refused-report-" + uuid.NewString()
	want("a report the route refuses, at P/1", send(http.MethodPut, reports, key, P+"/1", wrong), 409, "STALE_EPOCH")
	if kept(key) != 0 {
		t.Fatalf("FAIL the refused report at P/1 kept %d rows of its key", kept(key))
	}
	got := cut("the refused report", `lock table workflow_run_report_refusals in exclusive mode`, nil, 3, func() httpAnswer {
		return send(http.MethodPut, reports, key, P+"/2", wrong)
	})
	want("a report the route refuses, cut by the raise to 3", got, 409, "STALE_EPOCH")
	if kept(key) != 0 || got.header.Get("Idempotency-Replayed") != "" {
		t.Fatalf("FAIL the cut report kept %d rows of its key, answer %s", kept(key), got)
	}
	want("the new leader's send of it", send(http.MethodPut, reports, key, P+"/3", wrong), 409, "RUN_REPORT_CONFLICT")
	if refusals(key) != 1 {
		t.Fatalf("FAIL the route's own refusal kept %d rows, want 1", refusals(key))
	}
	repeat := send(http.MethodPut, reports, key, P+"/3", wrong)
	want("the new leader's repeat of it", repeat, 409, "RUN_REPORT_CONFLICT")
	if repeat.header.Get("Idempotency-Replayed") == "" {
		t.Errorf("FAIL the repeat of a kept refusal is not marked replayed: %s", repeat)
	}
	want("the deposed daemon's repeat of a kept refusal", send(http.MethodPut, reports, key, P+"/2", wrong), 409, "STALE_EPOCH")

	key = "tester-second-report-" + uuid.NewString()
	want("the good report at P/2", send(http.MethodPut, reports, key, P+"/2", facts(binding, session)), 409, "STALE_EPOCH")
	if kept(key) != 0 {
		t.Fatalf("FAIL the good report at P/2 kept %d rows of its key", kept(key))
	}
	want("the good report at P/3", send(http.MethodPut, reports, key, P+"/3", facts(binding, session)), 200, "")
}

// TestZZTesterAdmissionCut sends the daemon's checked admission of a todo issue under a key and raises
// the fence while its write waits on the issue's row: it is refused, the issue stays in todo and its
// key keeps nothing; the new leader's send under that key is admitted, and its repeat is replayed.
func TestZZTesterAdmissionCut(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	s.raise(t, P, 2)
	person := asUser(dispatchTestLogin)
	pool := s.database.Pool
	send := func(method, path, key, epoch string, body any) httpAnswer {
		bare := path
		for i := range path {
			if path[i] == '?' {
				bare = path[:i]
				break
			}
		}
		signed := s.daemon.Signed(t, method, servedFenceOrigin+bare, servedDaemonToken(P))
		header := http.Header{}
		header.Set("Authorization", signed.Header.Get("Authorization"))
		header.Set("DPoP", signed.Header.Get("DPoP"))
		if key != "" {
			header.Set("Idempotency-Key", key)
		}
		if epoch != "" {
			header.Set(contracts.LegionEpochHeader, epoch)
		}
		return p.send(t, method, path, tJSON(t, body), header)
	}
	count := func(q string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	kept := func(key string) int {
		return count(`select count(*) from request_keys where idempotency_key = $1`, key) +
			count(`select count(*) from workflow_run_report_refusals where request_key = $1`, key) +
			count(`select count(*) from workflow_run_report_acceptances where request_key = $1`, key)
	}
	want := func(what string, got httpAnswer, status int, code string) {
		t.Helper()
		t.Logf("OBS %s -> %d %s replayed %q", what, got.status, got.code(), got.header.Get("Idempotency-Replayed"))
		if got.status != status || got.code() != code {
			t.Fatalf("FAIL %s answered %s, want %d %q", what, got, status, code)
		}
	}
	// cut holds a lock the write waits on, raises the fence while it waits, and lets it go on.
	cut := func(what, hold string, args []any, epoch int64, write func() httpAnswer) httpAnswer {
		t.Helper()
		ctx := context.WithoutCancel(t.Context())
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, hold, args...); err != nil {
			t.Fatal(err)
		}
		answered := make(chan httpAnswer, 1)
		go func() { answered <- write() }()
		for deadline := time.Now().Add(4 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if count(`select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`) > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("INCONCLUSIVE %s never waited on the held lock", what)
			}
		}
		s.raise(t, P, epoch)
		select {
		case early := <-answered:
			t.Fatalf("INCONCLUSIVE %s answered %s before the lock was released", what, early)
		default:
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		return <-answered
	}

	// A checked admission of a todo issue, cut by a raise, and taken by the new leader under its key.
	waiting, _ := p.createIssueIn(t, P, "Tester: an issue a daemon admits", "Body.\n")
	want("a person hands the second issue over", p.send(t, http.MethodPatch, "/api/v1/issues/"+waiting, tJSON(t, map[string]any{"labels_add": []string{"legion"}, "status": "todo"}), person), 200, "")
	tSettled(t, s.database)
	var sequence int64
	if err := pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, waiting).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	key := "legion:admission:" + uuid.NewString()
	admit := func(epoch string) httpAnswer {
		return send(http.MethodPatch, "/api/v1/issues/"+waiting, key, epoch, map[string]any{"expected_sequence": sequence, "check_admission": true, "status": "in_progress", "actor": servedDaemonActor(P)})
	}
	status := func() (now string) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `select status from issues where key = $1`, waiting).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now
	}
	got := cut("the checked admission", `select from issues where key = $1 for update`, []any{waiting}, 3, func() httpAnswer { return admit(P + "/2") })
	want("a checked admission cut by the raise to 3", got, 409, "STALE_EPOCH")
	if kept(key) != 0 || status() != "todo" {
		t.Fatalf("FAIL the cut admission kept %d rows of its key and left the issue in %s", kept(key), status())
	}
	taken := admit(P + "/3")
	want("the new leader's admission under the same key", taken, 200, "")
	if status() != "in_progress" {
		t.Fatalf("FAIL the new leader's admission left the issue in %s", status())
	}
	replay := admit(P + "/3")
	want("its repeat", replay, 200, "")
	if replay.header.Get("Idempotency-Replayed") == "" {
		t.Errorf("FAIL the admission's repeat is not marked replayed: %s", replay)
	}
	want("the deposed daemon's repeat of the admission", admit(P+"/2"), 409, "STALE_EPOCH")
}

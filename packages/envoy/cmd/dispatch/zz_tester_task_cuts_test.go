package main

// The INFRA-7307 tester's served drive of a raise that commits while a task's write waits to commit.
// Scratch: never committed.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestZZTesterTaskCuts sends each write of a task's life that the daemon's client makes, with a body
// its route takes, and raises P's fence while the write waits on its issue's owner lock. The check
// before the handler has passed it, so only the check at the commit can refuse it: it answers
// 409 STALE_EPOCH, is counted as the transaction's, and changes nothing. The new leader's send of the
// same request is then judged by the route alone.
func TestZZTesterTaskCuts(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	const head = "0123456789abcdef0123456789abcdef01234567"
	p.createProject(t, P, "Tester's project "+P)
	pool := s.database.Pool
	send := func(method, path, key, epoch, binding string, body any) httpAnswer {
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
		if binding != "" {
			header.Set("X-Dispatch-Task-Binding", binding)
		}
		if epoch != "" {
			header.Set(contracts.LegionEpochHeader, epoch)
		}
		text := ""
		if body != nil {
			text = tJSON(t, body)
		}
		return p.send(t, method, path, text, header)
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
	person := asUser(dispatchTestLogin)
	epoch := int64(2)
	s.raise(t, P, epoch)
	at := func(n int64) string { return fmt.Sprintf("%s/%d", P, n) }
	field := func(got httpAnswer, name string) string {
		t.Helper()
		var all map[string]any
		if err := json.Unmarshal(got.body, &all); err != nil {
			t.Fatal(err)
		}
		value, _ := all[name].(string)
		return value
	}
	issueIn := func(title, status string) string {
		t.Helper()
		issue, _ := p.createIssueIn(t, P, title, "Body.\n")
		if got := p.send(t, http.MethodPatch, "/api/v1/issues/"+issue, tJSON(t, map[string]any{"labels_add": []string{"legion"}, "status": status}), person); got.status != 200 {
			t.Fatalf("hand %s over: %s", issue, got)
		}
		return issue
	}
	ok := func(what string, got httpAnswer) httpAnswer {
		t.Helper()
		if got.status != http.StatusOK {
			t.Fatalf("INCONCLUSIVE %s answered %s, want 200", what, got)
		}
		return got
	}
	cuts, caught := 0, 0
	// cut sends one write at the fence, raises the fence while the write waits, and sends it again at
	// the new fence. A route that answers the new leader a refusal of its own names its code.
	cut := func(what, issue, method, path, key, binding string, body any, own ...string) httpAnswer {
		t.Helper()
		cuts++
		ctx := context.WithoutCancel(t.Context())
		before, counted := tSettled(t, s.database), tMetrics(t, s)
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
			t.Fatal(err)
		}
		answered := make(chan httpAnswer, 1)
		sent := epoch
		go func() { answered <- send(method, path, key, at(sent), binding, body) }()
		for deadline := time.Now().Add(4 * time.Second); count(`select count(*) from pg_locks where locktype = 'advisory' and not granted`) == 0; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				tx.Rollback(ctx)
				t.Fatalf("INCONCLUSIVE %s never waited on its issue's lock: %s", what, <-answered)
			}
		}
		epoch++
		s.raise(t, P, epoch)
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		got := <-answered
		judged, _, detail := tDiff(before, tSnap(t, s.database))
		judged = slices.DeleteFunc(judged, func(table string) bool { return table == "legion_fences" })
		checks := tDelta(counted, tMetrics(t, s))
		held := 0
		if key != "" {
			held = kept(key)
		}
		good := got.status == http.StatusConflict && got.code() == "STALE_EPOCH" && len(judged) == 0 && held == 0
		inTransaction := checks["transaction/stale_epoch"] == 1
		t.Logf("OBS %s cut by the raise to %d -> %d %s; checks %v; judged tables %v; key rows %d", what, epoch, got.status, got.code(), checks, judged, held)
		if !good {
			t.Errorf("FAIL %s cut by a raise answered %s, want 409 STALE_EPOCH with nothing stored; judged tables %v, key rows %d\n%s", what, got, judged, held, detail)
		} else if !inTransaction {
			t.Errorf("INCONCLUSIVE %s was not refused at its commit: checks %v", what, checks)
		} else {
			caught++
		}
		after := send(method, path, key, at(epoch), binding, body)
		t.Logf("OBS %s, the new leader's send -> %d %s", what, after.status, after.code())
		if after.status != http.StatusOK && !slices.Contains(own, after.code()) {
			t.Fatalf("FAIL %s, the new leader's send answered %s, want 200 or one of %v", what, after, own)
		}
		return after
	}

	issue := issueIn("Tester: an issue whose tasks a daemon runs", "in_progress")
	base := "/api/v2/issues/" + issue
	names := []string{"reported", "returned", "cancelled", "mismatched", "retired", "released"}
	tasks := []map[string]any{}
	for _, name := range names {
		tasks = append(tasks, map[string]any{"id": name, "role": "implementer", "workspace": "worktree"})
	}
	cut("the task-form plan", issue, http.MethodPut, base+"/plans/"+uuid.NewString(), "", "", map[string]any{"source": "default", "generation": 1, "tasks": tasks})
	slot := func(task string) (key string, revision int64) {
		t.Helper()
		var state struct {
			Tasks []struct {
				ID       string `json:"id"`
				Key      string `json:"key"`
				Revision int64  `json:"readiness_revision"`
			} `json:"tasks"`
		}
		answer := p.send(t, http.MethodGet, base+"/workflow", "", person)
		if err := json.Unmarshal(answer.body, &state); err != nil {
			t.Fatalf("read the workflow: %s: %v", answer, err)
		}
		for _, one := range state.Tasks {
			if one.ID == task {
				return one.Key, one.Revision
			}
		}
		t.Fatalf("no task %s in %s", task, answer)
		return "", 0
	}
	type held struct{ team, session, binding, attempt, run, launch string }
	takeBody := func(h held, task string) map[string]any {
		_, revision := slot(task)
		return map[string]any{"team_run": h.team, "request_id": uuid.NewString(), "readiness_revision": revision}
	}
	bindBody := func(h held, task string) map[string]any {
		_, revision := slot(task)
		body := map[string]any{"team_run": h.team, "binding_id": h.binding, "readiness_revision": revision}
		if h.session != "" {
			body["session"] = h.session
		} else {
			body["repository"], body["revision"] = "acme/widgets", head
		}
		return body
	}
	fresh := func() held {
		return held{team: uuid.NewString(), session: "session-" + uuid.NewString(), binding: uuid.NewString()}
	}
	placed := func(h held, attempt string) held {
		h.attempt, h.run = attempt, base+"/runs/"+attempt
		h.launch = h.run + "/launches/1"
		return h
	}
	const durable = "?report_write_route=reports"
	started := func(task string, h held) held {
		t.Helper()
		h = placed(h, field(ok("take "+task, send(http.MethodPost, base+"/tasks/"+task+"/take", "", at(epoch), "", takeBody(h, task))), "attempt"))
		ok("launch "+task, send(http.MethodPut, h.launch+durable, "", at(epoch), "", bindBody(h, task)))
		return h
	}
	facts := func(h held) map[string]any {
		return map[string]any{"launch": 1, "binding_id": h.binding, "session": h.session, "summary": "Finished", "commit": head, "body": "{}"}
	}

	h := fresh()
	h = placed(h, field(cut("a take", issue, http.MethodPost, base+"/tasks/reported/take", "", "", takeBody(h, "reported")), "attempt"))
	cut("a launch", issue, http.MethodPut, h.launch+durable, "", "", bindBody(h, "reported"))
	cut("a launch's execution", issue, http.MethodPut, h.launch+"/execution", "", "", map[string]any{"team_run": h.team, "binding_id": h.binding, "execution_model": "anthropic/claude-opus-5-5"})
	taskKey, _ := slot("reported")
	proof := map[string]any{"task_key": taskKey, "attempt": h.attempt, "launch": 1, "session": h.session, "team_run": h.team, "binding_id": h.binding}
	declared := map[string]any{"waiting_on": "The tester's push", "wake_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	for name, value := range proof {
		declared[name] = value
	}
	wait := base + "/workflow/waits/" + uuid.NewString()
	cut("a task's wait", issue, http.MethodPut, wait, "", "", map[string]any{"task_wait": declared})
	cut("the end of a task's wait", issue, http.MethodPut, wait+"/acknowledgement", "", "", map[string]any{"task_wait": proof})
	receipt := field(cut("a report", issue, http.MethodPut, h.run+"/reports", "tester-cut-"+uuid.NewString(), "", facts(h)), "id")
	cut("a report's application", issue, http.MethodPut, h.run+"/report-applications/"+receipt, "", "", map[string]any{})

	h = started("returned", fresh())
	receipt = field(ok("report returned", send(http.MethodPut, h.run+"/reports", "tester-cut-"+uuid.NewString(), at(epoch), "", facts(h))), "id")
	cut("a report's return", issue, http.MethodPut, h.run+"/report-returns/"+receipt, "", "", map[string]any{"reason": "The supplied head is no longer current"})

	h = started("cancelled", fresh())
	cut("a launch's cancellation", issue, http.MethodDelete, h.launch+"?cancel=true", "", "", nil)
	h = started("mismatched", held{team: uuid.NewString(), binding: uuid.NewString()})
	cut("a launch's checkout mismatch", issue, http.MethodDelete, h.launch+"?result=checkout_mismatch", "", h.binding, nil)
	h = started("retired", fresh())
	cut("a launch's retirement", issue, http.MethodDelete, h.launch, "", "", nil)

	h = fresh()
	h.attempt = field(ok("take released", send(http.MethodPost, base+"/tasks/released/take", "", at(epoch), "", takeBody(h, "released"))), "attempt")
	release := field(cut("the close of a release", issue, http.MethodPost, base+"/tasks/released/release/close", "", "", map[string]any{"team_run": h.team, "attempt": h.attempt}), "release_id")
	cut("the opening of a release", issue, http.MethodPost, base+"/tasks/released/release/open", "", "", map[string]any{"team_run": h.team, "release_id": release, "ended": []any{}})

	imported := issueIn("Tester: an issue whose work is imported", "in_progress")
	base2 := "/api/v2/issues/" + imported
	team, plan, importID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	cut("a workflow's import", imported, http.MethodPut, base2+"/workflow/import", "", "", map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": plan, "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "build", "role": "implementer", "merges": false}, {"id": "default", "role": "tester", "type": "testing", "merges": false}}},
		"attempts": []map[string]any{{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true}},
	})
	const agent = "legion-leg-leg-1-tester"
	began := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(imported+"/1/default/step/2/1"))
	ok("the step the import continues", send(http.MethodPut, "/api/v1/issues/"+imported+"/steps/"+run.String(), "", at(epoch), "", map[string]any{
		"actor": servedDaemonActor(P), "task": "default", "step": 2, "kind": "step", "role": "tester", "type": "testing", "generation": 1, "agent": agent, "started_at": began}))
	cut("an import's continuation", imported, http.MethodPut, base2+"/workflow/import/continuation", "", "", map[string]any{
		"import_id": importID, "plan_id": plan, "generation": 1, "start": 1, "attempt": map[string]any{
			"id": run.String(), "task": "default", "team_run": team, "current": true, "role": "tester", "type": "testing", "legacy_task": "default", "legacy_place": 2, "started_at": began,
			"launches": []map[string]any{{"number": 1, "session": "session-" + uuid.NewString(), "binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(), "agent_key": agent,
				"placement": map[string]any{"workspace": "issue", "place_key": "legion/" + imported, "revision": head}}},
		}})

	closed := issueIn("Tester: an issue the daemon asks to close", "in_progress")
	tSettled(t, s.database)
	var sequence int64
	if err := pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, closed).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	request := map[string]any{"request_id": uuid.NewString(), "expected_revision": sequence}
	got := cut("a verified close", closed, http.MethodPost, "/api/v2/issues/"+closed+"/close", "", "", request, "CLOSE_DELIVERY_MISSING", "CLOSE_CHECK_PENDING", "CLOSE_CHECK_FAILED", "CLOSE_REVISION_STALE")
	t.Logf("OBS the close's own answer: %s", got)
	t.Logf("OBS %d writes cut, %d refused at their commit with nothing stored", cuts, caught)
}

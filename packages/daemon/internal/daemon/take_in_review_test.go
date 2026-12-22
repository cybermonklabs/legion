package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func takeInProxy(t *testing.T, board *scratchDispatch, wrap func(*httputil.ReverseProxy) http.Handler) string {
	t.Helper()
	origin, err := url.Parse(board.base)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(wrap(httputil.NewSingleHostReverseProxy(origin)))
	t.Cleanup(server.Close)
	return server.URL
}

func takeInPOST(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/take-ins")
}

func takeInOperation(r *tasksRig, key string, includeChildren bool) string {
	r.t.Helper()
	owner := r.workerOf(r.key, claim.RoleArchitect)
	status, body := r.d.request(http.MethodPost, takeInPath, map[string]any{
		"grantId": owner.grant(), "parent": r.key, "issue": key, "includeChildren": includeChildren,
	}, false)
	var answer struct{ Operation string }
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Operation == "" {
		r.t.Fatalf("take_in of %s = %d %s, want a reserved operation", key, status, body)
	}
	return answer.Operation
}

func awaitTakeInOutcome(r *tasksRig, operation, want string) {
	r.t.Helper()
	var state, code string
	testwait.WithinPolling(r.t, 12*time.Second, 50*time.Millisecond, "take-in "+operation+" to settle", func() bool {
		return r.st.Pool().QueryRow(r.t.Context(), `select state, refusal_code from take_ins where operation = $1`, operation).Scan(&state, &code) == nil && state != "pending"
	})
	if state != want {
		r.t.Fatalf("take-in %s = %s %s, want %s", operation, state, code, want)
	}
}

func createTakeInDescendant(r *tasksRig, parent, status string) string {
	r.t.Helper()
	var issue createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project,
		"title": "Operand parser tests", "parent": parent}, http.StatusCreated, &issue)
	r.person(http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": status}, http.StatusOK, nil)
	return issue.Key
}

func TestTakeInMovesAMemberRecordedAfterReservation(t *testing.T) {
	t.Parallel()
	arrived, release := make(chan struct{}), make(chan struct{})
	var seen, unblocked sync.Once
	unblock := func() { unblocked.Do(func() { close(release) }) }
	r := newTakeInRig(t, 1, func(board *scratchDispatch) string {
		address := takeInProxy(t, board, func(proxy *httputil.ReverseProxy) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if takeInPOST(req) {
					seen.Do(func() { close(arrived) })
					select {
					case <-release:
					case <-req.Context().Done():
						return
					}
				}
				proxy.ServeHTTP(w, req)
			})
		})
		t.Cleanup(unblock)
		return address
	})
	child := newTakeInChild(r)
	holdTakeInRootStarts(r)
	queueTakeInRoot(r, child)
	awaitTakeInSlot(r, child)
	operation := takeInOperation(r, child, true)
	select {
	case <-arrived:
	case <-time.After(stepRecordsWait):
		t.Fatal("the reserved operation did not reach Dispatch")
	}
	late := createTakeInDescendant(r, child, "todo")
	awaitTakenIn(r, late, child)
	unblock()
	awaitTakeInOutcome(r, operation, "taken")
	awaitTakenIn(r, late, r.key)
	var held bool
	if err := r.st.Pool().QueryRow(t.Context(), `select issues @> array[$2::text] and (moved->>$2)::bigint = (select generation from issues where key = $2) from take_ins where operation = $1`, operation, late).Scan(&held); err != nil || !held {
		t.Fatalf("late member %s does not have a take-in generation: %t, %v", late, held, err)
	}
}

func rewriteTakeInAnswer(response *http.Response, status int, body []byte) {
	_ = response.Body.Close()
	response.StatusCode, response.Status = status, strconv.Itoa(status)+" "+http.StatusText(status)
	response.Body = io.NopCloser(bytes.NewReader(body))
	response.Header.Set("Content-Type", "application/json")
	response.Header.Del("Content-Encoding")
	response.ContentLength = int64(len(body))
	response.Header.Set("Content-Length", strconv.Itoa(len(body)))
}

func TestTakeInSettlesWhenTheRepositoryCannotBeRecorded(t *testing.T) {
	t.Parallel()
	r := newTakeInRig(t, 1, func(board *scratchDispatch) string {
		return takeInProxy(t, board, func(proxy *httputil.ReverseProxy) http.Handler {
			forward := proxy.Director
			proxy.Director = func(req *http.Request) {
				forward(req)
				if takeInPOST(req) {
					req.Header.Set("Accept-Encoding", "identity")
				}
			}
			proxy.ModifyResponse = func(response *http.Response) error {
				if !takeInPOST(response.Request) || response.StatusCode != http.StatusOK {
					return nil
				}
				var answer map[string]json.RawMessage
				if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
					return err
				}
				var issue map[string]json.RawMessage
				if err := json.Unmarshal(answer["issue"], &issue); err != nil {
					return err
				}
				issue["resolved_repo"] = json.RawMessage(`""`)
				answer["issue"], _ = json.Marshal(issue)
				body, err := json.Marshal(answer)
				if err == nil {
					rewriteTakeInAnswer(response, http.StatusOK, body)
				}
				return err
			}
			return proxy
		})
	})
	r.openGate(phase.Planning)
	for i, tc := range []struct{ title, status string }{
		{title: "Check binary expression associativity", status: "todo"},
		{title: "Refresh stale deployment receipts", status: "backlog"},
	} {
		status := tc.status
		var created createdIssue
		r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project,
			"title": tc.title}, http.StatusCreated, &created)
		child := created.Key
		awaitTakeInOutcome(r, takeInOperation(r, child, false), "taken")
		if _, recorded := r.d.state().Issues[child]; recorded {
			t.Fatalf("%s was recorded despite the repository refusal", child)
		}
		notices := r.waitArchitectNotices(r.key, "child-not-recorded", i+1)
		if text := notices[len(notices)-1].Payload; !strings.Contains(text, child) || !strings.Contains(text, "resolves to none") {
			t.Fatalf("repository refusal did not name the child and its repository: %q", text)
		}

		var shown createdIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"repo": liveRepo, "status": status}, http.StatusOK, &shown)
		awaitTakeInObservation(r, child, shown.LastSeq)
		if status == "backlog" {
			code, body := r.d.request(http.MethodPost, "/legion/v1/waves/release",
				api.WaveReleaseRequest{GrantID: r.worker(claim.RoleArchitect).grant(), Issues: []string{child}}, false)
			if code != http.StatusOK {
				t.Fatalf("release_children of %s = %d %s, want 200", child, code, body)
			}
		}
		awaitTakenIn(r, child, r.key)
		var waiting bool
		var state api.State
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, child+" to wait for its plan or start", func() bool {
			state = r.d.state()
			waiting = slices.ContainsFunc(state.Admission.Held, func(row api.HeldIssue) bool {
				return row.Issue == child && row.Reason == "awaiting_plan"
			})
			return waiting || state.Issues[child].Phase != phase.Admitted
		})
		var usedDefault bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from plan_tasks where issue = $1 and task = 'default')`, child).Scan(&usedDefault); err != nil {
			t.Fatal(err)
		}
		if !waiting || state.Issues[child].Phase != phase.Admitted || usedDefault || len(r.issueLaunches(child)) != 0 {
			t.Errorf("%s after repository repair from %s: phase=%s awaiting_plan=%t default_task=%t launches=%v",
				child, status, state.Issues[child].Phase, waiting, usedDefault, r.issueLaunches(child))
		}
	}
}

func TestTakeInSkipsAMissingReservedChild(t *testing.T) {
	t.Parallel()
	var missing atomic.Pointer[string]
	var reads atomic.Int32
	var committed atomic.Bool
	r := newTakeInRig(t, 1, func(board *scratchDispatch) string {
		return takeInProxy(t, board, func(proxy *httputil.ReverseProxy) http.Handler {
			proxy.ModifyResponse = func(response *http.Response) error {
				if takeInPOST(response.Request) && response.StatusCode == http.StatusOK {
					committed.Store(true)
				}
				return nil
			}
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if key := missing.Load(); key != nil && committed.Load() && req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+*key {
					reads.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"code":"ISSUE_NOT_FOUND","error":"issue is gone"}`)
					return
				}
				proxy.ServeHTTP(w, req)
			})
		})
	})
	child := newTakeInChild(r)
	late := createTakeInDescendant(r, child, "triage")
	missing.Store(&late)
	awaitTakeInOutcome(r, takeInOperation(r, child, true), "taken")
	awaitTakenIn(r, child, r.key)
	if _, recorded := r.d.state().Issues[late]; recorded || reads.Load() == 0 {
		t.Fatalf("the missing child was recorded=%t after %d missing reads", recorded, reads.Load())
	}
}

func TestTakenInTriageIssueAwaitsItsPlanAfterTodo(t *testing.T) {
	t.Parallel()
	r := newTakeInRig(t, 1, nil)
	r.openGate(phase.Planning)
	child := newTakeInChild(r)
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "triage"}, http.StatusOK, nil)
	awaitTakeInOutcome(r, takeInOperation(r, child, false), "taken")
	old := r.d.state().Issues[child].Generation
	var shown createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "todo"}, http.StatusOK, &shown)
	awaitTakeInObservation(r, child, shown.LastSeq)
	state := r.d.state()
	if state.Issues[child].Generation <= old || !slices.ContainsFunc(state.Admission.Held, func(row api.HeldIssue) bool {
		return row.Issue == child && row.Reason == "awaiting_plan"
	}) {
		t.Fatalf("todo did not leave %s's new generation waiting for its plan: %+v, held=%v", child, state.Issues[child], state.Admission.Held)
	}
	if exists := r.storedPlan(child, state.Issues[child].Generation); exists != nil || len(r.issueLaunches(child)) > 0 {
		t.Fatalf("%s started default work before a plan: %v", child, r.issueLaunches(child))
	}
	artifact := r.documentOf(child, "plan.md", planOf("implementer", "tester"))
	if status, body := r.registerPlanOf(child, artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan = %d %s", status, body)
	}
	r.key = child
	worker, selected := r.stepWhere("the selected implementer", func(step taskStep) bool { return step.task == "a" })
	if worker.issue != child || worker.role != claim.RoleImplementer || worker.tree != state.Issues[child].Tree {
		t.Fatalf("worker of %+v = %s %s in %s", selected, worker.issue, worker.role, worker.tree)
	}
	r.workStep(worker, selected)
	var usedDefault bool
	if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from plan_tasks where issue = $1 and task = 'default')`, child).Scan(&usedDefault); err != nil || usedDefault {
		t.Fatalf("take-in gave %s a default task: %t, %v", child, usedDefault, err)
	}
}

func awaitTakeInObservation(r *tasksRig, key string, seq int64) {
	r.t.Helper()
	if seq < 1 {
		r.t.Fatalf("Dispatch's write of %s returned no sequence", key)
	}
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, fmt.Sprintf("%s to apply Dispatch sequence %d", key, seq), func() bool {
		var applied int64
		return r.st.Pool().QueryRow(r.t.Context(), `select applied_seq from dispatch_issues where key = $1`, key).Scan(&applied) == nil && applied >= seq
	})
}

func TestTakeInAcceptsAQueuedRootWithARecordedMember(t *testing.T) {
	t.Parallel()
	r := newTakeInRig(t, 1, nil, func(r *tasksRig) { r.cfg.AdmissionCap = 1 })
	r.openGate(phase.Planning)
	awaitTakeInSlot(r, r.key)
	child := newTakeInChild(r)
	queueTakeInRoot(r, child)
	awaitTakenIn(r, child, child)
	member := createTakeInDescendant(r, child, "todo")
	awaitTakenIn(r, member, child)
	if len(r.issueLaunches(child)) != 0 {
		t.Fatalf("%s is not a queued root: %v", child, r.issueLaunches(child))
	}
	var opened bool
	if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from tree_lifecycles where tree = $1)`, child).Scan(&opened); err != nil || opened {
		t.Fatalf("%s's queued tree has an open lifecycle: %t, %v", child, opened, err)
	}
	awaitTakeInOutcome(r, takeInOperation(r, child, true), "taken")
	awaitTakenIn(r, member, r.key)
}

func TestTakeInRetriesAnUnechoedRefusal(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	r := newTakeInRig(t, 1, func(board *scratchDispatch) string {
		return takeInProxy(t, board, func(proxy *httputil.ReverseProxy) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if takeInPOST(req) && attempts.Add(1) == 1 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprint(w, `{"code":"TAKE_IN_NOT_PERMITTED","error":"front end briefly refused"}`)
					return
				}
				proxy.ServeHTTP(w, req)
			})
		})
	})
	child := newTakeInChild(r)
	awaitTakeInOutcome(r, takeInOperation(r, child, false), "taken")
	awaitTakenIn(r, child, r.key)
	if attempts.Load() != 2 {
		t.Fatalf("take-in made %d writes, want one unechoed refusal and one success", attempts.Load())
	}
}

func TestTakeInReadsItsParentAfterKeyCommitted(t *testing.T) {
	t.Parallel()
	var writes, reads atomic.Int32
	var committed atomic.Bool
	r := newTakeInRig(t, 1, func(board *scratchDispatch) string {
		return takeInProxy(t, board, func(proxy *httputil.ReverseProxy) http.Handler {
			proxy.ModifyResponse = func(response *http.Response) error {
				if takeInPOST(response.Request) && response.StatusCode == http.StatusOK {
					committed.Store(true)
					rewriteTakeInAnswer(response, http.StatusConflict, []byte(`{"code":"KEY_COMMITTED","error":"Dispatch committed with no answer"}`))
				}
				return nil
			}
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if takeInPOST(req) {
					writes.Add(1)
				} else if committed.Load() && req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/api/v2/issues/") {
					reads.Add(1)
				}
				proxy.ServeHTTP(w, req)
			})
		})
	})
	child := newTakeInChild(r)
	awaitTakeInOutcome(r, takeInOperation(r, child, false), "taken")
	awaitTakenIn(r, child, r.key)
	if !committed.Load() || writes.Load() != 1 || reads.Load() < 1 {
		t.Fatalf("KEY_COMMITTED made %d writes and %d reads after commit=%t", writes.Load(), reads.Load(), committed.Load())
	}
}

func TestTakeInRefusesAnUnknownNamedTask(t *testing.T) {
	t.Parallel()
	r := newTakeInRig(t, 1, nil)
	child := newTakeInChild(r)
	owner := r.worker(claim.RoleArchitect)
	status, body := r.d.request(http.MethodPost, takeInPath, map[string]string{
		"grantId": owner.grant(), "parent": r.key, "issue": child, "task": "missing-task",
	}, false)
	if status != http.StatusConflict || !strings.Contains(string(body), "TAKE_IN_TASK_NOT_FOUND") || !strings.Contains(string(body), "missing-task") {
		t.Fatalf("take_in = %d %s, want 409 naming the missing task", status, body)
	}
	var exists bool
	if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from take_ins where issue = $1)`, child).Scan(&exists); err != nil || exists {
		t.Fatalf("missing task reserved %s=%t: %v", child, exists, err)
	}
}

func TestRefusedTakeInNotifiesTheTakingArchitect(t *testing.T) {
	t.Parallel()
	const reason = "the issue has another owner now"
	r := newTakeInRig(t, 1, func(board *scratchDispatch) string {
		return takeInProxy(t, board, func(proxy *httputil.ReverseProxy) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if takeInPOST(req) {
					w.Header().Set(dispatch.IdempotencyKeyHeader, req.Header.Get(dispatch.IdempotencyKeyHeader))
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]string{"code": "TAKE_IN_HELD", "error": reason})
					return
				}
				proxy.ServeHTTP(w, req)
			})
		})
	})
	child := newTakeInChild(r)
	owner := r.worker(claim.RoleArchitect)
	awaitTakeInOutcome(r, takeInOperation(r, child, false), "refused")
	testwait.WithinPolling(t, 12*time.Second, 50*time.Millisecond, "the taking architect's refusal notice", func() bool {
		return slices.ContainsFunc(r.notices.acceptedOn(notify.RoleTopicPrefix+string(owner.token)), func(message listenerPublish) bool {
			return strings.Contains(message.Payload, `"kind":"take-in-refused"`) && strings.Contains(message.Payload, child) &&
				strings.Contains(message.Payload, "TAKE_IN_HELD") && strings.Contains(message.Payload, reason)
		})
	})
}

func TestStopTaskDoesNotChangeATakenInIssueAwaitingItsPlan(t *testing.T) {
	t.Parallel()
	stopBeforeTakenInPlan(t, false)
}

func TestATakenInIssueKeepsItsOwnersPlanInTheDefaultExperimentArm(t *testing.T) {
	t.Parallel()
	stopBeforeTakenInPlan(t, true)
}

func stopBeforeTakenInPlan(t *testing.T, defaultArm bool) {
	t.Helper()
	r := newTakeInRig(t, 1, nil, func(r *tasksRig) {
		if defaultArm {
			project := r.cfg.Projects[r.cfg.Project]
			project.Experiments = []config.Experiment{planningExperiment(config.ExperimentOn, "b")}
			r.cfg.Projects[r.cfg.Project] = project
		}
	})
	root, child := r.key, newTakeInChild(r)
	r.openGate(phase.Planning)
	defaultAssignment := func() (api.AssignmentView, bool) {
		for _, row := range r.d.state().Issues[child].Assignments {
			if row.Experiment == "planning" && row.Variant == "b" && row.Plan == string(config.PlanGroupDefault) && row.DrawnAt != nil {
				return row, true
			}
		}
		return api.AssignmentView{}, false
	}
	if defaultArm {
		holdTakeInRootStarts(r)
		queueTakeInRoot(r, child)
		awaitTakeInSlot(r, child)
		if row, ok := defaultAssignment(); !ok || row.OwnerPlanSelected {
			t.Fatalf("before take-in, %s has assignment %+v, want a default draw with no owner plan selected", child, row)
		}
	}
	awaitTakeInOutcome(r, takeInOperation(r, child, false), "taken")
	path := "/api/v1/issues/" + child
	if !defaultArm {
		var shown createdIssue
		r.person(http.MethodPatch, path, map[string]string{"status": "todo"}, http.StatusOK, &shown)
		awaitTakeInObservation(r, child, shown.LastSeq)
	}
	assertAwaitingPlan := func() {
		t.Helper()
		state := r.d.state()
		issue := state.Issues[child]
		if issue.Tree != root || issue.Phase != phase.Admitted || issue.HoldReason != "" ||
			!slices.ContainsFunc(state.Admission.Held, func(row api.HeldIssue) bool {
				return row.Issue == child && row.Reason == "awaiting_plan"
			}) {
			t.Fatalf("%s is not awaiting its plan with no stop hold: %+v, held=%v", child, issue, state.Admission.Held)
		}
		if launches := r.issueLaunches(child); len(launches) != 0 {
			t.Fatalf("%s launched work before a plan was selected: %v", child, launches)
		}
	}
	assertAwaitingPlan()
	pool := r.st.Pool()
	// Keep evidence of rows even when the runner delivers and deletes them before the response.
	if _, err := pool.Exec(t.Context(), `
		create table stop_task_outbox_writes (issue text not null);
		create function track_stop_task_outbox_write() returns trigger language plpgsql as $$
		begin insert into stop_task_outbox_writes values (new.issue); return new; end $$;
		create trigger track_stop_task_outbox_write after insert on outbox for each row
		execute function track_stop_task_outbox_write()`); err != nil {
		t.Fatal(err)
	}
	req := api.TaskStopRequest{GrantID: r.worker(claim.RoleArchitect).grant(), Issue: child, Task: "default"}
	status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", req, false)
	var answer struct{ Message string }
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil ||
		answer.Message != "Nothing was stopped. This issue has no task until its tree registers a plan." {
		t.Fatalf("stop_task = %d %s, want 200 explaining that there is no task to stop", status, body)
	}
	assertAwaitingPlan()
	var plans, tasks, outbox, processed, selections int
	if err := pool.QueryRow(t.Context(), `select
		(select count(*) from issue_plans where issue = $1),
		(select count(*) from plan_tasks where issue = $1),
		(select count(*) from stop_task_outbox_writes where issue = $1),
		(select count(*) from processed_events where source = 'api' and event_id like 'api:tasks/stop:%'),
		(select count(*) from experiment_owner_plan_selections where issue_key = $1)`,
		child).Scan(&plans, &tasks, &outbox, &processed, &selections); err != nil {
		t.Fatal(err)
	}
	if plans != 0 || tasks != 0 || outbox != 0 || processed != 0 || selections != 0 {
		t.Fatalf("stop_task recorded %d plans, %d tasks, %d outbox rows, %d fact receipts and %d owner plan selections",
			plans, tasks, outbox, processed, selections)
	}

	artifact := r.documentOf(child, "plan.md", planOf("implementer", "tester", "acceptance:owner"))
	if status, body := r.registerPlanOf(child, artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan = %d %s, want 200", status, body)
	}
	r.key = child
	worker, step := r.nextStep("the selected implementer's work")
	if worker.issue != child || worker.tree != root || worker.role != claim.RoleImplementer ||
		step.task != "a" || step.place != 1 || step.phase != string(phase.Implementing) {
		t.Fatalf("first work was %+v on %s in %s as %s", step, worker.issue, worker.tree, worker.role)
	}
	if defaultArm {
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the default draw to report ownerPlanSelected", func() bool {
			row, ok := defaultAssignment()
			return ok && row.OwnerPlanSelected
		})
		return
	}
	r.workStep(worker, step)
	tester, attestation := r.nextStep("the selected task's attestation")
	if tester.issue != child || tester.tree != root || tester.role != claim.RoleTester ||
		attestation.task != "a" || attestation.place != 2 || attestation.phase != string(phase.Testing) {
		t.Fatalf("attestation was %+v on %s in %s as %s", attestation, tester.issue, tester.tree, tester.role)
	}
	r.workStep(tester, attestation)
	r.waitPhase(phase.Accepting)
	r.signOff(child)
	retroWorker, retro := r.stepWhere("the selected task's retro", func(step taskStep) bool {
		return step.task == "a" && step.phase == string(phase.Retro)
	})
	r.workStep(retroWorker, retro)
	merger, merge := r.stepWhere("the selected task's merge", func(step taskStep) bool {
		return step.task == "a" && step.phase == string(phase.Merging)
	})
	r.workStep(merger, merge)

	r.waitStepsOf(child, "one passing acceptance of the selected task", func(read stepRecordsRead) error {
		if len(read.Tasks) != 1 || read.Tasks[0].Task != "a" {
			return fmt.Errorf("Dispatch holds the tasks %v, want only a", read.Tasks)
		}
		var acceptances []stepRecordRead
		for _, step := range read.records() {
			if step.Role == "acceptance" {
				acceptances = append(acceptances, step)
			}
		}
		if len(acceptances) != 1 || acceptances[0].Step != 3 || acceptances[0].Attempt != 1 ||
			acceptances[0].EndedAt == nil || acceptances[0].Result != "passed" {
			return fmt.Errorf("Dispatch holds the acceptance records %+v, want one passing attempt of step 3", acceptances)
		}
		return nil
	})
	var closed int
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, child+" to close in Dispatch", func() bool {
		var events []doneByChecksEvent
		if err := r.personRead(path+"/events?limit=200", &events); err != nil {
			t.Fatal(err)
		}
		closed = 0
		for _, event := range events {
			if event.Type == "issue.closed" {
				closed++
			}
		}
		return closed > 0
	})
	if closed != 1 {
		t.Fatalf("Dispatch closed %s %d times, want one", child, closed)
	}
	if err := pool.QueryRow(t.Context(), `select count(*) from stop_task_outbox_writes where issue = $1`, child).Scan(&outbox); err != nil || outbox == 0 {
		t.Fatalf("the outbox observer missed the selected work of %s: count=%d, %v", child, outbox, err)
	}
}

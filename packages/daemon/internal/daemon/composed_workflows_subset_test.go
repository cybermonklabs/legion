//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const composedSubsetRoles = `:::plan_role{#checker type="testing" model=""}
Test the source's work at the supplied head.
:::

:::plan_role{#inspector type="testing" model=""}
Independently check the source's work at the supplied head.
:::

`

type composedSubsetRig struct {
	*composedHandoverRig
	committed chan struct{}
	restarted atomic.Bool
	replays   atomic.Int32
}

func composedSubset(t *testing.T) {
	r, upgrade := newComposedSubset(t)
	destination := r.admitCLI("Coordinator")
	r.openTakeoverGate(destination)
	ordinary := r.readySubset(destination)
	approval := r.approvalSubset(destination)
	outside := r.outsideSubset(destination)
	composedCapture(t, "subset-complete.json", map[string]any{
		"case": "subset", "complete": true, "upgraded": upgrade, "claiming_tree": destination,
		"rows":                               map[string]any{"ready": ordinary, "source-approval": approval, "outside-composition": outside},
		"dependent_consumes_original_result": "not exercised: requires qualified cross-issue needs",
	})
}

func newComposedSubset(t *testing.T) (*composedSubsetRig, map[string][2]int) {
	t.Helper()
	base, upgrade := newComposedTakeover(t)
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	upstream, err := url.Parse(base.github)
	if err != nil {
		t.Fatal(err)
	}
	otherGitHubCalls := httputil.NewSingleHostReverseProxy(upstream)
	hub := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/repos/acme/widgets/pulls/") && strings.HasSuffix(req.URL.Path, "/reviews") {
			_, _ = fmt.Fprint(w, "[]")
			return
		}
		if !repo.Handler(w, req) {
			otherGitHubCalls.ServeHTTP(w, req)
		}
	}})
	base.github = hub.URL
	notices := newNoticeListener()
	listener := httptest.NewServer(notices)
	t.Cleanup(listener.Close)
	base.cfg.EnvoyURL = listener.URL
	board, err := store.Open(t.Context(), base.scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(board.Close)
	pods := &handoverRuntime{Runtime: fake.NewRuntime()}
	pods.InPod = true
	r := &composedSubsetRig{composedHandoverRig: &composedHandoverRig{
		composedTakeover: base, repo: repo, hub: hub, pods: pods, board: board.Pool(), notices: notices,
	}, committed: make(chan struct{})}
	markCommitted := sync.OnceFunc(func() { close(r.committed) })
	base.cfg.DispatchURL = takeInProxy(t, base.scratch, func(proxy *httputil.ReverseProxy) http.Handler {
		proxy.ModifyResponse = func(resp *http.Response) error {
			if resp.StatusCode != http.StatusOK || !takeInPOST(resp.Request) {
				return nil
			}
			// Dispatch has committed. The old daemon must stop without seeing the receipt.
			if !r.restarted.Load() {
				markCommitted()
				select {
				case <-resp.Request.Context().Done():
				case <-t.Context().Done():
				}
				return context.Canceled
			}
			if resp.Header.Get(dispatch.IdempotencyReplayedHeader) == "?1" {
				r.replays.Add(1)
			}
			return nil
		}
		return proxy
	})
	base.scratch.acceptProofsAt(base.cfg.DispatchURL)
	tune := base.tune
	base.tune = func(o *overrides) {
		tune(o)
		o.runtime = fakeRuntime(pods, &built{}).runtime
	}
	base.restart()
	return r, upgrade
}

func (r *composedSubsetRig) reparentSource(source, parent string) {
	r.t.Helper()
	r.cli(r.person, "issue-update", "--issue", source, "--parent", parent)
	r.quiet(source)
	if shown := r.issue(source); shown.Parent == nil || *shown.Parent != parent || r.record(source).Tree != source {
		r.t.Fatalf("the person's reparent must put %s under %s without moving its environment: %+v", source, parent, shown)
	}
}

func (r *composedSubsetRig) selectSourcePlan(source, markdown string, tasks int) string {
	r.t.Helper()
	artifact := r.writeTakeoverPlan(source, source, markdown)
	status, body := r.register(r.grant(source), source, artifact, 1)
	var answer api.PlanRegisterResponse
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Plan.Version != 1 || len(answer.Plan.Tasks) != tasks {
		r.t.Fatalf("register the plan of %s = %d %s, want version 1 with %d tasks", source, status, body, tasks)
	}
	return artifact
}

func (r *composedSubsetRig) claimTask(destination, source, task, operation string) (int, []byte) {
	r.t.Helper()
	return r.d.request(http.MethodPost, takeInPath, api.TakeInRequest{
		GrantID: r.grant(destination), Issue: source, Tasks: []string{task}, Operation: operation,
	}, false)
}

func (r *composedSubsetRig) claimAnswer(destination, source, task, operation string, states ...record.TakeInState) {
	r.t.Helper()
	status, body := r.claimTask(destination, source, task, operation)
	var answer api.TakeInResponse
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Operation != operation ||
		answer.Kind != record.TakeInKindSubset || !slices.Contains(states, answer.State) {
		r.t.Fatalf("claim %s/%s = %d %s, want subset operation %s in %v", source, task, status, body, operation, states)
	}
}

func (r *composedSubsetRig) awaitClaim(operation string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "the subset claim to settle", func() bool {
		var state, code string
		if err := r.pool.QueryRow(r.t.Context(), `select state, refusal_code from task_claims where operation = $1`, operation).Scan(&state, &code); err != nil {
			r.t.Fatal(err)
		}
		if state == string(record.TakeInRefused) {
			r.t.Fatalf("Dispatch refused subset operation %s: %s", operation, code)
		}
		return state == string(record.TakeInTaken)
	})
}

func (r *composedSubsetRig) selectedTask(source, task string, gen uint64) (record.PlanTask, []record.PlanStep) {
	r.t.Helper()
	p, err := store.ReadOnly(r.t.Context(), r.pool, "read the source plan", func(ctx context.Context, tx pgx.Tx) (*record.StoredPlan, error) {
		return record.NewStore().Plan(ctx, tx, source, gen)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	row, ok := p.TaskOf(task)
	if !ok || row.ID.String() == "" || row.BlockID == "" {
		r.t.Fatalf("%s's generation %d has no selected task %s with an original identity: %+v", source, gen, task, row)
	}
	return row, p.Steps[task]
}

func (r *composedSubsetRig) awaitAgentWait(source, task string, gen uint64) record.PlanTask {
	r.t.Helper()
	var row record.PlanTask
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, source+"/"+task+" to wait for its original agent", func() bool {
		row, _ = r.selectedTask(source, task, gen)
		return row.StepWait == record.StepWaitAgent && r.runs(source, task, 1) == 0
	})
	return row
}

func (r *composedSubsetRig) runs(source, task string, place int) int {
	r.t.Helper()
	return r.count(`select count(*) from step_starts where issue = $1 and task = $2 and kind = 'step' and place = $3`, source, task, place)
}

func (r *composedSubsetRig) expectReservation(task record.PlanTask, destination, operation string) {
	r.t.Helper()
	if n := r.dispatchCount(`select count(*) from task_reservations where issue_key = $1 and generation = $2
		and block_id = $3 and operation = $4 and tree = $5 and session = $6`, task.Issue, task.Generation,
		task.BlockID, operation, destination, r.architects[destination].session); n != 1 ||
		r.dispatchCount(`select count(*) from task_reservations where issue_key = $1`, task.Issue) != 1 ||
		r.dispatchCount(`select count(*) from task_reservation_operations where operation = $1`, operation) != 1 {
		r.t.Fatalf("did not find exactly one Dispatch reservation for %s, %s, block %s at generation %d", operation, task.Issue, task.BlockID, task.Generation)
	}
}

func (r *composedSubsetRig) readySubset(destination string) map[string]any {
	t := r.t
	t.Helper()
	source := r.admitCLI("Compressor")
	artifact := r.selectSourcePlan(source, composedSubsetRoles+strings.Join([]string{
		handoverTask(source, "a", "implementer:k checker:source"),
		handoverTask(source, "b", "implementer:k checker:early inspector:final"),
		handoverTask(source, "c", "implementer tester", "a", "b")}, "\n"), 3)
	r.openTakeoverGate(source)
	worker := r.workerFor(source, "a", 1)
	a := r.takeStep(worker, "a", 1)
	gen := r.record(source).Generation
	original := r.awaitAgentWait(source, "b", gen)
	if original.Branch == "" || original.Branch == a.branch || r.attempt(source, "a", 1).Claim != worker.launch.Claim {
		t.Fatalf("the race requires one worker on a and b waiting on a different original branch: %+v", original)
	}
	r.reparentSource(source, destination)

	operation := uuid.NewString()
	r.receipts.hold(source, record.OutboxKindTakeIn)
	r.claimAnswer(destination, source, "b", operation, record.TakeInPending)
	var receiptRow int64
	if err := r.pool.QueryRow(t.Context(), `select id from outbox where issue = $1 and kind = 'take_in'
		and payload->>'operation' = $2 and lease_token = ''`, source, operation).Scan(&receiptRow); err != nil {
		t.Fatalf("the claim is not waiting at the Dispatch write barrier: %v", err)
	}
	if r.dispatchCount(`select count(*) from task_reservations where issue_key = $1`, source) != 0 {
		t.Fatal("Dispatch reserved work before the claim write was released")
	}
	r.checkSourceManager(source, destination, gen, worker, "a", 1)
	r.completeStep(worker, a, r.pushWork(source, a), "implement", "")
	continuing := r.workerFor(source, "a", 2)
	r.takeStep(continuing, "a", 2)
	continuedRun := r.attempt(source, "a", 2)
	// Keep a's step open, but free the shared working copy for either scheduler to deliver b.
	continuing.shim.send(shimwire.AgentEnd{})
	continuing.shim.send(shimwire.PromptResult{ID: continuing.prompt.ID, AgentInvoked: true, Status: "completed"})
	rejectPrematureStart := func() {
		t.Helper()
		if r.runs(source, "b", 1) == 0 {
			return
		}
		if run := r.attempt(source, "b", 1); run.Claim != worker.launch.Claim {
			t.Fatalf("the pending claim's competing start does not name the shared source agent: %+v", run)
		}
		r.takeStep(worker, "b", 1)
		t.Fatalf("subset single execution: b ran on more than one agent or twice: the source agent %s took b before settlement", worker.launch.Claim)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "both workers to end their turns while the receipt is held", func() bool {
		rejectPrematureStart()
		return r.d.claim(worker.launch.Claim).State == string(supervise.StateIdle) &&
			r.d.claim(continuing.launch.Claim).State == string(supervise.StateIdle)
	})
	// A newly selected plan asks the source scheduler to reconsider all ready tasks.
	r.editSourcePlan(source, artifact, "Deliver the c task.", "Integrate the two source tasks.", 2)
	r.selectSourceVersion(source, artifact, 2)
	// The scheduler can owe an asynchronous branch join before it records or delivers a start.
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the competing start's branch join to settle", func() bool {
		row, _ := r.selectedTask(source, "b", gen)
		return row.StepWait != record.StepWaitJoin
	})
	rejectPrematureStart()
	r.receipts.release(source)
	select {
	case <-r.committed:
	case <-time.After(stepRecordsWait):
		t.Fatal("Dispatch did not commit the held subset reservation")
	}
	r.expectReservation(original, destination, operation)
	r.claimAnswer(destination, source, "b", operation, record.TakeInPending)
	r.d.stop()
	if r.count(`select count(*) from task_claims where operation = $1 and state = 'pending'`, operation) != 1 ||
		r.count(`select count(*) from outbox where id = $1`, receiptRow) != 1 || r.processed("outbox", "take-in-settled:"+operation) {
		t.Fatal("the shutdown did not leave a committed Dispatch reservation and an unsettled daemon claim")
	}
	r.restarted.Store(true)
	r.restart()
	r.connectWorker(continuing, false)
	r.awaitClaim(operation)
	r.waitOutboxGone(receiptRow)
	r.expectReservation(original, destination, operation)
	if r.replays.Load() != 1 || !r.processed("outbox", "take-in-settled:"+operation) {
		t.Fatalf("the restarted daemon did not settle the one replayed Dispatch receipt: %d replays", r.replays.Load())
	}
	r.checkSourceManager(source, destination, gen, continuing, "a", 2)
	if got := r.attempt(source, "a", 2); got != continuedRun {
		t.Fatalf("subset scope: the source manager or its other worker lost control: a's run changed from %+v to %+v", continuedRun, got)
	}
	bWorker := r.workerFor(source, "b", 1)
	b := r.takeStep(bWorker, "b", 1)
	if bWorker.launch.Claim == worker.launch.Claim || bWorker.session == worker.session || r.runs(source, "b", 1) != 1 {
		t.Fatalf("subset single execution: b ran on more than one agent or twice: claim %s versus original agent %s", bWorker.launch.Claim, worker.launch.Claim)
	}
	if b.branch != original.Branch {
		t.Fatalf("b ran on %s instead of its original branch %s", b.branch, original.Branch)
	}
	r.editSourcePlan(source, artifact, "Integrate the two source tasks.", "Integrate both source results.", 3)
	planRefusal := r.keepSourcePlan(source, destination, artifact, gen, 3)
	bRow, steps := r.selectedTask(source, "b", gen)
	if bRow.ID != original.ID || bRow.BlockID != original.BlockID || bRow.Branch != original.Branch || len(steps) != 3 {
		t.Fatalf("the new plan version did not retain b's identity and steps: original %+v, current %+v", original, bRow)
	}
	for _, s := range steps {
		if !strings.Contains(s.AgentKey, operation) {
			t.Fatalf("b's step %d was not assigned to operation %s: %+v", s.Position, operation, s)
		}
	}

	head := r.pushWork(source, b)
	r.completeStep(bWorker, b, head, "implement", "")
	early := r.workerFor(source, "b", 2)
	r.takeStep(early, "b", 2)
	r.passSubsetCheck(early, head)
	final := r.workerFor(source, "b", 3)
	r.takeStep(final, "b", 3)
	if final.launch.Claim == early.launch.Claim || final.session == early.session || final.session == bWorker.session {
		t.Fatal("b's implementation and its independent checking steps did not get distinct claims and sessions")
	}
	before := r.attempt(source, "b", 3)
	priorEvidence := r.subsetEvidence(source, gen)
	authorStatus, author := r.submitSubsetCheck(bWorker, head, "pass")
	requireTakeoverRefusal(t, "b's implementation author reporting a pass", authorStatus, author, http.StatusBadRequest, "VERDICT_ROLE_FORBIDDEN")
	staleStatus, stale := r.submitSubsetCheck(early, head, "fail")
	if staleStatus == http.StatusOK || before != r.attempt(source, "b", 3) || priorEvidence != r.subsetEvidence(source, gen) {
		t.Fatalf("subset completion: a completion without the current task claim was accepted: %d %s", staleStatus, stale)
	}
	var rejected api.Failure
	if staleStatus != http.StatusConflict || json.Unmarshal(stale, &rejected) != nil || !slices.Contains([]string{
		"HANDOFF_NOT_CURRENT_STEP", "HANDOFF_NOT_THE_STEPS_WORKER", "HANDOFF_NO_RUN",
	}, rejected.Code) {
		t.Fatalf("the superseded checker did not receive a claim or run refusal: %d %s", staleStatus, stale)
	}

	r.claimAnswer(destination, source, "b", operation, record.TakeInTaken)
	r.expectReservation(original, destination, operation)
	if r.attempt(source, "b", 3) != before || r.count(`select count(*) from outbox where kind = 'take_in' and payload->>'operation' = $1`, operation) != 0 {
		t.Fatal("replaying the completed operation changed a run or wrote another reservation request")
	}
	r.passSubsetCheck(final, head)
	bRow, _ = r.selectedTask(source, "b", gen)
	if !bRow.State.StepsPassed() || bRow.PassedHead != head || r.repo.Head(t, b.branch) != head {
		t.Fatalf("the original b did not pass its own steps at the pushed head %s: %+v", head, bRow)
	}
	r.checkSourceManager(source, destination, gen, continuing, "a", 2)
	if r.count(`select count(*) from step_starts where issue = $1 and task = 'c' and kind = 'step'`, source) != 0 ||
		r.record(source).Phase == phase.Done || r.issue(source).Status == "done" {
		t.Fatal("finishing the subset started work still waiting for a or closed the source")
	}

	runs := make([]handoverDispatchStep, 0, 3)
	for i, w := range []*handoverWorker{bWorker, early, final} {
		place := i + 1
		actual := r.awaitStep(source, "b", place, w.session, "passed")
		persisted := r.attempt(source, "b", place)
		if r.runs(source, "b", place) != 1 || persisted.Starts != 1 || persisted.Claim != w.launch.Claim {
			t.Fatalf("subset single execution: b ran on more than one agent or twice: step %d, %+v", place, persisted)
		}
		if actual.ID != persisted.ID || persisted.Generation != gen || actual.EndCommit != head || persisted.EndCommit != head {
			t.Fatalf("Dispatch did not record b's original step %d at %s: %+v, daemon %+v", place, head, actual, persisted)
		}
		runs = append(runs, actual)
	}
	attestation := r.awaitSubsetAttestation(original, runs[2].ID, head)
	visibleClaim := r.readSubsetClaim(source, destination, operation)
	return map[string]any{"issue": source, "task_id": original.ID.String(), "block_id": original.BlockID, "branch": b.branch,
		"generation": gen, "operation": operation, "replayed_outbox_row": receiptRow, "dispatch_replays": r.replays.Load(),
		"manager_session": r.architects[source].session, "continuing_step": continuedRun,
		"executor_claims": []string{string(bWorker.launch.Claim), string(early.launch.Claim), string(final.launch.Claim)},
		"steps":           runs, "head": head, "attestation": attestation, "plan_refusal": planRefusal, "completion_refusal": rejected.Code,
		"author_refusal": "VERDICT_ROLE_FORBIDDEN", "source_status": r.issue(source).Status, "visible_claim": visibleClaim}
}

type visibleSubsetClaim struct {
	Tree      string `json:"tree"`
	Operation string `json:"operation"`
}

func (r *composedSubsetRig) readSubsetClaim(source, destination, operation string) visibleSubsetClaim {
	r.t.Helper()
	var answer struct {
		Tasks []struct {
			Task  string              `json:"task"`
			Claim *visibleSubsetClaim `json:"task_claim"`
		} `json:"tasks"`
	}
	dispatchCallAs(r.t, r.baseURL, http.MethodGet, "/api/v1/issues/"+source+"/steps", nil, &answer, asPerson)
	want := visibleSubsetClaim{Tree: destination, Operation: operation}
	var claimed, unclaimed bool
	for _, task := range answer.Tasks {
		switch task.Task {
		case "a":
			if task.Claim != nil {
				r.t.Fatalf("subset visibility: the unclaimed task a shows a reservation: %+v", task.Claim)
			}
			unclaimed = true
		case "b":
			if task.Claim == nil || *task.Claim != want {
				r.t.Fatalf("subset visibility: the original b shows reservation %+v, want %+v", task.Claim, want)
			}
			claimed = true
		}
	}
	if !claimed || !unclaimed {
		r.t.Fatalf("subset visibility: the source's Steps omitted either a or b: %+v", answer.Tasks)
	}
	return want
}

func (r *composedSubsetRig) checkSourceManager(source, destination string, gen uint64, worker *handoverWorker, task string, place int) {
	r.t.Helper()
	known := r.record(source)
	shown := r.issue(source)
	live := r.d.claim(worker.launch.Claim)
	attempt := r.attempt(source, task, place)
	if known.Tree != source || known.Generation != gen || shown.Parent == nil || *shown.Parent != destination ||
		!hasTakeoverArchitect(r.holders(source), r.architects[source].session) ||
		(live.State != string(supervise.StateWorking) && live.State != string(supervise.StateIdle)) || live.Session != worker.session || attempt.Run != "open" ||
		attempt.Claim != worker.launch.Claim || r.count(`select count(*) from issue_managers where issue = $1`, source) != 0 {
		r.t.Fatalf("subset scope: the source manager or its other worker lost control: tree %s, generation %d, worker %+v, run %+v", known.Tree, known.Generation, live, attempt)
	}
}

func (r *composedSubsetRig) editSourcePlan(source, artifact, old, newText string, version int) {
	r.t.Helper()
	writer := cliShell{t: r.t, dir: r.t.TempDir(), base: r.baseURL, session: r.architects[source].session, token: r.scratch.token}
	ops, err := json.Marshal([]map[string]string{{"op": "replace", "find": old, "with": newText}})
	if err != nil {
		r.t.Fatal(err)
	}
	if out := r.cli(writer, "doc-edit", "--issue", source, "--artifact", artifact, "--ops-json", string(ops)); !strings.Contains(out, fmt.Sprintf("(version %d)", version)) {
		r.t.Fatalf("the source's published plan did not reach version %d: %s", version, out)
	}
	r.quiet(source)
}

func (r *composedSubsetRig) keepSourcePlan(source, destination, artifact string, gen uint64, version int) string {
	r.t.Helper()
	status, body := r.register(r.grant(destination), source, artifact, version)
	if status == http.StatusOK {
		r.t.Fatalf("subset scope: the source manager or its other worker lost control: the contributor registered the source plan: %s", body)
	}
	var refusal api.Failure
	if status != http.StatusForbidden || json.Unmarshal(body, &refusal) != nil || refusal.Code != "ISSUE_OUTSIDE_TREE" ||
		r.count(`select count(*) from issue_plans where issue = $1 and generation = $2 and version = $3`, source, gen, version) != 0 {
		r.t.Fatalf("the contributor's register_plan = %d %s, want no change and 403 ISSUE_OUTSIDE_TREE", status, body)
	}
	r.selectSourceVersion(source, artifact, version)
	return refusal.Code
}

func (r *composedSubsetRig) selectSourceVersion(source, artifact string, version int) {
	r.t.Helper()
	status, body := r.register(r.grant(source), source, artifact, version)
	var answer api.PlanRegisterResponse
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Plan.Version != version {
		r.t.Fatalf("subset scope: the source manager or its other worker lost control: registering source plan version %d returned %d %s", version, status, body)
	}
}

func (r *composedSubsetRig) submitSubsetCheck(w *handoverWorker, head, verdict string) (int, []byte) {
	r.t.Helper()
	status, body := r.workerGrant(w.launch, w.session, w.secret)
	var grant api.GrantResponse
	if status != http.StatusOK || json.Unmarshal(body, &grant) != nil || grant.GrantID == "" {
		r.t.Fatalf("grant for %s = %d %s", w.launch.Claim, status, body)
	}
	return r.d.request(http.MethodPost, "/legion/v1/handoff/complete", api.HandoffCompleteRequest{
		GrantID: grant.GrantID, Summary: "Checked the original b head", Commit: head, Verdict: verdict,
	}, false)
}

func (r *composedSubsetRig) passSubsetCheck(w *handoverWorker, head string) {
	r.t.Helper()
	if status, body := r.submitSubsetCheck(w, head, "pass"); status != http.StatusOK {
		r.t.Fatalf("%s's pass at %s = %d %s", w.launch.Claim, head, status, body)
	}
	w.shim.send(shimwire.AgentEnd{})
	w.shim.send(shimwire.PromptResult{ID: w.prompt.ID, AgentInvoked: true, Status: "completed"})
}

func (r *composedSubsetRig) subsetEvidence(source string, gen uint64) string {
	r.t.Helper()
	var evidence string
	if err := r.pool.QueryRow(r.t.Context(), `select jsonb_build_array(
		(select jsonb_build_array(state, position, step_wait, passed_head) from plan_tasks where issue = $1 and generation = $2 and task = 'b'),
		(select jsonb_agg(jsonb_build_array(place, starts, claim, run, end_commit) order by place, starts)
		 from step_starts where issue = $1 and generation = $2 and task = 'b' and kind = 'step'),
		(select jsonb_agg(to_jsonb(a) order by task, attester, position) from task_attestations a
		 where issue = $1 and generation = $2 and (task = 'b' or attester = 'b')))::text`, source, gen).Scan(&evidence); err != nil {
		r.t.Fatal(err)
	}
	return evidence
}

type subsetAttestation struct {
	Generation uint64 `json:"generation"`
	Task       string `json:"task"`
	Attester   string `json:"attester"`
	Block      string `json:"task_block_id"`
	FromBlock  string `json:"attester_block_id"`
	Place      int    `json:"place"`
	Step       string `json:"step"`
	SourceHead string `json:"source_head"`
	ReadHead   string `json:"read_head"`
	Verdict    string `json:"verdict"`
}

func (r *composedSubsetRig) awaitSubsetAttestation(task record.PlanTask, run, head string) subsetAttestation {
	r.t.Helper()
	var attestation subsetAttestation
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "Dispatch to show b's independent attestation", func() bool {
		var answer struct {
			Issue        string              `json:"issue"`
			Attestations []subsetAttestation `json:"attestations"`
		}
		dispatchCallAs(r.t, r.baseURL, http.MethodGet, "/api/v1/issues/"+task.Issue+"/attestations", nil, &answer, asPerson)
		for _, evidence := range answer.Attestations {
			if answer.Issue == task.Issue && evidence.Generation == task.Generation && evidence.Task == task.Task &&
				evidence.Attester == task.Task && evidence.Block == task.BlockID && evidence.FromBlock == task.BlockID &&
				evidence.Place == 3 && evidence.Step == run && evidence.SourceHead == head && evidence.ReadHead == head &&
				evidence.Verdict == "pass" {
				attestation = evidence
				return true
			}
		}
		return false
	})
	return attestation
}

func (r *composedSubsetRig) approvalSubset(destination string) map[string]any {
	t := r.t
	t.Helper()
	source := r.admitCLI("Reservoir")
	r.selectSourcePlan(source, strings.Join([]string{handoverTask(source, "b2", "implementer"),
		handoverTask(source, "t2", "tester", "b2")}, "\n"), 2)
	gen := r.record(source).Generation
	r.registerGate(source, r.issue(source).PrimaryArtifactID, func() string { return r.grant(source) })
	r.reparentSource(source, destination)
	before, _ := r.selectedTask(source, "b2", gen)
	operation := uuid.NewString()
	r.claimAnswer(destination, source, "b2", operation, record.TakeInPending, record.TakeInTaken)
	r.awaitClaim(operation)
	r.expectReservation(before, destination, operation)
	var settledAt time.Time
	if err := r.pool.QueryRow(t.Context(), `select processed_at from processed_events where source = 'outbox' and event_id = $1`,
		"take-in-settled:"+operation).Scan(&settledAt); err != nil {
		t.Fatalf("read the pending-approval claim's settlement time: %v", err)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "an admission pass after the claim while the source awaits approval", func() bool {
		r.owedPasses.mu.Lock()
		defer r.owedPasses.mu.Unlock()
		return r.owedPasses.last.Began.After(settledAt) && r.owedPasses.paid >= r.owedPasses.owed
	})
	if r.runs(source, "b2", 1) != 0 {
		premature := r.workerFor(source, "b2", 1)
		r.takeStep(premature, "b2", 1)
		t.Fatal("subset approval: a pending-approval source task started on the parent's approval")
	}
	if gate := r.d.state().Issues[source].DesignGate; gate == nil || gate.ApprovedVersion != nil {
		t.Fatalf("the source gate was not pending at the claim's settlement: %+v", gate)
	}
	r.cli(r.person, "review", "--issue", source, "--version", "1", "--verdict", "approved")
	r.quiet(source)
	worker := r.workerFor(source, "b2", 1)
	r.takeStep(worker, "b2", 1)
	after, steps := r.selectedTask(source, "b2", gen)
	if after.ID != before.ID || after.BlockID != before.BlockID || len(steps) != 1 || !strings.Contains(steps[0].AgentKey, operation) ||
		r.runs(source, "b2", 1) != 1 || worker.launch.Issue != source {
		t.Fatalf("the source's approval did not start exactly its claimed b2: %+v with steps %+v, worker %s", after, steps, worker.launch.Claim)
	}
	return map[string]any{"issue": source, "operation": operation, "generation": gen, "block_id": before.BlockID,
		"executor_claim": worker.launch.Claim, "step": r.attempt(source, "b2", 1), "approved_by": source}
}

func (r *composedSubsetRig) outsideSubset(destination string) map[string]any {
	t := r.t
	t.Helper()
	source := r.admitCLI("Turbine")
	r.selectSourcePlan(source, strings.Join([]string{handoverTask(source, "a3", "implementer:k"),
		handoverTask(source, "b3", "implementer:k"),
		handoverTask(source, "c3", "implementer", "a3", "b3"),
		handoverTask(source, "t3", "tester", "a3", "b3", "c3")}, "\n"), 4)
	r.openTakeoverGate(source)
	worker := r.workerFor(source, "a3", 1)
	r.takeStep(worker, "a3", 1)
	gen := r.record(source).Generation
	before := r.awaitAgentWait(source, "b3", gen)
	if r.issue(source).Parent != nil {
		t.Fatal("the denied row must be outside the destination's Dispatch composition")
	}
	operation := uuid.NewString()
	status, body := r.claimTask(destination, source, "b3", operation)
	if status == http.StatusOK {
		r.awaitClaim(operation)
		r.expectReservation(before, destination, operation)
		unauthorized := r.workerFor(source, "b3", 1)
		r.takeStep(unauthorized, "b3", 1)
		_, steps := r.selectedTask(source, "b3", gen)
		if unauthorized.launch.Claim == worker.launch.Claim || len(steps) != 1 || !strings.Contains(steps[0].AgentKey, operation) {
			t.Fatal("the outside claim did not assign the started task to its contributor")
		}
		t.Fatalf("subset access: an unauthorized contributor started the task: %s under operation %s", unauthorized.launch.Claim, operation)
	}
	requireTakeoverRefusal(t, "the claim outside the composition", status, body, http.StatusConflict, "TASK_CLAIM_OUTSIDE")
	after, _ := r.selectedTask(source, "b3", gen)
	if after.ID != before.ID || after.StepWait != record.StepWaitAgent || r.runs(source, "b3", 1) != 0 ||
		r.dispatchCount(`select count(*) from task_reservations where issue_key = $1`, source) != 0 ||
		r.count(`select count(*) from task_claims where operation = $1`, operation) != 0 {
		t.Fatal("the refused claim changed the waiting source task or recorded a reservation")
	}
	return map[string]any{"issue": source, "operation": operation, "generation": gen, "block_id": before.BlockID, "refusal": "TASK_CLAIM_OUTSIDE"}
}

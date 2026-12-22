package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestSubsetClaimRacesSourceStartOnOneReservation(t *testing.T) {
	t.Parallel()
	arrived, release := make(chan struct{}), make(chan struct{})
	committed, releaseReceipt := make(chan struct{}), make(chan struct{})
	loseReceipt := sync.OnceFunc(func() { close(releaseReceipt) })
	lost := errors.New("lost subset reservation receipt")
	var writes, replays atomic.Int32
	var dropped atomic.Bool
	keys := make(chan string, 4)
	var first sync.Once
	continueWrite := sync.OnceFunc(func() { close(release) })
	r := newTakeInRig(t, 3, func(board *scratchDispatch) string {
		base := takeInProxy(t, board, func(proxy *httputil.ReverseProxy) http.Handler {
			proxy.ModifyResponse = func(response *http.Response) error {
				if response.StatusCode != http.StatusOK || !takeInPOST(response.Request) {
					return nil
				}
				if response.Header.Get(dispatch.IdempotencyReplayedHeader) == "?1" {
					replays.Add(1)
					return nil
				}
				if !dropped.CompareAndSwap(false, true) {
					return nil
				}
				close(committed)
				select {
				case <-releaseReceipt:
				case <-response.Request.Context().Done():
				}
				return lost
			}
			proxy.ErrorHandler = func(w http.ResponseWriter, req *http.Request, err error) {
				if errors.Is(err, lost) {
					panic(http.ErrAbortHandler)
				}
				http.Error(w, err.Error(), http.StatusBadGateway)
			}
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if takeInPOST(req) {
					first.Do(func() { close(arrived) })
					select {
					case <-release:
					case <-req.Context().Done():
						return
					}
					if dropped.Load() {
						select {
						case <-releaseReceipt:
						case <-req.Context().Done():
							return
						}
					}
					writes.Add(1)
					select {
					case keys <- req.Header.Get(dispatch.IdempotencyKeyHeader):
					default:
					}
				}
				proxy.ServeHTTP(w, req)
			})
		})
		t.Cleanup(continueWrite)
		t.Cleanup(loseReceipt)
		return base
	})
	taker, source, competitor := r.key, r.issues[1].key, r.issues[2].key
	r.on(source)
	r.giveTasksPlan(tasksPlan{
		order: []string{"a", "b", "c", "finish"},
		needs: map[string][]string{"c": {"a"}, "finish": {"a", "b", "c"}},
		steps: map[string]string{"a": "implementer:k", "b": "implementer:k", "c": "implementer", "finish": "tester"},
	})
	r.openGate(phase.Implementing)
	worker, a := subsetClaimStep(r, "a", 1)
	awaitSubsetAgentWait(r, "b")
	reparentSubsetRoot(r, source, taker)
	reparentSubsetRoot(r, competitor, taker)
	grant := r.workerOf(taker, claim.RoleArchitect).grant()
	launches := r.issueLaunches(source)
	runs := r.stepStartsOf(source)
	assertSubsetRefusal(r, grant, source, []string{"a", "b"}, "TAKE_IN_HELD", "task a")
	assertSubsetRefusal(r, grant, source, []string{"c"}, "TASK_CLAIM_NOT_READY", "needs "+source+"/a")
	assertSubsetReservations(r, source, nil)
	if got := r.taskRows()["b"]; got.wait != record.StepWaitAgent || got.open {
		t.Fatalf("refused claims moved b out of its agent wait: %+v", got)
	}
	if !slices.Equal(r.issueLaunches(source), launches) || !slices.Equal(r.stepStartsOf(source), runs) {
		t.Fatal("refused claims started source work")
	}

	generation := r.d.state().Issues[source].Generation
	bTask := subsetPlanTask(r, source, generation, "b")
	stale := record.SuperviseRequest{Op: "start", Tree: source, Role: claim.RoleImplementer, Claim: worker.token,
		Generation: generation, Phase: phase.Implementing, PlanTask: "b", Branch: bTask.Branch, Task: "Stale start of task b."}
	payload, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	var staleID int64
	if err := r.st.Pool().QueryRow(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, $2::jsonb, 0, now() + interval '1 day', '') returning id`, source, payload).Scan(&staleID); err != nil {
		t.Fatalf("queue b's stale source start: %v", err)
	}

	operation := uuid.NewString()
	assertSubsetAnswer(r, grant, source, operation, "b", record.TakeInPending)
	select {
	case <-arrived:
	case <-time.After(stepRecordsWait):
		t.Fatal("the pending subset claim did not reach the Dispatch write barrier")
	}
	assertSubsetReservations(r, source, nil)
	var queued bool
	if err := r.st.Pool().QueryRow(t.Context(), `select exists(select from outbox where id = $1)`, staleID).Scan(&queued); err != nil || queued {
		t.Fatalf("the pending claim did not discard b's stale start %d: queued=%t, err=%v", staleID, queued, err)
	}
	r.workStep(worker, a)
	subsetClaimStep(r, "c", 1)
	worker.waitState(supervise.StateIdle)
	assertNoSubsetStart(r, source, "b")

	continueWrite()
	select {
	case <-committed:
	case <-time.After(stepRecordsWait):
		t.Fatal("Dispatch did not commit before the response barrier")
	}
	reserved := []string{subsetReservation(bTask, operation, taker)}
	assertSubsetReservations(r, source, reserved)
	assertSubsetAnswer(r, grant, source, operation, "b", record.TakeInPending)
	assertNoSubsetStart(r, source, "b")
	loseReceipt()
	awaitSubsetTaken(r, operation)
	if writes.Load() != 2 || replays.Load() != 1 {
		t.Fatalf("the lost receipt led to %d writes and %d cached replays, want two writes and one replay", writes.Load(), replays.Load())
	}
	firstKey, retryKey := <-keys, <-keys
	if firstKey == "" || retryKey != firstKey {
		t.Fatalf("the retry changed the Dispatch idempotency key: %q -> %q", firstKey, retryKey)
	}
	bWorker, _ := subsetClaimStep(r, "b", 1)
	if bWorker.issue != source || bWorker.token == worker.token || bWorker.session == worker.session {
		t.Fatalf("b was given to %s/%s on %s, want a fresh claim of %s, not %s/%s", bWorker.token, bWorker.session, bWorker.issue, source, worker.token, worker.session)
	}
	assertSubsetRefusal(r, r.workerOf(competitor, claim.RoleArchitect).grant(), source, []string{"b"}, "TAKE_IN_HELD", operation)
	assertSubsetReservations(r, source, reserved)
	if n := subsetStepRuns(r, source, "b", 1); n != 1 {
		t.Fatalf("b's first step ran %d times, want one run", n)
	}
}

func TestSubsetClaimFencesACopiedSourceStart(t *testing.T) {
	t.Parallel()
	copied, release := make(chan record.OutboxRow, 1), make(chan struct{})
	var captured atomic.Bool
	releaseCopy := sync.OnceFunc(func() { close(release) })
	r := newTakeInRig(t, 2, nil, func(r *tasksRig) {
		source := r.issues[1].key
		r.tuneBoot = func(o *overrides) {
			o.beforeStartTask = func(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) {
				if row.Issue != source || payload.PlanTask != "b" || !captured.CompareAndSwap(false, true) {
					return
				}
				copied <- row
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
		}
	})
	t.Cleanup(releaseCopy)
	taker, source := r.key, r.issues[1].key
	r.givePlan("implementer", "tester")
	r.openGate(phase.Implementing)
	grant := r.workerOf(taker, claim.RoleArchitect).grant()
	r.on(source)
	r.giveTasksPlan(tasksPlan{order: []string{"b", "verify"}, needs: map[string][]string{"verify": {"b"}},
		steps: map[string]string{"b": "implementer", "verify": "tester"}})
	reparentSubsetRoot(r, source, taker)
	r.openGate(phase.Implementing)
	var original record.OutboxRow
	select {
	case original = <-copied:
	case <-time.After(stepRecordsWait):
		t.Fatal("the source's first start of b did not reach the delivery barrier")
	}
	if original.LeaseToken == "" {
		t.Fatal("the source's copied row did not hold a lease")
	}
	assertSubsetRefusal(r, grant, source, []string{"b"}, "TAKE_IN_HELD", fmt.Sprintf("outbox row %d", original.ID))
	assertSubsetReservations(r, source, nil)

	if tag, err := r.st.Pool().Exec(t.Context(), `update outbox set lease_token = '', lease_until = null
		where id = $1 and lease_token = $2`, original.ID, original.LeaseToken); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the copied start %d lose its lease: %v (%s)", original.ID, err, tag)
	}
	operation := uuid.NewString()
	assertSubsetAnswer(r, grant, source, operation, "b", record.TakeInPending, record.TakeInTaken)
	awaitSubsetTaken(r, operation)
	b := subsetPlanTask(r, source, r.d.state().Issues[source].Generation, "b")
	assertSubsetReservations(r, source, []string{subsetReservation(b, operation, taker)})
	releaseCopy()
	worker, step := subsetClaimStep(r, "b", 1)
	originalToken := r.tokenOf(source, claim.RoleImplementer)
	if worker.token == originalToken || worker.issue != source {
		t.Fatalf("the copied source start gave b to %s on %s, want a new executor of %s", worker.token, worker.issue, source)
	}
	var open int
	var staleDelivery bool
	if err := r.st.Pool().QueryRow(t.Context(), `select
		(select count(*) from step_starts where issue = $1 and task = 'b' and kind = 'step' and place = 1 and run = 'open'),
		exists(select from pending_task_deliveries where claim_token = $2 and plan_task = 'b')`, source, originalToken).
		Scan(&open, &staleDelivery); err != nil || open != 1 || staleDelivery {
		t.Fatalf("after releasing the expired copy, b has %d open first-step runs and stale delivery=%t; want one fresh run: %v", open, staleDelivery, err)
	}
	r.workStep(worker, step)
}

func TestRegisteredSubsetFinishesOriginalTaskWithoutClosingSource(t *testing.T) {
	t.Parallel()
	r := newTakeInRig(t, 2, nil)
	taker, source := r.key, r.issues[1].key
	destinationPlan := `:::plan_role{#checker type="review"}
Review the destination's change.
:::

` + planOf("implementer", "checker")
	if status, body := r.registerPlan(r.document("plan.md", destinationPlan), 1); status != http.StatusOK {
		t.Fatalf("register the destination's plan = %d %s", status, body)
	}

	r.on(source)
	sourcePlan := `:::plan_role{#checker type="testing"}
Test the source's change.
:::

` + r.planText(tasksPlan{
		order: []string{"a", "b", "finish"},
		needs: map[string][]string{"finish": {"a", "b"}},
		steps: map[string]string{"a": "implementer:k checker:check", "b": "implementer:k checker:k", "finish": "tester"},
	})
	artifact := r.document("plan.md", sourcePlan)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the source's plan = %d %s", status, body)
	}
	r.openGate(phase.Implementing)
	aWorker, a := subsetClaimStep(r, "a", 1)
	awaitSubsetAgentWait(r, "b")
	reparentSubsetRoot(r, source, taker)
	generation := r.d.state().Issues[source].Generation
	before := subsetPlanTask(r, source, generation, "b")
	if before.BlockID == "" || before.Branch == "" || before.Branch == a.branch {
		t.Fatalf("before the claim b has no separate original block and branch: %+v", before)
	}

	grant := r.workerOf(taker, claim.RoleArchitect).grant()
	operation := uuid.NewString()
	assertSubsetAnswer(r, grant, source, operation, "b", record.TakeInPending, record.TakeInTaken)
	awaitSubsetTaken(r, operation)
	bWorker, b := subsetClaimStep(r, "b", 1)
	if bWorker.issue != source || bWorker.token == aWorker.token || bWorker.session == aWorker.session || b.branch != before.Branch {
		t.Fatalf("b started on %s/%s in %s on %s; want its own claim on %s's original branch %s, apart from a's claim %s",
			bWorker.token, bWorker.session, bWorker.issue, b.branch, source, before.Branch, aWorker.token)
	}
	if got := r.storedPlan(source, generation); got.Version.ArtifactID != artifact || got.Version.Version != 1 {
		t.Fatalf("claim changed the original selected plan: %+v", got.Version)
	}

	r.editPlan(artifact, map[string]any{"op": "replace", "find": "Write finish.txt, the work of task finish.", "with": "Test the joined work."}, 2)
	status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: grant, Issue: source, ArtifactID: artifact, Version: 2,
	}, false)
	requireTakeoverRefusal(t, "claiming architect's register_plan on the source", status, body, http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
	if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
		t.Fatalf("source architect's register_plan of version 2 = %d %s", status, body)
	}
	if got := r.storedPlan(source, generation); got.Version.ArtifactID != artifact || got.Version.Version != 2 {
		t.Fatalf("the source architect did not select version 2: %+v", got.Version)
	}
	if got := subsetPlanTask(r, source, generation, "b"); got.ID != before.ID || got.BlockID != before.BlockID || got.Branch != before.Branch {
		t.Fatalf("version 2 replaced the original b (id %v, block %s, branch %s): %+v", before.ID, before.BlockID, before.Branch, got)
	}

	r.workStep(bWorker, b)
	checker, check := subsetClaimStep(r, "b", 2)
	if checker.role != "checker" || checker.issue != source || check.phase != string(phase.Step) || check.branch != before.Branch {
		t.Fatalf("b's next step = %+v in %s as %s, want the original b's checker on %s", check, checker.issue, checker.role, before.Branch)
	}
	if checker.token == bWorker.token || checker.session == bWorker.session {
		t.Fatalf("b's checker %s/%s shares the implementation author's claim or session", checker.token, checker.session)
	}
	if impl, check := lastLaunch(t, r.rt, bWorker.token), lastLaunch(t, r.rt, checker.token); !check.PlanRole ||
		impl.Env["GIT_AUTHOR_NAME"] != "legion-implement[bot]" || check.Env["GIT_AUTHOR_NAME"] != "legion-review[bot]" {
		t.Fatalf("b's implementation and attestation must use separate Apps: implementer=%q checker=%q plan role=%t",
			impl.Env["GIT_AUTHOR_NAME"], check.Env["GIT_AUTHOR_NAME"], check.PlanRole)
	}
	r.workStep(aWorker, a)
	sourceChecker, _ := subsetClaimStep(r, "a", 2)
	if sourceChecker.role != checker.role || sourceChecker.token == checker.token || sourceChecker.session == checker.session || r.lasts["a"] == r.lasts["b"] {
		t.Fatalf("the wrong report must come from the source's distinct checker of another head: source=%s/%s subset=%s/%s",
			sourceChecker.token, sourceChecker.session, checker.token, checker.session)
	}
	evidence := subsetStepEvidence(r, source)
	report := api.HandoffCompleteRequest{Summary: "checked the source change", Verdict: "pass", Commit: r.lasts["b"]}
	status, author := r.complete(bWorker, report)
	requireTakeoverRefusal(t, "b's checker report from its implementation author", status, []byte(author), http.StatusBadRequest, "VERDICT_ROLE_FORBIDDEN")
	if subsetStepEvidence(r, source) != evidence {
		t.Fatalf("the implementation author's report changed b's checker run or evidence: %s", author)
	}
	status, wrong := r.complete(sourceChecker, report)
	requireTakeoverRefusal(t, "b's checker report from the source's same-role agent", status, []byte(wrong), http.StatusConflict, "ATTESTATION_OLD_HEAD")
	if !strings.Contains(wrong, r.lasts["a"]) || !strings.Contains(wrong, r.lasts["b"]) || subsetStepEvidence(r, source) != evidence {
		t.Fatalf("the wrong claim's report changed b's run or evidence, or the refusal did not distinguish the two heads: %s", wrong)
	}
	if row := r.taskRows()["b"]; !row.open || row.state != record.TaskRunning {
		t.Fatalf("the refused completion changed b's running checker step: %+v", row)
	}

	runs, launches := r.stepStartsOf(source), r.issueLaunches(source)
	assertSubsetAnswer(r, grant, source, operation, "b", record.TakeInTaken)
	if !slices.Equal(r.stepStartsOf(source), runs) || !slices.Equal(r.issueLaunches(source), launches) {
		t.Fatal("replaying a taken subset claim started source work")
	}
	if status, body := r.complete(checker, report); status != http.StatusOK {
		t.Fatalf("b's checker report from its claim = %d %s, want 200", status, body)
	}
	checker.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "b to finish its own steps while a still runs", func() bool {
		rows := r.taskRows()
		return rows["b"].state.StepsPassed() && !rows["b"].open && rows["a"].open
	})
	awaitSubsetStepRecords(r, source, generation, bWorker, checker, report.Commit)
	for _, place := range []int{1, 2} {
		if runs := subsetStepRuns(r, source, "b", place); runs != 1 {
			t.Fatalf("b ran step %d %d times, want one run after replay", place, runs)
		}
	}
	var shown scratchIssue
	r.person(http.MethodGet, "/api/v1/issues/"+source, nil, http.StatusOK, &shown)
	if got := r.d.state().Issues[source]; got.Tree != source || got.Generation != generation || got.Phase == phase.Done || shown.Status == "done" || shown.Parent == nil || *shown.Parent != taker {
		t.Fatalf("the source must stay open in its own tree at generation %d under Dispatch parent %s: daemon=%+v Dispatch=%+v", generation, taker, got, shown)
	}
}

func TestSubsetClaimRespectsCompositionAndSourceGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pending bool
		refuse  bool
		started bool
	}{
		{name: "taken before the source gate opens"},
		{name: "the source gate opens while the claim is pending", pending: true},
		{name: "Dispatch refuses after the source gate opens", pending: true, refuse: true},
		{name: "the source start wins", started: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arrived, release := make(chan struct{}), make(chan struct{})
			continueWrite := sync.OnceFunc(func() { close(release) })
			var once sync.Once
			r := newTakeInRig(t, 2, func(board *scratchDispatch) string {
				base := takeInProxy(t, board, func(proxy *httputil.ReverseProxy) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
						if tc.pending && takeInPOST(req) {
							once.Do(func() { close(arrived) })
							select {
							case <-release:
							case <-req.Context().Done():
								return
							}
						}
						proxy.ServeHTTP(w, req)
					})
				})
				t.Cleanup(continueWrite)
				return base
			})
			taker, source := r.key, r.issues[1].key
			r.givePlan("implementer", "tester")
			r.openGate(phase.Implementing)
			grant := r.workerOf(taker, claim.RoleArchitect).grant()
			r.on(source)
			r.giveTasksPlan(tasksPlan{order: []string{"b", "verify"}, needs: map[string][]string{"verify": {"b"}},
				steps: map[string]string{"b": "implementer", "verify": "tester"}})
			spec := r.specs[source]
			if status, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{
				"grantId": r.worker(claim.RoleArchitect).grant(), "issue": source, "artifactId": spec, "version": 1,
			}, false); status != http.StatusOK {
				t.Fatalf("register the unapproved source gate = %d %s", status, body)
			}
			approve := func() {
				r.person(http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
			}
			assertSubsetRefusal(r, grant, source, []string{"b"}, "TASK_CLAIM_OUTSIDE", source)
			reparentSubsetRoot(r, source, taker)
			b := subsetPlanTask(r, source, r.d.state().Issues[source].Generation, "b")
			operation := uuid.NewString()
			if tc.started {
				approve()
				worker, step := subsetClaimStep(r, "b", 1)
				assertSubsetRefusal(r, grant, source, []string{"b"}, "TAKE_IN_HELD", "task b")
				assertSubsetReservations(r, source, nil)
				if worker.token != r.tokenOf(source, claim.RoleImplementer) || subsetStepRuns(r, source, "b", 1) != 1 {
					t.Fatalf("the original start of b should win once on the source's implementer, got %s", worker.token)
				}
				r.workStep(worker, step)
				return
			}
			assertSubsetAnswer(r, grant, source, operation, "b", record.TakeInPending, record.TakeInTaken)
			if tc.pending {
				select {
				case <-arrived:
				case <-time.After(stepRecordsWait):
					t.Fatal("the pending subset claim did not reach the Dispatch write barrier")
				}
				approve()
				testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the daemon to observe the source's approval", func() bool {
					for _, step := range r.d.state().Issues[source].GatedSteps {
						if step.Status == api.GatedStepApproved {
							return true
						}
					}
					return false
				})
				assertNoSubsetStart(r, source, "b")
				if tc.refuse {
					var shown scratchIssue
					r.person(http.MethodPatch, "/api/v1/issues/"+source, map[string]any{"parent": nil}, http.StatusOK, &shown)
					awaitTakeInObservation(r, source, shown.LastSeq)
				}
				continueWrite()
			}
			if tc.refuse {
				awaitSubsetSettlement(r, operation, "refused", "TAKE_IN_NOT_PERMITTED")
				assertSubsetReservations(r, source, nil)
			} else {
				awaitSubsetTaken(r, operation)
				assertSubsetReservations(r, source, []string{subsetReservation(b, operation, taker)})
			}
			if !tc.pending {
				assertNoSubsetStart(r, source, "b")
				approve()
			}
			worker, _ := subsetClaimStep(r, "b", 1)
			if worker.issue != source || subsetStepRuns(r, source, "b", 1) != 1 ||
				tc.refuse && worker.token != r.tokenOf(source, claim.RoleImplementer) {
				t.Fatalf("the settled claim and source gate must start one b on %s (source agent on refusal=%t), got %s", source, tc.refuse, worker.token)
			}
		})
	}
}

func reparentSubsetRoot(r *tasksRig, source, parent string) {
	r.t.Helper()
	var shown scratchIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+source, map[string]string{"parent": parent}, http.StatusOK, &shown)
	if shown.Parent == nil || *shown.Parent != parent {
		r.t.Fatalf("Dispatch did not put %s under %s: %+v", source, parent, shown)
	}
	awaitTakeInObservation(r, source, shown.LastSeq)
	if got := r.d.state().Issues[source].Tree; got != source {
		r.t.Fatalf("reparenting %s changed its managing environment to %s", source, got)
	}
}

func subsetClaimStep(r *tasksRig, task string, place int) (*stepClaimant, taskStep) {
	r.t.Helper()
	return r.stepWhere("a step of task "+task, func(step taskStep) bool { return step.task == task && step.place == place })
}

func awaitSubsetAgentWait(r *tasksRig, task string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, task+" to wait for its original agent", func() bool {
		row := r.taskRows()[task]
		return row.wait == record.StepWaitAgent && !row.open
	})
}

func requestSubsetClaim(r *tasksRig, grant, source, operation string, tasks []string) (int, []byte) {
	return r.d.request(http.MethodPost, takeInPath, map[string]any{
		"grantId": grant, "issue": source, "operation": operation, "tasks": tasks,
	}, false)
}

func assertSubsetAnswer(r *tasksRig, grant, source, operation, task string, want ...record.TakeInState) {
	r.t.Helper()
	status, body := requestSubsetClaim(r, grant, source, operation, []string{task})
	var answer api.TakeInResponse
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Kind != "subset" ||
		answer.Operation != operation || !slices.Contains(want, answer.State) {
		r.t.Fatalf("subset claim of %s in %s = %d %s, want operation %s in %v", task, source, status, body, operation, want)
	}
}

func assertSubsetRefusal(r *tasksRig, grant, source string, tasks []string, code, reason string) {
	r.t.Helper()
	status, body := requestSubsetClaim(r, grant, source, uuid.NewString(), tasks)
	var answer api.Failure
	if status != http.StatusConflict || json.Unmarshal(body, &answer) != nil || answer.Code != code || !strings.Contains(answer.Error, reason) {
		r.t.Fatalf("subset claim of %v in %s = %d %s, want %s naming %q", tasks, source, status, body, code, reason)
	}
}

func awaitSubsetTaken(r *tasksRig, operation string) {
	r.t.Helper()
	awaitSubsetSettlement(r, operation, "taken", "")
}

func awaitSubsetSettlement(r *tasksRig, operation, wantState, wantCode string) {
	r.t.Helper()
	var state, code string
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "subset claim "+operation+" to settle", func() bool {
		return r.st.Pool().QueryRow(r.t.Context(), `select state, refusal_code from task_claims where operation = $1`, operation).
			Scan(&state, &code) == nil && state != "pending"
	})
	if state != wantState || code != wantCode {
		r.t.Fatalf("subset claim %s settled as %s %s, want %s %s", operation, state, code, wantState, wantCode)
	}
}

func subsetReservation(task record.PlanTask, operation, tree string) string {
	return fmt.Sprintf("%s %d %s %s", task.BlockID, task.Generation, operation, tree)
}

func assertSubsetReservations(r *tasksRig, source string, want []string) {
	r.t.Helper()
	ctx := r.t.Context()
	conn, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		r.t.Fatalf("connect to scratch Dispatch to read task reservations: %v", err)
	}
	defer conn.Close(context.Background())
	var got []string
	if err := conn.QueryRow(ctx, `select coalesce(array_agg(concat_ws(' ', block_id, generation, operation, tree) order by block_id), '{}')
		from task_reservations where issue_key = $1`, source).Scan(&got); err != nil || !slices.Equal(got, want) {
		r.t.Fatalf("Dispatch's task reservations of %s = %v, want %v: %v", source, got, want, err)
	}
}

func subsetStepRuns(r *tasksRig, source, task string, place int) int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from step_starts where issue = $1 and task = $2 and kind = 'step' and place = $3`,
		source, task, place).Scan(&count); err != nil {
		r.t.Fatalf("count runs of step %d of task %s in %s: %v", place, task, source, err)
	}
	return count
}

func assertNoSubsetStart(r *tasksRig, source, task string) {
	r.t.Helper()
	var queued int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'planTask' = $2`, source, task).Scan(&queued); err != nil {
		r.t.Fatalf("count queued starts of %s/%s: %v", source, task, err)
	}
	if runs := subsetStepRuns(r, source, task, 1); queued != 0 || runs != 0 {
		r.t.Fatalf("%s/%s started before release: queued starts=%d, first-step runs=%d", source, task, queued, runs)
	}
}

func subsetPlanTask(r *tasksRig, source string, generation uint64, task string) record.PlanTask {
	r.t.Helper()
	row, found := r.storedPlan(source, generation).TaskOf(task)
	if !found {
		r.t.Fatalf("no task %s in %s's plan at generation %d", task, source, generation)
	}
	return row
}

func subsetStepEvidence(r *tasksRig, source string) string {
	r.t.Helper()
	var snapshot string
	if err := r.st.Pool().QueryRow(r.t.Context(), `select jsonb_build_array(
		(select jsonb_agg(jsonb_build_array(starts, run, claim, end_commit) order by starts)
			from step_starts where issue = $1 and task = 'b' and kind = 'step' and place = 2),
		(select jsonb_agg(to_jsonb(a) order by task, attester, position)
			from task_attestations a where issue = $1 and attester = 'b' and position = 2))::text`, source).Scan(&snapshot); err != nil {
		r.t.Fatalf("read the checker run and its attestations in %s: %v", source, err)
	}
	return snapshot
}

func awaitSubsetStepRecords(r *tasksRig, source string, generation uint64, implementer, checker *stepClaimant, head string) {
	r.t.Helper()
	var rows []stepRecordRead
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "Dispatch to record both of b's completed steps on "+source, func() bool {
		read, err := r.readStepsOf(source)
		if err != nil || read.Issue != source {
			return false
		}
		rows = slices.DeleteFunc(read.records(), func(row stepRecordRead) bool { return row.Task != "b" })
		return len(rows) == 2 && rows[0].EndedAt != nil && rows[1].EndedAt != nil && rows[0].EndCommit != nil && rows[1].EndCommit != nil
	})
	for _, want := range []struct {
		place    int
		roleType string
		worker   *stepClaimant
	}{{1, "implementation", implementer}, {2, "testing", checker}} {
		if !slices.ContainsFunc(rows, func(row stepRecordRead) bool {
			return row.ID != "" && row.Kind == "step" && row.Step == want.place && row.Attempt == 1 && row.Generation == generation &&
				row.Role == string(want.worker.role) && row.Type == want.roleType && row.Agent == string(want.worker.token) &&
				row.Session == want.worker.session && row.Result == "passed" && *row.EndCommit == head
		}) {
			r.t.Fatalf("Dispatch's runs of %s/b = %+v, want step %d as %s by %s/%s at %s", source, rows, want.place, want.roleType, want.worker.token, want.worker.session, head)
		}
	}
}

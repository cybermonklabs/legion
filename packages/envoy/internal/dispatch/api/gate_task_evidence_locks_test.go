package api

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// childResultJoin is a parent issue whose join delivers its pull request and depends on the ready
// result of a child issue's task (spec Design: a parent's join can depend on a specific child
// task's ready result), with an independent review of the join that passes the pull request's
// head. The pull request, its base and the review's placement are those of
// TestTaskCarryRefusesADecidingReportThatChangedAfterTheDecision. The pull request head stays
// fixed in every test.
type childResultJoin struct {
	tour             *routeTour
	parent, child    dependencyPlanIssue
	repo, base, head string
	team             string
	childAttempt     string
	childReceipt     string
	joinReceipt      string
}

func newChildResultJoin(t *testing.T) childResultJoin {
	t.Helper()
	tour := newRouteTour(t)
	useQualifiedPlanWriter(t)
	activateQualifiedNeedFixture(t, tour.database)
	r := childResultJoin{tour: tour, team: uuid.NewString(), repo: mergewindowtest.Repo, head: taskWorkflowHead}
	r.child = newDependencyPlanIssue(t, tour, "work")
	r.parent = newDependencyPlanIssue(t, tour, "join", "review")
	work := graphTask("work")
	work["repository"] = "example/producer"
	wantStatus(t, "select the child's task", tour.serve(r.child.selection(t, uuid.NewString(), 2, work)), http.StatusOK)
	wantStatus(t, "select the parent's join of the child's ready result", tour.serve(r.parent.selection(t, uuid.NewString(), 2,
		joinNeeding(r.child), reviewOfJoin("review"))), http.StatusOK)
	h := mergewindowtest.NewHarness(t, tour.database)
	r.base = h.Origin.SHA("main")
	f := r.settlement()
	f.serveTaskPullIdentity(r.repo, settlementPull)
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), r.repo)
	h.Open(settlementPull, f.issue.Key, lifecycleNextHead, "joined", "main")
	verifyFixturePullRepository(t, f.database, r.repo, settlementPull)
	r.childAttempt = r.take(t, r.child, "work")
	childWorker := r.child.worker(t, "session-child-work")
	r.childReceipt = decodeBody[report.Receipt](t, wantStatus(t, "the child's task reports its ready result",
		r.child.submit(t, r.childAttempt, r.child.confirm(t, r.childAttempt, r.team, childWorker), childWorker,
			report.Facts{Summary: "Finished the child's work", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)).ID
	joined := r.take(t, r.parent, "join")
	joiner := r.parent.worker(t, "session-joiner")
	r.joinReceipt = f.reportFor(t, joined, f.confirmAuthor(t, joined, r.team, joiner), joiner, report.Facts{
		Summary: "Joined the child's result", Commit: lifecycleNextHead,
		PullRequest: &report.ResultPullRequest{Repository: r.repo, Number: settlementPull},
	}).ID
	h.Push(settlementPull, r.head)
	verifyFixturePullRepository(t, f.database, r.repo, settlementPull)
	review := r.take(t, r.parent, "review")
	reviewer := r.parent.worker(t, "session-reviewer")
	binding := uuid.NewString()
	wantStatus(t, "confirm the review at the carried head", f.call(t, http.MethodPut,
		"/runs/"+review+"/launches/1"+durableReportBind, f.daemon, report.Binding{
			TeamRun: r.team, Session: reviewer.Token, AgentKey: reviewer.Token, BindingID: binding,
			Repository: r.repo, Revision: r.head, ReadinessRevision: f.launchRevision(t, review),
		}), http.StatusOK)
	passed := f.reportReview(t, review, binding, reviewer, "pass")
	wantStatus(t, "apply the review's pass", f.call(t, http.MethodPut,
		"/runs/"+review+"/report-applications/"+passed.ID, f.daemon, nil), http.StatusOK)
	return r
}

// settlement is the parent as a task settlement fixture, for its placement and pull helpers.
func (r childResultJoin) settlement() taskSettlementFixture {
	return taskSettlementFixture{taskWorkflowRig: r.parent.taskWorkflowRig, team: r.team}
}

// joinNeeding is the parent's join, which delivers the pull request and needs the child's task.
func joinNeeding(child dependencyPlanIssue) map[string]any {
	return map[string]any{"id": "join", "role": "joiner", "merges": true, "needs": []string{child.need("work")}}
}

// take takes task in rig with the exact dependency results it waits on.
func (r childResultJoin) take(t *testing.T, rig dependencyPlanIssue, task string) string {
	t.Helper()
	body := takeTaskBody(r.team, uuid.NewString(), rig.revision(t, task))
	for _, slot := range readDependencyWorkflow(t, rig.taskWorkflowRig).Tasks {
		if slot.ID == task && !slot.Cancelled && len(slot.DependencyInputs) != 0 {
			body["dependency_inputs"] = slot.DependencyInputs
		}
	}
	return decodeBody[taskTakeResult](t, wantStatus(t, "take "+task, r.tour.serve(rig.requestFor(t, http.MethodPost,
		"/tasks/"+selectedDependencyTaskPath(t, rig, task)+"/take", rig.daemon, body)), http.StatusOK)).Attempt
}

// decide makes the parent's decision at the fixed head from a new snapshot, with GitHub's
// answers held still (carriedEverywhere).
func (r childResultJoin) decide(t *testing.T, gate *GateReader) (taskGateResult, workflowstore.MergeEvidence) {
	t.Helper()
	snapshot, err := gate.s.readIssueWorkflow(t.Context(), r.parent.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	w := snapshot.TaskWorkflow
	decided, err := w.MergeEvidence(t.Context(), carriedEverywhere{}, r.head, r.repo, r.base, settlementPull)
	if err != nil {
		t.Fatal(err)
	}
	return taskGateResultOf(w, decided), decided
}

// decideAdmitted is decide, and fails unless the decision is accepted, carries the join's receipt
// alone, and locks the parent and the child.
func (r childResultJoin) decideAdmitted(t *testing.T, gate *GateReader) taskGateResult {
	t.Helper()
	evidence, decided := r.decide(t, gate)
	owners := []string{r.parent.issue.Key, r.child.issue.Key}
	slices.Sort(owners)
	if !decided.Accepted || len(decided.Missing) != 0 || !slices.Equal(decided.Carried, []string{r.joinReceipt}) {
		t.Fatalf("the parent's decision at %s = %+v; want it accepted, carrying %s alone", r.head, decided, r.joinReceipt)
	}
	if !slices.Equal(decided.Basis.Owners, owners) || !slices.ContainsFunc(decided.Basis.Dependencies, func(d workflowstore.TaskDependencyResult) bool {
		return d.Issue == r.child.issue.Key && d.Attempt == r.childAttempt && d.Revision == taskWorkflowHead
	}) {
		t.Fatalf("the decision's basis names owners %v and child results %+v; want owners %v and the child's result %s at %s",
			decided.Basis.Owners, decided.Basis.Dependencies, owners, r.childAttempt, taskWorkflowHead)
	}
	return evidence
}

// correctChild replaces the child's ready result with a new result at another revision, as the
// task path does. A task receipt is never returned (workflowstore.SetRunReportDisposition), and a
// launch holds one current receipt, so the child's task gets a new attempt: its plan now makes
// work need a prerequisite task's ready result, which the first attempt was not granted on. That
// attempt's dependency basis is no longer current (DependencyBasisCurrent), work is ready again,
// and the new attempt reports at lifecycleNextHead.
func (r childResultJoin) correctChild(t *testing.T) {
	t.Helper()
	prerequisite := newDependencyPlanIssue(t, r.tour, "seed")
	seed := graphTask("seed")
	seed["repository"] = "example/producer"
	wantStatus(t, "select the prerequisite's task", r.tour.serve(prerequisite.selection(t, uuid.NewString(), 2, seed)), http.StatusOK)
	seeded := r.take(t, prerequisite, "seed")
	seeder := prerequisite.worker(t, "session-child-seed")
	wantStatus(t, "the prerequisite's task reports its ready result", prerequisite.submit(t, seeded,
		prerequisite.confirm(t, seeded, r.team, seeder), seeder,
		report.Facts{Summary: "Produced the child's prerequisite", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	work := graphTask("work", prerequisite.need("seed"))
	work["repository"] = "example/producer"
	wantStatus(t, "the child's task now needs the prerequisite's result", r.tour.serve(r.child.selection(t, uuid.NewString(), 3, work)),
		http.StatusOK)
	attempt := r.take(t, r.child, "work")
	if attempt == r.childAttempt {
		t.Fatalf("the child's task was taken again as its first attempt %s; want a new attempt", attempt)
	}
	worker := r.child.worker(t, "session-child-work-corrected")
	corrected := decodeBody[report.Receipt](t, wantStatus(t, "the child's task corrects its result", r.child.submit(t, attempt,
		r.child.confirm(t, attempt, r.team, worker), worker,
		report.Facts{Summary: "Finished the child's work, corrected", Commit: lifecycleNextHead, Body: "{}"}), http.StatusOK))
	if corrected.ID == "" || corrected.ID == r.childReceipt || corrected.Run != attempt || corrected.Commit != lifecycleNextHead {
		t.Fatalf("the child's correction answered %+v; want a new receipt of %s at %s", corrected, attempt, lifecycleNextHead)
	}
}

func (r childResultJoin) carriedHeads(t *testing.T) int64 {
	t.Helper()
	return countRows(t, r.tour.database, `select count(*) from workflow_task_carried_heads where issue_key = $1`, r.parent.issue.Key)
}

func (r childResultJoin) carriedJoin(t *testing.T) int64 {
	t.Helper()
	return countRows(t, r.tour.database, `select count(*) from workflow_task_carried_heads
		where issue_key = $1 and receipt_id = $2::uuid and head_sha = $3 and not joined_withdrawn`, r.parent.issue.Key, r.joinReceipt, r.head)
}

func requireCarryConflict(t *testing.T, err error, what string) {
	t.Helper()
	var refusal *apicode.Refused
	if !errors.Is(err, errReportStale) || !errors.As(err, &refusal) || refusal.Code.Name() != "RUN_REPORT_CONFLICT" {
		t.Fatalf("%s: err=%v, want 409 RUN_REPORT_CONFLICT", what, err)
	}
}

// TestTaskCarryLocksTheChildWhoseReadyResultItsJoinUses orders the parent's carry and the child's
// correction of the ready result that the parent's join depends on, with the pull request head
// fixed. A child correction moves no revision of the parent, so the parent's write must hold the
// child owner's lock while it rechecks and writes.
//   - child_correction_first: the child's correction commits, then the parent writes its earlier
//     decision. The write must wait for the lock of the child's owner (here held by a writer of
//     the child), then refuse with 409 and write nothing.
//   - parent_decision_first: the parent's decision writes once; the child's correction then
//     changes nothing that was carried, and the same decision cannot write again.
//
// Red control: lockMergeEvidence locks only the parent (rc13-lock-only-the-parent.patch). The
// parent's write then does not wait for the child's writer, and child_correction_first fails.
func TestTaskCarryLocksTheChildWhoseReadyResultItsJoinUses(t *testing.T) {
	t.Run("child_correction_first", func(t *testing.T) {
		r := newChildResultJoin(t)
		evidence := r.decideAdmitted(t, NewGateReader(r.tour.served.deps, nil))
		r.correctChild(t)
		childWriter, err := r.tour.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer childWriter.Rollback(t.Context())
		if err := store.LockOwners(t.Context(), childWriter, store.IssueOwner(r.child.issue.Key)); err != nil {
			t.Fatal(err)
		}
		callStore, pid := oneConnectionStoreOn(t, r.tour.database.Pool.Config())
		deps := r.tour.served.deps
		deps.Store = callStore
		gate := NewGateReader(deps, nil)
		answered := make(chan error, 1)
		go func() {
			answered <- gate.recordTaskCarry(t.Context(), r.parent.issue.Key, r.repo, settlementPull, r.base, r.head, evidence, true)
		}()
		if err, ended := storetest.WaitForQueuedBehind(t, childWriter, pid, answered); ended {
			t.Fatalf("the parent's carry answered %v without waiting for the lock of %s, whose ready result its join uses", err, r.child.issue.Key)
		}
		if err := childWriter.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireCarryConflict(t, <-answered, "the parent's carry after the child's correction")
		if got := r.carriedHeads(t); got != 0 {
			t.Fatalf("the refused carry left %d carried heads, want none at the fixed head %s", got, r.head)
		}
	})
	t.Run("parent_decision_first", func(t *testing.T) {
		r := newChildResultJoin(t)
		gate := NewGateReader(r.tour.served.deps, nil)
		evidence := r.decideAdmitted(t, gate)
		if err := gate.recordTaskCarry(t.Context(), r.parent.issue.Key, r.repo, settlementPull, r.base, r.head, evidence, true); err != nil {
			t.Fatalf("the parent's carry before the child's correction: %v", err)
		}
		if got, all := r.carriedJoin(t), r.carriedHeads(t); got != 1 || all != 1 {
			t.Fatalf("the parent's carry recorded %d heads for %s (%d in all), want that one", got, r.joinReceipt, all)
		}
		r.correctChild(t)
		requireCarryConflict(t, gate.recordTaskCarry(t.Context(), r.parent.issue.Key, r.repo, settlementPull, r.base, r.head, evidence, true),
			"the same decision after the child's correction")
		if got, all := r.carriedJoin(t), r.carriedHeads(t); got != 1 || all != 1 {
			t.Fatalf("after the child's correction there are %d heads for %s (%d in all), want the one carried before it", got, r.joinReceipt, all)
		}
	})
}

// TestTaskCarryRestartsWhenItsLockSetChanges changes the owner set between the parent's decision
// and its locks: the parent's plan now has the join need another child's task. Under the locks of
// the parent and the first child, the held workflow names the second child too, so the round
// takes no row and the carry discovers again. The second round reads the new plan and decides on
// the set it names, not the first round's set, and writes no carried head, since the join was
// granted on the first child's result.
//
// Red control: restartOnNewOwners makes one round (rc14-no-restart.patch). The first round's
// owner change then ends in 409 after one round, and the test fails.
func TestTaskCarryRestartsWhenItsLockSetChanges(t *testing.T) {
	r := newChildResultJoin(t)
	other := newDependencyPlanIssue(t, r.tour, "work")
	wantStatus(t, "select another child's task", r.tour.serve(other.selection(t, uuid.NewString(), 2, graphTask("work"))), http.StatusOK)
	gate := NewGateReader(r.tour.served.deps, nil)
	var owners [][]string
	_, err := restartOnNewOwners(func() (struct{}, error) {
		evidence, decided := r.decide(t, gate)
		owners = append(owners, decided.Basis.Owners)
		if len(owners) == 1 {
			wantStatus(t, "the parent's join now needs another child's task", r.tour.serve(r.parent.selection(t, uuid.NewString(), 3,
				joinNeeding(other), reviewOfJoin("review"))), http.StatusOK)
		}
		if !decided.Accepted || len(decided.Missing) != 0 || len(decided.Carried) == 0 {
			return struct{}{}, nil
		}
		return struct{}{}, gate.recordTaskCarry(t.Context(), r.parent.issue.Key, r.repo, settlementPull, r.base, r.head, evidence, true)
	})
	if len(owners) != 2 {
		t.Fatalf("the carry made %d rounds with owners %v; want a second round after the owner set changed", len(owners), owners)
	}
	first := []string{r.parent.issue.Key, r.child.issue.Key}
	slices.Sort(first)
	if !slices.Equal(owners[0], first) {
		t.Fatalf("the first round's owners are %v; want %v", owners[0], first)
	}
	if slices.Equal(owners[1], owners[0]) {
		t.Fatalf("the second round decided on the first round's owners %v; want the set the new plan names", owners[1])
	}
	if err != nil && !errors.Is(err, errReportStale) {
		t.Fatalf("the second round answered %v; want a decision or a stale refusal", err)
	}
	if got := r.carriedHeads(t); got != 0 {
		t.Fatalf("the carry after the owner set changed recorded %d heads, want none", got)
	}
}

// TestRestartOnNewOwnersEndsAfterItsBound makes every round see new owners: the carry ends in
// 409 after maxEvidenceLockRounds rounds.
func TestRestartOnNewOwnersEndsAfterItsBound(t *testing.T) {
	rounds := 0
	_, err := restartOnNewOwners(func() (int, error) {
		rounds++
		return rounds, errEvidenceOwnersChanged
	})
	if rounds != maxEvidenceLockRounds {
		t.Fatalf("made %d rounds, want %d", rounds, maxEvidenceLockRounds)
	}
	requireCarryConflict(t, err, "the carry whose owners change in every round")
}

package admit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

var (
	stepPlan    = []dispatch.WorkflowTask{{ID: "work"}}
	taskPlan    = []dispatch.WorkflowTask{{ID: "work", Role: string(claim.RoleImplementer)}}
	answered503 = errors.New("Dispatch answered 503 Service Unavailable")
)

type planAnswers struct {
	mu       sync.Mutex
	revision int64
	tasks    []dispatch.WorkflowTask
	failing  map[string]error
}

func answering(tasks []dispatch.WorkflowTask) *planAnswers {
	return &planAnswers{revision: 7, tasks: tasks, failing: make(map[string]error)}
}

func (p *planAnswers) read(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.failing[key]; err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	return dispatch.WorkflowSnapshot{
		Issue: key, Project: testProject, Revision: p.revision, Status: "in_progress", Open: true, Labeled: true,
		Plan:      &dispatch.WorkflowPlan{ID: "positional", Source: "owner", Tasks: p.tasks},
		Admission: dispatch.WorkflowAdmission{Eligible: true},
	}, nil
}

func (p *planAnswers) fail(key string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failing[key] = err
}

func (p *planAnswers) answer(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.failing, key)
}

func (p *planAnswers) at(revision int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.revision = revision
}

func (p *planAnswers) plan(tasks []dispatch.WorkflowTask) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tasks = tasks
}

type heldRests struct {
	mu    sync.Mutex
	waits []time.Duration
	ends  []func()
}

func holdRests(admission *Admission) *heldRests {
	rests := &heldRests{}
	admission.unjudgedRestAfter = rests.after
	return rests
}

func (h *heldRests) after(wait time.Duration, end func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.waits = append(h.waits, wait)
	h.ends = append(h.ends, end)
}

func (h *heldRests) end() int {
	h.mu.Lock()
	ends := h.ends
	h.ends = nil
	h.mu.Unlock()
	for _, end := range ends {
		end()
	}
	return len(ends)
}

func (h *heldRests) taken() []time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.waits)
}

func unjudgedParents(a *Admission) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Sorted(maps.Keys(a.unjudged))
}

func planParentLogged(t *testing.T, cap int, log *slog.Logger, seed func(*testing.T, *pgxpool.Pool), open bool,
	answers *planAnswers,
) (*pgxpool.Pool, *Admission) {
	t.Helper()
	pool := migratedPool(t)
	admission := newAdmission(t, cap, log)
	seed(t, pool)
	if open {
		seedMirrorChild(t, pool, cfFirst, "in_progress", cfRoot)
	}
	admission.UseTaskAdmission(answers.read, func(string) {})
	seedRewritten(t, pool)
	return pool, admission
}

func planParent(t *testing.T, seed func(*testing.T, *pgxpool.Pool), open bool, answers *planAnswers) (*pgxpool.Pool, *Admission) {
	t.Helper()
	return planParentLogged(t, 2, slog.New(slog.DiscardHandler), seed, open, answers)
}

func admittedParent(lastSeq int64) func(*testing.T, *pgxpool.Pool) {
	return func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		admittedParentAt(t, pool, cfRoot, "A", lastSeq)
	}
}

func admittedParentAt(t *testing.T, pool *pgxpool.Pool, key, rank string, lastSeq int64) {
	t.Helper()
	seedSlottedInPhase(t, pool, testProject, key, rank, phase.Admitted, func(issue *record.Issue) {
		issue.LastDispatchSeq = lastSeq
	})
	approved := 1
	seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: key + "-spec", LatestVersion: 1,
		ApprovedVersion: &approved, EverOpened: true})
}

func startedParent(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	startedParentWith(record.PullRequestOpen)(t, pool)
}

func startedParentWith(state record.PullRequestState) func(*testing.T, *pgxpool.Pool) {
	return func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		seedStarted(t, pool, cfRoot, phase.Implementing, nil)
		seedPullRequest(t, pool, cfRoot, 42, state)
		seedStandingEntry(t, pool, record.PhaseRow{Issue: cfRoot, Role: claim.RoleImplementer, Claim: "implementer"}, 3,
			"Continue LEGION-1. Issue: LEGION-1. Phase: implementing.", fixedNow.Add(-time.Hour))
	}
}

func recoverIn(t *testing.T, ctx context.Context, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	if err := store.TransactAdmission(ctx, testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		_, err := admission.Recover(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatalf("apply the listing recovery: %v", err)
	}
}

func recoverUnread(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	recoverIn(t, t.Context(), pool, admission)
}

func rankRead(t *testing.T, ctx context.Context, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	ask, ok := admission.TakeRankAsk()
	if !ok {
		t.Fatal("the boot's pass asked for no rank, so no rank answer can run its pass")
	}
	answer := buildTestRank(t, pool, admission, ask, record.PriorityFirst)
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "delivery-rank", fmt.Sprintf("rank-%d", ask.ID),
		intake.RankDecisionRead{Ask: ask, Answer: &answer}, admission); err != nil {
		t.Fatalf("apply the rank answer: %v", err)
	}
}

func rankReadUnread(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	rankRead(t, t.Context(), pool, admission)
}

func taskWaitUnread(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	if err := store.TransactAdmission(t.Context(), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		return admission.ReconcileTaskWait(ctx, tx, TaskWaitFacts{Issue: rewritten, WaitingOn: "a person"})
	}); err != nil {
		t.Fatalf("apply the task wait pass: %v", err)
	}
}

func tickUnread(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string) {
	t.Helper()
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "controller", id, intake.ControllerTick{}, admission); err != nil {
		t.Fatalf("apply the tick %s: %v", id, err)
	}
}

func owedPassReading(t *testing.T, pool *pgxpool.Pool, admission *Admission, keys ...string) {
	t.Helper()
	_, _, last := admission.OwedPasses()
	ctx := admission.ReadTaskAdmission(t.Context(), keys)
	id := fmt.Sprintf("owed-pass:%s:test:%d", admission.project, owedPassDelivery.Add(1))
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "owed-pass", id, intake.OwedPass{Since: last.Began}, admission); err != nil {
		t.Fatalf("apply the owed pass %s: %v", id, err)
	}
}

func bootWithDebt(t *testing.T, pool *pgxpool.Pool, admission *Admission, answered bool) (owed, paid uint64) {
	t.Helper()
	rankBoot(t, pool, admission)
	if answered {
		drainRank(t, pool, admission)
	}
	oweOnePass(t, pool, admission)
	owed, paid = owedCounts(admission)
	if owed <= paid {
		t.Fatalf("the fixture owes no pass: owed %d, paid %d", owed, paid)
	}
	return owed, paid
}

func TestAPassWithoutAReadingOfAWaitingParentLeavesItsDebtToTheOwedPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		answered bool
		pay      func(*testing.T, *pgxpool.Pool, *Admission)
	}{
		{name: "admit.Recover", answered: true, pay: recoverUnread},
		{name: "intake.RankDecisionRead", pay: rankReadUnread},
		{name: "admit.ReconcileTaskWait", answered: true, pay: taskWaitUnread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, admission := planParent(t, admittedParent(0), true, answering(stepPlan))
			owed, paid := bootWithDebt(t, pool, admission, tc.answered)

			tc.pay(t, pool, admission)
			assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
			if gotOwed, gotPaid := owedCounts(admission); gotOwed != owed || gotPaid != paid {
				t.Fatalf("%s with no reading of %s left owed %d and paid %d, want %d and %d: it paid the debt "+
					"without judging the parent's child wait, so no owed pass reads the parent and judges it",
					tc.name, cfRoot, gotOwed, gotPaid, owed, paid)
			}

			owedPassReading(t, pool, admission, cfRoot)
			assertSlots(t, pool, nil)
			if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt == nil {
				t.Fatalf("the owed pass read the step-based plan of %s and left its child wait unjudged: %+v", cfRoot, got)
			}
			if gotOwed, gotPaid := owedCounts(admission); gotPaid != gotOwed {
				t.Fatalf("after the owed pass judged the wait, owed %d and paid %d, want them equal", gotOwed, gotPaid)
			}
		})
	}
}

func TestAPassWithAStaleReadingOfAWaitingParentLeavesItsDebtAndACurrentReadingPaysIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		lastSeq int64
		keeps   bool
	}{
		{name: "a stale reading", lastSeq: 9, keeps: true},
		{name: "a current reading", lastSeq: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, admission := planParent(t, admittedParent(tc.lastSeq), true, answering(stepPlan))
			if got := issue(t, pool, cfRoot); got.LastDispatchSeq != tc.lastSeq {
				t.Fatalf("the fixture recorded %s at sequence %d, want %d", cfRoot, got.LastDispatchSeq, tc.lastSeq)
			}
			owed, paid := bootWithDebt(t, pool, admission, true)

			recoverIn(t, admission.ReadTaskAdmission(t.Context(), []string{cfRoot}), pool, admission)
			gotOwed, gotPaid := owedCounts(admission)
			if tc.keeps {
				if gotPaid != paid {
					t.Fatalf("the recovery with a reading of %s at revision 7, older than its record at %d, left owed %d "+
						"and paid %d, want paid %d: it paid the debt without a current reading of the parent's plan",
						cfRoot, tc.lastSeq, gotOwed, gotPaid, paid)
				}
				assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
				return
			}
			if gotPaid < owed {
				t.Fatalf("the recovery with a current reading of %s left owed %d and paid %d, want paid at least %d: "+
					"it kept the debt for a child wait it judged itself", cfRoot, gotOwed, gotPaid, owed)
			}
			if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt == nil {
				t.Fatalf("the recovery with a current reading of the step-based plan of %s left its child wait unjudged: %+v",
					cfRoot, got)
			}
		})
	}
}

func TestAPassWithoutAReadingOfAParentWithNoOpenChildPaysItsDebt(t *testing.T) {
	t.Parallel()
	pool, admission := planParent(t, admittedParent(0), false, answering(stepPlan))
	owed, _ := bootWithDebt(t, pool, admission, true)

	recoverUnread(t, pool, admission)

	assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
	if gotOwed, gotPaid := owedCounts(admission); gotOwed != owed || gotPaid != owed {
		t.Fatalf("the recovery with no child wait to judge left owed %d and paid %d, want both %d", gotOwed, gotPaid, owed)
	}
}

func TestAPassWithoutAReadingOfAParentThatAlreadyWaitsPaysItsDebt(t *testing.T) {
	t.Parallel()
	pool, admission := planParent(t, func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		spWaiting(t, pool, cfRoot, phase.Implementing, "Continue LEGION-1. Issue: LEGION-1. Phase: implementing.",
			"its children work", nil)
	}, true, answering(stepPlan))
	if got := issue(t, pool, cfRoot); !got.WaitsOnChildren() {
		t.Fatalf("the fixture parent %s waits on no child: %+v", cfRoot, got.ChildrenWait)
	}
	owed, _ := bootWithDebt(t, pool, admission, true)

	recoverUnread(t, pool, admission)
	if gotOwed, gotPaid := owedCounts(admission); gotPaid < owed {
		t.Fatalf("the recovery with no reading of %s, which already waits on its children, left owed %d and paid %d, "+
			"want paid at least %d: it kept the debt though no child wait is left to judge", cfRoot, gotOwed, gotPaid, owed)
	}
}

func TestAPassInsideTheAdmissionTransactionLeavesAStartedParentsChildWaitToTheOwedPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reads []string
	}{
		{name: "admit.Recover with no reading"},
		{name: "admit.Recover with a reading of the step-based plan", reads: []string{cfRoot}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, admission := planParent(t, startedParent, true, answering(stepPlan))
			owed, paid := bootWithDebt(t, pool, admission, true)

			recoverIn(t, admission.ReadTaskAdmission(t.Context(), tc.reads), pool, admission)
			if got := issue(t, pool, cfRoot); got.WaitsOnChildren() {
				t.Fatalf("the fixture's recovery inside the admission transaction settled the wait of %s: %+v",
					cfRoot, got.ChildrenWait)
			}
			if gotOwed, gotPaid := owedCounts(admission); gotPaid != paid {
				t.Fatalf("%s left owed %d and paid %d (owed %d before), want paid %d: it paid the debt and left the "+
					"started parent %s's child wait unsettled, so no owed pass settles it", tc.name, gotOwed, gotPaid, owed,
					paid, cfRoot)
			}
			if got := unjudgedParents(admission); !slices.Equal(got, []string{cfRoot}) {
				t.Fatalf("%s left the unjudged parents %v, want [%s]", tc.name, got, cfRoot)
			}
		})
	}
}

func TestAPassThatSettlesAStartedParentsChildWaitItselfPaysItsDebt(t *testing.T) {
	t.Parallel()
	pool, admission := planParent(t, startedParent, true, answering(stepPlan))
	owed, _ := bootWithDebt(t, pool, admission, false)

	rankRead(t, admission.ReadTaskAdmission(t.Context(), []string{cfRoot}), pool, admission)
	if got := issue(t, pool, cfRoot); got.Phase != phase.AwaitingChildren || !got.WaitsOnChildren() {
		t.Fatalf("the rank answer outside the admission transaction read the step-based plan of %s and left it in %s, "+
			"waiting %+v; want awaiting_children", cfRoot, got.Phase, got.ChildrenWait)
	}
	if gotOwed, gotPaid := owedCounts(admission); gotPaid < owed {
		t.Fatalf("the rank answer that settled the wait of %s itself left owed %d and paid %d, want paid at least %d: "+
			"it kept a debt with no child wait left to settle", cfRoot, gotOwed, gotPaid, owed)
	}
}

func TestAParentLeftUnjudgedMakesTheOwedPassDueWithNoDebt(t *testing.T) {
	t.Parallel()
	pool, admission := planParent(t, admittedParent(0), true, answering(stepPlan))
	rankBoot(t, pool, admission)
	drainRank(t, pool, admission)
	recoverUnread(t, pool, admission)
	for i := range 3 {
		tickUnread(t, pool, admission, fmt.Sprintf("tick-%d", i))
	}
	if owed, paid := owedCounts(admission); owed <= paid {
		t.Fatalf("after the boot, a listing recovery and three ticks with no reading of %s, owed %d and paid %d: "+
			"no owed pass is due, so no pass reads the parent and judges its child wait", cfRoot, owed, paid)
	}

	owedPassReading(t, pool, admission, cfRoot)
	if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt == nil {
		t.Fatalf("the owed pass read the step-based plan of %s and left its child wait unjudged: %+v", cfRoot, got)
	}
	tickUnread(t, pool, admission, "tick-after-the-owed-pass")
	if owed, paid := owedCounts(admission); owed > paid {
		t.Fatalf("after the owed pass judged the wait of %s, a tick left owed %d and paid %d: a pass is owed again", cfRoot, owed, paid)
	}
}

func TestAParentWhoseReadFailsStaysUnjudgedAndIsReadAgainAfterItsRest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reads []string
	}{
		{name: "Dispatch fails the read", reads: []string{cfRoot}},
		{name: "the pass holds no reading"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answers := answering(stepPlan)
			answers.fail(cfRoot, answered503)
			pool, admission := planParent(t, admittedParent(0), true, answers)
			rests := holdRests(admission)
			bootWithDebt(t, pool, admission, true)
			recoverUnread(t, pool, admission)

			owedPassReading(t, pool, admission, tc.reads...)
			if owed, paid := owedCounts(admission); owed != paid {
				t.Fatalf("the owed pass that could not read %s left owed %d and paid %d: it must pay the passes it saw", cfRoot, owed, paid)
			}
			assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
			if got := unjudgedParents(admission); !slices.Equal(got, []string{cfRoot}) {
				t.Fatalf("after the owed pass that could not read %s, the unjudged parents are %v, want [%s]: "+
					"a parent leaves only after a reading of it succeeds", cfRoot, got, cfRoot)
			}
			if waits := rests.taken(); len(waits) != 1 {
				t.Fatalf("the owed pass that could not read %s gave %d rests %v, want one", cfRoot, len(waits), waits)
			}
			oweOnePass(t, pool, admission)
			owedPassReading(t, pool, admission, tc.reads...)
			if waits := rests.taken(); len(waits) != 1 {
				t.Fatalf("an owed pass inside the rest of %s gave it the rests %v, want only the first: a resting parent keeps its rest", cfRoot, waits)
			}

			tickUnread(t, pool, admission, "tick-in-the-rest")
			if owed, paid := owedCounts(admission); owed != paid {
				t.Fatalf("a tick inside the rest of %s left owed %d and paid %d: a resting parent owes no pass", cfRoot, owed, paid)
			}
			if ended := rests.end(); ended != 1 {
				t.Fatalf("%d rests ended, want 1", ended)
			}
			if owed, paid := owedCounts(admission); owed <= paid {
				t.Fatalf("the end of the rest of %s left owed %d and paid %d: no owed pass reads the parent again", cfRoot, owed, paid)
			}

			answers.answer(cfRoot)
			owedPassReading(t, pool, admission, cfRoot)
			assertSlots(t, pool, nil)
			if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt == nil {
				t.Fatalf("the owed pass after the rest read the step-based plan of %s and left its child wait unjudged: %+v", cfRoot, got)
			}
			if got := unjudgedParents(admission); len(got) != 0 {
				t.Fatalf("after a reading of %s succeeded, the unjudged parents are %v, want none", cfRoot, got)
			}
			tickUnread(t, pool, admission, "tick-after-the-reading")
			if owed, paid := owedCounts(admission); owed != paid {
				t.Fatalf("a tick after %s was judged left owed %d and paid %d, want them equal", cfRoot, owed, paid)
			}
		})
	}
}

func TestATaskFormParentIsJudgedOnceForItsRevisionAndAgainForANewOne(t *testing.T) {
	t.Parallel()
	answers := answering(taskPlan)
	pool, admission := planParent(t, admittedParent(7), true, answers)
	rankBoot(t, pool, admission)
	drainRank(t, pool, admission)
	if got := unjudgedParents(admission); !slices.Equal(got, []string{cfRoot}) {
		t.Fatalf("the boot with no reading of the task-form parent %s left the unjudged parents %v, want [%s]", cfRoot, got, cfRoot)
	}

	owedPassReading(t, pool, admission, cfRoot)
	if got := unjudgedParents(admission); len(got) != 0 {
		t.Fatalf("the owed pass read the task-form plan of %s at revision 7 and left the unjudged parents %v, want none", cfRoot, got)
	}
	recoverUnread(t, pool, admission)
	tickUnread(t, pool, admission, "tick-at-revision-7")
	if got := unjudgedParents(admission); len(got) != 0 {
		t.Fatalf("passes with no reading after %s was judged at revision 7 put back the unjudged parents %v: "+
			"a task-form parent is judged once for its revision", cfRoot, got)
	}
	if owed, paid := owedCounts(admission); owed > paid {
		t.Fatalf("passes with no reading after %s was judged at revision 7 left owed %d and paid %d: it is read again", cfRoot, owed, paid)
	}

	parent := issue(t, pool, cfRoot)
	parent.LastDispatchSeq = 8
	putIssue(t, pool, parent)
	recoverUnread(t, pool, admission)
	if got := unjudgedParents(admission); !slices.Equal(got, []string{cfRoot}) {
		t.Fatalf("after %s moved to revision 8, a pass with no reading left the unjudged parents %v, want [%s]: "+
			"a new revision is judged again", cfRoot, got, cfRoot)
	}
	if owed, paid := owedCounts(admission); owed <= paid {
		t.Fatalf("after %s moved to revision 8, owed %d and paid %d: no owed pass reads the new revision", cfRoot, owed, paid)
	}
	answers.at(8)
	owedPassReading(t, pool, admission, cfRoot)
	if got := unjudgedParents(admission); len(got) != 0 {
		t.Fatalf("the owed pass read the task-form plan of %s at revision 8 and left the unjudged parents %v, want none", cfRoot, got)
	}
}

func TestOneParentsFailedReadHoldsUpNoOtherUnjudgedParent(t *testing.T) {
	t.Parallel()
	answers := answering(stepPlan)
	answers.fail(cfRoot, answered503)
	others := map[string]string{"LEGION-3": "LEGION-4", "LEGION-5": "LEGION-6"}
	ranks := map[string]string{"LEGION-3": "B", "LEGION-5": "C"}
	pool, admission := planParentLogged(t, 3, slog.New(slog.DiscardHandler), func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		admittedParentAt(t, pool, cfRoot, "A", 0)
		for _, parent := range slices.Sorted(maps.Keys(others)) {
			admittedParentAt(t, pool, parent, ranks[parent], 0)
			seedMirrorChild(t, pool, others[parent], "in_progress", parent)
		}
	}, true, answers)
	rests := holdRests(admission)
	rankBoot(t, pool, admission)
	drainRank(t, pool, admission)
	if got := unjudgedParents(admission); !slices.Equal(got, []string{cfRoot, "LEGION-3", "LEGION-5"}) {
		t.Fatalf("the boot left the unjudged parents %v, want the three parents", got)
	}

	owedPassReading(t, pool, admission, cfRoot, "LEGION-3", "LEGION-5")
	for parent := range others {
		if got := issue(t, pool, parent); got.ReleasedForWaitAt == nil {
			t.Fatalf("the owed pass read the step-based plan of %s while the read of %s failed, and left the wait of %s unjudged: %+v",
				parent, cfRoot, parent, got)
		}
	}
	if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt != nil {
		t.Fatalf("the owed pass judged the wait of %s, whose read failed: %+v", cfRoot, got)
	}
	if got := unjudgedParents(admission); !slices.Equal(got, []string{cfRoot}) {
		t.Fatalf("after the owed pass, the unjudged parents are %v, want only [%s], whose read failed", got, cfRoot)
	}
	if waits := rests.taken(); len(waits) != 1 {
		t.Fatalf("the owed pass gave %d rests %v, want one, for %s alone", len(waits), waits, cfRoot)
	}
}

func TestTheRestOfAParentWhoseReadKeepsFailingDoublesToFiveMinutesWithOneGiveUpLine(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	answers := answering(stepPlan)
	answers.fail(cfRoot, answered503)
	pool, admission := planParentLogged(t, 2, slog.New(slog.NewTextHandler(&logs, nil)), admittedParent(0), true, answers)
	rests := holdRests(admission)
	rankBoot(t, pool, admission)
	drainRank(t, pool, admission)

	for try := range 11 {
		if owed, paid := owedCounts(admission); owed <= paid {
			t.Fatalf("before try %d of %s, owed %d and paid %d: no owed pass reads the parent again", try+1, cfRoot, owed, paid)
		}
		owedPassReading(t, pool, admission, cfRoot)
		if ended := rests.end(); ended != 1 {
			t.Fatalf("try %d of %s ended %d rests, want 1", try+1, cfRoot, ended)
		}
	}
	waits := rests.taken()
	if waits[0] != 2*time.Second {
		t.Fatalf("the first rest of %s is %s, want 2s", cfRoot, waits[0])
	}
	for i := 1; i < len(waits); i++ {
		if want := min(2*waits[i-1], 5*time.Minute); waits[i] != want {
			t.Fatalf("rest %d of %s is %s after %s, want %s: each rest doubles up to 5m (all: %v)", i+1, cfRoot, waits[i], waits[i-1], want, waits)
		}
	}
	if last := waits[len(waits)-1]; last != 5*time.Minute {
		t.Fatalf("the last rest of %s is %s, want 5m (all: %v)", cfRoot, last, waits)
	}
	if lines := strings.Count(logs.String(), "gives up waiting longer"); lines != 1 {
		t.Fatalf("the parent %s whose read keeps failing logged %d give-up lines, want 1:\n%s", cfRoot, lines, logs.String())
	}
}

func TestARestartRebuildsTheUnjudgedParentsFromTheLine(t *testing.T) {
	t.Parallel()
	answers := answering(stepPlan)
	pool, before := planParent(t, admittedParent(0), true, answers)
	rankBoot(t, pool, before)
	drainRank(t, pool, before)
	if owed, paid := owedCounts(before); owed <= paid {
		t.Fatalf("the fixture's boot left owed %d and paid %d, want an owed pass due for %s", owed, paid, cfRoot)
	}

	restarted := quiet(t, 2)
	restarted.UseTaskAdmission(answers.read, func(string) {})
	rankBoot(t, pool, restarted)
	drainRank(t, pool, restarted)
	if got := unjudgedParents(restarted); !slices.Equal(got, []string{cfRoot}) {
		t.Fatalf("after the restart, the boot's line reading left the unjudged parents %v, want [%s]", got, cfRoot)
	}
	if owed, paid := owedCounts(restarted); owed <= paid {
		t.Fatalf("after the restart, owed %d and paid %d: no owed pass judges the wait of %s", owed, paid, cfRoot)
	}
	owedPassReading(t, pool, restarted, cfRoot)
	if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt == nil {
		t.Fatalf("the owed pass after the restart read the step-based plan of %s and left its child wait unjudged: %+v", cfRoot, got)
	}
}

var childOpenings = []struct {
	name string
	open func(*testing.T, *pgxpool.Pool, *Admission)
}{
	{name: "the mirror records the child", open: func(t *testing.T, pool *pgxpool.Pool, _ *Admission) {
		t.Helper()
		seedMirrorChild(t, pool, cfFirst, "in_progress", cfRoot)
	}},
	{name: "the child's own Dispatch fact", open: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
		t.Helper()
		releaseChild(t, pool, admission, "child-opens", cfFirst, cfRoot, 2)
	}},
}

func parentReadBeforeItsChild(t *testing.T, answers *planAnswers) (*pgxpool.Pool, *Admission) {
	t.Helper()
	pool, admission := planParent(t, admittedParent(0), false, answers)
	bootWithDebt(t, pool, admission, true)
	owedPassReading(t, pool, admission, cfRoot)
	assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
	if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt != nil {
		t.Fatalf("the fixture parent %s with no open child waits: %+v", cfRoot, got)
	}
	if owed, paid := owedCounts(admission); owed != paid {
		t.Fatalf("the fixture's owed pass left owed %d and paid %d, want them equal", owed, paid)
	}
	return pool, admission
}

func TestAParentReadAsStepBasedBeforeItsFirstChildOpensIsReadAgainOnceTheChildOpens(t *testing.T) {
	t.Parallel()
	for _, tc := range childOpenings {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, admission := parentReadBeforeItsChild(t, answering(stepPlan))
			tc.open(t, pool, admission)
			for i := range 3 {
				tickUnread(t, pool, admission, fmt.Sprintf("tick-%d", i))
			}
			owed, paid := owedCounts(admission)
			if got := unjudgedParents(admission); !slices.Equal(got, []string{cfRoot}) || owed <= paid {
				t.Fatalf("the owed pass read the step-based plan of %s before %s opened; after %s and three ticks with no other reading, "+
					"the unjudged parents are %v with owed %d and paid %d: the old reading counts as a judgement, so no owed pass reads "+
					"the parent again and it keeps its slot without waiting on its child", cfRoot, cfFirst, tc.name, got, owed, paid)
			}

			owedPassReading(t, pool, admission, cfRoot)
			if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt == nil {
				t.Fatalf("the owed pass read the step-based plan of %s with its child %s open and left it without its wait: %+v", cfRoot, cfFirst, got)
			}
			tickUnread(t, pool, admission, "tick-after-the-wait")
			if owed, paid := owedCounts(admission); owed != paid {
				t.Fatalf("a tick after %s waits on its child left owed %d and paid %d, want them equal", cfRoot, owed, paid)
			}
		})
	}
}

func TestAParentWhosePlanTurnsTaskFormAtTheSameRevisionIsNotMadeToWaitByAnOldReading(t *testing.T) {
	t.Parallel()
	answers := answering(stepPlan)
	pool, admission := parentReadBeforeItsChild(t, answers)
	answers.plan(taskPlan)
	seedMirrorChild(t, pool, cfFirst, "in_progress", cfRoot)
	for i := range 3 {
		tickUnread(t, pool, admission, fmt.Sprintf("tick-%d", i))
	}
	if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt != nil {
		t.Fatalf("passes with no reading made %s wait on %s by its step-based reading at revision 7, though its plan is "+
			"task-form at that revision now: %+v", cfRoot, cfFirst, got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})

	owedPassReading(t, pool, admission, cfRoot)
	if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt != nil {
		t.Fatalf("the owed pass read the task-form plan of %s and made it wait on %s: %+v", cfRoot, cfFirst, got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
	if got := unjudgedParents(admission); len(got) != 0 {
		t.Fatalf("the owed pass read the task-form plan of %s and left the unjudged parents %v, want none", cfRoot, got)
	}
}

func TestAReadOfRetainedWorkJudgesNoParentForTheOwedPassAfterIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		applies bool
	}{
		{name: "a tick, then the owed pass", applies: true},
		{name: "a tick, then the owed pass fails"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, admission := planParent(t, admittedParent(0), true, answering(stepPlan))
			rankBoot(t, pool, admission)
			drainRank(t, pool, admission)
			if owed, paid := owedCounts(admission); owed <= paid {
				t.Fatalf("the fixture's boot left owed %d and paid %d, want an owed pass due for %s", owed, paid, cfRoot)
			}
			_, _, last := admission.OwedPasses()
			reading := admission.ReadTaskAdmission(t.Context(), []string{cfRoot})
			if _, err := store.ReadOnly(reading, testpg.ForProject(pool), "read retained tree work for admission", admission.RetainedWork); err != nil {
				t.Fatalf("read the retained work: %v", err)
			}
			if got := unjudgedParents(admission); !slices.Equal(got, []string{cfRoot}) {
				t.Errorf("the read of retained work, which is no pass, left the unjudged parents %v, want [%s]: it judged the parent "+
					"though nothing acted on its reading", got, cfRoot)
			}
			tickUnread(t, pool, admission, "tick-before-the-owed-pass")

			if !tc.applies {
				owed, paid := owedCounts(admission)
				if got := unjudgedParents(admission); !slices.Equal(got, []string{cfRoot}) || owed <= paid {
					t.Fatalf("with the owed pass failed after the tick, the unjudged parents are %v with owed %d and paid %d: "+
						"nothing reads %s again", got, owed, paid, cfRoot)
				}
				return
			}
			id := fmt.Sprintf("owed-pass:%s:test:%d", admission.project, owedPassDelivery.Add(1))
			if _, err := intake.ApplyFact(reading, testpg.ForProject(pool), "owed-pass", id, intake.OwedPass{Since: last.Began}, admission); err != nil {
				t.Fatalf("apply the owed pass: %v", err)
			}
			if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt == nil {
				owed, paid := owedCounts(admission)
				t.Fatalf("the owed pass after the tick held a reading of the step-based plan of %s and left it without its wait: "+
					"owed %d, paid %d, unjudged parents %v", cfRoot, owed, paid, unjudgedParents(admission))
			}
		})
	}
}

func TestAStartedParentThatTheEngineWouldNotStopForItsChildrenIsNotUnjudged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state record.PullRequestState
		want  []string
	}{
		{state: record.PullRequestOpen, want: []string{cfRoot}},
		{state: record.PullRequestMerged},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			t.Parallel()
			pool, admission := planParent(t, startedParentWith(tc.state), true, answering(stepPlan))
			rankBoot(t, pool, admission)
			drainRank(t, pool, admission)
			recoverUnread(t, pool, admission)
			if got := unjudgedParents(admission); !slices.Equal(got, tc.want) {
				t.Fatalf("the started parent %s with its pull request %s and its child %s open leaves the unjudged parents %v, want %v: "+
					"the engine stops a started parent for its children only before its pull request merges", cfRoot, tc.state, cfFirst, got, tc.want)
			}
		})
	}
}

func TestAPausedProjectOwesNoPassForAnUnjudgedParent(t *testing.T) {
	t.Parallel()
	answers := answering(stepPlan)
	answers.fail(cfRoot, answered503)
	pool, admission := planParent(t, admittedParent(0), true, answers)
	rests := holdRests(admission)
	bootWithDebt(t, pool, admission, true)
	recoverUnread(t, pool, admission)
	owedPassReading(t, pool, admission, cfRoot)

	pause := pauseTestProject(t, pool, fixedNow)
	tickUnread(t, pool, admission, "paused-tick")
	if ended := rests.end(); ended != 1 {
		t.Fatalf("%d rests ended, want 1", ended)
	}
	tickUnread(t, pool, admission, "paused-tick-after-the-rest")
	if owed, paid := owedCounts(admission); owed > paid {
		t.Fatalf("while %s is paused, the end of the rest of %s and a tick left owed %d and paid %d: a paused pass judges nothing, "+
			"so the parent owes no pass", testProject, cfRoot, owed, paid)
	}

	endTestPause(t, pool, pause, fixedNow)
	tickUnread(t, pool, admission, "tick-after-the-pause")
	if owed, paid := owedCounts(admission); owed <= paid {
		t.Fatalf("after the pause of %s ended, a tick left owed %d and paid %d: no owed pass reads %s again", testProject, owed, paid, cfRoot)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

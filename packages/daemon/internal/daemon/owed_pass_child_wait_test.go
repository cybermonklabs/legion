package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	childWaitParent = "LEGION-1"
	childWaitChild  = "LEGION-2"
)

type childWaitAnswers struct {
	mu  sync.Mutex
	err error
}

func (a *childWaitAnswers) snapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return dispatch.WorkflowSnapshot{}, a.err
	}
	return dispatch.WorkflowSnapshot{
		Issue: key, Project: "LEGION", Revision: 7, Status: "in_progress", Open: true, Labeled: true,
		Plan:      &dispatch.WorkflowPlan{ID: "positional", Source: "owner", Tasks: []dispatch.WorkflowTask{{ID: "work"}}},
		Admission: dispatch.WorkflowAdmission{Eligible: true},
	}, nil
}

func (a *childWaitAnswers) fail(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.err = err
}

type childWaitRig struct {
	t         *testing.T
	pool      *store.Pool
	records   record.Store
	admission *admit.Admission
	w         *workflowRuntime
	answers   *childWaitAnswers
	started   bool
	facts     int
}

func newChildWaitRig(t *testing.T, started bool) *childWaitRig {
	t.Helper()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGate("").Steps()},
		quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())
	answers := &childWaitAnswers{}
	admission.UseTaskAdmission(answers.snapshot, func(string) {})
	parent := record.Issue{Key: childWaitParent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: childWaitParent, Tree: childWaitParent, Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true}
	if started {
		parent.Phase = phase.Implementing
	}
	var none []string
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, parent, parent.Phase); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: childWaitParent, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: childWaitChild, Project: "LEGION", Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry(childWaitParent), Blockers: record.Carry(none)}); err != nil {
			return err
		}
		if !started {
			approved := 1
			return records.PutGate(ctx, tx, record.DesignGate{Issue: childWaitParent, ArtifactID: "parent-spec", LatestVersion: 1,
				ApprovedVersion: &approved, EverOpened: true})
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: childWaitParent, Repo: "acme/widgets", Number: 42,
			Branch: "legion/" + childWaitParent, HeadSHA: "head-42", Generation: 1, State: record.PullRequestOpen}); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: childWaitParent, Role: claim.RoleImplementer, Claim: "implementer"}); err != nil {
			return err
		}
		_, err := recordtest.SeedEntry(ctx, tx, records, childWaitParent, claim.RoleImplementer,
			record.RunEntry{Entry: 3, Task: "Continue LEGION-1. Issue: LEGION-1. Phase: implementing."}, time.Now().Add(-time.Hour))
		return err
	}); err != nil {
		t.Fatalf("seed the parent %s and its open child %s: %v", childWaitParent, childWaitChild, err)
	}
	openTree(t, pool, "LEGION", childWaitParent)
	w := &workflowRuntime{pool: pool, records: records, engine: engine, admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "LEGION", bootID: "child-wait-boot", log: quietLogger(), taskIssues: &taskIssueQueue{}}
	return &childWaitRig{t: t, pool: pool, records: records, admission: admission, w: w, answers: answers, started: started}
}

func (r *childWaitRig) id(kind string) string {
	r.facts++
	return fmt.Sprintf("%s-%d", kind, r.facts)
}

func (r *childWaitRig) boot() {
	r.t.Helper()
	ctx := r.t.Context()
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		_, err := r.admission.Reconcile(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		r.t.Fatalf("apply the boot's listing reconcile: %v", err)
	}
	for {
		ask, ok := r.admission.TakeRankAsk()
		if !ok {
			return
		}
		answer, err := store.ReadOnly(ctx, r.pool, "read the issues the rank ask names", func(ctx context.Context, tx pgx.Tx) (*record.RankDecision, error) {
			byKey := make(map[string]testrank.Issue)
			for _, keys := range [][]string{ask.Returned, ask.Starting, ask.Holding} {
				for _, key := range keys {
					issue, err := r.records.Issue(ctx, tx, key)
					if err != nil {
						return nil, err
					}
					if issue == nil {
						return nil, fmt.Errorf("the rank ask names %s, which has no record", key)
					}
					byKey[key] = testrank.Issue{Rank: issue.Rank, Priority: issue.AdmissionPriority(), Seq: issue.LastDispatchSeq}
				}
			}
			return testrank.Decision(ask, record.PriorityFirst, time.Now(), func(key string) testrank.Issue { return byKey[key] }), nil
		})
		if err != nil {
			r.t.Fatalf("answer the boot's rank ask: %v", err)
		}
		if _, err := intake.ApplyFact(ctx, r.pool, "delivery-rank", r.id("rank"), intake.RankDecisionRead{Ask: ask, Answer: answer},
			r.w.handlers...); err != nil {
			r.t.Fatalf("apply the rank answer: %v", err)
		}
	}
}

func (r *childWaitRig) recover() {
	r.t.Helper()
	if err := store.TransactAdmission(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.admission.Recover(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		r.t.Fatalf("apply the listing recovery: %v", err)
	}
}

func (r *childWaitRig) ticks(n int) {
	r.t.Helper()
	for range n {
		if _, err := intake.ApplyFact(r.t.Context(), r.pool, "controller", r.id("tick"), intake.ControllerTick{}, r.w.handlers...); err != nil {
			r.t.Fatalf("apply a controller tick: %v", err)
		}
	}
}

func (r *childWaitRig) owes() bool {
	owed, paid, _ := r.admission.OwedPasses()
	return owed > paid
}

func (r *childWaitRig) owedPass() bool {
	r.t.Helper()
	owed, paid, last := r.admission.OwedPasses()
	if owed <= paid {
		return false
	}
	if _, err := r.w.applyOwedAdmissionPass(r.t.Context(), r.id("owed-pass"), intake.OwedPass{Since: last.Began}); err != nil {
		r.t.Fatalf("apply the owed pass: %v", err)
	}
	return true
}

func (r *childWaitRig) judged() bool {
	r.t.Helper()
	parent := readIssue(r.t, r.pool, childWaitParent)
	if r.started {
		return parent.Phase == phase.AwaitingChildren && parent.WaitsOnChildren()
	}
	return parent.ReleasedForWaitAt != nil
}

func (r *childWaitRig) state() string {
	parent := readIssue(r.t, r.pool, childWaitParent)
	owed, paid, _ := r.admission.OwedPasses()
	return fmt.Sprintf("owed %d, paid %d, %s in %s, released for its wait %t, waiting %+v", owed, paid, childWaitParent, parent.Phase,
		parent.ReleasedForWaitAt != nil, parent.ChildrenWait)
}

func childWaitCase(started bool) string {
	if started {
		return "a started parent"
	}
	return "an admitted parent"
}

func TestABootThatOwesNothingStillHasTheOwedPassJudgeAParentsChildWait(t *testing.T) {
	t.Parallel()
	for _, started := range []bool{false, true} {
		t.Run(childWaitCase(started), func(t *testing.T) {
			t.Parallel()
			r := newChildWaitRig(t, started)
			r.boot()
			r.recover()
			r.ticks(3)
			if r.judged() {
				t.Fatalf("the fixture judged the child wait of %s with no reading of its plan: %s", childWaitParent, r.state())
			}
			if !r.owedPass() {
				t.Fatalf("after a boot, a listing recovery with no reading of %s and three ticks, no owed pass is due, so no pass "+
					"reads the parent's step-based plan and its child wait stays unjudged: %s", childWaitParent, r.state())
			}
			if !r.judged() {
				t.Fatalf("the daemon's owed pass read the step-based plan of %s and left its child wait unjudged: %s", childWaitParent, r.state())
			}
			r.ticks(3)
			if !r.judged() || r.owes() {
				t.Fatalf("three ticks after the owed pass judged the wait of %s: %s; want it still judged and no pass owed", childWaitParent, r.state())
			}
		})
	}
}

func TestAParentWhoseReadFailedIsJudgedOnceDispatchAnswersAgain(t *testing.T) {
	t.Parallel()
	for _, started := range []bool{false, true} {
		t.Run(childWaitCase(started), func(t *testing.T) {
			t.Parallel()
			r := newChildWaitRig(t, started)
			r.answers.fail(errors.New("Dispatch answered 503 Service Unavailable"))
			r.boot()
			r.recover()
			if !r.owedPass() {
				t.Fatalf("after a boot and a listing recovery with no reading of %s, no owed pass is due: %s", childWaitParent, r.state())
			}
			if r.judged() {
				t.Fatalf("the owed pass judged the child wait of %s while Dispatch failed its read: %s", childWaitParent, r.state())
			}

			r.answers.fail(nil)
			r.ticks(3)
			testwait.WithinPolling(t, 30*time.Second, 20*time.Millisecond, "an owed pass is due once Dispatch answers again", r.owes)
			if !r.owedPass() || !r.judged() {
				t.Fatalf("Dispatch answers again, and the daemon's owed pass left the child wait of %s unjudged: %s", childWaitParent, r.state())
			}
			if r.owes() {
				t.Fatalf("after the owed pass judged the wait of %s, a pass is still owed: %s", childWaitParent, r.state())
			}
		})
	}
}

func TestTheOwedPassJudgesAParentsChildWaitThoughATickComesEverySecond(t *testing.T) {
	t.Parallel()
	for _, started := range []bool{false, true} {
		t.Run(childWaitCase(started), func(t *testing.T) {
			t.Parallel()
			r := newChildWaitRig(t, started)
			r.w.owedPasses = newOwedPassTimer()
			r.admission.UseOwedPassTimer(r.w.owedPasses)
			r.boot()
			r.recover()
			ctx, stop := context.WithCancel(t.Context())
			var running sync.WaitGroup
			running.Add(2)
			go func() {
				defer running.Done()
				r.w.wakeForOwedPasses(ctx)
			}()
			go func() {
				defer running.Done()
				ticker := time.NewTicker(time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case at := <-ticker.C:
						_, err := intake.ApplyFact(ctx, r.pool, "controller", fmt.Sprintf("tick-%d", at.UnixNano()), intake.ControllerTick{}, r.w.handlers...)
						if err != nil && ctx.Err() == nil {
							t.Errorf("apply a controller tick: %v", err)
						}
					}
				}
			}()
			defer func() {
				stop()
				running.Wait()
			}()
			testwait.WithinPolling(t, 30*time.Second, 50*time.Millisecond,
				"the daemon's owed pass judges the child wait of "+childWaitParent+" while a controller tick comes every second", r.judged)
		})
	}
}

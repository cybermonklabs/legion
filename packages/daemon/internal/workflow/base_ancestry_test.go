package workflow

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestATestersFailureOfWorkTheBaseHoldsRecordsADefectAndGoesOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		held bool
	}{
		{name: "the base holds head-m", held: true},
		{name: "control: the base does not hold head-m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "m", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-m", "test-m"}, state: record.TaskRunning, place: stepPlace(2)})
			const head = "1111111111111111111111111111111111111111"
			pr := f.pulls["m"]
			pr.HeadSHA = head
			seedPR(t, f.pool, pr)
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "m", head); err != nil {
					return err
				}
				return f.engine.store.SetJoinedHeads(t.Context(), tx, f.issue.Key, 1, "m", head, nil)
			})
			if tc.held {
				mustTake(t, "the base ancestry read", applyFactsRaw(t, f.pool, f.engine)("base-held", intake.PassedHeadOnBase{
					Issue: f.issue.Key, Generation: 1, Task: "m", Head: head, Repo: f.issue.Repo, Base: f.issue.DefaultBranch, Tip: "main-1", Held: true}))
			}
			deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleTester)
			fact := completedBy(t, f.issue.Key, claim.RoleTester, "test-m", "m", "fail")
			fact.Commit, fact.HandoffRecord = head, "m-failed"
			fact.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "m", claim.RoleTester).Entry.Entry
			result := completeRaw(t, f.pool, f.engine, "m-failed", fact)
			if result.Refusal != nil || result.Unspent {
				t.Fatalf("M's tester's failure of M = %+v (refusal %+v), want it taken", result, result.Refusal)
			}
			m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]
			defects := openDefectsOf(t, f)
			if !tc.held {
				if m.State != record.TaskRunning || m.Place != stepPlace(1) || m.Counts.Pass != 1 || len(defects) != 0 {
					t.Fatalf("M after its tester's failure, the base not holding head-m, = %+v with defects %+v; want it back at its implementer, one pass counted, no defect",
						m, defects)
				}
				return
			}
			if m.Counts.Pass != 0 || m.Place == stepPlace(1) || m.Place == stepPlace(2) {
				t.Fatalf("M after its tester's failure of work the base holds = %+v, want it gone on past its tester, no pass counted", m)
			}
			if row := phaseRowOf(t, f.pool, claim.RoleTester); row.Verdict != "fail" || row.HandoffRecord != "m-failed" {
				t.Fatalf("the tester's recorded failure = %+v, want its fail verdict and report m-failed", row)
			}
			if len(defects) != 1 || defects[0].Role != claim.RoleTester || !strings.Contains(defects[0].Text, "task m") ||
				!strings.Contains(defects[0].Text, "m-failed") {
				t.Fatalf("the open defects = %+v, want one of the tester naming task m and holding its report m-failed", defects)
			}
		})
	}
}

func openDefectsOf(t *testing.T, f *attestationFixture) []record.Defect {
	t.Helper()
	var open []record.Defect
	seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
		open, err = f.engine.store.OpenDefects(t.Context(), tx, f.issue.Key)
		return err
	})
	return open
}

func TestABasePushQueuesTheReadOfThePassedHeadsItsBaseMayHold(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "m", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-m", "test-m"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "m", "head-m")
	})
	apply := applyFactsRaw(t, f.pool, f.engine)
	reads := func(what string, want int) {
		t.Helper()
		rows := issueOutboxOf(t, f.pool, f.issue.Key, "base_ancestry_read")
		if len(rows) != want {
			t.Fatalf("%s the outbox holds %d reads of the base, want %d", what, len(rows), want)
		}
		for _, row := range rows {
			if payload := strings.Join(strings.Fields(string(row.payload)), ""); payload != `{"generation":1}` {
				t.Fatalf("%s a read of the base carries %s, want generation 1", what, row.payload)
			}
		}
	}
	mustTake(t, "a push to another branch", apply("push-release", intake.BasePush{Repo: "sjawhar/legion", Branch: "release/v7.1", After: "release-1"}))
	mustTake(t, "a push to main of another repository", apply("push-other", intake.BasePush{Repo: "acme/widgets", Branch: "main", After: "other-1"}))
	reads("after the pushes to no base of M,", 0)
	mustTake(t, "a push to main", apply("push-main-1", intake.BasePush{Repo: "sjawhar/legion", Branch: "main", Before: "main-0", After: "main-1"}))
	reads("after the push to main,", 1)
	mustTake(t, "the push to main again", apply("push-main-1-again", intake.BasePush{Repo: "SJawhar/Legion", Branch: "main", Before: "main-0", After: "main-1"}))
	reads("after the push to main delivered again,", 1)

	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		wrote, err := recordHeldOnBase(t.Context(), tx, f.engine.store, f.issue.Key, 1, "m", "head-m")
		if err == nil && !wrote {
			t.Fatal("the base ancestry of m at head-m was not recorded")
		}
		return err
	})
	if _, err := f.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2`, f.issue.Key, "base_ancestry_read"); err != nil {
		t.Fatal(err)
	}
	// A push of the base the answer is of moves the commit it was read at: a fast-forward keeps the
	// head, a rewrite can drop it, and no push says which, so the base is read again.
	mustTake(t, "a push to main once the base holds head-m", apply("push-main-2", intake.BasePush{Repo: "sjawhar/legion", Branch: "main", Before: "main-1", After: "main-2"}))
	reads("after a push to main once the base was read to hold head-m,", 1)
	if m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; m.PassedHeadOnBase != "head-m" || m.BaseAncestryEpoch != 3 {
		t.Fatalf("M after the third push to main = %+v, want its answer kept and its epoch moved on once by each push to main", m)
	}
	if _, err := f.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2`, f.issue.Key, "base_ancestry_read"); err != nil {
		t.Fatal(err)
	}
	mustTake(t, "a push to another branch once the base holds head-m", apply("push-release-2", intake.BasePush{Repo: "sjawhar/legion", Branch: "release/v7.1", After: "release-2"}))
	reads("after a push to no base of M once the base was read to hold head-m,", 0)
}

// planReads counts the engine's reads of each issue's plan.
type planReads struct {
	record.Store
	mu    sync.Mutex
	reads map[string]int
}

func (p *planReads) Plan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*record.StoredPlan, error) {
	p.mu.Lock()
	p.reads[issue]++
	p.mu.Unlock()
	return p.Store.Plan(ctx, tx, issue, generation)
}

func (p *planReads) of(issue string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reads[issue]
}

// A push runs in the fact transaction of every push to the repository, so it reads the plan only of
// an issue whose unread passed head the pushed branch may be the base of: a push to release/v7.1,
// which is no base of any task of M's issue, reads no plan. The control is a push to main, M's base,
// which reads M's plan to queue its read. The count is of the push's fact alone: the boot pass these
// tests run before each fact (bootBefore) reads every live issue's plan, and runs before it.
//
// The fault it catches is a push that loads the plan of every issue of the repository with an unread
// passed head, whatever branch it moved.
func TestABasePushReadsThePlanOfNoIssueItsBranchCannotBase(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "m", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-m", "test-m"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "m", "head-m")
	})
	reads := &planReads{Store: f.engine.store, reads: map[string]int{}}
	f.engine.store = reads
	push := func(fact intake.BasePush) int {
		t.Helper()
		bootBefore(t, f.pool, f.engine)
		before := reads.of(f.issue.Key)
		factTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
			result, err := f.engine.Apply(ctx, tx, fact)
			if err == nil && (result.Refusal != nil || result.Unspent) {
				err = fmt.Errorf("the push to %s = %+v (refusal %+v), want it taken", fact.Branch, result, result.Refusal)
			}
			return err
		})
		return reads.of(f.issue.Key) - before
	}
	if n := push(intake.BasePush{Repo: "sjawhar/legion", Branch: "release/v7.1", After: "release-1"}); n != 0 {
		t.Fatalf("a push to release/v7.1, the base of no task of %s, read its plan %d times, want none", f.issue.Key, n)
	}
	if n := push(intake.BasePush{Repo: "sjawhar/legion", Branch: "main", Before: "main-0", After: "main-1"}); n == 0 {
		t.Fatalf("a push to main, M's base, read no plan of %s", f.issue.Key)
	}
	if rows := issueOutboxOf(t, f.pool, f.issue.Key, string(record.OutboxKindBaseAncestryRead)); len(rows) != 1 {
		t.Fatalf("after the push to main the outbox holds %d reads of the base, want one", len(rows))
	}
}

// C merges and tests A. The read found main holds A's passed head, so A's work is on main, and C's
// tester's failure of A is main's: the issue records the defect, C's row marks the failure, and C
// goes on to the merge's gate. A repository correction then clears A's on-main fact, and the new
// repository's base is not read to hold A: A is on main no longer. The marked failure names work
// that is not on main, so it holds C no longer: the settle joins C again, so its tester reads A
// again, as after any failure that names work not on main. The control is the same trace with no
// correction: A stays on main, and a settle leaves C held at the gate, not joined again.
//
// The fault it catches is a mark that holds C's rejoin for ever once the work it names left main,
// while A, failed by C, can never be done; and, by the control, a mark that no longer holds C while
// A is still on main.
func TestAFailureOfWorkThatLeavesMainHoldsTheMergingAttesterNoLonger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		leaves bool
	}{
		{name: "A leaves main", leaves: true},
		{name: "control: A stays on main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			f.useMergedFailureHead()
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", "head-a")
			})
			mustTake(t, "the read that main holds A", applyFactsRaw(t, f.pool, f.engine)("a-on-main", intake.PassedHeadOnBase{
				Issue: f.issue.Key, Generation: 1, Task: "a", Head: "head-a", Repo: f.issue.Repo, Base: f.issue.DefaultBranch, Tip: "main-1", Held: true}))
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
			mustTake(t, "C's tester's failure of A on main", f.complete("c", claim.RoleTester, "test-c", "fail", "failed-a", "a"))
			held := tasksOf(t, f.pool, f.engine, f.issue.Key)
			if c := held["c"]; c.StepWait == record.StepWaitJoin || c.Counts.Pass != 0 || len(openDefectsOf(t, f)) != 1 {
				t.Fatalf("C after its tester's failure of A on main = %+v with defects %+v; want one defect and C gone on, not joined again", c, openDefectsOf(t, f))
			}
			if tc.leaves {
				applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
					return f.engine.ApplyRepositoryChange(ctx, tx, f.issue,
						readAt(intake.DispatchIssue{Key: f.issue.Key, PreparedAgainst: f.issue.Repo, ResolvedRepo: "acme/widgets"}, "acme/widgets", "main"))
				})
				if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.PassedHeadOnBase != "" {
					t.Fatalf("A after the repository correction = %+v, want no on-main fact", a)
				}
			}
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
			})
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			c := tasks["c"]
			if tc.leaves && (c.StepWait != record.StepWaitJoin || c.JoinAttempt <= held["c"].JoinAttempt) {
				t.Fatalf("C after A left main = %+v (before %+v; A %+v); want C joined again, its join attempt raised", c, held["c"], tasks["a"])
			}
			if !tc.leaves && (c.StepWait != record.StepWaitAttestation || c.JoinAttempt != held["c"].JoinAttempt) {
				t.Fatalf("C while A stays on main = %+v (before %+v; A %+v); want C held at the merge's gate, not joined again", c, held["c"], tasks["a"])
			}
		})
	}
}

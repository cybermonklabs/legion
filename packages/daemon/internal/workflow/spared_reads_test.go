package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// countedStore is the engine's store with two of its calls counted: the issue reads and the owner
// tells (record.Store.TellOwnerOnce). Every call is the store's own; the engine runs on the test's
// goroutine, so the counts need no lock.
type countedStore struct {
	record.Store
	issueReads, ownerTells int
}

func (s *countedStore) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	s.issueReads++
	return s.Store.Issue(ctx, tx, key)
}

func (s *countedStore) TellOwnerOnce(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, check, head string) (bool, error) {
	s.ownerTells++
	return s.Store.TellOwnerOnce(ctx, tx, issue, generation, task, check, head)
}

// counted puts a countedStore in front of the rig engine's store and answers it.
func (r *fixRig) counted() *countedStore {
	counted := &countedStore{Store: r.engine.store}
	r.engine.store = counted
	return counted
}

// A settlement whose only change is skipped runs tells no task, whether its run takes a fix or not
// (tellChecks), so tellChecks weighs it before it reads anything of the issue: it reads no issue
// record. The settlement is the second of TestASettlementOfSkippedRunsAloneIsReportedToNobody,
// tellChecks being handed the pull request as it stood before it and as its apply leaves it, as
// checks hands them. The control is the third, which adds a failed run: tellChecks reads the issue
// for it. Its red is the weighing made after the reads of the issue, as it was.
func TestASettlementOfSkippedRunsAloneReadsNothingOfTheIssue(t *testing.T) {
	t.Parallel()
	r := reviewing(t)
	r.settles(settledRunsAt(fixHead, 1, []record.AttemptRun{wordedRun("build", 1, "success"), wordedRun("pr-title", 2, "success")}))
	r.delivered()
	lanes := []record.AttemptRun{skippedRun(laneLead, 4), skippedRun(laneHold, 5)}
	skipped := settledRunsAt(fixHead, 2, append([]record.AttemptRun{wordedRun("build", 1, "success"), wordedRun("pr-title", 3, "success")}, lanes...))
	failed := settledRunsAt(fixHead, 2, append([]record.AttemptRun{wordedRun("build", 6, "failure"), wordedRun("pr-title", 3, "success")}, lanes...), "build")
	counted := r.counted()
	tell := func(fact intake.Fact) int {
		t.Helper()
		counted.issueReads = 0
		applyInTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
			before, err := counted.Store.PullRequest(ctx, tx, "LEGION-208")
			if err != nil || before == nil {
				t.Fatalf("read the pull request of LEGION-208 = %+v, %v; want it", before, err)
			}
			settled, applied := classify.ApplyCheckSettlement(*before, settlementCandidate(fact.(intake.PullRequestChecks)))
			if !applied {
				t.Fatalf("the settlement %+v does not apply to the pull request %+v", fact, before)
			}
			return r.engine.tellChecks(ctx, tx, *before, &settled, "")
		})
		return counted.issueReads
	}
	if reads := tell(skipped); reads != 0 {
		t.Fatalf("tellChecks of the skipped runs alone read the issue %d times, want none", reads)
	}
	if reads := tell(failed); reads == 0 {
		t.Fatalf("control: tellChecks of a failed run read the issue no time, want it read: the count sees nothing")
	}
}

// A failure at a task's end whose owner was already told is told no second time (endFailure), and
// the fix rule asks the store nothing more of it: no tell of the owner (record.Store.TellOwnerOnce),
// whose update would change no row. The task is the release before's, which takes no fix, held for
// its CI, its check failing in two events. The control is the first event, whose tell is asked
// once, and the owner holds one ci-failed notice. Its red is the tell asked of a row that says its
// owner was told: the second event then asks it again.
func TestAFailureWhoseOwnerWasToldAsksNoSecondTell(t *testing.T) {
	t.Parallel()
	r := reviewing(t)
	r.releaseBefore()
	r.ciRunsAtTheEnd()
	r.approves()
	counted := r.counted()

	r.fails(fixHead, "k-ci")
	if counted.ownerTells != 1 {
		t.Fatalf("control: the first failure asked the owner's tell %d times, want once", counted.ownerTells)
	}
	r.fails(fixHead, "k-ci")
	if counted.ownerTells != 1 {
		t.Fatalf("the failure whose owner was told asked the owner's tell %d times in all, want the first event's alone", counted.ownerTells)
	}
	r.assertEndHold(record.HoldForCI)
	r.assertToldOwnerOnce("k-ci")
}

package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The review app approved approvedHead and completed; CAPTURE-1's pull request is now at mergedHead on
// main, and the approval's own read of that pair waits in the outbox. Dispatch's yes, also for a merge of
// main that resolved a conflict, moves the round on and tells no one. Its no tells the owner once. A read
// Dispatch cannot answer is tried again while tries remain; on the last try its undecided answer is
// recorded, and the owner is told once. An attestation's read keeps today's rule: it is tried again on
// every try. A replay of the row reads nothing more and tells no one again.
func TestAnApprovalReadsAnswerSettlesTheReviewRoundOnce(t *testing.T) {
	t.Parallel()
	const (
		baseSHA      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		approvedHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		mergedHead   = "2222222222222222222222222222222222222222"
	)
	yes, no := true, false
	answer := func(baseMergesOnly *bool, conflicts ...string) dispatch.ForwardMergeAnswer {
		return dispatch.ForwardMergeAnswer{Read: true, Base: baseSHA, From: approvedHead, To: mergedHead,
			BaseMergesOnly: baseMergesOnly, ConflictMerges: append([]string{}, conflicts...)}
	}
	unreachable := errors.New("dispatch unreachable")
	for _, tc := range []struct {
		name        string
		answer      dispatch.ForwardMergeAnswer
		err         error
		attestation bool
		attempts    int
		retried     bool
		moves       bool
		stuck       int
	}{
		{name: "Dispatch's yes moves the round on", answer: answer(&yes), moves: true},
		{name: "Dispatch's yes for a merge of main that resolved a conflict moves the round on", answer: answer(&yes, mergedHead), moves: true},
		{name: "Dispatch's no tells the owner once", answer: answer(&no), stuck: 1},
		{name: "a read Dispatch cannot answer is tried again while tries remain", err: unreachable, retried: true},
		{name: "a read Dispatch cannot answer on its last try tells the owner once", err: unreachable, attempts: approvalReadTries, stuck: 1},
		{name: "control: an attestation's read Dispatch cannot answer is tried again on any try", err: unreachable, attestation: true,
			attempts: approvalReadTries, retried: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			id := record.ApprovalReadPrefix + "read-1"
			if tc.attestation {
				id = "read-1"
			}
			pending := record.ForwardMergeRead{ID: id, Generation: 1, Task: planwords.DefaultTask, Repo: "acme/widgets", Number: 86,
				BaseBranch: "main", From: approvedHead, Head: mergedHead, Carry: true}
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main",
					GitHubRepo: "acme/widgets", Tree: "CAPTURE-1", Project: "CAPTURE", Title: "root", Phase: phase.Reviewing,
					Generation: 1, Status: "needs_review", Rank: "U"}, phase.Reviewing); err != nil {
					return err
				}
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-1",
					Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Base: "main", HeadSHA: mergedHead,
					HeadUpdatedAt: captureHeadUpdated, CheckedHead: mergedHead, Failing: []string{},
					CheckRuns:  []record.AttemptRun{{Name: "pr-checks-result", ID: 1}, {Name: "review", ID: 2}},
					Generation: 1, Snapshot: "settled", Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
					ForwardRead: &record.ForwardRead{ForwardMergeRead: pending}}); err != nil {
					return err
				}
				for _, row := range []record.PhaseRow{
					{Issue: "CAPTURE-1", Role: claim.RoleImplementer, Claim: "implement-claim"},
					{Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: "review-claim", HandoffCommit: mergedHead,
						HandoffRecord: "rec-review", Summary: "reviewed", Decision: &record.ReviewDecision{State: "approved", Head: approvedHead,
							SubmittedOn: &record.StepPullRequest{Repo: "acme/widgets", Number: 86}}},
				} {
					if err := records.PutPhase(ctx, tx, row); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("seed CAPTURE-1: %v", err)
			}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "CAPTURE-1", pending, time.Now().UTC()))
			row.Attempts = tc.attempts
			client := &forwardMergeDispatch{answer: tc.answer, err: tc.err}
			w := readRuntime(pool, "", quietLogger())
			runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, handlers: w.handlers,
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

			err := runner.execute(t.Context(), row)
			stored := recordedPull(t, pool, "CAPTURE-1").ForwardRead
			if tc.retried {
				if err == nil || stored == nil || stored.Answer != nil {
					t.Fatalf("execute = %v, stored read = %+v; want an error the outbox retries and the read still pending", err, stored)
				}
			} else if err != nil || stored == nil || stored.Answer == nil {
				t.Fatalf("execute = %v, stored read = %+v; want the answer recorded", err, stored)
			}
			if !tc.retried {
				if err := runner.execute(t.Context(), row); err != nil {
					t.Fatalf("replayed execute = %v", err)
				}
			}
			if got := client.calls.Load(); got != 1 {
				t.Errorf("Dispatch was read %d times, want once", got)
			}
			got, _ := capturePhase(t, pool)
			if moved := got != phase.Reviewing; moved != tc.moves {
				t.Errorf("after the answer CAPTURE-1 is in %s, want it moved past reviewing: %t", got, tc.moves)
			}
			if got := noticeReasons(t, pool, "review-stuck"); len(got) != tc.stuck {
				t.Errorf("review-stuck notices = %q, want %d", got, tc.stuck)
			}
		})
	}
}

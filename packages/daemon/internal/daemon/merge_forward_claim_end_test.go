package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// ownerClaimIn has the outbox's supervisor hold the owner's claim in state at the launch the rig
// relaunched (relaunched), as a supervisor that read the claim's end holds it.
func (r *ownerHoldRig) ownerClaimIn(t *testing.T, state supervise.ClaimState) {
	t.Helper()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: r.owner, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
		Role: claim.RoleArchitect, State: state, Generation: ownerHoldLaunch, Session: ownerHoldSession}, ""); err != nil {
		t.Fatalf("hold the owner's claim %s: %v", state, err)
	}
	r.rt, r.runner.supervisor = rt, sup
}

// A merge-forward message is never lost to its claim's end while the workflow still delivers it
// and nobody hears of it. Each ask walks path R's first half on LEGION-1 at the ordinary reviewer's
// step (newReviewRig, reviewedAtTheConflict): the reviewer reports at the conflicting head with no
// decision, and GitHub's read then asks the agent of the task's implementation step to merge main
// forward in reviewing. An ask to the issue's owner whose claim has failed waits for the owner's
// next start, since the owner's own steps wait on it: the row stays, nothing is published, and no
// line says it finished. An ask to a fresh implementer whose claim has retired finishes
// undelivered, and the architect that owns the issue is told by one notice of the kind
// merge-forward-lost, whose role is the role the message did not reach and whose phase is the
// phase the issue stays in.
//
// A review to a fresh reviewer whose claim has failed finishes the same way. Nothing at the head
// writes a review (record.MergeForwardReview): its row stands for one a release before
// cybermonklabs/legion#6192 queued at a landing in testing, which can still be in the outbox at
// deploy, beside the pull request's merge forward landed as that release left it.
func TestAMergeForwardMessageIsNotLostToItsClaimsEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("the owner's ask, its claim failed", func(t *testing.T) {
		t.Parallel()
		r := newReviewRig(t, "implementer:owner", "reviewer")
		r.reviewedAtTheConflict(t)
		r.ownerClaimIn(t, supervise.StateFailed)
		ask := r.queuedRow(t, "the ask of the owner", mergeForwardStep(record.MergeForwardAsk, nil))
		err := r.runner.execute(ctx, ask)
		if !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the owner's ask while its claim has failed = %v, want a wait for the owner's next start", err)
		}
		r.runner.settle(ctx, ask, err)
		var kept int
		if err := r.pool.QueryRow(ctx, "select count(*) from outbox where id = $1", ask.ID).Scan(&kept); err != nil || kept != 1 {
			t.Fatalf("the owner's ask left %d rows of itself (%v), want its row kept for the owner's next start", kept, err)
		}
		if got := r.published(); len(got) != 0 {
			t.Fatalf("the owner's ask published %v while its claim has failed, want nothing", got)
		}
		if ended := loggedLines(t, r.logged.String(), mergeForwardEndedLine); len(ended) != 0 {
			t.Fatalf("the owner's ask logged %v, want no line of its end", ended)
		}
		if lost := noticesOfKind(t, r.pool, "LEGION-1", record.MergeForwardLostNotice); len(lost) != 0 {
			t.Fatalf("the owner's ask queued the notices %+v, want none", lost)
		}
	})

	t.Run("a fresh implementer's ask, its claim retired", func(t *testing.T) {
		t.Parallel()
		r := newReviewRig(t, "implementer", "reviewer")
		r.reviewedAtTheConflict(t)
		implementer := mustClaimToken(t, "LEGION-1", claim.RoleImplementer)
		if _, _, err := r.runner.supervisor.Create(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
			Role: claim.RoleImplementer, State: supervise.StateRetired, Generation: 1}, ""); err != nil {
			t.Fatalf("create the retired claim of the implementer: %v", err)
		}
		ask := r.queuedRow(t, "the ask of the implementer", mergeForwardStep(record.MergeForwardAsk, nil))
		if err := r.runner.execute(ctx, ask); err != nil {
			t.Fatalf("the implementer's ask while its claim has retired = %v, want it finished", err)
		}
		for _, topic := range r.published() {
			if topic == notify.RoleTopicPrefix+string(implementer) {
				t.Fatalf("the ask was published to the retired claim %s, want nothing published to it", implementer)
			}
		}
		if ended := loggedLines(t, r.logged.String(), mergeForwardEndedLine); len(ended) != 1 || ended[0]["state"] != string(supervise.StateRetired) {
			t.Fatalf("the ask logged %v, want one line of its end naming the retired claim", ended)
		}
		if lost := noticesOfKind(t, r.pool, "LEGION-1", record.MergeForwardLostNotice); len(lost) != 1 || lost[0].Role != claim.RoleImplementer ||
			lost[0].Phase != phase.Reviewing {
			t.Fatalf("the ask queued the notices %+v, want one %s to the architect naming the implementer it did not reach, in reviewing",
				lost, record.MergeForwardLostNotice)
		}
	})

	t.Run("a fresh reviewer's review, its claim failed", func(t *testing.T) {
		t.Parallel()
		landed := &record.MergeForward{Head: "sha-1", Base: "main", Phase: phase.Testing, Why: record.ConflictCheckNotGreen, AskedAt: time.Now(), Landed: "sha-2"}
		publisher := &holderPublisher{}
		runner, sup, pool, logs := mergeForwardRunner(t, publisher, landed)
		token := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
		if _, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
			Role: claim.RoleReviewer, State: supervise.StateFailed}, ""); err != nil {
			t.Fatalf("create the failed claim of the reviewer: %v", err)
		}
		review := record.MergeForwardMessage{Role: claim.RoleReviewer, Claim: token, Step: record.MergeForwardReview, Head: "sha-1", Landed: "sha-2",
			Base: "main", Phase: phase.Testing, PullRequest: 86}
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", review, time.Now().Add(-time.Minute)))

		drainAt(t, runner, 0, "the review's attempt")
		_, delivered := publisher.snapshot()
		for _, d := range delivered {
			if d.topic == notify.RoleTopicPrefix+string(token) {
				t.Fatalf("the review was published to the failed claim %s, want nothing published to it", token)
			}
		}
		if ended := loggedLines(t, logs.String(), mergeForwardEndedLine); len(ended) != 1 || ended[0]["state"] != string(supervise.StateFailed) {
			t.Fatalf("the review logged %v, want one line of its end naming the failed claim", ended)
		}
		if notices := queuedNoticesOf(t, pool, "LEGION-208"); len(notices) != 1 || notices[0].Kind != record.MergeForwardLostNotice ||
			notices[0].Role != claim.RoleReviewer || notices[0].Phase != phase.Testing {
			t.Fatalf("the review queued the notices %+v, want one %s to the architect naming the reviewer it did not reach, in testing",
				notices, record.MergeForwardLostNotice)
		}
	})
}

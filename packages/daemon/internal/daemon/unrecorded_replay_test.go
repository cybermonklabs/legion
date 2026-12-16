package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The heads and the merge commit the facts of c-unrecorded-replay's tests name: replayMovedHead is
// the head a synchronize moves #86 to, and replayMergeSHA the merge commit of a merge.
const (
	replayMovedHead = "3a7c1e5b9d2f40618a3c5e7b9d1f20436b8a0c2e"
	replayMergeSHA  = "5c9e3a7d1f4b62830c5e7a9d1f3b42658dac2e4a"
)

// replayKinds are the facts of a pull request the daemon does not record that are kept (R6).
var replayKinds = []string{"synchronize", "close", "merge", "dequeue", "review", "settlement"}

// replayFact is the fact of kind of CAPTURE-1's pull request 86, as its webhook carries it, with no
// updated_at on a lifecycle fact, so only the recording point, and not the workflow's clocks
// (classify.LateLifecycle), places it against the recording. resolved says whether a review is the
// one the consumer applies for a recorded pull request, its author's permission read before its
// transaction, or the one it keeps, read by nobody.
func replayFact(kind string, resolved bool) intake.Fact {
	switch kind {
	case "synchronize":
		return intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Before: captureHead, Sender: "author",
			HeadSHA: replayMovedHead, Base: "main"}
	case "close":
		return intake.PullRequestClosed{Repo: "acme/widgets", Number: 86, HeadSHA: captureHead}
	case "merge":
		return intake.PullRequestMerged{Repo: "acme/widgets", Number: 86, MergeSHA: replayMergeSHA, HeadSHA: captureHead, Base: "main"}
	case "dequeue":
		return intake.PullRequestDequeued{Repo: "acme/widgets", Number: 86, HeadSHA: captureHead}
	case "review":
		review := keptReviewOf(501, "approved", 0)
		review.AuthorCanWrite = resolved
		return review
	case "settlement":
		return intake.PullRequestChecks{Repo: "acme/widgets", Number: 86, HeadSHA: captureHead,
			CheckRuns: []record.AttemptRun{{Name: "pr-checks-result", ID: 11}, {Name: "review", ID: 12}}, Generation: 1, Snapshot: "settled",
			Failing: []string{"pr-checks-result"}}
	}
	panic("no replay fact of kind " + kind)
}

// replayRig is one database for one run of c-unrecorded-replay: CAPTURE-1 seeded in reviewing, or in
// merging for a dequeue, so a dequeue writes the merge-queue read (record.MergeQueueRead), with its
// pull request 86 forgotten, and a runtime whose engine is wired for kept facts and logs to log,
// which a failed test prints. applied names each fact a handler of the runtime applied, in order
// (replayApplies). held is what GitHub holds of the merges, reviews and settlements delivered
// (deliverAt), which a recording reads each kept one back from.
type replayRig struct {
	t                  *testing.T
	pool               *store.Pool
	w                  *workflowRuntime
	held               *heldGitHub
	log                syncBuffer
	reads, writerReads atomic.Int64
	mu                 sync.Mutex
	applied            []string
}

func newReplayRig(t *testing.T, from phase.Phase, status string) *replayRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, from, status, completedReviewer("review-1"))
	seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
	forgetCapturePullRequest(t, pool)
	r := &replayRig{t: t, pool: pool, held: newHeldGitHub()}
	r.w = keptFactsRuntimeLogging(pool, keptReviewStandIn(t, r.held, func() string { return "[]" }, &r.reads, &r.writerReads), ghrepo.Renames{},
		slog.New(slog.NewTextHandler(&r.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	r.w.handlers = append(r.w.handlers, replayApplies{r})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the engine's log:\n%s", r.log.String())
		}
	})
	return r
}

// newKindRig is newReplayRig in the phase kind's run seeds.
func newKindRig(t *testing.T, kind string) *replayRig {
	if kind == "dequeue" {
		return newReplayRig(t, phase.Merging, "merging")
	}
	return newReplayRig(t, phase.Reviewing, "needs_review")
}

// replayApplies is the test's apply hook: a handler after the engine that names each fact the
// engine applies, a kept fact when a recording replays it included, in the order they apply.
type replayApplies struct{ r *replayRig }

func (h replayApplies) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	name := replayApplyName(fact)
	if name == "" {
		return intake.Result{}, nil
	}
	h.r.mu.Lock()
	h.r.applied = append(h.r.applied, name)
	h.r.mu.Unlock()
	return intake.Result{}, nil
}

// replayApplyName names fact as the apply order of these tests lists it, "" for a fact of no
// interest.
func replayApplyName(fact intake.Fact) string {
	switch f := fact.(type) {
	case intake.PullRequestSynchronized:
		return "synchronize to " + f.HeadSHA[:7]
	case intake.PullRequestClosed:
		return "close"
	case intake.PullRequestMerged:
		return "merge"
	case intake.PullRequestDequeued:
		return "dequeue"
	case intake.PullRequestReview:
		return "review"
	case intake.PullRequestChecks:
		return "settlement of " + f.HeadSHA[:7]
	case intake.PullRequestOpened:
		return "opened"
	case intake.PullRequestLinkReadDone:
		return "link read"
	case intake.PullRequestBranchReadDone:
		return "branch read"
	}
	return ""
}

func (r *replayRig) applies() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.applied)
}

// deliver applies fact as a durable consumer delivers it at stream sequence seq of keptStream, under
// event id eventID: kept while #86 is not recorded, and held as GitHub holds it.
func (r *replayRig) deliver(seq uint64, eventID string, fact intake.Fact) error {
	return r.deliverAt(intake.StreamPoint{Created: keptStream, Seq: seq}, eventID, fact)
}

func (r *replayRig) deliverAt(point intake.StreamPoint, eventID string, fact intake.Fact) error {
	r.held.holdFact(fact)
	ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", point, time.Now(), r.w.repositories.renames)
	_, err := intake.ApplyFact(ctx, r.w.pool, "github", eventID, fact, r.w.handlers...)
	return err
}

// keptOf is the count of kept facts of pull request number.
func keptOf(t *testing.T, pool *store.Pool, number int) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from kept_pull_request_facts where number = $1`, number).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// bootLinkRead is the boot's read of acme/widgets#number linked from CAPTURE-1, open at captureHead
// on branch, recorded at stream sequence 11.
func bootLinkRead(number int, branch string) intake.PullRequestLinkReadDone {
	return intake.PullRequestLinkReadDone{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: number, State: record.PullRequestOpen, HeadSHA: captureHead,
		HeadRepo: "acme/widgets", BaseRepo: "acme/widgets", Branch: branch, Base: "main",
		URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), StreamAt: intake.StreamPoint{Created: keptStream, Seq: 11}}
}

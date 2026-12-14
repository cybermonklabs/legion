package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The heads and the merge commit the facts of c-unrecorded-replay's tests name: replayMovedHead is
// the head a synchronize moves #86 to, replayLiveHead the head the live synchronize of the subtest
// order moves it to after that, and replayMergeSHA the merge commit of a merge.
const (
	replayMovedHead = "3a7c1e5b9d2f40618a3c5e7b9d1f20436b8a0c2e"
	replayLiveHead  = "4b8d2f6c0e3a51729b4d6f8c0e2a31547c9b1d3f"
	replayMergeSHA  = "5c9e3a7d1f4b62830c5e7a9d1f3b42658dac2e4a"
)

// replayKinds are the facts of a pull request the daemon does not record that are kept (R6), each a
// subtest of TestRuntimeAnUnrecordedPullRequestsFactsApplyInStreamOrder, and replayRecorders the paths that
// record the pull request: the opened from the stream, the opened of a read of a task's pull request
// (intake.OpenedOn, at a handoff or the start), the read of a task's branches and the read of a
// linked pull request.
var (
	replayKinds     = []string{"synchronize", "close", "merge", "dequeue", "review", "settlement"}
	replayRecorders = []string{"opened", "read opened", "branch read", "link read"}
)

// replayStateKind says whether kind changes what a recording holds (the head, the base, the state or
// the merge), so one older than the recording does nothing (R6).
func replayStateKind(kind string) bool {
	return kind == "synchronize" || kind == "close" || kind == "merge"
}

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
// (replayApplies).
type replayRig struct {
	t                  *testing.T
	pool               *store.Pool
	w                  *workflowRuntime
	log                syncBuffer
	reads, writerReads atomic.Int64
	mu                 sync.Mutex
	applied            []string
	onApply            func(intake.Fact)
}

func newReplayRig(t *testing.T, from phase.Phase, status string, renames ghrepo.Renames) *replayRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, from, status, completedReviewer("review-1"))
	seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
	forgetCapturePullRequest(t, pool)
	r := &replayRig{t: t, pool: pool}
	r.w = keptFactsRuntimeLogging(pool, keptReviewStandIn(t, func() string { return "[]" }, &r.reads, &r.writerReads), renames,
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
		return newReplayRig(t, phase.Merging, "merging", ghrepo.Renames{})
	}
	return newReplayRig(t, phase.Reviewing, "needs_review", ghrepo.Renames{})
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
	on := h.r.onApply
	h.r.mu.Unlock()
	if on != nil {
		on(fact)
	}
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
// event id eventID: kept while #86 is not recorded.
func (r *replayRig) deliver(seq uint64, eventID string, fact intake.Fact) error {
	return r.deliverAt(intake.StreamPoint{Created: keptStream, Seq: seq}, eventID, fact)
}

func (r *replayRig) deliverAt(point intake.StreamPoint, eventID string, fact intake.Fact) error {
	ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", point, time.Now(), r.w.repositories.renames)
	_, err := intake.ApplyFact(ctx, r.w.pool, "github", eventID, fact, r.w.handlers...)
	return err
}

// linkRead applies the read of #86 linked from CAPTURE-1 at point, under event id read, as the
// outbox's link read applies it, #86 open at head on branch.
func (r *replayRig) linkRead(read, branch, head string, point intake.StreamPoint) error {
	if _, err := r.pool.Exec(context.Background(), `insert into pull_request_links (issue, repo, number) values ('CAPTURE-1', 'acme/widgets', 86)
		on conflict do nothing`); err != nil {
		return err
	}
	fact := intake.PullRequestLinkReadDone{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86, State: record.PullRequestOpen, HeadSHA: head,
		HeadRepo: "acme/widgets", BaseRepo: "acme/widgets", Branch: branch, Base: "main", URL: "https://github.com/acme/widgets/pull/86",
		StreamAt: point}
	_, err := intake.ApplyFact(context.Background(), r.w.pool, "outbox", "link-read:CAPTURE-1:86:"+read, fact, r.w.handlers...)
	return err
}

// replaySnapshot is the final record of a run, as c-unrecorded-replay compares it: the pull request's
// row, the outbox rows of its issue (the merge-queue reads and merge-forward asks among them), the
// round's decision, the issue's phase and the facts still kept.
type replaySnapshot struct {
	PullRequest string
	Outbox      []string
	Decision    string
	Phase       phase.Phase
	Kept        []string
}

func (r *replayRig) snapshot() replaySnapshot {
	r.t.Helper()
	ph, pr := capturePhase(r.t, r.pool)
	row, err := json.Marshal(pr)
	if err != nil {
		r.t.Fatal(err)
	}
	rows, err := r.pool.Query(context.Background(), `select kind || ' ' || payload::text from outbox where issue = 'CAPTURE-1' order by 1`)
	if err != nil {
		r.t.Fatalf("read CAPTURE-1's outbox: %v", err)
	}
	outbox, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatal(err)
	}
	decision, _ := reviewerDecision(r.t, r.pool)
	return replaySnapshot{PullRequest: string(row), Outbox: outbox, Decision: decision, Phase: ph, Kept: keptFactRows(r.t, r.pool)}
}

// mergeQueueReads is the count of CAPTURE-1's merge-queue reads.
func (r *replayRig) mergeQueueReads() int {
	return outboxRowsOfKind(r.t, r.pool, "CAPTURE-1", record.OutboxKindMergeQueueRead)
}

// recorded86 says whether the record holds #86, read by its repository and number: a linked pull
// request on a branch of no task included, which capturePhase, reading the issue's own, does not see.
func (r *replayRig) recorded86() bool {
	r.t.Helper()
	var found bool
	if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from pull_requests where lower(repo) = 'acme/widgets' and number = 86)`).Scan(&found); err != nil {
		r.t.Fatalf("read whether #86 is recorded: %v", err)
	}
	return found
}

// replayPoint is the recording point of each recorder in recordCaptureBy: 10, and 11 for the link
// read (linkReadOfCapture).
func replayPoint(recorder string) uint64 {
	if recorder == "link read" {
		return 11
	}
	return 10
}

// replayReference is the expected record of a fact of kind stored at seq against recorder: the
// recording applied first, and then the fact as a live fact of the recorded pull request, except a
// state kind older than the recording, which does nothing (R6). It runs in a database of its own.
func replayReference(t *testing.T, kind, recorder string, seq uint64) replaySnapshot {
	t.Helper()
	r := newKindRig(t, kind)
	recordCaptureBy(t, r.w, recorder)
	if !replayStateKind(kind) || seq > replayPoint(recorder) {
		if err := r.deliver(seq, "fact-86", replayFact(kind, true)); err != nil {
			t.Fatalf("the reference's %s: %v", kind, err)
		}
	}
	return r.snapshot()
}

// replayCheckKind holds the run's record to what R6 says of a fact of kind stored at seq against a
// recording at point, beside the reference: so a fault that changes the reference as it changes the
// run is still caught.
func replayCheckKind(t *testing.T, r *replayRig, kind string, seq, point uint64) {
	t.Helper()
	newer := seq > point
	_, pr := capturePhase(t, r.pool)
	if pr == nil {
		t.Fatal("#86 is not recorded")
	}
	switch kind {
	case "synchronize":
		want := captureHead
		if newer {
			want = replayMovedHead
		}
		if pr.HeadSHA != want {
			t.Fatalf("#86 is at head %s, want %s: a synchronize stored at %d against a recording at %d", pr.HeadSHA, want, seq, point)
		}
	case "close", "merge":
		want := record.PullRequestOpen
		if newer && kind == "close" {
			want = record.PullRequestClosed
		}
		if newer && kind == "merge" {
			want = record.PullRequestMerged
		}
		if pr.State != want {
			t.Fatalf("#86 ends %s, want %s: a %s stored at %d against a recording at %d", pr.State, want, kind, seq, point)
		}
	case "dequeue":
		if got := r.mergeQueueReads(); got != 1 {
			t.Fatalf("CAPTURE-1's merge-queue reads = %d, want 1: a dequeue applies whether older or newer than the recording", got)
		}
	case "review":
		if decision, _ := reviewerDecision(t, r.pool); decision != "approved" {
			t.Fatalf("the round's decision = %q, want approved: a review applies whether older or newer than the recording", decision)
		}
	case "settlement":
		if pr.CheckedHead != captureHead || !slices.Contains(pr.Failing, "pr-checks-result") {
			t.Fatalf("#86's checks = head %s failing %v, want the settlement's (head %s failing pr-checks-result): a settlement applies whether older or newer than the recording",
				pr.CheckedHead, pr.Failing, captureHead)
		}
	}
	if got := keptFactRows(t, r.pool); len(got) != 0 {
		t.Fatalf("kept facts of #86 = %v, want none: the recording took them", got)
	}
}

// replaySnapshotsEqual fails t naming each part of the record where got differs from want.
func replaySnapshotsEqual(t *testing.T, got, want replaySnapshot) {
	t.Helper()
	if got.PullRequest != want.PullRequest {
		t.Errorf("#86's row differs from the expected record\n got: %s\nwant: %s", got.PullRequest, want.PullRequest)
	}
	if !slices.Equal(got.Outbox, want.Outbox) {
		t.Errorf("CAPTURE-1's outbox differs from the expected record\n got: %q\nwant: %q", got.Outbox, want.Outbox)
	}
	if got.Decision != want.Decision || got.Phase != want.Phase || !slices.Equal(got.Kept, want.Kept) {
		t.Errorf("decision %q, phase %s, kept %v; the expected record has %q, %s, %v", got.Decision, got.Phase, got.Kept, want.Decision, want.Phase, want.Kept)
	}
}

// c-unrecorded-replay's stream-order test. A synchronize, a close, a merge, a dequeue, a review and a
// check settlement of CAPTURE-1's pull request 86, which the daemon does not record, each meet each
// path that records #86 (the opened from the stream, the opened of a read of a task's pull request,
// the read of a task's branches and the read of a linked pull request), stored before the recording
// point (5) and after it (15), and committing before the recorder (kept, then applied by the
// recorder) and after it (applied, or judged older, on its own): four runs for each pair. The final
// record equals the expected one (replayReference): the facts and the recording applied one at a
// time in stream order, in which a synchronize, a close or a merge older than the recording does
// nothing, and a dequeue, a review or a settlement older than the recording applies after it. Seven
// more subtests follow, each with its own rule (order, review-read-fails, epoch, unlink,
// no-sequence, rename, reopened).
//
// Controls (Verification v36's negative controls of this test): let a fact of an unrecorded pull
// request write nothing, or keep it and never apply it, and each run in which the fact commits
// first loses it; let a synchronize, a close or a merge older than its recording apply, and the
// subtest reopened ends closed; let a settlement older than its recording do nothing, and the
// settlement runs with the link read lack its checks; apply the kept facts in a transaction of their
// own after the recorder commits, or the kept review after the live synchronize, and the subtest
// order applies the live synchronize first; drop a kept review whose read fails, or let a later fact
// pass it, and the subtest review-read-fails fails; compare stream sequences with no epoch, and the
// subtest epoch moves the head back; leave the kept facts in place at a recording, and the subtest
// unlink holds two merge-queue reads; keep or judge older a fact with no stream sequence, and the
// subtest no-sequence keeps the old head; key the identity on the repository as the fact spells it,
// and the subtest rename loses the dequeue; apply a kept review through the list read of the pull
// request's reviews, and the review runs stay undecided.
func TestRuntimeAnUnrecordedPullRequestsFactsApplyInStreamOrder(t *testing.T) {
	t.Parallel()
	for _, kind := range replayKinds {
		for _, recorder := range replayRecorders {
			for _, seq := range []uint64{5, 15} {
				for _, factFirst := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s/%s/stored-at-%d/fact-commits-first-%v", kind, recorder, seq, factFirst), func(t *testing.T) {
						t.Parallel()
						want := replayReference(t, kind, recorder, seq)
						r := newKindRig(t, kind)
						if factFirst {
							if err := r.deliver(seq, "fact-86", replayFact(kind, false)); err != nil {
								t.Fatalf("keep the %s: %v", kind, err)
							}
							if got := keptFactRows(t, r.pool); len(got) != 1 {
								t.Fatalf("kept facts of #86 before its recording = %v, want the %s", got, kind)
							}
							recordCaptureBy(t, r.w, recorder)
						} else {
							recordCaptureBy(t, r.w, recorder)
							if err := r.deliver(seq, "fact-86", replayFact(kind, true)); err != nil {
								t.Fatalf("apply the %s: %v", kind, err)
							}
						}
						replayCheckKind(t, r, kind, seq, replayPoint(recorder))
						replaySnapshotsEqual(t, r.snapshot(), want)
					})
				}
			}
		}
	}

	// order: three kept facts of #86 stored after the link read's recording point (11) and
	// committing before it, a synchronize, a settlement of its new head and a review of it, and a
	// newer live synchronize, which the apply hook releases once the recorder's handlers have
	// recorded #86 and before the recorder applies its kept facts and commits. The kept facts
	// apply before the live synchronize, and the final record holds its head.
	t.Run("order", func(t *testing.T) {
		t.Parallel()
		r := newKindRig(t, "review")
		moved := intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Before: captureHead, Sender: "author",
			HeadSHA: replayMovedHead, Base: "main"}
		settled := intake.PullRequestChecks{Repo: "acme/widgets", Number: 86, HeadSHA: replayMovedHead,
			CheckRuns: []record.AttemptRun{{Name: "pr-checks-result", ID: 21}, {Name: "review", ID: 22}}, Generation: 1, Snapshot: "settled", Failing: []string{}}
		review := keptReviewOf(701, "approved", 0)
		review.CommitID, review.HeadSHA = replayMovedHead, replayMovedHead
		for i, fact := range []intake.Fact{moved, settled, review} {
			if err := r.deliver(uint64(12+i), fmt.Sprintf("kept-%d", i), fact); err != nil {
				t.Fatalf("keep %T: %v", fact, err)
			}
		}
		live := intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Before: replayMovedHead, Sender: "author",
			HeadSHA: replayLiveHead, Base: "main"}
		liveDone := make(chan error, 1)
		var released atomic.Bool
		r.onApply = func(fact intake.Fact) {
			if _, ok := fact.(intake.PullRequestLinkReadDone); !ok || !released.CompareAndSwap(false, true) {
				return
			}
			go func() {
				ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 15}, time.Now())
				_, err := intake.ApplyFact(ctx, turnlessPool{r.pool}, "github", "live-86", live, r.w.handlers...)
				liveDone <- err
			}()
			if !testwait.Holds(10*time.Second, 10*time.Millisecond, func() bool {
				select {
				case err := <-liveDone:
					liveDone <- err
					return true
				default:
					return advisoryLockWaiters(t, r.pool) > 0
				}
			}) {
				t.Error("the live synchronize neither waited on a lock nor committed")
			}
		}
		if err := r.linkRead("order", "legion/CAPTURE-1", captureHead, intake.StreamPoint{Created: keptStream, Seq: 11}); err != nil {
			t.Fatalf("the link read: %v", err)
		}
		if err := <-liveDone; err != nil {
			t.Fatalf("the live synchronize: %v", err)
		}
		want := []string{"link read", "synchronize to " + replayMovedHead[:7], "settlement of " + replayMovedHead[:7], "review", "synchronize to " + replayLiveHead[:7]}
		if got := r.applies(); !slices.Equal(got, want) {
			t.Fatalf("the facts applied in order %q, want %q: the kept facts apply before any later fact", got, want)
		}
		if _, pr := capturePhase(t, r.pool); pr == nil || pr.HeadSHA != replayLiveHead {
			t.Fatalf("#86 = %+v, want it at the live synchronize's head %s", pr, replayLiveHead)
		}
	})

	// review-read-fails: the stand-in for GitHub fails the kept review's read of its author's
	// permission at the recording, while a live synchronize stored after the recording point comes
	// in. The recording writes nothing, the review stays kept, and the live synchronize, which finds
	// #86 still unrecorded, is kept behind it rather than applied before it. Once the stand-in
	// answers, the read records #86 and applies the review, then the synchronize.
	t.Run("review-read-fails", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
		seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
		forgetCapturePullRequest(t, pool)
		var fails atomic.Bool
		fails.Store(true)
		api := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/repos/acme/widgets/collaborators/a-writer/permission" {
				if fails.Load() {
					http.Error(w, "GitHub is unwell", http.StatusBadGateway)
					return
				}
				_, _ = w.Write([]byte(`{"permission":"write","user":{"login":"a-writer"}}`))
				return
			}
			http.NotFound(w, req)
		}}).URL
		r := &replayRig{t: t, pool: pool}
		r.w = keptFactsRuntime(pool, api)
		r.w.handlers = append(r.w.handlers, replayApplies{r})
		if err := r.deliver(5, "review-601", keptReviewOf(601, "approved", 0)); err != nil {
			t.Fatalf("keep the review: %v", err)
		}
		at := intake.StreamPoint{Created: keptStream, Seq: 11}
		if err := r.linkRead("first", "legion/CAPTURE-1", captureHead, at); err == nil {
			t.Fatal("the recording committed while the kept review's read failed, want its failure")
		}
		if _, pr := capturePhase(t, pool); pr != nil {
			t.Fatalf("#86 = %+v, want no row: the recording wrote nothing", pr)
		}
		if err := r.deliver(15, "sync-86", replayFact("synchronize", false)); err != nil {
			t.Fatalf("the live synchronize: %v", err)
		}
		if got := keptFactRows(t, pool); strings.Join(got, ",") != "review,synchronize" {
			t.Fatalf("kept facts of #86 = %v, want the review still kept, and the synchronize kept behind it", got)
		}
		if got := r.applies(); len(got) != 0 {
			t.Fatalf("facts applied while the review's read fails = %q, want none", got)
		}
		fails.Store(false)
		if err := r.linkRead("again", "legion/CAPTURE-1", captureHead, at); err != nil {
			t.Fatalf("the recording once the read succeeds: %v", err)
		}
		if want, got := []string{"link read", "review", "synchronize to " + replayMovedHead[:7]}, r.applies(); !slices.Equal(got, want) {
			t.Fatalf("the facts applied in order %q, want %q: the review, then the synchronize", got, want)
		}
		if decision, _ := reviewerDecision(t, pool); decision != "approved" {
			t.Fatalf("the round's decision = %q, want approved once the kept review's read succeeded", decision)
		}
		if got := keptFactRows(t, pool); len(got) != 0 {
			t.Fatalf("kept facts of #86 = %v, want none", got)
		}
	})

	// epoch: the stream is made again between a synchronize kept at sequence 900 of the old stream
	// and the link read at sequence 1 of the new one: a fact of an earlier epoch is older than every
	// recording of a later one, so the synchronize does nothing.
	t.Run("epoch", func(t *testing.T) {
		t.Parallel()
		r := newKindRig(t, "synchronize")
		if err := r.deliver(900, "sync-86", replayFact("synchronize", false)); err != nil {
			t.Fatalf("keep the synchronize of the old stream: %v", err)
		}
		if err := r.linkRead("remade", "legion/CAPTURE-1", captureHead, intake.StreamPoint{Created: keptStream.Add(time.Hour), Seq: 1}); err != nil {
			t.Fatalf("record #86 on the new stream: %v", err)
		}
		if _, pr := capturePhase(t, r.pool); pr == nil || pr.HeadSHA != captureHead {
			t.Fatalf("#86 = %+v, want it at the recording's head %s: the synchronize of the earlier epoch is older", pr, captureHead)
		}
		if got := keptFactRows(t, r.pool); len(got) != 0 {
			t.Fatalf("kept facts of #86 = %v, want none: the recording removes what it passes over", got)
		}
	})

	// unlink: the link read records #86, on a branch of no task, and applies a kept dequeue; the
	// link is removed, which deletes #86's row (linkRemoved), and added again, and its read records
	// #86 again. The issue holds one merge-queue read.
	t.Run("unlink", func(t *testing.T) {
		t.Parallel()
		r := newKindRig(t, "dequeue")
		if err := r.deliver(5, "dequeue-86", replayFact("dequeue", false)); err != nil {
			t.Fatalf("keep the dequeue: %v", err)
		}
		at := intake.StreamPoint{Created: keptStream, Seq: 11}
		if err := r.linkRead("first", "contrib/widgets-86", captureHead, at); err != nil {
			t.Fatalf("the first link read: %v", err)
		}
		if !r.recorded86() {
			t.Fatal("#86 is not recorded by the first link read")
		}
		if got := r.mergeQueueReads(); got != 1 {
			t.Fatalf("merge-queue reads after the first recording = %d, want the kept dequeue's one", got)
		}
		setCaptureLinks(t, r, 2, nil)
		if r.recorded86() {
			t.Fatal("#86 after its link was removed is still recorded, want its row deleted (linkRemoved)")
		}
		setCaptureLinks(t, r, 3, []intake.PullRequestLink{{Repo: "acme/widgets", Number: 86}})
		if err := r.linkRead("second", "contrib/widgets-86", captureHead, intake.StreamPoint{Created: keptStream, Seq: 30}); err != nil {
			t.Fatalf("the second link read: %v", err)
		}
		if !r.recorded86() {
			t.Fatal("#86 is not recorded again")
		}
		if got := r.mergeQueueReads(); got != 1 {
			t.Fatalf("merge-queue reads after the second recording = %d, want 1: the first recording removed the kept dequeue", got)
		}
	})

	// no-sequence: after the link read records #86, the daemon's own read of the pull request
	// follows a newer head (followHead) and applies its synchronize, which has no stream sequence:
	// it is neither kept nor judged older, and applies as on main.
	t.Run("no-sequence", func(t *testing.T) {
		t.Parallel()
		r := newKindRig(t, "synchronize")
		if err := r.linkRead("record", "legion/CAPTURE-1", captureHead, intake.StreamPoint{Created: keptStream, Seq: 11}); err != nil {
			t.Fatalf("the link read: %v", err)
		}
		_, pr := capturePhase(t, r.pool)
		if pr == nil {
			t.Fatal("#86 is not recorded")
		}
		followed := intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Before: captureHead, Sender: "author",
			HeadSHA: replayMovedHead, ReadHeadSHA: pr.HeadSHA, ReadHeadUpdatedAt: pr.HeadUpdatedAt}
		if _, err := intake.ApplyFact(context.Background(), r.w.pool, "github", "head-read:86", followed, r.w.handlers...); err != nil {
			t.Fatalf("apply the read's synchronize: %v", err)
		}
		if _, pr := capturePhase(t, r.pool); pr == nil || pr.HeadSHA != replayMovedHead {
			t.Fatalf("#86 = %+v, want it at the followed head %s", pr, replayMovedHead)
		}
		if got := keptFactRows(t, r.pool); len(got) != 0 {
			t.Fatalf("kept facts of #86 = %v, want none: a fact with no stream sequence is never kept", got)
		}
	})

	// rename: under a configured rename pair, the facts name the repository by the name it moved
	// to, in another letter case than the record's, and the link read records #86 under the name it
	// moved from: the kept dequeue (older) and synchronize (newer) are found and apply as R6 says.
	t.Run("rename", func(t *testing.T) {
		t.Parallel()
		r := newReplayRig(t, phase.Merging, "merging", ghrepo.MustRenames(ghrepo.MustRename("acme/widgets", "acme/gadgets")))
		dequeue := replayFact("dequeue", false).(intake.PullRequestDequeued)
		dequeue.Repo = "ACME/Gadgets"
		if err := r.deliver(5, "dequeue-86", dequeue); err != nil {
			t.Fatalf("keep the dequeue: %v", err)
		}
		sync := replayFact("synchronize", false).(intake.PullRequestSynchronized)
		sync.Repo = "ACME/Gadgets"
		if err := r.deliver(15, "sync-86", sync); err != nil {
			t.Fatalf("keep the synchronize: %v", err)
		}
		if got := keptFactRows(t, r.pool); len(got) != 2 {
			t.Fatalf("kept facts of #86 = %v, want the dequeue and the synchronize", got)
		}
		if err := r.linkRead("renamed", "legion/CAPTURE-1", captureHead, intake.StreamPoint{Created: keptStream, Seq: 11}); err != nil {
			t.Fatalf("the link read: %v", err)
		}
		if got := r.mergeQueueReads(); got != 1 {
			t.Fatalf("merge-queue reads = %d, want the kept dequeue's one", got)
		}
		if _, pr := capturePhase(t, r.pool); pr == nil || pr.HeadSHA != replayMovedHead {
			t.Fatalf("#86 = %+v, want it at the kept synchronize's head %s", pr, replayMovedHead)
		}
		if got := keptFactRows(t, r.pool); len(got) != 0 {
			t.Fatalf("kept facts of #86 = %v, want none", got)
		}
	})

	// reopened: the recorder is the opened of the reopened pull request from the stream, and the
	// close stored before it is older than the recording, so #86 ends open.
	t.Run("reopened", func(t *testing.T) {
		t.Parallel()
		r := newKindRig(t, "close")
		if err := r.deliver(5, "closed-86", replayFact("close", false)); err != nil {
			t.Fatalf("keep the close: %v", err)
		}
		reopened := captureOpened()
		reopened.Reopened, reopened.UpdatedAt = true, time.Time{}
		if err := r.deliver(10, "reopened-86", reopened); err != nil {
			t.Fatalf("the reopened: %v", err)
		}
		if _, pr := capturePhase(t, r.pool); pr == nil || pr.State != record.PullRequestOpen {
			t.Fatalf("#86 = %+v, want it open: the close stored before the reopened is older than the recording", pr)
		}
		if got := keptFactRows(t, r.pool); len(got) != 0 {
			t.Fatalf("kept facts of #86 = %v, want none", got)
		}
	})
}

// setCaptureLinks applies Dispatch's event of CAPTURE-1 at seq naming links as its whole set of
// links to pull requests, as a Dispatch edit of the links applies them (the engine's takeLinks).
func setCaptureLinks(t *testing.T, r *replayRig, seq int64, links []intake.PullRequestLink) {
	t.Helper()
	fact := intake.DispatchIssue{Key: "CAPTURE-1", Seq: seq, Status: "merging", LinksKnown: true, Links: links}
	if _, err := intake.ApplyFact(context.Background(), r.w.pool, "dispatch", fmt.Sprintf("links-%d", seq), fact, r.w.handlers...); err != nil {
		t.Fatalf("apply CAPTURE-1's links %v: %v", links, err)
	}
}

// turnlessPool is a pool that offers no fact turn (store.Pool.FactTurn), so a fact applied through
// it waits on the fact lock in PostgreSQL, where pg_locks shows it, rather than on the process's
// turn, which it does not.
type turnlessPool struct{ store.TxPool }

// advisoryLockWaiters is the count of backends of pool's database waiting on an advisory lock.
func advisoryLockWaiters(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_locks where locktype = 'advisory' and not granted
		and database = (select oid from pg_database where datname = current_database())`).Scan(&count); err != nil {
		t.Errorf("read the advisory lock waiters: %v", err)
	}
	return count
}

// boundRig is the intake consumers of a stream of its own whose MaxAge is maxAge, for CAPTURE on
// pool, with the daemon's clock under the test's control (set) and the consumers' log (log).
type boundRig struct {
	consumers *intake.Consumers
	log       syncBuffer
	mu        sync.Mutex
	now       time.Time
}

func newBoundRig(t *testing.T, pool *store.Pool, maxAge time.Duration, now time.Time) *boundRig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	conn := testnats.Connect(t, testnats.URL(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, MaxAge: maxAge})
	b := &boundRig{now: now}
	b.consumers, err = intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")}, AckWait: 10 * time.Second, NakDelay: time.Second,
		Logger: slog.New(slog.NewTextHandler(&b.log, nil)), Now: b.clock,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the bound test's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the bound test's consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	return b
}

func (b *boundRig) clock() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.now
}

func (b *boundRig) set(at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.now = at
}

// pass runs one deletion pass at the daemon's clock at, and answers what it deleted.
func (b *boundRig) pass(t *testing.T, at time.Time) int64 {
	t.Helper()
	b.set(at)
	deleted, err := b.consumers.DeleteExpiredKeptFacts(context.Background())
	if err != nil {
		t.Fatalf("the deletion pass at %s: %v", at.Format(time.RFC3339), err)
	}
	return deleted
}

// deletedLine is the last line of the deletion passes, "" for none.
func (b *boundRig) deletedLine() string {
	var line string
	for _, l := range strings.Split(b.log.String(), "\n") {
		if strings.Contains(l, intake.KeptFactsDeletedLine) {
			line = l
		}
	}
	return line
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

// c-unrecorded-replay's bound test, with the daemon's clock under the test's control: the intake
// consumers of a stream whose MaxAge is 72 hours keep a close and a dequeue of a pull request no path
// records (#401). A deletion pass at 72 hours less one minute after they were kept deletes nothing;
// a pass at 72 hours deletes both, and its line counts 2 deleted kept facts; a kept fact of #402,
// kept one hour later, remains. The same runs with a stream whose MaxAge is 1 hour, where #402 is
// kept half an hour later and the facts go at the first pass after 1 hour, and with a stream whose
// MaxAge is 0, which deletes nothing, where the kept facts still go at their own bound of 72 hours
// (intake.KeptFactsBoundWithoutMaxAge). One more run keeps a review of #86 whose author's permission
// read fails at every recording: the link read that would record #86 commits nothing and the review
// stays kept, until the pass at the bound deletes it and counts it; the read that then records #86
// applies no review.
//
// Controls: leave out the deletion, and the kept facts remain after the bound; delete with no log
// line, and the test finds no count; delete at the first pass whatever the age, and the pass at the
// bound less one minute deletes both; fix the bound at 72 hours, and the run whose stream keeps
// messages for 1 hour finds the kept facts after 1 hour and one pass; read a MaxAge of 0 as no bound
// for the kept facts, and the run of that stream finds them after 72 hours and one pass.
func TestRuntimeKeptFactsOfAPullRequestNoPathRecordsAreDeletedAndCounted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		maxAge, bound, later time.Duration
	}{
		{name: "a stream of 72 hours", maxAge: 72 * time.Hour, bound: 72 * time.Hour, later: time.Hour},
		{name: "a stream of one hour", maxAge: time.Hour, bound: time.Hour, later: 30 * time.Minute},
		{name: "a stream that deletes nothing", maxAge: 0, bound: intake.KeptFactsBoundWithoutMaxAge, later: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			kept := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
			b := newBoundRig(t, pool, tc.maxAge, kept)
			var reads, writerReads atomic.Int64
			w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
			keep := func(seq uint64, at time.Time, eventID string, fact intake.Fact) {
				t.Helper()
				ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: seq}, at)
				if _, err := intake.ApplyFact(ctx, w.pool, "github", eventID, fact, w.handlers...); err != nil {
					t.Fatalf("keep %s: %v", eventID, err)
				}
			}
			keep(10, kept, "closed-401", intake.PullRequestClosed{Repo: "acme/widgets", Number: 401, HeadSHA: captureHead})
			keep(11, kept, "dequeued-401", intake.PullRequestDequeued{Repo: "acme/widgets", Number: 401, HeadSHA: captureHead})
			keep(12, kept.Add(tc.later), "closed-402", intake.PullRequestClosed{Repo: "acme/widgets", Number: 402, HeadSHA: captureHead})
			if got := keptOf(t, pool, 401); got != 2 {
				t.Fatalf("kept facts of #401 = %d, want the close and the dequeue", got)
			}
			if deleted := b.pass(t, kept.Add(tc.bound-time.Minute)); deleted != 0 {
				t.Fatalf("the pass at the bound less one minute deleted %d, want none", deleted)
			}
			if got := keptOf(t, pool, 401); got != 2 {
				t.Fatalf("kept facts of #401 at the bound less one minute = %d, want both", got)
			}
			b.pass(t, kept.Add(tc.bound))
			if got := keptOf(t, pool, 401); got != 0 {
				t.Fatalf("kept facts of #401 after the pass at the bound (%s) = %d, want none", tc.bound, got)
			}
			if got := keptOf(t, pool, 402); got != 1 {
				t.Fatalf("kept facts of #402, kept %s later, = %d, want it kept", tc.later, got)
			}
			if line := b.deletedLine(); !strings.Contains(line, "deleted=2") {
				t.Fatalf("the pass's line = %q, want %q counting 2 deleted:\n%s", line, intake.KeptFactsDeletedLine, b.log.String())
			}
		})
	}
	t.Run("a review whose read fails until the bound", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
		seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
		forgetCapturePullRequest(t, pool)
		kept := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		b := newBoundRig(t, pool, 72*time.Hour, kept)
		var fails atomic.Bool
		fails.Store(true)
		api := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/repos/acme/widgets/collaborators/a-writer/permission" {
				if fails.Load() {
					http.Error(w, "GitHub is unwell", http.StatusBadGateway)
					return
				}
				_, _ = w.Write([]byte(`{"permission":"write","user":{"login":"a-writer"}}`))
				return
			}
			http.NotFound(w, req)
		}}).URL
		r := &replayRig{t: t, pool: pool}
		r.w = keptFactsRuntime(pool, api)
		ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 5}, kept)
		if _, err := intake.ApplyFact(ctx, r.w.pool, "github", "review-601", keptReviewOf(601, "approved", 0), r.w.handlers...); err != nil {
			t.Fatalf("keep the review: %v", err)
		}
		at := intake.StreamPoint{Created: keptStream, Seq: 11}
		for i, hours := range []int{1, 24, 71} {
			b.set(kept.Add(time.Duration(hours) * time.Hour))
			if err := r.linkRead(fmt.Sprintf("failing-%d", i), "legion/CAPTURE-1", captureHead, at); err == nil {
				t.Fatalf("the link read %d hours after the keep committed while the kept review's read failed, want its failure", hours)
			}
			if r.recorded86() || keptOf(t, pool, 86) != 1 {
				t.Fatalf("%d hours after the keep: #86 recorded %v, kept facts %d; want no row and the review still kept", hours, r.recorded86(), keptOf(t, pool, 86))
			}
		}
		if deleted := b.pass(t, kept.Add(72*time.Hour)); deleted != 1 {
			t.Fatalf("the pass at the bound deleted %d, want the kept review", deleted)
		}
		if line := b.deletedLine(); !strings.Contains(line, "deleted=1") {
			t.Fatalf("the pass's line = %q, want %q counting 1 deleted:\n%s", line, intake.KeptFactsDeletedLine, b.log.String())
		}
		fails.Store(false)
		if err := r.linkRead("after-the-bound", "legion/CAPTURE-1", captureHead, at); err != nil {
			t.Fatalf("the link read after the bound: %v", err)
		}
		if !r.recorded86() {
			t.Fatal("#86 is not recorded by the read after the bound")
		}
		if decision, _ := reviewerDecision(t, pool); decision != "" {
			t.Fatalf("the round's decision = %q, want none: the review expired at its bound, counted", decision)
		}
	})
}

// captureConsumers opens the intake consumers of a stream of its own for CAPTURE's runtime w and
// runs them with w's handlers until the test ends, the review readers wired as the daemon wires
// them (ConsumerSpec.ReviewPermission, ReviewBody), and answers the stream to publish on.
func captureConsumers(t *testing.T, pool *store.Pool, w *workflowRuntime) jetstream.JetStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	var log syncBuffer
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")}, AckWait: 10 * time.Second, NakDelay: time.Second,
		Logger: slog.New(slog.NewTextHandler(&log, nil)), ReviewPermission: w.reviewerCanWrite, ReviewBody: w.reviewBody,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the condition test's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the condition test's consumers"),
	})
	if err != nil {
		cancel()
		t.Fatalf("OpenConsumers: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- consumers.Run(ctx, w.handlers...) }()
	t.Cleanup(func() {
		cancel()
		<-done
		if t.Failed() {
			t.Logf("the consumers' log:\n%s", log.String())
		}
	})
	return js
}

// c-unrecorded-replay's condition test, as main runs it: every fact still holds the fact lock on
// main, so the scopes (the shared barrier, no tree key, no legion.apply_fact) are C3's to assert,
// in step 2 of task U1 (its §7). A synchronize, a close, a merge, a dequeue, a review and a check
// settlement of #86, which the daemon does not record, commit only their kept fact and mark: no row
// of #86 and no outbox row of its issue. A close and a merge of a pull request that CAPTURE-1 links
// keep their fact and queue the read of its link (record.PullRequestLinkRead). A review the
// consumer delivers while #86 is not recorded is kept with no read of GitHub, and its author's
// permission is read once, when the recording applies it. A review whose pull request a path records
// after the consumer read it unrecorded and before its transaction finds #86 recorded there: the
// attempt writes nothing and the message runs again, which reads the permission and applies it.
//
// Controls: let a review whose transaction finds its pull request recorded keep its fact in place of
// running again, and the run finds a kept fact and the round undecided; let a close of a linked pull
// request keep its fact with no link read (no Keeper), and no read of its link is queued; read a
// review's body and its author's permission when it is kept, and the stand-in for GitHub counts a
// read before the recording.
func TestRuntimeAKeptFactReadsItsConditionInItsTransaction(t *testing.T) {
	// Not parallel: intake.UseTestHooks sets the process's hooks.
	for _, kind := range replayKinds {
		t.Run("keeps only its fact/"+kind, func(t *testing.T) {
			r := newKindRig(t, kind)
			if err := r.deliver(5, "fact-86", replayFact(kind, false)); err != nil {
				t.Fatalf("keep the %s: %v", kind, err)
			}
			if got := keptFactRows(t, r.pool); len(got) != 1 {
				t.Fatalf("kept facts of #86 = %v, want the %s alone", got, kind)
			}
			if r.recorded86() {
				t.Fatal("#86 is recorded, want no row: a kept fact writes only itself")
			}
			if got := r.snapshot().Outbox; len(got) != 0 {
				t.Fatalf("CAPTURE-1's outbox = %q, want none: a kept fact of a pull request no issue links queues nothing", got)
			}
			if got := r.applies(); len(got) != 0 {
				t.Fatalf("handlers applied %q, want none: a kept fact runs no handler", got)
			}
		})
	}
	for _, kind := range []string{"close", "merge"} {
		t.Run("linked "+kind+" queues its link read", func(t *testing.T) {
			r := newKindRig(t, kind)
			if _, err := r.pool.Exec(context.Background(), `insert into pull_request_links (issue, repo, number) values ('CAPTURE-1', 'acme/widgets', 86)`); err != nil {
				t.Fatalf("link #86 from CAPTURE-1: %v", err)
			}
			if err := r.deliver(5, "fact-86", replayFact(kind, false)); err != nil {
				t.Fatalf("keep the %s: %v", kind, err)
			}
			if got := keptFactRows(t, r.pool); len(got) != 1 {
				t.Fatalf("kept facts of #86 = %v, want the %s", got, kind)
			}
			if got := outboxRowsOfKind(t, r.pool, "CAPTURE-1", record.OutboxKindPullRequestLinkRead); got != 1 {
				t.Fatalf("CAPTURE-1's link reads = %d, want the one the kept %s queues", got, kind)
			}
		})
	}
	t.Run("a kept review reads nothing until it applies", func(t *testing.T) {
		r := newKindRig(t, "review")
		js := captureConsumers(t, r.pool, r.w)
		publishCaptureReview(t, js, "review-86")
		testwait.WithinPolling(t, 30*time.Second, 50*time.Millisecond, "the review kept", func() bool {
			return len(keptFactRows(t, r.pool)) == 1
		})
		if got := r.writerReads.Load(); got != 0 {
			t.Fatalf("a-writer's permission was read %d times while the review is kept, want none", got)
		}
		recordCaptureBy(t, r.w, "read opened")
		if got := r.writerReads.Load(); got != 1 {
			t.Fatalf("a-writer's permission was read %d times once the review applied, want once", got)
		}
		if decision, _ := reviewerDecision(t, r.pool); decision != "approved" {
			t.Fatalf("the round's decision = %q, want approved", decision)
		}
	})
	t.Run("a review whose transaction finds its pull request recorded runs again", func(t *testing.T) {
		r := newKindRig(t, "review")
		var deliveries atomic.Int64
		restore := intake.UseTestHooks(intake.TestHooks{BeforeTransaction: func(_ context.Context, _, eventID string, _ intake.Fact) error {
			if eventID == "review-86" && deliveries.Add(1) == 1 {
				// The consumer read #86 unrecorded and made no read; a path records it now,
				// before the review's transaction.
				opened := captureOpened()
				opened.StreamAt = intake.StreamPoint{Created: keptStream, Seq: 10}
				if _, err := intake.ApplyFact(context.Background(), r.w.pool, "github", "opened-read:86", opened, r.w.handlers...); err != nil {
					t.Errorf("record #86 before the review's transaction: %v", err)
				}
			}
			return nil
		}})
		defer restore()
		js := captureConsumers(t, r.pool, r.w)
		publishCaptureReview(t, js, "review-86")
		testwait.WithinPolling(t, 30*time.Second, 50*time.Millisecond, "the review applied", func() bool {
			decision, _ := reviewerDecision(t, r.pool)
			return decision == "approved"
		})
		if got := deliveries.Load(); got != 2 {
			t.Fatalf("the review was delivered %d times, want twice: once ending with no write, once applied", got)
		}
		if got := keptFactRows(t, r.pool); len(got) != 0 {
			t.Fatalf("kept facts of #86 = %v, want none: the review found #86 recorded and did not keep itself", got)
		}
		if got := r.writerReads.Load(); got != 1 {
			t.Fatalf("a-writer's permission was read %d times, want once, by the review's second delivery", got)
		}
	})
}

// bootLinkRead is the boot's read of acme/widgets#number linked from CAPTURE-1, open at captureHead
// on branch, recorded at stream sequence 11.
func bootLinkRead(number int, branch string) intake.PullRequestLinkReadDone {
	return intake.PullRequestLinkReadDone{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: number, State: record.PullRequestOpen, HeadSHA: captureHead,
		HeadRepo: "acme/widgets", BaseRepo: "acme/widgets", Branch: branch, Base: "main",
		URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), StreamAt: intake.StreamPoint{Created: keptStream, Seq: 11}}
}

// queuedLinkReads is the pull request number of each link read queued for CAPTURE-1.
func queuedLinkReads(t *testing.T, pool *store.Pool) []int {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select (payload->>'number')::int from outbox where issue = 'CAPTURE-1' and kind = $1 order by 1`,
		record.OutboxKindPullRequestLinkRead)
	if err != nil {
		t.Fatalf("read CAPTURE-1's queued link reads: %v", err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	return numbers
}

// A review kept for one of the pull requests the boot reads must not hold the boot back (the
// architect's review of plan v5, dispatch://INFRA-9065/comment/08fa6f6d-512e-43a5-9a25-aabb4d4af84f,
// and of plan v6, dispatch://INFRA-9065/comment/9f24028f-8374-4738-8a2c-c3e4f31a2e44). CAPTURE-1
// links #86, its own pull request, with a person's review kept for it, and #87, on a branch of no
// task. The boot reads both. In the run read-fails the review's read fails; in the run
// kept-every-attempt a new review of #86 is kept after each of the boot's reads of its kept
// reviews; in the run every-read-held #87 has a kept review whose read fails too, so every one of
// the boot's reads is left out. Each time the boot fact commits (workflowRuntime.applyBoot), its
// reads without the ones held back and its issues' links as it read them (the Applied hook sees the
// fact that applied: the process's hook, since a fact runs the hooks of a pull request it names and
// the fact that applied names none held back): the pull requests held back have no row and their
// reviews stay kept, and their link reads are queued, as the boot queues a link whose read failed.
// Each read, once its review can be read, records its pull request and applies its reviews.
//
// Controls: let a kept review's failure roll the whole boot back, as any other recorder's does
// (applyBoot's intake.BootWithout taken away), and the boot fact fails, so nothing is recorded; stop
// leaving reads out once one is left, so a boot whose every read is held back is never applied with
// none, and the run every-read-held fails.
func TestRuntimeABootLeavesOutAPullRequestAKeptReviewHoldsBack(t *testing.T) {
	// Not parallel: hooks of #86 would reach every other test's #86.
	for _, tc := range []struct {
		name                 string
		readFails, everyRead bool
	}{
		{name: "read-fails", readFails: true},
		{name: "kept-every-attempt"},
		{name: "every-read-held", readFails: true, everyRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
			forgetCapturePullRequest(t, pool)
			var fails atomic.Bool
			fails.Store(tc.readFails)
			api := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/repos/acme/widgets/collaborators/a-writer/permission" {
					if fails.Load() {
						http.Error(w, "GitHub is unwell", http.StatusBadGateway)
						return
					}
					_, _ = w.Write([]byte(`{"permission":"write","user":{"login":"a-writer"}}`))
					return
				}
				http.NotFound(w, req)
			}}).URL
			r := &replayRig{t: t, pool: pool}
			r.w = keptFactsRuntime(pool, api)
			if err := keepAt(r.w, 5, keptReviewOf(601, "approved", 0)); err != nil {
				t.Fatalf("keep the review of #86: %v", err)
			}
			if tc.everyRead {
				review := keptReviewOf(701, "approved", 0)
				review.Number = 87
				if err := keepAt(r.w, 6, review); err != nil {
					t.Fatalf("keep the review of #87: %v", err)
				}
			}
			if _, err := pool.Exec(context.Background(), `insert into pull_request_links (issue, repo, number) values ('CAPTURE-1', 'acme/widgets', 86),
				('CAPTURE-1', 'acme/widgets', 87)`); err != nil {
				t.Fatalf("link #86 and #87 from CAPTURE-1: %v", err)
			}
			next := int64(602)
			var planting atomic.Bool
			planting.Store(!tc.readFails)
			var applied *intake.DaemonBooted
			observe := func(_ context.Context, _, _ string, fact intake.Fact) {
				if booted, ok := fact.(intake.DaemonBooted); ok {
					applied = &booted
				}
			}
			restore := intake.UseTestHooksFor(86, intake.TestHooks{AfterKeptReviewsResolved: func(_ context.Context, _, _ string, fact intake.Fact, _ int) {
				booted, ok := fact.(intake.DaemonBooted)
				if !ok || !planting.Load() || !slices.ContainsFunc(booted.Links.Reads, func(read intake.PullRequestLinkReadDone) bool { return read.Number == 86 }) {
					return
				}
				if err := keepAt(r.w, uint64(next-590), keptReviewOf(next, "approved", int(next-600))); err != nil {
					t.Errorf("keep review %d of #86 after the boot's reads: %v", next, err)
				}
				next++
			}, Applied: observe})
			defer restore()
			restoreProcess := intake.UseTestHooks(intake.TestHooks{Applied: observe})
			defer restoreProcess()
			boot := intake.DaemonBooted{Boot: 1, Links: &intake.BootLinks{
				Issues: map[string]intake.IssueLinks{"CAPTURE-1": {Links: []intake.PullRequestLink{{Repo: "acme/widgets", Number: 86}, {Repo: "acme/widgets", Number: 87}}}},
				Reads:  []intake.PullRequestLinkReadDone{bootLinkRead(86, "legion/CAPTURE-1"), bootLinkRead(87, "contrib/widgets-87")},
			}}
			if err := r.w.applyBoot(context.Background(), boot); err != nil {
				t.Fatalf("the boot fact: %v; want it applied with the held-back pull requests left out", err)
			}
			wantReads, wantQueued := []int{87}, []int{86}
			if tc.everyRead {
				wantReads, wantQueued = nil, []int{86, 87}
			}
			if applied == nil {
				t.Fatal("the boot fact applied with no Applied hook seeing it")
			}
			var gotReads []int
			for _, read := range applied.Links.Reads {
				gotReads = append(gotReads, read.Number)
			}
			if !slices.Equal(gotReads, wantReads) || fmt.Sprint(applied.Links.Issues) != fmt.Sprint(boot.Links.Issues) {
				t.Fatalf("the boot applied with reads %v and issues %v, want reads %v and the issues as read, %v", gotReads, applied.Links.Issues, wantReads,
					boot.Links.Issues)
			}
			var recorded87 bool
			if err := pool.QueryRow(context.Background(), `select exists (select 1 from pull_requests where repo = 'acme/widgets' and number = 87)`).Scan(&recorded87); err != nil {
				t.Fatal(err)
			}
			if recorded87 == tc.everyRead {
				t.Fatalf("#87 recorded by the boot: %v, want %v", recorded87, !tc.everyRead)
			}
			if tc.everyRead && keptOf(t, pool, 87) != 1 {
				t.Fatalf("kept facts of #87 after the boot = %d, want its review still kept", keptOf(t, pool, 87))
			}
			if r.recorded86() {
				t.Fatal("#86 is recorded by the boot, want it left out while a review kept for it is not read")
			}
			kept := keptOf(t, pool, 86)
			if want := 1 + int(next-602); kept != want {
				t.Fatalf("kept facts of #86 after the boot = %d, want %d: every review stays kept", kept, want)
			}
			if got := queuedLinkReads(t, pool); !slices.Equal(got, wantQueued) {
				t.Fatalf("CAPTURE-1's queued link reads = %v, want %v", got, wantQueued)
			}
			fails.Store(false)
			planting.Store(false)
			if err := r.linkRead("queued", "legion/CAPTURE-1", captureHead, intake.StreamPoint{Created: keptStream, Seq: 30}); err != nil {
				t.Fatalf("the queued link read of #86: %v", err)
			}
			if !r.recorded86() || keptOf(t, pool, 86) != 0 {
				t.Fatalf("after the queued read #86 recorded %v with %d kept facts, want it recorded with none", r.recorded86(), keptOf(t, pool, 86))
			}
			// The boot itself ends CAPTURE-1's round on this fixture (its reviewer completed), with or
			// without a kept review, so the reviews are read off #86's row: the newest deciding one
			// applied.
			if _, pr := capturePhase(t, pool); pr == nil || pr.ReviewSeen.ID != next-1 {
				t.Fatalf("#86 after the queued read = %+v, want its newest applied review %d", pr, next-1)
			}
			if tc.everyRead {
				if _, err := intake.ApplyFact(context.Background(), r.w.pool, "outbox", "link-read:CAPTURE-1:87:queued", bootLinkRead(87, "contrib/widgets-87"), r.w.handlers...); err != nil {
					t.Fatalf("the queued link read of #87: %v", err)
				}
				if err := pool.QueryRow(context.Background(), `select exists (select 1 from pull_requests where repo = 'acme/widgets' and number = 87)`).Scan(&recorded87); err != nil {
					t.Fatal(err)
				}
				if !recorded87 || keptOf(t, pool, 87) != 0 {
					t.Fatalf("after the queued read #87 recorded %v with %d kept facts, want it recorded with none", recorded87, keptOf(t, pool, 87))
				}
			}
		})
	}
}

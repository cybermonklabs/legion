package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/lockwaittest"
	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const replayIdentityLockSQL = "select legion_take_pull_request_keys($1::int[])"

func (w *replayIdentityWait) waiting(t *testing.T, pool *store.Pool) (bool, error) {
	pid := w.pid.Load()
	if pid == 0 {
		return false, nil
	}
	var queued bool
	err := pool.QueryRow(t.Context(), `select exists (select 1 from pg_stat_activity
		where pid = $1 and query = $2 and `+lockwaittest.WaitingOn("advisory")+`)`, pid, replayIdentityLockSQL).Scan(&queued)
	return queued, err
}

// replayIdentityWait is armed just before the one request under test continues.
// When githubEventID is set, the trace also confirms who inserted its processed mark.
type replayIdentityWait struct {
	number        int
	githubEventID string
	insertingPID  atomic.Uint32
	markPID       atomic.Uint32
	pid           atomic.Uint32
}

type replayIdentityTrace struct {
	active atomic.Pointer[replayIdentityWait]
}

func (r *replayIdentityTrace) arm(wait *replayIdentityWait) { r.active.Store(wait) }

func (r *replayIdentityTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	w := r.active.Load()
	if w == nil {
		return ctx
	}
	if q.SQL == replayIdentityLockSQL && len(q.Args) == 1 {
		if keys, ok := q.Args[0].([]int); ok && len(keys) == 1 && keys[0] == w.number {
			w.pid.CompareAndSwap(0, conn.PgConn().PID())
		}
	}
	if w.githubEventID != "" && strings.HasPrefix(q.SQL, "insert into processed_events ") &&
		len(q.Args) == 2 && q.Args[0] == "github" && q.Args[1] == w.githubEventID {
		w.insertingPID.Store(conn.PgConn().PID())
	}
	return ctx
}

func (r *replayIdentityTrace) TraceQueryEnd(_ context.Context, conn *pgx.Conn, q pgx.TraceQueryEndData) {
	if w := r.active.Load(); w != nil {
		pid := w.insertingPID.Load()
		if pid != 0 && pid == conn.PgConn().PID() && w.insertingPID.CompareAndSwap(pid, 0) &&
			q.Err == nil && q.CommandTag.RowsAffected() == 1 {
			w.markPID.Store(pid)
		}
	}
}

func (w *replayIdentityWait) observed(t *testing.T, pool *store.Pool) bool {
	t.Helper()
	queued, err := w.waiting(t, pool)
	if err != nil {
		t.Fatalf("read the wait on #%d's identity lock: %v", w.number, err)
	}
	return queued
}

func (w *replayIdentityWait) awaitWait(t *testing.T, pool *store.Pool) error {
	var err error
	if !envoytestwait.Holds(recorderHoldBound, 10*time.Millisecond, func() bool {
		var queued bool
		queued, err = w.waiting(t, pool)
		return queued || err != nil
	}) {
		pid := w.pid.Load()
		if pid == 0 {
			return fmt.Errorf("the lock trace did not match %q with []int{%d}", replayIdentityLockSQL, w.number)
		}
		return fmt.Errorf("the live synchronize did not wait on #%d's identity lock (backend PID %d)", w.number, pid)
	}
	return err
}

func (w *replayIdentityWait) requireMarkBackend(t *testing.T) {
	t.Helper()
	pid := w.markPID.Load()
	if pid == 0 {
		t.Fatalf("the trace did not see a backend insert the processed_events mark for %q", w.githubEventID)
	}
	if waiter := w.pid.Load(); pid != waiter {
		t.Fatalf("%q's mark was inserted by backend %d, not identity-lock waiter %d", w.githubEventID, pid, waiter)
	}
}

// replayNamedSubtests are the eight subtests of TestAnUnrecordedPullRequestsFactsApplyInStreamOrder
// beside its matrix (Verification v42), each a subtest of that test by its own name, run in one
// booted daemon, one row each, the link read their recorder unless they say otherwise. The last two
// boot the daemon again: no-sequence for the start's read of each open pull request, which is the
// daemon's own read that follows a head, and epoch to make the stream again while it is stopped.
func replayNamedSubtests(t *testing.T) {
	b := newReplayBoot(t)
	from, to := "acme/u1named9065", "ACME/U1Named9065To"
	b.cfg.RepositoryRenames = ghrepo.MustRenames(ghrepo.MustRename(from, to))
	rows := map[string]*replayRow{
		"order":             b.row(replayRowSpec{name: "order", at: phase.Reviewing, reviewer: true, unserialized: true}),
		"review-read-fails": b.row(replayRowSpec{name: "review-read-fails", at: phase.Reviewing, reviewer: true}),
		"review-gone":       b.row(replayRowSpec{name: "review-gone", at: phase.Reviewing, reviewer: true}),
		"unlink":            b.row(replayRowSpec{name: "unlink", at: phase.Merging, branch: "contrib/u1-unlink"}),
		"rename":            b.row(replayRowSpec{name: "rename", at: phase.Merging, recordAs: from, spellAs: to}),
		"reopened":          b.row(replayRowSpec{name: "reopened", at: phase.Reviewing, reviewer: true}),
		"no-sequence":       b.row(replayRowSpec{name: "no-sequence", at: phase.Reviewing, reviewer: true}),
		"epoch":             b.row(replayRowSpec{name: "epoch", at: phase.Reviewing, reviewer: true}),
	}
	var lockTrace replayIdentityTrace
	b.boot(func(o *overrides) { o.storeTracer = &lockTrace })

	// order: three kept facts of one pull request, a synchronize, a check settlement of its new
	// head and a person's review of it, stored after the link read's point while the read is held,
	// and a newer live synchronize stored after them, held at the start of its apply. The apply hook
	// releases it once the recorder's handlers have recorded the pull request, inside the recorder's
	// transaction, before it applies its kept facts and commits. The row's facts take no project
	// barrier and no fact gate (testpg.TransactUnserialized), so the test can see the live
	// synchronize's backend queue on the pull request's identity lock. The kept facts apply first,
	// and the final record holds the live synchronize's head.
	// Further GitHub reads of this pull request by number are held until after the
	// assertions, so a background merge-state write cannot interfere with this order.
	//
	// A replay of the kept facts in a transaction of its own after the recorder commits takes the
	// identity lock behind the live synchronize, which waits on it from before the commit, and so
	// applies after it.
	//
	// Control: apply the kept facts in a transaction of their own after the recorder commits, or the
	// kept review after the live synchronize, and the live synchronize applies first.
	t.Run("order", func(t *testing.T) {
		r := rows["order"]
		r.runs(t)
		read := r.hold("before", replayIsRecorder)
		end := r.triggerRead("link read")
		read.awaitReached(t, "the link read")
		for _, kind := range []string{"synchronize", "settlement-moved", "review"} {
			r.awaitMark("github", r.publishKind(kind, ""))
		}
		if got, want := r.kept(), []string{"synchronize", "checks", "review"}; !slices.Equal(got, want) {
			t.Fatalf("kept facts of #%d = %v, want %v", r.number, got, want)
		}
		orderLock := &replayIdentityWait{number: r.number, githubEventID: r.eventID("live")}
		liveID := orderLock.githubEventID
		live := r.hold("before", replayIsEvent(liveID))
		r.publishKind("live", "")
		live.awaitReached(t, "the live synchronize")
		// Hold follow-up GitHub reads of this pull request by number through the assertions.
		// With the fact lock bypassed, a merge-state read could write a stale copy of the row.
		resumePullReads := r.pull.holdPullReads()
		defer resumePullReads()
		var released atomic.Bool
		lockWait := make(chan error, 1)
		r.whenApplied(func(name string) {
			if name != "link read" || !released.CompareAndSwap(false, true) {
				return
			}
			lockTrace.arm(orderLock)
			live.free()
			lockWait <- orderLock.awaitWait(t, r.b.pool)
		})
		read.free()
		// The recorder cannot commit until the probe reports, so read its result before either mark.
		if err := testwait.ReceiveWithin(t, bootedReplayWait, "the identity-lock wait result",
			"the recorder did not report whether the live synchronize waited", lockWait); err != nil {
			t.Fatal(err)
		}
		end()
		r.awaitMark("github", liveID)
		orderLock.requireMarkBackend(t)
		// The apply hook runs before commit, so a rolled-back attempt and its retry can
		// report the same synchronize.
		want := []string{"link read", "synchronize to " + r.moved[:7], "settlement of " + r.moved[:7], "review", "synchronize to " + r.live[:7]}
		if got := slices.Compact(r.applies()); !slices.Equal(got, want) {
			t.Fatalf("the facts applied in order %q, want %q: the kept facts apply before any later fact", got, want)
		}
		if got := r.record(); got.Head != "live" || len(got.Kept) != 0 {
			t.Fatalf("#%d = %+v, want it at the live synchronize's head and nothing kept", r.number, got)
		}
		resumePullReads()
		r.settle()
	})

	// review-read-fails: a person's review is kept; the stand-in for GitHub fails the read of its
	// author's permission (resolveKeptReview) when the link read would record the pull request, and
	// a synchronize stored after the read's point comes in. The recorder
	// commits nothing while the read fails: the pull request's row stays absent, the review stays
	// kept, and the synchronize is kept behind it, not applied. Once the stand-in answers the read,
	// the outbox runs the read again, at a point the synchronize is stored before, and GitHub shows
	// the synchronize's head: the recording commits at that head, the review applies, and the
	// synchronize, older than that recording, does nothing (R6), so no fact applies before the review.
	//
	// Control: drop a kept review whose read fails, or let later facts pass it, and the review is lost
	// or a synchronize applies before it; commit the recording while the read fails, and the row
	// appears while the review is kept.
	t.Run("review-read-fails", func(t *testing.T) {
		r := rows["review-read-fails"]
		r.runs(t)
		r.awaitMark("github", r.publishKind("review", ""))
		if got := r.kept(); !slices.Equal(got, []string{"review"}) {
			t.Fatalf("kept facts of #%d = %v, want the review", r.number, got)
		}
		r.pull.failPermission(http.StatusInternalServerError)
		end := r.triggerRead("link read")
		envoytestwait.WithinPolling(t, bootedReplayWait, 10*time.Millisecond, "the recorder's read of the kept review's author's permission", func() bool {
			_, permission := r.pull.reads()
			return permission > 0
		})
		r.awaitMark("github", r.publishKind("synchronize", ""))
		envoytestwait.WithinPolling(t, bootedReplayWait, 10*time.Millisecond, "a second failed read of the kept review's author's permission, or a recording", func() bool {
			_, permission := r.pull.reads()
			return permission > 1 || r.recorded()
		})
		if r.recorded() {
			t.Fatalf("#%d is recorded while its kept review's read fails, want no row", r.number)
		}
		if got, want := r.kept(), []string{"review", "synchronize"}; !slices.Equal(got, want) {
			t.Fatalf("kept facts of #%d while the review's read fails = %v, want %v", r.number, got, want)
		}
		if got := r.applies(); len(got) != 0 {
			t.Fatalf("facts applied while the kept review's read fails = %q, want none", got)
		}
		r.pull.arm()
		r.pull.failPermission(0)
		end()
		r.settle()
		if got := r.record(); len(got.Kept) != 0 || got.Head != "moved" {
			t.Fatalf("%s = %+v, want nothing kept, at the head GitHub shows", r.key, got)
		}
		applied := r.applies()
		review := slices.Index(applied, "review")
		if review < 0 || slices.ContainsFunc(applied[:review], func(name string) bool { return strings.HasPrefix(name, "synchronize") }) {
			t.Fatalf("the facts applied in order %q, want the review applied and no synchronize before it", applied)
		}
	})

	// review-gone: a person's review is kept, and the recorder is the opened fact from the stream.
	// While the stand-in for GitHub answers the read of the kept review's author's permission with a
	// 500, the opened records nothing at each delivery: the pull request's row stays absent and the
	// review stays kept. Once the stand-in answers that read 410, the review is gone
	// (resolveKeptReview; a 404 there is no write access, which decides nothing and applies): the
	// opened's next delivery gives it up into the intake's give-up records, whole (the subject and
	// the payload the stream stored) and replayable (its fact's mark forgotten, as on main a review
	// given up was never marked), with the give-up line naming its event id and the answer, and
	// records the pull request. The replay of that give-up reads GitHub again: a second 410 fails the
	// replay and records nothing new, and once GitHub answers the read, a replay applies the review.
	//
	// Control: treat a 410 as any other failed read, and no recording commits: the opened is naked
	// until it is given up and the pull request stays unrecorded. Keep the review's mark at the
	// give-up, and the last replay answers the review already applied and applies nothing.
	t.Run("review-gone", func(t *testing.T) {
		r := rows["review-gone"]
		r.runs(t)
		review := r.publishKind("review", "")
		r.awaitMark("github", review)
		if got := r.kept(); !slices.Equal(got, []string{"review"}) {
			t.Fatalf("kept facts of #%d = %v, want the review", r.number, got)
		}
		r.pull.failPermission(http.StatusInternalServerError)
		opened := r.publishKind("opened", "")
		envoytestwait.WithinPolling(t, bootedReplayWait, 10*time.Millisecond, "two failed reads of the kept review's author's permission, or a recording", func() bool {
			_, permission := r.pull.reads()
			return permission > 1 || r.recorded()
		})
		if r.recorded() {
			t.Fatalf("#%d is recorded while its kept review's read answers 500, want no row", r.number)
		}
		if got := r.kept(); !slices.Equal(got, []string{"review"}) {
			t.Fatalf("kept facts of #%d while the review's read answers 500 = %v, want the review", r.number, got)
		}

		r.pull.failPermission(http.StatusGone)
		r.awaitRecorded("#" + r.key + " recorded by its opened once GitHub reports the kept review gone")
		r.awaitMark("github", opened)
		if got := r.kept(); len(got) != 0 {
			t.Fatalf("kept facts of #%d after its recording = %v, want none: the gone review is given up", r.number, got)
		}
		given := r.giveUpOf(review)
		if given.reason != string(record.GiveUpGone) || !given.open || !strings.Contains(given.lastError, "410") {
			t.Fatalf("the give-up of %s = %+v, want it open, given up as gone with GitHub's 410 as its error", review, given)
		}
		stored := r.storedMessage(review)
		if given.subject != stored.Subject || string(given.payload) != string(stored.Data) || given.seq != stored.Sequence {
			t.Fatalf("the give-up of %s holds %s at %d (%d bytes), want the message the stream stored: %s at %d (%d bytes)",
				review, given.subject, given.seq, len(given.payload), stored.Subject, stored.Sequence, len(stored.Data))
		}
		if r.b.marked(t, "github", review) {
			t.Fatalf("the mark of %s stands after its give-up, want it forgotten so its replay applies it", review)
		}
		if lines := r.b.giveUpLines(review); len(lines) != 1 || lines[0]["reason"] != string(record.GiveUpGone) || lines[0]["answer"] != float64(http.StatusGone) {
			t.Fatalf("the give-up lines of %s = %v, want one naming it gone with GitHub's answer 410", review, lines)
		}
		if slices.Contains(r.applies(), "review") {
			t.Fatalf("the facts applied %q, want no review: GitHub reports it gone", r.applies())
		}

		_, before := r.pull.reads()
		if replayed := r.b.replayGiveUp(t, given.id); replayed.Outcome != intake.ReplayFailed || !strings.Contains(replayed.Error, "410") {
			t.Fatalf("the replay of the gone review's give-up = %+v, want it failed on GitHub's 410", replayed)
		}
		if _, after := r.pull.reads(); after != before+1 {
			t.Fatalf("the replay read the review's author's permission %d times, want once: it reads GitHub again", after-before)
		}
		if again := r.giveUpOf(review); !again.open || r.b.marked(t, "github", review) || len(r.kept()) != 0 || slices.Contains(r.applies(), "review") {
			t.Fatalf("after the failed replay: the give-up %+v, the review marked %v, kept %v, applied %q; want it open, unmarked, nothing kept and no review applied",
				again, r.b.marked(t, "github", review), r.kept(), r.applies())
		}

		r.pull.failPermission(0)
		if replayed := r.b.replayGiveUp(t, given.id); replayed.Outcome != intake.ReplayApplied {
			t.Fatalf("the replay of the gone review's give-up once GitHub answers = %+v, want it applied", replayed)
		}
		if reviews := slices.DeleteFunc(r.applies(), func(name string) bool { return name != "review" }); len(reviews) != 1 {
			t.Fatalf("the facts applied %q, want the review applied once, by the replay", r.applies())
		}
		if closed := r.giveUpOf(review); closed.open {
			t.Fatalf("the give-up of %s = %+v after the replay that applied it, want it closed", review, closed)
		}
	})

	// unlink: the read of a link records the linked pull request, on a branch of no task, and
	// applies a kept dequeue; the link is removed, which deletes the pull request's row
	// (linkRemoved), and added again, and its read records the pull request again. The issue holds
	// one merge-queue read.
	//
	// Control: leave the kept facts in place at a recording, and the second recording applies the
	// kept dequeue again: two merge-queue reads.
	t.Run("unlink", func(t *testing.T) {
		r := rows["unlink"]
		r.runs(t)
		read := r.hold("before", replayIsRecorder)
		end := r.triggerRead("link read")
		read.awaitReached(t, "the first link read")
		r.awaitMark("github", r.publishKind("dequeue", ""))
		if got := r.kept(); !slices.Equal(got, []string{"dequeued"}) {
			t.Fatalf("kept facts of #%d = %v, want the dequeue", r.number, got)
		}
		read.free()
		end()
		r.settle()
		if got := r.record(); !got.Recorded || got.MergeQueueReads != 1 {
			t.Fatalf("%s after the first recording = %+v, want #%d recorded and the kept dequeue's merge-queue read", r.key, got, r.number)
		}
		r.linkTo(3, false)
		envoytestwait.WithinPolling(t, bootedReplayWait, 10*time.Millisecond, "#"+r.key+"'s row deleted with its link", func() bool { return !r.recorded() })
		r.pull.touch()
		r.linkTo(4, true)
		r.awaitRecorded("#" + r.key + " recorded again by the second link read")
		r.settle()
		if got := r.record(); got.MergeQueueReads != 1 || len(got.Kept) != 0 {
			t.Fatalf("%s after the second recording = %+v, want one merge-queue read: the first recording took the kept dequeue", r.key, got)
		}
	})

	// rename: under the boot's configured rename pair, the facts name the repository by the name it
	// moved to, in another letter case than the record's, and the link read records the pull request
	// under the name it moved from: the kept dequeue (older than the recording) and synchronize
	// (newer) are found and apply as R6 says.
	//
	// Control: key the identity on the repository as the fact spells it, and the recorder finds no
	// kept fact: the dequeue is lost.
	t.Run("rename", func(t *testing.T) {
		r := rows["rename"]
		r.runs(t)
		r.awaitMark("github", r.publishKind("dequeue", ""))
		read := r.hold("before", replayIsRecorder)
		end := r.triggerRead("link read")
		read.awaitReached(t, "the link read")
		r.awaitMark("github", r.publishKind("synchronize", ""))
		if got, want := r.kept(), []string{"dequeued", "synchronize"}; !slices.Equal(got, want) {
			t.Fatalf("kept facts of #%d = %v, want %v", r.number, got, want)
		}
		read.free()
		end()
		r.settle()
		if got := r.record(); !got.Recorded || got.MergeQueueReads != 1 || got.Head != "moved" || len(got.Kept) != 0 {
			t.Fatalf("%s = %+v, want #%d recorded under %s, the dequeue's merge-queue read, the synchronize's head and nothing kept",
				r.key, got, r.number, from)
		}
	})

	// reopened: the recorder is the opened of the reopened pull request from the stream, and the
	// close stored before it is older than the recording: it does nothing, so the pull request ends
	// open, only the opened applies, and no read of the issue's branches is queued, which a close of
	// the issue's last open pull request queues (workflow's queueBranchRead).
	//
	// Control: let a synchronize, a close or a merge older than its recording apply. The close then
	// applies after the opened and queues the read of the issue's branches. In a booted daemon that
	// read finds the pull request open on GitHub, as the reopened, last in stream order, left it, and
	// records it open again, so the final state alone does not show the fault; the facts applied and
	// the read queued do.
	t.Run("reopened", func(t *testing.T) {
		r := rows["reopened"]
		r.runs(t)
		r.awaitMark("github", r.publishKind("close", ""))
		if got := r.kept(); !slices.Equal(got, []string{"closed"}) {
			t.Fatalf("kept facts of #%d = %v, want the close", r.number, got)
		}
		r.awaitMark("github", r.publishKind("reopened", ""))
		r.settle()
		if got := r.record(); got.State != "open" || len(got.Kept) != 0 {
			t.Fatalf("#%d = %+v, want it open with nothing kept: the close stored before the reopened is older than the recording", r.number, got)
		}
		if got := r.applies(); !slices.Equal(got, []string{"opened"}) {
			t.Fatalf("the facts applied %q, want the opened alone: the close stored before the reopened is older than the recording", got)
		}
		if got := outboxWrites(t, r.b.pool, r.key, record.OutboxKindPullRequestBranchRead); got != 0 {
			t.Fatalf("reads of %s's branches written = %d, want none: the older close closed nothing", r.key, got)
		}
	})

	// no-sequence: the link read records the pull request at its head, and GitHub then moves the
	// head with no event. The daemon boots again, and the start's read of each open pull request it
	// records (readIssuesAtStart, readNumberedPullRequest), the daemon's own read, follows the newer
	// head (followHead) and applies its synchronize, which has no stream sequence: it is neither kept
	// nor judged older, and applies as on main.
	//
	// Control: keep a fact with no stream sequence, or judge it older, and the record keeps the old
	// head.
	t.Run("no-sequence", func(t *testing.T) {
		r := rows["no-sequence"]
		r.runs(t)
		r.triggerRead("link read")()
		r.settle()
		if got := r.record(); got.Head != "head" {
			t.Fatalf("#%d = %+v, want it recorded at the head the link read found", r.number, got)
		}
		r.pull.moveTold(r.moved)
		b.stop()
		b.boot(nil)
		envoytestwait.WithinPolling(t, bootedReplayWait, 20*time.Millisecond, "#"+r.key+" at the head the start's read follows", func() bool {
			return r.record().Head == "moved"
		})
		r.settle()
		if got := r.record(); got.Head != "moved" || len(got.Kept) != 0 {
			t.Fatalf("#%d = %+v, want it at the followed head with nothing kept", r.number, got)
		}
		if !slices.Contains(r.applies(), "synchronize to "+r.moved[:7]) {
			t.Fatalf("the facts applied %q, want the followed head's synchronize", r.applies())
		}
	})

	// epoch: a synchronize is kept at a high sequence of the stream; the daemon stops, the stream is
	// made again (R1's new epoch), and the daemon booted again records the pull request by the link
	// read at a low sequence of the new stream. GitHub shows the pull request as the new stream's
	// messages describe it, at its opened head. The kept synchronize is older than the recording and
	// does nothing.
	//
	// Control: compare stream sequences alone, with no epoch, and the kept synchronize, at a higher
	// sequence than the recording's, moves the head.
	t.Run("epoch", func(t *testing.T) {
		r := rows["epoch"]
		r.runs(t)
		for i := range 5 {
			b.publish("notifications.u1.epoch.filler", "github", r.key+"/filler-"+strconv.Itoa(i), "{}")
		}
		r.awaitMark("github", r.publishKind("synchronize", ""))
		old := b.streamPoint()
		if got := r.kept(); !slices.Equal(got, []string{"synchronize"}) {
			t.Fatalf("kept facts of #%d = %v, want the synchronize", r.number, got)
		}
		b.stop()
		if err := b.js.DeleteStream(t.Context(), "ENVOY_NOTIFICATIONS"); err != nil {
			t.Fatalf("delete the notification stream: %v", err)
		}
		testnats.CreateStream(t, b.js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
		r.pull.showHead(r.head)
		b.boot(nil)
		r.triggerRead("link read")()
		r.settle()
		if fresh := b.streamPoint(); !fresh.Created.After(old.Created) || fresh.Seq >= old.Seq {
			t.Fatalf("the stream made again stands at %+v against the old one's %+v, want a later creation at a lower sequence", fresh, old)
		}
		if got := r.record(); got.Head != "head" || len(got.Kept) != 0 {
			t.Fatalf("#%d = %+v, want it at the recording's head with nothing kept: the synchronize of the earlier epoch is older", r.number, got)
		}
	})
	t.Logf("the named boot: boot %s, boots again %s: %s", b.bootTook.Round(time.Millisecond), b.secondBoot.Round(time.Millisecond), replayRowTimes(b.rows))
}

// replayGivenUp is the give-up record of one of a row's messages as the test reads it: its id, its
// reason and last error, whether it is open (given up and not closed), and the message it holds.
type replayGivenUp struct {
	id        int64
	reason    string
	lastError string
	open      bool
	subject   string
	payload   []byte
	seq       uint64
}

// giveUpOf is the give-up record of the row's message eventID, failing the run where there is none.
func (r *replayRow) giveUpOf(eventID string) replayGivenUp {
	t := r.t()
	t.Helper()
	var g replayGivenUp
	var subject []byte
	var seq int64
	if err := r.b.pool.QueryRow(context.Background(), `select id, coalesce(give_up_reason, ''), last_error,
		given_up_at is not null and closed_at is null, subject, payload, stream_seq from intake_failures where event_id = $1`, eventID).
		Scan(&g.id, &g.reason, &g.lastError, &g.open, &subject, &g.payload, &seq); err != nil {
		t.Fatalf("read the give-up of %s: %v", eventID, err)
	}
	g.subject, g.seq = string(subject), uint64(seq)
	return g
}

// storedMessage is the message the notification stream stored for the row's envelope eventID.
func (r *replayRow) storedMessage(eventID string) *jetstream.RawStreamMsg {
	t := r.t()
	t.Helper()
	r.mu.Lock()
	i := slices.IndexFunc(r.published, func(p replayPublished) bool { return p.eventID == eventID })
	var seq uint64
	if i >= 0 {
		seq = r.published[i].seq
	}
	r.mu.Unlock()
	if i < 0 {
		t.Fatalf("the row published no %s", eventID)
	}
	stream, err := r.b.js.Stream(context.Background(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	stored, err := stream.GetMsg(context.Background(), seq)
	if err != nil {
		t.Fatalf("read %s from the stream: %v", eventID, err)
	}
	return stored
}

// giveUpLines is each give-up line the daemon logged of eventID, as JSON.
func (b *replayBoot) giveUpLines(eventID string) []map[string]any {
	var lines []map[string]any
	for _, line := range strings.Split(b.logs.String(), "\n") {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) != nil || fields["msg"] != "intake: a message was given up" || fields["event_id"] != eventID {
			continue
		}
		lines = append(lines, fields)
	}
	return lines
}

// replayGiveUp replays give-up id through the operator's route, the one replay path, and answers
// how its replay ended.
func (b *replayBoot) replayGiveUp(t *testing.T, id int64) api.ReplayedGiveUpView {
	t.Helper()
	status, body := b.d.request(http.MethodPost, "/legion/v1/operator/intake/replay",
		api.OperatorIntakeReplayRequest{IntakeSelection: api.IntakeSelection{GiveUp: id}}, true)
	var replay api.IntakeReplayResponse
	if status != http.StatusOK || json.Unmarshal(body, &replay) != nil || len(replay.Replayed) != 1 || replay.Replayed[0].ID != id {
		t.Fatalf("the replay of give-up %d = %d %s, want 200 answering it", id, status, body)
	}
	return replay.Replayed[0]
}

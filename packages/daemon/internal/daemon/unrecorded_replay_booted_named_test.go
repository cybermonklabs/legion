package daemon

import (
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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
		"order":       b.row(replayRowSpec{name: "order", at: phase.Reviewing, reviewer: true, unserialized: true}),
		"unlink":      b.row(replayRowSpec{name: "unlink", at: phase.Merging, branch: "contrib/u1-unlink"}),
		"rename":      b.row(replayRowSpec{name: "rename", at: phase.Merging, recordAs: from, spellAs: to}),
		"reopened":    b.row(replayRowSpec{name: "reopened", at: phase.Reviewing, reviewer: true}),
		"no-sequence": b.row(replayRowSpec{name: "no-sequence", at: phase.Reviewing, reviewer: true}),
		"epoch":       b.row(replayRowSpec{name: "epoch", at: phase.Reviewing, reviewer: true}),
	}
	b.boot(nil)

	// The held link read records its pull request, with a synchronize and settlement stored after
	// the read's point. A newer live synchronize waits at the start of its apply.
	// The apply hook releases it once the recorder's handlers have recorded the pull request, inside the recorder's
	// transaction, before it applies its kept facts and commits, and waits until the live
	// synchronize waits on the pull request's identity lock (the row's facts take no project barrier
	// anywhere in their transaction, testpg.TransactUnserialized, so pg_locks shows that wait). The
	// kept facts apply before the live synchronize, and the final record holds its head.
	//
	// A replay of the kept facts in a transaction of its own after the recorder commits takes the
	// identity lock behind the live synchronize, which waits on it from before the commit, and so
	// applies after it.
	//
	// The live synchronize can overtake the retained facts if replay releases the recorder's key.
	t.Run("order", func(t *testing.T) {
		r := rows["order"]
		r.runs(t)
		read := r.hold("before", replayIsRecorder)
		end := r.triggerRead("link read")
		read.awaitReached(t, "the link read")
		for _, kind := range []string{"synchronize", "settlement-moved"} {
			r.awaitMark("github", r.publishKind(kind, ""))
		}
		if got, want := r.kept(), []string{"synchronize", "checks"}; !slices.Equal(got, want) {
			t.Fatalf("kept facts of #%d = %v, want %v", r.number, got, want)
		}
		liveID := r.eventID("live")
		live := r.hold("before", replayIsEvent(liveID))
		r.publishKind("live", "")
		live.awaitReached(t, "the live synchronize")
		// The lock bypass lets a background merge-state fact write a stale copy of the
		// row over the live head. Hold that reader's GitHub response until the assertions.
		resumePullReads := r.pull.holdPullReads()
		defer resumePullReads()
		var released, waited atomic.Bool
		r.whenApplied(func(name string) {
			if name != "link read" || !released.CompareAndSwap(false, true) {
				return
			}
			live.free()
			waited.Store(testwait.Holds(bootedReplayWait, 10*time.Millisecond, func() bool { return identityLockWaiters(t, r.b.pool) > 0 }))
		})
		read.free()
		end()
		r.awaitMark("github", liveID)
<<<<<<< HEAD
		r.settle()
		// The same synchronize can be named twice in a row: the apply hook runs before the commit,
		// so an attempt that does not commit is named too, and the daemon's own read of the pull
		// request after the live synchronize can apply the same head again (followHead). The order is
		// the run with such repeats taken out.
		want := []string{"link read", "synchronize to " + r.moved[:7], "settlement of " + r.moved[:7], "synchronize to " + r.live[:7]}
||||||| merged common ancestors
		r.settle()
		// The same synchronize can be named twice in a row: the apply hook runs before the commit,
		// so an attempt that does not commit is named too, and the daemon's own read of the pull
		// request after the live synchronize can apply the same head again (followHead). The order is
		// the run with such repeats taken out.
		want := []string{"link read", "synchronize to " + r.moved[:7], "settlement of " + r.moved[:7], "review", "synchronize to " + r.live[:7]}
=======
		// The apply hook runs before commit, so a rolled-back attempt and its retry can
		// report the same synchronize.
		want := []string{"link read", "synchronize to " + r.moved[:7], "settlement of " + r.moved[:7], "review", "synchronize to " + r.live[:7]}
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
		if got := slices.Compact(r.applies()); !slices.Equal(got, want) {
			t.Fatalf("the facts applied in order %q, want %q: the kept facts apply before any later fact", got, want)
		}
		if !waited.Load() {
			t.Fatal("the live synchronize, released while the recorder held the pull request's identity lock, did not wait on it")
		}
		if got := r.record(); got.Head != "live" || len(got.Kept) != 0 {
			t.Fatalf("#%d = %+v, want it at the live synchronize's head and nothing kept", r.number, got)
		}
		resumePullReads()
		r.settle()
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
		testwait.WithinPolling(t, bootedReplayWait, 10*time.Millisecond, "#"+r.key+"'s row deleted with its link", func() bool { return !r.recorded() })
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
		testwait.WithinPolling(t, bootedReplayWait, 20*time.Millisecond, "#"+r.key+" at the head the start's read follows", func() bool {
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

package daemon

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// projectRelease is the daemon-wide mark of a project release: while
// it is held, the daemon starts nothing of its project until its process ends. Every layer that
// could make a pod or start or prompt a role reads it:
//
//   - the launch check every machine launch makes, the controller's included (launchGatedStore);
//   - the Sandbox runtime itself (sandbox.Options.ProjectReleaseHolds), which creates no Sandbox,
//     patches none to Running, makes no repository cache or probe and replaces no pod;
//   - the machines, which hand no claim its task (supervise.Deps.ProjectReleaseHolds);
//   - the daemon's periodic work: the orphan sweep and its cache sweep, the stale-plugin refresh
//     and the unfinished-launch relaunch (supervision.sweepOnce, relaunchUnfinished), the
//     pod-update scheduler's walk and ask passes (walkPodUpdates, settlePodUpdateAsks), the idle
//     and unowned ticks (workflowRuntime.idlePass), the controller keeper (controllerKeeper.keep)
//     and the wakes (workflowRuntime.wakePass);
//   - the outbox, which answers a wait for every row that would start or prompt a role
//     (record.HeldByProjectRelease);
//   - the operator's routes that start or prompt a role (api.Options.ProjectReleaseHolds).
//
// The release sets it before its record commits (store.StartProjectRelease) and before that
// transaction reads the claims it stops, and every role start reads it once more after its
// claim's `launching` write, just before the launcher starts the role (the Sandbox runtime's
// launch), so a launch either sees the mark or is among the claims the release stops. It clears
// the mark only when its start answers an error before that commit: its request ended while it
// waited for a pass of the sweep (awaitSweep) or of the pod-update scheduler
// (supervision.awaitPodUpdates), or the commit failed. Otherwise only the process's
// end clears it, and the next boot, which ends the record, starts the claims the release stopped.
// The zero value holds nothing, and so does a nil mark: a test that builds a part of the daemon by
// hand reads every start as free.
//
// A pass of the sweep reads the mark, and runs the acts it holds, holding the sweep's turn
// (sweep), and the release takes that turn once it has set the mark (awaitSweep): a pass that read
// the mark clear before it was set finishes those acts before the release records itself, reads,
// asks or deletes anything, and every pass after reads the mark set and skips them. The pod-update
// scheduler runs apart from the sweep, so that no sweep step holds a round past its bound: each
// of its passes reads the mark holding the walk's turn, and the release takes that turn too and
// then waits for each replacement and finish of standing records registered by then
// (supervision.awaitPodUpdates). So no pod update round writes the record of a replacement
// (recordRoundReplacement) after the release's settle has read the records of its pod
// (projectReleaser.settleReplacements), and none ends as a replacement made over a pod the
// release deleted. A release whose request ends while it waits clears the mark and records
// nothing (projectReleaser.Start).
type projectRelease struct {
	marked atomic.Bool
	// hook is the release once its record has committed (recorded), nil before and once unmark
	// cleared the mark: its record id, which names the release's own ask round (ownRound), and its
	// side of those asks, which the outbox reads as it publishes one (runningHook). One pointer
	// holds all of it, and the outbox reads it once per ask, so the round it matched is the hook it
	// uses.
	hook atomic.Pointer[releaseAskHook]
	// finishedActs is set once the release finished its acts (finish, finished): its round is then
	// no round the outbox publishes an ask under without the claim-round read (askRound), while
	// the mark itself stays held.
	finishedActs atomic.Bool
	// unmarked runs once unmark has cleared the mark: the machines' send of every task the mark
	// held back (supervisor.sendHeldTasks). openSupervision sets it once, at boot, before anything
	// can set the mark; nil runs nothing.
	unmarked func()
	// sweeping is the sweep's turn, a one-slot semaphore that sweepingOnce makes at its first use
	// (sweepTurn), so the zero value needs none of its own. A pass of the supervision's sweep holds
	// it across its read of the mark and the acts the mark holds (sweep), and the release takes it
	// and gives it back once it has set the mark (awaitSweep). It is a semaphore rather than a
	// mutex so the release waits for it only while its request lives; a pass waits for it as long
	// as it takes.
	sweepingOnce sync.Once
	sweeping     chan struct{}
}

// mark sets the mark and reports whether this call set it: a process runs one release, so a mark
// already held is a release already running or finished here, and the caller starts no second
// one.
func (r *projectRelease) mark() bool {
	return r.marked.CompareAndSwap(false, true)
}

// recorded names the release once StartProjectRelease committed its record, so the outbox lets
// that release's own asks through (ownRound, askRound), and installs hook, the release's side of
// those asks, with the round, so every ask the outbox publishes under that round finds it.
func (r *projectRelease) recorded(hook releaseAskHook) {
	r.hook.Store(&hook)
}

// releaseAskHook is the release of this process once its record committed, as the outbox needs
// it as it publishes one of its asks (outbox.publishReleaseAsk): id, the release's record id,
// which names the round of its asks (projectReleaseRound); bound, until which an ask whose role's
// topic no live session holds waits for one; and reached, which tells the release that its ask to
// a claim reached a session of the claim's role (releaseRun.reach).
type releaseAskHook struct {
	id       int64
	bound    time.Time
	clockNow func() time.Time
	reached  func(claim.Token)
}

// recordedHook is the release's hook once its record committed (recorded), nil on a nil mark,
// before the commit and once unmark cleared the mark.
func (r *projectRelease) recordedHook() *releaseAskHook {
	if r == nil {
		return nil
	}
	return r.hook.Load()
}

// runningHook is the hook of the release this process runs (recorded), nil on a nil mark, before
// its record committed, once unmark cleared the mark and once the release finished (finish): the
// one read the outbox makes of the release for an ask, which gives it both the round to match
// (projectReleaseRound of id) and the bound and reached it then uses.
func (r *projectRelease) runningHook() *releaseAskHook {
	if r.finished() || !r.held() {
		return nil
	}
	return r.recordedHook()
}

// finish records that the release finished its acts: from then on an ask of its round is
// published only where the claim records that round, which no claim does (askRound), so none is
// published. The mark stays held until the process ends.
func (r *projectRelease) finish() {
	r.finishedActs.Store(true)
}

// finished is whether the release of this process has finished its acts: the one flag that says
// so, which the release itself reads for the acts it no longer does (projectReleaser.current,
// record, the authorize of a pod's delete). A nil mark has finished nothing.
func (r *projectRelease) finished() bool {
	return r != nil && r.finishedActs.Load()
}

// unmark clears the mark of a release whose start answered an error, the one way the mark is
// cleared before the process ends: nothing of that release ran, so the mark holds nothing of the
// project for it. Its record did not commit, but for one case: a commit whose outcome the store
// had still not said when the start's context ended (pg.ErrCommitOutcomeUnknown). Such a record
// may have committed, and then, with no release running it, it refuses every pause until the
// operator's retry runs a release whose finish leaves the newest record finished
// (store.ProjectReleasingError), and every idle release until the next boot ends it
// (store.Store.EndProjectReleasesAtBoot); and the claims that the idle releases it took over had
// stopped get no backstop (armTakenOver). A task a machine held back while the mark stood is sent
// at once (unmarked) rather than at the claim's next event; a held outbox row runs at its next
// read, within releaseHoldSpacing, a launch the launch check refused at its probe-interval retry,
// and the periodic work at its next tick.
func (r *projectRelease) unmark() {
	r.hook.Store(nil)
	r.marked.Store(false)
	if r.unmarked != nil {
		r.unmarked()
	}
}

// held is whether the project release holds every start now. A nil mark holds nothing.
func (r *projectRelease) held() bool {
	return r != nil && r.marked.Load()
}

// sweep runs acts, the acts of a pass of the supervision's sweep that the mark holds
// (supervision.sweepOnce), unless the mark is held: it reads the mark and runs acts holding the
// sweep's turn (sweepTurn), so a release that sets the mark while acts run waits for them
// (awaitSweep). A nil mark holds nothing, and acts run.
func (r *projectRelease) sweep(acts func()) {
	if r == nil {
		acts()
		return
	}
	turn := r.sweepTurn()
	turn <- struct{}{}
	defer func() { <-turn }()
	if !r.marked.Load() {
		acts()
	}
}

// awaitSweep waits for a pass of the sweep that runs the acts the mark holds to finish them
// (sweep), or for ctx, the release's request, to end, and answers ctx's error then: the release
// calls it once it has set the mark (projectReleaser.Start), so when it answers nil the pass that
// read the mark clear has ended its acts, and every pass after reads the mark set. It gives the
// sweep's turn back as soon as it has taken it: taking it is the wait.
func (r *projectRelease) awaitSweep(ctx context.Context) error {
	turn := r.sweepTurn()
	select {
	case turn <- struct{}{}:
		<-turn
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// sweepTurn is the sweep's turn (sweeping), made at its first use: a send takes the turn, and a
// receive gives it back.
func (r *projectRelease) sweepTurn() chan struct{} {
	r.sweepingOnce.Do(func() { r.sweeping = make(chan struct{}, 1) })
	return r.sweeping
}

// ownRound is the round the release of this process asks its roles under (projectReleaseRound),
// running or finished, "" while no release is marked or its record has not committed yet: the
// one round of update asks the outbox runs while the mark is held (record.HeldByProjectRelease).
func (r *projectRelease) ownRound() string {
	hook := r.recordedHook()
	if hook == nil || !r.held() {
		return ""
	}
	return projectReleaseRound(hook.id)
}

// askRound is ownRound while the release runs, and "" once it finished (finish): the round whose
// asks the outbox publishes without the claim-round read, since only a running release holds the
// answers to them (projectReleaser.AskRound, which answers the same). An ask of the release's round
// that runs after its finish meets the claim-round read, and since no claim records that round it
// finishes without a publish.
func (r *projectRelease) askRound() string {
	if hook := r.runningHook(); hook != nil {
		return projectReleaseRound(hook.id)
	}
	return ""
}

// projectReleaseRound is the round a project release's ask rides (record.UpdateAsk.Round), named
// by the release's record id so it is never the round of a pod update.
func projectReleaseRound(id int64) string {
	return "release:" + strconv.FormatInt(id, 10)
}

// errProjectReleased is the refusal of a start the project release holds: the launch check's, for
// every claim the controller's included (launchGatedStore), and the outbox's wait for a row that
// would start or prompt a role. It is a wait (wait.ErrWaiting), since the start is due again once
// the daemon's next boot has ended the release: a machine whose relaunch it refuses keeps the
// claim waiting uncharged (supervise's relaunchRefused), and a row it holds is put back unrun,
// with no attempt counted, and read again every releaseHoldSpacing (outbox.holdForRelease). The
// wait is routine (wait.Routine): the operator who released the project knows what it holds, so a
// row held for the whole bound stays at debug after its first line, and a decision of a claim's
// machine that answers it, with no fault beside it, is logged at Debug rather than Error
// (supervise's fire and startSend, supervisor.decisionFailed, supervise.DecisionErrorLevel).
var errProjectReleased = wait.Routine(wait.New(api.ProjectReleaseHeldSentence))

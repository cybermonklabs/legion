package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// waitingWakes is every wake this daemon's machines hold, as each machine last published itself,
// which the state names beside the catch-ups waiting on their rows (api.WakesWaitingOf,
// source.wakes): the published view rather than the claim, so the read never waits on a decision
// in flight — a Sandbox relaunch holds its machine for as long as the runtime waits out its pods,
// and with many claims one is nearly always relaunching — exactly as the operator's claim listing
// and the capability report read their claims. Only the wakes are taken, and nothing is allocated
// while none waits, which is every moment outside a wave (supervise.Machine.WaitingWake). It reads
// memory alone, which is where a machine's wake lives: no store holds one, and a restart raises
// the wave again through its own paths.
func (s *supervision) waitingWakes() []supervise.WaitingWake {
	if s.supervisor == nil {
		return nil
	}
	var waiting []supervise.WaitingWake
	for _, m := range s.supervisor.supervised() {
		if wake := m.WaitingWake(); wake != nil {
			waiting = append(waiting, *wake)
		}
	}
	return waiting
}

// endPluginRounds takes every claim this boot restored out of the plugin update round an earlier
// daemon left on it, whatever state the claim is in (supervise.PodUpdateEnded, endPodUpdate).
// Nothing of this release opens a plugin round — the stale-plugin lane replaces a stale process
// and asks its worker nothing (supervise's refreshPlugin, relaunchStale) — but the daemon this
// one replaces could, and a round nobody ends holds the claim's next task behind it for ever:
// the round's own answer is what releases that task, and no sweep of this release opens, carries
// or ends a plugin round at all (reconcilePodUpdates reads pod rounds). So the boot ends them,
// once, over the claims it read from the store.
//
// The end takes the claim out of the round whole: the ask the round left unread goes, every
// round field goes, the claim is written, and the task the round was holding back is sent
// (supervise's endPodUpdate, leaveRound). A claim with no agent is sent nothing by that last
// step and needs nothing more — sendPending hands nothing to a claim that is not ready or idle
// — so the suspended and the failed claims of a round are served by this same post.
//
// It runs before the stale-plugin pass rather than after it, and one machine's inbox is FIFO
// (supervisor.inbox: "unbounded … and in order, so a claim sees its events as its sources
// reported them"), so the StalePlugin that pass posts a moment later is decided behind this
// end. That is what makes the order right: the refresh's own decision reads a claim already out
// of its round. The pass's skip is by round kind for the same reason (refreshStalePlugins): this
// pass walks the boot's own reading, where the round still stands, and the refresh pass reads each
// claim as its machine last published it, which still shows the round until the machine has
// decided this end, so either pass can find the round standing.
//
// A retired claim is posted nothing it needs: its round went with it (supervise's retire calls
// clearUpdate), and the end is ignored in that state anyway. A worker that answers such a round
// after this boot — a turn that was in flight when the daemon restarted — is refused as
// supervise's podUpdateSignalled already refuses an answer for a round its claim is not in:
// nothing is recorded, and the claim is neither failed nor retired for it.
//
// One line is written for the pass, with the number of claims it found, because that number is
// what an operator reads this boot's inheritance by; a daemon that finds none writes nothing,
// which is every boot after the release that deleted the round.
func (s *supervision) endPluginRounds(claims []supervise.Claim) {
	found := 0
	for _, c := range claims {
		if !c.InPluginRound() {
			continue
		}
		found++
		s.supervisor.post(c.Token, supervise.PodUpdateEnded{Claim: c.Token, Round: c.UpdateRound})
	}
	if found > 0 {
		s.log.Info("supervise: an earlier daemon left these claims in a plugin update round; this boot takes each of them out of it",
			"claims", found)
	}
}

// refreshStalePlugins posts StalePlugin to each live claim whose recorded plugin contract is not
// this daemon's (staleForTheLane) and which the lane relaunches without a task
// (supervise.RelaunchesWithoutATask): the project controller, and a claim in a turn that began
// before this daemon process started (plan.started) or carries a confirmed task, whose machine
// holds the relaunch for that turn's end. No idle or ready claim is posted: each moves to the
// current plugin when the daemon next hands it a task, which relaunches it and reaches the new
// process behind the relaunch's record (supervise's sendPending, StaleTask). A turn a message or
// a catch-up starts after the start is not posted either, so it runs on the old plugin. Trigger
// says which pass is posting: "boot", once over the restored claims before any of them is
// relaunched (relaunchUnfinished runs after this); "sweep", at every orphan sweep's own cadence,
// so a relaunch a refusal left undone is retried without waiting for the next restart.
// refreshPlugin's own re-check makes a re-post for a claim a prior attempt already moved on a
// no-op, and decides a claim whose turn ended before the post reached it as that turn's end
// would have.
//
// A claim whose launch installs no plugin is never posted, whatever contract it records
// (noPluginInstall, staleForTheLane): a Claude Code role's plugin under Kubernetes is the worker
// image's own claude-envoy, which no install reaches, so a relaunch would bring the same plugin
// back and the next registration would be charged as the second stale one in a row. A new image
// moves that plugin, which the pod its issue gets after its idle release carries; until then the
// claim is served on the contract it speaks. Which update rounds pass a claim over is
// staleForTheLane's too: a pod round does, a plugin round an earlier daemon left does not.
//
// A daemon that cannot relaunch onto a plugin (PluginRelaunchable false: Kubernetes with no
// plugin pair known) posts nothing; it logs one Error line per stale claim at boot only, idle
// claims included, since a sweep's finding would only repeat a line the boot already wrote.
//
// A claim whose machine already holds a waiting wake is passed over, read from the views the
// machines last published (parkedWakes): refreshPlugin decides such a claim nothing, and its wake
// is a launch of that same claim, which brings its process up on this daemon's plugin by itself.
//
// Every term is read of each claim as its machine last published it (supervise.Machine.Published),
// not as claims holds it: claims says which claims to walk. A sweep reads them before its orphan
// reconciliation, so by the time this pass walks them a claim can have been suspended, had its
// relaunch start, started or ended a turn, or registered this daemon's contract.
//
// A failed plan read establishes no relaunch to post. Each read is bounded on its own, and a
// failure under a live pass is logged for the next sweep. A stop says nothing of the store, so
// it ends the pass without that warning.
func (s *supervision) refreshStalePlugins(ctx context.Context, claims []supervise.Claim, trigger string) {
	noInstall := func(ctx context.Context, c supervise.Claim) (bool, error) {
		read, end := context.WithTimeout(ctx, stalePluginReadBound())
		defer end()
		return noPluginInstall(read, s.cfg, s.backends, c)
	}
	parked := s.parkedWakes()
	left := 0
	for i, c := range claims {
		if ctx.Err() != nil {
			left = len(claims) - i
			break
		}
		if m, supervised := s.supervisor.Machine(c.Token); supervised {
			c = m.Published()
		}
		// A relaunchable daemon posts neither a parked claim nor one waiting for its next task, so
		// neither should cost a plan read. A daemon that relaunches onto no plugin still reads every
		// claim, so its boot line names idle claims too and a failed read is visible.
		if s.plan.pluginRelaunchable && (parked[c.Token] || !supervise.RelaunchesWithoutATask(c, s.plan.started)) {
			continue
		}
		stale, err := staleForTheLane(ctx, c, noInstall)
		if err != nil {
			if ctx.Err() != nil {
				left = len(claims) - i
				break
			}
			s.log.Warn("supervise: the stale-plugin pass could not read whether this claim's launch installs a plugin, so it decides nothing for the claim; the next sweep reads it again",
				"claim", c.Token, "trigger", trigger, "pluginContract", c.PluginContract, "daemonApiVersion", api.DaemonAPIVersion(), "error", err)
			continue
		}
		if !stale {
			continue
		}
		if !s.plan.pluginRelaunchable {
			if trigger == "boot" {
				s.log.Error(supervise.NoPluginSourceMessage,
					"claim", c.Token, "incarnation", c.Locator.Incarnation, "pluginContract", c.PluginContract, "daemonApiVersion", api.DaemonAPIVersion())
			}
			continue
		}
		s.supervisor.post(c.Token, supervise.StalePlugin{Claim: c.Token, Trigger: trigger})
	}
	// A pass whose own bound ended (bootStalePlugins) says how many claims it left unread; a pass
	// the daemon's stop ended says nothing, since no sweep follows a stop.
	if left > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		s.log.Warn("supervise: the stale-plugin pass's bound ended before it read every claim; the next sweep reads the rest",
			"claims", left, "trigger", trigger)
	}
}

// staleForTheLane is the stale-plugin lane's own stale claim, in the five terms its two readers
// read alike: a recorded session, a process that holds a capability, a recorded plugin contract
// that is not this daemon's, no pod update round, and a launch that installs a plugin at all.
// The readers are the pass that posts the lane's relaunches (refreshStalePlugins) and the count
// of what the lane still has to do (claimsToRefresh), and they are one predicate because a term
// added to one of them alone makes the count name work the lane never does or hide work it will
// — which is the one thing the count exists not to do.
//
// A claim in a pod round is out of the set, whatever contract it records (InPodRound). That
// round is carrying it, and the process is replaced when the round ends (reconcilePodUpdates),
// so a StalePlugin post would relaunch mid-turn a claim the round is waiting on and take the
// pod's replacement its answer; the count says the same, because a claim the pass will not
// post is not work the lane has left.
//
// A claim in a plugin round is in the set, and the term is by round kind for that reason. The
// boot's own de-round pass has posted such a claim its end a moment before the refresh pass
// runs (endPluginRounds), and one machine's inbox is FIFO, so that end is decided ahead of the
// post and the machine sees a claim in no round at all. What that pass reads is each claim as its
// machine last published it, which still shows the round until the machine has decided that end,
// and the count reads the claims the store holds, where the round stands until that end's own
// write. So a term of "in any round" would pass over exactly the claims the de-round pass has just
// freed and leave each of them a sweep — a whole minute — behind
// the rest of the fleet, and would have the count hide that work at the one moment it exists to
// be read: a boot over a fleet an earlier daemon left mid-round. A claim whose plugin round is
// somehow still standing when its machine takes the post is decided nothing wrong by it either:
// refreshPlugin relaunches it, and no plugin round holds a relaunch back, since the ask that did
// was deleted with the round. A claim that left its round at a registration speaking this
// daemon's contract (supervise's endCurrentPluginRound) is no longer stale at all, and the
// contract term above passes over it.
//
// noPluginInstall nil is every launch installing a plugin, which only a source a test builds by
// hand holds: serve gives the state's source the rule over this deployment's configuration and
// the lane's own pass builds a closure of it at every sweep, so no daemon reads this term as
// nil, a tmux daemon included (noPluginInstall, serve, refreshStalePlugins). The install term is
// read last, under ctx, once the cheap terms find c stale: it can read the plan of c's issue.
//
// A read of whether c's launch installs a plugin that fails is the error, and the claim is then
// neither in the set nor out of it: each reader decides nothing of it and says why, the pass in a
// line of its own and the count by ending the state's read with the error.
func staleForTheLane(ctx context.Context, c supervise.Claim, noPluginInstall func(context.Context, supervise.Claim) (bool, error)) (bool, error) {
	if c.Session == "" || c.PluginContract == api.DaemonAPIVersion() || !supervise.HoldsCapability(c.State) || c.InPodRound() {
		return false, nil
	}
	return supervise.InstallsPlugin(ctx, c, noPluginInstall)
}

// claimsToRefresh is how many of claims the stale-plugin lane still has to relaunch onto this
// daemon's plugin, for a daemon process that began at started (plan.started), which the state
// serves as `claimsToRefresh` (api.State.ClaimsToRefresh, contract 73): the claims the lane's own
// pass posts, a stale claim (staleForTheLane) the lane relaunches without a task
// (supervise.RelaunchesWithoutATask). Those are the project controller, and a claim in a turn that
// began before started or carries a confirmed task, whose relaunch is raised at that turn's end.
// An idle or ready stale claim is not counted: the lane has no relaunch of it left to do, since it
// moves to the current plugin when the daemon next hands it a task (supervise's sendPending,
// StaleTask). The count is what `wakesWaiting` alone cannot say: a stale claim whose relaunch waits
// for its turn's end holds no wake there, and neither does one whose relaunch a refusal left to
// the next sweep.
//
// The claims are the ones the state source reads from the store, not the machines' published
// views the pass reads. A compaction closes its turn's dates in its own write, so a stored claim
// in a compaction reads as in no turn here as it does to the pass.
//
// Whether this daemon can relaunch onto a plugin at all is deliberately not a term of it
// (plan.pluginRelaunchable). On a daemon that cannot, the pass posts nothing and writes one
// Error line per stale claim at boot, and this count is what that gap costs, standing at the
// claims the lane cannot act on beside those lines. A count zeroed there would read as a lane
// with nothing left, which is the one thing such a daemon is not.
//
// A claim whose read of the plan fails is the error, and no count: State runs inside its
// snapshot's transaction, which a failure of the server has already ended, so the read ends there
// with the error that ended it rather than at the next read of the snapshot, which would fail on
// the aborted transaction and hide the cause.
func claimsToRefresh(ctx context.Context, claims []supervise.Claim, noPluginInstall func(context.Context, supervise.Claim) (bool, error), started time.Time) (int, error) {
	left := 0
	for _, c := range claims {
		if !supervise.RelaunchesWithoutATask(c, started) {
			continue
		}
		stale, err := staleForTheLane(ctx, c, noPluginInstall)
		if err != nil {
			return 0, err
		}
		if stale {
			left++
		}
	}
	return left, nil
}

// parkedWakes is every claim of this daemon whose machine holds a waiting wake of any kind, read
// from the views the machines last published (waitingWakes). Every kind is in the set, not the
// lane's own: what the refresh pass reads it for is whether the machine would decide this claim
// anything, and refreshPlugin decides a claim that holds a wake of any kind nothing at all.
//
// The reading lags a decision in flight in both directions (Machine.WaitingWake): a claim whose
// wake was parked a moment ago can be missing from it, and one whose wake has just run can still
// be in it. The first is a post the machine decides nothing for; the second is a claim the pass
// leaves to the next sweep, a minute later.
func (s *supervision) parkedWakes() map[claim.Token]bool {
	parked := map[claim.Token]bool{}
	for _, wake := range s.waitingWakes() {
		parked[wake.Claim] = true
	}
	return parked
}

// reconcileBootOrphans retries only the boot reconciliation, boundedly. A listing error does not
// prove an unrecorded launch's pane is gone, so callers must not launch the claim again until this
// returns true. Each attempt reads the claims as they are now: a later retry must know the claims
// suspended or retired since boot as they are, not as the boot read them. It reads the live claims
// alone (store.LiveClaims): the runtime is told of every claim that is not retired (knownClaims).
func (s *supervision) reconcileBootOrphans(ctx context.Context) bool {
	for attempt := 1; attempt <= bootOrphanReconcileAttempts; attempt++ {
		claims, err := s.supervisor.LiveClaims(ctx)
		if err == nil {
			err = s.runtime.ReconcileOrphans(ctx, knownClaims(claims), 0)
		}
		if err == nil {
			return true
		}
		if attempt == bootOrphanReconcileAttempts {
			s.log.Warn("reconcile orphans at boot left panes uncertain", "attempts", attempt, "error", err)
			return false
		}
		if ctx.Err() != nil {
			return false
		}
		s.log.Warn("reconcile orphans at boot failed; retrying", "attempt", attempt, "error", err)
		timer := time.NewTimer(bootOrphanReconcileRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
	return false
}

// reconcileOrphans ends, every sweep interval, whatever the runtime holds that belongs to none of
// the claims the daemon has not retired, once it has idled past the grace, releases each hold a
// pod replacement put on a claim's process whose act the runtime reads as not made
// (reconcilePodReplacementHolds), re-posts StalePlugin to every stale claim the lane relaunches
// without a task (refreshStalePlugins) — the retry a relaunch the boot pass could not complete
// needs — carries every update round a step (reconcilePodUpdates), ends the turn of every claim
// whose agent has stopped stepping (backstopStalledTurns), and tells the workflow of every phase
// worker that nothing will prompt (tellSilentPhaseWorkers). All five ride the sweep because it is
// the one periodic pass that already reads the claims, rather than running a timer of their own;
// its minute is far below the smallest backstop bound a configuration can hold, and far below the
// floor under `worker_silence_minutes`. Every one of them takes the one list sweepClaims reads.
func (s *supervision) reconcileOrphans(ctx context.Context) {
	ticker := time.NewTicker(s.plan.orphanSweep)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		claims, err := s.sweepClaims(ctx)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("reconcile orphans: read the claims", "error", err)
			}
			continue
		}
		if err := s.runtime.ReconcileOrphans(ctx, knownClaims(claims), orphanGrace); err != nil && ctx.Err() == nil {
			s.log.Error("reconcile orphans", "error", err)
		}
		s.reconcilePodReplacementHolds(ctx, claims)
		s.refreshStalePlugins(ctx, claims, "sweep")
		s.reconcilePodUpdates(ctx, claims)
		s.backstopStalledTurns(ctx, claims)
		s.tellSilentPhaseWorkers(ctx, claims)
	}
}

// sweepClaims is the minute sweep's list of claims, which every consumer of the sweep takes: every
// claim live at the read, through claims_live (store.LiveClaims), and a retired entry for each
// machine the supervisor holds when that read returns whose token the read lacks, carrying the
// identity its machine publishes (project, tree, issue, role, generation) and no step and no
// activity of its own, all in token byte order.
//
// A token the read lacks was retired at the read, or made after it, so a claim made during the
// read can appear a sweep early, as a retired entry. The orphan reconciliation knows every claim
// that is not retired (knownClaims), the plugin refresh and the replacement recovery judge each
// token by its machine as it stands when they run (refreshStalePlugins, finishReplacements), the
// hold recovery reads each entry's hold and, where it differs, the hold its token's machine
// publishes when it runs (reconcilePodReplacementHolds), so a machine-only entry, which carries
// none, is judged by its machine, and the stall backstop and the silence pass judge each claim by
// its listed state, so they pass a machine-only entry over as they pass over a retired claim. A
// claim retired at the read and retried during the reconciliation is refreshed in that same
// sweep: the list names its token, and the refresh judges it by its machine.
func (s *supervision) sweepClaims(ctx context.Context) ([]supervise.Claim, error) {
	live, err := s.supervisor.LiveClaims(ctx)
	if err != nil {
		return nil, err
	}
	machines := s.supervisor.supervised()
	listed := make(map[claim.Token]struct{}, len(live)+len(machines))
	for _, c := range live {
		listed[c.Token] = struct{}{}
	}
	// The read lacks at least the machines past its own count, so the list grows by that many
	// entries at once.
	claims := slices.Grow(live, max(0, len(machines)-len(live)))
	for _, m := range machines {
		published := m.Published()
		if _, held := listed[published.Token]; held {
			continue
		}
		listed[published.Token] = struct{}{}
		claims = append(claims, supervise.Claim{
			Token: published.Token, Project: published.Project, Tree: published.Tree, Issue: published.Issue,
			Role: published.Role, Generation: published.Generation, State: supervise.StateRetired,
		})
	}
	slices.SortFunc(claims, func(a, b supervise.Claim) int { return strings.Compare(string(a.Token), string(b.Token)) })
	return claims, nil
}

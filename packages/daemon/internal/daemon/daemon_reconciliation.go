package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// waitingWakes is every wake this daemon's machines hold, as each machine last published itself
// (source.wakes): the published view rather than the claim, so the read never waits on a decision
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
// or ends a plugin round at all (walkPodUpdates reads pod rounds). So the boot ends them,
// once, over the claims it read from the store.
//
// The end takes the claim out of the round whole: the ask the round left unread goes, every
// round field goes, the claim is written, and the task the round was holding back is sent
// (supervise's endPodUpdate, leaveRound). A claim with no agent is sent nothing by that last
// step and needs nothing more — sendPending hands nothing to a claim that is not ready or idle
// — so the queued and the failed claims of a round are served by this same post.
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
// A queued claim is posted nothing it needs: its round went with the end of its session
// (supervise's letGo calls clearUpdate), and the end is ignored in that state anyway. A worker that answers such a round
// after this boot — a turn that was in flight when the daemon restarted — is refused as
// supervise's podUpdateSignalled already refuses an answer for a round its claim is not in:
// nothing is recorded, and the claim does not fail for it.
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

// refreshStalePlugins posts only for an adopted stale claim that holds work.
//
// Use the machine's published claim because its state may have changed during the sweep.
// Without replacement plugins, the boot still reports stale claims it cannot move, and so it
// does for a claim whose relaunch onto this daemon's plugin already ran for its work and came up
// below it (supervise.Claim.PluginRelaunchSpent): R43 restarts a session once with the work.
// A failed install read decides nothing; the next sweep reads it again.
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
		if parked[c.Token] || !c.PluginRefreshWanted() {
			continue
		}
		stale, err := staleForTheLane(ctx, c, noInstall)
		if err != nil {
			if ctx.Err() != nil {
				left = len(claims) - i
				break
			}
			s.log.Warn("supervise: the plugin refresh could not read which plugin this claim can install",
				"claim", c.Token, "trigger", trigger, "registered", c.PluginContract, "required", c.PluginContractFloor(), "error", err)
			continue
		}
		if !stale {
			continue
		}
		if !s.plan.pluginRelaunchable || api.DaemonAPIVersion() < c.PluginContractFloor() || c.PluginRelaunchSpent(api.DaemonAPIVersion()) {
			if trigger == "boot" {
				s.log.Error("supervise: the daemon cannot install a plugin that meets the claim's work",
					"claim", c.Token, "registered", c.PluginContract, "required", c.PluginContractFloor())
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

// Both the sweep and its count exclude a process already covered by a pod
// replacement, and read installation capability only for below-floor work.
func staleForTheLane(ctx context.Context, c supervise.Claim, noPluginInstall func(context.Context, supervise.Claim) (bool, error)) (bool, error) {
	if c.Session == "" || !c.PluginRefreshWanted() || c.InPodRound() {
		return false, nil
	}
	return supervise.InstallsPlugin(ctx, c, noPluginInstall)
}

// claimsToRefresh counts ready stale claims that hold work, including work not
// yet in the wake queue and work a degraded daemon cannot start.
//
// A claim whose read of the plan fails is the error, and no count: State runs inside its
// snapshot's transaction, which a failure of the server has already ended, so the read ends there
// with the error that ended it rather than at the next read of the snapshot, which would fail on
// the aborted transaction and hide the cause.
func claimsToRefresh(ctx context.Context, claims []supervise.Claim, noPluginInstall func(context.Context, supervise.Claim) (bool, error)) (int, error) {
	left := 0
	for _, c := range claims {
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

// parkedWakes uses the machine views so the pass need not wait on in-flight decisions.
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
// whose session ended since boot as they are, not as the boot read them. It reads the live claims
// alone (store.LiveClaims): the runtime is told of every live claim (knownClaims).
func (s *supervision) reconcileBootOrphans(ctx context.Context) bool {
	for attempt := 1; attempt <= bootOrphanReconcileAttempts; attempt++ {
		claims, err := s.supervisor.LiveClaims(ctx)
		if err == nil {
			err = s.runtime.ReconcileOrphans(ctx, knownClaims(claims, nil), 0)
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

// reconcileOrphans starts a pass each sweep interval when the preceding pass has finished.
// It ends whatever the runtime holds that belongs to none of the daemon's live claims, once it
// has idled past the grace, sweeps the repository caches where the runtime keeps them
// (sweepRepositoryCaches), releases each hold a pod replacement put on a claim's process whose
// act the runtime reads as not made (reconcilePodReplacementHolds), re-posts StalePlugin to every
// stale claim the lane relaunches without a task (refreshStalePlugins), backstops stalled turns
// and tells the workflow of every phase worker that nothing will prompt (tellSilentPhaseWorkers),
// over the one list of claims sweepClaims reads. The silence pass rides the sweep because it is
// the one periodic pass that already reads the claims, and its minute is far below the floor
// under `worker_silence_minutes`. A slow step drops ticker opportunities rather than overlapping
// passes. Pod-update asks and decisions have their own scheduler (schedulePodUpdates), so none
// waits for this pass or its runtime calls.
func (s *supervision) reconcileOrphans(ctx context.Context) {
	ticker := time.NewTicker(s.plan.orphanSweep)
	defer ticker.Stop()
	if caches, ok := s.runtime.(runtime.RepositoryCacheSweeper); ok {
		// A release waits for cache creation that has already begun, including this first pass.
		s.plan.release.sweep(func() { s.sweepRepositoryCaches(ctx, caches) })
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if !s.sweepOnce(ctx) {
			return
		}
	}
}

// sweepOnce is one pass of the sweep (reconcileOrphans), and false once ctx has ended in it. While
// the project release holds every start, the pass skips each act of it that makes a pod or starts
// a role, or writes a record of a pod replacement: orphan reconciliation, the repository cache
// pass, pod replacement hold recovery and stale-plugin refresh. It reads the mark and runs those
// acts holding the mark's sweep turn (projectRelease.sweep), which the release takes once it has
// set the mark (projectRelease.awaitSweep), so the release waits for a pass in flight that read
// the mark clear, and records, reads, asks and deletes nothing until that pass has ended those
// acts. Pod-update rounds run in their own scheduler (schedulePodUpdates), whose passes read the
// mark under the walk's turn and do nothing while it holds, and the release waits for that
// scheduler's pass in flight and each replacement or finish it left running too
// (supervision.awaitPodUpdates), since the runtime's refusal (runtime.ErrProjectReleased) reaches
// only a call that starts after the mark. A release whose request ends while it waits clears the
// mark and records nothing, and every pass after runs those acts again.
// The stall backstop and the silence report run outside that turn, and still run while the mark
// holds: neither makes a pod itself, and what each starts is held where it starts — the launch
// check refuses the backstop's relaunch, and the outbox holds the starts the silence report's
// facts queue. The pass's one completed line times each step; a step the mark skipped times zero.
func (s *supervision) sweepOnce(ctx context.Context) bool {
	started := time.Now()
	claims, unread, err := s.sweepClaims(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("reconcile orphans: read the claims", "error", err)
		}
		return true
	}
	claimsSeconds := time.Since(started).Seconds()
	var orphans, repositoryCaches, holds, plugins float64
	s.plan.release.sweep(func() {
		step := time.Now()
		if err := s.runtime.ReconcileOrphans(ctx, knownClaims(claims, unread), orphanGrace); err != nil && ctx.Err() == nil {
			s.log.Error("reconcile orphans", "error", err)
		}
		orphans = time.Since(step).Seconds()
		step = time.Now()
		if caches, hasCaches := s.runtime.(runtime.RepositoryCacheSweeper); hasCaches {
			s.sweepRepositoryCaches(ctx, caches)
		}
		repositoryCaches = time.Since(step).Seconds()
		step = time.Now()
		s.reconcilePodReplacementHolds(ctx, claims)
		holds = time.Since(step).Seconds()
		step = time.Now()
		s.refreshStalePlugins(ctx, claims, "sweep")
		plugins = time.Since(step).Seconds()
	})
	step := time.Now()
	s.backstopStalledTurns(ctx, claims)
	backstop := time.Since(step).Seconds()
	step = time.Now()
	s.tellSilentPhaseWorkers(ctx, claims)
	if ctx.Err() != nil {
		return false
	}
	completed := time.Now()
	s.log.Info("supervise: orphan sweep completed",
		"startedAt", started.UTC(), "completedAt", completed.UTC(), "seconds", completed.Sub(started).Seconds(),
		"claimsSeconds", claimsSeconds, "orphansSeconds", orphans, "repositoryCachesSeconds", repositoryCaches,
		"replacementHoldsSeconds", holds, "pluginRefreshSeconds", plugins, "backstopSeconds", backstop,
		"silentWorkersSeconds", completed.Sub(step).Seconds())
	return true
}

// The pass shares the orphan sweep's interval, so a cache cannot indefinitely hold up
// the other work in that sweep. Shutdown is not a failure.
func (s *supervision) sweepRepositoryCaches(ctx context.Context, caches runtime.RepositoryCacheSweeper) {
	pass, cancel := context.WithTimeout(ctx, s.plan.orphanSweep)
	defer cancel()
	if err := caches.SweepRepositoryCaches(pass); err != nil && ctx.Err() == nil {
		s.log.Error("reconcile orphans: the repository cache pass ran out of its bound",
			"bound", s.plan.orphanSweep, "error", err)
	}
}

// sweepClaims is the list of claims that the orphan sweep (reconcileOrphans) and the pod-update
// scheduler (schedulePodUpdates) each read once a pass, and that every consumer of either takes: every
// claim live at the read, through claims_live (store.LiveClaims), and a queued entry for each
// machine the supervisor holds when that read returns whose token the read lacks, carrying the
// identity its machine publishes (project, tree, issue, role, generation) and no step and no
// activity of its own, all in token byte order; and the tokens of those machine-only entries
// (unread).
//
// A token the read lacks is over at the read (a queued claim of an issue that left the workflow for
// good, whose machine the supervisor still holds), or was made after it, so a claim made during the
// read can appear a sweep early, as a queued entry with no process. The orphan reconciliation is
// told of the read's claims alone (knownClaims), as it was told of every claim that was not retired
// before the claim words, when each machine-only entry was listed retired: an over claim's resources
// go, and a claim made during the read is known from the next sweep on, inside the reconciliation's
// grace. The plugin refresh and the replacement recovery judge each token by its machine as it
// stands when they run (refreshStalePlugins, finishStanding), the hold recovery reads each
// entry's hold and, where it differs, the hold its token's machine publishes when it runs
// (reconcilePodReplacementHolds), so a machine-only entry, which carries none, is judged by its
// machine, and the stall backstop and the silence pass judge each claim by its listed state, so
// they pass a machine-only entry over as they pass over any claim that runs nothing.
func (s *supervision) sweepClaims(ctx context.Context) ([]supervise.Claim, map[claim.Token]bool, error) {
	live, err := s.supervisor.LiveClaims(ctx)
	if err != nil {
		return nil, nil, err
	}
	machines := s.supervisor.supervised()
	listed := make(map[claim.Token]struct{}, len(live)+len(machines))
	for _, c := range live {
		listed[c.Token] = struct{}{}
	}
	unread := map[claim.Token]bool{}
	// The read lacks at least the machines past its own count, so the list grows by that many
	// entries at once.
	claims := slices.Grow(live, max(0, len(machines)-len(live)))
	for _, m := range machines {
		published := m.Published()
		if _, held := listed[published.Token]; held {
			continue
		}
		listed[published.Token] = struct{}{}
		unread[published.Token] = true
		claims = append(claims, supervise.Claim{
			Token: published.Token, Project: published.Project, Tree: published.Tree, Issue: published.Issue,
			Role: published.Role, Generation: published.Generation, State: supervise.StateQueued,
		})
	}
	slices.SortFunc(claims, func(a, b supervise.Claim) int { return strings.Compare(string(a.Token), string(b.Token)) })
	return claims, unread, nil
}

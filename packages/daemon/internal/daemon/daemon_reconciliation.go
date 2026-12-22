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

// refreshStalePlugins posts StalePlugin to every live claim whose recorded plugin contract is not
// this daemon's — an earlier daemon's, or none at all, at the first boot on this release, or one a
// prior relaunch attempt the tree lifecycle or the store refused left stale (launch returns such a
// refusal before the claim's state, locator, or contract change). Trigger says which pass is
// posting: "boot", once over the restored claims before any of them is relaunched
// (relaunchUnfinished runs after this); "sweep", at every orphan sweep's own cadence, over the
// claims it already reads each tick, so a relaunch the boot pass could not complete is retried
// without waiting for the next restart. refreshPlugin's own re-check makes a re-post for a claim a
// prior attempt already moved on — relaunched, or registered current — a no-op. A claim still
// launching is left to its own registration, which decides the comparison the moment it arrives,
// so only the four states whose process has registered are read.
//
// A claim whose launch installs no plugin is never posted, whatever contract it records and
// round or no round (noPluginInstall). A relaunch is the lane's whole act, and for such a claim
// the relaunch cannot work: a Claude Code role's plugin under Kubernetes is the worker image's
// own claude-envoy, which no install reaches, so the launch keeps the pod the claim already runs
// in, the process comes back on that same plugin, registers the same contract again, and the next
// registration is the second relaunch in a row — which staleRegistration would charge, until the
// launch budget fails the claim. The contract decides nothing: a claim at this release's own
// contract is as unreachable by an install as one below it, and the next bump would walk exactly
// that claim to failed. Nothing here can move such a worker's plugin; a new image can, which the
// pod its issue gets after its idle release carries: a pod on an older image opens no update round
// and keeps working. So it is left running, and where a round over its pod
// does open, for drift that breaks the pod, it is asked that round like any other worker, on its
// role's own Envoy topic (supervision.openPodUpdate). staleRegistration
// accepts such a registration and charges it nothing, for the same reason
// (supervise.Deps.NoPluginInstall).
//
// A claim in a pod round is passed over and a claim in a plugin round is not. That term is the
// lane's own rather than this pass's: staleForTheLane holds it and says what each kind of round
// reads as and why, because the count of what the lane has left must name the claims this pass
// posts and no others (claimsToRefresh).
//
// A daemon that cannot relaunch onto a plugin (PluginRelaunchable false: Kubernetes with no
// plugin pair known) posts nothing; it logs one Error line per stale claim at boot only — a sweep's
// finding would only repeat a line the boot already wrote, since nothing relaunchable has changed
// in between.
//
// Every claim it does post takes a credit of the refresh gate but the two named below, and a
// claim the gate refuses is not posted at all (supervise.RefreshGate).
// That is what holds the lane to one minute of the daemon's wake pacing: the gate grants K
// credits, K the rate, and the next sweep — a minute later, by which time this sweep's
// admissions have had their turns — posts the next K. Nothing of the refresh is lost by a
// refusal, since this pass re-reads every stale claim at every sweep, which is why the refused
// claim is passed over in silence rather than remembered anywhere. The admission is taken
// before the post, never after the machine has decided, so a refresh in flight is counted: the
// gate counts every credit it has granted and not had back (supervise.RefreshGate, its rule of
// return). The pass gives back the credit of a post the supervisor drops, because no machine ever
// decides that post (supervisor.post). Before any of this the gate is corrected: it takes back
// each credit, granted before its previous correction, that the machine holding it no longer
// holds for a launch of the lane still owed on it, which is the backstop for a credit lost to a
// path that gives none back, and then sets its count from the refresh wakes the machines' views
// show waiting — the lane's own kind, the one kind only this lane parks
// (supervise.WakePluginRefresh, parkedWakes) — or leaves it at the credits out, whichever is
// more. Every such wake holds a credit, so the reading is above the credits out only by the lag
// of a view a machine has not stored yet. The boot pass corrects an empty gate, which is what a
// restart leaves: no machine of this daemon holds a wake yet, so the reading is zero and the
// fleet's refresh starts with every credit free (supervise.RefreshGate.Correct).
//
// A claim whose machine already holds a waiting wake is passed over before the gate is asked at
// all, read from the same snapshot the correction counts (parkedWakes). The machine decides such
// a claim nothing — refreshPlugin returns over a claim that already holds a wake of any kind, and
// gives back whatever credit the post carried — so asking for one here would spend an admission
// on a claim that raises no relaunch, and spend it for most of the pass, since the machine's
// release lands only when its own goroutine decides the post. At a fleet's worth of stale claims that is
// the lane admitting the K claims it already has waiting and none of the ones it has not, which
// is the drain this change exists to shorten standing still for a sweep.
//
// A claim in a turn is posted with no credit at all, for that same reason read at the other
// end: its relaunch takes no wake now. The machine holds it for the turn's end
// (holdStaleRelaunch), and the relaunch that end runs asks the gate for a credit of its own
// (supervise's refreshPlugin), which is the design requirement R2 states — "A claim in a turn
// takes no admission; its turn's end asks the gate, so it is relaunched then if a credit is
// free and at the next sweep otherwise" (afterTurn).
// Admitted here instead, such a claim would spend one of the K on a relaunch that raises no
// wake, and spend it until the machine's release landed, which is after this pass has walked
// every claim; and a turn is minutes while the sweep is one, so the same claim would spend one
// at every tick of its turn. The tail is where that bites hardest: a refreshed idle claim
// leaves the stale set while a working one stays in it, so the set grows richer in claims in a
// turn as the wave drains, and the last idle stragglers would wait sweeps behind credits that
// raised nothing.
//
// Every term of the lane is read of each claim as its machine last published it
// (supervise.Machine.Published), not as claims holds it: claims says which claims to walk. A
// sweep reads them before its orphan reconciliation, which under Kubernetes lists every Sandbox,
// so by the time this pass walks them a claim can have been suspended, failed or retired, had its
// relaunch start, started a turn, or registered this daemon's contract. A credit posted to such a
// claim comes back only as its machine decides the post, which a machine deciding something else
// first holds until that decision ends — a relaunch waits minutes for its pod — and until then the
// gate counts it out and this pass refuses every claim after it: the lane spends the credit on
// nothing for a sweep or more. The published claim is the one the machine
// decides the post against unless a decision lands in between, so what is left of that window is
// one decision long rather than a reconciliation long.
//
// The skip of a claim in a turn is as imperfect as the parked skip above, and costs what that one
// costs. The machine decides the post as the claim stands when the post reaches it: a claim read
// idle can have started a turn by then, and one read working can have ended it. The first is
// posted a credit the machine gives straight back (refreshPlugin, endRefreshLane) and is
// relaunched at that turn's end or at a later sweep; the second is posted none, and its machine
// asks the gate for a credit of its own as it decides the post (refreshPlugin's guard), so it is
// relaunched then if a credit is free and at the next sweep otherwise.
//
// One line is written for the refusals of a pass, naming how many claims are left for a later
// sweep, rather than one per claim: a boot over a fleet of several hundred refuses hundreds at
// every tick of the sweep, and a line each would bury the log the operator reads the wave from.
// A claim in a turn is in none of that count: nothing refused it, and it is left to no later
// sweep of this pass but to the end of its own turn.
//
// A claim whose read of whether its launch installs a plugin fails is decided nothing by this
// pass: no relaunch is posted and no line says it is stale, since nothing established either.
// One Warn line names the claim and the read's error, and the next sweep reads it again. Each
// read is bounded on its own (stalePluginReadBound), whatever the pass's context allows. A read
// that fails because ctx ended, the daemon stopping, says nothing of the store: the pass writes
// no line for it and ends there, since no sweep follows a stop.
//
// The project controller's claim is posted whatever the gate holds, and takes no credit: its
// relaunch is exempt from the pacing altogether (supervise's reserveWake, claim.IsController), so
// it holds none of what the gate counts, and it is the one session an operator's own reading of a
// running wave relies on. It is posted mid-turn as well, since its turn is never waited out
// (refreshPlugin).
//
// A claim the replacement hold holds is posted with no credit too (supervise.ReplacementHold, read
// once over the published claim with the store row's report merged in where the two are at the
// same launch, withRowActivity): a claim in a turn, whose relaunch takes no wake until that turn's
// end, where it asks the gate itself, and a claim whose process's report holds its refresh — a
// report that names work of the process's own running, no report since its last turn began, or
// none at all. Its machine reads the report again from the store and holds the refresh, so a
// credit taken for it would be one of the K spent on a claim that raises nothing, while a settled
// claim behind it waits a sweep. The pass reads the report for its pacing alone: the machine
// decides from its own read.
//
// A pass that posts at least one claim writes one line naming its trigger and how many claims it
// posted, with a credit and with none: the operator's sign that the lane still has claims, held
// ones among them, and a reader's sign that a sweep ran.
func (s *supervision) refreshStalePlugins(ctx context.Context, claims []supervise.Claim, trigger string) {
	parked, refreshes := s.parkedWakes()
	s.refreshGate.Correct(refreshes)
	refused, posted, credited := 0, 0, 0
	left := 0
	for i, row := range claims {
		if ctx.Err() != nil {
			left = len(claims) - i
			break
		}
		c := row
		if m, supervised := s.supervisor.Machine(row.Token); supervised {
			c = withRowActivity(m.Published(), row)
		}
		// A claim a parked wake holds is passed over before its read on a daemon that can relaunch
		// onto a plugin: nothing below posts it. A daemon that can relaunch onto none still reads
		// every claim, and logs a read that fails (TestTheStalePluginPassLogsAFailedReadOnlyWhileTheDaemonRuns).
		if s.plan.pluginRelaunchable && parked[c.Token] {
			continue
		}
		stale, err := s.laneTakes(ctx, c)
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
		// The posts that take no credit, each for the reason above it: the controller's claim,
		// whose relaunch is outside the pacing the gate bounds, and a claim the replacement hold
		// holds, for its turn or for its process's report.
		report := supervise.ActivityReport{At: c.ActivityAt, Background: c.ActivityBackground, Kinds: c.ActivityKinds}
		if claim.IsController(c.Role, c.Issue, c.Tree) || supervise.ReplacementHold(c, report, nil) != supervise.HoldNone {
			if s.supervisor.post(c.Token, supervise.StalePlugin{Claim: c.Token, Trigger: trigger}) {
				posted++
			}
			continue
		}
		credit := s.refreshGate.Admit()
		if credit == nil {
			refused++
			continue
		}
		if s.afterRefreshAdmit != nil {
			s.afterRefreshAdmit(c.Token, credit)
		}
		if !s.supervisor.post(c.Token, supervise.StalePlugin{Claim: c.Token, Trigger: trigger, Credit: credit}) {
			credit.Release()
			continue
		}
		posted++
		credited++
	}
	if refused > 0 {
		s.log.Info("supervise: the stale-plugin refresh gate is full; these claims are left to a later sweep",
			"claims", refused, "trigger", trigger)
	}
	if posted > 0 {
		s.log.Info("daemon: the stale-plugin pass posted its claims",
			"trigger", trigger, "posted", posted, "credited", credited, "uncredited", posted-credited)
	}
	// A pass whose own bound ended (bootStalePlugins) says how many claims it left unread; a pass
	// the daemon's stop ended says nothing, since no sweep follows a stop.
	if left > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		s.log.Warn("supervise: the stale-plugin pass's bound ended before it read every claim; the next sweep reads the rest",
			"claims", left, "trigger", trigger)
	}
}

// raiseStaleRefresh posts token's claim its stale-plugin refresh, with trigger and no credit of the
// refresh gate, where the stale-plugin lane takes the claim by the pass's own rule: the API's
// raise (api.Options.RaiseStaleRefresh), which internal/api's activity route calls with trigger
// `activity` after each settled report of a stale claim, the report that the work its automatic
// refresh waits for has ended (supervise.ReplacementHold).
//
// It reads the claim as its machine last published it (supervise.Machine.Published, which waits
// for no decision) and posts only a claim the pass would post (laneTakes), on a daemon that can
// relaunch onto a plugin at all (plan.pluginRelaunchable). It reads no turn state and no report:
// the machine decides the post as it decides the pass's (refreshPlugin), holding the refresh of a
// claim in a turn for that turn's end (holdStaleRelaunch) and replacing an idle one where nothing
// its process reported runs. The post carries no credit: a report is one claim's, outside the pass
// whose pacing the credits are, and the machine asks the gate itself where it lets the replacement
// through. A claim already holding a wake is posted all the same, and its machine decides the post
// nothing (refreshPlugin).
//
// ctx is the reporting request's own. A read of whether the claim's launch installs a plugin that
// fails decides nothing: nothing is posted, one Warn line names the claim and the read's error
// unless ctx ended, and the lane's next sweep reads the claim again (refreshStalePlugins).
func (s *supervision) raiseStaleRefresh(ctx context.Context, token claim.Token, trigger string) {
	if !s.plan.pluginRelaunchable {
		return
	}
	m, supervised := s.supervisor.Machine(token)
	if !supervised {
		return
	}
	c := m.Published()
	takes, err := s.laneTakes(ctx, c)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("supervise: the stale-plugin raise could not read whether this claim's launch installs a plugin, so it posts nothing; the next sweep reads it again",
				"claim", token, "trigger", trigger, "pluginContract", c.PluginContract, "daemonApiVersion", api.DaemonAPIVersion(), "error", err)
		}
		return
	}
	if !takes {
		return
	}
	s.supervisor.post(token, supervise.StalePlugin{Claim: token, Trigger: trigger})
}

// laneTakes is whether the stale-plugin lane takes c, read through the lane's one predicate over
// this deployment's configuration (staleForTheLane, noPluginInstall): the rule the pass and the
// raise both read (refreshStalePlugins, raiseStaleRefresh), so neither can read it differently
// from the other. Its read of whether c's launch installs a plugin is bounded on its own
// (stalePluginReadBound), whatever ctx allows, and one that fails is the error.
func (s *supervision) laneTakes(ctx context.Context, c supervise.Claim) (bool, error) {
	return staleForTheLane(ctx, c, func(ctx context.Context, c supervise.Claim) (bool, error) {
		read, end := context.WithTimeout(ctx, stalePluginReadBound())
		defer end()
		return noPluginInstall(read, s.cfg, s.backends, c)
	})
}

// staleForTheLane is the stale-plugin lane's own stale claim, in the five terms its three readers
// read alike: a recorded session, a process that holds a capability, a recorded plugin contract
// that is not this daemon's, no pod update round, and a launch that installs a plugin at all.
// The readers are the pass that posts the lane's relaunches (refreshStalePlugins), the raise a
// stale claim's settled report makes (raiseStaleRefresh), and the count of what the lane still has
// to do (claimsToRefresh), and they are one predicate because a term added to one of them alone
// makes the count name work the lane never does or hide work it will — which is the one thing the
// count exists not to do — or has a report relaunch a claim the pass leaves to another replacement.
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
// freed and leave each of them a sweep — a whole minute, and a credit of the gate each — behind
// the rest of the fleet, and would have the count hide that work at the one moment it exists to
// be read: a boot over a fleet an earlier daemon left mid-round. A claim whose plugin round is
// somehow still standing when its machine takes the post is decided nothing wrong by it either:
// refreshPlugin relaunches it, and no plugin round holds a relaunch back, since the ask that did
// was deleted with the round. A claim that left its round at a registration speaking this
// daemon's contract (supervise's endCurrentPluginRound) is no longer stale at all, and the
// contract term above passes over it.
//
// noPluginInstall nil is every launch installing a plugin, which only a source a test builds by
// hand holds: serve gives the state's source the rule over this deployment's configuration, and
// the lane's own pass and its raise read it over the same configuration at every call (laneTakes),
// so no daemon reads this term as nil, a tmux daemon included (noPluginInstall, serve, laneTakes).
// The install term is read last, under ctx, once the cheap terms find c stale: it can read the
// plan of c's issue.
//
// A read of whether c's launch installs a plugin that fails is the error, and the claim is then
// neither in the set nor out of it: each reader decides nothing of it and says why, the pass and
// the raise each in a line of its own and the count by ending the state's read with the error.
func staleForTheLane(ctx context.Context, c supervise.Claim, noPluginInstall func(context.Context, supervise.Claim) (bool, error)) (bool, error) {
	if c.Session == "" || c.PluginContract == api.DaemonAPIVersion() || !supervise.HoldsCapability(c.State) || c.InPodRound() {
		return false, nil
	}
	return supervise.InstallsPlugin(ctx, c, noPluginInstall)
}

// claimsToRefresh is how many of claims the stale-plugin lane still has to relaunch onto this
// daemon's plugin, which the state serves as `claimsToRefresh` (api.State.ClaimsToRefresh,
// contract 73): a reader of a running wave can then tell what the lane has left from what it
// has already admitted into the pacing, which `wakesWaiting` alone cannot say now that the gate
// holds no more than a minute of that pacing at a time.
//
// The set is the one refreshStalePlugins walks, read through that pass's own predicate and the
// whole of it (staleForTheLane), so no claim the pass would post is left out of this count and
// none it passes over is named by it. It is computed here, where the lane's own rule lives,
// rather than in internal/api, which does not own that rule and which cuts the body to its caller
// only after it is built (api's stateFor).
//
// A claim in a turn is counted, for the same reason the pass posts it: the lane has it left to
// refresh, its relaunch is raised at that turn's end (supervise's holdStaleRelaunch, afterTurn),
// and a count that left it out would read as a drained lane over a fleet still working.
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

// parkedWakes is every claim of this daemon whose machine holds a waiting wake of any kind,
// with the refreshes of that same reading counted beside it: the two answers the refresh pass
// needs come from one walk of the published views, so the claims it passes over and the count
// it puts the gate right from are of one instant rather than of two (waitingWakes; the pass
// makes the gate's own correction with this count, supervise.RefreshGate.Correct).
//
// Every kind is in the set, not the lane's own: what the pass reads it for is whether the machine
// would decide this claim anything, and refreshPlugin decides a claim that holds a wake of any
// kind nothing at all. The count beside it is the lane's own kind alone, because those are the
// wakes the gate bounds, and each holds a credit. A launch of the lane that waits outside the
// pacing — held by the pause's gate, parked at its issue pod's start gate, or a retry — is in no
// view as a waiting wake, and the credit it keeps is what the gate counts for it.
//
// The reading is of the views each machine last published, so it lags a decision in flight in both
// directions (Machine.WaitingWake): a claim whose wake was parked a moment ago can be missing from
// it, and one whose wake has just run can still be in it. The first costs nothing here: it is a
// post the machine answers by giving its credit straight back. The second is a claim the pass
// leaves to the next sweep, a minute later, and it can make the count one more than the credits
// out, which admits one fewer until then (supervise.RefreshGate.Correct).
func (s *supervision) parkedWakes() (map[claim.Token]bool, int) {
	parked := map[claim.Token]bool{}
	refreshes := 0
	for _, wake := range s.waitingWakes() {
		parked[wake.Claim] = true
		if wake.Kind == supervise.WakePluginRefresh {
			refreshes++
		}
	}
	return parked, refreshes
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
// needs — tells the owner of each claim whose refresh its machine holds past the limit
// (tellHeldRefreshes), carries every update round a step (reconcilePodUpdates), ends the turn of
// every claim whose agent has stopped stepping (backstopStalledTurns), and tells the workflow of
// every phase worker that nothing will prompt (tellSilentPhaseWorkers). All six ride the sweep
// because it is the one periodic pass that already reads the claims, rather than running a timer
// of their own; its minute is far below the smallest backstop bound a configuration can hold, and
// far below the floor under `worker_silence_minutes`. Every one of them takes the one list
// sweepClaims reads.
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
		s.sweepOnce(ctx)
	}
}

// sweepOnce is one pass of the sweep (reconcileOrphans). While the project release holds every
// start, the pass skips each act of it that makes a pod or starts a role, or writes a record of a
// pod replacement: orphan reconciliation, the repository cache pass, pod replacement hold
// recovery, stale-plugin refresh, and the pod update sweep. The telling of a held stale-plugin
// refresh (tellHeldRefreshes) runs beside that refresh and waits with it, since the release ends
// the held process.
// It reads the mark and runs those acts holding the mark's sweep turn (projectRelease.sweep),
// which the release takes once it has set the mark (projectRelease.awaitSweep), so the release
// waits for a pass in flight that read the mark clear, and records, reads, asks and deletes
// nothing until that pass has ended those acts: a pod update round of it writes no record of a
// replacement after the release's settle read the records of its pod, and ends no round as a
// replacement made over the pod the release deleted. A release whose request ends while it waits
// clears the mark and records nothing, and every pass after runs those acts again. The stall
// backstop and the silence report run outside that turn, and still run while the mark holds:
// neither makes a pod itself, and what each starts is held where it starts — the launch check
// refuses the backstop's relaunch, and the outbox holds the starts the silence report's facts
// queue.
func (s *supervision) sweepOnce(ctx context.Context) {
	claims, err := s.sweepClaims(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("reconcile orphans: read the claims", "error", err)
		}
		return
	}
	s.plan.release.sweep(func() {
		if err := s.runtime.ReconcileOrphans(ctx, knownClaims(claims), orphanGrace); err != nil && ctx.Err() == nil {
			s.log.Error("reconcile orphans", "error", err)
		}
		if caches, hasCaches := s.runtime.(runtime.RepositoryCacheSweeper); hasCaches {
			s.sweepRepositoryCaches(ctx, caches)
		}
		s.reconcilePodReplacementHolds(ctx, claims)
		s.refreshStalePlugins(ctx, claims, "sweep")
		s.tellHeldRefreshes(ctx, claims)
		s.reconcilePodUpdates(ctx, claims)
	})
	s.backstopStalledTurns(ctx, claims)
	s.tellSilentPhaseWorkers(ctx, claims)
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

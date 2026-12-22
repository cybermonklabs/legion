package daemon

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// The boot's relaunch of the launches the previous daemon did not finish: the claims its restore
// restored launching with no process (supervisor.restore), each released to queued once
// the boot's orphan reconciliation proves no predecessor runs, and launched again in the order its
// work was owed — and of the ends that daemon recorded decided, whose relaunches it held in the
// same pacing (supervise.RecordedDeath): a charged death's ahead of them in the pacing's first
// queue, and an end from outside the pod's among them in the second.

// bootRelaunch is one claim launchUnfinished relaunches: its machine, the place taken for it in
// the wake pacing (nil for none yet), and how its release ended.
//
// death is whether the relaunch is of the end the claim's record decided — a death charged, or an
// end from outside the pod charged nothing — rather than of an unfinished launch: such a claim
// records its process, so it has no uncertain launch to release and reads released from the
// start, and generation is the claim's generation its replay names.
type bootRelaunch struct {
	token      claim.Token
	m          *supervise.Machine
	place      *wakepace.Place
	release    releaseOutcome
	death      bool
	generation uint64
}

// releaseOutcome is how the release of one unfinished launch ended (releaseUnfinishedClaim).
type releaseOutcome int

const (
	// releaseSettled is a claim whose unfinished launch ended another way, its old process's
	// hello or a stop, and is not relaunched; and a release the daemon's stop cut short
	// (supervisor.decisionFailed answering false), whose claim is still unfinished for the
	// next boot to take up.
	releaseSettled releaseOutcome = iota
	// releaseQueued is a claim released to queued with no process, relaunched now.
	releaseQueued
	// releaseRefused is a release the store did not take, retried at a later sweep.
	releaseRefused
)

// launchUnfinished starts only claims that remain queued with no locator, each on a goroutine of
// its own, and returns once every one has: one relaunch never waits out another's launch, which
// under a Sandbox can take minutes. A still-live old pane can reconnect while reconciliation was
// uncertain; its hello changes the state before a later retry, and it must never be joined by a
// second pane. waiting is the tokens to check for release. It returns only the tokens whose
// release the store did not take, outside the daemon's stop, for the next orphan sweep to check
// again (relaunchUnfinished). A refused release takes no place: once its machine rebuilds over
// the unfinished launch, it arms its own probe and joins the pacing when that probe retries the
// launch. ctx is the relaunches' context; each relaunch derives a context of its own from it.
//
// It runs in three steps. Every claim's uncertain launch is released first, each on a goroutine of
// its own. Then the waiting claims are placed in the wake pacing's queues, each queue in the order
// their work was owed (placeRelaunches), and only then is every released launch posted at once,
// each carrying its place (supervise.RequestSpawn.Place). Most of these claims were waiting in the
// previous daemon's pacing when it stopped, and a wake is memory only, so this is the queue that
// daemon was draining, rebuilt: placed instead as each goroutine reached the gate, its order was
// chance, and a claim that had waited most of an hour went back to a random place behind hundreds
// at each restart (dispatch://INFRA-5482).
//
// deaths is the claims whose record says their end is decided (recordedDeaths), whose relaunches
// were the rest of that queue: each still standing over its dead process (recordedDeath) is placed
// in the queue its claim's class names (supervise.WakeQueue, dispatch://INFRA-5682 R2), a charged
// death in the first, ahead of the restart's backlog, and an end from outside the pod, which
// charges no death, in the second, among that backlog in the order its work was owed. Its relaunch
// is posted with its place as the death's replay (supervise.RecordedDeath.Place). The boot passes
// them to its first pass alone; none is ever refused, so none is retried.
//
// Before any place is taken, a launch whose claim works a step whose role or model the deployment
// no longer defines is handed to the workflow's refusal and launched not at all (skipLostLaunches),
// so no launch of a lost role fails into a hold, and none of a lost model starts.
func (s *supervision) launchUnfinished(ctx context.Context, waiting []claim.Token, deaths ...claim.Token) []claim.Token {
	launches := make([]*bootRelaunch, 0, len(waiting)+len(deaths))
	for _, token := range waiting {
		if m, ok := s.supervisor.Machine(token); ok {
			launches = append(launches, &bootRelaunch{token: token, m: m})
		}
	}
	var releasing sync.WaitGroup
	for _, l := range launches {
		releasing.Add(1)
		go func() {
			defer releasing.Done()
			// Each relaunch runs on a goroutine of its own beside the others, so each takes a
			// hold mark of its own rather than ctx's.
			l.release = s.releaseUnfinishedClaim(pg.Worker(ctx, pg.ClassSupervise), l.token, l.m)
		}()
	}
	releasing.Wait()
	var refused []claim.Token
	launches = slices.DeleteFunc(launches, func(l *bootRelaunch) bool {
		if l.release == releaseRefused {
			refused = append(refused, l.token)
		}
		return l.release != releaseQueued
	})
	for _, token := range deaths {
		if l, ok := s.recordedDeath(token); ok {
			launches = append(launches, l)
		}
	}
	launches = s.skipLostLaunches(ctx, launches)
	s.placeRelaunches(launches)
	var launching sync.WaitGroup
	for _, l := range launches {
		launching.Add(1)
		go func() {
			defer launching.Done()
			// The launch is of the start the previous daemon brought the claim back for, whose work
			// the claim keeps (supervise.Claim.Start): the restart was a wait of that launch, and the
			// machine judges the work again where the wait ends, so a start whose issue left its work
			// while the daemon was down starts no process (supervise.RequestSpawn.Unfinished).
			var ev supervise.Event = supervise.RequestSpawn{Claim: l.token, Place: l.place, Unfinished: true}
			if l.death {
				ev = supervise.RecordedDeath{Claim: l.token, Generation: l.generation, Place: l.place}
			} else {
				s.log.Warn("supervise: launching again a launch the previous daemon did not finish", "claim", l.token)
			}
			if err := l.m.Handle(pg.Worker(ctx, pg.ClassSupervise), ev); err != nil {
				s.supervisor.decisionFailed(l.token, fmt.Sprintf("%T", ev), err, "supervise: launch again a launch the previous daemon held")
			}
		}()
	}
	launching.Wait()
	return refused
}

// skipLostLaunches is launches without each whose claim works a step whose role or model the
// deployment no longer defines: for each such launch the workflow hands the step's start to its
// core, which refuses it once and holds nothing (lostLaunch), and the pass launches nothing for it.
// A launch of a lost role could not build its spec, and one of a lost model would start on a model
// the deployment no longer lists. The claim of an unfinished launch stays queued, released, with
// the boot's relaunch owed ended (supervise.Machine.ForgoBootRelaunch), since no relaunch of it
// comes: the workflow's start of the queued owners would otherwise pass the claim over to that
// relaunch, and the start the refusal's hand-back makes once a version or a boot defines the role
// again would wait behind it. An end of that relaunch owed the store does not take leaves the mark
// for the next boot, and is logged: the pass still launches nothing. The claim of a recorded death
// keeps its record of that death. A read that fails relaunches the claim as before, and is logged.
func (s *supervision) skipLostLaunches(ctx context.Context, launches []*bootRelaunch) []*bootRelaunch {
	if s.lostLaunch == nil {
		return launches
	}
	return slices.DeleteFunc(launches, func(l *bootRelaunch) bool {
		c := l.m.View().Claim
		lost, err := s.lostLaunch(ctx, c.Issue, c.Role, l.token)
		if err != nil {
			s.log.Warn("supervise: could not judge whether a relaunch's step is of a role or model the deployment no longer defines; relaunching it",
				"claim", l.token, "error", err)
			return false
		}
		if !lost {
			return false
		}
		s.log.Info("supervise: the boot relaunches nothing for a claim whose step's role or model the deployment no longer defines; its start is refused",
			"claim", l.token)
		if err := l.m.ForgoBootRelaunch(ctx); err != nil {
			s.log.Warn("supervise: could not end the boot's relaunch owed of a claim whose step's role or model the deployment no longer defines; the next boot reads it owed",
				"claim", l.token, "error", err)
		}
		return true
	})
}

// releaseUnfinishedClaim releases one unfinished launch on ctx, and reports how the release ended
// (launchUnfinished).
func (s *supervision) releaseUnfinishedClaim(ctx context.Context, token claim.Token, m *supervise.Machine) releaseOutcome {
	released, err := m.ReleaseUnfinishedLaunch(ctx)
	if err != nil {
		if s.supervisor.decisionFailed(token, "release of an uncertain launch", err,
			"supervise: release an uncertain launch; retrying at the next orphan sweep") {
			return releaseRefused
		}
		return releaseSettled
	}
	c := m.Claim()
	if !released || c.State != supervise.StateQueued || c.Locator != nil {
		s.log.Info("supervise: unrecorded launch settled without relaunch", "claim", token, "state", c.State)
		return releaseSettled
	}
	return releaseQueued
}

// recordedDeaths is the claims of claims, as the boot restored them, whose record says the end of
// the process they record is decided: a live claim with its end decided
// (supervise.Claim.DeathCharged) and a locator. The daemon before this one judged each process
// gone and decided its end — charged its death, or found its pod ended from outside it and
// charged nothing, which the replay tells apart by the claim's record of that end (supervise's
// relaunchRecordedDeath) — and the relaunch it raised for it lived in its memory alone, a wake
// the pacing parked, which the restart lost (dispatch://INFRA-5472). The boot relaunches each
// beside its unfinished launches (relaunchUnfinished), rather than when the runtime next reports
// the death: in a pod that lives on — its roles container restarted — that report waits for the
// pod's launcher to reconnect, a probe interval after boot, which put every such relaunch behind
// the whole of the boot's wave.
func recordedDeaths(claims []supervise.Claim) []claim.Token {
	live := supervise.LiveStates()
	var deaths []claim.Token
	for _, c := range claims {
		if c.DeathCharged && c.Locator != nil && slices.Contains(live, c.State) {
			deaths = append(deaths, c.Token)
		}
	}
	return deaths
}

// recordedDeath is token's relaunch for the end its record decided, as the boot's pass takes it
// (launchUnfinished), and false for a claim that no longer stands over that death as the machine
// holds it now: a report of the death that came first and raised its relaunch already (a wake
// waiting), a launch since, or a report that found the process running. The replay decides each
// of those nothing
// (supervise's relaunchRecordedDeath), so the pass takes such a claim no place, which the replay
// would only give up again. A report of the death decided before this read keeps the place it
// joined itself, in the queue the pass would have placed it in. One decided after this read and
// before the pass takes its places joins a place ahead of the pass's, so the replay moves nothing
// and gives up the place the pass took for it. One decided after the pass parks its relaunch
// behind every place the pass took in its queue, and the replay moves that wake to the place the
// pass took for it (supervise's takeEarlierPlace), giving the report's own place up.
func (s *supervision) recordedDeath(token claim.Token) (*bootRelaunch, bool) {
	m, ok := s.supervisor.Machine(token)
	if !ok {
		return nil, false
	}
	v := m.View()
	c := v.Claim
	if !c.DeathCharged || c.Locator == nil || !slices.Contains(supervise.LiveStates(), c.State) || v.WakeWaiting != nil {
		return nil, false
	}
	return &bootRelaunch{token: token, m: m, release: releaseQueued, death: true, generation: c.Generation}, true
}

// placeRelaunches places each of launches whose launch the gate would hold (supervise.PacedLaunch)
// in the wake pacing's queue its claim's class names (supervise.WakeQueue): the first queue for a
// recorded charged death (dispatch://INFRA-5682 R2), for a claim whose message mark stands (R1)
// and for a merger whose mark of the owner's sign-off stands, the second for every other, a
// recorded end from outside the pod among them. Each queue is
// handed out in the order its claims' work was owed (owedSince, compareOwed): the claim owed
// longest takes the earliest place. The first queue is placed before the second, and every place
// is joined (wakepace.Pacer.Join) in the order it is handed out, here, before any launch is
// posted, so no place depends on which goroutine reaches its gate first. The pass hands out no
// moment: a place's turn is the pacer's to give. A launch the gate would not hold — the pacing
// off, a project pause holding it (the pause's gate takes no place), the project controller's —
// is handed none and launches as its gate decides. So is a launch its claim's machine holds
// for its failed launches (supervise.LaunchHeldForFailures), an unfinished launch or the replay
// of a recorded death alike, the replay counted with the charge it makes first where no raise
// made it: a place joined for it would spend a turn of the pacing that leaving the place does not
// give back, and its machine holds the launch with no place, arming the hold's end itself.
func (s *supervision) placeRelaunches(launches []*bootRelaunch) {
	deps := &s.supervisor.deps
	type owed struct {
		launch *bootRelaunch
		since  time.Time
	}
	// Each queue's claims to place, indexed by wakepace.Queue.
	var queues [2][]owed
	for _, l := range launches {
		c := l.m.View().Claim
		charging := l.death && c.PendingCause != supervise.CauseDied
		if !supervise.PacedLaunch(deps, &c) || supervise.LaunchHeldForFailures(deps, &c, charging) {
			continue
		}
		queue := supervise.WakeQueue(&c)
		queues[queue] = append(queues[queue], owed{launch: l, since: owedSince(c)})
	}
	for _, queue := range []wakepace.Queue{wakepace.First, wakepace.Second} {
		waiting := queues[queue]
		slices.SortStableFunc(waiting, func(a, b owed) int {
			return cmp.Or(compareOwed(a.since, b.since), cmp.Compare(a.launch.token, b.launch.token))
		})
		for _, w := range waiting {
			w.launch.place = deps.WakePace.Pacer.Join(queue)
		}
	}
}

// owedSince is when the work an unfinished launch is for was first owed: the moment the task that
// hands the claim work was queued to it (supervise.HoldsWork), and the zero time for a claim that
// holds none — no delivery, the daemon's own notice of its relaunch, or a task of news alone,
// none of which is work a person waits on.
func owedSince(c supervise.Claim) time.Time {
	if !supervise.HoldsWork(c.Pending) {
		return time.Time{}
	}
	return c.Pending.QueuedAt
}

// compareOwed orders two owedSince moments, the earlier first, and a claim owed nothing after every
// claim owed work: its launch holds up no task.
func compareOwed(a, b time.Time) int {
	switch {
	case a.IsZero() && b.IsZero():
		return 0
	case a.IsZero():
		return 1
	case b.IsZero():
		return -1
	}
	return a.Compare(b)
}

// relaunchUnfinished launches tokens' unfinished launches on a goroutine of its own, never on the
// boot: at once when the boot reconciliation succeeded (reconciled), then on the normal orphan-sweep
// cadence, until none is left or the daemon stops. A relaunched worker reaches the daemon only once
// the daemon is up — a Sandbox pod's launcher dials it through its Service, which routes only to a
// pod whose probes pass, so only once the API answers /healthz, and a shim's hello is resolved only
// once restoration has closed — so a relaunch the boot waited on could not register: it spent its
// whole launch budget, launch_failure_limit × worker_boot_timeout_seconds, with the API unanswered.
//
// The pre-restart process of such a launch, when one still runs, may now say hello before its
// relaunch writes the next generation, and be admitted: its claim, launching or queued until
// then, ignores the hello and refuses its registration, and at the next generation the fence drops
// it. Its connection holds the claim's stream slot only while that process lives, and the relaunch
// ends it before it starts the next generation: a tmux boot's reconciliation kills every pane no
// claim records, and a Sandbox relaunch stops its launcher's earlier generation first. Once the next
// generation is written, the old process's boot token resolves stale.
//
// Until the boot reconciliation has succeeded, each sweep retries it first — each reconciliation
// has the bounded retry above, and only a success releases these claims to launch; once it has, a
// sweep checks only the releases the store did not take (launchUnfinished), since the
// reconciliation's proof that no predecessor runs still holds.
// The boot starts this pass whenever its reconciliation failed, with no unfinished launch to
// hold as much as with some: a launch later in the run whose record of its process the store refuses
// leaves its row launching with no process, which no machine relaunches without the
// reconciliation's proof (supervise.Deps.BootReconciled), so the sweep that reconciles hands every
// machine holding such a launch, but the claims this pass holds, its own relaunch
// (relaunchStranded).
//
// deaths is the claims whose record says their end is decided (recordedDeaths). They join the first
// pass, each in the queue its claim's class names: a charged death's in the first, ahead of the
// unfinished launches, and an end from outside the pod's in the second (placeRelaunches). A
// recorded death needs no reconciliation, since its claim records the process it replaces, so
// where the boot's reconciliation failed their pass runs at once all the same, alone, in their own
// owed order, and the unfinished launches join the second queue at the sweep that reconciles:
// either way no relaunch that needs no reconciliation waits behind one that may never come.
func (s *supervision) relaunchUnfinished(tokens, deaths []claim.Token, reconciled bool) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		// The relaunches run on a goroutine of their own beside the machines and the orphan sweep,
		// so this goroutine takes a hold mark of its own.
		relaunching := pg.Worker(s.supervisor.ctx, pg.ClassSupervise)
		waiting := tokens
		if reconciled {
			waiting = s.launchUnfinished(relaunching, waiting, deaths...)
		} else if len(deaths) > 0 {
			s.launchUnfinished(relaunching, nil, deaths...)
		}
		ticker := time.NewTicker(s.plan.orphanSweep)
		defer ticker.Stop()
		for len(waiting) > 0 || !reconciled {
			select {
			case <-s.supervisor.ctx.Done():
				return
			case <-ticker.C:
			}
			if !reconciled {
				if reconciled = s.reconcileBootOrphans(relaunching); !reconciled {
					continue
				}
				s.relaunchStranded(waiting)
			}
			waiting = s.launchUnfinished(relaunching, waiting)
		}
	}()
}

// relaunchStranded hands each machine but those of held, the claims the boot's pass holds to
// relaunch itself, the relaunch of a launch no process carries that waited for the boot
// reconciliation's proof (supervise.Machine.RelaunchUnfinished): a launch of this run whose record
// of its process the store refused while the proof was missing.
func (s *supervision) relaunchStranded(held []claim.Token) {
	bootClaims := make(map[claim.Token]struct{}, len(held))
	for _, token := range held {
		bootClaims[token] = struct{}{}
	}
	for _, m := range s.supervisor.supervised() {
		if _, boot := bootClaims[m.View().Claim.Token]; !boot {
			m.RelaunchUnfinished()
		}
	}
}

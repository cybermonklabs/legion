package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type bootRelaunch struct {
	token      claim.Token
	m          *supervise.Machine
	place      *wakepace.Place
	release    releaseOutcome
	death      bool
	generation uint64
}

type releaseOutcome int

const (
	releaseSettled releaseOutcome = iota
	releaseQueued
	releaseRefused
)

func waitingLaunches(tokens []claim.Token) map[claim.Token]*wakepace.Place {
	waiting := make(map[claim.Token]*wakepace.Place, len(tokens))
	for _, token := range tokens {
		waiting[token] = nil
	}
	return waiting
}

func (s *supervision) launchUnfinished(ctx context.Context, waiting map[claim.Token]*wakepace.Place, deaths ...claim.Token) map[claim.Token]*wakepace.Place {
	launches := make([]*bootRelaunch, 0, len(waiting)+len(deaths))
	for token, place := range waiting {
		if m, ok := s.supervisor.Machine(token); ok {
			launches = append(launches, &bootRelaunch{token: token, m: m, place: place})
		}
	}
	var releasing sync.WaitGroup
	for _, l := range launches {
		releasing.Add(1)
		go func() {
			defer releasing.Done()
			l.release = s.releaseUnfinishedClaim(pg.Worker(ctx, pg.ClassSupervise), l.token, l.m)
		}()
	}
	releasing.Wait()
	launches = slices.DeleteFunc(launches, func(l *bootRelaunch) bool {
		if l.release != releaseSettled {
			return false
		}
		if l.place != nil {
			l.place.Leave()
		}
		return true
	})
	for _, token := range deaths {
		if l, ok := s.recordedDeath(token); ok {
			launches = append(launches, l)
		}
	}
	s.placeRelaunches(launches)
	var launching sync.WaitGroup
	refused := map[claim.Token]*wakepace.Place{}
	for _, l := range launches {
		if l.release == releaseRefused {
			refused[l.token] = l.place
			continue
		}
		launching.Add(1)
		go func() {
			defer launching.Done()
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

func (s *supervision) releaseUnfinishedClaim(ctx context.Context, token claim.Token, m *supervise.Machine) releaseOutcome {
	if exact, err := s.recoverUnfinishedTaskProcess(ctx, m); exact || err != nil {
		if err != nil {
			s.log.Warn("recover the task process", "claim", token, "error", err)
			return releaseRefused
		}
		return releaseSettled
	}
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

func (s *supervision) recoverUnfinishedTaskProcess(ctx context.Context, m *supervise.Machine) (bool, error) {
	st := s.supervisor.store
	if st == nil {
		return false, nil
	}
	c := m.View().Claim
	exact, err := st.HasTaskClaim(ctx, c.Token)
	if err != nil || !exact {
		return exact, err
	}
	launches, err := st.TaskClaimLaunches(ctx, c.Token)
	if err != nil {
		return true, err
	}
	recovering := !c.UnfinishedLaunch() && (c.State != supervise.StateFailed || c.Locator != nil)
	if recovering && !taskProcessSearchOwed(c, launches) {
		return true, nil
	}
	finder, ok := s.runtime.(runtime.TaskProcessFinder)
	if !ok {
		return true, fmt.Errorf("the runtime cannot locate an unfinished task process of %s", c.Token)
	}
	loc, found, readErr := finder.FindTaskProcess(ctx, c.Token, c.Generation)
	for _, launch := range launches {
		if launch.ProcessGeneration != c.Generation || !isOutsideTaskLaunch(launch) || launch.ProcessLocator == nil {
			continue
		}
		expected := *launch.ProcessLocator
		if readErr == nil && found && loc.Claim == expected.Claim && loc.Incarnation == expected.Incarnation {
			return true, m.AdoptTaskProcess(ctx, c.Generation, expected)
		}
		if reader, ok := s.runtime.(runtime.TaskScopeEndReader); ok {
			ended, err := reader.TaskScopeEnd(ctx, expected, c.Generation)
			if err != nil {
				return true, errors.Join(readErr, err)
			}
			if ended {
				if err := st.RecordObservedTaskExit(ctx, launch, runtime.Observation{
					Locator: expected, Kind: runtime.Gone, At: s.supervisor.deps.Clock.Now(),
				}); err != nil {
					return true, err
				}
				_, err = m.ReleaseUnfinishedLaunch(ctx)
				return true, err
			}
		}
		return true, errors.Join(readErr, fmt.Errorf("the launcher has not reported the bound outside process %s/%s", expected.Claim, expected.Incarnation))
	}
	if readErr != nil {
		return true, readErr
	}
	if found && recovering {
		// The claim runs nothing and its reservation is bound, yet a process answers for that
		// generation. Adoption is not this path's to make, so the launch stays bound and held.
		return true, fmt.Errorf("the runtime holds the process %s at generation %d of the queued task claim %s, so its launch stays bound",
			loc.Incarnation, c.Generation, c.Token)
	}
	if found {
		return true, m.AdoptTaskProcess(ctx, c.Generation, loc)
	}
	if err := st.ClearUnstartedTaskProcess(ctx, c.Token, c.Generation); err != nil {
		return true, err
	}
	_, err = m.ReleaseUnfinishedLaunch(ctx)
	return true, err
}

// taskProcessSearchOwed answers whether the reservation that records this claim's standalone
// recovery notice is bound to the generation the claim now stands at, while the claim runs nothing
// and holds no locator. The claim's own launch write and the bind its preparation makes are two
// writes, so a process may still have been made at that generation and left no locator anywhere: a
// nil locator is not absence, and the binding is cleared only after the runtime's own search
// answers for that exact generation. No other bound native launch is probed on its account.
func taskProcessSearchOwed(c supervise.Claim, launches []store.SavedTaskLaunch) bool {
	if c.Locator != nil || c.Generation == 0 || c.Pending == nil || c.Pending.ID == "" ||
		!slices.Contains(supervise.RunsNothingStates(), c.State) {
		return false
	}
	return slices.ContainsFunc(launches, func(l store.SavedTaskLaunch) bool {
		return l.RecoveryNotice == c.Pending.ID && l.ProcessGeneration == c.Generation &&
			l.ProcessLocator == nil && l.Session == "" && l.EndedAt == nil && !isOutsideTaskLaunch(l)
	})
}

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

func (s *supervision) letOutOwedHoldLaunches(ctx context.Context, relaunched []claim.Token) {
	st := s.supervisor.store
	if st == nil {
		return
	}
	owed, err := store.OwedHoldLaunches(ctx, st.Pool(), api.IssueStandsInWorkflow)
	if err != nil {
		if ctx.Err() != nil {
			s.log.Info("supervise: the daemon's stop ended the boot's read of the launches consumed holds owe; the next boot reads them", "error", err)
			return
		}
		s.log.Error("supervise: the boot could not read the launches consumed holds owe; each such claim stays queued until it is retried", "error", err)
		return
	}
	for _, o := range owed {
		if ctx.Err() != nil {
			s.log.Info("supervise: the daemon's stop ended the boot's let-out of the launches consumed holds owe; the next boot lets out the rest")
			return
		}
		if slices.Contains(relaunched, o.Token) {
			continue
		}
		if o.Stale != nil {
			s.log.Info("supervise: an earlier daemon committed the consumption of this claim's hold, and its issue no longer stands as the consumption found it; the boot lets out no launch",
				"claim", o.Token, "reason", o.Stale.Error())
			continue
		}
		m, ok := s.supervisor.Machine(o.Token)
		if !ok {
			continue
		}
		by := supervise.AskedByOperator
		if o.By == store.HoldByController {
			by = supervise.AskedByController
		}
		switch err := m.Handle(pg.Worker(ctx, pg.ClassSupervise), supervise.ConsumeHold{Claim: o.Token, By: by, Owed: true,
			Hold: o.Hold, Generation: uint64(o.Generation)}); {
		case err == nil:
			s.log.Info("supervise: an earlier daemon committed the consumption of this claim's hold and did not make the launch it lets out; the boot let it out",
				"claim", o.Token, "hold", o.Hold, "consumedBy", string(o.By))
		case errors.Is(err, supervise.ErrStopFenced):
			s.log.Info("supervise: an earlier daemon committed the consumption of this claim's hold, and the stop that released its session refuses the launch it owes; the boot lets out nothing",
				"claim", o.Token, "hold", o.Hold, "consumedBy", string(o.By), "reason", err.Error())
		case errors.Is(err, supervise.ErrHoldLaunchMade):
			s.log.Info("supervise: the claim launched after an earlier daemon consumed its hold; the boot lets out nothing",
				"claim", o.Token, "hold", o.Hold, "reason", err.Error())
		default:
			s.supervisor.decisionFailed(o.Token, "ConsumeHold", err, "supervise: let out the launch a consumed hold owes")
		}
	}
}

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

func (s *supervision) placeRelaunches(launches []*bootRelaunch) {
	deps := &s.supervisor.deps
	type owed struct {
		launch *bootRelaunch
		since  time.Time
	}
	var queues [2]struct {
		owed []owed
		kept []*wakepace.Place
	}
	for _, l := range launches {
		c := l.m.View().Claim
		charging := l.death && c.PendingCause != supervise.CauseDied
		if !supervise.PacedLaunch(deps, &c) || supervise.LaunchHeldForFailures(deps, &c, charging) {
			if l.place != nil {
				l.place.Leave()
			}
			l.place = nil
			continue
		}
		queue := supervise.WakeQueue(&c)
		if l.place != nil {
			if _, out := l.place.Let(); out {
				if l.release == releaseRefused {
					continue
				}
			} else {
				if queue == wakepace.First {
					l.place.Mark()
				}
				queue = l.place.Queue()
				queues[queue].kept = append(queues[queue].kept, l.place)
			}
			l.place = nil
		}
		queues[queue].owed = append(queues[queue].owed, owed{launch: l, since: owedSince(c)})
	}
	for _, queue := range []wakepace.Queue{wakepace.First, wakepace.Second} {
		pool, waiting := queues[queue].kept, queues[queue].owed
		slices.SortStableFunc(pool, func(a, b *wakepace.Place) int {
			switch {
			case a.Before(b):
				return -1
			case b.Before(a):
				return 1
			}
			return 0
		})
		slices.SortStableFunc(waiting, func(a, b owed) int {
			return cmp.Or(compareOwed(a.since, b.since), cmp.Compare(a.launch.token, b.launch.token))
		})
		next := 0
		for _, w := range waiting {
			var place *wakepace.Place
			if place, next = handPlace(pool, next); place == nil {
				place = deps.WakePace.Pacer.Join(queue)
			}
			w.launch.place = place
		}
	}
}

func handPlace(pool []*wakepace.Place, next int) (*wakepace.Place, int) {
	for ; next < len(pool); next++ {
		place := pool[next]
		if _, out := place.Let(); !out {
			return place, next + 1
		}
	}
	return nil, next
}

func owedSince(c supervise.Claim) time.Time {
	if !supervise.HoldsWork(c.Pending) {
		return time.Time{}
	}
	return c.Pending.QueuedAt
}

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

func (s *supervision) relaunchUnfinished(tokens, deaths []claim.Token, reconciled bool) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		relaunching := pg.Worker(s.supervisor.ctx, pg.ClassSupervise)
		waiting := waitingLaunches(tokens)
		if reconciled {
			waiting = s.launchUnfinished(relaunching, waiting, deaths...)
		} else if len(deaths) > 0 {
			s.launchUnfinished(relaunching, nil, deaths...)
		}
		ticker := time.NewTicker(s.plan.orphanSweep)
		defer ticker.Stop()
		for len(waiting) > 0 {
			select {
			case <-s.supervisor.ctx.Done():
				return
			case <-ticker.C:
			}
			if s.plan.release.held() {
				continue
			}
			if !reconciled {
				if reconciled = s.reconcileBootOrphans(relaunching); !reconciled {
					continue
				}
			}
			waiting = s.launchUnfinished(relaunching, waiting)
		}
	}()
}

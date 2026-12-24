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
	s.placeRelaunches(launches)
	var launching sync.WaitGroup
	for _, l := range launches {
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
			if s.plan.release.held() {
				continue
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
	heldByTheBoot := make(map[claim.Token]struct{}, len(held))
	for _, token := range held {
		heldByTheBoot[token] = struct{}{}
	}
	for _, m := range s.supervisor.supervised() {
		if _, boot := heldByTheBoot[m.View().Claim.Token]; !boot {
			m.RelaunchUnfinished()
		}
	}
}

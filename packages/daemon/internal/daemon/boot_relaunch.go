package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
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
			l.generation = l.m.Published().Generation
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
	for _, l := range launches {
		if l.release == releaseRefused {
			continue
		}
		launching.Add(1)
		go func() {
			defer launching.Done()
			var ev supervise.Event = supervise.RequestSpawn{Claim: l.token, Place: l.place, Unfinished: true, UnfinishedGeneration: new(l.generation)}
			if l.death {
				ev = supervise.RecordedDeath{Claim: l.token, Generation: l.generation, Place: l.place}
			} else {
				s.log.Warn("supervise: launching again a launch the previous daemon did not finish", "claim", l.token)
			}
			if err := l.m.Handle(pg.Worker(ctx, pg.ClassSupervise), ev); err != nil {
				retry := s.supervisor.decisionFailed(l.token, fmt.Sprintf("%T", ev), err, "supervise: launch again a launch the previous daemon held")
				if retry && !l.death && l.m.Published().BootRelaunchOwed {
					l.release, l.place = releaseRefused, nil
				}
			}
		}()
	}
	launching.Wait()
	refused := map[claim.Token]*wakepace.Place{}
	for _, l := range launches {
		if l.release == releaseRefused {
			refused[l.token] = l.place
		}
	}
	return refused
}

func (s *supervision) releaseUnfinishedClaim(ctx context.Context, token claim.Token, m *supervise.Machine) releaseOutcome {
	retry, err := s.unfinishedChildArchitectRetry(ctx, m.Claim())
	if err != nil {
		s.log.Warn("read the unfinished child architect retry", "claim", token, "error", err)
		return releaseRefused
	}
	if retry {
		if _, err := m.ReleaseUnfinishedLaunch(ctx); err != nil {
			s.log.Warn("release the child architect's unfinished retry", "claim", token, "error", err)
			return releaseRefused
		}
		return releaseSettled
	}
	if exact, err := s.recoverUnfinishedTaskProcess(ctx, m, true); exact || err != nil {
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

func (s *supervision) unfinishedChildArchitectRetry(ctx context.Context, c supervise.Claim) (bool, error) {
	st := s.supervisor.store
	if st == nil || !ownChildArchitect(c) ||
		c.LastStartRow == 0 || c.Start.Generation == 0 || c.Start.Phase != "" ||
		c.NativeTaskStartBinding != "" || (c.Pending != nil && c.Pending.TaskLaunch != nil) || !c.UnfinishedLaunch() {
		return false, nil
	}
	records := record.NewStore()
	return store.ReadOnly(ctx, st.Pool(), "read the unfinished child architect's retry row", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		issue, err := records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil || issue.Tree != c.Tree || issue.Generation != c.Start.Generation {
			return false, err
		}
		return queuedChildArchitectRetry(ctx, tx, records, *issue, c)
	})
}

func queuedChildArchitectRetry(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, c supervise.Claim) (bool, error) {
	run, err := records.RoleRun(ctx, tx, c.Token, issue, claim.RoleArchitect)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(run.Queued, func(q record.QueuedSupervise) bool {
		return q.ID == c.LastStartRow && q.Request.Tree == c.Tree && q.Request.RetryFailedLaunch != nil &&
			c.Generation >= *q.Request.RetryFailedLaunch
	}), nil
}

func queuedFailedChildArchitectRetry(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, c supervise.Claim) (bool, error) {
	run, err := records.RoleRun(ctx, tx, c.Token, issue, claim.RoleArchitect)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(run.Queued, func(q record.QueuedSupervise) bool {
		return q.Request.Tree == issue.Tree && q.Request.RetryFailedLaunch != nil && *q.Request.RetryFailedLaunch == c.Generation
	}), nil
}

// unprovedEnd is the error of a look at a start of which the runtime did not prove that nothing is left.
type unprovedEnd struct {
	error
	launch store.SavedTaskLaunch
}

func (e unprovedEnd) Unwrap() error { return e.error }

// recoverUnfinishedTaskProcess settles a start of a task that the claim did not finish. With ask it also
// asks the launcher for the end of the start, which can take as long as a stop.
func (s *supervision) recoverUnfinishedTaskProcess(ctx context.Context, m *supervise.Machine, ask bool) (bool, error) {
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
	recovering := !c.UnfinishedLaunch() && (!supervise.IsGone(c.State) || c.Locator != nil)
	if recovering && !taskProcessSearchOwed(c, launches) {
		return true, nil
	}
	if c.State == supervise.StateLaunching && c.NativeTaskStartBinding != "" {
		if index := slices.IndexFunc(launches, func(launch store.SavedTaskLaunch) bool {
			return nativeTaskStartIsUnbound(c, launch)
		}); index >= 0 {
			launch := launches[index]
			released, err := m.ReleaseUnboundTaskStart(ctx, c.Generation, c.NativeTaskStartBinding, func(ctx context.Context) (bool, error) {
				current, err := st.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
				if errors.Is(err, store.ErrTaskCustodyChanged) {
					return false, nil
				}
				return nativeTaskStartIsUnbound(c, current), err
			})
			if released || err != nil {
				return true, err
			}
		}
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
				return true, unprovedEnd{errors.Join(readErr, err), launch}
			}
			if stopper, ok := s.runtime.(runtime.TaskScopeStopper); ok && ask && !ended && readErr == nil && !found {
				// The launcher keeps no exit of a start that it refused, so only its answer to a stop says
				// that nothing of it is left. The claim's view can show a launch that still goes on. A launch
				// holds the claim until it is over, so this waits for that and stops no good start.
				if held := m.Claim(); held.Generation != c.Generation || held.Locator != nil {
					return true, nil
				}
				if err := stopper.StopTaskScope(ctx, expected, c.Generation); err != nil {
					return true, unprovedEnd{err, launch}
				}
				ended = true
			}
			if ended {
				if err := st.RecordTaskScopeEnd(ctx, launch, runtime.Observation{
					Locator: expected, Kind: runtime.Gone, At: s.supervisor.deps.Clock.Now(),
				}); err != nil {
					return true, err
				}
				_, err = m.ReleaseUnfinishedLaunchAt(ctx, c.Generation)
				return true, err
			}
		}
		return true, unprovedEnd{errors.Join(readErr, fmt.Errorf("the launcher has not reported the bound outside process %s/%s", expected.Claim, expected.Incarnation)), launch}
	}
	if readErr == nil && found && recovering {
		var observed runtime.Observation
		observed, readErr = s.runtime.Probe(ctx, loc)
		found = observed.Kind != runtime.Gone && observed.Kind != runtime.NotRecordedProcess
	}
	if readErr == nil && found && recovering {
		// The claim runs nothing and its reservation is bound, yet a process answers for that
		// generation. Adoption is not this path's to make, so the launch stays bound and held.
		readErr = fmt.Errorf("the runtime holds the process %s at generation %d of the queued task claim %s, so its launch stays bound",
			loc.Incarnation, c.Generation, c.Token)
	}
	if readErr != nil {
		if i := slices.IndexFunc(launches, func(l store.SavedTaskLaunch) bool { return l.ProcessGeneration == c.Generation }); i >= 0 {
			readErr = unprovedEnd{readErr, launches[i]}
		}
		return true, readErr
	}
	if found {
		return true, m.AdoptTaskProcess(ctx, c.Generation, loc)
	}
	for _, launch := range launches {
		if !taskLaunchUnstartedAt(c, launch) {
			continue
		}
		cleared := st.ClearUnstartedTaskProcess(ctx, launch, c.Generation)
		if errors.Is(cleared, store.ErrTaskCustodyChanged) {
			s.supervisor.log.Info("supervise: the unstarted task launch moved on before the boot cleared its binding, so it is left as it stands",
				"claim", c.Token, "generation", c.Generation, "issue", launch.Issue, "attempt", launch.Attempt, "launch", launch.Launch)
			continue
		}
		if cleared != nil {
			return true, cleared
		}
	}
	_, err = m.ReleaseUnfinishedLaunchAt(ctx, c.Generation)
	return true, err
}

func nativeTaskStartIsUnbound(c supervise.Claim, launch store.SavedTaskLaunch) bool {
	return launch.BindingID == c.NativeTaskStartBinding && launch.Claim == c.Token && launch.Issue == c.Issue &&
		launch.ProcessGeneration == 0 && launch.ProcessLocator == nil && launch.Session == "" && launch.EndedAt == nil
}

func taskLaunchUnstartedAt(c supervise.Claim, launch store.SavedTaskLaunch) bool {
	return c.Generation != 0 && launch.Claim == c.Token && launch.Issue == c.Issue && launch.ProcessGeneration == c.Generation &&
		launch.ProcessLocator == nil && launch.EndedAt == nil
}

// A start held after its first preparation leaves a launch bound to a generation that has no
// process, and so does a process that was made and never recorded. A nil locator is therefore not
// absence: the binding is cleared only after the runtime's own search answers for that generation.
func taskProcessSearchOwed(c supervise.Claim, launches []store.SavedTaskLaunch) bool {
	if c.Locator != nil || c.Generation == 0 || !slices.Contains(supervise.RunsNothingStates(), c.State) {
		return false
	}
	return slices.ContainsFunc(launches, func(l store.SavedTaskLaunch) bool {
		return !isOutsideTaskLaunch(l) && l.ProcessGeneration == c.Generation && l.ProcessLocator == nil && l.EndedAt == nil &&
			(c.State == supervise.StateQueued || c.Pending != nil && c.Pending.ID != "" && l.RecoveryNotice == c.Pending.ID)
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

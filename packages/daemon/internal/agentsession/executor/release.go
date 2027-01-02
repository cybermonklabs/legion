//go:build linux

package executor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

// DefaultIdleRelease is how long a session's reaper generation stays open after its last use, for
// an executor set to release idle generations. After it, once the session's turn is closed, its
// calls and its launch rights are settled, no stop is pending, and its reaper has no live child, a
// generation in the cgroup the executor shares has its reaper ended and is recorded lost. A
// generation of a delegated subtree whose instance holds no process is drained instead: the log
// issues a challenge, the sealed reaper answers it empty, and only once the log accepts that
// evidence does the reaper end. The session's next call then opens the next generation.
const DefaultIdleRelease = time.Second

const (
	idleRetryCap    = time.Minute
	idleWorkers     = 4
	reaperExitBound = 5 * time.Second
	drainPoll       = 100 * time.Millisecond
)

var (
	errGenerationBusy = errors.New("executor: the generation is not idle")
	errLossOwed       = errors.New("executor: the generation's reaper has ended and the log does not yet record it lost")
)

type idleEntry struct {
	due    time.Time
	wait   time.Duration
	active bool
	busy   bool
	nudged bool
	cause  error
}

type idleWork struct {
	session uuid.UUID
	due     time.Time
}

type idleDrains interface {
	ConfirmIdle(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, generation int64) (sessionlog.Drain, error)
}

var _ idleDrains = (*sessionlog.PG)(nil)

func (g *generation) idleReleasable() bool { return g.scope == scopeShared && !g.adopted }

func (g *generation) idleDrainable() bool {
	return g.scope == scopeDelegated && !g.adopted && g.reaper != nil
}

func (e *Executor) activity(delta int) {
	if e.cfg.Activity != nil {
		e.cfg.Activity(delta)
	}
}

func (e *Executor) heldState(session uuid.UUID) *sessionState {
	e.generationsMu.Lock()
	defer e.generationsMu.Unlock()
	return e.generations[session]
}

func (e *Executor) lockState(ctx context.Context, s *sessionState, session uuid.UUID, create bool) (*sessionState, error) {
	for {
		if s == nil {
			if create {
				s = e.sessionState(session)
			} else if s = e.heldState(session); s == nil {
				return nil, nil
			}
		}
		s.mu.Lock()
		if s.dead {
			s.mu.Unlock()
			s = nil
			continue
		}
		closing := s.closing
		if closing == nil {
			return s, nil
		}
		s.mu.Unlock()
		select {
		case <-closing:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (e *Executor) lockOpenable(ctx context.Context, s *sessionState, session uuid.UUID) (*sessionState, error) {
	for {
		locked, err := e.lockState(ctx, s, session, true)
		if err != nil {
			return nil, err
		}
		draining := locked.draining
		if draining == nil {
			return locked, nil
		}
		locked.mu.Unlock()
		select {
		case <-draining:
		case <-time.After(max(e.cfg.IdleRelease, drainPoll)):
			e.settleDrain(session, locked)
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-e.ctx.Done():
			return nil, e.ctx.Err()
		}
		s = nil
	}
}

func (e *Executor) nextGeneration(ctx context.Context, session uuid.UUID, reporter sessionlog.ExecutorCredential) (int64, error) {
	head, err := e.cfg.Log.Head(ctx, session)
	if err != nil {
		return 0, fmt.Errorf("executor: read the session's reaper generations: %w", err)
	}
	recorded := head.Reapers[reporter.ExecutorID+"/"+reporter.Incarnation.String()]
	switch {
	case recorded.Generation <= 0:
		return 1, nil
	case slices.Contains(recorded.Lost, recorded.Generation) || recorded.Generation == recorded.DrainedGeneration:
		return recorded.Generation + 1, nil
	default:
		return recorded.Generation, nil
	}
}

func (e *Executor) takeUse(session uuid.UUID, s *sessionState) {
	s.uses++
	e.unidle(session)
}

func (e *Executor) holdGeneration(ctx context.Context, session uuid.UUID) (*generation, error) {
	return e.holdFor(ctx, session, false)
}

func (e *Executor) takeOverGeneration(ctx context.Context, session uuid.UUID) (*generation, error) {
	return e.holdFor(ctx, session, true)
}

func (e *Executor) holdFor(ctx context.Context, session uuid.UUID, takeOver bool) (*generation, error) {
	s, err := e.lockState(ctx, nil, session, false)
	if err != nil || s == nil {
		return nil, err
	}
	defer s.mu.Unlock()
	if s.gen == nil || s.owed || (s.draining != nil && !takeOver) {
		return nil, nil
	}
	e.takeUse(session, s)
	return s.gen, nil
}

func (e *Executor) markDraining(session uuid.UUID, gen *generation) {
	s := e.heldState(session)
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen == gen && s.draining == nil {
		s.draining = make(chan struct{})
	}
}

func (e *Executor) currentGeneration(session uuid.UUID) *generation {
	s := e.heldState(session)
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead || s.owed || s.closing != nil || s.draining != nil {
		return nil
	}
	return s.gen
}

func (e *Executor) releaseUse(session uuid.UUID, gen *generation) {
	s := e.heldState(session)
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead || s.gen != gen || s.uses == 0 {
		return
	}
	s.uses--
	if s.uses == 0 {
		e.scheduleIdle(session, e.cfg.IdleRelease, true)
	}
}

func (e *Executor) releaseUseAfter(session uuid.UUID, gen *generation, exited <-chan struct{}) {
	if exited == nil {
		if e.ctx.Err() == nil {
			e.releaseUse(session, gen)
		}
		return
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		select {
		case <-exited:
			if e.ctx.Err() == nil {
				e.releaseUse(session, gen)
			}
		case <-e.ctx.Done():
		}
	}()
}

func (e *Executor) dropStateLocked(session uuid.UUID, s *sessionState) {
	s.dead = true
	if s.draining != nil {
		close(s.draining)
		s.draining = nil
	}
	e.generationsMu.Lock()
	defer e.generationsMu.Unlock()
	if e.generations[session] == s {
		delete(e.generations, session)
	}
	e.unidleLocked(session)
}

func (e *Executor) startIdleRelease() {
	if e.cfg.IdleRelease <= 0 {
		return
	}
	e.generationsMu.Lock()
	e.idle = map[uuid.UUID]idleEntry{}
	e.generationsMu.Unlock()
	e.wg.Add(1)
	go e.sweepIdle()
}

func (e *Executor) scheduleIdle(session uuid.UUID, after time.Duration, active bool) {
	if e.cfg.IdleRelease <= 0 {
		return
	}
	e.generationsMu.Lock()
	defer e.generationsMu.Unlock()
	e.scheduleIdleLocked(session, after, active, nil)
}

func (e *Executor) scheduleIdleLocked(session uuid.UUID, after time.Duration, active bool, cause error) {
	if e.idle == nil || e.ctx.Err() != nil {
		return
	}
	entry := e.idle[session]
	entry.due, entry.wait, entry.busy, entry.nudged, entry.cause = time.Now().Add(after), after, false, false, cause
	if entry.active != active {
		entry.active = active
		if active {
			e.activity(1)
		} else {
			e.activity(-1)
		}
	}
	e.idle[session] = entry
}

func (e *Executor) retryIdle(session uuid.UUID, cause error) {
	if !errors.Is(cause, errGenerationBusy) {
		e.cfg.Logf("executor: release session %s's idle reaper generation: %v", session, cause)
	}
	e.generationsMu.Lock()
	defer e.generationsMu.Unlock()
	entry := e.idle[session]
	after, active := min(max(2*entry.wait, e.cfg.IdleRelease), idleRetryCap), false
	if entry.nudged {
		after, active = e.cfg.IdleRelease, true
	}
	e.scheduleIdleLocked(session, after, active, cause)
}

func (e *Executor) unidle(session uuid.UUID) {
	e.generationsMu.Lock()
	defer e.generationsMu.Unlock()
	e.unidleLocked(session)
}

func (e *Executor) unidleLocked(session uuid.UUID) {
	entry, held := e.idle[session]
	if !held {
		return
	}
	if entry.active {
		e.activity(-1)
	}
	delete(e.idle, session)
}

func (e *Executor) nudgeIdle(session uuid.UUID) {
	if e.cfg.IdleRelease <= 0 {
		return
	}
	e.generationsMu.Lock()
	defer e.generationsMu.Unlock()
	entry, held := e.idle[session]
	if !held || e.ctx.Err() != nil {
		return
	}
	if entry.busy {
		entry.nudged = true
		e.idle[session] = entry
		return
	}
	if soon := time.Now().Add(e.cfg.IdleRelease); entry.due.After(soon) {
		entry.due, entry.wait = soon, e.cfg.IdleRelease
	}
	if !entry.active {
		entry.active = true
		e.activity(1)
	}
	e.idle[session] = entry
}

func (e *Executor) dueIdle(now time.Time) []idleWork {
	e.generationsMu.Lock()
	defer e.generationsMu.Unlock()
	var due []idleWork
	for session, entry := range e.idle {
		if entry.busy || entry.due.After(now) {
			continue
		}
		entry.busy = true
		e.idle[session] = entry
		due = append(due, idleWork{session: session, due: entry.due})
	}
	return due
}

func (e *Executor) quietIdle() {
	e.generationsMu.Lock()
	defer e.generationsMu.Unlock()
	for session := range e.idle {
		e.unidleLocked(session)
	}
}

func (e *Executor) sweepIdle() {
	defer e.wg.Done()
	tick := time.NewTicker(max(e.cfg.IdleRelease/4, time.Millisecond))
	defer tick.Stop()
	for {
		select {
		case <-e.ctx.Done():
			e.quietIdle()
			return
		case <-tick.C:
		}
		e.retryLeftovers()
		var wg sync.WaitGroup
		slots := make(chan struct{}, idleWorkers)
		for _, work := range e.dueIdle(time.Now()) {
			if e.ctx.Err() != nil {
				break
			}
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				e.idleCheck(work)
			})
		}
		wg.Wait()
	}
}

func (e *Executor) stillDueLocked(work idleWork) bool {
	entry, held := e.idle[work.session]
	return held && entry.busy && entry.due.Equal(work.due) && e.ctx.Err() == nil
}

func (e *Executor) idleCheck(work idleWork) {
	session := work.session
	e.generationsMu.Lock()
	s := e.generations[session]
	if s == nil {
		if e.stillDueLocked(work) {
			e.unidleLocked(session)
		}
		e.generationsMu.Unlock()
		return
	}
	e.generationsMu.Unlock()
	s.mu.Lock()
	e.generationsMu.Lock()
	due := e.stillDueLocked(work)
	e.generationsMu.Unlock()
	if !due {
		s.mu.Unlock()
		return
	}
	gen, owed, draining := s.gen, s.owed, s.draining != nil
	releasable := gen != nil && (owed || draining || gen.idleReleasable() || gen.idleDrainable())
	if s.dead || s.uses > 0 || s.closing != nil || !releasable {
		if !s.dead {
			e.unidle(session)
		}
		s.mu.Unlock()
		return
	}
	closing := make(chan struct{})
	s.closing = closing
	s.mu.Unlock()

	err := e.releaseGeneration(session, gen, owed, draining)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.closing = nil
	close(closing)
	switch {
	case err == nil:
		s.gen, s.owed = nil, false
		e.dropStateLocked(session, s)
	case errors.Is(err, errLossOwed):
		s.owed = true
		e.retryIdle(session, err)
	case s.draining != nil:
		e.retryDrain(session, err)
	default:
		e.retryIdle(session, err)
	}
}

func (e *Executor) releaseGeneration(session uuid.UUID, gen *generation, owed, draining bool) error {
	if draining {
		if err := e.closesHold(session, gen); err != nil {
			return err
		}
		return e.finishDrain(session, gen)
	}
	reason := lossRetried
	if !owed {
		if gen.reaper == nil {
			return fmt.Errorf("%w: this executor did not start its reaper", errGenerationBusy)
		}
		live, err := gen.launcher.Live()
		if err == nil && live {
			return fmt.Errorf("%w: its reaper has a live child", errGenerationBusy)
		}
		if err != nil && (gen.idleDrainable() || toolwrap.Alive(gen.forker.PID, uint64(gen.forker.StartTicks))) {
			return fmt.Errorf("%w: ask its reaper for a live child: %w", errGenerationBusy, err)
		}
		if err := e.idleByLog(session, gen); err != nil {
			return err
		}
		// A close the log took whose answer was lost is still kept, and it holds this generation.
		// The log holds none of the generation's rights open, so the prune drops every such close.
		if err := e.closesHold(session, gen); err != nil {
			return err
		}
		if gen.idleDrainable() {
			return e.drainGeneration(session, gen)
		}
		reason = lossEnded
		if err := endReaper(gen); err != nil {
			e.cfg.Logf("executor: end session %s's idle reaper of generation %d: %v", session, gen.number, err)
			reason = fmt.Sprintf("%s, but the reaper's exit was not confirmed: %v", lossEnded, err)
		}
	}
	if err := e.recordLoss(e.ctx, session, gen.number, reason); err != nil {
		return fmt.Errorf("%w: %w", errLossOwed, err)
	}
	e.removeReaperState(session, gen)
	return nil
}

func (e *Executor) closesHold(session uuid.UUID, gen *generation) error {
	e.pruneCloses(e.ctx, session)
	if e.closes.holds(session, gen) {
		return fmt.Errorf("%w: a close of a launch right of generation %d is kept or being tried", errGenerationBusy, gen.number)
	}
	return nil
}

func (e *Executor) loseDrained(session uuid.UUID, gen *generation, cause error) error {
	if err := e.recordLoss(e.ctx, session, gen.number, fmt.Sprintf("%s: %v", lossUnanswered, cause)); err != nil {
		return fmt.Errorf("%w: %w", errLossOwed, err)
	}
	if gen.reaper != nil && gen.markCollected() {
		if _, err := gen.reaper.Process.Wait(); err != nil {
			e.cfg.Logf("executor: collect session %s's exited reaper of generation %d: %v", session, gen.number, err)
		}
	}
	_ = gen.launcher.Close()
	e.removeReaperState(session, gen)
	return nil
}

func (e *Executor) drainGeneration(session uuid.UUID, gen *generation) error {
	if gen.instance == nil {
		return fmt.Errorf("%w: it pinned no instance to read", errGenerationBusy)
	}
	switch empty, err := gen.instance.Empty(); {
	case err != nil:
		return fmt.Errorf("%w: read its instance: %w", errGenerationBusy, err)
	case !empty:
		return fmt.Errorf("%w: its instance still holds a process", errGenerationBusy)
	}
	return e.finishDrain(session, gen)
}

func (e *Executor) finishDrain(session uuid.UUID, gen *generation) error {
	drains, ok := e.cfg.Log.(idleDrains)
	if !ok {
		return fmt.Errorf("%w: this log cannot drain an idle generation", errGenerationBusy)
	}
	reporter, err := e.credential()
	if err != nil {
		return err
	}
	drain, err := drains.ConfirmIdle(e.ctx, session, reporter, gen.number)
	switch {
	case errors.Is(err, sessionlog.ErrGenerationDrained):
	case errors.Is(err, sessionlog.ErrNoDrain) || errors.Is(err, sessionlog.ErrNotDrained) || errors.Is(err, sessionlog.ErrFenced):
		head, readErr := e.cfg.Log.Head(e.ctx, session)
		if readErr != nil {
			return fmt.Errorf("executor: read the session: %w", readErr)
		}
		entry := head.Reapers[reporter.ExecutorID+"/"+reporter.Incarnation.String()]
		drained := entry.DrainedGeneration == gen.number
		if !drained && !entry.Fenced && entry.Generation == gen.number && !slices.Contains(entry.Lost, gen.number) {
			return fmt.Errorf("%w: %w", errGenerationBusy, err)
		}
		e.retireReaper(session, gen, drained)
		return nil
	case err != nil:
		return err
	default:
		e.markDraining(session, gen)
		if err := e.answerIdle(session, reporter, gen, drain); err != nil {
			if errors.Is(err, errGenerationBusy) {
				return err
			}
			switch exited, why := reaperExited(gen); {
			case why != nil:
				return fmt.Errorf("%w; whether its reaper exited is not known: %w", err, why)
			case !exited:
				return err
			}
			return e.loseDrained(session, gen, err)
		}
	}
	e.retireReaper(session, gen, true)
	return nil
}

func (e *Executor) settleDrain(session uuid.UUID, s *sessionState) {
	s.mu.Lock()
	gen := s.gen
	if s.dead || s.draining == nil || s.uses > 0 || s.closing != nil || gen == nil {
		s.mu.Unlock()
		return
	}
	closing := make(chan struct{})
	s.closing = closing
	s.mu.Unlock()

	err := e.closesHold(session, gen)
	if err == nil {
		err = e.finishDrain(session, gen)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.closing = nil
	close(closing)
	if err != nil {
		e.retryDrain(session, err)
		return
	}
	s.gen = nil
	e.dropStateLocked(session, s)
}

func (e *Executor) retryDrain(session uuid.UUID, cause error) {
	if !errors.Is(cause, errGenerationBusy) {
		e.cfg.Logf("executor: finish session %s's drain: %v", session, cause)
	}
	e.generationsMu.Lock()
	defer e.generationsMu.Unlock()
	e.scheduleIdleLocked(session, e.cfg.IdleRelease, true, cause)
}

func (e *Executor) retireReaper(session uuid.UUID, gen *generation, drained bool) {
	if gen.reaper == nil {
		_ = gen.launcher.Close()
		if gen.instance != nil {
			_ = gen.instance.Close()
		}
		e.cfg.Logf("executor: session %s's drained generation %d has a reaper this process did not start; it is left to end itself", session, gen.number)
		return
	}
	ended := endReaper(gen)
	if ended != nil {
		e.cfg.Logf("executor: end session %s's drained reaper of generation %d: %v", session, gen.number, ended)
	}
	e.removeReaperState(session, gen)
	if drained && ended == nil && gen.scope == scopeDelegated && gen.instance != nil {
		e.removeGenerationCgroup(session, gen.number)
	}
}

func (e *Executor) retireDrained(session uuid.UUID, gen *generation) {
	s := e.heldState(session)
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.dead || s.gen != gen || s.closing != nil {
		s.mu.Unlock()
		return
	}
	closing := make(chan struct{})
	s.closing = closing
	s.mu.Unlock()

	if err := e.closesHold(session, gen); err != nil {
		s.mu.Lock()
		s.closing = nil
		close(closing)
		s.mu.Unlock()
		e.retryDrain(session, err)
		return
	}
	e.retireReaper(session, gen, true)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen, s.uses, s.closing = nil, 0, nil
	close(closing)
	if s.draining != nil {
		close(s.draining)
		s.draining = nil
	}
	e.unidle(session)
}

func (e *Executor) answerIdle(session uuid.UUID, reporter sessionlog.ExecutorCredential, gen *generation, drain sessionlog.Drain) error {
	if err := gen.launcher.Seal(); err != nil {
		return fmt.Errorf("executor: seal generation %d's admission: %w", gen.number, err)
	}
	seen, err := gen.launcher.Report(reaper.Challenge{
		DrainID:    drain.DrainID.String(),
		Cutoff:     drain.Cutoff,
		Generation: drain.Generation,
		RequestSeq: drain.RequestSeq,
		InstanceID: gen.cgroupID,
	}, gen.number, drain.RequestSeq)
	if err != nil {
		return fmt.Errorf("executor: generation %d's challenged observation: %w", gen.number, err)
	}
	if !seen.Empty {
		return fmt.Errorf("%w: its reaper reads a call of generation %d still running", errGenerationBusy, gen.number)
	}
	ended, err := event.New(event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
		Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
		Generation:  gen.number,
		Cutoff:      drain.Cutoff,
		Scope:       string(gen.scope),
		CgroupID:    gen.cgroupID,
		RequestSeq:  drain.RequestSeq,
		DrainID:     &drain.DrainID,
	})
	if err != nil {
		return fmt.Errorf("executor: %w", err)
	}
	if _, err := e.cfg.Log.AppendEvidence(e.ctx, session, reporter, ended); err != nil {
		return fmt.Errorf("executor: append the evidence that generation %d drained: %w", gen.number, err)
	}
	return nil
}

func (e *Executor) idleByLog(session uuid.UUID, gen *generation) error {
	reporter, err := e.credential()
	if err != nil {
		return err
	}
	head, err := e.cfg.Log.Head(e.ctx, session)
	if err != nil {
		return fmt.Errorf("executor: read the session: %w", err)
	}
	switch {
	case len(head.StopPending) > 0:
		return fmt.Errorf("%w: a stop is pending", errGenerationBusy)
	case head.OpenTurn != 0:
		return fmt.Errorf("%w: turn %d is open", errGenerationBusy, head.OpenTurn)
	case len(head.OpenCalls) > 0:
		return fmt.Errorf("%w: %d calls are open", errGenerationBusy, len(head.OpenCalls))
	}
	if recorded := head.Reapers[reporter.ExecutorID+"/"+reporter.Incarnation.String()].Generation; recorded != gen.number {
		return fmt.Errorf("%w: the log records generation %d, and this executor holds %d", errGenerationBusy, recorded, gen.number)
	}
	open, err := e.cfg.Log.OpenLaunchTickets(e.ctx, session, reporter.ExecutorID, reporter.Incarnation)
	if err != nil {
		return err
	}
	held := 0
	for _, t := range open {
		if t.Generation == gen.number {
			held++
		}
	}
	if held > 0 {
		return fmt.Errorf("%w: %d launch rights of generation %d are open", errGenerationBusy, held, gen.number)
	}
	return nil
}

func endReaper(gen *generation) error {
	signalErr := gen.reaper.Process.Signal(syscall.SIGTERM)
	gen.markCollected()
	waited := make(chan error, 1)
	go func() {
		_, err := gen.reaper.Process.Wait()
		waited <- err
	}()
	var err error
	select {
	case err = <-waited:
	case <-time.After(reaperExitBound):
		killErr := gen.reaper.Process.Kill()
		select {
		case err = <-waited:
		case <-time.After(reaperExitBound):
			err = fmt.Errorf("the reaper %d did not exit within %s of SIGKILL (SIGTERM: %v, SIGKILL: %v)",
				gen.reaper.Process.Pid, reaperExitBound, signalErr, killErr)
		}
	}
	_ = gen.launcher.Close()
	return err
}

const (
	lossEnded      = "the executor ended this idle generation's reaper after its last child had exited"
	lossRetried    = "the executor stopped using this idle generation's reaper, and records its loss on a retry"
	lossUnanswered = "the reaper of this draining generation exited before it answered the drain"
)

func (e *Executor) recordLoss(ctx context.Context, session uuid.UUID, number int64, reason string) error {
	reporter, err := e.credential()
	if err != nil {
		return err
	}
	head, err := e.cfg.Log.Head(ctx, session)
	if err != nil {
		return fmt.Errorf("executor: read the session: %w", err)
	}
	if slices.Contains(head.Reapers[reporter.ExecutorID+"/"+reporter.Incarnation.String()].Lost, number) {
		return nil
	}
	lost, err := event.New(event.KindProcessesLost, event.AuthorExecutor, event.ProcessesLost{
		Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
		Generation:  number,
		Reason:      reason,
	})
	if err != nil {
		return err
	}
	if _, err := e.cfg.Log.AppendEvidence(ctx, session, reporter, lost); err != nil && !errors.Is(err, sessionlog.ErrFenced) {
		return fmt.Errorf("executor: record generation %d lost: %w", number, err)
	}
	return nil
}

func (e *Executor) settleOwed(ctx context.Context, session uuid.UUID, s *sessionState) error {
	if err := e.recordLoss(ctx, session, s.gen.number, lossRetried); err != nil {
		return fmt.Errorf("%w: %w", errLossOwed, err)
	}
	e.removeReaperState(session, s.gen)
	s.gen, s.owed = nil, false
	return nil
}

func (e *Executor) removeReaperState(session uuid.UUID, gen *generation) {
	if gen.instance != nil {
		_ = gen.instance.Close()
	}
	reporter, err := e.credential()
	if err != nil {
		return
	}
	dir, work := reaperStateDir(e.cfg.Dir, session, reporter.Incarnation, gen.number), reaperDir(e.cfg.Dir, session)
	if err := e.removeAll(dir); err != nil {
		e.cfg.Logf("executor: remove the state of session %s's ended reaper of generation %d, to retry: %v", session, gen.number, err)
		e.queueLeftover(dir, leftoverTree)
	}
	if err := os.Remove(work); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) {
		e.cfg.Logf("executor: remove session %s's reaper working directory: %v", session, err)
	}
}

func (e *Executor) removeGenerationCgroup(session uuid.UUID, number int64) {
	reporter, err := e.credential()
	if err != nil || e.cfg.CgroupRoot == "" {
		return
	}
	dir := generationCgroup(e.cfg.CgroupRoot, session, reporter.Incarnation, number)
	err = removeCgroup(dir)
	switch {
	case err == nil:
	case errors.Is(err, syscall.EBUSY) || errors.Is(err, syscall.ENOTEMPTY):
		e.cfg.Logf("executor: remove session %s's cgroup of generation %d, to retry: %v", session, number, err)
		e.queueLeftover(dir, leftoverCgroup)
	default:
		e.cfg.Logf("executor: remove session %s's cgroup of generation %d: %v", session, number, err)
	}
}

func removeCgroup(dir string) error {
	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

type leftoverKind int

const (
	leftoverTree leftoverKind = iota
	leftoverCgroup
)

func (e *Executor) queueLeftover(dir string, kind leftoverKind) {
	e.generationsMu.Lock()
	defer e.generationsMu.Unlock()
	if e.leftovers == nil {
		e.leftovers = map[string]leftoverKind{}
	}
	e.leftovers[dir] = kind
}

func (e *Executor) removeAll(dir string) error {
	if e.removeDir != nil {
		return e.removeDir(dir)
	}
	return os.RemoveAll(dir)
}

func (e *Executor) removeLeftover(dir string, kind leftoverKind) error {
	if kind == leftoverCgroup {
		return removeCgroup(dir)
	}
	return e.removeAll(dir)
}

func (e *Executor) retryLeftovers() {
	e.generationsMu.Lock()
	left := maps.Clone(e.leftovers)
	e.generationsMu.Unlock()
	for dir, kind := range left {
		if e.removeLeftover(dir, kind) != nil {
			continue
		}
		e.generationsMu.Lock()
		delete(e.leftovers, dir)
		e.generationsMu.Unlock()
	}
}

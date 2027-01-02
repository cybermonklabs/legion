package driver

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func (s *session) endProcesses(effect core.EndProcesses) error {
	byExecutor := map[string][]event.Incarnation{}
	for _, inc := range effect.Incarnations {
		id, err := uuid.Parse(inc.ID)
		if err != nil {
			return fmt.Errorf("stop request %d: invalid executor incarnation %q: %w", effect.Request, inc.ID, err)
		}
		byExecutor[inc.Executor] = append(byExecutor[inc.Executor], event.Incarnation{ExecutorID: inc.Executor, Incarnation: id})
	}
	unresolved := []event.Incarnation{}
	for _, id := range slices.Sorted(maps.Keys(byExecutor)) {
		wait := 100 * time.Millisecond
		for {
			status, err := s.log().StopStatus(s.ctx(), s.id)
			if err != nil {
				return fmt.Errorf("read stop status: %w", err)
			}
			if !slices.ContainsFunc(status.Pending, func(p sessionlog.PendingStop) bool { return p.Seq == effect.Request }) {
				return s.catchUp()
			}
			active := make([]event.Incarnation, 0, len(byExecutor[id]))
			for _, wanted := range byExecutor[id] {
				if slices.ContainsFunc(status.AwaitingEvidence, func(w sessionlog.EvidenceWait) bool { return w.Incarnation == wanted }) {
					active = append(active, wanted)
				}
			}
			if len(active) == 0 {
				break
			}
			ex, err := s.d.cfg.CurrentExecutor(s.ctx(), id)
			if errors.Is(err, sessionlog.ErrNoExecutor) {
				unresolved = append(unresolved, active...)
				break
			}
			if err == nil {
				ctx, cancel := s.d.cfg.Clock.WithTimeout(s.ctx(), DefaultExecutorCallTimeout)
				outcomes, callErr := ex.EndProcesses(ctx, command.EndProcesses{Session: s.id, RequestSeq: effect.Request})
				cancel()
				err = callErr
				if err == nil {
					for _, inc := range active {
						ended := slices.ContainsFunc(outcomes, func(out command.IncarnationOutcome) bool {
							return out.Incarnation == inc.Incarnation && string(out.Status) == "ended"
						})
						if !ended {
							unresolved = append(unresolved, inc)
						}
					}
					break
				}
			}
			if s.lease.isLost() || s.ctx().Err() != nil {
				return err
			}
			if errors.Is(err, command.ErrNoEvidence) {
				unresolved = append(unresolved, active...)
				break
			}
			if errors.Is(err, sessionlog.ErrStaleReport) || errors.Is(err, sessionlog.ErrFenced) || errors.Is(err, command.ErrStale) {
				fresh, readErr := s.log().StopStatus(s.ctx(), s.id)
				if readErr != nil {
					return fmt.Errorf("read stop status after stale evidence: %w", readErr)
				}
				if !slices.ContainsFunc(fresh.Pending, func(p sessionlog.PendingStop) bool { return p.Seq == effect.Request }) {
					return s.catchUp()
				}
				for _, inc := range active {
					if slices.ContainsFunc(fresh.AwaitingEvidence, func(w sessionlog.EvidenceWait) bool { return w.Incarnation == inc }) {
						unresolved = append(unresolved, inc)
					}
				}
				break
			}
			if err := s.d.cfg.Clock.Sleep(s.ctx(), wait); err != nil {
				return err
			}
			wait = min(wait*2, 5*time.Second)
		}
	}
	return s.write(event.KindEvidenceAsked, event.EvidenceAsked{RequestSeq: effect.Request, Unresolved: unresolved})
}

func (s *session) completeStop(effect core.CompleteStop) error {
	events, err := s.log().Range(s.ctx(), s.id, effect.Request, effect.Request)
	if err != nil {
		return fmt.Errorf("read stop request %d: %w", effect.Request, err)
	}
	if len(events) != 1 || events[0].Kind != event.KindStopRequested {
		return fmt.Errorf("%w: stop request %d is missing", sessionlog.ErrHistory, effect.Request)
	}
	request, err := event.Decode[event.StopRequested](events[0].Body)
	if err != nil {
		return err
	}
	settled := append([]int64{}, effect.Settled...)
	ev, err := event.New(event.KindStopComplete, event.AuthorDriver, event.StopComplete{
		RequestSeq: effect.Request, DeliveryID: request.DeliveryID, SettledInputSeqs: settled,
	})
	if err != nil {
		return err
	}
	if _, err = s.commit(ev); err == nil {
		return s.catchUp()
	}
	if !errors.Is(err, sessionlog.ErrStopNotDone) {
		return err
	}
	before := s.fed
	if err := s.catchUp(); err != nil {
		return err
	}
	s.step(core.CompleteRefused{Request: effect.Request})
	status, err := s.log().StopStatus(s.ctx(), s.id)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(status.Pending, func(p sessionlog.PendingStop) bool { return p.Seq == effect.Request }) {
		return nil
	}
	if len(status.LegacyNamespaces) != 0 {
		s.retryStopsOnNotice = true
		return nil
	}
	head, err := s.log().Head(s.ctx(), s.id)
	if err != nil {
		return err
	}
	if s.fed > before || (status.OpenTurn == 0 && len(status.OpenCalls) == 0 &&
		len(status.AwaitingEvidence) == 0 && len(status.Awaiting) == 0 && !head.CompactPending) {
		s.step(core.RetryStops{})
		return nil
	}
	s.retryStopsOnNotice = true
	return nil
}

func (s *session) retryStopsAfterNotice() error {
	if !s.retryStopsOnNotice {
		return nil
	}
	status, err := s.log().StopStatus(s.ctx(), s.id)
	if err != nil {
		return err
	}
	if len(status.LegacyNamespaces) == 0 {
		s.retryStopsOnNotice = false
		s.step(core.RetryStops{})
	}
	return nil
}

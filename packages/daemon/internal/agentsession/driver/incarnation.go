package driver

import (
	"maps"
	"slices"

	"github.com/google/uuid"

	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// checkIncarnations detects executor restarts and removals without waiting for a new lease.
func (s *session) checkIncarnations() error {
	var byExecutor map[string][]string
	for _, call := range s.state.Calls {
		if call.Placement != core.PlaceExecutor || call.Status != core.Started {
			continue
		}
		id := s.startedOn[call.ID]
		if id == "" {
			continue
		}
		if byExecutor == nil {
			byExecutor = make(map[string][]string)
		}
		byExecutor[id] = append(byExecutor[id], string(call.ID))
	}
	if len(byExecutor) == 0 {
		return nil
	}
	seen, err := s.log().ExecutorIncarnations(s.ctx(), slices.Collect(maps.Keys(byExecutor)))
	if err != nil {
		s.d.cfg.Logger.Warn("driver: read executor incarnations", "session", s.id, "error", err)
		return nil
	}
	for id, calls := range byExecutor {
		incarnation, registered := seen[id]
		// An in-process executor has no row. Once it answered as absent, don't keep asking it.
		if (registered && s.incarnations[id] == incarnation) || (!registered && s.unregistered[id]) {
			continue
		}
		rec, err := s.reconcileOnce(id, calls)
		if err != nil {
			if s.isLost(err) {
				return err
			}
			s.d.cfg.Logger.Warn("driver: reconcile on renewal failed; trying again", "session", s.id, "executor", id, "error", err)
			continue
		}
		if err := s.settle(rec); err != nil {
			return err
		}
		s.recordIncarnation(id, seen)
	}
	return nil
}

// Remember the registry read from before Reconcile: a restart during the command must still be
// visible at the next renewal, even if the executor uses the same address and token.
func (s *session) recordIncarnation(id string, seen map[string]uuid.UUID) {
	if incarnation, ok := seen[id]; ok {
		if s.incarnations == nil {
			s.incarnations = make(map[string]uuid.UUID)
		}
		s.incarnations[id] = incarnation
		delete(s.unregistered, id)
		return
	}
	delete(s.incarnations, id)
	if s.unregistered == nil {
		s.unregistered = make(map[string]bool)
	}
	s.unregistered[id] = true
}

package driver

import (
	"maps"
	"slices"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"

	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func (s *session) checkIncarnations() error {
	head, err := s.log().Head(s.ctx(), s.id)
	if err != nil {
		return err
	}
	var fenced []string
	var byExecutor map[string][]string
	for _, call := range s.state.Calls {
		if call.Placement != core.PlaceExecutor || call.Status != core.Started {
			continue
		}
		if s.callFenced(head, call.ID) {
			fenced = append(fenced, string(call.ID))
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
	if len(fenced) != 0 {
		if err := s.settle(command.Reconciliation{Missing: fenced}); err != nil {
			return err
		}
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

func (s *session) callFenced(head sessionlog.Head, id core.CallID) bool {
	executorID, incarnation := s.startedOn[id], s.startedIncarnation[id]
	if executorID == "" || incarnation == "" {
		return false
	}
	return head.Reapers[executorID+"/"+incarnation].Fenced
}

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

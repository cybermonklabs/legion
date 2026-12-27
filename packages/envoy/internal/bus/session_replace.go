package bus

import (
	"context"
	"maps"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
)

type unreportedReplace struct {
	began     SessionConsumerStart
	candidate string
	suspended bool
}

func (s *SessionConsumers) beganReplace(ctx context.Context, sessionID string, predecessor *jetstream.ConsumerInfo) {
	origin, _ := PullOriginOf(ctx)
	began := SessionConsumerStart{Name: predecessor.Name, Redeliver: predecessor.NumAckPending > 0, RelayID: origin.RelayID, RunID: origin.RunID}.withPrior(predecessor)
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.unreported == nil {
		s.unreported = map[string]unreportedReplace{}
	}
	s.unreported[sessionID] = unreportedReplace{began: began}
}

func (s *SessionConsumers) replaceUnreported(sessionID string) bool {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	_, ok := s.unreported[sessionID]
	return ok
}

func (s *SessionConsumers) forgetReplace(sessionID string) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	delete(s.unreported, sessionID)
}

// ForgetReplacement drops the replacement that a restart of this process began and no call has
// reported, once another process relays the session. That process reports what its own restarts
// replace, and a consumer this process finds later can be one of those.
func (s *SessionConsumers) ForgetReplacement(sessionID string) { s.forgetReplace(sessionID) }

// SuspendReplacements says that this process lost the machine's binding, so another process may
// relay its sessions. Until ResumeReplacements, a consumer this process finds is not taken for the
// recreation of its own unreported replacement. One that its own registration creates still is.
func (s *SessionConsumers) SuspendReplacements() {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	for sessionID, replace := range s.unreported {
		replace.suspended = true
		s.unreported[sessionID] = replace
	}
}

// ResumeReplacements ends the suspension once this process holds the binding again. It keeps the
// suspended replacements where no other process held the binding in between, and drops them
// otherwise.
func (s *SessionConsumers) ResumeReplacements(heldThroughout bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	maps.DeleteFunc(s.unreported, func(_ string, replace unreportedReplace) bool { return replace.suspended && !heldThroughout })
	for sessionID, replace := range s.unreported {
		replace.suspended = false
		s.unreported[sessionID] = replace
	}
}

func (s *SessionConsumers) takeReplace(sessionID string) unreportedReplace {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	replace := s.unreported[sessionID]
	delete(s.unreported, sessionID)
	return replace
}

func (s *SessionConsumers) completing(sessionID string, start SessionConsumerStart) SessionConsumerStart {
	return start.replacing(s.takeReplace(sessionID).began)
}

func (start SessionConsumerStart) replacing(began SessionConsumerStart) SessionConsumerStart {
	start.Redeliver, start.RelayID, start.RunID = began.Redeliver, began.RelayID, began.RunID
	start.PriorDelivered, start.PriorCreated, start.PriorSent = began.PriorDelivered, began.PriorCreated, began.PriorSent
	return start
}

func foundCreated(info *jetstream.ConsumerInfo) SessionConsumerStart {
	return SessionConsumerStart{Created: true, Name: info.Name, StartSeq: info.Config.OptStartSeq, AckFloor: ackFloor(info), CreatedAt: info.Created}
}

func (s *SessionConsumers) takeRecreated(sessionID string, info *jetstream.ConsumerInfo) (SessionConsumerStart, bool) {
	if !s.replaceUnreported(sessionID) {
		return SessionConsumerStart{}, false
	}
	replace := s.takeReplace(sessionID)
	if replace.suspended || info.Created.Equal(replace.began.PriorCreated) {
		return SessionConsumerStart{}, false
	}
	return foundCreated(info).replacing(replace.began), true
}

func (s *SessionConsumers) closeUnanswered(sessionID string, op *consumernames.Op) {
	if op == nil {
		return
	}
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	switch op.Kind {
	case consumernames.OpReplace:
		if s.unreported == nil {
			s.unreported = map[string]unreportedReplace{}
		}
		replace := s.unreported[sessionID]
		replace.candidate = op.Candidate
		s.unreported[sessionID] = replace
	case consumernames.OpCreate:
		if s.unansweredCreates == nil {
			s.unansweredCreates = map[string]string{}
		}
		s.unansweredCreates[sessionID] = op.Candidate
	}
}

func (s *SessionConsumers) closedUnanswered(sessionID string, sel consumernames.Selection, kind consumernames.OpKind) consumernames.Selection {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	candidate, old := s.unansweredCreates[sessionID], ""
	if kind == consumernames.OpReplace {
		if replace := s.unreported[sessionID]; !replace.suspended {
			candidate, old = replace.candidate, replace.began.Name
		}
	} else {
		delete(s.unansweredCreates, sessionID)
	}
	if candidate == "" || sel.Created || sel.Record.Op != nil || sel.Info == nil || sel.Info.Name != candidate {
		return sel
	}
	sel.Created, sel.Completed = true, &consumernames.Op{Kind: kind, Candidate: candidate, Old: old}
	return sel
}

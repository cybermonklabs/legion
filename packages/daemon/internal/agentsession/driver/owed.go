package driver

import (
	"encoding/json"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func (s *session) answerLostSkip() {
	if s.state.Compacting || s.state.Lost || s.head.State == sessionlog.StateEnded || !s.requestUnanswered() {
		return
	}
	s.queue = append(s.queue, core.CompactSkipped{Reason: core.ReasonNothingToCompact})
}

func (s *session) requestUnanswered() bool {
	owed := false
	for _, ev := range s.since {
		switch ev.Kind {
		case event.KindCompactRequested:
			owed = true
		case event.KindCompactionFailed, event.KindSessionEnded:
			owed = false
		case event.KindCheckpoint:
			owed = owed && openCheckpoint(ev.Body)
		}
	}
	return owed
}

func openCheckpoint(body []byte) bool {
	var cp struct {
		Method event.Method `json:"method"`
	}
	return json.Unmarshal(body, &cp) == nil && cp.Method == event.MethodOpen
}

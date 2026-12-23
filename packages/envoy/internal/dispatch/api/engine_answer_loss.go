package api

import (
	"net/http"
	"sync"
)

// EngineAnswerLoss keeps one transport failure per configured request kind for a test process.
type EngineAnswerLoss struct {
	mu    sync.Mutex
	armed map[string]struct{}
}

// NewEngineAnswerLoss arms a process's lost-answer hook. No kinds leaves the hook off.
func NewEngineAnswerLoss(kinds []string) *EngineAnswerLoss {
	if len(kinds) == 0 {
		return nil
	}
	armed := make(map[string]struct{}, len(kinds))
	for _, kind := range kinds {
		armed[kind] = struct{}{}
	}
	return &EngineAnswerLoss{armed: armed}
}

// Call maybeLoseEngineAnswer on the HTTP handler's goroutine before writing the reply, after any
// required post-commit work. Pass committedNow only for a newly committed answer so a replay
// cannot consume an armed loss. The client can retry to read the durable answer.
func (s *server) maybeLoseEngineAnswer(kind string, committedNow bool) {
	loss := s.deps.EngineAnswerLoss
	if !committedNow || !s.deps.TestHooksEnabled || loss == nil {
		return
	}
	loss.mu.Lock()
	_, armed := loss.armed[kind]
	delete(loss.armed, kind)
	loss.mu.Unlock()
	if armed {
		panic(http.ErrAbortHandler)
	}
}

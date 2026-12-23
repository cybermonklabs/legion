package api

import (
	"context"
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

type engineAnswerLossKey struct{}

type engineAnswerWriter struct {
	http.ResponseWriter
	discard bool
}

func (w *engineAnswerWriter) WriteHeader(status int) {
	if !w.discard {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *engineAnswerWriter) Write(body []byte) (int, error) {
	if w.discard {
		return len(body), nil
	}
	return w.ResponseWriter.Write(body)
}

func (w *engineAnswerWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Let keyed writes settle normally. Aborting inside their handler would keep
// the commit mark without the response that a retry needs.
func withEngineAnswerLoss(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &engineAnswerWriter{ResponseWriter: w}
		handler(answer, r.WithContext(context.WithValue(r.Context(), engineAnswerLossKey{}, answer)))
		if answer.discard {
			panic(http.ErrAbortHandler)
		}
	}
}

// Call maybeLoseEngineAnswer on the HTTP handler's goroutine after committing
// a new answer and before writing its headers or body. A replay does not arm a loss.
func (s *server) maybeLoseEngineAnswer(r *http.Request, kind string, committedNow bool) {
	if !committedNow {
		return
	}
	answer, _ := r.Context().Value(engineAnswerLossKey{}).(*engineAnswerWriter)
	if answer == nil {
		return
	}
	loss := s.deps.EngineAnswerLoss
	loss.mu.Lock()
	_, armed := loss.armed[kind]
	delete(loss.armed, kind)
	loss.mu.Unlock()
	if armed {
		answer.discard = true
	}
}

package core

import (
	"context"
	"sync"
)

// Serialize discovery for this issue so the next writer can use the stored answers.
func (s *Server) TakeResultsReadForWriter(ctx context.Context, issue string, limit *resultsReadLimit) (func(), func(), error) {
	for {
		release, err := limit.Take(ctx)
		if err != nil {
			return nil, nil, err
		}
		s.ResultsLearningMu.Lock()
		if err := ctx.Err(); err != nil {
			s.ResultsLearningMu.Unlock()
			release()
			return nil, nil, err
		}
		learning := s.ResultsLearning[issue]
		if learning == nil {
			if s.ResultsLearning == nil {
				s.ResultsLearning = make(map[string]chan struct{})
			}
			done := make(chan struct{})
			s.ResultsLearning[issue] = done
			s.ResultsLearningMu.Unlock()
			return release, sync.OnceFunc(func() {
				s.ResultsLearningMu.Lock()
				delete(s.ResultsLearning, issue)
				close(done)
				s.ResultsLearningMu.Unlock()
			}), nil
		}
		s.ResultsLearningMu.Unlock()
		// Return the slot before waiting for this issue to finish discovery.
		release()
		s.Hooks.BeforeResultsLearningWait(ctx, issue)
		select {
		case <-learning:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}

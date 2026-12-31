package checkkit

import (
	"context"
	"sync"
)

const resultsReadConcurrency = ciHeadReadConcurrency

// The commit-pull prefetch runs before discoveries are stored. Let the next writer
// of this issue start with the stored answers, without sharing a reader or a response.
func (s *Server) takeResultsLearning(ctx context.Context, issue string) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.ResultsLearningMu.Lock()
		learning := s.ResultsLearning[issue]
		if learning == nil {
			if s.ResultsLearning == nil {
				s.ResultsLearning = make(map[string]chan struct{})
			}
			done := make(chan struct{})
			s.ResultsLearning[issue] = done
			s.ResultsLearningMu.Unlock()
			return sync.OnceFunc(func() {
				s.ResultsLearningMu.Lock()
				delete(s.ResultsLearning, issue)
				close(done)
				s.ResultsLearningMu.Unlock()
			}), nil
		}
		s.ResultsLearningMu.Unlock()
		if s.ResultsLearningWait != nil {
			s.ResultsLearningWait(ctx, issue)
		}
		select {
		case <-learning:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (s *Server) storedHeadsReadOn(ctx context.Context, repo, sha string) context.Context {
	if s.StoredHeadsReadContext == nil {
		return ctx
	}
	return s.StoredHeadsReadContext(ctx, repo, sha)
}

package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func (s *Server) PauseContentWrite(ctx context.Context, artifactID string) {
	if hooks, ok := s.Deps.Docs.(DocumentTestHooks); ok {
		hooks.PauseWrite(ctx, artifactID, docs.WritePauseAfterRead)
	}
}

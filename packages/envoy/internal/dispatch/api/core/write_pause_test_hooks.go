//go:build testhooks

package core

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func (s *Server) PauseContentWrite(ctx context.Context, artifactID string) {
	if hooks, ok := s.Deps.Docs.(DocumentTestHooks); ok {
		hooks.PauseWrite(ctx, artifactID, docs.WritePauseAfterRead)
	}
}

func (s *Server) pauseUploadWrite(ctx context.Context, target ArtifactTarget, name string) {
	if !s.Deps.TestHooks.Enabled {
		return
	}
	if found, err := LookupArtifactByNameOrSlug(ctx, s.Deps.Store.Pool, target, name); err == nil {
		s.PauseContentWrite(ctx, found.ID)
	}
}

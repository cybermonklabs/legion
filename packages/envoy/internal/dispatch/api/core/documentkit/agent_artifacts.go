package documentkit

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func lockAgentArtifacts(ctx context.Context, tx pgx.Tx, session string) error {
	if err := store.LockAdvisory(ctx, tx, store.AdvisoryLock{Key: `hashtext('agent-artifacts:' || $1)`, Arg: session}); err != nil {
		return fmt.Errorf("lock the agent's artifacts: %w", err)
	}
	return nil
}

func (s *Server) loadAgentArtifact(ctx context.Context, q core.Queryer, r *http.Request, bySlug artifactSlugLookup) (model.Artifact, error) {
	session, err := core.RequestSessionID(r)
	if err != nil {
		return model.Artifact{}, err
	}
	reads, err := s.ReadsRow(ctx, routing.ProjectPathSession, r)
	if err != nil {
		return model.Artifact{}, err
	}
	if !reads {
		return model.Artifact{}, core.ArtifactNotFound()
	}
	return bySlug(ctx, q, core.ArtifactTarget{Session: session}, r.PathValue("slug"))
}

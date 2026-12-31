package core

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const agentOwnsFilesOnly = "an agent's conversation holds files and images; a document belongs to an issue or a project"

func agentOwnerKey(session string) string {
	return "agent/" + session
}

func RequestSessionID(r *http.Request) (string, error) {
	session := r.PathValue("session_id")
	if !text.IsSessionID(session) {
		return "", Errorf(apicode.InvalidSessionID,
			"session_id %q is not a session id: it must be non-empty and hold no /, ?, #, whitespace, control character or <>\"'`[]|", session)
	}
	return session, nil
}

func lockAgentArtifacts(ctx context.Context, tx pgx.Tx, session string) error {
	if err := store.LockAdvisory(ctx, tx, store.AdvisoryLock{Key: `hashtext('agent-artifacts:' || $1)`, Arg: session}); err != nil {
		return fmt.Errorf("lock the agent's artifacts: %w", err)
	}
	return nil
}

func (target ArtifactTarget) ownsEvents() bool {
	return target.Session == ""
}

func (s *Server) loadAgentArtifact(ctx context.Context, q Queryer, r *http.Request, bySlug artifactSlugLookup) (model.Artifact, error) {
	session, err := RequestSessionID(r)
	if err != nil {
		return model.Artifact{}, err
	}
	reads, err := s.ReadsRow(ctx, ProjectPathSessionForAPI, r)
	if err != nil {
		return model.Artifact{}, err
	}
	if !reads {
		return model.Artifact{}, artifactNotFound()
	}
	return bySlug(ctx, q, ArtifactTarget{Session: session}, r.PathValue("slug"))
}

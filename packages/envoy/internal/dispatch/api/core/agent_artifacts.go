package core

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const agentOwnsFilesOnly = "an agent's conversation holds files and images; a document belongs to an issue or a project"

const (
	agentArtifactByNameOrSlugSQL = `select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + ` where session_id = $1 and $2 in (name, slug)
		order by slug = $2 desc limit 1`
	agentArtifactSlugTakenSQL = `select exists(select 1 from artifacts where session_id = $1 and slug = $2)`
)

func agentOwnerKey(session string) string {
	return "agent/" + session
}

func RequestSessionID(path PathValues) (string, error) {
	session := path.PathValue("session_id")
	if !text.IsSessionID(session) {
		return "", Errorf(apicode.InvalidSessionID,
			"session_id %q is not a session id: it must be non-empty and hold no /, ?, #, whitespace, control character or <>\"'`[]|", session)
	}
	return session, nil
}

func lockAgentArtifacts(ctx context.Context, tx pgx.Tx, session string) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('agent-artifacts:' || $1))`, session); err != nil {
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
	return bySlug(ctx, q, ArtifactTarget{Session: session}, r.PathValue("slug"))
}

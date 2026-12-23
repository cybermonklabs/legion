package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const agentOwnsFilesOnly = "an agent's conversation holds files and images; a document belongs to an issue or a project"

const (
	agentArtifactByNameOrSlugSQL = `select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + ` where session_id = $1 and $2 in (name, slug)
		order by slug = $2 desc limit 1`
	agentArtifactSlugTakenSQL = `select exists(select 1 from artifacts where session_id = $1 and slug = $2)`
	agentArtifactsSQL         = `select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + ` where session_id = $1
		order by created_at desc, id desc limit $2`
)

const agentArtifactsListMax = 100

func agentOwnerKey(session string) string {
	return "agent/" + session
}

func requestSessionID(r *http.Request) (string, error) {
	session := r.PathValue("session_id")
	if !text.IsSessionID(session) {
		return "", errorf(apicode.InvalidSessionID,
			"session_id %q is not a session id: it must be non-empty and hold no /, ?, #, whitespace, control character or <>\"'`[]|", session)
	}
	return session, nil
}

func lockAgentArtifacts(ctx context.Context, tx pgx.Tx, session string) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('agent-artifacts:' || $1))`, session); err != nil {
		return fmt.Errorf("lock the agent's artifacts: %w", err)
	}
	return nil
}

func (target artifactTarget) ownsEvents() bool {
	return target.Session == ""
}

func (s *server) loadAgentArtifact(ctx context.Context, q queryer, r *http.Request, bySlug artifactSlugLookup) (model.Artifact, error) {
	session, err := requestSessionID(r)
	if err != nil {
		return model.Artifact{}, err
	}
	return bySlug(ctx, q, artifactTarget{Session: session}, r.PathValue("slug"))
}

// A caller whose credential proved a session reaches this only for its own conversation: the
// caller gate of the route's callerOwnSession rule refuses another session's path before the
// handler runs (refusesSessionOtherThanProved), so what is left here is the session id's own
// shape, which a caller that does not see every row meets only for a conversation it may read:
// the sight gate answers the 404 of a session nobody has used first, that id's shape included
// (projectPathSession). A person's cookie proves no session and uploads into a conversation it
// may read, which is how a person puts a file in front of an agent.
func (s *server) uploadAgentArtifact(w http.ResponseWriter, r *http.Request) {
	session, err := requestSessionID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.uploadArtifactFor(w, r, artifactTarget{Session: session})
}

func (s *server) listAgentArtifacts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actingPerson(w, r); !ok {
		return
	}
	session, err := requestSessionID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeArtifactList(w, r, agentArtifactsSQL, session, agentArtifactsListMax)
}

package documents

import (
	"net/http"

	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	agentArtifactsSQL = `select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + ` where session_id = $1
		order by created_at desc, id desc limit $2`
)

const agentArtifactsListMax = 100

func (s *Server) uploadAgentArtifact(w http.ResponseWriter, r *http.Request) {
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.UploadArtifactFor(w, r, core.ArtifactTarget{Session: session})
}

func (s *Server) listAgentArtifacts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteArtifactList(w, r, agentArtifactsSQL, session, agentArtifactsListMax)
}

const agentOwnsFilesOnly = "an agent's conversation holds files and images; a document belongs to an issue or a project"

func lockAgentArtifacts(ctx context.Context, tx pgx.Tx, session string) error {
	if err := store.LockAdvisory(ctx, tx, store.AdvisoryLock{Key: `hashtext('agent-artifacts:' || $1)`, Arg: session}); err != nil {
		return fmt.Errorf("lock the agent's artifacts: %w", err)
	}
	return nil
}

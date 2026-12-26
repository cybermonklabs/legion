package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const agentOwnsFilesOnly = "an agent's conversation holds files and images; a document belongs to an issue or a project"

// inConversationSQL leaves out a file that its writer sent to the session without seeing it, for a reader who sees it.
func inConversationSQL(file, session string) string {
	return ` and not (exists (select from agent_sessions seen where seen.id = ` + session + `)
			and exists (select from artifact_versions first where first.artifact_id = ` + file + `.id and first.number = 1
				and first.writer_origin = '` + store.UnseenSessionOrigin + `'))`
}

const agentArtifactSlugTakenSQL = `select exists(select 1 from artifacts where session_id = $1 and slug = $2)`

var (
	agentArtifactByNameOrSlugSQL = `select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + ` where session_id = $1 and $2 in (name, slug)` +
		inConversationSQL("artifacts", "$1") + `
		order by slug = $2 desc, created_at, id limit 1`
	agentArtifactsSQL = `select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + ` where session_id = $1` +
		inConversationSQL("artifacts", "$1") + `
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
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('agent-artifacts:' || $1))`, session); err != nil {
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

func (s *server) withinConversationUpload(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.Method != http.MethodPost || route.Pattern != versionPrefix(route.Version)+"/agents/{session_id}/artifacts" {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		r, viewer, resolved, err := s.requestViewerOf(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		if !resolved || viewer.All || viewer.Open {
			handler(w, r)
			return
		}
		session, err := requestSessionID(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		var sees bool
		if err := s.deps.Store.Pool.QueryRow(asof.WithoutCut(r.Context()), sightSessionStatement,
			session, access.VisibilityArgument(viewer)).Scan(&sees); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !sees {
			writeError(w, r, apicode.NotFound, "session not found")
			return
		}
		handler(w, r)
	}
}

func (s *server) uploadAgentArtifact(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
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

func (s *server) artifactVersionAddress(ctx context.Context, q queryer, r *http.Request, number int) (model.Artifact, error) {
	artifact, err := s.loadArtifactRowForRequest(ctx, q, r)
	if err == nil || !isArtifactNotFound(err) || r.PathValue("key") != "" || number == 0 {
		return artifact, err
	}
	id := r.PathValue("id")
	if session := r.PathValue("session_id"); session != "" {
		if _, err := requestSessionID(r); err != nil {
			return model.Artifact{}, err
		}
		if err := store.AsOwnerIn(ctx, q, store.OwnerReadsVersionAddress, func(addresses store.Queryer) error {
			return addresses.QueryRow(ctx, `select id::text from artifacts where session_id = $1 and slug = $2`,
				session, r.PathValue("slug")).Scan(&id)
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return model.Artifact{}, artifactNotFound()
			}
			return model.Artifact{}, err
		}
	}
	parsed, err := parseArtifactID(id)
	if err != nil {
		return model.Artifact{}, err
	}
	var visible string
	versionErr := q.QueryRow(ctx, `select artifact_id::text from artifact_versions where artifact_id = $1 and number = $2`,
		parsed, number).Scan(&visible)
	if versionErr != nil && !errors.Is(versionErr, pgx.ErrNoRows) {
		return model.Artifact{}, versionErr
	}
	if versionErr != nil {
		return model.Artifact{}, artifactNotFound()
	}
	err = store.AsOwnerIn(ctx, q, store.OwnerReadsVersionAddress, func(addresses store.Queryer) error {
		return addresses.QueryRow(ctx, `
			select id::text, session_id, ref_key, slug, name, kind
			from artifacts where id = $1 and session_id is not null
		`, visible).Scan(&artifact.ID, &artifact.SessionID, &artifact.RefKey, &artifact.Slug, &artifact.Name, &artifact.Kind)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Artifact{}, artifactNotFound()
	}
	return artifact, err
}

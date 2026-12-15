package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// An agent's conversation owns the files and images sent in it (LEGION-541): the third artifact
// owner beside an issue and a project, addressed dispatch://agent/<session id>/artifact/<slug>.
// It holds no document, appends no event and takes no lock but its own. This file is what the
// artifact routes (artifacts.go) do differently for it: its owner key, its upload's lock and
// owner lookups, its upload's missing event, its read by slug, and its list.

// agentOwnsFilesOnly is the refusal of a markdown document uploaded to an agent's conversation.
const agentOwnsFilesOnly = "an agent's conversation holds files and images; a document belongs to an issue or a project"

// agentArtifactByNameOrSlugSQL and agentArtifactSlugTakenSQL are an upload's two lookups by owner
// for an agent's conversation, $1 the session id and $2 the name or the slug, read as
// artifactByNameOrSlugSQL and artifactSlugTakenSQL read theirs. They compare session_id, which
// artifactOwnerKey's session arm is built from, rather than that expression, which no index holds,
// so the partial index artifacts_session_id (0071) serves both lookups every upload makes under the
// conversation's lock instead of a scan of every owner's artifacts.
const (
	agentArtifactByNameOrSlugSQL = `select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + ` where session_id = $1 and $2 in (name, slug)
		order by slug = $2 desc limit 1`
	agentArtifactSlugTakenSQL = `select exists(select 1 from artifacts where session_id = $1 and slug = $2)`
	// agentArtifactsSQL is the conversation's list, $1 the session id and $2 the most rows it
	// answers (agentArtifactsListMax), newest first, id breaking a tie. It compares session_id
	// for the reason the two lookups above do, so the partial index artifacts_session_id (0071),
	// keyed (session_id, created_at), serves it in its own order and stops at the limit rather
	// than a scan of every owner's artifacts.
	agentArtifactsSQL = `select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + ` where session_id = $1
		order by created_at desc, id desc limit $2`
)

// agentArtifactsHeldSQL is agentArtifactsSQL for a viewer that does not see every row, bound at
// $3: it lists only the files that viewer may read (access.DocumentClause), so the limit counts
// none it may not.
var agentArtifactsHeldSQL = `select ` + docs.ArtifactColumns + ` from artifacts` + docs.ArtifactDeletionJoin + ` where session_id = $1
		and ` + access.DocumentClause("artifacts", "$3") + `
		order by created_at desc, id desc limit $2`

// agentArtifactsListMax is the most files and images GET /api/v1/agents/{session_id}/artifacts
// answers: the newest ones, each with its versions. The list is what a reference picker opens
// under an agent's row, and a conversation that has sent more files than a reader scans there
// answers the ones sent last, rather than every file it holds and every version of each. An
// older file is still read by its slug.
const agentArtifactsListMax = 100

// agentOwnerKey is an agent's conversation's owner key, what its artifacts' ref_key holds before
// `/<slug>`: artifactOwnerKey's session arm.
func agentOwnerKey(session string) string {
	return "agent/" + session
}

// requestSessionID is the path's session_id, held to the rule every reference to an agent's
// artifact is (text.IsSessionID), so every owner an upload accepts is one a reference can name.
func requestSessionID(r *http.Request) (string, error) {
	session := r.PathValue("session_id")
	if !text.IsSessionID(session) {
		return "", errorf(apicode.InvalidSessionID,
			"session_id %q is not a session id: it must be non-empty and hold no /, ?, #, whitespace, control character or <>\"'`[]|", session)
	}
	return session, nil
}

// ownerLookup is the query a lookup of the target's artifacts runs, and its $1: the owners'
// ownerQuery with the owner key, or for an agent's conversation agentQuery with the session id.
func (target artifactTarget) ownerLookup(ownerQuery, agentQuery string) (query, owner string) {
	if target.Session != "" {
		return agentQuery, target.Session
	}
	return ownerQuery, target.refPrefix()
}

// lockAgentArtifacts serialises one conversation's uploads for the rest of tx. A conversation is
// no owner with a lock of its own (store.LockOwner), so its uploads take their slugs and version
// numbers one after another under this transaction-scoped advisory lock instead, as an issue's do
// under the issue's owner lock.
func lockAgentArtifacts(ctx context.Context, tx pgx.Tx, session string) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('agent-artifacts:' || $1))`, session); err != nil {
		return fmt.Errorf("lock the agent's artifacts: %w", err)
	}
	return nil
}

// ownsEvents reports whether an upload to the target appends an event. An agent's conversation
// owns none: the event log, the outbox's topics and the live event feed each address an issue, a
// document or a project, so a session's upload appends none, and the message that carries the
// file is the conversation's record of it.
func (target artifactTarget) ownsEvents() bool {
	return target.Session == ""
}

// loadAgentArtifact reads the artifact the request's session_id and slug name. A conversation
// holds no document, so its artifacts are read by slug alone, with no filename falling back to a
// document as an issue's or a project's reference does (loadArtifactByDocumentReference). A file
// a viewer that does not see every row may not read (access.DocumentClause, as it stands now) is
// answered as a slug nobody holds.
func (s *server) loadAgentArtifact(ctx context.Context, q queryer, r *http.Request) (model.Artifact, error) {
	session, err := requestSessionID(r)
	if err != nil {
		return model.Artifact{}, err
	}
	artifact, err := s.loadArtifactByRefKey(ctx, q, agentOwnerKey(session)+"/"+r.PathValue("slug"))
	if err != nil {
		return model.Artifact{}, err
	}
	viewer, held, err := s.heldViewer(r)
	if err != nil {
		return model.Artifact{}, err
	}
	if held {
		readable, err := artifactReadableNow(ctx, q, viewer, artifact.ID)
		if err != nil {
			return model.Artifact{}, err
		}
		if !readable {
			return model.Artifact{}, errorf(apicode.ArtifactNotFound, "artifact not found")
		}
	}
	return artifact, nil
}

// artifactReadableNow reports whether viewer may read the artifact id (access.DocumentClause) as
// it stands now, whatever cut ctx reads at; false for an id no artifact has.
func artifactReadableNow(ctx context.Context, q queryer, viewer model.Viewer, id string) (bool, error) {
	var readable bool
	if err := q.QueryRow(asof.WithoutCut(ctx), `select exists (select 1 from artifacts a where a.id = $1::uuid and `+
		access.DocumentClause("a", "$2")+`)`, id, access.VisibilityArgument(viewer)).Scan(&readable); err != nil {
		return false, fmt.Errorf("read whether the caller may read artifact %s: %w", id, err)
	}
	return readable, nil
}

// POST /api/v1/agents/{session_id}/artifacts
//
// A caller whose credential proved a session reaches this only for its own conversation:
// withinSessionScope refuses another session's path before the handler runs, so what is left
// here is the authentication every route makes and the session id's own shape, which a caller
// that does not see every row meets only for a conversation it may read: the sight gate answers
// the 404 of a session nobody has used first, that id's shape included (projectPathSession).
// A person's cookie proves no session and uploads into a conversation it may read, which is how
// a person puts a file in front of an agent.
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

// GET /api/v1/agents/{session_id}/artifacts
//
// The conversation's newest files and images, at most agentArtifactsListMax of them, newest
// first, each as the read by slug answers it with its versions, which are read for those rows
// alone: what the reference picker lists under an agent's row, so a person can name one by its
// dispatch://agent/<session id>/artifact/<slug> address without having pasted it.
//
// A conversation's files are part of the conversation, so the list admits exactly the callers the
// conversation read GET /api/v1/agents/{session_id}/messages admits: the `person` scope its
// declaration names (OAuthScopes) and actingPerson, which that read opens with too, before the
// path is read.
// `session` therefore means what it means on that read, the session the request acts for, and a
// credential that proved a session is refused one naming another (403 ACTOR_SESSION_MISMATCH).
func (s *server) listAgentArtifacts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actingPerson(w, r); !ok {
		return
	}
	session, err := requestSessionID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	viewer, held, err := s.heldViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if held {
		s.writeArtifactList(w, r, agentArtifactsHeldSQL, session, agentArtifactsListMax, access.VisibilityArgument(viewer))
		return
	}
	s.writeArtifactList(w, r, agentArtifactsSQL, session, agentArtifactsListMax)
}

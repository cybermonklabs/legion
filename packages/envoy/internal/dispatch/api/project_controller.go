package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const projectControllerChanged = "project.controller_changed"

type projectControllerRecord struct {
	Session   *string    `json:"session"`
	WrittenAt *time.Time `json:"written_at"`
	Revision  *int64     `json:"revision" minimum:"0"`
}

type projectControllerState struct {
	projectControllerRecord
	publishedSession *string
}

type projectControllerInput struct {
	Session  json.RawMessage `json:"session" required:"true"`
	Revision json.RawMessage `json:"revision"`
	Actor    *model.Actor    `json:"actor"`
}

type projectControllerChange struct {
	PreviousSession *string   `json:"previous_session"`
	Session         *string   `json:"session"`
	WrittenAt       time.Time `json:"written_at"`
}

func readProjectController(ctx context.Context, q queryer, key string) (projectControllerState, error) {
	var state projectControllerState
	err := q.QueryRow(ctx, `
		select c.session, c.written_at, c.publication_revision, c.published_session
		from projects p left join project_controllers c on c.project_key = p.key
		where p.key = $1
	`, key).Scan(&state.Session, &state.WrittenAt, &state.Revision, &state.publishedSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return projectControllerState{}, errProjectNotFound()
	}
	return state, err
}

// refuseUnseenProject answers nil when actor sees the project key, by the request's one read of
// what it sees (viewerAt, the read the sight gate held this path's project to); errProjectNotFound
// when it does not, since a key no project holds and a private project the caller does not see
// are one answer (project_scope.go); and the read's error where it fails. getProjectController
// and getLegionFence call it.
func (s *server) refuseUnseenProject(ctx context.Context, actor model.Actor, key string) error {
	viewer, err := s.viewerAt(ctx, actor)
	if err != nil {
		return err
	}
	// Sees is sorted by key under collate "C", which is Go's byte order of strings.
	if _, sees := slices.BinarySearch(viewer.Sees, key); !sees {
		return errProjectNotFound()
	}
	return nil
}

func (s *server) getProjectController(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	key := r.PathValue("key")
	// The project is held to the request's one read of what its caller sees (viewerAt), the read
	// the sight gate held this path's project to; the binding is read in a snapshot of its own.
	if err := s.refuseUnseenProject(ctx, actor, key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	state, err := readProjectController(ctx, tx, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, state.projectControllerRecord)
}

func (s *server) putProjectController(w http.ResponseWriter, r *http.Request) {
	input := v2Body[projectControllerInput](r)
	writer, err := s.requestWriter(r, input.Actor)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}

	var session *string
	decoded := len(input.Session) > 0 && json.Unmarshal(input.Session, &session) == nil
	if decoded && session != nil {
		warnOfALoneCR(r, "session", *session)
	}
	if !decoded || (session != nil && (strings.TrimSpace(*session) == "" || strings.TrimSpace(*session) != *session)) {
		writeError(w, r, apicode.InvalidProject, "session must be a non-empty session ID or null")
		return
	}

	key := r.PathValue("key")
	daemon := writer.actor.Proven && credentialProvesSession(writer.actor) &&
		writer.actor.ID == legionDaemonSessionPrefix+key && writer.callerProject == key &&
		writer.credential.Holds(model.ScopeLegionStatus)
	if session != nil && !daemon {
		writeError(w, r, apicode.RoleHolderForbidden,
			"only this project's Legion daemon can publish a controller, with its own broker credential holding legion-status")
		return
	}
	// A clear takes away the controller's P0 writes until the daemon publishes again, so only the
	// daemon, which revokes its own publication, and a person may make one.
	if session == nil && !daemon && !writer.credential.Holds(model.ScopePerson) {
		writeError(w, r, apicode.RoleHolderForbidden,
			"only this project's Legion daemon, with its own broker credential holding legion-status, or a person, with a credential holding the "+
				model.ScopePerson+" scope, can clear its controller")
		return
	}
	// Only the project's daemon can advance the revision. A manual clear ignores it.
	var revision *int64
	if daemon {
		parsed, err := strconv.ParseInt(string(input.Revision), 10, 64)
		if err != nil || parsed < 0 || (parsed == 0 && session != nil) {
			writeError(w, r, apicode.InvalidProject, "invalid controller publication revision")
			return
		}
		revision = &parsed
	}

	ctx := r.Context()
	stored, err := s.storeProjectController(ctx, key, writer, session, revision)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, stored)
}

func (s *server) storeProjectController(ctx context.Context, key string, writer issueWriter, session *string, revision *int64) (projectControllerRecord, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return projectControllerRecord{}, err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(key)); err != nil {
		return projectControllerRecord{}, err
	}
	before, err := readProjectController(ctx, tx, key)
	if err != nil {
		return projectControllerRecord{}, err
	}
	if revision != nil && before.Revision != nil {
		// At the same revision only the same daemon intent is valid, including after a manual clear.
		if *revision < *before.Revision ||
			(*revision == *before.Revision && !stringPointersEqual(before.publishedSession, session)) {
			return before.projectControllerRecord, nil
		}
	}
	changed := !stringPointersEqual(before.Session, session)
	advanced := revision != nil && (before.Revision == nil || *revision > *before.Revision)
	if !changed && !advanced {
		return before.projectControllerRecord, nil
	}
	var stored projectControllerRecord
	if err := tx.QueryRow(ctx, `
		insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
		values ($1, $2::text, case when $3 then clock_timestamp() end,
			$4::bigint, case when $4::bigint is not null then $2::text end)
		on conflict (project_key) do update set
			session = excluded.session,
			written_at = coalesce(excluded.written_at, project_controllers.written_at),
			publication_revision = coalesce(excluded.publication_revision, project_controllers.publication_revision),
			published_session = case when excluded.publication_revision is not null
				then excluded.published_session else project_controllers.published_session end
		returning session, written_at, publication_revision
	`, key, session, changed, revision).Scan(&stored.Session, &stored.WrittenAt, &stored.Revision); err != nil {
		return projectControllerRecord{}, fmt.Errorf("store the controller of %s: %w", key, err)
	}
	if !changed {
		return stored, tx.Commit(ctx)
	}
	event, err := s.appendEvent(ctx, tx, projectOwner(key).event(projectControllerChanged, writer.actor, projectControllerChange{
		PreviousSession: before.Session, Session: stored.Session, WrittenAt: *stored.WrittenAt,
	}))
	if err != nil {
		return projectControllerRecord{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return projectControllerRecord{}, err
	}
	s.publish(ctx, event)
	return stored, nil
}

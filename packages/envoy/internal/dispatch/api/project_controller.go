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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const projectControllerChanged = "project.controller_changed"

type projectControllerRecord struct {
	Session       *string    `json:"session"`
	StatusSession *string    `json:"status_session"`
	WrittenAt     *time.Time `json:"written_at"`
	Revision      *int64     `json:"revision" minimum:"0"`
}

type projectControllerState struct {
	projectControllerRecord
	publishedSession       *string
	publishedStatusSession *string
}

type projectControllerInput struct {
	Session       json.RawMessage `json:"session" required:"true"`
	StatusSession json.RawMessage `json:"status_session"`
	Revision      json.RawMessage `json:"revision"`
	Actor         *model.Actor    `json:"actor"`
}

type projectControllerChange struct {
	PreviousSession *string   `json:"previous_session"`
	Session         *string   `json:"session"`
	WrittenAt       time.Time `json:"written_at"`
}

func readProjectController(ctx context.Context, q queryer, key string) (projectControllerState, error) {
	var state projectControllerState
	err := q.QueryRow(ctx, `
		select c.session, c.status_session, c.written_at, c.publication_revision,
		       c.published_session, c.published_status_session
		from projects p left join project_controllers c on c.project_key = p.key
		where p.key = $1
	`, key).Scan(&state.Session, &state.StatusSession, &state.WrittenAt, &state.Revision,
		&state.publishedSession, &state.publishedStatusSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return projectControllerState{}, errProjectNotFound()
	}
	return state, err
}

// provesProjectDaemon reports whether the writer is project's own Legion daemon, which alone may
// publish the project's controller, write its outage, and mark and roll back its acceptance close.
// A credential that holds the person scope is refused even with the daemon's session: its writes
// are a person's, and a person's close must never become one that the daemon can roll back. The
// credential's own session must be the recorded actor, because a bearer that proves no session
// can name the daemon's session in its body (recordedActor, bearerSessionActor), and only the
// credential issued for that session proves it.
func (writer issueWriter) provesProjectDaemon(project string) bool {
	return writer.actor.Proven && credentialProvesSession(writer.actor) &&
		writer.actor.ID == legionDaemonSessionPrefix+project && writer.callerProject == project &&
		writer.credential.Holds(model.ScopeLegionStatus) && writer.credential.Session == writer.actor.ID &&
		!writer.credential.Holds(model.ScopePerson)
}

const (
	controllerStatusSessionSelect = `select 1 from project_controllers where project_key = $1 and status_session = $2`
	controllerP0SessionSelect     = `select 1 from project_controllers where project_key = $1 and session = $2`
)

func projectStatusControllerMatches(ctx context.Context, q queryer, writer issueWriter, project string) (bool, error) {
	return projectControllerMatches(ctx, q, writer, project, controllerStatusSessionSelect)
}

// The row stays locked until the write commits. A concurrent publication is checked after it commits.
func lockProjectStatusControllerMatch(ctx context.Context, tx pgx.Tx, writer issueWriter, project string) (bool, error) {
	return projectControllerMatches(ctx, tx, writer, project, controllerStatusSessionSelect+` for share`)
}

func projectP0ControllerMatches(ctx context.Context, q queryer, writer issueWriter, project string) (bool, error) {
	return projectControllerMatches(ctx, q, writer, project, controllerP0SessionSelect)
}

func lockProjectP0ControllerMatch(ctx context.Context, tx pgx.Tx, project, session string) (bool, error) {
	return queryProjectControllerMatch(ctx, tx, controllerP0SessionSelect+` for share`, project, session)
}

func projectControllerMatches(ctx context.Context, q queryer, writer issueWriter, project, statement string) (bool, error) {
	if !writer.actor.Proven || !credentialProvesSession(writer.actor) ||
		(writer.callerProject != "" && writer.callerProject != project) {
		return false, nil
	}
	return queryProjectControllerMatch(ctx, q, statement, project, writer.actor.ID)
}

func queryProjectControllerMatch(ctx context.Context, q queryer, statement, project, session string) (bool, error) {
	var matched int
	err := q.QueryRow(ctx, statement, project, session).Scan(&matched)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check the controller of %s: %w", project, err)
	}
	return true, nil
}

func (s *server) getProjectController(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	key := r.PathValue("key")
	// What the caller sees is read first in the binding's snapshot, on its own connection, so the
	// project is held to that snapshot's grants: a project the caller lost after the sight gate's
	// read answers as one that does not exist, and no binding written since is read for it.
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	viewer, err := access.Resolve(ctx, tx, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !slices.Contains(viewer.Sees, key) {
		s.writeHandlerError(w, r, errProjectNotFound())
		return
	}
	state, err := readProjectController(ctx, tx, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, state.projectControllerRecord)
}

// controllerPublicationRefusal is the refusal of a publication by a writer that is not the
// project's daemon: a person's, which the handler refuses, and every other writer's, which the
// caller rule refuses (refuseControllerWriter).
const controllerPublicationRefusal = "only this project's Legion daemon can publish a controller, with its own broker credential holding legion-status"

// controllerSessions is the session and the status session input, a controller write's body,
// names (controllerSessionInput), the session standing in for the status session where the body
// names none: an older publisher identifies its controller only through its P0 binding. invalid is
// the refusal of a body whose sessions cannot bind a controller, and "" for one whose can: both
// null clear it.
func controllerSessions(r *http.Request, input projectControllerInput) (session, statusSession *string, invalid string) {
	session, valid := controllerSessionInput(r, "session", input.Session)
	if !valid {
		return nil, nil, "session must be a non-empty session ID or null"
	}
	statusSession = session
	if len(input.StatusSession) != 0 {
		if statusSession, valid = controllerSessionInput(r, "status_session", input.StatusSession); !valid {
			return nil, nil, "status_session must be a non-empty session ID or null"
		}
	}
	if session != nil && statusSession != nil && *session != *statusSession {
		return nil, nil, "session and status_session must name the same controller when both are non-null"
	}
	return session, statusSession, ""
}

// controllerClears is whether input, a controller write's body, clears the controller: both its
// sessions are null (controllerSessions).
func controllerClears(r *http.Request, input projectControllerInput) bool {
	session, statusSession, invalid := controllerSessions(r, input)
	return invalid == "" && session == nil && statusSession == nil
}

// refuseControllerWriter is callerProjectController's refusal of a writer that is neither the
// project's daemon nor a person (gateProjectController), in the words of the write its body asks
// for: a clear's where the body the decoder read clears the controller (controllerClears), and a
// publication's otherwise.
func refuseControllerWriter(_ *server, w http.ResponseWriter, r *http.Request, rule callerRule) {
	message := controllerPublicationRefusal
	if decoded, ok := decodedV2(r); ok && decoded.bodyRead {
		if input, ok := decoded.body.(projectControllerInput); ok && controllerClears(r, input) {
			message = "only this project's Legion daemon, with its own broker credential holding legion-status, or a person, with a credential holding the " +
				model.ScopePerson + " scope, can clear its controller"
		}
	}
	writeError(w, r, rule.refusalCode(), message)
}

// controllerSessionInput refuses a blank session and one with surrounding blanks. Each controller
// check matches the stored session exactly against the writer's proven session, so a stored blank
// would bind no writer, and a trimmed session would bind one that the publisher did not send.
func controllerSessionInput(r *http.Request, field string, raw json.RawMessage) (*string, bool) {
	var session *string
	if err := json.Unmarshal(raw, &session); err != nil {
		return nil, false
	}
	if session != nil {
		warnOfALoneCR(r, field, *session)
		trimmed := strings.TrimSpace(*session)
		if trimmed == "" || trimmed != *session {
			return nil, false
		}
	}
	return session, true
}

// putProjectController answers PUT /projects/{key}/controller at both versions. Its caller rule
// (callerProjectController) has admitted only the project's daemon and a credential that holds
// person before the handler runs; a publication, which binds a session or a status session, is the
// daemon's alone, so a person's is refused here.
func (s *server) putProjectController(w http.ResponseWriter, r *http.Request) {
	input := v2Body[projectControllerInput](r)
	writer, err := s.requestWriter(r, input.Actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}

	session, statusSession, invalid := controllerSessions(r, input)
	if invalid != "" {
		writeError(w, r, apicode.InvalidProject, invalid)
		return
	}

	key := r.PathValue("key")
	daemon := writer.provesProjectDaemon(key)
	bindsController := session != nil || statusSession != nil
	if bindsController && !daemon {
		writeError(w, r, apicode.RoleHolderForbidden, controllerPublicationRefusal)
		return
	}
	// Only the project's daemon can advance the revision. A manual clear ignores it.
	var revision *int64
	if daemon {
		parsed, err := strconv.ParseInt(string(input.Revision), 10, 64)
		if err != nil || parsed < 0 || (parsed == 0 && bindsController) {
			writeError(w, r, apicode.InvalidProject, "invalid controller publication revision")
			return
		}
		revision = &parsed
	}

	ctx := r.Context()
	stored, err := s.storeProjectController(ctx, key, writer, session, statusSession, revision)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, stored)
}

func (s *server) storeProjectController(ctx context.Context, key string, writer issueWriter, session, statusSession *string, revision *int64) (projectControllerRecord, error) {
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
			(*revision == *before.Revision &&
				(!stringPointersEqual(before.publishedSession, session) || !stringPointersEqual(before.publishedStatusSession, statusSession))) {
			return before.projectControllerRecord, nil
		}
	}
	p0Changed := !stringPointersEqual(before.Session, session)
	advanced := revision != nil && (before.Revision == nil || *revision > *before.Revision)
	if !p0Changed && stringPointersEqual(before.StatusSession, statusSession) && !advanced {
		return before.projectControllerRecord, nil
	}
	var stored projectControllerRecord
	if err := tx.QueryRow(ctx, `
		insert into project_controllers
			(project_key, session, status_session, written_at, publication_revision, published_session, published_status_session)
		values ($1, $2::text, $3::text, case when $4 then clock_timestamp() end,
			$5::bigint, case when $5::bigint is not null then $2::text end,
			case when $5::bigint is not null then $3::text end)
		on conflict (project_key) do update set
			session = excluded.session,
			status_session = excluded.status_session,
			written_at = coalesce(excluded.written_at, project_controllers.written_at),
			publication_revision = coalesce(excluded.publication_revision, project_controllers.publication_revision),
			published_session = case when excluded.publication_revision is not null
				then excluded.published_session else project_controllers.published_session end,
			published_status_session = case when excluded.publication_revision is not null
				then excluded.published_status_session else project_controllers.published_status_session end
		returning session, status_session, written_at, publication_revision
	`, key, session, statusSession, p0Changed, revision).Scan(&stored.Session, &stored.StatusSession, &stored.WrittenAt, &stored.Revision); err != nil {
		return projectControllerRecord{}, fmt.Errorf("store the controller of %s: %w", key, err)
	}
	if !p0Changed {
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

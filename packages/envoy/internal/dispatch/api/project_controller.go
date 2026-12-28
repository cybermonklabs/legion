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
	ctx := withRequestViewer(r.Context(), actor)
	key := r.PathValue("key")
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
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
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	record, err := s.shownController(ctx, state.projectControllerRecord)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, record)
}

func (s *server) shownController(ctx context.Context, record projectControllerRecord, sent ...*string) (projectControllerRecord, error) {
	named := func(session *string) bool {
		return slices.ContainsFunc(sent, func(id *string) bool { return id != nil && *id == *session })
	}
	stored := make([]**string, 0, 2)
	var ids []string
	for _, session := range [...]**string{&record.Session, &record.StatusSession} {
		if *session != nil && !named(*session) {
			stored, ids = append(stored, session), append(ids, **session)
		}
	}
	shown, err := s.shownSessions(ctx, ids)
	if err != nil {
		return projectControllerRecord{}, err
	}
	for _, session := range stored {
		if !shown(**session) {
			*session = nil
		}
	}
	return record, nil
}

func (s *server) projectKeyedController(ctx context.Context, body []byte) ([]byte, bool, error) {
	var kept projectControllerRecord
	if err := json.Unmarshal(body, &kept); err != nil {
		return nil, false, fmt.Errorf("read a kept controller answer: %w", err)
	}
	var session, statusSession *string
	if decoded, read := ctx.Value(v2RequestKey{}).(*v2Request); read {
		if input, ok := decoded.body.(projectControllerInput); ok {
			_ = json.Unmarshal(input.Session, &session)
			_ = json.Unmarshal(input.StatusSession, &statusSession)
		}
	}
	shown, err := s.shownController(ctx, kept, session, statusSession)
	if err != nil || stringPointersEqual(shown.Session, kept.Session) && stringPointersEqual(shown.StatusSession, kept.StatusSession) {
		return body, false, err
	}
	projected, err := json.Marshal(shown)
	return projected, true, err
}

const controllerPublicationRefusal = "only this project's Legion daemon can publish a controller, with its own broker credential holding legion-status"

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

func controllerClears(r *http.Request, input projectControllerInput) bool {
	session, statusSession, invalid := controllerSessions(r, input)
	return invalid == "" && session == nil && statusSession == nil
}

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
	if stored, err = s.shownController(ctx, stored, session, statusSession); err != nil {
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

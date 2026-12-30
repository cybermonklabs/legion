package api

import (
	"context"
	"encoding/json"

	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

type projectControllerChange struct {
	PreviousSession *string   `json:"previous_session"`
	Session         *string   `json:"session"`
	WrittenAt       time.Time `json:"written_at"`
}

func readProjectController(ctx context.Context, q core.Queryer, key string) (projectControllerState, error) {
	var state projectControllerState
	err := q.QueryRow(ctx, `
		select c.session, c.status_session, c.written_at, c.publication_revision,
		       c.published_session, c.published_status_session
		from projects p left join project_controllers c on c.project_key = p.key
		where p.key = $1
	`, key).Scan(&state.Session, &state.StatusSession, &state.WrittenAt, &state.Revision,
		&state.publishedSession, &state.publishedStatusSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return projectControllerState{}, core.ErrProjectNotFound()
	}
	return state, err
}

func (s *server) getProjectController(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := core.WithRequestViewer(r.Context(), actor)
	key := r.PathValue("key")
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !slices.Contains(viewer.Sees, key) {
		s.WriteHandlerError(w, r, core.ErrProjectNotFound())
		return
	}
	state, err := readProjectController(ctx, tx, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	record, err := s.shownController(ctx, state.projectControllerRecord)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	core.WriteJSON(w, http.StatusOK, record)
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
	shown, err := s.ShownSessions(ctx, ids)
	if err != nil {
		return projectControllerRecord{}, fmt.Errorf("read which controller sessions the caller sees: %w", err)
	}
	for _, session := range stored {
		if !shown(**session) {
			*session = nil
		}
	}
	return record, nil
}

// ProjectKeyedController gives body, the kept answer of a repeated controller write, as ctx's reader may see it now, and
// whether that changed it. The sessions that the repeated request sends itself stay.
func (s *server) ProjectKeyedController(ctx context.Context, body []byte) ([]byte, bool, error) {
	var kept struct {
		projectControllerRecord
		Recipients json.RawMessage `json:"write_recipients,omitempty"`
	}
	if err := json.Unmarshal(body, &kept); err != nil {
		return nil, false, fmt.Errorf("read a kept controller answer: %w", err)
	}
	var session, statusSession *string
	if decoded, read := ctx.Value(core.V2RequestKey{}).(*core.V2Request); read {
		if input, ok := decoded.Body.(core.ProjectControllerInput); ok {
			_ = json.Unmarshal(input.Session, &session)
			_ = json.Unmarshal(input.StatusSession, &statusSession)
		}
	}
	shown, err := s.shownController(ctx, kept.projectControllerRecord, session, statusSession)
	if err != nil || core.StringPointersEqual(shown.Session, kept.Session) && core.StringPointersEqual(shown.StatusSession, kept.StatusSession) {
		return body, false, err
	}
	kept.projectControllerRecord = shown
	projected, err := json.Marshal(kept)
	return projected, true, err
}

func (s *server) putProjectController(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[core.ProjectControllerInput](r)
	writer, err := s.RequestWriter(r, input.Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}

	session, statusSession, invalid := core.ControllerSessions(r, input)
	if invalid != "" {
		core.WriteError(w, r, apicode.InvalidProject, invalid)
		return
	}

	key := r.PathValue("key")
	daemon := writer.ProvesProjectDaemon(key)
	bindsController := session != nil || statusSession != nil
	if bindsController && !daemon {
		core.WriteError(w, r, apicode.RoleHolderForbidden, core.ControllerPublicationRefusal)
		return
	}
	var revision *int64
	if daemon {
		parsed, err := strconv.ParseInt(string(input.Revision), 10, 64)
		if err != nil || parsed < 0 || (parsed == 0 && bindsController) {
			core.WriteError(w, r, apicode.InvalidProject, "invalid controller publication revision")
			return
		}
		revision = &parsed
	}

	ctx := r.Context()
	stored, err := s.storeProjectController(ctx, key, writer, session, statusSession, revision)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if stored, err = s.shownController(ctx, stored, session, statusSession); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, stored)
}

func (s *server) storeProjectController(ctx context.Context, key string, writer core.IssueWriter, session, statusSession *string, revision *int64) (projectControllerRecord, error) {
	tx, err := s.Begin(ctx)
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
				(!core.StringPointersEqual(before.publishedSession, session) || !core.StringPointersEqual(before.publishedStatusSession, statusSession))) {
			return before.projectControllerRecord, nil
		}
	}
	p0Changed := !core.StringPointersEqual(before.Session, session)
	advanced := revision != nil && (before.Revision == nil || *revision > *before.Revision)
	if !p0Changed && core.StringPointersEqual(before.StatusSession, statusSession) && !advanced {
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
	event, err := s.AppendEvent(ctx, tx, core.ProjectOwner(key).Event(core.ProjectControllerChangedEvent, writer.Actor, projectControllerChange{
		PreviousSession: before.Session, Session: stored.Session, WrittenAt: *stored.WrittenAt,
	}))
	if err != nil {
		return projectControllerRecord{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return projectControllerRecord{}, err
	}
	s.Publish(ctx, event)
	return stored, nil
}

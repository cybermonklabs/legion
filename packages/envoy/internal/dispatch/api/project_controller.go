package api

import (
	"context"

	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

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

func (s *server) refuseUnseenProject(ctx context.Context, actor model.Actor, key string) error {
	viewer, err := s.ViewerAt(ctx, actor)
	if err != nil {
		return err
	}
	if _, sees := slices.BinarySearch(viewer.Sees, key); !sees {
		return core.ErrProjectNotFound()
	}
	return nil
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
	ctx := r.Context()
	key := r.PathValue("key")
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	viewer, err := access.Resolve(ctx, tx, actor)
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
	w.Header().Set("Cache-Control", "private, no-store")
	routing.WriteJSON(w, http.StatusOK, state.projectControllerRecord)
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
	routing.WriteJSON(w, http.StatusOK, stored)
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
	event, err := s.AppendEvent(ctx, tx, core.ProjectOwner(key).Event(projectControllerChanged, writer.Actor, projectControllerChange{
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

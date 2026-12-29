package api

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type userAskSnooze struct {
	SnoozedUntil string `json:"snoozed_until"`
}

type askSnoozeInput struct {
	SnoozedUntil *string `json:"snoozed_until" required:"true"`
}

func (s *server) putAskSnooze(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	askID, err := parseAskID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var input askSnoozeInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.SnoozedUntil == nil {
		writeError(w, r, apicode.SnoozeInput, "snoozed_until is required")
		return
	}
	snoozedUntil, err := time.Parse(time.RFC3339, *input.SnoozedUntil)
	if err != nil {
		writeError(w, r, apicode.SnoozeInput, "snoozed_until must be an RFC3339 timestamp")
		return
	}
	var stored time.Time
	var event *model.Event
	tx, err := s.beginMarkInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		stored, event, err = s.snoozeAskIn(ctx, tx, actor, askID, snoozedUntil)
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := s.commitAskSnooze(r.Context(), tx, event); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, userAskSnooze{SnoozedUntil: timestampValue(stored)})
}

func (s *server) snoozeAskIn(ctx context.Context, tx pgx.Tx, actor model.Actor, askID string, snoozedUntil time.Time) (time.Time, *model.Event, error) {
	var future bool
	var project *string
	if err := tx.QueryRow(ctx, `select $2::timestamptz > now(), (`+askProjectRead+`)`, askID, snoozedUntil).Scan(&future, &project); err != nil {
		return time.Time{}, nil, err
	}
	if !future {
		return time.Time{}, nil, errorf(apicode.SnoozeInput, "snoozed_until must be in the future")
	}
	if project == nil || hidesID(ctx, askID) {
		return time.Time{}, nil, errorf(apicode.NotFound, "no ask %s", askID)
	}
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(*project)); err != nil {
		return time.Time{}, nil, err
	}
	var stored, previous *time.Time
	if err := tx.QueryRow(ctx, `
		with previous as (
			select snoozed_until from user_ask_snooze where login = $1 and ask_id = $2
		), snoozed as (
			insert into user_ask_snooze (login, ask_id, snoozed_until)
			select $1, id, $3::timestamptz from asks where id = $2
			on conflict (login, ask_id) do update set snoozed_until = excluded.snoozed_until
			returning snoozed_until
		)
		select (select snoozed_until from snoozed), (select snoozed_until from previous)
	`, model.CanonicalLogin(actor.ID), askID, snoozedUntil).Scan(&stored, &previous); err != nil {
		return time.Time{}, nil, err
	}
	if stored == nil {
		return time.Time{}, nil, errorf(apicode.NotFound, "no ask %s", askID)
	}
	if previous != nil && previous.Equal(*stored) {
		return *stored, nil, nil
	}
	event := askSnoozeEvent(actor, *project)
	return *stored, &event, nil
}

func (s *server) deleteAskSnooze(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	askID, err := parseAskID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var event *model.Event
	tx, err := s.beginMarkInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		event, err = s.unsnoozeAskIn(ctx, tx, actor, askID)
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := s.commitAskSnooze(r.Context(), tx, event); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) unsnoozeAskIn(ctx context.Context, tx pgx.Tx, actor model.Actor, askID string) (*model.Event, error) {
	if hidesID(ctx, askID) {
		return nil, nil
	}
	var project *string
	if err := tx.QueryRow(ctx, `select (`+askProjectRead+`)`, askID).Scan(&project); err != nil || project == nil {
		return nil, err
	}
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(*project)); err != nil {
		return nil, err
	}
	removed, err := tx.Exec(ctx, `
		delete from user_ask_snooze where login = $1 and ask_id = $2
	`, model.CanonicalLogin(actor.ID), askID)
	if err != nil || removed.RowsAffected() == 0 {
		return nil, err
	}
	event := askSnoozeEvent(actor, *project)
	return &event, nil
}

func (s *server) commitAskSnooze(ctx context.Context, tx pgx.Tx, event *model.Event) error {
	if event == nil {
		return tx.Commit(ctx)
	}
	written, err := s.appendEvent(ctx, tx, *event)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return err
	}
	s.publish(ctx, written)
	return nil
}

const askProjectRead = `
	select coalesce(i.project_key, ar.project_key)
	from asks a
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id
	where a.id = $1`

func readAskProject(ctx context.Context, q queryer, id string) (string, error) {
	var project *string
	if err := q.QueryRow(ctx, askProjectRead, id).Scan(&project); err != nil {
		return "", err
	}
	if project == nil {
		return "", nil
	}
	return *project, nil
}

func askSnoozeEvent(actor model.Actor, project string) model.Event {
	return projectOwner(project).event("user_state.updated", actor, map[string]any{
		"login":   model.CanonicalLogin(actor.ID),
		"changed": []string{"snoozed"},
	})
}

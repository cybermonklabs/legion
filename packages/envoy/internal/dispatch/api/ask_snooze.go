package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type askSnoozeInput struct {
	SnoozedUntil *string `json:"snoozed_until" required:"true"`
}

func (s *server) putAskSnooze(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	askID, err := core.ParseAskID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var input askSnoozeInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.SnoozedUntil == nil {
		core.WriteError(w, r, apicode.SnoozeInput, "snoozed_until is required")
		return
	}
	snoozedUntil, err := time.Parse(time.RFC3339, *input.SnoozedUntil)
	if err != nil {
		core.WriteError(w, r, apicode.SnoozeInput, "snoozed_until must be an RFC3339 timestamp")
		return
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	stored, event, err := s.snoozeAskIn(r.Context(), tx, actor, askID, snoozedUntil)
	if err == nil {
		err = s.commitAskSnooze(r.Context(), tx, event)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.UserAskSnooze{SnoozedUntil: core.TimestampValue(stored)})
}

func (s *server) snoozeAskIn(ctx context.Context, tx pgx.Tx, actor model.Actor, askID string, snoozedUntil time.Time) (time.Time, *model.Event, error) {
	var future bool
	var project *string
	if err := tx.QueryRow(ctx, `select $2::timestamptz > now(), (`+core.AskProjectRead+`)`, askID, snoozedUntil).Scan(&future, &project); err != nil {
		return time.Time{}, nil, err
	}
	if !future {
		return time.Time{}, nil, core.Errorf(apicode.SnoozeInput, "snoozed_until must be in the future")
	}
	if project == nil || core.HidesID(ctx, askID) {
		return time.Time{}, nil, core.Errorf(apicode.NotFound, "no ask %s", askID)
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
		return time.Time{}, nil, core.Errorf(apicode.NotFound, "no ask %s", askID)
	}
	if previous != nil && previous.Equal(*stored) {
		return *stored, nil, nil
	}
	event := askSnoozeEvent(actor, *project)
	return *stored, &event, nil
}

func (s *server) deleteAskSnooze(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	askID, err := core.ParseAskID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	event, err := s.unsnoozeAskIn(r.Context(), tx, actor, askID)
	if err == nil {
		err = s.commitAskSnooze(r.Context(), tx, event)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) unsnoozeAskIn(ctx context.Context, tx pgx.Tx, actor model.Actor, askID string) (*model.Event, error) {
	if core.HidesID(ctx, askID) {
		return nil, nil
	}
	var project *string
	if err := tx.QueryRow(ctx, `select (`+core.AskProjectRead+`)`, askID).Scan(&project); err != nil || project == nil {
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
	written, err := s.AppendEvent(ctx, tx, *event)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return err
	}
	s.Publish(ctx, written)
	return nil
}

func askSnoozeEvent(actor model.Actor, project string) model.Event {
	return core.ProjectOwner(project).Event("user_state.updated", actor, map[string]any{
		"login":   model.CanonicalLogin(actor.ID),
		"changed": []string{"snoozed"},
	})
}

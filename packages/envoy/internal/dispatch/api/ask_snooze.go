package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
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
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	stored, event, err := s.snoozeAskIn(r.Context(), tx, actor, askID, snoozedUntil)
	if err == nil {
		err = s.commitAskSnooze(r.Context(), tx, event)
	}
	if err != nil {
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
	lock, err := store.HoldOwner(ctx, tx, store.ProjectOwner(*project))
	if err != nil {
		return time.Time{}, nil, err
	}
	stored, previous, err := asks.Snooze(ctx, tx, lock, *project, model.CanonicalLogin(actor.ID), askID, snoozedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil, errorf(apicode.NotFound, "no ask %s", askID)
	}
	if err != nil {
		return time.Time{}, nil, err
	}
	if previous != nil && previous.Equal(stored) {
		return stored, nil, nil
	}
	event := askSnoozeEvent(actor, *project)
	return stored, &event, nil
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
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	event, err := s.unsnoozeAskIn(r.Context(), tx, actor, askID)
	if err == nil {
		err = s.commitAskSnooze(r.Context(), tx, event)
	}
	if err != nil {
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
	lock, err := store.HoldOwner(ctx, tx, store.ProjectOwner(*project))
	if err != nil {
		return nil, err
	}
	removed, err := asks.Unsnooze(ctx, tx, lock, *project, model.CanonicalLogin(actor.ID), askID)
	if err != nil || !removed {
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

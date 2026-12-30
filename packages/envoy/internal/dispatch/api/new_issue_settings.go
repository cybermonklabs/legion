package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func newIssueSettingsFrom(label, session string) (core.NewIssueSettings, string) {
	set := core.NewIssueSettings{Label: strings.TrimSpace(label), Session: strings.TrimSpace(session)}
	if text.Units16(set.Label) > contracts.IssueLabelMax {
		return set, "label"
	}
	if set.Session != "" {
		if _, err := model.ParseRoute("session:" + set.Session); err != nil {
			return set, "session"
		}
	}
	return set, ""
}

func lockNewIssueSettings(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `lock table new_issue_settings in share mode`)
}

func (s *server) configuredNewIssue(ctx context.Context, db core.Queryer) (core.NewIssueSettings, error) {
	if set := s.NewIssueOverride.Load(); set != nil {
		return *set, nil
	}
	if db == nil {
		pool, err := s.ReadyPool()
		if err != nil {
			return core.NewIssueSettings{}, err
		}
		db = pool
	}
	var set core.NewIssueSettings
	err := db.QueryRow(ctx, `select label, session from new_issue_settings where singleton`).Scan(&set.Label, &set.Session)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.NewIssueSettings{Label: s.Deps.NewIssueLabel, Session: s.Deps.NewIssueSession}, nil
	}
	return set, err
}

func (s *server) getNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	set, err := s.configuredNewIssue(r.Context(), nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if set.Session != "" && s.Deps.ControllerHolders != nil {
		holders, err := s.Deps.ControllerHolders(r.Context())
		if err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("read controller claims: %w", err))
			return
		}
		if _, controller := holders[set.Session]; controller {
			set.Session = ""
		}
	}
	core.WriteJSON(w, http.StatusOK, set)
}

type newIssueSettingsInput struct {
	Label   string `json:"label" required:"true"`
	Session string `json:"session" required:"true"`
}

func (s *server) setNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	var input newIssueSettingsInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	set, problem := newIssueSettingsFrom(input.Label, input.Session)
	switch problem {
	case "label":
		core.WriteError(w, r, apicode.InvalidBody,
			"label must be a label an issue may carry, or empty for none")
		return
	case "session":
		core.WriteError(w, r, apicode.InvalidBody,
			"session must be a session id, or empty for no conversation")
		return
	}
	s.NewIssueOverride.Store(&set)
	core.WriteJSON(w, http.StatusOK, set)
}

type putNewIssueSettingsInput struct {
	Label   string       `json:"label" required:"true"`
	Session string       `json:"session" required:"true"`
	Actor   *model.Actor `json:"actor"`
}

func (input *putNewIssueSettingsInput) UnmarshalJSON(data []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	*input = putNewIssueSettingsInput{}
	if value, ok := members["label"]; ok {
		if err := json.Unmarshal(value, &input.Label); err != nil {
			return fmt.Errorf("label: %w", err)
		}
	}
	if value, ok := members["session"]; ok {
		if err := json.Unmarshal(value, &input.Session); err != nil {
			return fmt.Errorf("session: %w", err)
		}
	}
	if value, ok := members["actor"]; ok {
		if err := json.Unmarshal(value, &input.Actor); err != nil {
			return fmt.Errorf("actor: %w", err)
		}
	}
	return nil
}

func (s *server) putNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[putNewIssueSettingsInput](r)
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	decoded, _ := core.DecodedV2(r)
	label, hasLabel := decoded.Members["label"]
	session, hasSession := decoded.Members["session"]
	if !hasLabel || !hasSession || string(label) == "null" || string(session) == "null" {
		core.WriteError(w, r, apicode.InvalidBody, "label and session are required; send an empty string to clear either")
		return
	}
	set, problem := newIssueSettingsFrom(input.Label, input.Session)
	switch problem {
	case "label":
		core.WriteError(w, r, apicode.InvalidBody, "label must be a label an issue may carry, or empty for none")
		return
	case "session":
		core.WriteError(w, r, apicode.InvalidBody, "session must be a session id, or empty for no conversation")
		return
	}
	by, err := json.Marshal(actor)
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
	_, err = tx.Exec(r.Context(), `
		insert into new_issue_settings (singleton, label, session, updated_by)
		values (true, $1, $2, $3)
		on conflict (singleton) do update set label = excluded.label, session = excluded.session,
			updated_by = excluded.updated_by, updated_at = now()
	`, set.Label, set.Session, by)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, set)
}

func (s *server) deleteNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.RequireActor(w, r, core.V2Body[core.ActorInput](r).Actor); !ok {
		return
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if _, err := tx.Exec(r.Context(), `delete from new_issue_settings where singleton`); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

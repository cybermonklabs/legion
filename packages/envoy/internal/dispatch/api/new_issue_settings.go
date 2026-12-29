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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type newIssueSettings struct {
	Label   string `json:"label"`
	Session string `json:"session"`
}

func newIssueSettingsFrom(label, session string) (newIssueSettings, string) {
	set := newIssueSettings{Label: strings.TrimSpace(label), Session: strings.TrimSpace(session)}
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

func (s *server) configuredNewIssue(r *http.Request) (newIssueSettings, error) {
	if set := s.newIssueOverride.Load(); set != nil {
		return *set, nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return newIssueSettings{}, err
	}
	var set newIssueSettings
	err = store.AsOwnerIn(r.Context(), pool, store.OwnerReadsNewIssueSettings, func(q store.Queryer) error {
		return q.QueryRow(r.Context(), `select label, session from new_issue_settings where singleton`).Scan(&set.Label, &set.Session)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return newIssueSettings{Label: s.deps.NewIssueLabel, Session: s.deps.NewIssueSession}, nil
	}
	return set, err
}

func newIssueSessionHidden(sessionExpr, viewerParam string) string {
	return `(` + access.ViewerFlag(viewerParam, "private") + ` and not ` + access.SessionClause(sessionExpr, viewerParam) + `)`
}

func (s *server) withholdNewIssueSession(ctx context.Context, set newIssueSettings) (newIssueSettings, error) {
	if set.Session == "" {
		return set, nil
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil || !viewer.AnyPrivate {
		return set, err
	}
	var hidden bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `select `+newIssueSessionHidden("$1::text", "$2"),
		set.Session, access.VisibilityArgument(viewer)).Scan(&hidden); err != nil {
		return newIssueSettings{}, fmt.Errorf("read whether the caller sees the new-issue session: %w", err)
	}
	if hidden {
		set.Session = ""
	}
	return set, nil
}

func (s *server) getNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	set, err := s.configuredNewIssue(r)
	if err == nil {
		set, err = s.withholdNewIssueSession(r.Context(), set)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, set)
}

type newIssueSettingsInput struct {
	Label   string `json:"label" required:"true"`
	Session string `json:"session" required:"true"`
}

func (s *server) setNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	var input newIssueSettingsInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	set, problem := newIssueSettingsFrom(input.Label, input.Session)
	switch problem {
	case "label":
		writeError(w, r, apicode.InvalidBody,
			"label must be a label an issue may carry, or empty for none")
		return
	case "session":
		writeError(w, r, apicode.InvalidBody,
			"session must be a session id, or empty for no conversation")
		return
	}
	s.newIssueOverride.Store(&set)
	WriteJSON(w, http.StatusOK, set)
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

func keptNewIssueSession(configured string) string {
	return `case when $2::text = '' and ` + newIssueSessionHidden(configured, "$5") + ` then ` + configured + ` else $2::text end`
}

func (s *server) putNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	input := v2Body[putNewIssueSettingsInput](r)
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	decoded, _ := decodedV2(r)
	label, hasLabel := decoded.members["label"]
	session, hasSession := decoded.members["session"]
	if !hasLabel || !hasSession || string(label) == "null" || string(session) == "null" {
		writeError(w, r, apicode.InvalidBody, "label and session are required; send an empty string to clear either")
		return
	}
	set, problem := newIssueSettingsFrom(input.Label, input.Session)
	switch problem {
	case "label":
		writeError(w, r, apicode.InvalidBody, "label must be a label an issue may carry, or empty for none")
		return
	case "session":
		writeError(w, r, apicode.InvalidBody, "session must be a session id, or empty for no conversation")
		return
	}
	by, err := json.Marshal(actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, err := s.readyPool(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	viewer, err := s.requestViewer(r.Context())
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
	if err := store.AsOwner(r.Context(), tx, store.OwnerWritesNewIssueSettings, func(tx pgx.Tx) error {
		_, err := tx.Exec(r.Context(), `
			insert into new_issue_settings (singleton, label, session, updated_by)
			values (true, $1, `+keptNewIssueSession("$4::text")+`, $3)
			on conflict (singleton) do update set label = excluded.label, session = `+keptNewIssueSession("new_issue_settings.session")+`,
				updated_by = excluded.updated_by, updated_at = now()
		`, set.Label, set.Session, by, s.deps.NewIssueSession, access.VisibilityArgument(viewer))
		return err
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, set)
}

func (s *server) deleteNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireActor(w, r, v2Body[actorInput](r).Actor); !ok {
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := store.AsOwner(r.Context(), tx, store.OwnerWritesNewIssueSettings, func(tx pgx.Tx) error {
		_, err := tx.Exec(r.Context(), `delete from new_issue_settings where singleton`)
		return err
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

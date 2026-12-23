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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// newIssueSettings is the label and session the search bar uses for a new issue. A stored pair
// takes precedence over the deployment's environment; no stored row preserves that environment.
type newIssueSettings struct {
	Label   string `json:"label"`
	Session string `json:"session"`
}

// newIssueSettingsFrom trims the two settings and answers them with the name of the first field
// the bar could not use: "label" where the label is longer than one an issue may carry, "session"
// where the session id names no route, and "" where both are usable. The first problem wins, as
// each boundary refuses on its own: boot, the test hook, and the settings write.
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

// configuredNewIssue is the test override, else the stored pair, else the environment.
func (s *server) configuredNewIssue(r *http.Request) (newIssueSettings, error) {
	if set := s.newIssueOverride.Load(); set != nil {
		return *set, nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return newIssueSettings{}, err
	}
	var set newIssueSettings
	err = pool.QueryRow(r.Context(), `select label, session from new_issue_settings where singleton`).Scan(&set.Label, &set.Session)
	if errors.Is(err, pgx.ErrNoRows) {
		return newIssueSettings{Label: s.deps.NewIssueLabel, Session: s.deps.NewIssueSession}, nil
	}
	return set, err
}

// getNewIssueSettings is GET /api/v1/settings/new-issue and GET /api/v2/settings/new-issue.
func (s *server) getNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	set, err := s.configuredNewIssue(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, set)
}

// newIssueSettingsInput is the body of POST /api/v1/settings/new-issue/_test and of POST
// /api/v2/_test/settings/new-issue. It carries the same two fields the read answers and is a type
// of its own because the two directions cannot share one schema: a request body requires what its
// fields tag required, a response what Go always writes, and the emitter refuses a Go type
// reflected as both (routes_shapes.go, openapi.go). Both are required here, since the hook sets
// the pair and clearing one is sending it empty.
type newIssueSettingsInput struct {
	Label   string `json:"label" required:"true"`
	Session string `json:"session" required:"true"`
}

// setNewIssueSettings is the test-only POST hook. It replaces the answer on this process,
// without changing the stored setting, so a browser test can try both configured and cleared
// values. It is mounted only under Deps.TestHooksEnabled.
func (s *server) setNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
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

// UnmarshalJSON reads only the declared member names; encoding/json otherwise folds case and
// lets an undeclared member replace a declared one.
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
	input := v2Body[putNewIssueSettingsInput](r)
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	decoded, _ := decodedV2(r) // v2Body above guarantees the decoded request exists.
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
	if err := s.writeNewIssueSettings(r.Context(), `
		insert into new_issue_settings (singleton, label, session, updated_by)
		values (true, $1, $2, $3)
		on conflict (singleton) do update set label = excluded.label, session = excluded.session,
			updated_by = excluded.updated_by, updated_at = now()
	`, set.Label, set.Session, by); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, set)
}

func (s *server) deleteNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireActor(w, r, v2Body[actorInput](r).Actor); !ok {
		return
	}
	if err := s.writeNewIssueSettings(r.Context(), `delete from new_issue_settings where singleton`); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// writeNewIssueSettings runs statement, a write of the deployment's one new_issue_settings row, as
// a try in a transaction of its own (store.TryWrite): another person's write of the row not yet
// committed is waited for outside the transaction, in tries that roll back, and the write then
// runs again.
func (s *server) writeNewIssueSettings(ctx context.Context, statement string, args ...any) error {
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	return pool.RunHolding(ctx, pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
		_, err := store.TryWrite(ctx, tx, statement, args...)
		return err
	})
}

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

func (s *server) getNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	set, err := s.configuredNewIssue(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if set.Session != "" {
		shown, err := s.shownSessions(r.Context(), []string{set.Session})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !shown(set.Session) {
			set.Session = ""
		}
	}
	WriteJSON(w, http.StatusOK, set)
}

type newIssueSettingsInput struct {
	Label   string `json:"label" required:"true"`
	Session string `json:"session" required:"true"`
}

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
<<<<<<< 05a4f6ee
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	err = store.AsOwner(r.Context(), tx, store.OwnerWritesNewIssueSettings, func(tx pgx.Tx) error {
		_, err := tx.Exec(r.Context(), `
			insert into new_issue_settings (singleton, label, session, updated_by)
			values (true, $1, $2, $3)
			on conflict (singleton) do update set label = excluded.label, session = excluded.session,
				updated_by = excluded.updated_by, updated_at = now()
		`, set.Label, set.Session, by)
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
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
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
=======
	if err := s.saveNewIssueSettings(r.Context(), set, by); err != nil {
>>>>>>> origin/legion/i19-e812
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, set)
}

// saveNewIssueSettings stores set. A save without a session leaves the configured one where the caller may not see it:
// the read showed them none, so they cannot mean to clear it. The caller's answer holds set itself, and so does not
// tell that a session stayed.
func (s *server) saveNewIssueSettings(ctx context.Context, set newIssueSettings, by []byte) error {
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	if set.Session != "" {
		_, err := s.writeNewIssueSettings(ctx, set, by, false, nil)
		return err
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return err
	}
	if viewerSeesEveryRow(viewer) {
		_, err := s.writeNewIssueSettings(ctx, set, by, false, nil)
		return err
	}
	// Each further turn follows another save that has committed between the read and the write.
	for {
		var stored *string
		configured := s.deps.NewIssueSession
		err := pool.QueryRow(ctx, `select session from new_issue_settings where singleton`).Scan(&stored)
		switch {
		case err == nil:
			configured = *stored
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("read the configured new-issue session: %w", err)
		}
		save := set
		if configured != "" {
			shown, err := s.shownSessions(ctx, []string{configured})
			if err != nil {
				return err
			}
			if !shown(configured) {
				save.Session = configured
			}
		}
		written, err := s.writeNewIssueSettings(ctx, save, by, true, stored)
		if err != nil || written {
			return err
		}
	}
}

// writeNewIssueSettings stores set. Where the caller has judged the stored session, null for no stored row, it writes
// only while that is still the one, and says whether it did.
func (s *server) writeNewIssueSettings(ctx context.Context, set newIssueSettings, by []byte, judged bool, stored *string) (bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		insert into new_issue_settings (singleton, label, session, updated_by)
		values (true, $1, $2, $3)
		on conflict (singleton) do update set label = excluded.label, session = excluded.session,
			updated_by = excluded.updated_by, updated_at = now()
		where not $4::boolean or new_issue_settings.session = $5::text
	`, set.Label, set.Session, by, judged, stored)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	return true, tx.Commit(ctx)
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

package issues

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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func NewIssueSettingsFrom(label, session string) (core.NewIssueSettings, string) {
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

// LockNewIssueSettings holds the deployment's new-issue settings in share mode until tx ends.
func LockNewIssueSettings(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `lock table new_issue_settings in share mode`)
}

func (s *Server) configuredNewIssue(r *http.Request) (core.NewIssueSettings, error) {
	return s.aroundNewIssueSettings(s.storedNewIssueSettings)(r)
}

func (s *Server) storedNewIssueSettings(r *http.Request) (core.NewIssueSettings, error) {
<<<<<<< HEAD
	return s.storedNewIssueSettingsIn(r.Context(), nil)
}

// ConfiguredNewIssueIn reads the deployment's new-issue settings in db, or on the ready pool when db is nil.
func (s *Server) ConfiguredNewIssueIn(ctx context.Context, db core.Queryer) (core.NewIssueSettings, error) {
	return s.aroundNewIssueSettings(func(*http.Request) (core.NewIssueSettings, error) {
		return s.storedNewIssueSettingsIn(ctx, db)
	})(nil)
}

func (s *Server) storedNewIssueSettingsIn(ctx context.Context, db core.Queryer) (core.NewIssueSettings, error) {
	if db == nil {
		pool, err := s.ReadyPool()
		if err != nil {
			return core.NewIssueSettings{}, err
		}
		db = pool
	}
	var set core.NewIssueSettings
	err := store.AsOwnerIn(ctx, db, store.OwnerReadsNewIssueSettings, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select label, session from new_issue_settings where singleton`).Scan(&set.Label, &set.Session)
=======
	if _, err := s.ReadyPool(); err != nil {
		return core.NewIssueSettings{}, err
	}
	var set core.NewIssueSettings
	err := store.AsOwnerIn(r.Context(), s.StoreOf(r.Context()).Pool, store.OwnerReadsNewIssueSettings, func(q store.Queryer) error {
		return q.QueryRow(r.Context(), `select label, session from new_issue_settings where singleton`).Scan(&set.Label, &set.Session)
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return core.NewIssueSettings{Label: s.Deps.NewIssueLabel, Session: s.Deps.NewIssueSession}, nil
	}
	return set, err
}

func (s *Server) withholdNewIssueSession(ctx context.Context, set core.NewIssueSettings) (core.NewIssueSettings, error) {
	if set.Session == "" {
		return set, nil
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil || access.SeesEveryRow(viewer) {
		return set, err
	}
	var seen bool
	stop := core.AuthTimeOf(ctx).Span()
	err = store.AsOwnerIn(ctx, s.StoreOf(ctx).Pool, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select `+newIssueSessionShown("$1::text", "$2"), set.Session, access.VisibilityArgument(viewer)).Scan(&seen)
	})
	stop()
	if err != nil {
		return core.NewIssueSettings{}, fmt.Errorf("read whether the caller sees the new-issue session: %w", err)
	}
	if !seen {
		set.Session = ""
	}
	return set, nil
}

func (s *Server) GetNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	set, err := s.configuredNewIssue(r)
	if err == nil {
		set, err = s.withholdNewIssueSession(r.Context(), set)
	}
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
	routing.WriteJSON(w, http.StatusOK, set)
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

func newIssueSessionShown(sessionExpr, viewer string) string {
	return `((` + access.SessionClause(sessionExpr, viewer) + ` or ` + access.AddressedSessionClause(sessionExpr, viewer) + `) and ` +
		access.SessionLoginClause(sessionExpr, viewer) + `)`
}

func keptNewIssueSession(configured, sent, viewer string) string {
	return `case when ` + sent + ` = '' and not ` + newIssueSessionShown(configured, viewer) + ` then ` + configured + ` else ` + sent + ` end`
}

func (s *Server) PutNewIssueSettings(w http.ResponseWriter, r *http.Request) {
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
	set, problem := NewIssueSettingsFrom(input.Label, input.Session)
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
	if _, err := s.ReadyPool(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	viewer, err := s.RequestViewer(r.Context())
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
	kept := keptNewIssueSession("new_issue_settings.session", "$2::text", "$5")
	if err := store.AsOwner(r.Context(), tx, store.OwnerWritesNewIssueSettings, func(tx pgx.Tx) error {
		_, err := tx.Exec(r.Context(), `
			insert into new_issue_settings (singleton, label, session, updated_by)
			values (true, $1, `+keptNewIssueSession("$4::text", "$2::text", "$5")+`, $3)
			on conflict (singleton) do update set label = excluded.label, session = `+kept+`,
				updated_by = excluded.updated_by, updated_at = now()
			where (new_issue_settings.label, new_issue_settings.session, new_issue_settings.updated_by->>'kind', new_issue_settings.updated_by->>'id')
				is distinct from (excluded.label, `+kept+`, excluded.updated_by->>'kind', excluded.updated_by->>'id')
		`, set.Label, set.Session, by, s.Deps.NewIssueSession, access.VisibilityArgument(viewer))
		return err
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, set)
}

func (s *Server) deleteNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.RequireActor(w, r, core.V2Body[core.ActorInput](r).Actor); !ok {
		return
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := store.AsOwner(r.Context(), tx, store.OwnerWritesNewIssueSettings, func(tx pgx.Tx) error {
		_, err := tx.Exec(r.Context(), `delete from new_issue_settings where singleton`)
		return err
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

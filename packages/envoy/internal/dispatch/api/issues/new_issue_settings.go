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

// CheckedNewIssue is the pair that label and session store, or the refusal of a value that neither setting takes.
func CheckedNewIssue(label, session string) (core.NewIssueSettings, error) {
	set, problem := NewIssueSettingsFrom(label, session)
	switch problem {
	case "label":
		return set, core.Errorf(apicode.InvalidBody, "label must be a label an issue may carry, or empty for none")
	case "session":
		return set, core.Errorf(apicode.InvalidBody, "session must be a session id, or empty for no conversation")
	}
	return set, nil
}

// SeenNewIssue is the new-issue settings as the request's caller is shown them. One snapshot holds the settings and the
// caller's access, so a project that turns private meanwhile does not show its session.
func (s *Server) SeenNewIssue(ctx context.Context) (core.NewIssueSettings, error) {
	if _, err := s.ReadyPool(); err != nil {
		return core.NewIssueSettings{}, err
	}
	var seen core.NewIssueSettings
	err := s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		set, err := s.configuredNewIssue(ctx, tx)
		if err != nil || set.Session == "" {
			seen = set
			return err
		}
		ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		seen, err = s.withholdNewIssueSession(ctx, tx, viewer, set)
		return err
	})
	return seen, err
}

func (s *Server) configuredNewIssue(ctx context.Context, q store.Queryer) (core.NewIssueSettings, error) {
	return s.aroundNewIssueSettings(func() (core.NewIssueSettings, error) { return s.storedNewIssueSettings(ctx, q) })
}

func (s *Server) storedNewIssueSettings(ctx context.Context, q store.Queryer) (core.NewIssueSettings, error) {
	var set core.NewIssueSettings
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsNewIssueSettings, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select label, session from new_issue_settings where singleton`).Scan(&set.Label, &set.Session)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return core.NewIssueSettings{Label: s.Deps.NewIssueLabel, Session: s.Deps.NewIssueSession}, nil
	}
	return set, err
}

// withholdNewIssueSession reads as the tables' owner whether the caller sees the session: the policy of agent_sessions hides
// from a limited member the row of an agent that also works in a project they do not see, and the rule of a session's logins
// (access.SessionLoginClause) reads that row.
func (s *Server) withholdNewIssueSession(ctx context.Context, q store.Queryer, viewer model.Viewer, set core.NewIssueSettings) (core.NewIssueSettings, error) {
	if access.SeesEveryRow(viewer) {
		return set, nil
	}
	var seen bool
	stop := core.AuthTimeOf(ctx).Span()
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select `+newIssueSessionShown("$1::text", "$2"),
			set.Session, access.VisibilityArgument(viewer)).Scan(&seen)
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
	if _, err := s.ReadyPool(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pool := s.StoreOf(r.Context()).Pool
	set, err := s.configuredNewIssue(r.Context(), pool)
	if err == nil && set.Session != "" {
		var viewer model.Viewer
		if viewer, err = s.RequestViewer(r.Context()); err == nil {
			set, err = s.withholdNewIssueSession(r.Context(), pool, viewer, set)
		}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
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
	set, err := CheckedNewIssue(input.Label, input.Session)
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
	if err := s.StoreNewIssue(r.Context(), tx, set, actor, viewer); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, set)
}

// StoreNewIssue stores set as actor, except that an empty session keeps a stored one that viewer may not see.
func (s *Server) StoreNewIssue(ctx context.Context, tx pgx.Tx, set core.NewIssueSettings, actor model.Actor, viewer model.Viewer) error {
	by, err := json.Marshal(actor)
	if err != nil {
		return err
	}
	kept := keptNewIssueSession("new_issue_settings.session", "$2::text", "$5")
	return store.AsOwner(ctx, tx, store.OwnerWritesNewIssueSettings, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			insert into new_issue_settings (singleton, label, session, updated_by)
			values (true, $1, `+keptNewIssueSession("$4::text", "$2::text", "$5")+`, $3)
			on conflict (singleton) do update set label = excluded.label, session = `+kept+`,
				updated_by = excluded.updated_by, updated_at = now()
			where (new_issue_settings.label, new_issue_settings.session, new_issue_settings.updated_by->>'kind', new_issue_settings.updated_by->>'id')
				is distinct from (excluded.label, `+kept+`, excluded.updated_by->>'kind', excluded.updated_by->>'id')
		`, set.Label, set.Session, by, s.Deps.NewIssueSession, access.VisibilityArgument(viewer))
		return err
	})
}

// RemoveNewIssue removes the stored pair, so that the values of the server's environment hold again.
func RemoveNewIssue(ctx context.Context, tx pgx.Tx) error {
	return store.AsOwner(ctx, tx, store.OwnerWritesNewIssueSettings, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from new_issue_settings where singleton`)
		return err
	})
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
	if err := RemoveNewIssue(r.Context(), tx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

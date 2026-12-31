package access

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type projectDefaultAssignee struct {
	Project  string `json:"project"`
	Assignee string `json:"assignee"`
}

func (s *Server) listProjectDefaultAssignees(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	seen, arguments := core.ProjectRowsSeen(r.Context(), "key")
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `
		select key, default_assignee
		from projects
		where true`+seen+`
		order by key
	`, arguments...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defaults, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (projectDefaultAssignee, error) {
		var entry projectDefaultAssignee
		err := row.Scan(&entry.Project, &entry.Assignee)
		return entry, err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, defaults)
}

type projectDefaultAssigneeInput struct {
	Assignee string `json:"assignee" required:"true"`
}

func (s *Server) putProjectDefaultAssignee(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.SettingsWriter(w, r, nil)
	if !ok {
		return
	}
	key := r.PathValue("key")
	var input projectDefaultAssigneeInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	assignee, ok := s.allowedDefaultAssignee(w, r, "assignee", input.Assignee)
	if !ok {
		return
	}

	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	event, err := s.writeProjectDefaultAssignee(r.Context(), tx, actor, key, assignee)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), event)
	core.WriteJSON(w, http.StatusOK, projectDefaultAssignee{Project: key, Assignee: assignee})
}

func (s *Server) allowedDefaultAssignee(w http.ResponseWriter, r *http.Request, member, sent string) (string, bool) {
	if strings.TrimSpace(sent) == "" {
		core.WriteError(w, r, apicode.InvalidProject,
			member+" is required: a project always names the person its unowned work lands on, "+
				"so give a person's email; the default cannot be cleared")
		return "", false
	}
	assignee, err := core.AllowedLogin(r.Context(), s.Deps.Store.Pool, sent)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return "", false
	}
	return assignee, true
}

func (s *Server) writeProjectDefaultAssignee(ctx context.Context, tx pgx.Tx, actor model.Actor, key, assignee string) (model.Event, error) {
	var previous string
	if err := store.LockOwnerAndRead(ctx, tx, store.ProjectOwner(key), `
		select default_assignee from projects where key = $1
	`, []any{key}, &previous); err != nil {
		return model.Event{}, err
	}
	if _, err := tx.Exec(ctx, `update projects set default_assignee = $2 where key = $1`, key, assignee); err != nil {
		return model.Event{}, err
	}
	return s.AppendEvent(ctx, tx, model.ProjectDefaultAssigneeUpdated.New(
		model.Event{ProjectKey: &key}, actor, model.ProjectDefaultAssigneeEventPayload{
			Project: key, Assignee: assignee, ThreadLogins: events.MovedLogins(nil, previous, assignee),
		},
	))
}

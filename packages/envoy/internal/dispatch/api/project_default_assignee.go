package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type projectDefaultAssignee struct {
	Project  string `json:"project"`
	Assignee string `json:"assignee"`
}

type projectDefaultAssigneeUpdated struct {
	projectDefaultAssignee
	ThreadLogins []string `json:"thread_logins"`
}

func (s *server) listProjectDefaultAssignees(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actingPerson(w, r); !ok {
		return
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
		select key, default_assignee
		from projects
		order by key
	`)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defaults, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (projectDefaultAssignee, error) {
		var entry projectDefaultAssignee
		err := row.Scan(&entry.Project, &entry.Assignee)
		return entry, err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, defaults)
}

type projectDefaultAssigneeInput struct {
	Assignee string `json:"assignee" required:"true"`
}

func (s *server) putProjectDefaultAssignee(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.settingsWriter(w, r, nil)
	if !ok {
		return
	}
	key := r.PathValue("key")
	var input projectDefaultAssigneeInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	assignee, ok := s.allowedDefaultAssignee(w, r, "assignee", input.Assignee)
	if !ok {
		return
	}

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	event, err := s.writeProjectDefaultAssignee(r.Context(), tx, actor, key, assignee)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	WriteJSON(w, http.StatusOK, projectDefaultAssignee{Project: key, Assignee: assignee})
}

func (s *server) allowedDefaultAssignee(w http.ResponseWriter, r *http.Request, member, sent string) (string, bool) {
	if strings.TrimSpace(sent) == "" {
		writeError(w, r, apicode.InvalidProject,
			member+" is required: a project always names the person its unowned work lands on, "+
				"so give a person's email; the default cannot be cleared")
		return "", false
	}
	assignee, err := s.allowedLogin(r.Context(), sent)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return "", false
	}
	return assignee, true
}

func (s *server) writeProjectDefaultAssignee(ctx context.Context, tx pgx.Tx, actor model.Actor, key, assignee string) (model.Event, error) {
	var previous string
	if err := store.LockOwnerAndRead(ctx, tx, store.ProjectOwner(key), `
		select default_assignee from projects where key = $1
	`, []any{key}, &previous); err != nil {
		return model.Event{}, err
	}
	if _, err := tx.Exec(ctx, `update projects set default_assignee = $2 where key = $1`, key, assignee); err != nil {
		return model.Event{}, err
	}
	return s.appendEvent(ctx, tx, projectOwner(key).event(
		"settings.project_default_assignee.updated", actor, projectDefaultAssigneeUpdated{
			projectDefaultAssignee: projectDefaultAssignee{Project: key, Assignee: assignee},
			ThreadLogins:           movedLogins(nil, previous, assignee),
		},
	))
}

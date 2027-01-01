package access

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) allowedDefaultAssignee(w http.ResponseWriter, r *http.Request, sent string) (string, bool) {
	if strings.TrimSpace(sent) == "" {
		core.WriteError(w, r, apicode.InvalidProject,
			"default_assignee is required: a project always names the person its unowned work lands on, "+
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
	if err := tx.QueryRow(ctx, `
		select default_assignee from projects where key = $1
	`, key).Scan(&previous); err != nil {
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

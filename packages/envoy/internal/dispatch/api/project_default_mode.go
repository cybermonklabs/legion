package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) writeProjectDefaultMode(ctx context.Context, tx pgx.Tx, actor model.Actor, scope, key, mode string) (*model.Event, error) {
	if mode != "a1" && mode != "a2" {
		return nil, errorf(apicode.InvalidProject, "default_mode must be a1 or a2")
	}
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(key)); err != nil {
		return nil, err
	}
	if scope != "" && scope != key {
		return nil, errorf(apicode.ProjectScope, "only the project's operator can set default_mode")
	}
	// A person-scoped exchange proves the person, not that their agent operates this project.
	if actor.Act != nil && actor.Act.SessionProven {
		operator, err := queryProjectControllerMatch(ctx, tx, `
			select 1 from project_controllers where project_key = $1 and status_session = $2
			and not exists (
				select 1 from issue_role_holders h join issues i on i.key = h.issue_key
				where i.project_key = $1 and h.session = $2
			)`, key, actor.Act.Session)
		if err != nil {
			return nil, err
		}
		if !operator {
			return nil, errorf(apicode.ProjectScope, "only the project's operator can set default_mode")
		}
	}

	changed, err := tx.Exec(ctx, `update projects set default_mode = $2 where key = $1 and default_mode <> $2`, key, mode)
	if err != nil || changed.RowsAffected() == 0 {
		return nil, err
	}
	project, err := s.loadProject(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	payload := struct {
		model.Project
		DefaultMode string `json:"default_mode"`
	}{Project: project, DefaultMode: mode}
	event, err := s.appendEvent(ctx, tx, projectOwner(key).event("project.updated", actor, payload))
	return &event, err
}

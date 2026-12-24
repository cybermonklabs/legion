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
	if actor.Act != nil && actor.Act.SessionProven {
		operator, err := queryProjectControllerMatch(ctx, tx, `
			select 1 from project_controllers where project_key = $1 and status_session = $2`, key, actor.Act.Session)
		if err != nil {
			return nil, err
		}
		if !operator {
			return nil, errorf(apicode.ProjectScope, "only the project's operator can set default_mode")
		}
	}

	changed, err := tx.Exec(ctx, `
		insert into project_engine_state (project_key, default_mode)
		select p.key, $2 from projects p
		left join project_engine_state state on state.project_key = p.key
		where p.key = $1 and coalesce(state.default_mode, 'a1') <> $2
		on conflict (project_key) do update set default_mode = excluded.default_mode
	`, key, mode)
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

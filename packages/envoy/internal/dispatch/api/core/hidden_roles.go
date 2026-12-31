package core

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

var hiddenRoleProjectsQuery = `select named.key from unnest($1::text[]) named(key) where not ` +
	access.RoleProjectClause("named.key", "$2")

// HiddenRoles reads which of roles name a project whose roles viewer may not be told of.
func HiddenRoles(ctx context.Context, q Queryer, viewer model.Viewer, roles []string) (map[string]bool, error) {
	if viewer.All || !viewer.AnyPrivate {
		return nil, nil
	}
	var projects []string
	for _, role := range roles {
		for _, project := range legionclaim.RoleProjects(role) {
			if !slices.Contains(projects, project) {
				projects = append(projects, project)
			}
		}
	}
	if len(projects) == 0 {
		return nil, nil
	}
	defer AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, hiddenRoleProjectsQuery, projects, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which roles name a hidden project: %w", err)
	}
	hidden, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which roles name a hidden project: %w", err)
	}
	hiddenRoles := map[string]bool{}
	for _, role := range roles {
		if slices.ContainsFunc(legionclaim.RoleProjects(role), func(project string) bool { return slices.Contains(hidden, project) }) {
			hiddenRoles[role] = true
		}
	}
	return hiddenRoles, nil
}

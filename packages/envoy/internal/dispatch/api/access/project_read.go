package access

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/projects"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type projectV2 = projects.ProjectV2

// ListProjects is the page of the projects that the request's caller may read, by key, and how many there are in all. The
// caller's access is read from tx too. So where tx is a snapshot, a project that turns private meanwhile is in the page
// and in the count, or in neither.
func ListProjects(ctx context.Context, tx pgx.Tx, limit, offset int, withDefault bool) (page []projects.ProjectV2, total int, err error) {
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	visibility := access.VisibilityArgument(viewer)
	if err := tx.QueryRow(ctx, projectCountV2SQL, visibility).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := tx.Query(ctx, projectListV2SQL, visibility, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	page, err = collectProjectsV2(rows, withDefault)
	return page, total, err
}

// ReadProject is what q holds of project key, and the person that the project's unowned work lands on.
func ReadProject(ctx context.Context, q core.Queryer, key string) (facts projects.Facts, assignee string, err error) {
	rows, err := q.Query(ctx, projectV2Select+` where p.key = $1`, key)
	if err != nil {
		return projects.Facts{}, "", err
	}
	read, err := collectProjectsV2(rows, true)
	if err != nil {
		return projects.Facts{}, "", err
	}
	if len(read) == 0 {
		return projects.Facts{}, "", core.Errorf(apicode.ProjectNotFound, "project not found")
	}
	project := read[0]
	return projects.Facts{
		Name: project.Name, OpenAsks: project.OpenAsks, GatedSteps: project.GatedSteps,
		DefaultRepository: project.DefaultRepository, ProvenSessions: project.ProvenSessions, CreatedAt: project.CreatedAt,
	}, *project.DefaultAssignee, nil
}

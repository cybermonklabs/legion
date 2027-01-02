package access

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/projects"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// ReadProject is what q holds of project key, and the person that the project's unowned work lands on.
func ReadProject(ctx context.Context, q core.Queryer, key string) (facts projects.Facts, assignee string, err error) {
	project, err := readProjectV2(ctx, q, key)
	if err != nil {
		return projects.Facts{}, "", err
	}
	return projects.Facts{
		Name: project.Name, OpenAsks: project.OpenAsks, GatedSteps: project.GatedSteps,
		DefaultRepository: project.DefaultRepository, ProvenSessions: project.ProvenSessions, CreatedAt: project.CreatedAt,
	}, *project.DefaultAssignee, nil
}

func readProjectV2(ctx context.Context, q core.Queryer, key string) (projects.ProjectV2, error) {
	rows, err := q.Query(ctx, projectV2Select+` where p.key = $1`, key)
	if err != nil {
		return projects.ProjectV2{}, err
	}
	read, err := collectProjectsV2(rows, true)
	if err != nil {
		return projects.ProjectV2{}, err
	}
	if len(read) == 0 {
		return projects.ProjectV2{}, core.Errorf(apicode.ProjectNotFound, "project not found")
	}
	return read[0], nil
}

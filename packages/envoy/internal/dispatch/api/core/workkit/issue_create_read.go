package workkit

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

func RequireCreateProject(ctx context.Context, q wirekit.Queryer, caller IssueWriter, project string) error {
	viewer, carried := sightkit.ViewerFrom(ctx)
	if !carried {
		var err error
		if viewer, err = access.Resolve(ctx, q, caller.Caller); err != nil {
			return err
		}
	}
	if tie := caller.CallerProject; tie.Tied() {
		private, found, err := sightkit.ProjectVisibility(ctx, q, project)
		if err != nil {
			return err
		}
		if !found || !access.CredentialCovers(tie.Credential(viewer, caller.Credential), project, private) {
			return pgx.ErrNoRows
		}
	}
	if !access.SeesEveryRow(viewer) && !slices.Contains(viewer.Sees, project) {
		return pgx.ErrNoRows
	}
	return nil
}

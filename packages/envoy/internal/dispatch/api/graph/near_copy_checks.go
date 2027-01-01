package graph

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func readNearCopyCheck(ctx context.Context, q store.Queryer, id string) (model.NearCopyCheck, error) {
	var checks [1]model.NearCopyCheck
	err := graphkit.ScanNearCopyCheck(q.QueryRow(ctx, `
		select `+graphkit.NearCopyCheckColumns+`, spec from near_copy_checks where id = $1::uuid
	`, id), &checks[0])
	if err != nil {
		return model.NearCopyCheck{}, err
	}
	if !core.ProjectSeen(ctx)(checks[0].Project) {
		return model.NearCopyCheck{}, pgx.ErrNoRows
	}
	if err := graphkit.ProjectNearCopyParents(ctx, q, checks[:]); err != nil {
		return model.NearCopyCheck{}, err
	}
	return checks[0], nil
}

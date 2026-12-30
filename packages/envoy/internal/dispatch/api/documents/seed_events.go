package documents

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func SeedArtifactCreatedPayload(ctx context.Context, tx pgx.Tx, id string, changes model.ReferenceChanges) (any, error) {
	artifact, err := core.LoadArtifactRowByID(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if err := core.LoadArtifactDetails(ctx, tx, []*model.Artifact{&artifact}); err != nil {
		return nil, err
	}
	return docs.ArtifactCreatedEventPayload(artifact, changes), nil
}

package documents

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func SeedArtifactCreatedPayload(ctx context.Context, tx pgx.Tx, id string, changes model.ReferenceChanges) (model.ArtifactCreatedEventPayload, error) {
	artifact, err := core.LoadArtifactRowByID(ctx, tx, id)
	if err != nil {
		return model.ArtifactCreatedEventPayload{}, err
	}
	if err := core.LoadArtifactDetails(ctx, tx, []*model.Artifact{&artifact}); err != nil {
		return model.ArtifactCreatedEventPayload{}, err
	}
	return docs.ArtifactCreatedEventPayload(artifact, changes), nil
}

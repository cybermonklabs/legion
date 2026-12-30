//go:build testhooks

package apitest

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type TypedSchemaInstallDocs struct {
	docs.API
	Artifact string
	After    func()
}

func (d *TypedSchemaInstallDocs) TextWithBlocks(ctx context.Context, id string) (string, []model.ArtifactBlock, error) {
	markdown, blocks, err := d.API.TextWithBlocks(ctx, id)
	if err == nil && id == d.Artifact && d.After != nil {
		d.After()
	}
	return markdown, blocks, err
}

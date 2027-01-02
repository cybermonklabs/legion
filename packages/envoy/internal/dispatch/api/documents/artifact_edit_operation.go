package documents

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (h artifactHandlers) edit(ctx context.Context, in *artifacts.EditInput) (*artifacts.EditAnswer, error) {
	request, _ := routing.RequestOf(ctx)
	answer, err := Of(h.server()).applyEdits(ctx, documentEdit{
		Input: in.Body, Body: in.Raw(), Headers: request.Headers, Removal: model.RemovalNeedsToken,
		Actor: func() (model.Actor, error) {
			actor, err := in.Callers().From(in.Body.Actor)
			if err != nil {
				return model.Actor{}, err
			}
			return actor.(model.Actor), nil
		},
		Artifact: func(ctx context.Context, q core.Queryer) (model.Artifact, error) {
			return core.LiveArtifact(core.LoadArtifactRowByID(ctx, q, in.ID))
		},
	})
	if err != nil {
		return nil, err
	}
	return &artifacts.EditAnswer{Body: answer}, nil
}

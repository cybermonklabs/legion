package documents

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// EditOperations binds the operation that edits a document to its handler. server is asked at each
// request, since a module is built before its server.
func EditOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{routing.Bind(documents.Edit, editHandler{server}.edit, requestkit.DocumentHooks(server))}
}

type editHandler struct{ server func() *core.Server }

func (h editHandler) edit(ctx context.Context, in *documents.EditInput) (*documents.EditAnswer, error) {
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
	return &documents.EditAnswer{Body: answer}, nil
}

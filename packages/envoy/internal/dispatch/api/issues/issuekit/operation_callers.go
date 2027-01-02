package issuekit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// WriterOf is the actor that a write of an operation records: supplied, where its callers may name one.
func WriterOf(callers routing.Callers, supplied *model.Actor) (model.Actor, error) {
	actor, err := callers.From(supplied)
	if err != nil {
		return model.Actor{}, err
	}
	return actor.(model.Actor), nil
}

// WantsTrees is whether the request of an operation asks for the display trees of its texts.
func WantsTrees(ctx context.Context) bool {
	request, _ := routing.RequestOf(ctx)
	return texttrees.WantedBy(request.Headers)
}

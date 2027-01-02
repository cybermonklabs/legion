package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

func (d Deps) EventCIServing(ctx context.Context, q Queryer) (bool, error) {
	if !d.StagedCI {
		return true, nil
	}
	return cievents.Serving(ctx, q)
}

package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ProjectNearCopyChecks(ctx context.Context, q store.Queryer, checks []model.NearCopyCheck) error {
	if err := ProjectNearCopyParents(ctx, q, checks); err != nil {
		return err
	}
	actors := make([]model.Actor, len(checks))
	for index, check := range checks {
		actors[index] = model.Actor{Kind: check.ActorKind, ID: check.ActorID}
	}
	hides, err := HiddenActorsOf(ctx, q, actors...)
	if err != nil {
		return err
	}
	for index, actor := range actors {
		if hides(actor) {
			checks[index].ActorKind, checks[index].ActorID = "system", contracts.DispatchHiddenWorkflowActorID
		}
	}
	return nil
}

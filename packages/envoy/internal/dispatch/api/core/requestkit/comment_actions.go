package requestkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func correctionActorOf(ctx context.Context, q core.Queryer, caller model.Actor, human bool, supplied *model.Actor, sent string) (model.Actor, error) {
	if conversationkit.CorrectionActsAsPerson(caller, supplied) {
		return core.ActingPersonOf(ctx, q, caller, sent)
	}
	if human {
		return caller.Recorded(), nil
	}
	actor, err := core.SessionActorOf(ctx, q, caller, supplied)
	if err != nil {
		return model.Actor{}, err
	}
	return actor.Recorded(), nil
}

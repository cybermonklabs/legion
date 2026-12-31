package asks

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func SeedAskAnsweredPayload(ask model.Ask, changes model.ReferenceChanges, scope string) model.AskAnsweredEventPayload {
	return model.AskAnsweredEventPayload{AskEventPayload: model.NewAskEventPayload(ask, changes, scope)}
}

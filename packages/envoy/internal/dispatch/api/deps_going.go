package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/websearch"
)

type GoingDepsInput struct {
	Answerer           core.Answerer
	AnswerModel        string
	Decider            *core.Decider
	ChangeWriter       core.ChangeWriter
	WebSearch          websearch.Provider
	WouldDeliver       core.DeliveryRule
	WouldDeliverStored core.StoredDeliveryRule
	GoingRunEvents     *core.GoingRunEventSignal
	GoingRunLease      time.Duration
}

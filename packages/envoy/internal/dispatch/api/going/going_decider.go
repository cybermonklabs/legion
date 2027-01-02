package going

import (
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	goingDecisionTime = time.Second
	goingPartTries    = 3
	goingPartPause    = 500 * time.Millisecond
)

func NewDecider(model agentloop.Model) (*core.Decider, bool) {
	record, measured := going.DecisionRecord(model.ID)
	if !measured {
		return nil, false
	}
	return &core.Decider{ModelForAPI: model, RecordForAPI: record, Timeout: goingDecisionTime}, true
}

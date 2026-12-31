package going

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

const goingDecisionTime = time.Second

func NewDecider(model agentloop.Model) (*core.Decider, bool) {
	record, measured := going.DecisionRecord(model.ID)
	if !measured {
		return nil, false
	}
	return &core.Decider{ModelForAPI: model, RecordForAPI: record, Timeout: goingDecisionTime}, true
}

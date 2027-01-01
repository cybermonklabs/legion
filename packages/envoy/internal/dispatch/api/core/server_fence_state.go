package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type ServerFenceState struct {
	LegionFenceChecks *metrics.Counter  `json:"-" dispatch:"private"`
	LegionFenceRaises *metrics.Counter  `json:"-" dispatch:"private"`
	FenceStepHooks    legion.StepHooks  `json:"-" dispatch:"private"`
	FenceRaiseHooks   legion.RaiseHooks `json:"-" dispatch:"private"`
}

package core

import (
	"github.com/cybermonklabs/legion/dispatch/internal/legion"
	"github.com/cybermonklabs/legion/internal/metrics"
)

type ServerFenceState struct {
	LegionFenceChecks *metrics.Counter  `json:"-" dispatch:"private"`
	LegionFenceRaises *metrics.Counter  `json:"-" dispatch:"private"`
	FenceStepHooks    legion.StepHooks  `json:"-" dispatch:"private"`
	FenceRaiseHooks   legion.RaiseHooks `json:"-" dispatch:"private"`
}

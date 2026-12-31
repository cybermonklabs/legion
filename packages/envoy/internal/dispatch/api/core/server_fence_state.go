package core

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type ServerFenceState struct {
	LegionFenceChecks    *metrics.Counter                      `json:"-" dispatch:"private"`
	LegionFenceRaises    *metrics.Counter                      `json:"-" dispatch:"private"`
	FenceMounted         func(name string)                     `json:"-" dispatch:"private"`
	AfterFenceCheck      func()                                `json:"-" dispatch:"private"`
	FenceStepHooks       legion.StepHooks                      `json:"-" dispatch:"private"`
	FenceRaiseHooks      legion.RaiseHooks                     `json:"-" dispatch:"private"`
	AfterCloseSettlement func(ctx context.Context, key string) `json:"-" dispatch:"private"`
}

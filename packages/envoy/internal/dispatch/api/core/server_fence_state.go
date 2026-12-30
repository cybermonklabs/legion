package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/metrics"
)

type ServerFenceState struct {
	LegionFenceChecks    *metrics.Counter                      `json:"-" dispatch:"private"`
	LegionFenceRaises    *metrics.Counter                      `json:"-" dispatch:"private"`
	FenceMounted         func(name string)                     `json:"-" dispatch:"private"`
	AfterFenceCheck      func()                                `json:"-" dispatch:"private"`
	AfterFenceGate       func()                                `json:"-" dispatch:"private"`
	AfterRaiseGate       func()                                `json:"-" dispatch:"private"`
	AfterCloseSettlement func(ctx context.Context, key string) `json:"-" dispatch:"private"`
}

//go:build testhooks

package apitest

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
)

func NewFixedStartFake() *clocktest.Fake {
	return clocktest.New(time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC))
}

type AgentPublisherFunc func(context.Context, contracts.Envelope) (bool, error)

func (p AgentPublisherFunc) PublishSessionCopy(ctx context.Context, _ string, envelope contracts.Envelope, _ string) (bool, error) {
	return p(ctx, envelope)
}

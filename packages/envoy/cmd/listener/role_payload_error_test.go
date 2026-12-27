package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
)

func TestTurnAcquisitionFailureIsNotAStoredPayload(t *testing.T) {
	cfg, _ := payloadRig(t)
	cfg.roleTurns.ReadLease = func(context.Context, string) (rolelease.LeaseRead, error) {
		return rolelease.LeaseRead{}, fmt.Errorf("lost a read: %w", bus.ErrUnacknowledged)
	}
	called := false
	err := withRolePayload(testwait.Context(t), cfg, "INFRA.acquisition-failed", func(context.Context) error {
		called = true
		return nil
	})
	if err == nil || called || !errors.Is(err, errRoleTurnNotAcquired) || mayHaveStored(err) || forwardMayHaveStored(err) {
		t.Fatalf("unacquired turn = %v, called %t; want no possible payload store", err, called)
	}
}

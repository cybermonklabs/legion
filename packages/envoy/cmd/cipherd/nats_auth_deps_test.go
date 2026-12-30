package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestTheBrokersNATSAuthServiceDrawsEachServiceLoginsLength(t *testing.T) {
	t.Parallel()
	deps := natsAuthDeps(nil, natscallout.PlatformTokens{}, metrics.New(), "")
	if deps.LoginShare == nil {
		t.Fatal("the broker's NATS auth service draws no login length, so processes that signed in together end together")
	}
	first := deps.LoginShare()
	for range 100 {
		if deps.LoginShare() != first {
			return
		}
	}
	t.Fatalf("the broker's NATS auth service gives each login the share %v", first)
}

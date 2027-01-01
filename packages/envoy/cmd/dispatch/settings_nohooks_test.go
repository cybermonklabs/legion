//go:build !testhooks

package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

const (
	outsideTurnMessage  = "dispatch: a transaction waited for an owner's lock outside its turn"
	outsideFenceMessage = "dispatch: a transaction of a repeatable step committed outside the step's fence"
)

func requireDocumentCap(*testing.T, *docs.Service, string, string, int) {
}

func giveUpOIDCAt(*bootConfig, clock.Deadline) {}

func giveUpBrokerTokenAt(*bootConfig, clock.Deadline) {}

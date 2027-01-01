//go:build !testhooks

package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

const outsideTurnMessage = "dispatch: a transaction waited for an owner's lock outside its turn"

func requireDocumentCap(*testing.T, *docs.Service, string, string, int) {
}

func giveUpOIDCAt(*bootConfig, clock.Deadline) {}

func giveUpBrokerTokenAt(*bootConfig, clock.Deadline) {}

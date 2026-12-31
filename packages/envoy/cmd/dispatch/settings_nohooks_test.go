//go:build !testhooks

package main

import (
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

const (
	outsideTurnMessage  = "dispatch: a transaction waited for an owner's lock outside its turn"
	outsideFenceMessage = "dispatch: a transaction of a repeatable step committed outside the step's fence"
)

func requireDocumentCap(*testing.T, *docs.Service, func(rooms, connections int) int, string, string, int) {
}

func giveUpOIDCAt(*bootConfig, clock.Deadline) {}

func giveUpBrokerTokenAt(*bootConfig, clock.Deadline) {}

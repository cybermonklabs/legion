//go:build !testhooks

package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func requireDocumentCap(*testing.T, *docs.Service, func(rooms, connections int) int, string, string, int) {
}

func giveUpOIDCAt(*bootConfig, clock.Deadline) {}

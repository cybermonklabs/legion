//go:build !testhooks

package main

import (
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func requireDocumentCap(*testing.T, *docs.Service, func(rooms, connections int) int, string, string, int) {
}

// In a build without the tag giveUpOIDCAt does nothing, so a test file without the tag compiles in
// both builds.
func giveUpOIDCAt(*bootConfig, clock.Deadline) {}

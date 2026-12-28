//go:build !testhooks

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func requireDocumentCap(*testing.T, *docs.Service, func(rooms, connections int) int, string, string, int) {
}

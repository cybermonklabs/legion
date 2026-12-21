package main

import (
	"context"
	"io"
)

// runCILane is `envoy-dispatch ci-lane`, stubbed to succeed: the tests' red commit.
func runCILane(_ context.Context, _ []string, _ settingValues, _ io.Reader, _, _ io.Writer, _ func()) int {
	return 0
}

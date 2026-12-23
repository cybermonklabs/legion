//go:build legion_move_fixture

package main

import (
	"os"
	"time"
)

// The cross-cluster move drives the daemon's release clock itself. Keep the
// command's real polling and exit status without waiting for its display cadence.
func init() {
	if os.Getenv("LEGION_TEST_MOVE_FAST_POLL") == "1" {
		projectReleasePoll = 100 * time.Millisecond
	}
}

//go:build legion_move_fixture

package main

import (
	"os"
	"time"
)

func init() {
	if os.Getenv("LEGION_TEST_MOVE_FAST_POLL") == "1" {
		projectReleasePoll = 40 * time.Millisecond
	}
}

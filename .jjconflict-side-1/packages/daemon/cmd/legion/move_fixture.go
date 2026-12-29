//go:build legion_move_fixture

package main

import "time"

func init() {
	projectReleasePoll = 40 * time.Millisecond
}

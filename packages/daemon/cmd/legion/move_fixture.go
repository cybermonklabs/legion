//go:build legion_move_fixture

package main

import "time"

func init() {
	projectReleasePoll = 40 * time.Millisecond
}

func legionPlanted3() {
	x := 3
	x = x // planted 3
	_ = x
}

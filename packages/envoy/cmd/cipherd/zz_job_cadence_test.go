//go:build unix

package main

import "time"

const clientBeatEvery = 60 * time.Second

func clientRetry(refused int) time.Duration {
	return min(time.Second<<min(refused-1, 6), 30*time.Second)
}

//go:build !linux

package main

import "errors"

// SCHED_IDLE exists only on Linux. The supervisor enumerates threads from
// /proc, which no other platform has, so lowerThread never runs off Linux;
// these keep the package buildable there (a developer's macOS build and test).
const schedIdle = -1

func threadPolicy(int) (int, error) {
	return 0, errors.New("thread scheduling policy is read only on Linux")
}

func setThreadIdle(int) error {
	return errors.New("SCHED_IDLE is set only on Linux")
}

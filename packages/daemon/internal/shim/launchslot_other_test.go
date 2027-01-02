//go:build !linux

package shim_test

// runLaunchSlotProcess runs nothing where the launch report transport is unavailable.
func runLaunchSlotProcess([]string) (int, bool) { return 0, false }

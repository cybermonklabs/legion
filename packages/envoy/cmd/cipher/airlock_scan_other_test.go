//go:build !linux

// packages/envoy/cmd/cipher/airlock_scan_other_test.go
package main

import "testing"

// scanTheRunningCommand is the memory and file scan of
// TestExecFormRunsACommandForANameBehindTheAirlock (airlock_scan_linux_test.go). It reads the
// command's /proc environ and memory, which Linux alone serves, so this system reads none.
func scanTheRunningCommand(t *testing.T, _, _, _, _ string) {
	t.Helper()
	t.Log("the memory and file scan reads /proc, which Linux alone serves")
}

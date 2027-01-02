//go:build !linux

package main

import "testing"

func watchPersonalTokenFile(t *testing.T, _ string) personalTokenFileWatch {
	t.Helper()
	return nil
}

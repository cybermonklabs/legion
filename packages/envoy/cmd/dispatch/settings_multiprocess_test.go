//go:build multiprocess

package main

import (
	"maps"
	"slices"
	"testing"
)

// TestSettingsReachTheirReaders has this build tag for its time limit: its cases run one after
// another, and on a busy machine they take half of what a part of dispatch_test may.
//
//nolint:paralleltest
func TestSettingsReachTheirReaders(t *testing.T) {
	for _, name := range slices.Sorted(maps.Keys(settingReaderCases)) {
		t.Run(name, settingReaderCases[name])
	}
}

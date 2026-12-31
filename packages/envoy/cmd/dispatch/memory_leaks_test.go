//go:build memory

package main

import "testing"

const c28Measured = false

// TestTheLeaksOfC28AreFixed holds check c31: it has one subtest for each leak that check c28
// names on INFRA-1588, and the pull request that fixes a leak adds that leak's subtest. Until c28
// has measured production it names no leak, and the test says so.
func TestTheLeaksOfC28AreFixed(t *testing.T) {
	if !c28Measured {
		t.Log("check c28 has recorded no result on INFRA-1588 yet, so it names no leak to hold fixed")
	}
}

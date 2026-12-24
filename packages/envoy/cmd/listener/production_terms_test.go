//go:build testhooks

package main

import "testing"

func TestTheWritesOfEachPathToTheSessionInterestAndKnownBuckets(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"unchanged registration",
		"clean stop",
		"role claim without takeover",
		"role claim with takeover",
		"session reap",
		"reap known write",
		"consumer repair rewrite",
		"interest stop",
		"interest delete",
		"interest chunk collection",
		"known chunk collection",
		"known refresh",
		"edge renewal",
		"edge gap mark set",
		"edge gap mark clear",
		"role-claim reap",
		"edge role release",
	} {
		t.Run(path, func(t *testing.T) {
			runTermWeight(t, path)
		})
	}
}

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
		"binding_create",
		"binding_release",
		"binding_recheck",
		"role-claim reap",
		"edge role release",
	} {
		t.Run(path, func(t *testing.T) {
			runTermWeight(t, path)
		})
	}
}

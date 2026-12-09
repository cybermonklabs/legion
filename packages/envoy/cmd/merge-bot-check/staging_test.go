package main

import (
	"testing"
)

func TestStagingFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		// drill-pass is synthetic. The staging push drill supplies its live replacement.
		{"drill-pass", 0, ""},
		{"other-sha", 1, "head_sha"},
		{"missing-job", 1, "shard (x86-64-3)"},
		{"pull-request-plan", 1, "x86-64-worker-image"},
		{"no-cache-read", 1, "cache read"},
		{"one-level-ref", 1, "head_branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "staging", tc)
		})
	}
}

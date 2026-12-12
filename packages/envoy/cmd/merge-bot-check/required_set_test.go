package main

import (
	"testing"
)

func TestRequiredSetFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"today", 1, "ci-ok"},
		{"lacks-legion-verdict", 1, "legion-verdict"},
		{"lacks-merge-bot", 1, "merge-bot"},
		{"cutover", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "required-set", tc)
		})
	}
}

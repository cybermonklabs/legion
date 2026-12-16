package main

import (
	"testing"
)

func TestRequiredSetFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"today", 1, "ci-ok"},
		{"cutover-base", 0, ""},
		{"cutover-private-names", 0, ""},
		{"cutover-both-optional", 0, ""},
		{"cutover-extra-ci-ok", 1, "ci-ok"},
		{"cutover-extra-other", 1, "unexpected-check"},
		{"lacks-pr-title", 1, "pr-title"},
		{"lacks-merge-bot", 1, "merge-bot"},
		{"cutover", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "required-set", tc)
		})
	}
}

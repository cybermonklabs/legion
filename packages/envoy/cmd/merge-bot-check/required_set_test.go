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
		{"merge-bot-unpinned", 1, "merge-bot from any App"},
		{"merge-bot-implementer-app", 1, "merge-bot from App 5341240"},
		{"pr-title-unpinned", 1, "pr-title from any App"},
		{"pr-title-other-app", 1, "pr-title from App 5341305"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "required-set", tc)
		})
	}
}

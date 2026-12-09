package main

import (
	"testing"
)

func TestGithubGroupsFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"all-merge", 0, ""},
		{"one-left-out", 1, "#10"},
		{"control-nothing-merged", 0, ""},
		{"control-one-merged", 1, "#1"},
		{"no-pr-title", 1, "pr-title"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "github-groups", tc)
		})
	}
}

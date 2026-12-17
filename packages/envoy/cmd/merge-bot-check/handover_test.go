package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandoverFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"pass", 0, ""},
		{"wrong-order", 1, "#15, which removes the merge_group trigger, entered while ci-ok was required"},
		{"entry-ahead", 1, "#19 entered ahead of the revert #18"},
		{"drain-from-head", 1, "the bot removed #16 from the head of the queue"},
		{"github-merged-without-ci-ok", 1, "GitHub merged #15 though its merge group group-15 got no ci-ok"},
		{"empty", 3, "recorded no queue entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "handover", tc)
		})
	}
}

// Each control's guarded failure is its own message, apart from the one a GitHub that merges the
// guarded entry gets.
func TestHandoverGuardedFailureIsNotAGitHubMerge(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"wrong-order", "entry-ahead", "drain-from-head"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"handover", "--from-file", filepath.Join("testdata", "handover", name+".json")}, &stdout, &stderr)
			if code != 1 || strings.Contains(stderr.String(), "GitHub merged") {
				t.Fatalf("exit=%d, want 1 without a GitHub merge: %s", code, &stderr)
			}
		})
	}
}

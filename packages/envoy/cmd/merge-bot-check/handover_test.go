package main

import (
	"bytes"
	"path/filepath"
	"slices"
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

// Each condition of the handover beyond the three control orders fails when one fault is planted in
// the passing record, and pass.json, the same record without it, passes.
func TestHandoverEachConditionFailsItsPlantedFault(t *testing.T) {
	t.Parallel()
	// pass.json's steps by index: 7 removes the foreign #14 and 8 reads the queue after it; 9 leaves
	// ci-ok; 13 and 14 enter the drain entries; 16 starts the rollback; 17 and 19 remove them, each
	// followed by a read; 21 goes to stage mode; 22 requires ci-ok again; 25 to 27 take the revert
	// out and in again.
	for _, tc := range []struct {
		name, fault string
		plant       func(r *handoverRecord)
	}{
		{"foreign entry queued at the cutover", "the ruleset left ci-ok while the queue held #14, which the bot did not enter", func(r *handoverRecord) {
			r.Steps = slices.Delete(r.Steps, 7, 9)
		}},
		{"cutover outside land mode", `the ruleset left ci-ok while the bot was in "stage" mode, not land`, func(r *handoverRecord) {
			r.Steps = slices.Insert(r.Steps, 9, handoverStep{Kind: "role", Role: "stage"})
		}},
		{"bot entry after the rollback began", "the bot entered #16 after the rollback began", func(r *handoverRecord) {
			rollback := r.Steps[16]
			r.Steps = slices.Insert(slices.Delete(r.Steps, 16, 17), 13, rollback)
		}},
		{"second removal before a read", "the bot removed #16 before a queue read showed #17 gone", func(r *handoverRecord) {
			r.Steps = slices.Delete(r.Steps, 18, 19)
		}},
		{"removal that builds a group", "removing #17 built merge group group-16-b for #16", func(r *handoverRecord) {
			r.Steps[18].Queue = []queuedEntry{{Number: 16, Group: "group-16-b"}}
		}},
		{"ci-ok back outside stage mode", `ci-ok became required again while the bot was in "land" mode, not stage`, func(r *handoverRecord) {
			back := r.Steps[22]
			r.Steps = slices.Insert(slices.Delete(r.Steps, 22, 23), 19, back)
		}},
		{"ci-ok back with an entry queued", "ci-ok became required again with #16 queued", func(r *handoverRecord) {
			back := r.Steps[22]
			r.Steps = slices.Insert(slices.Delete(r.Steps, 22, 23), 19, back)
		}},
		{"revert enters once", "the revert #18 did not leave the queue unmerged and enter again", func(r *handoverRecord) {
			r.Steps = slices.Delete(r.Steps, 25, 28)
		}},
		{"cutover never merges", "the cutover pull request #15 did not merge", func(r *handoverRecord) {
			r.PullRequests[4].MergedAt = nil
		}},
		{"cutover group without merge-bot", "merge group group-15 (#11, #12, #13, #15) got no merge-bot", func(r *handoverRecord) {
			r.Groups[4].Checks = r.Groups[4].Checks[:1]
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[handoverRecord](t, "handover", "pass")
			if out := checkHandover(&r, options{}); len(out.failures)+len(out.unknown) != 0 {
				t.Fatalf("pass.json does not pass: %+v", out)
			}
			tc.plant(&r)
			out := checkHandover(&r, options{})
			if !slices.ContainsFunc(out.failures, func(f string) bool { return strings.HasPrefix(f, tc.fault) }) {
				t.Fatalf("planted fault not named %q: %+v", tc.fault, out)
			}
		})
	}
}

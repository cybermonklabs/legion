package main

import (
	"slices"
	"strings"
	"testing"
)

// A group GitHub tested has no full run of main after its last merge: Dispatch records runs of
// main only for a group the build service tested, and GitHub's runs of main test only the targets
// a change affects. So outcome (a) fails for it even when its staging run, its landed record or
// the Actions settings cannot be read; what cannot be read leaves only outcome (b) UNKNOWN. The
// exit is 1, never 3 and never 0.
func TestGoalFailsAGitHubGroupWhoseEvidenceIsUnread(t *testing.T) {
	t.Parallel()
	const (
		staging = "019b0234-1234-7000-8000-000000000001"
		fail    = "after staging " + staging + "'s last merge, commit landed-c, no full run tested the new main: Dispatch records no run of main for a staging that GitHub tested, and GitHub's runs of main test only the targets a change affects"
		outcome = "outcome (b) of staging " + staging + " is UNKNOWN: its merges #1, #2, #3 have no readable evidence: "
	)
	for _, tc := range []struct {
		name    string
		replay  func(*testing.T, *goalRecord) goalReplay
		unknown string
	}{
		{"staging run unread", func(t *testing.T, r *goalRecord) goalReplay {
			goalNoStagingRun(r)
			return replayGoal(t, r, nil)
		}, outcome + "its staging run cannot be read"},
		{"no landed record", func(t *testing.T, r *goalRecord) goalReplay {
			r.Landed = nil
			return replayGoal(t, r, nil)
		}, outcome + "no landed record holds that staging"},
		{"no Actions settings", func(t *testing.T, r *goalRecord) goalReplay {
			r.Actions, r.MainRecordWorkflow = nil, ""
			return replayGoalFlags(t, r, withoutActions(goalTestedBy("github", nil)))
		}, outcome + "no Actions settings for this evidence; supply --actions-config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := goalWeekRecord(t)
			if len(r.Stagings) != 1 || r.Stagings[0].ID != staging || r.Stagings[0].Tester == "build" {
				t.Fatalf("the week holds stagings %+v, want the one staging %s tested on GitHub, so this case judges nothing", r.Stagings, staging)
			}
			g := tc.replay(t, r)
			failures, unknowns := g.faults("FAIL: "), g.faults("UNKNOWN: ")
			switch {
			case g.code != 1:
				t.Fatalf("exit %d, want 1: %s", g.code, g.report())
			case strings.Contains(g.stdout, "PASS"):
				t.Fatalf("a FAIL beside PASS: %s", g.report())
			case !slices.Equal(failures, []string{fail}):
				t.Fatalf("FAIL lines %q, want only %q", failures, fail)
			case !slices.ContainsFunc(unknowns, func(line string) bool { return strings.HasPrefix(line, tc.unknown) }):
				t.Fatalf("UNKNOWN lines %q, want one starting %q", unknowns, tc.unknown)
			case slices.ContainsFunc(unknowns, func(line string) bool { return strings.Contains(line, "the outcomes of staging") }):
				t.Fatalf("UNKNOWN lines %q leave outcome (a) unknown as well", unknowns)
			}
		})
	}
}

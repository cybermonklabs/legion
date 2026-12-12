package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// stepCommitsTested is the commit the tester's first completion reports: a commit other than the
// pull request's head, stepRecordsHead, at which every run of the walk starts, so the record of
// that run starts at one commit and ends at another.
const stepCommitsTested = "0123456789abcdef0123456789abcdef01234567"

// The whole daemon, booted on a store of its own over the real Dispatch of this checkout
// (newStepRecordsRig), writes the commits each run of a step started and ended at, and a reader
// reads them back on each record through the issue's steps read, GET /api/v1/issues/{key}/steps.
// The issue's pull request stands open at stepRecordsHead throughout. The walk runs the tester's
// step twice: its first run starts at that head and its completion reports stepCommitsTested, a
// person's request for changes sends the work back, and its second run starts at that head again
// and its completion names that head (the rig's testCompletion). So the first record starts at the
// head and ends at the commit its completion named, and the second starts and ends at the pull
// request's head. The second completion names its commit, so it does not reach endRun's fallback
// for a completion that names none.
//
// Catches: the end of a run that writes no end commit (workflow's endRun), where the first
// record's end names none, and the outbox's step record arm that sends no commits to Dispatch's
// commit-set route (outbox.run, publishStepCommits), where Dispatch holds neither commit of either
// run.
func TestAStepRunsCommitsReachDispatchThroughTheStepsRead(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	r.implement()
	r.work(claim.RoleTester, "test", api.HandoffCompleteRequest{Summary: "every criterion holds", Commit: stepCommitsTested},
		phase.Reviewing)
	r.review("CHANGES_REQUESTED", phase.Implementing)
	r.implement()
	r.test()

	want := []struct {
		attempt    int
		start, end string
	}{
		{attempt: 1, start: stepRecordsHead, end: stepCommitsTested},
		{attempt: 2, start: stepRecordsHead, end: stepRecordsHead},
	}
	named := func(commit *string) string {
		if commit == nil || *commit == "" {
			return "<none>"
		}
		return *commit
	}
	r.waitSteps("the commits of the tester's two runs", func(read stepRecordsRead) error {
		for _, w := range want {
			got := read.find("step", 3, w.attempt)
			start, end := named(got.StartCommit), named(got.EndCommit)
			switch {
			case got.ID == "":
				return fmt.Errorf("the read holds no record of the tester's run %d", w.attempt)
			case start != w.start || end != w.end:
				return fmt.Errorf("the tester's run %d starts at %s and ends at %s, want it to start at %s and end at %s",
					w.attempt, start, end, w.start, w.end)
			}
		}
		return nil
	})
}

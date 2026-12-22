package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
)

// stepCommitsTested is the commit the tester's first completion reports: a commit other than the
// pull request's head, stepRecordsHead, at which every run of the walk starts, so the record of
// that run starts at one commit and ends at another.
const stepCommitsTested = "0123456789abcdef0123456789abcdef01234567"

// The whole daemon, booted on a store of its own over the real Dispatch of this checkout
// (newStepRecordsRig), writes the commits each run of a step started and ended at, and a reader
// reads them back on each record through the issue's steps read, GET /api/v1/issues/{key}/steps.
// The issue's pull request stands open at stepRecordsHead throughout. The walk runs the tester's
// step twice: its first run starts at that head and its completion reports stepCommitsTested (ahead
// of stepRecordsHead in newStepRecordsGitHub), a person's request for changes sends the work back,
// and its second run starts at that head again and its completion explicitly reports that head
// (r.test -> testCompletion(stepRecordsHead)). So the first record starts at stepRecordsHead and
// ends at stepCommitsTested, and the second starts and ends at stepRecordsHead.
//
// Catches: the end of a run that writes no end commit (workflow's endRun), where the first
// record's end names none, and the outbox's step record arm that sends no commits to Dispatch's
// commit-set route (outbox.run, publishStepCommits), where Dispatch holds neither commit of either
// run.
//
// The walk names serial steps for its project: on the default steps, which join the tester and
// the reviewer, a tester's report of another head than the pull request's runs the tester again on
// that head (R25: a report of another head runs that step again), so the request for changes
// would not return the work.
func TestAStepRunsCommitsReachDispatchThroughTheStepsRead(t *testing.T) {
	t.Parallel()
	named := func(value *string) string {
		if value == nil || *value == "" {
			return "<none>"
		}
		return *value
	}
	number := func(value *int) int {
		if value == nil {
			return 0
		}
		return *value
	}
	r := newStepRecordsRig(t, 1, func(r *stepRecordsRig) {
		serial, err := stepplan.ParseSteps("planner implementer tester reviewer acceptance:owner")
		if err != nil {
			t.Fatal(err)
		}
		r.cfg.Projects[r.cfg.Project] = config.Project{DefaultSteps: serial}
	})
	r.plan()
	r.implement()
	// Dispatch keeps the first pair it receives. Checking only completed runs would miss an early write.
	r.waitSteps("the tester's open run with no pull request", func(read stepRecordsRead) error {
		start := read.find("step", 3, 1)
		if start.ID == "" {
			return fmt.Errorf("the read holds no record of the tester's first run")
		}
		if start.Repo != nil || start.PullRequest != nil {
			t.Fatalf("the tester's open run names %s#%d; want neither pull request field", named(start.Repo), number(start.PullRequest))
		}
		return nil
	})
	r.work(claim.RoleTester, "test", api.HandoffCompleteRequest{Summary: "every criterion holds", Verdict: "pass", Commit: stepCommitsTested},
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
	r.waitSteps("the commits and pull request of the tester's two runs", func(read stepRecordsRead) error {
		for _, w := range want {
			got := read.find("step", 3, w.attempt)
			start, end := named(got.StartCommit), named(got.EndCommit)
			switch {
			case got.ID == "":
				return fmt.Errorf("the read holds no record of the tester's run %d", w.attempt)
			case start != w.start || end != w.end:
				return fmt.Errorf("the tester's run %d starts at %s and ends at %s, want it to start at %s and end at %s",
					w.attempt, start, end, w.start, w.end)
			case named(got.Repo) != liveRepo || number(got.PullRequest) != r.number:
				return fmt.Errorf("the tester's run %d names %s#%d, want %s#%d", w.attempt,
					named(got.Repo), number(got.PullRequest), liveRepo, r.number)
			}
		}
		return nil
	})
}

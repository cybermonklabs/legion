package daemon

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

const stepCommitsTested = "0123456789abcdef0123456789abcdef01234567"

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
	r := newStepRecordsRig(t, 1)
	r.plan()
	r.implement()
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

package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func wakeRecordAt(t *testing.T, rig wakeRig, head string) {
	t.Helper()
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: head, Failing: []string{}})
}

func noWake(t *testing.T, rig wakeRig, what string) {
	t.Helper()
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("after %s the supervise start rows = %+v, want none", what, starts)
	}
	if resumes := wakeResumes(t, rig.pool); len(resumes) != 0 {
		t.Fatalf("after %s the pod resumes = %v, want none", what, resumes)
	}
}

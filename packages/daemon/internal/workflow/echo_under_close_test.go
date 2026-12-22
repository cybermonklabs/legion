package workflow

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The echo of a phase status the daemon wrote before a close can reach the record after the close
// committed. The engine records it with the committed done kept, at its sequence, so admission
// records nothing over it (echoUnderClose). A person's move and a route's confirmed move are left
// to admission, as every other newer status of a closed issue is.
func TestTheEchoOfAPhaseStatusUnderACloseKeepsTheCommittedDone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status string
		daemon bool
		move   bool
		kept   bool
	}{
		{name: "the daemon's testing echo", status: "testing", daemon: true, kept: true},
		{name: "the daemon's needs_review echo", status: "needs_review", daemon: true, kept: true},
		{name: "control: a person's testing", status: "testing"},
		{name: "control: a route's confirmed in_progress", status: "in_progress", daemon: true, move: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
				Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
			seedTreeLifecycle(t, pool, "LEGION-1")
			seedAt(t, pool, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
				Parent: record.ParentOf("LEGION-1"), Title: "Child", Phase: phase.Done, Generation: 1, Status: record.DoneStatus, DispatchStatus: "retro", Rank: "V", LastDispatchSeq: 1}, phase.Done)
			fact := intake.DispatchIssue{Key: "LEGION-2", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: tc.status, Title: "Child",
				Parent: "LEGION-1", Rank: "V", DaemonActor: tc.daemon}
			if tc.move {
				fact.StatusMoveSeq = fact.Seq
			}
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "dispatch", "echo", fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the event: %v", err)
			}
			got := *issueRecord(t, pool, "LEGION-2")
			kept := got.Phase == phase.Done && got.Status == record.DoneStatus && got.DispatchStatus == tc.status && got.LastDispatchSeq == 2
			if kept != tc.kept {
				t.Fatalf("after the %s event, LEGION-2 = phase %s, status %s, DispatchStatus %s at %d; kept the done over it %t, want %t",
					tc.status, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, kept, tc.kept)
			}
		})
	}
}

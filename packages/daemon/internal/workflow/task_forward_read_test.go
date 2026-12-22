package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Using the issue phase drops the forward read of #42 while the other task reviews #45.
// A synchronize of #45 is the control: it must not ask for a forward read while still in review.
func TestForwardMergeReadIsQueuedForTheTaskAtMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := independentMerges(t, pool, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
	issueStandsIn(t, pool, root.Key, phase.Reviewing)
	apply := applyLiveMerge(t, pool, noCheckEngine())
	branch := claim.IssueBranch(root.Key)
	mark := lastOutboxID(t, pool)
	for _, pr := range []struct {
		number             int
		branch, before, at string
	}{
		{42, branch, "head", "forward-a"},
		{45, branch + ".b", "head-b", "forward-b"},
	} {
		mustTake(t, "synchronize "+pr.branch, apply("synchronize-"+pr.branch, intake.PullRequestSynchronized{
			Repo: root.GitHubRepo, Number: pr.number, Branch: pr.branch, Base: "main",
			Before: pr.before, HeadSHA: pr.at, Sender: "legion-merger[bot]",
		}))
	}

	first := storedPullRequest(t, pool, root.GitHubRepo, 42)
	second := storedPullRequest(t, pool, root.GitHubRepo, 45)
	if first == nil || first.ForwardRead == nil || first.ForwardRead.Head != "forward-a" || first.ForwardRead.Task != "a" {
		t.Fatalf("synchronize of #42 recorded %+v; want a pending forward read of task a at forward-a while b is reviewing", first)
	}
	if second == nil || second.HeadSHA != "forward-b" || second.ForwardRead != nil {
		t.Fatalf("synchronize of #45 recorded %+v; want the new head without a read while task b is reviewing", second)
	}
	var queued []record.ForwardMergeRead
	for _, payload := range payloadsSince(t, pool, mark) {
		if read, ok := payload.(record.ForwardMergeRead); ok {
			queued = append(queued, read)
		}
	}
	if len(queued) != 1 || queued[0] != first.ForwardRead.ForwardMergeRead {
		t.Fatalf("queued forward reads = %+v; want only the pending read of #42", queued)
	}
}

package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

var p0Priorities = []record.Priority{record.P0, record.P1, record.P2, record.P3, record.NoPriority}

func p0Holder(t *testing.T, pool *pgxpool.Pool, key, rank string, priority record.Priority) {
	t.Helper()
	seedSlottedInPhase(t, pool, testProject, key, rank, phase.Admitted, func(issue *record.Issue) { issue.Priority = priority })
}

func p0Queued(t *testing.T, pool *pgxpool.Pool, key, rank string, priority record.Priority, shape func(*record.Issue)) {
	t.Helper()
	queued := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: key, Tree: key, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: rank, HandedOver: true, Priority: priority}
	if shape != nil {
		shape(&queued)
	}
	putIssue(t, pool, queued)
}

func p0Tree(t *testing.T, pool *pgxpool.Pool, root, rank string, priority record.Priority, approved bool) {
	t.Helper()
	gate := record.DesignGate{Issue: root, ArtifactID: "artifact-" + root, LatestVersion: 1}
	if !approved {
		seedSlottedInPhase(t, pool, testProject, root, rank, phase.Admitted, func(issue *record.Issue) { issue.Priority = priority })
		seedGate(t, pool, gate)
		return
	}
	gate.ApprovedVersion, gate.ApprovedMark = new(1), record.EventMark{Seq: 4, At: fixedNow.Add(-time.Hour)}
	putIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: root, Tree: root, Phase: phase.Accepting, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review", Rank: rank,
		HandedOver: true, Priority: priority})
	seedLifecycle(t, pool, root)
	seedGate(t, pool, gate)
}

func p0Member(t *testing.T, pool *pgxpool.Pool, root, key, rank string, stands phase.Phase, status string, priority record.Priority) {
	t.Helper()
	parent := root
	putIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: key, Tree: root, Parent: &parent, Phase: stands, Generation: 1, Status: status, DispatchStatus: status, Rank: rank,
		LastDispatchSeq: 2, Priority: priority})
}

func priorityEvent(key, status, rank string, seq int64, priority record.Priority) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status, Title: key,
		Rank: rank, Priority: priority, HandedOver: handed}
}

func priorityName(priority record.Priority) string {
	if name := priority.String(); name != "" {
		return name
	}
	return "none"
}

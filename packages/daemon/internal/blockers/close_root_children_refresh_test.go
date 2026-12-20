package blockers

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestTickRefreshesChildrenOfClosableRootBeforeItsGateOpens(t *testing.T) {
	pool := migratedPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := record.Issue{Key: "LEGION-801", Tree: "LEGION-801", Project: testProject, Title: "root", Phase: phase.Admitted,
		Generation: 1, Status: "in_progress", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	parent := root.Key
	child := record.Issue{Key: "LEGION-802", Tree: root.Key, Parent: &parent, Project: testProject, Title: "child", Phase: phase.Admitted,
		Generation: 1, Status: "in_progress", HandedOver: true, Repo: root.Repo, DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo}
	parked := root
	parked.Key, parked.Tree, parked.Status = "LEGION-803", "LEGION-803", "backlog"
	inTx(t, pool, func(tx pgx.Tx) {
		for _, issue := range []record.Issue{root, child, parked} {
			if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
				t.Fatalf("seed %s: %v", issue.Key, err)
			}
		}
	})
	inTx(t, pool, func(tx pgx.Tx) {
		_, parents, err := WaitedOn(ctx, tx, records, testProject, []record.DesignStep{record.DesignStepSpec}, time.Now())
		if err != nil {
			t.Fatalf("select tick reads: %v", err)
		}
		if !slices.Equal(parents, []string{root.Key}) {
			t.Fatalf("parents whose children the tick refreshes = %v; want only closable root %s, before its gate opens", parents, root.Key)
		}
	})
}

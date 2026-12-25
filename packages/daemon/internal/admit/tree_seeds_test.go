package admit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const minimalDeployment = `project: LEGION
state_dir: /var/lib/legion
postgres_dsn: postgres://legion@127.0.0.1:5432/legion
dispatch_url: http://127.0.0.1:8080
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
projects:
  LEGION: {}
gates:
  design: root-issues
github_apps:
  implement:
    app_id: "1"
    private_key: implement-test-key
  review:
    app_id: "2"
    private_key: review-test-key
nats_urls: [nats://127.0.0.1:4222]
`

func deployment(t *testing.T, lines string) config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(path, []byte(minimalDeployment+lines), 0o600); err != nil {
		t.Fatalf("write the deployment file: %v", err)
	}
	cfg, err := config.LoadForValidation(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("load the deployment file: %v", err)
	}
	return cfg
}

func quietRootRecord(key, rank string, standing phase.Phase) record.Issue {
	issue := record.Issue{Key: key, Tree: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: key, Phase: standing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: rank, HandedOver: true}
	switch standing {
	case phase.Held:
		issue.Hold = &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}
	case phase.AwaitingPerson:
		issue.Awaiting = &record.Awaiting{Ask: "ask-" + key, Since: record.EventMark{Seq: 9}}
	case phase.AwaitingChildren:
		waited := fixedNow.Add(-time.Hour)
		issue.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: "Continue " + key + ". Issue: " + key + ". Phase: implementing.",
			Reason: "a review asked for changes, while a Dispatch child of " + key + " was open", Since: waited}
		issue.ChildrenWaitedAt = &waited
	}
	return issue
}

func seedUnslottedRoot(t *testing.T, pool *pgxpool.Pool, key, rank string, standing phase.Phase) record.Issue {
	t.Helper()
	issue := quietRootRecord(key, rank, standing)
	putIssue(t, pool, issue)
	seedLifecycle(t, pool, key)
	return issue
}

func seedQuietRoot(t *testing.T, pool *pgxpool.Pool, key, rank string, standing phase.Phase) record.Issue {
	t.Helper()
	issue := seedUnslottedRoot(t, pool, key, rank, standing)
	if record.KeepsSlot(issue) {
		takeSlot(t, pool, key)
	}
	return issue
}

func seedPullRequest(t *testing.T, pool *pgxpool.Pool, issue string, number int, state record.PullRequestState) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		pr := record.PullRequest{Issue: issue, Repo: "acme/widgets", Number: number, Branch: "legion/" + issue,
			HeadSHA: fmt.Sprintf("head-%d", number), Generation: 1, State: state}
		if err := record.NewStore().PutPullRequest(context.Background(), tx, pr); err != nil {
			t.Fatalf("record the pull request of %s: %v", issue, err)
		}
	})
}

func claimStore(t *testing.T, pool *pgxpool.Pool) *store.Store {
	t.Helper()
	records, err := testpg.OpenStore(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(func() { records.Close() })
	return records
}

func settleMovements(t *testing.T, pool *pgxpool.Pool, keys ...string) time.Time {
	t.Helper()
	var newest time.Time
	if err := pool.QueryRow(context.Background(), "select max(moved_at) from issues").Scan(&newest); err != nil {
		t.Fatalf("read the newest movement of the fixture: %v", err)
	}
	settled := newest.Add(time.Minute).UTC()
	for _, key := range keys {
		markMoved(t, pool, key, settled)
	}
	return settled
}

func seedClaim(t *testing.T, records *store.Store, tree, issue string, role claim.Role, state supervise.ClaimState) {
	t.Helper()
	seedClaimForProject(t, records, testProject, tree, issue, role, state)
}

func seedClaimForProject(t *testing.T, records *store.Store, dispatchProject, tree, issue string, role claim.Role,
	state supervise.ClaimState,
) {
	t.Helper()
	project, err := claim.ProjectToken(dispatchProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", dispatchProject, err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatalf("%s token of %s: %v", role, issue, err)
	}
	if _, err := records.PutClaim(context.Background(), supervise.Claim{Token: token, Project: project, Tree: tree,
		Issue: issue, Role: role, TreeEpoch: 1, Generation: 1, State: state}); err != nil {
		t.Fatalf("record the %s claim of %s in state %s: %v", role, issue, state, err)
	}
}

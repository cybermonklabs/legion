package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestAnAdoptedPanesRepositoryIsTheOneItsIssueWorks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	claims, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(claims.Close)
	client := &repositoryDispatch{issues: map[string]dispatch.Issue{
		"LEGION-8": {Key: "LEGION-8", Project: "LEGION", ResolvedRepo: "acme/widgets"},
		"LEGION-9": {Key: "LEGION-9", Project: "LEGION", ResolvedRepo: "delta/tools"},
	}}
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "Acme/Widgets@main", "delta/tools": "Delta/Tools@trunk"})
	repos := newRepositories("LEGION", ghrepo.Renames{})
	w := &workflowRuntime{pool: pool, records: record.NewStore(), dispatch: client, dispatchProject: "LEGION",
		installs: &installations{}, repositories: repos, log: quietLogger(),
		defaultBranches: newDefaultBranches(roleTokens{}, repos, github.url, defaultBranchTTL, time.Now)}
	putOutboxIssue(t, pool, w.records, record.Issue{Key: "LEGION-2", Tree: "LEGION-2", Project: "LEGION", Title: "root",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", Repo: "zeta/tools", DefaultBranch: "main", GitHubRepo: "zeta/tools"})

	repository := claimRepository(claims.ClaimIssue, w.issueRepository)
	for _, pane := range []struct {
		issue, tree, repo string
		dispatchReads     int
	}{
		{issue: "LEGION-2", tree: "LEGION-2", repo: "zeta/tools"},
		{issue: "LEGION-8", tree: "LEGION-2", repo: "Acme/Widgets", dispatchReads: 1},
		{issue: "LEGION-9", tree: "LEGION-9", repo: "Delta/Tools", dispatchReads: 1},
	} {
		token := mustClaimToken(t, pane.issue, claim.RoleImplementer)
		if _, err := claims.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: pane.tree, Issue: pane.issue,
			Role: claim.RoleImplementer, State: supervise.StateIdle}); err != nil {
			t.Fatalf("record the claim for %s: %v", pane.issue, err)
		}
		if got, err := repository(ctx, token); err != nil || got.String() != pane.repo {
			t.Errorf("repository of %s in tree %s = %s, %v; want %s", pane.issue, pane.tree, got, err, pane.repo)
		}
		if reads := client.rowReads(pane.issue); reads != pane.dispatchReads {
			t.Errorf("Dispatch reads of %s = %d, want %d", pane.issue, reads, pane.dispatchReads)
		}
	}
	unheld := mustClaimToken(t, "LEGION-99", claim.RoleImplementer)
	if got, err := repository(ctx, unheld); !got.IsZero() || err == nil || !strings.Contains(err.Error(), "no claim holds token "+string(unheld)) {
		t.Errorf("repository of unheld token %s = %s, %v; want the claim-store refusal", unheld, got, err)
	}
	if reads := client.rowReads("LEGION-99"); reads != 0 {
		t.Errorf("the unheld token made %d Dispatch reads, want none", reads)
	}
}

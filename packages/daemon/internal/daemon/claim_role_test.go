package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A claim names the repository of each issue of its project that its issue is blocked by, as the
// daemon's copy of Dispatch holds the link, so its role can read the work its issue waits on: a
// finished blocker in another repository among them, as a release issue is blocked by a tooling
// issue whose merged change it must read. A blocker the daemon knows no repository of — one
// Dispatch shows but the daemon never recorded, and a key of which it holds neither a row nor a
// record — and a blocker of another project add none, and so do the issue's Dispatch parent and
// an issue that the claim's issue blocks.
func TestAClaimNamesTheRepositoriesOfTheIssuesItsIssueIsBlockedBy(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	issue := func(key, project, repo string, at phase.Phase, status string) record.Issue {
		return record.Issue{Key: key, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Project: project,
			Title: key, Tree: key, Phase: at, Generation: 1, Status: status, Rank: "A", LastDispatchSeq: 1}
	}
	for _, seeded := range []record.Issue{
		issue("CAPTURE-1", "CAPTURE", "acme/release", phase.Implementing, "in_progress"),
		issue("CAPTURE-2", "CAPTURE", "acme/tools", phase.Done, "done"),
		issue("CAPTURE-4", "CAPTURE", "acme/dependent", phase.Implementing, "in_progress"),
		issue("CAPTURE-5", "CAPTURE", "acme/parent", phase.Implementing, "in_progress"),
		issue(foreignBlocker, foreignProject, "globex/elsewhere", phase.Done, "done"),
	} {
		seedTickIssue(t, pool, seeded)
	}
	// CAPTURE-1 waits on a finished issue in another repository, on one the daemon never recorded
	// (a record always names a repository), on an issue of another project and on a key the daemon
	// holds no row or record of, under its Dispatch parent CAPTURE-5; CAPTURE-4 waits on CAPTURE-1.
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(ctx, tx, record.DispatchReading{Key: "CAPTURE-1", Project: "CAPTURE", Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry("CAPTURE-5"),
			Blockers: record.Carry([]string{"CAPTURE-2", "CAPTURE-3", foreignBlocker, "CAPTURE-404"})})
	}); err != nil {
		t.Fatalf("seed the mirror row of CAPTURE-1: %v", err)
	}
	seedTickMirror(t, pool, "CAPTURE-2", "done", 1)
	seedTickMirror(t, pool, "CAPTURE-3", "done", 1)
	seedTickMirror(t, pool, "CAPTURE-4", "in_progress", 1, "CAPTURE-1")
	seedTickMirror(t, pool, "CAPTURE-5", "in_progress", 1)
	seedForeignMirror(t, pool, foreignBlocker, "done", 1)

	named := claimRepositoriesOnPool(pool, "CAPTURE")
	for _, tc := range []struct {
		issue string
		role  claim.Role
		want  []string
	}{
		{"CAPTURE-1", claim.RoleImplementer, []string{"acme/release", "acme/tools"}},
		{"CAPTURE-1", claim.RoleTester, []string{"acme/release", "acme/tools"}},
		{"CAPTURE-4", claim.RoleImplementer, []string{"acme/dependent", "acme/release"}},
		{"CAPTURE-5", claim.RoleImplementer, []string{"acme/parent"}},
		{"CAPTURE-2", claim.RoleImplementer, []string{"acme/tools"}},
	} {
		repos, err := named(context.Background(), tc.issue, tc.role)
		if err != nil {
			t.Fatalf("the repositories %s on %s names: %v", tc.role, tc.issue, err)
		}
		got := make([]string, 0, len(repos))
		for _, repo := range repos {
			got = append(got, repo.String())
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s on %s names %q, want %q", tc.role, tc.issue, got, tc.want)
		}
	}
}

package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func seedArchitectClaims(t *testing.T, pool *pgxpool.Pool, root string, keys ...string) {
	t.Helper()
	for _, key := range keys {
		token, err := claim.NewToken("acme", key, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation,
			session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'acme', $2, $3, 'architect', 1, $4, '', $5, 0, 0, 0, 0)`,
			token, root, key, "session-"+key, supervise.StateWorking); err != nil {
			t.Fatalf("seed the architect of %s: %v", key, err)
		}
	}
}

func TestTheOwnPullRequestLinkedAndMergedOntoAnotherIssuesBranchIsTheTasksMerge(t *testing.T) {
	t.Parallel()
	const root, child = "ACME-0", "ACME-1"
	const repo, base = "acme/widgets", "legion/ACME-0"
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps(),
		ProductionCheckRole: claim.RoleTester, ProductionCheckBound: checkBound}, nil, testCore)
	apply := func(source, id string, fact intake.Fact) {
		t.Helper()
		if result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), source, id, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
		}
	}
	seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
	seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 42, Branch: base, Base: "main", HeadSHA: "head-42",
		State: record.PullRequestOpen})
	issue := record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}
	seedAt(t, pool, issue, issue.Phase)
	seedArchitectClaims(t, pool, root, root, child)
	seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: base, HeadSHA: "head",
		State: record.PullRequestOpen})
	apply("dispatch", "linked-43", intake.DispatchIssue{Key: child, Parent: root, ResolvedRepo: repo, Seq: 2, Type: "issue.updated",
		Status: issue.Status, Title: issue.Title, Rank: issue.Rank, Links: []intake.PullRequestLink{{Repo: repo, Number: 43}}, LinksKnown: true})
	if pr := storedPullRequest(t, pool, repo, 43); pr == nil || !pr.Linked || pr.Issue != child {
		t.Fatalf("premise: %s#43 is %+v, want %s's own pull request, linked", repo, pr, child)
	}

	apply("github", "merged-43", intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: base,
		MergedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)})
	if pr := storedPullRequest(t, pool, repo, 43); pr == nil || pr.State != record.PullRequestMerged || pr.Base != base || !pr.MergedAsOwn {
		t.Errorf("after its merge onto %s %s#43 is %+v, want it merged there as %s's own merge", base, repo, pr, child)
	}
	got := storedIssue(t, pool, child)
	if got.Phase == phase.Merging {
		t.Errorf("after the merge of %s's own #43 onto %s it stands in %s at %s, want it out of merging: the merge is the task's", child, base, got.Phase, got.Status)
	}
	if got.Merge.Number != 43 || got.Merge.SHA != "merge-43" || got.Merge.Base != base {
		t.Errorf("after the merge of %s's own #43 onto %s its merge snapshot is %+v, want #43 at merge-43 onto %s", child, base, got.Merge, base)
	}
	if told := noticesOf(t, pool, child, record.NoticeKind("pr-merged-into-base")); len(told) != 0 {
		t.Errorf("after the merge of %s's own #43 onto %s its architect holds pr-merged-into-base %+v, want none", child, base, told)
	}
}

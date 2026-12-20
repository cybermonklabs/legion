package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func stackedBaseAcrossRepositoryRename(t *testing.T, name string) {
	t.Helper()
	const root, child, other, masking = "ACME-0", "ACME-1", "ACME-2", "ACME-3"
	const oldName, newName, shared = "acme-old/widgets", "acme-new/widgets", "shared"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	childMerge := intake.PullRequestMerged{Repo: oldName, Number: 43, HeadSHA: "head-43", MergeSHA: "merge-43", Base: shared, MergedAt: childAt}
	const baseRow = "base_under_the_partner_name"
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleTester,
		ProductionCheckBound: checkBound, RepositoryRenames: ghrepo.MustRenames(ghrepo.MustRename(oldName, newName))}, nil, testCore)
	apply := func(id string, fact intake.Fact) {
		t.Helper()
		if result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "renamed", id, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
		}
	}
	seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: oldName, GitHubRepo: oldName,
		DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
	issue := record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: oldName, GitHubRepo: oldName,
		DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}
	seedAt(t, pool, issue, phase.Merging)
	seedAt(t, pool, record.Issue{Key: other, Tree: other, Project: "ACME", Repo: newName, GitHubRepo: newName,
		DefaultBranch: "main", Title: "other", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "C"}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: masking, Tree: masking, Project: "ACME", Repo: oldName, GitHubRepo: oldName,
		DefaultBranch: "main", Title: "masking", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "D"}, phase.Implementing)
	seedStackedArchitects(t, pool, root, child)
	masker := record.PullRequest{Issue: masking, Repo: oldName, Number: 101, Branch: shared, Base: "release/draft", HeadSHA: "head-101",
		State: record.PullRequestOpen, Failing: []string{}}
	if name == baseRow {
		masker.Issue, masker.State = child, record.PullRequestClosed
	}
	partner := record.PullRequest{Issue: other, Repo: newName, Number: 102, Branch: shared, Base: "main", HeadSHA: "head-102",
		State: record.PullRequestOpen, Failing: []string{}}
	seedPR(t, pool, masker)
	seedPR(t, pool, partner)
	seedPR(t, pool, record.PullRequest{Issue: child, Repo: oldName, Number: childMerge.Number, Branch: "legion/ACME-1", Base: shared,
		HeadSHA: childMerge.HeadSHA, State: record.PullRequestOpen, Failing: []string{}})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.ReplacePullRequestLinks(t.Context(), tx, masker.Issue, []record.PullRequestLink{{Repo: oldName, Number: masker.Number}}); err != nil {
			return err
		}
		return records.ReplacePullRequestLinks(t.Context(), tx, other, []record.PullRequestLink{{Repo: newName, Number: partner.Number}})
	})
	assertRecorded := func(when string, partnerState record.PullRequestState) {
		t.Helper()
		for _, want := range []record.PullRequest{{Issue: masker.Issue, Repo: oldName, Number: masker.Number, State: masker.State},
			{Issue: other, Repo: newName, Number: partner.Number, State: partnerState}} {
			var rows []record.PullRequest
			seedRecord(t, pool, func(tx pgx.Tx) (err error) {
				rows, err = record.NewStore().PullRequestRowsOnBranch(t.Context(), tx, want.Repo, shared)
				return err
			})
			if len(rows) != 1 || rows[0].Issue != want.Issue || rows[0].Repo != want.Repo || rows[0].Number != want.Number ||
				rows[0].State != want.State || !rows[0].Linked {
				t.Fatalf("premise %s: the rows of %s on %s = %+v, want only %s's linked #%d, %s", when, want.Repo, shared, rows,
					want.Issue, want.Number, want.State)
			}
		}
		for _, want := range []record.Issue{{Key: root, GitHubRepo: oldName}, {Key: child, GitHubRepo: oldName}, {Key: other, GitHubRepo: newName}} {
			if got := issueRecord(t, pool, want.Key); got == nil || got.GitHubRepo != want.GitHubRepo {
				t.Fatalf("premise %s: %s = %+v, want it recorded on %s", when, want.Key, got, want.GitHubRepo)
			}
		}
	}
	assertRecorded("before the child's merge", record.PullRequestOpen)

	apply("child-merged", childMerge)
	if got := storedIssue(t, pool, child); got.Phase != phase.Merging || got.Status != "retro" {
		t.Fatalf("%s phase/status after its merge into %s = %s/%s, want merging/retro", child, shared, got.Phase, got.Status)
	}
	if got := storedIssue(t, pool, child).Merge; got.Merged() {
		t.Fatalf("%s merge snapshot after its merge into %s = %+v, want none", child, shared, got)
	}
	if got := recordedPR(t, pool, child); got.State != record.PullRequestMerged || got.Base != shared || !got.MergedIntoIssueBase {
		t.Fatalf("%s's pull request after its merge = %+v, want merged into %s, another issue's branch", child, got, shared)
	}
	assertStackedMergeNotice(t, pool, issue)
	if writes := statusWrites(t, pool, child); len(writes) != 0 {
		t.Fatalf("Dispatch status writes for %s = %+v, want none", child, writes)
	}
	if check := productionCheck(t, pool, child); check != nil {
		t.Fatalf("production check after %s's merge = %+v, want none", child, check)
	}
	if name == baseRow {
		apply("restart", intake.DaemonBooted{Boot: 1})
		if got := storedIssue(t, pool, child); got.Phase != phase.Merging || got.Status != "retro" || got.Merge.Merged() {
			t.Fatalf("%s after a restart = %s/%s with merge %+v, want merging/retro and no merge snapshot", child, got.Phase, got.Status, got.Merge)
		}
		return
	}

	carrierAt := childAt.Add(2 * time.Minute)
	apply("partner-merged", intake.PullRequestMerged{Repo: newName, Number: partner.Number, HeadSHA: partner.HeadSHA, MergeSHA: "merge-102",
		Base: "main", MergedAt: carrierAt})
	assertRecorded("before the child's close", record.PullRequestMerged)
	if got := storedPullRequest(t, pool, newName, partner.Number); got == nil || got.MergeSHA != "merge-102" || !got.MergedAt.Equal(carrierAt) ||
		got.MergedIntoIssueBase {
		t.Fatalf("premise: %s#%d after its merge = %+v, want merged into main at merge-102 at %s", newName, partner.Number, got, carrierAt)
	}
	if check := productionCheck(t, pool, child); check != nil {
		t.Fatalf("production check before %s's close = %+v, want none", child, check)
	}
	apply("child-done", intake.DispatchIssue{Key: child, ResolvedRepo: oldName, Seq: 2, Type: "issue.closed", Status: record.DoneStatus,
		Title: issue.Title, Parent: root, Rank: issue.Rank})
	if got := storedIssue(t, pool, child).Phase; got != phase.Done {
		t.Fatalf("%s phase after its close = %s, want done", child, got)
	}
	if check := productionCheck(t, pool, child); check != nil {
		t.Fatalf("production check before carrier proof = %+v, want none", check)
	}
	readStackedCarrier(t, pool, child, intake.PullRequestMerged{Repo: newName, Number: partner.Number, MergeSHA: "merge-102"},
		func(fact intake.Fact) { apply("carrier-proof", fact) })
	check := productionCheck(t, pool, child)
	if check == nil || !check.Open() || check.Repo != newName || check.Number != partner.Number || check.MergeSHA != "merge-102" ||
		check.OpenedGeneration != issue.Generation {
		t.Fatalf("production check at %s's close = %+v, want open on %s#%d at merge-102", child, check, newName, partner.Number)
	}
	assertStackedWait(t, pool, child, "", time.Time{})
}

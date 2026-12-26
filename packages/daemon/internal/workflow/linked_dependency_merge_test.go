package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestLinkedPrerequisiteCannotDeliverATaskWithoutAnImplementer(t *testing.T) {
	t.Parallel()
	const key, repo, task = "LEGION-208", "acme/widgets", "verify"
	pool := migratedPool(t)
	engine := noCheckEngine()
	issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Generation: 1, Status: "in_progress"}
	seedAt(t, pool, issue, phase.Admitted)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
		tasks := []record.PlanTask{{Issue: key, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Verify the input.", Merges: true, State: record.TaskWaiting}}
		steps := []record.PlanStep{{Issue: key, Generation: 1, Task: task, Position: 1, Role: "tester", Type: plan.TypeTesting}}
		return engine.store.PutPlan(t.Context(), tx, version, tasks, steps)
	})
	seedAt(t, pool, issue, phase.Merging)
	plain := record.PullRequest{Issue: key, Repo: repo, Number: 42, Base: "main", Branch: "verify-input",
		State: record.PullRequestMerged, HeadSHA: "verified-head", MergeSHA: "verified-merge", MergedAt: stepClock.Add(time.Hour),
		Linked: true, Generation: 1}
	seedPR(t, pool, plain)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		if err := engine.store.ReplacePullRequestLinks(ctx, tx, key, []record.PullRequestLink{{Issue: key, Repo: repo, Number: 42}}); err != nil {
			return err
		}
		current, err := engine.store.Issue(ctx, tx, key)
		if err != nil || current == nil {
			return fmt.Errorf("read the merging issue: %+v, %v", current, err)
		}
		stored, err := engine.store.Plan(ctx, tx, key, 1)
		if err != nil || stored == nil {
			return fmt.Errorf("read the headless task plan: %+v, %v", stored, err)
		}
		scope, found := scopeOn(*current, stored, task)
		if !found || !scope.awaitsMerge() || stored.Implements(task) {
			return fmt.Errorf("want a headless task at its merge, found %t, phase %s", found, scope.standsAt())
		}
		candidate, err := engine.linkedMergeOfTask(ctx, tx, scope, &plain, false)
		if err != nil || candidate == nil || candidate.Number != 42 {
			return fmt.Errorf("control: the ordinary linked merge should deliver #42, got %+v, %v", candidate, err)
		}
		marked, err := engine.store.MarkPullRequestMergeDependency(ctx, tx, key, repo, 42)
		if err != nil || !marked {
			return fmt.Errorf("mark the prerequisite: %t, %v", marked, err)
		}
		if err := engine.store.ReplacePullRequestLinks(ctx, tx, key, nil); err != nil {
			return err
		}
		if err := engine.store.ReplacePullRequestLinks(ctx, tx, key, []record.PullRequestLink{{Issue: key, Repo: repo, Number: 42}}); err != nil {
			return err
		}
		candidate, err = engine.linkedMergeOfTask(ctx, tx, scope, &plain, false)
		if err != nil || candidate != nil {
			return fmt.Errorf("the prerequisite must not deliver the task: got %+v, %v", candidate, err)
		}
		merges, _, err := engine.mergesOfRun(ctx, tx, *current, "production checks")
		if err != nil || len(merges) != 1 || merges[0].Number != 42 {
			return fmt.Errorf("the prerequisite is still a merge the issue can check: got %+v, %v", merges, err)
		}
		ordinary := plain
		ordinary.Number, ordinary.Branch, ordinary.MergeSHA = 41, "ordinary-link", "earlier-merge"
		ordinary.MergedAt = plain.MergedAt.Add(-time.Minute)
		if err := engine.store.PutPullRequest(ctx, tx, ordinary); err != nil {
			return err
		}
		if err := engine.store.ReplacePullRequestLinks(ctx, tx, key, []record.PullRequestLink{
			{Issue: key, Repo: repo, Number: 41}, {Issue: key, Repo: repo, Number: 42},
		}); err != nil {
			return err
		}
		latest, err := engine.newestMergeOfRun(ctx, tx, *current, &plain)
		if err != nil || latest == nil || latest.Number != 42 {
			return fmt.Errorf("Verification must still use the latest merge at #42: got %+v, %v", latest, err)
		}
		delivery, err := engine.linkedMergeOfTask(ctx, tx, scope, &plain, false)
		if err != nil || delivery == nil || delivery.Number != 41 {
			return fmt.Errorf("the newer prerequisite must leave the ordinary delivery at #41: got %+v, %v", delivery, err)
		}
		return nil
	})
}

func TestTransferredLinkedPrerequisiteCannotDeliverTheReceivingTask(t *testing.T) {
	t.Parallel()
	const current, previous = "acme/widgets", "acme/old-widgets"
	renames := ghrepo.MustRenames(ghrepo.MustRename(previous, current))
	for _, tc := range []struct {
		name, sourceRepo, destinationRepo string
		wantDependency                    bool
	}{
		{"same repository name", current, current, true},
		{"previous repository name", previous, current, true},
		{"recipient still uses the previous name", current, previous, true},
		{"same number in an unrelated repository", "acme/gadgets", current, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			linkedDependencyTransfer(t, tc.sourceRepo, tc.destinationRepo, renames, tc.wantDependency)
		})
	}
}

func linkedDependencyTransfer(t *testing.T, sourceRepo, repo string, renames ghrepo.Renames, wantDependency bool) {
	t.Helper()
	const source, key, task = "LEGION-209", "LEGION-208", "verify"
	pool := migratedPool(t)
	engine := noCheckEngine()
	engine.cfg.RepositoryRenames = renames
	issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Generation: 1, Status: "in_progress"}
	original := issue
	original.Key, original.Tree, original.Title = source, source, source
	original.Repo, original.GitHubRepo = sourceRepo, sourceRepo
	seedAt(t, pool, original, phase.Implementing)
	seedAt(t, pool, issue, phase.Admitted)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
		tasks := []record.PlanTask{{Issue: key, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Verify the input.", Merges: true, State: record.TaskWaiting}}
		steps := []record.PlanStep{{Issue: key, Generation: 1, Task: task, Position: 1, Role: "tester", Type: plan.TypeTesting}}
		return engine.store.PutPlan(t.Context(), tx, version, tasks, steps)
	})
	seedAt(t, pool, issue, phase.Merging)
	pull := record.PullRequest{Issue: key, Repo: repo, Number: 42, Base: "main", Branch: "verify-input",
		State: record.PullRequestMerged, HeadSHA: "verified-head", MergeSHA: "verified-merge", MergedAt: stepClock.Add(time.Hour),
		Linked: true, Generation: 1}
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		links := []record.PullRequestLink{{Issue: source, Repo: sourceRepo, Number: 42}}
		if err := engine.store.ReplacePullRequestLinks(ctx, tx, source, links); err != nil {
			return err
		}
		if marked, err := engine.store.MarkPullRequestMergeDependency(ctx, tx, source, sourceRepo, 42); err != nil || !marked {
			return fmt.Errorf("mark source dependency: %t, %v", marked, err)
		}
		if sourceRepo != repo {
			if err := engine.store.ReplacePullRequestLinks(ctx, tx, source, nil); err != nil {
				return err
			}
		}
		if _, err := engine.takeLinks(ctx, tx, issue, []intake.PullRequestLink{{Repo: repo, Number: 42}}, false); err != nil {
			return err
		}
		markers, err := engine.store.PullRequestMergeDependencies(ctx, tx, key)
		if err != nil {
			return err
		}
		if wantDependency {
			if len(markers) != 1 || markers[0].Repo != repo || markers[0].Number != 42 {
				return fmt.Errorf("dependency should be recorded under its new link: %+v", markers)
			}
		} else if len(markers) != 0 {
			return fmt.Errorf("an unrelated repository's pull request number carried a dependency: %+v", markers)
		}
		if err := engine.store.PutPullRequest(ctx, tx, pull); err != nil {
			return err
		}
		current, err := engine.store.Issue(ctx, tx, key)
		if err != nil || current == nil {
			return fmt.Errorf("read the receiving issue: %+v, %v", current, err)
		}
		stored, err := engine.store.Plan(ctx, tx, key, 1)
		if err != nil || stored == nil {
			return fmt.Errorf("read the receiving plan: %+v, %v", stored, err)
		}
		scope, found := scopeOn(*current, stored, task)
		if !found || !scope.awaitsMerge() || stored.Implements(task) {
			return fmt.Errorf("want the headless recipient in Merging, got %s", scope.standsAt())
		}
		candidate, err := engine.linkedMergeOfTask(ctx, tx, scope, &pull, false)
		if err != nil {
			return err
		}
		if wantDependency && candidate != nil {
			return fmt.Errorf("the transferred prerequisite must not deliver the receiving task: got %+v", candidate)
		}
		if !wantDependency && (candidate == nil || candidate.Number != 42) {
			return fmt.Errorf("an ordinary linked merge remains eligible: got %+v", candidate)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

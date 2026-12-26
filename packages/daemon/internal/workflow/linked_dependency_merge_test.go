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
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
		marked, err := engine.store.MarkPullRequestMergeDependency(ctx, tx, key, repo, 42, 5042)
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
		name, sourceRepo, destinationRepo       string
		wantDependency, linkedBeforeDesignation bool
	}{
		{"same repository name", current, current, true, false},
		{"previous repository name", previous, current, true, false},
		{"recipient still uses the previous name", current, previous, true, false},
		{"same number in an unrelated repository", "acme/gadgets", current, false, false},
		{"a different pull request at the reused name", current, current, false, false},
		{"recipient links before the source designates the prerequisite", previous, current, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			linkedDependencyTransfer(t, tc.sourceRepo, tc.destinationRepo, renames, tc.wantDependency, tc.linkedBeforeDesignation)
		})
	}
}

func linkedDependencyTransfer(t *testing.T, sourceRepo, repo string, renames ghrepo.Renames, wantDependency, linkedBeforeDesignation bool) {
	t.Helper()
	const source, key, task = "LEGION-209", "LEGION-208", "verify"
	const githubID = 5042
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
	factCtx := engine.OpenFact(pg.InClass(t.Context(), pg.ClassFacts))
	if err := store.TransactScoped(factCtx, testpg.ForProject(pool),
		"record a transferred dependency", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			links := []record.PullRequestLink{{Issue: source, Repo: sourceRepo, Number: 42}}
			if err := engine.store.ReplacePullRequestLinks(ctx, tx, source, links); err != nil {
				return err
			}
			receivingLinks := []intake.PullRequestLink{{Repo: repo, Number: 42}}
			if linkedBeforeDesignation {
				if _, err := engine.takeLinks(ctx, tx, issue, receivingLinks, false); err != nil {
					return err
				}
				if _, err := engine.pullRequestLinkRead(ctx, tx, intake.PullRequestLinkReadDone{
					Issue: source, Repo: sourceRepo, Number: 42, GitHubID: githubID, HeadRepo: sourceRepo, BaseRepo: sourceRepo,
					Branch: pull.Branch, Base: pull.Base, HeadSHA: pull.HeadSHA, State: record.PullRequestOpen,
				}); err != nil {
					return err
				}
				row, err := engine.store.PullRequestRowByNumber(ctx, tx, sourceRepo, 42)
				if err != nil || row == nil || row.Issue != source || row.State != record.PullRequestOpen || row.HeadSHA != pull.HeadSHA {
					return fmt.Errorf("source link must resolve before designation: %+v, %v", row, err)
				}
			}
			if marked, err := engine.store.MarkPullRequestMergeDependency(ctx, tx, source, sourceRepo, 42, githubID); err != nil || !marked {
				return fmt.Errorf("mark source dependency: %t, %v", marked, err)
			}
			if sourceRepo != repo {
				if _, err := engine.takeLinks(ctx, tx, original, nil, false); err != nil {
					return err
				}
			}
			if !linkedBeforeDesignation {
				if _, err := engine.takeLinks(ctx, tx, issue, receivingLinks, false); err != nil {
					return err
				}
			}
			before, err := engine.store.PullRequestMergeDependencies(ctx, tx, key)
			if err != nil || len(before) != 0 {
				return fmt.Errorf("the name-only receiving link must not inherit a dependency: %+v, %v", before, err)
			}
			if linkedBeforeDesignation {
				opened := pull
				opened.State, opened.MergeSHA, opened.MergedAt = record.PullRequestOpen, "", time.Time{}
				if err := engine.store.PutPullRequest(ctx, tx, opened); err != nil {
					return err
				}
				if _, err := engine.merged(ctx, tx, intake.PullRequestMerged{
					Repo: repo, Number: 42, Base: pull.Base, HeadSHA: pull.HeadSHA, MergeSHA: pull.MergeSHA, MergedAt: pull.MergedAt,
				}); err != nil {
					return err
				}
				stillOpen, err := engine.store.PullRequestRowByNumber(ctx, tx, repo, 42)
				if err != nil || stillOpen == nil || stillOpen.State != record.PullRequestOpen {
					return fmt.Errorf("a merge notice without identity must wait for the link read: %+v, %v", stillOpen, err)
				}
			}
			observedID := int64(githubID)
			if !wantDependency {
				observedID = 6042
			}
			if _, err := engine.pullRequestLinkRead(ctx, tx, intake.PullRequestLinkReadDone{
				Issue: key, Repo: repo, Number: 42, GitHubID: observedID, HeadRepo: repo, BaseRepo: repo,
				Branch: pull.Branch, Base: pull.Base, HeadSHA: pull.HeadSHA, State: record.PullRequestMerged,
				MergeSHA: pull.MergeSHA, MergedAt: pull.MergedAt,
			}); err != nil {
				return err
			}
			row, err := engine.store.PullRequestRowByNumber(ctx, tx, repo, 42)
			if err != nil || row == nil || row.Issue != key || row.State != record.PullRequestMerged {
				return fmt.Errorf("receiver must record its verified merge read: %+v, %v", row, err)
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
			current, err := engine.store.Issue(ctx, tx, key)
			if err != nil || current == nil {
				return fmt.Errorf("read the receiving issue: %+v, %v", current, err)
			}
			stored, err := engine.store.Plan(ctx, tx, key, 1)
			if err != nil || stored == nil {
				return fmt.Errorf("read the receiving plan: %+v, %v", stored, err)
			}
			scope, found := scopeOn(*current, stored, task)
			if !found || stored.Implements(task) {
				return fmt.Errorf("want the headless recipient task, got %+v", scope)
			}
			if !wantDependency {
				if scope.standsAt() != phase.Verifying {
					return fmt.Errorf("the unrelated linked merge must deliver the recipient to Verifying, got %s", scope.standsAt())
				}
				return engine.SettleFact(ctx, tx)
			}
			if !scope.awaitsMerge() {
				return fmt.Errorf("the transferred prerequisite must leave the recipient in Merging, got %s", scope.standsAt())
			}
			candidate, err := engine.linkedMergeOfTask(ctx, tx, scope, &pull, false)
			if err != nil {
				return err
			}
			if candidate != nil {
				return fmt.Errorf("the transferred prerequisite must not deliver the receiving task: got %+v", candidate)
			}
			return engine.SettleFact(ctx, tx)
		}); err != nil {
		t.Fatal(err)
	}
}

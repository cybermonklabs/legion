package workflow

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func seedStackedArchitects(t *testing.T, pool *pgxpool.Pool, root, child string) {
	t.Helper()
	for _, key := range []string{root, child} {
		token := stackedArchitect(t, key)
		if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation,
			session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'acme', $2, $3, 'architect', 1, $4, '', $5, 0, 0, 0, 0)`,
			token, root, key, "session-"+key, supervise.StateWorking); err != nil {
			t.Fatalf("seed the architect of %s: %v", key, err)
		}
	}
}

func stackedArchitect(t *testing.T, issue string) claim.Token {
	t.Helper()
	return stackedClaim(t, issue, claim.RoleArchitect)
}

// stackedClaim is role's own claim token of issue in project ACME, the claim each run SeedAt seeds
// of role's step names.
func stackedClaim(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken("acme", issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func assertStackedMergeNotice(t *testing.T, pool *pgxpool.Pool, issue record.Issue) record.Notice {
	t.Helper()
	notices := noticesOf(t, pool, issue.Key, record.PRMergedIntoBaseNotice)
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
		t.Fatalf("merge notices for %s = %+v, want one %s for an architect", issue.Key, notices, record.PRMergedIntoBaseNotice)
	}
	notice := notices[0]
	parent, child := stackedArchitect(t, issue.Tree), stackedArchitect(t, issue.Key)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		walk, err := record.ReadOwnerWalk(t.Context(), record.NewStore(), tx, "acme", issue.Tree)
		if err != nil {
			return err
		}
		// Without the parent start, this fixture must route to the child's own architect.
		if got, err := walk.Architect(issue, false); err != nil || got != child {
			t.Fatalf("child's architect does not hold its role: walk from %s = %s, %v; want %s", issue.Key, got, err, child)
		}
		recipient, err := walk.Architect(issue, record.NoticeStartsAtParent(notice.Kind, notice.Role))
		if err != nil {
			return err
		}
		if recipient != parent {
			t.Errorf("%s's architect did not get the %s notice: got %s, want %s", issue.Tree, notice.Kind, recipient, parent)
		}
		if recipient == child {
			t.Errorf("%s's own architect got the %s notice, want none", issue.Key, notice.Kind)
		}
		return nil
	})
	return notice
}

func assertStackedNoticeNames(t *testing.T, notice record.Notice, merge intake.PullRequestMerged) {
	t.Helper()
	for _, want := range []string{fmt.Sprintf("#%d", merge.Number), merge.Base} {
		if !strings.Contains(notice.Reason, want) {
			t.Fatalf("merge notice = %q, want it to name %q", notice.Reason, want)
		}
	}
}

func assertStackedWait(t *testing.T, pool *pgxpool.Pool, issue, wantBase string, wantAfter time.Time) {
	t.Helper()
	var base string
	var after *time.Time
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `select stacked_check_base, stacked_check_after from pull_requests where issue = $1`, issue).Scan(&base, &after)
	})
	switch {
	case after == nil && wantAfter.IsZero() && base == wantBase:
		return
	case after != nil && !wantAfter.IsZero() && after.Equal(wantAfter) && base == wantBase:
		return
	}
	t.Fatalf("%s's recorded wait = %q after %v, want %q after %s (zero means no wait)", issue, base, after, wantBase, wantAfter)
}

func readStackedCarrier(t *testing.T, pool *pgxpool.Pool, child string, carrier intake.PullRequestMerged, apply func(intake.Fact)) {
	t.Helper()
	issue := storedIssue(t, pool, child)
	issue.Status, issue.DispatchStatus = record.DoneStatus, record.DoneStatus
	seedIssue(t, pool, issue)
	pr := recordedPR(t, pool, child)
	apply(intake.CloseChecksRead{Issue: child, Generation: issue.Generation, ReadAt: time.Now().UTC().Add(time.Second),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child}, Carriers: []record.CarrierProof{{
			Repo: carrier.Repo, Merge: pr.MergeSHA, Number: carrier.Number, Carrier: carrier.MergeSHA,
		}}}})
}

// A merge into a base that is not another issue's branch is the issue's merge, whatever that base
// is: a long-lived base of the project, a per-issue base, a Legion branch no pull request records,
// or a branch of the issue's own. It moves the issue from merging to verifying, where its close
// waits for the checks of its goal, and tells nobody pr-merged-into-base.
func TestAMergeIntoAProjectBaseIsTheIssuesMerge(t *testing.T) {
	t.Parallel()
	const root, child, repo = "ACME-0", "ACME-1", "acme/widgets"
	for _, tc := range []struct {
		name string
		base string
	}{
		{"long_lived_base", "release/2026-12"},
		{"per_issue_base", "acme-7/base"},
		{"unrecorded_legion_branch", "legion/ACME-9"},
		{"own_branch", "acme-1/task-base"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := New(record.NewStore(), Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps()}, nil, testCore)
			seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
			seedAt(t, pool, record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "child", Phase: phase.Retro, Status: "retro", Generation: 1, Rank: "B"}, phase.Retro)
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: tc.base,
				HeadSHA: "head", State: record.PullRequestOpen})
			project, err := claim.ProjectToken("ACME")
			if err != nil {
				t.Fatal(err)
			}
			implementer, err := claim.NewToken(project, child, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			seedPhase(t, pool, record.PhaseRow{Issue: child, Role: claim.RoleImplementer, Claim: implementer})

			retro := intake.HandoffComplete{Issue: child, Generation: 1, Role: claim.RoleImplementer,
				Claim: implementer, Summary: "retro done", Commit: "head"}
			if result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "api", "retro", retro, completion(pool, engine, "retro"), engine, admissionStub{}); err != nil || result.Refusal != nil {
				t.Fatalf("ApplyFact retro = %+v, %v", result.Refusal, err)
			}
			if got := storedIssue(t, pool, child).Phase; got != phase.Merging {
				t.Fatalf("%s phase before the merge = %s, want %s", child, got, phase.Merging)
			}
			if tc.name == "own_branch" {
				// Under the (repo, number) key, an issue's plan names the branch its own pull
				// request sits on so another unlinked row on a different branch of the same issue
				// is neither the issue's own pull request nor another issue's base.
				seedRecord(t, pool, func(tx pgx.Tx) error {
					v := record.PlanVersion{Issue: child, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
						Source: record.PlanSourceOwner, GivenBy: stackedArchitect(t, root), GivenAt: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
					task := record.PlanTask{Issue: child, Generation: 1, Task: "default", PlanVersion: 1, Branch: "legion/ACME-1",
						BlockText: "Build it.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge}}
					step := record.PlanStep{Issue: child, Generation: 1, Task: "default", Position: 1, Role: "implementer", Type: "implementing"}
					return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, []record.PlanStep{step})
				})
				seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 44, Branch: tc.base,
					Base: "main", HeadSHA: "base-head", State: record.PullRequestOpen})
			}
			merge := intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: tc.base,
				MergedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}
			if result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "github", "merged", merge, engine, admissionStub{}); err != nil || result.Refusal != nil {
				t.Fatalf("ApplyFact merged = %+v, %v", result.Refusal, err)
			}
			if got := storedIssue(t, pool, child).Phase; got != phase.Verifying {
				t.Fatalf("%s phase after the merge into %s = %s, want %s", child, tc.base, got, phase.Verifying)
			}
			if got := storedIssue(t, pool, child).Merge; got.Number != merge.Number || got.SHA != merge.MergeSHA || got.Base != tc.base {
				t.Fatalf("%s merge snapshot after the merge into %s = %+v, want #%d at %s into %s", child, tc.base, got, merge.Number, merge.MergeSHA, tc.base)
			}
			if got := noticesOf(t, pool, child, record.PRMergedIntoBaseNotice); len(got) != 0 {
				t.Fatalf("%s merge notices = %+v, want no %s notice", child, got, record.PRMergedIntoBaseNotice)
			}
		})
	}
}

// A merge of a task's own pull request into the branch of an issue above it in its tree, its
// parent's or an ancestor's, is that task's merge: the child moves to verifying on it, with its
// merge snapshot, and closes once its checks pass. With the project's production check on, the
// check waits for the merge that carries the change to the default branch, and opens on that merge
// at the read after it. A merge into the branch of an issue not above it moves nothing.
func TestAMergeIntoAnAncestorsBranchIsTheTasksMerge(t *testing.T) {
	t.Parallel()
	const root, middle, child, sibling, repo = "ACME-0", "ACME-1", "ACME-2", "ACME-3", "acme/widgets"
	for _, tc := range []struct {
		name   string
		base   string
		checks bool
	}{
		{"into_its_parents_branch", middle, false},
		{"into_an_ancestors_branch", root, false},
		{"into_its_parents_branch_with_a_production_check", middle, true},
		{"into_a_siblings_branch", sibling, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
			cfg := Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return now }}
			if tc.checks {
				cfg.ProductionCheckRole, cfg.ProductionCheckBound = claim.RoleTester, checkBound
			}
			apply := applyFacts(t, pool, New(record.NewStore(), cfg, nil, testCore))
			for at, key := range []string{root, middle, sibling, child} {
				issue := record.Issue{Key: key, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo, DefaultBranch: "main", Title: key,
					Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: string(rune('A' + at))}
				switch key {
				case middle, sibling:
					issue.Parent = new(root)
				case child:
					issue.Parent, issue.Phase, issue.Status = new(middle), phase.Merging, "retro"
				}
				seedAt(t, pool, issue, issue.Phase)
				pr := record.PullRequest{Issue: key, Repo: repo, Number: 40 + at, Branch: claim.IssueBranch(key), Base: "main",
					HeadSHA: "head-" + key, State: record.PullRequestOpen}
				if key == child {
					pr.Base = claim.IssueBranch(tc.base)
				}
				seedPR(t, pool, pr)
			}
			seedStackedArchitects(t, pool, root, child)
			var proofs []record.CarrierProof
			read := func(id string) {
				t.Helper()
				now = now.Add(time.Minute)
				mustSpend(t, id, apply(id, intake.CloseChecksRead{Issue: child, Generation: 1, ReadAt: now,
					Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child}, Carriers: proofs}}))
			}
			stands := func(when string, want phase.Phase) {
				t.Helper()
				if got := storedIssue(t, pool, child).Phase; got != want {
					t.Fatalf("%s stands in %s %s, want %s", child, got, when, want)
				}
			}

			childAt := now
			merge := intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head-" + child, MergeSHA: "merge-43",
				Base: claim.IssueBranch(tc.base), MergedAt: childAt}
			mustSpend(t, "the merge of #43", apply("child-merged", merge))
			pr, snapshot := recordedPR(t, pool, child), storedIssue(t, pool, child).Merge
			if !pr.MergedIntoIssueBase {
				t.Fatalf("%s's pull request after its merge into %s = %+v, want it recorded as a merge into another issue's branch", child, merge.Base, pr)
			}
			if tc.base == sibling {
				stands("after its merge into its sibling's branch", phase.Merging)
				if pr.MergedAsOwn || snapshot.Merged() || len(noticesOf(t, pool, child, record.PRMergedIntoBaseNotice)) != 1 {
					t.Fatalf("after the merge into %s %s's pull request is %+v with merge snapshot %+v, want no merge of its own and its architect told once",
						merge.Base, child, pr, snapshot)
				}
				return
			}
			stands("after its merge into "+merge.Base, phase.Verifying)
			if !pr.MergedAsOwn || snapshot.Number != 43 || snapshot.SHA != "merge-43" || snapshot.Base != merge.Base {
				t.Fatalf("after the merge into %s %s's pull request is %+v with merge snapshot %+v, want its task's own merge #43 at merge-43",
					merge.Base, child, pr, snapshot)
			}
			if got := noticesOf(t, pool, child, record.PRMergedIntoBaseNotice); len(got) != 0 {
				t.Fatalf("%s notices after its merge into %s = %+v, want none", record.PRMergedIntoBaseNotice, merge.Base, got)
			}
			read("the read before the ancestor's merge")
			stands("while its ancestor's branch has not merged", phase.Verifying)
			if check := productionCheck(t, pool, child); check != nil {
				t.Fatalf("production check before %s's branch merged = %+v, want none", tc.base, check)
			}
			assertStackedWait(t, pool, child, claim.IssueBranch(tc.base), childAt)
			number := 41
			if tc.base == root {
				number = 40
			}
			now = now.Add(time.Minute)
			mustSpend(t, "the ancestor's merge", apply("parent-merged", intake.PullRequestMerged{Repo: repo, Number: number, HeadSHA: "head-" + tc.base,
				MergeSHA: "carrier-merge", Base: "main", MergedAt: now}))
			proofs = []record.CarrierProof{{Repo: repo, Merge: "merge-43", Number: number, Carrier: "carrier-merge"}}
			if !tc.checks {
				read("the read after the carrier")
				stands("after its change reached main", phase.Done)
				return
			}
			read("the read after the parent's merge")
			stands("with its production check open", phase.Verifying)
			check := productionCheck(t, pool, child)
			if check == nil || !check.Open() || check.Number != number || check.MergeSHA != "carrier-merge" {
				t.Fatalf("production check after %s's branch merged into main = %+v, want open on #%d at carrier-merge", tc.base, check, number)
			}

			now = now.Add(time.Minute)
			mustSpend(t, "the pass", apply("check-passed", intake.CheckReport{Issue: child, Look: 1, OpenedAt: check.OpenedAt, Verdict: "pass",
				Summary: "seen in production"}))
			read("the read after the pass")
			stands("after its production check passed", phase.Done)
		})
	}
}

// A merge into the branch of an issue that is not above the child records the merge without moving
// the child, writing its status or writing its merge snapshot, since it is no merge of the child.
// A boot or a later move into merging on that recorded merge does not close the child either.
// The architect is told once how to end the child.
// The production check reads the later merge that carried the change, never the child's merge.
func TestAMergeIntoAStackedBaseClosesNothing(t *testing.T) {
	t.Parallel()
	const root, child, owner = "ACME-0", "ACME-1", "ACME-5"
	const repo, base = "acme/widgets", "legion/ACME-5"
	mergedAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	merge := intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: base, MergedAt: mergedAt}

	const checkOnBase, checkOff = "production_check_on_the_base_merge", "no_production_check_names_none"
	const projectBase, rerunBase = "base_merges_into_project_base", "base_rerun_keeps_the_hold"
	const unnamedClosed, unnamedMerged = "unnamed_base_closed_unmerged", "unnamed_base_merged"
	const linkedOtherKey = "linked_row_on_another_issues_branch"
	for _, name := range []string{"in_merging", "after_a_restart", "base_closed_unmerged", rerunBase,
		"before_merging", checkOnBase, projectBase, checkOff, unnamedClosed, unnamedMerged, linkedOtherKey} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base, merge := base, merge
			if name == unnamedClosed || name == unnamedMerged {
				base = "acme-0/task-base"
				merge.Base = base
				if _, named := claim.BranchIssue(base); named {
					t.Fatalf("premise: %s names an issue, want a branch no issue key names", base)
				}
			}
			if name == linkedOtherKey {
				base = "legion/ACME-9"
				merge.Base = base
				if key, named := claim.BranchIssue(base); !named || key != "ACME-9" {
					t.Fatalf("premise: claim.BranchIssue(%s) = %q, %t; want ACME-9, true", base, key, named)
				}
			}
			pool := migratedPool(t)
			cfg := Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps()}
			if name != checkOff {
				cfg.ProductionCheckRole, cfg.ProductionCheckBound = claim.RoleTester, checkBound
			}
			engine := New(record.NewStore(), cfg, nil, testCore)
			apply := func(source, id string, fact intake.Fact) {
				t.Helper()
				if result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), source, id, fact, completion(pool, engine, id), engine, admissionStub{}); err != nil || result.Refusal != nil {
					t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
				}
			}
			assertStanding := func(wantPhase phase.Phase, wantStatus string) {
				t.Helper()
				if got := storedIssue(t, pool, child); got.Phase != wantPhase || got.Status != wantStatus {
					t.Fatalf("%s phase/status = %s/%s, want %s/%s", child, got.Phase, got.Status, wantPhase, wantStatus)
				}
			}
			carrier := intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head-42", MergeSHA: "merge-42",
				Base: "main", MergedAt: mergedAt.Add(time.Minute)}
			if name == projectBase {
				carrier.Base = "release/2026-12"
			}
			seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
			seedAt(t, pool, record.Issue{Key: owner, Tree: owner, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "owner", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "C"}, phase.Implementing)
			basePR := record.PullRequest{Issue: owner, Repo: repo, Number: carrier.Number, Branch: base,
				Base: carrier.Base, HeadSHA: carrier.HeadSHA, State: record.PullRequestOpen}
			switch name {
			case unnamedClosed:
				basePR.State = record.PullRequestClosed
			case unnamedMerged:
				basePR.State, basePR.MergeSHA, basePR.MergedAt = record.PullRequestMerged, "merge-42-before", mergedAt.Add(-time.Hour)
			}
			seedPR(t, pool, basePR)
			if name == linkedOtherKey {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, owner, []record.PullRequestLink{{Repo: repo, Number: carrier.Number}})
				})
				if got := storedPullRequest(t, pool, repo, carrier.Number); got == nil || got.Issue != owner || got.Branch != base ||
					got.State != record.PullRequestOpen || !got.Linked {
					t.Fatalf("premise: %s#%d = %+v, want %s's linked pull request open on %s", repo, carrier.Number, got, owner, base)
				}
				if other := issueRecord(t, pool, "ACME-9"); other != nil {
					t.Fatalf("premise: ACME-9 is recorded as %+v, want no issue of that key", other)
				}
			}
			issue := record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}
			if name == "after_a_restart" || name == "before_merging" {
				issue.Phase, issue.Status = phase.Reviewing, "needs_review"
			}
			seedAt(t, pool, issue, issue.Phase)
			seedStackedArchitects(t, pool, root, child)
			pr := record.PullRequest{Issue: child, Repo: repo, Number: merge.Number, Branch: "legion/ACME-1", Base: base,
				HeadSHA: merge.HeadSHA, State: record.PullRequestOpen}
			if name == "in_merging" || name == checkOnBase {
				// The merge event names the new base even if the retargeting event has not arrived.
				pr.Base = "main"
			}
			seedPR(t, pool, pr)
			if name == "before_merging" {
				seedPhase(t, pool, record.PhaseRow{Issue: child, Role: claim.RoleReviewer, Claim: stackedClaim(t, child, claim.RoleReviewer),
					Decision: &record.ReviewDecision{State: "approved", Head: merge.HeadSHA, Person: true}})
				seedPhase(t, pool, record.PhaseRow{Issue: child, Role: claim.RoleImplementer, Claim: stackedClaim(t, child, claim.RoleImplementer)})
			}

			closeBase := func() {
				t.Helper()
				apply("github", "base-closed", intake.PullRequestClosed{Repo: repo, Number: carrier.Number, HeadSHA: carrier.HeadSHA})
				if got := recordedPR(t, pool, owner); got.State != record.PullRequestClosed {
					t.Fatalf("base pull request state = %s, want closed", got.State)
				}
			}
			if name == "base_closed_unmerged" {
				closeBase()
			}
			apply("github", "merged", merge)
			assertStanding(issue.Phase, issue.Status)
			if got := storedIssue(t, pool, child).Merge; got.Merged() {
				t.Fatalf("%s merge snapshot after the merge into %s = %+v, want none: a merge into another issue's branch is no merge of the issue",
					child, merge.Base, got)
			}
			switch name {
			case "in_merging", checkOnBase:
				// A different delivery ID tests the engine's deduplication rather than intake's.
				apply("github", "redelivered", merge)
				assertStanding(phase.Merging, "retro")
			case "after_a_restart":
				// Seed the standing the boot reads so this case tests the sweep, not phase entry.
				issue.Phase, issue.Status = phase.Merging, "retro"
				seedAt(t, pool, issue, phase.Merging)
				apply("boot", "restart", intake.DaemonBooted{Boot: 1})
				assertStanding(phase.Merging, "retro")
			case "base_closed_unmerged", rerunBase, unnamedClosed, unnamedMerged, linkedOtherKey:
				assertStackedMergeNotice(t, pool, issue)
				if name == rerunBase {
					closeBase()
					baseIssue := storedIssue(t, pool, owner)
					seedRecord(t, pool, func(tx pgx.Tx) error {
						return engine.ClearGeneration(t.Context(), tx, baseIssue, carrier.MergedAt)
					})
					// The base's next run stands at admitted, its own state, as its re-admission writes it.
					baseIssue.Generation++
					seedAt(t, pool, baseIssue, phase.Admitted)
					var kept bool
					if err := pool.QueryRow(t.Context(), `select exists (select from pull_requests where issue = $1)`, owner).Scan(&kept); err != nil || kept {
						t.Fatalf("base pull request after the generation clear exists = %t, error = %v; want false, nil", kept, err)
					}
				}
				apply("boot", "restart", intake.DaemonBooted{Boot: 1})
				assertStanding(phase.Merging, "retro")
				if check := productionCheck(t, pool, child); check != nil {
					t.Fatalf("production check after boot = %+v, want no check", check)
				}
			case "before_merging":
				apply("api", "review", intake.HandoffComplete{Issue: child, Generation: 1, Role: claim.RoleReviewer,
					Claim: stackedClaim(t, child, claim.RoleReviewer), Summary: "reviewed", Commit: merge.HeadSHA, HandoffRecord: "review-1", HandoffVersion: 1})
				architect := stackedArchitect(t, root)
				var entry record.StepEntry
				seedRecord(t, pool, func(tx pgx.Tx) error {
					var err error
					entry, err = openStepNow(t.Context(), tx, record.NewStore(), child)
					return err
				})
				apply("api", "sign-off", intake.SignOff{Issue: child, By: architect, Generation: 1, Entry: entry})
				apply("api", "retro", intake.HandoffComplete{Issue: child, Generation: 1, Role: claim.RoleImplementer,
					Claim: stackedClaim(t, child, claim.RoleImplementer), Summary: "retro done", Commit: merge.HeadSHA})
				assertStanding(phase.Merging, "retro")
			}

			if got := recordedPR(t, pool, child); got.State != record.PullRequestMerged || got.Base != base || got.MergeSHA != merge.MergeSHA {
				t.Fatalf("pull request state/base/merge commit = %s/%q/%q, want merged/%q/%q", got.State, got.Base, got.MergeSHA, base, merge.MergeSHA)
			}
			for _, write := range statusWrites(t, pool, child) {
				if name != "before_merging" || write.Status == record.DoneStatus {
					t.Fatalf("unexpected Dispatch status write for %s: %+v", child, write)
				}
			}
			notice := assertStackedMergeNotice(t, pool, issue)
			for _, want := range []string{fmt.Sprintf("#%d", merge.Number), merge.Base, record.EndChildRule} {
				if !strings.Contains(notice.Reason, want) {
					t.Fatalf("merge notice = %q, want it to contain %q", notice.Reason, want)
				}
			}
			waitClause := stackedCheckClause(issue.DefaultBranch, stackedCheckPath{waitFor: base, older: name == unnamedMerged})
			if got, want := strings.Contains(notice.Reason, waitClause), name != checkOff; got != want {
				t.Fatalf("merge notice contains the check clause: %t, want %t: %q", got, want, notice.Reason)
			}

			if name != checkOnBase && name != projectBase && name != checkOff && name != linkedOtherKey {
				return
			}
			done := intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed", Status: record.DoneStatus,
				Title: issue.Title, Parent: root, Rank: issue.Rank}
			// The admission stub does not record the observed status.
			if name == checkOff {
				apply("dispatch", "child-done", done)
				assertStanding(phase.Done, issue.Status)
				var waitBase string
				var waitAfter *time.Time
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return tx.QueryRow(t.Context(), `select stacked_check_base, stacked_check_after from pull_requests where issue = $1`, child).Scan(&waitBase, &waitAfter)
				})
				if waitBase != "" || waitAfter != nil {
					t.Fatalf("stacked check wait with checking off = %q after %v, want none", waitBase, waitAfter)
				}
				if check := productionCheck(t, pool, child); check != nil {
					t.Fatalf("production check with checking off = %+v, want none", check)
				}
				return
			}
			apply("github", "base-merged", carrier)
			if name == linkedOtherKey {
				if got := storedPullRequest(t, pool, repo, carrier.Number); got == nil || got.Issue != owner || got.Branch != base || !got.Linked ||
					got.State != record.PullRequestMerged || got.MergeSHA != carrier.MergeSHA || !got.MergedAt.Equal(carrier.MergedAt) {
					t.Fatalf("premise: %s#%d after its merge = %+v, want %s's linked pull request on %s merged at %s on %s", repo, carrier.Number, got,
						owner, base, carrier.MergeSHA, carrier.MergedAt)
				}
			}
			if check := productionCheck(t, pool, child); check != nil {
				t.Fatalf("production check before the child's close = %+v, want no check", check)
			}
			apply("dispatch", "child-done", done)
			assertStanding(phase.Done, issue.Status)
			if check := productionCheck(t, pool, child); check != nil {
				t.Fatalf("production check before carrier proof = %+v, want none", check)
			}
			wrong := carrier
			wrong.MergeSHA = "a-different-merge"
			readStackedCarrier(t, pool, child, wrong, func(fact intake.Fact) {
				apply("outbox", "wrong-carrier-proof", fact)
			})
			if check := productionCheck(t, pool, child); check != nil {
				t.Fatalf("production check on a mismatched carrier proof = %+v, want none", check)
			}
			if name == projectBase {
				readStackedCarrier(t, pool, child, carrier, func(fact intake.Fact) {
					apply("outbox", "project-base-proof", fact)
				})
				if check := productionCheck(t, pool, child); check != nil {
					t.Fatalf("production check on a non-default base = %+v, want none", check)
				}
				seedPR(t, pool, record.PullRequest{Issue: owner, Repo: repo, Number: 44, Branch: base,
					Base: "main", HeadSHA: "head-44", State: record.PullRequestOpen})
				carrier = intake.PullRequestMerged{Repo: repo, Number: 44, HeadSHA: "head-44", MergeSHA: "merge-44",
					Base: "main", MergedAt: mergedAt.Add(2 * time.Minute)}
				apply("github", "default-carrier-merged", carrier)
			}
			readStackedCarrier(t, pool, child, carrier, func(fact intake.Fact) {
				apply("outbox", "carrier-proof", fact)
			})
			check := productionCheck(t, pool, child)
			if check == nil {
				t.Fatalf("production check after the child's close = nil, want open on PR #%d at %s", carrier.Number, carrier.MergeSHA)
			}
			if check.MergeSHA != carrier.MergeSHA {
				t.Fatalf("production check merge commit = %q, want %q", check.MergeSHA, carrier.MergeSHA)
			}
			if !check.Open() || check.Number != carrier.Number {
				t.Fatalf("production check after the child's close = %+v, want open on PR #%d", check, carrier.Number)
			}
			if name == linkedOtherKey {
				if check.Repo != repo || check.OpenedGeneration != issue.Generation {
					t.Fatalf("production check repository/generation = %s/%d, want %s/%d", check.Repo, check.OpenedGeneration, repo, issue.Generation)
				}
				assertStackedWait(t, pool, child, "", time.Time{})
			}
		})
	}

	t.Run("base_under_the_partner_name", func(t *testing.T) {
		t.Parallel()
		stackedBaseAcrossRepositoryRename(t, "base_under_the_partner_name")
	})
}

func TestAStackedMergeNoticeSaysHowTheChangeReachesTheDefaultBranch(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "ACME-1", Tree: "ACME-0", DefaultBranch: "main", Phase: phase.Merging}
	pr := record.PullRequest{Number: 43, Base: "legion/ACME-2"}
	// The branch still waiting to merge need not be the initial merge's base.
	const waitingBase = "legion/ACME-0"
	const noMove = " This merge closes nothing and moves no phase."
	for _, tc := range []struct {
		name                  string
		path                  stackedCheckPath
		factWithout, factWith bool
		hasCheck              bool
	}{
		{"unmerged", stackedCheckPath{waitFor: waitingBase}, true, false, true},
		{"older", stackedCheckPath{waitFor: waitingBase, older: true}, true, true, true},
		{"unordered", stackedCheckPath{waitFor: waitingBase, unordered: true}, true, true, true},
		{"open", stackedCheckPath{carrier: &record.PullRequest{Number: 44, Base: issue.DefaultBranch}}, true, false, true},
		{"unknown", stackedCheckPath{}, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, mode := range []struct {
				name   string
				checks bool
			}{{"without_check", false}, {"with_check", true}} {
				t.Run(mode.name, func(t *testing.T) {
					t.Parallel()
					notice := otherIssueBaseReason(issue, &pr, tc.path, mode.checks)
					base := stackedBaseMergeClause(issue.DefaultBranch, pr.Base)
					if strings.Count(notice, base) != 1 {
						t.Errorf("notice must give the starting base clause once: %q", notice)
					}
					fact := stackedDefaultBranchClause(issue.DefaultBranch, tc.path, mode.checks)
					wantFact := tc.factWithout
					if mode.checks {
						wantFact = tc.factWith
					}
					if (fact != "") != wantFact || (wantFact && !strings.Contains(notice, fact)) {
						t.Errorf("notice must give the path fact when applicable, got clause %q in %q", fact, notice)
					}
					check := stackedCheckClause(issue.DefaultBranch, tc.path)
					if (check != "") != tc.hasCheck {
						t.Errorf("production check clause = %q, want nonempty: %t", check, tc.hasCheck)
					}
					if check != "" && strings.Contains(notice, check) != mode.checks {
						t.Errorf("notice must give the production check clause only with checks on: %q", notice)
					}
					if !mode.checks {
						check = ""
					}
					// No other sentence belongs between the merge announcement and the child instruction.
					_, body, _ := strings.Cut(notice, ".")
					if want := noMove + base + fact + check + " " + record.EndChildRule; body != want {
						t.Errorf("notice clauses = %q, want %q", body, want)
					}
				})
			}
		})
	}
}

// On the line of the retro beside the merge, a pull request merged into another Legion issue's
// branch (record.PullRequest.MergedIntoIssueBase) closes nothing at the move into merging, as it
// closes nothing at the merge itself, whichever move it is (startMove, mergeClosesAtMove): the
// release of a parent held for its child before its merge and its retro, once the child leaves
// (StartHeldRetro), and the pass of the last step of a parent with nothing beneath it
// (transition). The parent stays in merging, not done, and the task of the retro beside the merge
// that the move gives does not say the issue is closed, and says that only a person writes done on
// the parent, a root (retroStackedMergeTask).
func TestAMergeIntoAnotherIssuesBranchClosesNothingAtTheMoveIntoMerging(t *testing.T) {
	t.Parallel()
	const key, other = "LEGION-208", "LEGION-300"
	// reviewing seeds key at admitted on `implementer reviewer`, with its pull request #42, and
	// other, an issue of a tree of its own whose open pull request #50 is on its own branch, then
	// walks key to reviewing on the line of the retro beside the merge, with heldParentChild in the
	// workflow beneath it where child is true.
	reviewing := func(t *testing.T, child bool) (*pgxpool.Pool, *Engine) {
		t.Helper()
		pool := migratedPool(t)
		engine, _ := loggedEngine()
		stepRoot(t, pool, phase.Admitted)
		seedAt(t, pool, record.Issue{Key: other, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: other,
			Project: "LEGION", Title: other, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "W", LastDispatchSeq: 1}, phase.Implementing)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: other, Repo: "sjawhar/legion", Number: 50,
			Branch: claim.IssueBranch(other), HeadSHA: "head-50", Failing: []string{}})
		seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
		if child {
			stepChild(t, pool, heldParentChild, phase.Implementing, nil)
		}
		move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		if w := walkOf(t, pool, engine, key); !w.RetroBesideMerge {
			t.Fatalf("the walk of %s = %v, want the retro beside the merge", key, w.Line)
		}
		return pool, engine
	}
	// mergesIntoOther merges #42 into other's branch and fails unless the record holds it merged
	// into another issue's branch.
	mergesIntoOther := func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
		t.Helper()
		merge := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head", MergeSHA: "merge-42", Base: claim.IssueBranch(other),
			MergedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}
		if result := applyFacts(t, pool, engine)("merged-42", merge); result.Refusal != nil {
			t.Fatalf("the merge of #42 was refused: %+v", result.Refusal)
		}
		if pr := recordedPR(t, pool, key); pr.State != record.PullRequestMerged || !pr.MergedIntoIssueBase {
			t.Fatalf("the pull request of %s after its merge into %s = %s, merged into an issue's branch %t; want merged into another issue's branch",
				key, merge.Base, pr.State, pr.MergedIntoIssueBase)
		}
	}
	// staysInMerging fails unless key stands in merging after the named move, not done,
	// and the rows since mark start its retro beside the merge once. The task sends
	// findings to the root architect of key's tree rather than to report_defect.
	staysInMerging := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, mark int64, moved string) {
		t.Helper()
		if after := issueOf(t, pool, engine, key); after.Phase != phase.Merging || after.Status == record.DoneStatus {
			t.Fatalf("%s after %s stands in %s, status %s; want it in merging, not done: its pull request merged into another issue's branch",
				key, moved, after.Phase, after.Status)
		}
		retros := retroStartsOf(supervisesSince(t, pool, key, mark))
		if len(retros) != 1 {
			t.Fatalf("starts of the retro at %s = %+v, want the retro beside the merge once", moved, retros)
		}
		root := architectTopic(t, key)
		if !strings.Contains(retros[0].Task, findingsClause(root)) || strings.Contains(retros[0].Task, openMergedFindingsClause) {
			t.Fatalf("the retro's task at %s = %q, want it to send its findings to %s, the root architect's topic of %s's tree, and not to report_defect",
				moved, retros[0].Task, root, key)
		}
	}

	t.Run("the release of a parent held for its child", func(t *testing.T) {
		t.Parallel()
		pool, engine := reviewing(t, true)
		// heldFromMerging fails unless key is held from merging for its children, after when.
		heldFromMerging := func(when string) {
			t.Helper()
			if held := issueOf(t, pool, engine, key); !record.HeldForChildren(held) || record.PlacedAt(held) != phase.Merging {
				t.Fatalf("%s after %s stands in %s with hold %+v, want held from merging for its children", key, when, held.Phase, held.Hold)
			}
		}
		approveReview(t, pool, engine)
		heldFromMerging("the review")
		mergesIntoOther(t, pool, engine)
		heldFromMerging("its merge")

		mark := lastOutboxID(t, pool)
		childLeavesDone(t, pool, engine)
		staysInMerging(t, pool, engine, mark, "the release of its hold")
	})

	t.Run("the pass of the last step", func(t *testing.T) {
		t.Parallel()
		pool, engine := reviewing(t, false)
		mergesIntoOther(t, pool, engine)
		issueStandsIn(t, pool, key, phase.Reviewing)

		mark := lastOutboxID(t, pool)
		approveReview(t, pool, engine)
		staysInMerging(t, pool, engine, mark, "the pass of its review")
	})
}

// A child's merge into the branch of an issue that is not above it, here another root's, opens its
// production check on the later merge that carried the change, and only on that one.
func TestAStackedCloseOnlyChecksItsLaterCarrier(t *testing.T) {
	t.Parallel()
	const root, child, middle, owner = "ACME-0", "ACME-1", "ACME-2", "ACME-5"
	const repo, base, middleBranch = "acme/widgets", "legion/ACME-5", "legion/ACME-2"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	const unnamedCarrierFirst = "unnamed_base_merged_before_the_close"
	const keptCarrierFirst = "kept_base_carrier_merged_before_the_close"
	for _, name := range []string{"done_before_base_merge", "later_base_rerun_keeps_the_recorded_check", "done_before_child_merge",
		"kept_base_merged_too_early", "base_merged_in_the_same_second", "base_merge_with_no_time",
		"older_base_merge_delivered_late", "through_an_intermediate_base", "intermediate_base_merged_before",
		"rerun_closes_its_earlier_check", unnamedCarrierFirst, keptCarrierFirst} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := base
			if name == unnamedCarrierFirst {
				base = "acme-0/task-base"
				if _, named := claim.BranchIssue(base); named {
					t.Fatalf("premise: %s names an issue, want a branch no issue key names", base)
				}
			}
			pool := migratedPool(t)
			cfg := Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps(),
				ProductionCheckRole: claim.RoleTester, ProductionCheckBound: checkBound}
			engine := New(record.NewStore(), cfg, nil, testCore)
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				if result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "stacked-check", id, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
					t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
				}
			}
			seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
			seedAt(t, pool, record.Issue{Key: owner, Tree: owner, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "owner", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "D"}, phase.Implementing)
			issue := record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}
			seedAt(t, pool, issue, phase.Merging)
			seedStackedArchitects(t, pool, root, child)
			seedPull := func(key, branch, into string, number int) {
				t.Helper()
				seedPR(t, pool, record.PullRequest{Issue: key, Repo: repo, Number: number, Branch: branch, Base: into,
					HeadSHA: "head", State: record.PullRequestOpen})
			}
			childBase := base
			intermediate := name == "through_an_intermediate_base" || name == "intermediate_base_merged_before"
			if intermediate {
				childBase = middleBranch
				seedAt(t, pool, record.Issue{Key: middle, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
					DefaultBranch: "main", Title: "middle", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "C"}, phase.Implementing)
				seedPull(middle, middleBranch, base, 44)
			}
			var earlier *record.ProductionCheck
			if name == "rerun_closes_its_earlier_check" {
				seedPull(child, "legion/ACME-1", "main", 41)
				apply("earlier-child-merged", intake.PullRequestMerged{Repo: repo, Number: 41, HeadSHA: "head",
					MergeSHA: "merge-41", Base: "main", MergedAt: childAt.Add(-time.Minute)})
				// The merge into the default branch is the issue's merge: it waits in verifying, and its
				// check opens at a read of its checks (openCheckAtRead), which this opens as that read does.
				merged := storedIssue(t, pool, child)
				if merged.Phase != phase.Verifying {
					t.Fatalf("%s phase after its merge into main = %s, want %s", child, merged.Phase, phase.Verifying)
				}
				factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					return engine.openCheck(ctx, tx, merged, merged.Merge, "", false)
				})
				earlier = productionCheck(t, pool, child)
				if earlier == nil || !earlier.Open() || earlier.MergeSHA != "merge-41" || earlier.OpenedGeneration != issue.Generation {
					t.Fatalf("earlier production check = %+v, want open on merge-41 at generation %d", earlier, issue.Generation)
				}
				// Set up the next run at merging without ending the earlier check; ClearGeneration
				// deletes generation 1's merged pull request #41 as a real rerun does.
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return engine.ClearGeneration(t.Context(), tx, issue, childAt)
				})
				issue.Generation++
				seedAt(t, pool, issue, phase.Merging)
			}
			seedPull(child, "legion/ACME-1", childBase, 43)
			childMerge := intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: childBase, MergedAt: childAt}
			mergeChild := func() record.Notice {
				t.Helper()
				apply("child-merged", childMerge)
				notice := assertStackedMergeNotice(t, pool, issue)
				assertStackedNoticeNames(t, notice, childMerge)
				if name != "done_before_child_merge" && !strings.Contains(notice.Reason, record.EndChildRule) {
					t.Fatalf("merge notice = %q, want the child ending clause %q", notice.Reason, record.EndChildRule)
				}
				return notice
			}
			carrier := intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head", MergeSHA: "merge-42", Base: "main", MergedAt: childAt.Add(2 * time.Minute)}
			closeChild := func() {
				t.Helper()
				apply("child-done", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed",
					Status: record.DoneStatus, Title: "child", Parent: root, Rank: "B"})
				closed := storedIssue(t, pool, child)
				if closed.Phase != phase.Done {
					t.Fatalf("child phase after close = %s, want done", closed.Phase)
				}
				// The admission stub does not record the Dispatch observation.
				closed.Status, closed.DispatchStatus, closed.LastDispatchSeq = record.DoneStatus, record.DoneStatus, 2
				seedIssue(t, pool, closed)
			}
			noCheck := func(when string) {
				t.Helper()
				if got := productionCheck(t, pool, child); got != nil {
					t.Fatalf("production check %s = %+v, want none", when, got)
				}
			}
			baseMergedEarly := name == "kept_base_merged_too_early" || name == "intermediate_base_merged_before" || name == keptCarrierFirst
			unordered := name == "base_merged_in_the_same_second" || name == "base_merge_with_no_time"
			baseAlreadyMerged := baseMergedEarly || unordered
			if baseAlreadyMerged {
				var baseAt time.Time
				if baseMergedEarly {
					baseAt = childAt.Add(-time.Minute)
				} else if name == "base_merged_in_the_same_second" {
					baseAt = childAt
				}
				seedPull(owner, base, "main", 40)
				apply("recorded-base-merged", intake.PullRequestMerged{Repo: repo, Number: 40, HeadSHA: "head", MergeSHA: "merge-40",
					Base: "main", MergedAt: baseAt})
			} else {
				seedPull(owner, base, "main", carrier.Number)
			}
			switch name {
			case "done_before_child_merge":
				closeChild()
				notice := mergeChild()
				for _, want := range []string{"#43 merged into `" + base + "`", strings.TrimSpace(stackedBaseMergeClause("main", base))} {
					if !strings.Contains(notice.Reason, want) {
						t.Fatalf("merge notice = %q, want it to contain %q", notice.Reason, want)
					}
				}
				apply("base-merged", carrier)
				if got := storedIssue(t, pool, child); got.Phase != phase.Done || got.Status != record.DoneStatus {
					t.Fatalf("already closed child phase/status = %s/%s, want done/done", got.Phase, got.Status)
				}
				if writes := statusWrites(t, pool, child); len(writes) != 0 {
					t.Fatalf("Dispatch status writes for already closed child = %+v, want none", writes)
				}
				assertStackedWait(t, pool, child, "", time.Time{})
				noCheck("after a merge of a child already done and of its base")
				return
			case "kept_base_merged_too_early":
				got := mergeChild().Reason
				for _, want := range []string{"will not reach the default branch `main` through the recorded merge of `" + base + "`",
					"production check waits for a later merge of `" + base + "`", record.EndChildRule} {
					if !strings.Contains(got, want) {
						t.Fatalf("merge notice = %q, want it to contain %q", got, want)
					}
				}
			case "base_merged_in_the_same_second", "base_merge_with_no_time":
				got := mergeChild().Reason
				for _, want := range []string{"Legion cannot tell whether its recorded merge came before or after this merge",
					"production check waits for a later merge of `" + base + "`", record.EndChildRule} {
					if !strings.Contains(got, want) {
						t.Errorf("merge notice = %q, want it to contain %q", got, want)
					}
				}
			case unnamedCarrierFirst:
				seedPR(t, pool, record.PullRequest{Issue: owner, Repo: repo, Number: 41, Branch: base, Base: "main", HeadSHA: "head",
					State: record.PullRequestMerged, MergeSHA: "merge-41", MergedAt: childAt.Add(-time.Minute)})
				mergeChild()
				apply("base-merged", carrier)
				if got := storedPullRequest(t, pool, repo, carrier.Number); got == nil || got.Issue != owner || got.Branch != base ||
					got.State != record.PullRequestMerged || got.MergeSHA != carrier.MergeSHA || !got.MergedAt.Equal(carrier.MergedAt) {
					t.Fatalf("premise: %s#%d after its merge = %+v, want %s's pull request on %s merged at %s on %s", repo, carrier.Number, got,
						owner, base, carrier.MergeSHA, carrier.MergedAt)
				}
				seedPull(owner, base, "main", 45)
				if got := storedPullRequest(t, pool, repo, 41); got == nil || got.Issue != owner || got.Branch != base ||
					got.State != record.PullRequestMerged || !got.MergedAt.Before(childMerge.MergedAt) {
					t.Fatalf("premise: %s#41 = %+v, want %s's pull request on %s merged before %s's merge at %s", repo, got, owner, base, child, childMerge.MergedAt)
				}
				if got := storedPullRequest(t, pool, repo, 45); got == nil || got.Issue != owner || got.Branch != base || got.State != record.PullRequestOpen {
					t.Fatalf("premise: %s#45 = %+v, want %s's pull request open on %s", repo, got, owner, base)
				}
				noCheck("after the base merged, before the child closed")
				closeChild()
				noCheck("after the child closed without a carrier proof")
				readStackedCarrier(t, pool, child, carrier, func(fact intake.Fact) { apply("carrier-proof", fact) })
				check := productionCheck(t, pool, child)
				if check == nil || !check.Open() || check.Repo != repo || check.Number != carrier.Number || check.MergeSHA != carrier.MergeSHA ||
					check.OpenedGeneration != issue.Generation {
					t.Fatalf("production check at the close after the base merged = %+v, want open on %s#%d at %s", check, repo, carrier.Number, carrier.MergeSHA)
				}
				assertStackedWait(t, pool, child, "", time.Time{})
				return
			case keptCarrierFirst:
				mergeChild()
				seedPull(owner, base, "main", carrier.Number)
				apply("base-merged", carrier)
				seedPull(owner, base, "main", 45)
				var own *record.PullRequest
				seedRecord(t, pool, func(tx pgx.Tx) (err error) {
					own, err = record.NewStore().PullRequestRowOnBranch(t.Context(), tx, owner, base)
					return err
				})
				if own == nil || own.Number != 40 || own.State != record.PullRequestMerged || !own.MergedAsOwn || !own.MergedAt.Before(childMerge.MergedAt) {
					t.Fatalf("premise: %s's own pull request on %s = %+v, want #40 merged as its own before %s's merge at %s", owner, base, own, child, childMerge.MergedAt)
				}
				if got := storedPullRequest(t, pool, repo, carrier.Number); got == nil || got.Issue != owner || got.Branch != base ||
					got.State != record.PullRequestMerged || got.MergeSHA != carrier.MergeSHA || !got.MergedAt.Equal(carrier.MergedAt) {
					t.Fatalf("premise: %s#%d after its merge = %+v, want %s's pull request on %s merged at %s on %s", repo, carrier.Number, got,
						owner, base, carrier.MergeSHA, carrier.MergedAt)
				}
				if got := storedPullRequest(t, pool, repo, 45); got == nil || got.Issue != owner || got.Branch != base || got.State != record.PullRequestOpen {
					t.Fatalf("premise: %s#45 = %+v, want %s's pull request open on %s", repo, got, owner, base)
				}
				noCheck("after the base merged, before the child closed")
				closeChild()
				noCheck("after the child closed without a carrier proof")
				readStackedCarrier(t, pool, child, carrier, func(fact intake.Fact) { apply("carrier-proof", fact) })
				check := productionCheck(t, pool, child)
				if check == nil || !check.Open() || check.Repo != repo || check.Number != carrier.Number || check.MergeSHA != carrier.MergeSHA ||
					check.OpenedGeneration != issue.Generation {
					t.Fatalf("production check at the close after the base merged = %+v, want open on %s#%d at %s", check, repo, carrier.Number, carrier.MergeSHA)
				}
				assertStackedWait(t, pool, child, "", time.Time{})
				return
			default:
				mergeChild()
			}
			closeChild()
			assertStackedWait(t, pool, child, childBase, childAt)
			if earlier != nil {
				check := productionCheck(t, pool, child)
				if check == nil || check.Open() || check.Outcome != record.CheckNotRun ||
					!check.OpenedAt.Equal(earlier.OpenedAt) || check.MergeSHA != earlier.MergeSHA {
					t.Fatalf("production check after the rerun closed = %+v, want the earlier check on %s closed as not run", check, earlier.MergeSHA)
				}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					waits, err := record.NewStore().StackedCheckWaits(t.Context(), tx, issue.Project, repo, base)
					if err != nil {
						return err
					}
					if len(waits) != 1 || waits[0].Issue != child || !waits[0].After.Equal(childAt) {
						t.Fatalf("production check waits on %s = %+v, want only %s after %s", base, waits, child, childAt)
					}
					return nil
				})
			} else if name == "kept_base_merged_too_early" {
				noCheck("after the child closed on a kept branch")
			} else {
				noCheck("before the base merged")
			}
			// A fresh engine can find the wait without the one that closed the child.
			engine = New(record.NewStore(), cfg, nil, testCore)
			if name == "older_base_merge_delivered_late" {
				// A merge without a timestamp and an older merge arriving late do not spend the wait.
				noTime := intake.PullRequestMerged{Repo: repo, Number: 41, HeadSHA: "head", MergeSHA: "merge-41", Base: "main"}
				seedPull(owner, base, "main", noTime.Number)
				apply("clockless-base-merged", noTime)
				noCheck("after a base merge with no time")
				earlier := intake.PullRequestMerged{Repo: repo, Number: 40, HeadSHA: "head", MergeSHA: "merge-40",
					Base: "main", MergedAt: childAt.Add(-time.Minute)}
				seedPull(owner, base, "main", earlier.Number)
				apply("earlier-base-merged", earlier)
				noCheck("after a late delivery of an earlier base merge")
				seedPull(owner, base, "main", carrier.Number)
			}
			if intermediate {
				middleMerge := intake.PullRequestMerged{Repo: repo, Number: 44, HeadSHA: "head", MergeSHA: "merge-44",
					Base: base, MergedAt: childAt.Add(time.Minute)}
				apply("middle-merged", middleMerge)
				noCheck("after the intermediate base merged into another base")
				assertStackedWait(t, pool, child, childBase, childAt)
				pr := recordedPR(t, pool, child)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					path, err := engine.stackedMergePath(t.Context(), tx, &pr)
					if err == nil && (path.carrier != nil || path.waitFor != base || path.older != baseMergedEarly || path.unordered) {
						t.Errorf("stacked path after the intermediate merge = %+v, want a wait for %s, older %t", path, base, baseMergedEarly)
					}
					return err
				})
			}
			if baseAlreadyMerged {
				seedPull(owner, base, "main", carrier.Number)
			}
			apply("base-merged", carrier)
			if earlier == nil {
				noCheck("after the base merged but before its containment was proved")
			}
			readStackedCarrier(t, pool, child, carrier, func(fact intake.Fact) { apply("carrier-proof", fact) })
			check := productionCheck(t, pool, child)
			if check == nil || !check.Open() || check.Number != carrier.Number || check.MergeSHA != carrier.MergeSHA || check.OpenedGeneration != issue.Generation {
				t.Fatalf("production check after the base merged = %+v, want open on PR #%d at %s", check, carrier.Number, carrier.MergeSHA)
			}
			assertStackedWait(t, pool, child, "", time.Time{})
			if name != "later_base_rerun_keeps_the_recorded_check" {
				return
			}
			// The report names the check it reads, as its look's task gives it (record.ProductionCheck.NamedBy).
			apply("reported", intake.CheckReport{Issue: child, Look: 1, OpenedAt: check.OpenedAt, Verdict: "pass", Summary: "seen in production"})
			seedPull(owner, base, "main", 45)
			apply("base-merged-again", intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head", MergeSHA: "merge-45",
				Base: "main", MergedAt: carrier.MergedAt.Add(time.Hour)})
			if got := productionCheck(t, pool, child); got == nil || got.Open() || got.Outcome != record.CheckRecorded ||
				got.MergeSHA != carrier.MergeSHA || got.Number != carrier.Number {
				t.Fatalf("production check after the base merged again = %+v, want the recorded check on PR #%d at %s", got, carrier.Number, carrier.MergeSHA)
			}
		})
	}

	t.Run("carrier_under_the_partner_name", func(t *testing.T) {
		t.Parallel()
		stackedBaseAcrossRepositoryRename(t, "carrier_under_the_partner_name")
	})
}

// mergedIntoAnotherRootsBranch records root ACME-0 at implementing, another root ACME-5 with its
// pull request #42 open on legion/ACME-5, and ACME-0's child ACME-1 in merging, whose pull request
// #43 then merges into legion/ACME-5: a merge into the branch of an issue not above it. It answers
// the pool and an apply of a fact that fails the test on an error and answers the fact's result.
func mergedIntoAnotherRootsBranch(t *testing.T) (*pgxpool.Pool, func(id string, fact intake.Fact) intake.Result) {
	t.Helper()
	const root, child, owner, repo = "ACME-0", "ACME-1", "ACME-5", "acme/widgets"
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps()}, nil, testCore)
	apply := func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "stacked", id, fact, engine, admissionStub{})
		if err != nil {
			t.Fatalf("ApplyFact %s: %v", id, err)
		}
		return result
	}
	seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: owner, Tree: owner, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "owner", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "C"}, phase.Implementing)
	seedPR(t, pool, record.PullRequest{Issue: owner, Repo: repo, Number: 42, Branch: "legion/ACME-5", Base: "main", HeadSHA: "head-42",
		State: record.PullRequestOpen})
	seedAt(t, pool, record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}, phase.Merging)
	seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: "legion/ACME-5", HeadSHA: "head-43",
		State: record.PullRequestOpen})
	seedStackedArchitects(t, pool, root, child)
	if result := apply("child-merged", intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head-43", MergeSHA: "merge-43",
		Base: "legion/ACME-5", MergedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}); result.Refusal != nil {
		t.Fatalf("the merge was refused: %+v", result.Refusal)
	}
	if got := recordedPR(t, pool, child); got.State != record.PullRequestMerged || !got.MergedIntoIssueBase || got.MergedAsOwn {
		t.Fatalf("%s's pull request after its merge into legion/ACME-5 = %+v, want merged into another issue's branch as no merge of its own", child, got)
	}
	return pool, apply
}

// A stacked child that a person ended with done, and later sets to todo, is not
// read as merged in its new run. Its merge into another issue's branch wrote no merge snapshot
// (merged), and the clear its re-entry makes saved none of that merge (record's clearPullRequests):
// it kept only the clock. So its merge history shows another row and no merge, and a next change
// of it, were the request for new work to open one, starts at no branch (nextChangeStartAt) and
// its branch row starts from no merge (record.IssueBranchOf), never from the other issue's branch.
//
// That history is PARTIAL, no positive evidence of a merge, so a todo on the closed child waits for
// its merge read unless a person confirmed that its work never merged (RouteRequest). The fixture
// gives that confirmation before the todo (record.Store.ConfirmNeverMerged), as a person's backlog
// of the closed child does, so this test proves the never-merged rerun path (ReenterChild).
func TestAStackedChildRunAgainIsNotReadAsMerged(t *testing.T) {
	t.Parallel()
	const root, child = "ACME-0", "ACME-1"
	pool, apply := mergedIntoAnotherRootsBranch(t)
	if result := apply("child-done", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed",
		Status: record.DoneStatus, Title: "child", Parent: root, Rank: "B"}); result.Refusal != nil {
		t.Fatalf("the person's done was refused: %+v", result.Refusal)
	}
	closed := storedIssue(t, pool, child)
	if closed.Phase != phase.Done {
		t.Fatalf("%s phase after the person's done = %s, want done", child, closed.Phase)
	}
	// The admission stub does not record the Dispatch observation.
	closed.Status, closed.DispatchStatus, closed.LastDispatchSeq = record.DoneStatus, record.DoneStatus, 2
	seedIssue(t, pool, closed)
	// The root's tree runs, so the person's todo takes the child into a new run of it (ReenterChild).
	approved := 1
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().PutSlot(t.Context(), tx, record.Slot{Issue: root, Index: 0, AdmittedAt: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)}); err != nil {
			return err
		}
		project, err := claim.ProjectToken("ACME")
		if err != nil {
			return err
		}
		_, err = record.NewStore().OpenTreeLifecycle(t.Context(), tx, project, root, treelifecycle.AuthorityWorkflow)
		return err
	})
	seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "artifact-0", LatestVersion: 1, ApprovedVersion: &approved})
	// A person's confirmation that the child's work never merged lets the todo below take today's
	// rerun rather than wait for its merge read.
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().ConfirmNeverMerged(t.Context(), tx, child) })

	if result := apply("person-todo", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo",
		Title: "child", Parent: root, Rank: "B"}); result.Refusal != nil {
		t.Fatalf("the person's todo was refused: %+v", result.Refusal)
	}
	rerun := storedIssue(t, pool, child)
	if rerun.Generation != closed.Generation+1 || rerun.Phase != phase.Admitted {
		t.Fatalf("%s after the person's todo = generation %d in %s, want generation %d in admitted", child, rerun.Generation, rerun.Phase,
			closed.Generation+1)
	}
	if rerun.Merge.Merged() {
		t.Errorf("%s's merge snapshot in its new run = %+v, want none: its only merge went into another issue's branch", child, rerun.Merge)
	}
	var history record.MergeHistoryRow
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		history, err = record.NewStore().MergeHistoryOf(t.Context(), tx, child)
		return err
	})
	if history.Class != record.MergeHistoryPartial || history.Evidence.Merge.Merged() {
		t.Errorf("%s's merge history = %s with known merge %+v, want PARTIAL with none: the clock of #43 and no merge", child, history.Class,
			history.Evidence.Merge)
	}
	if _, err := pool.Exec(t.Context(), `update issues set next_change = generation, next_changes = 1 where key = $1`, child); err != nil {
		t.Fatalf("open %s's next change: %v", child, err)
	}
	change := storedIssue(t, pool, child)
	// A run that merged nothing in the issue's own repository has nothing to move the working copy
	// past, so its next change's starts carry no start at the branch and wait for no head.
	if at := nextChangeStartAt(change); at != nil {
		t.Errorf("the start of %s's next change = %+v, want no start at the branch: its run merged nothing in its own repository", child, at)
	}
	if from := record.IssueBranchOf(change).From; from != nil {
		t.Errorf("the branch row of %s's next change starts from %+v, want no merge to start from", child, from)
	}
}

// A root whose pull request merged into another issue's branch has no merge of its own, so
// close_root reads none (mergedThisGeneration): it never refuses the root CLOSE_AFTER_MERGE, whose
// words send the root to the checks of a merge it does not have, and refuses it as any root past
// its first phase.
func TestCloseRootReadsAStackedMergeAsNoMerge(t *testing.T) {
	t.Parallel()
	const root, other, repo = "ACME-3", "ACME-5", "acme/widgets"
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps()}, nil, testCore)
	apply := func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "api", id, fact, engine, admissionStub{})
		if err != nil {
			t.Fatalf("ApplyFact %s: %v", id, err)
		}
		return result
	}
	seedAt(t, pool, record.Issue{Key: other, Tree: other, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "other root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
	seedPR(t, pool, record.PullRequest{Issue: other, Repo: repo, Number: 50, Branch: "legion/ACME-5", Base: "main", HeadSHA: "head-50",
		State: record.PullRequestOpen})
	seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: "root", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}, phase.Merging)
	seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 51, Branch: "legion/ACME-3", Base: "legion/ACME-5", HeadSHA: "head-51",
		State: record.PullRequestOpen})
	apply("root-merged", intake.PullRequestMerged{Repo: repo, Number: 51, HeadSHA: "head-51", MergeSHA: "merge-51", Base: "legion/ACME-5",
		MergedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)})
	if got := recordedPR(t, pool, root); got.State != record.PullRequestMerged || !got.MergedIntoIssueBase {
		t.Fatalf("%s's pull request after its merge into legion/ACME-5 = %+v, want merged into another issue's branch", root, got)
	}
	if code := refusalCode(apply("close-root", intake.CloseRoot{Issue: root, Reason: "moot", Generation: 1})); code != "CLOSE_AFTER_PHASE_STARTED" {
		t.Fatalf("close_root's answer = %q, want CLOSE_AFTER_PHASE_STARTED: the root has no merge, and its phase started", code)
	}
}

// A pull request opened from the branch of a child whose last pull request merged into another
// issue's branch is recorded: that merge is no merge of the child, so the child waits to close on
// none (pullRequestOpened), and the new pull request's merge is the child's.
func TestAPullRequestOpenedAfterAStackedMergeIsRecorded(t *testing.T) {
	t.Parallel()
	const child = "ACME-1"
	pool, apply := mergedIntoAnotherRootsBranch(t)
	apply("reopened-onto-main", intake.PullRequestOpened{Repo: "acme/widgets", Number: 44, Branch: "legion/ACME-1", Base: "main",
		HeadSHA: "head-44", UpdatedAt: time.Date(2026, 11, 29, 11, 0, 0, 0, time.UTC)})
	if got := recordedPR(t, pool, child); got.Number != 44 || got.State != record.PullRequestOpen || got.Base != "main" {
		t.Fatalf("%s's pull request after #44 opened = #%d %s into %s, want #44 open into main", child, got.Number, got.State, got.Base)
	}
}

// A rerun child whose earlier run merged into main keeps that merge on its row (record.Issue.Merge)
// and the earlier run's check open on it, and its new run's pull request merges into the branch
// of an issue not above it (record.MergedIntoIssueBranch), which writes no snapshot and moves the
// child nowhere. That pull request is no merge of the child, so the close of the run that left
// never reads it as the merge snapshot (mergeOf), which names the earlier run's merge and so the
// earlier check: it reads the stacked merge's own check path (checkPathsAtClose). Where the base
// has not merged yet, the earlier check closes as not run because the new run's merge opens no
// check now, and not as a run that left with no merge. Where the base merged into main before the
// close, the earlier check stays open for the carrier's check to replace, which closes it as not
// run naming the carrier's merge commit, then opens on the carrier.
func TestTheCheckOfARunThatLeftIsNotReadAsItsStackedMerge(t *testing.T) {
	t.Parallel()
	const root, child, owner, repo, base = "ACME-0", "ACME-1", "ACME-5", "acme/widgets", "legion/ACME-5"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		carrierMerged bool
	}{
		{name: "the base still open at the close"},
		{name: "the base merged before the close", carrierMerged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			var logged testlog.Buffer
			engine := New(record.NewStore(), Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps(),
				ProductionCheckRole: claim.RoleTester, ProductionCheckBound: checkBound}, slog.New(slog.NewTextHandler(&logged, nil)), testCore)
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				if result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "run-left", id, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
					t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
				}
			}
			seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
			seedAt(t, pool, record.Issue{Key: owner, Tree: owner, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "owner", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "C"}, phase.Implementing)
			issue := record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}
			seedAt(t, pool, issue, phase.Merging)
			seedStackedArchitects(t, pool, root, child)
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 41, Branch: "legion/ACME-1", Base: "main", HeadSHA: "head", State: record.PullRequestOpen})
			apply("earlier-child-merged", intake.PullRequestMerged{Repo: repo, Number: 41, HeadSHA: "head", MergeSHA: "merge-41", Base: "main",
				MergedAt: childAt.Add(-time.Minute)})
			merged := storedIssue(t, pool, child)
			if merged.Phase != phase.Verifying || merged.Merge.SHA != "merge-41" {
				t.Fatalf("%s after its merge into main = %s with merge %+v, want verifying on merge-41", child, merged.Phase, merged.Merge)
			}
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.openCheck(ctx, tx, merged, merged.Merge, "", false)
			})
			earlier := productionCheck(t, pool, child)
			if earlier == nil || !earlier.Open() || earlier.MergeSHA != "merge-41" || earlier.OpenedGeneration != 1 {
				t.Fatalf("earlier production check = %+v, want open on merge-41 at generation 1", earlier)
			}
			// The next run stands in merging (seedAt) with the earlier check still open and the
			// earlier merge on the row, which a write of the issue keeps (record.Store.PutStanding).
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return engine.ClearGeneration(t.Context(), tx, merged, childAt)
			})
			issue.Generation++
			seedAt(t, pool, issue, phase.Merging)
			seedPR(t, pool, record.PullRequest{Issue: owner, Repo: repo, Number: 42, Branch: base, Base: "main", HeadSHA: "head-42", State: record.PullRequestOpen})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: base, HeadSHA: "head", State: record.PullRequestOpen})
			apply("child-merged", intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: base, MergedAt: childAt})
			if got := recordedPR(t, pool, child); got.State != record.PullRequestMerged || !got.MergedIntoIssueBase {
				t.Fatalf("%s's pull request after its merge into %s = %+v, want merged into another issue's branch", child, base, got)
			}
			if got := storedIssue(t, pool, child).Merge; got.SHA != "merge-41" {
				t.Fatalf("%s's merge snapshot after its new run's merge into %s = %+v, want the earlier run's merge-41", child, base, got)
			}
			if tc.carrierMerged {
				apply("base-merged", intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head-42", MergeSHA: "merge-42", Base: "main",
					MergedAt: childAt.Add(2 * time.Minute)})
				apply("carrier-proof", intake.CloseChecksRead{Issue: child, Generation: issue.Generation, ReadAt: time.Now().UTC(),
					Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child}, Carriers: []record.CarrierProof{{
						Repo: repo, Merge: "merge-43", Number: 42, Carrier: "merge-42",
					}}}})
			}
			mark := logged.Len()
			apply("child-done", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed",
				Status: record.DoneStatus, Title: "child", Parent: root, Rank: "B"})
			if got := storedIssue(t, pool, child).Phase; got != phase.Done {
				t.Fatalf("%s phase after its close = %s, want done", child, got)
			}

			journal := logged.String()[mark:]
			if strings.Contains(journal, "production check of a run that left with no merge closes as not run") {
				t.Fatalf("the journal of the close =\n%s\nwant no close of the earlier check as a run that left with no merge: "+
					"the new run's merge into %s was read as the earlier run's merge", journal, base)
			}
			closes := checkCloseLines(journal, child)
			if len(closes) != 1 || !strings.Contains(closes[0], "mergeCommit=merge-41") || !strings.Contains(closes[0], "outcome=not_run") {
				t.Fatalf("the journal of the close =\n%s\nwant one close of the earlier check on merge-41 as not run", journal)
			}
			check := productionCheck(t, pool, child)
			if !tc.carrierMerged {
				if !strings.Contains(journal, `msg="workflow: production check closes as not run because the new run's merge opens no check now" issue=`+child) ||
					strings.Contains(closes[0], "replacedBy=") {
					t.Fatalf("the journal of the close =\n%s\nwant the earlier check closed because the new run's merge opens no check now, "+
						"naming no merge that replaced it", journal)
				}
				if check == nil || check.Open() || check.Outcome != record.CheckNotRun || check.MergeSHA != "merge-41" {
					t.Fatalf("production check after the close = %+v, want the earlier check on merge-41 closed as not run", check)
				}
				return
			}
			if !strings.Contains(closes[0], "replacedBy=merge-42") {
				t.Fatalf("the earlier check's close = %q, want it replaced by the carrier's merge-42", closes[0])
			}
			if check == nil || !check.Open() || check.Number != 42 || check.MergeSHA != "merge-42" {
				t.Fatalf("production check after the close = %+v, want open on the carrier #42 at merge-42", check)
			}
		})
	}
}

func TestAnAncestorBranchMustCarryTheChildBeforeItCloses(t *testing.T) {
	t.Parallel()
	const root, child, repo = "ACME-0", "ACME-1", "acme/widgets"
	for _, tc := range []struct {
		name   string
		state  record.PullRequestState
		checks bool
	}{
		{"open_without_production", record.PullRequestOpen, false},
		{"open_with_production", record.PullRequestOpen, true},
		{"closed_without_production", record.PullRequestClosed, false},
		{"closed_with_production", record.PullRequestClosed, true},
		{"already_merged_without_production", record.PullRequestMerged, false},
		{"already_merged_with_production", record.PullRequestMerged, true},
		{"acceptance_only_without_production", "", false},
		{"acceptance_only_with_production", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
			cfg := Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return now }}
			if tc.checks {
				cfg.ProductionCheckRole, cfg.ProductionCheckBound = claim.RoleTester, checkBound
			}
			apply := applyFacts(t, pool, New(record.NewStore(), cfg, nil, testCore))
			seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: root, Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
			seedAt(t, pool, record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: child, Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}, phase.Merging)
			seedStackedArchitects(t, pool, root, child)
			if tc.state == "" {
				seedStepsPlan(t, pool, root, 1, "acceptance:owner")
			} else {
				carrier := record.PullRequest{Issue: root, Repo: repo, Number: 42, Branch: claim.IssueBranch(root),
					Base: "main", HeadSHA: "old-root-head", State: tc.state}
				if tc.state == record.PullRequestMerged {
					carrier.MergeSHA, carrier.MergedAt = "old-root-merge", now.Add(-time.Minute)
				}
				seedPR(t, pool, carrier)
			}
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: claim.IssueBranch(child),
				Base: claim.IssueBranch(root), HeadSHA: "child-head", State: record.PullRequestOpen})
			var proofs []record.CarrierProof
			read := func(id string) {
				t.Helper()
				now = now.Add(time.Minute)
				mustSpend(t, id, apply(id, intake.CloseChecksRead{Issue: child, Generation: 1, ReadAt: now,
					Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child}, Carriers: proofs}}))
			}
			mustSpend(t, "child merge", apply("child-merge", intake.PullRequestMerged{Repo: repo, Number: 43,
				HeadSHA: "child-head", MergeSHA: "child-merge", Base: claim.IssueBranch(root), MergedAt: now}))
			read("before-carrier")
			if check := productionCheck(t, pool, child); check != nil && check.Open() {
				now = now.Add(time.Minute)
				mustSpend(t, "premature production report", apply("premature-report", intake.CheckReport{Issue: child,
					Look: 1, OpenedAt: check.OpenedAt, Verdict: "pass", Summary: "seen in production"}))
				read("after-premature-report")
			}
			if got := storedIssue(t, pool, child); got.Phase == phase.Done || got.Status == record.DoneStatus {
				t.Fatalf("child closed before its change had a route to main: phase=%s status=%s", got.Phase, got.Status)
			}
			for _, write := range statusWrites(t, pool, child) {
				if write.Status == record.DoneStatus {
					t.Fatalf("child queued a done status before its change reached main: %+v", write)
				}
			}

			number := 42
			if tc.state != record.PullRequestOpen {
				number = 44
				seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: number, Branch: claim.IssueBranch(root),
					Base: "main", HeadSHA: "carrier-head", State: record.PullRequestOpen})
			}
			now = now.Add(time.Minute)
			mustSpend(t, "carrier merge", apply("carrier-merge", intake.PullRequestMerged{Repo: repo, Number: number,
				HeadSHA: "carrier-head", MergeSHA: "carrier-merge", Base: "main", MergedAt: now}))
			proofs = []record.CarrierProof{{Repo: repo, Merge: "child-merge", Number: number, Carrier: "carrier-merge"}}
			read("after-carrier")
			if tc.checks {
				check := productionCheck(t, pool, child)
				if check == nil || !check.Open() || check.Number != number || check.MergeSHA != "carrier-merge" {
					t.Fatalf("production check after carrier merge = %+v, want an open check on #%d at carrier-merge", check, number)
				}
				now = now.Add(time.Minute)
				mustSpend(t, "carrier production report", apply("carrier-report", intake.CheckReport{Issue: child,
					Look: 1, OpenedAt: check.OpenedAt, Verdict: "pass", Summary: "seen in production"}))
				read("after-carrier-report")
			}
			if got := storedIssue(t, pool, child); got.Phase != phase.Done {
				t.Fatalf("child phase after the carrier and required checks = %s, want done", got.Phase)
			}
		})
	}
}

func TestAnEarlierStackedTaskHoldsTheCloseAfterALaterTaskMerges(t *testing.T) {
	t.Parallel()
	const parent, child, repo = "LEGION-207", "LEGION-208", "sjawhar/legion"
	pool := migratedPool(t)
	now := stepClock
	engine := returnEngine()
	// With no production check, a proved carrier is the one thing the close waits on.
	engine.cfg.Clock, engine.cfg.ProductionCheckRole = func() time.Time { return now }, ""
	seedAt(t, pool, record.Issue{Key: parent, Tree: parent, Project: "LEGION", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: parent, Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"}, phase.Implementing)
	// The child's own plan is the one seedTasks writes (stepChildOn's seed): seedAt would also
	// write the default plan's task at retro, which no merge moves, and hold the child at retro.
	seedIssue(t, pool, record.Issue{Key: child, Parent: new(parent), Tree: parent, Project: "LEGION", Repo: repo, GitHubRepo: repo,
		DefaultBranch: "main", Title: child, Phase: phase.Retro, Status: "retro", Generation: 1, Rank: "B"})
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	seedTasks(t, pool, child, 1,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: retro},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: retro})
	seedTaskBranch(t, pool, child, "a", claim.IssueBranch(child))
	seedTaskBranch(t, pool, child, "b", claim.IssueBranch(child)+".b")
	seedPR(t, pool, record.PullRequest{Issue: parent, Repo: repo, Number: 41, Branch: claim.IssueBranch(parent), Base: "main", HeadSHA: "parent", State: record.PullRequestOpen})
	seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 42, Branch: claim.IssueBranch(child), Base: claim.IssueBranch(parent), HeadSHA: "a", State: record.PullRequestOpen})
	seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 45, Branch: claim.IssueBranch(child) + ".b", Base: "main", HeadSHA: "b", State: record.PullRequestOpen})
	apply := applyFacts(t, pool, engine)
	taskMoves(t, pool, engine, child, "a", TriggerRetroCompleted, "")
	taskMoves(t, pool, engine, child, "b", TriggerRetroCompleted, "")
	now = now.Add(time.Minute)
	mustSpend(t, "the earlier stacked merge", apply("a-merged", intake.PullRequestMerged{Repo: repo, Number: 42,
		HeadSHA: "a", MergeSHA: "merge-a", Base: claim.IssueBranch(parent), MergedAt: now}))
	now = now.Add(time.Minute)
	mustSpend(t, "the later direct merge", apply("b-merged", intake.PullRequestMerged{Repo: repo, Number: 45,
		HeadSHA: "b", MergeSHA: "merge-b", Base: "main", MergedAt: now}))
	now = now.Add(time.Minute)
	mustSpend(t, "the read without a carrier", apply("before-carrier", intake.CloseChecksRead{Issue: child, Generation: 1,
		ReadAt: now, Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child}}}))
	if got := storedIssue(t, pool, child); got.Phase != phase.Verifying || got.Status == record.DoneStatus {
		t.Fatalf("child after its later direct merge, without a carrier for task a = %+v; want it verifying", got)
	}
	now = now.Add(time.Minute)
	mustSpend(t, "the parent merge", apply("carrier-merged", intake.PullRequestMerged{Repo: repo, Number: 41,
		HeadSHA: "parent", MergeSHA: "carrier", Base: "main", MergedAt: now}))
	now = now.Add(time.Minute)
	mustSpend(t, "the read proving task a reached main", apply("after-carrier", intake.CloseChecksRead{Issue: child, Generation: 1,
		ReadAt: now, Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child}, Carriers: []record.CarrierProof{{
			Repo: repo, Merge: "merge-a", Number: 41, Carrier: "carrier",
		}}}}))
	if got := storedIssue(t, pool, child); got.Phase != phase.Done {
		t.Fatalf("child after both task merges reached main = %+v; want done", got)
	}
}

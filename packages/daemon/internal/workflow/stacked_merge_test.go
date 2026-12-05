package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	token, err := claim.NewToken("acme", issue, claim.RoleArchitect)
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

func TestAMergeIntoAnotherBaseClosesTheIssue(t *testing.T) {
	t.Parallel()
	const root, child, repo = "ACME-0", "ACME-1", "acme/widgets"
	for _, tc := range []struct {
		name string
		base string
	}{
		{"long_lived_base", "release/2026-12"},
		{"per_issue_base", "acme-7/base"},
		{"unrecorded_legion_branch", "legion/ACME-9"},
		{"own_branch_closes", "acme-1/task-base"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := New(record.NewStore(), Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps()}, nil)
			seedIssue(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"})
			seedIssue(t, pool, record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "child", Phase: phase.Retro, Status: "retro", Generation: 1, Rank: "B"})
			seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 43, Branch: "legion/ACME-1", Base: tc.base,
				HeadSHA: "head", State: record.PullRequestOpen})
			seedPhase(t, pool, record.PhaseRow{Issue: child, Role: claim.RoleImplementer, Claim: "implementer-claim"})

			retro := intake.HandoffComplete{Issue: child, Generation: 1, Role: claim.RoleImplementer,
				Claim: "implementer-claim", Summary: "retro done", Commit: "head"}
			if result, err := intake.ApplyFact(t.Context(), pool, "api", "retro", retro, engine, admissionStub{}); err != nil || result.Refusal != nil {
				t.Fatalf("ApplyFact retro = %+v, %v", result.Refusal, err)
			}
			if got := storedIssue(t, pool, child).Phase; got != phase.Merging {
				t.Fatalf("%s phase before the merge = %s, want %s", child, got, phase.Merging)
			}
			if tc.name == "own_branch_closes" {
				// The store keeps one pull request per issue and head branch, not per issue.
				seedPR(t, pool, record.PullRequest{Issue: child, Repo: repo, Number: 44, Branch: tc.base,
					Base: "main", HeadSHA: "base-head", State: record.PullRequestOpen})
			}

			merge := intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: tc.base,
				MergedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}
			if result, err := intake.ApplyFact(t.Context(), pool, "github", "merged", merge, engine, admissionStub{}); err != nil || result.Refusal != nil {
				t.Fatalf("ApplyFact merged = %+v, %v", result.Refusal, err)
			}
			if got := storedIssue(t, pool, child).Phase; got != phase.Done {
				t.Fatalf("%s phase after the merge into %s = %s, want %s", child, tc.base, got, phase.Done)
			}
			if got := noticesOf(t, pool, child, record.PRMergedIntoBaseNotice); len(got) != 0 {
				t.Fatalf("%s merge notices = %+v, want no %s notice", child, got, record.PRMergedIntoBaseNotice)
			}
		})
	}
}

// A merge into a stacked base records the merge without moving the child or writing its status.
// A boot or a later move into merging on that recorded merge does not close the child either.
// The architect is told once how to end the child.
// The production check reads the later merge that carried the change, never the child's merge.
func TestAMergeIntoAStackedBaseClosesNothing(t *testing.T) {
	t.Parallel()
	const root, child = "ACME-0", "ACME-1"
	const repo, base = "acme/widgets", "legion/ACME-0"
	mergedAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	merge := intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: base, MergedAt: mergedAt}

	const checkOnBase, checkOff = "production_check_on_the_base_merge", "no_production_check_names_none"
	const projectBase, rerunBase = "base_merges_into_project_base", "base_rerun_keeps_the_hold"
	for _, name := range []string{"in_merging", "after_a_restart", "base_closed_unmerged", rerunBase,
		"before_merging", checkOnBase, projectBase, checkOff} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			cfg := Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps()}
			if name != checkOff {
				cfg.ProductionCheckRole, cfg.ProductionCheckBound = claim.RoleTester, checkBound
			}
			engine := New(record.NewStore(), cfg, nil)
			apply := func(source, id string, fact intake.Fact) {
				t.Helper()
				if result, err := intake.ApplyFact(t.Context(), pool, source, id, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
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
			seedIssue(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"})
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: carrier.Number, Branch: base,
				Base: carrier.Base, HeadSHA: carrier.HeadSHA, State: record.PullRequestOpen})
			issue := record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}
			if name == "after_a_restart" || name == "before_merging" {
				issue.Phase, issue.Status = phase.Reviewing, "needs_review"
			}
			seedIssue(t, pool, issue)
			seedStackedArchitects(t, pool, root, child)
			pr := record.PullRequest{Issue: child, Repo: repo, Number: merge.Number, Branch: "legion/ACME-1", Base: base,
				HeadSHA: merge.HeadSHA, State: record.PullRequestOpen}
			if name == "in_merging" || name == checkOnBase {
				// The merge event names the new base even if the retargeting event has not arrived.
				pr.Base = "main"
			}
			seedPR(t, pool, pr)
			if name == "before_merging" {
				seedPhase(t, pool, record.PhaseRow{Issue: child, Role: claim.RoleReviewer, Claim: "review-claim",
					Decision: &record.ReviewDecision{State: "approved", Head: merge.HeadSHA, Person: true}})
				seedPhase(t, pool, record.PhaseRow{Issue: child, Role: claim.RoleImplementer, Claim: "implementer-claim"})
			}

			closeBase := func() {
				t.Helper()
				apply("github", "base-closed", intake.PullRequestClosed{Repo: repo, Number: carrier.Number, HeadSHA: carrier.HeadSHA})
				if got := recordedPR(t, pool, root); got.State != record.PullRequestClosed {
					t.Fatalf("base pull request state = %s, want closed", got.State)
				}
			}
			if name == "base_closed_unmerged" {
				closeBase()
			}
			apply("github", "merged", merge)
			assertStanding(issue.Phase, issue.Status)
			switch name {
			case "in_merging", checkOnBase:
				// A different delivery ID tests the engine's deduplication rather than intake's.
				apply("github", "redelivered", merge)
				assertStanding(phase.Merging, "retro")
			case "after_a_restart":
				// Seed the standing the boot reads so this case tests the sweep, not phase entry.
				issue.Phase, issue.Status = phase.Merging, "retro"
				seedIssue(t, pool, issue)
				apply("boot", "restart", intake.DaemonBooted{Boot: 1})
				assertStanding(phase.Merging, "retro")
			case "base_closed_unmerged", rerunBase:
				assertStackedMergeNotice(t, pool, issue)
				if name == rerunBase {
					closeBase()
					baseIssue := storedIssue(t, pool, root)
					seedRecord(t, pool, func(tx pgx.Tx) error {
						if err := engine.ClearGeneration(t.Context(), tx, baseIssue, carrier.MergedAt); err != nil {
							return err
						}
						baseIssue.Generation++
						return record.NewStore().PutIssue(t.Context(), tx, baseIssue)
					})
					var kept bool
					if err := pool.QueryRow(t.Context(), `select exists (select from pull_requests where issue = $1)`, root).Scan(&kept); err != nil || kept {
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
					Claim: "review-claim", Summary: "reviewed", Commit: merge.HeadSHA, HandoffRecord: "review-1", HandoffVersion: 1})
				architect := stackedArchitect(t, root)
				var entry record.StepEntry
				seedRecord(t, pool, func(tx pgx.Tx) error {
					var err error
					entry, err = record.NewStore().OpenStep(t.Context(), tx, child)
					return err
				})
				apply("api", "sign-off", intake.SignOff{Issue: child, By: architect, Generation: 1, Entry: entry})
				apply("api", "retro", intake.HandoffComplete{Issue: child, Generation: 1, Role: claim.RoleImplementer,
					Claim: "implementer-claim", Summary: "retro done", Commit: merge.HeadSHA})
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
			for _, want := range []string{fmt.Sprintf("#%d", merge.Number), merge.Base, endChildWords} {
				if !strings.Contains(notice.Reason, want) {
					t.Fatalf("merge notice = %q, want it to contain %q", notice.Reason, want)
				}
			}
			waitClause := stackedCheckClause(issue.DefaultBranch, stackedCheckPath{waitFor: base})
			if got, want := strings.Contains(notice.Reason, waitClause), name != checkOff; got != want {
				t.Fatalf("merge notice contains the check clause: %t, want %t: %q", got, want, notice.Reason)
			}

			if name != checkOnBase && name != projectBase && name != checkOff {
				return
			}
			done := intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed", Status: record.DoneStatus,
				Title: issue.Title, Parent: root, Rank: issue.Rank, ActorSession: "session-" + root}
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
			if check := productionCheck(t, pool, child); check != nil {
				t.Fatalf("production check before the child's close = %+v, want no check", check)
			}
			apply("dispatch", "child-done", done)
			assertStanding(phase.Done, issue.Status)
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
		seedIssue(t, pool, record.Issue{Key: other, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: other,
			Project: "LEGION", Title: other, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "W", LastDispatchSeq: 1})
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
	// staysInMerging fails unless key stands in merging after the move named moved, not done, and
	// the rows since mark give the retro beside the merge once, whose task names the stacked merge,
	// says that only a person writes done on key, a root (stepRoot), whose close `close_root`
	// refuses once its phase has started, and says neither that the issue is closed, nor that the
	// merger merges, nor that its architect writes done.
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
		want := "This issue is not closed: its pull request merged into another issue's branch, " +
			"and it stays in merging until a person writes done: `close_root` refuses it once its phase has started. The retro moves the issue nowhere."
		if !strings.Contains(retros[0].Task, want) {
			t.Fatalf("the retro's task at %s = %q, want it to say %q", moved, retros[0].Task, want)
		}
		for _, wrong := range []string{"This issue is closed", "the merger merges", "or its architect"} {
			if strings.Contains(retros[0].Task, wrong) {
				t.Fatalf("the retro's task at %s = %q, want it not to say %q: %s, a root, stays in merging with no merger until a person writes done",
					moved, retros[0].Task, wrong, key)
			}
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

func TestAStackedCloseOnlyChecksItsLaterCarrier(t *testing.T) {
	t.Parallel()
	const root, child, middle = "ACME-0", "ACME-1", "ACME-2"
	const repo, base, middleBranch = "acme/widgets", "legion/ACME-0", "legion/ACME-2"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for _, name := range []string{"done_before_base_merge", "later_base_rerun_keeps_the_recorded_check", "done_before_child_merge",
		"kept_base_merged_too_early", "base_merged_in_the_same_second", "base_merge_with_no_time",
		"older_base_merge_delivered_late", "through_an_intermediate_base", "intermediate_base_merged_before",
		"rerun_child_closes_its_earlier_check"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			cfg := Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps(),
				ProductionCheckRole: claim.RoleTester, ProductionCheckBound: checkBound}
			engine := New(record.NewStore(), cfg, nil)
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				if result, err := intake.ApplyFact(t.Context(), pool, "stacked-check", id, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
					t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
				}
			}
			seedIssue(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"})
			issue := record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}
			seedIssue(t, pool, issue)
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
				seedIssue(t, pool, record.Issue{Key: middle, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
					DefaultBranch: "main", Title: "middle", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "C"})
				seedPull(middle, middleBranch, base, 44)
			}
			var earlier *record.ProductionCheck
			if name == "rerun_child_closes_its_earlier_check" {
				seedPull(child, "legion/ACME-1", "main", 41)
				apply("earlier-child-merged", intake.PullRequestMerged{Repo: repo, Number: 41, HeadSHA: "head",
					MergeSHA: "merge-41", Base: "main", MergedAt: childAt.Add(-time.Minute)})
				earlier = productionCheck(t, pool, child)
				if earlier == nil || !earlier.Open() || earlier.MergeSHA != "merge-41" || earlier.OpenedGeneration != issue.Generation {
					t.Fatalf("earlier production check = %+v, want open on merge-41 at generation %d", earlier, issue.Generation)
				}
				// Set up the next run at merging without ending the earlier check.
				issue.Generation++
				seedIssue(t, pool, issue)
			}
			seedPull(child, "legion/ACME-1", childBase, 43)
			childMerge := intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: childBase, MergedAt: childAt}
			mergeChild := func() record.Notice {
				t.Helper()
				apply("child-merged", childMerge)
				return assertStackedMergeNotice(t, pool, issue)
			}
			carrier := intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head", MergeSHA: "merge-42", Base: "main", MergedAt: childAt.Add(2 * time.Minute)}
			closeChild := func() {
				t.Helper()
				apply("child-done", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed",
					Status: record.DoneStatus, Title: "child", Parent: root, Rank: "B", ActorSession: "session-" + root})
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
			baseMergedEarly := name == "kept_base_merged_too_early" || name == "intermediate_base_merged_before"
			unordered := name == "base_merged_in_the_same_second" || name == "base_merge_with_no_time"
			baseAlreadyMerged := baseMergedEarly || unordered
			if baseAlreadyMerged {
				var baseAt time.Time
				if baseMergedEarly {
					baseAt = childAt.Add(-time.Minute)
				} else if name == "base_merged_in_the_same_second" {
					baseAt = childAt
				}
				seedPull(root, base, "main", 40)
				apply("recorded-base-merged", intake.PullRequestMerged{Repo: repo, Number: 40, HeadSHA: "head", MergeSHA: "merge-40",
					Base: "main", MergedAt: baseAt})
			} else {
				seedPull(root, base, "main", carrier.Number)
			}
			switch name {
			case "done_before_child_merge":
				closeChild()
				notice := mergeChild()
				for _, want := range []string{"#43 merged into `" + base + "`", "The change reaches the default branch `main` only if", "The issue was already done before this merge. Do not write its status."} {
					if !strings.Contains(notice.Reason, want) {
						t.Fatalf("merge notice = %q, want it to contain %q", notice.Reason, want)
					}
				}
				apply("base-merged", carrier)
				noCheck("after a merge of a child already done and of its base")
				return
			case "kept_base_merged_too_early":
				got := mergeChild().Reason
				for _, want := range []string{"will not reach the default branch `main` through the recorded merge of `" + base + "`",
					"production check waits for a later merge of `" + base + "`", endChildWords} {
					if !strings.Contains(got, want) {
						t.Fatalf("merge notice = %q, want it to contain %q", got, want)
					}
				}
			case "base_merged_in_the_same_second", "base_merge_with_no_time":
				got := mergeChild().Reason
				for _, want := range []string{"Legion cannot tell whether its recorded merge came before or after this merge",
					"production check waits for a later merge of `" + base + "`", endChildWords} {
					if !strings.Contains(got, want) {
						t.Errorf("merge notice = %q, want it to contain %q", got, want)
					}
				}
			default:
				mergeChild()
			}
			closeChild()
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
			engine = New(record.NewStore(), cfg, nil)
			if name == "older_base_merge_delivered_late" {
				// A merge without a timestamp and an older merge arriving late do not spend the wait.
				noTime := intake.PullRequestMerged{Repo: repo, Number: 41, HeadSHA: "head", MergeSHA: "merge-41", Base: "main"}
				seedPull(root, base, "main", noTime.Number)
				apply("clockless-base-merged", noTime)
				noCheck("after a base merge with no time")
				earlier := intake.PullRequestMerged{Repo: repo, Number: 40, HeadSHA: "head", MergeSHA: "merge-40",
					Base: "main", MergedAt: childAt.Add(-time.Minute)}
				seedPull(root, base, "main", earlier.Number)
				apply("earlier-base-merged", earlier)
				noCheck("after a late delivery of an earlier base merge")
				seedPull(root, base, "main", carrier.Number)
			}
			if intermediate {
				apply("middle-merged", intake.PullRequestMerged{Repo: repo, Number: 44, HeadSHA: "head", MergeSHA: "merge-44",
					Base: base, MergedAt: childAt.Add(time.Minute)})
				noCheck("after the intermediate base merged into another base")
			}
			if baseAlreadyMerged {
				seedPull(root, base, "main", carrier.Number)
			}
			apply("base-merged", carrier)
			check := productionCheck(t, pool, child)
			if check == nil || !check.Open() || check.Number != carrier.Number || check.MergeSHA != carrier.MergeSHA {
				t.Fatalf("production check after the base merged = %+v, want open on PR #%d at %s", check, carrier.Number, carrier.MergeSHA)
			}
			if name != "later_base_rerun_keeps_the_recorded_check" {
				return
			}
			apply("reported", intake.CheckReport{Issue: child, Look: 1, Verdict: "pass", Summary: "seen in production"})
			seedPull(root, base, "main", 45)
			apply("base-merged-again", intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head", MergeSHA: "merge-45",
				Base: "main", MergedAt: carrier.MergedAt.Add(time.Hour)})
			if got := productionCheck(t, pool, child); got == nil || got.Open() || got.Outcome != record.CheckRecorded ||
				got.MergeSHA != carrier.MergeSHA || got.Number != carrier.Number {
				t.Fatalf("production check after the base merged again = %+v, want the recorded check on PR #%d at %s", got, carrier.Number, carrier.MergeSHA)
			}
		})
	}
}

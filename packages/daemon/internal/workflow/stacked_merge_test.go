package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merge into a stacked base records the merge without moving the child or writing its status.
// A boot or a later move into merging on that recorded merge does not move the child into verifying
// or close it either. The architect is told once how to end the child.
// Under R10, a done on that merge waits for the base branch's merge into the default branch
// before opening a production check, and the check reads that later merge.
func TestAMergeIntoAStackedBaseClosesNothing(t *testing.T) {
	t.Parallel()
	const root, child = "ACME-0", "ACME-1"
	const repo, base = "acme/widgets", "legion/ACME-0"
	merge := intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: base}

	const checkOnBase = "production_check_on_the_base_merge"
	for _, name := range []string{"in_merging", "after_a_restart", "before_merging", checkOnBase} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			cfg := Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps()}
			if name == checkOnBase {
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
			seedIssue(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"})
			issue := record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}
			if name != "in_merging" && name != checkOnBase {
				issue.Phase, issue.Status = phase.Reviewing, "needs_review"
			}
			seedIssue(t, pool, issue)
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
			case "before_merging":
				apply("api", "review", intake.HandoffComplete{Issue: child, Generation: 1, Role: claim.RoleReviewer,
					Claim: "review-claim", Summary: "reviewed", Commit: merge.HeadSHA, HandoffRecord: "review-1", HandoffVersion: 1})
				architect, err := claim.NewToken("acme", root, claim.RoleArchitect)
				if err != nil {
					t.Fatal(err)
				}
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
				if name != "before_merging" || write.Status == record.DoneStatus || write.Status == PhaseStatus(phase.Verifying) {
					t.Fatalf("unexpected Dispatch status write for %s: %+v", child, write)
				}
			}
			notices := architectNotices(t, pool)
			if len(notices) != 1 || notices[0].Kind != "pr-merged" {
				t.Fatalf("architect notices = %+v, want one pr-merged", notices)
			}
			for _, want := range []string{"#43 merged into `" + base + "`", "default branch `main` only when `" + base + "` merges", record.EndChildRule} {
				if !strings.Contains(notices[0].Reason, want) {
					t.Fatalf("merge notice = %q, want it to contain %q", notices[0].Reason, want)
				}
			}

			if name != checkOnBase {
				return
			}
			carrier := intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head-42", MergeSHA: "merge-42", Base: "main"}
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: carrier.Number, Branch: base,
				Base: carrier.Base, HeadSHA: carrier.HeadSHA, State: record.PullRequestOpen})
			const session = "session-architect"
			architect, err := claim.NewToken("acme", root, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'ACME', $2, $2, 'architect', 1, $3, '', 'working', 0, 0, 0, 0)`, string(architect), root, session); err != nil {
				t.Fatalf("seed the root architect claim: %v", err)
			}
			done := intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed", Status: record.DoneStatus,
				Title: issue.Title, Parent: root, Rank: issue.Rank, ActorSession: session}
			apply("dispatch", "child-done", done)
			closed := storedIssue(t, pool, child)
			if closed.Phase != phase.Done {
				t.Fatalf("%s phase after architect's done = %s, want done", child, closed.Phase)
			}
			// The admission stub does not record Dispatch's observation of the status write.
			closed.Status, closed.DispatchStatus, closed.LastDispatchSeq = done.Status, done.Status, done.Seq
			seedIssue(t, pool, closed)
			if check := productionCheck(t, pool, child); check != nil {
				t.Fatalf("production check before the base merged = PR #%d at %s, want no check", check.Number, check.MergeSHA)
			}
			apply("github", "base-merged", carrier)
			if check := productionCheck(t, pool, child); check == nil || !check.Open() ||
				check.Number != carrier.Number || check.MergeSHA != carrier.MergeSHA {
				t.Fatalf("production check after the base merged = %+v, want open on PR #%d at %s", check, carrier.Number, carrier.MergeSHA)
			}
		})
	}
}

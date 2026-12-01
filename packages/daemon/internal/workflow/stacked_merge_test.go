package workflow

import (
	"context"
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

// A merge into a stacked base records the merge without moving the child or writing its status.
// A boot or a later move into merging on that recorded merge does not move the child into verifying
// or close it either. The owning architect is told once how to end the child.
// The production check reads the later merge into the default branch, never the child's merge.
func TestAMergeIntoAStackedBaseClosesNothing(t *testing.T) {
	t.Parallel()
	const root, child = "ACME-0", "ACME-1"
	const repo, base = "acme/widgets", "legion/ACME-0"
	mergedAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	merge := intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: base, MergedAt: mergedAt}

	const checkOnBase, checkOff = "production_check_on_the_base_merge", "no_production_check_names_none"
	for _, name := range []string{"in_merging", "after_a_restart", "before_merging", checkOnBase, checkOff} {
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
			seedIssue(t, pool, record.Issue{Key: root, Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"})
			issue := record.Issue{Key: child, Parent: new(root), Tree: root, Project: "ACME", Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"}
			if name == "before_merging" || name == "after_a_restart" {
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

			if got := recordedPR(t, pool, child); got.State != record.PullRequestMerged || got.Base != base ||
				got.MergeSHA != merge.MergeSHA || !got.MergedAt.Equal(mergedAt) {
				t.Fatalf("pull request state/base/merge commit/time = %s/%q/%q/%s, want merged/%q/%q/%s",
					got.State, got.Base, got.MergeSHA, got.MergedAt, base, merge.MergeSHA, mergedAt)
			}
			for _, write := range statusWrites(t, pool, child) {
				if name != "before_merging" || write.Status == record.DoneStatus || write.Status == PhaseStatus(phase.Verifying) {
					t.Fatalf("unexpected Dispatch status write for %s: %+v", child, write)
				}
			}
			notice := assertStackedMergeNotice(t, pool, issue)
			assertStackedNoticeNames(t, notice, merge)
			if !strings.Contains(notice.Reason, endChildWords) {
				t.Fatalf("merge notice = %q, want the child ending clause %q", notice.Reason, endChildWords)
			}
			waitClause := stackedCheckClause(issue.DefaultBranch, stackedCheckPath{kind: stackedCheckWait, cause: stackedWaitUnmerged, waitFor: base})
			if got, want := strings.Contains(notice.Reason, waitClause), name != checkOff; got != want {
				t.Fatalf("merge notice contains the check clause: %t, want %t: %q", got, want, notice.Reason)
			}
			if name == checkOff {
				apply("dispatch", "child-done", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed",
					Status: record.DoneStatus, Title: issue.Title, Parent: root, Rank: issue.Rank, ActorSession: "session-" + root})
				assertStanding(phase.Done, issue.Status)
				assertStackedWait(t, pool, child, "", time.Time{})
				if check := productionCheck(t, pool, child); check != nil {
					t.Fatalf("production check with checking off = %+v, want none", check)
				}
			}

			if name != checkOnBase {
				return
			}
			carrier := intake.PullRequestMerged{Repo: repo, Number: 42, HeadSHA: "head-42", MergeSHA: "merge-42", Base: "main", MergedAt: mergedAt.Add(time.Minute)}
			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: carrier.Number, Branch: base,
				Base: carrier.Base, HeadSHA: carrier.HeadSHA, State: record.PullRequestOpen})
			apply("github", "base-merged", carrier)
			if check := productionCheck(t, pool, child); check != nil {
				t.Fatalf("production check before the child's close = %+v, want no check", check)
			}
			done := intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.closed", Status: record.DoneStatus,
				Title: issue.Title, Parent: root, Rank: issue.Rank, ActorSession: "session-" + root}
			apply("dispatch", "child-done", done)
			assertStanding(phase.Done, issue.Status) // The admission stub does not record the observed status.
			check := productionCheck(t, pool, child)
			if check == nil {
				t.Fatal("production check after the child's close = nil, want an open check")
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

func TestAStackedMergeNoticeSaysHowTheChangeReachesTheDefaultBranch(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "ACME-1", Tree: "ACME-0", DefaultBranch: "main", Phase: phase.Merging}
	pr := record.PullRequest{Number: 43, Base: "legion/ACME-2"}
	// The branch still waiting to merge need not be the initial merge's base.
	const waitingBase = "legion/ACME-0"
	for _, tc := range []struct {
		name                  string
		path                  stackedCheckPath
		factWithout, factWith bool
		hasCheck              bool
	}{
		{"unmerged", stackedCheckPath{kind: stackedCheckWait, cause: stackedWaitUnmerged, waitFor: waitingBase}, false, false, true},
		{"older", stackedCheckPath{kind: stackedCheckWait, cause: stackedWaitOlder, waitFor: waitingBase}, true, true, true},
		{"unordered", stackedCheckPath{kind: stackedCheckWait, cause: stackedWaitUnordered, waitFor: waitingBase, intoNumber: 44}, true, true, true},
		{"open", stackedCheckPath{kind: stackedCheckOpen, merge: record.Merge{Number: 44, Base: issue.DefaultBranch}}, true, false, true},
		{"unknown", stackedCheckPath{kind: stackedCheckUnknown}, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, mode := range []struct {
				name   string
				checks bool
			}{{"without_check", false}, {"with_check", true}} {
				t.Run(mode.name, func(t *testing.T) {
					t.Parallel()
					notice := mergedIntoOtherBase(issue, &pr, tc.path, mode.checks)
					if n := tc.path.intoNumber; n != 0 && !strings.Contains(notice, fmt.Sprintf("#%d", n)) {
						t.Errorf("notice must name pull request #%d: %q", n, notice)
					}
					base := stackedBaseMergeClause(issue.DefaultBranch, pr.Base)
					if strings.Count(notice, base) != 1 {
						t.Errorf("notice must give the starting base clause once: %q", notice)
					}
					fact := stackedMergePathFact(issue.DefaultBranch, tc.path, mode.checks)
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
					if want := base + fact + check + stackedMergeNoMoveClause + " " + endChildWords; body != want {
						t.Errorf("notice clauses = %q, want %q", body, want)
					}
				})
			}
		})
	}
}

func TestAStackedCloseOnlyChecksItsLaterCarrier(t *testing.T) {
	t.Parallel()
	const root, child, middle = "ACME-0", "ACME-1", "ACME-2"
	const repo, base, middleBranch = "acme/widgets", "legion/ACME-0", "legion/ACME-2"
	childAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	const rerun = "rerun_child_closes_its_earlier_check"
	for _, name := range []string{"done_before_base_merge", rerun, "later_base_rerun_keeps_the_recorded_check", "done_before_child_merge",
		"kept_base_merged_too_early", "base_merged_in_the_same_second", "base_merge_with_no_time",
		"older_base_merge_delivered_late", "through_an_intermediate_base", "intermediate_base_merged_before"} {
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
			const earlierNumber, earlierMerge = 41, "merge-41"
			if name == rerun {
				factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					return engine.openCheck(ctx, tx, issue, record.Merge{Repo: repo, Number: earlierNumber,
						SHA: earlierMerge, Base: "main", MergedAt: childAt.Add(-time.Hour)}, false)
				})
				if check := productionCheck(t, pool, child); check == nil || !check.Open() || check.OpenedGeneration != issue.Generation {
					t.Fatalf("earlier run's production check = %+v, want open at generation %d", check, issue.Generation)
				}
				issue.Generation++
				seedIssue(t, pool, issue)
			}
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
			seedPull(child, "legion/ACME-1", childBase, 43)
			childMerge := intake.PullRequestMerged{Repo: repo, Number: 43, HeadSHA: "head", MergeSHA: "merge-43", Base: childBase, MergedAt: childAt}
			mergeChild := func() {
				t.Helper()
				apply("child-merged", childMerge)
				notice := assertStackedMergeNotice(t, pool, issue)
				assertStackedNoticeNames(t, notice, childMerge)
				if name != "done_before_child_merge" && !strings.Contains(notice.Reason, endChildWords) {
					t.Fatalf("merge notice = %q, want the child ending clause %q", notice.Reason, endChildWords)
				}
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
			if name == "done_before_child_merge" {
				closeChild()
				mergeChild()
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
			}
			mergeChild()
			if name == "kept_base_merged_too_early" || unordered {
				wantCause := stackedWaitOlder
				if unordered {
					wantCause = stackedWaitUnordered
				}
				pr := recordedPR(t, pool, child)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					path, err := engine.stackedMergePath(t.Context(), tx, issue, &pr)
					if err == nil && (path.kind != stackedCheckWait || path.cause != wantCause || path.intoNumber != pr.Number) {
						t.Errorf("stacked path = %+v, want kind %v, cause %v, and merge into the waiting branch from PR #%d", path, stackedCheckWait, wantCause, pr.Number)
					}
					return err
				})
			}
			closeChild()
			assertStackedWait(t, pool, child, childBase, childAt)
			if name == rerun {
				if check := productionCheck(t, pool, child); check == nil || check.Open() || check.Outcome != record.CheckNotRun ||
					check.Number != earlierNumber || check.MergeSHA != earlierMerge || check.OpenedGeneration != issue.Generation-1 {
					t.Fatalf("earlier check after the rerun closed = %+v, want PR #%d closed as not run", check, earlierNumber)
				}
			} else {
				noCheck("before a later base merge")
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
				middleMerge := intake.PullRequestMerged{Repo: repo, Number: 44, HeadSHA: "head", MergeSHA: "merge-44",
					Base: base, MergedAt: childAt.Add(time.Minute)}
				apply("middle-merged", middleMerge)
				noCheck("after the intermediate base merged into another base")
				assertStackedWait(t, pool, child, base, childAt.Add(time.Minute))
				wantCause := stackedWaitUnmerged
				if baseMergedEarly {
					wantCause = stackedWaitOlder
				}
				pr := recordedPR(t, pool, child)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					path, err := engine.stackedMergePath(t.Context(), tx, issue, &pr)
					if err == nil && (path.kind != stackedCheckWait || path.cause != wantCause ||
						path.merge.Number != childMerge.Number || path.intoNumber != middleMerge.Number) {
						t.Errorf("stacked path after intermediate merge: kind %v, cause %v, start PR #%d, into PR #%d; want kind %v, cause %v, start PR #%d, into PR #%d",
							path.kind, path.cause, path.merge.Number, path.intoNumber, stackedCheckWait, wantCause, childMerge.Number, middleMerge.Number)
					}
					return err
				})
			}
			if baseAlreadyMerged {
				seedPull(root, base, "main", carrier.Number)
			}
			apply("base-merged", carrier)
			check := productionCheck(t, pool, child)
			if check == nil || !check.Open() || check.Number != carrier.Number || check.MergeSHA != carrier.MergeSHA || check.OpenedGeneration != issue.Generation {
				t.Fatalf("production check after the base merged = %+v, want open on PR #%d at %s", check, carrier.Number, carrier.MergeSHA)
			}
			assertStackedWait(t, pool, child, "", time.Time{})
			if name != "later_base_rerun_keeps_the_recorded_check" {
				return
			}
			apply("reported", intake.CheckReport{Issue: child, Look: check.Looks, OpenedAt: check.OpenedAt,
				Verdict: "pass", Summary: "seen in production"})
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

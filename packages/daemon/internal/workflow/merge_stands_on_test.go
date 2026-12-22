package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// This notice distinguishes an unbound pull request's merge from the issue's own merge.
const msNotOwn = "it is no task's own pull request"

// Keep the ended merger run on #42 so a read of that run instead of the current binding fails.
// The unbound control keeps #42 open but puts #43 first in branch ranking.
func TestTheMergeStandsOnItsBoundPullRequestThroughItsTake(t *testing.T) {
	t.Parallel()
	const key, repo = "LEGION-208", "sjawhar/legion"
	for _, c := range []struct {
		name string
		// Without an early clean read, the review completes but its rerun still waits for GitHub.
		passFirst bool
		// stacked has #42 merge into another issue's branch, where it otherwise closes unmerged.
		stacked bool
	}{
		{name: "the merge lands while the reviewer's rerun waits"},
		{name: "the merge lands after the reviewer's rerun passed", passFirst: true},
		{name: "the bound pull request merged into another issue's branch", stacked: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := approvedAtItsMerge(t, key)
			if bound := taskOf(t, r.pool, r.engine, key).MergePull; bound != 42 {
				t.Fatalf("task a's merge stands on #%d after its approval, want #42", bound)
			}
			msEndMergeRun(t, r, key)
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				if c.stacked {
					_, err := tx.Exec(t.Context(), `update pull_requests set state = 'merged', base = 'legion/LEGION-209', merged_into_issue_base = true,
						merge_sha = 'merge-42', merged_at = $2 where issue = $1 and number = 42`, key, r.engine.Now())
					return err
				}
				_, err := tx.Exec(t.Context(), `update pull_requests set state = 'closed' where issue = $1 and number = 42`, key)
				return err
			})
			r.at(time.Hour)
			mustSpend(t, "#43's open", r.apply("replacement-opened", intake.PullRequestOpened{Repo: repo, Number: 43,
				Branch: claim.IssueBranch(key), Base: "main", HeadSHA: headOne, UpdatedAt: r.engine.Now()}))
			reset, pr43 := taskOf(t, r.pool, r.engine, key), msPull(t, r, 43)
			const why = "pull request sjawhar/legion#43 replaced pull request sjawhar/legion#42 and holds no approval of its own"
			if reset.MergePull != 43 || len(reset.Reruns) != 1 || reset.RerunWhy != why || pr43.Approval == nil || pr43.Approval.Yes ||
				pr43.Approval.MergerTold != "hold@"+headOne {
				t.Fatalf("after #43 opened task a's merge stands on #%d with reruns %v for %q, #43's approval %+v; want #43, the reviewer owed for %q, "+
					"#43's approval no and its merger told to hold", reset.MergePull, reset.Reruns, reset.RerunWhy, pr43.Approval, why)
			}

			r.at(2 * time.Hour)
			if c.passFirst {
				mustSpend(t, "GitHub's clean read of #43", r.apply("clean-43", intake.PullRequestMergeability{Repo: repo, Number: 43, Base: "main",
					HeadSHA: headOne, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: r.engine.Now()}))
			}
			report := mergeRerunCompletion(t, r.pool, r.engine, key, "a", 43, headOne)
			mustTake(t, "the review App's approval of #43", r.apply("app-approval-43", intake.PullRequestReview{
				Repo: repo, Number: 43, ID: 1, State: "approved", CommitID: headOne,
				HeadSHA: headOne, Author: testReviewApp, Submitted: submittedAt(report.Claim, headOne, report.Entry),
				SubmittedAt: r.engine.Now()}))
			if undecided := taskOf(t, r.pool, r.engine, key); undecided.MergePull != 43 || len(undecided.Reruns) != 1 {
				t.Fatalf("after the GitHub approval task a's merge stands on #%d with reruns %v, want #43 with the reviewer still owed",
					undecided.MergePull, undecided.Reruns)
			}
			mustTake(t, "the reviewer's completion on #43", r.apply("review-43", report))
			issueStandsIn(t, r.pool, key, phase.Merging)
			approved, pr43 := taskOf(t, r.pool, r.engine, key), msPull(t, r, 43)
			if (len(approved.Reruns) == 0) != c.passFirst || approved.MergePull != 43 ||
				c.passFirst && (approved.RerunWhy != "" || pr43.Approval == nil || !pr43.Approval.Yes || pr43.Approval.MergerTold != "merge@"+headOne) {
				t.Fatalf("after the reviewer completed on #43 task a owes %v for %q on #%d, #43's approval %+v; want the rerun passed %v, the merge on #43, "+
					"and where it passed no reason, #43 approved and its merger told to merge", approved.Reruns, approved.RerunWhy, approved.MergePull, pr43.Approval, c.passFirst)
			}

			r.at(3 * time.Hour)
			mustSpend(t, "a person's merge of #43", r.apply("merged-43", intake.PullRequestMerged{Repo: repo, Number: 43, Base: "main",
				HeadSHA: headOne, MergeSHA: "merge-43", MergedAt: r.engine.Now()}))
			for _, notice := range noticesOf(t, r.pool, key, "pr-merged") {
				if strings.Contains(notice.Reason, repo+"#43") {
					t.Fatalf("the architect was told %q, want no notice of #43's merge: it is the task's own", notice.Reason)
				}
			}
			if pr := msPull(t, r, 43); pr.State != record.PullRequestMerged || !pr.MergedAsOwn {
				t.Fatalf("#43 after its merge is %s, merged as its task's own %v; want merged as task a's own", pr.State, pr.MergedAsOwn)
			}
			issueStandsIn(t, r.pool, key, phase.Verifying)
			if merge := issueRecord(t, r.pool, key).Merge; merge.Number != 43 || merge.SHA != "merge-43" {
				t.Fatalf("the issue's merge after the take = #%d at %s, want #43 at merge-43", merge.Number, merge.SHA)
			}
		})
	}

	t.Run("control: a pull request the merge is not bound to merges", func(t *testing.T) {
		t.Parallel()
		r := approvedAtItsMerge(t, key)
		msEndMergeRun(t, r, key)
		r.at(time.Hour)
		mustSpend(t, "a push of new work to #42, onto release/v1", r.apply("synchronize-42", intake.PullRequestSynchronized{Repo: repo, Number: 42,
			Before: headOne, HeadSHA: headTwo, Base: "release/v1", UpdatedAt: r.engine.Now(),
			Commits: &intake.HeadCommits{From: headOne, To: headTwo, NewWork: true}}))
		if reset := taskOf(t, r.pool, r.engine, key); reset.MergePull != 42 || len(reset.Reruns) != 1 {
			t.Fatalf("after the push task a's merge stands on #%d with reruns %v, want #42 with the reviewer owed", reset.MergePull, reset.Reruns)
		}
		mustSpend(t, "#43's open onto main", r.apply("opened-43", intake.PullRequestOpened{Repo: repo, Number: 43,
			Branch: claim.IssueBranch(key), Base: "main", HeadSHA: headTwo, UpdatedAt: r.engine.Now()}))
		r.at(2 * time.Hour)
		mustSpend(t, "a person's merge of #43", r.apply("merged-43", intake.PullRequestMerged{Repo: repo, Number: 43, Base: "main",
			HeadSHA: headTwo, MergeSHA: "merge-43", MergedAt: r.engine.Now()}))
		told := 0
		for _, notice := range noticesOf(t, r.pool, key, "pr-merged") {
			if strings.Contains(notice.Reason, repo+"#43") && strings.Contains(notice.Reason, msNotOwn) {
				told++
			}
		}
		if pr := msPull(t, r, 43); told != 1 || pr.MergedAsOwn {
			t.Fatalf("after #43 merged the architect holds %d notices of a merge that is no task's own, #43 merged as own %v; want one, not as own",
				told, pr.MergedAsOwn)
		}
		issueStandsIn(t, r.pool, key, phase.Merging)

		r.at(3 * time.Hour)
		mustSpend(t, "GitHub's clean read of #42", r.apply("clean-42", intake.PullRequestMergeability{Repo: repo, Number: 42, Base: "release/v1",
			HeadSHA: headTwo, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: r.engine.Now()}))
		report := mergeRerunCompletion(t, r.pool, r.engine, key, "a", 42, headTwo)
		mustTake(t, "the reviewer's completion on #42", r.apply("review-42", report))
		issueStandsIn(t, r.pool, key, phase.Merging)
		passed, pr42 := taskOf(t, r.pool, r.engine, key), msPull(t, r, 42)
		if len(passed.Reruns) != 0 || passed.MergePull != 42 || pr42.Approval == nil || !pr42.Approval.Yes || pr42.Approval.Head != headTwo ||
			pr42.Approval.MergerTold != "merge@"+headTwo {
			t.Fatalf("after the reviewer completed on #42 task a owes %v on #%d, #42's approval %+v; want the rerun passed on #42, "+
				"#42 approved at %s and its merger told to merge it", passed.Reruns, passed.MergePull, pr42.Approval, headTwo)
		}
	})
}

// msEndMergeRun ends the open run of key's merge naming #42, as an ended run keeps the pull request
// it named (record's nameRunsPullRequest names only open runs).
func msEndMergeRun(t *testing.T, r *retroRig, key string) {
	t.Helper()
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(t.Context(), `update step_starts set run = 'ended', pr_repo = 'sjawhar/legion', pr_number = 42
			where issue = $1 and task = 'a' and kind = 'merge' and run = 'open'`, key)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("ended %d open merge runs of %s, want one", tag.RowsAffected(), key)
		}
		return err
	})
}

// msPull is the row of sjawhar/legion#number as the record holds it.
func msPull(t *testing.T, r *retroRig, number int) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, r.pool, func(tx pgx.Tx) (err error) {
		pr, err = record.NewStore().PullRequestRowByNumber(t.Context(), tx, "sjawhar/legion", number)
		return err
	})
	if pr == nil {
		t.Fatalf("the record holds no row of sjawhar/legion#%d", number)
	}
	return *pr
}

func mergeRerunCompletion(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, number int, head string) intake.HandoffComplete {
	t.Helper()
	start := deliverStart(t, pool, key, task, claim.RoleReviewer)
	run := taskRoleRun(t, pool, engine, key, task, claim.RoleReviewer)
	if run.Mark != record.RunOpen || run.Entry.Entry != start.Entry || run.PullRequest == nil || run.PullRequest.Number != number {
		t.Fatalf("review rerun = %+v, want the open run of entry %d for pull request #%d", run, start.Entry, number)
	}
	report := reviewCompletionOfRun(key, run, head, "pass")
	report.HandoffRecord = "review-2"
	return report
}

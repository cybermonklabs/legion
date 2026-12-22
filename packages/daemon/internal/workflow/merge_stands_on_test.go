package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// msNotOwn is what the architect's notice of a merge says of a pull request that is no task's own
// (mergedNotOwn).
const msNotOwn = "it is no task's own pull request"

// The merge of a task stands on the pull request it is bound to (plan_tasks.merge_pull) through
// its take, whatever a run of the merge names (the reviews of PR #11469 at be92baa2, finding 1).
// Task a of LEGION-208 stands at its merge bound to #42, approved, and its merger's run there ended
// naming #42: an ended run keeps the pull request it named. #42 then closes unmerged and #43 opens
// on the same branch at the same head, so the workflow core resets the task for #43 and binds the
// merge to it (resetForReplacement), owing the reviewer's step again. The review App's approval of
// #43 decides that rerun's round, and a person merges #43 on GitHub while the rerun still waits for
// GitHub's merge state, or after it passed. Either way the merge is the task's own: the engine reads
// #43 as the task's (ownOfTask, record.PullRequest.MergedAsOwn), tells the architect of no merge of
// another pull request, and the merge is taken into verifying at #43, by the last rerun's pass (the
// core's rerunPassed, takesMergeNow) or by the engine's take of a merge with no rerun owed
// (closeMerged). Before the fix the engine read the ended merge run's #42 as the task's own, so #43's
// merge went unrecognized and the task stayed at its merge even after the rerun passed.
//
// A legacy row records #42 as merged into another issue's branch, but not as the task's own merge.
// There, #43 can replace it as it replaces a closed #42. When the merge event records bound #42 as
// the task's own merge, it keeps that identity even if #43 is also open.
//
// The control is a pull request the merge is not bound to: #42 stands open, bound, on another base
// (release/v1), and owes the reviewer's step after a push of new work; #43 opens onto the task's
// base, which the record's ranking alone names first, and merges. That merge is no task's own, and
// the reviewer's pass on #42 takes nothing: the merger is told to merge #42. Before the fix that pass
// took #43's merge (the core's takesMergeNow read the ranked #43).
func TestTheMergeStandsOnItsBoundPullRequestThroughItsTake(t *testing.T) {
	t.Parallel()
	const key, repo = "LEGION-208", "sjawhar/legion"
	for _, c := range []struct {
		name string
		// passFirst gives #43 GitHub's clean merge state before the App's approval, so the rerun
		// passes before the merge; otherwise its round waits for that state through the merge.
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
			if reset.MergePull != 43 || len(reset.Reruns) != 1 || pr43.Approval == nil || pr43.Approval.Yes ||
				pr43.Approval.MergerTold != "hold@"+headOne {
				t.Fatalf("after #43 opened task a's merge stands on #%d with reruns %v, #43's approval %+v; want #43, the reviewer owed, "+
					"#43's approval no and its merger told to hold", reset.MergePull, reset.Reruns, pr43.Approval)
			}

			r.at(2 * time.Hour)
			if c.passFirst {
				mustSpend(t, "GitHub's clean read of #43", r.apply("clean-43", intake.PullRequestMergeability{Repo: repo, Number: 43, Base: "main",
					HeadSHA: headOne, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: r.engine.Now()}))
			}
			mustSpend(t, "the review App's approval of #43", r.apply("app-approval-43", msAppApproval(t, r, key, 43, headOne, r.engine.Now())))
			issueStandsIn(t, r.pool, key, phase.Merging)
			approved, pr43 := taskOf(t, r.pool, r.engine, key), msPull(t, r, 43)
			if (len(approved.Reruns) == 0) != c.passFirst || approved.MergePull != 43 ||
				c.passFirst && (pr43.Approval == nil || !pr43.Approval.Yes || pr43.Approval.MergerTold != "merge@"+headOne) {
				t.Fatalf("after the App approved #43 task a owes %v on #%d, #43's approval %+v; want the rerun passed %v, the merge on #43, "+
					"and where it passed #43 approved and its merger told to merge", approved.Reruns, approved.MergePull, pr43.Approval, c.passFirst)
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
		mustSpend(t, "the review App's approval of #42", r.apply("app-approval-42", msAppApproval(t, r, key, 42, headTwo, r.engine.Now())))
		issueStandsIn(t, r.pool, key, phase.Merging)
		passed, pr42 := taskOf(t, r.pool, r.engine, key), msPull(t, r, 42)
		if len(passed.Reruns) != 0 || passed.MergePull != 42 || pr42.Approval == nil || !pr42.Approval.Yes || pr42.Approval.Head != headTwo ||
			pr42.Approval.MergerTold != "merge@"+headTwo {
			t.Fatalf("after the App approved #42 task a owes %v on #%d, #42's approval %+v; want the rerun passed on #42, "+
				"#42 approved at %s and its merger told to merge it", passed.Reruns, passed.MergePull, pr42.Approval, headTwo)
		}
	})
	t.Run("the bound pull request merges while another pull request is open to main", func(t *testing.T) {
		t.Parallel()
		const target = "LEGION-209"
		r := approvedAtItsMerge(t, key)
		base := claim.IssueBranch(target)
		seedRecord(t, r.pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `update pull_requests set base = $1 where issue = $2 and number = 42`, base, key)
			return err
		})
		r.at(time.Hour)
		mustSpend(t, "#43 opens on the same task branch", r.apply("opened-43", intake.PullRequestOpened{Repo: repo, Number: 43,
			Branch: claim.IssueBranch(key), Base: "main", HeadSHA: headTwo, UpdatedAt: r.engine.Now()}))
		if bound, competing := taskOf(t, r.pool, r.engine, key).MergePull, msPull(t, r, 43); bound != 42 || competing.State != record.PullRequestOpen {
			t.Fatalf("premise: the task is bound to #%d and #43 is %s, want bound #42 and an open #43", bound, competing.State)
		}
		mustSpend(t, "#42 merges into another issue's branch", r.apply("merged-42", intake.PullRequestMerged{Repo: repo, Number: 42,
			Base: base, HeadSHA: headOne, MergeSHA: "merge-42", MergedAt: r.engine.Now()}))
		if pr := msPull(t, r, 42); pr.State != record.PullRequestMerged || !pr.MergedIntoIssueBase || !pr.MergedAsOwn {
			t.Fatalf("bound pull request #42: state %s, merged into another issue's branch %t, merged as own %t; want all three while #43 is open",
				pr.State, pr.MergedIntoIssueBase, pr.MergedAsOwn)
		}
		issueStandsIn(t, r.pool, key, phase.Verifying)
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

// msAppApproval is the review App's approval of number at head, posted for key's reviewer at head
// while it served the entry its rerun's start raised (record.SubmittedReview, as roundSubmitted
// names it), and submitted at at: an App review of the reviewer's rerun at the merge decides only
// where it names the rerun's own entry (the workflow core's reviewOn).
func msAppApproval(t *testing.T, r *retroRig, key string, number int, head string, at time.Time) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: "sjawhar/legion", Number: number, ID: approvalReviewID.Add(1), State: "approved",
		CommitID: head, HeadSHA: head, Author: testReviewApp, Body: "ship it",
		Submitted: submittedAt(wakeTokenOf(t, key, claim.RoleReviewer), head, entryOf(t, r.pool, key, claim.RoleReviewer).Entry.Entry), SubmittedAt: at}
}

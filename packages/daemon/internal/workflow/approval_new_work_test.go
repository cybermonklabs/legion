package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// newWorkWhy is the core's reason for a reset by a new commit that is no merge of main (resetBy).
const newWorkWhy = "a new commit that is no merge of main: a change of the task's work, a rebase or a force-push"

// A synchronize of the task's own pull request at its merge hands the workflow core whether the
// commits it brought are new work (INFRA-3570 spec v117, R13; the owner's answer to D7; the yes/no
// approval note's finding 3: the first event that brings the new head to the core carries NewWork,
// or the reset is lost for good). A merge of main keeps the approval, and the merger is told to
// merge the new head; a new commit that is no merge of main, a commit of the reviewing agent, and
// commits nobody read reset it, and the merger holds.
func TestASynchronizeHandsTheCoreWhetherItsCommitsAreNewWork(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name    string
		commits *intake.HeadCommits
		// reviewers is whether the commits' one session is held for the issue's reviewer claim.
		reviewers bool
		want      record.Approval
		catches   string
	}{
		{name: "a merge of main keeps yes", commits: &intake.HeadCommits{From: headOne, To: headTwo},
			want:    record.Approval{Yes: true, MergerTold: "merge@" + headTwo},
			catches: "a synchronize that resets on every new head, or tells the merger nothing of the new head"},
		{name: "a new commit resets", commits: &intake.HeadCommits{From: headOne, To: headTwo, NewWork: true},
			want:    record.Approval{ResetWhy: newWorkWhy, MergerTold: "hold@" + headTwo},
			catches: "a synchronize that hands the core no NewWork, so new work keeps the approval"},
		{name: "commits nobody read reset", commits: nil,
			want:    record.Approval{ResetWhy: newWorkWhy, MergerTold: "hold@" + headTwo},
			catches: "an unread move read as a merge of main, which would let the merger merge unreviewed work"},
		{name: "a read of another move resets", commits: &intake.HeadCommits{From: headEarlier, To: headTwo},
			want:    record.Approval{ResetWhy: newWorkWhy, MergerTold: "hold@" + headTwo},
			catches: "a read made from another head than the record held taken for this move"},
		{name: "a commit of the reviewing agent resets", commits: &intake.HeadCommits{From: headOne, To: headTwo, Sessions: []string{"ses-reviewer"}},
			reviewers: true, want: record.Approval{ResetWhy: newWorkWhy, MergerTold: "hold@" + headTwo},
			catches: "a reviewer's own merge of main read as no new work (the plan's \"merge or not\")"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := approvedAtItsMerge(t, key)
			if tc.reviewers {
				seedClaimSession(t, r.pool, "reviewer-208", "ses-reviewer")
				project, err := claim.ProjectToken("LEGION")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := r.pool.Exec(context.Background(), `insert into claim_sessions (project, kind, name, claim)
					values ($1, 'session', 'ses-reviewer', 'reviewer-208')`, project); err != nil {
					t.Fatalf("hold ses-reviewer for the reviewer's claim of %s: %v", key, err)
				}
			}
			r.at(time.Hour)
			if result := r.apply("synchronize", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Before: headOne, HeadSHA: headTwo,
				Base: "main", UpdatedAt: r.engine.Now(), Commits: tc.commits}); result.Refusal != nil {
				t.Fatalf("the synchronize was refused: %+v", result.Refusal)
			}
			pr := recordedPR(t, r.pool, key)
			if pr.HeadSHA != headTwo {
				t.Fatalf("the pull request after the synchronize stands at %s, want %s", pr.HeadSHA, headTwo)
			}
			if pr.Approval == nil || *pr.Approval != tc.want {
				t.Fatalf("the approval after the synchronize = %+v, want %+v\nthis case catches: %s", pr.Approval, tc.want, tc.catches)
			}
		})
	}
}

// A close that moves the head hands the workflow core that move, classified from the read of its
// commits as a synchronize's is (INFRA-3570 spec v117, R13), so no move escapes the approval's
// resets and a later reopen is compared from the head the core last saw: new work at the close
// sets the approval to no; a merge of main keeps it, and a reopen at the same head is no move; a
// reopen at a further head is classified from the close's head, a merge of main keeping yes and new
// work resetting it.
func TestACloseThatMovesTheHeadHandsTheCoreTheMove(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name          string
		closeCommits  *intake.HeadCommits
		reopenHead    string
		reopenCommits *intake.HeadCommits
		afterClose    bool
		afterReopen   bool
		catches       string
	}{
		{name: "new work at the close resets", closeCommits: &intake.HeadCommits{From: headOne, To: headTwo, NewWork: true},
			reopenHead: headTwo, afterClose: false, afterReopen: false,
			catches: "a close that moves the head and tells the core nothing, so the reopen at that head finds no move and new work keeps yes"},
		{name: "a merge of main at the close keeps yes", closeCommits: &intake.HeadCommits{From: headOne, To: headTwo},
			reopenHead: headTwo, afterClose: true, afterReopen: true,
			catches: "a close's merge of main read as new work"},
		{name: "a reopen at a further head is classified from the close's head",
			closeCommits: &intake.HeadCommits{From: headOne, To: headTwo},
			reopenHead:   headThree, reopenCommits: &intake.HeadCommits{From: headTwo, To: headThree, NewWork: true},
			afterClose: true, afterReopen: false,
			catches: "a reopen compared from a head the core never saw, or a reopen's new work read as none"},
		{name: "a reopen's merge of main keeps yes",
			closeCommits: &intake.HeadCommits{From: headOne, To: headTwo},
			reopenHead:   headThree, reopenCommits: &intake.HeadCommits{From: headTwo, To: headThree},
			afterClose: true, afterReopen: true,
			catches: "every reopen at a moved head read as new work, against the owner's rule on merges of main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := approvedAtItsMerge(t, key)
			r.at(time.Hour)
			if result := r.apply("close", intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42, HeadSHA: headTwo, UpdatedAt: r.engine.Now(),
				ClosedAt: r.engine.Now(), Commits: tc.closeCommits}); result.Refusal != nil {
				t.Fatalf("the close was refused: %+v", result.Refusal)
			}
			if got := recordedPR(t, r.pool, key).Approval; got == nil || got.Yes != tc.afterClose {
				t.Fatalf("the approval after the close at %s = %+v, want yes %t\nthis case catches: %s", headTwo, got, tc.afterClose, tc.catches)
			}
			r.at(2 * time.Hour)
			if result := r.apply("reopen", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: claim.IssueBranch(key), HeadSHA: tc.reopenHead,
				Base: "main", UpdatedAt: r.engine.Now(), Reopened: true, Commits: tc.reopenCommits}); result.Refusal != nil {
				t.Fatalf("the reopen was refused: %+v", result.Refusal)
			}
			if got := recordedPR(t, r.pool, key).Approval; got == nil || got.Yes != tc.afterReopen {
				t.Fatalf("the approval after the reopen at %s = %+v, want yes %t\nthis case catches: %s", tc.reopenHead, got, tc.afterReopen, tc.catches)
			}
		})
	}
}

// approvedAtItsMerge is key, a root whose plan is `implementer reviewer`, walked to its review and
// approved there through the workflow core (approvesReviewOf), so it stands at its merge with the
// approval of its own pull request #42 reading yes at headOne.
func approvedAtItsMerge(t *testing.T, key string) *retroRig {
	t.Helper()
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, key, 1, "implementer", "reviewer")
	firstStep(t, r.pool, r.engine, key)
	r.walkTo(t, key, phase.Reviewing)
	approvesReviewOf(t, r.pool, r.engine, key)
	issueStandsIn(t, r.pool, key, phase.Merging)
	if got := recordedPR(t, r.pool, key).Approval; got == nil || !got.Yes {
		t.Fatalf("the approval before the synchronize = %+v, want yes", got)
	}
	return r
}

// A dismissal of a review of the task's own pull request at its merge resets the approval
// (INFRA-3570 spec v117, R13: "a dismissal"), whichever review it dismissed: the approval reads no
// with the dismissal's reason, the merger holds, and the reviewer's step runs again in place, the task
// kept at its merge.
func TestADismissalAtTheMergeResetsTheApprovalAndRunsTheReviewerAgain(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := approvedAtItsMerge(t, key)
	before := taskOf(t, r.pool, r.engine, key)
	r.at(time.Hour)
	if result := r.apply("dismissal", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 999, State: "dismissed",
		Author: "a-person", SubmittedAt: r.engine.Now()}); result.Refusal != nil {
		t.Fatalf("the dismissal was refused: %+v", result.Refusal)
	}
	want := record.Approval{ResetWhy: "a review was dismissed", MergerTold: "hold@" + headOne}
	if got := recordedPR(t, r.pool, key).Approval; got == nil || *got != want {
		t.Fatalf("the approval after the dismissal = %+v, want %+v", got, want)
	}
	task := taskOf(t, r.pool, r.engine, key)
	if task.Place != before.Place || len(task.Reruns) != 1 {
		t.Fatalf("task a after the dismissal is at %+v with reruns %v, want it at its merge %+v with the reviewer's rerun owed", task.Place,
			task.Reruns, before.Place)
	}
	if run := reviewerRunAt(t, r, key, task.Reruns[0]); run != "open" {
		t.Fatalf("the reviewer's run at its own place after the dismissal is %q, want open", run)
	}
}

// An edit of the base of the task's own pull request at its merge is recorded and resets nothing
// (INFRA-3570 spec v117, R13: "A change of the base branch resets nothing"): the record takes the
// new base, the approval stays yes with the merger's mark as it was, and the task stays at its merge
// with no rerun owed. An edit older than the newest lifecycle event changes nothing.
func TestABaseEditAtTheMergeIsRecordedAndResetsNothing(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := approvedAtItsMerge(t, key)
	before, approval := taskOf(t, r.pool, r.engine, key), *recordedPR(t, r.pool, key).Approval
	// The newest lifecycle event applied is GitHub's clock of now; the late edit is a minute older.
	clock := r.engine.Now()
	if _, err := r.pool.Exec(context.Background(), "update pull_requests set head_updated_at = $1 where number = 42", clock); err != nil {
		t.Fatalf("record the lifecycle clock of #42: %v", err)
	}
	stale := clock.Add(-time.Minute)
	if result := r.apply("late-edit", intake.PullRequestBaseEdited{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Base: "older",
		UpdatedAt: stale}); result.Refusal != nil {
		t.Fatalf("the late edit was refused: %+v", result.Refusal)
	}
	if base := recordedPR(t, r.pool, key).Base; base == "older" {
		t.Fatalf("the edit older than the newest lifecycle event moved the base to %q", base)
	}
	r.at(time.Hour)
	if result := r.apply("edit", intake.PullRequestBaseEdited{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, Base: "release",
		UpdatedAt: r.engine.Now()}); result.Refusal != nil {
		t.Fatalf("the edit was refused: %+v", result.Refusal)
	}
	pr := recordedPR(t, r.pool, key)
	if pr.Base != "release" {
		t.Fatalf("the pull request after the edit stands on %q, want release", pr.Base)
	}
	if pr.Approval == nil || *pr.Approval != approval {
		t.Fatalf("the approval after the base edit = %+v, want it as it was, %+v", pr.Approval, approval)
	}
	if task := taskOf(t, r.pool, r.engine, key); task.Place != before.Place || len(task.Reruns) != 0 {
		t.Fatalf("task a after the base edit is at %+v with reruns %v, want it at its merge %+v with none", task.Place, task.Reruns, before.Place)
	}
}

// A reset of the approval at the merge runs end to end (INFRA-3570 spec v117, R13 and R24; LEGION
// 2026-12-17 23:31Z, points 1-3; CHECK's runner contract of 2026-12-19 04:15Z): a new commit that is
// no merge of main sets the approval to no and the merger holds; the reviewer's step runs again in
// place, a start at its own place with the task kept at its merge, running and waiting for nothing;
// the reviewer's completion at the new head and a person's approval of that head are taken at the
// rerun's place, the rerun passes, the approval reads yes, and the merger is told to merge the new
// head, the task still at its merge.
func TestAResetAtTheMergeRunsTheReviewerAgainInPlaceAndMergesOnItsPass(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := approvedAtItsMerge(t, key)
	before := taskOf(t, r.pool, r.engine, key)

	r.at(time.Hour)
	if result := r.apply("synchronize", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Before: headOne, HeadSHA: headTwo,
		Base: "main", UpdatedAt: r.engine.Now(), Commits: &intake.HeadCommits{NewWork: true}}); result.Refusal != nil {
		t.Fatalf("the synchronize was refused: %+v", result.Refusal)
	}
	issueStandsIn(t, r.pool, key, phase.Merging)
	reset := taskOf(t, r.pool, r.engine, key)
	if reset.Place != before.Place || reset.State != record.TaskRunning || reset.StepWait != record.StepWaitNone || len(reset.Reruns) != 1 {
		t.Fatalf("task a after the reset is at %+v, %s, waiting %q, reruns %v; want it running at its merge %+v, waiting for nothing, one rerun owed",
			reset.Place, reset.State, reset.StepWait, reset.Reruns, before.Place)
	}
	if run := reviewerRunAt(t, r, key, reset.Reruns[0]); run != "open" {
		t.Fatalf("the reviewer's run at its own place %d after the reset is %q, want open: the stale review step runs again in place, "+
			"and its run is not ended while the task waits at its merge", reset.Reruns[0], run)
	}
	if got := startsIn(t, r.pool, key, claim.RoleReviewer, phase.Reviewing); len(got) == 0 || !strings.Contains(got[len(got)-1].Task, "Task a waits at its merge") {
		t.Fatalf("the reviewer's newest start after the reset = %+v, want one told the task waits at its merge and its step runs again", got)
	}
	if got := recordedPR(t, r.pool, key).Approval; got == nil || got.Yes || got.MergerTold != "hold@"+headTwo {
		t.Fatalf("the approval after the reset = %+v, want no and the merger told to hold at %s", got, headTwo)
	}

	r.at(2 * time.Hour)
	// The reviewer completes its rerun at the new head through the completion route, at its own
	// place while the task stands at its merge (CHECK's runner contract: report's rerun case takes it
	// at its own place), then a person approves that head.
	complete(t, r.pool, r.engine, "rerun-review", intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleReviewer,
		Claim: wakeTokenOf(t, key, claim.RoleReviewer), Summary: "reviewed again", Commit: headTwo, HandoffRecord: "review-2", HandoffVersion: 1})
	if task := taskOf(t, r.pool, r.engine, key); task.Place != before.Place || len(task.Reruns) != 1 {
		t.Fatalf("task a after the rerun's completion is at %+v with reruns %v; want it at its merge %+v, the rerun owed until its round decides",
			task.Place, task.Reruns, before.Place)
	}
	if row := roleRowOf(t, r.pool, r.engine, key, claim.RoleReviewer); row.HandoffCommit != headTwo || row.HandoffRecord != "review-2" {
		t.Fatalf("the reviewer's row after the rerun's completion = commit %q record %q, want the completion at %s taken", row.HandoffCommit,
			row.HandoffRecord, headTwo)
	}
	approvesReviewOf(t, r.pool, r.engine, key)
	issueStandsIn(t, r.pool, key, phase.Merging)
	passed := taskOf(t, r.pool, r.engine, key)
	if passed.Place != before.Place || passed.State != record.TaskRunning || len(passed.Reruns) != 0 {
		t.Fatalf("task a after the rerun's pass is at %+v, %s, reruns %v; want it running at its merge %+v with no rerun owed",
			passed.Place, passed.State, passed.Reruns, before.Place)
	}
	if got := recordedPR(t, r.pool, key).Approval; got == nil || !got.Yes || got.MergerTold != "merge@"+headTwo {
		t.Fatalf("the approval after the rerun's pass = %+v, want yes and the merger told to merge %s", got, headTwo)
	}
}

// reviewerRunAt is the run state ("open", "ended") of the newest reviewer run of key's task a at
// place on the record's step starts, "" for none.
func reviewerRunAt(t *testing.T, r *retroRig, key string, place int64) string {
	t.Helper()
	var run string
	err := r.pool.QueryRow(context.Background(), `select run from step_starts where issue = $1 and role = 'reviewer' and task = 'a' and place = $2
		order by entry desc limit 1`, key, place).Scan(&run)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the reviewer's run of %s at place %d: %v", key, place, err)
	}
	return run
}

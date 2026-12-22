package workflow

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// newWorkWhy is the core's reason for discarding an approval after a non-forward head move.
const newWorkWhy = "the head changed without a forward merge of main"

// The first event that moves the recorded head must carry the classification. A later event
// finds the new head already recorded and cannot reset the approval for that move.
func TestASynchronizeHandsTheCoreWhetherItsCommitsAreNewWork(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name    string
		commits *intake.HeadCommits
		want    record.Approval
		catches string
	}{
		{name: "a merge of main keeps yes", commits: &intake.HeadCommits{From: headOne, To: headTwo},
			want:    record.Approval{Yes: true, Head: headOne, MergerTold: "merge@" + headTwo},
			catches: "a synchronize that resets on every new head, or tells the merger nothing of the new head"},
		{name: "a new commit resets", commits: &intake.HeadCommits{From: headOne, To: headTwo, NewWork: true},
			want:    record.Approval{ResetWhy: newWorkWhy, MergerTold: "hold@" + headTwo},
			catches: "a synchronize that hands the core no NewWork, so new work keeps the approval"},
		{name: "commits nobody read reset", commits: nil,
			want:    record.Approval{ResetWhy: newWorkWhy, MergerTold: "hold@" + headTwo},
			catches: "an unread move read as a merge of main, which would let the merger merge unreviewed work"},
		{name: "a read from another head resets", commits: &intake.HeadCommits{From: headEarlier, To: headTwo},
			want:    record.Approval{ResetWhy: newWorkWhy, MergerTold: "hold@" + headTwo},
			catches: "a read made from another head than the record held taken for this move"},
		{name: "a read to another head resets", commits: &intake.HeadCommits{From: headOne, To: headEarlier},
			want:    record.Approval{ResetWhy: newWorkWhy, MergerTold: "hold@" + headTwo},
			catches: "a read of another destination used for this move"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := approvedAtItsMerge(t, key)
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

func TestAMergeThatFirstShowsNewWorkWaitsAtItsSavedRerun(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, source := range []string{"webhook", "startup link read"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			r := approvedAtItsMerge(t, key)
			r.at(time.Hour)
			var fact intake.Fact = intake.PullRequestMerged{
				Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headTwo, MergeSHA: "merge-2", MergedAt: r.engine.Now(),
			}
			if source == "startup link read" {
				own := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 42}
				read := linkRead(key, own.Repo, own.Number, record.PullRequestMerged, claim.IssueBranch(key))
				read.HeadSHA, read.MergeSHA, read.MergedAt = headTwo, "merge-2", r.engine.Now()
				seq := issueRecord(t, r.pool, key).LastDispatchSeq
				fact = intake.DaemonBooted{Boot: 1, Links: &intake.BootLinks{
					Issues: map[string]intake.IssueLinks{key: {Seq: seq, Links: []intake.PullRequestLink{own}}},
					Reads:  []intake.PullRequestLinkReadDone{read},
				}}
			}
			mustSpend(t, "the merge at a head the daemon had not yet seen", r.apply("merge-new-head", fact))
			got := recordedPR(t, r.pool, key)
			if got.State != record.PullRequestMerged || got.HeadSHA != headTwo || got.Approval == nil || got.Approval.Yes {
				t.Fatalf("the recorded merge = %+v, want a merge at %s without approval", got, headTwo)
			}
			issueStandsIn(t, r.pool, key, phase.Merging)
			task := taskOf(t, r.pool, r.engine, key)
			if len(task.Reruns) != 1 || reviewerRunAt(t, r, key, task.Reruns[0]) != "open" {
				t.Fatalf("the task's reruns = %v, want one open reviewer rerun on the recorded merge", task.Reruns)
			}

			mergerStarts := len(startsIn(t, r.pool, key, claim.RoleMerger, phase.Merging))
			r.at(2 * time.Hour)
			report := reviewCompletion(t, r.pool, key, headTwo, "pass")
			report.HandoffRecord = "review-2"
			mustTake(t, "the reviewer approves the merged head", complete(t, r.pool, r.engine, "rerun-review", report))
			if approval := recordedPR(t, r.pool, key).Approval; approval == nil || !approval.Yes || approval.Head != headTwo {
				t.Fatalf("approval of the merged head = %+v, want yes at %s", approval, headTwo)
			}
			issueStandsIn(t, r.pool, key, phase.Verifying)
			after := taskOf(t, r.pool, r.engine, key)
			if after.Place != task.Place || len(after.Reruns) != 0 {
				t.Fatalf("after the last rerun: task at %v with reruns %v; want it to take its merge at %v with no rerun left", after.Place, after.Reruns, task.Place)
			}
			if got := len(startsIn(t, r.pool, key, claim.RoleMerger, phase.Merging)); got != mergerStarts {
				t.Fatalf("taking the recorded merge changed merger starts from %d to %d", mergerStarts, got)
			}
		})
	}
}

func TestADraftOnlySynchronizeReachesTheCoreAsARoundObservation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, head, cause string
	}{
		{name: "draft at the recorded head", head: reviewLinkedHead, cause: coreworkflow.CauseDraft},
		{name: "draft and head move together", head: reviewLinkedHeadNext, cause: byPush},
		{name: "a person's draft at the recorded head", head: reviewLinkedHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, apply, root := reviewingWithLink(t)
			link, branch := deployLink, claim.IssueBranch(root.Key)
			if tc.cause == "" {
				link = intake.PullRequestLink{Repo: deployLink.Repo, Number: 7001}
				branch = "fix/person"
				mustSpend(t, "the person's link", apply("person-link", linkEvent(t, pool, root.Key, "", 3, deployLink, link)))
				read := linkRead(root.Key, link.Repo, link.Number, record.PullRequestOpen, branch)
				read.HeadSHA = tc.head
				mustSpend(t, "read the person's pull request", apply("person-read", read))
			}
			door := &reviewingMergeDoor{CoreEvents: engine.coreEvents, store: engine.store}
			engine.coreEvents = door
			var fact intake.Fact = intake.PullRequestSynchronized{Repo: link.Repo, Number: link.Number, Branch: branch,
				HeadSHA: tc.head, Draft: new(true), UpdatedAt: linkedAt.Add(time.Minute)}
			if tc.cause == "" {
				fact = intake.PullRequestDraft{Repo: link.Repo, Number: link.Number,
					HeadSHA: tc.head, Draft: true, UpdatedAt: linkedAt.Add(time.Minute)}
			}
			mustSpend(t, "record the draft flag", apply("draft", fact))
			if tc.cause == "" {
				if len(door.observations) != 0 {
					t.Fatalf("the person's draft reached the round: %+v", door.observations)
				}
			} else if len(door.observations) != 1 || door.observations[0].issue != root.Key || door.observations[0].cause != tc.cause {
				t.Fatalf("core observations = %+v, want one for %s with cause %q", door.observations, root.Key, tc.cause)
			}
			if pr := storedPullRequest(t, pool, link.Repo, link.Number); pr == nil || !pr.Draft || pr.HeadSHA != tc.head {
				t.Fatalf("recorded pull request = %+v, want draft at %s", pr, tc.head)
			}
		})
	}
}

// A later reopen must compare from the head the close left, not the earlier open head.
func TestACloseThatMovesTheHeadHandsTheCoreTheMove(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name          string
		closeCommits  *intake.HeadCommits
		priorClose    bool
		reopenHead    string
		reopenCommits *intake.HeadCommits
		afterClose    bool
		afterReopen   bool
		catches       string
	}{
		{name: "new work at the close resets", closeCommits: &intake.HeadCommits{From: headOne, To: headTwo, NewWork: true},
			reopenHead: headTwo, afterClose: false, afterReopen: false,
			catches: "a close that moves the head and tells the core nothing, so the reopen at that head finds no move and new work keeps yes"},
		{name: "a repeated close at a different head reports the move",
			priorClose: true, closeCommits: &intake.HeadCommits{From: headOne, To: headTwo, NewWork: true},
			reopenHead: headTwo, afterClose: false, afterReopen: false,
			catches: "a repeated close records a changed head without resetting the approval for that move"},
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
			if tc.priorClose {
				if result := r.apply("first-close", intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne,
					UpdatedAt: r.engine.Now(), ClosedAt: r.engine.Now()}); result.Refusal != nil {
					t.Fatalf("the first close was refused: %+v", result.Refusal)
				}
				if got := recordedPR(t, r.pool, key).Approval; got == nil || !got.Yes {
					t.Fatalf("the approval after the first, same-head close = %+v, want yes", got)
				}
			}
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
// approved there through the workflow core, so the approval is bound to headOne.
func approvedAtItsMerge(t *testing.T, key string) *retroRig {
	t.Helper()
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, key, 1, "implementer", "reviewer")
	firstStep(t, r.pool, r.engine, key)
	r.walkTo(t, key, phase.Reviewing)
	approvesReviewOf(t, r.pool, r.engine, key)
	issueStandsIn(t, r.pool, key, phase.Merging)
	if got := recordedPR(t, r.pool, key).Approval; got == nil || !got.Yes || got.Head != headOne {
		t.Fatalf("the approval before the synchronize = %+v, want yes at %s", got, headOne)
	}
	return r
}

func TestAReviewAtTheMergeWithoutARoundChangesNothing(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, state := range []string{"approved", "dismissed", "changes_requested", "commented"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			r := approvedAtItsMerge(t, key)
			before := taskOf(t, r.pool, r.engine, key)
			pullBefore := recordedPR(t, r.pool, key)
			decisionBefore := reviewerDecision(t, r.pool)
			starts := len(startsIn(t, r.pool, key, claim.RoleReviewer, phase.Reviewing))
			runBefore := entryOf(t, r.pool, key, claim.RoleReviewer)
			r.at(time.Hour)
			if result := r.apply("review", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 999, State: state,
				CommitID: headOne, HeadSHA: headOne, Author: "a-person", AuthorCanWrite: true, SubmittedAt: r.engine.Now()}); result.Refusal != nil {
				t.Fatalf("the review was refused: %+v", result.Refusal)
			}
			pullAfter := recordedPR(t, r.pool, key)
			if pullAfter.Approval == nil || *pullAfter.Approval != *pullBefore.Approval ||
				pullAfter.ReviewSeen != pullBefore.ReviewSeen || !reflect.DeepEqual(reviewerDecision(t, r.pool), decisionBefore) {
				t.Fatalf("%s changed the approval, review order or standing decision outside a review round", state)
			}
			task := taskOf(t, r.pool, r.engine, key)
			if task.Place != before.Place || len(task.Reruns) != 0 {
				t.Fatalf("task a after %s is at %+v with reruns %v, want it at its merge %+v with no rerun owed", state,
					task.Place, task.Reruns, before.Place)
			}
			if got := len(startsIn(t, r.pool, key, claim.RoleReviewer, phase.Reviewing)); got != starts {
				t.Fatalf("%s left %d reviewer starts, want %d", state, got, starts)
			}
			if got := entryOf(t, r.pool, key, claim.RoleReviewer); got.Ref != runBefore.Ref || got.Mark != runBefore.Mark {
				t.Fatalf("%s changed the reviewer's run from %+v to %+v", state, runBefore, got)
			}
		})
	}
}

// The base is a merge target, not a new revision of the work. A late edit must not overwrite it.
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

func TestAResetAtTheMergeRunsTheReviewerAgainInPlaceAndMergesOnItsPass(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := approvedAtItsMerge(t, key)
	before := taskOf(t, r.pool, r.engine, key)

	r.at(time.Hour)
	if result := r.apply("synchronize", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Before: headOne, HeadSHA: headTwo,
		Base: "main", UpdatedAt: r.engine.Now(), Commits: &intake.HeadCommits{From: headOne, To: headTwo, NewWork: true}}); result.Refusal != nil {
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
	mustTake(t, "merge state of the new head", r.apply("read-new-head", intake.PullRequestMergeability{Repo: "sjawhar/legion",
		Number: 42, HeadSHA: headTwo, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}))
	report := reviewCompletion(t, r.pool, key, headTwo, "pass")
	report.HandoffRecord = "review-2"
	mustTake(t, "reviewer's rerun", complete(t, r.pool, r.engine, "rerun-review", report))
	if row := roleRowOf(t, r.pool, r.engine, key, claim.RoleReviewer); row.HandoffCommit != headTwo || row.HandoffRecord != "review-2" {
		t.Fatalf("the reviewer's row after the rerun's completion = commit %q record %q, want the completion at %s taken", row.HandoffCommit,
			row.HandoffRecord, headTwo)
	}
	issueStandsIn(t, r.pool, key, phase.Merging)
	passed := taskOf(t, r.pool, r.engine, key)
	if passed.Place != before.Place || passed.State != record.TaskRunning || len(passed.Reruns) != 0 {
		t.Fatalf("task a after the rerun's pass is at %+v, %s, reruns %v; want it running at its merge %+v with no rerun owed",
			passed.Place, passed.State, passed.Reruns, before.Place)
	}
	if got := recordedPR(t, r.pool, key).Approval; got == nil || !got.Yes || got.Head != headTwo || got.MergerTold != "merge@"+headTwo {
		t.Fatalf("the approval after the rerun's pass = %+v, want yes at %s and the merger told to merge it", got, headTwo)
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

// reviewerRunsAt is how many runs of the reviewer of key's task a at place the record's step starts
// hold that a start raised an entry for (entry > 0), ended or open: a run the boot opened for a step
// no start counted raises none.
func reviewerRunsAt(t *testing.T, r *retroRig, key string, place int64) int {
	t.Helper()
	var runs int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from step_starts where issue = $1 and kind = 'step' and role = 'reviewer'
		and task = 'a' and place = $2 and entry > 0`, key, place).Scan(&runs); err != nil {
		t.Fatalf("count the reviewer's runs of %s at place %d: %v", key, place, err)
	}
	return runs
}

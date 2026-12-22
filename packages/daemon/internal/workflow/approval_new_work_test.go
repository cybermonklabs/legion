package workflow

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The core's reasons for discarding an approval after a head move (its readHead): Dispatch answered
// that a commit that is no merge of main leads from the approved head to the new one (newWorkWhy),
// or no read of Dispatch can carry an approval to the new head, since none reads yes, or the pull
// request merged at a head no answer carried it to (unreadMoveWhy).
const (
	newWorkWhy    = "the head changed without a forward merge of main"
	unreadMoveWhy = "the head changed, and no read of Dispatch carried an approval to it"
)

// Whether a move of the approved head keeps the approval is Dispatch's answer alone: the carry read
// that #11239's passes wait for (INFRA-3570, one decider for the fact). The move holds the merger and
// asks the read. Then Dispatch's answer either carries the approval to the new head, and only then is
// the merger told to merge it, or it resets the approval, and the stale steps run again at the merge.
// The second case is the repeat merge of main that edits the task: a two-parent commit whose other
// parent, main, the approved head already holds. A compare of commit parents reads it as a merge of
// main, and Dispatch answers that it is not one (TestDispatchRejectsARepeatMergeOfMainThatEditsTheTask
// builds that commit and asks the real Dispatch).
func TestAMovedHeadKeepsItsApprovalOnlyOnDispatchsCarry(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name    string
		carries bool
		want    record.Approval
		reruns  int
		catches string
	}{
		{name: "a merge of main Dispatch carries keeps yes and then merges", carries: true,
			want:    record.Approval{Yes: true, Head: headOne, MergerTold: "merge@" + headTwo},
			catches: "a carried merge of main read as new work, or a merger left to hold after Dispatch carried the approval"},
		{name: "a repeat merge of main that edits the task resets on Dispatch's refusal", carries: false,
			want: record.Approval{ResetWhy: newWorkWhy, MergerTold: "hold@" + headTwo}, reruns: 1,
			catches: "an approval kept, or a merger told to merge, at a head Dispatch refused to carry the approval to"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := approvedAtItsMerge(t, key)
			r.at(time.Hour)
			if result := r.apply("synchronize", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Before: headOne, HeadSHA: headTwo,
				Base: "main", UpdatedAt: r.engine.Now()}); result.Refusal != nil {
				t.Fatalf("the synchronize was refused: %+v", result.Refusal)
			}
			pr := recordedPR(t, r.pool, key)
			if pr.HeadSHA != headTwo {
				t.Fatalf("the pull request after the synchronize stands at %s, want %s", pr.HeadSHA, headTwo)
			}
			waiting := record.Approval{Yes: true, Head: headOne, MergerTold: "hold@" + headTwo}
			if pr.Approval == nil || *pr.Approval != waiting {
				t.Fatalf("the approval before Dispatch answers = %+v, want %+v: the merger holds until Dispatch answers whether only merges of main lead from %s to %s",
					pr.Approval, waiting, headOne, headTwo)
			}
			if read := pr.ForwardRead; read == nil || !read.Carry || read.From != headOne || read.Head != headTwo || read.Answer != nil {
				t.Fatalf("the synchronize left the forward read %+v, want Dispatch asked whether only merges of main lead from %s to %s", read, headOne, headTwo)
			}
			if task := taskOf(t, r.pool, r.engine, key); len(task.Reruns) != 0 {
				t.Fatalf("task a owes reruns %v before Dispatch answers, want none", task.Reruns)
			}

			r.at(2 * time.Hour)
			answerCarry(t, r.pool, r.engine, key, tc.carries)
			if got := recordedPR(t, r.pool, key).Approval; got == nil || *got != tc.want {
				t.Fatalf("the approval after Dispatch answered carries=%t = %+v, want %+v\nthis case catches: %s", tc.carries, got, tc.want, tc.catches)
			}
			if task := taskOf(t, r.pool, r.engine, key); len(task.Reruns) != tc.reruns {
				t.Fatalf("task a after Dispatch answered carries=%t owes reruns %v, want %d", tc.carries, task.Reruns, tc.reruns)
			}
		})
	}
}

// answerCarry delivers Dispatch's answer to the carry read that the core asked of key's own pull
// request after its head moved from the approved head (the core's readHead, Engine.ReadForward).
// carries is Dispatch's base_merges_only: whether only merges of main lead from the read's head to
// the pull request's head. answerCarry returns the read it answered.
func answerCarry(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, carries bool) record.ForwardMergeRead {
	t.Helper()
	pr := recordedPR(t, pool, key)
	if pr.ForwardRead == nil || !pr.ForwardRead.Carry || pr.ForwardRead.Answer != nil || pr.ForwardRead.Head != pr.HeadSHA {
		t.Fatalf("%s's pull request at %s holds the forward read %+v, want a pending carry read of that head", key, pr.HeadSHA, pr.ForwardRead)
	}
	read := pr.ForwardRead.ForwardMergeRead
	answer := dispatch.ForwardMergeAnswer{Read: true, Base: "base-main", From: read.From, To: read.Head, BaseMergesOnly: &carries, ConflictMerges: []string{}}
	mustTake(t, "Dispatch's answer to the carry read of "+read.Head, applyFactsRaw(t, pool, engine)("carry-"+read.ID,
		intake.ForwardMergeComputed{Issue: key, Read: read, Answer: answer}))
	return read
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
			mustTake(t, "the reviewer reports on the merged head", complete(t, r.pool, r.engine, "rerun-review",
				intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleReviewer,
					Claim: wakeTokenOf(t, key, claim.RoleReviewer), Summary: "reviewed again",
					Commit: headTwo, HandoffRecord: "review-2", HandoffVersion: 1}))
			mustTake(t, "a writer approves the merged head", r.apply("rerun-approval", intake.PullRequestReview{
				Repo: got.Repo, Number: got.Number, ID: 300, State: "approved", CommitID: headTwo,
				Author: "maintainer", AuthorCanWrite: true, SubmittedAt: r.engine.Now(),
			}))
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, apply, root := reviewingWithLink(t)
			door := &reviewingMergeDoor{CoreEvents: engine.coreEvents, store: engine.store}
			engine.coreEvents = door
			mustSpend(t, "synchronize with draft flag", apply("synchronize-draft", intake.PullRequestSynchronized{
				Repo: deployLink.Repo, Number: deployLink.Number, Branch: "fix/deploy", HeadSHA: tc.head, Draft: new(true),
				UpdatedAt: linkedAt.Add(time.Minute),
			}))
			if len(door.observations) != 1 || door.observations[0].issue != root.Key || door.observations[0].cause != tc.cause {
				t.Fatalf("core observations = %+v, want one for %s with cause %q", door.observations, root.Key, tc.cause)
			}
			if pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); pr == nil || !pr.Draft || pr.HeadSHA != tc.head {
				t.Fatalf("recorded pull request = %+v, want draft at %s", pr, tc.head)
			}
		})
	}
}

// A close that moves the head decides nothing of the approval: a closed pull request is read no
// more, so the approval waits. The reopen asks Dispatch whether only merges of main lead from the
// approved head to the head the pull request reopens at, whichever head the close left, and the
// answer alone keeps the approval or resets it.
func TestAMoveAcrossACloseIsReadFromTheApprovedHeadAtTheReopen(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name       string
		priorClose bool
		reopenHead string
		carries    bool
		catches    string
	}{
		{name: "Dispatch's refusal at the close's head resets", reopenHead: headTwo,
			catches: "a close that moves the head and tells the core nothing, so the reopen at that head finds no move and new work keeps yes"},
		{name: "a repeated close at a different head, then Dispatch's refusal, resets", priorClose: true, reopenHead: headTwo,
			catches: "a repeated close records a changed head that no read of Dispatch then judges"},
		{name: "Dispatch's carry at the close's head keeps yes", reopenHead: headTwo, carries: true,
			catches: "a close's merge of main read as new work"},
		{name: "Dispatch's refusal at a further head resets", reopenHead: headThree,
			catches: "a reopen read from a head the approval never stood at, or Dispatch's refusal read as a carry"},
		{name: "Dispatch's carry at a further head keeps yes", reopenHead: headThree, carries: true,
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
				ClosedAt: r.engine.Now()}); result.Refusal != nil {
				t.Fatalf("the close was refused: %+v", result.Refusal)
			}
			if got := recordedPR(t, r.pool, key).Approval; got == nil || !got.Yes || got.Head != headOne {
				t.Fatalf("the approval after the close at %s = %+v, want yes at %s: a closed pull request is read no more, so its approval waits\nthis case catches: %s",
					headTwo, got, headOne, tc.catches)
			}
			r.at(2 * time.Hour)
			if result := r.apply("reopen", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: claim.IssueBranch(key), HeadSHA: tc.reopenHead,
				Base: "main", UpdatedAt: r.engine.Now(), Reopened: true}); result.Refusal != nil {
				t.Fatalf("the reopen was refused: %+v", result.Refusal)
			}
			if got := recordedPR(t, r.pool, key).Approval; got == nil || !got.Yes {
				t.Fatalf("the approval after the reopen at %s, before Dispatch answers = %+v, want yes\nthis case catches: %s", tc.reopenHead, got, tc.catches)
			}
			r.at(3 * time.Hour)
			if read := answerCarry(t, r.pool, r.engine, key, tc.carries); read.From != headOne || read.Head != tc.reopenHead {
				t.Fatalf("the reopen asked Dispatch of the move from %s to %s, want from the approved head %s to %s\nthis case catches: %s",
					read.From, read.Head, headOne, tc.reopenHead, tc.catches)
			}
			if got := recordedPR(t, r.pool, key).Approval; got == nil || got.Yes != tc.carries {
				t.Fatalf("the approval after Dispatch answered carries=%t = %+v, want yes %t\nthis case catches: %s", tc.carries, got, tc.carries, tc.catches)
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
	for _, state := range []string{"approved", "dismissed", "changes_requested"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			r := approvedAtItsMerge(t, key)
			before := taskOf(t, r.pool, r.engine, key)
			pullBefore := recordedPR(t, r.pool, key)
			decisionBefore := reviewerDecision(t, r.pool)
			starts := len(startsIn(t, r.pool, key, claim.RoleReviewer, phase.Reviewing))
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
		Base: "main", UpdatedAt: r.engine.Now()}); result.Refusal != nil {
		t.Fatalf("the synchronize was refused: %+v", result.Refusal)
	}
	answerCarry(t, r.pool, r.engine, key, false)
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
	// The reviewer reports at its own step while the task remains at the merge.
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

package workflow

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The end of a merge forward asked of the owner tells the owner's step that waited for it again
// where the pull request ends the ask and the issue stays at that step: its close unmerged, and
// its merge, which moves no issue that does not stand in merging. On `implementer:owner
// reviewer:owner` at step 2, with the ask open, the owner was told to end the step by no
// complete_step until the daemon tells it again (record.OwnersStepWaits). Each end drops the
// owner-step of step 2's run still queued and queues one in its place, whose task says that the
// merge forward ended without landing, the state the pull request is in, and the head the step
// goes on at, and the issue stands at step 2 as it stood. A merge at a head the merge forward's push
// moved the pull request to, whose synchronize the daemon never read, tells the step to go on at
// that head, the merged code, and names it as the landed head. So does that merge of an ask of the
// implementer's own claim, a fresh agent's, on `implementer reviewer:owner`, as that agent's
// landing tells the owner's step again (landsNow).
//
// The controls: the merge at a moved head told to go on at the head the ask waited at fails the
// two rows of that merge; landsNow reading the record's landing alone tells nothing at the merge of
// the fresh agent's ask, which fails the last row on the start's owner-step; an end by the merge
// that tells nothing (tellWaitingStepAgain answering at once for a merged pull request) leaves the
// owner-step of the step's start as the last one, which names no end of the ask.
func TestAMergeForwardThatEndsWithItsPullRequestTellsTheOwnersWaitingStepAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		end   intake.Fact
		state record.PullRequestState
		// at is the head the step is told to go on at, the head the ask waited at where "".
		at string
		// fresh says the ask is of the implementer's own claim, on `implementer reviewer:owner`,
		// and not the owner's.
		fresh bool
	}{
		{name: "closed unmerged", end: intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42}, state: record.PullRequestClosed},
		{name: "merged", end: intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge"}, state: record.PullRequestMerged},
		{name: "merged at the head the merge pushed", end: intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge", HeadSHA: "head-forward"},
			state: record.PullRequestMerged, at: "head-forward"},
		{name: "merged at the head a fresh implementer's merge pushed",
			end:   intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge", HeadSHA: "head-forward"},
			state: record.PullRequestMerged, at: "head-forward", fresh: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			steps := []string{"implementer:owner", "reviewer:owner"}
			if tc.fresh {
				steps[0] = "implementer"
			}
			pool, engine, issue := askedAtReview(t, phase.Reviewing, steps...)
			pr := recordedPR(t, pool, issue.Key)
			if owners := record.OwnersMergeForward(issue, &pr); !pr.MergeForwardOpen() || owners == tc.fresh {
				t.Fatalf("%s holds the ask %+v, the owner's: %t, want an open ask, the owner's: %t: this case proves nothing", issue.Key, pr.MergeForward, owners, !tc.fresh)
			}
			asked := *pr.MergeForward
			if before := stepTwosOwnerSteps(t, ownerSteps(t, pool, issue.Key)); len(before) != 1 || strings.Contains(before[0].Reason, "ended without landing") {
				t.Fatalf("the owner-steps of step 2 before the end = %+v, want the one its start queued: this case proves nothing", before)
			}

			applyRefusingNothing(t, pool, engine, tc.end)
			if after := recordedPR(t, pool, issue.Key); after.State != tc.state || after.MergeForward == nil {
				t.Fatalf("the end left the pull request %s with the ask %+v, want it %s with its ask kept: this case proves nothing", after.State, after.MergeForward, tc.state)
			}
			assertWalksAt(t, pool, engine, issue.Key, phase.Reviewing, stepPlace(2))
			told := stepTwosOwnerSteps(t, ownerSteps(t, pool, issue.Key))
			if len(told) != 1 {
				t.Fatalf("the owner-steps of step 2 after the end = %+v, want one: the one that tells the step again, in place of its start's", told)
			}
			again := told[0]
			if again.Role != claim.RoleReviewer || again.Phase != phase.Reviewing {
				t.Fatalf("the owner-step told again = %+v, want the reviewer's step at reviewing", again)
			}
			wants := []string{
				"the merge of " + asked.Base + " forward onto head " + asked.Head + " of pull request sjawhar/legion#42 ended without landing",
				"pull request #42 is " + string(tc.state),
				"it goes on now at head " + asked.Head,
			}
			if tc.at != "" {
				wants = []string{"it goes on now at head " + tc.at, "name head " + tc.at + " as the commit you read"}
			}
			for _, want := range wants {
				if !strings.Contains(again.Reason, want) {
					t.Fatalf("the owner-step told again reads %q, want it to hold %q", again.Reason, want)
				}
			}
		})
	}
}

// A merge forward asked of the owner that ends with the merge of its pull request at X, the head
// the merge's push moved it to, whose synchronize the daemon never read, tells the owner's step
// that waited to go on at X (landingOf), and the step's end is judged at X, as after a landing a
// synchronize read (waitedLanding, mergedForwardRefusal). After that merge:
//
//   - On `implementer:owner acceptance:owner`, the owner's sign_off naming X, on the contract that
//     added `commit`, is taken, and the acceptance's row records X as its reviewed commit and as
//     the commit of its report, not the implementer's commit, which the step's task named.
//   - There, the owner's sign_off naming no commit on that contract is refused 409
//     OWNER_COMMIT_REQUIRED, naming X, and records nothing.
//   - On `implementer:owner reviewer:owner`, the owner's complete_step naming the head the ask
//     waited at, which the merge replaced, is refused 409 HANDOFF_HEAD_MERGED_FORWARD, naming X,
//     and leaves the reviewer's row as it stood.
//
// No row ends the step by request_backward_move: the move of an issue whose pull request merged is
// refused BACKWARD_REFUSED in every phase (backward), before its commit is judged.
//
// The controls: waitedLanding reading the record's landing alone fails both sign_off rows, since
// the first then records the implementer's commit and the second is taken, recording it too; and
// mergedForwardRefusal reading the record's landing alone takes the complete_step, which fails its
// row.
func TestAnOwnersStepThatWaitedIsJudgedAtTheHeadItsPullRequestMergedAt(t *testing.T) {
	t.Parallel()
	owner := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
	// mergedAt is askedAtReview's issue, standing at step 2 in at, once its pull request merged at
	// commitX, a head other than the one the ask waited at, with no landing read; and that ask.
	mergedAt := func(t *testing.T, at phase.Phase, words ...string) (*pgxpool.Pool, *Engine, record.Issue, record.MergeForward) {
		t.Helper()
		pool, engine, issue := askedAtReview(t, at, words...)
		pr := recordedPR(t, pool, issue.Key)
		if !record.OwnersMergeForward(issue, &pr) || pr.HeadSHA == commitX {
			t.Fatalf("%s at %s holds the ask %+v, want an open ask of its owner off %s: this case proves nothing", issue.Key, pr.HeadSHA, pr.MergeForward, commitX)
		}
		asked := *pr.MergeForward
		applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge", HeadSHA: commitX})
		merged := recordedPR(t, pool, issue.Key)
		if merged.State != record.PullRequestMerged || merged.HeadSHA != commitX || merged.MergeForward == nil || merged.MergeForward.Head != asked.Head ||
			merged.MergeForward.Landed != "" {
			t.Fatalf("the merge left the pull request %s at %s with the ask %+v, want it merged at %s with the ask of %s and no landing: this case proves nothing",
				merged.State, merged.HeadSHA, merged.MergeForward, commitX, asked.Head)
		}
		assertWalksAt(t, pool, engine, issue.Key, at, stepPlace(2))
		return pool, engine, issue, asked
	}

	t.Run("the owner's sign_off naming the merged head records it", func(t *testing.T) {
		t.Parallel()
		pool, engine, issue, _ := mergedAt(t, phase.Accepting, "implementer:owner", "acceptance:owner")
		takenEnd(t, pool, engine, "the owner's sign_off naming the merged head", signOffWith(t, pool, engine, issue.Key, owner, commitX, true))
		if row := roleRowOf(t, pool, engine, issue.Key, claim.RoleAcceptance); row.ReviewedHead != commitX || row.HandoffCommit != commitX {
			t.Fatalf("the acceptance's row after the sign_off naming %s holds the reviewed commit %q and the commit %q, want %s for both, not the implementer's %s",
				commitX, row.ReviewedHead, row.HandoffCommit, commitX, stepHead)
		}
	})

	t.Run("the owner's sign_off naming no commit is refused OWNER_COMMIT_REQUIRED", func(t *testing.T) {
		t.Parallel()
		pool, engine, issue, _ := mergedAt(t, phase.Accepting, "implementer:owner", "acceptance:owner")
		result := applyFacts(t, pool, engine)("the owner's sign_off naming no commit", signOffWith(t, pool, engine, issue.Key, owner, "", true))
		refusedWith(t, result, "OWNER_COMMIT_REQUIRED", commitX)
		assertWalksAt(t, pool, engine, issue.Key, phase.Accepting, stepPlace(2))
		noCommitRecorded(t, pool, engine, issue.Key)
	})

	t.Run("the owner's complete_step naming the replaced head is refused HANDOFF_HEAD_MERGED_FORWARD", func(t *testing.T) {
		t.Parallel()
		pool, engine, issue, asked := mergedAt(t, phase.Reviewing, "implementer:owner", "reviewer:owner")
		before := roleRowOf(t, pool, engine, issue.Key, claim.RoleReviewer)
		report := ownersReview(t, pool, engine, issue.Key, "pass", 0)
		report.Commit = asked.Head
		result := applyFacts(t, pool, engine)("the owner's complete_step naming the replaced head", report)
		refusedWith(t, result, "HANDOFF_HEAD_MERGED_FORWARD", commitX)
		assertWalksAt(t, pool, engine, issue.Key, phase.Reviewing, stepPlace(2))
		if after := roleRowOf(t, pool, engine, issue.Key, claim.RoleReviewer); !reflect.DeepEqual(after, before) {
			t.Fatalf("the refused complete_step took the reviewer's row from %+v to %+v, want it as it stood", before, after)
		}
	})
}

// stepTwosOwnerSteps is the notices among told, an issue's owner-steps, that name a run of step 2
// of its task.
func stepTwosOwnerSteps(t *testing.T, told []record.Notice) []record.Notice {
	t.Helper()
	var of []record.Notice
	for _, notice := range told {
		if notice.OwnerStep != nil && notice.OwnerStep.Kind == record.PlaceStep && notice.OwnerStep.Place == 2 {
			of = append(of, notice)
		}
	}
	return of
}

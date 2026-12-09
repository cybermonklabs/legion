package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// asksThenLands asks LEGION-209's merge forward (mergeForward) and then lands it, with a
// synchronize that moves its pull request off head-43.
func asksThenLands(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	engine := returnEngine()
	askMergeForward(t, pool, engine, "LEGION-209")
	applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-209",
		Base: "main", HeadSHA: "head-forward", Before: "head-43", Sender: "legion-implementer[bot]"})
}

// The owner does a step of its own plan whatever the step's phases row names: its owner-step and
// its report are the owner's (record.OwnerClaim). A message to the worker of that step reaches the
// owner too, the claim the step's run works under (RoleWorker over the open runs, which the run's
// start names by the step's key), never the claim the row names, which need not be the owner's.
// LEGION-209, a child at the reviewer's step of `implementer reviewer:owner`, whose reviewer row
// names LEGION-208's architect (childStandsAt): the merge forward holds LEGION-209's own architect,
// and the landing tells it.
//
// The control: the same child whose reviewer row names its own architect, as a start writes it.
func TestAMessageToTheOwnersStepReachesTheOwnerWhateverItsRowNames(t *testing.T) {
	t.Parallel()
	childOwner := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleArchitect))
	above := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
	implementer := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleImplementer))
	for _, tc := range []struct {
		name string
		row  claim.Token
	}{
		{name: "the row names the architect above", row: above},
		{name: "control: the row names the owner", row: childOwner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := childStandsAt(t, phase.Reviewing, 2, nil, []string{"implementer", "reviewer:owner"}, []claim.Token{implementer, tc.row})
			asksThenLands(t, pool)
			var held, landed []claim.Token
			for _, message := range mergeForwardMessages(t, pool) {
				switch message.Step {
				case record.MergeForwardHold:
					held = append(held, message.Claim)
				case record.MergeForwardLanded:
					landed = append(landed, message.Claim)
				}
			}
			if len(held) != 1 || held[0] != childOwner || len(landed) != 1 || landed[0] != childOwner {
				t.Fatalf("the hold reached %v and the landed %v, want each to reach the owner %s alone", held, landed, childOwner)
			}
		})
	}
}

// The landing of a merge forward that lands at the owner's acceptance asks no review of anyone
// (cybermonklabs/legion#6192: a forward merge after the reviewer's approval needs none), and its
// messages reach the owner, the claim the acceptance step's run works under, whatever the reviewer's
// and acceptance's phases rows name: the rows can name another architect, which does not do the
// step. LEGION-209, a child at the owner's acceptance of `implementer reviewer:owner
// acceptance:owner`, whose reviewer and acceptance rows name LEGION-208's architect, with the merge
// forward asked of a separate implementer: the landing sends one plain landing, whose Covers is
// empty, to LEGION-209's own architect, the agent of the acceptance, which did not push the merge;
// and the owner's acceptance, told and waiting when the merge lands, is told again in exactly one
// owner-step naming the landed head (ownerMergeWritten). A
// landing in accepting that queues a review fails this test, and so does one that tells the waiting
// acceptance nothing.
//
// The control: the same child whose rows name its own architect, which gets the same messages. It
// shows the messages reach the owner where the rows name it, so the case above fails only where a
// message follows a row to the architect above.
func TestTheReviewOfAMergeThatLandsAtTheOwnersAcceptanceReachesTheOwnerWhateverItsRowNames(t *testing.T) {
	t.Parallel()
	childOwner := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleArchitect))
	above := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
	implementer := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleImplementer))
	for _, tc := range []struct {
		name string
		row  claim.Token
	}{
		{name: "the rows name the architect above", row: above},
		{name: "control: the rows name the owner", row: childOwner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := childStandsAt(t, phase.Accepting, 3, nil, []string{"implementer", "reviewer:owner", "acceptance:owner"},
				[]claim.Token{implementer, tc.row, tc.row})
			asksThenLands(t, pool)
			var landing []sent
			for _, message := range mergeForwardMessages(t, pool) {
				if message.Step == record.MergeForwardReview || message.Step == record.MergeForwardLanded {
					landing = append(landing, sent{step: message.Step, role: message.Role, claim: message.Claim, covers: message.Covers})
				}
			}
			want := []sent{{step: record.MergeForwardLanded, role: claim.RoleAcceptance, claim: childOwner}}
			if !reflect.DeepEqual(landing, want) {
				t.Fatalf("the landing sent %+v, want %+v", landing, want)
			}
			if landed := recordedPR(t, pool, "LEGION-209").MergeForward; landed == nil || landed.Landed != "head-forward" {
				t.Fatalf("the record holds the merge forward %+v, want it landed at head-forward", landed)
			}
			assertOwnerStepsAtLanding(t, pool, "LEGION-209", true)
		})
	}
}

package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// childAtConflictHead is LEGION-209 as childStandsAt leaves it at at step place of words, with the
// run of step 1 ended under implementer, its implementation step's agent, and its pull request #43
// open at conflictHead with no merge forward asked: the place where path A or path R begins.
func childAtConflictHead(t *testing.T, at phase.Phase, place int, words []string, rows []claim.Token, implementer claim.Token) *pgxpool.Pool {
	t.Helper()
	pool := childStandsAt(t, at, place, nil, words, rows)
	seedRun(t, pool, "LEGION-209", 4, "a", 1, implementer, false)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-209",
		Base: "main", HeadSHA: conflictHead, Failing: []string{}})
	return pool
}

// rowsName writes each of roles' phases rows of LEGION-209's task a to name token, keeping the rest
// of the row as the record holds it: the rows a step's start writes can name another architect,
// which does not do the step.
func rowsName(t *testing.T, pool *pgxpool.Pool, token claim.Token, roles ...claim.Role) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		rows, err := records.Phases(t.Context(), tx, "LEGION-209")
		if err != nil {
			return err
		}
		for _, row := range rows {
			for _, role := range roles {
				if row.Role == role && row.StepTask == "a" {
					row.Claim = token
					if err := records.PutPhase(t.Context(), tx, row); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

// The owner does a step of its own plan whatever the step's phases row names: its owner-step and
// its report are the owner's (record.OwnerClaim). A message to the worker of that step reaches the
// owner too, the claim the step's run works under (RoleWorker over the open runs, which the run's
// start names by the step's key), never the claim the row names, which need not be the owner's.
// LEGION-209, a child at the acceptance of `implementer acceptance:owner tester`, whose acceptance
// row names LEGION-208's architect (childStandsAt): GitHub's read of the conflicting head asks the
// fresh implementer (path A, conflictsAtTheStep), the merge forward holds LEGION-209's own
// architect, and the landing tells it.
//
// The control: the same child whose acceptance row names its own architect, as a start writes it.
func TestAMessageToTheOwnersStepReachesTheOwnerWhateverItsRowNames(t *testing.T) {
	t.Parallel()
	childOwner := subArchitect(t, "LEGION-209")
	above := architectOf(t)
	implementer := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleImplementer))
	tester := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleTester))
	for _, tc := range []struct {
		name string
		row  claim.Token
	}{
		{name: "the row names the architect above", row: above},
		{name: "control: the row names the owner", row: childOwner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := childAtConflictHead(t, phase.Accepting, 2, []string{"implementer", "acceptance:owner", "tester"},
				[]claim.Token{implementer, tc.row, tester}, implementer)
			engine := returnEngine()
			conflictsAtTheStep(t, pool, engine, "LEGION-209")
			landsForward(t, pool, engine, "LEGION-209")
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

// The landing of a merge forward at the owner's acceptance asks no review:
// a forward merge after the reviewer's approval needs none. Its messages reach the owner,
// the claim the acceptance step's run works under, whatever the reviewer's
// and acceptance's phases rows name: the rows can name another architect, which does not do the
// step. LEGION-209, a child of `implementer reviewer acceptance:owner`, walks path R: at the
// reviewer's step the reviewer reports at the conflicting head with no decision and GitHub's read
// then asks the separate implementer in reviewing (reviewedAtTheConflict), and the reviewer's
// approval moves the child into the owner's acceptance with the ask still owed
// (approvesTheConflictingHead). Its reviewer and acceptance rows then name LEGION-208's architect
// (rowsName), and the merge lands: the landing sends one plain landing, whose Covers is empty, to
// LEGION-209's own architect, the agent of the acceptance, which did not push the merge; and the
// owner's acceptance, told and waiting when the merge lands, is told again in exactly one
// owner-step naming the landed head (ownerMergeWritten). A landing in accepting that queues a review
// fails this test, and so does one that tells the waiting acceptance nothing.
//
// The control: the same child whose rows name its own architect, which gets the same messages. It
// shows the messages reach the owner where the rows name it, so the case above fails only where a
// message follows a row to the architect above.
func TestTheLandingOfAMergeAtTheOwnersAcceptanceReachesTheOwnerWhateverItsRowNames(t *testing.T) {
	t.Parallel()
	childOwner := subArchitect(t, "LEGION-209")
	above := architectOf(t)
	implementer := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleImplementer))
	reviewer := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleReviewer))
	for _, tc := range []struct {
		name string
		row  claim.Token
	}{
		{name: "the rows name the architect above", row: above},
		{name: "control: the rows name the owner", row: childOwner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := childAtConflictHead(t, phase.Reviewing, 2, []string{"implementer", "reviewer", "acceptance:owner"},
				[]claim.Token{implementer, reviewer, tc.row}, implementer)
			engine := returnEngine()
			reviewedAtTheConflict(t, pool, engine, "LEGION-209", 2)
			approvesTheConflictingHead(t, pool, engine, "LEGION-209", 2, phase.Accepting)
			rowsName(t, pool, tc.row, claim.RoleReviewer, claim.RoleAcceptance)
			before := len(mergeForwardMessages(t, pool))
			landsForward(t, pool, engine, "LEGION-209")
			var landing []sent
			for _, message := range mergeForwardMessages(t, pool)[before:] {
				if message.Step == record.MergeForwardReview || message.Step == record.MergeForwardLanded {
					landing = append(landing, sent{step: message.Step, role: message.Role, claim: message.Claim, covers: message.Covers})
				}
			}
			want := []sent{{step: record.MergeForwardLanded, role: claim.RoleAcceptance, claim: childOwner}}
			if !reflect.DeepEqual(landing, want) {
				t.Fatalf("the landing sent %+v, want %+v", landing, want)
			}
			assertOwnerStepsAtLanding(t, pool, "LEGION-209", forwardHead, true)
		})
	}
}

// Path R keeps the owner's ask owed at acceptance. Only that asked agent waits. An architect
// above it retains both direct acceptance acts, including the route's read-only sign-off judge.
func TestAnArchitectAboveMayAcceptOrReturnWhileTheOwnersMergeForwardIsOpen(t *testing.T) {
	t.Parallel()
	for _, signoff := range []bool{true, false} {
		name := "request_backward_move"
		if signoff {
			name = "sign_off"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-209"
			owner, above := subArchitect(t, key), architectOf(t)
			reviewer := claim.Token(treeRoleToken(t, key, claim.RoleReviewer))
			pool := childAtConflictHead(t, phase.Reviewing, 2,
				[]string{"implementer:owner", "reviewer", "acceptance:owner"},
				[]claim.Token{owner, reviewer, owner}, owner)
			engine := returnEngine()
			reviewedAtTheConflict(t, pool, engine, key, 2)
			approvesTheConflictingHead(t, pool, engine, key, 2, phase.Accepting)
			pr := recordedPR(t, pool, key)
			if !pr.MergeForwardOpen() || pr.MergeForward.Agent != owner || pr.MergeForward.Own ||
				pr.MergeForward.Phase != phase.Reviewing {
				t.Fatalf("Path R did not retain the owner's ask: %+v", pr)
			}
			run := stepRunOf(t, pool, key, 3)
			if signoff {
				fact := rootsSignOff(t, pool, engine, key)
				fact.Direct, fact.Commit = true, conflictHead
				if fact.By != above {
					t.Fatalf("ancestor fact names %s, want %s", fact.By, above)
				}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					refusal, _, err := engine.SignOffRefusal(t.Context(), tx, fact)
					if refusal != nil {
						t.Fatalf("ancestor sign-off preflight refused: %+v", refusal)
					}
					return err
				})
				mustTake(t, "ancestor's direct sign-off", applyFacts(t, pool, engine)("ancestor-signs", fact))
			} else {
				fact := rootsMoveBack(t, pool, engine, key, phase.Implementing, "The widget still lacks its empty state.")
				fact.Direct, fact.Commit, fact.ReturnTo = true, conflictHead, 1
				if fact.By != above {
					t.Fatalf("ancestor fact names %s, want %s", fact.By, above)
				}
				mustTake(t, "ancestor's direct return", applyFacts(t, pool, engine)("ancestor-returns", fact))
				assertWalksAt(t, pool, engine, key, phase.Implementing, stepPlace(1))
			}
			if got := stepRunOf(t, pool, key, 3); got.Ref != run.Ref || got.Mark != record.RunEnded {
				t.Fatalf("ancestor act did not end the acceptance's actual run: %+v", got)
			}
		})
	}
}

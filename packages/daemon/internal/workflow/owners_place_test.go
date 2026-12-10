package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnAcceptanceStartNamesTheAgentThatDoesIt(t *testing.T) {
	t.Parallel()
	for _, owner := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh acceptance", true: "owner acceptance"}[owner], func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Accepting)
			word, role := "acceptance", claim.RoleAcceptance
			if owner {
				word, role = "acceptance:owner", claim.RoleArchitect
			}
			seedStepsAt(t, pool, root.Key, root.Generation, 2, nil, "implementer", word)
			var got claim.Token
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				s, err := engine.standingScope(ctx, tx, *issue)
				if err != nil {
					return err
				}
				got, err = engine.startAgent(ctx, tx, s, phase.Accepting)
				return err
			})
			if want := treeRoleToken(t, root.Key, role); string(got) != want {
				t.Fatalf("acceptance start = %s, want %s", got, want)
			}
		})
	}
}

func TestASignOffEndsOnlyTheOwnersOwnAcceptance(t *testing.T) {
	t.Parallel()
	for _, owner := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh acceptance", true: "owner acceptance"}[owner], func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Accepting)
			word := "acceptance"
			if owner {
				word = "acceptance:owner"
			}
			seedStepsAt(t, pool, root.Key, root.Generation, 3, nil, "implementer", "reviewer", word)
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.markRunStarted(ctx, tx, root)
			})
			result := signsOff(t, pool, engine, root.Key)
			if owner {
				mustTake(t, "owner's own sign-off", result)
				assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
			} else {
				if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "SIGNOFF_NOT_THE_OWNERS" {
					t.Fatalf("fresh acceptance sign-off = %+v", result)
				}
				assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(3))
			}
		})
	}
}

func TestACatchUpNamesOnlyTheChildrenWhoseAcceptanceIsTheOwners(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := seedAdmittedTree(t, pool, 1)
	root.Phase = phase.Implementing
	seedIssue(t, pool, root)
	for key, word := range map[string]string{"LEGION-2": "acceptance", "LEGION-3": "acceptance:owner"} {
		parent := root.Key
		seedIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root.Key, Project: "LEGION", Title: "Child", Parent: &parent, Phase: phase.Accepting, Generation: 1, Status: "needs_review", Rank: "V"})
		seedStepsAt(t, pool, key, 1, 2, nil, "implementer", word)
	}
	reason := ownerCatchUpReason(t, pool, root.Key)
	if !strings.Contains(reason, "LEGION-3") || strings.Contains(reason, "LEGION-2") {
		t.Fatalf("catch-up asks owner to accept the wrong children: %s", reason)
	}
}

// The architect's catch-up names what is its own to do by the rule of the owner's place: an
// acceptance whose agent is the owner waits for its acceptance, and any other step of the key owner
// of its own issue's task, at any phase, is named with its step and the report that ends it
// (complete_step). An acceptance a fresh agent of acceptance does is named for neither: the owner is
// not told to sign off another agent's step. Neither is a step another agent does, though a later
// step of the task is the owner's.
//
// The control is the catch-up that reads the phase alone: it tells the owner to sign off the fresh
// agent's step, and names the owner's implementer step nowhere.
func TestACatchUpNamesTheOwnersOwnStepWhereverItStands(t *testing.T) {
	t.Parallel()
	const waiting, ownStep = "waiting for your acceptance, which no worker gives: ", "your own step "
	for _, tc := range []struct {
		name     string
		at       phase.Phase
		place    int
		words    []string
		awaiting bool
		ownStep  bool
	}{
		{"the fresh agent's acceptance", phase.Accepting, 3, []string{"implementer", "reviewer", "acceptance"}, false, false},
		{"the owner's acceptance", phase.Accepting, 3, []string{"implementer", "reviewer", "acceptance:owner"}, true, false},
		{"the owner's implementer step", phase.Implementing, 1, []string{"implementer:owner", "reviewer"}, false, true},
		{"another agent's implementer step", phase.Implementing, 1, []string{"implementer", "reviewer:owner"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := stepRoot(t, pool, tc.at)
			seedStepsAt(t, pool, root.Key, root.Generation, tc.place, nil, tc.words...)
			reason := ownerCatchUpReason(t, pool, root.Key)
			if awaits := strings.Contains(reason, waiting+root.Key); awaits != tc.awaiting {
				t.Fatalf("the catch-up reads %q; it names %s waiting for the owner's acceptance: %t, want %t", reason, root.Key, awaits, tc.awaiting)
			}
			if named := strings.Contains(reason, ownStep+"1 of task a is running"); named != tc.ownStep {
				t.Fatalf("the catch-up reads %q; it names the owner's own step 1: %t, want %t", reason, named, tc.ownStep)
			}
		})
	}
}

func TestTheSilenceRuleFindsAFreshAcceptanceAgentNothingPrompted(t *testing.T) {
	t.Parallel()
	fresh := aSilentImplementer()
	fresh.issue.Phase, fresh.role = phase.Accepting, claim.RoleAcceptance
	fresh.issue.Running = []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Phase: phase.Accepting, Role: claim.RoleAcceptance}}
	if !unpromptedPhaseWorker(fresh.issue, fresh.root, fresh.gate, fresh.role, phase.Accepting, fresh.run) || !fresh.answer() {
		t.Fatal("fresh acceptance with no prompt was not found by silence rule")
	}
	owner := fresh
	owner.issue.Running = []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Phase: phase.Accepting, Role: claim.RoleArchitect}}
	for _, role := range []claim.Role{claim.RoleAcceptance, claim.RoleArchitect} {
		owner.role = role
		if unpromptedPhaseWorker(owner.issue, owner.root, owner.gate, owner.role, phase.Accepting, owner.run) || owner.answer() {
			t.Fatalf("owner acceptance was treated as a silent %s worker", role)
		}
	}
}

func TestAPhaseReminderIsArmedForTheClaimThatWorksThePlace(t *testing.T) {
	t.Parallel()
	const coder, implementer = claim.Token("legion-legion-legion-208-coder"), claim.Token("legion-legion-legion-208-implementer")
	retro := pods.IdleView{Issue: "LEGION-208", Project: "legion", StepStanding: pods.StepStanding{Phase: phase.Retro}, Generation: 3}
	owners := pods.IdleView{Issue: "LEGION-208", Project: "legion", StepStanding: pods.StepStanding{Phase: phase.Implementing}, Generation: 3}
	bare := owners
	coderSteps := []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceRetro}, Phase: phase.Retro, Role: "coder"}}
	ownerSteps := []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Phase: phase.Implementing, Role: claim.RoleArchitect}}
	for _, tc := range []struct {
		name  string
		view  pods.IdleView
		open  []record.RunningStep
		claim pods.IdleClaim
		want  bool
	}{
		{"coder retro", retro, coderSteps, pods.IdleClaim{Token: coder, Role: "coder", ServingGeneration: 3}, true},
		{"coder on another generation", retro, coderSteps, pods.IdleClaim{Token: coder, Role: "coder", ServingGeneration: 2}, false},
		{"implementer at coder retro", retro, coderSteps, pods.IdleClaim{Token: implementer, Role: claim.RoleImplementer, ServingGeneration: 3}, false},
		{"implementer at owner step", owners, ownerSteps, pods.IdleClaim{Token: implementer, Role: claim.RoleImplementer, ServingGeneration: 3}, false},
		{"legacy implementer", bare, IdleOpenSteps(bare), pods.IdleClaim{Token: implementer, Role: claim.RoleImplementer, ServingGeneration: 3}, true},
	} {
		if got := idlePhaseOpen(tc.view, tc.open, tc.claim); got != tc.want {
			t.Errorf("%s reminder = %t, want %t", tc.name, got, tc.want)
		}
	}
}

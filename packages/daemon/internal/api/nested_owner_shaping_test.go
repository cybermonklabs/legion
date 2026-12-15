package api

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ownerStateFixture is a state with one issue carrying an owner task, an owner worker and an owner
// start wait, and a sub-owner's stranded claim, waiting wake and pause stop, beside a step task and
// an implementer claim of each list that a caller at any contract keeps.
func ownerStateFixture() State {
	ownerToken := claim.Token("legion-legion-legion-209-sub-owner-2")
	stepTask := TaskView{ID: "f1", State: "running", Kind: string(record.PlaceStep), Role: "implementer", Position: 1}
	ownerTask := TaskView{ID: "f", State: "passed", Kind: string(record.PlaceOwner), Role: "architect", Claim: ownerToken}
	issue := Issue{
		Key: "LEGION-209", Generation: 1, Tree: "LEGION-208",
		Tasks: []TaskView{stepTask, ownerTask},
		Workers: map[claim.Role]PhaseView{
			claim.RoleImplementer: {},
			claim.RoleSubOwner:    {},
		},
		StartWaitsForPod: []StartWaitView{
			{Role: claim.RoleImplementer, Token: "legion-legion-legion-209-implementer"},
			{Role: claim.RoleSubOwner, Token: ownerToken},
		},
	}
	return State{
		Issues: map[string]Issue{"LEGION-209": issue},
		StrandedClaims: []StrandedClaim{
			{Issue: "LEGION-209", Role: claim.RoleImplementer, State: "failed"},
			{Issue: "LEGION-209", Role: claim.RoleSubOwner, State: "failed"},
		},
		WakesWaiting: []WakeWaiting{
			{Claim: "legion-legion-legion-209-implementer", Issue: "LEGION-209", Role: claim.RoleImplementer, Kind: supervise.WakeLaunch, DueAt: time.Unix(0, 0).UTC()},
			{Claim: ownerToken, Issue: "LEGION-209", Role: claim.RoleSubOwner, Kind: supervise.WakeLaunch, DueAt: time.Unix(0, 0).UTC()},
		},
		Paused: &PausedView{WaitsOn: []PauseStopView{
			{Claim: "legion-legion-legion-209-implementer", Issue: "LEGION-209", Role: claim.RoleImplementer},
			{Claim: ownerToken, Issue: "LEGION-209", Role: claim.RoleSubOwner},
		}},
	}
}

// ownerConstructs counts the owner task, owner worker, owner start wait and sub-owner stranded
// claim, wake and pause stop a shaped state carries.
func ownerConstructs(state State) int {
	count := 0
	issue := state.Issues["LEGION-209"]
	for _, task := range issue.Tasks {
		if task.Kind == string(record.PlaceOwner) {
			count++
		}
	}
	if _, has := issue.Workers[claim.RoleSubOwner]; has {
		count++
	}
	for _, wait := range issue.StartWaitsForPod {
		if wait.Role == claim.RoleSubOwner {
			count++
		}
	}
	for _, c := range state.StrandedClaims {
		if c.Role == claim.RoleSubOwner {
			count++
		}
	}
	for _, w := range state.WakesWaiting {
		if w.Role == claim.RoleSubOwner {
			count++
		}
	}
	if state.Paused != nil {
		for _, stop := range state.Paused.WaitsOn {
			if stop.Role == claim.RoleSubOwner {
				count++
			}
		}
	}
	return count
}

// The band of ownerRunRequestsContract takes every sub-owner construct out of the state served a
// caller below its number, and leaves them for a caller at it. The fault it catches is a band that
// serves owner tasks, owner claims, owner wakes or owner pause stops to a plugin whose schema
// cannot read them; its control is a caller at the contract, whose body keeps every one.
func TestOwnerConstructsAreServedOnlyAtTheOwnerRunContract(t *testing.T) {
	at := entryNumber(ownerRunRequestsContract)
	below := at - 1

	shapedBelow, _ := shapeAnswer(AnswerState, ownerStateFixture(), below, below)
	if got := ownerConstructs(shapedBelow.(State)); got != 0 {
		t.Fatalf("a caller below %d was served %d owner constructs, want none", at, got)
	}

	shapedAt, _ := shapeAnswer(AnswerState, ownerStateFixture(), at, at)
	if got := ownerConstructs(shapedAt.(State)); got != 6 {
		t.Fatalf("a caller at %d was served %d owner constructs, want 6", at, got)
	}
}

// The source state the band shaped is left as the source answered it: the band copies each list
// it narrows. The fault is a band that mutates the shared state, which would show the caller at the
// contract a body another caller's shaping emptied.
func TestOwnerBandLeavesTheSourceStateUnchanged(t *testing.T) {
	state := ownerStateFixture()
	at := entryNumber(ownerRunRequestsContract)
	shapeAnswer(AnswerState, state, at-1, at-1)
	if got := ownerConstructs(state); got != 6 {
		t.Fatalf("the source state holds %d owner constructs after shaping, want 6", got)
	}
}

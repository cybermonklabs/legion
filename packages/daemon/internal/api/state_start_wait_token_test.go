package api

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// startWaitTokenDropped is the `dropped` of the band of startWaitTokenContract's entry, the line it
// writes, named here as a literal so a strip applied beside the table's loop fails this test.
const startWaitTokenDropped = "the claim tokens of the issues' startWaitsForPod, served as the roles of its starts, each once"

// A caller one contract below the start-wait token's entry is told of that entry's band in one
// line, among the lines of the bands above the contract it is served at. It reads the band's
// number from the registry (entryNumber), so it holds no entry to be the newest. It reads
// carriedState, as TestACallerBelowTheStrandedTokenEntryIsServedNoTokens does: an entry ranked
// above this one adds a band whose key the state golden does not carry, such as the claim-left
// entry's `claimLeft`, and narrowingsExpected counts that band's line by its number alone, so only
// a state that carries each entry's keys has every band above the caller write the line it is
// expected.
func TestACallerBelowTheStartWaitTokenEntryIsToldOfItsBand(t *testing.T) {
	state := carriedState(t)
	if entryNumber(startWaitTokenContract) <= entryNumber(strandedTokenContract) {
		t.Fatalf("the start-wait token's entry is numbered %d, at or below the stranded token's %d: this test reads the stranded token's band below it",
			entryNumber(startWaitTokenContract), entryNumber(strandedTokenContract))
	}
	below := entryNumber(startWaitTokenContract) - 1
	_, narrowings := stateNarrowedStating(t, state, statePodAddr+":41000", podClaims(0), below)
	want := narrowingsExpected(state, below)
	if !slices.Contains(want, startWaitTokenDropped) {
		t.Fatalf("a caller at %d expects the lines %v, want the start-wait token band's %q among them", below, want, startWaitTokenDropped)
	}
	wantNarrowings(t, narrowings, below, want)
	if got := droppedAt(t, entryNumber(startWaitTokenContract)); got != startWaitTokenDropped {
		t.Errorf("the band at the start-wait token's entry drops %q, want %q", got, startWaitTokenDropped)
	}
}

// `legion state` decodes the whole state the daemon serves into State, with no plugin contract
// header. A daemon below the start-wait token's entry, such as the release before it after a
// rollback, serves each start of an issue's `startWaitsForPod` as its role alone, so a bare role
// decodes as the start of that role with no token, and the object this release serves still
// decodes as its role and its token.
func TestAStateWhoseStartsAreBareRolesDecodes(t *testing.T) {
	token, err := claim.NewToken(testProject, "LEGION-240", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"issues": map[string]any{"LEGION-240": map[string]any{
		"startWaitsForPod": []any{claim.RoleImplementer, map[string]any{"role": claim.RoleTester, "token": token}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	var state State
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode a state whose startWaitsForPod holds a bare role: %v", err)
	}
	want := []StartWaitView{{Role: claim.RoleImplementer}, {Role: claim.RoleTester, Token: token}}
	if got := state.Issues["LEGION-240"].StartWaitsForPod; !slices.Equal(got, want) {
		t.Errorf("the starts decode as %+v, want %+v", got, want)
	}
}

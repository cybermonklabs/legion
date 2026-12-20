package corerun

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The runner refuses an apply whose step emits an effect id at or below the last id the subject
// minted before the step, or whose next state mints below the last id it emitted
// (mintedInOrder), so nothing of that apply commits: a reused id would name two effects. The
// workflow core's queue of held starts reads it: every stored episode is at most the last id
// minted (workflowcore's Load refuses a state where one is above), and every id a committed step
// emits is above it, so a new wait's id is never a stored one's (the Lean copy's HeldStartsKept,
// whose premise this is, and the assumption ledger's WF-25). An auxiliary effect's id is another
// part's sequence, and the check passes over it.
//
// The control is the ids rising from the stored minted, an auxiliary id among them, which the
// check takes. The planted fault is a check that refuses nothing, under which each refused case
// is taken and this test fails.
func TestMintedInOrderRefusesAnIdTheSubjectMintedAlready(t *testing.T) {
	t.Parallel()
	effect := func(id core.EffectID) Effect { return Effect{ID: id, Kind: "await_agent"} }
	for _, tc := range []struct {
		name    string
		stored  core.EffectID
		views   []Effect
		minted  core.EffectID
		refused string
	}{
		{name: "control: ids rise from the stored minted, an auxiliary id beside them", stored: 5,
			views: []Effect{effect(6), {ID: 2, Kind: "table", Auxiliary: true}, effect(7)}, minted: 7},
		{name: "an id equal to the stored minted", stored: 5, views: []Effect{effect(5)}, minted: 5,
			refused: "the step emitted effect 5 (await_agent) at or below id 5, which the subject minted already"},
		{name: "an id below the stored minted", stored: 5, views: []Effect{effect(6), effect(3)}, minted: 6,
			refused: "the step emitted effect 3 (await_agent) at or below id 6, which the subject minted already"},
		{name: "an id that falls back within the step", stored: 5, views: []Effect{effect(7), effect(7)}, minted: 7,
			refused: "the step emitted effect 7 (await_agent) at or below id 7, which the subject minted already"},
		{name: "a next minted below the last id emitted", stored: 5, views: []Effect{effect(6), effect(8)}, minted: 7,
			refused: "the next state's last minted id 7 is below id 8, which the step emitted or the subject minted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := mintedInOrder(tc.stored, tc.views, tc.minted)
			switch {
			case tc.refused == "" && err != nil:
				t.Fatalf("mintedInOrder(%d, %+v, %d) refused: %v; want the ids taken", tc.stored, tc.views, tc.minted, err)
			case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
				t.Fatalf("mintedInOrder(%d, %+v, %d) = %v; want the refusal %q", tc.stored, tc.views, tc.minted, err, tc.refused)
			}
		})
	}
}

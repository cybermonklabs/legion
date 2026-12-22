package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// testerVerdict is the tester's report of key's testing at headOne whose test record carries no
// check states serial, so its verdict decides its step: Dispatch published no state of that head,
// and the route takes the verdict in its place (api's TESTER_VERDICT_REQUIRED). returnTo names the
// step a fail returns to, 0 naming none.
func testerVerdict(t *testing.T, key, verdict string, returnTo int) intake.HandoffComplete {
	t.Helper()
	return intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester,
		Claim: claim.Token(treeRoleToken(t, key, claim.RoleTester)), Commit: headOne, Verdict: verdict,
		Summary: "tested " + verdict, HandoffRecord: "test-1", HandoffVersion: 1, ReturnTo: returnTo}
}

// A check state event of the head a nil-serial tester tested moves nothing: that report was
// decided by its verdict, and no state decides it again. The control is the same event after a
// report carrying a serial, which the event moves, though that report carries the verdict pass.
func TestAStateEventMovesNothingForANilSerialTester(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		serial *int64
		stands phase.Phase
	}{
		{"no serial: the state moves nothing", nil, phase.Reviewing},
		{"the control: a serial, the state decides", new(int64(0)), phase.Implementing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			completion := testerVerdict(t, "LEGION-208", "pass", 0)
			completion.Claim, completion.StatesSerial = r.tester, tc.serial
			applyRefusingNothing(t, r.pool, r.engine, completion)
			moved := tc.serial == nil
			if got := issueOf(t, r.pool, r.engine, "LEGION-208").Phase; (got == phase.Reviewing) != moved {
				t.Fatalf("%s after the report stands in %s, want testing until its states arrive", "LEGION-208", got)
			}

			r.states(headOne, 1, ofSet(stateOf("k1", "no", "fail"), "k1"))

			assertPhase(t, r.pool, tc.stands)
			if tc.serial != nil {
				return
			}
			var told []record.Notice
			for _, notice := range noticesOf(t, r.pool, "LEGION-208", "phase-finished") {
				if notice.Role == claim.RoleTester {
					told = append(told, notice)
				}
			}
			if len(told) != 1 || told[0].WaitsFor != "" || len(told[0].Failing) != 0 {
				t.Fatalf("the tester's notices = %+v, want the pass's end alone: the state decided nothing", told)
			}
			if starts := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleImplementer)); starts != 0 {
				t.Fatalf("the state event of a verdict's head started the implementer %d times, want none", starts)
			}
		})
	}
}

// heldStateOf is the state the record holds of check at head of the issue, for the tests that
// read what a state event left behind.
func heldStateOf(t *testing.T, pool *pgxpool.Pool, head, check string) string {
	t.Helper()
	var held record.HeadStates
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		held, err = record.NewStore().HeadStates(t.Context(), tx, "LEGION-208", statesRepo, head)
		return err
	})
	return held.States[check].State
}

// The state event of a nil-serial tester's head is still held, as every state event is: it decides
// no move, and the record keeps it.
func TestAStateEventOfANilSerialTestersHeadIsStillHeld(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	completion := testerVerdict(t, "LEGION-208", "pass", 0)
	completion.Claim = r.tester
	applyRefusingNothing(t, r.pool, r.engine, completion)

	r.states(headOne, 1, ofSet(stateOf("k1", "no", "fail"), "k1"))

	if got := heldStateOf(t, r.pool, headOne, "k1"); got != "no" {
		t.Fatalf("the record holds k1 at %s as %q, want no: every state event is held", headOne, got)
	}
	if !strings.Contains(r.logged.String(), "a check state is held") {
		t.Fatal("the engine logged no held state for the event of a verdict's head")
	}
	if got := issueOf(t, r.pool, r.engine, "LEGION-208").Phase; got != phase.Reviewing {
		t.Fatalf("LEGION-208 stands in %s after the held state, want reviewing: the verdict already moved it", got)
	}
}

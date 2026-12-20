package api

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// cycleRow is a row of `admission.blocked` naming a blocked_by cycle: LEGION-311 is blocked_by
// LEGION-310, which stands above it on its own Dispatch parent chain and waits for it.
func cycleRow() BlockedIssue {
	return BlockedIssue{Issue: "LEGION-311", BlockedBy: []string{"LEGION-310"}, Cycle: "LEGION-310"}
}

// cycleAndMergeReadState is a state that carries both of the entry's surfaces: a blocked row that
// names a cycle beside one a plain Dispatch link holds, and a held row of root_merge_read, held by
// its root, beside one of a word every reader of `admission.held` knows. LEGION-312 stands for an
// owed member read after its root's linger deadline, the window where main served it design_gate;
// LEGION-314 is a member truly held at its root's shut design gate.
func cycleAndMergeReadState() State {
	return State{
		Issues: map[string]Issue{
			"LEGION-312": {Key: "LEGION-312", Phase: phase.Admitted, Status: "todo", Workers: map[claim.Role]PhaseView{}},
		},
		Admission: Admission{
			Blocked: []BlockedIssue{cycleRow(), {Issue: "LEGION-313", BlockedBy: []string{"LEGION-900"}}},
			Held: []HeldIssue{
				{Issue: "LEGION-312", Reason: record.HeldRootMergeRead, HeldBy: []string{"LEGION-300"}},
				{Issue: "LEGION-314", Reason: record.HeldDesignGate, HeldBy: []string{"LEGION-315"}},
			},
		},
	}
}

func init() {
	registerEntryTestRows(entryTestRows{
		entry: blockedCycleAndMergeReadContract,
		states: func(*testing.T) []State {
			return []State{cycleAndMergeReadState()}
		},
		carry: func(state State) State {
			blocked := slices.Clone(state.Admission.Blocked)
			if len(blocked) == 0 {
				blocked = append(blocked, cycleRow())
			} else {
				blocked[0].Cycle = cycleRow().Cycle
			}
			state.Admission.Blocked = blocked
			return state
		},
	})
}

// servedCyclesAndHeld is what a served state body says of the entry's two surfaces: the `cycle`
// of each blocked row, by issue, absent where the row carries no key, and each held row, by issue.
func servedCyclesAndHeld(t *testing.T, body []byte) (map[string]*string, map[string]HeldIssue) {
	t.Helper()
	var served struct {
		Admission struct {
			Blocked []struct {
				Issue string  `json:"issue"`
				Cycle *string `json:"cycle"`
			} `json:"blocked"`
			Held []HeldIssue `json:"held"`
		} `json:"admission"`
	}
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the served state %s: %v", body, err)
	}
	cycles := make(map[string]*string, len(served.Admission.Blocked))
	for _, row := range served.Admission.Blocked {
		cycles[row.Issue] = row.Cycle
	}
	held := make(map[string]HeldIssue, len(served.Admission.Held))
	for _, row := range served.Admission.Held {
		held[row.Issue] = row
	}
	return cycles, held
}

// A caller below blockedCycleAndMergeReadContract knows neither surface. It is served
// `admission.blocked` with no `cycle` on any row (withoutBlockedCycles, the entry's band), and a
// root_merge_read row of `admission.held` as tree_closed, held by the same root (219's
// withoutUnadmittedHeldWords, whose heldReasonStandIn names the word). The row stands for a member
// read after its root's linger deadline, which main served as design_gate: the stand-in is
// tree_closed in both windows, the word true of a closed root that lingers, and never design_gate,
// the mislabel the new word replaces. A design_gate row of a member truly held at its gate is
// served as it stands, as is every other row. That holds for a caller that states a contract below
// the entry and for one that states nothing from a pod whose claims record one. A caller at the
// contract, and one in no pod stating nothing, reads the state as the source holds it, and the
// source is left as it was for the next caller.
func TestACycleAndAMergeReadWordAreServedBelowTheirContractAsTheyWere(t *testing.T) {
	state := cycleAndMergeReadState()
	const operator = "192.0.2.1:41000"
	below := entryNumber(blockedCycleAndMergeReadContract) - 1
	for _, tc := range []struct {
		name    string
		remote  string
		pod     int
		stated  int
		current bool
	}{
		{name: "a caller stating the contract just below", remote: operator, pod: DaemonAPIVersion(), stated: below},
		{name: "a pod at pauseContract", remote: statePodAddr + ":41000", pod: pauseContract},
		{name: "a caller stating the contract", remote: operator, pod: pauseContract,
			stated: entryNumber(blockedCycleAndMergeReadContract), current: true},
		{name: "a caller in no pod stating nothing", remote: operator, pod: pauseContract, current: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := stateServer(t, state, podClaims(tc.pod))
			cycles, held := servedCyclesAndHeld(t, stateStating(t, handler, tc.remote, tc.stated))
			if got := cycles["LEGION-311"]; (got != nil) != tc.current || (tc.current && *got != "LEGION-310") {
				t.Errorf("LEGION-311's blocked row is served the cycle %v, want LEGION-310 carried %t", got, tc.current)
			}
			if got, served := cycles["LEGION-313"]; !served || got != nil {
				t.Errorf("LEGION-313's blocked row is served the cycle %v (row served %t), want the row with no cycle", got, served)
			}
			want := HeldIssue{Issue: "LEGION-312", Reason: record.HeldTreeClosed, HeldBy: []string{"LEGION-300"}}
			if tc.current {
				want.Reason = record.HeldRootMergeRead
			}
			if got := held["LEGION-312"]; got.Reason != want.Reason || !slices.Equal(got.HeldBy, want.HeldBy) {
				t.Errorf("LEGION-312's held row is served as %+v, want %+v", got, want)
			}
			if got := held["LEGION-314"]; got.Reason != record.HeldDesignGate || !slices.Equal(got.HeldBy, []string{"LEGION-315"}) {
				t.Errorf("LEGION-314's held row is served as %+v, want design_gate held by LEGION-315 unchanged", got)
			}
		})
	}

	if got := state.Admission.Blocked[0].Cycle; got != "LEGION-310" {
		t.Errorf("the source blocked row's cycle = %q, want LEGION-310 left as it was", got)
	}
	if got := state.Admission.Held[0].Reason; got != record.HeldRootMergeRead {
		t.Errorf("the source held reason = %s, want root_merge_read left as it was", got)
	}
}

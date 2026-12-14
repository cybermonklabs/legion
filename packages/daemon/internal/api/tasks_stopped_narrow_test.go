package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// tasksStoppedState is a state holding an issue whose one task its owner stopped at testing, which
// stands at that task's place with no hold, held under tasks_stopped, beside a held row of a word
// every reader of `admission.held` knows.
func tasksStoppedState() State {
	return State{
		Issues: map[string]Issue{
			"LEGION-318": {Key: "LEGION-318", Phase: phase.Testing, Status: "testing", Workers: map[claim.Role]PhaseView{}},
		},
		Admission: Admission{Held: []HeldIssue{
			{Issue: "LEGION-318", Reason: record.HeldTasksStopped},
			{Issue: "LEGION-320", Reason: record.HeldDesignGate},
		}},
	}
}

// A caller below stoppedTaskHoldsNothingContract knows no tasks_stopped held word, and no older
// word means it, so the value strip serves the held row's reason as unclassified with no heldBy
// (219's withoutUnadmittedHeldWords). That holds for a caller that states a contract below the
// entry and for one that states nothing from a pod whose claims record one. The issue stands at
// its stopped task's place, which every caller reads as it stands. A caller at the contract reads
// the new word, and the source is left as it was for the next caller.
func TestTasksStoppedNarrowsToUnclassifiedBelowItsContract(t *testing.T) {
	state := tasksStoppedState()
	const operator = "192.0.2.1:41000"
	for _, tc := range []struct {
		name   string
		remote string
		claims []supervise.Claim
		stated int
		reason record.HeldReason
	}{
		{name: "a caller stating the contract just below", remote: operator, claims: podClaims(DaemonAPIVersion()),
			stated: entryNumber(stoppedTaskHoldsNothingContract) - 1, reason: record.HeldUnclassified},
		{name: "a pod at pauseContract", remote: statePodAddr + ":41000", claims: podClaims(pauseContract), reason: record.HeldUnclassified},
		{name: "a caller stating the contract", remote: operator, claims: podClaims(pauseContract),
			stated: entryNumber(stoppedTaskHoldsNothingContract), reason: record.HeldTasksStopped},
		{name: "a caller in no pod stating nothing", remote: operator, claims: podClaims(pauseContract), reason: record.HeldTasksStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := stateServer(t, state, tc.claims)
			body := stateStating(t, handler, tc.remote, tc.stated)
			phases, reasons := phasesAndHeldWords(t, body)
			if got := phases["LEGION-318"]; got != string(phase.Testing) {
				t.Errorf("LEGION-318's phase is served as %q, want testing unchanged", got)
			}
			if got := reasons["LEGION-318"]; got != string(tc.reason) {
				t.Errorf("LEGION-318's held row is served the reason %q, want %q", got, tc.reason)
			}
			if row := heldRowsServed(t, body)["LEGION-318"]; row["heldBy"] != nil {
				t.Errorf("LEGION-318's held row is served %v, want no heldBy", row)
			}
			if got := reasons["LEGION-320"]; got != string(record.HeldDesignGate) {
				t.Errorf("LEGION-320's held row is served the reason %q, want design_gate unchanged", got)
			}
		})
	}

	if got := state.Admission.Held[0].Reason; got != record.HeldTasksStopped {
		t.Errorf("the source held reason = %s, want tasks_stopped left as it was", got)
	}
}

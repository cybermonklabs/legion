package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// closeWaitsState is a state holding a merged issue in verifying, held under close_waits, beside
// an issue at work and a held row of a word every reader of `admission.held` knows.
func closeWaitsState() State {
	return State{
		Issues: map[string]Issue{
			"LEGION-308": {Key: "LEGION-308", Phase: phase.Verifying, Status: "testing", Workers: map[claim.Role]PhaseView{}},
			"LEGION-309": {Key: "LEGION-309", Phase: phase.Implementing, Status: "in_progress", Workers: map[claim.Role]PhaseView{}},
		},
		Admission: Admission{Held: []HeldIssue{
			{Issue: "LEGION-308", Reason: record.HeldCloseWaits},
			{Issue: "LEGION-310", Reason: record.HeldDesignGate},
		}},
	}
}

// phasesAndHeldWords is what a state body carries of each issue's `phase`, by key, and each held
// row's `reason`, by the issue it names.
func phasesAndHeldWords(t *testing.T, body []byte) (phases, reasons map[string]string) {
	t.Helper()
	var served struct {
		Issues map[string]struct {
			Phase string `json:"phase"`
		} `json:"issues"`
		Admission struct {
			Held []struct {
				Issue  string `json:"issue"`
				Reason string `json:"reason"`
			} `json:"held"`
		} `json:"admission"`
	}
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	phases, reasons = map[string]string{}, map[string]string{}
	for key, issue := range served.Issues {
		phases[key] = issue.Phase
	}
	for _, row := range served.Admission.Held {
		reasons[row.Issue] = row.Reason
	}
	return phases, reasons
}

// A caller below defectCallsContract knows no close_waits held word, so the value strip serves the
// held row's reason as at_work (219's withoutUnadmittedHeldWords, whose heldReasonStandIn names the
// word), the word a merged issue whose close waits carried before defectCallsContract gave the wait
// a held word of its own. The verifying phase is verifyingContract's, which stands below it: a
// caller between the two reads the phase as the source holds it, and only one below
// verifyingContract too is served it as merging (gateBasisContract's withoutUnadmittedPhases,
// phaseStandIn). That holds for a caller that states a contract below the entry, which is served
// the nearest recorded contract's shape, and for one that states nothing from a pod whose claims
// record one, and on the record route as on the state. A caller at the contract reads the new word
// and the phase, the state as the source holds it, and the source is left as it was for the next
// caller.
func TestCloseWaitsNarrowsToMergingAndAtWorkBelowItsContract(t *testing.T) {
	state := closeWaitsState()
	const operator = "192.0.2.1:41000"
	for _, tc := range []struct {
		name   string
		remote string
		claims []supervise.Claim
		stated int
		phase  phase.Phase
		reason record.HeldReason
	}{
		{name: "a caller stating the contract just below", remote: operator, claims: podClaims(DaemonAPIVersion()), stated: entryNumber(defectCallsContract) - 1,
			phase: phase.Verifying, reason: record.HeldAtWork},
		{name: "a caller stating the contract just below verifying's", remote: operator, claims: podClaims(DaemonAPIVersion()),
			stated: entryNumber(verifyingContract) - 1, phase: phase.Merging, reason: record.HeldAtWork},
		{name: "a pod at pauseContract", remote: statePodAddr + ":41000", claims: podClaims(pauseContract),
			phase: phase.Merging, reason: record.HeldAtWork},
		{name: "a caller stating the contract", remote: operator, claims: podClaims(pauseContract), stated: entryNumber(defectCallsContract),
			phase: phase.Verifying, reason: record.HeldCloseWaits},
		{name: "a caller in no pod stating nothing", remote: operator, claims: podClaims(pauseContract),
			phase: phase.Verifying, reason: record.HeldCloseWaits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := stateServer(t, state, tc.claims)
			phases, reasons := phasesAndHeldWords(t, stateStating(t, handler, tc.remote, tc.stated))
			if got := phases["LEGION-308"]; got != string(tc.phase) {
				t.Errorf("LEGION-308's phase is served as %q, want %q", got, tc.phase)
			}
			if got := phases["LEGION-309"]; got != string(phase.Implementing) {
				t.Errorf("LEGION-309's phase is served as %q, want implementing unchanged", got)
			}
			if got := reasons["LEGION-308"]; got != string(tc.reason) {
				t.Errorf("LEGION-308's held row is served the reason %q, want %q", got, tc.reason)
			}
			if got := reasons["LEGION-310"]; got != string(record.HeldDesignGate) {
				t.Errorf("LEGION-310's held row is served the reason %q, want design_gate unchanged", got)
			}

			recorded := asked(t, handler, tc.remote, "/legion/v1/issues/LEGION-308/record", tc.stated)
			if recorded.Code != http.StatusOK {
				t.Fatalf("the record of LEGION-308 = %d, want 200; body %s", recorded.Code, recorded.Body)
			}
			var issue struct {
				Phase string `json:"phase"`
			}
			if err := json.Unmarshal(recorded.Body.Bytes(), &issue); err != nil {
				t.Fatalf("decode the record %s: %v", recorded.Body, err)
			}
			if issue.Phase != string(tc.phase) {
				t.Errorf("the record of LEGION-308 serves the phase %q, want %q, the state's own reading of it", issue.Phase, tc.phase)
			}
		})
	}

	if got := state.Issues["LEGION-308"].Phase; got != phase.Verifying {
		t.Errorf("the source issue's phase = %s, want verifying left as it was", got)
	}
	if got := state.Admission.Held[0].Reason; got != record.HeldCloseWaits {
		t.Errorf("the source held reason = %s, want close_waits left as it was", got)
	}
}

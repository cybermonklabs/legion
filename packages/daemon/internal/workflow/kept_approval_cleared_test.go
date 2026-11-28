package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A kept approval is a person's recorded decision, and the one predicate decides whether it is still
// that person's word (dispatch://INFRA-3136/spec R2). A later changes request clears the gate's
// approval (classify.ApplyDesignGateEvent), so the person's word is now that request: the start task
// and the catch-up, which both render through KeptDecisionsTask, must not tell the architect the
// document is approved at the kept version. Asked of a gate that holds that approval, the sentence
// stands; asked of a gate a later approval moved on, or one a changes request cleared, it goes.
//
// In hash mode a registration records the approval Dispatch shows, also below the latest
// (intake.ReadApproval), so the gate can hold the kept approval of version 7 while the document is at
// version 8. The kept approval is named only while that gate does not stand open (record.GateOpen):
// one open on the approval Dispatch reports standing for version 8 needs no request to approve 8.
func TestAKeptApprovalALaterChangesRequestClearedIsNotNamed(t *testing.T) {
	t.Parallel()
	const sentence = "A person approved version 2 of the primary document"
	owed := record.KeptDecisions{KeptApproval: record.KeptApproval{Step: record.DesignStepSpec, Approved: 2, Latest: 3}}
	for _, tc := range []struct {
		name  string
		gate  record.DesignGate
		named bool
	}{
		{name: "the gate still records the kept approval", gate: record.DesignGate{LatestVersion: 3, ApprovedVersion: new(2)}, named: true},
		{name: "a later approval replaced it", gate: record.DesignGate{LatestVersion: 3, ApprovedVersion: new(3)}},
		{name: "a later changes request cleared it", gate: record.DesignGate{LatestVersion: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gates := KeptGates{"LEGION-208": {record.DesignStepSpec: tc.gate}}
			task, kept := KeptDecisionsTask(gates, specGated, "LEGION-208", owed)
			if strings.Contains(task, sentence) != tc.named || (kept.Approved > 0) != tc.named {
				t.Fatalf("the task %q names %q = %t and keeps approval %d, want named %t",
					task, sentence, strings.Contains(task, sentence), kept.Approved, tc.named)
			}
		})
	}
	const hashSentence = "A person approved version 7 of the primary document"
	hashOwed := record.KeptDecisions{KeptApproval: record.KeptApproval{Step: record.DesignStepSpec, Approved: 7, Latest: 8}}
	for _, tc := range []struct {
		name string
		gate record.DesignGate
		// open is what record.GateOpen reads of gate; the kept approval is named exactly while it is false.
		open bool
	}{
		{name: "hash mode: the gate stands open on the kept approval, which Dispatch reports current for version 8",
			gate: record.DesignGate{LatestVersion: 8, ApprovedVersion: new(7), Verdict: &record.GateVerdict{Version: 8, Current: true}},
			open: true},
		// The verdict is of version 7, so version 8 owes its digest (record.DigestOwed) and the gate reads closed.
		{name: "hash mode: version 8 owes its digest, so the gate reads closed",
			gate: record.DesignGate{LatestVersion: 8, ApprovedVersion: new(7), Verdict: &record.GateVerdict{Version: 7, Current: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if open := record.GateOpen(tc.gate); open != tc.open {
				t.Fatalf("record.GateOpen of the row's gate = %t, want %t", open, tc.open)
			}
			gates := KeptGates{"LEGION-208": {record.DesignStepSpec: tc.gate}}
			task, kept := KeptDecisionsTask(gates, specGated, "LEGION-208", hashOwed)
			if named := !tc.open; strings.Contains(task, hashSentence) != named || (kept.Approved > 0) != named {
				t.Fatalf("the task %q names %q = %t and keeps approval %d, want named %t",
					task, hashSentence, strings.Contains(task, hashSentence), kept.Approved, named)
			}
		})
	}
}

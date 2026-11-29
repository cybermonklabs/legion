package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A kept approval is a person's recorded decision, and the one predicate decides whether it is still
// that person's word (dispatch://INFRA-3136/spec R2). A later changes request clears the gate's
// approval (classify.ApplyDesignGateEvent), so the person's word is now that request: the start task
// and the catch-up, which both render through KeptDecisionsTask, must not tell the architect the
// document is approved at the kept version. Asked of a gate that holds that approval, the sentence
// stands; asked of a gate a later approval moved on, or one a changes request cleared, it goes. Each
// of those gates reads closed (record.GateOpen), so the predicate, and not the open gate, decides.
//
// In hash mode a registration records the approval Dispatch shows, also below the latest
// (intake.ReadApproval), so the gate can hold the kept approval of version 7 while the document is at
// version 8. In both modes the kept approval is named only while the step's gate does not stand open
// (record.GateOpen): one open on the approval Dispatch reports standing for version 8 needs no
// request to approve 8, and neither does a step open on an ancestor's basis that opened at the
// latest version, 8, which reads the version rule in both modes. Version 9, written after that basis
// opened and owing its digest, ends no basis, so the version rule reads that step closed and the
// person's approval of 7 it holds apart is named at version 9. A gate that reads closed names the
// kept approval, at the latest version the gate records where that is above the pair's: version 9,
// written since and owing its digest (record.DigestOwed), is the one the architect requests
// approval of.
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
		{name: "a later approval replaced it", gate: record.DesignGate{LatestVersion: 4, ApprovedVersion: new(3)}},
		{name: "a later changes request cleared it", gate: record.DesignGate{LatestVersion: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if record.GateOpen(tc.gate) {
				t.Fatalf("the row's gate %#v stands open, so record.GateOpen and not the predicate decides it", tc.gate)
			}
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
	// The registration recorded the person's approval of 7, which Dispatch reports not current for
	// version 8: the closed state a registration can leave.
	notCurrent := record.DesignGate{LatestVersion: 8, ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7},
		Verdict: &record.GateVerdict{Version: 8, Current: false}}
	// basisOwed is the step opened on an ancestor's basis at version 8, which keeps the person's
	// approval of 7 apart, after version 9 is written: a version that owes its digest raises the
	// latest version and ends no basis (classify.ApplyGateFact).
	basisOwed := record.OpenOnBasis(notCurrent, record.GateBasis{Issue: "LEGION-100", ArtifactID: "artifact-100", Version: 3})
	basisOwed.LatestVersion = 9
	if !basisOwed.OnBasis() || !record.DigestOwed(basisOwed) || basisOwed.KeptPerson == nil || basisOwed.KeptPerson.Version != 7 {
		t.Fatalf("the step after version 9 = %#v, want it on its basis, holding the approval of 7 apart, while version 9 owes its digest", basisOwed)
	}
	for _, tc := range []struct {
		name string
		gate record.DesignGate
		// open is what record.GateOpen reads of gate.
		open  bool
		named bool
		// latest is the version a named approval's sentence says the document is at and asks
		// approval of.
		latest int
	}{
		{name: "hash mode: the gate stands open on the kept approval, which Dispatch reports current for version 8",
			gate: record.DesignGate{LatestVersion: 8, ApprovedVersion: new(7), Verdict: &record.GateVerdict{Version: 8, Current: true}},
			open: true},
		{name: "hash mode: Dispatch reports the kept approval not current for version 8, so the gate reads closed",
			gate: notCurrent, named: true, latest: 8},
		// Version 9 was written since; the verdict is of version 8, so version 9 owes its digest
		// (record.DigestOwed) and the gate reads closed on the approval of 7.
		{name: "hash mode: version 9 owes its digest, so the gate reads closed and the task names version 9",
			gate:  record.DesignGate{LatestVersion: 9, ApprovedVersion: new(7), Verdict: &record.GateVerdict{Version: 8, Current: true}},
			named: true, latest: 9},
		// The step opened on an ancestor's basis at version 8 keeps the person's approval of 7 apart
		// (record.DesignGate.KeptPerson) and reads the version rule, which reads it open.
		{name: "a step open on an ancestor's basis keeps the approval of 7 apart at version 8, and stands open",
			gate: record.OpenOnBasis(notCurrent, record.GateBasis{Issue: "LEGION-100", ArtifactID: "artifact-100", Version: 3}),
			open: true},
		// Version 9 owes its digest, so the version rule, which the step on a basis reads, compares
		// the version the basis opened at, 8, with 9 and reads the step closed.
		{name: "a step open on an ancestor's basis at version 8 reads closed once version 9 owes its digest, and names version 9",
			gate: basisOwed, named: true, latest: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if open := record.GateOpen(tc.gate); open != tc.open {
				t.Fatalf("record.GateOpen of the row's gate = %t, want %t", open, tc.open)
			}
			gates := KeptGates{"LEGION-208": {record.DesignStepSpec: tc.gate}}
			task, kept := KeptDecisionsTask(gates, specGated, "LEGION-208", hashOwed)
			if strings.Contains(task, hashSentence) != tc.named || (kept.Approved > 0) != tc.named {
				t.Fatalf("the task %q names %q = %t and keeps approval %d, want named %t",
					task, hashSentence, strings.Contains(task, hashSentence), kept.Approved, tc.named)
			}
			if !tc.named {
				return
			}
			if versions := fmt.Sprintf("is now at version %d. Request approval of version %d,", tc.latest, tc.latest); !strings.Contains(task, versions) {
				t.Fatalf("the task %q does not name %q", task, versions)
			}
			// The store claims and forgets the row by the pair as it was kept, whatever version the
			// sentence names.
			if kept.KeptApproval != hashOwed.KeptApproval {
				t.Fatalf("the task keeps %#v, want the pair as it was kept, %#v", kept.KeptApproval, hashOwed.KeptApproval)
			}
		})
	}
}

// A kept approval that stood on an open gate is final: nothing is owed for an approval on which the
// step stood open, so the compose that finds it so (ParkedDecisionTask, through ForgetSuperseded)
// forgets its row as it names nothing. Through a real store: the pair (7, 8) is kept, and the
// step's gate in hash mode stands open on the person's approval of 7, which Dispatch reports
// current for version 8. The compose names nothing and leaves no readmitted_approvals row. Version
// 9 is then written, owing its digest, so the gate reads closed and still holds the approval of 7;
// the next compose names nothing either, since the row is gone, and so does not ask the architect
// to request approval again, which the row kept would ask, of version 9.
func TestAKeptApprovalThatStoodOnAnOpenGateIsForgotten(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := seedAdmittedTree(t, pool, 2)
	engine := testEngine(config.DesignGateRootIssues, nil)
	records := record.NewStore()
	gate := record.DesignGate{Issue: root.Key, Step: record.DesignStepSpec, ArtifactID: "artifact-1", LatestVersion: 8,
		ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7}, Verdict: &record.GateVerdict{Version: 8, Current: true}}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := records.KeepReadmittedApproval(t.Context(), tx, root.Key,
			record.KeptApproval{Step: record.DesignStepSpec, Artifact: gate.ArtifactID, Approved: 7, Latest: 8}); err != nil {
			return err
		}
		return records.PutGate(t.Context(), tx, gate)
	})
	compose := func(when string) {
		t.Helper()
		var task string
		var kept *record.KeptDecisions
		seedRecord(t, pool, func(tx pgx.Tx) error {
			var err error
			task, kept, err = engine.ParkedDecisionTask(t.Context(), tx, root)
			return err
		})
		if task != "" || kept != nil {
			t.Fatalf("the compose %s writes %q and names %#v, want nothing named", when, task, kept)
		}
	}
	readmitted := func() (int, int) {
		t.Helper()
		var approved, latest int
		seedRecord(t, pool, func(tx pgx.Tx) error {
			var err error
			approved, latest, err = records.ReadmittedApproval(t.Context(), tx, root.Key)
			return err
		})
		return approved, latest
	}
	compose("while the gate stands open")
	if approved, latest := readmitted(); approved != 0 || latest != 0 {
		t.Errorf("the kept approval after the compose over the open gate = %d, %d, want its row forgotten", approved, latest)
	}
	gate.LatestVersion = 9
	seedGate(t, pool, gate)
	if closed := gatesOf(t, pool, root.Key)[record.DesignStepSpec]; record.GateOpen(closed) || !record.DigestOwed(closed) ||
		closed.ApprovedVersion == nil || *closed.ApprovedVersion != 7 {
		t.Fatalf("the gate after version 9 = %#v, want it closed on the approval of 7 while version 9 owes its digest", closed)
	}
	compose("after version 9 closed the gate")
}

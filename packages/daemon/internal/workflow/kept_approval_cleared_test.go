package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/classify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// A kept approval is a person's recorded decision, and the one predicate decides whether it is still
// that person's word (dispatch://INFRA-3136/spec R2). A later changes request clears the gate's
// approval (classify.ApplyDesignGateEvent), so the person's word is now that request: the start task
// and the catch-up, which both render through KeptDecisionsTask, must not tell the architect the
// document is approved at the kept version. Asked of a gate that holds that approval, the sentence
// stands; asked of a gate a later approval moved on, or one a changes request cleared, it goes. Each
// of those gates is in version mode, where the told standing is record.GateOpen, and is told closed
// (record.ToldStanding), so the predicate, and not the standing, decides.
//
// In hash mode a registration records the approval Dispatch shows, also below the latest
// (intake.ReadApproval), so the gate can hold the kept approval of version 7 while the document is
// at version 8. Each hash-mode gate below carries the told standing the write rule records for it
// (record.ToldOpenAfter) from the standing told before the move that left it so, and the kept
// approval is named only while that told standing is closed. A gate told open on the approval
// Dispatch reports current for version 8 names nothing. Version 9 then owes its digest, which
// leaves the step told open while the gate reads closed (record.GateOpen), so that fill window
// names nothing either. The digest of 9, reporting the approval not current, tells the step
// closed, and the kept approval is named at version 9. A gate told closed, where Dispatch reports
// the approval not current for version 8, names it at version 8. A step a basis opened at version
// 8, which holds the person's approval of 7 apart, is told open and names nothing, and version 9,
// which owes its digest, ends no basis and leaves that told standing, so it names nothing either.
// The digest of 9 ends the basis (classify.ApplyGateFact): where it reports the approval of 7 not
// current the step is told closed and the kept approval is named at version 9, and where it
// reports it current the step is told open and nothing is named. A named approval names the latest
// version the gate records where that is above the pair's, and keeps the pair as it was kept.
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
			if record.ToldStanding(tc.gate) {
				t.Fatalf("the row's gate %#v is told open, so record.ToldStanding and not the predicate decides it", tc.gate)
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
	// told is gate with the told standing the write rule records for it (record.ToldOpenAfter),
	// where before is the standing told before the move that left gate so. Where no digest is
	// owed, the rule gives record.GateOpen whatever was told before.
	told := func(before bool, gate record.DesignGate) record.DesignGate {
		gate.ToldOpen = record.ToldOpenAfter(before, gate)
		return gate
	}
	// openGate stands open on the person's approval of 7, which Dispatch reports current for
	// version 8, and is told open.
	openGate := told(false, record.DesignGate{LatestVersion: 8, ApprovedVersion: new(7), Verdict: &record.GateVerdict{Version: 8, Current: true}})
	// window is openGate after version 9 is written: the verdict is of version 8, so version 9
	// owes its digest (record.DigestOwed), and the step stays told open.
	window := openGate
	window.LatestVersion = 9
	window = told(record.ToldStanding(openGate), window)
	// The registration recorded the person's approval of 7, which Dispatch reports not current for
	// version 8: the closed state a registration can leave, told closed.
	notCurrent := told(false, record.DesignGate{LatestVersion: 8, ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7},
		Verdict: &record.GateVerdict{Version: 8, Current: false}})
	// basisOpen is the step opened on an ancestor's basis at version 8, which keeps the person's
	// approval of 7 apart, told open. basisOwed is basisOpen after version 9 is written: a version
	// that owes its digest raises the latest version, ends no basis and leaves the told standing
	// as it was (classify.ApplyGateFact).
	basisOpen := told(record.ToldStanding(notCurrent),
		record.OpenOnBasis(notCurrent, record.GateBasis{Issue: "LEGION-100", ArtifactID: "artifact-100", Version: 3}))
	basisOwed := basisOpen
	basisOwed.LatestVersion = 9
	basisOwed = told(record.ToldStanding(basisOpen), basisOwed)
	if !basisOwed.OnBasis() || !record.DigestOwed(basisOwed) || basisOwed.KeptPerson == nil || basisOwed.KeptPerson.Version != 7 {
		t.Fatalf("the step after version 9 = %#v, want it on its basis, holding the approval of 7 apart, while version 9 owes its digest", basisOwed)
	}
	// settled is basisOwed after the digest of version 9, which reports the person's approval of 7
	// current where stands: the digest settles version 9 and ends the basis, so the step falls back
	// to that approval.
	settled := func(stands bool) record.DesignGate {
		gate := classify.ApplyGateFact(basisOwed, classify.GateFact{Kind: classify.DesignGateDigest, Version: 9, Verdict: &stands,
			Mark: record.EventMark{Seq: 9}}).Gate
		if gate.Basis != nil || record.DigestOwed(gate) || gate.ApprovedVersion == nil || *gate.ApprovedVersion != 7 {
			t.Fatalf("the step after the digest of version 9 = %#v, want its basis ended on the person's approval of 7", gate)
		}
		return gate
	}
	for _, tc := range []struct {
		name string
		gate record.DesignGate
		// open is what record.GateOpen reads of gate, and toldOpen what record.ToldStanding reads.
		open, toldOpen bool
		named          bool
		// latest is the version a named approval's sentence says the document is at and asks
		// approval of.
		latest int
	}{
		{name: "hash mode: the gate stands open on the kept approval, which Dispatch reports current for version 8",
			gate: openGate, open: true, toldOpen: true},
		{name: "hash mode: Dispatch reports the kept approval not current for version 8, so the gate reads closed",
			gate: notCurrent, named: true, latest: 8},
		// Version 9 was written since; the verdict is of version 8, so version 9 owes its digest
		// (record.DigestOwed): the gate reads closed on the approval of 7, and the step stays told
		// open as it was told at version 8.
		{name: "hash mode: version 9 owes its digest, so the step stays told open and the task names nothing",
			gate: window, toldOpen: true},
		// The digest of version 9 reports the approval of 7 not current: version 9 owes no digest
		// then, so the step is told what the gate reads, closed.
		{name: "hash mode: the digest of version 9 reports the kept approval not current, so the step is told closed and the task names version 9",
			gate: told(record.ToldStanding(window), record.DesignGate{LatestVersion: 9, ApprovedVersion: new(7),
				Verdict: &record.GateVerdict{Version: 9, Current: false}}),
			named: true, latest: 9},
		// The step opened on an ancestor's basis at version 8 keeps the person's approval of 7 apart
		// (record.DesignGate.KeptPerson) and reads the version rule, which reads it open.
		{name: "a step open on an ancestor's basis keeps the approval of 7 apart at version 8, and stands open",
			gate: basisOpen, open: true, toldOpen: true},
		// Version 9 owes its digest, so the version rule, which the step on a basis reads, compares
		// the version the basis opened at, 8, with 9 and reads the step closed; version 9 ends no
		// basis, and the step stays told open as the basis told it.
		{name: "a step open on an ancestor's basis at version 8 stays told open while version 9 owes its digest, and names nothing",
			gate: basisOwed, toldOpen: true},
		{name: "the digest of version 9 ends the basis and reports the approval of 7 not current, so the step is told closed and names version 9",
			gate: settled(false), named: true, latest: 9},
		{name: "the digest of version 9 ends the basis and reports the approval of 7 current, so the step is told open and names nothing",
			gate: settled(true), open: true, toldOpen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if open, toldOpen := record.GateOpen(tc.gate), record.ToldStanding(tc.gate); open != tc.open || toldOpen != tc.toldOpen {
				t.Fatalf("record.GateOpen and record.ToldStanding of the row's gate = %t, %t, want %t, %t", open, toldOpen, tc.open, tc.toldOpen)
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
// current for version 8, and is told open. The compose names nothing and leaves no
// readmitted_approvals row. The digest of version 9 then reports that approval not current, so the
// gate reads closed, is told closed and still holds the approval of 7: there the row, kept, would
// be named (KeptDecisionsTask), asking the architect to request approval of version 9. The next
// compose names nothing, since the row is gone.
func TestAKeptApprovalThatStoodOnAnOpenGateIsForgotten(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := seedAdmittedTree(t, pool, 2)
	engine := testEngine(config.DesignGateRootIssues, nil)
	records := record.NewStore()
	pair := record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-1", Approved: 7, Latest: 8}
	gate := record.DesignGate{Issue: root.Key, Step: record.DesignStepSpec, ArtifactID: pair.Artifact, LatestVersion: 8,
		ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7}, Verdict: &record.GateVerdict{Version: 8, Current: true}}
	// No digest is owed, so the write rule tells the step what the gate reads, open.
	gate.ToldOpen = record.ToldOpenAfter(false, gate)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := records.KeepReadmittedApproval(t.Context(), tx, root.Key, pair); err != nil {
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
	// The digest of version 9 reports the approval of 7 not current: version 9 owes no digest then,
	// so the write rule tells the step what the gate reads, closed.
	before := record.ToldStanding(gate)
	gate.LatestVersion, gate.Verdict = 9, &record.GateVerdict{Version: 9, Current: false}
	gate.ToldOpen = record.ToldOpenAfter(before, gate)
	seedGate(t, pool, gate)
	closed := gatesOf(t, pool, root.Key)[record.DesignStepSpec]
	if record.GateOpen(closed) || record.ToldStanding(closed) || record.DigestOwed(closed) ||
		closed.ApprovedVersion == nil || *closed.ApprovedVersion != 7 {
		t.Fatalf("the gate after the digest of version 9 = %#v, want it closed and told closed on the approval of 7", closed)
	}
	if task, _ := KeptDecisionsTask(KeptGates{root.Key: {record.DesignStepSpec: closed}}, engine.cfg.Steps, root.Key,
		record.KeptDecisions{KeptApproval: pair}); !strings.Contains(task, "is now at version 9. Request approval of version 9,") {
		t.Fatalf("the task over the gate after the digest of version 9 = %q, want the pair, had its row stayed, named at version 9", task)
	}
	compose("after the digest of version 9 told the step closed")
}

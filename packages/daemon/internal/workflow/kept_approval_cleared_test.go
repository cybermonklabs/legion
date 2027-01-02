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
	told := func(before bool, gate record.DesignGate) record.DesignGate {
		gate.ToldOpen = record.ToldOpenAfter(before, gate)
		return gate
	}
	openGate := told(false, record.DesignGate{LatestVersion: 8, ApprovedVersion: new(7), Verdict: &record.GateVerdict{Version: 8, Current: true}})
	window := openGate
	window.LatestVersion = 9
	window = told(record.ToldStanding(openGate), window)
	notCurrent := told(false, record.DesignGate{LatestVersion: 8, ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7},
		Verdict: &record.GateVerdict{Version: 8, Current: false}})
	basisOpen := told(record.ToldStanding(notCurrent),
		record.OpenOnBasis(notCurrent, record.GateBasis{Issue: "LEGION-100", ArtifactID: "artifact-100", Version: 3}))
	basisOwed := basisOpen
	basisOwed.LatestVersion = 9
	basisOwed = told(record.ToldStanding(basisOpen), basisOwed)
	if !basisOwed.OnBasis() || !record.DigestOwed(basisOwed) || basisOwed.KeptPerson == nil || basisOwed.KeptPerson.Version != 7 {
		t.Fatalf("the step after version 9 = %#v, want it on its basis, holding the approval of 7 apart, while version 9 owes its digest", basisOwed)
	}
	settled := func(stands bool) record.DesignGate {
		gate := classify.ApplyGateFact(basisOwed, classify.GateFact{Kind: classify.DesignGateDigest, Version: 9, Verdict: &stands,
			Mark: record.EventMark{Seq: 9}}).Gate
		if gate.Basis != nil || record.DigestOwed(gate) || gate.ApprovedVersion == nil || *gate.ApprovedVersion != 7 {
			t.Fatalf("the step after the digest of version 9 = %#v, want its basis ended on the person's approval of 7", gate)
		}
		return gate
	}
	for _, tc := range []struct {
		name           string
		gate           record.DesignGate
		open, toldOpen bool
		named          bool
		latest         int
	}{
		{name: "hash mode: the gate stands open on the kept approval, which Dispatch reports current for version 8",
			gate: openGate, open: true, toldOpen: true},
		{name: "hash mode: Dispatch reports the kept approval not current for version 8, so the gate reads closed",
			gate: notCurrent, named: true, latest: 8},
		{name: "hash mode: version 9 owes its digest, so the step stays told open and the task names nothing",
			gate: window, toldOpen: true},
		{name: "hash mode: the digest of version 9 reports the kept approval not current, so the step is told closed and the task names version 9",
			gate: told(record.ToldStanding(window), record.DesignGate{LatestVersion: 9, ApprovedVersion: new(7),
				Verdict: &record.GateVerdict{Version: 9, Current: false}}),
			named: true, latest: 9},
		{name: "a step open on an ancestor's basis keeps the approval of 7 apart at version 8, and stands open",
			gate: basisOpen, open: true, toldOpen: true},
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
			if version := fmt.Sprintf("version %d", tc.latest); !strings.Contains(task, version) {
				t.Fatalf("the task %q does not name %q", task, version)
			}
			if kept.KeptApproval != hashOwed.KeptApproval {
				t.Fatalf("the task keeps %#v, want the pair as it was kept, %#v", kept.KeptApproval, hashOwed.KeptApproval)
			}
		})
	}
}

func TestAKeptApprovalThatStoodOnAnOpenGateIsForgotten(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := seedAdmittedTree(t, pool, 2)
	engine := testEngine(config.DesignGateRootIssues, nil)
	records := record.NewStore()
	pair := record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-1", Approved: 7, Latest: 8}
	gate := record.DesignGate{Issue: root.Key, Step: record.DesignStepSpec, ArtifactID: pair.Artifact, LatestVersion: 8,
		ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7}, Verdict: &record.GateVerdict{Version: 8, Current: true}}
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
	before := record.ToldStanding(gate)
	gate.LatestVersion, gate.Verdict = 9, &record.GateVerdict{Version: 9, Current: false}
	gate.ToldOpen = record.ToldOpenAfter(before, gate)
	seedGate(t, pool, gate)
	closed := gatesOf(t, pool, root.Key)[record.DesignStepSpec]
	if record.GateOpen(closed) || record.ToldStanding(closed) || record.DigestOwed(closed) ||
		closed.ApprovedVersion == nil || *closed.ApprovedVersion != 7 {
		t.Fatalf("the gate after the digest of version 9 = %#v, want it closed and told closed on the approval of 7", closed)
	}
	task, kept := KeptDecisionsTask(KeptGates{root.Key: {record.DesignStepSpec: closed}}, engine.cfg.Steps, root.Key,
		record.KeptDecisions{KeptApproval: pair})
	if kept.KeptApproval != pair || !strings.Contains(task, "version 9") {
		t.Fatalf("task over the closed gate = %q, kept %+v; want version 9 and the stored pair %+v", task, kept.KeptApproval, pair)
	}
	compose("after the digest of version 9 told the step closed")
}

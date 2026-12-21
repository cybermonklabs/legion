package workflow

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestKeptApprovalNamesOnlyTheRecordedPersonalApprovalRegardlessOfLegacyStanding(t *testing.T) {
	t.Parallel()
	const root, artifact = "LEGION-208", "artifact-spec"
	const sentence = "A person approved version 7 of the primary document"
	pair := record.KeptApproval{Step: record.DesignStepSpec, Artifact: artifact, Approved: 7, Latest: 8}
	own := record.DesignGate{Issue: root, Step: record.DesignStepSpec, ArtifactID: artifact,
		LatestVersion: 8, ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7}}
	priorOpen := own
	priorOpen.Verdict, priorOpen.ToldOpen = &record.GateVerdict{Version: 8, Current: true}, new(true)
	noDigest := priorOpen
	noDigest.LatestVersion = 9
	basis := record.OpenOnBasis(own, record.GateBasis{Issue: "LEGION-100", ArtifactID: "ancestor-spec", Version: 3})
	basis.Verdict, basis.ToldOpen = priorOpen.Verdict, priorOpen.ToldOpen
	basisDraft := basis
	basisDraft.LatestVersion = 9
	basisOnly := basis
	basisOnly.KeptPerson = nil
	settledOpen, settledClosed := own, own
	settledOpen.LatestVersion, settledOpen.Verdict, settledOpen.ToldOpen = 9, &record.GateVerdict{Version: 9, Current: true}, new(true)
	settledClosed.LatestVersion, settledClosed.Verdict, settledClosed.ToldOpen = 9, &record.GateVerdict{Version: 9}, new(false)
	replaced, cleared, otherDocument := own, own, own
	replaced.ApprovedVersion = new(8)
	cleared.ApprovedVersion, cleared.ApprovedMark = nil, record.EventMark{}
	otherDocument.ArtifactID = "another-spec"
	for _, tc := range []struct {
		name string
		row  *record.DesignGate
		seen int
	}{
		{"no later row", nil, 8},
		{"version mode", &own, 8},
		{"old standing open", &priorOpen, 8},
		{"old standing open beside a draft", &noDigest, 9},
		{"ancestor basis keeps the person's approval", &basis, 8},
		{"ancestor basis beside a draft keeps the person's approval", &basisDraft, 9},
		{"historic verdict current", &settledOpen, 9},
		{"historic verdict not current", &settledClosed, 9},
		{"ancestor basis is not approval of the root's own document", &basisOnly, 0},
		{"another approved version", &replaced, 0},
		{"a changes request cleared the approval", &cleared, 0},
		{"another document", &otherDocument, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gates KeptGates
			if tc.row != nil {
				gates = KeptGates{root: {record.DesignStepSpec: *tc.row}}
			}
			owed := record.KeptDecisions{KeptApproval: pair}
			task, kept := KeptDecisionsTask(gates, specGated, root, owed)
			if tc.seen == 0 {
				if task != "" || kept.Approved != 0 {
					t.Fatalf("the task %q keeps %+v, want no approval named", task, kept)
				}
				return
			}
			if !strings.Contains(task, sentence) || !strings.Contains(task, fmt.Sprintf("The record also names version %d.", tc.seen)) ||
				strings.Contains(task, "The latest version") || kept.KeptApproval != pair {
				t.Fatalf("the task %q keeps %+v, want historical approval of 7, recorded version %d, and the original receipt %+v", task, kept, tc.seen, pair)
			}
		})
	}
}

func TestComposingAKeptApprovalDoesNotSpendItOrChangeTheLegacyRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := seedAdmittedTree(t, pool, 2)
	engine := testEngine(config.DesignGateRootIssues, nil)
	records := record.NewStore()
	pair := record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-1", Approved: 7, Latest: 8}
	seedGate(t, pool, record.DesignGate{Issue: root.Key, Step: record.DesignStepSpec, ArtifactID: pair.Artifact, LatestVersion: 8,
		ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7}, Verdict: &record.GateVerdict{Version: 8, Current: true}, ToldOpen: new(true)})
	before := gatesOf(t, pool, root.Key)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return records.KeepReadmittedApproval(t.Context(), tx, root.Key, pair)
	})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		task, kept, err := engine.ParkedDecisionTask(t.Context(), tx, root)
		if err != nil {
			return err
		}
		if kept == nil || kept.KeptApproval != pair || !strings.Contains(task, "A person approved version 7") {
			t.Fatalf("composed task %q keeps %+v, want the approval to be named and claimed on enqueue", task, kept)
		}
		return nil
	})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		approved, latest, err := records.ReadmittedApproval(t.Context(), tx, root.Key)
		if err == nil && (approved != 7 || latest != 8) {
			t.Fatalf("the kept approval after composing = %d, %d, want the receipt still available", approved, latest)
		}
		return err
	})
	if after := gatesOf(t, pool, root.Key); !reflect.DeepEqual(after, before) {
		t.Fatalf("historical gate changed: before %+v, after %+v", before, after)
	}
}

func TestKeptChangesRequestUsesRecordedApprovalEvidence(t *testing.T) {
	t.Parallel()
	const key, doc = "LEGION-1", "artifact-spec"
	for _, tc := range []struct {
		name       string
		document   string
		version    int
		seq        int64
		superseded bool
	}{
		{name: "later approval of the same version", document: doc, version: 3, seq: 21, superseded: true},
		{name: "earlier approval of the same version", document: doc, version: 3, seq: 19},
		{name: "approval of a higher version", document: doc, version: 4, seq: 19, superseded: true},
		{name: "approval of a different document", document: "artifact-replacement", version: 4, seq: 21},
		{name: "approval without an ordering mark", document: doc, version: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := seedAdmittedTree(t, pool, 2)
			engine := testEngine(config.DesignGateRootIssues, nil)
			records := record.NewStore()
			review := record.ParkedDecision{Issue: key, Ref: "dispatch://LEGION-1/spec",
				Decision: record.DecisionDesignChangesRequested, Actor: "user:alice",
				At: time.Date(2026, 9, 23, 0, 0, 1, 0, time.UTC), Seq: 20, Artifact: doc, Version: 3}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return records.AddParkedDecision(t.Context(), tx, review)
			})
			applyRefusingNothing(t, pool, engine, intake.DispatchArtifact{
				Key: key, ArtifactID: tc.document, Version: tc.version, Kind: intake.DispatchArtifactApproved,
				Actor: askPerson, Mark: record.EventMark{Seq: tc.seq},
				Issue: &dispatch.Issue{Key: key, PrimaryArtifactID: tc.document},
			})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx := t.Context()
				mark := record.EventMark{Seq: review.Seq, At: review.At}
				notice := record.Notice{Ref: review.Ref, Artifact: review.Artifact, Version: review.Version, Review: mark}
				superseded, err := CurrentNoticeSuperseded(ctx, tx, records, nil, specGated, key, notice, review.Decision)
				if err != nil {
					return err
				}
				if (superseded != nil) != tc.superseded {
					t.Fatalf("notice supersession = %+v, want replaced: %t", superseded, tc.superseded)
				}
				owed := record.KeptDecisions{Decisions: []record.DecisionMark{review.Mark()}}
				text, named, err := ReadKeptDecisionsTask(ctx, tx, records, specGated, key, owed)
				if err != nil {
					return err
				}
				if (text != "") == tc.superseded || (len(named.Decisions) > 0) != (text != "") {
					t.Fatalf("queued decision task %q, receipt %+v; want changes request named: %t", text, named, !tc.superseded)
				}
				parked, err := records.ParkedDecisions(ctx, tx, key)
				if err != nil {
					return err
				}
				if len(parked) != 1 {
					t.Fatalf("read-only check left %d parked decisions, want one", len(parked))
				}
				task, kept, err := engine.ParkedDecisionTask(t.Context(), tx, root)
				if err != nil {
					return err
				}
				if named := strings.Contains(task, string(review.Decision)); named == tc.superseded || (kept != nil) != named {
					t.Fatalf("task %q, kept %+v; want changes request named: %t", task, kept, !tc.superseded)
				}
				parked, err = records.ParkedDecisions(ctx, tx, key)
				if err == nil && (len(parked) == 0) != tc.superseded {
					t.Fatalf("composing left %d parked decisions; want request removed: %t", len(parked), tc.superseded)
				}
				return err
			})
		})
	}
}

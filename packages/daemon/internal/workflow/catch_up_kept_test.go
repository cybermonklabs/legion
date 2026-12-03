package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A catch-up tells what its row named of what its tree is owed as the delivery reads the gates
// again (CatchUpKept), in the record the row names it in (record.KeptDecisions), with the words
// object that names each answer by its place among the decisions told: a decision that stopped
// being the person's word is left out, and the words of those after it move to their new places.
// The kept approval is told with its document and at the latest version the gate records, as a
// kept-decisions task tells it, and not at all in a fill window, where the told standing alone
// withholds it (KeptApprovalWithheld).
func TestACatchUpTellsWhatStandsOfWhatItsRowNamedWithEachAnswersWordsAtItsPlace(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	ask := func(name string) record.DecisionMark {
		return record.DecisionMark{Ref: "dispatch://" + gatedRoot + "/ask/" + name, At: at, Issue: gatedRoot, Decision: record.DecisionAskAnswered,
			Actor: "user:alice", Answer: "yes, " + name, AnswerAt: at}
	}
	one, three := ask("ask-one"), ask("ask-three")
	// changes is a changes request that the approval at sequence 10 of approved came after.
	changes := record.DecisionMark{Ref: "dispatch://" + gatedRoot + "/spec", At: at.Add(-time.Hour), Issue: gatedRoot,
		Decision: record.DecisionDesignChangesRequested, Actor: "user:bob", Answer: "name the rollback path", AnswerAt: at.Add(-time.Hour), Seq: 8}
	words := map[string]texts.WordsMeta{
		"catch_up.kept.decisions[0].answer": {By: "user:alice", At: at},
		"catch_up.kept.decisions[1].answer": {By: "user:bob", At: at.Add(-time.Hour)},
		"catch_up.kept.decisions[2].answer": {By: "user:alice", At: at, Rest: 7},
	}
	approved := record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: gateDoc, LatestVersion: 3, ApprovedVersion: new(3),
		ApprovedMark: record.EventMark{Seq: 10, At: at}}
	pair := record.KeptApproval{Step: record.DesignStepSpec, Artifact: gateDoc, Approved: 2, Latest: 3}
	// withDocument is pair as a catch-up tells it: with the document it is of as a link, and its
	// latest version at latest.
	withDocument := func(latest int) record.KeptApproval {
		stated := pair
		stated.Document, stated.Latest = "dispatch://"+gatedRoot+"/spec", latest
		return stated
	}
	// behind is the spec's gate written at version 5, which the person approved version 2 of.
	behind := record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: gateDoc, LatestVersion: 5, ApprovedVersion: new(2),
		ApprovedMark: record.EventMark{Seq: 10, At: at}}
	// A fill window: the step was told open on the approval of 7, which Dispatch reports current
	// for version 8, and version 9 is written and owes its digest.
	window := openAt(8, 7, 10, 31)
	window.LatestVersion = 9
	// The digest of version 9 reports the approval of 7 not current, and the step is told closed.
	settled := editClosed(9, 32)
	settled.ApprovedVersion = new(7)
	for _, tc := range []struct {
		name  string
		gate  record.DesignGate
		owed  record.KeptDecisions
		kept  *record.KeptDecisions
		words map[string]texts.WordsMeta
	}{
		{name: "a decision a later approval superseded", gate: approved,
			owed:  record.KeptDecisions{Decisions: []record.DecisionMark{one, changes, three}},
			kept:  &record.KeptDecisions{Decisions: []record.DecisionMark{one, three}},
			words: map[string]texts.WordsMeta{"catch_up.kept.decisions[0].answer": {By: "user:alice", At: at}, "catch_up.kept.decisions[1].answer": {By: "user:alice", At: at, Rest: 7}}},
		{name: "every decision a later approval superseded", gate: approved,
			owed: record.KeptDecisions{Decisions: []record.DecisionMark{changes}}},
		{name: "the approval at the version the gate records, with its document", gate: behind,
			owed:  record.KeptDecisions{Decisions: []record.DecisionMark{one}, KeptApproval: pair},
			kept:  &record.KeptDecisions{Decisions: []record.DecisionMark{one}, KeptApproval: withDocument(5)},
			words: map[string]texts.WordsMeta{"catch_up.kept.decisions[0].answer": {By: "user:alice", At: at}}},
		{name: "no approval in a fill window", gate: window,
			owed:  record.KeptDecisions{Decisions: []record.DecisionMark{one}, KeptApproval: record.KeptApproval{Step: record.DesignStepSpec, Artifact: gateDoc, Approved: 7, Latest: 8}},
			kept:  &record.KeptDecisions{Decisions: []record.DecisionMark{one}},
			words: map[string]texts.WordsMeta{"catch_up.kept.decisions[0].answer": {By: "user:alice", At: at}}},
		{name: "the approval at the version the digest settled", gate: settled,
			owed: record.KeptDecisions{KeptApproval: record.KeptApproval{Step: record.DesignStepSpec, Artifact: gateDoc, Approved: 7, Latest: 8}},
			kept: &record.KeptDecisions{KeptApproval: record.KeptApproval{Step: record.DesignStepSpec, Document: "dispatch://" + gatedRoot + "/spec", Artifact: gateDoc,
				Approved: 7, Latest: 9}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gates := KeptGates{gatedRoot: {record.DesignStepSpec: tc.gate}}
			kept, told := CatchUpKept(gates, specGated, gatedRoot, tc.owed, words)
			if !reflect.DeepEqual(kept, tc.kept) || !reflect.DeepEqual(told, tc.words) {
				t.Errorf("the catch-up tells %+v with the words %+v, want %+v with the words %+v", kept, told, tc.kept, tc.words)
			}
		})
	}
}

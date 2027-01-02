package daemon

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/classify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestAKeptApprovalAndANewsItemAgreeOnThePersonsWord(t *testing.T) {
	t.Parallel()
	const (
		tree     = "LEGION-208"
		document = "artifact-208"
		sentence = "A person approved version 2 of the primary document"
	)
	gate := record.DesignGate{Issue: tree, Step: record.DesignStepSpec, ArtifactID: document, LatestVersion: 2}
	approved := classify.ApplyDesignGateEvent(gate, classify.DesignGateApproved, 2, record.EventMark{Seq: 10})
	closed := classify.ApplyDesignGateEvent(approved, classify.DesignGateVersion, 3, record.EventMark{})
	cleared := classify.ApplyDesignGateEvent(closed, classify.DesignGateChangesRequested, 3, record.EventMark{Seq: 11})
	moved := closed
	moved.ArtifactID = "artifact-209"
	notCurrent, current := closed, closed
	notCurrent.Verdict = &record.GateVerdict{Version: 3, Current: false}
	current.Verdict = &record.GateVerdict{Version: 3, Current: true}
	notCurrent.ToldOpen, current.ToldOpen = record.ToldOpenAfter(false, notCurrent), record.ToldOpenAfter(false, current)
	for _, tc := range []struct {
		name  string
		gate  *record.DesignGate
		word  bool
		named bool
		told  bool
	}{
		{name: "the gate still holds the approval, which Dispatch reports not current for version 3", gate: &notCurrent,
			word: true, named: true, told: true},
		{name: "a later changes request cleared it", gate: &cleared},
		{name: "a later approval of a new version replaced it",
			gate: new(classify.ApplyDesignGateEvent(classify.ApplyDesignGateEvent(closed, classify.DesignGateApproved, 3, record.EventMark{Seq: 12}),
				classify.DesignGateVersion, 4, record.EventMark{}))},
		{name: "the person approved the same version again under a new mark",
			gate: new(classify.ApplyDesignGateEvent(cleared, classify.DesignGateApproved, 2, record.EventMark{Seq: 12})),
			word: true, named: true, told: true},
		{name: "the step's gate moved to another document", gate: &moved},
		{name: "a new version closed the gate, which keeps the approval below the latest", gate: &closed,
			word: true, named: true, told: true},
		{name: "a fact of the gate: it stands open on the approval, which Dispatch reports current for version 3", gate: &current,
			word: true, told: true},
		{name: "a fact of the tree: a clear of the generation left no gate row", word: true, named: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gates := map[record.DesignStep]record.DesignGate{}
			if tc.gate != nil {
				gates[record.DesignStepSpec] = *tc.gate
			}
			owed := record.KeptDecisions{KeptApproval: record.KeptApproval{Step: record.DesignStepSpec, Artifact: document,
				Approved: 2, Latest: 3}}
			task, kept := workflow.KeptDecisionsTask(workflow.KeptGates{tree: gates}, []record.DesignStep{record.DesignStepSpec},
				tree, owed)
			if named := strings.Contains(task, sentence); named != tc.named || (kept.Approved > 0) != tc.named {
				t.Fatalf("the kept approval's task %q names %q = %t and keeps approval %d, want named %t",
					task, sentence, named, kept.Approved, tc.named)
			}
			if word := workflow.StepApprovalStands(gates, record.DesignStepSpec, document, 2, true); word != tc.word {
				t.Fatalf("the news asks the predicate of the item and hears %t, want %t, as the kept approval hears it", word, tc.word)
			}
			item := record.DeliveryNewsItem{Issue: tree, Audience: record.AudienceArchitect, Step: record.DesignStepSpec,
				Artifact: document, From: new(1), To: 2}
			told := record.DesignTold{Issue: tree, Audience: record.AudienceArchitect,
				Versions: map[record.DesignStep]int{record.DesignStepSpec: 1}}
			if stands := itemStands(item, gates, told); stands != tc.told {
				t.Fatalf("itemStands = %t, want %t", stands, tc.told)
			}
		})
	}
}

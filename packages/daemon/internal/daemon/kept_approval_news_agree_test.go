package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Kept decisions still describe historical rows. Sending news instead requires
// a matching approved document and version in the current Dispatch evidence.
func TestDesignNewsUsesApprovalEvidenceIndependentlyOfALegacyKeptApproval(t *testing.T) {
	t.Parallel()
	const (
		tree     = "LEGION-208"
		document = "artifact-208"
		sentence = "A person approved version 2 of the primary document"
	)
	closed := record.DesignGate{Issue: tree, Step: record.DesignStepSpec, ArtifactID: document, LatestVersion: 3,
		ApprovedVersion: new(2), ApprovedMark: record.EventMark{Seq: 10}}
	cleared := closed
	cleared.ApprovedVersion, cleared.ApprovedMark = nil, record.EventMark{}
	later := closed
	later.LatestVersion, later.ApprovedVersion, later.ApprovedMark = 4, new(3), record.EventMark{Seq: 12}
	reapproved := closed
	reapproved.ApprovedMark = record.EventMark{Seq: 12}
	moved := closed
	moved.ArtifactID = "artifact-209"
	notCurrent, current := closed, closed
	notCurrent.Verdict, notCurrent.ToldOpen = &record.GateVerdict{Version: 3}, new(false)
	current.Verdict, current.ToldOpen = &record.GateVerdict{Version: 3, Current: true}, new(true)
	for _, tc := range []struct {
		name     string
		gate     *record.DesignGate
		approval record.NewsApproval
		word     bool
		named    bool
		told     bool
		took     int
	}{
		{name: "exact approval beside a newer draft", gate: &notCurrent, word: true, named: true, told: true,
			approval: record.NewsApproval{Issue: tree, Step: record.DesignStepSpec, Artifact: document, Version: 2}},
		{name: "a later changes request cleared the legacy row and no approval was read", gate: &cleared},
		{name: "a later approved version replaced the news item", gate: &later,
			approval: record.NewsApproval{Issue: tree, Step: record.DesignStepSpec, Artifact: document, Version: 3}},
		{name: "the person approved the same version again", gate: &reapproved, word: true, named: true, told: true,
			approval: record.NewsApproval{Issue: tree, Step: record.DesignStepSpec, Artifact: document, Version: 2}},
		{name: "the document moved", gate: &moved,
			approval: record.NewsApproval{Issue: tree, Step: record.DesignStepSpec, Artifact: "artifact-209", Version: 2}},
		{name: "a legacy approval alone is not evidence for news", gate: &closed, word: true, named: true},
		{name: "a historic digest verdict does not replace approval evidence for news", gate: &current, word: true, named: true},
		{name: "no legacy row, exact approval", word: true, named: true, told: true,
			approval: record.NewsApproval{Issue: tree, Step: record.DesignStepSpec, Artifact: document, Version: 2}},
		{name: "the audience already has the approved version", word: true, named: true, took: 2,
			approval: record.NewsApproval{Issue: tree, Step: record.DesignStepSpec, Artifact: document, Version: 2}},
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
				t.Fatalf("historical approval predicate = %t, want %t", word, tc.word)
			}
			item := record.DeliveryNewsItem{Issue: tree, Audience: record.AudienceArchitect, Step: record.DesignStepSpec,
				Artifact: document, From: new(1), To: 2}
			credit := record.DesignTold{Issue: tree, Audience: record.AudienceArchitect,
				Versions: map[record.DesignStep]int{record.DesignStepSpec: tc.took}}
			approvals := map[record.DesignStep]record.NewsApproval{record.DesignStepSpec: tc.approval}
			if stands := approvedItemStands(item, approvals, credit); stands != tc.told {
				t.Fatalf("approvedItemStands = %t, want %t", stands, tc.told)
			}
		})
	}
}

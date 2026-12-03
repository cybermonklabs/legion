package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A kept approval (the start's and the catch-up's, workflow.KeptDecisionsTask) and a news item
// (each send's, itemStands) both name a person's approval of a version of a document, and one
// predicate decides whether that approval is still the person's word (workflow.SupersedingApproval,
// dispatch://INFRA-3136/spec R2). Driven through the same gate states, each at or above the pair's
// latest version 3, the two agree on every state of the person's word where the step's gate reads
// closed, so the predicate decides: a changes request that cleared the approval, a later approved
// version, and a move of the step to another document each end it; the same version approved
// again under a new mark, a new version that closed the gate, which keeps the approval below the
// latest, and an approval Dispatch reports not current for the latest leave it standing.
//
// Two rows diverge, and neither is a second rule of the person's word. One is a fact of the gate:
// a step that stands open on the approval, here the approval of version 2 that Dispatch reports
// current for version 3, needs no request to approve the latest again (R5 of
// dispatch://INFRA-6065), so the kept approval is not named while the news tells the item. The
// other is a fact of the tree. A clear of the generation deleted the gate row, and a step with no
// row reads closed: nothing recorded since can be the person's later word, so the kept approval is
// named and the news's ask of the predicate stands too, but the news drops the item, since a gate
// that is gone holds no approval to tell an audience of.
//
// No row owes a digest, so on each row the standing told (record.ToldStanding) is the one the gate
// reads (record.GateOpen), and no row says which of the two the kept approval follows. The rows
// of kept_approval_cleared_test.go in internal/workflow do: their fill windows part the two.
func TestAKeptApprovalAndANewsItemAgreeOnThePersonsWord(t *testing.T) {
	t.Parallel()
	const (
		tree     = "LEGION-208"
		document = "artifact-208"
		// approvalField is the line of the kept-decisions task that carries the person's approval of
		// version 2 of the document (texts.KeptDecisionsRecord).
		approvalField = "\napproved: 2\n"
	)
	gate := record.DesignGate{Issue: tree, Step: record.DesignStepSpec, ArtifactID: document, LatestVersion: 2}
	approved := classify.ApplyDesignGateEvent(gate, classify.DesignGateApproved, 2, record.EventMark{Seq: 10})
	closed := classify.ApplyDesignGateEvent(approved, classify.DesignGateVersion, 3, record.EventMark{})
	cleared := classify.ApplyDesignGateEvent(closed, classify.DesignGateChangesRequested, 3, record.EventMark{Seq: 11})
	moved := closed
	moved.ArtifactID = "artifact-209"
	// In hash mode the gate holds the approval of 2 at version 3 with Dispatch's verdict on it. No
	// digest is owed, so the write rule tells each step what its gate reads (record.ToldOpenAfter).
	notCurrent, current := closed, closed
	notCurrent.Verdict = &record.GateVerdict{Version: 3, Current: false}
	current.Verdict = &record.GateVerdict{Version: 3, Current: true}
	notCurrent.ToldOpen, current.ToldOpen = record.ToldOpenAfter(false, notCurrent), record.ToldOpenAfter(false, current)
	for _, tc := range []struct {
		name string
		gate *record.DesignGate
		// word is the predicate's answer for both: the approval of version 2 of document stands.
		word bool
		// named is the expected answer: whether the kept approval's task names it. On these rows
		// that is where the word stands and the step's gate reads closed.
		named bool
		// told is whether the news tells the item: the word stands and the tree holds a gate row.
		told bool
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
			if named := strings.Contains(task, approvalField); named != tc.named || (kept.Approved > 0) != tc.named {
				t.Fatalf("the kept approval's task %q names %q = %t and keeps approval %d, want named %t",
					task, approvalField, named, kept.Approved, tc.named)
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

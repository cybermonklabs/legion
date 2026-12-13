package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// newsBasis is the ancestor's approval the root's architect registered its spec on: a person's
// approval of version 7 of LEGION-100's primary document.
func newsBasis() record.GateBasis {
	return record.GateBasis{Issue: "LEGION-100", ArtifactID: "artifact-100", Version: 7,
		Approval: record.EventMark{Seq: 40}, Approver: "user:alice", Reason: "The root delivers P2.", Session: "ses-architect",
		RegisteredAt: time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)}
}

// basisGates is newsGates with the spec's version 5 standing open on an ancestor's approval
// (record.OpenOnBasis): the root's architect registered it on a person's approval of version 7 of
// LEGION-100's primary document (newsBasis), and no person approved version 5 of the root's own
// spec.
func basisGates() map[record.DesignStep]record.DesignGate {
	gates := newsGates()
	spec := gates[record.DesignStepSpec]
	spec.ApprovedVersion, spec.ApprovedMark = new(4), record.EventMark{Seq: 20}
	gates[record.DesignStepSpec] = record.OpenOnBasis(spec, newsBasis())
	return gates
}

// firstBasisGates is basisGates where no person approved any version of the root's own spec
// before the basis opened version 5: version 5 is the first version that stands approved.
func firstBasisGates() map[record.DesignStep]record.DesignGate {
	gates := newsGates()
	spec := gates[record.DesignStepSpec]
	spec.ApprovedVersion, spec.ApprovedMark = nil, record.EventMark{}
	gates[record.DesignStepSpec] = record.OpenOnBasis(spec, newsBasis())
	return gates
}

// basisStep is the spec step standing open on the ancestor's approval (newsBasis): the root's
// version 5, which no person approved, and the version of LEGION-100's primary document the
// approval stands for, which holds it open.
var basisStep = texts.BasisStep{Step: string(record.DesignStepSpec), Document: specDocument, Version: 5,
	BasisIssue: "LEGION-100", BasisDocument: "dispatch://LEGION-100/spec", BasisVersion: 7}

// A news record about a version that stands approved on an ancestor's approval names the step's
// basis (bases), never that a person approved that version: the holder's record and the root
// architect's summary each carry the step with the root's version and the ancestor's document and
// version, and the gate the holder's record leads with is the opened one, which carries the bases
// as well. The control is the same news over the person's approval of version 5 (newsGates),
// which names no basis.
func TestNewsOfAVersionOpenOnABasisNamesTheAncestorsApproval(t *testing.T) {
	t.Parallel()
	holder := NewsRecord(News{Audience: record.AudienceHolder, Tree: newsTree, Issue: newsTree, Phase: phase.Implementing,
		Steps: newsSteps, Gates: basisGates(), Documents: newsDocuments(), OpeningOwed: true, Items: []NewsChange{specChanges(4)}})
	t.Logf("the holder's news:\n%s", taskText(holder))
	if holder.Gate != texts.GateOpened || !reflect.DeepEqual(holder.Bases, []texts.BasisStep{basisStep}) {
		t.Errorf("the holder's news of a version open on a basis names gate %q and bases %+v, want the opened gate and %+v", holder.Gate, holder.Bases, basisStep)
	}

	summary := NewsRecord(News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: basisGates(), Documents: newsDocuments(),
		Items: []NewsChange{specChanges(4)}})
	t.Logf("the summary:\n%s", taskText(summary))
	if summary.Tree != newsTree || !reflect.DeepEqual(summary.Bases, []texts.BasisStep{basisStep}) {
		t.Errorf("the summary of a version open on a basis names tree %q and bases %+v, want %s and %+v", summary.Tree, summary.Bases, newsTree, basisStep)
	}

	control := NewsRecord(News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: newsGates(), Documents: newsDocuments(),
		Items: []NewsChange{specChanges(4)}})
	if len(control.Bases) != 0 {
		t.Errorf("the summary of a person's approval names the bases %+v, want none", control.Bases)
	}
}

// The root architect's summary of versions open on an ancestor's approval is told apart from the
// summary of a person's approval by the bases it names, and each names the tree.
func TestTheSummaryOfVersionsOpenOnABasisIsToldApartFromAPersonsApprovalAndNamesTheTree(t *testing.T) {
	t.Parallel()
	basis := NewsRecord(News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: basisGates(), Documents: newsDocuments(),
		Items: []NewsChange{specChanges(4)}})
	person := NewsRecord(News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: newsGates(), Documents: newsDocuments(),
		Items: []NewsChange{specChanges(4)}})

	if basis.Tree != newsTree || person.Tree != newsTree {
		t.Errorf("the summaries of versions open on a basis and of a person's approval name the trees %q and %q, want %s", basis.Tree, person.Tree, newsTree)
	}
	if len(basis.Bases) != 1 || len(person.Bases) != 0 {
		t.Errorf("the summary of versions open on a basis names %d bases and the person's approval's %d, want 1 and 0", len(basis.Bases), len(person.Bases))
	}
}

// A first version that stands approved on an ancestor's approval is no person's approval either.
// The holder whose phase took no version before it names the first approved version (taken 0, no
// pair), and the holder's record and the summary then name the basis it stands on; the summary
// owes the member that item.
func TestNewsOfAFirstVersionOpenOnABasisNamesTheBasisItStandsOn(t *testing.T) {
	t.Parallel()
	news := firstApprovalHolderNews()
	news.Gates = firstBasisGates()
	holder := NewsRecord(news)
	t.Logf("the holder's news:\n%s", taskText(holder))
	wantLines(t, "items", linesOf(holder.Items, itemLine), []string{`spec ` + specDocument + ` artifact-spec 5 taken=0 yours=- no_pair ""`})
	if !reflect.DeepEqual(holder.Bases, []texts.BasisStep{basisStep}) {
		t.Errorf("the holder's item of a first version open on a basis names bases %+v, want %+v", holder.Bases, basisStep)
	}

	summary := NewsRecord(News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: firstBasisGates(), Documents: newsDocuments(),
		Members: []NewsMember{{Issue: "LEGION-213", Phase: phase.Planning, Role: "planner", State: NewsSentNow, Items: news.Items}}})
	t.Logf("the summary:\n%s", taskText(summary))
	if len(summary.Items) != 1 || summary.Items[0].Version != 5 || summary.Items[0].Taken == nil || *summary.Items[0].Taken != 0 {
		t.Errorf("the summary's items = %+v, want version 5 as the first approved version, taken 0", summary.Items)
	}
	if !reflect.DeepEqual(summary.Bases, []texts.BasisStep{basisStep}) {
		t.Errorf("the summary's entry of a first version open on a basis names bases %+v, want %+v", summary.Bases, basisStep)
	}
	wantLines(t, "owed", linesOf(summary.Owed, owedLine), []string{"LEGION-213 0"})
}

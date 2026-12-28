package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func newsBasis() record.GateBasis {
	return record.GateBasis{Issue: "LEGION-100", ArtifactID: "artifact-100", Version: 7,
		Approval: record.EventMark{Seq: 40}, Approver: "user:alice", Reason: "The root delivers P2.", Session: "ses-architect",
		RegisteredAt: time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)}
}

const newsBasisSentence = "The spec step stands open on an ancestor's approval: a person's approval of the primary document of LEGION-100 (dispatch://LEGION-100/spec) stands for its version 7."

func basisGates() map[record.DesignStep]record.DesignGate {
	gates := newsGates()
	spec := gates[record.DesignStepSpec]
	spec.ApprovedVersion, spec.ApprovedMark = new(4), record.EventMark{Seq: 20}
	gates[record.DesignStepSpec] = record.OpenOnBasis(spec, newsBasis())
	return gates
}

func firstBasisGates() map[record.DesignStep]record.DesignGate {
	gates := newsGates()
	spec := gates[record.DesignStepSpec]
	spec.ApprovedVersion, spec.ApprovedMark = nil, record.EventMark{}
	gates[record.DesignStepSpec] = record.OpenOnBasis(spec, newsBasis())
	return gates
}

func TestNewsOfAVersionOpenOnABasisNamesTheAncestorsApproval(t *testing.T) {
	t.Parallel()
	const noPerson = "No person approved version 5 of its spec document (artifact-spec)."
	holder := RenderNews(News{Audience: record.AudienceHolder, Tree: newsTree, Issue: newsTree, Phase: phase.Implementing,
		Steps: newsSteps, Gates: basisGates(), OpeningOwed: true, Items: []NewsChange{specChanges(4)}})
	t.Logf("the holder's news:\n%s", holder)
	for _, want := range []string{newsBasisSentence, noPerson, "every step the deployment gates now stands open. A merge the closed gate held is released. " + newsBasisSentence} {
		if !strings.Contains(holder, want) {
			t.Errorf("the holder's news of a version open on a basis does not say %q:\n%s", want, holder)
		}
	}
	if strings.Contains(holder, "a person approved version 5") {
		t.Errorf("the holder's news says a person approved version 5, which a basis opened:\n%s", holder)
	}

	summary := RenderNews(News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: basisGates(),
		Items: []NewsChange{specChanges(4)}})
	t.Logf("the summary:\n%s", summary)
	for _, want := range []string{"A new version of the design of LEGION-208 stands approved on an ancestor's approval.", newsBasisSentence, noPerson} {
		if !strings.Contains(summary, want) {
			t.Errorf("the summary of a version open on a basis does not say %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, "A person approved a new version") {
		t.Errorf("the summary says a person approved the version a basis opened:\n%s", summary)
	}

	control := RenderNews(News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: newsGates(),
		Items: []NewsChange{specChanges(4)}})
	if !strings.Contains(control, "A person approved a new version of the design of LEGION-208.") || strings.Contains(control, "ancestor") {
		t.Errorf("the summary of a person's approval reads otherwise than it did:\n%s", control)
	}
}

func TestTheSummaryOfVersionsOpenOnABasisHasAHeaderOfItsOwnNamingTheTree(t *testing.T) {
	t.Parallel()
	basis := RenderNews(News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: basisGates(),
		Items: []NewsChange{specChanges(4)}})
	person := RenderNews(News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: newsGates(),
		Items: []NewsChange{specChanges(4)}})
	basisHeader := firstLine(basis)
	personHeader := firstLine(person)

	if !strings.Contains(basisHeader, " "+newsTree) {
		t.Errorf("the summary's header of versions open on a basis = %q, want it to name the tree %s", basisHeader, newsTree)
	}
	if basisHeader == personHeader {
		t.Errorf("the summary's header of versions open on a basis = %q, want it to differ from the person's approval header %q", basisHeader, personHeader)
	}
	if !strings.Contains(personHeader, " "+newsTree) {
		t.Errorf("the person's approval header = %q, want it to name the tree %s", personHeader, newsTree)
	}
}

func TestNewsOfAFirstVersionOpenOnABasisSaysNoPersonApprovedIt(t *testing.T) {
	t.Parallel()
	news := firstApprovalHolderNews()
	news.Gates = firstBasisGates()
	holder := RenderNews(news)
	t.Logf("the holder's news:\n%s", holder)
	if item, want := newsItem(t, holder, "The spec document (artifact-spec)"), "version 5, the first approved version; your phase took none before it. "+newsBasisSentence; !strings.Contains(item, want) {
		t.Errorf("the holder's item of a first version open on a basis = %q, want it to say %q", item, want)
	}

	summary := RenderNews(News{Audience: record.AudienceArchitect, Tree: newsTree, Steps: newsSteps, Gates: firstBasisGates(),
		Members: []NewsMember{{Issue: "LEGION-213", Phase: phase.Planning, State: NewsSentNow, Items: news.Items}}})
	t.Logf("the summary:\n%s", summary)
	if entry, want := newsItem(t, summary, "The spec document (artifact-spec)"), "version 5, the first approved version. "+newsBasisSentence; !strings.Contains(entry, want) {
		t.Errorf("the summary's entry of a first version open on a basis = %q, want it to say %q", entry, want)
	}
	if line, want := newsLine(t, summary, "- LEGION-213, in planning:"), "owed version 5 of the spec document, the first approved version; its phase took none before it"; !strings.Contains(line, want) {
		t.Errorf("the summary's line of the member owed a first version open on a basis = %q, want it to say %q", line, want)
	}
	for _, text := range []string{holder, summary} {
		if strings.Contains(text, "first version a person approved") || strings.Contains(text, "a person approved version 5") {
			t.Errorf("the news says a person approved version 5, which a basis opened:\n%s", text)
		}
	}
}

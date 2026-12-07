package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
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

// The root architect's summary of versions open on an ancestor's approval starts with a header
// of its own. It names the tree, as the header for a person's approval does.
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

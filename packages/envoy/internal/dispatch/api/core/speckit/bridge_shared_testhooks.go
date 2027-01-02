//go:build testhooks

package speckit

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const ArtifactByIDStatementForTest = ArtifactByIDStatement

var ArtifactMetadataForTest = ArtifactMetadata

var EveryReaderForTest = EveryReader

func NewParentChangeForTest(f ParentChangeFieldsForTest) *ParentChange {
	return &ParentChange{event: f.Event, parent: f.Parent}
}

func NewSpecFormDocumentForTest(f SpecFormDocumentFieldsForTest) *SpecFormDocument {
	return &SpecFormDocument{artifact: f.Artifact, Findings: f.Findings, SpecScope: f.SpecScope, version: f.Version}
}

func NewSpecFormResultForTest(f SpecFormResultFieldsForTest) *SpecFormResult {
	return &SpecFormResult{Documents: f.Documents}
}

func NewSpecScopeForTest(f SpecScopeFieldsForTest) *SpecScope {
	return &SpecScope{Root: f.Root, Scope: f.Scope}
}

type ParentChangeFieldsForTest struct {
	Event  int64
	Parent string
}

const ParentDepthCapForTest = ParentDepthCap

var ParentHistoryArrivalForTest = parentHistory.arrival

type ParentHistoryForTest = parentHistory

var ProjectNamedPeopleSQLForTest = projectNamedPeopleSQL

var RequestWithViewerForTest = RequestWithViewer

const SideQuestionWaitForTest = SideQuestionWait

type SpecFormDocumentFieldsForTest struct {
	Artifact  model.Artifact
	Findings  []SpecFormFinding
	SpecScope SpecScope
	Version   int
}

type SpecFormDocumentForTest = SpecFormDocument

type SpecFormErrorForTest = SpecFormError

type SpecFormFindingForTest = SpecFormFinding

const SpecFormFindingsHeldForTest = SpecFormFindingsHeld

var SpecFormRefusalBodyForTest = (*SpecFormRefusal).Body

func SpecFormRefusalFindingsForTest(v *SpecFormRefusal) []SpecFormFinding { return v.findings }

type SpecFormResultFieldsForTest struct {
	Documents []SpecFormDocument
}

var SpecFormResultRefusalForTest = SpecFormResult.Refusal

func SpecFormRootsForTest(v *SpecForm) []string { return v.Roots }

var SpecFormSpecFormOfForTest = SpecForm.SpecFormOf

type SpecFormSummaryForTest = SpecFormSummary

type SpecFormTermForTest = specFormTerm

type SpecFormUnreadForTest = specFormUnread

const SpecScopeCoveredForTest = specScopeCovered

type SpecScopeFieldsForTest struct {
	Root  *string
	Scope string
}

var WithHeldViewerForTest = WithHeldViewer

var WithRequestViewerForTest = WithRequestViewer

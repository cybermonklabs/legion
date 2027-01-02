//go:build testhooks

package speckit

import (
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

// What the tests of plain alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const ActReadForTest = ActRead

type ApprovedSpecDocumentFieldsForTest struct {
	Id      string
	Issue   string
	Name    string
	Terms   []specform.Term
	Version int
}

type ApprovedSpecDocumentForTest = ApprovedSpecDocument

var ContestedOfForTest = contestedOf

var DefinersOfForTest = definersOf

var DefinitionJoinsForTest = definitionJoins

var DefinitionJoinsQueryForTest = definitionJoinsQuery

type DefinitionOfForTest = definitionOf

func JoinOrderApprovedForTest(v *JoinOrder) *Moment { return &v.approved }

type JoinOrderForTest = JoinOrder

func MomentEventForTest(v *Moment) int64 { return v.event }

func NewApprovedSpecDocumentForTest(f ApprovedSpecDocumentFieldsForTest) *ApprovedSpecDocument {
	return &ApprovedSpecDocument{id: f.Id, issue: f.Issue, name: f.Name, terms: f.Terms, version: f.Version}
}

var OrderDefinitionsForTest = orderDefinitions

type ParentChangeForTest = ParentChange

var ParentHistoryAboveForTest = parentHistory.above

const ParentHistoryQueryForTest = parentHistoryQuery

func SpecFormDocumentFindingsForTest(v *SpecFormDocument) []SpecFormFinding { return v.Findings }

func SpecFormDocumentListForTest(v *SpecFormDocument) *SpecFormList { return &v.List }

func SpecFormResultDocumentsForTest(v *SpecFormResult) []SpecFormDocument { return v.Documents }

var SpecFormResultSummaryForTest = SpecFormResult.summary

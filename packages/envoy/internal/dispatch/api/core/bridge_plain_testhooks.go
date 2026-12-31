//go:build testhooks

package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform"
)

// What the tests of plain alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const ActReadForTest = ActRead

type AdviceAsksForTest = adviceAsks

type ApprovedSpecDocumentFieldsForTest struct {
	Id      string
	Issue   string
	Name    string
	Terms   []specform.Term
	Version int
}

type ApprovedSpecDocumentForTest = approvedSpecDocument

var ContestedOfForTest = contestedOf

var DefinersOfForTest = definersOf

var DefinitionJoinsForTest = definitionJoins

var DefinitionJoinsQueryForTest = definitionJoinsQuery

type DefinitionOfForTest = definitionOf

func JoinOrderApprovedForTest(v *joinOrder) *moment { return &v.approved }

type JoinOrderForTest = joinOrder

func MomentEventForTest(v *moment) int64 { return v.event }

func NewApprovedSpecDocumentForTest(f ApprovedSpecDocumentFieldsForTest) *approvedSpecDocument {
	return &approvedSpecDocument{id: f.Id, issue: f.Issue, name: f.Name, terms: f.Terms, version: f.Version}
}

var NewestReviewAsApprovalForTest = newestReviewAsApproval

var OrderDefinitionsForTest = orderDefinitions

type ParentChangeForTest = parentChange

var ParentHistoryAboveForTest = parentHistory.above

const ParentHistoryQueryForTest = parentHistoryQuery

var ReadDocumentBlocksForTest = readDocumentBlocks

var SessionWriteTypesForTest = sessionWriteTypes

var SessionWritesSinceHumanQueryForTest = sessionWritesSinceHumanQuery

func SpecFormDocumentFindingsForTest(v *specFormDocument) []SpecFormFinding { return v.Findings }

func SpecFormDocumentListForTest(v *specFormDocument) *SpecFormList { return &v.List }

func SpecFormResultDocumentsForTest(v *specFormResult) []specFormDocument { return v.Documents }

var SpecFormResultSummaryForTest = specFormResult.summary

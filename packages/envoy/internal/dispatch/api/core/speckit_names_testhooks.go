//go:build testhooks

package core

import (
	"context"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/speckit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// These names go when their last user names them in core/speckit.
type (
	ApprovedSpecDocumentFieldsForTest = speckit.ApprovedSpecDocumentFieldsForTest
	ApprovedSpecDocumentForTest       = speckit.ApprovedSpecDocumentForTest
	DefinitionOfForTest               = speckit.DefinitionOfForTest
	JoinOrderForTest                  = speckit.JoinOrderForTest
	ParentChangeFieldsForTest         = speckit.ParentChangeFieldsForTest
	ParentChangeForTest               = speckit.ParentChangeForTest
	ParentHistoryForTest              = speckit.ParentHistoryForTest
	SpecFormDocumentFieldsForTest     = speckit.SpecFormDocumentFieldsForTest
	SpecFormDocumentForTest           = speckit.SpecFormDocumentForTest
	SpecFormErrorForTest              = speckit.SpecFormErrorForTest
	SpecFormFieldsForTest             = speckit.SpecFormFieldsForTest
	SpecFormFindingForTest            = speckit.SpecFormFindingForTest
	SpecFormListForTest               = speckit.SpecFormListForTest
	SpecFormResultFieldsForTest       = speckit.SpecFormResultFieldsForTest
	SpecFormResultForTest             = speckit.SpecFormResultForTest
	SpecFormSummaryForTest            = speckit.SpecFormSummaryForTest
	SpecFormTermForTest               = speckit.SpecFormTermForTest
	SpecFormUnreadForTest             = speckit.SpecFormUnreadForTest
	SpecScopeFieldsForTest            = speckit.SpecScopeFieldsForTest
)

const (
	ActReadForTest               = speckit.ActReadForTest
	ArtifactByIDStatementForTest = speckit.ArtifactByIDStatementForTest
	AskReadersForTest            = speckit.AskReadersForTest
	ParentDepthCapForTest        = speckit.ParentDepthCapForTest
	ParentHistoryQueryForTest    = speckit.ParentHistoryQueryForTest
	SideQuestionWaitForTest      = speckit.SideQuestionWaitForTest
	SpecFormFindingsHeldForTest  = speckit.SpecFormFindingsHeldForTest
	SpecScopeCoveredForTest      = speckit.SpecScopeCoveredForTest
)

var (
	ApprovedSpecSystemNamesForTest   = speckit.ApprovedSpecSystemNamesForTest
	ArtifactMetadataForTest          = speckit.ArtifactMetadataForTest
	BlockTextContentForTest          = speckit.BlockTextContentForTest
	ContestedOfForTest               = speckit.ContestedOfForTest
	DefinersOfForTest                = speckit.DefinersOfForTest
	DefinitionJoinsForTest           = speckit.DefinitionJoinsForTest
	DefinitionJoinsQueryForTest      = speckit.DefinitionJoinsQueryForTest
	ErrNoRequestViewerForTest        = speckit.ErrNoRequestViewerForTest
	ErrViewerCallerMismatchForTest   = speckit.ErrViewerCallerMismatchForTest
	EveryReaderForTest               = speckit.EveryReaderForTest
	ListedWhereForTest               = speckit.ListedWhereForTest
	LockSpecTermsForTest             = speckit.LockSpecTermsForTest
	OrderDefinitionsForTest          = speckit.OrderDefinitionsForTest
	ParentHistoryAboveForTest        = speckit.ParentHistoryAboveForTest
	ParentHistoryArrivalForTest      = speckit.ParentHistoryArrivalForTest
	ProjectNamedPeopleSQLForTest     = speckit.ProjectNamedPeopleSQLForTest
	RequestWithViewerForTest         = speckit.RequestWithViewerForTest
	SnapshotViewerOfForTest          = speckit.SnapshotViewerOfForTest
	SpecFormAnswerForForTest         = speckit.SpecFormAnswerForForTest
	SpecFormApprovedSpecTextsForTest = speckit.SpecFormApprovedSpecTextsForTest
	SpecFormRefusalBodyForTest       = speckit.SpecFormRefusalBodyForTest
	SpecFormRefusalHeldToForTest     = speckit.SpecFormRefusalHeldToForTest
	SpecFormResultRefusalForTest     = speckit.SpecFormResultRefusalForTest
	SpecFormResultRefusingForTest    = speckit.SpecFormResultRefusingForTest
	SpecFormResultSummaryForForTest  = speckit.SpecFormResultSummaryForForTest
	SpecFormResultSummaryForTest     = speckit.SpecFormResultSummaryForTest
	SpecFormSpecFormOfForTest        = speckit.SpecFormSpecFormOfForTest
	WithHeldViewerForTest            = speckit.WithHeldViewerForTest
	WithRequestViewerForTest         = speckit.WithRequestViewerForTest
	WithoutPrefixForTest             = speckit.WithoutPrefixForTest
)

func JoinOrderApprovedForTest(v *speckit.JoinOrder) *speckit.Moment {
	return speckit.JoinOrderApprovedForTest(v)
}

func MomentEventForTest(v *speckit.Moment) int64 {
	return speckit.MomentEventForTest(v)
}

func NewApprovedSpecDocumentForTest(f speckit.ApprovedSpecDocumentFieldsForTest) *speckit.ApprovedSpecDocument {
	return speckit.NewApprovedSpecDocumentForTest(f)
}

func NewParentChangeForTest(f speckit.ParentChangeFieldsForTest) *speckit.ParentChange {
	return speckit.NewParentChangeForTest(f)
}

func NewSpecFormDocumentForTest(f speckit.SpecFormDocumentFieldsForTest) *speckit.SpecFormDocument {
	return speckit.NewSpecFormDocumentForTest(f)
}

func NewSpecFormForTest(f speckit.SpecFormFieldsForTest) *speckit.SpecForm {
	return speckit.NewSpecFormForTest(f)
}

func NewSpecFormResultForTest(f speckit.SpecFormResultFieldsForTest) *speckit.SpecFormResult {
	return speckit.NewSpecFormResultForTest(f)
}

func NewSpecScopeForTest(f speckit.SpecScopeFieldsForTest) *speckit.SpecScope {
	return speckit.NewSpecScopeForTest(f)
}

func SpecFormCarryBreaksFormFuncForTest(v speckit.SpecForm) func(context.Context, pgx.Tx, *model.AskApproval, model.AskApprovalDocument) (bool, error) {
	return speckit.SpecFormCarryBreaksFormFuncForTest(v)
}

func SpecFormDocumentFindingsForTest(v *speckit.SpecFormDocument) []speckit.SpecFormFinding {
	return speckit.SpecFormDocumentFindingsForTest(v)
}

func SpecFormDocumentListForTest(v *speckit.SpecFormDocument) *speckit.SpecFormList {
	return speckit.SpecFormDocumentListForTest(v)
}

func SpecFormRefusalFindingsForTest(v *speckit.SpecFormRefusal) []speckit.SpecFormFinding {
	return speckit.SpecFormRefusalFindingsForTest(v)
}

func SpecFormResultDocumentsForTest(v *speckit.SpecFormResult) []speckit.SpecFormDocument {
	return speckit.SpecFormResultDocumentsForTest(v)
}

func SpecFormRootsForTest(v *speckit.SpecForm) []string {
	return speckit.SpecFormRootsForTest(v)
}

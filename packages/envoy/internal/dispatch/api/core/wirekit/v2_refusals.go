package wirekit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	IssueClosedRefusal         = apicode.Refusal{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed}
	OwnerBusyRefusal           = apicode.Refusal{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull}
	PostDeletedRefusal         = apicode.Refusal{Condition: apicode.PostWithdrawn, Code: apicode.PostDeleted}
	ValuePastBoundRefusal      = apicode.Refusal{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded}
	ValueInvalidRefusal        = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}
	ArtifactNotDocumentRefusal = apicode.Refusal{Condition: apicode.ArtifactNotDocument, Code: apicode.NotDocument}

	AnchorInvalidRefusal         = apicode.Refusal{Condition: apicode.AnchorInvalid, Code: apicode.InvalidAnchor}
	EnvoyUnreachableRefusal      = apicode.Refusal{Condition: apicode.EnvoyUnreachable, Code: apicode.EnvoyUnavailable}
	envoyRefillingRefusal        = apicode.Refusal{Condition: apicode.EnvoyListRefilling, Code: apicode.EnvoyRefilling}
	BearerNamesNoSessionRefusal  = apicode.Refusal{Condition: apicode.BearerNamesNoSession, Code: apicode.ActorKind}
	ActingSessionMismatchRefusal = apicode.Refusal{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch}
	AssigneeNotSignedInRefusal   = apicode.Refusal{Condition: apicode.AssigneeNotSignedIn, Code: apicode.AssigneeNotAllowed}
	GitHubReadFailedRefusal      = apicode.Refusal{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable}
	RefPrefixAmbiguousRefusal    = apicode.Refusal{Condition: apicode.RefPrefixAmbiguous, Code: apicode.IDAmbiguous}

	IssueStatusInvalidRefusal = apicode.Refusal{Condition: apicode.IssueStatusInvalid, Code: apicode.InvalidStatus}

	ReasonMissingRefusal         = apicode.Refusal{Condition: apicode.ReasonMissing, Code: apicode.ReasonRequired}
	QueryProjectMalformedRefusal = apicode.Refusal{Condition: apicode.QueryProjectMalformed, Code: apicode.InvalidProject}
	DocumentDeletedRefusal       = apicode.Refusal{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted}
)

func EnvoyListenerRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, EnvoyUnreachableRefusal, envoyRefillingRefusal)
}

func UnsubscribeRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return EnvoyListenerRefusals(append(more,
		apicode.Refusal{Condition: apicode.UnsubscribeFromEarlierPage, Code: apicode.EarlierPageRefused},
		apicode.Refusal{Condition: apicode.TopicNotRemovable, Code: apicode.NotRemovable},
		apicode.Refusal{Condition: apicode.SessionNotSubscribed, Code: apicode.SubscriberNotFound},
	)...)
}

var (
	DocumentServiceDownRefusal   = apicode.Refusal{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable}
	documentUnloadableRefusal    = apicode.Refusal{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable}
	DocumentNewerContentRefusal  = apicode.Refusal{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent}
	DocumentPointerBrokenRefusal = apicode.Refusal{Condition: apicode.DocumentPointerBroken, Code: apicode.InvalidMarkdown}
	documentOutsideSchemaRefusal = apicode.Refusal{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema}
)

// SelectedPlanRefusals adds the refusals of a write or a read that reads the plan version its
// issue's workflow selected. That read answers for the version's text too, so a caller also adds
// StoredVersionRefusals where it renders the version's blocks, DocumentRefusals where it asks the
// document service as well, and DocumentNewerContentRefusal alone where it only admits the version.
func SelectedPlanRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more,
		apicode.Refusal{Condition: apicode.SelectedPlanVersionMissing, Code: apicode.NotFound},
		apicode.Refusal{Condition: apicode.SelectedPlanMalformed, Code: apicode.InvalidMarkdown},
	)
}

// StoredVersionRefusals adds the refusals of a read that renders a stored version of a document.
func StoredVersionRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, DocumentNewerContentRefusal, documentOutsideSchemaRefusal, DocumentPointerBrokenRefusal)
}

var FormNotServedAtACutRefusal = apicode.Refusal{Condition: apicode.FormNotServedAtACut, Code: apicode.AsOfNotServed}

func DocumentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return StoredVersionRefusals(append(more, DocumentServiceDownRefusal, documentUnloadableRefusal)...)
}

var (
	RetiredDocumentWrittenRefusal  = apicode.Refusal{Condition: apicode.RetiredDocumentWritten, Code: apicode.DocumentRetired}
	RetiredDecisionsWrittenRefusal = apicode.Refusal{Condition: apicode.RetiredDecisionsDocumentWritten, Code: apicode.DecisionsAreNodes}
)

func RetiredWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, RetiredDocumentWrittenRefusal, RetiredDecisionsWrittenRefusal)
}

func PlanDocumentWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more,
		apicode.Refusal{Condition: apicode.PlanDocumentWriterNotHolder, Code: apicode.RunReportForbidden},
		apicode.Refusal{Condition: apicode.PlanDocumentGrantStale, Code: apicode.RunReportConflict},
		ProjectNotCoveredRefusal,
	)
}

var (
	markdownRefusedRefusal       = apicode.Refusal{Condition: apicode.MarkdownRefused, Code: apicode.InvalidMarkdown}
	AskBlockRefusedRefusal       = apicode.Refusal{Condition: apicode.AskBlockRefused, Code: apicode.InvalidAskBlock}
	AnsweredAskKeptRefusal       = apicode.Refusal{Condition: apicode.AnsweredAskBlockDropped, Code: apicode.AnsweredAskKept}
	CiCheckRuleBrokenRefusal     = apicode.Refusal{Condition: apicode.CICheckRuleBroken, Code: apicode.InvalidCICheck}
	CheckBranchesInvalidRefusal  = apicode.Refusal{Condition: apicode.CheckBranchesInvalid, Code: apicode.InvalidCheckBranches}
	DocumentPastSizeBoundRefusal = apicode.Refusal{Condition: apicode.BodyTooLarge, Code: apicode.CapExceededTooLarge}

	TargetMissingRefusal         = apicode.Refusal{Condition: apicode.TargetMissing, Code: apicode.TargetNotFound}
	QuoteAmbiguousRefusal        = apicode.Refusal{Condition: apicode.QuoteAmbiguous, Code: apicode.TargetAmbiguous}
	AnchorDocumentMissingRefusal = apicode.Refusal{Condition: apicode.DocumentMissing, Code: apicode.NotFound}
	AnchorBlockChangedRefusal    = apicode.Refusal{Condition: apicode.AnchorBlockChanged, Code: apicode.AnchorOrphaned}
	EditLostRefusal              = apicode.Refusal{Condition: apicode.EditLost, Code: apicode.EditLostToConcurrentChange}
)

func MarkdownWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, markdownRefusedRefusal, AskBlockRefusedRefusal, CiCheckRuleBrokenRefusal, CheckBranchesInvalidRefusal,
		DocumentPastSizeBoundRefusal)
}

func DocumentContentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return DocumentRefusals(append(MarkdownWriteRefusals(more...), RetiredDocumentWrittenRefusal)...)
}

func AnchorRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return DocumentRefusals(append(more, RetiredDocumentWrittenRefusal, TargetMissingRefusal, QuoteAmbiguousRefusal, DocumentPastSizeBoundRefusal,
		apicode.Refusal{Condition: apicode.AnchorMarkMissing, Code: apicode.AnchorMissing}, DocumentDeletedRefusal)...)
}

func AnchorRefusalAnswers() []routing.StatusBody {
	return []routing.StatusBody{{Status: http.StatusConflict, Body: AmbiguousTargetError{}}}
}

var (
	SessionIDMalformedRefusal = apicode.Refusal{Condition: apicode.SessionIDMalformed, Code: apicode.InvalidSessionID}

	PointerIndexOwedRefusal = apicode.Refusal{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed}
)

var (
	documentOfIssueRefusal        = apicode.Refusal{Condition: apicode.DocumentOfIssue, Code: apicode.ArtifactLinked}
	documentOfConversationRefusal = apicode.Refusal{Condition: apicode.DocumentOfConversation, Code: apicode.ArtifactAgentOwned}
)

func ProjectDocumentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, DocumentMissingRefusal, documentOfIssueRefusal, documentOfConversationRefusal)
}

var (
	earlierPageRefusedRefusal = apicode.Refusal{Condition: apicode.EarlierPageWrite, Code: apicode.EarlierPageRefused}
	deletedSinceReadRefusal   = apicode.Refusal{Condition: apicode.DeletedSinceRead, Code: apicode.DocumentDeletedSinceRead}
	deleteCountNotReadRefusal = apicode.Refusal{Condition: apicode.DeleteCountAboveDocument, Code: apicode.DeleteCountNotRead}
)

var (
	DocumentPreconditionRefusal = apicode.Refusal{Condition: apicode.RevisionMoved, Code: apicode.PreconditionFailed}
	RevisionMissingRefusal      = apicode.Refusal{Condition: apicode.RevisionMissing, Code: apicode.PreconditionRequired}
	DocumentLiveRefusal         = apicode.Refusal{Condition: apicode.DocumentOpenInRoom, Code: apicode.DocumentLive}
)

// StaleContentRefusals adds the refusals of a write of a caller's content whose delete_count is
// not the document's: an earlier page's, a count below the document's and a count above it.
func StaleContentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, earlierPageRefusedRefusal, deletedSinceReadRefusal, deleteCountNotReadRefusal)
}

func DocumentWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return DocumentRefusals(RetiredWriteRefusals(more...)...)
}

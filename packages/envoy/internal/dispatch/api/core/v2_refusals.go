package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	IssueClosedRefusal         = apicode.Refusal{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed}
	OwnerBusyRefusal           = apicode.Refusal{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull}
	PostDeletedRefusal         = apicode.Refusal{Condition: apicode.PostWithdrawn, Code: apicode.PostDeleted}
	ValuePastBoundRefusal      = apicode.Refusal{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded}
	ArtifactNotDocumentRefusal = apicode.Refusal{Condition: apicode.ArtifactNotDocument, Code: apicode.NotDocument}

	anchorInvalidRefusal         = apicode.Refusal{Condition: apicode.AnchorInvalid, Code: apicode.InvalidAnchor}
	EnvoyUnreachableRefusal      = apicode.Refusal{Condition: apicode.EnvoyUnreachable, Code: apicode.EnvoyUnavailable}
	envoyRefillingRefusal        = apicode.Refusal{Condition: apicode.EnvoyListRefilling, Code: apicode.EnvoyRefilling}
	BearerNamesNoSessionRefusal  = apicode.Refusal{Condition: apicode.BearerNamesNoSession, Code: apicode.ActorKind}
	ActingSessionMismatchRefusal = apicode.Refusal{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch}
	AssigneeNotSignedInRefusal   = apicode.Refusal{Condition: apicode.AssigneeNotSignedIn, Code: apicode.AssigneeNotAllowed}
	GitHubReadFailedRefusal      = apicode.Refusal{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable}
	RefPrefixAmbiguousRefusal    = apicode.Refusal{Condition: apicode.RefPrefixAmbiguous, Code: apicode.IDAmbiguous}

	IssueStatusInvalidRefusal    = apicode.Refusal{Condition: apicode.IssueStatusInvalid, Code: apicode.InvalidStatus}
	RankInvalidRefusal           = apicode.Refusal{Condition: apicode.RankInvalid, Code: apicode.RankInput}
	ReasonMissingRefusal         = apicode.Refusal{Condition: apicode.ReasonMissing, Code: apicode.ReasonRequired}
	QueryProjectMalformedRefusal = apicode.Refusal{Condition: apicode.QueryProjectMalformed, Code: apicode.InvalidProject}
	DocumentDeletedRefusal       = apicode.Refusal{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted}
	earlierPageRefusedRefusal    = apicode.Refusal{Condition: apicode.EarlierPageWrite, Code: apicode.EarlierPageRefused}
	deletedSinceReadRefusal      = apicode.Refusal{Condition: apicode.DeletedSinceRead, Code: apicode.DocumentDeletedSinceRead}
	deleteCountNotReadRefusal    = apicode.Refusal{Condition: apicode.DeleteCountAboveDocument, Code: apicode.DeleteCountNotRead}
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
	DocumentOutsideSchemaRefusal = apicode.Refusal{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema}
)

// SelectedPlanRefusals adds the refusals of a write or a read that reads the plan version its
// issue's workflow selected. A caller that declares no DocumentRefusals adds
// DocumentNewerContentRefusal and DocumentOutsideSchemaRefusal, which the same read answers.
func SelectedPlanRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more,
		apicode.Refusal{Condition: apicode.SelectedPlanVersionMissing, Code: apicode.NotFound},
		apicode.Refusal{Condition: apicode.SelectedPlanMalformed, Code: apicode.InvalidMarkdown},
	)
}

// StoredVersionRefusals adds the refusals of a read that renders a stored version of a document.
func StoredVersionRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, DocumentNewerContentRefusal, DocumentOutsideSchemaRefusal, DocumentPointerBrokenRefusal)
}

var FormNotServedAtACutRefusal = apicode.Refusal{Condition: apicode.FormNotServedAtACut, Code: apicode.AsOfNotServed}

func DocumentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, DocumentServiceDownRefusal, documentUnloadableRefusal, DocumentNewerContentRefusal, DocumentOutsideSchemaRefusal)
}

var (
	retiredDocumentWrittenRefusal  = apicode.Refusal{Condition: apicode.RetiredDocumentWritten, Code: apicode.DocumentRetired}
	RetiredDecisionsWrittenRefusal = apicode.Refusal{Condition: apicode.RetiredDecisionsDocumentWritten, Code: apicode.DecisionsAreNodes}
)

func RetiredWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, retiredDocumentWrittenRefusal, RetiredDecisionsWrittenRefusal)
}

// StaleContentRefusals adds the refusals of a write of a caller's content whose delete_count is
// not the document's: an earlier page's, a count below the document's and a count above it.
func StaleContentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, earlierPageRefusedRefusal, deletedSinceReadRefusal, deleteCountNotReadRefusal)
}

func DocumentWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return DocumentRefusals(RetiredWriteRefusals(more...)...)
}

func PlanDocumentWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more,
		apicode.Refusal{Condition: apicode.PlanDocumentWriterNotHolder, Code: apicode.RunReportForbidden},
		apicode.Refusal{Condition: apicode.PlanDocumentGrantStale, Code: apicode.RunReportConflict},
		apicode.Refusal{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
	)
}

var (
	markdownRefusedRefusal       = apicode.Refusal{Condition: apicode.MarkdownRefused, Code: apicode.InvalidMarkdown}
	AskBlockRefusedRefusal       = apicode.Refusal{Condition: apicode.AskBlockRefused, Code: apicode.InvalidAskBlock}
	AnsweredAskKeptRefusal       = apicode.Refusal{Condition: apicode.AnsweredAskBlockDropped, Code: apicode.AnsweredAskKept}
	CiCheckRuleBrokenRefusal     = apicode.Refusal{Condition: apicode.CICheckRuleBroken, Code: apicode.InvalidCICheck}
	CheckBranchesInvalidRefusal  = apicode.Refusal{Condition: apicode.CheckBranchesInvalid, Code: apicode.InvalidCheckBranches}
	DocumentPastSizeBoundRefusal = apicode.Refusal{Condition: apicode.DocumentPastSizeBound, Code: apicode.CapExceededTooLarge}
	DocumentLiveRefusal          = apicode.Refusal{Condition: apicode.DocumentOpenInRoom, Code: apicode.DocumentLive}
	TargetMissingRefusal         = apicode.Refusal{Condition: apicode.TargetMissing, Code: apicode.TargetNotFound}
	QuoteAmbiguousRefusal        = apicode.Refusal{Condition: apicode.QuoteAmbiguous, Code: apicode.TargetAmbiguous}
	AnchorDocumentMissingRefusal = apicode.Refusal{Condition: apicode.AnchorDocumentMissing, Code: apicode.NotFound}
	EditLostRefusal              = apicode.Refusal{Condition: apicode.EditLost, Code: apicode.EditLostToConcurrentChange}
)

func MarkdownWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, markdownRefusedRefusal, AskBlockRefusedRefusal, CiCheckRuleBrokenRefusal, CheckBranchesInvalidRefusal,
		DocumentPastSizeBoundRefusal)
}

func DocumentContentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return DocumentRefusals(append(MarkdownWriteRefusals(more...), retiredDocumentWrittenRefusal)...)
}

func anchorRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return DocumentRefusals(append(more, retiredDocumentWrittenRefusal, TargetMissingRefusal, QuoteAmbiguousRefusal, DocumentPastSizeBoundRefusal,
		apicode.Refusal{Condition: apicode.AnchorMarkMissing, Code: apicode.AnchorMissing}, DocumentDeletedRefusal)...)
}

func AnchorRefusalAnswers() []RouteAnswer {
	return []RouteAnswer{{Status: http.StatusConflict, Body: AmbiguousTargetError{}}}
}

func UploadPreconditionRefusalAnswers() []RouteAnswer {
	return []RouteAnswer{{Status: http.StatusConflict, Body: EditPreconditionError{}}}
}

var (
	SessionIDMalformedRefusal = apicode.Refusal{Condition: apicode.SessionIDMalformed, Code: apicode.InvalidSessionID}
)

var (
	documentOfIssueRefusal        = apicode.Refusal{Condition: apicode.DocumentOfIssue, Code: apicode.ArtifactLinked}
	documentOfConversationRefusal = apicode.Refusal{Condition: apicode.DocumentOfConversation, Code: apicode.ArtifactAgentOwned}
)

func ProjectDocumentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, DocumentMissingRefusal, documentOfIssueRefusal, documentOfConversationRefusal)
}

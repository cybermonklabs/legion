package wirekit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	PostDeletedRefusal = apicode.Refusal{Condition: apicode.PostWithdrawn, Code: apicode.PostDeleted}

	AnchorInvalidRefusal        = apicode.Refusal{Condition: apicode.AnchorInvalid, Code: apicode.InvalidAnchor}
	EnvoyUnreachableRefusal     = apicode.Refusal{Condition: apicode.EnvoyUnreachable, Code: apicode.EnvoyUnavailable}
	envoyRefillingRefusal       = apicode.Refusal{Condition: apicode.EnvoyListRefilling, Code: apicode.EnvoyRefilling}
	BearerNamesNoSessionRefusal = apicode.Refusal{Condition: apicode.BearerNamesNoSession, Code: apicode.ActorKind}
	AssigneeNotSignedInRefusal  = apicode.Refusal{Condition: apicode.AssigneeNotSignedIn, Code: apicode.AssigneeNotAllowed}
	GitHubReadFailedRefusal     = apicode.Refusal{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable}
	RefPrefixAmbiguousRefusal   = apicode.Refusal{Condition: apicode.RefPrefixAmbiguous, Code: apicode.IDAmbiguous}

	ReasonMissingRefusal         = apicode.Refusal{Condition: apicode.ReasonMissing, Code: apicode.ReasonRequired}
	QueryProjectMalformedRefusal = apicode.Refusal{Condition: apicode.QueryProjectMalformed, Code: apicode.InvalidProject}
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

var FormNotServedAtACutRefusal = apicode.Refusal{Condition: apicode.FormNotServedAtACut, Code: apicode.AsOfNotServed}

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
		apicode.ProjectNotCoveredRefusal,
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
	return apicode.DocumentRefusals(append(MarkdownWriteRefusals(more...), RetiredDocumentWrittenRefusal)...)
}

func AnchorRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return apicode.DocumentRefusals(append(more, RetiredDocumentWrittenRefusal, TargetMissingRefusal, QuoteAmbiguousRefusal, DocumentPastSizeBoundRefusal,
		apicode.Refusal{Condition: apicode.AnchorMarkMissing, Code: apicode.AnchorMissing}, apicode.DocumentDeletedRefusal)...)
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
	return append(more, apicode.DocumentMissingRefusal, documentOfIssueRefusal, documentOfConversationRefusal)
}

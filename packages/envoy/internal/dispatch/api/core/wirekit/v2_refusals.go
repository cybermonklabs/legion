package wirekit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	PostDeletedRefusal = apicode.Refusal{Condition: apicode.PostWithdrawn, Code: apicode.PostDeleted}

	AnchorInvalidRefusal        = apicode.Refusal{Condition: apicode.AnchorInvalid, Code: apicode.InvalidAnchor}
	envoyRefillingRefusal       = apicode.Refusal{Condition: apicode.EnvoyListRefilling, Code: apicode.EnvoyRefilling}
	BearerNamesNoSessionRefusal = apicode.Refusal{Condition: apicode.BearerNamesNoSession, Code: apicode.ActorKind}
	AssigneeNotSignedInRefusal  = apicode.Refusal{Condition: apicode.AssigneeNotSignedIn, Code: apicode.AssigneeNotAllowed}
	GitHubReadFailedRefusal     = apicode.Refusal{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable}
	RefPrefixAmbiguousRefusal   = apicode.Refusal{Condition: apicode.RefPrefixAmbiguous, Code: apicode.IDAmbiguous}

	ReasonMissingRefusal         = apicode.Refusal{Condition: apicode.ReasonMissing, Code: apicode.ReasonRequired}
	QueryProjectMalformedRefusal = apicode.Refusal{Condition: apicode.QueryProjectMalformed, Code: apicode.InvalidProject}
)

func EnvoyListenerRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, apicode.EnvoyUnreachableRefusal, envoyRefillingRefusal)
}

func UnsubscribeRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return EnvoyListenerRefusals(append(more,
		apicode.Refusal{Condition: apicode.UnsubscribeFromEarlierPage, Code: apicode.EarlierPageRefused},
		apicode.Refusal{Condition: apicode.TopicNotRemovable, Code: apicode.NotRemovable},
		apicode.Refusal{Condition: apicode.SessionNotSubscribed, Code: apicode.SubscriberNotFound},
	)...)
}

var FormNotServedAtACutRefusal = apicode.Refusal{Condition: apicode.FormNotServedAtACut, Code: apicode.AsOfNotServed}

func RetiredWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, apicode.RetiredDocumentWrittenRefusal, apicode.RetiredDecisionsWrittenRefusal)
}

var (
	AnsweredAskKeptRefusal       = apicode.Refusal{Condition: apicode.AnsweredAskBlockDropped, Code: apicode.AnsweredAskKept}
	AnchorDocumentMissingRefusal = apicode.Refusal{Condition: apicode.DocumentMissing, Code: apicode.NotFound}
)

func AnchorRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return apicode.DocumentRefusals(append(more, apicode.RetiredDocumentWrittenRefusal, apicode.TargetMissingRefusal, apicode.QuoteAmbiguousRefusal, apicode.DocumentPastSizeBoundRefusal,
		apicode.Refusal{Condition: apicode.AnchorMarkMissing, Code: apicode.AnchorMissing}, apicode.DocumentDeletedRefusal)...)
}

func AnchorRefusalAnswers() []routing.StatusBody {
	return []routing.StatusBody{{Status: http.StatusConflict, Body: displaymodel.AmbiguousTargetError{}}}
}

var SessionIDMalformedRefusal = apicode.Refusal{Condition: apicode.SessionIDMalformed, Code: apicode.InvalidSessionID}

var (
	documentOfIssueRefusal        = apicode.Refusal{Condition: apicode.DocumentOfIssue, Code: apicode.ArtifactLinked}
	documentOfConversationRefusal = apicode.Refusal{Condition: apicode.DocumentOfConversation, Code: apicode.ArtifactAgentOwned}
)

func ProjectDocumentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, apicode.DocumentMissingRefusal, documentOfIssueRefusal, documentOfConversationRefusal)
}

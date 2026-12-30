package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var (
	documentOfIssueRefusal        = apicode.Refusal{Condition: apicode.DocumentOfIssue, Code: apicode.ArtifactLinked}
	documentOfConversationRefusal = apicode.Refusal{Condition: apicode.DocumentOfConversation, Code: apicode.ArtifactAgentOwned}
)

func projectDocumentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, core.DocumentMissingRefusal, documentOfIssueRefusal, documentOfConversationRefusal)
}

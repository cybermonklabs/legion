package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var RoutePostV1ArtifactsIdComments = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/comments",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Comment on a document or one of its quotes. An issue's document, its decisions document included, is 400 ARTIFACT_LINKED whether or not it is retired, naming its issue's routes: comment on it through POST /api/v1/issues/{key}/comments. A reply names the comment it answers in reply_to, and one block of it in reply_to_block. " + core.CommentQuoteDescription() + " A reply to a deleted comment is 409 POST_DELETED: a withdrawn post takes no new text. visibility is taken as POST /api/v1/issues/{key}/comments takes it, with the same refusals: project, the default, writes the comment as every comment is written; author is refused 400 VISIBILITY_NOT_ADMITTED, naming the kind comment, and 403 AUTHOR_NAMES_NOBODY on a credential that proves no author, the deployment's shared bearer; any other word is 400 INVALID_ATTRIBUTE_VALUE; and each refusal stores nothing. A comment on a quote of a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing. A reply to a thread on a quote of a retired document is taken, and writes nothing into the document. " + core.CommentPartiesDescription +
		" " + issuekit.LimitedCommentMentionDescription + " " + core.BlockRangeAnchorDescription +
		" This route creates comments and suggestions. The document must not belong to an issue or to an " +
		"agent conversation.",
	Recovery: func(s *core.Server) core.RecoveryRoute {
		return core.RecoverableWrite[core.CommentRecovery]{Write: (&Server{Server: s}).createArtifactComment, Replay: conversationkit.Of(s).ReplayComment}.On(s)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/artifacts/{id}/comments"),
	WriteClass: routing.ScopeProject,
	Delegation: routing.DelegationDocumentComment,
	ID:         &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: conversationkit.CommentWriteResponse{}, Request: core.CommentInput{}, Advice: displaymodel.WriteAdvice{},
	},
})

package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/comments", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Comment on a project document or one of its quotes, " +
			"a bearer naming its session in actor. " + core.CommentPartiesDescription + " " +
			issuekit.LimitedCommentMentionDescription + "A reply names the " +
			"comment it answers in reply_to, and a suggestion replace_with proposes text for its anchored quote. " +
			"Where that text is one line that opens with the list and quote markers that the quote names, the comment stores " +
			"it without them; 400 INVALID_OP if the quote names the list item's own marker and nothing is left, or if what " +
			"is left opens with that marker. Any other text, a blockquote's marker alone too, is stored as it was sent. Answers " +
			"201 the comment with ask_waiting_on beside it (a project document's comment carries no advice); a repeat " +
			"under its Idempotency-Key answers the comment as it stands, its owed mentions sent again. 400 " +
			"INVALID_COMMENT for an empty body on a comment that carries no suggestion, 400 CAP_EXCEEDED " +
			"past a bound, 400 ARTIFACT_LINKED for an issue's document, 400 ARTIFACT_AGENT_OWNED for a conversation's file, " +
			"404 ARTIFACT_NOT_FOUND. " + core.BlockRangeAnchorDescription + core.CommentQuoteDescription(),
		Recovery: core.RecoverableWrite[core.CommentRecovery]{Write: (&Server{Server: s}).createArtifactCommentV2, Replay: conversationkit.Of(s).ReplayComment}.On(s),
		Resource: "comments", Kind: routing.KindCollection, Key: "{id}",
		Body:       routing.RequestBody{Kind: routing.BodyJSON, Type: core.CommentInput{}},
		Shape:      core.RouteShape{Status: http.StatusCreated, Response: core.CommentWriteResponse{}, Advice: displaymodel.WriteAdvice{}, Refusals: core.AnchorRefusalAnswers()},
		Delegation: routing.DelegationDocumentComment,
		Scope:      routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		IDs:      documentkit.V2DocumentIDs(),
		Refusals: conversationkit.CommentWriteRefusals(core.ProjectDocumentRefusals(core.AnchorDocumentMissingRefusal, core.AnchorBlockChangedRefusal)...),
	}
})

package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Undo: goingapi.Undo{Method: http.MethodDelete, Pattern: "/comments/{id}", Compare: []string{"body", "edited_at"},
			Held: map[string]goingapi.Undo{"suggestion": {Method: http.MethodPut, Pattern: "/comments/{id}/state", Body: map[string]any{"state": "rejected"},
				Compare: []string{"body", "edited_at", "suggestion"}}}},
			Records: map[string]string{"reply_to": "GET /artifacts/{id}/comments", "ask_id": "GET /artifacts/{id}/asks"}, Row: "Comment on", Words: goingkit.GoingCommentWords, Example: "leave a comment on the project charter document"},

		Method: http.MethodPost, Pattern: "/artifacts/{id}/comments", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Comment on a project document or one of its quotes, " +
			"a bearer naming its session in actor. " + core.CommentPartiesDescription + " " +
			issuekit.LimitedCommentMentionDescription + "A reply names the " +
			"comment it answers in reply_to, and a suggestion replace_with proposes text for its anchored quote. Answers " +
			"201 the comment with ask_waiting_on beside it (a project document's comment carries no advice); a repeat " +
			"under its Idempotency-Key answers the comment as it stands, its owed mentions sent again. 400 " +
			"INVALID_COMMENT for an empty body on a comment that carries no suggestion, 400 CAP_EXCEEDED " +
			"past a bound, 400 ARTIFACT_LINKED for an issue's document, 400 ARTIFACT_AGENT_OWNED for a conversation's file, " +
			"404 ARTIFACT_NOT_FOUND. " + core.BlockRangeAnchorDescription + core.CommentQuoteDescription(),
		Recovery: core.RecoverableWrite[core.CommentRecovery]{Write: (&Server{Server: s}).createArtifactCommentV2, Replay: conversationkit.Of(s).ReplayComment}.On(s),
		Resource: "comments", Kind: routing.KindCollection, Key: "{id}",
		Body:       routing.RequestBody{Kind: routing.BodyJSON, Type: core.CommentInput{}},
		Shape:      core.RouteShape{Status: http.StatusCreated, Response: core.CommentWriteResponse{}, Advice: displaymodel.WriteAdvice{}, Refusals: append(core.AnchorRefusalAnswers(), documentkit.UploadPreconditionRefusalAnswers()...)},
		Delegation: routing.DelegationDocumentComment,
		Scope:      routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		IDs:      documentkit.V2DocumentIDs(),
		Refusals: conversationkit.CommentWriteRefusals(core.ProjectDocumentRefusals(core.AnchorDocumentMissingRefusal, core.AnchorBlockChangedRefusal, documentkit.DocumentPreconditionRefusal)...),
	}
})

package conversations

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Row: "Set the state of", Arms: []goingapi.Arm{
			{Value: "accepted", Own: goingapi.OwnReview, Example: "accept the suggestion about the timeout"}, {Value: "open", Example: "reopen the thread about caching"},
			{Value: "rejected", Own: goingapi.OwnReview, Example: "reject the suggested wording in the spec"}, {Value: "resolved", Example: "mark the thread on the export limits as resolved"},
		}},

		Method: http.MethodPut, Pattern: "/comments/{id}/state", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Move a comment's thread to a state, its body by state. {state: resolved} resolves it, for any " +
			"caller, a bearer naming its session in actor; it is also how a suggestion that can no longer be accepted or " +
			"rejected is closed. {state: open} reopens a resolved thread root (a reply or an ask thread's comment is " +
			"400 INVALID_COMMENT, whatever its own state). {state: accepted} accepts a suggestion: its replacement is " +
			"applied to the live document and a version is named after the comment, and the answer carries lost, whether " +
			"the document already lacks the accepted text (null when the check reached no verdict); an anchor the document no longer " +
			"holds is recorded orphaned and refused. {state: rejected} rejects a suggestion and removes its mark. Each " +
			"of open, accepted and rejected records its writer: a session names itself in actor where its credential " +
			"proves none; a person's own credential - a browser cookie, or a personal token holding the person scope - " +
			"is that person and names nothing. Accepting an unanchored suggestion, and accepting or rejecting a comment " +
			"with no suggestion, are 400 INVALID_SUGGESTION. " +
			"Accepting, rejecting or resolving a suggestion already accepted or rejected is 409 ALREADY_ACTIONED, but for " +
			"the body equal to its state from the writer who decided it, whoever has resolved its thread since. A " +
			"body equal to the comment's present state, from the caller who set it, answers 200 and writes nothing (an " +
			"accept's answer with lost null), and {state: resolved} on a decided suggestion is such a body from the " +
			"writer who last resolved its thread, as its accept or reject does; an open thread records no setter, so a " +
			"body of open on an open thread writes nothing whoever sends it. Answers the comment; 400 STATE_INVALID " +
			"for any other state, 409 ISSUE_CLOSED on a closed issue for every body but one that writes nothing and a " +
			"resolve of a decided suggestion. 404 COMMENT_NOT_FOUND " +
			"for an id no comment has and, before every rule over what the comment holds, for a comment the caller may " +
			"not read, which changes nothing: one of a project it does not read, or of an agent's conversation that " +
			"the conversation's rule does not let it read.",
		Handler:  (&Server{Server: s}).putCommentStateV2,
		Resource: "state", Kind: routing.KindState,
		Body: routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{
			"open":     reflect.TypeFor[CommentStateInput](),
			"resolved": reflect.TypeFor[ResolveCommentStateInput](),
			"accepted": reflect.TypeFor[CommentStateInput](),
			"rejected": reflect.TypeFor[CommentStateInput](),
		}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: displaymodel.ShapedComment{},
			Also:     []routing.StatusBody{{Status: http.StatusOK, Body: AcceptedComment{}}},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.EditLostError{}}},
		},
		Delegation: routing.DelegationResolve, DelegationState: "resolved",
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathComment, HidesRow: missingCommentV2,
		IDs: V2CommentIDs(),
		Reread: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
			(&Server{Server: s}).rereadComment(arg0, arg1, arg2, arg3, arg4)
		},
		Refusals: core.DocumentContentRefusals(core.PlanDocumentWriteRefusals(
			core.UndeclaredKeyRefusal, CorrectionOfDirectRefusal, core.OwnerBusyRefusal, CommentMissingRefusal, commentDocumentMissingRefusal, conversationkit.CommentInvalidRefusal, core.IssueClosedRefusal, core.PostDeletedRefusal, core.DocumentDeletedRefusal,
			core.EditLostRefusal, core.PointerIndexOwedRefusal,
			apicode.Refusal{Condition: apicode.SuggestionActionInvalid, Code: apicode.InvalidSuggestion},
			apicode.Refusal{Condition: apicode.SuggestionDecided, Code: apicode.AlreadyActioned},
			apicode.Refusal{Condition: apicode.SuggestionMarkGone, Code: apicode.AnchorOrphaned},
			apicode.Refusal{Condition: apicode.AcceptRefused, Code: apicode.InvalidOp},
			core.RetiredDecisionsWrittenRefusal,
		)...),
	}
})

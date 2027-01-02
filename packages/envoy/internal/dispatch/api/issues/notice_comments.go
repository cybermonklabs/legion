package issues

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/dispatchbody"
	legionops "github.com/sjawhar/envoy/dispatchops/legion"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// noticeCommentInput is the body of the public address. Its published schema keeps this name.
type noticeCommentInput legionops.NoticeCommentInput

var _ routing.JSONBodyValidator = (*noticeCommentInput)(nil)

func (input *noticeCommentInput) ValidateJSONBody(body []byte) error {
	return (*legionops.NoticeCommentInput)(input).ValidateJSONBody(body)
}

type noticePost struct {
	issue  string
	caller model.Actor
	input  legionops.NoticeCommentInput
	actor  func() (model.Actor, error)
}

func (s *Server) createNoticeCommentV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.CommentRecovery]) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.createNoticeCommentV2(w, r, recovery)
	}) {
		return
	}
	caller, human, _ := core.AdmittedCallerOf(r)
	input := legionops.NoticeCommentInput(core.V2Body[noticeCommentInput](r))
	stored, err := s.postNotice(r.Context(), noticePost{
		issue: r.PathValue("key"), caller: caller, input: input,
		actor: func() (model.Actor, error) { return s.RecordedActor(r, caller, human, input.Actor) },
	}, recovery)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	stored.WriteTo(w, r)
}

func (s *Server) postNotice(ctx context.Context, post noticePost, recovery core.RecoveryHandle[core.CommentRecovery]) (conversationkit.StoredComment, error) {
	var none conversationkit.StoredComment
	input := post.input
	if input.Actor == nil || input.Actor.Kind != "session" || input.Actor.ID != post.caller.ID {
		return none, core.Errorf(apicode.ActorSessionMismatch, "the notice actor must equal the session proved by its credential")
	}
	actor, err := post.actor()
	if err != nil {
		return none, err
	}
	if field := input.Untaken(); field != "" {
		return none, core.Errorf(apicode.InvalidComment, "notice-comments does not take %s", field)
	}
	normalized, err := dispatchbody.NoticeSource(input.Body)
	if err != nil {
		return none, core.Errorf(apicode.InvalidComment, "%s", err)
	}
	if err := core.BlockBoundError(itemblocks.Check("body", normalized)); err != nil {
		return none, err
	}
	if err := dispatchbody.CheckNoticeRequest(normalized, post.caller.ID); err != nil {
		if err == dispatchbody.ErrNoticeTooLarge {
			return none, core.ErrJSONTooLarge
		}
		return none, core.Errorf(apicode.InvalidComment, "%s", err)
	}
	refusal, err := input.Refusal()
	if err != nil {
		return none, err
	}
	if refusal != nil {
		if normalized, err = dispatchbody.AppendNoticeRefusal(normalized, *refusal); err != nil {
			return none, err
		}
	}
	rendered := s.EscapeNoticeParties(normalized)
	if err := itemblocks.CheckDecisionBlocks("body", rendered); err != nil {
		return none, core.Errorf(apicode.NoticeRenderFailed, "notice rendering produced a decision block")
	}
	bodyParties := pmdoc.ReadBodyReferences(rendered, s.Deps.Origins)
	for _, ref := range bodyParties {
		if !ref.InCode && ref.IsParty() && (ref.Kind != "person" || ref.PersonMention) {
			return none, core.Errorf(apicode.NoticeRenderFailed, "notice rendering left a delivering party")
		}
	}
	comment := core.CommentInput{CommentCreate: posts.CommentCreate{Body: rendered}, Actor: input.Actor}
	delivery, parties, err := conversationkit.ValidateCommentMentions(comment, bodyParties)
	if err != nil {
		return none, err
	}
	return conversationkit.Of(s.Server).StoreComment(ctx, core.IssueOwner(post.issue), conversationkit.ValidatedComment{Input: comment, Actor: actor, Visibility: graphstore.VisibilityProject, Delivery: delivery, Parties: parties}, recovery)
}

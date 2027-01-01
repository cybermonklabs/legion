package issues

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/posts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

const noticeCommentBytes = 1048748

var noticeCommentBodyLimit = core.BodyLimitOf(noticeCommentBytes, core.Errorf(apicode.RequestTooLarge, "request body exceeds %d bytes", noticeCommentBytes))

type noticeCommentInput struct {
	Body            string          `json:"body" required:"true"`
	Actor           *model.Actor    `json:"actor" required:"true"`
	ArtifactRefusal json.RawMessage `json:"artifact_refusal,omitempty"`
	Anchor          json.RawMessage `json:"anchor,omitempty"`
	ReplyTo         json.RawMessage `json:"reply_to,omitempty"`
	ReplyToBlock    json.RawMessage `json:"reply_to_block,omitempty"`
	Quote           json.RawMessage `json:"quote,omitempty"`
	Occurrence      json.RawMessage `json:"occurrence,omitempty"`
	AskID           json.RawMessage `json:"ask_id,omitempty"`
	Mentions        json.RawMessage `json:"mentions,omitempty"`
	Delivery        json.RawMessage `json:"delivery,omitempty"`
	Turn            json.RawMessage `json:"turn,omitempty"`
	Suggestion      json.RawMessage `json:"suggestion,omitempty"`
	Visibility      json.RawMessage `json:"visibility,omitempty"`
	refusal         *dispatchbody.ArtifactRefusal
}

var _ routing.JSONBodyValidator = (*noticeCommentInput)(nil)

func (input *noticeCommentInput) ValidateJSONBody(_ []byte) error {
	if input.ArtifactRefusal == nil {
		return nil
	}
	var refusal dispatchbody.ArtifactRefusal
	decoder := json.NewDecoder(bytes.NewReader(input.ArtifactRefusal))
	decoder.DisallowUnknownFields()
	if bytes.Equal(bytes.TrimSpace(input.ArtifactRefusal), []byte("null")) {
		return core.Errorf(apicode.NoticeArtifactRefusalInvalid, "artifact_refusal must hold only status and code")
	}
	if err := decoder.Decode(&refusal); err != nil {
		return core.Errorf(apicode.NoticeArtifactRefusalInvalid, "invalid artifact_refusal: %s", core.JSONFaultText(err))
	}
	if err := refusal.Validate(); err != nil {
		return core.Errorf(apicode.NoticeArtifactRefusalInvalid, "invalid artifact_refusal: %v", err)
	}
	input.refusal = &refusal
	return nil
}

func (input noticeCommentInput) forbidden() string {
	for _, member := range []struct {
		name  string
		value json.RawMessage
	}{
		{"anchor", input.Anchor}, {"reply_to", input.ReplyTo}, {"reply_to_block", input.ReplyToBlock}, {"quote", input.Quote}, {"occurrence", input.Occurrence}, {"ask_id", input.AskID}, {"mentions", input.Mentions}, {"delivery", input.Delivery}, {"turn", input.Turn}, {"suggestion", input.Suggestion}, {"visibility", input.Visibility},
	} {
		if member.value != nil {
			return member.name
		}
	}
	return ""
}

func (s *Server) createNoticeCommentV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.CommentRecovery]) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.createNoticeCommentV2(w, r, recovery)
	}) {
		return
	}
	caller, _, _ := core.AdmittedCallerOf(r)
	input := core.V2Body[noticeCommentInput](r)
	if input.Actor == nil || input.Actor.Kind != "session" || input.Actor.ID != caller.ID {
		core.WriteError(w, r, apicode.ActorSessionMismatch, "the notice actor must equal the session proved by its credential")
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if field := input.forbidden(); field != "" {
		core.WriteError(w, r, apicode.InvalidComment, fmt.Sprintf("notice-comments does not take %s", field))
		return
	}
	normalized, err := dispatchbody.NoticeSource(input.Body)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidComment, err.Error())
		return
	}
	if err := core.BlockBoundError(itemblocks.Check("body", normalized)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := dispatchbody.CheckNoticeRequest(normalized, caller.ID); err != nil {
		switch err {
		case dispatchbody.ErrNoticeTooLarge:
			s.WriteHandlerError(w, r, core.ErrJSONTooLarge)
		default:
			core.WriteError(w, r, apicode.InvalidComment, err.Error())
		}
		return
	}
	if input.refusal != nil {
		normalized, err = dispatchbody.AppendNoticeRefusal(normalized, *input.refusal)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	rendered := s.EscapeNoticeParties(normalized)
	if err := itemblocks.CheckDecisionBlocks("body", rendered); err != nil {
		core.WriteError(w, r, apicode.NoticeRenderFailed, "notice rendering produced a decision block")
		return
	}
	bodyParties := pmdoc.ReadBodyReferences(rendered, s.Deps.Origins)
	for _, ref := range bodyParties {
		if !ref.InCode && ref.IsParty() && (ref.Kind != "person" || ref.PersonMention) {
			core.WriteError(w, r, apicode.NoticeRenderFailed, "notice rendering left a delivering party")
			return
		}
	}
	comment := core.CommentInput{CommentCreate: posts.CommentCreate{Body: rendered}, Actor: input.Actor}
	delivery, parties, err := conversationkit.ValidateCommentMentions(comment, bodyParties)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	conversationkit.Of(s.Server).WriteComment(w, r, core.IssueOwner(r.PathValue("key")), conversationkit.ValidatedComment{Input: comment, Actor: actor, Visibility: graphstore.VisibilityProject, Delivery: delivery, Parties: parties}, recovery)
}

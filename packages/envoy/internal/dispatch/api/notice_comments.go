package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/dispatchbody"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const noticeCommentBytes = 1048748

var noticeCommentBodyLimit = routeBodyLimit{Bytes: noticeCommentBytes, TooLarge: errorf(apicode.RequestTooLarge, "request body exceeds %d bytes", noticeCommentBytes)}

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

func (input *noticeCommentInput) validateJSONBody(_ []byte) error {
	if input.ArtifactRefusal == nil {
		return nil
	}
	var refusal dispatchbody.ArtifactRefusal
	decoder := json.NewDecoder(bytes.NewReader(input.ArtifactRefusal))
	decoder.DisallowUnknownFields()
	if bytes.Equal(bytes.TrimSpace(input.ArtifactRefusal), []byte("null")) {
		return errorf(apicode.NoticeArtifactRefusalInvalid, "artifact_refusal must hold only status and code")
	}
	if err := decoder.Decode(&refusal); err != nil {
		return errorf(apicode.NoticeArtifactRefusalInvalid, "invalid artifact_refusal: %v", err)
	}
	if err := refusal.Validate(); err != nil {
		return errorf(apicode.NoticeArtifactRefusalInvalid, "invalid artifact_refusal: %v", err)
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

func (s *server) createNoticeCommentV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	project, _, err := issueProject(r.Context(), s.deps.Store.Pool, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	provenProject, scoped, err := s.callerProject(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if scoped && provenProject != project {
		s.writeHandlerError(w, r, outsideProjectScopeError(provenProject))
		return
	}
	session, proved, err := s.callerSession(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !scoped || !proved || session != legionDaemonSessionPrefix+project {
		writeError(w, r, apicode.NoticeDaemonRequired, "only the credential-proven daemon of this issue's project can post a notice")
		return
	}
	input := v2Body[noticeCommentInput](r)
	if input.Actor == nil || input.Actor.Kind != "session" || input.Actor.ID != session {
		writeError(w, r, apicode.ActorSessionMismatch, "the notice actor must equal the session proved by its credential")
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if field := input.forbidden(); field != "" {
		writeError(w, r, apicode.InvalidComment, fmt.Sprintf("notice-comments does not take %s", field))
		return
	}
	normalized, err := dispatchbody.NoticeSource(input.Body)
	if err != nil {
		writeError(w, r, apicode.InvalidComment, err.Error())
		return
	}
	if err := blockBoundError(itemblocks.Check("body", normalized)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := dispatchbody.CheckNoticeRequest(normalized, session); err != nil {
		switch err {
		case dispatchbody.ErrNoticeTooLarge:
			s.writeHandlerError(w, r, errJSONTooLarge)
		default:
			writeError(w, r, apicode.InvalidComment, err.Error())
		}
		return
	}
	if input.refusal != nil {
		normalized, err = dispatchbody.AppendNoticeRefusal(normalized, *input.refusal)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	rendered := s.escapeNoticeParties(normalized)
	if err := itemblocks.CheckDecisionBlocks("body", rendered); err != nil {
		writeError(w, r, apicode.NoticeRenderFailed, "notice rendering produced a decision block")
		return
	}
	bodyParties := pmdoc.ReadBodyReferences(rendered, s.deps.Origins)
	for _, ref := range bodyParties {
		if !ref.InCode && ref.IsParty() && (ref.Kind != "person" || ref.PersonMention) {
			writeError(w, r, apicode.NoticeRenderFailed, "notice rendering left a delivering party")
			return
		}
	}
	comment := commentInput{Body: rendered, Actor: input.Actor}
	delivery, parties, err := validateCommentMentions(comment, bodyParties)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeComment(w, r, issueOwner(key), validatedComment{input: comment, actor: actor, visibility: graphstore.VisibilityProject, delivery: delivery, parties: parties})
}

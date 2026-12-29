package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func parseAnswerPrecondition(field string, raw json.RawMessage) (value *string, provided bool, err error) {
	return decodeTriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, errorf(apicode.InvalidAnswer, "%s must be an RFC3339 timestamp or null", field)
		}
		return &text, nil
	})
}

func parseReplacesAnswer(raw json.RawMessage) (*time.Time, error) {
	text, _, err := parseAnswerPrecondition("expected_answer_at", raw)
	if err != nil || text == nil {
		return nil, err
	}
	value, err := time.Parse(time.RFC3339Nano, *text)
	if err != nil {
		return nil, errorf(apicode.InvalidAnswer, "expected_answer_at must be an RFC3339 timestamp or null")
	}
	return &value, nil
}

type answerAskInput struct {
	Selected         []string        `json:"selected"`
	Text             *string         `json:"text"`
	ExpectedEditedAt json.RawMessage `json:"expected_edited_at" required:"true"`
	ExpectedAnswerAt json.RawMessage `json:"expected_answer_at"`
	Actor            *model.Actor    `json:"actor"`
}

func (s *server) answerAsk(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	if !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input answerAskInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var people []string
	ask, ok := s.recordAnswer(w, r, actor, input, nil, &people)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, askMentionResponse{shapedAsk: newShapedAsk(ask, wantsDisplayTrees(r)), People: people})
}

func (s *server) recordAnswer(w http.ResponseWriter, r *http.Request, actor model.Actor, input answerAskInput, readBack askReadBack, people *[]string) (model.Ask, bool) {
	if s.refusePersonPodDecision(w, r, "an answer") {
		return model.Ask{}, false
	}
	actor, ok := actSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return model.Ask{}, false
	}
	if input.Text != nil {
		lined := pmdoc.LineFeeds(*input.Text)
		input.Text = &lined
		if length := text.Units16(lined); length > contracts.DispatchEventBodyMax {
			capExceeded(w, r, "text", length, contracts.DispatchEventBodyMax)
			return model.Ask{}, false
		}
	}
	expectedEditedAt, provided, err := parseAnswerPrecondition("expected_edited_at", input.ExpectedEditedAt)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if !provided {
		writeError(w, r, apicode.AskRevisionRequired, "expected_edited_at is required")
		return model.Ask{}, false
	}
	replacesAnswer, err := parseReplacesAnswer(input.ExpectedAnswerAt)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	credential, ok := s.admittedCredential(w, r)
	if !ok {
		return model.Ask{}, false
	}
	approveOnly := credential.ApproveOnly
	var named commentParties
	if input.Text != nil && !approveOnly {
		readBodyParties(&named, map[string]struct{}{}, pmdoc.ReadBodyReferences(*input.Text, s.deps.Origins))
	}
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}
	written, err := s.askUses().Answer(r.Context(), r.PathValue("id"), asking.Answer{
		Selected: input.Selected, Text: input.Text, EditedAt: expectedEditedAt, Replaces: replacesAnswer,
		ApproveOnly: approveOnly, People: named.people, Targets: named.targets,
	}, actor, readBack.inUse())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	*people = written.People
	s.publish(r.Context(), written.Events...)
	return written.Ask, true
}

type resolveAskInput struct {
	Kind   string       `json:"kind" required:"true"`
	Reason string       `json:"reason" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

func (s *server) resolveAsk(w http.ResponseWriter, r *http.Request) {
	if !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input resolveAskInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if actor.Kind == "session" && actsAsPerson(r) && !s.requireAskReads(w, r) {
		return
	}
	if actor, ok = s.askCloser(w, r, actor, input.Actor, func() (model.Actor, error) {
		ask, err := s.loadAsk(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
		return ask.Author, err
	}); !ok {
		return
	}
	ask, ok := s.recordResolution(w, r, actor, input.Kind, input.Reason, nil)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, newShapedAsk(ask, wantsDisplayTrees(r)))
}

func (s *server) askCloser(w http.ResponseWriter, r *http.Request, actor model.Actor, supplied *model.Actor, author func() (model.Actor, error)) (model.Actor, bool) {
	if actor.Kind != "session" || !actsAsPerson(r) {
		return actor, true
	}
	asker, err := author()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, false
	}
	if asker.SameAs(actor) {
		return actor, true
	}
	return s.personWithAgent(w, r, supplied)
}

func (s *server) recordResolution(w http.ResponseWriter, r *http.Request, actor model.Actor, kind, reason string, readBack askReadBack) (model.Ask, bool) {
	kind = strings.TrimSpace(kind)
	reason = strings.TrimSpace(pmdoc.LineFeeds(reason))
	if kind != "retracted" && kind != "resolved" {
		writeError(w, r, apicode.InvalidResolution,
			`resolution kind must be "retracted" or "resolved", not `+strconv.Quote(kind))
		return model.Ask{}, false
	}
	if reason == "" {
		writeError(w, r, apicode.InvalidResolution, "resolution requires a kind and reason")
		return model.Ask{}, false
	}
	if length := text.Units16(reason); length > contracts.DispatchEventBodyMax {
		capExceeded(w, r, "reason", length, contracts.DispatchEventBodyMax)
		return model.Ask{}, false
	}
	if strings.HasPrefix(reason, docs.SettlementRetractionReason) {
		writeError(w, r, apicode.InvalidResolution,
			"reason may not begin with "+strconv.Quote(docs.SettlementRetractionReason)+", which marks a retraction the document's settlement wrote")
		return model.Ask{}, false
	}
	credential, ok := s.admittedCredential(w, r)
	if !ok {
		return model.Ask{}, false
	}
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}
	written, err := s.askUses().Resolve(r.Context(), r.PathValue("id"), kind, reason, actor, credential.PersonPod, readBack.inUse())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	s.publish(r.Context(), written.Events...)
	return written.Ask, true
}

type declineAskInput struct {
	Note  *string      `json:"note"`
	Actor *model.Actor `json:"actor"`
}

func (s *server) declineAsk(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	if !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input declineAskInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ask, ok := s.recordDecline(w, r, actor, input, nil)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, newShapedAsk(ask, wantsDisplayTrees(r)))
}

func (s *server) recordDecline(w http.ResponseWriter, r *http.Request, actor model.Actor, input declineAskInput, readBack askReadBack) (model.Ask, bool) {
	if s.refusePersonPodDecision(w, r, "a decline") {
		return model.Ask{}, false
	}
	actor, ok := actSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return model.Ask{}, false
	}
	note := ""
	if input.Note != nil {
		note = strings.TrimSpace(pmdoc.LineFeeds(*input.Note))
	}
	if length := text.Units16(note); length > contracts.DispatchEventBodyMax {
		capExceeded(w, r, "note", length, contracts.DispatchEventBodyMax)
		return model.Ask{}, false
	}
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}
	written, err := s.askUses().Decline(r.Context(), r.PathValue("id"), note, actor, readBack.inUse())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	s.publish(r.Context(), written.Events...)
	return written.Ask, true
}

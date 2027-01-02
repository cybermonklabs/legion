package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/legionsession"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

var (
	errHarnessUnavailable   = errors.New("Dispatch's harness gateway is not configured")
	ErrSideQuestionUnparsed = errors.New("the side question did not answer yes or no")
)

const operatorBTWText = "Only an operator can ask this agent a BTW question."

func harnessInstance(sessionID, instance string) (uuid.UUID, bool) {
	raw, harness := strings.CutPrefix(instance, "agentsession:")
	if !harness {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil || id.String() != sessionID || raw != sessionID {
		return uuid.Nil, true
	}
	return id, true
}

// A malformed harness registration still identifies the backend: never send that question to Envoy.
func (s *server) harnessWriter(ctx context.Context, writer string) (uuid.UUID, bool) {
	if writer == "" || s.deps.Envoy == nil {
		return uuid.Nil, false
	}
	row, err := s.deps.Envoy.SessionIncludingStopped(ctx, writer)
	if err != nil {
		return uuid.Nil, false
	}
	if row.SessionID != writer && strings.HasPrefix(row.ClientInstanceID, "agentsession:") {
		return uuid.Nil, true
	}
	return harnessInstance(row.SessionID, row.ClientInstanceID)
}

func (s *server) askFork(ctx context.Context, target uuid.UUID, q legionsession.BTWQuestion, schema string) (answer string, fork uuid.UUID, err error) {
	if s.deps.HarnessSessions == nil {
		return "", uuid.Nil, errHarnessUnavailable
	}
	if target == uuid.Nil {
		return "", uuid.Nil, errors.New("the harness registration did not identify its own session")
	}
	switch schema {
	case "text":
	case "yes_no":
		q.Question += "\n\nAnswer with one word: yes or no."
	default:
		return "", uuid.Nil, errors.New("a side question requires a text or yes_no schema")
	}
	result, err := s.deps.HarnessSessions.BTW(ctx, target, q)
	if err != nil {
		return "", uuid.Nil, err
	}
	fork, err = uuid.Parse(result.SessionID)
	if err != nil || fork == uuid.Nil || fork == target || result.Seq <= 0 || result.Code != "done" {
		return "", uuid.Nil, errors.New("the harness did not return a completed by-the-way fork")
	}
	if schema == "yes_no" {
		words := strings.Fields(result.Answer)
		if len(words) > 0 {
			switch first := strings.ToLower(strings.TrimRightFunc(words[0], unicode.IsPunct)); first {
			case "yes", "no":
				return first, fork, nil
			}
		}
		return "", fork, fmt.Errorf("%w: %s", ErrSideQuestionUnparsed, result.Answer)
	}
	return result.Answer, fork, nil
}

func (s *server) answerBTWDelivery(ctx context.Context, d resolvedDelivery) sendOutcome {
	var actingFor string
	switch d.asker.Kind {
	case "user":
		actingFor = "person:" + model.CanonicalLogin(d.asker.ID)
	case "session":
		actingFor = "session:" + d.asker.ID
	default:
		return sendOutcome{failure: "a by-the-way question needs a person or session as its asker"}
	}
	answer, _, err := s.askFork(ctx, d.target.forkSession, legionsession.BTWQuestion{
		Question: d.body, DeliveryID: "btw:" + d.post.ID, ActingFor: actingFor, Deadline: sideQuestionWait,
	}, "text")
	switch {
	case errors.Is(err, legionsession.ErrForbidden):
		answer = operatorBTWText
	case errors.Is(err, legionsession.ErrSideQuestionTimeout):
		return sendOutcome{failure: legionsession.ErrSideQuestionTimeout.Error()}
	case err != nil:
		return sendOutcome{failure: "the harness could not answer the by-the-way question"}
	}
	if strings.TrimSpace(answer) == "" {
		return sendOutcome{failure: "the harness returned no answer to the by-the-way question"}
	}
	if err := s.postBTWReply(ctx, d, answer); err != nil {
		return sendOutcome{failure: err.Error()}
	}
	return sendOutcome{reached: deref(d.target.SessionID)}
}

// Only the delivery relay calls this. The reply is bound by the normal reply transaction to
// the resolved delivery attempt and its destination; neither the model nor the asker picks its author.
func (s *server) postBTWReply(ctx context.Context, d resolvedDelivery, answer string) error {
	id := deref(d.target.SessionID)
	if id == "" || id != d.target.forkSession.String() || d.attempt < 1 {
		return errors.New("a by-the-way reply requires a resolved delivery attempt")
	}
	actor := model.Actor{Kind: "session", ID: id}
	ctx = context.WithValue(ctx, resolvedCallerKey{}, resolvedCaller{actor: actor})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	if err != nil {
		return err
	}
	req.SetPathValue("id", d.post.ID)
	out := &mcpRouteAnswer{header: make(http.Header)}
	switch d.post.Kind {
	case listenerwire.DispatchPostMessage:
		s.answerMessageDelivery(out, req, messageReplyInput{Attempt: d.attempt, Body: &answer}, false, nil)
	case listenerwire.DispatchPostComment:
		s.answerCommentDelivery(out, req, commentReplyInput{Attempt: d.attempt, Body: &answer, Target: &d.route})
	default:
		return errors.New("the by-the-way delivery has no reply route")
	}
	if out.status < 200 || out.status >= 300 {
		return fmt.Errorf("Dispatch refused the by-the-way reply (%d)", out.status)
	}
	return nil
}

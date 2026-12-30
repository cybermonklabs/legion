package api

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/roleholder"
)

type createDeliveryInput struct {
	Delivery string       `json:"delivery" required:"true"`
	Actor    *model.Actor `json:"actor"`
}

func (s *server) createDelivery(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	var input createDeliveryInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !human {
		var err error
		if actor, err = s.BearerSessionActor(r, actor, input.Actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.retryMessageDelivery(w, r, actor, input.Delivery)
}

func (s *server) retryMessageDelivery(w http.ResponseWriter, r *http.Request, actor model.Actor, delivery string) {
	s.retryCommentMention(w, core.AsMessageRoute(r, true), actor, createCommentDeliveryInput{Delivery: delivery})
}

const acceptedAsUserTurn = "user_turn"

var MessageDeliveryAcceptances = []string{acceptedAsUserTurn}

const acceptFresh = `created_at >= now() - interval '` + contracts.DeliveryAcceptWindowInterval + `'`

type acceptDeliveryInput struct {
	Actor                   *model.Actor    `json:"actor"`
	EnvoyStoredAt           json.RawMessage `json:"envoy_stored_at,omitempty"`
	PluginReceiptToAcceptMS json.RawMessage `json:"plugin_receipt_to_accept_ms,omitempty"`
	FirstHandling           string          `json:"first_handling,omitempty"`
}

const maxPluginReceiptToAcceptMS = 60_000

var envoyStoreTimeRFC3339 = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func (input *acceptDeliveryInput) logTiming() (time.Time, float64) {
	if len(input.EnvoyStoredAt) == 0 || len(input.PluginReceiptToAcceptMS) == 0 {
		return time.Time{}, 0
	}
	var stamp string
	if json.Unmarshal(input.EnvoyStoredAt, &stamp) != nil || !envoyStoreTimeRFC3339.MatchString(stamp) {
		return time.Time{}, 0
	}
	storedAt, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return time.Time{}, 0
	}
	storedAt = storedAt.UTC()
	if year := storedAt.Year(); year < 0 || year > 9999 {
		return time.Time{}, 0
	}
	elapsedMs, err := strconv.ParseFloat(string(input.PluginReceiptToAcceptMS), 64)
	if err != nil || !(elapsedMs >= 0 && elapsedMs <= maxPluginReceiptToAcceptMS) {
		return time.Time{}, 0
	}
	return storedAt, elapsedMs
}

func (s *server) acceptDelivery(w http.ResponseWriter, r *http.Request) {
	r = core.AsMessageRoute(r, true)
	var input acceptDeliveryInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.takeCommentDeliveryOf(w, r, commentTakeInput{
		State: "accepted", Actor: input.Actor, EnvoyStoredAt: input.EnvoyStoredAt, PluginReceiptToAcceptMS: input.PluginReceiptToAcceptMS,
		FirstHandling: input.FirstHandling,
	})
}

const roleHolderWait = roleholder.KeptRoleWindow

type messageReplyInput struct {
	Actor          *model.Actor                       `json:"actor"`
	Attempt        int                                `json:"attempt" required:"true"`
	Body           *string                            `json:"body"`
	Error          *string                            `json:"error"`
	CommandOutcome *model.SessionAnswerCommandOutcome `json:"command_outcome,omitempty" enum:"ran,refused,not_sent" description:"Terminal outcome reported by the original session of an accepted direct command Send or Aside. Omit while the command is still running."`
	InReplyToBlock *string                            `json:"in_reply_to_block"`
	Quote          *string                            `json:"quote"`
	Occurrence     *int                               `json:"occurrence"`
}

func (s *server) replyMessage(w http.ResponseWriter, r *http.Request) {
	var input messageReplyInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	followUp, followUpErr := followUpRequested(r)
	s.answerMessageDelivery(w, r, input, followUp, followUpErr)
}

func (s *server) answerMessageDelivery(w http.ResponseWriter, r *http.Request, input messageReplyInput, followUp bool, followUpErr error) {
	r = core.AsMessageRoute(r, true)
	reply, err := input.commentReply(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerCommentDelivery(w, r, reply, followUp, followUpErr)
}

// commentReply is the reply to the comment that message is stored as, on the attempt of its recipient.
func (input messageReplyInput) commentReply(ctx context.Context, q core.Queryer, message string) (commentReplyInput, error) {
	if err := core.ReplyQuoteRefusal(apicode.InvalidMessage, "in_reply_to_block", input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return commentReplyInput{}, err
	}
	target, err := core.MessageMention(ctx, q, message)
	return commentReplyInput{
		Actor: input.Actor, Target: target, Attempt: input.Attempt, Body: input.Body, Error: input.Error, CommandOutcome: input.CommandOutcome,
		ReplyToBlock: input.InReplyToBlock, Quote: input.Quote, Occurrence: input.Occurrence,
	}, err
}

func followUpRequested(r *http.Request) (bool, error) {
	values, present := r.URL.Query()["follow_up"]
	if !present {
		return false, nil
	}
	if len(values) == 1 {
		switch values[0] {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, core.Errorf(apicode.MessageInput, "follow_up must be true or false")
}

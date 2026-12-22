package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/roleholder"
)

// The acts on a message's delivery - its Retry, the take of an attempt and the session's answer -
// are the acts on its comment's attempts (message_shape.go): a message route runs the comment
// route's work and answers in a message's shape.

// createDeliveryInput is the body of POST /api/v1/messages/{id}/deliveries and of POST
// /api/v2/messages/{id}/deliveries.
type createDeliveryInput struct {
	Delivery string       `json:"delivery" required:"true"`
	Actor    *model.Actor `json:"actor"`
}

func (s *server) createDelivery(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	var input createDeliveryInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !human {
		if actor, err = bearerSessionActor(r, actor, input.Actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	s.retryMessageDelivery(w, r, actor, input.Delivery)
}

// retryMessageDelivery opens or resumes a delivery attempt of the post the path's {id} names, in
// mode delivery, for actor, once the route has read its body and resolved who acts: the Retry of
// the post's one mention (retryCommentMention), the work of POST /api/v1/messages/{id}/deliveries
// and POST /api/v2/messages/{id}/deliveries. A post that mentions nobody is 404 MESSAGE_NOT_FOUND,
// as a message that targets nobody is.
func (s *server) retryMessageDelivery(w http.ResponseWriter, r *http.Request, actor model.Actor, delivery string) {
	s.retryCommentMention(w, asMessageRoute(r, true), actor, createCommentDeliveryInput{Delivery: delivery})
}

// acceptedAsUserTurn is what an accepted attempt records it became: the session's own user turn.
const acceptedAsUserTurn = "user_turn"

// MessageDeliveryAcceptances are the marks a session can leave on an accepted delivery.
var MessageDeliveryAcceptances = []string{acceptedAsUserTurn}

// acceptFresh is one of the take's checks, judged by Postgres against the created_at Postgres
// wrote, as model.DeliveryClaimFreeSQL is: the attempt was opened within the last minute, not
// claimed_at, because a resume moves claimed_at. So only an attempt a person has just asked for
// can be taken, and one that reached its session as a card - an older plugin, a card fallback of
// the last minute's take - can never be taken as a turn later. Inside that minute the session
// itself keeps a carded attempt a card, since only it knows that frame already reached it (the
// handled attempts of `@legion/pi-shared/dispatch-user-turn`, kept in an Oh My Pi session's
// transcript and in claude-envoy's `turns/<session id>.json`).
const acceptFresh = `created_at >= now() - interval '1 minute'`

// acceptedDelivery is the accept route's answer: the attempt it accepted and the body of the
// post as Dispatch stored it.
type acceptedDelivery struct {
	model.MessageDelivery
	Body string `json:"body"`
}

// acceptDeliveryInput leaves the optional timing unparsed so a bad sample does not refuse an
// otherwise valid v1 accept, including requests from clients built before the timing fields.
type acceptDeliveryInput struct {
	Actor                   *model.Actor    `json:"actor"`
	EnvoyStoredAt           json.RawMessage `json:"envoy_stored_at,omitempty"`
	PluginReceiptToAcceptMS json.RawMessage `json:"plugin_receipt_to_accept_ms,omitempty"`
}

// The accept window bounds a useful sample, regardless of the wall clocks of the host and server.
const maxPluginReceiptToAcceptMS = 60_000

// Go's time parser also takes a comma fraction and some out-of-range offsets. Take only the
// RFC3339 shape the relay uses, with a fraction that fits in a Go timestamp without truncation.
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

// acceptDelivery is POST /api/v1/messages/{id}/deliveries/{attempt}/accept: the take of the
// attempt by the session it went to (takeCommentDeliveryOf), each of its checks refused with the
// message accept's code, and answered with the post's stored body.
func (s *server) acceptDelivery(w http.ResponseWriter, r *http.Request) {
	r = asMessageRoute(r, true)
	if strings.TrimSpace(r.Header.Get("Authorization")) == "" {
		writeError(w, r, apicode.AcceptForbidden, "accept requires an agent bearer token")
		return
	}
	var input acceptDeliveryInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.takeCommentDeliveryOf(w, r, commentTakeInput{
		State: "accepted", Actor: input.Actor, EnvoyStoredAt: input.EnvoyStoredAt, PluginReceiptToAcceptMS: input.PluginReceiptToAcceptMS,
	})
}

// supersededByModeChangeText is what a stranded attempt records when a retry in another mode
// takes over: that mode is a different idempotency key, so the new send is genuinely a second
// delivery, and this attempt's own fate was never learned.
const supersededByModeChangeText = "superseded by a retry in another mode; it may already have been delivered"

// roleHolderWait bounds retries after a refused send to a role with no live holder. It uses
// the same hour as a kept role copy, from the attempt's creation rather than a stream write.
const roleHolderWait = roleholder.KeptRoleWindow

// messageReplyInput is the body of POST /api/v1/messages/{id}/reply and of POST
// /api/v2/messages/{id}/replies.
type messageReplyInput struct {
	Actor   *model.Actor `json:"actor"`
	Attempt int          `json:"attempt" required:"true"`
	Body    *string      `json:"body"`
	Error   *string      `json:"error"`
	// CommandOutcome is optional terminal metadata from the original session of an accepted
	// direct command Send or Aside. A notice that the command is still running leaves it out.
	CommandOutcome *model.SessionAnswerCommandOutcome `json:"command_outcome,omitempty" enum:"ran,refused,not_sent" description:"Terminal outcome reported by the original session of an accepted direct command Send or Aside. Omit while the command is still running."`
	// InReplyToBlock is the id of the block of message {id} the reply answers ("b2"), and Quote
	// and Occurrence the words of that block the reply quotes, as createMessageInput's.
	InReplyToBlock *string `json:"in_reply_to_block"`
	Quote          *string `json:"quote"`
	Occurrence     *int    `json:"occurrence"`
}

func (s *server) replyMessage(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("Authorization")) == "" {
		writeError(w, r, apicode.ReplyForbidden, "reply requires an agent bearer token")
		return
	}
	var input messageReplyInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	followUp, followUpErr := followUpRequested(r)
	s.answerMessageDelivery(w, r, input, followUp, followUpErr)
}

// answerMessageDelivery is the session's answer to one delivery attempt of the post the path's
// {id} names - a reply's body, or the error the session met - once the route has read its body and
// its follow_up: the answer the comment reply route takes (answerCommentDelivery) to the attempt
// of the post's one mention, under its rules: a direct post's session rule, a role's live holder,
// the kept replier, and at /api/v1 a definition's id. It is the work of POST
// /api/v1/messages/{id}/reply and POST /api/v2/messages/{id}/replies, whose caller has already
// shown a bearer credential. followUpErr is the refusal of a follow_up that is neither true nor
// false, which /api/v1 reads off the raw query; /api/v2's decoder refuses such a value before the
// handler runs, so it passes nil.
func (s *server) answerMessageDelivery(w http.ResponseWriter, r *http.Request, input messageReplyInput, followUp bool, followUpErr error) {
	r = asMessageRoute(r, true)
	if err := replyQuoteRefusal(apicode.InvalidMessage, "in_reply_to_block", input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.answerCommentDelivery(w, r, commentReplyInput{
		Actor: input.Actor, Attempt: input.Attempt, Body: input.Body, Error: input.Error, CommandOutcome: input.CommandOutcome,
		ReplyToBlock: input.InReplyToBlock, Quote: input.Quote, Occurrence: input.Occurrence,
	}, followUp, followUpErr)
}

// replyRead is what the reply route answers with a message: the message, and `duplicate` when
// the route posted nothing and handed back one the conversation already holds (an answered
// attempt's stored reply, or a follow-up whose text the session already posted). A caller cannot
// otherwise tell a resend from a send, since both carry the message it asked for.
type replyRead struct {
	shapedMessage
	Duplicate bool `json:"duplicate,omitempty"`
}

// followUpRequested reads the reply route's `?follow_up=`: `true` is the session asking to post
// more in a conversation whose attempt it already answered, `false` or absent is not, and any
// other value is refused rather than read as a retry. It is a query parameter rather than a body
// field because the route decodes its body strictly, so a Dispatch that predates follow-ups
// would refuse a body naming it, where it ignores the parameter and answers with its stored
// reply, which the tool already reports as "already answered".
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
	return false, errorf(apicode.MessageInput, "follow_up must be true or false")
}

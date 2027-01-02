package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/answerstore"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/listenerwire"
)

// AnswerReplayedHeader marks a keyed reply that Dispatch answered with the answer it stored first
// for the same answer key (INFRA-204, "One answer").
const AnswerReplayedHeader = "Dispatch-Answer-Replayed"

// AnswerReplayedValue is the value of AnswerReplayedHeader on a replayed answer: a structured
// field true (RFC 9651). The transfer reads it in each server process's own probe of the keyed
// path (ProbeAnswerReservation).
const AnswerReplayedValue = "?1"

// AnswerRequest is the answer identity a keyed writer sends on a delivery reply: the key it derived
// (listenerwire.AnswerKey) and the original recipient and delivery that the key was derived from.
// Dispatch never trusts the key: it recomputes it from the delivery's grant.
type AnswerRequest struct {
	AnswerKey       *string `json:"answer_key,omitempty"`
	AnswerRecipient string  `json:"answer_recipient,omitempty"`
	AnswerDelivery  string  `json:"answer_delivery,omitempty"`
}

func (a AnswerRequest) supplied() bool {
	return a.AnswerKey != nil || a.AnswerRecipient != "" || a.AnswerDelivery != ""
}

// grantedAnswer is a keyed reply that its delivery's grant admits. replay is the post the key
// already holds, if any.
type grantedAnswer struct {
	grant  answerstore.Grant
	key    string
	replay string
}

func (a grantedAnswer) reserve(ctx context.Context, tx pgx.Tx, post string) (string, error) {
	replay, err := answerstore.Reserve(ctx, tx, a.grant, a.key, post)
	return replay, answerReplyError(err)
}

func (a grantedAnswer) existing(ctx context.Context, tx pgx.Tx) (string, error) {
	replay, err := answerstore.Replay(ctx, tx, a.grant, a.key)
	return replay, answerReplyError(err)
}

// authorizeAnswer checks a reply against the answer grant of its delivery. An unkeyed reply to a
// protected delivery (one that a grant names) is 403 REPLY_FORBIDDEN; an unkeyed reply to any other
// delivery passes with no grant. A keyed reply must come from a session and principal the grant
// binds, to the grant's own route and origin, for a receiving attempt the grant maps; a key that
// differs from the derived key is 422 ANSWER_KEY_MISMATCH, and no stored answer is returned before
// each of these checks passes.
func authorizeAnswer(ctx context.Context, tx pgx.Tx, caller model.Actor, req AnswerRequest, route, origin string, target *string, attempt int, plain bool) (grantedAnswer, error) {
	if id, err := uuid.Parse(origin); err == nil {
		origin = id.String()
	}
	deny := core.Errorf(apicode.ReplyForbidden, "the reply is not authorized by this delivery's grant")
	if !req.supplied() {
		protected, err := answerstore.Protected(ctx, tx, route, origin, target)
		if err != nil {
			return grantedAnswer{}, err
		}
		if protected {
			return grantedAnswer{}, deny
		}
		return grantedAnswer{}, nil
	}
	if req.AnswerKey == nil || req.AnswerRecipient == "" || req.AnswerDelivery == "" || !plain || !core.FitsIntegerColumn(attempt) || attempt < 1 {
		return grantedAnswer{}, deny
	}
	binding := answerBinding(caller)
	grant, err := answerstore.Authorize(ctx, tx, answerstore.Grant{Recipient: req.AnswerRecipient, Delivery: req.AnswerDelivery}, binding)
	if errors.Is(err, answerstore.ErrForbidden) {
		return grantedAnswer{}, deny
	}
	if err != nil {
		return grantedAnswer{}, err
	}
	key := listenerwire.AnswerKey(grant.Recipient, grant.Delivery, grant.Route, grant.Origin)
	if grant.Route != route || grant.Origin != origin {
		if *req.AnswerKey == key {
			replay, err := answerstore.Replay(ctx, tx, grant, key)
			if err != nil {
				return grantedAnswer{}, err
			}
			if replay != "" {
				return grantedAnswer{}, answerReplyError(answerstore.ErrOtherTarget)
			}
		}
		return grantedAnswer{}, deny
	}
	chosen := grant.Recipient
	if target != nil {
		chosen = *target
	}
	stands, err := answerstore.Attempt(ctx, tx, grant, chosen, attempt)
	if err != nil {
		return grantedAnswer{}, err
	}
	if !stands {
		return grantedAnswer{}, deny
	}
	if *req.AnswerKey != key {
		return grantedAnswer{}, core.Errorf(apicode.AnswerKeyMismatch, "the answer key does not match the delivery grant")
	}
	replay, err := answerstore.Replay(ctx, tx, grant, key)
	return grantedAnswer{grant: grant, key: key, replay: replay}, answerReplyError(err)
}

// answerBinding is the session and principal a caller's credential proves, or none: only a session
// credential that proves its own session and may write can hold an answer grant.
func answerBinding(actor model.Actor) answerstore.Binding {
	if actor.Kind != "session" || !actor.Proven || actor.Credential == nil || actor.Credential.Session != actor.ID ||
		actor.Credential.ReadOnly || actor.Credential.Principal == "" {
		return answerstore.Binding{}
	}
	return answerstore.Binding{Session: actor.ID, Principal: actor.Credential.Principal}
}

// precheckAnswer runs the grant check of a reply before its write transaction takes any lock, so
// that a refusal and a replay of the stored answer need no turn, and a keyed reply waits for no
// lock while another writer's reply commits. The write transaction checks the grant again before it
// stores anything. A replay is written here, and handled is true.
func (s *Server) precheckAnswer(
	w http.ResponseWriter, r *http.Request, caller, actor model.Actor, req AnswerRequest, route string, target *string, attempt int, plain bool,
) (handled bool) {
	ctx := r.Context()
	if req.supplied() && answerBinding(caller).Session == "" {
		core.WriteError(w, r, apicode.ReplyForbidden, "the reply requires a bound session credential")
		return true
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	defer tx.Rollback(ctx)
	answer, err := authorizeAnswer(ctx, tx, caller, req, route, r.PathValue("id"), target, attempt, plain)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if answer.replay == "" {
		return false
	}
	if route == listenerwire.AnswerCommentReply {
		s.replayReservedComment(w, r, tx, answer.replay, actor)
	} else {
		s.replayReservedMessage(w, r, tx, answer.replay, actor)
	}
	return true
}

// recordProtectedCallback records the reply that the transaction stores: every keyed reply, and an
// unkeyed reply that the original receiving session sent under its daemon's delegation, the only
// caller that can prove an old engine write. A later role holder's unkeyed reply proves no such
// write and records nothing.
func recordProtectedCallback(ctx context.Context, tx pgx.Tx, answer grantedAnswer, caller model.Actor,
	post listenerwire.DispatchPost, target string, attempt int, receiving, reply string,
) error {
	binding := answerBinding(caller)
	if answer.key != "" {
		return answerstore.RecordCallback(ctx, tx, answer.grant, attempt, binding, reply, true)
	}
	if binding.Session == "" || binding.Principal == "" || binding.Session != receiving ||
		!caller.Credential.Delegated || caller.Credential.ActingSession == "" {
		return nil
	}
	g := deliveryAnswerGrant(post, target)
	var dedupe string
	err := tx.QueryRow(ctx, `select dedupe_id from delivery_intents
		where post_kind=$1 and post_id=$2 and target=$3 and attempt=$4`,
		post.Kind, post.ID, target, attempt).Scan(&dedupe)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	g.Delivery = answerDeliveryOf(post, dedupe, attempt)
	return answerstore.RecordCallback(ctx, tx, g, attempt, binding, reply, false)
}

func answerReplyError(err error) error {
	if errors.Is(err, answerstore.ErrOtherTarget) {
		return core.Errorf(apicode.AnswerKeyOtherTarget, "the answer key belongs to another destination")
	}
	return err
}

func deletedAnswerError() error {
	return core.Errorf(apicode.AnswerPostDeleted, "the original answer was deleted")
}

// keyedReplyAtAnsweredAttempt answers a keyed reply to an attempt that already holds a reply: the
// key's stored answer, or 403 where the attempt's reply was never bound to the key.
func (s *Server) keyedReplyAtAnsweredAttempt(w http.ResponseWriter, r *http.Request, tx pgx.Tx, answer grantedAnswer, actor model.Actor, comment bool) {
	replay, err := answer.existing(r.Context(), tx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if replay == "" {
		core.WriteError(w, r, apicode.ReplyForbidden, "the earlier reply has not been bound to the permanent answer")
		return
	}
	if comment {
		s.replayReservedComment(w, r, tx, replay, actor)
		return
	}
	s.replayReservedMessage(w, r, tx, replay, actor)
}

func (s *Server) replayReservedComment(w http.ResponseWriter, r *http.Request, tx pgx.Tx, id string, actor model.Actor) {
	reply, err := conversationkit.Of(s.Server).LoadComment(r.Context(), tx, id)
	if errors.Is(err, pgx.ErrNoRows) || core.Unaddressed(err) || err == nil && reply.DeletedAt != nil {
		err = deletedAnswerError()
	}
	if err == nil {
		err = conversationkit.HydrateCommentReplyBlocks(r.Context(), tx, actor, &reply)
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.Header().Set(AnswerReplayedHeader, AnswerReplayedValue)
	routing.WriteJSON(w, http.StatusOK, reply)
}

func (s *Server) replayReservedMessage(w http.ResponseWriter, r *http.Request, tx pgx.Tx, id string, actor model.Actor) {
	reply, err := conversationkit.Of(s.Server).LoadMessage(r.Context(), tx, "", id)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, conversationkit.ErrMessageMissing) || err == nil && reply.DeletedAt != nil {
		err = deletedAnswerError()
	}
	if err == nil {
		err = HydrateMessageReplyBlocks(r.Context(), tx, actor, &reply)
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.Header().Set(AnswerReplayedHeader, AnswerReplayedValue)
	routing.WriteJSON(w, http.StatusOK, ReplyRead{ShapedMessage: NewShapedMessage(reply, texttrees.Wanted(r)), Duplicate: true})
}

// AnswerCallbackRoute is the answer route of a delivery reply pattern, or "" for any other route.
func AnswerCallbackRoute(pattern string) string {
	switch pattern {
	case "/api/v1/comments/{id}/reply", "/api/v2/comments/{id}/replies", "/comments/{id}/replies":
		return listenerwire.AnswerCommentReply
	case "/api/v1/messages/{id}/reply", "/api/v2/messages/{id}/replies", "/messages/{id}/replies":
		return listenerwire.AnswerMessageReply
	default:
		return ""
	}
}

// UsesPermanentAnswer reports whether a delivery reply is held to the permanent answer
// reservation in place of the request-key store: it carries an answer key, or its origin is a
// protected delivery. body is the request's body, already read.
func (s *Server) UsesPermanentAnswer(r *http.Request, route string, body []byte) (bool, error) {
	if route == "" {
		return false, nil
	}
	var request struct {
		AnswerRequest
		Target *string `json:"target"`
	}
	if err := json.Unmarshal(body, &request); err == nil && request.supplied() {
		return true, nil
	}
	if s.Deps.Store == nil {
		return false, nil
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return false, nil
	}
	return answerstore.Protected(r.Context(), s.Deps.Store.Pool, route, id.String(), request.Target)
}

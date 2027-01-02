package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/answerstore"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

const answerReplayedHeader = "Dispatch-Answer-Replayed"

type answerRequest struct {
	AnswerKey       *string `json:"answer_key,omitempty"`
	AnswerRecipient string  `json:"answer_recipient,omitempty"`
	AnswerDelivery  string  `json:"answer_delivery,omitempty"`
}

func (a answerRequest) supplied() bool {
	return a.AnswerKey != nil || a.AnswerRecipient != "" || a.AnswerDelivery != ""
}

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

func (s *server) authorizeAnswer(ctx context.Context, tx pgx.Tx, caller model.Actor, req answerRequest, route, origin string, target *string, attempt int, plain bool) (grantedAnswer, error) {
	if id, err := uuid.Parse(origin); err == nil {
		origin = id.String()
	}
	deny := errorf(apicode.ReplyForbidden, "the reply is not authorized by this delivery's grant")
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
	if req.AnswerKey == nil || req.AnswerRecipient == "" || req.AnswerDelivery == "" || !plain || !fitsIntegerColumn(attempt) || attempt < 1 {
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
		return grantedAnswer{}, errorf(apicode.AnswerKeyMismatch, "the answer key does not match the delivery grant")
	}
	replay, err := answerstore.Replay(ctx, tx, grant, key)
	return grantedAnswer{grant: grant, key: key, replay: replay}, answerReplyError(err)
}

func answerBinding(actor model.Actor) answerstore.Binding {
	if actor.Kind != "session" || !actor.Proven || actor.Credential == nil || actor.Credential.Session != actor.ID || actor.Credential.ReadOnly {
		return answerstore.Binding{}
	}
	return answerstore.Binding{Session: actor.ID, Principal: actor.Credential.Principal}
}

func recordProtectedCallback(ctx context.Context, tx pgx.Tx, answer grantedAnswer, caller model.Actor,
	post listenerwire.DispatchPost, target string, attempt int, receiving, reply string,
) error {
	binding := answerBinding(caller)
	if answer.key != "" {
		return answerstore.RecordCallback(ctx, tx, answer.grant, attempt, binding, reply, true)
	}
	// Only a callback authenticated under the original receiving session's daemon delegation
	// can establish an old engine write. A later role holder's reply proves no such write.
	if binding.Session == "" || binding.Principal == "" || binding.Session != receiving ||
		!caller.Credential.Delegated || caller.Credential.ActingSession == "" {
		return nil
	}
	g := deliveryAnswerGrant(resolvedDelivery{route: target, post: post})
	err := tx.QueryRow(ctx, `select dedupe_id from delivery_intents
		where post_kind=$1 and post_id=$2 and target=$3 and attempt=$4`,
		post.Kind, post.ID, target, attempt).Scan(&g.Delivery)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return answerstore.RecordCallback(ctx, tx, g, attempt, binding, reply, false)
}

func answerReplyError(err error) error {
	if errors.Is(err, answerstore.ErrOtherTarget) {
		return errorf(apicode.AnswerKeyOtherTarget, "the answer key belongs to another destination")
	}
	return err
}

func deletedAnswerError() error {
	return errorf(apicode.AnswerPostDeleted, "the original answer was deleted")
}

func (s *server) replayReservedComment(w http.ResponseWriter, r *http.Request, tx pgx.Tx, id string, actor model.Actor) {
	reply, err := s.loadComment(r.Context(), tx, id)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && reply.DeletedAt != nil {
		err = deletedAnswerError()
	}
	if err == nil {
		err = hydrateCommentReplyBlocks(r.Context(), tx, actor, &reply)
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.Header().Set(answerReplayedHeader, "?1")
	WriteJSON(w, http.StatusOK, reply)
}

func (s *server) replayReservedMessage(w http.ResponseWriter, r *http.Request, tx pgx.Tx, id string, actor model.Actor) {
	reply, err := s.loadMessage(r.Context(), tx, "", id)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && reply.DeletedAt != nil {
		err = deletedAnswerError()
	}
	if err == nil {
		err = hydrateMessageReplyBlocks(r.Context(), tx, actor, &reply)
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.Header().Set(answerReplayedHeader, "?1")
	WriteJSON(w, http.StatusOK, replyRead{shapedMessage: newShapedMessage(reply, wantsDisplayTrees(r)), Duplicate: true})
}

func answerCallbackRoute(pattern string) string {
	switch pattern {
	case "/api/v1/comments/{id}/reply", "/api/v2/comments/{id}/replies":
		return listenerwire.AnswerCommentReply
	case "/api/v1/messages/{id}/reply", "/api/v2/messages/{id}/replies":
		return listenerwire.AnswerMessageReply
	default:
		return ""
	}
}

func (s *server) usesPermanentAnswer(r *http.Request, route string, limit routeBodyLimit) (bool, error) {
	if route == "" {
		return false, nil
	}
	var body []byte
	if decoded, ok := decodedV2(r); ok && decoded.bodyRead {
		body = v2BodyBytes(r)
	} else if r.Body != nil && r.Body != http.NoBody {
		var err error
		body, err = readBounded(r, limit)
		if err != nil {
			return false, err
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	var request struct {
		answerRequest
		Target *string `json:"target"`
	}
	if err := json.Unmarshal(body, &request); err == nil && request.supplied() {
		return true, nil
	}
	if s.deps.Store == nil {
		return false, nil
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return false, nil
	}
	return answerstore.Protected(r.Context(), s.deps.Store.Pool, route, id.String(), request.Target)
}

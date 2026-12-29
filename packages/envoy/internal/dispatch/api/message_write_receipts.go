package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type writtenDeliveryStateInput struct {
	State string       `json:"state"`
	Actor *model.Actor `json:"actor"`
}

type notWrittenDeliveryStateInput struct {
	State string       `json:"state"`
	Actor *model.Actor `json:"actor"`
}

const writeReceiptRequired = "required"

func writeReceiptPromise(member *string) (bool, error) {
	switch {
	case member == nil:
		return false, nil
	case *member == writeReceiptRequired:
		return true, nil
	}
	return false, errorf(apicode.WriteReceiptInput, "write_receipt is %q, and an accept promises a receipt with required or leaves the member out", *member)
}

func promisedAs(attempt model.MessageDelivery, asked *string) *string {
	if asked == nil || attempt.WriteReceipt != nil {
		return asked
	}
	return nil
}

func (s *server) putWrittenDeliveryV2(w http.ResponseWriter, r *http.Request, messageID string, number int) bool {
	var named *model.Actor
	receipt := model.WriteReceiptWritten
	switch arm := v2BodyArm(r).(type) {
	case writtenDeliveryStateInput:
		named = arm.Actor
	case notWrittenDeliveryStateInput:
		named, receipt = arm.Actor, model.WriteReceiptNotWritten
	default:
		return false
	}
	if actor, ok := s.requireActor(w, r, named); ok {
		s.recordWrittenDelivery(w, r, actor, messageID, number, receipt)
	}
	return true
}

func (s *server) recordWrittenDelivery(w http.ResponseWriter, r *http.Request, actor model.Actor, messageID string, number int, receipt string) {
	ctx := r.Context()
	message, err := s.loadMessage(ctx, s.deps.Store.Pool, "", messageID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := lockDeliveredMessage(ctx, tx, message.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	attempt, err := scanMessageDelivery(tx.QueryRow(ctx, `
		select `+messageDeliveryColumns+` from message_deliveries where message_id = $1 and attempt = $2 for update
	`, message.ID, number))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.DeliveryNotFound, fmt.Sprintf("message %s has no delivery attempt %d", message.ID, number))
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	switch {
	case attempt.AcceptedAt == nil:
		writeError(w, r, apicode.WriteReceiptUnaccepted,
			fmt.Sprintf("no session accepted attempt %d, so none has its row to report", number))
		return
	case !attemptIsFor(attempt.SessionID, actor.ID):
		writeError(w, r, apicode.AcceptForbidden, "only the session that accepted the attempt reports whether its row is written")
		return
	}
	written, err := scanMessageDelivery(tx.QueryRow(ctx, `
		update message_deliveries set `+model.WriteReceiptStepSQL("$3")+`
		where message_id = $1 and attempt = $2
		returning `+messageDeliveryColumns,
		message.ID, number, receipt,
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	unchanged := deref(written.WriteReceipt) == deref(attempt.WriteReceipt)
	if unchanged {
		written = attempt
	}
	answer, err := timedMessageAttempt(ctx, tx, written)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if unchanged {
		WriteJSON(w, http.StatusOK, acceptedDelivery{MessageDelivery: answer, Body: message.Body})
		return
	}
	appended, err := s.appendEvent(ctx, tx, messageEvent(message, "message.written", actor, model.MessageWrittenEventPayload{
		MessageID: message.ID, Attempt: number, SessionID: written.SessionID, Target: messageTarget(message.Target),
		WriteReceipt: receipt, WriteReceiptAt: *written.WriteReceiptAt,
	}))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, appended)
	WriteJSON(w, http.StatusOK, acceptedDelivery{MessageDelivery: answer, Body: message.Body})
}

package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type commentWrittenInput struct {
	State string       `json:"state"`
	Actor *model.Actor `json:"actor"`
}

type commentNotWrittenInput struct {
	State string       `json:"state"`
	Actor *model.Actor `json:"actor"`
}

const writeReceiptRequired = "required"

func writeReceiptPromise(w http.ResponseWriter, r *http.Request, member *string) (promise, ok bool) {
	switch {
	case member == nil:
		return false, true
	case *member == writeReceiptRequired:
		return true, true
	}
	writeError(w, r, apicode.WriteReceiptInput,
		fmt.Sprintf("write_receipt is %q, and a take promises a receipt with %s or leaves the member out", *member, writeReceiptRequired))
	return false, false
}

func missingCommentAttempt(w http.ResponseWriter, r *http.Request) func() {
	return func() {
		message := fmt.Sprintf("comment %s has no delivery attempt %s", r.PathValue("id"), r.PathValue("attempt"))
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			writeError(w, r, apicode.CommentNotFound, message)
			return
		}
		writeError(w, r, apicode.DeliveryNotFound, message)
	}
}

func (s *server) recordCommentWritten(w http.ResponseWriter, r *http.Request, named *model.Actor, receipt string) {
	actor, ok := s.requireActor(w, r, named)
	if !ok {
		return
	}
	missing := missingCommentAttempt(w, r)
	number, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || number < 1 || !fitsIntegerColumn(number) {
		missing()
		return
	}
	ctx := r.Context()
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		if unaddressed(err) {
			writeError(w, r, apicode.CommentNotFound, "comment not found")
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if _, err := s.lockOwnerOfComment(ctx, tx, comment.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	attempt, err := scanCommentDelivery(tx.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`
		from comment_deliveries
		where comment_id = $1 and attempt = $2
		order by accepted_at is not null and session_id = $3 desc, target = 'session:' || $3::text desc, target
		limit 1
		for update
	`, comment.ID, number, actor.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		missing()
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	switch {
	case attempt.AcceptedAt == nil:
		writeError(w, r, apicode.WriteReceiptUnaccepted,
			fmt.Sprintf("no session took attempt %d, so none has the post to report saved or not", number))
		return
	case !attemptIsFor(deref(attempt.SessionID), actor.ID):
		writeError(w, r, apicode.AcceptForbidden, "only the session that took the attempt reports whether the post is saved")
		return
	}
	var appended []model.Event
	if stored := deref(attempt.WriteReceipt); stored != model.WriteReceiptWritten && stored != model.WriteReceiptNotWritten {
		if attempt, err = scanCommentDelivery(tx.QueryRow(ctx, `
			update comment_deliveries set `+model.WriteReceiptStepSQL("$4::text")+`
			where comment_id = $1 and target = $2 and attempt = $3
			returning `+inboxsql.CommentDeliveryColumns,
			comment.ID, attempt.Target, number, receipt,
		)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		event, err := s.appendEvent(ctx, tx, commentOwner(comment).event("comment.written", actor, model.CommentWrittenEventPayload{
			CommentID: comment.ID, Attempt: number, SessionID: actor.ID, Target: attempt.Target,
			DirectSessionID: deref(comment.DirectSessionID), WriteReceipt: receipt, WriteReceiptAt: *attempt.WriteReceiptAt,
		}))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		appended = append(appended, event)
	}
	answer, err := timedCommentAttempt(ctx, tx, attempt)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, appended...)
	answerPost(w, r, http.StatusOK, acceptedCommentDelivery{CommentDelivery: answer, Body: comment.Body})
}

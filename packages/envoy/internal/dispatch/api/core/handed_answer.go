package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// WriteAnswer is the answer to a write as its transaction knows it. Events are those that the transaction appended and the
// handler publishes by name. Later names the members of Body that only a step after the commit can give, each of which
// Body gives as not known, or is LaterAnswer where that step can change the status. LaterEvents is one where that step
// appends events that the answer names too. StepReads is what the LastStep of the route reads of Body, for a Body that is
// larger than a key keeps.
type WriteAnswer struct {
	Status int           `json:"-" dispatch:"private"`
	Body   any           `json:"-" dispatch:"private"`
	Events []model.Event `json:"-" dispatch:"private"`
	Later  []string      `json:"-" dispatch:"private"`

	StepReads any `json:"-" dispatch:"private"`
}

// HandOver gives tx the answer to r, which the commit of tx stores under the request's Idempotency-Key with the write
// itself, so a repeat gets it even where the process ends right after that commit. A handler calls it once, as the last
// step of its last write transaction. It stores nothing for a request with no key, nor for a write that a route makes for
// another.
func HandOver(w http.ResponseWriter, r *http.Request, tx pgx.Tx, answer WriteAnswer) error {
	handed, _ := r.Context().Value(HandedAnswerKey{}).(*HandedAnswer)
	if handed == nil {
		return nil
	}
	var capture *WriteEventCapture
	if named := recipientWriterOf(w); named != nil {
		capture = named.capture
	}
	return handOver(r.Context(), handed, tx, w.Header(), capture, answer)
}

// HandOverIn is HandOver for a handler that has the context of its request alone, as a typed operation's does.
func HandOverIn(ctx context.Context, tx pgx.Tx, answer WriteAnswer) error {
	handed, _ := ctx.Value(HandedAnswerKey{}).(*HandedAnswer)
	if handed == nil {
		return nil
	}
	capture, _ := ctx.Value(WriteCaptureKey{}).(*WriteEventCapture)
	return handOver(ctx, handed, tx, handed.Header(), capture, answer)
}

func handOver(ctx context.Context, handed *HandedAnswer, tx pgx.Tx, header http.Header, capture *WriteEventCapture, answer WriteAnswer) error {
	encoded, err := json.Marshal(answer.Body)
	if err != nil {
		return fmt.Errorf("encode the answer of a write: %w", err)
	}
	var stepReads json.RawMessage
	if answer.StepReads != nil {
		if stepReads, err = json.Marshal(answer.StepReads); err != nil {
			return fmt.Errorf("encode what the last step of a write reads: %w", err)
		}
	}
	var recipients, named *model.WriteRecipients
	if capture != nil && answer.Status/100 == 2 {
		if recipients, named, err = capture.Appended(ctx, tx, answer.Events); err != nil {
			return err
		}
	}
	if err := handed.Give(tx, header, answer.Later, func(held *KeyedAnswer) {
		switch {
		case recipients != nil:
			keepNamed(held, answer.Status, encoded, recipients)
		case answer.Status == http.StatusNoContent:
			held.WriteHeader(answer.Status)
		default:
			routing.WriteJSON(held, answer.Status, json.RawMessage(encoded))
		}
		if held.Passed {
			held.StepReads = stepReads
		}
	}); err != nil {
		return err
	}
	if named != nil {
		handed.Name(capture, named)
	}
	return nil
}

// HandOverRefusal is HandOver for a write that ends in the refusal err and still commits what it found.
func (s *Server) HandOverRefusal(w http.ResponseWriter, r *http.Request, tx pgx.Tx, err error) error {
	return handOverWritten(w, r, tx, nil, func(held *KeyedAnswer) { s.WriteHandlerError(held, r, err) })
}

// HandOverRefusalUntil is HandOverRefusal where a step after the commit can turn the refusal err into the answer of a
// write, which then names appended, the events that tx appended.
func (s *Server) HandOverRefusalUntil(w http.ResponseWriter, r *http.Request, tx pgx.Tx, err error, appended ...model.Event) error {
	handed, _ := r.Context().Value(HandedAnswerKey{}).(*HandedAnswer)
	if handed == nil {
		return nil
	}
	capture := recipientWriterOf(w).capture
	recipients, named, unread := capture.Appended(r.Context(), tx, appended)
	if unread != nil {
		return unread
	}
	given := handOverWritten(w, r, tx, []string{LaterAnswer}, func(held *KeyedAnswer) {
		s.WriteHandlerError(held, r, err)
		held.Recipients = recipients
	})
	if given == nil {
		handed.Name(capture, named)
	}
	return given
}

// HandOverWritten is HandOver for an answer that only write forms, such as a refusal with a body of its own.
func HandOverWritten(w http.ResponseWriter, r *http.Request, tx pgx.Tx, write func(http.ResponseWriter)) error {
	return handOverWritten(w, r, tx, nil, func(held *KeyedAnswer) { write(held) })
}

func handOverWritten(w http.ResponseWriter, r *http.Request, tx pgx.Tx, later []string, write func(*KeyedAnswer)) error {
	handed, _ := r.Context().Value(HandedAnswerKey{}).(*HandedAnswer)
	if handed == nil {
		return nil
	}
	return handed.Give(tx, w.Header(), later, write)
}

// LastStep takes again the step after the commit of a write, for the repeat of a request that ended before that step did.
// stored is the body that the commit left, and the answer is what the step makes of it, with the events that followed the
// commit, nil where it still makes nothing. The server of that request can still run, cut off from its key, so a step that
// writes or sends does so once for both.
type LastStep func(s *Server, r *http.Request, stored []byte) (*WriteAnswer, error)

// WithLastStep is held with the answer of the route's last step, where the request that held the key ended before it. An
// answer that the key does not keep stays as it is, once the step is taken.
func (s *Server) WithLastStep(r *http.Request, route KeyedRoute, held HeldRequestKey) (HeldRequestKey, error) {
	if !held.Unsettled || route.LastStep == nil {
		return held, nil
	}
	if !held.Kept {
		if held.StepReads == nil {
			return held, nil
		}
		_, err := route.LastStep(s, r, held.StepReads)
		return held, err
	}
	whole, err := route.LastStep(s, r, held.Response)
	if whole == nil || err != nil {
		return held, err
	}
	body, err := json.Marshal(whole.Body)
	if err != nil {
		return held, fmt.Errorf("encode the answer of a last step: %w", err)
	}
	recipients := held.Recipients
	if start, end, found := TopLevelMember(held.Response, "write_recipients"); found {
		if err := json.Unmarshal(held.Response[start:end], &recipients); err != nil {
			return held, fmt.Errorf("read the kept recipients of a write: %w", err)
		}
	}
	if recipients != nil {
		for _, event := range whole.Events {
			recipients.EventIDs = append(recipients.EventIDs, event.ID)
		}
		if body, err = json.Marshal(RecipientJSON{Body: body, Recipients: recipients}); err != nil {
			return held, err
		}
	}
	held.Headers = held.Headers.Clone()
	held.Headers.Del("Content-Length")
	held.Headers.Set("Content-Type", "application/json")
	held.Status, held.Response, held.Recipients = &whole.Status, append(body, '\n'), nil
	held.Problem, held.OwnRefusal = nil, false
	return held, nil
}

// CommitAnswer ends the write of r: it commits tx with its answer, publishes the events that tx appended, and answers. It
// is false where the commit failed, and then it answers the failure. Work that follows the write goes after it.
func (s *Server) CommitAnswer(
	w http.ResponseWriter, r *http.Request, tx pgx.Tx, status int, body any, appended ...model.Event,
) bool {
	err := HandOver(w, r, tx, WriteAnswer{Status: status, Body: body, Events: appended})
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	s.Publish(r.Context(), appended...)
	writeAnswer(w, status, body)
	return true
}

// CommitIn is CommitAnswer for a handler that has the context of its request alone, and returns what it answers.
func (s *Server) CommitIn(ctx context.Context, tx pgx.Tx, answer WriteAnswer) error {
	if err := HandOverIn(ctx, tx, answer); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.Publish(ctx, answer.Events...)
	return nil
}

// HandingOver is the last step of the write of r, for docs.Ledger.CommitReading: it hands over the answer, with the events
// of the ledger before those that the handler appended. The queue of the ledger fills parts of an answer and gives its
// events their ids, so answer runs once the queue has, after keep, the last step of the write itself where it has one.
func HandingOver(
	w http.ResponseWriter, r *http.Request, keep func(context.Context, pgx.Tx) error, answer func() WriteAnswer,
) func(context.Context, pgx.Tx, []model.Event) error {
	return func(ctx context.Context, tx pgx.Tx, appended []model.Event) error {
		if keep != nil {
			if err := keep(ctx, tx); err != nil {
				return err
			}
		}
		handed := answer()
		handed.Events = slices.Concat(appended, handed.Events)
		return HandOver(w, r, tx, handed)
	}
}

func writeAnswer(w http.ResponseWriter, status int, body any) {
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	WriteJSON(w, status, body)
}

// WithNoHandOver is ctx for a write that a route makes for another: its handler's answer is not the request's.
func WithNoHandOver(ctx context.Context) context.Context {
	return context.WithValue(ctx, HandedAnswerKey{}, (*HandedAnswer)(nil))
}

func recipientWriterOf(w http.ResponseWriter) *WriteRecipientWriter {
	for {
		if named, ok := w.(*WriteRecipientWriter); ok {
			return named
		}
		wrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = wrapper.Unwrap()
	}
}

// DeliverHanded sends the answer that a commit stored in place of the one that its handler failed to give afterwards.
func (s *Server) DeliverHanded(ctx context.Context, handed *HandedAnswer) {
	answer, _ := handed.Stored()
	if answer.Recipients != nil {
		answer.Recipients = s.replayedWriteRecipients(ctx, answer.Recipients)
	} else if !answer.Passed {
		answer.ReplaceBody(s.RefreshWriteRecipients(ctx, answer.Body.Bytes()))
	}
	handed.Deliver()
}

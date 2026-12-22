package api

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ask_rewrite_side_question.go is a person's Rewrite's side question to the session that asked
// the question (ask_rewrite.go): its send, when it has settled, and the wait for its answer.

// sideQuestionPoll is how often a run looks for the asking session's answer to its side question.
const sideQuestionPoll = 250 * time.Millisecond

// sideAnswer is the asking session's answer to a run's side question, the zero Answer where none
// came, and the message that holds the question, "" where none was sent.
type sideAnswer struct {
	answer  reviewer.Answer
	message string
}

// askRewriteSideQuestion asks the asking session the run's one side question where it takes one
// now (sideQuestionSession: live, its host advertising btw), on a goroutine of its own, so the run
// calls the model without waiting for the listener's answer or the session's: a session that is
// not live would hold the run for the whole wait and answer nothing. The question goes as a
// message from Dispatch to that session, kept on its own conversation, whose text names the ask
// by its address, so the reference graph links the two; the session's reply is kept in the same
// thread. A run that finds an earlier run's question still waiting (askRewriteRun.waiting), which
// its row names from its start (startAskRewrite), sends none and waits for the answer to that one
// until that question's wait ends. The lookup and the send run on ctx and the wait for the answer
// on waiting, until deadline. It answers the channel its one sideAnswer comes on, the zero
// sideAnswer where no question goes out, and the channel it closes once the question has settled:
// stored, with the run's row naming it, or none going out. Where that is known without a call,
// for a question the run joins and for a writer no side question can reach
// (sideQuestionReachable), it closes that channel before it returns, so whether the run waits for
// it never turns on when a goroutine runs; else the goroutine closes it at the message's commit,
// or once it knows no question is stored. The goroutine then waits for the answer.
func (s *server) askRewriteSideQuestion(ctx, waiting context.Context, run askRewriteRun, subject reviewer.Subject, deadline time.Time) (<-chan sideAnswer, <-chan struct{}) {
	answers, settled := make(chan sideAnswer, 1), make(chan struct{})
	settle := sync.OnceFunc(func() { close(settled) })
	sends := run.waiting == nil && s.sideQuestionReachable(subject.Writer)
	if !sends {
		settle()
	}
	s.detached.Go(func() {
		asked := run.waiting
		if sends && s.sideQuestionSession(ctx, subject.Writer) {
			asked = s.sendRewriteSideQuestion(ctx, run, subject, deadline, settle)
		}
		settle()
		if asked == nil {
			answers <- sideAnswer{}
			return
		}
		answers <- s.awaitRewriteAnswer(waiting, subject.Writer, *asked)
	})
	return answers, settled
}

// sendRewriteSideQuestion is askRewriteSideQuestion's goroutine where it asks: it sends the
// question and returns it, nil where the run reads no answer to it (none was stored, or its send
// failed after the commit). It calls stored once the transaction that stores the message has
// committed, before the message's first delivery attempt goes out (createMessageInput.committed).
// The run's row names the question in that transaction (createMessageInput.recordWith), so a press
// that can find the question stored finds it waiting too (waitingAskRewriteQuestion) and asks no
// second one.
func (s *server) sendRewriteSideQuestion(ctx context.Context, run askRewriteRun, subject reviewer.Subject, deadline time.Time, stored func()) *waitingSideQuestion {
	question, err := reviewer.RewriteQuestion(s.askAddress(ctx, run.askID), subject.Text)
	if err != nil {
		slog.Warn("dispatch: write a rewrite's side question", "ask", run.askID, "error", err)
		return nil
	}
	target, delivery := "session:"+subject.Writer, "btw"
	input := createMessageInput{Body: question, Target: &target, Delivery: &delivery}
	if _, err := validateCreateMessage(&input); err != nil {
		slog.Warn("dispatch: write a rewrite's side question", "ask", run.askID, "error", err)
		return nil
	}
	input.recordWith = func(b *store.WriteBatch, messageID string) {
		b.Queue("", `update ask_rewrites set question_message = $3 where ask_id = $1 and run = $2`, run.askID, run.run, messageID)
	}
	input.committed = stored
	message, _, err := s.createStoredMessage(ctx, "", nil, input, delivery, false, reviewerActor)
	if err != nil {
		// A send that failed after the message's commit leaves the message stored with an attempt
		// the delivery sweep sends, and the row naming it, so a later press within its wait joins
		// it rather than asking again; this run reads no answer.
		slog.Warn("dispatch: send a rewrite's side question", "ask", run.askID, "error", err)
		return nil
	}
	return &waitingSideQuestion{message: message.ID, question: question, deadline: deadline}
}

// awaitRewriteAnswer waits on waiting, until asked's wait ends, for writer's answer to asked.
func (s *server) awaitRewriteAnswer(waiting context.Context, writer string, asked waitingSideQuestion) sideAnswer {
	answer := reviewer.Answer{Question: asked.question, Text: s.awaitSideAnswer(waiting, asked.message, writer, asked.deadline)}
	return sideAnswer{answer: answer, message: asked.message}
}

// awaitSideAnswer waits until deadline for session's reply to the message id, and answers its
// body; "" where no reply came in time, where every delivery attempt failed, where the reply was
// an error report, or where ctx ended, as it does once no run reads the answer.
func (s *server) awaitSideAnswer(ctx context.Context, id, session string, deadline time.Time) string {
	for {
		var (
			body   string
			failed bool
		)
		err := s.deps.Store.Pool.QueryRow(ctx, `
			select
				coalesce((select body from messages
					where in_reply_to = $1::uuid and author->>'kind' = 'session' and author->>'id' = $2
					order by created_at, id limit 1), ''),
				coalesce((select bool_and(state = 'failed') from message_deliveries where message_id = $1::uuid), false)`,
			id, session).Scan(&body, &failed)
		switch {
		case err != nil && ctx.Err() != nil:
			return ""
		case err != nil:
			slog.Warn("dispatch: read the answer to a side question", "message", id, "error", err)
			return ""
		case body != "":
			return body
		case failed:
			return ""
		}
		wait := deadline.Sub(s.clock().Now())
		if wait <= 0 {
			return ""
		}
		if err := s.clock().Sleep(ctx, min(wait, sideQuestionPoll)); err != nil {
			return ""
		}
	}
}

package api

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ask_rewrite_side_question.go is a person's Rewrite's side question to the session that asked
// the question (ask_rewrite.go): its send, when it has settled, the run's wait for that, which its
// end at askRewriteBound cuts short, and the wait for its answer.

// sideQuestionPoll is how often a run looks for the asking session's answer to its side question.
const sideQuestionPoll = 250 * time.Millisecond

// sideAnswer is the asking session's answer to a run's side question, the zero Answer where none
// came, and the message that holds the question, "" where none was sent.
type sideAnswer struct {
	answer  reviewer.Answer
	message string
}

// waitingSideQuestion is a side question a run sent the asking session that has no answer yet and
// whose wait has not ended: its message, its words and when its wait ends on the server's clock.
type waitingSideQuestion struct {
	message, question string
	deadline          time.Time
}

// waitingAskRewriteQuestion is the side question the ask's last run sent that still waits: sent
// less than sideQuestionWait ago, with no session's reply and not every delivery attempt failed
// (the ends of awaitSideAnswer), nil where there is none.
func (s *server) waitingAskRewriteQuestion(ctx context.Context, q queryer, askID string) (*waitingSideQuestion, error) {
	var (
		waiting waitingSideQuestion
		left    float64
	)
	err := q.QueryRow(ctx, `
		select m.id::text, m.body, extract(epoch from m.created_at + $2::interval - now())::float8
		from ask_rewrites r join messages m on m.id = r.question_message
		where r.ask_id = $1 and m.created_at > now() - $2::interval
			and not exists (select 1 from messages reply where reply.in_reply_to = m.id and reply.author->>'kind' = 'session')
			and not coalesce((select bool_and(state = 'failed') from message_deliveries where message_id = m.id), false)`,
		askID, intervalOf(sideQuestionWait)).Scan(&waiting.message, &waiting.question, &left)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	waiting.deadline = s.clock().Now().Add(time.Duration(left * float64(time.Second)))
	return &waiting, nil
}

// awaitSideQuestionSettled waits, before the run writes its outcome, until its side question has
// settled (askRewriteSideQuestion), and answers true then. The row leaves rewriting as the run
// writes its outcome, the rewrite or its failure, and a press that then finds no question named
// on it starts a run that asks the session a second one. The run's failures before its model call
// need no wait: they come before its question can go out, and a question it joins is named on its
// row from its start. A run that must wait logs one line right before it waits. It answers false
// where the run's end at its bound (endAtBound) is over first: by then that end has ended the run,
// found the row no longer the run's rewriting, failed, or seen the server stop, and the run writes
// no outcome of its own.
func (s *server) awaitSideQuestionSettled(run askRewriteRun, settled, bounded <-chan struct{}) bool {
	select {
	case <-settled:
		return true
	default:
	}
	s.log().Info("dispatch: a rewrite waits for its side question before it writes its outcome", "ask", run.askID, "run", run.run)
	select {
	case <-settled:
		return true
	case <-bounded:
		return false
	}
}

// endAtBound is the run's own end at its bound: a timer of the server's clock, armed for began
// plus askRewriteBound before it returns, so before the run's model call. Each time it fires it
// asks for the run's end under the ask's owner's lock (expireAskRewrite), which ends the run as
// failed once the database's clock has passed the bound too, and it is armed again for what
// remains, as the database reports it, where that clock has not. It stays armed until the run has
// committed its own outcome, so a run whose apply was refused past the bound is still ended. It
// answers a channel it closes once it is over: it ended the run, found the run no longer holding
// its row rewriting, failed, was stopped, or the server's lifetime ended; and the stop, which the
// run calls once its own outcome has committed. An expiry already under way when the stop comes
// runs to its end.
func (s *server) endAtBound(run askRewriteRun, began time.Time) (<-chan struct{}, func()) {
	over, stopped := make(chan struct{}), make(chan struct{})
	stop := sync.OnceFunc(func() { close(stopped) })
	timer := s.clock().NewTimerAt(began.Add(askRewriteBound()))
	if !s.detached.Go(func() {
		defer close(over)
		defer timer.Stop()
		ctx := s.postContext()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopped:
				return
			case <-timer.C():
			}
			wrote, left, err := s.expireAskRewrite(ctx, run.askID, run.run, lockedOwnerRead)
			if wrote {
				s.log().Warn(askRewriteExpiredLine, "ask", run.askID, "run", run.run, "by", "timer")
			}
			if err != nil {
				if ctx.Err() == nil {
					// The maintenance pass, which runs about once a minute, ends the run instead.
					slog.Warn("dispatch: end a rewrite run at its bound", "ask", run.askID, "run", run.run, "error", err)
				}
				return
			}
			if left <= 0 {
				return
			}
			timer.Reset(left)
		}
	}) {
		timer.Stop()
		close(over)
	}
	return over, stop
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
// second one; where the run no longer holds its row rewriting, ended at its bound or replaced by a
// press, the message rolls back and no session is asked for this run.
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
		b.Queue("", `update ask_rewrites set question_message = $3 where ask_id = $1 and run = $2 and state = 'rewriting'`,
			run.askID, run.run, messageID).Exec(askRewriteRowMarked)
	}
	input.committed = stored
	message, _, err := s.createStoredMessage(ctx, "", nil, input, delivery, false, reviewerActor)
	switch {
	case errors.Is(err, errAskRewriteRowMoved):
		s.log().Info("dispatch: a rewrite's side question was not stored: its run had ended", "ask", run.askID, "run", run.run)
		return nil
	case err != nil:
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

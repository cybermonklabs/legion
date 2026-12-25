package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type stopOrderSend struct {
	name, body string
	outcome    model.SessionAnswerCommandOutcome
}

var stopOrderSends = []stopOrderSend{
	{name: "ordinary body", body: "Please summarise the last run."},
	{name: "command outcome", body: "/cost", outcome: model.SessionAnswerCommandRan},
}

type stopOrderWorld struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	deps     Deps
	stream   *agentstream.Memory
	version  int
}

func newStopOrderWorld(t *testing.T, version int) stopOrderWorld {
	t.Helper()
	stream := agentstream.NewMemory()
	handler, database, deps := newTestServer(t, testServerOptions{agentStream: stream, envoyURL: withdrawalListenerURL(t)})
	return stopOrderWorld{t: t, handler: handler, database: database, deps: deps, stream: stream, version: version}
}

func (w stopOrderWorld) prefix() string { return fmt.Sprintf("/api/v%d", w.version) }

func (w stopOrderWorld) send(body string) model.Message {
	w.t.Helper()
	message := w.delivered(body)
	if len(message.Deliveries) != 1 || message.Deliveries[0].SessionID != interruptTestSession {
		w.t.Fatalf("send %q: want one attempt to %s, got %+v", body, interruptTestSession, message.Deliveries)
	}
	if accepted := acceptDelivery(w.t, w.handler, message.ID, 1, interruptTestSession); accepted.Code != http.StatusOK {
		w.t.Fatalf("accept attempt 1 of %s: %d %s", message.ID, accepted.Code, accepted.Body)
	}
	return message
}

func (w stopOrderWorld) answerRequest(message model.Message, send stopOrderSend, kind, text string, outcome model.SessionAnswerCommandOutcome) *http.Request {
	w.t.Helper()
	fields := map[string]any{kind: text}
	if send.outcome != "" {
		fields["command_outcome"] = outcome
	}
	return w.answerAs(interruptTestSession, message, 1, fields)
}

func (w stopOrderWorld) answerAs(session string, message model.Message, attempt int, fields map[string]any) *http.Request {
	w.t.Helper()
	return w.answerAt("", session, message, attempt, fields)
}

func (w stopOrderWorld) followUpAs(session string, message model.Message, attempt int, fields map[string]any) *http.Request {
	w.t.Helper()
	return w.answerAt("?follow_up=true", session, message, attempt, fields)
}

func (w stopOrderWorld) answerAt(query, session string, message model.Message, attempt int, fields map[string]any) *http.Request {
	w.t.Helper()
	path := "/api/v1/messages/" + message.ID + "/reply"
	if w.version == 2 {
		path = "/api/v2/messages/" + message.ID + "/replies"
	}
	body := map[string]any{"actor": map[string]any{"kind": "session", "id": session}, "attempt": attempt}
	maps.Copy(body, fields)
	request := newDispatchRequest(w.t, http.MethodPost, path+query, body, "")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

func (w stopOrderWorld) replyRequest(message model.Message, send stopOrderSend) *http.Request {
	w.t.Helper()
	return w.answerRequest(message, send, "body", "The session's answer to "+send.body, send.outcome)
}

func (w stopOrderWorld) stop(turn string, message model.Message) *httptest.ResponseRecorder {
	w.t.Helper()
	setStopped(w.t, w.stream, interruptTestSession, message.ID)
	return dispatchRequest(w.t, w.handler, http.MethodPost, w.prefix()+interruptTestPath, agentInterruptInput{TurnID: turn}, "alice")
}

func serveOn(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

type stopOrderRead struct {
	attempt        model.MessageDelivery
	replies        int
	commandOutcome *string
	answered       int
	withdrawals    []withdrawalEventRow
}

func (w stopOrderWorld) read(message model.Message) stopOrderRead {
	w.t.Helper()
	response := dispatchRequest(w.t, w.handler, http.MethodGet, "/api/v1/messages/"+message.ID, nil, "alice")
	if response.Code != http.StatusOK {
		w.t.Fatalf("read message %s: %d %s", message.ID, response.Code, response.Body)
	}
	read := decodeBody[messageRead](w.t, response)
	if len(read.Message.Deliveries) != 1 {
		w.t.Fatalf("message %s holds attempts %+v, want one", message.ID, read.Message.Deliveries)
	}
	got := stopOrderRead{attempt: read.Message.Deliveries[0], replies: len(read.Replies)}
	if err := w.database.Pool.QueryRow(context.Background(), `
		select d.command_outcome,
		       (select count(*) from events e
		        where e.type = 'message.answered' and e.payload->>'in_reply_to' = d.message_id::text)
		from message_deliveries d where d.message_id = $1 and d.attempt = 1
	`, message.ID).Scan(&got.commandOutcome, &got.answered); err != nil {
		w.t.Fatalf("read attempt 1 of %s: %v", message.ID, err)
	}
	for _, event := range withdrawalEvents(w.t, w.database) {
		if event.Payload.MessageID == message.ID {
			got.withdrawals = append(got.withdrawals, event)
		}
	}
	return got
}

func (w stopOrderWorld) answers() []displaymodel.SessionAnswerWithTrees {
	w.t.Helper()
	response := dispatchRequest(w.t, w.handler, http.MethodGet,
		w.prefix()+"/agents/"+interruptTestSession+"/answers?command_outcomes=true", nil, "alice")
	if response.Code != http.StatusOK {
		w.t.Fatalf("answers: %d %s", response.Code, response.Body)
	}
	return decodeBody[displaymodel.SessionAnswersResponse](w.t, response).Items
}

func (w stopOrderWorld) requireTheReplyStands(message, answer model.Message, send stopOrderSend) {
	w.t.Helper()
	got := w.read(message)
	if got.attempt.ReplyID == nil || *got.attempt.ReplyID != answer.ID || got.attempt.State != model.DeliveryStateSent ||
		got.attempt.WithdrawnAt != nil || got.replies != 1 || got.answered != 1 {
		w.t.Fatalf("after the reply and the Stop: attempt %+v with %d replies and %d message.answered events; want reply %s, sent, not withdrawn, one reply and one event",
			got.attempt, got.replies, got.answered, answer.ID)
	}
	if want := string(send.outcome); deref(got.commandOutcome) != want || (got.commandOutcome == nil) != (want == "") {
		w.t.Fatalf("after the reply and the Stop the attempt holds command outcome %v, want %q", got.commandOutcome, want)
	}
	if len(got.withdrawals) != 0 {
		w.t.Fatalf("a Stop after the reply recorded withdrawals %+v, want none", got.withdrawals)
	}
	requireCommandAnswer(w.t, w.answers(), message, send.outcome)
}

func TestAStopAfterTheSessionsReplyLeavesTheReplyAndWithdrawsNothing(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		for _, send := range stopOrderSends {
			t.Run(fmt.Sprintf("v%d/%s", version, send.name), func(t *testing.T) {
				w := newStopOrderWorld(t, version)
				message := w.send(send.body)
				reply := httptest.NewRecorder()
				w.handler.ServeHTTP(reply, w.replyRequest(message, send))
				if reply.Code != http.StatusCreated {
					t.Fatalf("reply: %d %s, want 201", reply.Code, reply.Body)
				}
				answer := decodeBody[model.Message](t, reply)

				expectInterrupt(t, w.stop("after-reply", message), "after-reply", agentstream.Stopped, []string{}, "")
				w.requireTheReplyStands(message, answer, send)

				retry := httptest.NewRecorder()
				w.handler.ServeHTTP(retry, w.replyRequest(message, send))
				if replay := decodeBody[replyRead](t, retry); retry.Code != http.StatusOK || replay.ID != answer.ID || !replay.Duplicate {
					t.Fatalf("the reply's retry after the Stop: %d %s, want 200 and the stored reply %s marked duplicate", retry.Code, retry.Body, answer.ID)
				}
			})
		}
	}
}

func TestAReplyAfterAStopWithdrewTheAttemptStoresNothing(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		for _, send := range stopOrderSends {
			t.Run(fmt.Sprintf("v%d/%s", version, send.name), func(t *testing.T) {
				w := newStopOrderWorld(t, version)
				message := w.send(send.body)
				expectInterrupt(t, w.stop("before-reply", message), "before-reply", agentstream.Stopped, []string{message.ID}, "")
				before := w.read(message)
				if before.attempt.WithdrawnAt == nil || len(before.withdrawals) != 1 {
					t.Fatalf("after the Stop: attempt %+v with withdrawals %+v, want one withdrawal", before.attempt, before.withdrawals)
				}

				for _, answer := range []struct {
					name    string
					request *http.Request
				}{
					{"body reply", w.replyRequest(message, send)},
					{"error report", w.answerRequest(message, send, "error", "The session closed before it read this message.", model.SessionAnswerCommandRefused)},
				} {
					response := httptest.NewRecorder()
					w.handler.ServeHTTP(response, answer.request)
					if response.Code != http.StatusOK {
						t.Fatalf("%s after the Stop: %d %s, want 200 and the withdrawn attempt", answer.name, response.Code, response.Body)
					}
					if got := decodeBody[model.MessageDelivery](t, response); got.MessageID != message.ID || got.Attempt != 1 ||
						got.WithdrawnAt == nil || !got.WithdrawnAt.Equal(*before.attempt.WithdrawnAt) ||
						got.ReplyID != nil || got.State != before.attempt.State || got.Error != nil {
						t.Fatalf("%s after the Stop answered %+v, want attempt 1 as the Stop left it: %+v", answer.name, got, before.attempt)
					}
				}

				after := w.read(message)
				if after.attempt.ReplyID != nil || after.attempt.WithdrawnAt == nil || !after.attempt.WithdrawnAt.Equal(*before.attempt.WithdrawnAt) ||
					after.attempt.State != before.attempt.State || after.attempt.Error != nil ||
					after.replies != 0 || after.answered != 0 || after.commandOutcome != nil {
					t.Fatalf("after the Stop and the answers: attempt %+v, %d replies, %d message.answered events, command outcome %v; want the withdrawn attempt %+v alone",
						after.attempt, after.replies, after.answered, after.commandOutcome, before.attempt)
				}
				if len(after.withdrawals) != 1 || after.withdrawals[0].ID != before.withdrawals[0].ID {
					t.Fatalf("withdrawals after the answers = %+v, want the Stop's one: %+v", after.withdrawals, before.withdrawals)
				}
				want := model.SessionAnswerCommandOutcome("")
				if send.outcome != "" {
					want = model.SessionAnswerCommandNotSent
				}
				requireCommandAnswer(t, w.answers(), message, want)
			})
		}
	}
}

func TestAReplyThatCommitsWhileAStopWaitsForTheAttemptWins(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		version int
		send    stopOrderSend
	}{
		{1, stopOrderSends[0]},
		{2, stopOrderSends[1]},
	} {
		t.Run(fmt.Sprintf("v%d/%s", row.version, row.send.name), func(t *testing.T) {
			ctx := context.Background()
			w := newStopOrderWorld(t, row.version)
			message := w.send(row.send.body)

			hold, err := w.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the attempt's hold: %v", err)
			}
			defer hold.Rollback(ctx)
			if _, err := hold.Exec(ctx, `select 1 from message_deliveries where message_id = $1 and attempt = 1 for update`, message.ID); err != nil {
				t.Fatalf("hold attempt 1 of %s: %v", message.ID, err)
			}

			replyHandler, replyPID := oneConnectionHandler(t, w.deps)
			replied := serveOn(replyHandler, w.replyRequest(message, row.send))
			if response, early := storetest.WaitForQueuedBehind(t, hold, replyPID, replied); early {
				t.Fatalf("the reply answered %d before it queued behind the attempt's row: %s", response.Code, response.Body)
			}

			stopHandler, stopPID := oneConnectionHandler(t, w.deps)
			setStopped(t, w.stream, interruptTestSession, message.ID)
			stopped := serveRequest(t, stopHandler, http.MethodPost, w.prefix()+interruptTestPath, agentInterruptInput{TurnID: "racing-turn"}, "alice")
			if response, early := storetest.WaitForQueuedBehind(t, hold, stopPID, stopped); early {
				t.Fatalf("the Stop answered %d before it queued behind the attempt's row: %s", response.Code, response.Body)
			}
			waits, err := storetest.LockWaitsOf(ctx, hold, stopPID)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(waits, "tuple") && !strings.Contains(waits, "transactionid") {
				t.Fatalf("the Stop's backend %d waits for %s, want a row lock: the attempt's", stopPID, waits)
			}
			if err := hold.Rollback(ctx); err != nil {
				t.Fatalf("let go of the attempt's row: %v", err)
			}

			reply := awaitResponse(t, replied)
			if reply.Code != http.StatusCreated {
				t.Fatalf("the racing reply: %d %s, want 201", reply.Code, reply.Body)
			}
			answer := decodeBody[model.Message](t, reply)
			expectInterrupt(t, awaitResponse(t, stopped), "racing-turn", agentstream.Stopped, []string{}, "")
			w.requireTheReplyStands(message, answer, row.send)
		})
	}
}

func TestAStopAndAnAcceptOfOneAttemptLeaveItWithdrawnWhicheverCommitsFirst(t *testing.T) {
	t.Parallel()
	for _, acceptFirst := range []bool{true, false} {
		name := "the Stop commits before the accept"
		if acceptFirst {
			name = "the Stop meets the open accept"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w := newStopOrderWorld(t, 1)
			message := w.delivered("Stop this before it runs.")
			const accept = "accept?write_receipt=required"
			if acceptFirst {
				hold := holdAttemptRow(t, w.database, message.ID)
				acceptHandler, acceptPID := oneConnectionHandler(t, w.deps)
				accepting := serveOn(acceptHandler, attemptRequest(t, interruptTestSession, message.ID, accept))
				if response, early := storetest.WaitForQueuedBehind(t, hold, acceptPID, accepting); early {
					t.Fatalf("the accept answered %d before it queued behind attempt 1's row: %s", response.Code, response.Body)
				}
				stopHandler, stopPID := oneConnectionHandler(t, w.deps)
				setStopped(t, w.stream, interruptTestSession, message.ID)
				stopped := serveRequest(t, stopHandler, http.MethodPost, w.prefix()+interruptTestPath, agentInterruptInput{TurnID: "stop-at-accept"}, "alice")
				if response, early := storetest.WaitForQueuedBehind(t, hold, stopPID, stopped); early {
					t.Fatalf("the Stop answered %d before it queued behind the open accept: %s", response.Code, response.Body)
				}
				if err := hold.Rollback(ctx); err != nil {
					t.Fatalf("let go of attempt 1's row: %v", err)
				}
				accepted := awaitResponse(t, accepting)
				if accepted.Code != http.StatusOK {
					t.Fatalf("the accept the Stop met: %d %s, want 200", accepted.Code, accepted.Body)
				}
				if got := decodeBody[acceptedDelivery](t, accepted); got.AcceptedAt == nil || got.WithdrawnAt != nil || got.Answered {
					t.Fatalf("the accept the Stop met answered %+v, want the acceptance it committed before the withdrawal, unanswered", got)
				}
				expectInterrupt(t, awaitResponse(t, stopped), "stop-at-accept", agentstream.Stopped, []string{message.ID}, "")
			} else {
				expectInterrupt(t, w.stop("stop-before-accept", message), "stop-before-accept", agentstream.Stopped, []string{message.ID}, "")
			}
			withdrawn := w.read(message)
			if withdrawn.attempt.WithdrawnAt == nil || len(withdrawn.withdrawals) != 1 {
				t.Fatalf("after the Stop: attempt %+v with withdrawals %+v, want one withdrawal", withdrawn.attempt, withdrawn.withdrawals)
			}

			for _, later := range []struct{ name, path string }{
				{"an accept", accept},
				{"a recovery", "recover"},
			} {
				response := httptest.NewRecorder()
				w.handler.ServeHTTP(response, attemptRequest(t, interruptTestSession, message.ID, later.path))
				if response.Code != http.StatusOK {
					t.Fatalf("%s after the Stop: %d %s, want 200 and the withdrawn attempt", later.name, response.Code, response.Body)
				}
				if got := decodeBody[acceptedDelivery](t, response); !got.Answered || got.WithdrawnAt == nil ||
					!got.WithdrawnAt.Equal(*withdrawn.attempt.WithdrawnAt) {
					t.Fatalf("%s after the Stop answered %+v, want it answered with the Stop's withdrawal at %v, so nothing hands the Send over",
						later.name, got, withdrawn.attempt.WithdrawnAt)
				}
			}
			after := w.read(message)
			if after.attempt.WithdrawnAt == nil || !after.attempt.WithdrawnAt.Equal(*withdrawn.attempt.WithdrawnAt) || len(after.withdrawals) != 1 {
				t.Fatalf("after the accept and the recovery: attempt %+v with withdrawals %+v, want the Stop's one withdrawal standing",
					after.attempt, after.withdrawals)
			}
		})
	}
}

func (w stopOrderWorld) withdrawnSend(body string) (model.Message, model.MessageDelivery) {
	w.t.Helper()
	message := w.delivered(body)
	expectInterrupt(w.t, w.stop("withdraw", message), "withdraw", agentstream.Stopped, []string{message.ID}, "")
	withdrawn := w.attempts(message)
	if len(withdrawn) != 1 || withdrawn[0].WithdrawnAt == nil || withdrawn[0].SessionID != interruptTestSession {
		w.t.Fatalf("after the Stop: attempts %+v, want attempt 1 to %s withdrawn", withdrawn, interruptTestSession)
	}
	return message, withdrawn[0]
}

func (w stopOrderWorld) retriedToTheSession(message model.Message) {
	w.t.Helper()
	retry := retryDelivery(w.t, w.handler, message.ID, "steer", "alice")
	if retry.Code != http.StatusCreated {
		w.t.Fatalf("retry after the Stop: %d %s, want 201", retry.Code, retry.Body)
	}
	retried := decodeBody[model.MessageDelivery](w.t, retry)
	if retried.State == model.DeliveryStatePending {
		retried = settledMessageDelivery(w.t, w.database, message.ID, 2)
	}
	if retried.Attempt != 2 || retried.SessionID != interruptTestSession {
		w.t.Fatalf("retry after the Stop = %+v, want attempt 2 to %s", retried, interruptTestSession)
	}
	if accepted := acceptDelivery(w.t, w.handler, message.ID, 2, interruptTestSession); accepted.Code != http.StatusOK {
		w.t.Fatalf("accept attempt 2 of %s: %d %s", message.ID, accepted.Code, accepted.Body)
	}
}

func (w stopOrderWorld) attempts(message model.Message) []model.MessageDelivery {
	w.t.Helper()
	return readWithdrawnMessage(w.t, w.handler, message.ID).Deliveries
}

func requireAsTheStopLeftIt(t *testing.T, got, was model.MessageDelivery) {
	t.Helper()
	if got.Attempt != was.Attempt || got.WithdrawnAt == nil || !got.WithdrawnAt.Equal(*was.WithdrawnAt) ||
		got.ReplyID != nil || got.State != was.State || got.Error != nil {
		t.Fatalf("attempt %d = %+v, want it as the Stop left it: %+v", was.Attempt, got, was)
	}
}

func (w stopOrderWorld) delivered(body string) model.Message {
	w.t.Helper()
	created := postAgentMessage(w.t, w.handler, interruptTestSession, map[string]any{"body": body, "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		w.t.Fatalf("send %q: %d %s", body, created.Code, created.Body)
	}
	message := decodeBody[model.Message](w.t, created)
	if len(message.Deliveries) == 1 && message.Deliveries[0].State == model.DeliveryStatePending {
		message.Deliveries[0] = settledMessageDelivery(w.t, w.database, message.ID, 1)
	}
	return message
}

func (w stopOrderWorld) seedAttempt(message model.Message, attempt int, session string, accepted, withdrawn bool) {
	w.t.Helper()
	seedExec(w.t, w.database, fmt.Sprintf("attempt %d of %s to %s", attempt, message.ID, session), `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, accepted_at, accepted_as, withdrawn_at)
		values ($1, $2, 'steer', $3, 'sent', case when $4::boolean then now() end,
			case when $4::boolean then 'user_turn' end, case when $5::boolean then now() end)
	`, message.ID, attempt, session, accepted, withdrawn)
}

func TestAReplyNamingAWithdrawnAttemptIsStoredOnTheSessionsRetry(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			w := newStopOrderWorld(t, version)
			message, withdrawn := w.withdrawnSend("Please summarise the last run.")
			w.retriedToTheSession(message)

			reply := httptest.NewRecorder()
			w.handler.ServeHTTP(reply, w.followUpAs(interruptTestSession, message, 1, map[string]any{"body": "The last run passed."}))
			if reply.Code != http.StatusCreated {
				t.Fatalf("reply naming attempt 1: %d %s, want 201 and the reply stored on attempt 2", reply.Code, reply.Body)
			}
			answer := decodeBody[model.Message](t, reply)
			if answer.InReplyTo == nil || *answer.InReplyTo != message.ID {
				t.Fatalf("reply = %+v, want a reply to %s", answer, message.ID)
			}
			attempts := w.attempts(message)
			if len(attempts) != 2 {
				t.Fatalf("attempts after the reply = %+v, want two", attempts)
			}
			requireAsTheStopLeftIt(t, attempts[0], withdrawn)
			if second := attempts[1]; second.Attempt != 2 || second.ReplyID == nil || *second.ReplyID != answer.ID ||
				second.State != model.DeliveryStateSent || second.WithdrawnAt != nil {
				t.Fatalf("attempt 2 after the reply = %+v, want reply %s, sent, not withdrawn", second, answer.ID)
			}

			again := httptest.NewRecorder()
			w.handler.ServeHTTP(again, w.followUpAs(interruptTestSession, message, 1, map[string]any{"body": "The last run passed."}))
			if replay := decodeBody[replyRead](t, again); again.Code != http.StatusOK || replay.ID != answer.ID || !replay.Duplicate {
				t.Fatalf("the reply's retry: %d %s, want 200 and attempt 2's stored reply %s marked duplicate", again.Code, again.Body, answer.ID)
			}
		})
	}
}

func TestAReplyFromTheSessionARetryReachedIsStoredOnItsAttempt(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			w := newStopOrderWorld(t, version)
			message, withdrawn := w.withdrawnSend("Please summarise the last run.")
			seedExec(t, w.database, "the retry's attempt to the session the route reaches now", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state)
				values ($1, 2, 'steer', $2, 'sent')
			`, message.ID, otherInterruptTestSession)

			reply := httptest.NewRecorder()
			w.handler.ServeHTTP(reply, w.followUpAs(otherInterruptTestSession, message, 1, map[string]any{"body": "The last run passed."}))
			if reply.Code != http.StatusCreated {
				t.Fatalf("the second session's reply naming attempt 1: %d %s, want 201 and the reply stored on its attempt 2", reply.Code, reply.Body)
			}
			answer := decodeBody[model.Message](t, reply)
			attempts := w.attempts(message)
			if len(attempts) != 2 {
				t.Fatalf("attempts after the reply = %+v, want two", attempts)
			}
			requireAsTheStopLeftIt(t, attempts[0], withdrawn)
			if second := attempts[1]; second.SessionID != otherInterruptTestSession || second.ReplyID == nil || *second.ReplyID != answer.ID {
				t.Fatalf("attempt 2 after the reply = %+v, want %s's attempt answered by %s", second, otherInterruptTestSession, answer.ID)
			}

			late := httptest.NewRecorder()
			w.handler.ServeHTTP(late, w.followUpAs(interruptTestSession, message, 1, map[string]any{"body": "A late answer."}))
			if late.Code != http.StatusOK {
				t.Fatalf("the first session's late reply: %d %s, want 200 and its withdrawn attempt", late.Code, late.Body)
			}
			requireAsTheStopLeftIt(t, decodeBody[model.MessageDelivery](t, late), withdrawn)
			after := w.attempts(message)
			requireAsTheStopLeftIt(t, after[0], withdrawn)
			if after[1].ReplyID == nil || *after[1].ReplyID != answer.ID {
				t.Fatalf("attempt 2 after the late reply = %+v, want its reply %s alone", after[1], answer.ID)
			}
		})
	}
}

func TestAReplyFromTheSessionThatTookOverAnAttemptNoStopWithdrewIsStoredOnItsAttempt(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			w := newStopOrderWorld(t, version)
			message := w.delivered("Please summarise the last run.")
			w.seedAttempt(message, 2, otherInterruptTestSession, false, false)

			reply := httptest.NewRecorder()
			w.handler.ServeHTTP(reply, w.followUpAs(otherInterruptTestSession, message, 1, map[string]any{"body": "The last run passed."}))
			if reply.Code != http.StatusCreated {
				t.Fatalf("the second session's follow-up naming attempt 1, which no Stop withdrew: %d %s, want 201 and the reply stored on its attempt 2", reply.Code, reply.Body)
			}
			answer := decodeBody[model.Message](t, reply)
			if answer.InReplyTo == nil || *answer.InReplyTo != message.ID {
				t.Fatalf("reply = %+v, want a reply to %s", answer, message.ID)
			}
			attempts := w.attempts(message)
			if len(attempts) != 2 {
				t.Fatalf("attempts after the reply = %+v, want two", attempts)
			}
			if first := attempts[0]; first.Attempt != 1 || first.SessionID != interruptTestSession || first.ReplyID != nil || first.WithdrawnAt != nil {
				t.Fatalf("attempt 1 after the reply = %+v, want %s's attempt with no reply and no withdrawal", first, interruptTestSession)
			}
			if second := attempts[1]; second.Attempt != 2 || second.SessionID != otherInterruptTestSession || second.ReplyID == nil || *second.ReplyID != answer.ID {
				t.Fatalf("attempt 2 after the reply = %+v, want %s's attempt answered by %s", second, otherInterruptTestSession, answer.ID)
			}
		})
	}
}

func TestAReplyNamingAnAttemptNoStopWithdrewStaysOnItAfterARetry(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			w := newStopOrderWorld(t, version)
			created := postAgentMessage(t, w.handler, interruptTestSession, map[string]any{"body": "Please summarise the last run.", "delivery": "steer"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("send: %d %s", created.Code, created.Body)
			}
			message := decodeBody[model.Message](t, created)
			if accepted := acceptDelivery(t, w.handler, message.ID, 1, interruptTestSession); accepted.Code != http.StatusOK {
				t.Fatalf("accept attempt 1 of %s: %d %s", message.ID, accepted.Code, accepted.Body)
			}
			retry := retryDelivery(t, w.handler, message.ID, "aside", "alice")
			if retry.Code != http.StatusCreated {
				t.Fatalf("retry: %d %s, want 201", retry.Code, retry.Body)
			}
			retried := decodeBody[model.MessageDelivery](t, retry)
			if retried.State == model.DeliveryStatePending {
				retried = settledMessageDelivery(t, w.database, message.ID, 2)
			}
			if retried.Attempt != 2 || retried.SessionID != interruptTestSession {
				t.Fatalf("retry = %+v, want attempt 2 to %s", retried, interruptTestSession)
			}

			reply := httptest.NewRecorder()
			w.handler.ServeHTTP(reply, w.followUpAs(interruptTestSession, message, 1, map[string]any{"body": "The last run passed."}))
			if reply.Code != http.StatusCreated {
				t.Fatalf("reply naming attempt 1: %d %s, want 201", reply.Code, reply.Body)
			}
			answer := decodeBody[model.Message](t, reply)
			attempts := w.attempts(message)
			if len(attempts) != 2 {
				t.Fatalf("attempts after the reply = %+v, want two", attempts)
			}
			if first := attempts[0]; first.Attempt != 1 || first.ReplyID == nil || *first.ReplyID != answer.ID || first.WithdrawnAt != nil {
				t.Fatalf("attempt 1 after the reply = %+v, want reply %s and no withdrawal", first, answer.ID)
			}
			if second := attempts[1]; second.Attempt != 2 || second.ReplyID != nil {
				t.Fatalf("attempt 2 after the reply = %+v, want no reply", second)
			}
		})
	}
}

func TestAnErrorReportOrACommandOutcomeKeepsTheAttemptItNames(t *testing.T) {
	t.Parallel()
	w := newStopOrderWorld(t, 1)
	message, withdrawn := w.withdrawnSend("/cost")
	w.retriedToTheSession(message)
	before := w.attempts(message)[1]

	for _, answer := range []struct {
		name    string
		request func(session string, message model.Message, attempt int, fields map[string]any) *http.Request
	}{
		{"without follow_up", w.answerAs},
		{"with follow_up", w.followUpAs},
	} {
		report := httptest.NewRecorder()
		w.handler.ServeHTTP(report, answer.request(interruptTestSession, message, 1, map[string]any{"error": "The session closed before it read this message."}))
		if report.Code != http.StatusOK {
			t.Fatalf("error report naming attempt 1 %s: %d %s, want 200 and attempt 1", answer.name, report.Code, report.Body)
		}
		requireAsTheStopLeftIt(t, decodeBody[model.MessageDelivery](t, report), withdrawn)

		outcome := httptest.NewRecorder()
		w.handler.ServeHTTP(outcome, answer.request(interruptTestSession, message, 1, map[string]any{
			"body": "/cost ran in this session and printed nothing.", "command_outcome": model.SessionAnswerCommandRan,
		}))
		if got := decodeBody[refusalAnswer](t, outcome); outcome.Code != apicode.ReplyForbidden.V1Status() || got.Code != apicode.ReplyForbidden.V1Name() {
			t.Fatalf("command outcome naming attempt 1 %s: %d %s, want %d %s", answer.name, outcome.Code, outcome.Body, apicode.ReplyForbidden.V1Status(), apicode.ReplyForbidden.V1Name())
		}
	}

	attempts := w.attempts(message)
	requireAsTheStopLeftIt(t, attempts[0], withdrawn)
	if second := attempts[1]; second.State != before.State || second.Error != nil || second.ReplyID != nil || second.WithdrawnAt != nil {
		t.Fatalf("attempt 2 after the answers naming attempt 1 = %+v, want it as it was: %+v", second, before)
	}
	var commandOutcome *string
	if err := w.database.Pool.QueryRow(context.Background(), `
		select command_outcome from message_deliveries where message_id = $1 and attempt = 2
	`, message.ID).Scan(&commandOutcome); err != nil || commandOutcome != nil {
		t.Fatalf("attempt 2's command outcome = %v (%v), want none", commandOutcome, err)
	}
}

func (w stopOrderWorld) requireReplyForbidden(what string, response *httptest.ResponseRecorder) {
	w.t.Helper()
	code, status := apicode.ReplyForbidden.V1Name(), apicode.ReplyForbidden.V1Status()
	if w.version == 2 {
		code, status = apicode.ReplyForbidden.Name(), apicode.ReplyForbidden.Status()
	}
	if got := decodeBody[refusalAnswer](w.t, response); response.Code != status || got.Code != code {
		w.t.Fatalf("%s: %d %s, want %d %s", what, response.Code, response.Body, status, code)
	}
}

func (w stopOrderWorld) requireNoReplies(what string, attempts []model.MessageDelivery) {
	w.t.Helper()
	for _, attempt := range attempts {
		if attempt.ReplyID != nil {
			w.t.Fatalf("%s: attempt %d = %+v, want no reply on any attempt", what, attempt.Attempt, attempt)
		}
	}
}

func TestAFollowUpNamingAWithdrawnLaterAttemptStoresNothingAndIsNotMoved(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			w := newStopOrderWorld(t, version)
			message, _ := w.withdrawnSend("Please summarise the last run.")
			w.seedAttempt(message, 2, interruptTestSession, false, true)
			w.seedAttempt(message, 3, interruptTestSession, false, false)
			withdrawn := w.attempts(message)[1]

			reply := httptest.NewRecorder()
			w.handler.ServeHTTP(reply, w.followUpAs(interruptTestSession, message, 2, map[string]any{"body": "The last run passed."}))
			if reply.Code != http.StatusOK {
				t.Fatalf("follow-up naming withdrawn attempt 2: %d %s, want 200 and attempt 2 as the Stop left it", reply.Code, reply.Body)
			}
			requireAsTheStopLeftIt(t, decodeBody[model.MessageDelivery](t, reply), withdrawn)
			attempts := w.attempts(message)
			requireAsTheStopLeftIt(t, attempts[1], withdrawn)
			w.requireNoReplies("after the follow-up naming withdrawn attempt 2", attempts)
		})
	}
}

func TestAFollowUpNamingAnotherSessionsLaterAttemptIsRefusedAndNotMoved(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			w := newStopOrderWorld(t, version)
			message := w.delivered("Please summarise the last run.")
			w.seedAttempt(message, 2, otherInterruptTestSession, false, false)
			w.seedAttempt(message, 3, interruptTestSession, false, false)

			reply := httptest.NewRecorder()
			w.handler.ServeHTTP(reply, w.followUpAs(interruptTestSession, message, 2, map[string]any{"body": "The last run passed."}))
			w.requireReplyForbidden("a follow-up naming another session's attempt 2", reply)
			w.requireNoReplies("after the follow-up naming another session's attempt 2", w.attempts(message))
		})
	}
}

func TestABodyReplyWithoutFollowUpNamingTheFirstAttemptIsNotMoved(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			t.Run("attempt 1 withdrawn", func(t *testing.T) {
				w := newStopOrderWorld(t, version)
				message, withdrawn := w.withdrawnSend("Please summarise the last run.")
				w.retriedToTheSession(message)

				reply := httptest.NewRecorder()
				w.handler.ServeHTTP(reply, w.answerAs(interruptTestSession, message, 1, map[string]any{"body": "The last run passed."}))
				if reply.Code != http.StatusOK {
					t.Fatalf("reply naming withdrawn attempt 1 without follow_up: %d %s, want 200 and attempt 1 as the Stop left it", reply.Code, reply.Body)
				}
				requireAsTheStopLeftIt(t, decodeBody[model.MessageDelivery](t, reply), withdrawn)
				attempts := w.attempts(message)
				requireAsTheStopLeftIt(t, attempts[0], withdrawn)
				w.requireNoReplies("after the reply naming withdrawn attempt 1", attempts)
			})
			t.Run("attempt 1 another session's", func(t *testing.T) {
				w := newStopOrderWorld(t, version)
				message := w.delivered("Please summarise the last run.")
				w.seedAttempt(message, 2, otherInterruptTestSession, false, false)

				reply := httptest.NewRecorder()
				w.handler.ServeHTTP(reply, w.answerAs(otherInterruptTestSession, message, 1, map[string]any{"body": "The last run passed."}))
				w.requireReplyForbidden("a reply naming another session's attempt 1 without follow_up", reply)
				w.requireNoReplies("after the reply naming another session's attempt 1", w.attempts(message))
			})
		})
	}
}

func TestAFollowUpOnTheFirstAttemptFromASessionThatMayAnswerItStaysThere(t *testing.T) {
	t.Parallel()
	const replaced, successor = "ses_moved_a", "ses_moved_b"
	rig := newRoleRouteReplies(t)
	message := rig.direct(t, replaced, "Which release carries the fix?")
	seedExec(t, rig.database, "the successor's own attempt 2", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 2, 'steer', $2, 'sent')
	`, message.ID, successor)
	rig.listener.replace(replaced, successor)

	reply := rig.replyMessage(t, message, successor, map[string]any{"body": "Release 4 carries it."}, true)
	if reply.Code != http.StatusCreated {
		t.Fatalf("the successor's follow-up naming attempt 1: status=%d body=%s, want 201", reply.Code, reply.Body.String())
	}
	answer := decodeBody[roleRouteMessageReply](t, reply)
	if session, state, replyID := rig.messageAttempt(t, message); session != replaced || state != "sent" || replyID == nil || *replyID != answer.ID {
		t.Fatalf("attempt 1 after the follow-up = session %s state %s reply %v, want %s's attempt, sent, with reply %s", session, state, replyID, replaced, answer.ID)
	}
	var second *string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select reply_id::text from message_deliveries where message_id = $1 and attempt = 2
	`, message.ID).Scan(&second); err != nil || second != nil {
		t.Fatalf("attempt 2's reply after the follow-up = %v (%v), want none", second, err)
	}
}

func TestAFollowUpOnAWithdrawnFirstAttemptIsStoredOnTheSessionsTurnAmongItsLaterAttempts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                       string
		secondAccepted, thirdStops bool
	}{
		{"attempt 2 accepted and attempt 3 withdrawn", true, true},
		{"attempt 2 accepted and attempt 3 a card", true, false},
		{"no attempt accepted and attempt 3 withdrawn", false, true},
	} {
		for _, version := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s, v%d", row.name, version), func(t *testing.T) {
				w := newStopOrderWorld(t, version)
				message, withdrawn := w.withdrawnSend("Please summarise the last run.")
				w.seedAttempt(message, 2, interruptTestSession, row.secondAccepted, false)
				w.seedAttempt(message, 3, interruptTestSession, false, row.thirdStops)

				reply := httptest.NewRecorder()
				w.handler.ServeHTTP(reply, w.followUpAs(interruptTestSession, message, 1, map[string]any{"body": "The last run passed."}))
				if reply.Code != http.StatusCreated {
					t.Fatalf("follow-up naming withdrawn attempt 1: %d %s, want 201 and the reply stored on attempt 2", reply.Code, reply.Body)
				}
				answer := decodeBody[model.Message](t, reply)
				attempts := w.attempts(message)
				if len(attempts) != 3 {
					t.Fatalf("attempts after the follow-up = %+v, want three", attempts)
				}
				requireAsTheStopLeftIt(t, attempts[0], withdrawn)
				if second := attempts[1]; second.Attempt != 2 || second.ReplyID == nil || *second.ReplyID != answer.ID {
					t.Fatalf("attempt 2 after the follow-up = %+v, want reply %s", second, answer.ID)
				}
				if third := attempts[2]; third.Attempt != 3 || third.ReplyID != nil {
					t.Fatalf("attempt 3 after the follow-up = %+v, want no reply", third)
				}
			})
		}
	}
}

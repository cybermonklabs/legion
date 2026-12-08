package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A session's reply to a Send and a Stop's withdrawal of the same attempt each say whether the
// Send reached the session, and the one that commits first is the answer: a reply or a command
// outcome stored first keeps the Stop from withdrawing the attempt, and a withdrawal stored first
// keeps the session's reply, and its command outcome, from being stored (recordWithdrawals,
// answerMessageDelivery). These tests hold each order through the real routes on a real store,
// for an ordinary Send, whose reply carries no command metadata, and for a command whose reply
// reports that it ran, through both reply routes.

// stopOrderSend is one Send the tests order a Stop against.
type stopOrderSend struct {
	name, body string
	// outcome is the command outcome the session's reply reports, "" for an ordinary Send.
	outcome model.SessionAnswerCommandOutcome
}

var stopOrderSends = []stopOrderSend{
	{name: "ordinary body", body: "Please summarise the last run."},
	{name: "command outcome", body: "/cost", outcome: model.SessionAnswerCommandRan},
}

// stopOrderWorld is one server on a store of its own whose Stop relay answers as the session's
// stand-in is told to (setStopped), with the reply and Stop routes of one API version.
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

// send is alice's direct Send of body to the Stop's session, which that session accepted as its
// own turn: the one attempt a command outcome may be reported on.
func (w stopOrderWorld) send(body string) model.Message {
	w.t.Helper()
	created := postAgentMessage(w.t, w.handler, interruptTestSession, map[string]any{"body": body, "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		w.t.Fatalf("send %q: %d %s", body, created.Code, created.Body)
	}
	message := decodeBody[model.Message](w.t, created)
	if len(message.Deliveries) != 1 || message.Deliveries[0].SessionID != interruptTestSession {
		w.t.Fatalf("send %q: want one attempt to %s, got %+v", body, interruptTestSession, message.Deliveries)
	}
	if accepted := acceptDelivery(w.t, w.handler, message.ID, 1, interruptTestSession); accepted.Code != http.StatusOK {
		w.t.Fatalf("accept attempt 1 of %s: %d %s", message.ID, accepted.Code, accepted.Body)
	}
	return message
}

// answerRequest is the session's answer to attempt 1 of message through the world's reply route:
// kind is "body" or "error", and the command outcome is the Send's own, where it has one. It is
// built here, on the test's goroutine, for a test that may serve it on another.
func (w stopOrderWorld) answerRequest(message model.Message, send stopOrderSend, kind, text string, outcome model.SessionAnswerCommandOutcome) *http.Request {
	w.t.Helper()
	path := "/api/v1/messages/" + message.ID + "/reply"
	if w.version == 2 {
		path = "/api/v2/messages/" + message.ID + "/replies"
	}
	body := map[string]any{"actor": map[string]any{"kind": "session", "id": interruptTestSession}, "attempt": 1, kind: text}
	if send.outcome != "" {
		body["command_outcome"] = outcome
	}
	request := newDispatchRequest(w.t, http.MethodPost, path, body, "")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

// replyRequest is the session's body reply to attempt 1, with the outcome the Send's command
// reports.
func (w stopOrderWorld) replyRequest(message model.Message, send stopOrderSend) *http.Request {
	w.t.Helper()
	return w.answerRequest(message, send, "body", "The session's answer to "+send.body, send.outcome)
}

// stop has the session's stand-in answer the next Stop by withdrawing message, and sends that
// Stop through the world's Stop route as alice.
func (w stopOrderWorld) stop(turn string, message model.Message) *httptest.ResponseRecorder {
	w.t.Helper()
	setStopped(w.t, w.stream, interruptTestSession, message.ID)
	return dispatchRequest(w.t, w.handler, http.MethodPost, w.prefix()+interruptTestPath, agentInterruptInput{TurnID: turn}, "alice")
}

// serveOn serves request through handler on a goroutine of its own and answers the channel its
// answer lands on.
func serveOn(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

// stopOrderRead is the Send as the store holds it: attempt 1 as the message's read gives it, the
// replies that read lists under the message, the command outcome the attempt's row holds, the
// message.answered events of replies to the message, and the message.withdrawn events naming it.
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

// answers is the session's answers list as a reader that marks commands reads it.
func (w stopOrderWorld) answers() []model.SessionAnswer {
	w.t.Helper()
	response := dispatchRequest(w.t, w.handler, http.MethodGet,
		w.prefix()+"/agents/"+interruptTestSession+"/answers?command_outcomes=true", nil, "alice")
	if response.Code != http.StatusOK {
		w.t.Fatalf("answers: %d %s", response.Code, response.Body)
	}
	return decodeBody[model.SessionAnswersResponse](w.t, response).Items
}

// requireTheReplyStands fails the test unless the session's reply answer is the attempt's stored
// answer, with the Send's command outcome, and no withdrawal of the attempt was recorded.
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

// A reply, with or without a command outcome, commits before the Stop that names its Send: the
// Send reached the session, so the Stop leaves the attempt as the reply left it, records no
// withdrawal, and does not claim the Send in its answer. The reply's own retry is still answered
// the stored reply.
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

// A Stop's withdrawal commits before the session's answer: the Send never reached the session, so
// a body reply, and then an error report, store nothing - no reply, no command outcome, no event -
// and each is answered 200 the withdrawn attempt as it stands, which the route answers for an
// attempt that is already settled. The answers list reads the command as not sent.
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

// A Stop chooses the attempt it withdraws and then writes the withdrawal; a reply that commits
// between the two is first, and the Stop leaves its attempt alone. The test holds the attempt's
// row and nothing else. The reply queues behind that hold at its lock of the attempt, and the Stop,
// which takes no lock the hold or the reply holds before it has chosen the attempt, queues behind
// them at the attempt's row, with that choice made; each is watched by its own backend
// (oneConnectionHandler). The hold then ends: the reply, first in the row's queue, commits, and the
// Stop goes on from the choice it made before the reply was stored.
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

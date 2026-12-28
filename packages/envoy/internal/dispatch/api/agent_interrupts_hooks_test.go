//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheStopRouteAdmitsExactlyTheCallersTheSendRouteAdmits(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	rig := newBrokerTokenRigOn(t, testServerOptions{agentStream: stream})
	caller := newBrokerCaller(t)
	type makeRequest func(path string, body any) *http.Request
	broker := func(name string, answer ciphertoken.Introspection) makeRequest {
		rig.broker.Says(name, answer)
		return func(path string, body any) *http.Request {
			return caller.presenting(t, http.MethodPost, path, name, body)
		}
	}
	browser := func(login string) makeRequest {
		return func(path string, body any) *http.Request {
			return newDispatchRequest(t, http.MethodPost, path, body, login)
		}
	}
	bearer := func(token string) makeRequest {
		return func(path string, body any) *http.Request {
			return brokerRequest(t, http.MethodPost, path, body, "Bearer "+token, "")
		}
	}
	person := broker("person", personScopedTokenAnswer(caller.jkt))
	rows := []struct {
		name    string
		request makeRequest
	}{
		{"no credential", browser("")},
		{"person's browser", browser("alice")},
		{"another person's browser", browser("bob")},
		{"shared token", bearer("agent-token")},
		{"personal token with person", bearer(personalTokenHolding(t, rig.database, model.ScopePerson))},
		{"personal token with no scope", bearer(personalTokenHolding(t, rig.database))},
		{"broker token for a person", person},
		{"broker token for a project", broker("project", liveNamedToken(caller.jkt))},
		{"broker token for a service", broker("service", serviceOnlyToken(caller.jkt))},
		{"broker token for a machine login", broker("machine", machineLoginToken(caller.jkt))},
		{"broker token naming another session", func(path string, body any) *http.Request { return person(path+"?session=s-another", body) }},
		{"read-only token", broker("read", readOnlyToken(caller.jkt))},
		{"read-only token with a cut", broker("cut", cutTokenAnswer(t, caller.jkt, databaseCut(t, rig.database)))},
		{"results token", broker("results", resultsOnlyToken(caller.jkt, resultsTokenProject))},
		{"approve-only token", broker("approve", approveOnlyAnswer(caller.jkt))},
	}
	refusal := func(response *httptest.ResponseRecorder) refusalAnswer {
		return decodeBody[refusalAnswer](t, response)
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			base := prefix + "/agents/" + interruptTestSession
			admitted := 0
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					before := len(stream.Interrupts(interruptTestSession))
					send := rig.serve(row.request(base+"/messages", map[string]string{"body": "Send this", "delivery": "steer"}))
					stop := rig.serve(row.request(base+"/interrupts", map[string]string{"turn_id": row.name}))
					got := stream.Interrupts(interruptTestSession)[before:]
					if send.Code == http.StatusCreated {
						admitted++
						if stop.Code != http.StatusOK || !slices.Equal(got, []string{row.name}) {
							t.Fatalf("send admitted; stop = %d %s, calls = %v; want 200 and one interrupt", stop.Code, stop.Body, got)
						}
						return
					}
					if stop.Code != send.Code || refusal(stop).Code != refusal(send).Code || len(got) != 0 {
						t.Fatalf("send = %d %s; stop = %d %s, calls = %v; want the same refusal and no interrupt", send.Code, send.Body, stop.Code, stop.Body, got)
					}
				})
			}
			if admitted == 0 || admitted == len(rows) {
				t.Fatalf("send admitted %d of %d callers; want some admitted and some refused", admitted, len(rows))
			}
		})
	}
}

func setStopped(t *testing.T, stream *agentstream.Memory, session string, ids ...string) {
	t.Helper()
	if ids == nil {
		ids = []string{}
	}
	body, err := json.Marshal(map[string]any{"v": 1, "outcome": "stopped", "withdrawn": ids})
	if err != nil {
		t.Fatal(err)
	}
	stream.SetInterrupt(session, body)
}

func TestTheStopRouteAnswersEachOutcomeTheSessionGives(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, _, _ := newTestServer(t, testServerOptions{agentStream: stream, envoyURL: withdrawalListenerURL(t)})
	first := sendWithdrawalMessage(t, handler, "", interruptTestSession)
	second := sendWithdrawalMessage(t, handler, "", interruptTestSession)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		const turn = "opaque:turn😀"
		stop := func() *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, prefix+interruptTestPath, agentInterruptInput{TurnID: turn}, "alice")
		}
		before := len(stream.Interrupts(interruptTestSession))
		setStopped(t, stream, interruptTestSession, second.ID, first.ID)
		expectInterrupt(t, stop(), turn, agentstream.Stopped, []string{second.ID, first.ID}, "")
		setStopped(t, stream, interruptTestSession)
		expectInterrupt(t, stop(), turn, agentstream.Stopped, []string{}, "")
		stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
		expectInterrupt(t, stop(), turn, agentstream.NothingToStop, nil, "")
		stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"cannot_stop","reason":"This session cannot stop its turns."}`))
		expectInterrupt(t, stop(), turn, agentstream.CannotStop, nil, "This session cannot stop its turns.")
		if got := stream.Interrupts(interruptTestSession)[before:]; !slices.Equal(got, []string{turn, turn, turn, turn}) {
			t.Fatalf("%s published %v, want each submitted turn ID once", prefix, got)
		}
	}
}

// A stop reaches the session through the agent stream as a frame with no event, and a write's
// recipients are read from its events alone, so each answer the session gives calls the audience
// unknown: a stop that withdrew nothing, one that withdrew a message, whose withdrawal event names
// only some of what the stop reached, and a stop the session could not make.
func TestEveryStopTheSessionAnswersCallsItsAudienceUnknown(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, _, _ := newTestServer(t, testServerOptions{agentStream: stream, envoyURL: withdrawalListenerURL(t)})
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		stop := func(answer string) {
			t.Helper()
			response := dispatchRequest(t, handler, http.MethodPost, prefix+interruptTestPath, agentInterruptInput{TurnID: "turn"}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: the stop the session answered %s = %d %s, want 200", prefix, answer, response.Code, response.Body)
			}
			if recipients := decodeBody[writeRecipientFields](t, response).Recipients; recipients == nil || recipients.Known {
				t.Errorf("%s: the stop the session answered %s named the recipients %+v, want an unknown audience", prefix, answer, recipients)
			}
		}
		setStopped(t, stream, interruptTestSession)
		stop("stopped, with nothing withdrawn")
		setStopped(t, stream, interruptTestSession, sendWithdrawalMessage(t, handler, "", interruptTestSession).ID)
		stop("stopped, with a message withdrawn")
		stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"cannot_stop","reason":"This session cannot stop its turns."}`))
		stop("cannot_stop")
	}
}

func TestShutdownEndsPendingLateStopWork(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		stalled bool
	}{
		{"waiting for a reply", false},
		{"transport stalled", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				lifetime, shutdown := context.WithCancel(t.Context())
				defer shutdown()
				fake := clocktest.New(time.Now())
				start := fake.Now()
				deadline := start.Add(stopAnswerWait)
				defer fake.Set(deadline.Add(lateStopAnswerWindow))
				releaseTransport := make(chan struct{})
				defer close(releaseTransport)
				pending := make(chan context.Context, 1)
				source := interruptSource{Source: agentstream.NewMemory(), answer: func(_, reply context.Context, _, _ string) (agentstream.Frame, error) {
					pending <- reply
					if row.stalled {
						<-releaseTransport
					}
					<-reply.Done()
					return nil, reply.Err()
				}}
				served := register(http.NewServeMux(), lifetime, Deps{AgentStream: source, Clock: fake})
				outcome := make(chan error, 1)
				go func() {
					_, err := served.waitForAgentStop(t.Context(), model.Actor{}, interruptTestSession, "pending", start, deadline, pressTimeAt(start))
					outcome <- err
				}()
				reply := testwait.Receive(t, "the pending Stop's reply context", pending)
				fake.Set(deadline)
				if err := testwait.Receive(t, "the Stop wait's deadline", outcome); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("Stop wait error = %v, want deadline exceeded", err)
				}

				waited := make(chan struct{})
				go func() {
					defer close(waited)
					served.waitBackground()
				}()
				synctest.Wait()
				select {
				case <-waited:
					t.Fatal("the background wait returned with a pending Stop")
				default:
				}
				shutdown()
				synctest.Wait()
				select {
				case <-waited:
				default:
					t.Fatal("the background wait held for a pending Stop after lifetime cancellation")
				}
				if err := reply.Err(); !errors.Is(err, context.Canceled) {
					t.Fatalf("late reply context error = %v, want cancellation before the cutoff", err)
				}
			})
		})
	}
}

func TestTheStopRouteAnswersNoAnswerForASilentAbsentOrUnreadableSession(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	stream := agentstream.NewMemory()
	reached := make(chan struct{}, 1)
	source := interruptSource{Source: stream, answer: func(ctx, reply context.Context, session, turn string) (agentstream.Frame, error) {
		if turn == "silent" {
			reached <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return stream.Interrupt(ctx, reply, session, turn)
	}}
	handler, database, _ := newTestServer(t, testServerOptions{agentStream: source, clock: fake})
	absent := postInterrupt(t, handler, "absent")
	expectStopRefusal(t, absent, apicode.AgentNoAnswer, "no session is listening")
	expectStopCause(t, absent, "no responder")
	_, cases := agentstreamtest.StopCases(t)
	for _, row := range cases {
		if !row.Valid {
			t.Run(row.Name, func(t *testing.T) {
				stream.SetInterrupt(interruptTestSession, agentstream.Frame(row.Value))
				unreadable := postInterrupt(t, handler, "unreadable")
				expectStopRefusal(t, unreadable, apicode.AgentNoAnswer, "invalid stop answer")
				expectStopCause(t, unreadable, "unreadable answer")
			})
		}
	}
	request := newDispatchRequest(t, http.MethodPost, "/api/v1"+interruptTestPath, agentInterruptInput{TurnID: "silent"}, "alice").WithContext(t.Context())
	response := httptest.NewRecorder()
	done := make(chan struct{})
	deadline := fake.Now().Add(stopAnswerWait)
	go func() {
		defer close(done)
		handler.ServeHTTP(response, request)
	}()
	testwait.Receive(t, "the silent request reaching the relay", reached)
	fake.AwaitArmedAt(t, "the route's stop deadline", deadline)
	fake.Set(deadline)
	testwait.Receive(t, "the silent session's HTTP refusal", done)
	expectStopRefusal(t, response, apicode.AgentNoAnswer, "did not answer")
	expectStopCause(t, response, "timeout")
	if got := withdrawalEvents(t, database); len(got) != 0 {
		t.Fatalf("failed stops appended %+v", got)
	}
}

func TestTheStopRouteRefusesASessionIDThatIsNoUUIDBeforeAnySubject(t *testing.T) {
	t.Parallel()
	calls := 0
	source := interruptSource{Source: agentstream.NewMemory(), answer: func(context.Context, context.Context, string, string) (agentstream.Frame, error) {
		calls++
		return nil, agentstream.ErrNoResponder
	}}
	handler, _, _ := newTestServer(t, testServerOptions{agentStream: source})
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, id := range []string{"%2A", "%3E", "a.b", "not-a-uuid", "." + interruptTestSession + "."} {
			response := dispatchRequest(t, handler, http.MethodPost, prefix+"/agents/"+id+"/interrupts", agentInterruptInput{TurnID: "turn"}, "alice")
			expectStopRefusal(t, response, apicode.SessionIDInput, "session uuid")
		}
	}
	if calls != 0 {
		t.Fatalf("invalid session IDs reached the relay %d times", calls)
	}
}

func TestTheStopRouteRefusesABodyWithNoTurnOrAnOversizedTurn(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, _, _ := newTestServer(t, testServerOptions{agentStream: stream})
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		path := prefix + interruptTestPath
		expectStopRefusal(t, dispatchRequest(t, handler, http.MethodPost, path, nil, "alice"), apicode.InvalidJSON, "invalid JSON body")
		for _, body := range []any{
			map[string]any{}, map[string]any{"turn_id": nil}, agentInterruptInput{},
			agentInterruptInput{TurnID: strings.Repeat("😀", contracts.AgentStreamTurnIDChars+1)},
		} {
			expectStopRefusal(t, dispatchRequest(t, handler, http.MethodPost, path, body, "alice"), apicode.InterruptInput, "turn_id")
		}
	}
	if calls := stream.Interrupts(interruptTestSession); len(calls) != 0 {
		t.Fatalf("invalid turns reached the relay: %v", calls)
	}
}

func TestTheStopRouteWithNoRelayIsStreamUnavailable(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	expectStopRefusal(t, postInterrupt(t, handler, "turn"), apicode.StreamUnavailable, "no agent stream relay")
	source := interruptSource{Source: agentstream.NewMemory(), answer: func(context.Context, context.Context, string, string) (agentstream.Frame, error) {
		return nil, errors.New("test transport could not publish")
	}}
	handler, _, _ = newTestServer(t, testServerOptions{agentStream: source})
	expectStopRefusal(t, postInterrupt(t, handler, "turn"), apicode.StreamUnavailable, "relay could not request a stop")
}

const withdrawalOtherRole = "another-role"

func seedRoleMessage(t *testing.T, database *store.Store, issue, role string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into messages (issue_key, author, body, target) values ($1, '{"kind":"user","id":"alice"}', 'For the role.', $2)
		returning id::text
	`, issue, "role:"+role).Scan(&id); err != nil {
		t.Fatalf("seed a message to role:%s: %v", role, err)
	}
	return id
}

func seedRoleQueuedMessage(t *testing.T, database *store.Store, issue, role string) string {
	t.Helper()
	id := seedRoleMessage(t, database, issue, role)
	seedExec(t, database, "an attempt queued for role:"+role, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		values ($1, 1, 'steer', '', 'queued', '{"kind":"user","id":"alice"}')
	`, id)
	return id
}

// The role rows prove that a stop also marks the newest attempt, of two that name no session, of a
// message whose target is a role the stopping session holds; marks the attempt that names the
// session, not a newer failed one that names no session, of another message to that role; and
// marks nothing on a message queued for a role it does not hold.
func TestAStopRecordsEachWithdrawnMessageOnItsAttemptToThisSession(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, database, _ := newTestServer(t, testServerOptions{agentStream: stream, envoyURL: withdrawalListenerURL(t)})
	first := sendWithdrawalMessage(t, handler, "", interruptTestSession)
	second := sendWithdrawalMessage(t, handler, "", interruptTestSession)
	seedExec(t, database, "a newer attempt to the same session and a later one elsewhere", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 2, 'steer', $2, 'queued'), ($1, 3, 'steer', 'another-session', 'queued')
	`, first.ID, interruptTestSession)
	setStopped(t, stream, interruptTestSession, second.ID, first.ID, second.ID)
	expectInterrupt(t, postInterrupt(t, handler, "turn"), "turn", agentstream.Stopped, []string{second.ID, first.ID}, "")
	if got := readWithdrawnMessage(t, handler, first.ID).Deliveries; len(got) != 3 ||
		got[0].WithdrawnAt != nil || got[1].WithdrawnAt == nil || got[2].WithdrawnAt != nil {
		t.Fatalf("withdrawal marks on three attempts = %+v, want one on attempt 2", got)
	}
	if got := readWithdrawnMessage(t, handler, second.ID).Deliveries; len(got) != 1 || got[0].WithdrawnAt == nil {
		t.Fatalf("withdrawal marks = %+v, want one", got)
	}
	issue := createInteractionIssue(t, handler, "STOP", "Test role withdrawal", "Spec").Key
	held := seedRoleQueuedMessage(t, database, issue, withdrawalHeldRole)
	seedExec(t, database, "a second attempt queued for role:"+withdrawalHeldRole, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		values ($1, 2, 'steer', '', 'queued', '{"kind":"user","id":"alice"}')
	`, held)
	unheld := seedRoleQueuedMessage(t, database, issue, withdrawalOtherRole)
	failed := seedRoleMessage(t, database, issue, withdrawalHeldRole)
	seedExec(t, database, "an attempt sent to the holder of role:"+withdrawalHeldRole+" and a newer failed one naming no session", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		values ($1, 1, 'steer', $2, 'sent', '{"kind":"user","id":"alice"}'),
			($1, 2, 'steer', '', 'failed', '{"kind":"user","id":"alice"}')
	`, failed, interruptTestSession)
	setStopped(t, stream, interruptTestSession, unheld, held, failed)
	roleStop := postInterrupt(t, handler, "role turn")
	if got := readWithdrawnMessage(t, handler, held).Deliveries; len(got) != 2 || got[0].WithdrawnAt != nil || got[1].WithdrawnAt == nil {
		t.Fatalf("withdrawal marks on two attempts of the message queued for role:%s = %+v, want one on attempt 2", withdrawalHeldRole, got)
	}
	if got := readWithdrawnMessage(t, handler, unheld).Deliveries; len(got) != 1 || got[0].WithdrawnAt != nil {
		t.Fatalf("withdrawal marks on the message queued for role:%s = %+v, want none", withdrawalOtherRole, got)
	}
	if got := readWithdrawnMessage(t, handler, failed).Deliveries; len(got) != 2 || got[0].WithdrawnAt == nil || got[1].WithdrawnAt != nil {
		t.Fatalf("withdrawal marks on an attempt sent to %s and a newer failed one naming no session = %+v, want one on attempt 1", interruptTestSession, got)
	}
	expectInterrupt(t, roleStop, "role turn", agentstream.Stopped, []string{held, failed}, "")
	events := withdrawalEvents(t, database)
	if len(events) != 4 {
		t.Fatalf("withdrawal events = %+v, want four", events)
	}
	for i, id := range []string{second.ID, first.ID} {
		want := model.MessageWithdrawnEventPayload{MessageID: id, Attempt: i + 1, SessionID: interruptTestSession, Target: "session:" + interruptTestSession, TurnID: "turn"}
		if event := events[i]; event.Payload != want || event.Actor.ID != "alice" || event.Actor.Kind != "user" ||
			event.Issue != nil || event.Seq != 0 || event.Notify {
			t.Errorf("withdrawal[%d] = %+v, want %+v as alice, direct and quiet", i, event, want)
		}
	}
	for i, marked := range []struct {
		id      string
		attempt int
	}{{held, 2}, {failed, 1}} {
		want := model.MessageWithdrawnEventPayload{MessageID: marked.id, Attempt: marked.attempt, SessionID: interruptTestSession, Target: "role:" + withdrawalHeldRole, TurnID: "role turn"}
		if event := events[2+i]; event.Payload != want || event.Actor.ID != "alice" || event.Actor.Kind != "user" ||
			event.Issue == nil || *event.Issue != issue || event.Seq == 0 || event.Notify {
			t.Errorf("withdrawal[%d] = %+v, want %+v as alice, on %s and quiet", 2+i, event, want, issue)
		}
	}
}

// A Stop's press time is read from the database's clock, and here that read is held, as a slow
// database would hold it. The session is still asked. An answer that withdraws nothing reaches the
// caller while the read is held. An answer that withdraws a message waits for the read, which ends
// at the Stop's answer deadline; the caller then gets the record failure, and nothing is withdrawn.
func TestAStopReachesTheSessionWhileItsPressTimeReadIsHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		withdraws bool
	}{
		{name: "answer withdraws nothing"},
		{name: "answer withdraws a message", withdraws: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const turn = "held-press"
			asked := make(chan struct{})
			answers := make(chan agentstream.Frame)
			ended := t.Context().Done()
			source := interruptSource{Source: agentstream.NewMemory(), answer: func(send, _ context.Context, _, _ string) (agentstream.Frame, error) {
				close(asked)
				select {
				case frame := <-answers:
					return frame, nil
				case <-send.Done():
					return nil, send.Err()
				case <-ended:
					return nil, context.Canceled
				}
			}}
			release, _ := heldUntilReleased(t)
			held := &heldPressRead{reached: make(chan struct{}), returned: make(chan struct{}), release: release}
			fake := clocktest.New(time.Now())
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: source, clock: fake, envoyURL: withdrawalListenerURL(t), tracer: held})
			withdrawn := []string{}
			if row.withdraws {
				withdrawn = append(withdrawn, sendWithdrawalMessage(t, handler, "", interruptTestSession).ID)
			}
			answer, err := json.Marshal(map[string]any{"v": 1, "outcome": "stopped", "withdrawn": withdrawn})
			if err != nil {
				t.Fatal(err)
			}
			start := fake.Now()
			deadline := start.Add(stopAnswerWait)
			defer fake.Set(deadline.Add(lateStopAnswerWindow))

			request := newDispatchRequest(t, http.MethodPost, "/api/v1"+interruptTestPath, agentInterruptInput{TurnID: turn}, "alice")
			response := httptest.NewRecorder()
			returned := make(chan struct{})
			held.armed.Store(true)
			go func() {
				defer close(returned)
				handler.ServeHTTP(response, request)
			}()
			testwait.Receive(t, "the Stop to ask the session while its press-time read is held", asked)
			testwait.Receive(t, "the Stop's press-time read to be held", held.reached)
			answers <- answer
			if !row.withdraws {
				testwait.Receive(t, "the Stop's answer while its press-time read is held", returned)
				expectInterrupt(t, response, turn, agentstream.Stopped, []string{}, "")
				select {
				case <-held.returned:
					t.Fatal("the press-time read returned before the Stop's deadline")
				default:
				}
			} else {
				fake.AwaitArmedAt(t, "the in-time Stop's withdrawal write", start.Add(served.keyedRunLimit()))
				select {
				case <-returned:
					t.Fatalf("the Stop answered %d %s before its press-time read ended", response.Code, response.Body)
				default:
				}
				fake.Set(deadline)
				testwait.Receive(t, "the Stop's answer once its press-time read ran out its deadline", returned)
				expectStopRefusal(t, response, apicode.InternalError, "internal server error")
				if got := withdrawalEvents(t, database); len(got) != 0 {
					t.Fatalf("a Stop with no press time wrote withdrawal events %+v", got)
				}
			}
			awaitStopWork(t, served)
		})
	}
}

func TestAStopRecordsNothingForAMessageToAnotherSessionOrNoMessage(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	logs, logger := serverLog()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: stream, envoyURL: withdrawalListenerURL(t), logger: logger})
	other := sendWithdrawalMessage(t, handler, "", otherInterruptTestSession)
	setStopped(t, stream, interruptTestSession, other.ID, uuid.NewString(), "not-a-uuid")
	expectInterrupt(t, postInterrupt(t, handler, "turn"), "turn", agentstream.Stopped, []string{}, "")
	if events := withdrawalEvents(t, database); len(events) != 0 {
		t.Fatalf("skipped withdrawals appended %+v", events)
	}
	if got := readWithdrawnMessage(t, handler, other.ID).Deliveries[0].WithdrawnAt; got != nil {
		t.Fatalf("attempt to another session was withdrawn at %v", got)
	}
	served.detached.Wait()
	lines := slices.Collect(strings.Lines(logs.Lines("dispatch: agent stop")))
	if len(lines) != 1 || !strings.Contains(lines[0], "withdrawn_recorded=0 withdrawn_skipped=3") {
		t.Fatalf("stop logs = %v, want zero recorded and three skipped", lines)
	}
}

func TestASecondAnswerNamingTheSameMessageWritesNothingMore(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, database, _ := newTestServer(t, testServerOptions{agentStream: stream, envoyURL: withdrawalListenerURL(t)})
	message := sendWithdrawalMessage(t, handler, "", interruptTestSession)
	setStopped(t, stream, interruptTestSession, message.ID)
	expectInterrupt(t, postInterrupt(t, handler, "first"), "first", agentstream.Stopped, []string{message.ID}, "")
	first := readWithdrawnMessage(t, handler, message.ID).Deliveries[0].WithdrawnAt
	expectInterrupt(t, postInterrupt(t, handler, "second"), "second", agentstream.Stopped, []string{message.ID}, "")
	after := readWithdrawnMessage(t, handler, message.ID).Deliveries[0].WithdrawnAt
	if first == nil || after == nil || !first.Equal(*after) {
		t.Fatalf("withdrawn_at before = %v, after = %v; want same timestamp", first, after)
	}
	if got := withdrawalEvents(t, database); len(got) != 1 || got[0].Payload.TurnID != "first" {
		t.Fatalf("withdrawal events = %+v, want just the first stop", got)
	}
}

func TestAWithdrawalOfAnIssueMessageAndADirectMessageLocksBothOwners(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, database, _ := newTestServer(t, testServerOptions{agentStream: stream, envoyURL: withdrawalListenerURL(t)})
	issue := createInteractionIssue(t, handler, "STOP", "Test issue withdrawal", "Spec")
	onIssue := sendWithdrawalMessage(t, handler, issue.Key, interruptTestSession)
	direct := sendWithdrawalMessage(t, handler, "", interruptTestSession)
	setStopped(t, stream, interruptTestSession, direct.ID, onIssue.ID)
	expectInterrupt(t, postInterrupt(t, handler, "both"), "both", agentstream.Stopped, []string{direct.ID, onIssue.ID}, "")
	got := withdrawalEvents(t, database)
	if len(got) != 2 || got[0].Issue != nil || got[0].Seq != 0 || got[0].Notify ||
		got[1].Issue == nil || *got[1].Issue != issue.Key || got[1].Seq == 0 || got[1].Notify {
		t.Fatalf("withdrawal event ownership = %+v; want a quiet direct event and a quiet issue event", got)
	}
	for _, event := range got {
		if event.PublishedAt == nil || len(event.Destinations) != 0 {
			t.Errorf("withdrawal event %d: published_at=%v destinations=%v, want settled without any Envoy destination", event.ID, event.PublishedAt, event.Destinations)
		}
	}
}

func TestAReadAtACutCarriesAWithdrawalOnlyFromItsTime(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, database, _ := newTestServer(t, testServerOptions{agentStream: stream, envoyURL: withdrawalListenerURL(t)})
	message := sendWithdrawalMessage(t, handler, "", interruptTestSession)
	before := databaseClock(t, database)
	setStopped(t, stream, interruptTestSession, message.ID)
	expectInterrupt(t, postInterrupt(t, handler, "turn"), "turn", agentstream.Stopped, []string{message.ID}, "")
	after := databaseClock(t, database)
	for _, row := range []struct {
		cut       time.Time
		withdrawn bool
	}{{before, false}, {after, true}} {
		got := readWithdrawnMessage(t, handler, message.ID+"?as_of="+row.cut.UTC().Format(time.RFC3339Nano)).Deliveries
		if len(got) != 1 || (got[0].WithdrawnAt != nil) != row.withdrawn {
			t.Fatalf("delivery at %v = %+v, want withdrawal %t", row.cut, got, row.withdrawn)
		}
	}
}

func TestTheStopAnswersOnlyAfterTheWithdrawalCommits(t *testing.T) {
	t.Parallel()
	client, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	stream := agentstream.NewMemory()
	source := interruptSource{Source: stream, answer: func(ctx, reply context.Context, session, turn string) (agentstream.Frame, error) {
		frame, err := stream.Interrupt(ctx, reply, session, turn)
		disconnect()
		return frame, err
	}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: source, envoyURL: withdrawalListenerURL(t)})
	message := sendWithdrawalMessage(t, handler, "", interruptTestSession)
	setStopped(t, stream, interruptTestSession, message.ID)
	feed, _, _ := subscribeRelay(t, served.eventRelay)
	response := httptest.NewRecorder()
	writer := interruptCommitObserver{ResponseWriter: response, beforeOK: func() {
		var withdrawnAt *time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			select withdrawn_at from message_deliveries where message_id = $1 and attempt = 1
		`, message.ID).Scan(&withdrawnAt); err != nil || withdrawnAt == nil {
			t.Errorf("withdrawal at WriteHeader(200) = %v (%v), want a committed timestamp", withdrawnAt, err)
		}
	}}
	request := newDispatchRequest(t, http.MethodPost, "/api/v1"+interruptTestPath, agentInterruptInput{TurnID: "turn"}, "alice")
	handler.ServeHTTP(writer, request.WithContext(client))
	expectInterrupt(t, response, "turn", agentstream.Stopped, []string{message.ID}, "")
	got := withdrawalEvents(t, database)
	if len(got) != 1 {
		t.Fatalf("committed events = %+v, want one", got)
	}
	if broadcast := testwait.Receive(t, "the committed withdrawal on the live event feed", feed).Event; broadcast.Type != "message.withdrawn" || broadcast.ID != got[0].ID {
		t.Fatalf("live event = %+v, want message.withdrawn event %d", broadcast, got[0].ID)
	}
}

func TestTheStopRouteRecordsAWithdrawalIfTheClientDisconnectsBeforeTheReply(t *testing.T) {
	t.Parallel()
	const turnID = "turn"
	client, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	published := make(chan [2]string, 1)
	replies := make(chan agentstream.Frame, 1)
	defer close(replies)
	source := interruptSource{Source: agentstream.NewMemory(), answer: func(ctx, _ context.Context, session, turn string) (agentstream.Frame, error) {
		published <- [2]string{session, turn}
		frame := <-replies
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return frame, nil
	}}
	handler, database, _ := newTestServer(t, testServerOptions{agentStream: source, envoyURL: withdrawalListenerURL(t)})
	message := sendWithdrawalMessage(t, handler, "", interruptTestSession)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1"+interruptTestPath, agentInterruptInput{TurnID: turnID}, "alice")
	response := httptest.NewRecorder()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		handler.ServeHTTP(response, request.WithContext(client))
	}()

	if got := testwait.Receive(t, "the published stop request", published); got != [2]string{interruptTestSession, turnID} {
		t.Fatalf("published stop = %v, want %s on %s", got, turnID, interruptTestSession)
	}
	disconnect()
	replies <- agentstream.Frame(`{"v":1,"outcome":"stopped","withdrawn":["` + message.ID + `"]}`)
	testwait.Receive(t, "the handler to finish after the session replies", returned)

	expectInterrupt(t, response, turnID, agentstream.Stopped, []string{message.ID}, "")
	if got := readWithdrawnMessage(t, handler, message.ID).Deliveries; len(got) != 1 || got[0].WithdrawnAt == nil {
		t.Fatalf("delivery attempts = %+v, want one with a committed withdrawal", got)
	}
	want := model.MessageWithdrawnEventPayload{MessageID: message.ID, Attempt: 1, SessionID: interruptTestSession, Target: "session:" + interruptTestSession, TurnID: turnID}
	if got := withdrawalEvents(t, database); len(got) != 1 || got[0].Payload != want {
		t.Fatalf("withdrawal events = %+v, want one with payload %+v", got, want)
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestTheStopRouteLogsOneLineForEachStop(t *testing.T) {
	fake := clocktest.New(time.Now())
	stream := agentstream.NewMemory()
	source := interruptSource{Source: stream, answer: func(ctx, reply context.Context, session, turn string) (agentstream.Frame, error) {
		fake.Set(fake.Now().Add(37 * time.Millisecond))
		return stream.Interrupt(ctx, reply, session, turn)
	}}
	var holdRegistry, registryDown, stopping atomic.Bool
	registryStarted, releaseRegistry := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseRegistry) })
	delivering, err := url.Parse(withdrawalListenerURL(t))
	if err != nil {
		t.Fatalf("parse the delivering listener's URL: %v", err)
	}
	relayed := httputil.NewSingleHostReverseProxy(delivering)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !stopping.Load() {
			relayed.ServeHTTP(w, r)
			return
		}
		if r.URL.Path != "/v1/registry/"+interruptTestSession {
			http.NotFound(w, r)
			return
		}
		fake.Set(fake.Now().Add(time.Second))
		if holdRegistry.Swap(false) {
			close(registryStarted)
			select {
			case <-releaseRegistry:
			case <-r.Context().Done():
				return
			}
		}
		if registryDown.Load() {
			http.Error(w, "private registry diagnostic", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"plugin":"@legion/stand-in","plugin_version":"123.4.5"}`)
	}))
	defer listener.Close()
	defer release()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: source, clock: fake, envoyURL: listener.URL})
	message := sendWithdrawalMessage(t, handler, "", interruptTestSession)
	rejected := sendWithdrawalMessage(t, handler, "", interruptTestSession)
	stopping.Store(true)
	fake.Set(databaseClock(t, database))
	setStopped(t, stream, interruptTestSession, message.ID, "bad-message-id")
	token := personalTokenHolding(t, database, model.ScopePerson)
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logs, nil))
	holdRegistry.Store(true)
	personRequest := newDispatchRequest(t, http.MethodPost, "/api/v1"+interruptTestPath, agentInterruptInput{TurnID: "person-turn"}, "alice")
	personResponse := httptest.NewRecorder()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		handler.ServeHTTP(personResponse, personRequest)
	}()
	testwait.Receive(t, "the registry lookup to enter the held GET", registryStarted)
	testwait.Receive(t, "the Stop handler to return while the registry GET is held", returned)
	expectInterrupt(t, personResponse, "person-turn", agentstream.Stopped, []string{message.ID}, "")
	release()
	served.detached.Wait()
	request := brokerRequest(t, http.MethodPost, "/api/v2"+interruptTestPath+"?session=acting-session", agentInterruptInput{TurnID: "agent-turn"}, "Bearer "+token, "")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	expectInterrupt(t, response, "agent-turn", agentstream.Stopped, []string{message.ID}, "")
	served.detached.Wait()
	registryDown.Store(true)
	stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":2,"outcome":"stopped"}`))
	expectStopRefusal(t, postInterrupt(t, handler, "bad-answer"), apicode.AgentNoAnswer, "invalid stop answer")
	served.detached.Wait()
	registryDown.Store(false)
	seedExec(t, database, "an attempt that refuses its withdrawal update", `
		alter table message_deliveries add constraint test_withdrawal_refused
		check (withdrawn_at is null) not valid
	`)
	setStopped(t, stream, interruptTestSession, rejected.ID)
	if response := postInterrupt(t, handler, "record-failure"); response.Code != http.StatusInternalServerError {
		t.Fatalf("a failed withdrawal write answered %d %s, want 500", response.Code, response.Body)
	}
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1"+interruptTestPath, agentInterruptInput{TurnID: "refused-turn"}, ""); response.Code < 400 {
		t.Fatalf("unauthenticated stop reached the relay: %d %s", response.Code, response.Body)
	}
	served.detached.Wait()
	lines := slices.Collect(strings.Lines(logs.Lines("dispatch: agent stop")))
	if len(lines) != 4 || strings.Contains(logs.String(), message.Body) || strings.Contains(logs.String(), "private registry diagnostic") {
		t.Fatalf("expected four stop lines without message or registry bodies: %v", lines)
	}
	for i, row := range []struct {
		kind, actingSession, turn, outcome string
		recorded, skipped                  float64
		extra                              map[string]any
	}{
		{"person", "", "person-turn", "stopped", 1, 1, nil},
		{"agent", "acting-session", "agent-turn", "stopped", 0, 2, nil},
		{"person", "", "bad-answer", "no_answer", 0, 0, map[string]any{
			"cause": stopNoAnswerCause(t, "unreadable answer"), "session_plugin_error": "registry read failed",
			"session_plugin": "", "session_plugin_version": "",
		}},
		{"person", "", "record-failure", "stopped", 0, 0, map[string]any{"record_error": true}},
	} {
		fields := map[string]any{
			"level": "INFO", "session_id": interruptTestSession, "caller_kind": row.kind, "person": "alice",
			"acting_session": row.actingSession, "session_plugin": "@legion/stand-in", "session_plugin_version": "123.4.5",
			"turn_id": row.turn, "outcome": row.outcome, "withdrawn_recorded": row.recorded,
			"withdrawn_skipped": row.skipped, "elapsed_ms": float64(37),
			"cause": nil, "record_error": nil, "session_plugin_error": nil,
		}
		for key, want := range row.extra {
			fields[key] = want
		}
		expectStopLog(t, lines[i], fields)
	}
}

// Shutdown ends only the wait for a late answer. A session that answers before the deadline,
// while Dispatch drains, still answers its caller.
func TestShutdownStillHandsAnInTimeStopAnswerToTheCaller(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		lifetime, shutdown := context.WithCancel(t.Context())
		defer shutdown()
		fake := clocktest.New(time.Now())
		start := fake.Now()
		deadline := start.Add(stopAnswerWait)
		defer fake.Set(deadline.Add(lateStopAnswerWindow))
		const stopped = `{"v":1,"outcome":"stopped","withdrawn":[]}`
		asked := make(chan struct{})
		answer := make(chan struct{})
		source := interruptSource{Source: agentstream.NewMemory(), answer: func(_, reply context.Context, _, _ string) (agentstream.Frame, error) {
			close(asked)
			select {
			case <-reply.Done():
				return nil, reply.Err()
			case <-answer:
				return agentstream.Frame(stopped), nil
			}
		}}
		served := register(http.NewServeMux(), lifetime, Deps{AgentStream: source, Clock: fake})
		type result struct {
			frame agentstream.Frame
			err   error
		}
		outcome := make(chan result, 1)
		go func() {
			frame, err := served.waitForAgentStop(t.Context(), model.Actor{}, interruptTestSession, "in-time", start, deadline, pressTimeAt(start))
			outcome <- result{frame, err}
		}()
		testwait.Receive(t, "the Stop request to reach the session", asked)
		shutdown()
		synctest.Wait()
		close(answer)
		synctest.Wait()
		fake.Set(deadline)
		got := testwait.Receive(t, "the Stop wait to return", outcome)
		if got.err != nil || string(got.frame) != stopped {
			t.Fatalf("Stop answered before its deadline during shutdown = %q, %v; want the session's answer %s", got.frame, got.err, stopped)
		}
	})
}

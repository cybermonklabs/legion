package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const interruptTestSession = "6aa5f170-2fe7-4444-a65a-01da43530be1"
const otherInterruptTestSession = "d903e748-7771-45f7-a83f-ed0246c7832a"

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

const interruptTestPath = "/agents/" + interruptTestSession + "/interrupts"

func postInterrupt(t *testing.T, handler http.Handler, turnID string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1"+interruptTestPath, agentInterruptInput{TurnID: turnID}, "alice")
}

func expectInterrupt(t *testing.T, response *httptest.ResponseRecorder, turnID string, outcome agentstream.StopOutcome, withdrawn []string, reason string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("stop = %d %s, want 200", response.Code, response.Body)
	}
	got := decodeBody[agentInterruptResponse](t, response)
	if got.TurnID != turnID || got.Outcome != outcome || got.Reason != reason ||
		(got.Withdrawn == nil) != (withdrawn == nil) ||
		(withdrawn != nil && !slices.Equal(*got.Withdrawn, withdrawn)) {
		t.Fatalf("stop = %s, want turn %s, outcome %s, withdrawals %#v, reason %q", response.Body, turnID, outcome, withdrawn, reason)
	}
}

func expectStopRefusal(t *testing.T, response *httptest.ResponseRecorder, code apicode.Code, message string) {
	t.Helper()
	got := decodeBody[refusalAnswer](t, response)
	if response.Code != code.V1Status() || got.Code != code.V1Name() || !strings.Contains(got.Error, message) {
		t.Fatalf("stop = %d %s, want %d %s naming %q", response.Code, response.Body, code.V1Status(), code.V1Name(), message)
	}
}

func stopNoAnswerCause(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("../../../../contracts/fixtures/agent-interrupt-no-answer.json")
	if err != nil {
		t.Fatalf("read Stop no-answer fixture: %v", err)
	}
	var cases []struct {
		Name  string                         `json:"name"`
		Valid bool                           `json:"valid"`
		Value agentInterruptNoAnswerResponse `json:"value"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("decode Stop no-answer fixture: %v", err)
	}
	for _, row := range cases {
		if row.Name == name && row.Valid && row.Value.Cause != "" {
			return row.Value.Cause
		}
	}
	t.Fatalf("Stop no-answer fixture has no valid cause for %q", name)
	return ""
}

func expectStopCause(t *testing.T, response *httptest.ResponseRecorder, name string) {
	t.Helper()
	want := stopNoAnswerCause(t, name)
	got := decodeBody[map[string]any](t, response)["cause"]
	if got != want {
		t.Fatalf("stop cause = %v, want %s in %s", got, want, response.Body)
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

func withdrawalListenerURL(t *testing.T) string {
	t.Helper()
	return newQueueingListener(t, map[string]fakeSession{
		interruptTestSession:      {title: "stop target", capabilities: []string{"steer"}},
		otherInterruptTestSession: {title: "other session", capabilities: []string{"steer"}},
	}).url
}

func sendWithdrawalMessage(t *testing.T, handler http.Handler, issue, session string) model.Message {
	t.Helper()
	path := "/api/v1/agents/" + session + "/messages"
	body := map[string]string{"body": "Do not log these message words", "delivery": "steer"}
	if issue != "" {
		path = "/api/v1/issues/" + issue + "/messages"
		body["target"] = "session:" + session
	}
	response := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("seed targeted message: %d %s", response.Code, response.Body)
	}
	message := decodeBody[model.Message](t, response)
	if len(message.Deliveries) != 1 {
		t.Fatalf("seed targeted message: want one attempt, got %+v", message.Deliveries)
	}
	if message.Deliveries[0].State == model.DeliveryStatePending {
		message.Deliveries[0] = settledMessageDelivery(t, databaseServing(t, handler), message.ID, 1)
	}
	if message.Deliveries[0].SessionID != session {
		t.Fatalf("seed targeted message: want one attempt to %s, got %+v", session, message.Deliveries)
	}
	return message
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

func expectHiddenInterrupt(t *testing.T, response *httptest.ResponseRecorder, reason string) {
	t.Helper()
	if strings.Contains(response.Body.String(), reason) {
		t.Fatalf("stop disclosed the protected producer reason: %d %s", response.Code, response.Body)
	}
	expectStopRefusal(t, response, apicode.AgentNoAnswer, "no session is listening")
	expectStopCause(t, response, "no responder")
	if answer := decodeBody[map[string]any](t, response); answer["reason"] != nil || answer["outcome"] != nil || answer["withdrawn"] != nil {
		t.Fatalf("hidden stop disclosed a producer answer: %s", response.Body)
	}
}

func TestTheStopRouteKeepsHiddenSessionReasonsPrivate(t *testing.T) {
	t.Parallel()
	const reason = "protected stop diagnostic from VAULT"
	const missingSession = "00000000-0000-4000-8000-000000000823"
	for _, relay := range []bool{true, false} {
		name := "responding"
		if !relay {
			name = "unconfigured"
		}
		t.Run(name, func(t *testing.T) {
			stream := agentstream.NewMemory()
			stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"cannot_stop","reason":"`+reason+`"}`))
			stream.SetInterrupt(otherInterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"cannot_stop","reason":"public stop diagnostic"}`))
			stream.SetInterrupt(reviewerSessionID, agentstream.Frame(`{"v":1,"outcome":"cannot_stop","reason":"own public stop diagnostic"}`))
			options := testServerOptions{}
			if relay {
				options.agentStream = stream
			}
			rig := newBrokerTokenRigOn(t, options)
			createPlainIssue(t, rig.handler, "OPEN")
			createPlainIssue(t, rig.handler, "VAULT")
			for _, use := range []store.SessionUse{
				{Session: interruptTestSession, Person: "alice", Project: "OPEN", Projects: []string{"OPEN"}, Broker: true},
				{Session: interruptTestSession, Person: "alice", Project: "VAULT", Projects: []string{"VAULT"}, Broker: true},
				{Session: otherInterruptTestSession, Person: "alice", Project: "OPEN", Projects: []string{"OPEN"}, Broker: true},
				{Session: reviewerSessionID, Person: "bob@example.com", Project: "OPEN", Projects: []string{"OPEN"}, Broker: true},
			} {
				if settled, err := store.RecordSessionUse(t.Context(), rig.database.Pool, use); err != nil || !settled {
					t.Fatalf("record canonical session use: settled=%t error=%v", settled, err)
				}
			}
			wantSessionUse(t, rig.database, interruptTestSession, "OPEN", "broker", "alice", "OPEN", "VAULT")
			caller := newBrokerCaller(t)
			rig.broker.Says("person", personScopedTokenAnswer(caller.jkt))
			personal := personalTokenHolding(t, rig.database, model.ScopePerson)
			requests := []struct {
				name string
				make func(string, any) *http.Request
			}{
				{"browser", func(path string, body any) *http.Request {
					return newDispatchRequest(t, http.MethodPost, path, body, "bob@example.com")
				}},
				{"personal", func(path string, body any) *http.Request {
					request := brokerRequest(t, http.MethodPost, path, body, "Bearer "+personal, "")
					request.Header.Set("Content-Type", "application/json")
					return request
				}},
				{"broker_person", func(path string, body any) *http.Request {
					request := caller.presenting(t, http.MethodPost, path, "person", body)
					request.Header.Set("Content-Type", "application/json")
					return request
				}},
			}
			for _, version := range []string{"v1", "v2"} {
				if relay {
					path := "/api/" + version + interruptTestPath
					for _, request := range requests {
						expectInterrupt(t, rig.serve(request.make(path, agentInterruptInput{TurnID: "all-public"})), "all-public", agentstream.CannotStop, nil, reason)
					}
				}
			}
			makeMessageProjectPrivate(t, rig.deps)
			seedMember(t, rig.database, rig.deps, "bob@example.com", "full", "")
			for _, version := range []string{"v1", "v2"} {
				t.Run(version, func(t *testing.T) {
					for _, request := range requests {
						t.Run(request.name, func(t *testing.T) {
							for _, input := range []struct {
								name string
								body any
							}{
								{"valid", agentInterruptInput{TurnID: "turn"}},
								{"missing_turn", map[string]any{}},
								{"empty_turn", agentInterruptInput{}},
								{"oversized_turn", agentInterruptInput{TurnID: strings.Repeat("x", contracts.AgentStreamTurnIDChars+1)}},
							} {
								t.Run(input.name, func(t *testing.T) {
									path := "/api/" + version + "/agents/"
									before := len(stream.Interrupts(interruptTestSession))
									hidden := rig.serve(request.make(path+interruptTestSession+"/interrupts", input.body))
									missing := rig.serve(request.make(path+missingSession+"/interrupts", input.body))
									expectHiddenInterrupt(t, hidden, reason)
									expectHiddenInterrupt(t, missing, reason)
									if differences := answerDifferences(hidden, missing, strings.NewReplacer(missingSession, interruptTestSession)); len(differences) != 0 {
										t.Fatalf("hidden and missing stops differ: %s", strings.Join(differences, "; "))
									}
									if got := len(stream.Interrupts(interruptTestSession)); got != before {
										t.Fatalf("hidden stop reached the producer: %d requests before, %d after", before, got)
									}
								})
							}
							for _, body := range []any{nil, map[string]any{"turn_id": 7}} {
								path := "/api/" + version + "/agents/"
								hidden := rig.serve(request.make(path+interruptTestSession+"/interrupts", body))
								missing := rig.serve(request.make(path+missingSession+"/interrupts", body))
								expectStopRefusal(t, hidden, apicode.InvalidJSON, "invalid JSON body")
								if differences := answerDifferences(hidden, missing, strings.NewReplacer(missingSession, interruptTestSession)); len(differences) != 0 {
									t.Fatalf("malformed hidden and missing stops differ: %s", strings.Join(differences, "; "))
								}
							}
							permitted := "/api/" + version + "/agents/" + otherInterruptTestSession + "/interrupts"
							if relay {
								expectInterrupt(t, rig.serve(request.make(permitted, agentInterruptInput{TurnID: "permitted"})), "permitted", agentstream.CannotStop, nil, "public stop diagnostic")
							} else {
								expectStopRefusal(t, rig.serve(request.make(permitted, agentInterruptInput{TurnID: "permitted"})), apicode.StreamUnavailable, "no agent stream relay")
							}
							expectStopRefusal(t, rig.serve(request.make(permitted, agentInterruptInput{})), apicode.InterruptInput, "turn_id")
						})
					}
					if relay {
						authorized := dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+interruptTestPath, agentInterruptInput{TurnID: "authorized"}, "alice")
						expectInterrupt(t, authorized, "authorized", agentstream.CannotStop, nil, reason)
					}
				})
			}
			storetest.CompleteSessionHistory(t, rig.database)
			seedMember(t, rig.database, rig.deps, "bob@example.com", "restricted", "OPEN")
			for _, version := range []string{"v1", "v2"} {
				t.Run("restricted/"+version, func(t *testing.T) {
					path := "/api/" + version + "/agents/"
					own := dispatchRequest(t, rig.handler, http.MethodPost, path+reviewerSessionID+"/interrupts", agentInterruptInput{TurnID: "own"}, "bob@example.com")
					if relay {
						expectInterrupt(t, own, "own", agentstream.CannotStop, nil, "own public stop diagnostic")
					} else {
						expectStopRefusal(t, own, apicode.StreamUnavailable, "no agent stream relay")
					}
					other := dispatchRequest(t, rig.handler, http.MethodPost, path+otherInterruptTestSession+"/interrupts", agentInterruptInput{TurnID: "other"}, "bob@example.com")
					expectHiddenInterrupt(t, other, "public stop diagnostic")
				})
			}
		})
	}
}

func TestTheStopRouteRechecksAccessAfterTheProducerAnswers(t *testing.T) {
	t.Parallel()
	const reason = "protected answer prepared before access changed"
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			stream := agentstream.NewMemory()
			var prepare func()
			source := interruptSource{Source: stream, answer: func(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
				frame, err := stream.Interrupt(send, reply, session, turn)
				if err == nil && prepare != nil {
					prepare()
				}
				return frame, err
			}}
			handler, database, deps := newTestServer(t, testServerOptions{agentStream: source, envoyURL: withdrawalListenerURL(t)})
			createPlainIssue(t, handler, "VAULT")
			if settled, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
				Session: interruptTestSession, Person: "alice", Project: "VAULT", Projects: []string{"VAULT"}, Broker: true,
			}); err != nil || !settled {
				t.Fatalf("record canonical session use: settled=%t error=%v", settled, err)
			}
			makeMessageProjectPrivate(t, deps)
			for _, outcome := range []string{"cannot_stop", "nothing_to_stop", "unreadable", "stopped"} {
				t.Run(outcome, func(t *testing.T) {
					for _, revoke := range []bool{false, true} {
						name := "grant_kept"
						if revoke {
							name = "revoked"
						}
						t.Run(name, func(t *testing.T) {
							seedMember(t, database, deps, "carol@example.com", "full", "VAULT")
							var message model.Message
							switch outcome {
							case "cannot_stop":
								stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"cannot_stop","reason":"`+reason+`"}`))
							case "nothing_to_stop":
								stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
							case "unreadable":
								stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"cannot_stop"}`))
							case "stopped":
								message = sendWithdrawalMessage(t, handler, "", interruptTestSession)
								setStopped(t, stream, interruptTestSession, message.ID)
							}
							entered, release := make(chan struct{}), make(chan struct{})
							resume := sync.OnceFunc(func() { close(release) })
							defer resume()
							prepare = func() {
								close(entered)
								<-release
							}
							request := newDispatchRequest(t, http.MethodPost, "/api/"+version+interruptTestPath, agentInterruptInput{TurnID: "turn"}, "carol@example.com")
							answered := make(chan *httptest.ResponseRecorder, 1)
							go func() {
								response := httptest.NewRecorder()
								handler.ServeHTTP(response, request)
								answered <- response
							}()
							select {
							case <-entered:
							case response := <-answered:
								t.Fatalf("stop answered before producer preparation: %d %s", response.Code, response.Body)
							case <-t.Context().Done():
								t.Fatal("stop never reached the producer")
							}
							if revoke {
								accessWrite(t, database, "revoke access before the stop answer", func(tx pgx.Tx) error {
									_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, "VAULT", access.PrincipalPerson, "carol@example.com", model.BrowserActor("alice"))
									return err
								})
							}
							resume()
							response := testwait.Receive(t, "the stop answer after producer preparation", answered)
							prepare = nil
							if revoke {
								expectHiddenInterrupt(t, response, reason)
							} else {
								switch outcome {
								case "cannot_stop":
									expectInterrupt(t, response, "turn", agentstream.CannotStop, nil, reason)
								case "nothing_to_stop":
									expectInterrupt(t, response, "turn", agentstream.NothingToStop, nil, "")
								case "unreadable":
									expectStopRefusal(t, response, apicode.AgentNoAnswer, "invalid stop answer")
									expectStopCause(t, response, "unreadable answer")
								case "stopped":
									expectInterrupt(t, response, "turn", agentstream.Stopped, []string{message.ID}, "")
								}
							}
							if outcome == "stopped" {
								if deliveries := readWithdrawnMessage(t, handler, message.ID).Deliveries; len(deliveries) != 1 || deliveries[0].WithdrawnAt == nil {
									t.Fatalf("accepted stop lost its committed withdrawal: %+v", deliveries)
								}
							}
						})
					}
				})
			}
		})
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

type interruptSource struct {
	agentstream.Source
	answer func(send, reply context.Context, session, turn string) (agentstream.Frame, error)
}

func (s interruptSource) Interrupt(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
	return s.answer(send, reply, session, turn)
}

type observedControlCheck struct {
	context.Context
	calls     atomic.Int32
	checkedAt int32
	checked   func(error)
}

func (c *observedControlCheck) Err() error {
	err := c.Context.Err()
	if c.calls.Add(1) == c.checkedAt {
		c.checked(err)
	}
	return err
}

func awaitStopWork(t *testing.T, s *server) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.detached.Wait()
	}()
	testwait.Receive(t, "the Stop background work to finish", done)
}

func pressTimeAt(at time.Time) *pressTime {
	press := &pressTime{done: make(chan struct{}), at: at}
	close(press.done)
	return press
}

func awaitStopPressRead(t *testing.T, fake *clocktest.Fake, deadline time.Time) {
	t.Helper()
	testwait.Until(t, "the Stop's press-time read to return before its deadline", func() (int, bool) {
		atDeadline := len(slices.DeleteFunc(fake.Armed(), func(at time.Time) bool { return !at.Equal(deadline) }))
		return atDeadline, atDeadline <= 1
	})
}

func stopControlSubscription(t *testing.T, uri, seed string) *natsgo.Subscription {
	t.Helper()
	session, err := testnats.ConnectSeed(t, uri, seed)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, session.Close)
	control, err := session.SubscribeSync(contracts.AgentStreamControlSubject(interruptTestSession))
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Flush(); err != nil {
		t.Fatal(err)
	}
	return control
}

func TestStopAndReplayReturnAtTheirDeadlinesWhileNATSIsLocked(t *testing.T) {
	t.Parallel()
	uri, _, seeds := agentstreamtest.Hub(t, interruptTestSession)
	control := stopControlSubscription(t, uri, seeds[interruptTestSession])
	type controlResult struct {
		message *natsgo.Msg
		err     error
	}
	firstControl := make(chan controlResult, 1)
	go func() {
		msg, err := control.NextMsgWithContext(t.Context())
		if err == nil && msg.Reply != "" {
			err = msg.Respond([]byte(`{"v":1,"outcome":"nothing_to_stop"}`))
		}
		firstControl <- controlResult{msg, err}
	}()
	hold := testnats.StartHandshakeHold(t, uri)
	conn, err := natsgo.Connect(hold.URL(), natsgo.UserInfo("dispatch", "dispatch"), natsgo.ReconnectBufSize(-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, conn.Close)
	relay := agentstream.NewNATS(conn)
	type lockResult struct {
		release func()
		err     error
	}
	stopLocked := make(chan lockResult)
	stopTransportReturned := make(chan struct{})
	source := interruptSource{Source: relay, answer: func(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
		defer close(stopTransportReturned)
		view := &observedControlCheck{Context: send, checkedAt: 3, checked: func(err error) {
			result := lockResult{err: err}
			if err == nil {
				result.release, result.err = hold.TakeWriteLock(conn)
			}
			select {
			case stopLocked <- result:
			case <-t.Context().Done():
				if result.release != nil {
					result.release()
				}
			}
		}}
		return relay.Interrupt(view, reply, session, turn)
	}}
	fake := clocktest.New(time.Now())
	start := fake.Now()
	stopDeadline := start.Add(stopAnswerWait)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: source, clock: fake})
	defer fake.Set(stopDeadline.Add(lateStopAnswerWindow))

	request := newDispatchRequest(t, http.MethodPost, "/api/v1"+interruptTestPath, agentInterruptInput{TurnID: "expired"}, "alice")
	response := httptest.NewRecorder()
	stopReturned := make(chan struct{})
	go func() {
		defer close(stopReturned)
		handler.ServeHTTP(response, request)
	}()
	held := testwait.Receive(t, "Stop to take the NATS lock before ChanSubscribe", stopLocked)
	if held.err != nil {
		t.Fatalf("lock NATS at Stop's pre-subscribe check: %v", held.err)
	}
	defer held.release()

	replayCtx, cancelReplay := fake.WithTimeout(t.Context(), agentStreamReplayTimeout)
	defer cancelReplay()
	type replayResult struct {
		frame agentstream.Frame
		err   error
	}
	replayStarted := make(chan error, 1)
	replayReturned := make(chan replayResult, 1)
	go func() {
		view := &observedControlCheck{Context: replayCtx, checkedAt: 2, checked: func(err error) {
			replayStarted <- err
		}}
		frame, err := relay.Replay(view, otherInterruptTestSession)
		replayReturned <- replayResult{frame, err}
	}()
	if err := testwait.Receive(t, "Replay's expiration check before subscribing", replayStarted); err != nil {
		t.Fatalf("Replay's context expired before the test moved the clock: %v", err)
	}
	fake.Set(start.Add(agentStreamReplayTimeout))
	if got := testwait.Receive(t, "Replay to return without the NATS lock", replayReturned); got.frame != nil || !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("Replay = %q, %v, want no history and the replay deadline error", got.frame, got.err)
	}
	testnats.RequireLockHeld(t, conn)

	fake.Set(stopDeadline)
	testwait.Receive(t, "the Stop HTTP refusal while NATS is locked", stopReturned)
	expectStopRefusal(t, response, apicode.AgentNoAnswer, "The turn may still stop.")
	testnats.RequireLockHeld(t, conn)
	held.release()
	testwait.Receive(t, "Stop's NATS transport to return after release", stopTransportReturned)
	awaitStopWork(t, served)

	const fence = "after the expired Stop worker"
	if err := conn.Publish(contracts.AgentStreamControlSubject(interruptTestSession), []byte(fence)); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the first control message on the ordered subscription", firstControl)
	if got.err != nil {
		t.Fatalf("read the ordered control fence: %v", got.err)
	}
	if string(got.message.Data) != fence {
		t.Fatalf("first control message = %q, want the fence and no interrupt", got.message.Data)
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

func TestTheStopRouteRecordsLateWithdrawalsOnlyWithinTheGraceWindow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		expired       bool
		afterShutdown bool
	}{
		{name: "before cutoff"},
		{name: "at cutoff", expired: true},
		{name: "after shutdown", afterShutdown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const turn = "late-turn"
			uri, conn, seeds := agentstreamtest.Hub(t, interruptTestSession)
			control := stopControlSubscription(t, uri, seeds[interruptTestSession])
			relay := agentstream.NewNATS(conn)
			gotAnswer := make(chan context.Context, 1)
			finishAnswer := make(chan struct{})
			release := sync.OnceFunc(func() { close(finishAnswer) })
			defer release()
			source := interruptSource{Source: relay, answer: func(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
				frame, err := relay.Interrupt(send, reply, session, turn)
				if err == nil && (row.expired || row.afterShutdown) {
					gotAnswer <- reply
					if row.expired {
						<-finishAnswer
					}
				}
				return frame, err
			}}
			lifetime, shutdown := context.WithCancel(t.Context())
			defer shutdown()
			fake := clocktest.New(time.Now())
			logs := &logtest.Buffer{}
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				agentStream: source, clock: fake, envoyURL: withdrawalListenerURL(t), lifetime: lifetime,
				logger: slog.New(slog.NewJSONHandler(logs, nil)),
			})
			message := sendWithdrawalMessage(t, handler, "", interruptTestSession)
			fake.Set(databaseClock(t, database))
			input := agentInterruptInput{TurnID: turn}
			request := newDispatchRequest(t, http.MethodPost, "/api/v2"+interruptTestPath, input, "alice")
			key := uuid.NewString()
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			response := httptest.NewRecorder()
			returned := make(chan struct{})
			deadline := fake.Now().Add(stopAnswerWait)
			cutoff := deadline.Add(lateStopAnswerWindow)
			defer fake.Set(cutoff)
			go func() {
				defer close(returned)
				handler.ServeHTTP(response, request)
			}()
			msg, err := control.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatalf("the session did not receive its Stop request: %v", err)
			}
			respond := func() {
				t.Helper()
				if err := msg.Respond([]byte(`{"v":1,"outcome":"stopped","withdrawn":["` + message.ID + `","not-a-uuid"]}`)); err != nil {
					t.Fatal(err)
				}
			}
			if row.afterShutdown {
				fake.StepWall(deadline.Sub(fake.Now()) + time.Second)
				shutdown()
				respond()
				reply := testwait.Receive(t, "the valid NATS answer after shutdown", gotAnswer)
				testwait.Receive(t, "the Stop coordinator to finish after shutdown", reply.Done())
			}
			awaitStopPressRead(t, fake, deadline)
			fake.Set(deadline)
			testwait.Receive(t, "the keyed Stop's HTTP refusal at its deadline", returned)
			expectStopRefusal(t, response, apicode.AgentNoAnswer, "The turn may still stop.")
			if got := response.Header().Get(contracts.IdempotencyKeyHeader); got != key {
				t.Fatalf("Stop answered with key %q, want %q", got, key)
			}

			if !row.afterShutdown {
				if got := withdrawalEvents(t, database); len(got) != 0 {
					t.Fatalf("Stop timed out before the session answered but wrote %+v", got)
				}
				fake.Set(cutoff.Add(-time.Second))
				respond()
			}
			if row.expired {
				testwait.Receive(t, "the valid NATS answer ready before the cutoff", gotAnswer)
				fake.Set(cutoff)
				release()
			}
			awaitStopWork(t, served)

			withdrawn := readWithdrawnMessage(t, handler, message.ID).Deliveries[0].WithdrawnAt
			recorded := withdrawalEvents(t, database)
			initial := slices.Collect(strings.Lines(logs.Lines("dispatch: agent stop")))
			late := slices.Collect(strings.Lines(logs.Lines("dispatch: late agent stop answer")))
			if len(initial) != 1 {
				t.Fatalf("initial Stop log = %v, want one line", initial)
			}
			expectStopLog(t, initial[0], map[string]any{
				"turn_id": turn, "session_id": interruptTestSession, "person": "alice", "cause": stopNoAnswerCause(t, "timeout"),
				"outcome": "no_answer", "withdrawn_recorded": float64(0), "withdrawn_skipped": float64(0),
			})
			if row.expired || row.afterShutdown {
				if withdrawn != nil || len(recorded) != 0 || len(late) != 0 {
					t.Fatalf("late answer %s marked %v, wrote %+v and logged %v", row.name, withdrawn, recorded, late)
				}
				return
			}
			want := model.MessageWithdrawnEventPayload{MessageID: message.ID, Attempt: 1, SessionID: interruptTestSession, Target: "session:" + interruptTestSession, TurnID: turn}
			if withdrawn == nil || len(recorded) != 1 || recorded[0].Payload != want ||
				recorded[0].Actor.Kind != "user" || recorded[0].Actor.ID != "alice" || recorded[0].Notify {
				t.Fatalf("late withdrawal = %v, events = %+v, want one committed quiet event %+v from alice", withdrawn, recorded, want)
			}
			if len(late) != 1 {
				t.Fatalf("late Stop log = %v, want one line", late)
			}
			expectStopLog(t, late[0], map[string]any{
				"turn_id": turn, "session_id": interruptTestSession, "person": "alice", "caller_kind": "person",
				"outcome": "stopped", "withdrawn_recorded": float64(1), "withdrawn_skipped": float64(1), "record_error": nil,
			})
		})
	}
}

func expectStopLog(t *testing.T, line string, fields map[string]any) {
	t.Helper()
	var record map[string]any
	if err := json.Unmarshal([]byte(line), &record); err != nil {
		t.Fatal(err)
	}
	for key, want := range fields {
		if got := record[key]; got != want {
			t.Errorf("stop log %s = %v, want %v in %s", key, got, want, line)
		}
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

func TestAStandInSessionGetsEachAnswerBackThroughTheStopRoute(t *testing.T) {
	t.Parallel()
	const currentTurn = "running"
	uri, dispatch, seeds := agentstreamtest.Hub(t, interruptTestSession)
	agentstreamtest.StandIn(t, uri, seeds[interruptTestSession], interruptTestSession, currentTurn)
	source := agentstream.NewNATS(dispatch)
	handler, _, _ := newTestServer(t, testServerOptions{agentStream: source})

	expectTurn := func(phase string, frame []byte, seq int, turnID string) {
		t.Helper()
		want := map[string]any{
			"v": float64(1), "kind": "turn", "seq": float64(seq),
			"running": turnID != "", "stoppable": true,
		}
		if turnID != "" {
			want["turnId"] = turnID
		}
		var got map[string]any
		if err := json.Unmarshal(frame, &got); err != nil || !maps.Equal(got, want) {
			t.Fatalf("%s turn frame = %s (%v), want %v", phase, frame, err, want)
		}
	}
	expectReplay := func(phase string, seq int, turnID string) {
		t.Helper()
		ctx := testwait.Context(t)
		frame, err := source.Replay(ctx, interruptTestSession)
		if err != nil {
			t.Fatalf("%s replay: %v", phase, err)
		}
		var replay struct {
			Version   int               `json:"v"`
			SessionID string            `json:"session_id"`
			Frames    []json.RawMessage `json:"frames"`
		}
		if err := json.Unmarshal(frame, &replay); err != nil || replay.Version != 1 ||
			replay.SessionID != interruptTestSession || len(replay.Frames) != 1 {
			t.Fatalf("%s replay = %s (%v), want a v1 replay for %s with one frame", phase, frame, err, interruptTestSession)
		}
		expectTurn(phase, replay.Frames[0], seq, turnID)
	}

	live := make(chan agentstream.Frame, 1)
	unsubscribe, err := source.Subscribe(interruptTestSession, func(frame agentstream.Frame) {
		select {
		case live <- frame:
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	if err := source.Watch(interruptTestSession); err != nil {
		t.Fatal(err)
	}
	frame := testwait.Receive(t, "the stand-in's live turn frame", live)
	expectTurn("live", frame, 1, currentTurn)

	expectReplay("before Stop", 2, currentTurn)
	expectInterrupt(t, postInterrupt(t, handler, "ended"), "ended", agentstream.NothingToStop, nil, "")
	expectReplay("after stale Stop", 3, currentTurn)
	expectInterrupt(t, postInterrupt(t, handler, currentTurn), currentTurn, agentstream.Stopped, []string{}, "")
	expectReplay("after successful Stop", 4, "")
	expectInterrupt(t, postInterrupt(t, handler, currentTurn), currentTurn, agentstream.NothingToStop, nil, "")
}

type withdrawalEventRow struct {
	ID           int64
	Payload      model.MessageWithdrawnEventPayload
	Actor        model.Actor
	Issue        *string
	Seq          int
	Notify       bool
	PublishedAt  *time.Time
	Destinations []string
}

func withdrawalEvents(t *testing.T, database *store.Store) []withdrawalEventRow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id, payload, actor, issue_key, seq, notify, published_at, published_destinations
		from events where type = 'message.withdrawn' order by id
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var recorded []withdrawalEventRow
	for rows.Next() {
		var event withdrawalEventRow
		if err := rows.Scan(&event.ID, &event.Payload, &event.Actor, &event.Issue, &event.Seq, &event.Notify, &event.PublishedAt, &event.Destinations); err != nil {
			t.Fatal(err)
		}
		recorded = append(recorded, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return recorded
}

func readWithdrawnMessage(t *testing.T, handler http.Handler, idAndQuery string) model.Message {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/messages/"+idAndQuery, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read message: %d %s", response.Code, response.Body)
	}
	read := decodeBody[messageRead](t, response).Message.Message
	if len(read.Deliveries) == 0 {
		t.Fatalf("message %s has no delivery attempts: %s", idAndQuery, response.Body)
	}
	return read
}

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
	events := withdrawalEvents(t, database)
	if len(events) != 2 {
		t.Fatalf("withdrawal events = %+v, want two", events)
	}
	for i, id := range []string{second.ID, first.ID} {
		want := model.MessageWithdrawnEventPayload{MessageID: id, Attempt: i + 1, SessionID: interruptTestSession, Target: "session:" + interruptTestSession, TurnID: "turn"}
		if event := events[i]; event.Payload != want || event.Actor.ID != "alice" || event.Actor.Kind != "user" ||
			event.Issue != nil || event.Seq != 0 || event.Notify {
			t.Errorf("withdrawal[%d] = %+v, want %+v as alice, direct and quiet", i, event, want)
		}
	}
}

func TestAStopUsesTheDatabasePressTimeDespiteHostClockSkew(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		skew time.Duration
	}{
		{name: "host behind database", skew: -24 * time.Hour},
		{name: "host ahead of database", skew: 24 * time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			testStopPreservesAnAcceptedRetry(t, row.skew)
		})
	}
}

func testStopPreservesAnAcceptedRetry(t *testing.T, hostSkew time.Duration) {
	t.Helper()
	for _, row := range []struct {
		name string
		late bool
	}{
		{name: "in time"},
		{name: "late within grace", late: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const turn = "retried-turn"
			uri, conn, seeds := agentstreamtest.Hub(t, interruptTestSession)
			control := stopControlSubscription(t, uri, seeds[interruptTestSession])
			fake := clocktest.New(time.Now())
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				agentStream: agentstream.NewNATS(conn), clock: fake, envoyURL: withdrawalListenerURL(t), relay: true,
			})
			message := sendWithdrawalMessage(t, handler, "", interruptTestSession)
			if first := message.Deliveries[0]; first.Attempt != 1 || first.AcceptedAt != nil || first.WithdrawnAt != nil {
				t.Fatalf("initial attempt = %+v, want unaccepted, unwithdrawn attempt 1", first)
			}
			started := databaseClock(t, database)
			hostStarted := started.Add(hostSkew)
			fake.Set(hostStarted)
			if hostSkew < 0 && !message.Deliveries[0].CreatedAt.After(hostStarted) {
				t.Fatalf("pre-press attempt = %+v, want created after the skewed host's %v", message.Deliveries[0], hostStarted)
			}
			deadline := hostStarted.Add(stopAnswerWait)
			cutoff := deadline.Add(lateStopAnswerWindow)
			defer fake.Set(cutoff)
			request := newDispatchRequest(t, http.MethodPost, "/api/v1"+interruptTestPath, agentInterruptInput{TurnID: turn}, "alice")
			response := httptest.NewRecorder()
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				handler.ServeHTTP(response, request)
			}()
			stop, err := control.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatalf("the session did not receive its Stop request: %v", err)
			}
			awaitStopPressRead(t, fake, deadline)

			retry := retryDelivery(t, handler, message.ID, "steer", "alice")
			if retry.Code != http.StatusCreated {
				t.Fatalf("retry after the Stop press = %d %s, want 201", retry.Code, retry.Body)
			}
			retried := decodeBody[model.MessageDelivery](t, retry)
			if retried.Attempt != 2 || retried.SessionID != interruptTestSession || !retried.CreatedAt.After(started) {
				t.Fatalf("retry = %+v, want attempt 2 to the same session created after %v", retried, started)
			}
			if hostSkew > 0 && !retried.CreatedAt.Before(hostStarted) {
				t.Fatalf("post-press retry = %+v, want created before the skewed host's %v", retried, hostStarted)
			}
			accept := acceptDelivery(t, handler, message.ID, 2, interruptTestSession)
			if accept.Code != http.StatusOK {
				t.Fatalf("accept the retry = %d %s, want 200", accept.Code, accept.Body)
			}
			accepted := decodeBody[acceptedDelivery](t, accept)
			if accepted.AcceptedAt == nil || accepted.AcceptedAs == nil || *accepted.AcceptedAs != acceptedAsUserTurn {
				t.Fatalf("accepted retry = %+v, want accepted_at and accepted_as user_turn", accepted)
			}

			if row.late {
				fake.Set(deadline)
				testwait.Receive(t, "the Stop's HTTP refusal before its answer", returned)
				expectStopRefusal(t, response, apicode.AgentNoAnswer, "The turn may still stop.")
				fake.Set(cutoff.Add(-time.Second))
			}
			if got := withdrawalEvents(t, database); len(got) != 0 {
				t.Fatalf("unanswered Stop wrote withdrawal events %+v", got)
			}
			if err := stop.Respond([]byte(`{"v":1,"outcome":"stopped","withdrawn":["` + message.ID + `"]}`)); err != nil {
				t.Fatal(err)
			}
			if !row.late {
				testwait.Receive(t, "the in-time Stop answer after retry acceptance", returned)
				expectInterrupt(t, response, turn, agentstream.Stopped, []string{message.ID}, "")
			}
			awaitStopWork(t, served)

			attempts := readWithdrawnMessage(t, handler, message.ID).Deliveries
			if len(attempts) != 2 {
				t.Fatalf("attempts after Stop = %+v, want two", attempts)
			}
			first, second := attempts[0], attempts[1]
			if first.Attempt != 1 || first.WithdrawnAt == nil || first.AcceptedAt != nil {
				t.Errorf("attempt at the press = %+v, want only attempt 1 withdrawn and still unaccepted", first)
			}
			if second.Attempt != 2 || second.WithdrawnAt != nil {
				t.Errorf("retry after the press = %+v, want attempt 2 without a withdrawal", second)
			}
			if second.AcceptedAt == nil || !second.AcceptedAt.Equal(*accepted.AcceptedAt) ||
				second.AcceptedAs == nil || *second.AcceptedAs != *accepted.AcceptedAs || second.State != accepted.State {
				t.Errorf("retry after Stop = %+v, want acceptance and state unchanged from %+v", second, accepted.MessageDelivery)
			}
			want := model.MessageWithdrawnEventPayload{
				MessageID: message.ID, Attempt: 1, SessionID: interruptTestSession,
				Target: "session:" + interruptTestSession, TurnID: turn,
			}
			if got := withdrawalEvents(t, database); len(got) != 1 || got[0].Payload != want {
				t.Fatalf("withdrawal events = %+v, want exactly one naming attempt 1: %+v", got, want)
			}
		})
	}
}

type heldPressRead struct {
	armed    atomic.Bool
	reached  chan struct{}
	returned chan struct{}
	release  <-chan struct{}
}

func (h *heldPressRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != stopPressTimeQuery || !h.armed.CompareAndSwap(true, false) {
		return ctx
	}
	close(h.reached)
	defer close(h.returned)
	select {
	case <-ctx.Done():
	case <-h.release:
	}
	return ctx
}

func (h *heldPressRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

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

type interruptCommitObserver struct {
	http.ResponseWriter
	beforeOK func()
}

func (w interruptCommitObserver) WriteHeader(status int) {
	if status == http.StatusOK {
		w.beforeOK()
	}
	w.ResponseWriter.WriteHeader(status)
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

func TestARepeatedStopShowsNothingOfASessionHiddenSinceTheFirst(t *testing.T) {
	t.Parallel()
	const reason = "stop diagnostic of a session that is hidden later"
	const missingSession = "00000000-0000-4000-8000-000000000829"
	const turn = "turn"
	answers := []struct {
		name  string
		frame string
		check func(*testing.T, *httptest.ResponseRecorder)
	}{
		{"cannot stop", `{"v":1,"outcome":"cannot_stop","reason":"` + reason + `"}`, func(t *testing.T, response *httptest.ResponseRecorder) {
			t.Helper()
			expectInterrupt(t, response, turn, agentstream.CannotStop, nil, reason)
		}},
		{"stopped", `{"v":1,"outcome":"stopped","withdrawn":[]}`, func(t *testing.T, response *httptest.ResponseRecorder) {
			t.Helper()
			expectInterrupt(t, response, turn, agentstream.Stopped, []string{}, "")
		}},
		{"unreadable", `{"v":1,"outcome":"cannot_stop"}`, func(t *testing.T, response *httptest.ResponseRecorder) {
			t.Helper()
			expectStopRefusal(t, response, apicode.AgentNoAnswer, "invalid stop answer")
			expectStopCause(t, response, "unreadable answer")
		}},
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			stream := agentstream.NewMemory()
			statements := &statementCounter{}
			handler, database, deps := newTestServer(t, testServerOptions{agentStream: stream, tracer: statements})
			createPlainIssue(t, handler, "OPEN")
			vaultIssue := createPlainIssue(t, handler, "VAULT")
			use := func(t *testing.T, session, person, project string) {
				t.Helper()
				if settled, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
					Session: session, Person: person, Project: project, Projects: []string{project}, Broker: true,
				}); err != nil || !settled {
					t.Fatalf("record %s's use of %s: settled=%t error=%v", person, session, settled, err)
				}
			}
			use(t, interruptTestSession, "alice", "VAULT")
			use(t, otherInterruptTestSession, "alice", "OPEN")
			use(t, reviewerSessionID, "bob@example.com", "OPEN")
			stream.SetInterrupt(otherInterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
			stop := func(t *testing.T, login, session, turnID, key string) *httptest.ResponseRecorder {
				t.Helper()
				return keyedRequest(t, handler, http.MethodPost, "/api/"+version+"/agents/"+session+"/interrupts", agentInterruptInput{TurnID: turnID}, login, key)
			}
			since := statements.mark()
			publicKey := "public-" + uuid.NewString()
			publicFirst := stop(t, "alice", otherInterruptTestSession, turn, publicKey)
			expectInterrupt(t, publicFirst, turn, agentstream.NothingToStop, nil, "")
			publicAgain := stop(t, "alice", otherInterruptTestSession, turn, publicKey)
			expectInterrupt(t, publicAgain, turn, agentstream.NothingToStop, nil, "")
			if !replayed(publicAgain) {
				t.Fatalf("all-public repeat was not replayed: %d %s", publicAgain.Code, publicAgain.Body)
			}
			statements.mu.Lock()
			publicChecks := 0
			for _, statement := range statements.sent[since:] {
				if strings.Contains(statement.sql, "session_content_visible") {
					publicChecks++
				}
			}
			statements.mu.Unlock()
			if publicChecks != 0 {
				t.Errorf("all-public keyed stop and repeat sent %d session_content_visible statements, want 0", publicChecks)
			}
			makeMessageProjectPrivate(t, deps)
			seedMember(t, database, deps, "carol@example.com", "full", "VAULT")
			storetest.CompleteSessionHistory(t, database)
			seedMember(t, database, deps, "bob@example.com", "restricted", "OPEN")
			requireReplay := func(t *testing.T, login, session, key string, check func(*testing.T, *httptest.ResponseRecorder)) {
				t.Helper()
				before := len(stream.Interrupts(session))
				again := stop(t, login, session, turn, key)
				check(t, again)
				if after := len(stream.Interrupts(session)); !replayed(again) || after != before {
					t.Fatalf("%s's repeat: replayed=%t with %d more stop requests, want the stored answer and none", login, replayed(again), after-before)
				}
			}
			requireReused := func(t *testing.T, login, session, turnID, key string, hidden ...string) *httptest.ResponseRecorder {
				t.Helper()
				before := len(stream.Interrupts(session))
				reused := stop(t, login, session, turnID, key)
				if code, _ := refusalOf(t, reused); reused.Code != http.StatusUnprocessableEntity || code != apicode.KeyReused.Name() || replayed(reused) {
					t.Fatalf("another request under %s's key: %d %s, want 422 %s", login, reused.Code, reused.Body, apicode.KeyReused.Name())
				}
				if after := len(stream.Interrupts(session)); after != before {
					t.Fatalf("another request under %s's key sent %d stop requests, want none", login, after-before)
				}
				for _, text := range append(hidden, reason) {
					if strings.Contains(reused.Body.String(), text) {
						t.Errorf("the refusal of a reused key names %q: %s", text, reused.Body)
					}
				}
				return reused
			}
			commentKey := "comment-" + uuid.NewString()
			requireTaken(t, "comment on the VAULT issue", keyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+vaultIssue+"/comments",
				map[string]string{"body": "Private words."}, "carol@example.com", commentKey), http.StatusCreated)

			for _, reader := range []struct {
				name, login, session, still string
				hide                        func(*testing.T)
			}{
				{"a full member who leaves the project", "carol@example.com", interruptTestSession, "alice", func(t *testing.T) {
					t.Helper()
					accessWrite(t, database, "revoke carol's VAULT grant", func(tx pgx.Tx) error {
						_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, "VAULT", access.PrincipalPerson, "carol@example.com", model.BrowserActor("alice"))
						return err
					})
				}},
				{"a limited member whose session another person uses", "bob@example.com", reviewerSessionID, "carol@example.com", func(t *testing.T) {
					t.Helper()
					use(t, reviewerSessionID, "alice", "OPEN")
				}},
			} {
				t.Run(reader.name, func(t *testing.T) {
					keys := make([]string, len(answers))
					for index, answer := range answers {
						keys[index] = "stop-" + uuid.NewString()
						stream.SetInterrupt(reader.session, agentstream.Frame(answer.frame))
						for _, login := range []string{reader.login, reader.still} {
							first := stop(t, login, reader.session, turn, keys[index])
							answer.check(t, first)
							if replayed(first) {
								t.Fatalf("%s's first stop was a replay: %s", login, first.Body)
							}
							requireReplay(t, login, reader.session, keys[index], answer.check)
						}
						requireReused(t, reader.login, reader.session, "another turn", keys[index])
					}
					reader.hide(t)
					for index, answer := range answers {
						t.Run(answer.name, func(t *testing.T) {
							before := len(stream.Interrupts(reader.session))
							hidden := stop(t, reader.login, reader.session, turn, keys[index])
							expectHiddenInterrupt(t, hidden, reason)
							if after := len(stream.Interrupts(reader.session)); replayed(hidden) || after != before {
								t.Fatalf("the hidden repeat: replayed=%t with %d more stop requests, want neither", replayed(hidden), after-before)
							}
							missingKey := "missing-" + uuid.NewString()
							asMissing := strings.NewReplacer(missingSession, reader.session, missingKey, keys[index])
							missing := stop(t, reader.login, missingSession, turn, missingKey)
							if differences := answerDifferences(hidden, missing, asMissing); len(differences) != 0 {
								t.Errorf("the repeat for a hidden session and a stop of a missing one differ: %s", strings.Join(differences, "; "))
							}
							changed := requireReused(t, reader.login, reader.session, "another turn", keys[index], reader.session)
							changedMissing := requireReused(t, reader.login, missingSession, "another turn", missingKey, missingSession)
							if differences := answerDifferences(changed, changedMissing, asMissing); len(differences) != 0 {
								t.Errorf("a changed stop of a hidden session and of a missing one differ: %s", strings.Join(differences, "; "))
							}
							requireReplay(t, reader.still, reader.session, keys[index], answer.check)
						})
					}
				})
			}
			requireReused(t, "carol@example.com", otherInterruptTestSession, turn, commentKey, vaultIssue)
		})
	}
}

func TestARepeatedStopIsNotAnsweredWhileItsSessionsRuleIsUnreadable(t *testing.T) {
	t.Parallel()
	const reason = "stop diagnostic behind an unreadable rule"
	stream := agentstream.NewMemory()
	stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"cannot_stop","reason":"`+reason+`"}`))
	handler, database, deps := newTestServer(t, testServerOptions{agentStream: stream})
	createPlainIssue(t, handler, "VAULT")
	if settled, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
		Session: interruptTestSession, Person: "alice", Project: "VAULT", Projects: []string{"VAULT"}, Broker: true,
	}); err != nil || !settled {
		t.Fatalf("record the session's use: settled=%t error=%v", settled, err)
	}
	makeMessageProjectPrivate(t, deps)
	stop := func() *httptest.ResponseRecorder {
		t.Helper()
		return keyedRequest(t, handler, http.MethodPost, "/api/v2"+interruptTestPath, agentInterruptInput{TurnID: "turn"}, "alice", "unreadable-rule")
	}
	expectInterrupt(t, stop(), "turn", agentstream.CannotStop, nil, reason)
	seedExec(t, database, "make the session's rule unreadable",
		`alter function public.session_content_visible(text, jsonb) rename to session_content_unreadable`)
	failed := stop()
	if failed.Code != http.StatusInternalServerError || replayed(failed) || strings.Contains(failed.Body.String(), reason) {
		t.Fatalf("the repeat with the rule unreadable: %d %s replayed=%t, want 500 without the stored answer", failed.Code, failed.Body, replayed(failed))
	}
	if got := stream.Interrupts(interruptTestSession); len(got) != 1 {
		t.Fatalf("the session was asked to stop %d times, want once", len(got))
	}
}

// accessReadFault fails each read of the projects that a caller sees while it is armed. passOne arms it once one more
// such read has passed.
type accessReadFault struct{ armed, passOne atomic.Bool }

func (f *accessReadFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != access.VisibleProjectsSQL {
		return ctx
	}
	if f.passOne.CompareAndSwap(true, false) {
		f.armed.Store(true)
		return ctx
	}
	if !f.armed.Load() {
		return ctx
	}
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	cancel()
	return expired
}

func (f *accessReadFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// relayCalling answers from stream and calls during while the request waits for that answer.
func relayCalling(stream *agentstream.Memory, during func()) agentstream.Source {
	return interruptSource{
		Source: &historyTestSource{Memory: stream, history: func(ctx context.Context, session, before string) (agentstream.Frame, error) {
			during()
			return stream.History(ctx, session, before)
		}},
		answer: func(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
			during()
			return stream.Interrupt(send, reply, session, turn)
		},
	}
}

func seedRelayedSession(t *testing.T, handler http.Handler, database *store.Store, session, project string) {
	t.Helper()
	createPlainIssue(t, handler, project)
	if settled, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
		Session: session, Person: "alice", Project: project, Projects: []string{project}, Broker: true,
	}); err != nil || !settled {
		t.Fatalf("record the use of %s in %s: settled=%t error=%v", session, project, settled, err)
	}
}

func makeVaultPrivateAndCheck(t *testing.T, answer *privacyanswer.Guard, deps Deps) {
	t.Helper()
	makeMessageProjectPrivate(t, deps)
	if err := answer.Check(t.Context(), deps.Store); err != nil || answer.HeldOpen() {
		t.Fatalf("the check with VAULT private: held open=%t, %v", answer.HeldOpen(), err)
	}
}

func TestAStopAndAHistoryPageAnswerAsOnMainWhileNothingIsPrivate(t *testing.T) {
	t.Parallel()
	const reader = "bob@example.com"
	const visible, hidden, missing = otherInterruptTestSession, interruptTestSession, "00000000-0000-4000-8000-000000000830"
	const page = `{"v":1,"kind":"history","session_id":"` + visible + `","frames":[{"text":"an earlier turn"}]}`
	versions := []string{"v1", "v2"}
	stream := agentstream.NewMemory()
	stream.SetHistory(visible, "cursor", agentstream.Frame(page))
	fault := &accessReadFault{}
	answer := newPrivacyAnswer(t, clocktest.New(time.Now()))
	handler, database, deps := newTestServer(t, testServerOptions{
		// The sight gate reads the caller before either handler runs, so a fault that is armed from the
		// start of the request never reaches them, and one that lets that read pass reaches both places.
		agentStream: relayCalling(stream, func() { fault.armed.Store(true) }),
		envoyURL:    withdrawalListenerURL(t), tracer: fault, privacyAnswer: answer, privacyHubConfigured: true,
	})
	seedRelayedSession(t, handler, database, visible, "OPEN")
	seedRelayedSession(t, handler, database, hidden, "VAULT")
	seedMember(t, database, deps, reader, "full", "")
	type request func(version, session string) *httptest.ResponseRecorder
	stop := func(version, session string) *httptest.ResponseRecorder {
		defer fault.armed.Store(false)
		return dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/agents/"+session+"/interrupts", agentInterruptInput{TurnID: "turn"}, reader)
	}
	history := func(version, session string) *httptest.ResponseRecorder {
		defer fault.armed.Store(false)
		return dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/agents/"+session+"/stream/history?before=cursor", nil, reader)
	}
	asked := func() int {
		return len(stream.Interrupts(visible)) + len(stream.Interrupts(hidden)) + len(stream.Interrupts(missing))
	}

	withdrawn := sendWithdrawalMessage(t, handler, "", visible).ID
	unshown := map[string]string{}
	for _, version := range versions {
		unshown[version] = sendWithdrawalMessage(t, handler, "", visible).ID
	}
	requireAlike := func(unread string, gateFails bool) {
		t.Helper()
		before := asked()
		for _, version := range versions {
			for route, ask := range map[string]request{"stop": stop, "history": history} {
				answered := func(session string) *httptest.ResponseRecorder {
					fault.armed.Store(gateFails)
					return ask(version, session)
				}
				absent := answered(missing)
				requireHistoryRefusal(t, absent, apicode.InternalError)
				for sight, session := range map[string]string{"visible": visible, "hidden": hidden} {
					if differences := answerDifferences(answered(session), absent, strings.NewReplacer(missing, session)); len(differences) != 0 {
						t.Errorf("%s %s with %s unread: a %s session and a missing one differ: %s", version, route, unread, sight, strings.Join(differences, "; "))
					}
				}
			}
		}
		if got := asked() - before; got != 0 {
			t.Errorf("with %s unread, the stops asked %d sessions, want none", unread, got)
		}
	}
	requireHeldOpen(t, answer, database)
	setStopped(t, stream, visible, withdrawn)
	for name, gatePasses := range map[string]bool{"during the wait": false, "once the gate has read the caller": true} {
		for _, version := range versions {
			before := asked()
			fault.passOne.Store(gatePasses)
			expectInterrupt(t, stop(version, visible), "turn", agentstream.Stopped, []string{withdrawn}, "")
			if got := asked() - before; got != 1 {
				t.Errorf("%s, the access unread %s: the stop asked %d sessions, want one", version, name, got)
			}
			fault.passOne.Store(gatePasses)
			requireHistoryPage(t, history(version, visible), page)
		}
	}
	requireAlike("the caller's projects, with nothing private,", true)

	makeVaultPrivateAndCheck(t, answer, deps)
	for _, version := range versions {
		setStopped(t, stream, visible, unshown[version])
		before := asked()
		requireHistoryRefusal(t, stop(version, visible), apicode.InternalError)
		if got := asked() - before; got != 1 {
			t.Errorf("%s: the stop whose answer could not be judged asked %d sessions, want one", version, got)
		}
		if got := readWithdrawnMessage(t, handler, unshown[version]).Deliveries; len(got) != 1 || got[0].WithdrawnAt == nil {
			t.Errorf("%s: the stop whose answer could not be judged lost its withdrawal: %+v", version, got)
		}
		requireHistoryRefusal(t, history(version, visible), apicode.InternalError)
	}
	requireAlike("the caller's projects", true)
	seedExec(t, database, "make the rule of a session unreadable",
		`alter function public.session_content_visible(text, jsonb) rename to session_content_unreadable`)
	requireAlike("the session's rule", false)
}

func TestAFirstRestrictionDuringAStopOrAHistoryPageIsJudgedBeforeTheAnswer(t *testing.T) {
	t.Parallel()
	const reader = "bob@example.com"
	const reason = "stop diagnostic of a session that is hidden during the wait"
	stream := agentstream.NewMemory()
	stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"cannot_stop","reason":"`+reason+`"}`))
	stream.SetHistory(interruptTestSession, "cursor", agentstream.Frame(`{"v":1,"kind":"history","session_id":"`+interruptTestSession+`","frames":[{"text":"an earlier turn"}]}`))
	versions := []string{"v1", "v2"}
	asked, release := make(chan struct{}, 2*len(versions)), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(t, fake)
	handler, database, deps := newTestServer(t, testServerOptions{
		agentStream: relayCalling(stream, func() {
			asked <- struct{}{}
			<-release
		}),
		clock: fake, privacyAnswer: answer, privacyHubConfigured: true,
	})
	seedRelayedSession(t, handler, database, interruptTestSession, "VAULT")
	seedMember(t, database, deps, reader, "full", "")
	requireHeldOpen(t, answer, database)
	stops, pages := make(chan *httptest.ResponseRecorder, len(versions)), make(chan *httptest.ResponseRecorder, len(versions))
	serve := func(request *http.Request, answers chan<- *httptest.ResponseRecorder) {
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answers <- response
		}()
	}
	for _, version := range versions {
		path := "/api/" + version + "/agents/" + interruptTestSession
		serve(newDispatchRequest(t, http.MethodPost, path+"/interrupts", agentInterruptInput{TurnID: "turn"}, reader), stops)
		serve(newDispatchRequest(t, http.MethodGet, path+"/stream/history?before=cursor", nil, reader), pages)
	}
	for range cap(asked) {
		testwait.Receive(t, "the session to be asked while nothing is private", asked)
	}
	makeVaultPrivateAndCheck(t, answer, deps)
	resume()
	for range versions {
		expectHiddenInterrupt(t, testwait.Receive(t, "the answer of a stop that was waiting", stops), reason)
		requireHistoryRefusal(t, testwait.Receive(t, "the answer of a history page that was waiting", pages), apicode.AgentHistoryNoAnswer)
	}
}

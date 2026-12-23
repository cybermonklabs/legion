package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const interruptTestSession = "6aa5f170-2fe7-4444-a65a-01da43530be1"
const otherInterruptTestSession = "d903e748-7771-45f7-a83f-ed0246c7832a"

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
	// The relay sends the message behind the create's answer (dispatch://INFRA-7343), and a stop
	// withdraws what its session took, so a seed whose answer is still pending waits for that send
	// (settledMessageDelivery); a server with the relay from its start answers it sent.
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

type interruptSource struct {
	agentstream.Source
	answer func(send, reply context.Context, session, turn string) (agentstream.Frame, error)
}

func (s interruptSource) Interrupt(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
	return s.answer(send, reply, session, turn)
}

// observedControlCheck runs the test hook after Err reads the context and
// before it returns the result to the relay.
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

// pressTimeAt is a press time whose read has already returned at, for a test that calls
// waitForAgentStop on a server with no database.
func pressTimeAt(at time.Time) *pressTime {
	press := &pressTime{done: make(chan struct{}), at: at}
	close(press.done)
	return press
}

// awaitStopPressRead waits for the Stop's press-time read to return. The read is bounded by the
// Stop's answer deadline on the server's fake clock, armed beside the answer wait's own, and it
// releases that timer as it returns. A row that moved the fake to the deadline first would end the
// read there, and a late answer would then fail its record for want of the press time.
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
		// A leaked Stop must finish transport too, so the fence can show it.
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
		// Stop's third check comes after IsConnected, just before ChanSubscribe.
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
		// Replay skips the status read. Its second check is just before ChanSubscribe.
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

	// Publish on the same connection and subject after the transport returns.
	// An expired interrupt would precede this fence on the session's subscription.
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
						// Hold a valid answer ready for the worker while the grace expires.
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
				// Make the answer late by Now without firing either timer, so only
				// transport can win the coordinator's first select.
				fake.StepWall(deadline.Sub(fake.Now()) + time.Second)
				shutdown()
				respond()
				reply := testwait.Receive(t, "the valid NATS answer after shutdown", gotAnswer)
				// The coordinator cancels reply when it exits. Wait for its decision
				// before making the HTTP deadline ready.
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
	// Watch follows the subscription on the same NATS connection and makes the stand-in publish.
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

func TestAStopWithdrawsTheNewestAttemptAtThePressDespiteAnAcceptedRetry(t *testing.T) {
	t.Parallel()
	testStopPreservesAnAcceptedRetry(t, 0)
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
			// Keep attempt 1 unaccepted: a message can be accepted only once, and
			// the retry must take that acceptance through the real route.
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
			// The press time is the database's clock when it runs the read beside the Stop: let the
			// read return before the retry is made, as a person's retry comes long after it.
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

// heldPressRead is a pool tracer (testServerOptions.tracer) that, once armed, holds the Stop's
// press-time read (stopPressTimeQuery) before pgx sends it, until the read's context ends or the
// test lets it go (release, from heldUntilReleased). reached closes when the read is held, and
// returned when it is let go.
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

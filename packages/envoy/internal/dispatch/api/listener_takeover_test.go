package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type takeOverRoute string

const (
	takeOverRegistry takeOverRoute = "registry"
	takeOverSend     takeOverRoute = "send"
	takeOverAny      takeOverRoute = "any"
)

type takeOverAnswer struct {
	route  takeOverRoute
	answer func(l *takeOverListener, w http.ResponseWriter, r *http.Request, send resumeSend)
}

type takeOverListener struct {
	server *httptest.Server

	calls listenerCalls

	mu       sync.Mutex
	script   []takeOverAnswer
	refusing bool
	requests map[takeOverRoute]int
	sends    []resumeSend
	observe  func()
}

func startTakeOverListener(t *testing.T) *takeOverListener {
	t.Helper()
	listener := &takeOverListener{requests: map[takeOverRoute]int{}}
	listener.server = httptest.NewServer(http.HandlerFunc(listener.serve))
	testcleanup.Add(t, listener.server.Close)
	return listener
}

const takeOverSession = `{"session_id":"s1","title":"planner","roles":[],"capabilities":["btw","aside","steer"]}`

func (l *takeOverListener) serve(w http.ResponseWriter, r *http.Request) {
	defer l.calls.took()()
	body, _ := io.ReadAll(r.Body)
	route := takeOverRoute("")
	var send resumeSend
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
		route = takeOverRegistry
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		route = takeOverSend
		var request struct {
			TargetSession  string `json:"target_session"`
			IdempotencyKey string `json:"idempotency_key"`
		}
		_ = json.Unmarshal(body, &request)
		send = resumeSend{key: request.IdempotencyKey, target: request.TargetSession}
	}
	l.mu.Lock()
	observe := l.observe
	l.requests[route]++
	var scripted *takeOverAnswer
	switch {
	case l.refusing:
		scripted = &takeOverAnswer{answer: refuseConnection}
	case len(l.script) > 0 && (l.script[0].route == takeOverAny || l.script[0].route == route):
		scripted = &l.script[0]
		l.script = l.script[1:]
	}
	l.mu.Unlock()
	if observe != nil {
		observe()
	}
	if scripted != nil {
		scripted.answer(l, w, r, send)
		return
	}
	switch route {
	case takeOverRegistry:
		_, _ = w.Write([]byte(takeOverSession))
	case takeOverSend:
		l.publish(w, send)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (l *takeOverListener) publish(w http.ResponseWriter, send resumeSend) {
	l.mu.Lock()
	duplicate := slices.Contains(l.sends, send)
	l.sends = append(l.sends, send)
	l.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]any{"event_id": "takeover-envelope", "recipient": send.target, "duplicate": duplicate})
}

// refuseConnection drops the connection without an answer, which the client meets as a
func refuseConnection(_ *takeOverListener, w http.ResponseWriter, _ *http.Request, _ resumeSend) {
	connection, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_ = connection.Close()
}

func answerJSON(status int, body string) func(*takeOverListener, http.ResponseWriter, *http.Request, resumeSend) {
	return func(_ *takeOverListener, w http.ResponseWriter, _ *http.Request, _ resumeSend) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func (l *takeOverListener) play(script ...takeOverAnswer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.script = script
	l.requests = map[takeOverRoute]int{}
	l.sends = nil
}

func (l *takeOverListener) refuse(refusing bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refusing = refusing
}

func (l *takeOverListener) requestsTo(route takeOverRoute) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.requests[route]
}

func (l *takeOverListener) published() []resumeSend {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sends)
}

func deliveryReceiptsOf(t *testing.T, database *store.Store, receiptType, field, id string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events
		where type = $1 and payload ->> $2 = $3 and (payload ->> 'attempt')::int = 1
	`, receiptType, field, id).Scan(&count); err != nil {
		t.Fatalf("count the receipts of %s: %v", id, err)
	}
	return count
}

type listenerCalls struct {
	mu    sync.Mutex
	clock *clocktest.Fake
	open  int
	held  []*heldCall
}

type heldCall struct {
	pending []time.Time
}

func (c *listenerCalls) on(fake *clocktest.Fake) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clock = fake
}

func (c *listenerCalls) took() func() {
	c.mu.Lock()
	c.open++
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.open--
		c.mu.Unlock()
	}
}

func (c *listenerCalls) holding() func() {
	c.mu.Lock()
	fake := c.clock
	c.mu.Unlock()
	call := &heldCall{}
	if fake != nil {
		call.pending = fake.Armed()
	}
	c.mu.Lock()
	c.held = append(c.held, call)
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.held = slices.DeleteFunc(c.held, func(held *heldCall) bool { return held == call })
	}
}

func (c *listenerCalls) counts() (open, held int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.open, len(c.held)
}

func (c *listenerCalls) heldUnderLocked(at time.Time) bool {
	return slices.ContainsFunc(c.held, func(held *heldCall) bool {
		return slices.ContainsFunc(held.pending, at.Equal)
	})
}

func stepListenerWaits(fake *clocktest.Fake, calls *listenerCalls) {
	fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return time.Time{}, false
		}
		calls.mu.Lock()
		defer calls.mu.Unlock()
		if calls.open == len(calls.held) &&
			(calls.heldUnderLocked(armed[0]) || !armed[0].After(now.Add(takeOverWaitBound))) {
			return armed[0], true
		}
		return time.Time{}, false
	})
}

func TestTheListenerStepEndsAHeldCallAndCutsNoneOnItsWay(t *testing.T) {
	t.Parallel()
	hold := func(fake *clocktest.Fake, calls *listenerCalls) {
		fake.NewTimer(dispatchenvoy.CallWindow)
		calls.took()
		calls.holding()
	}
	for _, tc := range []struct {
		name  string
		arm   func(fake *clocktest.Fake, calls *listenerCalls)
		steps time.Duration
	}{
		{name: "the window of the held call", steps: dispatchenvoy.CallWindow, arm: hold},
		{name: "a wait of the server that began after the call was held", steps: relayOutcomeBound,
			arm: func(fake *clocktest.Fake, calls *listenerCalls) {
				hold(fake, calls)
				fake.NewTimer(relayOutcomeBound)
			}},
		{name: "the next call's window while a call that timed out still counts as held",
			arm: func(fake *clocktest.Fake, calls *listenerCalls) {
				hold(fake, calls)
				fake.Advance(dispatchenvoy.CallWindow)
				fake.NewTimer(dispatchenvoy.CallWindow)
			}},
		{name: "the window of a call on its way with none open",
			arm: func(fake *clocktest.Fake, _ *listenerCalls) { fake.NewTimer(dispatchenvoy.CallWindow) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			var calls listenerCalls
			calls.on(fake)
			tc.arm(fake, &calls)
			before := fake.Now()
			stepListenerWaits(fake, &calls)
			if stepped := fake.Now().Sub(before); stepped != tc.steps {
				t.Fatalf("the step moved the clock %s, want %s", stepped, tc.steps)
			}
		})
	}
}

func answerWhileCallsAreHeld(
	t *testing.T, fake *clocktest.Fake, calls *listenerCalls, answered <-chan *httptest.ResponseRecorder,
) *httptest.ResponseRecorder {
	t.Helper()
	var response *httptest.ResponseRecorder
	testwait.Until(t, "the request to answer once the calls its stand-in holds had run out of window",
		func() (string, bool) {
			select {
			case response = <-answered:
				return "answered", true
			default:
			}
			open, held := calls.counts()
			reading := fmt.Sprintf("no answer; %d listener calls open, %d of them held; the fake at %s holds %v armed",
				open, held, fake.Now().Format(time.RFC3339Nano), fake.Armed())
			stepListenerWaits(fake, calls)
			return reading, false
		})
	return response
}

// A listener being replaced refuses connections, answers 503, or does not hold a session yet for
// a few seconds. A send that meets one of those waits out the take-over under the attempt it
// holds and its own key, and reaches the session once the listener answers. Anything else the
// listener says - the session does not take this mode, the send itself is refused - is its
// answer, and the attempt settles failed on that first try. The server runs the window every
// deployment runs, and the listener client's own five-second window, on a fake clock: the test
// moves it through each try's backoff and through the window of the call the late answer holds,
// so every try a case's take-over takes happens with no wall clock spent on it and no answer a
// loaded machine sends late runs out of a window.
func TestAListenerTakeOverIsWaitedOutAndARefusalSettlesAtOnce(t *testing.T) {
	t.Parallel()
	listener := startTakeOverListener(t)
	clock := clocktest.New(time.Now())
	listener.calls.on(clock)
	handler, database, _ := newTestServer(t, testServerOptions{
		envoyURL: listener.server.URL, clock: clock, takeoverWindow: listenerTakeoverWindow,
	})

	lateAnswer := func(l *takeOverListener, w http.ResponseWriter, r *http.Request, send resumeSend) {
		l.mu.Lock()
		l.sends = append(l.sends, send)
		l.mu.Unlock()
		answered := l.calls.holding()
		<-r.Context().Done()
		answered()
	}
	for _, tc := range []struct {
		name          string
		script        []takeOverAnswer
		failure       string
		wantDuplicate bool
		triesRoute    takeOverRoute
	}{
		{name: "the listener refuses the connection", script: []takeOverAnswer{{takeOverAny, refuseConnection}}},
		{name: "the listener is starting", script: []takeOverAnswer{
			{takeOverRegistry, answerJSON(http.StatusServiceUnavailable, `{"error":"service starting"}`)},
		}},
		{name: "the listener does not hold the session yet", script: []takeOverAnswer{
			{takeOverRegistry, answerJSON(http.StatusNotFound, `{"error":"no live session s1"}`)},
		}},
		{name: "the send finds no live session yet", script: []takeOverAnswer{
			{takeOverSend, answerJSON(http.StatusNotFound, `{"error":"no live session s1"}`)},
		}},
		{name: "the send meets the listener's starting gate", script: []takeOverAnswer{
			{takeOverSend, answerJSON(http.StatusServiceUnavailable, `{"error":"service starting"}`)},
			{takeOverSend, answerJSON(http.StatusServiceUnavailable, `{"error":"service starting"}`)},
		}},
		{name: "a gateway answers for the listener", script: []takeOverAnswer{
			{takeOverSend, func(_ *takeOverListener, w http.ResponseWriter, _ *http.Request, _ resumeSend) {
				w.WriteHeader(http.StatusBadGateway)
			}},
		}},
		{name: "the send's receipt timed out", script: []takeOverAnswer{{takeOverSend, lateAnswer}}, wantDuplicate: true},
		{name: "the session does not take the mode", script: []takeOverAnswer{
			{takeOverRegistry, answerJSON(http.StatusOK, `{"session_id":"s1","title":"planner","capabilities":["btw"]}`)},
		}, failure: "session s1 (planner) does not advertise steer", triesRoute: takeOverRegistry},
		{name: "the listener refuses the send", script: []takeOverAnswer{
			{takeOverSend, answerJSON(http.StatusBadRequest, `{"error":"message is required"}`)},
		}, failure: "message is required", triesRoute: takeOverSend},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener.play(tc.script...)
			sent := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				sent <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/s1/messages",
					map[string]any{"body": tc.name, "delivery": "steer"}, "alice")
			}()
			response := answerWhileCallsAreHeld(t, clock, &listener.calls, sent)
			if response.Code != http.StatusCreated {
				t.Fatalf("send: status=%d body=%s", response.Code, response.Body.String())
			}
			message := decodeBody[model.Message](t, response)
			if len(message.Deliveries) != 1 {
				t.Fatalf("deliveries = %#v, want attempt 1 alone", message.Deliveries)
			}
			attempt := settledMessageDeliveryOn(t, database, message.ID, 1, clock, &listener.calls)
			states := attemptStates(t, database, "message_deliveries", "message_id", message.ID)
			if tc.failure != "" {
				if attempt.State != "failed" || attempt.Error == nil || *attempt.Error != tc.failure {
					t.Fatalf("attempt = %#v, want failed with %q", attempt, tc.failure)
				}
				if tries := listener.requestsTo(tc.triesRoute); tries != 1 {
					t.Fatalf("the listener's %s was asked %d times, want once: a refusal is the listener's answer", tc.triesRoute, tries)
				}
				if !slices.Equal(states, []string{"1:failed"}) {
					t.Fatalf("attempts = %v, want attempt 1 alone, failed", states)
				}
				return
			}
			if attempt.Attempt != 1 || attempt.State != "sent" || attempt.Duplicate != tc.wantDuplicate || attempt.SessionID != "s1" {
				t.Fatalf("attempt = %#v, want attempt 1 sent to s1 (duplicate %v) once the take-over ended", attempt, tc.wantDuplicate)
			}
			if !slices.Equal(states, []string{"1:sent"}) {
				t.Fatalf("attempts = %v, want attempt 1 alone, sent", states)
			}
			key := message.ID + ":steer"
			for _, send := range listener.published() {
				if send != (resumeSend{key: key, target: "s1"}) {
					t.Fatalf("published %#v, want every send to s1 under %q", listener.published(), key)
				}
			}
			if receipts := deliveryReceiptsOf(t, database, "message.delivery", "message_id", message.ID); receipts != 1 {
				t.Fatalf("attempt 1 has %d receipts, want one", receipts)
			}
		})
	}
}

// With no listener configured there is no take-over to wait out: the send settles on its first
// try, failed with the failure no take-over ends (retryableDeliveryFailure), and the relay never
// waits out a backoff of the production window the server runs. The relay tries again only after
// such a backoff, and counts each try on the intent it relays (delivery_intents.attempt_count),
// so the tries are one: the first, with no retry behind it (dispatch://INFRA-7343). It says
// nothing of how soon that try runs: the product records the attempt's times but states no bound
// on how soon an attempt with no listener settles, so a delay before the first try is not this
// test's to see. The server runs the production window on a fake clock the test never moves, so
// a try that waited out any part of a take-over would never end at all.
func TestASendWithNoListenerConfiguredSettlesOnItsFirstTry(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{clock: clocktest.New(time.Now()), takeoverWindow: listenerTakeoverWindow})
	var response *httptest.ResponseRecorder
	testwait.Returns(t, "the send to answer with no listener configured", func() {
		response = dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/s1/messages",
			map[string]any{"body": "Nobody listens", "delivery": "steer"}, "alice")
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("send: status=%d body=%s", response.Code, response.Body.String())
	}
	message := decodeBody[model.Message](t, response)
	if len(message.Deliveries) != 1 {
		t.Fatalf("deliveries = %#v, want attempt 1 alone", message.Deliveries)
	}
	settled := settledMessageDelivery(t, database, message.ID, 1)
	if settled.State != "failed" {
		t.Fatalf("deliveries = %#v, want attempt 1 failed", settled)
	}
	failure := settled.Error
	if failure == nil {
		t.Fatalf("attempt 1 failed with no error recorded, want %q", listenerNotConfiguredText)
	}
	if *failure != listenerNotConfiguredText || retryableDeliveryFailure(*failure) {
		t.Fatalf("attempt 1 failed with %q, want %q, which no take-over ends: no listener is no take-over", *failure, listenerNotConfiguredText)
	}
	intents := awaitIntentsSettled(t, database, message.ID)
	if len(intents) != 1 || intents[0].AttemptCount > 1 {
		t.Fatalf("the relay's intents of the send = %+v, want its one, tried no more than once: every try past the first is a try after a take-over's backoff, and no listener is no take-over", intents)
	}
}

// A sender waiting out a take-over renews its claim before each try and settles on the claim it
// renewed last, so the attempt never reads as abandoned while its sender is still trying: the
// delivery sweep, run during the wait, sends nothing and opens nothing beside it, and the attempt
// reaches its session once, under attempt 1, with one receipt. The listener refuses until two
// tries have found the attempt held and a sweep pass has run, so the try it answers is the fourth
// and the claim is read at four points across three renewals. The server runs the window every
// deployment runs, on a fake clock: each try's backoff passes when the test moves that clock, so
// the tries cost no wall clock and no try a loaded machine makes late falls outside the window.
// If this test fails because it is brittle, delete it.
func TestASenderWaitingOutAListenerTakeOverRenewsItsClaimBeforeEachTry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, table, column, receipt, path string
		body                               map[string]any
		key                                func(id string) string
	}{
		{
			name: "a direct message", table: "message_deliveries", column: "message_id", receipt: "message.delivery",
			path: "/api/v1/agents/s1/messages",
			body: map[string]any{"body": "Sent during a take-over", "delivery": "steer"},
			key:  func(id string) string { return id + ":steer" },
		},
		{
			name: "a mention", table: "comment_deliveries", column: "comment_id", receipt: "comment.delivery",
			body: map[string]any{"body": "Mentioned during a take-over", "mentions": []map[string]any{{"target": "session:s1"}}},
			key:  func(id string) string { return id + ":session:s1:steer" },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := startTakeOverListener(t)
			clock := clocktest.New(time.Now())
			listener.calls.on(clock)
			handler, database, deps := newTestServer(t, testServerOptions{
				envoyURL: listener.server.URL, clock: clock, takeoverWindow: listenerTakeoverWindow, relay: true,
			})
			path := tc.path
			if path == "" {
				issue := createInteractionIssue(t, handler, "TEST", "A take-over", "before")
				path = "/api/v1/issues/" + issue.Key + "/comments"
			}
			var claimsMu sync.Mutex
			var claims []time.Time
			listener.mu.Lock()
			listener.observe = func() {
				var claimed *time.Time
				err := database.Pool.QueryRow(context.Background(),
					`select claimed_at from `+tc.table+` where state = 'pending' and attempt = 1`).Scan(&claimed)
				if err == nil && claimed != nil {
					claimsMu.Lock()
					claims = append(claims, *claimed)
					claimsMu.Unlock()
				}
			}
			listener.mu.Unlock()
			listener.refuse(true)

			data, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatalf("encode the request: %v", err)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("X-Dispatch-User", "alice")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()
			testwait.Until(t, "the attempt the sender's tries hold to be committed", func() (bool, bool) {
				var committed bool
				if err := database.Pool.QueryRow(context.Background(),
					`select exists (select from `+tc.table+` where state = 'pending' and attempt = 1)`,
				).Scan(&committed); err != nil {
					t.Fatalf("read the attempt the sender's tries hold: %v", err)
				}
				return committed, committed
			})
			testwait.Until(t, "two tries of the sender that found its attempt held (the tries seen)", func() (int, bool) {
				stepListenerWaits(clock, &listener.calls)
				claimsMu.Lock()
				seen := len(claims)
				claimsMu.Unlock()
				return seen, seen >= 2
			})

			if _, err := database.Pool.Exec(context.Background(),
				`update `+tc.table+` set created_at = created_at - interval '5 minutes' where state = 'pending'`,
			); err != nil {
				t.Fatalf("age the attempt: %v", err)
			}
			if err := directServer(deps).settleOwedDeliveries(context.Background()); err != nil {
				t.Fatalf("delivery sweep pass during the wait: %v", err)
			}
			var id string
			if err := database.Pool.QueryRow(context.Background(),
				`select `+tc.column+`::text from `+tc.table+` where state = 'pending'`).Scan(&id); err != nil {
				t.Fatalf("read the waiting attempt: %v", err)
			}
			if states := attemptStates(t, database, tc.table, tc.column, id); !slices.Equal(states, []string{"1:pending"}) {
				t.Fatalf("attempts after a sweep pass during the wait = %v, want attempt 1 alone, still the waiting sender's", states)
			}

			listener.refuse(false)
			response := answerWhileCallsAreHeld(t, clock, &listener.calls, answered)
			if response.Code != http.StatusCreated {
				t.Fatalf("send: status=%d body=%s", response.Code, response.Body.String())
			}
			testwait.Until(t, "attempt 1 of "+tc.name+" to settle (the states read)", func() (string, bool) {
				stepListenerWaits(clock, &listener.calls)
				states := attemptStates(t, database, tc.table, tc.column, id)
				return strings.Join(states, ","), slices.Equal(states, []string{"1:sent"})
			})
			claimsMu.Lock()
			observed := slices.Clone(claims)
			claimsMu.Unlock()
			if len(observed) < 4 {
				t.Fatalf("claimed_at was read %d times, want at least four: at the two refused tries, then at the answered try's registry read and its send", len(observed))
			}
			for index := 1; index < len(observed); index++ {
				if !observed[index].After(observed[index-1]) {
					t.Fatalf("claimed_at as each try found it = %v, want it later at every try: the claim is renewed before each", observed)
				}
			}
			if states := attemptStates(t, database, tc.table, tc.column, id); !slices.Equal(states, []string{"1:sent"}) {
				t.Fatalf("attempts = %v, want attempt 1 alone, sent on the claim renewed last", states)
			}
			if sends := listener.published(); len(sends) != 1 || sends[0] != (resumeSend{key: tc.key(id), target: "s1"}) {
				t.Fatalf("published %#v, want one send to s1 under %q", sends, tc.key(id))
			}
			if receipts := deliveryReceiptsOf(t, database, tc.receipt, tc.column, id); receipts != 1 {
				t.Fatalf("attempt 1 has %d receipts, want one", receipts)
			}
			answeredState := `"state":"pending"`
			if !strings.Contains(response.Body.String(), answeredState) {
				t.Fatalf("the request answered %s, want its attempt %s", response.Body.String(), answeredState)
			}
		})
	}
}

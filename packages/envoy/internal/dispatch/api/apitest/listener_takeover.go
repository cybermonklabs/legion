//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type TakeOverRoute string

const (
	TakeOverRegistry TakeOverRoute = "registry"
	TakeOverSend     TakeOverRoute = "send"
	TakeOverAny      TakeOverRoute = "any"
)

type TakeOverAnswer struct {
	Route  TakeOverRoute
	Answer func(l *TakeOverListener, w http.ResponseWriter, r *http.Request, send ResumeSend)
}

type TakeOverListener struct {
	Server *httptest.Server

	Calls ListenerCalls

	Mu       sync.Mutex
	script   []TakeOverAnswer
	refusing bool
	requests map[TakeOverRoute]int
	Sends    []ResumeSend
	Observe  func()
}

func StartTakeOverListener(t *testing.T) *TakeOverListener {
	t.Helper()
	listener := &TakeOverListener{requests: map[TakeOverRoute]int{}}
	listener.Server = httptest.NewServer(http.HandlerFunc(listener.Serve))
	testcleanup.Add(t, listener.Server.Close)
	return listener
}

const takeOverSession = `{"session_id":"s1","title":"planner","roles":[],"capabilities":["btw","aside","steer"]}`

func (l *TakeOverListener) Serve(w http.ResponseWriter, r *http.Request) {
	defer l.Calls.Took()()
	body, _ := io.ReadAll(r.Body)
	route := TakeOverRoute("")
	var send ResumeSend
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
		route = TakeOverRegistry
	case r.Method == http.MethodPost && (r.URL.Path == "/v1/messages/send" || r.URL.Path == "/v1/messages/send/routine-v1"):
		if r.URL.Path == "/v1/messages/send/routine-v1" {
			w.Header().Set("Envoy-Routine-Delivery", "1")
		}
		route = TakeOverSend
		var request struct {
			TargetSession  string `json:"target_session"`
			IdempotencyKey string `json:"idempotency_key"`
		}
		_ = json.Unmarshal(body, &request)
		send = ResumeSend{Key: request.IdempotencyKey, Target: request.TargetSession}
	}
	l.Mu.Lock()
	observe := l.Observe
	l.requests[route]++
	var scripted *TakeOverAnswer
	switch {
	case l.refusing:
		scripted = &TakeOverAnswer{Answer: RefuseConnection}
	case len(l.script) > 0 && (l.script[0].Route == TakeOverAny || l.script[0].Route == route):
		scripted = &l.script[0]
		l.script = l.script[1:]
	}
	l.Mu.Unlock()
	if observe != nil {
		observe()
	}
	if scripted != nil {
		scripted.Answer(l, w, r, send)
		return
	}
	switch route {
	case TakeOverRegistry:
		_, _ = w.Write([]byte(takeOverSession))
	case TakeOverSend:
		l.Publish(w, send)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (l *TakeOverListener) Publish(w http.ResponseWriter, send ResumeSend) {
	l.Mu.Lock()
	duplicate := slices.Contains(l.Sends, send)
	l.Sends = append(l.Sends, send)
	l.Mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]any{"event_id": "takeover-envelope", "recipient": send.Target, "duplicate": duplicate})
}

// refuseConnection drops the connection without an answer, which the client meets as a
func RefuseConnection(_ *TakeOverListener, w http.ResponseWriter, _ *http.Request, _ ResumeSend) {
	connection, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_ = connection.Close()
}

func AnswerJSON(status int, body string) func(*TakeOverListener, http.ResponseWriter, *http.Request, ResumeSend) {
	return func(_ *TakeOverListener, w http.ResponseWriter, _ *http.Request, _ ResumeSend) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func (l *TakeOverListener) Play(script ...TakeOverAnswer) {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	l.script = script
	l.requests = map[TakeOverRoute]int{}
	l.Sends = nil
}

func (l *TakeOverListener) Refuse(refusing bool) {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	l.refusing = refusing
}

func (l *TakeOverListener) RequestsTo(route TakeOverRoute) int {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	return l.requests[route]
}

func (l *TakeOverListener) Published() []ResumeSend {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	return slices.Clone(l.Sends)
}

type ListenerCalls struct {
	mu    sync.Mutex
	clock *clocktest.Fake
	open  int
	held  []*heldCall
}

type heldCall struct {
	pending []time.Time
}

func (c *ListenerCalls) On(fake *clocktest.Fake) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clock = fake
}

func (c *ListenerCalls) Took() func() {
	c.mu.Lock()
	c.open++
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.open--
		c.mu.Unlock()
	}
}

func (c *ListenerCalls) Holding() func() {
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

func (c *ListenerCalls) Counts() (open, held int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.open, len(c.held)
}

func (c *ListenerCalls) heldUnderLocked(at time.Time) bool {
	return slices.ContainsFunc(c.held, func(held *heldCall) bool {
		return slices.ContainsFunc(held.pending, at.Equal)
	})
}

func StepListenerWaits(fake *clocktest.Fake, calls *ListenerCalls) {
	fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return time.Time{}, false
		}
		calls.mu.Lock()
		defer calls.mu.Unlock()
		if calls.open == len(calls.held) &&
			(calls.heldUnderLocked(armed[0]) || !armed[0].After(now.Add(TakeOverWaitBound))) {
			return armed[0], true
		}
		return time.Time{}, false
	})
}

func AnswerWhileCallsAreHeld(
	t *testing.T, fake *clocktest.Fake, calls *ListenerCalls, answered <-chan *httptest.ResponseRecorder,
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
			open, held := calls.Counts()
			reading := fmt.Sprintf("no answer; %d listener calls open, %d of them held; the fake at %s holds %v armed",
				open, held, fake.Now().Format(time.RFC3339Nano), fake.Armed())
			StepListenerWaits(fake, calls)
			return reading, false
		})
	return response
}

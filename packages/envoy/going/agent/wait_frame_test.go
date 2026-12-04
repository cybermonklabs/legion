package agent

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agent/agenttest"
	"github.com/sjawhar/envoy/going/agentwire"
)

// TestARunThatWaitsOnA429SaysUntilWhen: R16 of the command bar's spec says that a run at its bound
// waits or stops and says why. A run that waits on a 429 the model service answered says it with
// its wait frame: {"until": "<RFC 3339 UTC time>"} as the wait begins, the moment it ends, and {}
// once it ended. A fast run whose every call is shed with a 429 that names 301 s, past its model
// call's time, waits that out between its steps: within shedWindow, the run not ended, its events
// hold one wait frame, whose until is 301 s after the 429 within a few seconds, and none with no
// until, since the wait had not ended when the run's context ended under it. A 429 that names 2 s,
// which agentloop's transport waits out itself, gives a wait frame whose until is 2 s after the
// 429, then one with no until, both before the answer's reply frame.
func TestARunThatWaitsOnA429SaysUntilWhen(t *testing.T) {
	t.Parallel()
	t.Run("a wait the run's loop makes between its steps", func(t *testing.T) {
		t.Parallel()
		shed := agenttest.Reply{Status: http.StatusTooManyRequests, RetryAfter: "301", Error: `{"error":{"message":"rate_limit_error: priority shed; retry after 301 s"}}`}
		fake := agenttest.New(t, func(*agenttest.Request) agenttest.Reply { return shed })
		server, client := newFakeServer(t, func(agentwire.CallRequest) agentwire.CallAnswer { return agentwire.CallAnswer{} })
		watchShedRun(t, fake, client, 0)
		for _, end := range server.endsSoFar() {
			t.Errorf("within %v of a 429 that names 301 s the run ended %s with %q, want it still waiting", shedWindow, end.State, end.Reason)
		}
		requests := stepRequests(fake)
		if len(requests) == 0 {
			t.Fatal("the run made no model call")
		}
		waits := server.waitFrames(t)
		if len(waits) != 1 || waits[0].IsZero() {
			t.Fatalf("within %v of a 429 that names 301 s the run's wait frames say %v, want one that names the moment the wait ends", shedWindow, waits)
		}
		if want := requests[0].At.Add(301 * time.Second); waits[0].Sub(want).Abs() > 3*time.Second {
			t.Errorf("the run waits until %s, want 301 s after the 429 at %s, %s", waits[0], requests[0].At, want)
		}
	})
	t.Run("a wait agentloop's transport makes before it calls again", func(t *testing.T) {
		t.Parallel()
		const answered = "The triage agent is not busy."
		var limited atomic.Bool
		fake := agenttest.New(t, func(request *agenttest.Request) agenttest.Reply {
			switch {
			case isCheck(request):
				return verdict(noPlanPasses)
			case limited.CompareAndSwap(false, true):
				return agenttest.Reply{Status: http.StatusTooManyRequests, RetryAfter: "2", Error: `{"error":{"message":"rate_limit_error: retry after 2 s"}}`}
			}
			return agenttest.Reply{Text: answered}
		})
		server, client := newFakeServer(t, func(agentwire.CallRequest) agentwire.CallAnswer { return agentwire.CallAnswer{} })
		workRun(t, fake.Model(), client, shedWords)
		if end, _ := server.end(t); end.State != agentwire.StateDone {
			t.Fatalf("the run ended %s with %q, want done once the transport waited out the 429", end.State, end.Reason)
		}
		var names []string
		for _, frame := range server.eventsSoFar() {
			if frame.Name == frameWait || frame.Name == frameReply {
				names = append(names, frame.Name)
			}
		}
		if want := []string{frameWait, frameWait, frameReply}; !slices.Equal(names, want) {
			t.Fatalf("the run's wait and reply frames are %q, want %q: the wait as it began, as it ended, then the answer", names, want)
		}
		waits := server.waitFrames(t)
		limitedAt := stepRequests(fake)[0].At
		if want := limitedAt.Add(2 * time.Second); waits[0].IsZero() || waits[0].Sub(want).Abs() > 2*time.Second {
			t.Errorf("the run's first wait frame says until %s, want 2 s after the 429 at %s, %s", waits[0], limitedAt, want)
		}
		if !waits[1].IsZero() {
			t.Errorf("the run's second wait frame says until %s, want no until once the wait ended", waits[1])
		}
	})
}

// eventsSoFar is each frame of the run's events so far, in the order the server took them.
func (s *fakeServer) eventsSoFar() []agentwire.Frame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]agentwire.Frame(nil), s.events...)
}

// waitFrames is the until of each wait frame of the run's events so far, in order, the zero time
// for a frame that carries none. It fails the test for a frame whose data is neither {} nor
// {"until": "<RFC 3339 UTC time>"}.
func (s *fakeServer) waitFrames(t *testing.T) []time.Time {
	t.Helper()
	var waits []time.Time
	for _, frame := range s.eventsSoFar() {
		if frame.Name != frameWait {
			continue
		}
		var data map[string]string
		if err := json.Unmarshal(frame.Data, &data); err != nil {
			t.Fatalf("the wait frame %s does not read: %v", frame.Data, err)
		}
		until, named := data["until"]
		if len(data) > 1 || len(data) == 1 && !named {
			t.Fatalf("the wait frame is %s, want {} or {\"until\": ...} alone", frame.Data)
		}
		if !named {
			waits = append(waits, time.Time{})
			continue
		}
		at, err := time.Parse(time.RFC3339, until)
		if err != nil || !strings.HasSuffix(until, "Z") {
			t.Fatalf("the wait frame's until %q is no RFC 3339 UTC time: %v", until, err)
		}
		waits = append(waits, at)
	}
	return waits
}

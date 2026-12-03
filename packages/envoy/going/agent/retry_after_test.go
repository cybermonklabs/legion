package agent

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agent/agenttest"
	"github.com/sjawhar/envoy/going/agentwire"
)

// shedWords is the person's words of the runs below, whose model service sheds every call.
const shedWords = "is the triage agent busy"

// shedWindow is how long the runs below are watched: past the waits of 1 s and 2 s that the run's
// loop makes before it calls again after a 429 it does not wait out, and far under the 301 s the
// service names.
const shedWindow = 5 * time.Second

// TestA429IsTriedAgainAfterTheTimeItNames: the design of background runs
// (dispatch://INFRA-1588/artifact/background-runs-md@v11) says that a 429 is tried again after the
// time it names (section 8) and that waiting time counts against no budget (section 5). A model
// service that sheds a run's calls answers each with a 429 that names minutes: the model gateway's
// priority shed names 301 s, longer than a fast run's working time, so agentloop's transport does
// not wait it out itself. The run then makes no model call again before that time, and the
// refused call spends none of the model calls its level allows: a run whose every call the
// service refused does not stop on CALL_BUDGET saying it made them.
func TestA429IsTriedAgainAfterTheTimeItNames(t *testing.T) {
	t.Parallel()
	shed := agenttest.Reply{Status: http.StatusTooManyRequests, RetryAfter: "301", Error: `{"error":{"message":"rate_limit_error: priority shed; retry after 301 s"}}`}
	t.Run("no model call again before the time the 429 names", func(t *testing.T) {
		t.Parallel()
		fake := agenttest.New(t, func(*agenttest.Request) agenttest.Reply { return shed })
		server, client := newFakeServer(t, func(agentwire.CallRequest) agentwire.CallAnswer { return agentwire.CallAnswer{} })
		watchShedRun(t, fake, client, 0)
		if n := len(stepRequests(fake)); n != 1 {
			t.Errorf("within %v of a 429 that names 301 s the run made %d model calls, want 1: the call is tried again after the time the 429 names", shedWindow, n)
		}
		for _, end := range server.endsSoFar() {
			t.Errorf("within %v of a 429 that names 301 s the run ended %s with %q, want it still waiting for that time", shedWindow, end.State, end.Reason)
		}
	})
	t.Run("a refused call spends none of the level's calls", func(t *testing.T) {
		t.Parallel()
		fake := agenttest.New(t, func(*agenttest.Request) agenttest.Reply { return shed })
		server, client := newFakeServer(t, func(agentwire.CallRequest) agentwire.CallAnswer { return agentwire.CallAnswer{} })
		watchShedRun(t, fake, client, Levels["fast"].Calls-1)
		for _, end := range server.endsSoFar() {
			if strings.HasPrefix(end.Reason, ReasonCallBudget) || end.Used.Calls >= Levels["fast"].Calls {
				t.Errorf("a run at its level's last model call, which the service refused with a 429 that names 301 s, ended %s with %q, its turn spending %d calls; want the refused call to spend none, and no %s", end.State, end.Reason, end.Used.Calls, ReasonCallBudget)
			}
		}
	})
}

// watchShedRun works a fast run of shedWords on fake, at the server client calls, with used model
// calls of its budget spent before it, for shedWindow or until it ends, and then ends its context
// and waits for its worker to return.
func watchShedRun(t *testing.T, fake *agenttest.Model, client agentwire.Client, used int) {
	t.Helper()
	a := &agent{client: client, config: Config{Model: fake.Model()}, held: map[string]*worker{}, claimed: make(chan struct{}, 1), exit: make(chan struct{})}
	run := &agentwire.ClaimedRun{ID: "run-1", Words: shedWords, Level: "fast", Mode: "ask", LeaseToken: "lease-1",
		BudgetUsed: agentwire.Budget{Calls: used}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		newWorker(ctx, a, run, func() {}).work()
	}()
	timer := time.NewTimer(shedWindow)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
	cancel()
	<-done
}

// endsSoFar is each end the run has sent so far, which may be none.
func (s *fakeServer) endsSoFar() []agentwire.EndRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]agentwire.EndRequest(nil), s.ends...)
}

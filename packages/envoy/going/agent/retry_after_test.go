package agent

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agent/agenttest"
	"github.com/sjawhar/envoy/going/agentwire"
)

// shedWords is the person's words of the runs below, whose model service sheds every call.
const shedWords = "is the triage agent busy"

// shedReply is the model service's answer to each model call of the runs below: a 429 that names
// 301 s, as the model gateway's priority shed does.
var shedReply = agenttest.Reply{Status: http.StatusTooManyRequests, RetryAfter: "301", Error: `{"error":{"message":"rate_limit_error: priority shed; retry after 301 s"}}`}

// shedWindow is how long the runs below are watched: past the waits of 1 s and 2 s that the run's
// loop makes before it calls again after a 429 it does not wait out, and far under the 301 s the
// service names.
const shedWindow = 5 * time.Second

// TestA429IsTriedAgainAfterTheTimeItNames: a 429 is tried again after the time it names, and the
// wait counts against no budget of the run's. A model service that sheds a run's calls answers
// each with a 429 that names minutes: the model gateway's priority shed names 301 s, longer than a
// fast run's working time, so agentloop's transport does not wait it out itself. The run then
// makes no model call again before that time, and the refused call spends none of the model calls
// its level allows: a run whose every call the service refused does not stop on CALL_BUDGET
// saying it made them.
func TestA429IsTriedAgainAfterTheTimeItNames(t *testing.T) {
	t.Parallel()
	t.Run("no model call again before the time the 429 names", func(t *testing.T) {
		t.Parallel()
		fake := agenttest.New(t, func(*agenttest.Request) agenttest.Reply { return shedReply })
		server, client := newFakeServer(t, func(agentwire.CallRequest) agentwire.CallAnswer { return agentwire.CallAnswer{} })
		watchShedRun(t, fake, client)
		if n := len(stepRequests(fake)); n != 1 {
			t.Errorf("within %v of a 429 that names 301 s the run made %d model calls, want 1: the call is tried again after the time the 429 names", shedWindow, n)
		}
		for _, end := range server.endsSoFar() {
			t.Errorf("within %v of a 429 that names 301 s the run ended %s with %q, want it still waiting for that time", shedWindow, end.State, end.Reason)
		}
	})
	t.Run("a refused call spends none of the level's calls", func(t *testing.T) {
		t.Parallel()
		requireNoCallSpent(t, nil, 1, 301*time.Second)
	})
}

// TestAQuotaRefusalSpendsNoneOfTheLevelsCalls: a model call the quota could not pace inside the
// time the call had, which the pacer refused before it was sent, drew no answer, as a call the
// model service refused with a 429 did (TestA429IsTriedAgainAfterTheTimeItNames): it spends none
// of the model calls the run's level allows, and its step is made again after the run loop's own
// wait. An hour of debt passes the fast level's working time, which bounds the call's, so the
// pacer refuses the call and the model service never takes it. The refusal is read from the error
// the pacer refused the call with (going.ErrQuotaPastDeadline), not from the words of the call's
// fault: a call the model service refused with a 400 whose error carries those words, with no
// pacer, fails its step and spends a call of the level, as any other failed call does.
func TestAQuotaRefusalSpendsNoneOfTheLevelsCalls(t *testing.T) {
	t.Parallel()
	t.Run("a call the pacer refused spends none of the level's calls", func(t *testing.T) {
		t.Parallel()
		requireNoCallSpent(t, spentPacer(time.Hour), 0, 0)
	})
	t.Run("a call whose fault carries the refusal's words is a failed call of the level", func(t *testing.T) {
		t.Parallel()
		words := going.ErrQuotaPastDeadline.Error()
		fake := agenttest.New(t, func(*agenttest.Request) agenttest.Reply {
			return agenttest.Reply{Status: http.StatusBadRequest, Error: `{"error":{"message":"` + words + `"}}`}
		})
		w, outcome := fastStep(t, fake, nil)
		// agentloop's transport makes no 400 again, so the service took the one call.
		if took := fake.Count(); took != 1 {
			t.Fatalf("the model service took %d model calls, want 1", took)
		}
		// The words reached the fault, so a step that read them would have held the call back.
		if outcome.retry || outcome.state != agentwire.StateFailed || !strings.HasPrefix(outcome.reason, codeModelFailed+":") || !strings.Contains(outcome.reason, words) {
			t.Errorf("the step ended %q with %q, made again %t after %v; want it failed with %s naming the service's words %q", outcome.state, outcome.reason, outcome.retry, outcome.wait, codeModelFailed, words)
		}
		if w.used.Calls != spentCalls+1 || w.turn.Calls != 1 {
			t.Errorf("the failed call did not spend a call of the level: the run's calls went from %d to %d and the turn's from 0 to %d, want %d and 1",
				spentCalls, w.used.Calls, w.turn.Calls, spentCalls+1)
		}
	})
}

// spentCalls is how many model calls the run of fastStep spent before its step.
const spentCalls = 2

// fastStep makes one step of a fast run of shedWords that spent spentCalls model calls before it,
// on fake, with the agent's model calls paced by pacer, nil for none, and answers the run's worker
// and how the step ended.
func fastStep(t *testing.T, fake *agenttest.Model, pacer *going.Pacer) (*worker, stepOutcome) {
	t.Helper()
	_, client := newFakeServer(t, func(agentwire.CallRequest) agentwire.CallAnswer { return agentwire.CallAnswer{} })
	a := &agent{client: client, config: Config{Model: fake.Model()}, pacer: pacer, held: map[string]*worker{}, claimed: make(chan struct{}, 1), exit: make(chan struct{})}
	run := &agentwire.ClaimedRun{ID: "run-1", Words: shedWords, Level: "fast", Mode: "ask", LeaseToken: "lease-1",
		BudgetUsed: agentwire.Budget{Calls: spentCalls}}
	w := newWorker(t.Context(), a, run, func() {})
	t.Cleanup(w.cancel)
	// work sets the run's level before its first step.
	w.level = Levels["fast"]
	return w, w.step()
}

// requireNoCallSpent makes one step of fastStep on a model service that answers each call with
// shedReply, with the agent's model calls paced by pacer, nil for none. It requires that the
// service took sent model calls, that the step's call spent none of the level's calls, of the
// run's or of its turn's, and that the step is made again after wait.
func requireNoCallSpent(t *testing.T, pacer *going.Pacer, sent int, wait time.Duration) {
	t.Helper()
	fake := agenttest.New(t, func(*agenttest.Request) agenttest.Reply { return shedReply })
	w, outcome := fastStep(t, fake, pacer)
	if took := fake.Count(); took != sent {
		t.Fatalf("the model service took %d model calls, want %d", took, sent)
	}
	if w.used.Calls != spentCalls || w.turn.Calls != 0 {
		t.Errorf("the held-back call spent a call of the level: the run's calls went from %d to %d and the turn's from 0 to %d, want neither count to move, since the call drew no answer",
			spentCalls, w.used.Calls, w.turn.Calls)
	}
	if !outcome.retry || outcome.wait != wait || outcome.state != "" {
		t.Errorf("the step ended %q with %q, made again %t after %v; want it made again after %v", outcome.state, outcome.reason, outcome.retry, outcome.wait, wait)
	}
}

// watchShedRun works a fast run of shedWords on fake, at the server client calls, for shedWindow
// or until it ends, and then ends its context and waits for its worker to return.
func watchShedRun(t *testing.T, fake *agenttest.Model, client agentwire.Client) {
	t.Helper()
	a := &agent{client: client, config: Config{Model: fake.Model()}, held: map[string]*worker{}, claimed: make(chan struct{}, 1), exit: make(chan struct{})}
	run := &agentwire.ClaimedRun{ID: "run-1", Words: shedWords, Level: "fast", Mode: "ask", LeaseToken: "lease-1"}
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

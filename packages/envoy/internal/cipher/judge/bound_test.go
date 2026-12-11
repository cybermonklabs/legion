// packages/envoy/internal/cipher/judge/bound_test.go
// The bounds of one judge process (R3): at most eight model calls in flight, one slot for each key
// a run asks from before its first call to its end, more than eight keys to the request's person,
// two runs for each requester, a queue of sixteen first in, first out with two places for each
// requester, a request that cannot start inside its hold to its person, and one run for a record
// while its hold lasts, however many polls of the held answer hold it. The runner's rows run
// against a model stand-in that holds each call until the test lets it answer; the scheduler's own
// rows drive it alone, on a fake clock.
package judge

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// gatedModel is a model endpoint speaking Chat Completions whose every call waits until the test
// lets it answer (release), so a test holds runs at the model and reads how many are there at
// once. A call its caller gave up on, and every call once the test ends, returns with no answer.
type gatedModel struct {
	server *httptest.Server
	reply  string
	stop   chan struct{}

	mu    sync.Mutex
	calls []*gatedCall
	// log is each call's arrival (+1) and the end of its handler (-1), in order, which peak
	// reads.
	log []gatedEvent
}

// gatedCall is one call the gated model got: the data object it carried, and where it is.
type gatedCall struct {
	data     Data
	release  chan struct{}
	released bool
	answered bool
	ended    bool
}

type gatedEvent struct {
	data  Data
	delta int
}

func newGatedModel(t *testing.T, reply string) *gatedModel {
	t.Helper()
	g := &gatedModel{reply: reply, stop: make(chan struct{})}
	g.server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.server.Close)
	// Cleanups run last first, so every held call is let go before the server waits on it.
	t.Cleanup(func() { close(g.stop) })
	return g
}

func (g *gatedModel) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	data, _ := callData(body)
	call := &gatedCall{data: data, release: make(chan struct{})}
	g.mu.Lock()
	g.calls = append(g.calls, call)
	g.log = append(g.log, gatedEvent{data, +1})
	g.mu.Unlock()
	answered := false
	defer func() {
		g.mu.Lock()
		call.ended, call.answered = true, answered
		g.log = append(g.log, gatedEvent{data, -1})
		g.mu.Unlock()
	}()
	select {
	case <-call.release:
	case <-r.Context().Done():
		return
	case <-g.stop:
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, chatStream(g.reply, chatTokens{prompt: 1200, completion: 48}))
	answered = true
}

// release lets every call that waits at the model and matches answer, and answers how many.
func (g *gatedModel) release(match func(Data) bool) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.calls {
		if !c.released && !c.ended && match(c.data) {
			c.released = true
			close(c.release)
			n++
		}
	}
	return n
}

// waiting is how many calls that match wait at the model, not yet let go.
func (g *gatedModel) waiting(match func(Data) bool) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.calls {
		if !c.released && !c.ended && match(c.data) {
			n++
		}
	}
	return n
}

// answered is how many calls that match the model has answered.
func (g *gatedModel) answered(match func(Data) bool) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.calls {
		if c.answered && match(c.data) {
			n++
		}
	}
	return n
}

// asked is how many calls that match the model got, answered or not.
func (g *gatedModel) asked(match func(Data) bool) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.calls {
		if match(c.data) {
			n++
		}
	}
	return n
}

// peak is the most calls that match that were at the model at once.
func (g *gatedModel) peak(match func(Data) bool) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	now, most := 0, 0
	for _, e := range g.log {
		if match(e.data) {
			now += e.delta
			most = max(most, now)
		}
	}
	return most
}

// everyCall matches every call; byRequester the calls of one requester's requests, and ofRun the
// calls of one request, as heldRequest writes their reasons.
func everyCall(Data) bool { return true }

func byRequester(requester string) func(Data) bool {
	return func(d Data) bool { return strings.HasSuffix(d.Reason, " by "+requester) }
}

func ofRun(n int) func(Data) bool {
	return func(d Data) bool { return strings.Contains(d.Reason, fmt.Sprintf(", run %d by ", n)) }
}

func ofKey(n int, key string) func(Data) bool {
	return func(d Data) bool { return ofRun(n)(d) && len(d.Keys) == 1 && d.Keys[0].Name == key }
}

// gatedOptions is testOptions with the model at the gated model's address.
func gatedOptions(t *testing.T, d *dispatchStandIn, g *gatedModel, b *fakeBroker) Options {
	t.Helper()
	opts := testOptions(t, d, newModel(t, ""), b)
	opts.Model.Endpoint.BaseURL = g.server.URL
	return opts
}

// heldRequest is pending() as request n of requester: a record of its own, whose reason names
// testIssue, n and the requester, for keys (testSecret when none), with the whole of the judge's
// hold ahead of it on the wall clock.
func heldRequest(n int, requester string, keys ...string) pendingRequest {
	p := pending()
	p.RecordID, p.RequestID, p.EnrollmentID = fmt.Sprintf("record-%d", n), fmt.Sprintf("request-%d", n), requester
	p.Reason = fmt.Sprintf("Running the broker's own tests for %s, run %d by %s", testIssue, n, requester)
	if len(keys) > 0 {
		p.Secrets, p.Decided = keys, keys
	}
	return p
}

// judgeKeys are n judge keys, JUDGE_KEY_1 to JUDGE_KEY_n, and manyKeysPolicy a policy whose tags
// give the judge 900 seconds of each of them and of testSecret.
func judgeKeys(n int) []string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("JUDGE_KEY_%d", i+1)
	}
	return keys
}

func manyKeysPolicy(t *testing.T, keys []string) *policy.Current {
	t.Helper()
	secrets := []memory.Secret{policytest.Judged(policytest.Secret(testSecret, testApprover, policy.TierHuman, "v"), 900, testGuidance)}
	for _, key := range keys {
		secrets = append(secrets, policytest.Judged(policytest.Secret(key, testApprover, policy.TierHuman, "v"), 900, "grant for the broker's own tests"))
	}
	return policytest.Current(t, memory.New(secrets...))
}

// fillSlots offers n one-key requests of n requesters, runs 1000 to 1000+n-1, and waits until
// each waits at the model.
func fillSlots(t *testing.T, runner *Runner, broker *fakeBroker, model *gatedModel, n int) {
	t.Helper()
	for i := range n {
		runner.Consider(broker.record(heldRequest(1000+i, fmt.Sprintf("filler-%d", i))))
	}
	testwait.Until(t, fmt.Sprintf("the %d filling runs to wait at the model", n), func() (int, bool) {
		at := model.waiting(everyCall)
		return at, at == n
	})
}

// boundOf is the bound a hand-over verdict names: its failed check, which must be
// wire.CheckBound, and that check's detail, which must be the verdict's bound.
func boundOf(t *testing.T, v wire.JudgeVerdict) string {
	t.Helper()
	if failed := failedCheck(t, v); failed != wire.CheckBound {
		t.Fatalf("the hand-over verdict names %q as its failed check; want %q", failed, wire.CheckBound)
	}
	if detail := failedDetail(t, v); detail != v.Bound || v.Outcome != wire.VerdictHandOver {
		t.Fatalf("the hand-over verdict's bound check reads %q, its bound %q and its outcome %q; want one bound, handed over", detail, v.Bound, v.Outcome)
	}
	return v.Bound
}

// schedulerIdle reports whether s runs nothing and holds nothing in its queue.
func schedulerIdle(s *scheduler) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.running) == 0 && len(s.queue) == 0
}

// TestNoMoreThanEightModelCallsRunAtOnce: forty held records of forty requesters, at a model that
// answers nothing until the test lets it. Eight runs reach the model, sixteen wait in the queue,
// and the other sixteen go to their person, each with a verdict that names the queue. As the runs
// end, the queued ones start, and at no moment are more than eight calls at the model.
func TestNoMoreThanEightModelCallsRunAtOnce(t *testing.T) {
	dispatch, broker := newDispatch(t, "doing", testSpec), newBroker()
	model := newGatedModel(t, verdictReply(Grant, grantReason))
	runner := New(t.Context(), gatedOptions(t, dispatch, model, broker))
	const records = 40
	for i := range records {
		runner.Consider(broker.record(heldRequest(i, fmt.Sprintf("enrollment-%d", i))))
	}
	testwait.Until(t, "each of the forty records to reach the model, the queue or its hand-over", func() (string, bool) {
		at, queued := model.waiting(everyCall), runner.sched.waiting()
		_, handedOver := broker.rows()
		return fmt.Sprintf("%d at the model, %d queued, %d handed over", at, queued, len(handedOver)), at+queued+len(handedOver) == records
	})
	if peak := model.peak(everyCall); peak > modelSlots {
		t.Fatalf("the model had %d calls at once; want at most %d", peak, modelSlots)
	}
	testwait.Until(t, "every run that started or waited to be granted", func() (string, bool) {
		model.release(everyCall)
		granted, _ := broker.rows()
		return fmt.Sprintf("%d granted", len(granted)), len(granted) == modelSlots+queueLength && schedulerIdle(runner.sched)
	})
	if peak := model.peak(everyCall); peak != modelSlots {
		t.Errorf("the model had at most %d calls at once; want exactly %d, the slots full", peak, modelSlots)
	}
	_, handedOver := broker.rows()
	if len(handedOver) != records-modelSlots-queueLength {
		t.Fatalf("%d requests went to their person; want %d", len(handedOver), records-modelSlots-queueLength)
	}
	for _, v := range handedOver {
		if bound := boundOf(t, v); bound != wire.BoundQueue || asked(v) {
			t.Errorf("a hand-over names the bound %q and holds calls %v; want %q and the model never asked", bound, v.Calls, wire.BoundQueue)
		}
	}
}

// TestOneRequesterHasAtMostTwoRuns: one requester's five requests make two runs at the model, two
// places in the queue and one hand-over naming its requester's queue; another requester's
// request starts beside them, and the first requester never has more than two calls at the model.
func TestOneRequesterHasAtMostTwoRuns(t *testing.T) {
	dispatch, broker := newDispatch(t, "doing", testSpec), newBroker()
	model := newGatedModel(t, verdictReply(Grant, grantReason))
	runner := New(t.Context(), gatedOptions(t, dispatch, model, broker))
	const requester = "enrollment-loop"
	for i := range 5 {
		runner.Consider(broker.record(heldRequest(i, requester)))
	}
	testwait.Until(t, "two runs at the model, two queued and one handed over", func() (string, bool) {
		at, queued := model.waiting(byRequester(requester)), runner.sched.waiting()
		_, handedOver := broker.rows()
		return fmt.Sprintf("%d at the model, %d queued, %d handed over", at, queued, len(handedOver)), at == runsPerRequester && queued == queuedPerRequester && len(handedOver) == 1
	})
	_, handedOver := broker.rows()
	if bound := boundOf(t, handedOver[0]); bound != wire.BoundRequesterQueue {
		t.Errorf("the fifth request's verdict names the bound %q; want %q", bound, wire.BoundRequesterQueue)
	}
	runner.Consider(broker.record(heldRequest(9, "enrollment-other")))
	testwait.Until(t, "another requester's request to start beside them", func() (int, bool) {
		at := model.waiting(byRequester("enrollment-other"))
		return at, at == 1
	})
	testwait.Until(t, "every run to be granted", func() (string, bool) {
		model.release(everyCall)
		granted, _ := broker.rows()
		return fmt.Sprintf("%d granted", len(granted)), len(granted) == 5 && schedulerIdle(runner.sched)
	})
	if peak := model.peak(byRequester(requester)); peak != runsPerRequester {
		t.Errorf("the requester had at most %d calls at the model at once; want %d", peak, runsPerRequester)
	}
}

// theHandOver waits for broker's one hand-over verdict and answers it.
func theHandOver(t *testing.T, broker *fakeBroker, what string) wire.JudgeVerdict {
	t.Helper()
	return testwait.Until(t, what, func() (wire.JudgeVerdict, bool) {
		_, handedOver := broker.rows()
		if len(handedOver) != 1 {
			return wire.JudgeVerdict{}, false
		}
		return handedOver[0], true
	})
}

// TestAFullQueueHandsTheRequestToItsPerson: with the eight slots taken, the seventeenth waiting
// request finds the queue full, and a requester's third waiting request finds its two places
// taken. Each goes to its person at once, with a verdict that names the bound, and its model is
// never asked.
func TestAFullQueueHandsTheRequestToItsPerson(t *testing.T) {
	for _, c := range []struct {
		name  string
		offer func(runner *Runner, broker *fakeBroker) (handed int)
		bound string
	}{
		{"the seventeenth waiting request", func(runner *Runner, broker *fakeBroker) int {
			for i := range queueLength + 1 {
				runner.Consider(broker.record(heldRequest(i, fmt.Sprintf("enrollment-%d", i))))
			}
			return queueLength
		}, wire.BoundQueue},
		{"a requester's third waiting request", func(runner *Runner, broker *fakeBroker) int {
			for i := range queuedPerRequester + 1 {
				runner.Consider(broker.record(heldRequest(i, "enrollment-loop")))
			}
			return queuedPerRequester
		}, wire.BoundRequesterQueue},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, broker := newDispatch(t, "doing", testSpec), newBroker()
			model := newGatedModel(t, verdictReply(Grant, grantReason))
			runner := New(t.Context(), gatedOptions(t, dispatch, model, broker))
			fillSlots(t, runner, broker, model, modelSlots)
			handed := c.offer(runner, broker)
			v := theHandOver(t, broker, "the hand-over verdict")
			if bound := boundOf(t, v); bound != c.bound || asked(v) {
				t.Errorf("the verdict names the bound %q and holds calls %v; want %q and the model never asked", bound, v.Calls, c.bound)
			}
			if queued := runner.sched.waiting(); queued != handed {
				t.Errorf("the queue holds %d; want %d", queued, handed)
			}
			testwait.Until(t, "every run that started or waited to be granted", func() (string, bool) {
				model.release(everyCall)
				granted, _ := broker.rows()
				return fmt.Sprintf("%d granted", len(granted)), len(granted) == modelSlots+handed && schedulerIdle(runner.sched)
			})
			if asked := model.asked(ofRun(handed)); asked != 0 {
				t.Errorf("the request that went to its person was put to the model %d times; want never", asked)
			}
		})
	}
}

// TestARequestThatCannotStartInItsHoldGoesToItsPerson: a request that has less than runBudget of
// its hold left when it is offered, and one whose hold runs short while it waits in the queue, go
// to their person with a verdict that names the hold; the request behind the second starts. A
// request with exactly runBudget left starts. Both rows run on a fake clock, which the scheduler
// reads the hold against.
func TestARequestThatCannotStartInItsHoldGoesToItsPerson(t *testing.T) {
	t.Run("on offer", func(t *testing.T) {
		dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
		fake, opts := onFake(t, dispatch, model, broker)
		runner := New(t.Context(), opts)
		short := heldRequest(1, "enrollment-1")
		short.HoldEnds = fake.Now().Add(runBudget - time.Nanosecond)
		runner.Consider(broker.record(short))
		v := theHandOver(t, broker, "the short hold's hand-over verdict")
		if bound := boundOf(t, v); bound != wire.BoundHold || model.asked() != 0 || len(dispatch.got()) != 0 {
			t.Errorf("the verdict names the bound %q; the model got %d calls and Dispatch %d; want %q and neither asked", bound, model.asked(), len(dispatch.got()), wire.BoundHold)
		}
		enough := heldRequest(2, "enrollment-2")
		enough.HoldEnds = fake.Now().Add(runBudget)
		runner.Consider(broker.record(enough))
		testwait.Until(t, "the request with runBudget of its hold left to be granted", func() (int, bool) {
			granted, _ := broker.rows()
			return len(granted), len(granted) == 1
		})
	})

	t.Run("at dequeue", func(t *testing.T) {
		dispatch, broker := newDispatch(t, "doing", testSpec), newBroker()
		model := newGatedModel(t, verdictReply(Grant, grantReason))
		fake, opts := onFake(t, dispatch, newModel(t, ""), broker)
		opts.Model.Endpoint.BaseURL = model.server.URL
		runner := New(t.Context(), opts)
		for i := range modelSlots {
			filler := heldRequest(1000+i, fmt.Sprintf("filler-%d", i))
			filler.HoldEnds = fake.Now().Add(requests.JudgeHold)
			runner.Consider(broker.record(filler))
		}
		testwait.Until(t, "the eight filling runs to wait at the model", func() (int, bool) {
			at := model.waiting(everyCall)
			return at, at == modelSlots
		})
		short, next := heldRequest(1, "enrollment-1"), heldRequest(2, "enrollment-2")
		short.HoldEnds = fake.Now().Add(runBudget + 10*time.Second)
		next.HoldEnds = fake.Now().Add(requests.JudgeHold)
		runner.Consider(broker.record(short))
		runner.Consider(broker.record(next))
		if queued := runner.sched.waiting(); queued != 2 {
			t.Fatalf("the queue holds %d; want both requests waiting", queued)
		}
		// Eleven seconds on, the first waiting request has 34 seconds of its hold left: less than
		// runBudget. No timer of the runs at the model is due by then.
		fake.Advance(11 * time.Second)
		model.release(ofRun(1000))
		v := theHandOver(t, broker, "the short hold's hand-over verdict once a slot is free")
		if bound := boundOf(t, v); bound != wire.BoundHold {
			t.Errorf("the verdict names the bound %q; want %q", bound, wire.BoundHold)
		}
		testwait.Until(t, "the request behind it to reach the model", func() (int, bool) {
			at := model.waiting(ofRun(2))
			return at, at == 1
		})
		if asked := model.asked(ofRun(1)); asked != 0 {
			t.Errorf("the request whose hold ran short was put to the model %d times; want never", asked)
		}
	})
}

// TestARequestWithMoreThanEightKeysGoesToItsPerson: a request for nine judge keys would need nine
// model calls at once, past the eight slots, so it goes to its person at once with a verdict that
// names the keys, and neither Dispatch nor the model is asked. Eight keys start, with a call for
// each.
func TestARequestWithMoreThanEightKeysGoesToItsPerson(t *testing.T) {
	keys := judgeKeys(modelSlots + 1)
	dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
	opts := testOptions(t, dispatch, model, broker)
	retag(broker, &opts, manyKeysPolicy(t, keys))
	runner := New(t.Context(), opts)
	runner.Consider(broker.record(heldRequest(1, "enrollment-1", keys...)))
	v := theHandOver(t, broker, "the nine-key request's hand-over verdict")
	if bound := boundOf(t, v); bound != wire.BoundKeys || model.asked() != 0 || len(dispatch.got()) != 0 {
		t.Errorf("the verdict names the bound %q; the model got %d calls and Dispatch %d; want %q and neither asked", bound, model.asked(), len(dispatch.got()), wire.BoundKeys)
	}

	runner.Consider(broker.record(heldRequest(2, "enrollment-2", keys[:modelSlots]...)))
	testwait.Until(t, "the eight-key request to be granted", func() (int, bool) {
		granted, _ := broker.rows()
		return len(granted), len(granted) == 1
	})
	if asked := model.asked(); asked != modelSlots {
		t.Errorf("the model got %d calls for the eight-key request; want one for each key", asked)
	}
}

// TestARecordGetsOneRunWhileItsHoldLasts: one record offered five times is put to the model once,
// and a session that cancels its request and asks again twenty times makes twenty new records,
// each with a hold of its own: each gets one run, one call for each key, however often it is
// offered while its hold lasts. Serve offers each record of every poll, since each poll answers
// the whole set cipherd holds: a held request whose Create commits between two polls is in the
// second poll and gets one run, and the polls after it, which hold both records, start no second
// run of either.
func TestARecordGetsOneRunWhileItsHoldLasts(t *testing.T) {
	t.Run("a record offered again and again", func(t *testing.T) {
		dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
		runner := New(t.Context(), testOptions(t, dispatch, model, broker))
		granted := func(n int) {
			t.Helper()
			testwait.Until(t, fmt.Sprintf("%d grants with nothing running", n), func() (int, bool) {
				granted, _ := broker.rows()
				return len(granted), len(granted) == n && schedulerIdle(runner.sched)
			})
		}
		const requester = "enrollment-loop"
		first := broker.record(heldRequest(0, requester))
		for range 5 {
			runner.Consider(first)
		}
		granted(1)
		for i := 1; i <= 20; i++ {
			// The session cancels its request and asks again: a new record, with a new hold.
			p := heldRequest(i, requester)
			p.HoldEnds = first.HoldEnds.Add(time.Duration(i) * time.Second)
			again := broker.record(p)
			runner.Consider(again)
			runner.Consider(again)
			granted(i + 1)
			runner.Consider(again)
			runner.Consider(first)
		}
		granted(21)
		calls := map[string]int{}
		for _, data := range model.everyData(t) {
			calls[data.Reason]++
		}
		if len(calls) != 21 {
			t.Errorf("the model was asked about %d records; want the 21", len(calls))
		}
		for reason, n := range calls {
			if n != 1 {
				t.Errorf("the record whose reason is %q was put to the model %d times; want once", reason, n)
			}
		}
	})

	t.Run("a held request that commits between two polls", func(t *testing.T) {
		dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
		runner := New(t.Context(), testOptions(t, dispatch, model, broker))
		granted := func(n int) {
			t.Helper()
			testwait.Until(t, fmt.Sprintf("%d grants with nothing running", n), func() (int, bool) {
				granted, _ := broker.rows()
				return len(granted), len(granted) == n && schedulerIdle(runner.sched)
			})
		}
		first, late := heldRequest(1, "enrollment-1"), heldRequest(2, "enrollment-2")
		broker.mu.Lock()
		broker.holding = []pendingRequest{first}
		broker.mu.Unlock()
		if err := runner.poll(t.Context()); err != nil {
			t.Fatalf("the first poll: %v", err)
		}
		granted(1)
		// The late request's Create commits after the first poll read its page: it is in the
		// second, beside the first record, which cipherd still answers while its hold lasts.
		broker.mu.Lock()
		broker.holding = []pendingRequest{first, late}
		broker.mu.Unlock()
		for poll := 2; poll <= 4; poll++ {
			if err := runner.poll(t.Context()); err != nil {
				t.Fatalf("poll %d: %v", poll, err)
			}
			granted(2)
		}
		if asked := model.asked(); asked != 2 {
			t.Errorf("the model was asked %d times over four polls; want once for each record", asked)
		}
		for i, p := range []pendingRequest{first, late} {
			if n := len(slices.DeleteFunc(broker.verdicts(), func(v wire.JudgeVerdict) bool { return v.RecordID != p.RecordID })); n != 1 {
				t.Errorf("record %d got %d verdicts; want one run and one verdict", i+1, n)
			}
		}
	})
}

// TestARunHoldsEachKeysSlotFromBeforeItsFirstCallToItsEnd: with six of the eight slots taken, a
// request for three judge keys waits in the queue and asks the model nothing; once a slot is free
// it starts and makes its three calls. Two of them answer and the third does not: the run still
// holds all three slots, so a one-key request offered then waits, and starts only once the last
// call has answered and the run has ended.
func TestARunHoldsEachKeysSlotFromBeforeItsFirstCallToItsEnd(t *testing.T) {
	keys := judgeKeys(3)
	dispatch, broker := newDispatch(t, "doing", testSpec), newBroker()
	model := newGatedModel(t, verdictReply(Grant, grantReason))
	opts := gatedOptions(t, dispatch, model, broker)
	retag(broker, &opts, manyKeysPolicy(t, keys))
	runner := New(t.Context(), opts)
	fillSlots(t, runner, broker, model, 6)

	runner.Consider(broker.record(heldRequest(1, "enrollment-three", keys...)))
	if queued := runner.sched.waiting(); queued != 1 || model.asked(ofRun(1)) != 0 {
		t.Fatalf("the three-key request with two slots free: %d queued and %d calls; want it queued, asking nothing", queued, model.asked(ofRun(1)))
	}
	model.release(ofRun(1000))
	testwait.Until(t, "the three-key request's three calls once a slot is free", func() (int, bool) {
		at := model.waiting(ofRun(1))
		return at, at == len(keys)
	})

	model.release(ofKey(1, keys[0]))
	model.release(ofKey(1, keys[1]))
	testwait.Until(t, "two of its three calls to answer", func() (int, bool) {
		answered := model.answered(ofRun(1))
		return answered, answered == 2
	})
	runner.Consider(broker.record(heldRequest(2, "enrollment-one")))
	if queued := runner.sched.waiting(); queued != 1 || model.asked(ofRun(2)) != 0 {
		t.Fatalf("a one-key request while the three-key run's last call is out: %d queued and %d calls; want it queued, since the run still holds its three slots", queued, model.asked(ofRun(2)))
	}

	model.release(ofKey(1, keys[2]))
	testwait.Until(t, "the one-key request to reach the model once the three-key run has ended", func() (int, bool) {
		at := model.waiting(ofRun(2))
		return at, at == 1
	})
	if granted, _ := broker.rows(); len(granted) != 2 {
		t.Errorf("%d runs were granted when the one-key request started; want the filler's and the three-key run's", len(granted))
	}
}

// schedRig drives one scheduler alone, on a fake clock: its start records each run it begins and
// keeps the run's done for the test to end it with, and its handOver records each hand-over.
type schedRig struct {
	fake *clocktest.Fake
	s    *scheduler

	mu      sync.Mutex
	started []rigRun
	handed  []rigHandOver
}

type rigRun struct {
	record string
	queued bool
	done   func()
}

type rigHandOver struct{ record, bound string }

func newSchedRig() *schedRig {
	r := &schedRig{fake: clocktest.New(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC))}
	r.s = newScheduler(r.fake,
		func(p request, queued bool, done func()) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.started = append(r.started, rigRun{p.RecordID, queued, done})
		},
		func(p request, bound string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.handed = append(r.handed, rigHandOver{p.RecordID, bound})
		})
	return r
}

// held is a request of record by requester for keys judge keys, with left of its hold ahead on
// the rig's clock, as the held answer would answer it.
func (r *schedRig) held(record, requester string, keys int, left time.Duration) request {
	rec := wire.JudgeHeldRecord{
		RecordID: record, RequestID: "request-" + record, Requester: wire.JudgeRequester{EnrollmentID: requester},
		Names: judgeKeys(keys), HoldEnds: r.fake.Now().Add(left),
	}
	for _, name := range rec.Names {
		rec.Checks = append(rec.Checks, wire.JudgeKeyChecks{Name: name, Decided: true, JudgeSeconds: 900, Outcome: policy.Approval})
	}
	return newRequest(rec)
}

// offer offers a request of record by requester for keys keys, with the whole of the judge's hold
// ahead.
func (r *schedRig) offer(record, requester string, keys int) {
	r.s.offer(r.held(record, requester, keys, requests.JudgeHold))
}

// fill starts n one-key runs of n requesters, records fill-0 to fill-(n-1).
func (r *schedRig) fill(n int) {
	for i := range n {
		r.offer(fmt.Sprintf("fill-%d", i), fmt.Sprintf("filler-%d", i), 1)
	}
}

// end ends the run of record, which the scheduler started.
func (r *schedRig) end(t *testing.T, record string) {
	t.Helper()
	r.mu.Lock()
	var done func()
	for i, run := range r.started {
		if run.record == record && run.done != nil {
			done, r.started[i].done = run.done, nil
		}
	}
	r.mu.Unlock()
	if done == nil {
		t.Fatalf("no run of %s is in flight to end", record)
	}
	done()
}

// starts is every record whose run started, in order, and handOvers every hand-over.
func (r *schedRig) starts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	records := make([]string, 0, len(r.started))
	for _, run := range r.started {
		records = append(records, run.record)
	}
	return records
}

func (r *schedRig) handOvers() []rigHandOver {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.handed)
}

// queue is the record of each request in the queue, oldest first.
func (r *schedRig) queue() []string {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	records := make([]string, 0, len(r.s.queue))
	for _, p := range r.s.queue {
		records = append(records, p.RecordID)
	}
	return records
}

// startsAfterFill is the records whose runs started past the n filling runs.
func (r *schedRig) startsAfterFill(n int) []string {
	return r.starts()[n:]
}

// TestTheQueueIsFirstInFirstOut: with the slots full, four requests wait; as single slots free
// the oldest that can start starts — the first, then the second, then, while the third needs two
// slots, the fourth — and the third starts once two are free. No request starts before an older
// one that could.
func TestTheQueueIsFirstInFirstOut(t *testing.T) {
	rig := newSchedRig()
	rig.fill(modelSlots)
	rig.offer("first", "r-first", 1)
	rig.offer("second", "r-second", 1)
	rig.offer("third", "r-third", 2)
	rig.offer("fourth", "r-fourth", 1)
	if got := rig.queue(); !slices.Equal(got, []string{"first", "second", "third", "fourth"}) {
		t.Fatalf("the queue holds %v; want the four in the order they came", got)
	}
	for i, want := range [][]string{
		{"first"},
		{"first", "second"},
		{"first", "second", "fourth"},
		{"first", "second", "fourth"},
		{"first", "second", "fourth", "third"},
	} {
		rig.end(t, fmt.Sprintf("fill-%d", i))
		if got := rig.startsAfterFill(modelSlots); !slices.Equal(got, want) {
			t.Fatalf("after %d filling runs ended, the runs that started are %v; want %v", i+1, got, want)
		}
	}
	if handed := rig.handOvers(); len(handed) != 0 {
		t.Errorf("the queue handed over %v; want nothing", handed)
	}
}

// TestTheSchedulerStateTable is the plan's state table "The scheduler", one row for each of its
// rows: the event, the condition, and what the scheduler does.
func TestTheSchedulerStateTable(t *testing.T) {
	t.Run("offer: an idle process and a one-key request: starts at once", func(t *testing.T) {
		rig := newSchedRig()
		rig.offer("first", "r-first", 1)
		if got := rig.starts(); !slices.Equal(got, []string{"first"}) || len(rig.queue()) != 0 || len(rig.handOvers()) != 0 {
			t.Errorf("an idle process given a one-key request started %v, queued %v and handed over %v; want it started at once", got, rig.queue(), rig.handOvers())
		}
	})

	t.Run("offer: the record already had a run in this hold: nothing starts, no row", func(t *testing.T) {
		rig := newSchedRig()
		p := rig.held("a", "r-a", 1, requests.JudgeHold)
		rig.s.offer(p)
		rig.s.offer(p)
		rig.end(t, "a")
		rig.s.offer(p)
		if got := rig.starts(); !slices.Equal(got, []string{"a"}) || len(rig.handOvers()) != 0 || len(rig.queue()) != 0 {
			t.Errorf("one record offered three times in one hold started %v, handed over %v and queued %v; want one run and nothing else", got, rig.handOvers(), rig.queue())
		}
	})

	t.Run("offer: more than 8 keys for the judge: hand-over, bound keys", func(t *testing.T) {
		rig := newSchedRig()
		rig.offer("nine", "r-nine", modelSlots+1)
		if got := rig.handOvers(); !slices.Equal(got, []rigHandOver{{"nine", wire.BoundKeys}}) || len(rig.starts()) != 0 {
			t.Errorf("a nine-key request handed over %v and started %v; want one hand-over naming %q", got, rig.starts(), wire.BoundKeys)
		}
	})

	t.Run("offer: less than 35 s of hold left: hand-over, bound hold", func(t *testing.T) {
		rig := newSchedRig()
		rig.s.offer(rig.held("short", "r-short", 1, runBudget-time.Nanosecond))
		rig.s.offer(rig.held("enough", "r-enough", 1, runBudget))
		if got := rig.handOvers(); !slices.Equal(got, []rigHandOver{{"short", wire.BoundHold}}) || !slices.Equal(rig.starts(), []string{"enough"}) {
			t.Errorf("handed over %v and started %v; want the short hold handed over naming %q, and the one with runBudget left started", got, rig.starts(), wire.BoundHold)
		}
	})

	t.Run("offer: fewer free slots than its keys, or its requester has 2 runs; room in the queue: queued", func(t *testing.T) {
		slots := newSchedRig()
		slots.fill(modelSlots - 1)
		slots.offer("two-keys", "r-two", 2)
		if got := slots.queue(); !slices.Equal(got, []string{"two-keys"}) || len(slots.starts()) != modelSlots-1 {
			t.Errorf("a two-key request with one slot free: queued %v, started %v; want it queued", got, slots.starts())
		}
		runs := newSchedRig()
		runs.offer("z-1", "r-z", 1)
		runs.offer("z-2", "r-z", 1)
		runs.offer("z-3", "r-z", 1)
		if got := runs.queue(); !slices.Equal(got, []string{"z-3"}) || !slices.Equal(runs.starts(), []string{"z-1", "z-2"}) {
			t.Errorf("a requester's third request with six slots free: queued %v, started %v; want it queued behind its two runs", got, runs.starts())
		}
		if len(slots.handOvers())+len(runs.handOvers()) != 0 {
			t.Errorf("handed over %v and %v; want nothing", slots.handOvers(), runs.handOvers())
		}
	})

	t.Run("offer: the queue holds 16: hand-over, bound queue", func(t *testing.T) {
		rig := newSchedRig()
		rig.fill(modelSlots)
		for i := range queueLength + 1 {
			rig.offer(fmt.Sprintf("q-%d", i), fmt.Sprintf("r-%d", i), 1)
		}
		if got := rig.handOvers(); !slices.Equal(got, []rigHandOver{{fmt.Sprintf("q-%d", queueLength), wire.BoundQueue}}) || len(rig.queue()) != queueLength {
			t.Errorf("handed over %v with %d queued; want the seventeenth handed over naming %q, sixteen queued", got, len(rig.queue()), wire.BoundQueue)
		}
	})

	t.Run("offer: its requester has 2 queued: hand-over, bound requester-queue", func(t *testing.T) {
		rig := newSchedRig()
		rig.fill(modelSlots)
		for i := range queuedPerRequester + 1 {
			rig.offer(fmt.Sprintf("z-%d", i), "r-z", 1)
		}
		if got := rig.handOvers(); !slices.Equal(got, []rigHandOver{{"z-2", wire.BoundRequesterQueue}}) || !slices.Equal(rig.queue(), []string{"z-0", "z-1"}) {
			t.Errorf("handed over %v with %v queued; want the third handed over naming %q, two queued", got, rig.queue(), wire.BoundRequesterQueue)
		}
	})

	t.Run("offer: enough free slots, its requester below 2 runs, no older queued request that can start: starts, one slot for each key", func(t *testing.T) {
		rig := newSchedRig()
		rig.offer("three", "r-three", 3)
		for i := range modelSlots - 3 + 1 {
			rig.offer(fmt.Sprintf("one-%d", i), fmt.Sprintf("r-%d", i), 1)
		}
		if got := rig.starts(); len(got) != modelSlots-3+1 || got[0] != "three" {
			t.Errorf("started %v; want the three-key run and five one-key runs, the slots it left", got)
		}
		if got := rig.queue(); !slices.Equal(got, []string{fmt.Sprintf("one-%d", modelSlots-3)}) {
			t.Errorf("the queue holds %v; want the sixth one-key request, past the eight slots", got)
		}
	})

	t.Run("a run ends: frees its slots and its requester's run; the oldest queued request that can start starts", func(t *testing.T) {
		rig := newSchedRig()
		rig.offer("z-1", "r-z", 1)
		rig.offer("z-2", "r-z", 1)
		rig.fill(modelSlots - 2)
		rig.offer("z-3", "r-z", 1)
		rig.offer("other", "r-other", 1)
		rig.end(t, "z-1")
		if got := rig.starts(); got[len(got)-1] != "z-3" || !slices.Equal(rig.queue(), []string{"other"}) {
			t.Fatalf("after z-1 ended, started %v and queued %v; want z-3, which its requester's freed run and slot let start", got, rig.queue())
		}
		rig.end(t, "fill-0")
		if got := rig.starts(); got[len(got)-1] != "other" || len(rig.queue()) != 0 {
			t.Errorf("after a filling run ended, started %v and queued %v; want the other request in its freed slot", got, rig.queue())
		}
		for _, run := range rig.started[len(rig.started)-2:] {
			if !run.queued {
				t.Errorf("the run of %s started from the queue reads queued false", run.record)
			}
		}
	})

	t.Run("dequeue: less than 35 s of hold left: hand-over, bound hold; the next is tried", func(t *testing.T) {
		rig := newSchedRig()
		rig.fill(modelSlots)
		rig.s.offer(rig.held("short", "r-short", 1, runBudget+10*time.Second))
		rig.offer("next", "r-next", 1)
		rig.fake.Advance(11 * time.Second)
		rig.end(t, "fill-0")
		if got := rig.handOvers(); !slices.Equal(got, []rigHandOver{{"short", wire.BoundHold}}) {
			t.Errorf("handed over %v; want the request whose hold ran short, naming %q", got, wire.BoundHold)
		}
		if got := rig.startsAfterFill(modelSlots); !slices.Equal(got, []string{"next"}) {
			t.Errorf("started %v; want the next request in the freed slot", got)
		}
	})

	t.Run("the held answer no longer holds a queued record: its hold ended: leaves the queue, no row", func(t *testing.T) {
		rig := newSchedRig()
		rig.fill(modelSlots)
		rig.s.offer(rig.held("ended", "r-ended", 1, runBudget+10*time.Second))
		rig.offer("next", "r-next", 1)
		rig.fake.Advance(runBudget + 10*time.Second)
		rig.end(t, "fill-0")
		if len(rig.handOvers()) != 0 || !slices.Equal(rig.startsAfterFill(modelSlots), []string{"next"}) || len(rig.queue()) != 0 {
			t.Errorf("handed over %v, started %v and queued %v; want the ended hold gone with no row, and the next request started", rig.handOvers(), rig.startsAfterFill(modelSlots), rig.queue())
		}
	})

	for _, state := range []string{"cancelled", "granted", "expired"} {
		t.Run("the held answer no longer holds a queued record: it is "+state+": leaves the queue, no row", func(t *testing.T) {
			dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
			runner := New(t.Context(), testOptions(t, dispatch, model, broker))
			request := broker.request(pending())
			broker.state = state
			ended := make(chan struct{})
			runner.begin(request, true, func() { close(ended) })
			testwait.Receive(t, "the queued run to end", ended)
			if posted := broker.verdicts(); len(posted) != 0 || model.asked() != 0 || len(dispatch.got()) != 0 {
				t.Errorf("a queued request cipherd answered %s posted %d verdicts and asked the model %d times and Dispatch %d; want nothing", state, len(posted), model.asked(), len(dispatch.got()))
			}
		})
	}

	t.Run("a cancel and a new request: a new record with its own hold: a new record", func(t *testing.T) {
		rig := newSchedRig()
		rig.offer("first", "r-loop", 1)
		rig.end(t, "first")
		again := rig.held("again", "r-loop", 1, requests.JudgeHold+time.Second)
		rig.s.offer(again)
		if got := rig.starts(); !slices.Equal(got, []string{"first", "again"}) {
			t.Errorf("started %v; want the new record's own run after the cancelled one's", got)
		}
	})
}

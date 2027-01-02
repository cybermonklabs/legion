package supervise

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type durableReports struct {
	mu        sync.Mutex
	heard     []ClaimState
	published []*Delivery
}

func (r *durableReports) listen(h *harness) {
	m := h.m
	m.OnDurableState(func(_ Claim, state ClaimState) {
		pending := m.View().Claim.Pending
		r.mu.Lock()
		defer r.mu.Unlock()
		r.heard = append(r.heard, state)
		r.published = append(r.published, pending)
	})
}

func (r *durableReports) take() ([]ClaimState, []*Delivery) {
	r.mu.Lock()
	defer r.mu.Unlock()
	heard, published := slices.Clone(r.heard), slices.Clone(r.published)
	r.heard, r.published = nil, nil
	return heard, published
}

var turnEndAndResultOrders = []struct {
	name   string
	finish func(h *harness, delivery string)
}{
	{name: "the turn ends, then its result", finish: func(h *harness, delivery string) {
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		if c := h.claim().Pending; c == nil || c.ID != delivery {
			h.t.Fatalf("the turn's end left %+v pending, want %s held until its prompt's result", c, delivery)
		}
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: delivery, AgentInvoked: true})
	}},
	{name: "the result comes first", finish: func(h *harness, delivery string) {
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: delivery, AgentInvoked: true})
		if c := h.claim().Pending; c == nil || c.ID != delivery {
			h.t.Fatalf("the result inside the turn left %+v pending, want %s held until its turn's end", c, delivery)
		}
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
	}},
}

func TestTheRetirementOfTheRelaunchSentenceReportsTheIdleClaim(t *testing.T) {
	t.Parallel()
	for _, order := range turnEndAndResultOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamTurnEnd{Claim: testToken})
			h.reportActivity("subagent")
			h.observe(runtime.Gone)
			h.relaunched()
			sentence := h.pending()
			if !sentence.Relaunch() || sentence.TaskLaunch != nil {
				t.Fatalf("the relaunched claim holds %+v, want the daemon's own delivery of the relaunch's sentence, which carries no task launch", sentence)
			}
			reports := &durableReports{}
			reports.listen(h)
			h.must(StreamTurnStart{Claim: testToken})
			if c := h.claim().Pending; c == nil || c.ID != sentence.ID || c.ConfirmedAt.IsZero() {
				t.Fatalf("the turn's start left %+v pending, want the sentence %s confirmed: the turn is the sentence's", c, sentence.ID)
			}
			reports.take()

			order.finish(h, sentence.ID)

			if c := h.claim(); c.State != StateIdle || c.Pending != nil {
				t.Fatalf("after the sentence's turn and result the claim stands %s holding %+v, want it idle with the sentence retired", c.State, c.Pending)
			}
			heard, published := reports.take()
			if !slices.Equal(heard, []ClaimState{StateIdle}) {
				t.Fatalf("the retirement of the sentence reported the durable states %v, want idle once: with nothing pending after the sentence, "+
					"that report is the only thing that tells the daemon the claim stands idle, and without it a claim that holds a task launch "+
					"is never offered its task again", heard)
			}
			if p := published[0]; p != nil {
				t.Fatalf("when the idle report reached the daemon, the claim's published view still held %s pending: the wake that report starts "+
					"reads that view, finds the sentence and offers the claim nothing", p.ID)
			}
		})
	}
}

// TestTheEndOfATaskReportsTheIdleClaim: the turn of a task ends and its prompt's result comes, in
// either order. The later of the two reports the claim idle, which wakes the pass that gives it the
// next task. So it is for a task that names its launch, for one of an agent run, and for one that an
// import named in the store alone and that a pass found in its turn and so could not drop, also where the
// claim was read again from its row after that pass. A result that the shim sends a second time reports
// nothing.
func TestTheEndOfATaskReportsTheIdleClaim(t *testing.T) {
	t.Parallel()
	launch := claim.TaskLaunch{Issue: "LEGION-1", Task: "build", Attempt: "attempt-1", Launch: 1}
	for _, task := range []struct {
		name                       string
		imported, agentRun, reread bool
	}{
		{name: "a task that names its launch"},
		{name: "a task of an agent run", agentRun: true},
		{name: "an imported task", imported: true},
		{name: "an imported task of a claim read again in the turn", imported: true, reread: true},
	} {
		for _, order := range turnEndAndResultOrders {
			t.Run(task.name+": "+order.name, func(t *testing.T) {
				t.Parallel()
				h := newHarness(t)
				h.reach(StateReady)
				h.m.deps.AgentRun = func(claim.Token, uint64) bool { return task.agentRun }
				request := RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5}
				if !task.imported {
					request = RequestDeliver{Claim: testToken, ID: "binding-1", Task: "implement the plan", TaskLaunch: &launch}
				}
				h.must(request)
				delivery := h.pending()
				h.must(StreamTurnStart{Claim: testToken, DeliveryID: delivery.ID})
				if task.imported {
					if err := h.m.DropImportedTaskDelivery(t.Context(), delivery.ID); err != nil {
						t.Fatal(err)
					}
				}
				if task.reread {
					refuseAClaimWrite(t, h)
					h.advance(testProbe)
				}
				if c := h.claim(); c.State != StateWorking || c.Pending == nil || c.Pending.ID != delivery.ID {
					t.Fatalf("the claim is %s holding %+v, want it working on %s", c.State, c.Pending, delivery.ID)
				}
				reports := &durableReports{}
				reports.listen(h)

				order.finish(h, delivery.ID)

				if c := h.claim(); c.State != StateIdle || (c.Pending != nil) == task.imported {
					t.Fatalf("after the turn and its result the claim stands %s holding %+v, want it idle, and the task held: %t", c.State, c.Pending, !task.imported)
				}
				heard, published := reports.take()
				if !slices.Equal(heard, []ClaimState{StateIdle}) {
					t.Fatalf("the end of the task reported the durable states %v, want idle once: no other report wakes the pass that gives the claim its next task", heard)
				}
				if task.imported && published[0] != nil {
					t.Fatalf("when the idle report reached the daemon, the claim's published view still held %s pending", published[0].ID)
				}
				if !task.imported {
					h.must(StreamPromptResult{Claim: testToken, DeliveryID: delivery.ID, AgentInvoked: true})
					if again, _ := reports.take(); len(again) != 0 {
						t.Fatalf("the result sent a second time reported the durable states %v, want none", again)
					}
				}
			})
		}
	}
}

// TestTheEndOfATurnThatSomebodyWaitsForReportsTheIdleClaim: the daemon waits for the end of a turn that no launch
// started, and the machine reports that end once. An end that nobody waits for reports nothing.
func TestTheEndOfATurnThatSomebodyWaitsForReportsTheIdleClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start func(h *harness) []Event
	}{
		{name: "a turn of no message", start: func(h *harness) []Event {
			h.must(StreamTurnStart{Claim: testToken})
			return []Event{StreamTurnEnd{Claim: testToken}}
		}},
		{name: "a turn of a message that names no launch", start: func(h *harness) []Event {
			h.must(RequestDeliver{Claim: testToken, Task: "read the news", Generation: 5})
			id := h.pending().ID
			h.must(StreamTurnStart{Claim: testToken, DeliveryID: id})
			return []Event{StreamTurnEnd{Claim: testToken}, StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true}}
		}},
	} {
		for _, waits := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s: waited for %t", tc.name, waits), func(t *testing.T) {
				t.Parallel()
				h := newHarness(t)
				h.reach(StateReady)
				if h.m.ReportTurnEnd() {
					t.Fatal("the machine promised the end of a turn while its agent was in none")
				}
				ends := tc.start(h)
				if waits && !h.m.ReportTurnEnd() {
					t.Fatal("the machine promised no end of the turn that its agent is in")
				}
				reports := &durableReports{}
				reports.listen(h)
				for _, ev := range ends {
					h.mustQuiet(ev)
				}
				var want []ClaimState
				if waits {
					want = []ClaimState{StateIdle}
				}
				if heard, _ := reports.take(); !slices.Equal(heard, want) {
					t.Fatalf("the end of the turn reported the durable states %v, want %v", heard, want)
				}
				if h.m.ReportTurnEnd() {
					t.Fatal("the machine promised the end of a turn that is over and told")
				}
			})
		}
	}
}

// TestAResultThatComesAfterTheDaemonsRestartReportsTheIdleClaim: the daemon restarts between the end
// of a task's turn and its prompt's result. The new process saw no turn end, and reports the claim
// idle at the result.
func TestAResultThatComesAfterTheDaemonsRestartReportsTheIdleClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, ID: "binding-1", Task: "implement the plan",
		TaskLaunch: &claim.TaskLaunch{Issue: "LEGION-1", Task: "build", Attempt: "attempt-1", Launch: 1}})
	h.must(StreamTurnStart{Claim: testToken, DeliveryID: "binding-1"})
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	restartWithNoShim(h)
	h.connect()
	h.wantState(StateIdle)
	reports := &durableReports{}
	reports.listen(h)

	h.mustQuiet(StreamPromptResult{Claim: testToken, DeliveryID: "binding-1", AgentInvoked: true})

	if heard, _ := reports.take(); !slices.Equal(heard, []ClaimState{StateIdle}) {
		t.Fatalf("the result after the restart reported the durable states %v, want idle once", heard)
	}
}

func (h *harness) workingOnTheRelaunchSentence() string {
	h.t.Helper()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	h.reportActivity("subagent")
	h.observe(runtime.Gone)
	h.relaunched()
	sentence := h.pending()
	if !sentence.Relaunch() {
		h.t.Fatalf("the relaunched claim holds %+v, want the relaunch's sentence", sentence)
	}
	h.must(StreamTurnStart{Claim: testToken})
	return sentence.ID
}

// TestARelaunchSentenceThatTheDaemonsRestartLeftUnretiredReportsTheIdleClaim: the turn of the
// relaunch's sentence and its prompt's result have both come, and the daemon stops before the sentence is
// retired. The new process retires it and reports the claim idle once.
func TestARelaunchSentenceThatTheDaemonsRestartLeftUnretiredReportsTheIdleClaim(t *testing.T) {
	t.Parallel()
	for _, resultFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("result first %t", resultFirst), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			sentence := h.workingOnTheRelaunchSentence()
			ends := []Event{
				StreamTurnEnd{Claim: testToken},
				StreamPromptResult{Claim: testToken, DeliveryID: sentence, AgentInvoked: true},
			}
			if resultFirst {
				slices.Reverse(ends)
			}
			h.mustQuiet(ends[0])
			h.store.fail("RetireDelivery", brokenConnection())
			if err := h.handleQuiet(ends[1]); err == nil {
				t.Fatal("the end whose retirement the store did not answer returned no error")
			}
			if row := h.store.load(testToken); row.State != StateIdle || row.Pending == nil || row.Pending.ID != sentence || !row.Pending.Ran {
				t.Fatalf("the daemon stops with the claim's row %s holding %+v, want it idle with the sentence ran", row.State, row.Pending)
			}
			restartWithNoShim(h)
			h.store.fail("RetireDelivery", nil)
			reports := &durableReports{}
			reports.listen(h)

			h.connect()
			h.must(ProjectReleaseCleared{Claim: testToken})

			if c := h.claim(); c.State != StateIdle || c.Pending != nil {
				t.Fatalf("after the restart the claim stands %s holding %+v, want it idle with the sentence retired", c.State, c.Pending)
			}
			if heard, _ := reports.take(); !slices.Equal(heard, []ClaimState{StateIdle}) {
				t.Fatalf("after the restart the claim reported the durable states %v, want idle once", heard)
			}
		})
	}
}

// TestAnEndWhoseRetirementIsNotWrittenReportsTheIdleClaimOnce: the turn of a delivery and its
// prompt's result have both come, and the store refuses the delivery's retirement or does not answer
// it. The claim is not reported idle before the store writes again, and once after that.
func TestAnEndWhoseRetirementIsNotWrittenReportsTheIdleClaimOnce(t *testing.T) {
	t.Parallel()
	for _, held := range []struct {
		name  string
		start func(t *testing.T, h *harness)
	}{
		{name: "the relaunch's sentence", start: func(_ *testing.T, h *harness) { h.workingOnTheRelaunchSentence() }},
		{name: "an imported task", start: func(t *testing.T, h *harness) {
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
			h.must(StreamTurnStart{Claim: testToken})
			if err := h.m.DropImportedTaskDelivery(t.Context(), h.pending().ID); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		for _, failure := range []struct {
			name string
			err  error
		}{{"refused", judgedRefusal()}, {"not answered", brokenConnection()}} {
			for _, resultFirst := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, result first %t", held.name, failure.name, resultFirst), func(t *testing.T) {
					t.Parallel()
					h := newHarness(t)
					held.start(t, h)
					delivery := h.pending().ID
					reports := &durableReports{}
					reports.listen(h)
					ends := []Event{
						StreamTurnEnd{Claim: testToken},
						StreamPromptResult{Claim: testToken, DeliveryID: delivery, AgentInvoked: true},
					}
					if resultFirst {
						slices.Reverse(ends)
					}
					h.mustQuiet(ends[0])
					h.store.fail("RetireDelivery", failure.err)
					if err := h.handleQuiet(ends[1]); !errors.Is(err, failure.err) {
						t.Fatalf("the end whose retirement the store did not write returned %v, want %v", err, failure.err)
					}
					if early, _ := reports.take(); len(early) != 0 {
						t.Fatalf("the end reported the durable states %v before the delivery's retirement was written, want none: the wake that a report starts reads the row, which still holds the delivery", early)
					}
					h.store.fail("RetireDelivery", nil)

					h.advance(testProbe)
					h.must(ProjectReleaseCleared{Claim: testToken})

					if c := h.claim(); c.State != StateIdle || c.Pending != nil {
						t.Fatalf("once the store writes again the claim stands %s holding %+v, want it idle with the delivery retired", c.State, c.Pending)
					}
					if heard, _ := reports.take(); !slices.Equal(heard, []ClaimState{StateIdle}) {
						t.Fatalf("the end of the delivery reported the durable states %v, want idle once", heard)
					}
				})
			}
		}
	}
}

func TestTheRetirementOfADeliveryOfNoTaskLaunchThatIsNotTheRelaunchSentenceReportsNothing(t *testing.T) {
	t.Parallel()
	for _, order := range turnEndAndResultOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			reports := &durableReports{}
			reports.listen(h)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
			delivery := h.pending()
			if delivery.Relaunch() || delivery.TaskLaunch != nil {
				t.Fatalf("the claim holds %+v, want a delivery that is neither the relaunch's sentence nor a task launch", delivery)
			}
			h.must(StreamTurnStart{Claim: testToken})
			if heard, _ := reports.take(); !slices.Contains(heard, StateWorking) {
				t.Fatalf("the delivery's turn start reported the durable states %v, want working among them: the listener hears no report", heard)
			}

			order.finish(h, delivery.ID)

			if c := h.claim(); c.State != StateIdle || c.Pending != nil {
				t.Fatalf("after the delivery's turn and result the claim stands %s holding %+v, want it idle with the delivery retired", c.State, c.Pending)
			}
			if heard, _ := reports.take(); len(heard) != 0 {
				t.Fatalf("the retirement of a plain delivery reported the durable states %v, want none", heard)
			}
		})
	}
}

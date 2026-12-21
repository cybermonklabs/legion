package supervise

import (
	"bytes"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The write of a delivery made before a second rendering of its news goes out stores the shim's
// record as unknown (Machine.shimRecord compares the copy's news with the rendering the write
// carries). The first prompt's wait ran out, the record of the approved design moved, and the
// task's rewrite writes the moved news before the send of it; the daemon then restarts with that
// send in flight, before its acknowledgement, and the restarted daemon finds the agent in a turn.
// The shim had dropped the first prompt (an answer the daemon never read), so that turn is the
// moved send's, whose news the agent read: the stored record says the prompts differed, so the
// restart's question confirms the task crediting no news. A record stored as the first rendering,
// known, would credit news the agent never read.
func TestTheWriteBeforeASecondRenderingStoresTheShimRecordUnknown(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	h.must(tc.start)
	h.advance(testRPC)
	answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)

	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	old := h.m
	if err := old.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive,
		At: h.clock.Now()}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the send of the moved news", gated.entered)
	stored, ok := h.store.delivery(testToken)
	if !ok || !bytes.Equal(stored.News, []byte(tc.movedNews)) {
		t.Fatalf("the stored delivery with the send in flight = %+v (held %t), want it carrying the moved news: the case's premise", stored, ok)
	}
	if stored.ShimRecord.Known || len(stored.ShimRecord.News) != 0 {
		t.Fatalf("the write before the moved rendering went out stored the shim record as %+v, want it unknown", stored.ShimRecord)
	}

	// The daemon restarts with the send in flight.
	h.clock.dropAll()
	h.start(h.store.load(h.token))
	restarted := fake.NewConn()
	restarted.SetStreaming(true)
	h.conns.Register(testToken, restarted)
	h.must(StreamHello{Claim: testToken, Generation: h.generation()})
	confirmed, ok := h.store.lastConfirmed(testToken)
	if !ok {
		t.Fatal("the restart's question confirmed nothing: this test proves nothing")
	}
	if len(confirmed.Carried) != 0 {
		t.Fatalf("the restart's confirmation credited %s; the agent read %s", confirmed.Carried, tc.movedNews)
	}

	gated.release <- struct{}{}
	testwait.Returns(t, "the old machine's decisions in flight to end", old.Wait)
}

// One function decides the news a turn's confirmation credits (Machine.creditNews): the news every
// prompt of the task's id written to the claim's process carried, and none where two of them
// differed. Every path that credits a turn asks it, and none reads a copy kept from an earlier
// prompt. This test drives each such path with two prompts of one id: in each row the second
// carries moved news, so no news may be credited; in the row's control both carry the same news,
// which is credited. A path that credits from a cache of the first prompt's news fails its row.
//
// The paths: a turn that starts with a prompt outstanding (turnAnswers, turnNews); a result that
// confirms a task no turn was matched to (promptResulted, promptNews); a turn that starts while
// the second send is in flight (turnAnswers' send branch); and a restart whose question finds the
// agent in a turn (turnAnswers' fallback over the unconfirmed copy, Delivery.Carried, which
// copyTurnNews wrote at each acknowledgement and the restart read back from the row).
func TestEachPathThatCreditsATurnAsksTheOneRule(t *testing.T) {
	t.Parallel()
	type twoPrompts struct {
		h    *harness
		task string
	}
	// acknowledgedTwice sends the task's first prompt, which Oh My Pi acknowledges and whose turn
	// does not start within the wait, then, with the record of the approved design moved or not,
	// the sweep's second prompt of the same id. The shim dropped its record of the first in
	// between (a refusal this daemon never read, as a reconnect's bounded backlog can lose), so
	// the second reached Oh My Pi as a real prompt.
	acknowledgedTwice := func(t *testing.T, moved bool) twoPrompts {
		t.Helper()
		tc := newsCarryingStarts()[0]
		answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
		h := newsHarness(t, answer)
		h.reach(StateReady)
		c := &shimmedConn{Conn: h.conn}
		h.conns.Register(testToken, c)
		h.must(tc.start)
		h.advance(testRPC)
		c.agent(shimwire.Response{ID: "request-1", Command: shimwire.TypePrompt, Success: false, Error: "pre-turn failure"})
		if moved {
			answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
		}
		h.observe(runtime.Alive)
		if got := h.conn.Prompts(); len(got) != 2 {
			t.Fatalf("prompts Oh My Pi took = %+v, want the second too", got)
		}
		return twoPrompts{h: h, task: h.pending().ID}
	}

	for _, path := range []struct {
		name  string
		drive func(t *testing.T, moved bool) *harness
	}{
		{
			name: "a turn that starts with a prompt outstanding",
			drive: func(t *testing.T, moved bool) *harness {
				p := acknowledgedTwice(t, moved)
				p.h.must(StreamTurnStart{Claim: testToken})
				return p.h
			},
		},
		{
			name: "a result that confirms a task no turn was matched to",
			drive: func(t *testing.T, moved bool) *harness {
				p := acknowledgedTwice(t, moved)
				p.h.must(StreamPromptResult{Claim: testToken, DeliveryID: p.task, AgentInvoked: true, Status: shimwire.PromptStatusCompleted,
					Generation: p.h.generation()})
				return p.h
			},
		},
		{
			name: "a restart whose question finds the agent in a turn",
			drive: func(t *testing.T, moved bool) *harness {
				p := acknowledgedTwice(t, moved)
				p.h.restart()
				p.h.conn.SetStreaming(true)
				p.h.must(StreamHello{Claim: testToken, Generation: p.h.generation()})
				return p.h
			},
		},
		{
			name: "a turn that starts while the second send is in flight",
			drive: func(t *testing.T, moved bool) *harness {
				tc := newsCarryingStarts()[0]
				answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
				h := newsHarness(t, answer)
				h.reach(StateReady)
				h.conn.FailPrompt(outcomeRefusal(runtime.OutcomePromptRefused))
				h.must(tc.start)
				h.conn.FailPrompt(nil)
				if moved {
					answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
				}
				gated := newGatedConn()
				h.conns.Register(testToken, gated)
				if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive,
					At: h.clock.Now()}}); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "the second send", gated.entered)
				if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
					t.Fatal(err)
				}
				gated.release <- struct{}{}
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
				return h
			},
		},
	} {
		for _, moved := range []bool{false, true} {
			name := path.name + "/control: both prompts carry the same news"
			if moved {
				name = path.name + "/the second prompt carries moved news"
			}
			t.Run(name, func(t *testing.T) {
				h := path.drive(t, moved)
				first := newsCarryingStarts()[0].start.News
				// The confirmation's own write, which a result that confirms the task retires after.
				stored, confirmed := h.store.lastConfirmed(testToken)
				switch {
				case !moved && !confirmed:
					t.Fatal("no write of the delivery held a confirmation; both prompts carried the same news, which a turn credits")
				case !moved && !bytes.Equal(stored.Carried, first):
					t.Fatalf("the confirmation credited %s; both prompts carried %s, which it must credit", stored.Carried, first)
				case moved && confirmed && len(stored.Carried) != 0:
					t.Fatalf("the confirmation credited %s; two prompts of the id carried different news, so it must credit none", stored.Carried)
				case moved && !confirmed && h.claim().Pending == nil:
					// A task whose credit is unknown reads to a restart as news no acknowledged prompt
					// carried (unsentNews), so the restart's question takes no turn for it: it must
					// still be owed, to go again, never dropped.
					t.Fatal("the task was neither confirmed nor kept pending")
				}
			})
		}
	}
}

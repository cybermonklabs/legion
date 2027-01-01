package supervise

import (
	"bytes"
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestALocallyFinishedPromptThenAResendWithOtherNewsCreditsNoNews(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	c := &shimmedConn{Conn: h.conn, local: true}
	h.conns.Register(testToken, c)
	h.must(tc.start)
	h.wantPrompts(1)
	task := h.pending().ID
	for _, r := range c.results() {
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: task, AgentInvoked: r.AgentInvoked,
			Outcome: runtime.OutcomeNoTurnRun, Generation: h.generation()})
	}
	h.advance(testRPC)
	c.setLocal(false)
	answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
	h.observe(runtime.Alive)
	h.wantPrompts(2)
	c.agent(shimwire.AgentStart{})
	h.must(StreamTurnStart{Claim: testToken})
	stored, ok := h.store.delivery(testToken)
	if !ok || len(stored.Carried) != 0 {
		t.Fatalf("two prompts of the id carried different news; the confirmation credited %s (held %t), want none", stored.Carried, ok)
	}
}

func TestAReplayedRefusalThenAResendWithOtherNewsCreditsNoNews(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		sendFirst bool
		wantSends int
	}{
		{name: "nothing sent through the replaying connection yet", wantSends: 1},
		{name: "the task already sent through the replaying connection", sendFirst: true, wantSends: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := newsCarryingStarts()[0]
			answer := &designNewsAnswer{task: start.start.Task, news: start.start.News}
			h := newsHarness(t, answer)
			h.reach(StateReady)
			h.must(start.start)
			h.wantPrompts(1)
			first := h.pending().ID
			h.advance(testRPC)
			replacement := fake.NewConn()
			h.conns.Register(testToken, replacement)
			answer.task, answer.news = start.movedTask, []byte(start.movedNews)
			if tc.sendFirst {
				h.observe(runtime.Alive)
				if sent := replacement.Prompts(); len(sent) != 1 {
					t.Fatalf("prompts through the replacement before the refusal = %+v, want the task once", sent)
				}
			}
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first, Error: "pre-turn failure", Replayed: true,
				ConnSequence: replacement.Sequence()})
			h.observe(runtime.Alive)
			if sent := replacement.Prompts(); len(sent) != tc.wantSends || sent[len(sent)-1].Message != start.movedTask {
				t.Fatalf("prompts through the replacement = %+v, want the rewritten task %d time(s)", sent, tc.wantSends)
			}
			h.must(StreamTurnStart{Claim: testToken})
			stored, ok := h.store.delivery(testToken)
			if !ok || len(stored.Carried) != 0 {
				t.Fatalf("the confirmation credited %s (held %t), want no news", stored.Carried, ok)
			}
		})
	}
}

func TestARefusalReplayedAfterAPromptTheOldConnectionStillCarriedCreditsNoNews(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	c := &shimmedConn{Conn: h.conn}
	h.conns.Register(testToken, c)
	h.must(tc.start)
	task := h.pending().ID
	h.advance(testRPC)
	c.agent(shimwire.Response{ID: c.sendID(1), Command: shimwire.TypePrompt, Success: false, Error: "pre-turn failure"})
	answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
	h.observe(runtime.Alive)
	if got := h.conn.Prompts(); len(got) != 2 || got[1].Message != tc.movedTask {
		t.Fatalf("prompts Oh My Pi took = %+v, want the second carrying the moved task", got)
	}
	h.conns.Register(testToken, c)
	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: task, Error: "pre-turn failure", Replayed: true,
		ConnSequence: c.Sequence()})
	answer.task, answer.news = tc.start.Task, tc.start.News
	h.observe(runtime.Alive)
	c.agent(shimwire.AgentStart{})
	h.must(StreamTurnStart{Claim: testToken})
	stored, ok := h.store.delivery(testToken)
	if !ok || len(stored.Carried) != 0 {
		t.Fatalf("the confirmation credited %s (held %t), want no news: the agent read %s", stored.Carried, ok, tc.movedNews)
	}
}

type gatedShimmedConn struct {
	*shimmedConn
	holds   int
	entered chan string
	release chan struct{}
}

func (c *gatedShimmedConn) Prompt(ctx context.Context, send runtime.Send, text string) error {
	err := c.shimmedConn.Prompt(ctx, send, text)
	if c.daemonSends() == c.holds {
		c.entered <- send.Delivery
		select {
		case <-c.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func TestAnEarlierPromptsNoTurnResultReadAfterALaterSendCreditsNoNews(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	c := &gatedShimmedConn{shimmedConn: &shimmedConn{Conn: h.conn, local: true}, holds: 2,
		entered: make(chan string, 1), release: make(chan struct{})}
	h.conns.Register(testToken, c)
	h.must(tc.start)
	if results := c.results(); len(results) != 1 {
		t.Fatalf("the shim owes %d results after the first prompt's local completion, want 1", len(results))
	}
	h.advance(testRPC)
	c.setLocal(false)
	answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
	if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive,
		At: h.clock.Now()}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second send reaching the shim", c.entered)
	task := h.pending().ID
	if got := h.conn.Prompts(); len(got) != 2 || got[1].Message != tc.movedTask {
		t.Fatalf("prompts Oh My Pi took = %+v, want the second carrying the moved task", got)
	}
	if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: task, AgentInvoked: false,
		Outcome: runtime.OutcomeNoTurnRun, Generation: h.generation()}); err != nil {
		t.Fatal(err)
	}
	answer.task, answer.news = tc.start.Task, tc.start.News
	close(c.release)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := h.conn.Prompts(); len(got) != 2 {
		t.Fatalf("Oh My Pi took %d prompts, want 2: the shim answers the third send from the second's record", len(got))
	}
	c.agent(shimwire.AgentStart{})
	h.must(StreamTurnStart{Claim: testToken})
	stored, ok := h.store.delivery(testToken)
	if !ok || len(stored.Carried) != 0 {
		t.Fatalf("the confirmation credited %s (held %t), want no news: the agent read %s", stored.Carried, ok, tc.movedNews)
	}
}

func TestReviewARefusalsLaterResultMustNotForgetTheNextPromptsRecord(t *testing.T) {
	t.Parallel()
	for _, delayed := range []bool{false, true} {
		name := "control: the result read before the next prompt"
		if delayed {
			name = "the result read after the next prompt"
		}
		t.Run(name, func(t *testing.T) {
			tc := newsCarryingStarts()[0]
			answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
			h := newsHarness(t, answer)
			h.reach(StateReady)
			c := &shimmedConn{Conn: h.conn}
			h.conns.Register(testToken, c)
			h.conn.FailPrompt(outcomeRefusal(runtime.OutcomePromptRefused))
			h.must(tc.start)
			task := h.pending().ID
			oldResult := func() {
				c.agent(shimwire.PromptResult{ID: c.sendID(1), AgentInvoked: false, Error: &shimwire.PromptError{Message: "pre-turn failure"}})
				h.must(StreamPromptResult{Claim: testToken, DeliveryID: task, AgentInvoked: false, Error: "pre-turn failure",
					Outcome: runtime.OutcomeNoTurnRun, Generation: h.generation()})
			}
			if !delayed {
				oldResult()
			}
			h.conn.FailPrompt(nil)
			answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
			h.observe(runtime.Alive)
			if got := h.conn.Prompts(); len(got) != 2 || got[1].Message != tc.movedTask {
				t.Fatalf("prompts Oh My Pi took = %+v, want the second carrying the moved task", got)
			}
			if delayed {
				oldResult()
			}
			answer.task, answer.news = tc.start.Task, tc.start.News
			if delayed {
				h.observe(runtime.Alive)
			}
			c.agent(shimwire.AgentStart{})
			h.must(StreamTurnStart{Claim: testToken})
			stored, ok := h.store.delivery(testToken)
			if !ok || (len(stored.Carried) > 0 && !bytes.Equal(stored.Carried, []byte(tc.movedNews))) {
				t.Fatalf("the confirmation credited %s (held %t); the agent read %s", stored.Carried, ok, tc.movedNews)
			}
		})
	}
}

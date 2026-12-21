package supervise

import (
	"bytes"
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The news a turn's confirmation credits is the news every prompt of the task's id written to its
// process carried, and none where two of them carried different news (Machine.shimCopy): the shim
// answers a prompt of an id from the record of some prompt of that id (shimwire's Dedupe), and an
// answer of Oh My Pi names its prompt by the task's one id alone, so the daemon cannot tell which
// prompt's record the shim holds. These tests hold the daemon to that rule in the orderings that
// broke the rules before it: answers that end the shim's record read before, between and after
// the task's later prompts.

// A prompt Oh My Pi finished locally completes on its acknowledgement, and the shim drops its
// record of the id there and writes that prompt's result, with no turn run. The task's next send,
// which renders the moved news, reaches Oh My Pi as a real prompt. Two prompts of the id went to
// one process with different news, so the turn that runs is credited with no news, and the news
// is told again.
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
		// The stream reads a prompt_result that ran no turn as the prompt that ran none.
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: task, AgentInvoked: r.AgentInvoked,
			Outcome: runtime.OutcomeNoTurnRun, Generation: h.generation()})
	}
	h.advance(testRPC)
	c.setLocal(false)
	answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
	h.observe(runtime.Alive)
	h.wantPrompts(2) // the fake took it, so the shim forwarded it: its first record was dropped
	c.agent(shimwire.AgentStart{})
	h.must(StreamTurnStart{Claim: testToken})
	stored, ok := h.store.delivery(testToken)
	if !ok || len(stored.Carried) != 0 {
		t.Fatalf("two prompts of the id carried different news; the confirmation credited %s (held %t), want none", stored.Carried, ok)
	}
}

// A refusal the shim replays from its backlog ended the shim's record of the id, and names its
// prompt by that id alone. The send after the refusal renders the moved news. Whether or not the
// task was already sent again through the replaying connection, two prompts of the id went to one
// process with different news, so the turn that runs is credited with no news rather than with
// news the agent may never have read; the news is told again.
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

// A refusal the shim replays from its backlog does not prove that nothing reached the shim after
// it: when the shim cannot write the refusal it closes the connection, but its buffered reader can
// still hand it a prompt the daemon wrote to that connection, which starts a new record. Here the
// second send, carrying moved news, reaches Oh My Pi that way; the shim then reconnects and
// replays the first prompt's refusal before anything goes through the new connection. Two prompts
// of the id went to one process with different news, so the turn that runs is credited with no
// news rather than with a later rendering the shim answered from the second prompt's record.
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
	// Oh My Pi refuses the first prompt; the shim drops its record and keeps the refusal for the
	// next connection, and its reader still hands it the resend the daemon wrote meanwhile.
	c.agent(shimwire.Response{ID: "request-1", Command: shimwire.TypePrompt, Success: false, Error: "pre-turn failure"})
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

// gatedShimmedConn is a shimmedConn whose second send, once through the shim, waits for the test
// before its outcome reaches the machine.
type gatedShimmedConn struct {
	*shimmedConn
	entered chan string
	release chan struct{}
}

func (c *gatedShimmedConn) Prompt(ctx context.Context, id, text string) (string, error) {
	request, err := c.shimmedConn.Prompt(ctx, id, text)
	if c.daemonSends() == 2 {
		c.entered <- id
		select {
		case <-c.release:
		case <-ctx.Done():
			return request, ctx.Err()
		}
	}
	return request, err
}

// The answer of a prompt whose wait for its turn ran out can be read after the task was sent again.
// Here the first prompt finished locally, the shim dropped its record, and the second send, which
// renders moved news, reached Oh My Pi and started a new record before the machine read the first
// prompt's no-turn result. The second send's outcome is taken as moot and the task goes again,
// rendered anew, which the shim answers from the second send's record. Prompts of the id with
// different news went to one process, so the turn that runs is credited with no news rather than
// with news the agent never read.
func TestAnEarlierPromptsNoTurnResultReadAfterALaterSendCreditsNoNews(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	c := &gatedShimmedConn{shimmedConn: &shimmedConn{Conn: h.conn, local: true}, entered: make(chan string, 1),
		release: make(chan struct{})}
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
	// The first prompt's no-turn result, read only now.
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

// Oh My Pi answers a prompt that fails before it reaches the agent twice: an error response, and
// then the prompt's result. The shim drops its record of the id at the first and ignores the
// second, which names a request its new record does not hold. Where the daemon writes the task's
// next prompt, with moved news, between reading the two, the result must not take the next
// prompt's record for its own: the turn that runs is credited with no news or the news that
// prompt carried, never a later rendering the shim answered from that record. The control reads
// both answers before the next prompt.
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
				c.agent(shimwire.PromptResult{ID: "request-1", AgentInvoked: false, Error: &shimwire.PromptError{Message: "pre-turn failure"}})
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

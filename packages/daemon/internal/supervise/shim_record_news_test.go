package supervise

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestALocallyFinishedPromptThenAResendWithOtherNewsCreditsNoNews(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	h.must(tc.start)
	h.advance(testRPC)
	answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
	h.observe(runtime.Alive)
	h.must(StreamTurnStart{Claim: testToken})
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
			h.observe(runtime.Alive)
			if sent := replacement.Prompts(); len(sent) != tc.wantSends || sent[len(sent)-1].Message != start.movedTask {
				t.Fatalf("prompts through the replacement = %+v, want the rewritten task %d time(s)", sent, tc.wantSends)
			}
			h.must(StreamTurnStart{Claim: testToken})
		})
	}
}

func TestARefusalReplayedAfterAPromptTheOldConnectionStillCarriedCreditsNoNews(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	h.must(tc.start)
	h.advance(testRPC)
	answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
	h.observe(runtime.Alive)
	if got := h.conn.Prompts(); len(got) != 2 || got[1].Message != tc.movedTask {
		t.Fatalf("prompts Oh My Pi took = %+v, want the second carrying the moved task", got)
	}
	answer.task, answer.news = tc.start.Task, tc.start.News
	h.observe(runtime.Alive)
	h.must(StreamTurnStart{Claim: testToken})
}

type gatedShimmedConn struct {
	holds   int
	entered chan string
	release chan struct{}
}

func (c *gatedShimmedConn) Prompt(ctx context.Context, send runtime.Send, text string) error {
	err := c.shimmedConn.Prompt(ctx, send, text)
	return err
}

func TestAnEarlierPromptsNoTurnResultReadAfterALaterSendCreditsNoNews(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	c := &gatedShimmedConn{holds: 2,
		entered: make(chan string, 1), release: make(chan struct{})}
	h.conns.Register(testToken, c)
	h.must(tc.start)
	h.advance(testRPC)
	answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
	if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive,
		At: h.clock.Now()}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second send reaching the shim", c.entered)
	if got := h.conn.Prompts(); len(got) != 2 || got[1].Message != tc.movedTask {
		t.Fatalf("prompts Oh My Pi took = %+v, want the second carrying the moved task", got)
	}
	answer.task, answer.news = tc.start.Task, tc.start.News
	close(c.release)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := h.conn.Prompts(); len(got) != 2 {
		t.Fatalf("Oh My Pi took %d prompts, want 2: the shim answers the third send from the second's record", len(got))
	}
	h.must(StreamTurnStart{Claim: testToken})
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
			h.conn.FailPrompt(outcomeRefusal(runtime.OutcomePromptRefused))
			h.must(tc.start)
			oldResult := func() {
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
			h.must(StreamTurnStart{Claim: testToken})
		})
	}
}

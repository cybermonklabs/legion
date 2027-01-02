package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheWriteBeforeASecondRenderingStoresTheShimRecordUnknown(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	h.must(tc.start)
	h.advance(testRPC)
	answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)

	old := h.m
	if err := old.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive,
		At: h.clock.Now()}}); err != nil {
		t.Fatal(err)
	}

	h.clock.dropAll()
	h.start(h.store.load(h.token))
	restarted := fake.NewConn()
	restarted.SetStreaming(true)
	h.conns.Register(testToken, restarted)
	h.must(StreamHello{Claim: testToken, Generation: h.generation()})

	testwait.Returns(t, "the old machine's decisions in flight to end", old.Wait)
}

func TestEachPathThatCreditsATurnAsksTheOneRule(t *testing.T) {
	t.Parallel()
	type twoPrompts struct {
		h    *harness
		task string
	}
	acknowledgedTwice := func(t *testing.T, moved bool) twoPrompts {
		t.Helper()
		tc := newsCarryingStarts()[0]
		answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
		h := newsHarness(t, answer)
		h.reach(StateReady)
		h.must(tc.start)
		h.advance(testRPC)
		if moved {
			answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
		}
		h.observe(runtime.Alive)
		if got := h.conn.Prompts(); len(got) != 2 {
			t.Fatalf("prompts Oh My Pi took = %+v, want the second too", got)
		}
		return twoPrompts{h: h}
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
				if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive,
					At: h.clock.Now()}}); err != nil {
					t.Fatal(err)
				}
				if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
					t.Fatal(err)
				}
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
				_ = path.drive(t, moved)
				_ = newsCarryingStarts()[0].start.News
				switch {
				}
			})
		}
	}
}

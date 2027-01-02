package supervise

import (
	"bytes"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const queuedNews = `{"task":"Review the change. Issue: LEGION-209. Phase: reviewing.",` +
	`"items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":5},` +
	`{"issue":"LEGION-209","audience":"holder","step":"criteria","artifact":"artifact-criteria","from":1,"to":2}],` +
	`"openings":[{"issue":"LEGION-209","audience":"holder"}]}`

const queuedTask = "Review the change. Issue: LEGION-209. Phase: reviewing.\n\n" +
	"The design gate of LEGION-208 opened: a person approved version 5 of its spec document (artifact-spec)."

type designNewsAnswer struct {
	task string
	news []byte
}

func newsHarness(t *testing.T, answer *designNewsAnswer) *harness {
	t.Helper()
	h := newBareHarness(t)
	c := queuedClaim()
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func TestATaskCarryingNewsIsSentAsTheRecordReadsAtItsSend(t *testing.T) {
	t.Parallel()
	closed := "Review the change. Issue: LEGION-209. Phase: reviewing.\n\n" +
		"The design gate of LEGION-208 closed: version 6 of its spec document (artifact-spec) is with its reviewer."
	answer := &designNewsAnswer{task: closed, news: []byte(queuedNews)}
	h := newsHarness(t, answer)
	h.reach(StateReady)

	h.must(newsStart("outbox:41", 41))

	if len(answer.asked) != 1 || !bytes.Equal(answer.asked[0].News, []byte(queuedNews)) || answer.asked[0].Task != queuedTask {
		t.Fatalf("DesignNews was asked about %+v, want once, about the task as the start queued it", answer.asked)
	}
}

func TestAnItemThatStopsStandingIsGoneFromTheDeliveryItsConfirmationWrites(t *testing.T) {
	t.Parallel()
	narrowed := `{"task":"Review the change. Issue: LEGION-209. Phase: reviewing.",` +
		`"items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":5}]}`
	text := "Review the change. Issue: LEGION-209. Phase: reviewing.\n\nThe approved design of LEGION-208 changed for LEGION-209."
	answer := &designNewsAnswer{task: text, news: []byte(narrowed)}
	h := newsHarness(t, answer)
	h.reach(StateReady)

	h.must(newsStart("outbox:41", 41))

	h.must(StreamTurnStart{Claim: testToken})

}

func TestANewsOnlyTaskLeftWithNothingToSayIsRetiredUnsent(t *testing.T) {
	t.Parallel()
	answer := &designNewsAnswer{}
	h := newsHarness(t, answer)
	h.reach(StateReady)

	h.must(newsStart("outbox:42", 42))

	if len(answer.asked) != 1 {
		t.Fatalf("DesignNews was asked %d times, want once, at the send", len(answer.asked))
	}
	h.wantState(StateReady)
}

func TestANewsOnlyTaskARestartRetiresAnswersTheQuestionTheRestartLeft(t *testing.T) {
	t.Parallel()
	restored := queuedClaim()
	restored.State, restored.Generation = StateReady, 3
	restored.Session, restored.SessionFile = session, sessionFile
	restored.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "4242:77",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	h := newBareHarness(t)
	if _, err := h.store.PutClaim(h.ctx, restored); err != nil {
		t.Fatal(err)
	}
	h.conns.Register(testToken, h.conn)
	h.conn.SetStreaming(true)
	h.start(restored)

	h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})

	h.wantState(StateWorking)
}

func restoredUnsentNews(t *testing.T, answer *designNewsAnswer, prompted bool) *harness {
	t.Helper()
	restored := queuedClaim()
	restored.State, restored.Generation = StateReady, 3
	restored.Session, restored.SessionFile = session, sessionFile
	restored.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "4242:77",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	h := newBareHarness(t)
	if _, err := h.store.PutClaim(h.ctx, restored); err != nil {
		t.Fatal(err)
	}
	h.conns.Register(testToken, h.conn)
	h.conn.SetStreaming(true)
	h.conn.FailPrompt(busyRefusal())
	h.start(restored)
	return h
}

func TestARestartNeverConfirmsANewsTaskNoPromptCarriedByATurnOfTheAgentsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		first    Event
		refused  int
		prompted bool
	}{
		{name: "the ready's send finds the agent in a turn of its own",
			first: RequestReady{Claim: testToken, Generation: 3, Session: session}, refused: 1},
		{name: "a turn of the agent's own starts before anything is sent",
			first: StreamTurnStart{Claim: testToken}},
		{name: "the ready's send finds the agent in a turn of its own, after a send the agent refused",
			first: RequestReady{Claim: testToken, Generation: 3, Session: session}, refused: 1, prompted: true},
		{name: "a turn of the agent's own starts after a send the agent refused",
			first: StreamTurnStart{Claim: testToken}, prompted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := &designNewsAnswer{task: queuedTask, news: []byte(queuedNews)}
			h := restoredUnsentNews(t, answer, tc.prompted)

			h.must(tc.first)

			h.wantState(StateWorking)

			h.conn.FailPrompt(nil)
			h.conn.SetStreaming(false)
			h.must(StreamTurnEnd{Claim: testToken})

			h.must(StreamTurnStart{Claim: testToken})
		})
	}
}

func TestATaskCarryingNewsQueuedInATurnWaitsForTheTurnsEnd(t *testing.T) {
	t.Parallel()
	rendered := "Review the change. Issue: LEGION-209. Phase: reviewing.\n\nrendered at the send"
	answer := &designNewsAnswer{task: rendered, news: []byte(queuedNews)}
	h := newsHarness(t, answer)
	h.reach(StateWorking)

	h.must(newsStart("outbox:43", 43))

	if len(answer.asked) != 0 {
		t.Fatalf("DesignNews was asked about %+v while the claim worked a turn, want nothing asked before a send", answer.asked)
	}

	h.must(StreamTurnEnd{Claim: testToken})

	if len(answer.asked) != 1 {
		t.Fatalf("DesignNews was asked %d times after the turn ended, want once, at the send", len(answer.asked))
	}
}

func TestATaskCarryingNoNewsIsNeverPutToDesignNews(t *testing.T) {
	t.Parallel()
	answer := &designNewsAnswer{task: "never this"}
	h := newsHarness(t, answer)
	h.reach(StateReady)

	if len(answer.asked) != 0 {
		t.Fatalf("DesignNews was asked about %+v, want a task carrying no news never put to it", answer.asked)
	}
}

const newsOnlyNews = `{"task":"",` +
	`"items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":5},` +
	`{"issue":"LEGION-209","audience":"holder","step":"criteria","artifact":"artifact-criteria","from":1,"to":2}]}`

type newsCarryingStart struct {
	name      string
	movedTask string
	movedNews string
}

func newsCarryingStarts() []newsCarryingStart {
	return []newsCarryingStart{
		{
			name:      "a phase start carrying news",
			start:     newsStart("outbox:46", 46),
			movedTask: "Review the change. Issue: LEGION-209. Phase: reviewing.\n\nThe approved spec of LEGION-208 changed for LEGION-209.",
			movedNews: `{"task":"Review the change. Issue: LEGION-209. Phase: reviewing.",` +
				`"items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":5}]}`,
		},
		{
			name:      "a news-only start",
			movedTask: "The approved spec of LEGION-208 changed for LEGION-209.",
			movedNews: `{"task":"",` +
				`"items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":5}]}`,
		},
	}
}

func TestATaskCarryingNewsABusyAnswerHoldsIsSentOnceMoreAtTheTurnsEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range newsCarryingStarts() {
		t.Run(tc.name, func(t *testing.T) {
			answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
			h := newsHarness(t, answer)
			h.reach(StateReady)
			h.conn.SetStreaming(true)
			h.conn.FailPrompt(busyRefusal())

			h.must(tc.start)
			h.wantState(StateWorking)

			h.observe(runtime.Alive)
			h.must(StreamHello{Claim: testToken, Generation: h.generation()})
			h.observe(runtime.Alive)
			if len(answer.asked) != 1 {
				t.Fatalf("DesignNews was asked %d times by the end of the turn the busy answer recorded, want once, at the one send", len(answer.asked))
			}

			answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
			h.conn.FailPrompt(nil)
			h.conn.SetStreaming(false)
			h.must(StreamTurnEnd{Claim: testToken})

			if len(answer.asked) != 2 {
				t.Fatalf("DesignNews was asked %d times, want twice: once at each send", len(answer.asked))
			}
			h.must(StreamTurnStart{Claim: testToken})
		})
	}
}

func TestATaskCarryingNewsIsConfirmedByTheLateTurnOfItsFirstPrompt(t *testing.T) {
	t.Parallel()
	for _, tc := range newsCarryingStarts() {
		t.Run(tc.name, func(t *testing.T) {
			answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
			h := newsHarness(t, answer)
			h.reach(StateReady)

			h.must(tc.start)
			h.advance(testRPC)
			h.conn.SetStreaming(true)
			h.observe(runtime.Alive)
			if len(answer.asked) != 2 {
				t.Fatalf("DesignNews was asked %d times, want twice: once at each send", len(answer.asked))
			}
			h.wantState(StateWorking)

			h.must(StreamTurnStart{Claim: testToken})

			h.must(StreamTurnEnd{Claim: testToken})
			if len(answer.asked) != 2 {
				t.Fatalf("DesignNews was asked %d times, want only at the two sends", len(answer.asked))
			}
		})
	}
}

func TestARestartAfterAReRenderCreditsNoNews(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	h.must(tc.start)
	h.advance(testRPC)
	answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
	h.observe(runtime.Alive)

	h.restart()
	h.must(StreamHello{Claim: testToken, Generation: h.generation()})
	h.must(StreamTurnStart{Claim: testToken})
}

func TestARestartCreditsTheNewsOfATaskNoPromptCarriedBefore(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.must(tc.start)

	h.restart()
	h.must(StreamTurnEnd{Claim: testToken})
	h.must(StreamTurnStart{Claim: testToken})
}

func TestATaskCarryingNewsTakesTheRelaunchDeliverysPlace(t *testing.T) {
	t.Parallel()
	relaunched := func(t *testing.T, answer *designNewsAnswer) *harness {
		t.Helper()
		h := newsHarness(t, answer)
		h.reach(StateIdle)
		h.observe(runtime.Gone)
		h.conn.FailPrompt(busyRefusal())
		h.relaunched()
		h.conn.FailPrompt(nil)
		return h
	}

	t.Run("its news still stands", func(t *testing.T) {
		answer := &designNewsAnswer{task: queuedTask, news: []byte(queuedNews)}
		h := relaunched(t, answer)

		h.must(newsStart("outbox:47", 47))
		h.must(StreamTurnEnd{Claim: testToken})

		if len(answer.asked) != 1 {
			t.Fatalf("DesignNews was asked %d times, want once, at the one send", len(answer.asked))
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.wantEndedTold(true, "outbox:47", "once the turn of the task carrying news began")
	})

	t.Run("a news-only task with nothing left to say", func(t *testing.T) {
		answer := &designNewsAnswer{}
		h := relaunched(t, answer)
		start := newsCarryingStarts()[1].start
		start.ID, start.Row = "outbox:48", 48

		h.must(start)
		h.must(StreamTurnEnd{Claim: testToken})

		_ = h.claim().EndedWork
		h.wantEndedTold(false, "", "before the relaunch delivery's turn")
	})
}

func TestATurnTakenForANewerTaskWhileAnOlderTasksSendIsOutRaisesNoneOfThatSendsNews(t *testing.T) {
	t.Parallel()
	answer := &designNewsAnswer{task: queuedTask, news: []byte(queuedNews)}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	if err := h.m.Handle(h.ctx, newsStart("outbox:41", 41)); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
		t.Fatal(err)
	}

	if err := h.m.Handle(h.ctx, newsStart("outbox:42", 42)); err != nil {
		t.Fatalf("the newer task: %v", err)
	}
	if err := h.m.Handle(h.ctx, StreamTurnEnd{Claim: testToken}); err != nil {
		t.Fatalf("the older task's turn ends: %v", err)
	}
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
		t.Fatalf("a turn starts with the older task's send still out: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
}

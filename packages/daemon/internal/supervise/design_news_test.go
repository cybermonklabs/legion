package supervise

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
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
	task  string
	news  []byte
	asked []Delivery
}

func (a *designNewsAnswer) answer(_ context.Context, _ Claim, d Delivery) (string, []byte, error) {
	a.asked = append(a.asked, d)
	return a.task, a.news, nil
}

func newsHarness(t *testing.T, answer *designNewsAnswer) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.deps.DesignNews = answer.answer
	c := queuedClaim()
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func newsStart(id string, row int64) RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: queuedTask, ID: id, Row: row, Phase: phase.Reviewing, Generation: 7,
		News: []byte(queuedNews)}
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
	if sent := h.wantPrompts(1)[0]; sent.DeliveryID != "outbox:41" || sent.Message != closed {
		t.Fatalf("prompt = %+v, want outbox:41 carrying the text DesignNews rendered at the send, %q", sent, closed)
	}
	stored, ok := h.store.delivery(testToken)
	if !ok || stored.ID != "outbox:41" || stored.Task != closed || !bytes.Equal(stored.News, []byte(queuedNews)) {
		t.Fatalf("stored delivery = %+v (held %t), want outbox:41 holding the text it was sent with", stored, ok)
	}
	if log := h.store.deliveryLog(); len(log) < 2 || !slices.Equal(log[:2], []string{"put outbox:41", "put outbox:41"}) {
		t.Fatalf("delivery writes = %v, want the queue's write, then the rendered task's under the same id", log)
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

	if sent := h.wantPrompts(1)[0]; sent.Message != text {
		t.Fatalf("prompt = %+v, want the text with the dropped item gone, %q", sent, text)
	}
	if p := h.pending(); !bytes.Equal(p.News, []byte(narrowed)) || p.Task != text {
		t.Fatalf("pending delivery = %+v, want it to carry only the item that still stands", p)
	}

	h.must(StreamTurnStart{Claim: testToken})

	stored, ok := h.store.delivery(testToken)
	if !ok || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.News, []byte(narrowed)) {
		t.Fatalf("stored delivery after the turn started = %+v (held %t), want it confirmed carrying only %s", stored, ok, narrowed)
	}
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
	h.wantPrompts(0)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending delivery = %+v, want the news-only task retired", p)
	}
	if log := h.store.deliveryLog(); len(log) == 0 || log[len(log)-1] != "retire outbox:42" {
		t.Fatalf("delivery writes = %v, want the retirement of outbox:42 last", log)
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
	restored.Pending = &Delivery{ID: "outbox:45", Task: queuedTask, Phase: phase.Reviewing, Generation: 7, QueuedAt: epoch,
		Prompted: true, News: []byte(queuedNews)}
	answer := &designNewsAnswer{}
	h := newBareHarness(t)
	h.deps.DesignNews = answer.answer
	if _, err := h.store.PutClaim(h.ctx, restored); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.conns.Register(testToken, h.conn)
	h.conn.SetStreaming(true)
	h.start(restored)

	h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})

	h.wantPrompts(0)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending delivery = %+v, want the news-only task retired", p)
	}
	if log := h.store.deliveryLog(); len(log) == 0 || log[len(log)-1] != "retire outbox:45" {
		t.Fatalf("delivery writes = %v, want the unconfirmed retirement of outbox:45 last", log)
	}
	h.wantState(StateWorking)
}

func restoredUnsentNews(t *testing.T, answer *designNewsAnswer, prompted bool) *harness {
	t.Helper()
	restored := queuedClaim()
	restored.State, restored.Generation = StateReady, 3
	restored.Session, restored.SessionFile = session, sessionFile
	restored.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "4242:77",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	restored.Pending = &Delivery{ID: "outbox:46", Task: queuedTask, Phase: phase.Reviewing, Generation: 7, QueuedAt: epoch,
		News: []byte(queuedNews), Prompted: prompted}
	h := newBareHarness(t)
	h.deps.DesignNews = answer.answer
	if _, err := h.store.PutClaim(h.ctx, restored); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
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

			if stored, ok := h.store.delivery(testToken); !ok || !stored.ConfirmedAt.IsZero() {
				t.Fatalf("stored delivery after %s = %+v (held %t), want outbox:46 unconfirmed: no prompt carried its news", tc.name, stored, ok)
			}
			h.wantPrompts(tc.refused)
			h.wantState(StateWorking)

			h.conn.FailPrompt(nil)
			h.conn.SetStreaming(false)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})

			sent := h.wantPrompts(tc.refused + 1)[tc.refused]
			if sent.DeliveryID != h.pending().ID || sent.Message != queuedTask {
				t.Fatalf("the send at the end of the agent's own turn = %+v, want the news task %q under its pending id", sent, queuedTask)
			}
			h.must(StreamTurnStart{Claim: testToken})
			if stored, ok := h.store.delivery(testToken); !ok || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.News, []byte(queuedNews)) {
				t.Fatalf("stored delivery after the turn its send started = %+v (held %t), want it confirmed carrying its news", stored, ok)
			}
		})
	}
}

func TestATaskCarryingNewsQueuedInATurnWaitsForTheTurnsEnd(t *testing.T) {
	t.Parallel()
	rendered := "Review the change. Issue: LEGION-209. Phase: reviewing.\n\nrendered at the send"
	answer := &designNewsAnswer{task: rendered, news: []byte(queuedNews)}
	h := newsHarness(t, answer)
	h.reach(StateWorking)
	before := len(h.prompts())

	h.must(newsStart("outbox:43", 43))

	if len(answer.asked) != 0 {
		t.Fatalf("DesignNews was asked about %+v while the claim worked a turn, want nothing asked before a send", answer.asked)
	}
	h.wantPrompts(before)
	if p := h.pending(); p.ID != "outbox:43" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending delivery = %+v, want outbox:43 waiting unsent", p)
	}

	h.must(StreamTurnEnd{Claim: testToken})

	if len(answer.asked) != 1 {
		t.Fatalf("DesignNews was asked %d times after the turn ended, want once, at the send", len(answer.asked))
	}
	if sent := h.wantPrompts(before + 1)[before]; sent.DeliveryID != "outbox:43" || sent.Message != rendered {
		t.Fatalf("prompt = %+v, want outbox:43 carrying the text rendered at the turn's end", sent)
	}
}

func TestATaskCarryingNoNewsIsNeverPutToDesignNews(t *testing.T) {
	t.Parallel()
	answer := &designNewsAnswer{task: "never this"}
	h := newsHarness(t, answer)
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:44", Row: 44, Phase: phase.Implementing, Generation: 7})

	if len(answer.asked) != 0 {
		t.Fatalf("DesignNews was asked about %+v, want a task carrying no news never put to it", answer.asked)
	}
	if sent := h.wantPrompts(1)[0]; sent.Message != "implement the plan" {
		t.Fatalf("prompt = %+v, want the task as it was queued", sent)
	}
}

const newsOnlyNews = `{"task":"",` +
	`"items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":5},` +
	`{"issue":"LEGION-209","audience":"holder","step":"criteria","artifact":"artifact-criteria","from":1,"to":2}]}`

type newsCarryingStart struct {
	name      string
	start     RequestDeliver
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
			name: "a news-only start",
			start: RequestDeliver{Claim: testToken, Task: "The approved design of LEGION-208 changed for LEGION-209.", ID: "outbox:46", Row: 46,
				Phase: phase.Reviewing, Generation: 7, News: []byte(newsOnlyNews), NewsOnly: true},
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
			h.wantPrompts(1)
			h.wantState(StateWorking)

			h.observe(runtime.Alive)
			h.must(StreamHello{Claim: testToken, Generation: h.generation()})
			h.observe(runtime.Alive)
			h.wantPrompts(1)
			if len(answer.asked) != 1 {
				t.Fatalf("DesignNews was asked %d times by the end of the turn the busy answer recorded, want once, at the one send", len(answer.asked))
			}

			answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
			h.conn.FailPrompt(nil)
			h.conn.SetStreaming(false)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})

			sent := h.wantPrompts(2)
			if sent[1].Message != tc.movedTask || sent[1].DeliveryID != h.pending().ID {
				t.Fatalf("the send at the turn's end = %+v, want the task as the record reads now, %q, under its pending id %s", sent[1], tc.movedTask, h.pending().ID)
			}
			if len(answer.asked) != 2 {
				t.Fatalf("DesignNews was asked %d times, want twice: once at each send", len(answer.asked))
			}
			h.must(StreamTurnStart{Claim: testToken})
			stored, ok := h.store.delivery(testToken)
			if !ok || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.News, []byte(tc.movedNews)) {
				t.Fatalf("stored delivery after the turn started = %+v (held %t), want it confirmed carrying only %s", stored, ok, tc.movedNews)
			}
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
			first := h.wantPrompts(1)[0].DeliveryID
			h.advance(testRPC)
			h.conn.SetStreaming(true)
			h.observe(runtime.Alive)
			h.wantPrompts(2)
			if len(answer.asked) != 2 {
				t.Fatalf("DesignNews was asked %d times, want twice: once at each send", len(answer.asked))
			}
			h.wantState(StateWorking)
			task := h.pending().ID

			h.must(StreamTurnStart{Claim: testToken})
			stored, ok := h.store.delivery(testToken)
			if !ok || stored.ID != task || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.News, tc.start.News) {
				t.Fatalf("stored delivery after the late start = %+v (held %t), want %s confirmed carrying %s", stored, ok, task, tc.start.News)
			}

			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: true})
			if c := h.claim(); c.Pending != nil {
				t.Fatalf("pending after the first prompt's result = %+v, want the task retired", c.Pending)
			}
			h.wantPrompts(2)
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
	h.wantPrompts(1)
	h.advance(testRPC)
	answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
	h.observe(runtime.Alive)
	h.wantPrompts(2)
	if stored, ok := h.store.delivery(testToken); !ok || stored.ShimRecord.Generation != h.generation() ||
		stored.ShimRecord.Known || len(stored.ShimRecord.News) != 0 {
		t.Fatalf("stored delivery after the send of the moved news = %+v (held %t), want it to record generation %d's prompts as carrying different news", stored, ok, h.generation())
	}

	h.restart()
	h.must(StreamHello{Claim: testToken, Generation: h.generation()})
	h.wantPrompts(3)
	h.must(StreamTurnStart{Claim: testToken})
	stored, ok := h.store.delivery(testToken)
	if !ok || stored.ConfirmedAt.IsZero() || len(stored.Carried) != 0 {
		t.Fatalf("stored delivery after the restart's turn started = %+v (held %t), want it confirmed crediting no news", stored, ok)
	}
}

func TestARestartCreditsTheNewsOfATaskNoPromptCarriedBefore(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.must(tc.start)
	h.wantPrompts(0)
	if stored, ok := h.store.delivery(testToken); !ok || stored.ShimRecord.Generation != 0 {
		t.Fatalf("stored delivery queued behind the agent's own turn = %+v (held %t), want it recording no shim record", stored, ok)
	}

	h.restart()
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.wantPrompts(1)
	h.must(StreamTurnStart{Claim: testToken})
	stored, ok := h.store.delivery(testToken)
	if !ok || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.Carried, tc.start.News) {
		t.Fatalf("stored delivery after its first prompt's turn started = %+v (held %t), want it confirmed crediting %s", stored, ok, tc.start.News)
	}
}

func TestTheRetryAfterAProviderErrorCreditsTheNewsItsOwnPromptCarried(t *testing.T) {
	t.Parallel()
	for _, tc := range newsCarryingStarts() {
		t.Run(tc.name, func(t *testing.T) {
			answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
			h := newsHarness(t, answer)
			h.reach(StateReady)
			h.must(tc.start)
			h.wantPrompts(1)
			h.must(StreamTurnStart{Claim: testToken})
			h.errorTurn(StreamPromptResult{Error: "overloaded_error", HTTPStatus: 529})
			if p := h.pending(); !p.ConfirmedAt.IsZero() || !h.armed(TimerPromptRetry) {
				t.Fatalf("the task after the provider error = %+v (retry armed %t), want its confirmation taken back and the retry armed: the case's premise",
					p, h.armed(TimerPromptRetry))
			}

			answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
			if err := h.fireNow(TimerPromptRetry); err != nil {
				t.Fatal(err)
			}
			if sent := h.wantPrompts(2)[1]; sent.DeliveryID != tc.start.ID || !strings.HasSuffix(sent.Message, tc.movedTask) {
				t.Fatalf("the retry sent %+v, want %s carrying the news as the record reads now, %q", sent, tc.start.ID, tc.movedTask)
			}
			h.must(StreamTurnStart{Claim: testToken})
			stored, ok := h.store.delivery(testToken)
			if !ok || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.Carried, []byte(tc.movedNews)) {
				t.Fatalf("the retried task after its turn started = %+v (held %t), want it confirmed crediting the news its own prompt carried, %s",
					stored, ok, tc.movedNews)
			}
		})
	}
}

func TestTheRetryAfterAProviderErrorCreditsNoNewsWhileAnotherSendOfItsTaskMayRun(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprintf("the result names its send: %t", named), func(t *testing.T) {
			tc := newsCarryingStarts()[0]
			answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
			h := newsHarness(t, answer)
			h.reach(StateReady)
			h.must(tc.start)
			first := h.wantPrompts(1)[0].SendID
			h.advance(testRPC)
			h.conn.SetStreaming(true)
			answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
			h.observe(runtime.Alive)
			h.wantPrompts(2)
			h.must(StreamTurnStart{Claim: testToken})
			failed := StreamPromptResult{Error: "overloaded_error", HTTPStatus: 529}
			if named {
				failed.SendID = first
			}
			h.errorTurn(failed)
			if !h.armed(TimerPromptRetry) {
				t.Fatal("no retry is armed after the provider error: the case's premise")
			}

			answer.task, answer.news = queuedTask, []byte(queuedNews)
			if err := h.fireNow(TimerPromptRetry); err != nil {
				t.Fatal(err)
			}
			h.wantPrompts(3)
			h.must(StreamTurnStart{Claim: testToken})
			stored, ok := h.store.delivery(testToken)
			if !ok || stored.ConfirmedAt.IsZero() || len(stored.Carried) != 0 {
				t.Fatalf("the retried task after its turn started = %+v (held %t), want it confirmed crediting no news: the turn may run the second send", stored, ok)
			}
		})
	}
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
		if p := h.pending(); !relaunchTask(p.ID) || len(h.outstanding()) != 0 {
			t.Fatalf("the relaunched claim holds %+v with %v outstanding, want the relaunch's delivery and no prompt of it waiting", p, h.outstanding())
		}
		return h
	}

	t.Run("its news still stands", func(t *testing.T) {
		answer := &designNewsAnswer{task: queuedTask, news: []byte(queuedNews)}
		h := relaunched(t, answer)

		h.must(newsStart("outbox:47", 47))
		if p := h.pending(); p.ID != "outbox:47" {
			t.Fatalf("the claim holds %+v after the task carrying news, want it in the relaunch delivery's place", p)
		}
		h.mustQuiet(StreamTurnEnd{Claim: testToken})

		sent := h.prompts()[len(h.prompts())-1]
		if want := relaunchSentence(h.claim().EndedWork, true) + "\n\n" + queuedTask; sent.DeliveryID != "outbox:47" || sent.Message != want {
			t.Fatalf("the task carrying news was sent as %+v, want %q under outbox:47", sent, want)
		}
		if len(answer.asked) != 1 {
			t.Fatalf("DesignNews was asked %d times, want once, at the one send", len(answer.asked))
		}
		h.must(StreamTurnStart{Claim: testToken})
		if stored, ok := h.store.delivery(testToken); !ok || stored.ID != "outbox:47" || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.News, []byte(queuedNews)) {
			t.Fatalf("stored delivery after the turn started = %+v (held %t), want outbox:47 confirmed carrying its news", stored, ok)
		}
		h.wantEndedTold(true, "outbox:47", "once the turn of the task carrying news began")
	})

	t.Run("a news-only task with nothing left to say", func(t *testing.T) {
		answer := &designNewsAnswer{}
		h := relaunched(t, answer)
		start := newsCarryingStarts()[1].start
		start.ID, start.Row = "outbox:48", 48

		h.must(start)
		before := len(h.prompts())
		h.mustQuiet(StreamTurnEnd{Claim: testToken})

		ended := h.claim().EndedWork
		sent := h.wantPrompts(before + 1)[before]
		if !relaunchTask(sent.DeliveryID) || sent.Message != RelaunchSentence(ended) {
			t.Fatalf("the send after the news-only task was retired = %+v, want the relaunch's record alone, %q", sent, RelaunchSentence(ended))
		}
		if p := h.pending(); p.ID != sent.DeliveryID {
			t.Fatalf("the claim holds %+v, want the daemon's own delivery %s it was sent", p, sent.DeliveryID)
		}
		if log := h.store.deliveryLog(); !slices.Contains(log, "retire outbox:48") {
			t.Fatalf("delivery writes = %v, want the news-only task retired unsent", log)
		}
		h.wantEndedTold(false, "", "before the relaunch delivery's turn")
	})
}

func TestATurnTakenForANewerTaskWhileAnOlderTasksSendIsOutRaisesNoneOfThatSendsNews(t *testing.T) {
	t.Parallel()
	answer := &designNewsAnswer{task: queuedTask, news: []byte(queuedNews)}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, newsStart("outbox:41", 41)); err != nil {
		t.Fatal(err)
	}
	older := waitFor(t, "the older task's send", gated.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
		t.Fatal(err)
	}
	if p := h.pending(); p.ID != older || p.ConfirmedAt.IsZero() || !bytes.Equal(p.Carried, []byte(queuedNews)) {
		t.Fatalf("pending after a turn started with its send in flight = %+v, want %s confirmed with the news its send carries", p, older)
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
	stored, ok := h.store.delivery(testToken)
	if !ok || stored.ID != "outbox:42" || stored.ConfirmedAt.IsZero() {
		t.Fatalf("stored delivery after the second start = %+v (held %t), want outbox:42 taken by that turn", stored, ok)
	}
	if len(stored.Carried) != 0 {
		t.Fatalf("outbox:42's confirmation records the copy %s, want none: the send in flight carried %s's news, under its id", stored.Carried, older)
	}
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
}

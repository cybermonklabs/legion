package supervise

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// queuedNews is what a reviewer's phase start carries of news of the approved design, as the start
// read it from the record (record.DeliveryNews, encoded JSON): the start's own text, two items, and
// the gate's opening. The machine carries it as the bytes the start wrote (Delivery.News).
const queuedNews = `{"task":"Review the change. Issue: LEGION-209. Phase: reviewing.",` +
	`"items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":5},` +
	`{"issue":"LEGION-209","audience":"holder","step":"criteria","artifact":"artifact-criteria","from":1,"to":2}],` +
	`"openings":[{"issue":"LEGION-209","audience":"holder"}]}`

// queuedTask is the text the start queued with it, rendered when the start ran.
const queuedTask = "Review the change. Issue: LEGION-209. Phase: reviewing.\n\n" +
	"The design gate of LEGION-208 opened: a person approved version 5 of its spec document (artifact-spec)."

// designNewsAnswer is a Deps.DesignNews that answers task and news, and records each delivery it
// was asked about, in order.
type designNewsAnswer struct {
	task  string
	news  []byte
	asked []Delivery
}

func (a *designNewsAnswer) answer(_ context.Context, _ Claim, d Delivery) (string, []byte, error) {
	a.asked = append(a.asked, d)
	return a.task, a.news, nil
}

// newsHarness is a machine over the queued implementer claim whose Deps.DesignNews is answer.
func newsHarness(t *testing.T, answer *designNewsAnswer) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.deps.DesignNews = answer.answer
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

// newsStart is the reviewer's phase start carrying queuedNews, from outbox row id.
func newsStart(id string, row int64) RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: queuedTask, ID: id, Row: row, Phase: phase.Reviewing, Generation: 7,
		News: []byte(queuedNews)}
}

// A task that carries news of the approved design is sent as the record reads at its send, not as
// it read when the start was queued: the gate it names can have closed since, and the message must
// say so. The machine asks Deps.DesignNews about the delivery it is about to send, writes the
// answer to the store under the same id before the publish, and publishes that text, so a restart
// reads the task this send carried and the take of it raises what it named.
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
		t.Fatalf("published %+v, want outbox:41 carrying the text DesignNews rendered at the send, %q", sent, closed)
	}
	stored, ok := h.store.delivery(testToken)
	if !ok || stored.ID != "outbox:41" || stored.Task != closed || !bytes.Equal(stored.News, []byte(queuedNews)) {
		t.Fatalf("stored delivery = %+v (held %t), want outbox:41 holding the text it was sent with", stored, ok)
	}
	if log := h.store.deliveryLog(); len(log) < 2 || !slices.Equal(log[:2], []string{"put outbox:41", "put outbox:41"}) {
		t.Fatalf("delivery writes = %v, want the queue's write, then the rendered task's under the same id", log)
	}
}

// An item DesignNews drops — a later approval replaced it, or another delivery's confirmation told
// it — goes from the delivery as well as from the text. The agent's take of the delivery is what
// raises each item its message carried as taken (Delivery.Carried), so a dropped item left on it
// would be recorded as told by a message that never named it.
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
		t.Fatalf("published %+v, want the text with the dropped item gone, %q", sent, text)
	}
	if p := h.pending(); !bytes.Equal(p.News, []byte(narrowed)) || p.Task != text {
		t.Fatalf("pending delivery = %+v, want it to carry only the item that still stands", p)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.take()

	stored, ok := h.store.delivery(testToken)
	if !ok || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.News, []byte(narrowed)) || !bytes.Equal(stored.Carried, []byte(narrowed)) {
		t.Fatalf("stored delivery after the take = %+v (held %t), want it confirmed carrying and crediting only %s", stored, ok, narrowed)
	}
}

// A task queued for its news alone that has nothing left to say at its send — every item it
// carried stopped standing, and no opening is owed while the gate stands open — is retired rather
// than sent: a message saying nothing costs a model turn, and its take would raise nothing.
// The claim stays as it was, ready for the next task.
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

// A daemon restarted over a ready claim holding a task an earlier daemon marked put to its agent,
// whose news has nothing left to say, retires it at its first send rather than publishing it:
// nothing confirms the retired task, so no told version rises for news the record no longer owes.
func TestATaskWithNothingLeftToSayARestartHoldsIsRetiredUnsent(t *testing.T) {
	t.Parallel()
	restored := queuedClaim()
	restored.State, restored.Generation = StateReady, 3
	restored.Session, restored.SessionFile = session, sessionFile
	restored.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "4242:77",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	newsOnly := newsCarryingStarts()[1].start
	restored.Pending = &Delivery{ID: "outbox:45", Task: newsOnly.Task, Phase: phase.Reviewing, Generation: 7, QueuedAt: epoch,
		Prompted: true, NewsOnly: true, News: newsOnly.News}
	answer := &designNewsAnswer{}
	h := newBareHarness(t)
	restored.PluginContract = h.deps.PluginContract
	h.deps.DesignNews = answer.answer
	if err := h.store.PutClaim(h.ctx, restored); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.conns.Register(testToken, h.conn)
	h.start(restored)

	h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})

	h.wantPrompts(0)
	if len(answer.asked) != 1 {
		t.Fatalf("DesignNews was asked %d times, want once so it can retire the empty task", len(answer.asked))
	}
	if confirmed, ok := h.store.lastConfirmed(testToken); ok {
		t.Fatalf("the empty news task got a confirmation: %+v", confirmed)
	}
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending delivery = %+v, want the news-only task retired", p)
	}
	if log := h.store.deliveryLog(); len(log) == 0 || log[len(log)-1] != "retire outbox:45" {
		t.Fatalf("delivery writes = %v, want the unconfirmed retirement of outbox:45 last", log)
	}
}

// restoredUnsentNews is a daemon restarted over a ready claim that holds a task carrying news of
// the approved design that no publication carried (Delivery.EventID and Delivery.Carried empty): a
// task that has never had a send attempt, or one whose publish failed. The connection is registered.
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
	restored.PluginContract = h.deps.PluginContract
	h.deps.DesignNews = answer.answer
	if err := h.store.PutClaim(h.ctx, restored); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.conns.Register(testToken, h.conn)
	h.start(restored)
	return h
}

// After a restart, a task carrying news that no publication carried is never confirmed by a turn
// the agent started by itself: its confirmation records the news as taken, and only the agent's
// take of a message that carried the news says the agent read it. A turn of the agent's own takes
// nothing, wherever it comes: after the ready's send published the task, or before anything was
// sent, in which case the turn's end publishes it. That holds for a task an earlier daemon's send
// marked Prompted before its adoption or identity mint failed, which sent nothing. The task stays
// unconfirmed through that turn, and the agent's take of its card confirms it, crediting the news
// the message carried.
func TestARestartNeverConfirmsANewsTaskNoPublicationCarriedByATurnOfTheAgentsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// first is what reaches the restored claim first.
		first Event
		// prompted is whether an earlier daemon's send marked the task Prompted and failed before
		// it published anything.
		prompted bool
	}{
		{name: "the ready's send publishes it beside a turn of the agent's own",
			first: RequestReady{Claim: testToken, Generation: 3, Session: session}},
		{name: "a turn of the agent's own starts before anything is sent",
			first: StreamTurnStart{Claim: testToken}},
		{name: "the ready's send publishes it beside a turn of the agent's own, after a send whose adoption failed",
			first: RequestReady{Claim: testToken, Generation: 3, Session: session}, prompted: true},
		{name: "a turn of the agent's own starts after a send whose adoption failed",
			first: StreamTurnStart{Claim: testToken}, prompted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := &designNewsAnswer{task: queuedTask, news: []byte(queuedNews)}
			h := restoredUnsentNews(t, answer, tc.prompted)

			h.must(tc.first)
			if _, started := tc.first.(StreamTurnStart); !started {
				h.must(StreamTurnStart{Claim: testToken})
			}
			h.must(StreamTurnEnd{Claim: testToken})

			if stored, ok := h.store.delivery(testToken); !ok || !stored.ConfirmedAt.IsZero() {
				t.Fatalf("stored delivery after %s and the turn's end = %+v (held %t), want outbox:46 unconfirmed: no card of it was taken", tc.name, stored, ok)
			}
			sent := h.wantPrompts(1)[0]
			if sent.DeliveryID != h.pending().ID || sent.Message != queuedTask {
				t.Fatalf("published %+v, want the news task %q under its pending id", sent, queuedTask)
			}
			h.take()
			if stored, ok := h.store.delivery(testToken); !ok || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.News, []byte(queuedNews)) ||
				!bytes.Equal(stored.Carried, []byte(queuedNews)) {
				t.Fatalf("stored delivery after the take = %+v (held %t), want it confirmed carrying and crediting its news", stored, ok)
			}
		})
	}
}

// A task carrying news is a task like any other in when it is sent: queued while the claim is in
// a turn, it is published into that turn at once, its news rendered at that send, and it names the
// task the turn took as the one it replaces. The end of that turn takes nothing of it and publishes
// nothing again: its publication stands, and nothing reads its news a second time.
func TestATaskCarryingNewsQueuedInATurnGoesIntoItAsTheRecordReadsAtItsSend(t *testing.T) {
	t.Parallel()
	rendered := "Review the change. Issue: LEGION-209. Phase: reviewing.\n\nrendered at the send"
	answer := &designNewsAnswer{task: rendered, news: []byte(queuedNews)}
	h := newsHarness(t, answer)
	h.reach(StateWorking)
	before := len(h.prompts())

	h.must(newsStart("outbox:43", 43))

	if len(answer.asked) != 1 {
		t.Fatalf("DesignNews was asked %d times while the claim worked a turn, want once, at the send into it", len(answer.asked))
	}
	if sent := h.wantPrompts(before + 1)[before]; sent.DeliveryID != "outbox:43" || !strings.HasSuffix(sent.Message, rendered) {
		t.Fatalf("published %+v, want outbox:43 carrying the text rendered at its send", sent)
	}

	h.must(StreamTurnEnd{Claim: testToken})

	if p := h.pending(); p.ID != "outbox:43" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending delivery = %+v, want outbox:43 still untaken: the older task's turn took none of it", p)
	}
	h.wantPrompts(before + 1)
	if len(answer.asked) != 1 {
		t.Fatalf("DesignNews was asked %d times by the turn's end, want once, at the one send", len(answer.asked))
	}
}

// A task that carries no news is sent as it was queued, and nothing asks the record about it.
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
		t.Fatalf("published %+v, want the task as it was queued", sent)
	}
}

// newsOnlyNews is what a start queued for the news alone carries (record.DeliveryNews, encoded
// JSON): no text of the start's own, and two items. That it was queued for its news is the
// request's own mark (RequestDeliver.NewsOnly), never the news's.
const newsOnlyNews = `{"task":"",` +
	`"items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":5},` +
	`{"issue":"LEGION-209","audience":"holder","step":"criteria","artifact":"artifact-criteria","from":1,"to":2}]}`

// newsCarryingStart is one start that carries news of the approved design, and what DesignNews
// answers of its task once the record has moved under it: its criteria item stopped standing.
type newsCarryingStart struct {
	name      string
	start     RequestDeliver
	movedTask string
	movedNews string
}

// newsCarryingStarts is the two starts that carry news: a phase start, whose news follows its own
// task, and a start queued for the news alone (the daemon's news-only start).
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

// A task that carries news is published once, and nothing publishes it again while that
// publication stands — not the sweep, not the shim's hello — so nothing reads its news again
// either. A turn that took it and ended on the provider's failure leaves it owed, and the attempt
// published after the ladder's wait renders the news again from the record as it reads then
// (currentNews): the item that stopped standing goes from the text and from the delivery, and the
// take of that attempt credits only what its message told, which is what the store raises as taken
// (the store's settleDesignNews).
func TestATaskCarryingNewsIsPublishedOnceAndRenderedAgainForItsNextAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range newsCarryingStarts() {
		t.Run(tc.name, func(t *testing.T) {
			answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
			h := newsHarness(t, answer)
			h.reach(StateReady)

			h.must(tc.start)
			h.wantPrompts(1)

			h.observe(runtime.Alive)
			h.must(StreamHello{Claim: testToken, Generation: h.generation()})
			h.observe(runtime.Alive)
			h.wantPrompts(1)
			if len(answer.asked) != 1 {
				t.Fatalf("DesignNews was asked %d times while the task's publication stood, want once, at the one send", len(answer.asked))
			}

			h.must(StreamTurnStart{Claim: testToken})
			h.take()
			answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
			h.must(StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "error", Generation: h.generation()})
			h.must(StreamTurnEnd{Claim: testToken})
			h.advance(promptRetryDelay(1))

			sent := h.wantPrompts(2)
			if !strings.HasSuffix(sent[1].Message, tc.movedTask) || sent[1].DeliveryID != h.pending().ID {
				t.Fatalf("the attempt after the ladder's wait = %+v, want the task as the record reads now, %q, under its pending id %s", sent[1], tc.movedTask, h.pending().ID)
			}
			if len(answer.asked) != 2 {
				t.Fatalf("DesignNews was asked %d times, want twice: once at each send", len(answer.asked))
			}
			h.must(StreamTurnStart{Claim: testToken})
			h.take()
			stored, ok := h.store.delivery(testToken)
			if !ok || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.News, []byte(tc.movedNews)) || !bytes.Equal(stored.Carried, []byte(tc.movedNews)) {
				t.Fatalf("stored delivery after the attempt's take = %+v (held %t), want it confirmed carrying and crediting only %s", stored, ok, tc.movedNews)
			}
		})
	}
}

func wantNewsRepublication(t *testing.T, h *harness, tc newsCarryingStart, moved bool) (first, second taskPublish) {
	t.Helper()
	h.wantPrompts(2)
	sends := h.tasks.all()
	first, second = sends[0], sends[1]
	if first.EventID == "" || first.DedupeKey != tc.start.ID || first.Message != tc.start.Task {
		t.Fatalf("first publish = %+v, want %s stored with text %q", first, tc.start.ID, tc.start.Task)
	}
	if !moved {
		if second.DedupeKey != first.DedupeKey || !second.Answer.Duplicate || second.EventID != "" {
			t.Fatalf("second publish = %+v, want a duplicate of the first message", second)
		}
		return first, second
	}
	digest := sha256.Sum256([]byte(tc.movedTask))
	key := fmt.Sprintf("%s.%x", tc.start.ID, digest[:8])
	prefix := "This message replaces the earlier copy of task " + tc.start.ID +
		". If you see both copies, do this task one time only.\n\n"
	if second.EventID == "" || second.EventID == first.EventID || second.DedupeKey != key ||
		second.Payload["delivery_id"] != tc.start.ID || second.Message != prefix+tc.movedTask {
		t.Fatalf("second publish = %+v, want a separate message under %s, with the same delivery id and the newly rendered text", second, key)
	}
	return first, second
}

// The take bound can pass while the agent still holds the first card. If the news changes, the
// next publish stores another card. A late take of the first card must still credit the first
// message's news, and the end of its turn retires the task.
func TestALateTakeOfATaskCarryingNewsCreditsTheNewsItsStoredMessageCarried(t *testing.T) {
	t.Parallel()
	for _, tc := range newsCarryingStarts() {
		t.Run(tc.name, func(t *testing.T) {
			answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
			h := newsHarness(t, answer)
			h.reach(StateReady)

			h.must(tc.start)
			h.wantPrompts(1)
			answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
			h.advance(testRPC)

			first, second := wantNewsRepublication(t, h, tc, true)
			if len(answer.asked) != 2 {
				t.Fatalf("DesignNews was asked %d times, want twice: once at each send", len(answer.asked))
			}
			if p := h.pending(); p.EventID != second.EventID || p.EarlierEventID != first.EventID ||
				!bytes.Equal(p.Carried, []byte(tc.movedNews)) {
				t.Fatalf("pending after the copy = %+v, want both event ids and the new copy's news", p)
			}

			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamCardTaken{Claim: testToken, EventID: first.EventID})
			stored, ok := h.store.delivery(testToken)
			if !ok || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.Carried, tc.start.News) {
				t.Fatalf("stored delivery after the late take = %+v (held %t), want it confirmed crediting %s", stored, ok, tc.start.News)
			}

			h.must(StreamTurnEnd{Claim: testToken})
			if c := h.claim(); c.Pending != nil {
				t.Fatalf("pending after the end of the turn that took the task = %+v, want the task retired", c.Pending)
			}
			h.wantPrompts(2)
			if len(answer.asked) != 2 {
				t.Fatalf("DesignNews was asked %d times, want only at the two sends", len(answer.asked))
			}
		})
	}
}

// A restart must remember the news of each stored copy. Either card can be replayed, and its
// take credits only that copy's news. If the turn's take is undone, the retry uses the event id
// of the card the agent actually took.
func TestARestartAfterAReRenderCreditsTheNewsOfTheStoredMessage(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	for _, earlier := range []bool{true, false} {
		name := "new copy"
		if earlier {
			name = "earlier copy"
		}
		t.Run(name, func(t *testing.T) {
			answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
			h := newsHarness(t, answer)
			h.reach(StateReady)
			h.must(tc.start)
			h.wantPrompts(1)
			answer.task, answer.news = tc.movedTask, []byte(tc.movedNews)
			h.advance(testRPC)
			first, second := wantNewsRepublication(t, h, tc, true)
			if stored, ok := h.store.delivery(testToken); !ok || stored.EventID != second.EventID ||
				stored.EarlierEventID != first.EventID || !bytes.Equal(stored.Carried, []byte(tc.movedNews)) ||
				!bytes.Equal(stored.News, []byte(tc.movedNews)) {
				t.Fatalf("stored delivery = %+v (held %t), want both event ids with the new rendering", stored, ok)
			}

			h.restart()
			h.must(StreamHello{Claim: testToken, Generation: h.generation()})
			h.wantPrompts(2)
			event, news := second.EventID, []byte(tc.movedNews)
			if earlier {
				event, news = first.EventID, tc.start.News
			}
			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamCardTaken{Claim: testToken, EventID: event})
			if stored, ok := h.store.delivery(testToken); !ok || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.Carried, news) {
				t.Fatalf("stored delivery after taking %s = %+v (held %t), want it confirmed crediting %s", event, stored, ok, news)
			}

			h.must(StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "error", Generation: h.generation()})
			h.must(StreamTurnEnd{Claim: testToken})
			h.advance(promptRetryDelay(1))
			h.wantPrompts(3)
			if retry := h.tasks.all()[2]; retry.DedupeKey != tc.start.ID+"."+event || retry.EventID == "" {
				t.Fatalf("retry = %+v, want a new publication keyed to the taken card %s", retry, event)
			}
		})
	}
}

// A task carrying news queued while the agent is in a turn of its own is published into that
// turn, and a restart keeps the event id and the news of the message it stored. The end of that
// turn, after the restart, takes nothing of it and publishes nothing again; the card of the
// message, when the agent takes it, confirms the task crediting the news it carried.
func TestARestartCreditsTheNewsOfATaskPublishedIntoATurnOfTheAgentsOwn(t *testing.T) {
	t.Parallel()
	tc := newsCarryingStarts()[0]
	answer := &designNewsAnswer{task: tc.start.Task, news: tc.start.News}
	h := newsHarness(t, answer)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.must(tc.start)
	h.wantPrompts(1)
	event := h.tasks.eventOf(h.pending().ID)
	if stored, ok := h.store.delivery(testToken); !ok || stored.EventID != event || !bytes.Equal(stored.Carried, tc.start.News) {
		t.Fatalf("stored delivery published into the agent's own turn = %+v (held %t), want its message's event id %s and news", stored, ok, event)
	}

	h.restart()
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantPrompts(1)
	if stored, ok := h.store.delivery(testToken); !ok || !stored.ConfirmedAt.IsZero() {
		t.Fatalf("stored delivery after the end of the agent's own turn = %+v (held %t), want it untaken", stored, ok)
	}
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamCardTaken{Claim: testToken, EventID: event})
	stored, ok := h.store.delivery(testToken)
	if !ok || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.Carried, tc.start.News) {
		t.Fatalf("stored delivery after its take = %+v (held %t), want it confirmed crediting %s", stored, ok, tc.start.News)
	}
}

// A relaunched claim that holds nothing at its ready holds the daemon's own delivery of what the
// relaunch ended (queueRelaunch), and a task carrying news that arrives while no publication of
// that delivery stands takes its place (replaceable), as any newer task does. The relaunch neither
// drops the news nor tells it twice, and the record's sentence is neither lost nor duplicated:
//
//   - a task whose news still stands is published at once, with the record's sentence in front of
//     the text its news renders to then, and the one take of it confirms both: the delivery
//     carrying the news, and the record told by that delivery;
//   - a task queued for its news alone that has nothing left to say at that send is retired
//     unsent, and the drop gives the claim the daemon's own delivery of the record again
//     (relaunchAfterDrop), which is published at once, the sentence alone.
func TestATaskCarryingNewsTakesTheRelaunchDeliverysPlace(t *testing.T) {
	t.Parallel()
	// relaunched is a claim whose worker ran a turn, died, and came back holding the daemon's own
	// delivery of what that death ended, whose publish at the ready the listener did not take, so
	// no publication of it stands.
	relaunched := func(t *testing.T, answer *designNewsAnswer) *harness {
		t.Helper()
		h := newsHarness(t, answer)
		h.reach(StateIdle)
		h.observe(runtime.Gone)
		h.tasks.answerWith(func(taskPublish) (string, error) { return "", errBoom })
		h.relaunched()
		h.tasks.answerWith(nil)
		if p := h.pending(); !relaunchTask(p.ID) || pendingPublicationStands(h) {
			t.Fatalf("the relaunched claim holds %+v (publication standing %t), want the relaunch's delivery with no publication of it standing",
				p, pendingPublicationStands(h))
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

		sent := h.prompts()[len(h.prompts())-1]
		if want := relaunchSentence(h.claim().EndedWork, true) + "\n\n" + queuedTask; sent.DeliveryID != "outbox:47" || sent.Message != want {
			t.Fatalf("the task carrying news was published as %+v, want %q under outbox:47", sent, want)
		}
		if len(answer.asked) != 1 {
			t.Fatalf("DesignNews was asked %d times, want once, at the one send", len(answer.asked))
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.take()
		if stored, ok := h.store.delivery(testToken); !ok || stored.ID != "outbox:47" || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.News, []byte(queuedNews)) {
			t.Fatalf("stored delivery after the take = %+v (held %t), want outbox:47 confirmed carrying its news", stored, ok)
		}
		h.wantEndedTold(true, "outbox:47", "once the agent took the task carrying news")
	})

	t.Run("a news-only task with nothing left to say", func(t *testing.T) {
		answer := &designNewsAnswer{}
		h := relaunched(t, answer)
		start := newsCarryingStarts()[1].start
		start.ID, start.Row = "outbox:48", 48
		before := len(h.prompts())

		h.must(start)

		ended := h.claim().EndedWork
		sent := h.wantPrompts(before + 1)[before]
		if !relaunchTask(sent.DeliveryID) || sent.Message != RelaunchSentence(ended) {
			t.Fatalf("the send after the news-only task was retired = %+v, want the relaunch's record alone, %q", sent, RelaunchSentence(ended))
		}
		if p := h.pending(); p.ID != sent.DeliveryID {
			t.Fatalf("the claim holds %+v, want the daemon's own delivery %s it was published", p, sent.DeliveryID)
		}
		if log := h.store.deliveryLog(); !slices.Contains(log, "retire outbox:48") {
			t.Fatalf("delivery writes = %v, want the news-only task retired unsent", log)
		}
		h.wantEndedTold(false, "", "before the agent took the relaunch delivery")
	})
}

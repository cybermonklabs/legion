package supervise

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The cases here are where news of the approved design meets the work an entry hands a role: which
// of a task of news alone and a task of an entry a worker is sent first, what a task of news alone
// raises of the claim's entry and handshake, and what a resent task of an entry records of the
// news its own publication carried.
func newsAloneTask(token claim.Token, row int64, generation uint64, p phase.Phase) RequestDeliver {
	return RequestDeliver{Claim: token, ID: fmt.Sprintf("outbox:%d", row), Row: row, Phase: p, Generation: generation,
		Task: "The approved design of LEGION-208 changed.", News: []byte(newsOnlyNews), NewsOnly: true}
}

type newsRole struct {
	name  string
	claim Claim
	phase phase.Phase
}

var newsRoles = []newsRole{
	{"a tree's root architect", rootClaim(), ""},
	{"a phase worker", queuedClaim(), phase.Implementing},
}

// no send of it in flight and no publication of it standing, and how its agent then comes to be
// published the next task.
type newsHolding struct {
	name string
	hold func(h *harness, task RequestDeliver)
	up   func(h *harness)
}

var newsHoldings = []newsHolding{
	{"queued while the launch runs", func(h *harness, task RequestDeliver) {
		h.t.Helper()
		h.launch()
		h.must(task)
	}, bringUp},
	// The task was published, no card of it was taken, and its process went, and with it the
	// publication (letGo, Machine.lapsed); the claim relaunches holding it.
	{"published, then its process went before any take", func(h *harness, task RequestDeliver) {
		h.t.Helper()
		h.reach(StateReady)
		h.must(task)
		if p := h.pending(); p.EventID == "" || !pendingPublicationStands(h) {
			h.t.Fatalf("the task after its send = %+v (publication standing %t), want it published and standing", p, pendingPublicationStands(h))
		}
		h.observe(runtime.Gone)
	}, func(h *harness) {
		h.t.Helper()
		h.relaunched()
	}},
}

// is retired unsent, and the one task the agent is published once it comes up is the entry's task.
func TestAnEntrysTaskTakesTheUntakenNewsTasksPlaceForEveryRole(t *testing.T) {
	t.Parallel()
	for _, role := range newsRoles {
		for _, held := range newsHoldings {
			t.Run(role.name+"/"+held.name, func(t *testing.T) {
				h := newHarnessOf(t, role.claim)
				news := newsAloneTask(h.token, 3, 2, role.phase)
				held.hold(h, news)
				heldUnconfirmed(h, news)
				sent := len(h.prompts())
				entry := startTask(h.token, 15, 2, 2)
				entry.Phase, entry.News = role.phase, []byte(queuedNews)

				if err := h.handle(entry); err != nil {
					t.Fatalf("the entry's task was answered %v, want it queued in place of the news task %s", err, news.ID)
				}

				p := h.pending()
				if p.ID != entry.ID || p.NewsOnly || p.Entry != entry.Entry || !bytes.Equal(p.News, entry.News) {
					t.Fatalf("pending %+v, want the entry's task %s carrying its news", p, entry.ID)
				}
				if got := h.claim(); got.GivenEntry != entry.Entry || got.Handshake.Entry != entry.Entry {
					t.Fatalf("the claim records entry %d given with handshake %+v, want entry %d", got.GivenEntry, got.Handshake, entry.Entry)
				}
				log := h.store.deliveryLog()
				want := []string{"retire " + news.ID, "put " + entry.ID}
				if len(log) < 2 || !slices.Equal(log[len(log)-2:], want) {
					t.Fatalf("the delivery writes = %v, want them to end %v: the news task retired, then the entry's written", log, want)
				}
				if lines := h.logs.lines("gives way to the newer entry's task", "superseded="+news.ID, "delivery="+entry.ID); len(lines) != 1 {
					t.Fatalf("logged %v, want one line naming both deliveries", lines)
				}

				held.up(h)

				published := h.prompts()[sent:]
				if len(published) != 1 || published[0].DeliveryID != entry.ID || !strings.Contains(published[0].Message, entry.Task) {
					t.Fatalf("published once the agent came up = %+v, want the entry's task alone", published)
				}
			})
		}
	}
}

func TestAStartOfNoEntryWaitsBehindAnUntakenNewsTask(t *testing.T) {
	t.Parallel()
	for _, role := range newsRoles {
		t.Run(role.name, func(t *testing.T) {
			h := newHarnessOf(t, role.claim)
			h.launch()
			news := newsAloneTask(h.token, 3, 2, role.phase)
			h.must(news)
			later := RequestDeliver{Claim: h.token, ID: "outbox:15", Row: 15, Phase: role.phase, Generation: 2,
				Task: "Your pod was released and has come back: a message was published to your role."}

			if err := h.handle(later); !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("the start of no entry was answered %v, want it refused behind the news task (%v)", err, ErrDeliveryPending)
			}
			if p := h.pending(); p.ID != news.ID {
				t.Fatalf("pending %+v, want the news task still held", p)
			}

			bringUp(h)
			takeTurn(h, news.ID)
			h.must(later)

			var order []string
			for _, prompt := range h.prompts() {
				order = append(order, prompt.DeliveryID)
			}
			if want := []string{news.ID, later.ID}; !slices.Equal(order, want) {
				t.Fatalf("the agent was published %v, want %v: the news first, then the start of no entry", order, want)
			}
		})
	}
}

// the worker took, and the sweep still reads the claim as owed the
func TestATaskOfNewsAloneRaisesNoEntryAndConfirmsNoHandshake(t *testing.T) {
	t.Parallel()
	queued := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	for _, role := range newsRoles {
		t.Run(role.name, func(t *testing.T) {
			c := role.claim
			c.GivenEntry, c.ServedEntry = 2, 1
			c.Handshake = EntryHandshake{Entry: 2, Generation: 2, QueuedAt: queued}
			h := newHarnessOf(t, c)
			h.reach(StateReady)
			news := newsAloneTask(h.token, 3, 2, role.phase)

			h.must(news)
			if got := h.claim(); got.GivenEntry != c.GivenEntry || got.Handshake != c.Handshake {
				t.Fatalf("after the news task was queued the claim records entry %d given with handshake %+v, want entry %d and %+v",
					got.GivenEntry, got.Handshake, c.GivenEntry, c.Handshake)
			}
			takeTurn(h, news.ID)

			for name, got := range map[string]Claim{"in memory": h.claim(), "in the store": h.store.load(h.token)} {
				if got.GivenEntry != c.GivenEntry || got.ServedEntry != c.ServedEntry || got.Handshake != c.Handshake {
					t.Fatalf("%s, after the news task's turn the claim records entry %d given and %d served with handshake %+v, want %d, %d and %+v",
						name, got.GivenEntry, got.ServedEntry, got.Handshake, c.GivenEntry, c.ServedEntry, c.Handshake)
				}
			}
		})
	}
}

// of it was retired unconfirmed, which puts the given entry back (retirePending): here the agent
// takes the entry's task, the turn ends in a provider error, which takes the task back
// publish of that id. The listener's store of it records the news that publication carried as the
// copy its take credits (Delivery.Carried, taskPublished), never the first task's, and the agent's
// take of it confirms that copy. No delivery is published twice under one key, so the listener
// answers none as a repeat of an earlier message: each reaches the agent as a card of its own.
func TestAResentEntryTaskRecordsTheNewsItsOwnPublicationCarried(t *testing.T) {
	t.Parallel()
	const (
		firstNews  = `{"task":"the work of generation 2, entry 2","items":[{"issue":"LEGION-208","audience":"architect","step":"spec","artifact":"artifact-spec","from":4,"to":5}]}`
		resentNews = `{"task":"the work of generation 2, entry 2","items":[{"issue":"LEGION-208","audience":"architect","step":"spec","artifact":"artifact-spec","from":4,"to":6}]}`
		resentTask = "the work of generation 2, entry 2\n\nThe approved spec of LEGION-208 changed from version 4 to version 6."
	)
	answer := &designNewsAnswer{}
	h := newBareHarness(t)
	h.deps.DesignNews = answer.answer
	c := rootClaim()
	h.token = c.Token
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)

	first := startTask(rootToken, 15, 2, 2)
	first.News = []byte(firstNews)
	answer.task, answer.news = first.Task, first.News
	h.must(first)
	if stored := h.store.load(rootToken).Pending; stored == nil || !bytes.Equal(stored.Carried, first.News) {
		t.Fatalf("the first task after its publish = %+v, want it holding the copy of the news its publication carried", stored)
	}
	h.must(StreamTurnStart{Claim: rootToken})
	h.take()
	h.must(StreamAnswered{Claim: rootToken, Model: "anthropic/claude", StopReason: "error", Generation: h.generation()})
	h.must(StreamTurnEnd{Claim: rootToken})
	if p := h.pending(); !p.ConfirmedAt.IsZero() || len(p.Carried) != 0 {
		t.Fatalf("the task after the provider error = %+v, want its confirmation and its copy taken back", p)
	}
	wake := wakeTask(20, 2)
	h.must(wake)
	if got := h.claim(); got.GivenEntry != 0 || h.pending().ID != wake.ID {
		t.Fatalf("after the wake's task the claim holds %+v given entry %d, want the wake's task and entry 2 owed again", h.claim().Pending, got.GivenEntry)
	}
	takeTurn(h, wake.ID)

	resend := startTask(rootToken, 31, 2, 2)
	resend.News = first.News
	answer.task, answer.news = resentTask, []byte(resentNews)
	h.must(resend)

	published := h.prompts()
	last := published[len(published)-1]
	if last.DeliveryID != resend.ID || last.Message != resentTask {
		t.Fatalf("the resent task was published as %s: %q, want the news rendered again under its id %s, %q", last.DeliveryID, last.Message, resend.ID, resentTask)
	}
	stored := h.store.load(rootToken).Pending
	if stored == nil || stored.ID != last.DeliveryID || !bytes.Equal(stored.Carried, []byte(resentNews)) {
		t.Fatalf("the resent task after its publish = %+v, want it under %s holding the copy of the news its own publication carried, %s",
			stored, last.DeliveryID, resentNews)
	}
	keys := map[string]bool{}
	for _, p := range h.tasks.all() {
		if keys[p.DedupeKey] {
			t.Fatalf("key %s was published twice in %+v, want every publish under a key of its own", p.DedupeKey, h.tasks.all())
		}
		keys[p.DedupeKey] = true
	}
	h.must(StreamTurnStart{Claim: rootToken})
	h.take()
	if confirmed, ok := h.store.delivery(rootToken); !ok || confirmed.ConfirmedAt.IsZero() || !bytes.Equal(confirmed.Carried, []byte(resentNews)) {
		t.Fatalf("the resent task after the agent took it = %+v (held %t), want it confirmed carrying %s", confirmed, ok, resentNews)
	}
}

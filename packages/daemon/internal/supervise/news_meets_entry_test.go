package supervise

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

type newsRole struct {
	name  string
	claim Claim
	phase phase.Phase
}

var newsRoles = []newsRole{
	{"a tree's root architect", rootClaim(), ""},
	{"a phase worker", queuedClaim(), phase.Implementing},
}

type newsHolding struct {
	name string
	up   func(h *harness)
}

var newsHoldings = []newsHolding{
	{"queued while the launch runs", bringUp},
	{"sent into a turn of the agent's own and answered busy", func(h *harness) {
		h.t.Helper()
		h.conn.FailPrompt(nil)
		h.conn.SetStreaming(false)
		h.must(StreamTurnEnd{Claim: h.token})
	}},
	{"sent and acknowledged, then its process went before any turn", func(h *harness) {
		h.t.Helper()
		h.relaunched()
	}},
}

func TestAnEntrysTaskTakesTheUntakenNewsTasksPlaceForEveryRole(t *testing.T) {
	t.Parallel()
	for _, role := range newsRoles {
		for _, held := range newsHoldings {
			t.Run(role.name+"/"+held.name, func(t *testing.T) {
				h := newHarnessOf(t, role.claim)
				news := newsAloneTask(h.token, 3, 2, role.phase)
				held.hold(h, news)
				heldUnconfirmed(h, news)
				entry := startTask(h.token, 15, 2, 2)
				entry.Phase, entry.News = role.phase, []byte(queuedNews)

				if err := h.handle(entry); err != nil {
					t.Fatalf("the entry's task was answered %v, want it queued in place of the news task %s", err, news.ID)
				}

				if got := h.claim(); got.GivenEntry != entry.Entry || got.Handshake.Entry != entry.Entry {
					t.Fatalf("the claim records entry %d given with handshake %+v, want entry %d", got.GivenEntry, got.Handshake, entry.Entry)
				}
				if lines := h.logs.lines("gives way to the newer entry's task", "superseded="+news.ID, "delivery="+entry.ID); len(lines) != 1 {
					t.Fatalf("logged %v, want one line naming both deliveries", lines)
				}

				held.up(h)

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

			bringUp(h)
			takeTurn(h, news.ID)

			var order []string
			if want := []string{news.ID}; !slices.Equal(order, want) {
				t.Fatalf("the agent was prompted %v, want %v: the news first, then the start of no entry", order, want)
			}
		})
	}
}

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

func TestAResentEntryTaskRecordsTheNewsItsOwnPromptCarried(t *testing.T) {
	t.Parallel()
	const (
		firstNews  = `{"task":"the work of generation 2, entry 2","items":[{"issue":"LEGION-208","audience":"architect","step":"spec","artifact":"artifact-spec","from":4,"to":5}]}`
		resentNews = `{"task":"the work of generation 2, entry 2","items":[{"issue":"LEGION-208","audience":"architect","step":"spec","artifact":"artifact-spec","from":4,"to":6}]}`
		resentTask = "the work of generation 2, entry 2\n\nThe approved spec of LEGION-208 changed from version 4 to version 6."
	)
	answer := &designNewsAnswer{}
	h := newBareHarness(t)
	c := rootClaim()
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)

	first := startTask(rootToken, 15, 2, 2)
	first.News = []byte(firstNews)
	answer.task, answer.news = first.Task, first.News
	h.must(first)
	h.must(StreamTurnStart{Claim: rootToken})
	wake := wakeTask(20, 2)
	h.must(wake)
	if got := h.claim(); got.GivenEntry != 0 {
		t.Fatalf("after the wake's task the claim holds given entry %d, want the wake's task and entry 2 owed again", got.GivenEntry)
	}
	takeTurn(h, wake.ID)

	resend := startTask(rootToken, 31, 2, 2)
	resend.News = first.News
	answer.task, answer.news = resentTask, []byte(resentNews)
	h.must(resend)

	h.must(StreamTurnStart{Claim: rootToken})
}

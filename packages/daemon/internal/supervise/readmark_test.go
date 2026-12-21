package supervise

// A pending task's read mark (DeliveredAt) says a worker may be working it, and it is what lets a
// completion from a turn that took no card of it be attributed to that task (Claim.ServingRun).
// These tests pin when the mark is set and kept, and the run and the entry a claim serves because
// of it and of the take.

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A task's read mark says a worker may have read it, which is what lets a completion from a turn
// that took no card of it be attributed to that task. The listener's 200 that stores the task's
// message for the claim's own session sets it (taskPublished): the agent may read that message from
// then on. The take bound keeps it: the card may still be taken, late. A publish no live session
// holds, or one stored for another session, reached no agent this claim can hear, so it marks
// nothing. The process a relaunch starts is published the task, and that publication marks it.
func TestOnlyAStoredPublicationMarksTheTaskRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// answer is what the listener answers each publish, nil for the claim's own session.
		answer func(taskPublish) (string, error)
		// after is what happens once the task is delivered, nil for nothing.
		after     func(h *harness)
		read      bool
		publishes int
	}{
		{name: "a publication the listener stored", read: true, publishes: 1},
		{name: "no take within the bound", after: func(h *harness) { h.advance(testRPC) }, read: true, publishes: 2},
		{
			name:      "a publish no live session holds",
			answer:    func(taskPublish) (string, error) { return "", notify.ErrNoHolder },
			publishes: 1,
		},
		{
			name:      "a publish stored for another session",
			answer:    func(taskPublish) (string, error) { return "other-session", nil },
			publishes: 1,
		},
		{
			name: "a relaunch, and the relaunched process's publication",
			after: func(h *harness) {
				h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator})
				h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
				h.reach(StateReady)
			},
			read: true, publishes: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			h.tasks.answerWith(tc.answer)

			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			if tc.after != nil {
				tc.after(h)
			}

			h.wantPrompts(tc.publishes)
			if p := h.pending(); p.DeliveredAt.IsZero() == tc.read || !p.ConfirmedAt.IsZero() {
				t.Fatalf("pending after %s = %+v, want it untaken and marked read = %t", tc.name, p, tc.read)
			}
		})
	}
}

// The run, the phase entry and the production check look a claim's worker is on, which is what a
// completion is attributed to and what says whether it is a phase completion or a report on the
// check. The order matters in all three: a task whose turn is running answers over what the claim
// was left serving, and a task the agent may have read answers only for a claim that has served
// none — a worker holding an unread next task while still finishing the last one's work reports
// the last one's, which is the sequence the fencing exists for. The three accessors read the same
// three sources the same way, so one table holds them all; where they part is a task that carries
// a run but no entry — a resume, a production check's look — which moves the run on and
// leaves the entry the claim serves alone, so a resumed worker's in-flight completion is
// never refused for an entry it was never given, and a task of a phase, which is no look's
// and takes the look back: its worker is in the workflow again, where its completion is its
// phase's.
//
// The look parts from the other two once more, in what "a claim that has served none" means for
// it: the look of an unread task is taken only by a claim that has served nothing at all, since
// a claim records no look until a look's task is given to it — a tester in the middle of its
// testing run reads the zero look while its run and its entry answer the testing task, and
// the fallback would otherwise hand that tester a look it has not begun to serve. The rows below
// hold the run and the entry to what they answer today, which this must not move.
func TestTheRunAClaimServes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	opened := time.Date(2026, 9, 20, 8, 0, 0, 0, time.UTC)
	look := CheckLook{Look: 2, OpenedAt: opened}
	firstLook := CheckLook{Look: 1, OpenedAt: opened}
	for _, tc := range []struct {
		name    string
		claim   Claim
		serving uint64
		entry   int64
		look    CheckLook
	}{
		{name: "no task, no run", claim: Claim{}},
		{name: "a run served, no task", claim: Claim{ServingGeneration: 4, ServedEntry: 4}, serving: 4, entry: 4},
		{
			name: "the task whose turn is running",
			claim: Claim{ServingGeneration: 4, ServedEntry: 4, Pending: &Delivery{
				Generation: 5, Entry: 5, DeliveredAt: at, ConfirmedAt: at}},
			serving: 5, entry: 5,
		},
		{
			name:    "a first task the agent may have read",
			claim:   Claim{Pending: &Delivery{Generation: 5, Entry: 5, DeliveredAt: at}},
			serving: 5, entry: 5,
		},
		{
			name: "an unread task on a claim already serving a run",
			claim: Claim{ServingGeneration: 4, ServedEntry: 4, Pending: &Delivery{
				Generation: 5, Entry: 5, DeliveredAt: at}},
			serving: 4, entry: 4,
		},
		{
			// The reviewer's own claim state: a tester serving its testing run and entry,
			// holding look 1's task that it has read and no turn of its own has confirmed. The
			// look it has not begun to serve is not the claim's, or this tester's testing verdict
			// would close its issue's production check with nobody having looked at production.
			name: "an unread look task on a claim that already serves a run",
			claim: Claim{ServingGeneration: 4, ServedEntry: 3, Pending: &Delivery{
				Generation: 4, CheckLook: firstLook, DeliveredAt: at}},
			serving: 4, entry: 3,
		},
		{
			name: "an unread look task on a claim that already serves a look",
			claim: Claim{ServingGeneration: 5, ServedEntry: 4, ServingCheckLook: firstLook, Pending: &Delivery{
				Generation: 5, CheckLook: look, DeliveredAt: at}},
			serving: 5, entry: 4, look: firstLook,
		},
		{
			// A claim that has served nothing at all: the look's own task is the only work it can
			// be doing, as the run and the entry are.
			name:    "a first look task the agent may have read",
			claim:   Claim{Pending: &Delivery{Generation: 5, CheckLook: look, DeliveredAt: at}},
			serving: 5, look: look,
		},
		{
			name:    "a task whose send failed before anything was published, which the agent never read",
			claim:   Claim{Pending: &Delivery{Generation: 5, Entry: 5, Prompted: true}},
			serving: 0,
		},
		{
			name: "an operator's task, which belongs to no run and no entry",
			claim: Claim{ServingGeneration: 4, ServedEntry: 4, Pending: &Delivery{
				DeliveredAt: at, ConfirmedAt: at}},
			serving: 4, entry: 4,
		},
		{
			name: "a resume's task, whose turn is running: a run of its own, the entry it had",
			claim: Claim{ServingGeneration: 4, ServedEntry: 4, Pending: &Delivery{
				Generation: 5, DeliveredAt: at, ConfirmedAt: at}},
			serving: 5, entry: 4,
		},
		{
			name: "a claim upgraded in place: a run served, no entry either side",
			claim: Claim{ServingGeneration: 4, Pending: &Delivery{
				Generation: 4, DeliveredAt: at, ConfirmedAt: at}},
			serving: 4,
		},
		{
			name: "a look's task, whose turn is running: its own run and look, the entry it had",
			claim: Claim{ServingGeneration: 4, ServedEntry: 4, Pending: &Delivery{
				Generation: 5, CheckLook: look, DeliveredAt: at, ConfirmedAt: at}},
			serving: 5, entry: 4, look: look,
		},
		{
			name:    "a look served, and the turn that follows its task's: still that look's",
			claim:   Claim{ServingGeneration: 5, ServedEntry: 4, ServingCheckLook: look},
			serving: 5, entry: 4, look: look,
		},
		{
			name: "a phase task on a claim left serving a look: the confirmed look stays on the claim",
			claim: Claim{ServingGeneration: 5, ServedEntry: 4, ServingCheckLook: look, Pending: &Delivery{
				Generation: 6, Entry: 6, Phase: phase.Testing, DeliveredAt: at, ConfirmedAt: at}},
			serving: 6, entry: 6, look: look,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.claim.ServingRun(); got != tc.serving {
				t.Fatalf("ServingRun() = %d, want %d", got, tc.serving)
			}
			if got := tc.claim.ServingEntry(tc.claim.Role); got != tc.entry {
				t.Fatalf("ServingEntry(%q) = %d, want %d", tc.claim.Role, got, tc.entry)
			}
			if got := tc.claim.ServingCheck(); got != tc.look {
				t.Fatalf("ServingCheck() = %+v, want %+v", got, tc.look)
			}
		})
	}
}

// The retro run a claim's worker is on, which is what says a completion on a done issue is the
// report of the retro Legion runs after its close (INFRA-5602), read from the same three sources
// in the same order as the run, the entry and the look (serving): the task whose turn is running,
// else what the claim was left serving, else, for a claim that has served nothing, the task it
// may have read. It parts from the look in what takes it back. A phase task takes it back, and so
// does the confirmed task of a look; the task of a retro takes no look back (ServingCheck), since
// only a completion's checkOpenedAt makes it a report on a look. A look's task queued behind a
// running retro turn leaves that turn's retro standing, because it is only the task whose own turn
// runs that changes which report the claim's worker makes. An operator's task, which carries
// neither, leaves both alone.
func TestTheRetroRunAClaimServes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	opened := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
	look := CheckLook{Look: 2, OpenedAt: opened}
	for _, tc := range []struct {
		name  string
		claim Claim
		retro RetroRun
		look  CheckLook
	}{
		{name: "no task, no retro", claim: Claim{}},
		{name: "a retro served, no task", claim: Claim{ServingGeneration: 4, ServingRetroRun: 4}, retro: 4},
		{
			name: "the retro's task, whose turn is running",
			claim: Claim{ServingGeneration: 4, ServedEntry: 4, Pending: &Delivery{
				Generation: 5, RetroRun: 5, DeliveredAt: at, ConfirmedAt: at}},
			retro: 5,
		},
		{
			name:  "a first retro task the agent may have read",
			claim: Claim{Pending: &Delivery{Generation: 5, RetroRun: 5, DeliveredAt: at}},
			retro: 5,
		},
		{
			name: "an unread retro task on a claim that already serves a run",
			claim: Claim{ServingGeneration: 4, ServedEntry: 3, Pending: &Delivery{
				Generation: 4, RetroRun: 4, DeliveredAt: at}},
		},
		{
			name: "an unread retro task on a claim that already serves a retro",
			claim: Claim{ServingGeneration: 5, ServingRetroRun: 4, Pending: &Delivery{
				Generation: 5, RetroRun: 5, DeliveredAt: at}},
			retro: 4,
		},
		{
			name:  "a retro task whose send failed before anything was published, which the agent never read",
			claim: Claim{Pending: &Delivery{Generation: 5, RetroRun: 5, Prompted: true}},
		},
		{
			name: "an operator's task on a claim left serving a retro: the retro goes on",
			claim: Claim{ServingGeneration: 4, ServingRetroRun: 4, Pending: &Delivery{
				DeliveredAt: at, ConfirmedAt: at}},
			retro: 4,
		},
		{
			name: "a phase task, whose turn is running, on a claim left serving a retro: the retro goes with the phase work",
			claim: Claim{ServingGeneration: 5, ServingRetroRun: 5, Pending: &Delivery{
				Generation: 6, Entry: 6, Phase: phase.Testing, DeliveredAt: at, ConfirmedAt: at}},
		},
		{
			name: "a phase task queued behind a retro's turn: the retro's marker stands, the phase task is not taken yet",
			claim: Claim{ServingGeneration: 5, ServingRetroRun: 5, Pending: &Delivery{
				Generation: 5, Entry: 6, Phase: phase.Implementing, DeliveredAt: at}},
			retro: 5,
		},
		{
			name: "a look's task, whose turn is running, on a claim left serving a retro: the look takes the retro back",
			claim: Claim{ServingGeneration: 5, ServingRetroRun: 5, Pending: &Delivery{
				Generation: 5, CheckLook: look, DeliveredAt: at, ConfirmedAt: at}},
			look: look,
		},
		{
			name: "the retro's task, whose turn is running, on a claim left serving a look: the look stays on the claim",
			claim: Claim{ServingGeneration: 5, ServingCheckLook: look, Pending: &Delivery{
				Generation: 5, RetroRun: 5, DeliveredAt: at, ConfirmedAt: at}},
			retro: 5, look: look,
		},
		{
			name: "a retro task queued behind a look's turn: the look's marker stands, the retro's task is not taken yet",
			claim: Claim{ServingGeneration: 5, ServingCheckLook: look, Pending: &Delivery{
				Generation: 5, RetroRun: 5, DeliveredAt: at}},
			look: look,
		},
		{
			name: "a look's task queued behind a retro's turn: the retro's marker stands, the look's task is not taken yet",
			claim: Claim{ServingGeneration: 5, ServingRetroRun: 5, Pending: &Delivery{
				Generation: 5, CheckLook: look, DeliveredAt: at}},
			retro: 5,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.claim.ServingRetro(); got != tc.retro {
				t.Fatalf("ServingRetro() = %d, want %d", got, tc.retro)
			}
			if got := tc.claim.ServingCheck(); got != tc.look {
				t.Fatalf("ServingCheck() = %+v, want %+v", got, tc.look)
			}
		})
	}
}

// servingEntryOne walks h's ready claim through entry 1's task to its turn's end, so the claim
// serves entry 1 when entry 2's task comes.
func servingEntryOne(t *testing.T, h *harness) {
	t.Helper()
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.must(StreamTurnEnd{Claim: testToken})
	if got := h.claim().ServingEntry(""); got != 1 {
		t.Fatalf("after entry 1's turn the claim serves entry %d, want 1", got)
	}
}

// The entry a claim is read on through a turn is the entry the completion route weighs every
// completion of that turn against (ServingAt, rule 8 of the workflow core's report): read on the
// entry before the task's, the worker's completion of the task is refused HANDOFF_STALE_ENTRY and
// the worker is told to wait for a task it is already working. A turn that takes the task's card
// is the task's, so the claim is read on the task's own entry through it, and the turn's end
// serves that entry.
//
// The control is a turn that takes no card, the agent's own: the task's publication is no take,
// so the claim stays on the entry it served, and the task waits for its card past that turn.
func TestATurnIsReadOnTheEntryOfTheTaskItTook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		takes bool
		entry int64
	}{
		{name: "a turn that takes the task's card", takes: true, entry: 2},
		{name: "a turn that takes no card", entry: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			servingEntryOne(t, h)

			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan again", Phase: phase.Implementing, Generation: 7, Entry: 2})
			task := h.pending()
			if task.Entry != 2 || !task.ConfirmedAt.IsZero() {
				t.Fatalf("after its publication the claim holds %+v, want entry 2's task untaken", task)
			}
			h.must(StreamTurnStart{Claim: testToken})
			if tc.takes {
				h.take()
			}

			if _, entry := h.claim().ServingAt(7, phase.Implementing, ""); entry != tc.entry {
				t.Fatalf("in that turn the claim serves entry %d, want %d: it is the entry a completion of the turn is weighed against",
					entry, tc.entry)
			}

			h.must(StreamTurnEnd{Claim: testToken})
			if got := h.claim().ServingEntry(""); got != tc.entry {
				t.Fatalf("after the turn the claim serves entry %d, want %d", got, tc.entry)
			}
			if p := h.claim().Pending; tc.takes != (p == nil) || (p != nil && (p.ID != task.ID || !p.ConfirmedAt.IsZero())) {
				t.Fatalf("after the turn the claim holds %+v, want entry 2's task retired only where the turn took it", p)
			}
			h.wantPrompts(2)
		})
	}
}

package supervise

// A pending task's read mark (DeliveredAt) says a worker may be working it, and it is what lets a
// completion from a turn the daemon did not deliver be attributed to that task (Claim.ServingRun).
// These tests pin when the mark is set, kept and cleared, and the run a claim serves because of it.

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A task's delivered mark says a worker may have read it, which is what lets a completion from a
// turn the daemon did not deliver be attributed to that task. The bound keeps it: a turn that has
// not started within the wait may still be this task's, starting late. Both refusals drop it: the
// agent refusing in a turn of its own never saw this prompt, and one refused with no turn running
// did not run at all.
func TestOnlyTheTurnBoundLeavesTheTaskMarkedAsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		refuse func(h *harness, delivery string)
		read   bool
	}{
		{
			name:   "no turn within the bound",
			refuse: func(h *harness, _ string) { h.advance(2 * testRPC) },
			read:   true,
		},
		{
			name: "refused in a turn of the agent's own",
			refuse: func(h *harness, delivery string) {
				h.must(StreamLateRefusal{Claim: testToken, DeliveryID: delivery, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
			},
		},
		{
			name: "refused with no turn running",
			refuse: func(h *harness, delivery string) {
				h.must(StreamLateRefusal{Claim: testToken, DeliveryID: delivery, Error: "No API key found for provider anthropic",
					Outcome: runtime.OutcomePromptRefused})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			base := len(h.prompts())

			h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			sent := h.wantPrompts(base + 1)[base]
			if p := h.pending(); p.DeliveredAt.IsZero() {
				t.Fatalf("pending after the acknowledgement = %+v, want it marked delivered", p)
			}

			tc.refuse(h, sent.DeliveryID)

			if p := h.pending(); p.DeliveredAt.IsZero() == tc.read {
				t.Fatalf("pending after %s = %+v, want DeliveredAt set = %t", tc.name, p, tc.read)
			}
		})
	}
}

// A refusal can arrive after the wait for the turn ran out: Oh My Pi's own work before a turn
// begins — a slow key command, a compaction — can outlast the bound, and the failure it then
// reports names the delivery it was prompted with. The bound has already taken the task back
// under a new id, and the claim would drop that refusal as stale, leaving the task marked as one
// the agent may have read though its prompt never ran. A completion from whatever turn follows
// would then be attributed to it.
func TestARefusalAfterTheBoundStillTakesTheTaskBackUnread(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())

	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	sent := h.wantPrompts(base + 1)[base]
	h.advance(2 * testRPC)
	queued := h.pending()
	if queued.DeliveredAt.IsZero() || queued.ID == sent.DeliveryID {
		t.Fatalf("pending after the bound = %+v, want it marked read under a new id", queued)
	}

	// The refusal names the id it was prompted with, which the take-back replaced.
	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: sent.DeliveryID,
		Error: "No API key found for provider anthropic"})

	after := h.pending()
	if !after.DeliveredAt.IsZero() {
		t.Fatalf("pending after the late refusal = %+v, want the delivered mark gone", after)
	}
	// The bound already charged this prompt and already re-queued the task: the refusal changes
	// what the daemon knows about the task, not its id. It is the agent's answer, so it ends the
	// run of silent charges the bound began rather than adding a second charge for one prompt.
	if after.ID != queued.ID {
		t.Fatalf("pending id = %s after the late refusal, want the id the bound queued, %s", after.ID, queued.ID)
	}
	if budgets := h.claim().Budgets; budgets != (Budgets{}) {
		t.Fatalf("budgets = %+v after the late refusal, want the bound's charge ended by the answer", budgets)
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
			name:    "a task the agent refused, which it never read",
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
			name:  "a retro task the agent refused, which it never read",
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

// A running turn of the task's own is attributed by its confirmation, not by the read mark. When
// the re-send's turn starts before that send is acknowledged — the send is still in flight — and
// only then does the given-up prompt's refusal arrive, the refusal is judged against the prompt
// it names: that prompt never ran, so the mark it set goes. The running turn's confirmation, and
// the run it is working, stand.
func TestAStaleRefusalLeavesARunningTurnsRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(base + 1)[base]
	h.advance(2 * testRPC)

	// The re-send is held at the door; its turn starts while it is still in flight.
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the re-send", gated.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
		t.Fatal(err)
	}
	if p := h.pending(); p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the re-send's turn started = %+v, want it confirmed", p)
	}

	if err := h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: "the model provider refused the request"}); err != nil {
		t.Fatal(err)
	}

	if p := h.pending(); p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the stale refusal = %+v, want the running turn's confirmation kept and the given-up prompt's mark gone", p)
	}
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("the claim serves run %d, want the running turn's 7", run)
	}

	// The re-send is then refused: the turn was not its, and the refusal takes the confirmation
	// back. Nothing read the task, since the given-up prompt's mark went with that prompt's refusal,
	// so no run is attributed to it. A memory cleared at confirmCarrying would have dropped that
	// refusal and left the mark standing.
	gated.FailPrompt(busyRefusal())
	gated.release <- struct{}{}
	h.m.Wait()
	if p := h.pending(); !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the re-send was refused = %+v, want it neither confirmed nor marked", p)
	}
	if run := h.claim().ServingRun(); run != 0 {
		t.Fatalf("the claim serves run %d after the re-send was refused, want none", run)
	}
}

// The answer to a prompt this machine gave up on can arrive after the task has been sent again: a
// send verifies the workspace and adopts it before it writes its frame, so a failure answering
// the earlier prompt has a real window to land in. That answer is about the prompt it named, not
// about the send that has replaced it — acting on it would rotate the id under that send, whose
// own acknowledgement would then read as stale, the task would be prompted a third time, and the
// turn that ran it would have nothing to retire it.
func TestAnAnswerToAGivenUpPromptNeitherMovesNorChargesTheTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(base + 1)[base]
	h.advance(2 * testRPC)

	// The sweep sends the task again under its new id.
	h.observe(runtime.Alive)
	resent := h.pending()
	if prompts := h.prompts(); len(prompts) != base+2 || prompts[base+1].DeliveryID != resent.ID {
		t.Fatalf("prompts = %+v, want the task sent again under %s", prompts, resent.ID)
	}
	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: "the model provider refused the request"})

	if p := h.pending(); p.ID != resent.ID {
		t.Fatalf("pending id = %s after the old prompt's refusal, want the send in flight's %s", p.ID, resent.ID)
	}
	if budgets := h.claim().Budgets; budgets != (Budgets{}) {
		t.Fatalf("budgets = %+v, want the bound's charge ended by the answer and nothing charged for it", budgets)
	}
}

// A refusal of the prompt the bound gave up on is emitted before the next send reaches the
// connection, but it reaches the machine by a longer road — the listener, the daemon's pump, the
// claim's inbox — than the next send's acknowledgement, which the send posts itself. Handled
// after that acknowledgement, it must not clear the mark the acknowledgement set: a first task
// whose turn then starts late would have its completion attributed to no run.
func TestAnOldRefusalHandledAfterTheNextSendsAcknowledgementLeavesItsMark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(base + 1)[base]
	h.advance(2 * testRPC)

	// The next send goes out and is acknowledged.
	h.observe(runtime.Alive)
	acknowledged := h.pending()
	if acknowledged.DeliveredAt.IsZero() || acknowledged.ID == first.DeliveryID {
		t.Fatalf("pending after the next send = %+v, want it acknowledged under a new id", acknowledged)
	}

	// The refusal of the first prompt is handled only now.
	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: "the model provider refused the request"})

	if p := h.pending(); p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the old refusal = %+v, want the acknowledged send's mark kept", p)
	}
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("the claim serves run %d, want the acknowledged task's 7", run)
	}
}

// The same holds across a relaunch: a refusal the old process emitted can still be in the claim's
// inbox when the new process is sent the task and acknowledges it. The new process's
// acknowledgement takes the mark over, so the old prompt's refusal names a prompt that no longer
// holds it; a relaunch itself leaves the mark alone.
func TestAnOldProcessesRefusalLeavesTheNewSendsMark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(base + 1)[base]
	h.advance(2 * testRPC)

	h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator})
	h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
	h.reach(StateReady)
	h.observe(runtime.Alive)
	if p := h.pending(); p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the relaunched send = %+v, want it acknowledged", p)
	}

	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: "the model provider refused the request"})

	if p := h.pending(); p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the old process's refusal = %+v, want the new send's mark kept", p)
	}
}

// A re-send can start and never be acknowledged: its adopt step fails, the transport loses it, or
// the agent refuses it on arrival — also after its turn confirmed it while it was in flight, and
// also as the first send of a relaunched process. None of those marks the task, so the mark still
// standing is the one the given-up prompt's acknowledgement set — and that prompt's refusal,
// whenever it lands, says the prompt never ran. It must clear the mark, or a completion from the
// next turn of a claim serving no run is credited to a task nobody read. Nothing on the way —
// a confirmation, a relaunch — may drop the record of which prompt set the mark.
//
// The turn that starts with the re-send in flight is taken for the given-up prompt's own, which
// is still outstanding (Machine.outstanding): the pinned Oh My Pi runs one admitted prompt at a
// time, so the session's next turn is that prompt's, and the lost re-send takes back no
// confirmation of it (refused). The given-up prompt's refusal is what says that turn was not its
// own, and it takes the confirmation back with the mark.
func TestAnUnacknowledgedResendLeavesTheGivenUpPromptsRefusalToClearTheMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		identity bool
		// confirmed is the re-send's turn starting while it is in flight, which the given-up
		// prompt still outstanding keeps confirmed until that prompt's refusal.
		confirmed bool
		resend    func(h *harness)
	}{
		{name: "the re-send's adopt step fails", identity: true, resend: func(h *harness) {
			h.rt.FailAdoptWorkingCopy(errBoom)
			h.observe(runtime.Alive)
		}},
		{name: "the transport loses the re-send", resend: func(h *harness) {
			h.conn.FailPrompt(errBoom)
			h.observe(runtime.Alive)
		}},
		{name: "the agent refuses the re-send on arrival", resend: func(h *harness) {
			h.conn.RefusePrompt("the model provider refused the request")
			h.observe(runtime.Alive)
		}},
		{name: "the re-send's turn confirms it in flight, then the send is lost", confirmed: true, resend: func(h *harness) {
			gated := newGatedConn()
			gated.Conn.FailPrompt(errBoom)
			h.conns.Register(testToken, gated)
			if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
				h.t.Fatal(err)
			}
			waitFor(h.t, "the re-send", gated.entered)
			if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
				h.t.Fatal(err)
			}
			gated.release <- struct{}{}
			h.m.Wait()
		}},
		{name: "a relaunch, then the new process's send is lost", resend: func(h *harness) {
			h.conn.FailPrompt(errBoom)
			h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator})
			h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
			h.reach(StateReady)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if tc.identity {
				// A send adopts the role's identity before it writes its frame; the first send's
				// adopt succeeds and the re-send's fails.
				h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
					return runtime.GitIdentity{Name: "legion-tester[bot]", Email: "t@example.invalid"}, nil
				}
				h.restart()
			}
			h.reach(StateReady)
			base := len(h.prompts())
			// A phase task, since one of these re-sends is its adoption of the working copy
			// failing, and only a phase task adopts one (adopts).
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
			first := h.wantPrompts(base + 1)[base]
			h.advance(2 * testRPC)

			tc.resend(h)
			if p := h.pending(); p.DeliveredAt.IsZero() || p.ConfirmedAt.IsZero() == tc.confirmed {
				t.Fatalf("pending after the lost re-send = %+v, want it under the given-up prompt's mark, confirmed %v", p, tc.confirmed)
			}

			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: "the model provider refused the request"})

			if p := h.pending(); !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
				t.Fatalf("pending after the given-up prompt's refusal = %+v, want its read mark and any confirmation gone", p)
			}
			if run := h.claim().ServingRun(); run != 0 {
				t.Fatalf("the claim serves run %d, want none: nobody read the task", run)
			}
		})
	}
}

// A refusal arrives once, so what it establishes about the task holds in memory even when the
// write recording it fails: settle and ServingRun read the claim as memory holds it, and nothing
// will take the task back a second time. A busy refusal leaves the task unconfirmed, so the end of
// the notice's turn that confirmed it does not retire it as served; it is sent again instead.
func TestABusyRefusalWhoseWriteFailsLeavesTheTaskToBeSentAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	sent := h.wantPrompts(1)[0].DeliveryID
	h.must(StreamTurnStart{Claim: testToken})

	h.store.fail("PutDelivery", errBoom)
	if err := h.handle(StreamLateRefusal{Claim: testToken, DeliveryID: sent, Error: busyWords, Outcome: runtime.OutcomeAgentBusy}); err == nil {
		t.Fatal("the refusal reported success with the delivery write failing")
	}
	h.store.fail("PutDelivery", nil)
	h.must(StreamTurnEnd{Claim: testToken})

	if p := h.claim().Pending; p == nil || h.claim().ServingGeneration != 0 {
		t.Fatalf("after the notice's turn: pending %+v serving run %d, want the task kept and no run served",
			p, h.claim().ServingGeneration)
	}
	h.wantPrompts(2)
}

// An idle refusal says the agent never read the task, so the task loses its read mark in memory
// even when the write recording that fails: a claim serving no run must not have a completion
// credited to a task it refused (ServingRun).
func TestAnIdleRefusalWhoseWriteFailsDropsTheReadMark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	sent := h.wantPrompts(1)[0].DeliveryID

	h.store.fail("PutDelivery", errBoom)
	if err := h.handle(StreamLateRefusal{Claim: testToken, DeliveryID: sent, Error: "the model provider refused the request"}); err == nil {
		t.Fatal("the refusal reported success with the delivery write failing")
	}

	if p := h.pending(); !p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the refusal = %+v, want the read mark gone", p)
	}
	if run := h.claim().ServingRun(); run != 0 {
		t.Fatalf("ServingRun() = %d after the refusal, want 0", run)
	}
}

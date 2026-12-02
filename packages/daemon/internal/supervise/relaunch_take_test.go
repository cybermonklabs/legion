package supervise

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func heldTakeAtRelaunch(t *testing.T, task string, set ...func(*Deps)) (*takeHarness, string) {
	t.Helper()
	c := queuedClaim()
	c.Generation = 1
	c.EndedWork = EndedWork{At: epoch, Cause: endDisplaced, Generation: 1, Turn: true,
		Background: true, Kinds: []string{"subagent"}, Reported: true}
	h := newTakeHarnessOf(t, c, set...)
	h.reach(StateRegistered)
	h.must(RequestDeliver{Claim: h.token, Task: task, Generation: 5})
	if p := h.pending(); p.Interrupted {
		t.Fatalf("the relaunched claim holds %+v, want a task no cut turn took back", p)
	}
	return h, relaunchSentence(c.EndedWork, true) + "\n\n" + task
}

// An operator's suspension of a claim whose take awaits its turn takes that take back under its
// number (suspended, takeBackUnstarted), as a retirement does: the stopped process never ran the
// take's text. A relaunched worker's take of its task is answered behind the untold record of
// launch 1 (heldAtRelaunch), which it tells; the process then reports a job of its own, and the
// operator suspends the claim before any turn of the take starts. The suspension gives the telling
// back and records what it ended joined with launch 1's record (untellUnstarted, joined), and the
// task waits untaken, in the store as in memory. The resumed process's take is decided afresh:
// accepted with the joined record's sentence in front of the task — the suspension's cause,
// launch 1's subagent and the job — and it tells that record, once: the task after it carries
// nothing.
//
// The negative control is the take-back reverted (suspended's takeBackUnstarted): the resumed
// process's take is then answered from the record with the text launch 1's sentence gave it, which
// names no suspension, and the joined record is still untold after it.
func TestARelaunchSentenceIsToldOnceWhenASuspensionTakesBackATakeAwaitingItsTurn(t *testing.T) {
	const task = "implement the plan"
	h, want := heldTakeAtRelaunch(t, task)
	h.ready()
	first := h.wantPrompts(1)[0]
	if first.Message != want {
		t.Fatalf("the take at the ready was answered %q, want %q", first.Message, want)
	}
	h.wantEndedTold(true, first.DeliveryID, "at the accepted take")
	h.reportActivity("async-job")
	stopped := h.generation()

	h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator, Reason: "the operator is draining the daemon"})

	h.wantState(StateSuspended)
	if p := h.pending(); p.ID != first.DeliveryID || p.Number != first.Number || p.taken() {
		t.Fatalf("the suspended claim holds %+v, want task %d taken back under its id %s", p, first.Number, first.DeliveryID)
	}
	if stored, held := h.store.delivery(testToken); !held || stored.taken() || stored.Number != first.Number {
		t.Fatalf("the store holds %+v (held %v), want task %d taken back", stored, held, first.Number)
	}
	if back := h.records.of(takenBackLiteral); len(back) != 1 {
		t.Fatalf("logged %d take-backs, want one", len(back))
	} else if cause, _ := back[0].attr("cause"); cause.String() != takenBackSuspended {
		t.Fatalf("the take-back names cause %q, want %q", cause, takenBackSuspended)
	}
	cause := endSuspended(SuspendedByOperator)
	ended := h.claim().EndedWork
	if ended.Generation != stopped || ended.Cause != cause || !ended.Tells() ||
		!slices.Contains(ended.Kinds, "subagent") || !slices.Contains(ended.Kinds, "async-job") {
		t.Fatalf("the suspension recorded %+v, want an untold record of launch %d under %q joined with launch 1's subagent", ended, stopped, cause)
	}

	h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
	h.relaunched()

	again := h.wantPrompts(2)[1]
	if again.DeliveryID != first.DeliveryID || again.Number != first.Number {
		t.Fatalf("the resumed process took %+v, want task %d again", again, first.Number)
	}
	if want := relaunchSentence(h.claim().EndedWork, true) + "\n\n" + task; again.Message != want {
		t.Fatalf("the resumed process's take was answered %q, want %q", again.Message, want)
	}
	wantSays(t, again.Message, "Your previous process ended because "+cause+".", "Each subagent and each background job")
	h.wantEndedTold(true, again.DeliveryID, "at the resumed process's take")

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	h.must(RequestDeliver{Claim: testToken, Task: "review it", Generation: 5})
	if next := h.prompts()[len(h.prompts())-1]; next.Message != "review it" {
		t.Fatalf("the take of the task after the told one was answered %q, want it as it was queued", next.Message)
	}
	told := 0
	for _, p := range h.prompts() {
		if strings.Contains(p.Message, "ended because "+cause+".") {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("%d takes carried the suspension's record, want one: %+v", told, h.prompts())
	}
}

// The record is told by an accepted take whose text carried it, and only there. A take a hold
// refused carried nothing: the relaunched agent is in a turn of its own when its worker asks, so
// the record is still untold, and the take after that turn's end carries it and tells it. A take
// accepted before a daemon restart told it in the take's own write, so the restarted daemon reads
// it told, and the take sent again is answered from the record and marks nothing again. Either
// way the task after the told one carries nothing.
func TestARelaunchSentenceIsToldOnlyAtAnAcceptedTake(t *testing.T) {
	const task = "implement the plan"

	t.Run("a take a hold refused", func(t *testing.T) {
		h := newTakeHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: task, Generation: 5})
		h.must(StreamTurnStart{Claim: testToken})
		h.observe(runtime.Gone)
		h.manualTakes()
		h.relaunched()

		// The relaunched agent is in a turn of its own when its worker asks to take the task.
		h.must(StreamTurnStart{Claim: testToken})
		h.wantRefused(HoldInTurn)
		h.wantEndedTold(false, "", "after the take a hold refused")

		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		want := relaunchSentence(h.claim().EndedWork, true) + "\n\n" + task
		if got := h.mustTake(); got != want {
			t.Fatalf("the take after the agent's own turn was answered %q, want %q: nobody read the sentence", got, want)
		}
		h.wantEndedTold(true, h.pending().ID, "at the accepted take")

		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamTurnEnd{Claim: testToken})
		h.must(RequestDeliver{Claim: testToken, Task: "review it", Generation: 5})
		if next := h.mustTake(); next != "review it" {
			t.Fatalf("the take of the task after the told one was answered %q, want it as it was queued", next)
		}
	})

	t.Run("a take accepted before a daemon restart", func(t *testing.T) {
		h := newTakeHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: task, Generation: 5})
		h.must(StreamTurnStart{Claim: testToken})
		h.observe(runtime.Gone)
		h.relaunched()
		first := h.wantPrompts(2)[1]
		h.wantEndedTold(true, first.DeliveryID, "at the accepted take")

		h.restart()
		h.connect()
		h.wantEndedTold(true, first.DeliveryID, "after the restart read the claim back")
		if again := h.mustTake(); again != first.Message {
			t.Fatalf("the take sent again after the restart was answered %q, want the text the first answer carried, %q", again, first.Message)
		}
		h.wantEndedTold(true, first.DeliveryID, "after the take sent again")

		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamTurnEnd{Claim: testToken})
		h.must(RequestDeliver{Claim: testToken, Task: "review it", Generation: 5})
		if next := h.prompts()[len(h.prompts())-1]; next.Message != "review it" {
			t.Fatalf("the take of the task after the told one was answered %q, want it as it was queued", next.Message)
		}
	})
}

// The second wait gives back what the take told (turnStartBoundOver, takeBack, giveBackTake): a
// relaunched worker's take of its task is answered behind the record's sentence, which tells the
// record by that delivery, and no turn of the take starts within the second bound. The worker is
// charged, the task is taken back under its number, and the record goes back to untold, in the
// store as in memory, since no turn ran the take's text. The value is written again, and the take
// after it carries the sentence again and tells it again.
func TestARelaunchSentenceIsGivenBackWhenTheSecondWaitTakesTheTakeBack(t *testing.T) {
	const task = "implement the plan"
	h, want := heldTakeAtRelaunch(t, task, withWaits)
	h.manualTakes()
	h.ready()
	if got := h.mustTake(); got != want {
		t.Fatalf("the take at the ready was answered %q, want %q", got, want)
	}
	taken := h.pending()
	h.wantEndedTold(true, taken.ID, "at the accepted take")

	h.advance(turnStartBound)

	h.wantCharges(WaitTurnStart)
	if p := h.pending(); p.taken() || p.ID != taken.ID || p.Number != taken.Number {
		t.Fatalf("pending %+v after the second bound, want task %d taken back under its id", p, taken.Number)
	}
	h.wantEndedTold(false, "", "after the second wait took the take back")
	if lines := h.logs.lines("the take that told the agent what became of its earlier work was taken back",
		"task="+strconv.FormatUint(taken.Number, 10)); len(lines) != 1 {
		t.Errorf("logged %q, want one line of the telling given back, naming task %d", lines, taken.Number)
	}

	if again := h.mustTake(); again != want {
		t.Fatalf("the take after the second wait was answered %q, want %q: nobody read the sentence", again, want)
	}
	h.wantEndedTold(true, taken.ID, "at the take after the give-back")
	h.must(StreamTurnStart{Claim: testToken})
	h.wantEndedTold(true, taken.ID, "once that take's turn began")
}

// A let-go of a take whose turn has not started gives back what that take told (recordEnd's
// untellUnstarted, interrupted's giveBackTake): the worker never ran the take's text. A relaunched
// claim holds a task behind the untold record of launch 1, which cut off a turn and a subagent
// with it (heldAtRelaunch), and the take its worker makes at the ready tells that record by its
// delivery; the process reports a job of its own. Then, before any turn of the take starts, the
// process dies (died, which records the end before it takes the task back) or a stale address
// replaces it (repoint, through replaceProcess and replaceNow, which takes the task back first and
// writes launch 1's record untold with the delivery). Each way launch 1's record goes back to
// untold, the let-go's own record joins it (recordEnd, joined) — never of the task's turn, since
// no turn of the take ran (EndedWork.TaskTurn) — and the task is taken again naming launch 1's
// subagent beside the job. The control is the take's turn run and the task finished by the report
// of it before the same let-go of the idle process: launch 1's record stays told by that delivery
// until the let-go's record replaces it as a record of launch 2 alone, which the daemon's own
// delivery then tells.
func TestARelaunchSentenceIsToldAgainWhenATakeWhoseTurnHasNotStartedIsCutOff(t *testing.T) {
	const task = "implement the plan"
	for _, end := range []struct {
		name  string
		cause string
		// takesBackFirst is whether the end takes the task back before it records what it ended,
		// so the take-back writes launch 1's record untold with the delivery (interrupted).
		takesBackFirst bool
		// cut lets the process go.
		cut func(h *takeHarness)
	}{
		{name: "the process dies", cause: endDied(deathCause(runtime.Observation{Kind: runtime.Gone})),
			cut: func(h *takeHarness) { h.observe(runtime.Gone) }},
		{name: "a stale address replaces the process", cause: endRepointed, takesBackFirst: true,
			cut: func(h *takeHarness) { h.observe(runtime.StaleAddress) }},
	} {
		for _, take := range []struct {
			name string
			// ran is the take's turn run and the task finished by the report of it before the
			// let-go.
			ran bool
		}{
			{name: "with the take's turn not started"},
			{name: "once the take's turn ran and its report finished the task", ran: true},
		} {
			t.Run(end.name+" "+take.name, func(t *testing.T) {
				// joins is whether the let-go gives the take's telling back: its turn had not
				// started.
				joins := !take.ran
				h, _ := heldTakeAtRelaunch(t, task)
				earlier := h.claim().EndedWork.Generation
				h.ready()
				id := h.wantPrompts(1)[0].DeliveryID
				if p := h.pending(); p.ID != id || !p.awaitsStart() {
					t.Fatalf("pending after the ready = %+v, want the take of %s accepted and its turn to come", p, id)
				}
				h.wantEndedTold(true, id, "at the accepted take")
				if take.ran {
					h.must(StreamTurnStart{Claim: testToken})
					h.must(StreamTurnEnd{Claim: testToken})
					if p := h.claim().Pending; p != nil {
						t.Fatalf("pending after the report of the take's turn = %+v, want the task finished", p)
					}
					h.wantEndedTold(true, id, "once the report of the take's turn finished the task")
				}
				h.reportActivity("async-job")
				cutOff, from := h.generation(), len(h.store.history())

				end.cut(h)

				for where, got := range map[string]EndedWork{"the machine": h.claim().EndedWork, "the store": h.store.load(h.token).EndedWork} {
					if got.Generation != cutOff || got.Cause != end.cause || got.TaskTurn || got.Told || got.ToldBy != "" {
						t.Fatalf("%s records the let-go's end as %+v, want an untold record of launch %d under %q, of no task's turn", where, got, cutOff, end.cause)
					}
					if joined := slices.Contains(got.Kinds, "subagent"); joined != joins {
						t.Fatalf("%s records the kinds %v; launch %d's subagent joined in = %v, want %v", where, got.Kinds, earlier, joined, joins)
					}
					if !slices.Contains(got.Kinds, "async-job") {
						t.Fatalf("%s records the kinds %v, want the job launch %d reported", where, got.Kinds, cutOff)
					}
				}
				untoldWrite := false
				for i, put := range h.store.history()[from:] {
					if e := put.EndedWork; e.Generation == earlier {
						if joins == e.Told || (!joins && e.ToldBy != id) {
							t.Errorf("claim write %d from the let-go on holds launch %d's record as %+v, want it told=%v", i, earlier, e, !joins)
						}
						untoldWrite = untoldWrite || !e.Told
					}
				}
				if want := joins && end.takesBackFirst; untoldWrite != want {
					t.Errorf("a claim write holds launch %d's record untold = %v, want %v: the take-back that runs first writes it with the delivery", earlier, untoldWrite, want)
				}

				h.relaunched()
				prompts := h.prompts()
				again := prompts[len(prompts)-1]
				if joins {
					if p := h.pending(); p.ID != id || p.Interrupted {
						t.Fatalf("the relaunched claim holds %+v, want the task %s again, with no note of an interruption: no turn of its take ran", p, id)
					}
					if want := relaunchSentence(h.claim().EndedWork, true) + "\n\n" + task; again.Message != want {
						t.Fatalf("the task was taken again as %q, want %q", again.Message, want)
					}
				} else if want := RelaunchSentence(h.claim().EndedWork); !relaunchTask(again.DeliveryID) || again.Message != want {
					t.Fatalf("the relaunched claim holding no task took %+v, want the daemon's own delivery of %q", again, want)
				}
				if names := strings.Contains(again.Message, "Each subagent"); names != joins {
					t.Fatalf("the take after the relaunch names launch %d's subagent = %v, want %v: %q", earlier, names, joins, again.Message)
				}
			})
		}
	}
}

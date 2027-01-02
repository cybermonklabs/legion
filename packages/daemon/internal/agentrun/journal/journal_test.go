package journal

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/launcherwire"
)

var start = time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)

func launch(number uint64) Launch {
	return Launch{Issue: "TEST-1", Task: "implement", Attempt: "attempt-1", Number: number, BindingID: fmt.Sprintf("binding-%d", number)}
}

type rig struct {
	*Journal
	t   *testing.T
	dir string
	at  time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, dir: t.TempDir(), at: start}
	r.reopen()
	r.must(r.SetConversation(Conversation{ID: "conversation-1", Directory: "/work"}))
	return r
}

func (r *rig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) reopen() {
	r.t.Helper()
	if r.Journal != nil {
		r.must(r.Close())
	}
	opened, err := Open(r.dir, func() time.Time { return r.at })
	r.must(err)
	opened.disk.sync = noSync
	r.Journal = opened
}

func (r *rig) begin(message string) string {
	r.t.Helper()
	turn, err := r.BeginTurn(KindWork, message, "", 0, false, true)
	r.must(err)
	return turn.ID
}

func (r *rig) compact() string {
	r.t.Helper()
	turn, err := r.BeginTurn(KindCompact, "", "", 0, false, true)
	r.must(err)
	return turn.ID
}

func (r *rig) steer(message, actor string) string {
	r.t.Helper()
	sent, err := r.Steer(message, actor, 2, nil)
	r.must(err)
	return sent
}

func (r *rig) busy(message string) {
	r.t.Helper()
	_, err := r.Busy(message)
	r.must(err)
}

func (r *rig) end(turn string, reason launcherwire.EndReason, keys ...string) End {
	r.t.Helper()
	end, err := r.EndTurn(turn, Ending{Reason: reason}, keys)
	r.must(err)
	return end
}

func (r *rig) fail(turn string, nextTry time.Time) End {
	r.t.Helper()
	end, err := r.EndTurn(turn, Ending{Reason: launcherwire.EndReasonFailed, NextTry: nextTry}, nil)
	r.must(err)
	return end
}

func (r *rig) wantMessage(when, message string, want Message) {
	r.t.Helper()
	stateOf := func(j *Journal) Message {
		got := j.Message(message)
		got.Sent, got.Conversation, got.Dropped, got.Went = nil, "", false, time.Time{}
		return got
	}
	if got := stateOf(r.Journal); !reflect.DeepEqual(got, want) {
		r.t.Errorf("%s: %s is %+v, want %+v", when, message, got, want)
	}
	reopened, err := Open(copyOf(r.t, r.dir), func() time.Time { return r.at })
	r.must(err)
	if got := stateOf(reopened); !reflect.DeepEqual(got, want) {
		r.t.Errorf("%s, opened again: %s is %+v, want %+v", when, message, got, want)
	}
	r.must(reopened.Close())
}

func (r *rig) wantSaved(when string, end End, want ...string) {
	r.t.Helper()
	if !slices.Equal(end.Saved, want) {
		r.t.Errorf("%s: the end has the keys %q, want %q", when, end.Saved, want)
	}
}

func turnsOf(ends []End) []string {
	var turns []string
	for _, end := range ends {
		turns = append(turns, end.Turn)
	}
	return turns
}

func TestTheRecordsAreThereAfterAReopen(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.must(r.NewRun("run-1"))
	begun, err := r.BeginTurn(KindWork, "message-1", "", 0, false, true)
	r.must(err)
	r.busy("message-2")
	r.reopen()

	if got, known := r.Conversation(); !known || got != (Conversation{ID: "conversation-1", Directory: "/work"}) {
		t.Errorf("Conversation = %+v, %v", got, known)
	}
	want := Turn{ID: begun.ID, Conversation: "conversation-1", Run: "run-1", Started: start, Kind: KindWork,
		Message: "message-1", Busy: []string{"message-2"}}
	if got, open := r.OpenTurn(); !open || !reflect.DeepEqual(got, want) {
		t.Errorf("OpenTurn = %+v, %v, want %+v", got, open, want)
	}

	r.at = start.Add(time.Minute)
	retryable := true
	ending := Ending{Reason: launcherwire.EndReasonFailed, Model: "model-1", CostUSD: 0.25,
		Error:    TurnError{Code: "overloaded", Message: "try later", Retryable: &retryable, RetryAt: start.Add(time.Hour)},
		Launches: []Launch{launch(2), launch(3)}, Silent: new(launch(3))}
	_, err = r.EndTurn(begun.ID, ending, []string{"report-1"})
	r.must(err)
	r.reopen()

	if _, open := r.OpenTurn(); open {
		t.Error("the turn is open after its end")
	}
	wantEnd := End{Turn: begun.ID, Number: 1, Conversation: "conversation-1", Run: "run-1", Ending: ending, At: r.at,
		Saved: []string{"report-1"}}
	if got, known := r.LastEnd(); !known || !reflect.DeepEqual(got, wantEnd) {
		t.Errorf("LastEnd = %+v, %v, want %+v", got, known, wantEnd)
	}
}

func TestAHeldJobStaysUntilItIsReleasedOrTheConversationChanges(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	want := func(when string, want ...Held) {
		t.Helper()
		if got := r.Held(); !slices.Equal(got, want) {
			t.Errorf("%s: Held = %+v, want %+v", when, got, want)
		}
	}
	first := Held{ID: "job:call_1", Name: "command `make`", State: HeldRuns}
	second := Held{ID: "job:call_2", Name: `subagent "Look" (thread-2)`, State: HeldStopped}
	third := Held{ID: "job:call_3", Name: strings.Repeat("é", 300), State: HeldEnded}
	r.must(r.Runs([]Held{{ID: "job:call_0", Name: "command `ls`", State: HeldRuns}, first}))
	r.must(r.Hold(second, third))
	r.must(r.Runs([]Held{first}))
	third.Name = strings.Repeat("é", 200)
	r.reopen()
	want("after a reopen", first, second, third)
	first.State = HeldEnded
	r.must(r.Hold(first))
	r.must(r.Runs([]Held{{ID: "job:call_1", Name: "command `make`", State: HeldRuns}}))
	r.must(r.Runs(nil))
	want("after a job that ran has ended", first, second, third)
	r.must(r.Hold(second))
	r.Held()[0] = Held{ID: "changed"}
	want("after a change of an answer", first, second, third)
	r.must(r.Release("job:call_1", "job:call_3"))
	r.reopen()
	want("after a release", second)
	r.must(r.SetConversation(Conversation{ID: "conversation-1", Directory: "/work"}))
	want("after the same conversation again", second)
	r.must(r.SetConversation(Conversation{ID: "conversation-2", Directory: "/work"}))
	want("in a new conversation, where the job is not known")
}

func TestTheCallerCannotChangeTheJournalThroughAnAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	before := r.end(r.begin(""), launcherwire.EndReasonCompleted)
	turn := r.begin("")
	r.busy("message-1")
	open, _ := r.OpenTurn()
	open.Busy[0] = "changed"
	if got, _ := r.OpenTurn(); !slices.Equal(got.Busy, []string{"message-1"}) {
		t.Errorf("the open turn has busy %q", got.Busy)
	}
	retryable := true
	last, err := r.EndTurn(turn, Ending{Reason: launcherwire.EndReasonFailed, Error: TurnError{Retryable: &retryable},
		Launches: []Launch{launch(1)}, Silent: new(launch(1))}, []string{"report-1"})
	r.must(err)
	r.reopen()
	newest, known := r.LastEnd()
	later, after := r.EndsAfter(before.Turn)
	if !known || !after || len(later) != 1 {
		t.Fatalf("LastEnd = %+v, %v, and EndsAfter = %q, %v, want the failed end from both", newest, known, turnsOf(later), after)
	}
	for _, end := range append(later, last, newest, r.Unconfirmed()[1]) {
		end.Saved[0] = "changed"
		*end.Error.Retryable = false
		end.Launches[0], *end.Silent = launch(2), launch(2)
	}
	if end := r.Unconfirmed()[1]; !slices.Equal(end.Saved, []string{"report-1"}) || !*end.Error.Retryable || end.Launches[0] != launch(1) || *end.Silent != launch(1) {
		t.Errorf("the end is %+v, with retryable %v and silent %+v", end, *end.Error.Retryable, *end.Silent)
	}
}

func TestOneOfManyTurnsStarts(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	const requests = 8
	errs := make([]error, requests)
	var asked sync.WaitGroup
	for i := range requests {
		asked.Go(func() { _, errs[i] = r.BeginTurn(KindWork, fmt.Sprintf("message-%d", i), "", 0, false, true) })
	}
	asked.Wait()
	started := 0
	for i, err := range errs {
		message := r.Message(fmt.Sprintf("message-%d", i))
		switch {
		case err == nil:
			started++
			if open, _ := r.OpenTurn(); message.State != MessageOwed || message.Turn != open.ID {
				t.Errorf("the message of the turn is %+v, and the open turn is %s", message, open.ID)
			}
		case !errors.Is(err, ErrTurnOpen):
			t.Errorf("BeginTurn = %v, want ErrTurnOpen", err)
		case !reflect.DeepEqual(message, Message{}):
			t.Errorf("the message of a refused turn is %+v", message)
		}
	}
	if started != 1 {
		t.Errorf("%d turns started, want 1", started)
	}
}

func TestATurnNeedsAConversation(t *testing.T) {
	t.Parallel()
	r := &rig{t: t, dir: t.TempDir(), at: start}
	r.reopen()
	if _, err := r.BeginTurn(KindWork, "message-1", "", 0, false, true); !errors.Is(err, ErrNoConversation) {
		t.Errorf("BeginTurn = %v, want ErrNoConversation", err)
	}
}

func TestOnlyTheOpenTurnChanges(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ended := r.begin("")
	r.end(ended, launcherwire.EndReasonCompleted)
	for name, change := range map[string]func() error{
		"Stop":   func() error { return r.Stop(ended) },
		"Cancel": func() error { return r.Cancel(ended, Overdue{Name: ModelCall}) },
		"EndTurn": func() error {
			_, err := r.EndTurn(ended, Ending{Reason: launcherwire.EndReasonFailed}, nil)
			return err
		},
		"Busy": func() error { _, err := r.Busy("message-1"); return err },
	} {
		if err := change(); !errors.Is(err, ErrNotOpen) {
			t.Errorf("%s with no open turn = %v, want ErrNotOpen", name, err)
		}
	}
	running := r.begin("")
	if err := r.Stop(ended); !errors.Is(err, ErrNotOpen) {
		t.Errorf("Stop of an earlier turn = %v, want ErrNotOpen", err)
	}
	if _, err := r.EndTurn(ended, Ending{Reason: launcherwire.EndReasonFailed}, nil); !errors.Is(err, ErrNotOpen) {
		t.Errorf("EndTurn of an earlier turn = %v, want ErrNotOpen", err)
	}
	if open, _ := r.OpenTurn(); open.ID != running || open.Stopped {
		t.Errorf("the open turn is %+v", open)
	}
	r.wantMessage("after a refused busy", "message-1", Message{})
}

func TestAMessageStaysStoppedAfterASecondStop(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first := r.begin("message-1")
	r.busy("message-2")
	r.must(r.Stop(first))
	r.wantMessage("after the first stop", "message-1", Message{State: MessageStopped, Turn: first})
	r.wantMessage("after the first stop", "message-2", Message{State: MessageStopped})
	r.end(first, launcherwire.EndReasonStopped)
	r.wantMessage("after the end of the first turn", "message-2", Message{State: MessageStopped})

	second := r.beginUnasked("message-3")
	r.wantMessage("in the second turn", "message-1", Message{State: MessageStopped, Turn: first})
	r.must(r.Asked(second))
	r.wantMessage("when the model is asked", "message-1", Message{State: MessageOwed, Turn: first})
	r.wantMessage("when the model is asked", "message-2", Message{State: MessageOwed})
	r.must(r.Stop(second))
	r.wantMessage("after the second stop", "message-1", Message{State: MessageStopped, Turn: first})
	r.must(r.Asked(second))
	r.wantMessage("after a request that came behind the second stop", "message-2", Message{State: MessageStopped})
	r.end(second, launcherwire.EndReasonStopped)

	third := r.begin("message-2")
	r.wantMessage("in its own turn", "message-2", Message{State: MessageOwed, Turn: third})
	r.must(r.Shown(third, "message-2"))
	r.wantMessage("shown in its own turn", "message-2", Message{State: MessageStarted, Turn: third, Proof: launcherwire.ProofTurn})
}

func TestAStoppedMessageIsOwedAfterATurnThatNobodyStopped(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first := r.begin("")
	r.busy("message-1")
	r.must(r.Stop(first))
	r.end(first, launcherwire.EndReasonStopped)
	r.end(r.begin("message-2"), launcherwire.EndReasonCompleted)
	r.wantMessage("after a later turn", "message-1", Message{State: MessageOwed})
}

func TestAStopTouchesNoLaterMessage(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turn := r.begin("message-1")
	r.must(r.Stop(turn))
	r.busy("message-2")
	r.wantMessage("after the stop", "message-2", Message{State: MessageOwed})
	r.must(r.Stop(turn))
	r.wantMessage("after the same stop again", "message-2", Message{State: MessageOwed})
	r.end(turn, launcherwire.EndReasonStopped)
	r.wantMessage("after the end", "message-2", Message{State: MessageOwed})
}

func TestAStopLeavesTheMessageOfAnInterruptedTurn(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	interrupted := r.begin("message-1")
	r.end(interrupted, launcherwire.EndReasonInterrupted)
	r.must(r.Stop(r.begin("message-2")))
	r.wantMessage("after the stop of another turn", "message-1", Message{State: MessageOwed, Turn: interrupted})
}

func TestAStopHoldsBackAWaitingMessageWhoseOwnTurnWasInterrupted(t *testing.T) {
	t.Parallel()
	waits := map[string]func(r *rig){
		"the launcher answered busy for it": func(r *rig) {
			turn := r.begin("message-2")
			r.busy("message-1")
			r.end(turn, launcherwire.EndReasonCompleted)
		},
		"an earlier stop held it back": func(r *rig) {
			turn := r.begin("message-1")
			r.must(r.Stop(turn))
			r.end(turn, launcherwire.EndReasonStopped)
		},
	}
	for why, wait := range waits {
		t.Run(why, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			wait(r)
			own := r.begin("message-1")
			r.end(own, launcherwire.EndReasonInterrupted)
			r.wantMessage("after its own turn was interrupted", "message-1", Message{State: MessageOwed, Turn: own})
			r.must(r.Stop(r.begin("message-3")))
			r.wantMessage("after the stop of a later turn", "message-1", Message{State: MessageStopped, Turn: own})
		})
	}
}

func (r *rig) beginForClient(message string) string {
	r.t.Helper()
	turn, err := r.BeginTurn(KindWork, message, "", 2, true, true)
	r.must(err)
	return turn.ID
}

// beginUnasked begins the turn of a message of a client in a program that says when it asks the model.
func (r *rig) beginUnasked(message string) string {
	r.t.Helper()
	turn, err := r.BeginTurn(KindWork, message, "", 2, true, false)
	r.must(err)
	return turn.ID
}

func TestTheEndOfATurnDecidesOnTheMessagesOfClients(t *testing.T) {
	t.Parallel()
	for reason, want := range map[launcherwire.EndReason][3]Message{
		launcherwire.EndReasonCompleted:   {{State: MessageStarted, Proof: launcherwire.ProofTurn}, {State: MessageOwed, Alone: true}, {State: MessageOwed}},
		launcherwire.EndReasonInterrupted: {{State: MessageOwed, Lost: 1}, {State: MessageOwed, Lost: 1}, {State: MessageOwed}},
		launcherwire.EndReasonFailed:      {{State: MessageOwed}, {State: MessageOwed}, {State: MessageOwed}},
		launcherwire.EndReasonStopped:     {{State: MessageStopped}, {State: MessageStopped}, {State: MessageStopped}},
	} {
		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			end := func(turn string) {
				if reason == launcherwire.EndReasonStopped {
					r.must(r.Stop(turn))
				}
				r.end(turn, reason)
			}
			order := r.begin("order")
			end(order)
			want[2].Turn = order
			r.wantMessage("after the end", "order", want[2])

			turn := r.beginForClient("own")
			r.steer("inside", "")
			end(turn)
			want[0].Turn, want[1].Turn = turn, turn
			r.wantMessage("after the end", "own", want[0])
			r.wantMessage("after the end", "inside", want[1])
		})
	}
}

func TestTheTurnsThatAMessageLostAreCounted(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for lost := range 3 {
		turn := r.beginForClient("message-1")
		r.wantMessage("in a new turn", "message-1", Message{State: MessageOwed, Turn: turn, Lost: lost})
		r.end(turn, launcherwire.EndReasonInterrupted)
		other := r.begin("")
		r.steer("message-1", "")
		r.must(r.Stop(other))
		r.end(other, launcherwire.EndReasonStopped)
	}
	if got := r.Message("message-1").Lost; got != 3 {
		t.Errorf("the message lost %d turns, want 3", got)
	}
}

func TestTheEndOfATurnSaysNothingOfAMessageThatDidNotGetIn(t *testing.T) {
	t.Parallel()
	for _, reason := range []launcherwire.EndReason{launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted} {
		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			died := r.begin("")
			first := r.steer("message-1", "")
			r.end(died, launcherwire.EndReasonInterrupted)
			turn := r.begin("")
			r.steer("message-1", "")
			r.must(r.NotIn("message-1"))
			r.end(turn, reason)
			r.reopen()
			r.wantMessage("after the end", "message-1", Message{State: MessageOwed, Turn: turn, Lost: 1})
			if got := r.Message("message-1").Sent; !slices.Equal(got, []string{first}) {
				t.Errorf("the message went in as %q, want only the %q of the turn that died", got, first)
			}
		})
	}
}

func TestADeathCountsForEachMessageThatTheConversationDoesNotShow(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turn := r.begin("")
	for _, message := range []string{"shown", "shown later", "absent"} {
		r.steer(message, "")
	}
	r.must(r.Shown(turn, "shown"))
	r.end(turn, launcherwire.EndReasonInterrupted)
	r.must(r.Shown(turn, "shown later"))
	for _, message := range []string{"shown", "shown later"} {
		r.wantMessage("after the death", message, Message{State: MessageStarted, Turn: turn, Proof: launcherwire.ProofTurn, Unread: true})
	}
	r.wantMessage("after the death", "absent", Message{State: MessageOwed, Turn: turn, Lost: 1})
	next := r.begin("")
	r.steer("absent", "")
	r.end(next, launcherwire.EndReasonInterrupted)
	r.end(r.begin(""), launcherwire.EndReasonInterrupted)
	r.reopen()
	r.wantMessage("after two deaths with it and one without it", "absent", Message{State: MessageOwed, Turn: next, Lost: 2})
}

func (r *rig) unread(turn, message string) {
	r.t.Helper()
	r.steer(message, "")
	r.must(r.Shown(turn, message))
}

func (r *rig) wantUnread(when string, due bool, want ...string) {
	r.t.Helper()
	got, gotDue := r.Unread()
	slices.Sort(got)
	if !slices.Equal(got, want) || gotDue != due {
		r.t.Errorf("%s: unread are %q, and a turn for them is due: %t; want %q and %t", when, got, gotDue, want, due)
	}
}

func (r *rig) wantUnfound(when string, want ...string) {
	r.t.Helper()
	got := r.Unfound()
	slices.Sort(got)
	if !slices.Equal(got, want) {
		r.t.Errorf("%s: the messages that nobody found are %q, want %q", when, got, want)
	}
}

func (r *rig) compacts(reason launcherwire.EndReason) {
	r.t.Helper()
	r.end(r.compact(), reason)
}

func TestAMessageInsideATurnIsUnreadUntilTheModelAnswered(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turn := r.begin("own")
	r.unread(turn, "inside")
	r.must(r.Shown(turn, "own"))
	if _, err := r.Into(turn, "job", "", 1); err != nil {
		t.Fatal(err)
	}
	r.wantUnread("before the conversation shows the job", true, "inside")
	r.must(r.Shown(turn, "job"))
	r.wantUnread("in the turn", true, "inside", "job")
	r.end(turn, launcherwire.EndReasonCompleted)
	r.wantMessage("after the end", "inside", Message{State: MessageStarted, Turn: turn, Proof: launcherwire.ProofTurn, Unread: true})
	for _, reason := range []launcherwire.EndReason{launcherwire.EndReasonCompleted, launcherwire.EndReasonFailed, launcherwire.EndReasonInterrupted} {
		r.compacts(reason)
		r.end(r.begin(""), reason)
		r.reopen()
		r.wantUnread("after more turns, the last one "+string(reason), true, "inside", "job")
	}
	r.must(r.Seen("inside"))
	r.wantUnread("after an answer to one of them", true, "job")
	r.must(r.SetConversation(Conversation{ID: "conversation-2", Directory: "/work"}))
	r.wantUnread("in another conversation", false)
}

func TestTheEndOfAJobIsSavedBeforeItGoesIntoATurn(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	own := r.begin("own turn first")
	r.end(own, launcherwire.EndReasonFailed)
	turn := r.begin("")
	sent := make(map[string][]string)
	for _, job := range []string{"shown", "absent", "own turn first"} {
		before := r.Message(job).Sent
		id, err := r.Into(turn, job, "", 3)
		r.must(err)
		sent[job] = append(before, id)
		if got := r.Blocks(id); got != 3 {
			t.Errorf("%s has %d blocks under its ID, want 3", job, got)
		}
	}
	r.must(r.Stop(turn))
	r.reopen()
	r.wantUnread("before the conversation shows one", false)
	r.wantMessage("after a stop", "shown", Message{Turn: turn})
	r.wantMessage("after a stop", "absent", Message{Turn: turn})
	if got := r.Message("own turn first"); got.State != MessageOwed || got.Turn != turn || !slices.Equal(got.Sent, sent["own turn first"]) {
		t.Errorf("a job with a turn of its own before is %+v, want it owed, in the turn, and with the IDs %q", got, sent["own turn first"])
	}
	if got := r.Message("shown"); !slices.Equal(got.Sent, sent["shown"]) || got.Conversation != "conversation-1" {
		t.Errorf("a job without a turn of its own is %+v, want the ID %q in the first conversation", got, sent["shown"])
	}
	r.wantUnfound("before the conversation shows one", "absent", "own turn first", "shown")

	for _, job := range []string{"absent", "own turn first", "a job that nobody knows"} {
		r.must(r.NotIn(job))
	}
	r.reopen()
	r.wantMessage("after NotIn", "absent", Message{})
	r.wantMessage("after NotIn", "a job that nobody knows", Message{})
	if got := r.Message("own turn first"); got.State != MessageOwed || !slices.Equal(got.Sent, []string{own}) {
		t.Errorf("after NotIn, a job with a turn of its own before is %+v, want it in no turn, and with the ID %q", got, own)
	}
	r.wantUnfound("after NotIn", "shown")

	r.must(r.Shown(turn, "shown"))
	r.must(r.NotIn("shown"))
	r.wantMessage("with its proof", "shown", Message{State: MessageStarted, Turn: turn, Proof: launcherwire.ProofTurn, Unread: true})
	r.wantUnfound("with its proof")
	r.steer("a client's", "")
	r.wantUnfound("after the message of a client", "a client's")
	if _, err := r.Into(turn, "shown", "", 1); !errors.Is(err, ErrStarted) {
		t.Errorf("Into of a job with its proof gives %v, want %v", err, ErrStarted)
	}
	r.end(turn, launcherwire.EndReasonStopped)
	if _, err := r.Into(turn, "late", "", 1); !errors.Is(err, ErrNotOpen) {
		t.Errorf("Into of a turn that ended gives %v, want %v", err, ErrNotOpen)
	}
}

func TestAnUnreadMessageIsKeptUntilTheModelAnswered(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turn := r.begin("own")
	r.unread(turn, "inside")
	r.end(turn, launcherwire.EndReasonCompleted)
	r.at = start.Add(10 * messageLife)
	r.end(r.begin(""), launcherwire.EndReasonFailed)
	r.must(r.NewRun("run-2"))
	r.wantUnread("long after the life of another message", true, "inside")
	r.must(r.Seen("inside"))
	r.must(r.NewRun("run-3"))
	r.wantMessage("in a new run after the answer", "inside", Message{})
}

func TestAMessageThatTheProgramKeepsIsUnreadUntilTheNextRun(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.must(r.NewRun("run-1"))
	turn := r.begin("own")
	r.steer("kept", "")
	r.end(turn, launcherwire.EndReasonCompleted)
	r.wantUnread("before Keep", false)
	for _, message := range []string{"kept", "own", "a message that nobody knows"} {
		r.must(r.Keep(message))
	}
	r.reopen()
	r.wantUnread("after Keep", true, "kept")
	r.wantMessage("after Keep", "a message that nobody knows", Message{})

	r.end(r.points(), launcherwire.EndReasonInterrupted)
	r.wantUnread("after a death in the turn that points to it", true, "kept")
	points := r.points()
	r.wantUnread("in the next one", false, "kept")
	r.must(r.Shown(turn, "kept"))
	r.end(points, launcherwire.EndReasonFailed)
	r.reopen()
	r.wantUnread("after the conversation showed it, and the turn failed", false, "kept")
	r.must(r.NewRun("run-2"))
	r.wantUnread("in the next run, with its proof", false, "kept")
	r.must(r.Seen("kept"))
	r.wantUnread("after an answer", false)

	turn = r.begin("")
	r.steer("lost", "")
	r.end(turn, launcherwire.EndReasonCompleted)
	r.must(r.Keep("lost"))
	r.wantUnread("before the program died", true, "lost")
	r.must(r.NewRun("run-2"))
	r.reopen()
	r.wantUnread("after the program died", false)
	r.wantUnfound("after the program died", "lost")
}

func (r *rig) points() string {
	r.t.Helper()
	turn, err := r.BeginTurn(KindPointing, "", "", 0, false, true)
	r.must(err)
	if turn.Kind != KindWork {
		r.t.Errorf("the turn is of the kind %q, want %q", turn.Kind, KindWork)
	}
	return turn.ID
}

func TestOneTurnPointsToAllUnreadMessages(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turn := r.begin("own")
	r.unread(turn, "first")
	r.unread(turn, "second")
	r.end(turn, launcherwire.EndReasonFailed)

	points := r.points()
	if retry, _ := r.Retry(); retry.Failures != 1 {
		t.Errorf("the turn begins after %d failed tries, want 1", retry.Failures)
	}
	r.end(points, launcherwire.EndReasonInterrupted)
	r.reopen()
	r.wantUnread("after a death in the turn", true, "first", "second")

	points = r.points()
	r.end(points, launcherwire.EndReasonFailed)
	r.reopen()
	r.wantUnread("after its failure", false, "first", "second")
	r.end(r.begin(""), launcherwire.EndReasonInterrupted)
	r.wantUnread("after a death in another turn", false, "first", "second")

	turn = r.begin("")
	r.unread(turn, "third")
	r.wantUnread("with another message", true, "first", "second", "third")
	r.end(turn, launcherwire.EndReasonFailed)
	r.end(r.points(), launcherwire.EndReasonFailed)
	r.wantUnread("after the failure of its turn", false, "first", "second", "third")
	r.must(r.Seen("third"))
	r.wantUnread("after an answer to it", false, "first", "second")
}

func TestNoTurnIsDueAfterAStopUntilATurnOfAPromptEnded(t *testing.T) {
	t.Parallel()
	for name, ending := range map[string]Ending{
		"a person's stop": {Reason: launcherwire.EndReasonStopped},
		"a full context":  {Reason: launcherwire.EndReasonFailed, Error: TurnError{Code: CodeContextOverflow}},
		"a refusal":       {Reason: launcherwire.EndReasonFailed, Error: TurnError{Code: CodeModelRefused}},
	} {
		for _, kind := range []Kind{KindWork, KindCompact} {
			t.Run(name+" of "+string(kind), func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				turn := r.begin("own")
				r.unread(turn, "inside")
				if kind == KindCompact {
					r.end(turn, launcherwire.EndReasonCompleted)
					compaction, err := r.BeginTurn(kind, "", "", 0, false, true)
					r.must(err)
					turn = compaction.ID
				}
				_, err := r.EndTurn(turn, ending, nil)
				r.must(err)
				r.compacts(launcherwire.EndReasonCompleted)
				r.compacts(launcherwire.EndReasonFailed)
				program, err := r.BeginTurn(KindProgram, "", "", 0, false, true)
				r.must(err)
				r.end(program.ID, launcherwire.EndReasonCompleted)
				r.reopen()
				r.wantUnread("after it, two compactions and a turn that the program started", false, "inside")
				r.end(r.begin(""), launcherwire.EndReasonFailed)
				r.wantUnread("after the next turn", true, "inside")
			})
		}
	}
}

func TestAStartedMessageStaysStarted(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first := r.begin("message-1")
	r.busy("message-2")
	r.busy("message-3")
	r.must(r.Shown(first, "message-1"))
	r.must(r.Read(first, "message-2"))
	r.must(r.Stop(first))
	r.must(r.Read(first, "message-3"))
	r.must(r.Read(first, "message-1"))
	r.end(first, launcherwire.EndReasonStopped)
	second := r.begin("")
	r.busy("message-1")
	r.must(r.Read(second, "message-2"))
	r.must(r.Stop(second))
	r.wantMessage("after two stops", "message-1", Message{State: MessageStarted, Turn: first, Proof: launcherwire.ProofTurn})
	r.wantMessage("after two stops", "message-2", Message{State: MessageStarted, Turn: first, Proof: launcherwire.ProofRead})
	r.wantMessage("read before the stop, and known after it", "message-3", Message{State: MessageStarted, Turn: first, Proof: launcherwire.ProofRead})
	r.end(second, launcherwire.EndReasonStopped)
	if _, err := r.BeginTurn(KindWork, "message-2", "", 0, false, true); !errors.Is(err, ErrStarted) {
		t.Errorf("BeginTurn for a started message = %v, want ErrStarted", err)
	}
}

func TestAMessageThatWasTakenBackNeverStartsAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	proven := r.begin("message-1")
	r.must(r.Shown(proven, "message-1"))
	r.end(proven, launcherwire.EndReasonCompleted)
	r.at = start.Add(messageLife)
	failed := r.begin("message-2")
	if _, err := r.Steer("message-3", "", 0, nil); err != nil {
		t.Fatal(err)
	}
	r.fail(failed, r.at.Add(time.Minute))
	r.must(r.Take("message-1", "message-2"))
	r.reopen()
	if taking := r.Taking(); !slices.Equal(taking, []string{"message-1", "message-2"}) {
		t.Errorf("after a new start the launcher was taking back %q, want message-1 and message-2", taking)
	}
	r.must(r.Take())
	if taking := r.Taking(); len(taking) != 0 {
		t.Errorf("after the program refused, the launcher takes back %q", taking)
	}
	r.must(r.Take("message-1"))
	r.must(r.Read(proven, "job-3"))
	r.must(r.Hold(Held{ID: "job-1", State: HeldEnded}, Held{ID: "job-2", State: HeldRuns}, Held{ID: "job-3", State: HeldUntold}))
	unsaid := Held{ID: "job-4", Name: "The end of a job.", State: HeldWorkspace}
	r.must(r.TakeBack([]string{"message-1", "message-2", "message-3", "message-4"}, unsaid))
	if held := r.Held(); len(held) != 3 || held[0].ID != "job-2" || held[1].ID != "job-3" || held[2] != unsaid {
		t.Errorf("the journal holds the jobs %+v, want the one that runs, the one whose message stays and the one that was not said", held)
	}
	if taking := r.Taking(); len(taking) != 0 {
		t.Errorf("after they were taken back, the launcher still takes back %q", taking)
	}
	r.at = r.at.Add(messageLife)
	r.must(r.Save())
	for message, turn := range map[string]string{"message-1": proven, "message-2": failed, "message-3": failed, "message-4": "message-4"} {
		r.wantMessage("after it was taken back", message, Message{State: MessageStarted, Turn: turn, Proof: launcherwire.ProofTurn, TakenBack: true})
		if _, err := r.BeginTurn(KindWork, message, "", 0, false, true); !errors.Is(err, ErrStarted) {
			t.Errorf("BeginTurn for %s = %v, want ErrStarted", message, err)
		}
	}
	if debt, owed := r.Owed(); owed {
		t.Errorf("the launcher still owes %+v for a turn that is not in the conversation", debt)
	}
	if retry, due := r.Retry(); due {
		t.Errorf("the failed tries are %+v, want none", retry)
	}
}

func TestTheJournalKeepsWhatAMessageToldUntilItIsTakenBack(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.must(r.SetConversation(Conversation{ID: "conversation-1"}))
	note, job := Held{ID: "workspace:1", Name: "A new workspace.", State: HeldWorkspace}, Held{ID: "job-1", Name: "sleep 9", State: HeldCut}
	r.must(r.Hold(note, job, Held{ID: "job-2", State: HeldStopped}))
	lost := Told{Message: "job-1:lost", Prompt: "message-1", Jobs: []Held{job}}
	r.must(r.Tell(Told{Message: note.ID, Jobs: []Held{note}}))
	r.must(r.Tell(lost))
	r.must(r.Tell(lost))
	r.reopen()
	if held := r.Held(); len(held) != 1 || held[0].ID != "job-2" {
		t.Errorf("the journal holds %+v, want only the job that no message told of", held)
	}
	r.must(r.TakeBack([]string{note.ID}))
	if got, want := r.Told(), []Told{lost}; !reflect.DeepEqual(got, want) {
		t.Errorf("the messages that are left told of %+v, want %+v", got, want)
	}
	r.must(r.TakeBack([]string{lost.Prompt}))
	if told := r.Told(); len(told) != 0 {
		t.Errorf("after the prompt was taken back the journal still has %+v, which went in with it", told)
	}
	for i := range mostTold {
		r.must(r.Tell(Told{Message: fmt.Sprint("note-", i), Jobs: []Held{note}}))
	}
	if told := r.Told(); len(told) != mostTold || told[0].Message != "note-0" {
		t.Errorf("the journal keeps %d messages from %+v on, want the last %d", len(told), told[0], mostTold)
	}
	r.must(r.SetConversation(Conversation{ID: "conversation-2"}))
	if told := r.Told(); len(told) != 0 {
		t.Errorf("in another conversation the journal still has %+v", told)
	}
}

func TestAMessageThatIsShownAfterTheStopIsStarted(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turn := r.begin("message-1")
	r.must(r.Stop(turn))
	r.end(turn, launcherwire.EndReasonStopped)
	r.must(r.Shown(turn, "message-1"))
	r.wantMessage("shown after the stop", "message-1", Message{State: MessageStarted, Turn: turn, Proof: launcherwire.ProofTurn})
}

func TestOnlyTheMessageOfTheTurnIsShown(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turn := r.begin("message-1")
	r.busy("message-2")
	for _, message := range []string{"message-2", "message-3", ""} {
		if err := r.Shown(turn, message); !errors.Is(err, ErrOtherMessage) {
			t.Errorf("Shown of %q = %v, want ErrOtherMessage", message, err)
		}
	}
	if err := r.Shown("another turn", "message-1"); !errors.Is(err, ErrOtherMessage) {
		t.Errorf("Shown in another turn = %v, want ErrOtherMessage", err)
	}
	r.wantMessage("after the refusals", "message-1", Message{State: MessageOwed, Turn: turn})
	r.wantMessage("after the refusals", "message-2", Message{State: MessageOwed})
	r.wantMessage("after the refusals", "message-3", Message{})
}

func TestAMessageIsForgottenOnlyWhenItCannotComeAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turn := r.begin("started")
	r.must(r.Shown(turn, "started"))
	r.busy("owed")
	r.end(turn, launcherwire.EndReasonCompleted)
	const envoyKeeps = 72 * time.Hour
	started := Message{State: MessageStarted, Turn: turn, Proof: launcherwire.ProofTurn}

	r.at = start.Add(2 * envoyKeeps)
	r.end(r.begin("later"), launcherwire.EndReasonCompleted)
	r.wantMessage("after twice the time of Envoy", "started", started)

	r.at = start.Add(messageLife + time.Second)
	r.end(r.begin("last"), launcherwire.EndReasonCompleted)
	r.wantMessage("after its life", "started", Message{})
	r.wantMessage("in the run of the program that can hold it", "owed", Message{State: MessageOwed})
	r.must(r.NewRun("run-2"))
	r.wantMessage("in a new run", "owed", Message{})
	if got := r.Message("later").State; got != MessageOwed {
		t.Errorf("a newer message in a new run is %q, want owed", got)
	}
}

func TestATurnWithASavedStopEndsAsStopped(t *testing.T) {
	t.Parallel()
	for _, reason := range []launcherwire.EndReason{launcherwire.EndReasonCompleted, launcherwire.EndReasonFailed, launcherwire.EndReasonInterrupted} {
		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.fail(r.begin(""), start.Add(time.Minute))
			turn := r.begin("")
			r.must(r.Stop(turn))
			r.reopen()
			retryable := true
			failure := TurnError{Code: "overloaded", Message: "try later", Retryable: &retryable, RetryAt: start.Add(time.Hour)}
			end, err := r.EndTurn(turn, Ending{Reason: reason, Error: failure, NextTry: start.Add(time.Hour)}, nil)
			if err != nil || end.Reason != launcherwire.EndReasonStopped || end.Error != (TurnError{}) || !end.NextTry.IsZero() {
				t.Errorf("EndTurn = %+v, %v, want an end as stopped with no error and no new try", end, err)
			}
			r.reopen()
			if ends := r.Unconfirmed(); len(ends) != 2 || !reflect.DeepEqual(ends[1], end) {
				t.Errorf("the saved end is %+v, want %+v", ends, end)
			}
			if retry, failed := r.Retry(); failed {
				t.Errorf("Retry after a stop = %+v", retry)
			}
		})
	}
}

// After a stop, nobody owes a new try of a turn that the program started itself, until a turn with a prompt ended. A message
// that came into such a turn changes nothing: the journal has it before the adapter refuses it. The same holds after a
// refusal of the model.
func TestATurnOfTheProgramAfterAStopOwesNoNewTry(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		first                  []Kind
		refused, message, owes bool
	}{
		"right after the stop":        {},
		"after a refusal":             {refused: true},
		"after a compaction":          {first: []Kind{KindCompact}},
		"after another one":           {first: []Kind{KindProgram, KindCompact, KindProgram}},
		"after a turn with a prompt":  {first: []Kind{KindProgram, KindWork}, owes: true},
		"when a message came into it": {message: true},
	} {
		for _, reason := range []launcherwire.EndReason{launcherwire.EndReasonFailed, launcherwire.EndReasonInterrupted} {
			t.Run(name+", "+string(reason), func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				turn, halts := r.begin("message-1"), Ending{Reason: launcherwire.EndReasonStopped}
				if tc.refused {
					halts = Ending{Reason: launcherwire.EndReasonFailed, Error: TurnError{Code: CodeModelRefused}}
				}
				_, err := r.EndTurn(turn, halts, nil)
				r.must(err)
				for i, kind := range append(tc.first, KindProgram) {
					begun, err := r.BeginTurn(kind, "", "", 0, false, true)
					r.must(err)
					if tc.message {
						r.steer("message-2", "")
					}
					if turn = begun.ID; i < len(tc.first) {
						r.end(turn, launcherwire.EndReasonCompleted)
					}
				}
				before, _ := r.Retry()
				end, err := r.EndTurn(turn, Ending{Reason: reason, NextTry: start.Add(time.Minute)}, nil)
				r.must(err)
				r.reopen()
				if _, owes := r.Owed(); owes != tc.owes {
					t.Errorf("a new try is owed: %t, want %t", owes, tc.owes)
				}
				if retry, _ := r.Retry(); tc.owes == (retry == before) && reason == launcherwire.EndReasonFailed || !tc.owes && !end.NextTry.IsZero() {
					t.Errorf("Retry = %+v after the end %+v, want a new try: %t", retry, end, tc.owes)
				}
			})
		}
	}
}

func TestATurnThatSavedAReportGetsNoNewTry(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turn := r.begin("")
	end, err := r.EndTurn(turn, Ending{Reason: launcherwire.EndReasonFailed, NextTry: start.Add(time.Minute)}, []string{"report-1"})
	if !errors.Is(err, ErrNoNewTry) {
		t.Errorf("EndTurn = %v, want ErrNoNewTry", err)
	}
	r.reopen()
	if ends := r.Unconfirmed(); len(ends) != 1 || !reflect.DeepEqual(ends[0], end) || end.Turn != turn || !end.NextTry.IsZero() {
		t.Errorf("the ends are %+v, and EndTurn gave %+v", ends, end)
	}
	if retry, _ := r.Retry(); retry != (Retry{Failures: 1}) {
		t.Errorf("Retry = %+v, want one failure and no new try", retry)
	}
	if _, open := r.OpenTurn(); open {
		t.Error("the turn is open after its end")
	}
}

func TestAKeyIsInOneEndAlsoAfterTheJournalDroppedThatEnd(t *testing.T) {
	t.Parallel()
	drops := map[string]func(r *rig){
		"a new run dropped it": func(r *rig) { r.must(r.NewRun("run-2")) },
		"the limit of confirmed ends dropped it": func(r *rig) {
			r.must(r.change(func(s *state, _ time.Time) error {
				for number := range confirmedEnds {
					s.Ends = append(s.Ends, End{Turn: fmt.Sprintf("turn-%d", number), Number: uint64(number + 1), Conversation: "conversation-2",
						At: start, Confirmed: number > 0, Ending: Ending{Reason: launcherwire.EndReasonCompleted}})
				}
				s.Ended["conversation-2"] = confirmedEnds
				return nil
			}))
			r.must(r.Confirm("turn-0"))
		},
	}
	for how, drop := range drops {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.must(r.NewRun("run-1"))
			first := r.end(r.begin(""), launcherwire.EndReasonCompleted, "a")
			r.wantSaved("the first turn", first, "a")
			second := r.end(r.begin(""), launcherwire.EndReasonCompleted, "a")
			r.wantSaved("a turn that saved nothing", second)
			r.must(r.Confirm(first.Turn))
			r.must(r.Confirm(second.Turn))
			drop(r)
			r.reopen()
			if _, known := r.EndsAfter(first.Turn); known {
				t.Fatal("the journal still has the first end, so this test shows nothing")
			}
			if !r.Given("a") || r.Given("c") {
				t.Errorf("Given is %v for a, which the dropped end has, and %v for c, which no end has", r.Given("a"), r.Given("c"))
			}
			r.wantSaved("the turn after the journal dropped the first end", r.end(r.begin(""), launcherwire.EndReasonCompleted, "a", "c"), "c")
			if !r.Given("c") {
				t.Error("Given is false for c after its end")
			}
		})
	}
}

func TestAKeyWithoutItsFileIsForgotten(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.wantSaved("the first turn", r.end(r.begin(""), launcherwire.EndReasonCompleted, "a", "b"), "a", "b")
	r.wantSaved("with a deleted", r.end(r.begin(""), launcherwire.EndReasonCompleted, "b"))
	r.reopen()
	if r.Given("a") || !r.Given("b") {
		t.Errorf("Given is %v for a, whose file is gone, and %v for b", r.Given("a"), r.Given("b"))
	}
	r.wantSaved("with a there again", r.end(r.begin(""), launcherwire.EndReasonCompleted, "a", "b"), "a")
}

func TestWorkedSinceTheTurnOfAKey(t *testing.T) {
	t.Parallel()
	compaction := func(r *rig) string {
		turn, err := r.BeginTurn(KindCompact, "", "", 1, false, true)
		r.must(err)
		return turn.ID
	}
	for name, tc := range map[string]struct {
		later func(r *rig)
		want  bool
	}{
		"no later turn":                                 {later: func(*rig) {}},
		"a compaction runs":                             {later: func(r *rig) { compaction(r) }},
		"a compaction has ended":                        {later: func(r *rig) { r.end(compaction(r), launcherwire.EndReasonCompleted, "a") }},
		"a turn that has asked the model nothing runs":  {later: func(r *rig) { r.beginUnasked("message-2") }},
		"a turn that asked the model nothing has ended": {later: func(r *rig) { r.end(r.beginUnasked("message-2"), launcherwire.EndReasonCompleted, "a") }},
		"a person stopped a turn that had asked nothing": {want: true, later: func(r *rig) {
			turn := r.beginUnasked("message-2")
			r.must(r.Stop(turn))
			r.end(turn, launcherwire.EndReasonStopped, "a")
		}},
		"a turn that has asked the model runs":  {want: true, later: func(r *rig) { r.must(r.Asked(r.beginUnasked("message-2"))) }},
		"a turn that asked the model has ended": {want: true, later: func(r *rig) { r.end(r.begin("message-2"), launcherwire.EndReasonCompleted, "a") }},
		"a turn that asked the model failed":    {want: true, later: func(r *rig) { r.end(r.begin("message-2"), launcherwire.EndReasonFailed, "a") }},
		"a compaction ended after a turn that asked": {want: true, later: func(r *rig) {
			r.end(r.begin("message-2"), launcherwire.EndReasonCompleted, "a")
			r.end(compaction(r), launcherwire.EndReasonCompleted, "a")
		}},
		"the next turn saved another key": {want: true, later: func(r *rig) { r.end(r.begin("message-2"), launcherwire.EndReasonCompleted, "a", "b") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.end(r.begin(""), launcherwire.EndReasonCompleted)
			r.end(r.begin("message-1"), launcherwire.EndReasonCompleted, "a")
			tc.later(r)
			for _, when := range []string{"in memory", "after a reopen"} {
				if got := r.WorkedSince("a"); got != tc.want {
					t.Errorf("%s: the agent has worked since the turn of a: %t, want %t", when, got, tc.want)
				}
				if r.WorkedSince("b") {
					t.Errorf("%s: the agent has worked since the turn of b, which no end or the newest one has", when)
				}
				r.reopen()
			}
		})
	}
}

func TestTheCallerCannotChangeTheKeysAfterEndTurn(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	keys := []string{"a", "b"}
	r.end(r.begin(""), launcherwire.EndReasonCompleted, keys...)
	keys[0] = "c"
	for _, when := range []string{"in memory", "after a reopen"} {
		if !r.Given("a") || r.Given("c") {
			t.Errorf("%s: Given is %v for a, which the end has, and %v for c, which came into the caller's list later", when, r.Given("a"), r.Given("c"))
		}
		r.reopen()
	}
}

func TestTheFailedTriesAreCountedUntilATurnCompletes(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	want := func(when string, want Retry) {
		t.Helper()
		if got, failed := r.Retry(); got != want || failed != (want.Failures > 0) {
			t.Errorf("%s: Retry = %+v, %v, want %+v", when, got, failed, want)
		}
	}
	want("at the start", Retry{})
	r.fail(r.begin(""), start.Add(time.Minute))
	r.fail(r.begin(""), start.Add(2*time.Minute))
	failed := Retry{Failures: 2, Due: start.Add(2 * time.Minute)}
	want("after two failures", failed)
	r.end(r.begin(""), launcherwire.EndReasonInterrupted)
	want("after an interruption", failed)
	r.reopen()
	r.must(r.NewRun("run-2"))
	want("after a restart", failed)
	r.fail(r.begin(""), time.Time{})
	want("after a failure at the limit", Retry{Failures: 3})
	r.end(r.begin(""), launcherwire.EndReasonCompleted)
	want("after a completed turn", Retry{})
}

func TestANewRunDropsEachConfirmedEndButTheNewest(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.must(r.NewRun("run-1"))
	first := r.end(r.begin(""), launcherwire.EndReasonCompleted).Turn
	unconfirmed := r.end(r.begin(""), launcherwire.EndReasonCompleted).Turn
	second := r.end(r.begin(""), launcherwire.EndReasonCompleted).Turn
	kept := r.end(r.begin(""), launcherwire.EndReasonCompleted).Turn
	for _, turn := range []string{first, second, kept} {
		r.must(r.Confirm(turn))
	}
	open := r.begin("")
	r.must(r.NewRun("run-1"))
	if later, known := r.EndsAfter(first); !known || !slices.Equal(turnsOf(later), []string{unconfirmed, second, kept}) {
		t.Errorf("after the same run again: EndsAfter = %q, %v", turnsOf(later), known)
	}
	r.must(r.NewRun("run-2"))
	r.reopen()
	if got := turnsOf(r.Unconfirmed()); !slices.Equal(got, []string{unconfirmed}) {
		t.Errorf("Unconfirmed = %q, want %q", got, unconfirmed)
	}
	if later, known := r.EndsAfter(kept); !known || len(later) != 0 {
		t.Errorf("EndsAfter the newest end = %q, %v", turnsOf(later), known)
	}
	for name, turn := range map[string]string{"a dropped end": second, "an end with a dropped one after it": unconfirmed} {
		if later, known := r.EndsAfter(turn); known {
			t.Errorf("EndsAfter %s = %q, want a gap", name, turnsOf(later))
		}
	}
	if turn, still := r.OpenTurn(); !still || turn.ID != open {
		t.Errorf("the open turn is %+v, %v, want %s", turn, still, open)
	}
	r.end(open, launcherwire.EndReasonInterrupted)
	r.must(r.Confirm(kept))
	r.must(r.Confirm(open))
	r.must(r.NewRun("run-3"))
	if last, known := r.LastEnd(); !known || last.Turn != open {
		t.Errorf("LastEnd = %+v, %v, want the newest end, of %s", last, known, open)
	}
	if later, known := r.EndsAfter(kept); known {
		t.Errorf("EndsAfter a dropped end = %q, want a gap", turnsOf(later))
	}
}

type numbered struct {
	Conversation string
	Number       uint64
}

func TestEachConversationCountsItsOwnEnds(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turns := []string{
		r.end(r.begin(""), launcherwire.EndReasonCompleted).Turn,
		r.end(r.begin(""), launcherwire.EndReasonFailed).Turn,
		r.begin(""),
	}
	r.must(r.SetConversation(Conversation{ID: "conversation-2", Directory: "/work"}))
	r.end(turns[2], launcherwire.EndReasonInterrupted)
	turns = append(turns, r.end(r.begin(""), launcherwire.EndReasonCompleted).Turn, r.end(r.begin(""), launcherwire.EndReasonCompleted).Turn)
	r.must(r.SetConversation(Conversation{ID: "conversation-2", Directory: "/other"}))
	turns = append(turns, r.end(r.begin(""), launcherwire.EndReasonCompleted).Turn)
	check := func(when string) {
		t.Helper()
		var got []numbered
		for _, end := range r.Unconfirmed() {
			got = append(got, numbered{end.Conversation, end.Number})
		}
		want := []numbered{{"conversation-1", 1}, {"conversation-1", 2}, {"conversation-1", 3}, {"conversation-2", 1}, {"conversation-2", 2}, {"conversation-2", 3}}
		if !slices.Equal(got, want) || !slices.Equal(turnsOf(r.Unconfirmed()), turns) {
			t.Errorf("%s: the ends are %v of %q, want %v of %q", when, got, turnsOf(r.Unconfirmed()), want, turns)
		}
		if last, known := r.LastEnd(); !known || last.Turn != turns[5] {
			t.Errorf("%s: LastEnd = %+v, %v, want %s", when, last, known, turns[5])
		}
		if later, known := r.EndsAfter(turns[3]); !known || !slices.Equal(turnsOf(later), turns[4:]) {
			t.Errorf("%s: EndsAfter = %q, %v, want %q", when, turnsOf(later), known, turns[4:])
		}
		for _, turn := range turns[:3] {
			if later, known := r.EndsAfter(turn); known {
				t.Errorf("%s: EndsAfter a turn of the earlier conversation = %q, want a gap", when, turnsOf(later))
			}
		}
	}
	check("after the change of the conversation")
	r.reopen()
	check("opened again")

	r.must(r.SetConversation(Conversation{ID: "conversation-1", Directory: "/work"}))
	if last, known := r.LastEnd(); !known || last.Turn != turns[2] {
		t.Errorf("back in the first conversation: LastEnd = %+v, %v, want %s", last, known, turns[2])
	}
	if later, known := r.EndsAfter(turns[0]); !known || !slices.Equal(turnsOf(later), turns[1:3]) {
		t.Errorf("back in the first conversation: EndsAfter = %q, %v, want %q", turnsOf(later), known, turns[1:3])
	}
	if end := r.end(r.begin(""), launcherwire.EndReasonCompleted); (numbered{end.Conversation, end.Number} != numbered{"conversation-1", 4}) {
		t.Errorf("the next end in the first conversation is %+v, want number 4", end)
	}
}

func TestAnEndKeepsTheRunAndTheConversationOfItsTurn(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.must(r.NewRun("run-1"))
	old := r.end(r.begin(""), launcherwire.EndReasonCompleted).Turn
	open := r.begin("")
	r.must(r.SetConversation(Conversation{ID: "conversation-2", Directory: "/work"}))
	r.must(r.NewRun("run-2"))
	r.end(open, launcherwire.EndReasonInterrupted)
	r.reopen()
	newer := r.end(r.begin(""), launcherwire.EndReasonCompleted).Turn
	r.reopen()
	type origin struct{ Turn, Conversation, Run string }
	var got []origin
	for _, end := range r.Unconfirmed() {
		got = append(got, origin{end.Turn, end.Conversation, end.Run})
	}
	want := []origin{{old, "conversation-1", "run-1"}, {open, "conversation-1", "run-1"}, {newer, "conversation-2", "run-2"}}
	if !slices.Equal(got, want) {
		t.Errorf("the ends are %+v, want %+v", got, want)
	}
}

func TestTheNewestEndOfTheConversationStays(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	older := r.end(r.begin(""), launcherwire.EndReasonCompleted).Turn
	interrupted := r.end(r.begin(""), launcherwire.EndReasonInterrupted)
	r.must(r.Confirm(interrupted.Turn))
	interrupted.Confirmed = true
	r.must(r.NewRun("run-1"))
	r.reopen()
	r.must(r.NewRun("run-2"))
	if last, known := r.LastEnd(); !known || !reflect.DeepEqual(last, interrupted) {
		t.Errorf("after two new runs: LastEnd = %+v, %v, want %+v", last, known, interrupted)
	}

	newer := r.end(r.begin(""), launcherwire.EndReasonCompleted).Turn
	r.must(r.Confirm(newer))
	r.must(r.NewRun("run-3"))
	if later, known := r.EndsAfter(interrupted.Turn); known {
		t.Errorf("after a newer end and a new run: EndsAfter the older end = %q, want a gap", turnsOf(later))
	}
	if last, known := r.LastEnd(); !known || last.Turn != newer {
		t.Errorf("after a newer end and a new run: LastEnd = %+v, %v, want %s", last, known, newer)
	}

	r.must(r.SetConversation(Conversation{ID: "conversation-2", Directory: "/work"}))
	r.must(r.NewRun("run-4"))
	r.must(r.SetConversation(Conversation{ID: "conversation-1", Directory: "/work"}))
	if got := turnsOf(r.Unconfirmed()); !slices.Equal(got, []string{older}) {
		t.Errorf("Unconfirmed = %q, want the end that nobody confirmed, %s", got, older)
	}
	if last, known := r.LastEnd(); known {
		t.Errorf("after another conversation and a new run: LastEnd = %+v, want none", last)
	}
}

func TestAThousandConfirmedEndsAreKept(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turn := func(number int) string { return fmt.Sprintf("turn-%d", number) }
	r.must(r.change(func(s *state, _ time.Time) error {
		for number := 1; number <= 1002; number++ {
			s.Ended["conversation-1"]++
			s.Ends = append(s.Ends, End{Turn: turn(number), Number: s.Ended["conversation-1"], Conversation: "conversation-1",
				At: start, Confirmed: number != 1 && number != 1002, Ending: Ending{Reason: launcherwire.EndReasonCompleted}})
		}
		return nil
	}))
	if later, known := r.EndsAfter(turn(2)); !known || len(later) != 1000 {
		t.Errorf("before the limit: EndsAfter = %d ends, %v, want 1000", len(later), known)
	}
	r.must(r.Confirm(turn(1002)))
	r.reopen()
	if got := turnsOf(r.Unconfirmed()); !slices.Equal(got, []string{turn(1)}) {
		t.Errorf("Unconfirmed = %q, want the oldest end", got)
	}
	for _, number := range []int{1, 2} {
		if later, known := r.EndsAfter(turn(number)); known {
			t.Errorf("EndsAfter %s = %d ends, want a gap", turn(number), len(later))
		}
	}
	if later, known := r.EndsAfter(turn(3)); !known || len(later) != 999 || later[0].Turn != turn(4) || later[998].Turn != turn(1002) {
		t.Errorf("EndsAfter %s = %q, %v, want the 999 later ends in order", turn(3), turnsOf(later), known)
	}
}

func TestEachTryOfAMessageHasItsID(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	want := func(when, conversation string, blocks int, sent ...string) {
		t.Helper()
		r.reopen()
		if got := r.Message("message-1"); !slices.Equal(got.Sent, sent) || got.Conversation != conversation {
			t.Errorf("%s: the message went into %q under %q, want into %q under %q", when, got.Conversation, got.Sent, conversation, sent)
		}
		for _, id := range sent {
			if got := r.Blocks(id); got != blocks {
				t.Errorf("%s: the message that went in under %s has %d blocks, want %d", when, id, got, blocks)
			}
		}
	}
	first := r.begin("another")
	r.busy("message-1")
	want("while it waits", "", 0)
	steered := r.steer("message-1", "")
	want("in a turn", "conversation-1", 2, steered)
	again := r.steer("message-1", "")
	want("in the same turn again", "conversation-1", 2, steered, again)
	r.end(first, launcherwire.EndReasonCompleted)
	r.must(r.SetConversation(Conversation{ID: "conversation-2", Directory: "/work"}))
	own := r.begin("message-1")
	want("in its own turn, in a new conversation", "conversation-2", 2, steered, again, own)
	if own == steered || again == steered || r.Message("message-1").Turn != own {
		t.Errorf("the tries have the IDs %q, %q and %q, want three, and the last one is that of the turn", steered, again, own)
	}
	r.must(r.Shown(own, "message-1"))
	want("with its proof", "conversation-2", 2, steered, again, own)
	r.end(own, launcherwire.EndReasonCompleted)
	other, err := r.BeginTurn(KindWork, "of no client", "", 3, false, true)
	r.must(err)
	if got := r.Blocks(other.ID); got != 3 {
		t.Errorf("a message that is of no client has %d blocks, want 3", got)
	}
}

func TestADroppedMessageStaysSoUntilATurnCompletes(t *testing.T) {
	t.Parallel()
	fails := func(code string) func(*rig, string) {
		return func(r *rig, turn string) {
			_, err := r.EndTurn(turn, Ending{Reason: launcherwire.EndReasonFailed, Error: TurnError{Code: code}}, nil)
			r.must(err)
		}
	}
	stops := func(r *rig, turn string) {
		r.must(r.Stop(turn))
		r.end(turn, launcherwire.EndReasonStopped)
	}
	ends := func(reason launcherwire.EndReason) func(*rig, string) {
		return func(r *rig, turn string) { r.end(turn, reason) }
	}
	for name, tc := range map[string]struct {
		first, then func(*rig, string)
		after, last bool
	}{
		"a stop":                                    {first: stops, after: true, last: true},
		"a full context":                            {first: fails(CodeContextOverflow), after: true, last: true},
		"a refusal of the model":                    {first: fails(CodeModelRefused), after: true, last: true},
		"another error":                             {first: fails("529")},
		"the end of the program":                    {first: ends(launcherwire.EndReasonInterrupted)},
		"a stop, and a turn that completes":         {first: stops, then: ends(launcherwire.EndReasonCompleted), after: true},
		"a stop, and a turn that fails":             {first: stops, then: fails("529"), after: true, last: true},
		"a stop, and a turn that is interrupted":    {first: stops, then: ends(launcherwire.EndReasonInterrupted), after: true, last: true},
		"another error, and the stop of a new turn": {first: fails("529"), then: stops, last: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			want := func(when string, want bool) {
				t.Helper()
				r.reopen()
				if got := r.Message("message-1").Dropped; got != want {
					t.Errorf("%s: dropped is %t, want %t", when, got, want)
				}
				if r.Message("message-2").Dropped {
					t.Errorf("%s: the message that the conversation shows is dropped", when)
				}
			}
			turn := r.begin("message-2")
			r.must(r.Shown(turn, "message-2"))
			r.steer("message-1", "")
			want("in the turn", false)
			tc.first(r, turn)
			want("after the turn", tc.after)
			if tc.then != nil {
				turn = r.begin("message-3")
				r.steer("message-1", "")
				want("in the next turn", tc.after)
				tc.then(r, turn)
			}
			want("at the end", tc.last)
			turn = r.begin("message-4")
			r.steer("message-1", "")
			r.must(r.Stop(turn))
			want("in a turn that is stopped", true)
			r.end(turn, launcherwire.EndReasonStopped)
			r.begin("message-1")
			want("in its own turn", false)
		})
	}
}

func TestAMessageWhoseOwnTurnFailedIsDroppedWhenItGetsNoNewTry(t *testing.T) {
	t.Parallel()
	failed := func(nextTry time.Time) Ending {
		return Ending{Reason: launcherwire.EndReasonFailed, NextTry: nextTry, Error: TurnError{Code: "529"}}
	}
	for name, tc := range map[string]struct {
		ending  Ending
		keys    []string
		refused error
		want    bool
	}{
		"it gets a new try":                {ending: failed(start.Add(time.Minute))},
		"it gets no new try":               {ending: failed(time.Time{}), want: true},
		"a saved report takes the try":     {ending: failed(start.Add(time.Minute)), keys: []string{"report-1"}, refused: ErrNoNewTry, want: true},
		"the program ended in its turn":    {ending: Ending{Reason: launcherwire.EndReasonInterrupted}},
		"its turn completed without a row": {ending: Ending{Reason: launcherwire.EndReasonCompleted}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			if _, err := r.EndTurn(r.begin("message-1"), tc.ending, tc.keys); !errors.Is(err, tc.refused) {
				t.Fatalf("the end gave %v, want %v", err, tc.refused)
			}
			r.reopen()
			if got := r.Message("message-1").Dropped; got != tc.want {
				t.Errorf("after its turn: dropped is %t, want %t", got, tc.want)
			}
			r.end(r.begin("message-2"), launcherwire.EndReasonCompleted)
			if r.Message("message-1").Dropped {
				t.Error("a turn completed, and the message is still dropped")
			}
		})
	}
}

func TestAMessageKeepsItsActor(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	want := func(when, message, actor string) {
		t.Helper()
		r.reopen()
		if got := r.Message(message).Actor; got != actor {
			t.Errorf("%s: %s is from %q, want %q", when, message, got, actor)
		}
	}
	turn, err := r.BeginTurn(KindWork, "message-1", "person:ana@example.com", 0, false, true)
	r.must(err)
	r.steer("message-2", "person:ben@example.com")
	want("in the turn", "message-1", "person:ana@example.com")
	want("in the turn", "message-2", "person:ben@example.com")
	r.steer("message-2", "")
	want("after a second steer without an actor", "message-2", "person:ben@example.com")
	if _, err := r.Into(turn.ID, "job:call_1", "legion", 1); err != nil {
		t.Fatal(err)
	}
	want("a job's end in the turn", "job:call_1", "legion")
	r.must(r.Stop(turn.ID))
	want("after a stop", "message-1", "person:ana@example.com")
	r.end(turn.ID, launcherwire.EndReasonStopped)
	r.begin("message-1")
	want("in a new turn without an actor", "message-1", "person:ana@example.com")
}

func TestADroppedMessageGoesInAtANewTime(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stops bool
		want  time.Time
	}{
		"a person stopped the turn": {true, start.Add(time.Minute)},
		"the turn was interrupted":  {false, start},
	} {
		r := newRig(t)
		turn := r.begin("message-1")
		r.steer("message-2", "")
		if tc.stops {
			r.must(r.Stop(turn))
		}
		r.end(turn, launcherwire.EndReasonInterrupted)
		r.at = start.Add(time.Minute)
		r.begin("message-2")
		r.reopen()
		if got := r.Message("message-2").Went; !got.Equal(tc.want) {
			t.Errorf("%s: the message went in at %v, want %v", name, got, tc.want)
		}
	}
}

func TestAMessageWaitsSinceTheTurnThatItCameIn(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	want := func(when, message string, since time.Time) {
		t.Helper()
		r.reopen()
		if got, waits := r.WaitsSince(message); !got.Equal(since) || waits == since.IsZero() {
			t.Errorf("%s: %s waits since %v (%v), want %v", when, message, got, waits, since)
		}
	}
	want("before the first turn", "message-2", time.Time{})
	first := r.begin("message-1")
	r.at = start.Add(time.Minute)
	r.busy("message-2")
	want("during the first turn", "message-1", start)
	want("during the first turn", "message-2", start)
	r.must(r.Shown(first, "message-1"))
	want("with its proof", "message-1", time.Time{})
	r.end(first, launcherwire.EndReasonCompleted)
	r.at = start.Add(2 * time.Minute)
	second := r.begin("message-3")
	r.busy("message-2")
	want("after a second busy", "message-2", start)
	want("in its own turn", "message-3", r.at)
	r.end(second, launcherwire.EndReasonCompleted)
	r.at = start.Add(3 * time.Minute)
	r.end(r.begin("message-2"), launcherwire.EndReasonInterrupted)
	want("after a turn of its own that did not show it", "message-2", start)
	r.must(r.Stop(r.begin("message-4")))
	want("after a stop", "message-2", start)
	want("after a stop of its own turn", "message-4", r.at)
}

func TestTheLimitKeepsTheNewestEndOfTheConversation(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	newest := r.end(r.begin(""), launcherwire.EndReasonInterrupted).Turn
	r.must(r.Confirm(newest))
	r.must(r.change(func(s *state, _ time.Time) error {
		for number := range uint64(confirmedEnds) {
			s.Ends = append(s.Ends, End{Turn: fmt.Sprintf("turn-%d", number+1), Number: number + 1, Conversation: "conversation-2",
				At: start, Confirmed: number+1 < confirmedEnds, Ending: Ending{Reason: launcherwire.EndReasonCompleted}})
		}
		s.Ended["conversation-2"] = confirmedEnds
		return nil
	}))
	r.must(r.Confirm(fmt.Sprintf("turn-%d", confirmedEnds)))
	r.reopen()
	if last, known := r.LastEnd(); !known || last.Turn != newest {
		t.Errorf("back in the first conversation: LastEnd = %+v, %v, want %s", last, known, newest)
	}
	if got := len(r.state.Ends); got != confirmedEnds {
		t.Errorf("the journal has %d confirmed ends, want %d", got, confirmedEnds)
	}
}

func TestTheEndsAfterATurnComeInOrder(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	var turns []string
	for range 3 {
		turns = append(turns, r.end(r.begin(""), launcherwire.EndReasonCompleted).Turn)
	}
	open := r.begin("")
	for i, turn := range turns {
		if later, known := r.EndsAfter(turn); !known || !slices.Equal(turnsOf(later), turns[i+1:]) {
			t.Errorf("EndsAfter turn %d = %q, %v, want %q", i+1, turnsOf(later), known, turns[i+1:])
		}
	}
	for _, turn := range []string{"another turn", open, ""} {
		if _, known := r.EndsAfter(turn); known {
			t.Errorf("EndsAfter %q is known, want a gap", turn)
		}
	}
	slices.Sort(turns)
	if len(slices.Compact(append(turns, open))) != 4 {
		t.Errorf("two of the turns %q and %s have the same ID", turns, open)
	}
}

func TestAConfirmationCanComeAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turn := r.begin("")
	if err := r.Confirm(turn); !errors.Is(err, ErrUnknownTurn) {
		t.Errorf("Confirm of the open turn = %v, want ErrUnknownTurn", err)
	}
	r.end(turn, launcherwire.EndReasonCompleted)
	r.must(r.Confirm(turn))
	r.must(r.Confirm(turn))
	if left := r.Unconfirmed(); len(left) != 0 {
		t.Errorf("Unconfirmed = %+v, want none", left)
	}
}

func TestTheDebtKeepsTheLastCallsWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	var calls []Call
	for i := range 25 {
		calls = append(calls, Call{ID: "toolu_" + strconv.Itoa(i), Title: strings.Repeat("é", 250)})
	}
	_, err := r.EndTurn(r.begin(""), Ending{Reason: launcherwire.EndReasonInterrupted}, nil, calls...)
	r.must(err)
	calls[24].ID = "changed by the caller"
	r.reopen()
	debt, _ := r.Owed()
	kept := debt.Calls
	if len(kept) != 20 || kept[0].ID != "toolu_5" || kept[19].ID != "toolu_24" || utf8.RuneCountInString(kept[19].Title) != 200 || !utf8.ValidString(kept[19].Title) {
		t.Fatalf("the journal kept the calls %+v, want the last 20 with titles of 200 characters", kept)
	}
	kept[0].ID = "changed through the answer"
	if again, _ := r.Owed(); again.Calls[0].ID != "toolu_5" {
		t.Fatal("the caller changed the journal through the answer of Owed")
	}
}

func TestOnlyATurnOfTheLauncherSettlesWhatItOwes(t *testing.T) {
	t.Parallel()
	const (
		completed   = launcherwire.EndReasonCompleted
		failed      = launcherwire.EndReasonFailed
		stopped     = launcherwire.EndReasonStopped
		interrupted = launcherwire.EndReasonInterrupted
	)
	due, later := start.Add(time.Minute), start.Add(time.Hour)
	call := []Call{{ID: "toolu_1", Title: "sleep 599"}}
	for name, tc := range map[string]struct {
		first   Ending
		kind    Kind
		then    Ending
		keys    []string
		owed    string
		retry   Retry
		noCalls bool
	}{
		"interrupted, and the program completes a turn": {first: Ending{Reason: interrupted}, kind: KindProgram, then: Ending{Reason: completed}, owed: "first"},
		"interrupted, and the program fails": {
			first: Ending{Reason: interrupted}, kind: KindProgram, then: Ending{Reason: failed, NextTry: later}, owed: "first",
			retry: Retry{Failures: 1, Due: later},
		},
		"interrupted, and a turn of the program saves a report": {first: Ending{Reason: interrupted}, kind: KindProgram, then: Ending{Reason: completed}, keys: []string{"report-1"}},
		"interrupted, and a turn of the program is stopped":     {first: Ending{Reason: interrupted}, kind: KindProgram, then: Ending{Reason: stopped}},
		"interrupted, and the launcher completes a turn":        {first: Ending{Reason: interrupted}, kind: KindWork, then: Ending{Reason: completed}},
		"interrupted, and a turn of the launcher fails": {
			first: Ending{Reason: interrupted}, kind: KindWork, then: Ending{Reason: failed, NextTry: later}, owed: "second",
			retry: Retry{Failures: 1, Due: later}, noCalls: true,
		},
		"interrupted, and a turn of the launcher fails for good": {
			first: Ending{Reason: interrupted}, kind: KindWork, then: Ending{Reason: failed}, retry: Retry{Failures: 1},
		},
		"interrupted twice": {first: Ending{Reason: interrupted}, kind: KindWork, then: Ending{Reason: interrupted}, owed: "second"},
		"interrupted, and then with a report": {
			first: Ending{Reason: interrupted}, kind: KindProgram, then: Ending{Reason: interrupted}, keys: []string{"report-1"},
		},
		"failed, and the program completes a turn": {
			first: Ending{Reason: failed, NextTry: due}, kind: KindProgram, then: Ending{Reason: completed}, owed: "first",
			retry: Retry{Failures: 1, Due: due}, noCalls: true,
		},
		"failed, and the program fails": {
			first: Ending{Reason: failed, NextTry: due}, kind: KindProgram, then: Ending{Reason: failed, NextTry: later}, owed: "first",
			retry: Retry{Failures: 2, Due: later}, noCalls: true,
		},
		"failed, and the program fails for good": {
			first: Ending{Reason: failed, NextTry: due}, kind: KindProgram, then: Ending{Reason: failed}, owed: "first",
			retry: Retry{Failures: 2, Due: due}, noCalls: true,
		},
		"failed, and the model refuses a turn of the program": {
			first: Ending{Reason: failed, NextTry: due}, kind: KindProgram, then: Ending{Reason: failed, Error: TurnError{Code: CodeModelRefused}},
			retry: Retry{Failures: 2},
		},
		"interrupted, and the conversation of the program gets too long": {
			first: Ending{Reason: interrupted}, kind: KindProgram, then: Ending{Reason: failed, Error: TurnError{Code: CodeContextOverflow}},
			retry: Retry{Failures: 1},
		},
		"failed, and a compaction gets too long": {
			first: Ending{Reason: failed, NextTry: due}, kind: KindCompact, then: Ending{Reason: failed, Error: TurnError{Code: CodeContextOverflow}},
			retry: Retry{Failures: 1, Due: due},
		},
		"failed, and a turn of the program is stopped":            {first: Ending{Reason: failed, NextTry: due}, kind: KindProgram, then: Ending{Reason: stopped}},
		"failed for good, and the program completes a turn":       {first: Ending{Reason: failed}, kind: KindProgram, then: Ending{Reason: completed}},
		"completed, and a turn of the program fails":              {first: Ending{Reason: completed}, kind: KindProgram, then: Ending{Reason: failed, NextTry: later}, owed: "second", retry: Retry{Failures: 1, Due: later}, noCalls: true},
		"completed, and a turn of the program is interrupted too": {first: Ending{Reason: completed}, kind: KindProgram, then: Ending{Reason: interrupted}, owed: "second"},
		"failed, and a compaction completes": {
			first: Ending{Reason: failed, NextTry: due}, kind: KindCompact, then: Ending{Reason: completed}, owed: "first",
			retry: Retry{Failures: 1, Due: due}, noCalls: true,
		},
		"failed, and a compaction fails": {
			first: Ending{Reason: failed, NextTry: due}, kind: KindCompact, then: Ending{Reason: failed}, owed: "first",
			retry: Retry{Failures: 1, Due: due}, noCalls: true,
		},
		"failed, and a compaction is interrupted": {
			first: Ending{Reason: failed, NextTry: due}, kind: KindCompact, then: Ending{Reason: interrupted}, owed: "first",
			retry: Retry{Failures: 1, Due: due}, noCalls: true,
		},
		"failed, and a compaction is stopped": {
			first: Ending{Reason: failed, NextTry: due}, kind: KindCompact, then: Ending{Reason: stopped}, owed: "first",
			retry: Retry{Failures: 1, Due: due}, noCalls: true,
		},
		"failed, and a report is saved during a compaction": {
			first: Ending{Reason: failed, NextTry: due}, kind: KindCompact, then: Ending{Reason: completed}, keys: []string{"report-1"},
		},
		"failed, and a report is saved during a compaction that fails": {
			first: Ending{Reason: failed, NextTry: due}, kind: KindCompact, then: Ending{Reason: failed}, keys: []string{"report-1"},
			retry: Retry{Failures: 1, Due: due},
		},
		"failed for good, and a compaction is stopped": {
			first: Ending{Reason: failed}, kind: KindCompact, then: Ending{Reason: stopped}, retry: Retry{Failures: 1},
		},
		"failed for good, and a compaction completes": {first: Ending{Reason: failed}, kind: KindCompact, then: Ending{Reason: completed}},
		"completed, and a compaction fails":           {first: Ending{Reason: completed}, kind: KindCompact, then: Ending{Reason: failed}},
		"completed, and a compaction is interrupted":  {first: Ending{Reason: completed}, kind: KindCompact, then: Ending{Reason: interrupted}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			turns := map[string]string{"": ""}
			end := func(name string, kind Kind, ending Ending, keys []string) {
				turn, err := r.BeginTurn(kind, "", "", 0, false, true)
				r.must(err)
				turns[name] = turn.ID
				_, err = r.EndTurn(turn.ID, ending, keys, call...)
				r.must(err)
				r.reopen()
			}
			end("first", KindWork, tc.first, nil)
			end("second", tc.kind, tc.then, tc.keys)
			debt, owed := r.Owed()
			if owed != (tc.owed != "") || debt.End.Turn != turns[tc.owed] {
				t.Errorf("Owed = %+v, %v, want the %q turn of %v", debt, owed, tc.owed, turns)
			}
			if named := len(debt.Calls) == 1; named != (owed && !tc.noCalls) {
				t.Errorf("Owed has the calls %+v", debt.Calls)
			}
			if retry, _ := r.Retry(); retry != tc.retry {
				t.Errorf("Retry = %+v, want %+v", retry, tc.retry)
			}
		})
	}
}

var overdue = Overdue{ID: "toolu_1", Name: "Bash", Title: "sleep infinity", Since: start, Limit: time.Hour}

func (r *rig) cancels() (message string) {
	r.t.Helper()
	r.at = r.at.Add(time.Minute)
	turn := r.begin("")
	r.must(r.Cancel(turn, overdue))
	r.end(turn, launcherwire.EndReasonInterrupted)
	waiting := r.Cancelled()
	if len(waiting) == 0 {
		r.t.Fatal("no message about the cancelled call waits")
	}
	return waiting[len(waiting)-1].Message
}

func (r *rig) wantWaiting(when string, want ...string) {
	r.t.Helper()
	var got []string
	for _, waiting := range r.Cancelled() {
		got = append(got, waiting.Message)
	}
	if !slices.Equal(got, want) {
		r.t.Errorf("%s: the messages %q about cancelled calls wait, want %q", when, got, want)
	}
}

func TestATurnCancelledForAnOverdueCallLeavesAMessageAndNoDebt(t *testing.T) {
	t.Parallel()
	const (
		completed   = launcherwire.EndReasonCompleted
		interrupted = launcherwire.EndReasonInterrupted
	)
	for name, tc := range map[string]struct {
		kind  Kind
		stop  bool
		end   launcherwire.EndReason
		keys  []string
		waits bool
	}{
		"the program cancelled it":                {kind: KindWork, end: interrupted, waits: true},
		"a turn of the program was cancelled":     {kind: KindProgram, end: interrupted, waits: true},
		"the turn saved a report before the call": {kind: KindWork, end: interrupted, keys: []string{"report-1"}, waits: true},
		"the turn completed all the same":         {kind: KindWork, end: completed},
		"a person stopped the turn as well":       {kind: KindWork, stop: true, end: interrupted},
		"a compaction was cancelled":              {kind: KindCompact, end: interrupted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			if tc.waits {
				earlier := r.begin("")
				r.must(r.Stop(earlier))
				r.end(earlier, interrupted)
			}
			turn, err := r.BeginTurn(tc.kind, "", "", 0, false, true)
			r.must(err)
			open := []Call{{ID: "toolu_1", Title: "sleep infinity"}, {ID: "toolu_2", Title: "make"}}
			r.must(r.Cancel(turn.ID, overdue, open...))
			later := overdue
			later.ID = "toolu_2"
			r.must(r.Cancel(turn.ID, later))
			r.reopen()
			if open, _ := r.OpenTurn(); open.Overdue == nil || *open.Overdue != overdue {
				t.Fatalf("the open turn has the overdue call %+v, want the first one", open.Overdue)
			}
			if tc.stop {
				r.must(r.Stop(turn.ID))
			}
			end := r.end(turn.ID, tc.end, tc.keys...)
			r.reopen()
			if debt, owed := r.Owed(); owed {
				t.Errorf("Owed = %+v, want nothing: the message takes up the work", debt)
			}
			if r.Halted() != tc.stop {
				t.Errorf("Halted = %v, want %v", r.Halted(), tc.stop)
			}
			waiting := r.Cancelled()
			if !tc.waits {
				if len(waiting) != 0 || end.Overdue != nil {
					t.Errorf("Cancelled = %+v, and the end names the call %+v, want nothing", waiting, end.Overdue)
				}
				return
			}
			if len(waiting) != 1 || waiting[0].Overdue != overdue || !slices.Equal(waiting[0].Calls, open) || *end.Overdue != overdue {
				t.Fatalf("Cancelled = %+v, want one message with the call %+v and both open calls", waiting, overdue)
			}
			r.wantMessage("after the cancel", waiting[0].Message, Message{State: MessageOwed})
			waiting[0].Calls[0].Title = "changed through the answer"
			if again := r.Cancelled(); !slices.Equal(again[0].Calls, open) {
				t.Error("the caller changed the journal through the answer of Cancelled")
			}
		})
	}
}

func TestAMessageThatTwoTurnsDidNotReadGoesInOnlyAsAPrompt(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(r *rig, turn string){
		"the launcher cancelled them": func(r *rig, turn string) {
			r.must(r.Cancel(turn, overdue))
			r.end(turn, launcherwire.EndReasonInterrupted)
		},
		"they failed": func(r *rig, turn string) { r.end(turn, launcherwire.EndReasonFailed) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			first := r.begin("")
			r.steer("message-1", "")
			ends(r, first)
			r.reopen()
			r.wantMessage("after the first one", "message-1", Message{State: MessageOwed, Turn: first})
			own := r.begin("message-1")
			r.end(own, launcherwire.EndReasonInterrupted)
			second := r.begin("")
			r.steer("message-1", "")
			ends(r, second)
			r.reopen()
			r.wantMessage("after the second one", "message-1", Message{State: MessageOwed, Turn: second, Lost: 1, Alone: true})
		})
	}
}

func TestAFailedTurnOfItsOwnCountsForNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for range 3 {
		turn := r.beginForClient("message-1")
		r.end(turn, launcherwire.EndReasonFailed)
		r.reopen()
		r.wantMessage("after its own turn failed", "message-1", Message{State: MessageOwed, Turn: turn})
	}
	turn := r.begin("")
	r.steer("message-1", "")
	r.end(turn, launcherwire.EndReasonFailed)
	r.wantMessage("after one more turn failed", "message-1", Message{State: MessageOwed, Turn: turn})
}

func TestACancelForAnOverdueCallCountsAsADeathOnlyInTheTurnOfTheMessage(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, want := range []Message{{}, {Alone: true}, {Alone: true, Lost: 1}} {
		own := ""
		if want.Lost > 0 {
			own = "message-1"
		}
		turn := r.begin(own)
		if own == "" {
			r.steer("message-1", "")
		}
		r.must(r.Cancel(turn, overdue))
		r.end(turn, launcherwire.EndReasonInterrupted)
		r.reopen()
		want.State, want.Turn = MessageOwed, turn
		r.wantMessage("after the cancel", "message-1", want)
	}
}

func TestAMessageAboutACancelledCallWaitsUntilTheConversationShowsIt(t *testing.T) {
	t.Parallel()
	ends := map[string]Ending{
		"completed":       {Reason: launcherwire.EndReasonCompleted},
		"was interrupted": {Reason: launcherwire.EndReasonInterrupted},
		"failed":          {Reason: launcherwire.EndReasonFailed, NextTry: start.Add(time.Minute)},
		"failed for good": {Reason: launcherwire.EndReasonFailed},
		"was refused":     {Reason: launcherwire.EndReasonFailed, Error: TurnError{Code: CodeModelRefused}},
		"got too long":    {Reason: launcherwire.EndReasonFailed, Error: TurnError{Code: CodeContextOverflow}},
		"was stopped":     {Reason: launcherwire.EndReasonStopped},
	}
	for when, tc := range map[string]struct {
		kind             Kind
		own, into, shown bool
		waits, unread    bool
		due              bool
	}{
		"another turn":                           {kind: KindWork, waits: true},
		"a turn of the program":                  {kind: KindProgram, waits: true},
		"a compaction":                           {kind: KindCompact, waits: true},
		"its own turn":                           {kind: KindWork, own: true, waits: true},
		"its own turn, which shows it":           {kind: KindWork, own: true, shown: true, unread: true},
		"a turn that it went into":               {kind: KindWork, into: true, waits: true},
		"a turn that it went into, and is shown": {kind: KindWork, into: true, shown: true, unread: true, due: true},
	} {
		for how, ending := range ends {
			t.Run(when+" "+how, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				message, subject := r.cancels(), ""
				if tc.own {
					subject = message
				}
				turn, err := r.BeginTurn(tc.kind, subject, "legion", 2, false, true)
				r.must(err)
				if tc.into {
					_, err := r.Into(turn.ID, message, "legion", 1)
					r.must(err)
				}
				if tc.shown {
					r.must(r.Shown(turn.ID, message))
				}
				if ending.Reason == launcherwire.EndReasonStopped {
					r.must(r.Stop(turn.ID))
				}
				_, err = r.EndTurn(turn.ID, ending, []string{"report-1"})
				if err != nil && !errors.Is(err, ErrNoNewTry) {
					t.Fatal(err)
				}
				r.reopen()
				said := tc.own && ending.Reason == launcherwire.EndReasonCompleted
				var waiting, unread []string
				if tc.waits && !said {
					waiting = []string{message}
				}
				if tc.unread && !said {
					unread = []string{message}
				}
				r.wantWaiting("after the end", waiting...)
				r.wantUnread("after the end", tc.due && !r.Halted(), unread...)
				if said && r.Message(message).State != MessageStarted {
					t.Errorf("the message is %q after its own turn completed, want started", r.Message(message).State)
				}
				if tc.unread {
					r.must(r.Seen(message))
					r.wantUnread("after the model answered", false)
					r.compacts(launcherwire.EndReasonCompleted)
					r.wantWaiting("after the model answered, and a compaction")
				}
			})
		}
	}
}

func TestAMessageAboutACancelledCallThatDidNotGetInWaitsOn(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	message := r.cancels()
	turn := r.begin("")
	_, err := r.Into(turn, message, "legion", 1)
	r.must(err)
	r.wantUnfound("after it went in", message)
	r.must(r.NotIn(message))
	r.end(turn, launcherwire.EndReasonCompleted)
	r.wantWaiting("after it did not get in", message)
	if sent := r.Message(message).Sent; len(sent) != 0 {
		t.Errorf("it went in as %q, want nothing", sent)
	}
}

func TestACompactionBringsBackWhatTheModelDidNotRead(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	shown := func() string {
		message := r.cancels()
		turn := r.begin(message)
		r.must(r.Shown(turn, message))
		r.end(turn, launcherwire.EndReasonFailed)
		return message
	}
	read, unread := shown(), shown()
	r.must(r.Seen(read))
	r.compacts(launcherwire.EndReasonFailed)
	r.wantWaiting("after a compaction that failed")
	compaction := r.compact()
	r.end(compaction, launcherwire.EndReasonCompleted)
	r.reopen()
	r.wantWaiting("after a compaction", unread+"/"+compaction)
	r.wantUnread("after a compaction", false)
	if again := r.Cancelled(); again[0].Overdue != overdue {
		t.Errorf("it names the call %+v, want %+v", again[0].Overdue, overdue)
	}
}

func TestEachMessageAboutACancelledCallIsKeptTheOldestFirst(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	var messages []string
	for range 7 {
		messages = append(messages, r.cancels())
		r.wantWaiting("after another one", messages...)
	}
	r.at = r.at.Add(messageLife + time.Second)
	r.must(r.NewRun("run-2"))
	r.wantWaiting("in a new run after the life of another message", messages...)
}

func TestAMessageAboutACancelledCallBelongsToItsConversation(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first, _ := r.Conversation()
	unread, inside, waiting := r.cancels(), r.cancels(), r.cancels()
	own := r.begin(unread)
	r.must(r.Shown(own, unread))
	_, err := r.Into(own, inside, "legion", 1)
	r.must(err)
	r.end(own, launcherwire.EndReasonFailed)
	messages := []string{inside, waiting}
	r.wantWaiting("in the first conversation", messages...)

	r.must(r.SetConversation(Conversation{ID: "another one", Directory: "/work"}))
	r.wantWaiting("in another conversation")
	r.wantUnread("in another conversation", false)
	for _, reason := range []launcherwire.EndReason{launcherwire.EndReasonCompleted, launcherwire.EndReasonFailed, launcherwire.EndReasonStopped} {
		turn := r.begin("")
		if reason == launcherwire.EndReasonStopped {
			r.must(r.Stop(turn))
		}
		r.end(turn, reason)
	}
	for range 6 {
		r.cancels()
	}
	r.compacts(launcherwire.EndReasonCompleted)

	r.must(r.SetConversation(first))
	r.reopen()
	r.wantWaiting("back in the first conversation", messages...)
	r.wantUnread("back in the first conversation", false, unread)
	r.wantUnfound("back in the first conversation", inside)
}

func TestTheOpenCallsOfACancelOutliveTheLauncher(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turn, err := r.BeginTurn(KindWork, "", "", 0, false, true)
	r.must(err)
	open := []Call{{ID: "toolu_1", Title: "make deploy"}, {ID: "toolu_2", Title: "the other page"}}
	r.must(r.Cancel(turn.ID, Overdue{ID: "toolu_1", Name: "Bash", Title: "make deploy", Since: start, Limit: time.Hour}, open...))
	r.reopen()
	r.end(turn.ID, launcherwire.EndReasonInterrupted)
	r.reopen()
	if waiting := r.Cancelled(); len(waiting) != 1 || !slices.Equal(waiting[0].Calls, open) {
		t.Fatalf("Cancelled = %+v, want the calls %+v that were open at the cancel", waiting, open)
	}
}

func TestACancelHoldsBackNoMessage(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	turn := r.begin("message-1")
	r.busy("message-2")
	r.must(r.Cancel(turn, Overdue{Name: ModelCall, Since: start, Limit: time.Hour}))
	r.end(turn, launcherwire.EndReasonInterrupted)
	r.wantMessage("after the cancel", "message-1", Message{State: MessageOwed, Turn: turn})
	r.wantMessage("after the cancel", "message-2", Message{State: MessageOwed})
}

func TestADebtBelongsToItsConversation(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.end(r.begin(""), launcherwire.EndReasonInterrupted)
	first, _ := r.Conversation()
	r.must(r.SetConversation(Conversation{ID: "another one", Directory: "/work"}))
	if debt, owed := r.Owed(); owed {
		t.Fatalf("Owed = %+v in another conversation", debt)
	}
	r.must(r.SetConversation(first))
	if _, owed := r.Owed(); !owed {
		t.Fatal("back in the first conversation, nothing is owed")
	}
	r.must(r.SetConversation(Conversation{ID: "another one", Directory: "/work"}))
	own, err := r.BeginTurn(KindProgram, "", "", 0, false, true)
	r.must(err)
	r.fail(own.ID, start.Add(time.Minute))
	if debt, _ := r.Owed(); debt.End.Turn != own.ID {
		t.Fatalf("Owed = %+v, want the failed turn %s of this conversation", debt, own.ID)
	}
}

func TestATurnThatWasCutOffIsOwedAndBringsNothingOfAnotherConversation(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.must(r.Hold(Held{ID: "job:call_1", Name: "command `make`", State: HeldRuns}))
	cut := Conversation{ID: "conversation-2", Directory: "/work"}
	r.must(r.CutOff(cut))
	r.reopen()
	debt, owed := r.Owed()
	if got, _ := r.Conversation(); got != cut || !owed || debt.End.Reason != launcherwire.EndReasonInterrupted {
		t.Errorf("the journal is in %+v and owes %+v, %v, want the interrupted turn of %+v", got, debt, owed, cut)
	}
	if held, ends := r.Held(), r.Unconfirmed(); len(held)+len(ends) != 0 {
		t.Errorf("it holds %+v and has the ends %+v to tell, want none", held, ends)
	}
	r.end(r.begin(""), launcherwire.EndReasonCompleted)
	if debt, owed := r.Owed(); owed {
		t.Errorf("after a turn of work it still owes %+v", debt)
	}
}

func TestOweKeepsWhatTheJournalKnowsOfAMessage(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.must(r.Read("turn-1", "read"))
	for _, message := range []string{"read", "new", "new"} {
		r.must(r.Owe(message, "legion"))
	}
	r.wantMessage("after Owe", "read", Message{State: MessageStarted, Turn: "turn-1", Proof: launcherwire.ProofRead})
	r.wantMessage("after Owe", "new", Message{State: MessageOwed, Actor: "legion"})

	r.at = start.Add(messageLife + time.Second)
	r.must(r.NewRun("run-2"))
	r.wantMessage("in a new run after the life of a message", "new", Message{State: MessageOwed, Actor: "legion"})
	r.end(r.begin("new"), launcherwire.EndReasonInterrupted)
	r.at = r.at.Add(messageLife + time.Second)
	r.must(r.NewRun("run-3"))
	if got := r.Message("new").State; got != MessageOwed {
		t.Errorf("after a turn that was interrupted before its proof the message is %q, want owed", got)
	}
}

func TestATurnThatCompletedBeforeAStopFreesNoMessage(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	stopped := r.begin("message-1")
	r.must(r.Stop(stopped))
	r.end(stopped, launcherwire.EndReasonStopped)
	for _, before := range []bool{true, false} {
		own, err := r.BeginTurn(KindProgram, "", "", 0, false, true)
		r.must(err)
		if before {
			r.must(r.Settle(own.ID))
		}
		end, err := r.EndTurn(own.ID, Ending{Reason: launcherwire.EndReasonCompleted}, nil)
		r.must(err)
		if end.Reason != launcherwire.EndReasonCompleted {
			t.Errorf("before the stop %t: it ended as %q, want that it completed", before, end.Reason)
		}
		if got := r.Message("message-1").Dropped; got != before {
			t.Errorf("before the stop %t: the stop holds the message: %t", before, got)
		}
	}
}

func TestWorkThatAStopHadEndedStartsNoWork(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	stopped := r.begin("message-1")
	r.busy("message-2")
	r.must(r.Stop(stopped))
	r.end(stopped, launcherwire.EndReasonInterrupted)

	late, err := r.BeginTurn(KindProgram, "", "", 0, false, true)
	r.must(err)
	r.must(r.Settle(late.ID))
	r.reopen()
	end, err := r.EndTurn(late.ID, Ending{Reason: launcherwire.EndReasonFailed, Error: TurnError{Message: "overloaded"}, NextTry: start.Add(time.Hour)}, nil)
	r.must(err)
	if end.Reason != launcherwire.EndReasonStopped || !reflect.DeepEqual(end.Error, TurnError{}) || !end.NextTry.IsZero() {
		t.Errorf("it ended with %+v, want that it was stopped", end)
	}
	if debt, owed := r.Owed(); owed {
		t.Errorf("Owed = %+v after it", debt)
	}
	for _, message := range []string{"message-1", "message-2"} {
		if got := r.Message(message).State; got != MessageStopped {
			t.Errorf("%s is %q after it, want that the stop holds it back", message, got)
		}
	}
	r.end(r.begin("message-3"), launcherwire.EndReasonCompleted)
	for _, message := range []string{"message-1", "message-2"} {
		if got := r.Message(message).State; got != MessageOwed {
			t.Errorf("%s is %q after the next turn of the launcher, want that it is owed", message, got)
		}
	}
}

// Only a request to the model is work, and the journal saves the first one of a turn. A turn that asked the model
// nothing, such as /context that a person types after a stop, leaves the stop and the messages that it holds as they
// are: Stopped and Dropped. When it completed or was interrupted, nothing is owed for it. When it failed, it is a failed
// turn as each other one is. The fact outlasts a restart of the launcher in the turn.
func TestATurnThatAsksNoModelLiftsNoStop(t *testing.T) {
	t.Parallel()
	again := start.Add(time.Hour)
	overflow := TurnError{Code: CodeContextOverflow, Message: "Prompt is too long"}
	proved, owed, lost := Message{State: MessageStarted, Proof: launcherwire.ProofTurn}, Message{State: MessageOwed}, Message{State: MessageOwed, Lost: 1}
	for name, tc := range map[string]struct {
		asks    bool
		restart bool
		ending  Ending
		lifts   bool
		own     Message
		held    bool
		owes    bool
		tries   Retry
	}{
		"it completed":                             {ending: Ending{Reason: launcherwire.EndReasonCompleted}, own: proved},
		"the program died in it":                   {ending: Ending{Reason: launcherwire.EndReasonInterrupted}, own: lost},
		"the launcher died in it":                  {restart: true, ending: Ending{Reason: launcherwire.EndReasonInterrupted}, own: lost},
		"it failed":                                {ending: Ending{Reason: launcherwire.EndReasonFailed}, own: owed, held: true, tries: Retry{Failures: 1}},
		"it failed, and is tried again":            {ending: Ending{Reason: launcherwire.EndReasonFailed, NextTry: again}, own: owed, owes: true, tries: Retry{Failures: 1, Due: again}},
		"the conversation is full":                 {ending: Ending{Reason: launcherwire.EndReasonFailed, Error: overflow}, own: owed, held: true, tries: Retry{Failures: 1}},
		"it asked the model":                       {asks: true, ending: Ending{Reason: launcherwire.EndReasonCompleted}, lifts: true, own: proved},
		"it asked the model, and the program died": {asks: true, ending: Ending{Reason: launcherwire.EndReasonInterrupted}, lifts: true, own: lost, owes: true},
		"it asked the model, and the launcher died": {
			asks: true, restart: true, ending: Ending{Reason: launcherwire.EndReasonInterrupted}, lifts: true, own: lost, owes: true,
		},
		"it asked the model, and failed": {
			asks: true, ending: Ending{Reason: launcherwire.EndReasonFailed, NextTry: again}, lifts: true, own: owed, owes: true, tries: Retry{Failures: 1, Due: again},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			stopped := r.begin("message-1")
			r.must(r.Stop(stopped))
			r.end(stopped, launcherwire.EndReasonStopped)
			command := r.beginUnasked("command")
			r.wantMessage("at the start of the command", "message-1", Message{State: MessageStopped, Turn: stopped})
			if tc.asks {
				r.must(r.Asked(command))
				r.wantMessage("when the model is asked", "message-1", Message{State: MessageOwed, Turn: stopped})
			}
			if tc.restart {
				r.reopen()
			}
			_, err := r.EndTurn(command, tc.ending, nil)
			r.must(err)
			r.reopen()
			if halted := r.Halted(); halted == tc.lifts {
				t.Errorf("after it the launcher halts: %t, want %t", halted, !tc.lifts)
			}
			want := Message{State: MessageStopped, Turn: stopped}
			if tc.asks {
				want.State = MessageOwed
			}
			r.wantMessage("after it", "message-1", want)
			dropped := !tc.asks || tc.ending.Reason != launcherwire.EndReasonCompleted
			if got := r.Message("message-1").Dropped; got != dropped {
				t.Errorf("after it the message of the stopped turn is dropped: %t, want %t", got, dropped)
			}
			tc.own.Turn = command
			r.wantMessage("after it", "command", tc.own)
			if got := r.Message("command").Dropped; got != tc.held {
				t.Errorf("its own message is held: %t, want %t", got, tc.held)
			}
			if debt, owes := r.Owed(); owes != tc.owes || owes && debt.End.Turn != command {
				t.Errorf("after it the debt is %+v, %t; want a debt for it: %t", debt, owes, tc.owes)
			}
			if tries, _ := r.Retry(); tries != tc.tries {
				t.Errorf("after it the tries are %+v, want %+v", tries, tc.tries)
			}
			if last, _ := r.LastWork(); tc.asks != (last.Turn == command) {
				t.Errorf("after it the last work is %s; want it: %t", last.Turn, tc.asks)
			}
		})
	}
}

// A turn that asked the model nothing settles no debt and counts as no try, also when the program dies in it: the failed
// turn is still owed its new try. But a report that the agent saved settles it and its count, also when the end of such a
// turn is the first one after it. A failed command, asked or not, is a failed compaction: it takes away no try and counts
// as none.
func TestATurnThatAsksNoModelSettlesNoDebt(t *testing.T) {
	t.Parallel()
	tried := Retry{Failures: 1, Due: start.Add(time.Minute)}
	for name, tc := range map[string]struct {
		asks    bool
		command bool
		reason  launcherwire.EndReason
		keys    []string
		owed    bool
		tries   Retry
	}{
		"it asked the model nothing":                   {reason: launcherwire.EndReasonCompleted, owed: true, tries: tried},
		"the program died in it":                       {reason: launcherwire.EndReasonInterrupted, owed: true, tries: tried},
		"it asked the model nothing, and a report":     {reason: launcherwire.EndReasonCompleted, keys: []string{"report-1"}},
		"it asked the model":                           {asks: true, reason: launcherwire.EndReasonCompleted},
		"a command that asked the model nothing fails": {command: true, reason: launcherwire.EndReasonFailed, owed: true, tries: tried},
		"a command that asked the model fails":         {asks: true, command: true, reason: launcherwire.EndReasonFailed, owed: true, tries: tried},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			failed := r.fail(r.begin("message-1"), start.Add(time.Minute))
			command := r.beginUnasked("command")
			if tc.asks {
				r.must(r.Asked(command))
			}
			_, err := r.EndTurn(command, Ending{Reason: tc.reason, Command: tc.command}, tc.keys)
			r.must(err)
			r.reopen()
			if debt, owed := r.Owed(); owed != tc.owed || owed && debt.End.Turn != failed.Turn {
				t.Errorf("after it the debt is %+v, %t; want it owed: %t", debt, owed, tc.owed)
			}
			if tries, _ := r.Retry(); tries != tc.tries {
				t.Errorf("after it the tries are %+v, want %+v", tries, tc.tries)
			}
		})
	}
}

// A stop wins: a person stopped the turn, so the launcher halts, also when the program asked the model nothing in it.
func TestAStopOfATurnThatAsksNoModelHalts(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	command := r.beginUnasked("command")
	r.must(r.Stop(command))
	end, err := r.EndTurn(command, Ending{Reason: launcherwire.EndReasonCompleted}, nil)
	r.must(err)
	if last, _ := r.LastWork(); end.Reason != launcherwire.EndReasonStopped || !r.Halted() || last.Turn != command {
		t.Errorf("the end is %+v, the launcher halts: %t, and the last work is %s; want an end as stopped, a halt and that end", end, r.Halted(), last.Turn)
	}
}

// The launcher reads after each restart whether its last work was stopped. So that end stays beside the newest one, which
// is the end of a command that asked the model nothing.
func TestTheEndOfTheLastWorkStays(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	stopped := r.begin("message-1")
	r.must(r.Stop(stopped))
	r.end(stopped, launcherwire.EndReasonStopped)
	r.must(r.Confirm(stopped))
	for range confirmedEnds {
		command, err := r.EndTurn(r.beginUnasked(""), Ending{Reason: launcherwire.EndReasonCompleted}, nil)
		r.must(err)
		r.must(r.Confirm(command.Turn))
	}
	r.must(r.NewRun("run-2"))
	r.reopen()
	if last, known := r.LastWork(); !known || last.Turn != stopped {
		t.Errorf("after a stop, commands and a restart the last work is %+v, %t; want the stopped turn %s", last, known, stopped)
	}
	if got := len(r.state.Ends); got != 2 {
		t.Errorf("the journal keeps %d ends, want the newest one and the one of the last work", got)
	}
}

// A turn saved a report and failed, so it gets no new try. A failed command or compaction after it raises no count, so the
// last try is still that turn: the agent hears of a refused report without waiting for a try that nobody owes. That end
// stays in the journal beside the newest ones.
func TestAFailedCommandOrCompactionIsNoTry(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]func(r *rig) string{
		"a command that asked the model nothing": func(r *rig) string {
			command := r.beginUnasked("command")
			_, err := r.EndTurn(command, Ending{Reason: launcherwire.EndReasonFailed, Command: true}, nil)
			r.must(err)
			return command
		},
		"a command that asked the model": func(r *rig) string {
			command := r.beginUnasked("command")
			r.must(r.Asked(command))
			_, err := r.EndTurn(command, Ending{Reason: launcherwire.EndReasonFailed, Command: true}, nil)
			r.must(err)
			return command
		},
		"a compaction": func(r *rig) string {
			return r.fail(r.compact(), time.Time{}).Turn
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			reported := r.begin("message-1")
			_, err := r.EndTurn(reported, Ending{Reason: launcherwire.EndReasonFailed, NextTry: start.Add(time.Minute)}, []string{"report-1"})
			if !errors.Is(err, ErrNoNewTry) {
				t.Fatalf("EndTurn = %v, want ErrNoNewTry", err)
			}
			r.must(r.Confirm(reported))
			r.must(r.Confirm(fails(r)))
			for range confirmedEnds {
				command, err := r.EndTurn(r.beginUnasked(""), Ending{Reason: launcherwire.EndReasonCompleted}, nil)
				r.must(err)
				r.must(r.Confirm(command.Turn))
			}
			r.must(r.NewRun("run-2"))
			r.reopen()
			if tried, known := r.LastTry(); !known || tried.Turn != reported || !slices.Equal(tried.Saved, []string{"report-1"}) {
				t.Errorf("after the failure and a restart the last try is %+v, %t; want the turn %s that saved the report", tried, known, reported)
			}
			if retry, _ := r.Retry(); retry != (Retry{Failures: 1}) {
				t.Errorf("Retry = %+v, want the one failure of the turn that saved the report", retry)
			}
		})
	}
}

// After a person's stop, a turn that the launcher cancels for an overdue call lifts the stop only when the turn asked the
// model: a cancel is no request to the model. The agent reads of the call either way, once the stop is lifted.
func TestACancelOfATurnThatAskedTheModelNothingLiftsNoStop(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		kind  Kind
		asks  bool
		lifts bool
	}{
		"the program's own turn asked nothing":   {kind: KindProgram},
		"the program's own turn asked the model": {kind: KindProgram, asks: true, lifts: true},
		"a command asked nothing":                {kind: KindWork},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			stopped := r.begin("message-1")
			r.must(r.Stop(stopped))
			r.end(stopped, launcherwire.EndReasonStopped)
			cancelled, err := r.BeginTurn(tc.kind, "", "", 0, false, false)
			r.must(err)
			if tc.asks {
				r.must(r.Asked(cancelled.ID))
			}
			r.must(r.Cancel(cancelled.ID, Overdue{Name: ModelCall, Since: start, Limit: time.Hour}))
			end := r.end(cancelled.ID, launcherwire.EndReasonInterrupted)
			r.reopen()
			if end.Overdue == nil || len(r.Cancelled()) != 1 {
				t.Fatalf("the end names the call %+v, and %d messages tell of it; want the call and one message", end.Overdue, len(r.Cancelled()))
			}
			if halted := r.Halted(); halted == tc.lifts {
				t.Errorf("after the cancel the launcher halts: %t, want %t", halted, !tc.lifts)
			}
			if debt, owed := r.Owed(); owed {
				t.Errorf("the launcher owes %+v, want nothing: the message about the call takes up the work", debt)
			}
			r.wantMessage("after the cancel", "message-1", Message{State: MessageStopped, Turn: stopped})
		})
	}
}

// TestTheWordsOfAMessageGoWithATurnOfItsOwnThatCompleted: a message whose words the journal keeps gets a turn of its
// own, and the turn completes. The model read the message, so the launcher does not give its words again after a
// restart, and the journal lets the message go when its time is over.
func TestTheWordsOfAMessageGoWithATurnOfItsOwnThatCompleted(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.must(r.NewRun("run-1"))
	other := r.begin("other")
	_, err := r.Steer("kept", "", 1, json.RawMessage(`["a"]`))
	r.must(err)
	r.end(other, launcherwire.EndReasonCompleted)
	own, err := r.BeginTurn(KindWork, "kept", "", 1, true, true)
	r.must(err)
	r.end(own.ID, launcherwire.EndReasonCompleted)
	r.reopen()
	if got := r.Words(); len(got) != 0 {
		t.Errorf("after the turn of its own completed, the journal still gives the words %+v", got)
	}
	r.at = r.at.Add(2 * messageLife)
	r.must(r.NewRun("run-2"))
	r.wantMessage("much later, in the next run", "kept", Message{})
}

func TestTheWordsOfAMessageStayUntilTheConversationShowsIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	words := func(when string, want ...string) {
		t.Helper()
		r.reopen()
		var got []string
		for _, said := range r.Words() {
			got = append(got, said.Message+" "+string(said.Said))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s, the journal has the words %q, want %q", when, got, want)
		}
	}
	steer := func(message, words string) {
		t.Helper()
		_, err := r.Steer(message, "", 1, json.RawMessage(words))
		r.must(err)
		r.at = r.at.Add(time.Second)
	}
	r.must(r.NewRun("run-1"))
	turn := r.begin("own")
	steer("second", `["a"]`)
	steer("first", `["b"]`)
	r.steer("no words", "")
	words("after Steer", `second ["a"]`, `first ["b"]`)
	r.must(r.Shown(turn, "second"))
	words("after the proof of one", `first ["b"]`)
	r.end(turn, launcherwire.EndReasonCompleted)
	r.at = r.at.Add(2 * messageLife)
	r.must(r.NewRun("run-2"))
	words("in the next run, much later", `first ["b"]`)

	turn = r.begin("first")
	r.end(turn, launcherwire.EndReasonInterrupted)
	words("after a turn of its own that died", `first ["b"]`)
	r.must(r.Forget("first"))
	r.must(r.Forget("a message that nobody knows"))
	words("after Forget")
	r.wantMessage("after Forget", "a message that nobody knows", Message{})

	r.begin("")
	steer("third", `["c"]`)
	r.must(r.SetConversation(Conversation{ID: "another"}))
	words("in another conversation")
}

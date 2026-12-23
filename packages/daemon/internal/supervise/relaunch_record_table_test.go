package supervise

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// constants and functions of endedwork.go). A message that names it names an older let-go's cause.
const olderCause = "an older let-go's cause"

// as relaunch_test.go's cases of a forgotten session do. Told, it stands in front of no message
// (EndedWork.Tells), so a message that names its cause, or that says no cause was recorded, is a
func olderToldClaim() Claim {
	c := queuedClaim()
	c.EndedWork = EndedWork{At: epoch.Add(-time.Hour), Cause: olderCause, Turn: true, TaskTurn: true,
		Reported: true, Told: true, ToldBy: "an older delivery"}
	return c
}

type letGoCell struct {
	h         *harness
	release   func()
	compacted chan error
}

func (c *letGoCell) endCompaction(want error) {
	c.h.t.Helper()
	if c.release == nil {
		return
	}
	c.release()
	c.release = nil
	if err := testwait.Receive(c.h.t, "the held compaction's answer", c.compacted); !errors.Is(err, want) {
		c.h.t.Fatalf("the compaction answered %v, want %v", err, want)
	}
	testwait.Returns(c.h.t, "the machine's decisions in flight to end", c.h.m.Wait)
}

type claimState struct {
	name  string
	kinds []string
	setup func(t *testing.T, kinds ...string) *letGoCell
}

func claimInNoTurn(t *testing.T, kinds ...string) *letGoCell {
	t.Helper()
	h := newHarnessOf(t, olderToldClaim())
	h.reach(StateIdle)
	h.advance(time.Second)
	h.reportActivity(kinds...)
	return &letGoCell{h: h}
}

// claimInATurn is a claim working in the turn of its task, which the take of the task's card in
// that turn confirmed (reach, takeTask), its process reporting after the turn began.
func claimInATurn(t *testing.T, kinds ...string) *letGoCell {
	t.Helper()
	h := newHarnessOf(t, olderToldClaim())
	h.reach(StateWorking)
	h.advance(time.Second)
	h.reportActivity(kinds...)
	return &letGoCell{h: h}
}

func claimInACompaction(t *testing.T, kinds ...string) *letGoCell {
	t.Helper()
	h := newHarnessOf(t, olderToldClaim())
	h.reach(StateIdle)
	h.advance(time.Second)
	h.reportActivity(kinds...)
	release, compacted := h.compactHeld()
	return &letGoCell{h: h, release: release, compacted: compacted}
}

func claimInATurnUnderACompaction(t *testing.T, kinds ...string) *letGoCell {
	t.Helper()
	c := claimInACompaction(t, kinds...)
	c.h.must(StreamTurnStart{Claim: c.h.token})
	c.h.advance(time.Second)
	c.h.reportActivity(kinds...)
	return c
}

type letGoKind struct {
	name  string
	drive func(c *letGoCell)
	next  func(h *harness)
	died  bool
}

// retiresAfterPromptFailures is the prompt-failure retirement: the claim is published a task where
// it holds none, and three bounds for the take of its card run out (TimerTurn, noTake), each
// charging a missed turn and publishing the task again. The third charge retires the process
// (chargePrompt).
func retiresAfterPromptFailures(c *letGoCell) {
	h := c.h
	h.t.Helper()
	if h.claim().Pending == nil {
		h.must(RequestDeliver{Claim: h.token, Task: "the task its publications carry"})
	}
	for range 3 {
		h.advance(testRPC)
	}
}

func dies(c *letGoCell) {
	c.h.t.Helper()
	c.h.observe(runtime.Gone)
}

func repoints(c *letGoCell) {
	c.h.t.Helper()
	c.h.observe(runtime.StaleAddress)
}

// an older contract than the daemon's (refreshPlugin): the harness's register() walk records
// h.deps's contract, so the relaunched process comes up on the contract this daemon now speaks.
func relaunchesOntoTheCurrentPlugin(c *letGoCell) {
	c.h.t.Helper()
	c.h.deps.PluginContract, c.h.m.deps.PluginContract = 25, 25
	c.h.must(StalePlugin{Claim: c.h.token, Trigger: "sweep"})
}

func stopsForTheOperator(c *letGoCell) {
	c.h.t.Helper()
	c.h.must(RequestStop{Claim: c.h.token, By: SuspendedByOperator})
}

func backstopsTheStall(c *letGoCell) {
	h := c.h
	h.t.Helper()
	last := h.store.step(h.token).LastStep()
	h.advance(backstopBound + time.Minute)
	h.must(h.backstop(last))
}

func operatorSuspension(h *harness) RequestSuspend {
	return RequestSuspend{Claim: h.token, By: SuspendedByOperator, Reason: "the operator is draining the daemon"}
}

func suspendsAtOnce(c *letGoCell) {
	c.h.t.Helper()
	c.h.must(operatorSuspension(c.h))
}

func holdsTheSuspension(h *harness) {
	h.t.Helper()
	if err := h.handle(operatorSuspension(h)); !errors.Is(err, ErrSuspendHeld) {
		h.t.Fatalf("the suspension answered %v, want it held for what the claim is working for", err)
	}
}

func suspendsAtTheTurnsEnd(c *letGoCell) {
	c.h.t.Helper()
	holdsTheSuspension(c.h)
	c.h.must(StreamTurnEnd{Claim: c.h.token})
}

func suspendsAtTheCompactionsEnd(c *letGoCell) {
	c.h.t.Helper()
	holdsTheSuspension(c.h)
	c.endCompaction(ErrCompactSuspended)
}

func suspendsAtTheHoldsDeadline(c *letGoCell) {
	c.h.t.Helper()
	holdsTheSuspension(c.h)
	c.h.advance(testStop)
}

func suspendsAtTheTurnsEndAfterTheCompactions(c *letGoCell) {
	c.h.t.Helper()
	holdsTheSuspension(c.h)
	c.endCompaction(ErrCompactSuspended)
	c.h.wantState(StateWorking)
	c.h.must(StreamTurnEnd{Claim: c.h.token})
}

func suspendsAtTheCompactionsEndAfterTheTurns(c *letGoCell) {
	c.h.t.Helper()
	holdsTheSuspension(c.h)
	c.h.must(StreamTurnEnd{Claim: c.h.token})
	c.h.wantState(StateWorking)
	c.endCompaction(ErrCompactSuspended)
}

func relaunchedToReady(h *harness) {
	h.t.Helper()
	h.relaunched()
}

func resumedByTheOperator(h *harness) {
	h.t.Helper()
	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	h.relaunched()
}

func retriedByTheOperator(h *harness) {
	h.t.Helper()
	h.must(RequestAskedRetry{Claim: h.token, By: SuspendedByOperator})
	h.relaunched()
}

type recorded struct {
	cause          string
	turn, taskTurn bool
}

type firstPrompt int

const (
	// sentNothing is no message at all: the claim holds no task and no record that tells.
	sentNothing firstPrompt = iota
	sentRecordAlone
	sentTask
	sentTaskTakenBack
)

// and the statement that message makes of the turn (saysNoTurn, saysTurnCut, saysTaskTurn).
type relaunchRecordRow struct {
	kind   letGoKind
	state  claimState
	keeps  ClaimState
	record recorded
	sent   firstPrompt
	says   string
}

func (row relaunchRecordRow) run(t *testing.T) {
	c := row.state.setup(t, row.state.kinds...)
	h := c.h
	letGo, process, from := h.generation(), h.locator(), len(h.prompts())
	suspends := len(h.calls("Suspend"))

	row.kind.drive(c)
	at := h.clock.Now()

	if row.keeps != "" {
		h.wantState(row.keeps)
		if got := h.claim().Locator; got == nil || *got != process {
			t.Errorf("the claim records the process %+v, want the one it ran, %+v, kept", got, process)
		}
		if got := len(h.calls("Suspend")); got != suspends {
			t.Errorf("Suspend calls = %d, want %d: nothing stopped the process", got, suspends)
		}
		h.wantOnlyTheOlderRecord()
		c.endCompaction(nil)
		h.wantNoTaskSentInterruptedWithoutItsRecord("", letGo, h.prompts()[from:])
		return
	}
	if row.record.cause == "" {
		h.wantOnlyTheOlderRecord()
	} else {
		want := EndedWork{At: at, Cause: row.record.cause, Died: row.kind.died, Generation: letGo, Turn: row.record.turn,
			TaskTurn: row.record.taskTurn, Background: len(row.state.kinds) > 0, Kinds: row.state.kinds, Reported: true}
		if row.kind.died {
			older := olderToldClaim().EndedWork
			want.Earlier = &older
			if row.sent == sentTaskTakenBack {
				want.TookBack = h.pending().ID
			}
		}
		h.wantEnded(want)
	}
	c.endCompaction(ErrCompactProcessGone)
	next := len(h.prompts())
	row.kind.next(h)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantNoTaskSentInterruptedWithoutItsRecord(row.record.cause, letGo, h.prompts()[from:])
	row.wantFirstPrompt(h, h.prompts()[next:])
	if row.record.cause != "" {
		h.wantEndedLine(row.record.cause)
	}
}

// wantFirstPrompt is the first of the messages the next process was sent (sent), as the row says:
func (row relaunchRecordRow) wantFirstPrompt(h *harness, sent []handedTask) {
	t := h.t
	t.Helper()
	if row.sent == sentNothing {
		if len(sent) != 0 {
			t.Errorf("the next process was sent %+v, want nothing: the claim holds no task and no record that tells", sent)
		}
		return
	}
	if len(sent) == 0 {
		t.Fatal("the next process was sent nothing, want the sentence of the let-go's record")
	}
	told, p := sent[0], h.pending()
	if told.DeliveryID != p.ID {
		t.Fatalf("the next process was sent %+v first, want the delivery the claim holds, %+v", told, p)
	}
	switch row.sent {
	case sentRecordAlone:
		if !p.Relaunch() {
			t.Errorf("the next process was sent %+v, want the daemon's own delivery of the record", p)
		}
	case sentTask, sentTaskTakenBack:
		interrupted := row.sent == sentTaskTakenBack
		if p.Relaunch() || p.Interrupted != interrupted || !strings.HasSuffix(told.Message, "\n\n"+p.Task) {
			t.Errorf("the next process was sent %+v as %+v, want the task the claim holds, interrupted = %v, behind the record's sentence",
				told, p, interrupted)
		}
	}
	wantSays(t, told.Message, "ended because "+row.record.cause+".", row.says)
	for _, other := range []string{saysNoTurn, saysTurnCut, saysTaskTurn} {
		if other != row.says {
			wantSaysNot(t, told.Message, other)
		}
	}
	if len(row.state.kinds) > 0 {
		wantSays(t, told.Message, saysSubagentStopped)
	} else {
		wantSaysNot(t, told.Message, "stopped with that process")
	}
}

func (h *harness) wantOnlyTheOlderRecord() {
	h.t.Helper()
	h.wantEnded(olderToldClaim().EndedWork)
	if lines := h.records.of(endedWorkLine); len(lines) != 0 {
		h.t.Errorf("logged %d lines that the relaunch ended work, want none", len(lines))
	}
}

// wantNoTaskSentInterruptedWithoutItsRecord is the rule the table holds, on every row's messages
// and the message says that the task's turn was interrupted and why. A row whose kind let no
// is that fault. And no message names the older let-go's cause (olderCause), nor says that the
func (h *harness) wantNoTaskSentInterruptedWithoutItsRecord(cause string, letGo uint64, sent []handedTask) {
	h.t.Helper()
	held := h.claim()
	for _, prompt := range sent {
		wantSaysNot(h.t, prompt.Message, olderCause, "the daemon recorded no cause")
		if p := held.Pending; p == nil || !p.Interrupted || prompt.DeliveryID != p.ID {
			continue
		}
		if ended := held.EndedWork; cause == "" || ended.Cause != cause || ended.Generation != letGo {
			h.t.Errorf("the task %s was sent as interrupted under the record %+v, want the record of this row's own let-go of launch %d, cause %q",
				prompt.DeliveryID, ended, letGo, cause)
		}
		wantSays(h.t, prompt.Message, saysTaskTurn, "ended because "+cause+".")
	}
}

// of the let-go that took it back, and no message names the older cause or says none was recorded.
//   - A retirement after prompt failures, in a turn, and in a compaction with or without a turn:
//     no bound for a take runs out to charge. A take disarms the bound (confirmCarrying,
//     TimerTurn), the bound decides nothing in working (noTake's row), and nothing is published to
//     a claim being compacted (sendPending), so noTake and chargePrompt are never reached.
//   - A stall backstop in no turn: the table ignores the backstop outside StateWorking
//     (fillTable's onStallBackstop rows).
//
// The stop records under its own cause (endStopped) in every state, and settle retires any task a
// take confirmed, and the retry that follows lets nothing go (revive's noEnd), so the retried
// process, holding no task, is sent the stop's record alone: of a turn cut off, the turn it was in
// and never the task's.
func TestARelaunchRecordsEveryLetGoKindInEveryClaimState(t *testing.T) {
	t.Parallel()
	subagent := []string{"subagent"}
	var (
		noTurn              = claimState{name: "no turn", kinds: subagent, setup: claimInNoTurn}
		inATurn             = claimState{name: "in a turn", kinds: subagent, setup: claimInATurn}
		compaction          = claimState{name: "in a compaction with no turn", kinds: subagent, setup: claimInACompaction}
		turnUnderCompaction = claimState{name: "in a compaction with a turn", kinds: subagent, setup: claimInATurnUnderACompaction}
	)
	var (
		retirement        = letGoKind{name: "a retirement after prompt failures", drive: retiresAfterPromptFailures, next: relaunchedToReady}
		deathBetweenTurns = letGoKind{name: "a death between turns", drive: dies, next: relaunchedToReady, died: true}
		deathInATurn      = letGoKind{name: "a death in a turn", drive: dies, next: relaunchedToReady, died: true}
		repoint           = letGoKind{name: "a repoint", drive: repoints, next: relaunchedToReady}
		stalePlugin       = letGoKind{name: "a stale-plugin relaunch", drive: relaunchesOntoTheCurrentPlugin, next: relaunchedToReady}
		operatorsRetry    = letGoKind{name: "an operator's retry", drive: stopsForTheOperator, next: retriedByTheOperator}
		stallBackstop     = letGoKind{name: "a stall backstop", drive: backstopsTheStall, next: relaunchedToReady}
		suspensionAtOnce  = letGoKind{name: "a suspension landing at once", drive: suspendsAtOnce, next: resumedByTheOperator}
	)
	var (
		suspensionAtTurnEnd = letGoKind{
			name: "a suspension landing at the turn's end", drive: suspendsAtTheTurnsEnd, next: resumedByTheOperator,
		}
		suspensionAtCompactionEnd = letGoKind{
			name: "a suspension landing at the compaction's end", drive: suspendsAtTheCompactionsEnd, next: resumedByTheOperator,
		}
		suspensionAtDeadline = letGoKind{
			name: "a suspension landing at the hold's deadline", drive: suspendsAtTheHoldsDeadline, next: resumedByTheOperator,
		}
		suspensionAtTurnEndAfterCompaction = letGoKind{
			name:  "a suspension landing at the turn's end, after the compaction's",
			drive: suspendsAtTheTurnsEndAfterTheCompactions, next: resumedByTheOperator,
		}
		suspensionAtCompactionEndAfterTurn = letGoKind{
			name:  "a suspension landing at the compaction's end, after the turn's",
			drive: suspendsAtTheCompactionsEndAfterTheTurns, next: resumedByTheOperator,
		}
	)
	var (
		died         = endDied(runtime.Observation{Kind: runtime.Gone})
		stalledTurn  = endStalled(backstopBound, true)
		stalledClaim = endStalled(backstopBound, false)
		suspended    = endSuspended(SuspendedByOperator)
	)
	for _, row := range []relaunchRecordRow{
		{kind: retirement, state: noTurn, record: recorded{cause: endRetired}, sent: sentTask, says: saysNoTurn},
		{kind: retirement, state: inATurn, keeps: StateWorking},
		{kind: retirement, state: compaction, keeps: StateWorking},
		{kind: retirement, state: turnUnderCompaction, keeps: StateWorking},

		{kind: deathBetweenTurns, state: noTurn, record: recorded{cause: died}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: deathInATurn, state: inATurn, record: recorded{cause: died, turn: true, taskTurn: true}, sent: sentTaskTakenBack, says: saysTaskTurn},
		{kind: deathBetweenTurns, state: compaction, record: recorded{cause: died}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: deathInATurn, state: turnUnderCompaction, record: recorded{cause: died, turn: true}, sent: sentRecordAlone, says: saysTurnCut},

		{kind: repoint, state: noTurn, record: recorded{cause: endRepointed}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: repoint, state: inATurn, record: recorded{cause: endRepointed, turn: true, taskTurn: true}, sent: sentTaskTakenBack, says: saysTaskTurn},
		{kind: repoint, state: compaction, record: recorded{cause: endRepointed}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: repoint, state: turnUnderCompaction, record: recorded{cause: endRepointed, turn: true}, sent: sentRecordAlone, says: saysTurnCut},

		{kind: stalePlugin, state: noTurn, record: recorded{cause: endStalePlugin}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: stalePlugin, state: inATurn, keeps: StateWorking},
		{kind: stalePlugin, state: compaction, keeps: StateWorking},
		{kind: stalePlugin, state: turnUnderCompaction, keeps: StateWorking},

		{kind: operatorsRetry, state: noTurn, record: recorded{cause: endStopped}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: operatorsRetry, state: inATurn, record: recorded{cause: endStopped, turn: true, taskTurn: true}, sent: sentRecordAlone, says: saysTurnCut},
		{kind: operatorsRetry, state: compaction, record: recorded{cause: endStopped}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: operatorsRetry, state: turnUnderCompaction, record: recorded{cause: endStopped, turn: true}, sent: sentRecordAlone, says: saysTurnCut},

		{kind: stallBackstop, state: noTurn, keeps: StateIdle},
		{kind: stallBackstop, state: inATurn, record: recorded{cause: stalledTurn, turn: true, taskTurn: true}, sent: sentTaskTakenBack, says: saysTaskTurn},
		{kind: stallBackstop, state: compaction, record: recorded{cause: stalledClaim}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: stallBackstop, state: turnUnderCompaction, record: recorded{cause: stalledTurn, turn: true}, sent: sentRecordAlone, says: saysTurnCut},

		{kind: suspensionAtOnce, state: noTurn, record: recorded{cause: suspended}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: suspensionAtTurnEnd, state: inATurn, record: recorded{cause: suspended}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: suspensionAtDeadline, state: inATurn, record: recorded{cause: suspended, turn: true, taskTurn: true}, sent: sentTaskTakenBack, says: saysTaskTurn},
		{kind: suspensionAtCompactionEnd, state: compaction, record: recorded{cause: suspended}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: suspensionAtDeadline, state: compaction, record: recorded{cause: suspended}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: suspensionAtTurnEndAfterCompaction, state: turnUnderCompaction, record: recorded{cause: suspended}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: suspensionAtCompactionEndAfterTurn, state: turnUnderCompaction, record: recorded{cause: suspended}, sent: sentRecordAlone, says: saysNoTurn},
		{kind: suspensionAtDeadline, state: turnUnderCompaction, record: recorded{cause: suspended, turn: true}, sent: sentRecordAlone, says: saysTurnCut},
	} {
		t.Run(row.kind.name+" / "+row.state.name, row.run)
	}
}

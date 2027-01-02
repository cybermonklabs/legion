package supervise

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const olderCause = "an older let-go's cause"

func olderToldClaim() Claim {
	c := queuedClaim()
	c.EndedWork = EndedWork{At: epoch.Add(-time.Hour), Cause: olderCause, Turn: true, TaskTurn: true,
		Reported: true, Told: true, ToldBy: "an older delivery"}
	return c
}

type claimState struct {
	name  string
	kinds []string
	setup func(t *testing.T, kinds ...string) *harness
}

func claimInNoTurn(t *testing.T, kinds ...string) *harness {
	t.Helper()
	return claimWithAnOlderRecord(t, StateIdle, kinds...)
}

func claimInATurn(t *testing.T, kinds ...string) *harness {
	t.Helper()
	return claimWithAnOlderRecord(t, StateWorking, kinds...)
}

func claimWithAnOlderRecord(t *testing.T, state ClaimState, kinds ...string) *harness {
	t.Helper()
	h := newHarnessOf(t, olderToldClaim())
	h.reach(state)
	h.advance(time.Second)
	h.reportActivity(kinds...)
	return h
}

type letGoKind struct {
	name  string
	drive func(h *harness)
	next  func(h *harness)
	died  bool
}

func dies(h *harness) {
	h.t.Helper()
	h.observe(runtime.Gone)
}

func repoints(h *harness) {
	h.t.Helper()
	h.observe(runtime.StaleAddress)
}

func stopsForTheOperator(h *harness) {
	h.t.Helper()
	h.must(RequestStop{Claim: h.token, By: AskedByOperator})
}

func ends(h *harness) {
	h.t.Helper()
	if err := h.handle(RequestEnd{Claim: h.token, Reason: "the tree lingers"}); err != nil && !errors.Is(err, ErrInTurn) {
		h.t.Fatalf("the daemon's end answered %v, want nil or ErrInTurn", err)
	}
}

func relaunchedToReady(h *harness) {
	h.t.Helper()
	h.relaunched()
}

func startedByTheOperator(h *harness) {
	h.t.Helper()
	h.must(RequestSpawn{Claim: h.token, Exempt: true})
	h.relaunched()
}

func retriedByTheOperator(h *harness) {
	h.t.Helper()
	h.must(RequestAskedRetry{Claim: h.token, By: AskedByOperator})
	h.relaunched()
}

type relaunchRecordRow struct {
	kind  letGoKind
	state claimState
	// keeps is the state of a claim whose process the let-go left, and cause is what a let-go records: empty where it cut nothing off.
	keeps ClaimState
	cause string
	turn  bool
	says  string
}

func (row relaunchRecordRow) run(t *testing.T) {
	h := row.state.setup(t, row.state.kinds...)
	stops := len(h.calls("Stop"))

	row.kind.drive(h)
	at := h.clock.Now()

	if row.keeps != "" {
		h.wantState(row.keeps)
		if h.claim().Locator == nil {
			t.Error("the claim records no process, want the one it ran kept")
		}
		if got := len(h.calls("Stop")); got != stops {
			t.Errorf("Stop calls = %d, want %d: nothing stopped the process", got, stops)
		}
		h.wantOnlyTheOlderRecord()
		return
	}
	if row.cause == "" {
		h.wantOnlyTheOlderRecord()
		row.kind.next(h)
		return
	}
	want := EndedWork{At: at, Cause: row.cause, Died: row.kind.died, Turn: row.turn,
		Background: len(row.state.kinds) > 0, Kinds: row.state.kinds, Reported: true}
	if row.kind.died {
		older := olderToldClaim().EndedWork
		want.Earlier = &older
	}
	want.Generation = h.claim().EndedWork.Generation
	h.wantEnded(want)
	row.kind.next(h)
	h.wantEndedLine(row.cause)
	sentence := RelaunchSentence(h.claim().EndedWork)
	wantSays(t, sentence, "ended because "+row.cause+".", row.says)
	wantSaysNot(t, sentence, olderCause)
	if len(row.state.kinds) > 0 {
		wantSays(t, sentence, saysSubagentStopped)
	} else {
		wantSaysNot(t, sentence, saysSubagentStopped)
	}
}

func (h *harness) wantOnlyTheOlderRecord() {
	h.t.Helper()
	h.wantEnded(olderToldClaim().EndedWork)
	if lines := h.records.of(endedWorkLine); len(lines) != 0 {
		h.t.Errorf("logged %d lines that the relaunch ended work, want none", len(lines))
	}
}

func TestARelaunchRecordsEveryLetGoKindInEveryClaimState(t *testing.T) {
	t.Parallel()
	subagent := []string{"subagent"}
	var (
		noTurn      = claimState{name: "no turn", kinds: subagent, setup: claimInNoTurn}
		noTurnQuiet = claimState{name: "no turn, its report saying nothing runs", setup: claimInNoTurn}
		inATurn     = claimState{name: "in a turn", kinds: subagent, setup: claimInATurn}
		inAQuiet    = claimState{name: "in a turn, its report saying nothing runs", setup: claimInATurn}
	)
	var (
		death          = letGoKind{name: "a death", drive: dies, next: relaunchedToReady, died: true}
		repoint        = letGoKind{name: "a repoint", drive: repoints, next: relaunchedToReady}
		operatorsRetry = letGoKind{name: "an operator's retry", drive: stopsForTheOperator, next: retriedByTheOperator}
		theDaemonsEnd  = letGoKind{name: "the daemon's end", drive: ends, next: startedByTheOperator}
	)
	died := endDied(runtime.Observation{Kind: runtime.Gone})
	for _, row := range []relaunchRecordRow{
		{kind: death, state: noTurn, cause: died, says: saysNoTurn},
		{kind: death, state: noTurnQuiet},
		{kind: death, state: inATurn, cause: died, turn: true, says: saysTurnCut},
		{kind: death, state: inAQuiet, cause: died, turn: true, says: saysTurnCut},

		{kind: repoint, state: noTurn, cause: endRepointed, says: saysNoTurn},
		{kind: repoint, state: noTurnQuiet},
		{kind: repoint, state: inATurn, cause: endRepointed, turn: true, says: saysTurnCut},
		{kind: repoint, state: inAQuiet, cause: endRepointed, turn: true, says: saysTurnCut},

		{kind: operatorsRetry, state: noTurn, cause: endStopped, says: saysNoTurn},
		{kind: operatorsRetry, state: noTurnQuiet},
		{kind: operatorsRetry, state: inATurn, cause: endStopped, turn: true, says: saysTurnCut},
		{kind: operatorsRetry, state: inAQuiet, cause: endStopped, turn: true, says: saysTurnCut},

		{kind: theDaemonsEnd, state: noTurn, cause: endEnded, says: saysNoTurn},
		{kind: theDaemonsEnd, state: noTurnQuiet},
		{kind: theDaemonsEnd, state: inATurn, keeps: StateWorking},
		{kind: theDaemonsEnd, state: inAQuiet, keeps: StateWorking},
	} {
		t.Run(row.kind.name+" / "+row.state.name, row.run)
	}
}

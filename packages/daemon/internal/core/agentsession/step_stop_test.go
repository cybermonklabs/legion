package agentsession

import (
	"reflect"
	"testing"
)

// steps feeds events to Step in order and answers the final state and each step's effects.
func steps(s State, events ...Event) (State, [][]Effect) {
	out := make([][]Effect, len(events))
	for i, e := range events {
		s, out[i] = Step(s, e)
	}
	return s, out
}

func wantEffects(t *testing.T, what string, got, want []Effect) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: effects %#v, want %#v", what, got, want)
	}
}

func hasEffect[T Effect](effects []Effect) bool {
	for _, e := range effects {
		if _, ok := e.(T); ok {
			return true
		}
	}
	return false
}

var (
	incI = Incarnation{Executor: "x1", ID: "i1"}
	idle = State{Seq: 10, Turn: 1, Phase: Idle, Shown: 10}
)

// A child whose first turn ended takes its next wake input as a root does: it starts turn 2.
func TestInputAfterAChildsTurnStartsATurn(t *testing.T) {
	s, effects := steps(State{Parent: "parent"},
		Input{Seq: 1, Wake: true},
		TurnStarted{Seq: 2, Turn: 1},
		Reply{Seq: 3, Turn: 1, Step: 1, RequestSeq: 1, Final: true},
		TurnEnded{Seq: 4, Turn: 1, Code: CodeDone},
		Input{Seq: 5, Wake: true},
	)
	wantEffects(t, "the first turn's end", effects[3], nil)
	wantEffects(t, "the second input", effects[4], []Effect{StartTurn{Turn: 2, Inputs: []int64{5}}})
	if s.Turn != 2 || s.Phase != Starting {
		t.Fatalf("after the second input the child is at turn %d, phase %d; want turn 2 starting", s.Turn, s.Phase)
	}
}

// A stop cancels the running turn as a cancel does.
func TestStopCancelsTheTurn(t *testing.T) {
	_, effects := steps(State{},
		Input{Seq: 1, Wake: true},
		TurnStarted{Seq: 2, Turn: 1},
		StopRequested{Seq: 3},
	)
	wantEffects(t, "the stop", effects[2], []Effect{
		ApplyCancel{Turn: 1, Code: CodeCancelled},
		EndTurn{Code: CodeCancelled, Inputs: []int64{1}},
	})
}

// A turn still starting when a stop comes ends at its start: no model call.
func TestStartingTurnEndsAtItsStart(t *testing.T) {
	_, effects := steps(State{},
		Input{Seq: 1, Wake: true},
		StopRequested{Seq: 2},
		TurnStarted{Seq: 3, Turn: 1},
	)
	wantEffects(t, "the stop", effects[1], []Effect{ApplyCancel{Turn: 1, Code: CodeCancelled}})
	wantEffects(t, "the turn's start", effects[2], []Effect{EndTurn{Code: CodeCancelled, Inputs: []int64{1}}})
}

// An idle session's stop completes only after the record of its children is in and each of them
// stopped; with no children, once the record is in.
func TestIdleRootWaitsForItsChildrenRecord(t *testing.T) {
	_, effects := steps(idle,
		StopRequested{Seq: 11},
		ChildrenStopping{Seq: 12, Request: 11, Children: []ChildAsk{{Child: "B", Request: 11}}},
		ChildStopped{Seq: 13, Child: "B", Request: 11},
	)
	wantEffects(t, "the request", effects[0], nil)
	wantEffects(t, "the record of child B", effects[1], nil)
	wantEffects(t, "B's stop", effects[2], []Effect{CompleteStop{Request: 11}})
	_, effects = steps(idle, StopRequested{Seq: 11}, ChildrenStopping{Seq: 12, Request: 11})
	wantEffects(t, "an empty record", effects[1], []Effect{CompleteStop{Request: 11}})
}

// No compaction starts while a stop is pending; one already running finishes before the stop
// completes; Recovered drops a kept one.
func TestNoCompactionDuringStop(t *testing.T) {
	_, effects := steps(idle, StopRequested{Seq: 11}, ContextFull{Method: "soft"})
	wantEffects(t, "a full window during a stop", effects[1], []Effect{CompactSkipped{Reason: ReasonStopping}})

	s, effects := steps(idle,
		ContextFull{Method: "soft"},
		StopRequested{Seq: 11},
		ChildrenStopping{Seq: 12, Request: 11},
	)
	wantEffects(t, "the compaction", effects[0], []Effect{Compact{Method: "soft", CoversTo: 10}})
	wantEffects(t, "the record while compacting", effects[2], nil)
	_, after := Step(s, Checkpoint{Seq: 13, CoversTo: 10})
	wantEffects(t, "the checkpoint", after, []Effect{CompleteStop{Request: 11}})

	s, _ = steps(idle, ContextFull{Method: "soft"}, StopRequested{Seq: 11})
	s, effects = steps(s, Recovered{})
	if hasEffect[Compact](effects[0]) || !hasEffect[CompactSkipped](effects[0]) || s.Compacting {
		t.Fatalf("Recovered during a stop: effects %#v, compacting %v; want the compaction dropped as stopping", effects[0], s.Compacting)
	}
}

// executorTurn runs one turn whose executor-placed call started on incarnation I and ended; it
// leaves the session idle at seq 8.
func executorTurn(t *testing.T, result ResultStatus) State {
	t.Helper()
	s, _ := steps(State{},
		Input{Seq: 1, Wake: true},
		TurnStarted{Seq: 2, Turn: 1},
		Reply{Seq: 3, Turn: 1, Step: 1, RequestSeq: 1, Calls: []ToolCall{{ID: "c1", Placement: PlaceExecutor}}},
		ToolPlanned{Seq: 4, Call: "c1"},
		ToolStarted{Seq: 5, Call: "c1", Incarnation: incI},
		ToolResult{Seq: 6, Call: "c1", Status: result},
		Reply{Seq: 7, Turn: 1, Step: 2, RequestSeq: 6, Final: true},
		TurnEnded{Seq: 8, Turn: 1, Code: CodeDone},
	)
	if s.Phase != Idle {
		t.Fatalf("the executor turn left phase %d; want idle", s.Phase)
	}
	return s
}

// A stop completes only on evidence that the processes an executor started ended: a report whose
// cutoff covers the last start, or a fence. The core asks once per newest request; a tool_result,
// of any status, is no evidence; a driver-placed call needs none.
func TestStopNeedsEvidence(t *testing.T) {
	for _, status := range []ResultStatus{ResultOK, ResultError, ResultCancelled, ResultTimeout, ResultMayHaveRun, ResultNotStarted} {
		s := executorTurn(t, status)
		if len(s.AwaitingEvidence) != 1 || s.AwaitingEvidence[0].Incarnation != incI {
			t.Fatalf("after a %s result the evidence waits are %+v; want incarnation i1", status, s.AwaitingEvidence)
		}
	}
	s := executorTurn(t, ResultOK)
	s, effects := steps(s,
		StopRequested{Seq: 9},
		ChildrenStopping{Seq: 10, Request: 9},
		RetryStops{},
		EvidenceAsked{Seq: 11, Request: 9, Unresolved: []Incarnation{incI}},
		RetryStops{},
	)
	wantEffects(t, "the record", effects[1], []Effect{EndProcesses{Request: 9, Incarnations: []Incarnation{incI}}})
	for i := 2; i < 5; i++ {
		wantEffects(t, "a step with the evidence still missing", effects[i], nil)
	}
	_, ended := Step(s, ProcessesEnded{Seq: 12, Incarnation: incI, Generation: 1, Cutoff: 5})
	wantEffects(t, "the reaper's report", ended, []Effect{CompleteStop{Request: 9}})
	_, fenced := Step(s, CallsFenced{Seq: 12, Incarnation: incI})
	wantEffects(t, "the fence", fenced, []Effect{CompleteStop{Request: 9}})

	driver, _ := steps(State{},
		Input{Seq: 1, Wake: true},
		TurnStarted{Seq: 2, Turn: 1},
		Reply{Seq: 3, Turn: 1, Step: 1, RequestSeq: 1, Calls: []ToolCall{{ID: "d1", Placement: PlaceDriver}}},
		ToolPlanned{Seq: 4, Call: "d1"},
		ToolStarted{Seq: 5, Call: "d1", Incarnation: incI},
	)
	if len(driver.AwaitingEvidence) != 0 {
		t.Fatalf("a driver-placed call left evidence waits %+v; want none", driver.AwaitingEvidence)
	}
}

// A report whose cutoff is before the incarnation's last start leaves it waiting.
func TestStaleReportLeavesItAwaiting(t *testing.T) {
	s, effects := steps(State{Seq: 29},
		ToolStarted{Seq: 30, Call: "c1", Incarnation: incI},
		StopRequested{Seq: 31},
		ChildrenStopping{Seq: 32, Request: 31},
		ProcessesEnded{Seq: 33, Incarnation: incI, Generation: 1, Cutoff: 20},
		ProcessesEnded{Seq: 34, Incarnation: incI, Generation: 2, Cutoff: 30},
	)
	wantEffects(t, "the stale report", effects[3], nil)
	wantEffects(t, "the covering report", effects[4], []Effect{CompleteStop{Request: 31}})
	if len(s.AwaitingEvidence) != 0 {
		t.Fatalf("waits %+v after the covering report; want none", s.AwaitingEvidence)
	}
}

// A lost reaper generation waits for a fence, or for a report of the session's whole control
// group; a report of the next generation alone does not end it.
func TestCoreLostGenerationWaitsForAFence(t *testing.T) {
	s, effects := steps(State{Seq: 38},
		ProcessesLost{Seq: 39, Incarnation: incI},
		ToolStarted{Seq: 40, Call: "c1", Incarnation: incI},
		StopRequested{Seq: 41},
		ChildrenStopping{Seq: 42, Request: 41},
		ProcessesEnded{Seq: 43, Incarnation: incI, Generation: 2, Cutoff: 40},
	)
	wantEffects(t, "the next generation's report", effects[4], nil)
	if len(s.AwaitingEvidence) != 1 || !s.AwaitingEvidence[0].Lost {
		t.Fatalf("waits %+v after the next generation's report; want i1 still lost", s.AwaitingEvidence)
	}
	_, fenced := Step(s, CallsFenced{Seq: 44, Incarnation: incI})
	wantEffects(t, "the fence", fenced, []Effect{CompleteStop{Request: 41}})

	_, effects = steps(State{Seq: 38},
		ProcessesLost{Seq: 39, Incarnation: incI},
		ToolStarted{Seq: 40, Call: "c1", Incarnation: incI},
		StopRequested{Seq: 41},
		ChildrenStopping{Seq: 42, Request: 41},
		ProcessesEnded{Seq: 43, Incarnation: incI, Generation: 2, Cutoff: 40, Scope: ScopeSessionCgroup},
	)
	wantEffects(t, "the control group's report", effects[4], []Effect{CompleteStop{Request: 41}})
}

// completing is a held session with input 12 waiting whose stop 13 emitted CompleteStop.
func completing(t *testing.T) State {
	t.Helper()
	s, effects := steps(idle,
		HoldSet{Seq: 11, Origins: []string{"root"}},
		Input{Seq: 12, Wake: true},
		StopRequested{Seq: 13},
		ChildrenStopping{Seq: 14, Request: 13},
	)
	wantEffects(t, "the record", effects[3], []Effect{CompleteStop{Request: 13, Settled: []int64{12}}})
	return s
}

// A refused completion makes its stop pending again with its inputs waiting, and emits nothing;
// the stop completes again with the same inputs once nothing blocks it: at RetryStops when nothing
// does, or when the new child it waited for stopped.
func TestCompleteRefusedClearsCompleting(t *testing.T) {
	s, effects := steps(completing(t), CompleteRefused{Request: 13})
	wantEffects(t, "the refusal", effects[0], nil)
	if s.Stops[0].Completing || s.Stops[0].Settled != nil || !reflect.DeepEqual(s.Waiting, []int64{12}) {
		t.Fatalf("after the refusal stop %+v, waiting %v; want it pending with input 12 waiting", s.Stops[0], s.Waiting)
	}
	_, retried := Step(s, RetryStops{})
	wantEffects(t, "the retry", retried, []Effect{CompleteStop{Request: 13, Settled: []int64{12}}})

	s, effects = steps(completing(t),
		ChildrenStopping{Seq: 15, Request: 13, Children: []ChildAsk{{Child: "C", Request: 13}}},
		CompleteRefused{Request: 13},
		RetryStops{},
		ChildStopped{Seq: 16, Child: "C", Request: 13},
	)
	wantEffects(t, "the refusal with child C stopping", effects[1], nil)
	wantEffects(t, "the retry with child C stopping", effects[2], nil)
	wantEffects(t, "C's stop", effects[3], []Effect{CompleteStop{Request: 13, Settled: []int64{12}}})
}

// A running turn's stop waits for the turn to end and for each child.
func TestStopWaitsForChildren(t *testing.T) {
	_, effects := steps(State{},
		Input{Seq: 1, Wake: true},
		TurnStarted{Seq: 2, Turn: 1},
		Reply{Seq: 3, Turn: 1, Step: 1, RequestSeq: 1, Calls: []ToolCall{{ID: "task", Placement: PlaceDriver}}},
		ToolPlanned{Seq: 4, Call: "task"},
		StopRequested{Seq: 5},
		ChildrenStopping{Seq: 6, Request: 5, Children: []ChildAsk{{Child: "B", Request: 5}}},
		ToolResult{Seq: 7, Call: "task", Status: ResultCancelled},
		TurnEnded{Seq: 8, Turn: 1, Code: CodeCancelled},
		ChildStopped{Seq: 9, Child: "B", Request: 5},
	)
	for i := 4; i < 8; i++ {
		if hasEffect[CompleteStop](effects[i]) {
			t.Fatalf("step %d completed the stop before child B stopped: %#v", i, effects[i])
		}
	}
	wantEffects(t, "B's stop", effects[8], []Effect{CompleteStop{Request: 5}})
}

// A session held from two origins starts no turn until both release it.
func TestTwoOriginsHold(t *testing.T) {
	_, effects := steps(idle,
		HoldSet{Seq: 11, Origins: []string{"o1", "o2"}},
		Input{Seq: 12, Wake: true},
		HoldReleased{Seq: 13, Origin: "o1"},
		HoldReleased{Seq: 14, Origin: "o2"},
	)
	wantEffects(t, "the input while held", effects[1], nil)
	wantEffects(t, "the first release", effects[2], nil)
	wantEffects(t, "the second release", effects[3], []Effect{StartTurn{Turn: 2, Inputs: []int64{12}}})
}

// A wake input that waited when the stop committed is settled by its completion and never runs;
// one after the request starts a turn once the stop completed.
func TestSettlement(t *testing.T) {
	_, effects := steps(State{},
		Input{Seq: 1, Wake: true},
		TurnStarted{Seq: 2, Turn: 1},
		Input{Seq: 3, Wake: true},
		StopRequested{Seq: 4},
		Input{Seq: 5, Wake: true},
		ChildrenStopping{Seq: 6, Request: 4},
		TurnEnded{Seq: 7, Turn: 1, Code: CodeCancelled},
		StopComplete{Seq: 8, Request: 4},
	)
	wantEffects(t, "the input after the request", effects[4], nil)
	wantEffects(t, "the turn's end", effects[6], []Effect{CompleteStop{Request: 4, Settled: []int64{3}}})
	wantEffects(t, "the completion", effects[7], []Effect{StartTurn{Turn: 2, Inputs: []int64{5}}})
}

// Two stops each settle the inputs that waited before them, once.
func TestTwoStopsEachSettledOnce(t *testing.T) {
	_, effects := steps(idle,
		HoldSet{Seq: 11, Origins: []string{"root"}},
		Input{Seq: 15, Wake: true},
		StopRequested{Seq: 20},
		Input{Seq: 22, Wake: true},
		StopRequested{Seq: 24},
		ChildrenStopping{Seq: 25, Request: 20},
		ChildrenStopping{Seq: 26, Request: 24},
	)
	wantEffects(t, "the first record", effects[5], nil)
	wantEffects(t, "the second record", effects[6], []Effect{
		CompleteStop{Request: 20, Settled: []int64{15}},
		CompleteStop{Request: 24, Settled: []int64{22}},
	})
}

func TestStopCompletionsKeepPriorSettlementBelowTheRequest(t *testing.T) {
	for _, tc := range []struct {
		name    string
		event   Event
		stops   []Stop
		waiting []int64
		want    []Stop
		pending []int64
		effects []Effect
	}{
		{
			name:    "retry returns prior input after request",
			event:   RetryStops{},
			stops:   []Stop{{Seq: 7, Asked: true, Settled: []int64{9}}},
			want:    []Stop{{Seq: 7, Asked: true, Completing: true}},
			pending: []int64{9},
			effects: []Effect{CompleteStop{Request: 7}},
		},
		{
			name:    "retry preserves boundary and duplicate inputs",
			event:   RetryStops{},
			stops:   []Stop{{Seq: 7, Asked: true, Settled: []int64{3, 7, 9, 3}}},
			waiting: []int64{1, 7, 3, 9},
			want:    []Stop{{Seq: 7, Asked: true, Completing: true, Settled: []int64{3, 3, 1, 3}}},
			pending: []int64{7, 9, 7, 9},
			effects: []Effect{CompleteStop{Request: 7, Settled: []int64{3, 3, 1, 3}}},
		},
		{
			name:    "recovery returns prior input after request",
			event:   Recovered{},
			stops:   []Stop{{Seq: 7, Asked: true, Completing: true, Settled: []int64{9}}},
			want:    []Stop{{Seq: 7, Asked: true, Completing: true}},
			pending: []int64{9},
			effects: []Effect{CompleteStop{Request: 7}},
		},
		{
			name:    "recovery repeats only prior settlement",
			event:   Recovered{},
			stops:   []Stop{{Seq: 7, Asked: true, Completing: true, Settled: []int64{3, 7, 9, 3}}},
			waiting: []int64{1, 7, 3, 9},
			want:    []Stop{{Seq: 7, Asked: true, Completing: true, Settled: []int64{3, 3}}},
			pending: []int64{1, 7, 3, 9, 7, 9},
			effects: []Effect{CompleteStop{Request: 7, Settled: []int64{3, 3}}},
		},
		{
			name:  "retry returns inputs for a later stop",
			event: RetryStops{},
			stops: []Stop{
				{Seq: 7, Asked: true, Settled: []int64{9, 3}},
				{Seq: 11, Asked: true, Settled: []int64{14, 5}},
			},
			waiting: []int64{7, 9, 3, 11},
			want: []Stop{
				{Seq: 7, Asked: true, Completing: true, Settled: []int64{3, 3}},
				{Seq: 11, Asked: true, Completing: true, Settled: []int64{5, 9, 7, 9}},
			},
			pending: []int64{14, 11},
			effects: []Effect{
				CompleteStop{Request: 7, Settled: []int64{3, 3}},
				CompleteStop{Request: 11, Settled: []int64{5, 9, 7, 9}},
			},
		},
		{
			name:  "recovery returns inputs in stop order",
			event: Recovered{},
			stops: []Stop{
				{Seq: 7, Asked: true, Completing: true, Settled: []int64{9, 3}},
				{Seq: 11, Asked: true, Completing: true, Settled: []int64{14, 5}},
			},
			waiting: []int64{7, 9, 3, 11},
			want: []Stop{
				{Seq: 7, Asked: true, Completing: true, Settled: []int64{3}},
				{Seq: 11, Asked: true, Completing: true, Settled: []int64{5}},
			},
			pending: []int64{7, 9, 3, 11, 9, 14},
			effects: []Effect{
				CompleteStop{Request: 7, Settled: []int64{3}},
				CompleteStop{Request: 11, Settled: []int64{5}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Init(StateVersion, EncodeState(State{Seq: 20, Stops: tc.stops, Waiting: tc.waiting}))
			if err != nil {
				t.Fatal(err)
			}
			before := EncodeState(s)
			inputs := func(st State) map[int64]int {
				counts := map[int64]int{}
				for _, q := range st.Waiting {
					counts[q]++
				}
				for _, stop := range st.Stops {
					for _, q := range stop.Settled {
						counts[q]++
					}
				}
				return counts
			}
			got, effects := Step(s, tc.event)
			wantEffects(t, tc.name, effects, tc.effects)
			if !reflect.DeepEqual(got.Stops, tc.want) || !reflect.DeepEqual(got.Waiting, tc.pending) {
				t.Fatalf("stops %+v, waiting %v; want stops %+v, waiting %v", got.Stops, got.Waiting, tc.want, tc.pending)
			}
			if !reflect.DeepEqual(inputs(s), inputs(got)) {
				t.Fatalf("input multiplicities changed: before %v, after %v", inputs(s), inputs(got))
			}
			if !reflect.DeepEqual(EncodeState(s), before) {
				t.Fatal("completion mutated the input state")
			}
			_, repeated := Step(got, RetryStops{})
			wantEffects(t, "a second retry", repeated, nil)
		})
	}
}

func TestBlockedStatesEmitNoWork(t *testing.T) {
	for _, hold := range []bool{false, true} {
		for _, tc := range []struct {
			name  string
			state State
			event Event
		}{
			{
				name:  "recording a plan while idle",
				state: State{Seq: 10, Calls: []Call{{ID: "c", Placement: PlaceExecutor, Status: Planning}}},
				event: ToolPlanned{Seq: 11, Call: "c"},
			},
			{
				name:  "recovering a planned call while idle",
				state: State{Seq: 10, Calls: []Call{{ID: "c", Placement: PlaceExecutor, Status: Planned}}},
				event: Recovered{},
			},
			{
				name:  "recovering a cancelled model call",
				state: State{Seq: 10, Phase: Running, Calling: true, Cancel: Cancelled},
				event: Recovered{},
			},
		} {
			mode := "stop"
			if hold {
				mode = "hold"
			}
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				if hold {
					tc.state.Held = []string{"root"}
				} else {
					tc.state.Stops = []Stop{{Seq: 7}}
				}
				s, err := Init(StateVersion, EncodeState(tc.state))
				if err != nil {
					t.Fatal(err)
				}
				_, effects := Step(s, tc.event)
				if hasEffect[RunTool](effects) || hasEffect[CallModel](effects) || hasEffect[Compact](effects) {
					t.Fatalf("work emitted while blocked: %#v", effects)
				}
			})
		}
	}
}

// Recovered emits the stop work still owed: a completion not yet written, and a request for
// evidence that a later holder must make again.
func TestRecoveredReEmitsStopWork(t *testing.T) {
	_, effects := steps(completing(t), Recovered{})
	wantEffects(t, "Recovered while completing", effects[0], []Effect{CompleteStop{Request: 13, Settled: []int64{12}}})

	s, _ := steps(executorTurn(t, ResultOK), StopRequested{Seq: 9}, ChildrenStopping{Seq: 10, Request: 9})
	_, effects = steps(s, Recovered{})
	wantEffects(t, "Recovered while evidence is missing", effects[0], []Effect{EndProcesses{Request: 9, Incarnations: []Incarnation{incI}}})
}

// Every stop event of the log moves the state's seq, and one at or below it is ignored.
func TestEveryStopEventAdvancesSeq(t *testing.T) {
	for _, e := range []func(seq int64) Event{
		func(q int64) Event { return StopRequested{Seq: q} },
		func(q int64) Event { return ChildrenStopping{Seq: q} },
		func(q int64) Event { return ChildStopped{Seq: q} },
		func(q int64) Event { return StopComplete{Seq: q} },
		func(q int64) Event { return HoldSet{Seq: q} },
		func(q int64) Event { return HoldReleased{Seq: q} },
		func(q int64) Event { return ProcessesEnded{Seq: q} },
		func(q int64) Event { return ProcessesLost{Seq: q, Incarnation: incI} },
		func(q int64) Event { return CallsFenced{Seq: q} },
		func(q int64) Event { return EvidenceAsked{Seq: q} },
	} {
		if s, _ := Step(idle, e(11)); s.Seq != 11 {
			t.Errorf("%T at seq 11 left the state at seq %d", e(11), s.Seq)
		}
		if s, effects := Step(idle, e(10)); !reflect.DeepEqual(s, idle) || effects != nil {
			t.Errorf("%T at seq 10 changed the state at seq 10: %+v, %#v", e(10), s, effects)
		}
	}
}

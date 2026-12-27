package agentsession

import (
	"reflect"
	"testing"
)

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

func TestStartingTurnEndsAtItsStart(t *testing.T) {
	_, effects := steps(State{},
		Input{Seq: 1, Wake: true},
		StopRequested{Seq: 2},
		TurnStarted{Seq: 3, Turn: 1},
	)
	wantEffects(t, "the stop", effects[1], []Effect{ApplyCancel{Turn: 1, Code: CodeCancelled}})
	wantEffects(t, "the turn's start", effects[2], []Effect{EndTurn{Code: CodeCancelled, Inputs: []int64{1}}})
}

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

	s, _ = steps(idle, ContextFull{Method: "soft"}, StopRequested{Seq: 11}, ChildrenStopping{Seq: 12, Request: 11})
	s, effects = steps(s, Recovered{})
	wantEffects(t, "recovery asks for the stopping terminal", effects[0], []Effect{CompactSkipped{Reason: ReasonStopping}})
	if !s.Compacting {
		t.Fatal("recovery cleared the compaction before its durable terminal")
	}
	s, after = Step(s, CompactFailed{Stopping: true})
	wantEffects(t, "the stopping terminal", after, []Effect{CompleteStop{Request: 11}})
	if s.Compacting || s.Method != "" || s.CoversTo != 0 {
		t.Fatalf("the terminal left compaction state %+v", s)
	}
}

func TestRecoveryKeepsRecordedEvidenceRound(t *testing.T) {
	s, _ := steps(executorTurn(t, ResultOK),
		StopRequested{Seq: 9}, ChildrenStopping{Seq: 10, Request: 9},
		EvidenceAsked{Seq: 11, Request: 9, Unresolved: []Incarnation{incI}},
	)
	recovered, effects := Step(s, Recovered{})
	wantEffects(t, "the recorded evidence round needs no second request", effects, nil)
	if recovered.Asking != 9 || recovered.EvidenceRound != 9 {
		t.Fatalf("recovery forgot the durable round: asking %d, recorded %d", recovered.Asking, recovered.EvidenceRound)
	}
	live, _ := Step(recovered, Input{Seq: 12})
	rebuilt, _ := Step(s, Input{Seq: 12})
	if !reflect.DeepEqual(live, rebuilt) {
		t.Fatalf("a local recovery changed the replayed state: live %+v; rebuilt %+v", live, rebuilt)
	}
}

func TestStopCompleteClearsOnlyFinalEvidenceRound(t *testing.T) {
	for _, held := range []bool{false, true} {
		s := State{
			Seq: 10, Asking: 9, EvidenceRound: 9,
			Stops: []Stop{{Seq: 7, Asked: true, Completing: true}, {Seq: 9, Asked: true, Completing: true}},
		}
		if held {
			s.Held = []string{"root"}
		}
		s, effects := Step(s, StopComplete{Seq: 11, Request: 7})
		wantEffects(t, "the earlier stop's completion", effects, nil)
		if s.Asking != 9 || s.EvidenceRound != 9 {
			t.Fatalf("the earlier completion cleared an active round: %+v", s)
		}
		s, effects = Step(s, StopComplete{Seq: 12, Request: 9})
		wantEffects(t, "the final stop's completion", effects, nil)
		if s.Asking != 0 || s.EvidenceRound != 0 {
			t.Fatalf("the final completion kept obsolete markers: asking %d, recorded %d", s.Asking, s.EvidenceRound)
		}
		if held && !reflect.DeepEqual(s.Held, []string{"root"}) {
			t.Fatalf("the final completion changed the origin hold: %v", s.Held)
		}
	}
}

func TestStoppingCompactionPreservesTurnReason(t *testing.T) {
	s := State{
		Seq: 10, Turn: 1, Phase: Running, Calling: true, Code: CodeCostLimit,
		Compacting: true, Method: "soft", CoversTo: 5,
	}
	want := s
	want.Compacting, want.Method, want.CoversTo = false, "", 0
	for _, historyRefused := range []bool{false, true} {
		got, effects := Step(s, CompactFailed{Stopping: true, HistoryRefused: historyRefused})
		wantEffects(t, "a stopping terminal adds no new turn outcome", effects, nil)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("the stopping terminal changed more than compaction state: %+v; want %+v", got, want)
		}
	}
}

func TestCompactionBoundaryIsAPureQuery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  State
		cut    int64
		reason string
	}{
		{name: "shown cut", state: State{Seq: 10, Shown: 10}, cut: 10},
		{
			name:  "automatic compaction reserves nothing for manual query",
			state: State{Seq: 10, Shown: 10, Compacting: true, Method: "soft", CoversTo: 4, Waiting: []int64{9}},
			cut:   10,
		},
		{
			name:   "stop takes precedence over active automatic compaction",
			state:  State{Seq: 10, Shown: 10, Compacting: true, Method: "soft", CoversTo: 4, Stops: []Stop{{Seq: 7}}},
			reason: ReasonStopping,
		},
		{name: "ancestor hold", state: State{Seq: 10, Shown: 10, Held: []string{"root"}}, reason: ReasonStopping},
		{name: "no shown prefix", state: State{Seq: 10}, reason: ReasonNothingToCompact},
		{name: "already covered", state: State{Seq: 10, Shown: 10, Floor: 10}, reason: ReasonNothingToCompact},
		{
			name:  "unanswered request stays after cut",
			state: State{Seq: 10, Shown: 10, Phase: Running, Calling: true, Step: 1, Started: []int64{4}},
			cut:   3,
		},
		{
			name:  "unseen tool result keeps its reply",
			state: State{Seq: 10, Shown: 6, Calls: []Call{{ID: "c", Opened: 5, Closed: 8, Status: Done}}},
			cut:   4,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := EncodeState(tc.state)
			cut, reason := CompactionBoundary(tc.state)
			if cut != tc.cut || reason != tc.reason {
				t.Fatalf("boundary = %d, %q; want %d, %q", cut, reason, tc.cut, tc.reason)
			}
			if !reflect.DeepEqual(EncodeState(tc.state), before) {
				t.Fatal("boundary query changed the core state")
			}
		})
	}
}

func TestAutomaticTerminalRebuildsRecoveredSettlement(t *testing.T) {
	before, _ := steps(State{},
		Input{Seq: 1, Wake: true}, TurnStarted{Seq: 2, Turn: 1},
		Reply{Seq: 3, Turn: 1, Step: 1, RequestSeq: 2, Final: true},
		TurnEnded{Seq: 4, Turn: 1, Code: CodeDone},
		Input{Seq: 5, Wake: true}, TurnStarted{Seq: 6, Turn: 2}, Input{Seq: 7, Wake: true},
	)
	live, effects := Step(before, ContextFull{Method: "soft"})
	wantEffects(t, "automatic preflight before sending the model request", effects, []Effect{Compact{Method: "soft", CoversTo: 2}})
	afterStart := []Event{
		StopRequested{Seq: 8}, CancelApplied{Seq: 9, Turn: 2, Code: CodeCancelled},
		ChildrenStopping{Seq: 10, Request: 8}, Input{Seq: 11, Wake: true},
	}
	live, _ = steps(live, afterStart...)
	rebuilt, _ := steps(before, afterStart...)
	live, effects = Step(live, Recovered{})
	wantEffects(t, "recovery still owes the turn and compaction terminals", effects, []Effect{
		EndTurn{Code: CodeCancelled, Inputs: []int64{5}},
		CompactSkipped{Reason: ReasonStopping},
	})
	if !live.Compacting || live.Method != "soft" || live.CoversTo != 2 {
		t.Fatalf("recovery changed automatic compaction before its terminal: %+v", live)
	}
	live, effects = Step(live, CompactFailed{Stopping: true})
	wantEffects(t, "the compaction terminal cannot complete a running turn", effects, nil)
	rebuilt, replayed := Step(rebuilt, CompactFailed{Stopping: true})
	if !reflect.DeepEqual(live, rebuilt) || !reflect.DeepEqual(effects, replayed) {
		t.Fatalf("automatic terminal disagrees after local recovery: live %+v %#v; rebuilt %+v %#v", live, effects, rebuilt, replayed)
	}
	live, effects = Step(live, TurnEnded{Seq: 12, Turn: 2, Code: CodeCancelled})
	rebuilt, replayed = Step(rebuilt, TurnEnded{Seq: 12, Turn: 2, Code: CodeCancelled})
	wantEffects(t, "only the earlier waiting input is settled", effects, []Effect{CompleteStop{Request: 8, Settled: []int64{7}}})
	if !reflect.DeepEqual(live, rebuilt) || !reflect.DeepEqual(effects, replayed) {
		t.Fatalf("turn terminal disagrees after local recovery: live %+v %#v; rebuilt %+v %#v", live, effects, rebuilt, replayed)
	}
	live, effects = Step(live, StopComplete{Seq: 13, Request: 8})
	rebuilt, replayed = Step(rebuilt, StopComplete{Seq: 13, Request: 8})
	wantEffects(t, "the later waiting input continues once", effects, []Effect{StartTurn{Turn: 3, Inputs: []int64{11}}})
	if !reflect.DeepEqual(live, rebuilt) || !reflect.DeepEqual(effects, replayed) {
		t.Fatalf("stop settlement disagrees after local recovery: live %+v %#v; rebuilt %+v %#v", live, effects, rebuilt, replayed)
	}
}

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

func TestProcessReportChangesOnlyItsEligibleWait(t *testing.T) {
	for _, tc := range []struct {
		name  string
		waits []EvidenceWait
		want  []EvidenceWait
	}{
		{
			name: "stale wait before eligible duplicate",
			waits: []EvidenceWait{
				{Incarnation: incI, LastStarted: 10},
				{Incarnation: incI, LastStarted: 5},
			},
			want: []EvidenceWait{{Incarnation: incI, LastStarted: 10}},
		},
		{
			name: "lost wait after eligible duplicate",
			waits: []EvidenceWait{
				{Incarnation: incI, LastStarted: 5},
				{Incarnation: incI, LastStarted: 4, Lost: true},
			},
			want: []EvidenceWait{{Incarnation: incI, LastStarted: 4, Lost: true}},
		},
		{
			name: "only selected lost wait receives cutoff",
			waits: []EvidenceWait{
				{Incarnation: incI, LastStarted: 10, Covered: 1},
				{Incarnation: incI, LastStarted: 5, Covered: 2, Lost: true},
			},
			want: []EvidenceWait{
				{Incarnation: incI, LastStarted: 10, Covered: 1},
				{Incarnation: incI, LastStarted: 5, Covered: 5, Lost: true},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Init(StateVersion, EncodeState(State{
				Seq: 30, Stops: []Stop{{Seq: 20, Asked: true}}, Asking: 20,
				AwaitingEvidence: tc.waits,
			}))
			if err != nil {
				t.Fatal(err)
			}
			before := EncodeState(s)
			next, effects := Step(s, ProcessesEnded{Seq: 31, Incarnation: incI, Generation: 1, Cutoff: 5})
			if !reflect.DeepEqual(next.AwaitingEvidence, tc.want) {
				t.Fatalf("evidence waits %+v, want %+v", next.AwaitingEvidence, tc.want)
			}
			wantEffects(t, "an unresolved wait still blocks completion", effects, nil)
			if !reflect.DeepEqual(EncodeState(s), before) {
				t.Fatal("the process report mutated its input state")
			}
			next, effects = Step(next, CallsFenced{Seq: 32, Incarnation: incI})
			if len(next.AwaitingEvidence) != 0 {
				t.Fatalf("a fence left evidence waits %+v", next.AwaitingEvidence)
			}
			wantEffects(t, "the fence covers every wait of the incarnation", effects, []Effect{CompleteStop{Request: 20}})
		})
	}
}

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
			{
				name:  "paused reply after cancellation",
				state: State{Seq: 10, Turn: 1, Step: 1, Phase: Running, Calling: true, Cancel: Cancelled},
				event: Reply{Seq: 11, Turn: 1, Step: 1},
			},
			{
				name:  "final reply with waiting input after cancellation",
				state: State{Seq: 10, Turn: 1, Step: 1, Phase: Running, Calling: true, Cancel: Cancelled, Code: CodeCancelled, Waiting: []int64{9}},
				event: Reply{Seq: 11, Turn: 1, Step: 1, Final: true},
			},
			{
				name:  "tool calls in reply after cancellation",
				state: State{Seq: 10, Turn: 1, Step: 1, Phase: Running, Calling: true, Cancel: Cancelled, Code: CodeCancelled},
				event: Reply{Seq: 11, Turn: 1, Step: 1, Calls: []ToolCall{{ID: "new", Placement: PlaceExecutor}}},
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
					tc.state.Stops = []Stop{{Seq: 7, Asked: true}}
				}
				s, err := Init(StateVersion, EncodeState(tc.state))
				if err != nil {
					t.Fatal(err)
				}
				next, effects := Step(s, tc.event)
				if hasEffect[RunTool](effects) || hasEffect[CallModel](effects) || hasEffect[Compact](effects) {
					t.Fatalf("work emitted while blocked: %#v", effects)
				}
				if _, reply := tc.event.(Reply); reply {
					wantEffects(t, "cancellation continues after the reply", effects, []Effect{EndTurn{Code: s.Code}})
					if next.Phase != Ending || next.Calling || len(next.Calls) != len(s.Calls) {
						t.Fatalf("cancelled reply left hidden work: %+v", next)
					}
					if !reflect.DeepEqual(next.Waiting, s.Waiting) {
						t.Fatalf("cancelled reply moved waiting inputs: before %v, after %v", s.Waiting, next.Waiting)
					}
				}
			})
		}
	}
}

func TestCancelledReplyWaitsForExistingCalls(t *testing.T) {
	for _, hold := range []bool{false, true} {
		s := State{
			Seq: 10, Turn: 1, Step: 1, Phase: Running, Calling: true, Cancel: Cancelled, Code: CodeCancelled,
			Started: []int64{1}, Waiting: []int64{9},
			Calls: []Call{{ID: "running", Placement: PlaceExecutor, Turn: 1, Status: Started, Opened: 3}},
		}
		if hold {
			s.Held = []string{"root"}
		} else {
			s.Stops = []Stop{{Seq: 7, Asked: true}}
		}
		after, effects := Step(s, Reply{Seq: 11, Turn: 1, Step: 1, Calls: []ToolCall{{ID: "new", Placement: PlaceExecutor}}})
		wantEffects(t, "a cancelled reply while a call runs", effects, nil)
		if after.Phase != Running || after.Calling || !reflect.DeepEqual(after.Calls, s.Calls) || !reflect.DeepEqual(after.Waiting, s.Waiting) {
			t.Fatalf("cancelled reply changed the outstanding work: before %+v, after %+v", s, after)
		}
		_, effects = Step(after, ToolResult{Seq: 12, Call: "running", Status: ResultCancelled})
		wantEffects(t, "the running call's result", effects, []Effect{EndTurn{Code: CodeCancelled, Inputs: []int64{1}}})
	}
}

func TestWorkEffectsRespectStopInvariant(t *testing.T) {
	events := []Event{
		Opened{Parent: "parent"}, LeaseLost{}, Recovered{}, RetryStops{}, CompleteRefused{Request: 7},
		Input{Seq: 11}, Input{Seq: 11, Wake: true}, TurnStarted{Seq: 11, Turn: 1},
		Reply{Seq: 11, Turn: 1, Step: 1},
		Reply{Seq: 11, Turn: 1, Step: 1, Final: true},
		Reply{Seq: 11, Turn: 1, Step: 1, RequestSeq: 10, Final: true},
		Reply{Seq: 11, Turn: 1, Step: 1, Calls: []ToolCall{{ID: "new", Placement: PlaceExecutor}}},
		ToolPlanned{Seq: 11, Call: "c"},
		ToolStarted{Seq: 11, Call: "c", Incarnation: incI},
		CancelRequested{Seq: 11}, CancelApplied{Seq: 11, Turn: 1, Code: CodeCancelled},
		TurnEnded{Seq: 11, Turn: 1, Code: CodeCancelled},
		Checkpoint{Seq: 11, CoversTo: 8}, ContextFull{Method: "soft"}, CompactFailed{},
		CompactFailed{Stopping: true}, CompactFailed{Stopping: true, HistoryRefused: true},
		CompactFailed{Interrupted: true}, CompactFailed{Interrupted: true, HistoryRefused: true},
		LimitReached{Turn: 1}, StopRequested{Seq: 11, Origins: []string{"root"}},
		ChildrenStopping{Seq: 11, Request: 7}, ChildStopped{Seq: 11, Child: "child", Request: 7},
		StopComplete{Seq: 11, Request: 7}, HoldSet{Seq: 11, Origins: []string{"root"}},
		HoldReleased{Seq: 11, Origin: "root"},
		ProcessesEnded{Seq: 11, Incarnation: incI, Cutoff: 10},
		ProcessesLost{Seq: 11, Incarnation: incI}, CallsFenced{Seq: 11, Incarnation: incI},
		EvidenceAsked{Seq: 11, Request: 7, Unresolved: []Incarnation{incI}},
		LaunchReserved{Seq: 11, Incarnation: incI},
	}
	for status := ResultOK; status <= ResultNotStarted; status++ {
		events = append(events, ToolResult{Seq: 11, Call: "c", Status: status})
	}
	for fault := FaultCostLimit; fault <= FaultHistoryRefused; fault++ {
		events = append(events, Reply{Seq: 11, Turn: 1, Step: 1, Fault: fault})
	}
	observed := map[string]int{}
	checked := 0
	for phase := Idle; phase <= Ending; phase++ {
		for cancel := CancelNone; cancel <= Cancelled; cancel++ {
			for flags := range 32 {
				for call := -1; call <= int(Done); call++ {
					s := State{Seq: 10, Turn: 1, Step: 1, Phase: phase, Cancel: cancel, Code: CodeCancelled, Shown: 10}
					if flags&1 != 0 {
						s.Stops = []Stop{{Seq: 7, Asked: true}}
					}
					if flags&2 != 0 {
						s.Held = []string{"root"}
					}
					if flags&4 != 0 {
						s.Calling = true
					}
					if flags&8 != 0 {
						s.Compacting, s.Method, s.CoversTo = true, "soft", 8
					}
					if flags&16 != 0 {
						s.Waiting = []int64{9}
					}
					if call >= 0 {
						s.Calls = []Call{{ID: "c", Placement: PlaceExecutor, Turn: 1, Status: CallStatus(call), Opened: 3, Closed: 6}}
					}
					if (len(s.Stops) > 0 || len(s.Held) > 0) && s.Cancel == CancelNone && s.Phase != Idle && s.Phase != Ending {
						continue
					}
					for _, event := range events {
						after, effects := Step(s, event)
						checked++
						blockedAfter := len(after.Stops) > 0 || len(after.Held) > 0
						for _, effect := range effects {
							switch e := effect.(type) {
							case RunTool:
								observed["RunTool"]++
								if blockedAfter {
									t.Fatalf("RunTool while blocked: before %+v, event %#v, after %+v", s, event, after)
								}
							case CallModel:
								observed["CallModel"]++
								if blockedAfter {
									t.Fatalf("CallModel while blocked: before %+v, event %#v, after %+v", s, event, after)
								}
							case Compact:
								observed["Compact"]++
								if blockedAfter {
									t.Fatalf("Compact while blocked: before %+v, event %#v, after %+v", s, event, after)
								}
							case StartTurn:
								observed["StartTurn"]++
								if _, recovery := event.(Recovered); blockedAfter && (!recovery || e.Turn != s.Turn) {
									t.Fatalf("new StartTurn while blocked: before %+v, event %#v, after %+v", s, event, after)
								}
							case PlanTool:
								if _, reply := event.(Reply); reply && blockedAfter {
									t.Fatalf("PlanTool from a blocked reply: before %+v, event %#v, after %+v", s, event, after)
								}
							}
						}
					}
				}
			}
		}
	}
	for _, effect := range []string{"RunTool", "CallModel", "Compact", "StartTurn"} {
		if observed[effect] == 0 {
			t.Fatalf("no positive case exercised %s", effect)
		}
	}
	if checked == 0 {
		t.Fatal("no states checked")
	}
	t.Logf("checked %d state/event cases; positive work effects: %v", checked, observed)
}

func TestRecoveredReEmitsStopWork(t *testing.T) {
	_, effects := steps(completing(t), Recovered{})
	wantEffects(t, "Recovered while completing", effects[0], []Effect{CompleteStop{Request: 13, Settled: []int64{12}}})

	s, _ := steps(executorTurn(t, ResultOK), StopRequested{Seq: 9}, ChildrenStopping{Seq: 10, Request: 9})
	_, effects = steps(s, Recovered{})
	wantEffects(t, "Recovered while evidence is missing", effects[0], []Effect{EndProcesses{Request: 9, Incarnations: []Incarnation{incI}}})
}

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

func TestLaunchReservationOwesEvidenceBeforeAnyStart(t *testing.T) {
	s, effects := steps(idle,
		LaunchReserved{Seq: 11, Incarnation: incI},
		StopRequested{Seq: 12},
		ChildrenStopping{Seq: 13, Request: 12},
	)
	if len(s.Calls) != 0 || s.Phase != Idle || s.Turn != idle.Turn {
		t.Fatalf("a reservation changed call or turn state: %+v", s)
	}
	want := []EvidenceWait{{Incarnation: incI, LastStarted: 11}}
	if !reflect.DeepEqual(s.AwaitingEvidence, want) {
		t.Fatalf("evidence waits %+v, want %+v", s.AwaitingEvidence, want)
	}
	wantEffects(t, "the record asks the reserved incarnation for evidence", effects[2],
		[]Effect{EndProcesses{Request: 12, Incarnations: []Incarnation{incI}}})

	_, stale := Step(s, ProcessesEnded{Seq: 14, Incarnation: incI, Generation: 1})
	wantEffects(t, "a report below the reservation", stale, nil)
	covered, ended := Step(s, ProcessesEnded{Seq: 14, Incarnation: incI, Generation: 1, Cutoff: 11})
	wantEffects(t, "a report covering the reservation", ended, []Effect{CompleteStop{Request: 12}})
	if len(covered.AwaitingEvidence) != 0 {
		t.Fatalf("waits %+v after the covering report; want none", covered.AwaitingEvidence)
	}
}

func TestLaunchReservationKeepsTheNewestWatermark(t *testing.T) {
	s, _ := steps(idle,
		LaunchReserved{Seq: 14, Incarnation: incI},
		LaunchReserved{Seq: 12, Incarnation: incI},
		LaunchReserved{Seq: 14, Incarnation: incI},
	)
	want := []EvidenceWait{{Incarnation: incI, LastStarted: 14}}
	if !reflect.DeepEqual(s.AwaitingEvidence, want) || s.Seq != 14 {
		t.Fatalf("after an older and a repeated reservation: seq %d, waits %+v; want seq 14 and %+v", s.Seq, s.AwaitingEvidence, want)
	}
	started, _ := Step(s, ToolStarted{Seq: 15, Call: "c1", Incarnation: incI})
	if started.AwaitingEvidence[0].LastStarted != 15 {
		t.Fatalf("a start after the reservation left the watermark at %d", started.AwaitingEvidence[0].LastStarted)
	}
	reserved, _ := Step(started, LaunchReserved{Seq: 16, Incarnation: incI})
	if reserved.AwaitingEvidence[0].LastStarted != 16 {
		t.Fatalf("a reservation after the start left the watermark at %d", reserved.AwaitingEvidence[0].LastStarted)
	}
}

func TestInterruptedCompactionClearsWithoutEndingTheTurn(t *testing.T) {
	running := State{
		Seq: 10, Turn: 1, Phase: Running, Calling: true, Code: CodeCostLimit,
		Compacting: true, Method: "soft", CoversTo: 5,
	}
	want := running
	want.Compacting, want.Method, want.CoversTo = false, "", 0
	for _, refused := range []bool{false, true} {
		got, effects := Step(running, CompactFailed{Interrupted: true, HistoryRefused: refused})
		wantEffects(t, "an interrupted terminal ends no turn", effects, nil)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("the interrupted terminal changed more than compaction state: %+v; want %+v", got, want)
		}
	}
	stopping, _ := steps(idle, ContextFull{Method: "soft"}, StopRequested{Seq: 11}, ChildrenStopping{Seq: 12, Request: 11})
	cleared, effects := Step(stopping, CompactFailed{Interrupted: true})
	wantEffects(t, "the interrupted terminal retries the pending stop", effects, []Effect{CompleteStop{Request: 11}})
	if cleared.Compacting {
		t.Fatalf("the interrupted terminal left the compaction pending: %+v", cleared)
	}
}

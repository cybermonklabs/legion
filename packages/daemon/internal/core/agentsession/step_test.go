package agentsession

import (
	"bytes"
	"os"
	"reflect"
	"testing"
)

func feed(t *testing.T, s *State, e Event, want ...Effect) {
	t.Helper()
	var got []Effect
	*s, got = Step(*s, e)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%T %+v: effects %#v, want %#v", e, e, got, want)
	}
}

func TestRewindWaitsForTurn(t *testing.T) {
	var s State
	feed(t, &s, Input{Seq: 1, Wake: true}, StartTurn{Turn: 1, Inputs: []int64{1}})
	feed(t, &s, TurnStarted{Seq: 2, Turn: 1}, CallModel{Turn: 1, Step: 1})
	feed(t, &s, Reply{Seq: 3, Turn: 1, Step: 1, Calls: []ToolCall{{ID: "a"}}}, PlanTool{Call: "a"})
	feed(t, &s, ToolPlanned{Seq: 4, Call: "a"}, RunTool{Call: "a"})
	feed(t, &s, ToolStarted{Seq: 5, Call: "a"})
	feed(t, &s, Input{Seq: 6, Wake: true})
	feed(t, &s, RewindRequested{Seq: 7, To: 1}, ApplyCancel{Turn: 1, Kill: []CallID{"a"}, Code: CodeCancelled}, KillTool{Call: "a"})
	feed(t, &s, CancelApplied{Seq: 8, Turn: 1, Code: CodeCancelled})
	feed(t, &s, ToolResult{Seq: 9, Call: "a", Status: ResultCancelled}, EndTurn{Code: CodeCancelled, Inputs: []int64{1}})
	feed(t, &s, TurnEnded{Seq: 10, Turn: 1, Code: CodeCancelled}, Rewind{Request: 7, To: 1, Cleared: []int64{6}})
}

func TestRewindQueue(t *testing.T) {
	s := State{Seq: 2}
	feed(t, &s, RewindRequested{Seq: 3, To: 1}, Rewind{Request: 3, To: 1})
	feed(t, &s, RewindRequested{Seq: 4, To: 2})
	feed(t, &s, Rewound{Seq: 5, Request: 3, CoversTo: 4}, Rewind{Request: 4, To: 2})
	feed(t, &s, Rewound{Seq: 6, Request: 4, CoversTo: 5})
	feed(t, &s, Input{Seq: 7, Wake: true}, StartTurn{Turn: 1, Inputs: []int64{7}})
}

func TestRewindQueueWaitsForReappend(t *testing.T) {
	s := State{Seq: 2, Waiting: []int64{2}}
	feed(t, &s, RewindRequested{Seq: 3, To: 1}, Rewind{Request: 3, To: 1, Cleared: []int64{2}})
	feed(t, &s, RewindRequested{Seq: 4, To: 2})
	feed(t, &s, Rewound{Seq: 5, Request: 3, CoversTo: 4, Cleared: []int64{2}, Reappended: []int64{6, 7}})
	feed(t, &s, Input{Seq: 6, Wake: true})
	feed(t, &s, Input{Seq: 7}, Rewind{Request: 4, To: 2, Cleared: []int64{6}})
}

func TestRewindListsWaiting(t *testing.T) {
	s := State{Seq: 2, Waiting: []int64{1, 2}, Code: CodeCancelled, EndedBy: "a"}
	feed(t, &s, RewindRequested{Seq: 3, To: 1}, Rewind{Request: 3, To: 1, Cleared: []int64{1, 2}})
	feed(t, &s, Rewound{Seq: 4, Request: 3, CoversTo: 3, Cleared: []int64{1, 2}})
	if len(s.Waiting) != 0 || s.Code != CodeDone || s.EndedBy != "" || s.Floor != 3 {
		t.Fatalf("unexpected state after rewind: %+v", s)
	}
}

func TestRewindWaitsForCompaction(t *testing.T) {
	for _, finished := range []struct {
		name  string
		event Event
	}{
		{"checkpoint", Checkpoint{Seq: 4, CoversTo: 2}},
		{"compaction failed", CompactFailed{}},
		{"history repair failed", CompactFailed{HistoryRefused: true}},
	} {
		t.Run(finished.name, func(t *testing.T) {
			s := State{Seq: 2, Shown: 2, Waiting: []int64{2}}
			feed(t, &s, ContextFull{Method: "soft"}, Compact{Method: "soft", CoversTo: 2})
			feed(t, &s, RewindRequested{Seq: 3, To: 1})
			feed(t, &s, ContextFull{Method: "soft"}, CompactSkipped{Reason: ReasonRewinding})
			feed(t, &s, finished.event, Rewind{Request: 3, To: 1, Cleared: []int64{2}})
		})
	}
}

func TestCloseRefusesPendingRewinds(t *testing.T) {
	s := State{Seq: 2, Waiting: []int64{2}}
	feed(t, &s, RewindRequested{Seq: 3, To: 1}, Rewind{Request: 3, To: 1, Cleared: []int64{2}})
	feed(t, &s, RewindRequested{Seq: 4, To: 2})
	want := EndSession{Code: CodeClosed, RefusedRewinds: []int64{3, 4}}
	feed(t, &s, CloseRequested{Seq: 5}, want)
	feed(t, &s, Recovered{}, want)
	feed(t, &s, SessionEnded{Seq: 6, Code: CodeClosed})
	if s.Session != SessionClosed || len(s.Rewinds) != 0 || s.RewindWriting || len(s.Reappending) != 0 {
		t.Fatalf("closed session retained rewind work: %+v", s)
	}
}

func TestCloseWinsWhileRewindStopsTool(t *testing.T) {
	s := State{Seq: 5, Turn: 1, Phase: Running, Started: []int64{1},
		Calls: []Call{{ID: "running", Turn: 1, Status: Started, Opened: 3}}}
	feed(t, &s, RewindRequested{Seq: 6, To: 1},
		ApplyCancel{Turn: 1, Kill: []CallID{"running"}, Code: CodeCancelled}, KillTool{Call: "running"})
	feed(t, &s, CloseRequested{Seq: 7})
	feed(t, &s, CancelApplied{Seq: 8, Turn: 1, Code: CodeCancelled})
	feed(t, &s, ToolResult{Seq: 9, Call: "running", Status: ResultCancelled},
		EndTurn{Code: CodeCancelled, Inputs: []int64{1}})
	want := EndSession{Code: CodeClosed, RefusedRewinds: []int64{6}}
	feed(t, &s, TurnEnded{Seq: 10, Turn: 1, Code: CodeCancelled}, want)
	restored, err := Init(StateVersion, EncodeState(s))
	if err != nil {
		t.Fatal(err)
	}
	feed(t, &restored, Recovered{}, want)
	feed(t, &restored, SessionEnded{Seq: 11, Code: CodeClosed})
	if restored.Session != SessionClosed || len(restored.Rewinds) != 0 || restored.RewindWriting || len(restored.Reappending) != 0 {
		t.Fatalf("closed session retained rewind work: %+v", restored)
	}
}

func TestRewindConsumesCancelledStartingTurn(t *testing.T) {
	s := State{Seq: 9, Turn: 2}
	feed(t, &s, Input{Seq: 10, Wake: true}, StartTurn{Turn: 3, Inputs: []int64{10}})
	feed(t, &s, CancelRequested{Seq: 11}, ApplyCancel{Turn: 3, Code: CodeCancelled})
	want := Rewind{Request: 12, To: 9, Cleared: []int64{10}}
	feed(t, &s, RewindRequested{Seq: 12, To: 9}, want)
	if s.Phase != Idle || s.Turn != 3 || s.Calling || len(s.Started) != 0 {
		t.Fatalf("rewind did not withdraw the starting turn without reusing it: %+v", s)
	}
	if s.Cancel == CancelNone {
		t.Fatal("withdrawing a starting turn cleared its standing cancel")
	}
	feed(t, &s, CancelApplied{Seq: 13, Turn: 3, Code: CodeCancelled})
	feed(t, &s, Recovered{}, want)

	t.Run("checkpoint", func(t *testing.T) {
		s := s
		feed(t, &s, Rewound{Seq: 14, Request: 12, CoversTo: 13, Cleared: []int64{10}, Reappended: []int64{15}})
		if s.Cancel == CancelNone {
			t.Fatal("rewind checkpoint cleared the cancel before the next turn")
		}
		feed(t, &s, Input{Seq: 15, Wake: true}, StartTurn{Turn: 4, Inputs: []int64{15}})
		feed(t, &s, TurnStarted{Seq: 16, Turn: 4}, CallModel{Turn: 4, Step: 1})
		feed(t, &s, Reply{Seq: 17, Turn: 4, Step: 1, Calls: []ToolCall{{ID: "t4s1_note"}}}, PlanTool{Call: "t4s1_note"})
		feed(t, &s, ToolPlanned{Seq: 18, Call: "t4s1_note"}, RunTool{Call: "t4s1_note"})
	})
	t.Run("close", func(t *testing.T) {
		s := s
		feed(t, &s, CloseRequested{Seq: 14}, EndSession{Code: CodeClosed, RefusedRewinds: []int64{12}})
		feed(t, &s, SessionEnded{Seq: 15, Code: CodeClosed})
		if s.Session != SessionClosed || len(s.Rewinds) != 0 || s.Turn != 3 {
			t.Fatalf("close did not settle the withdrawn turn's rewind: %+v", s)
		}
	})
}

func TestRewindRecovered(t *testing.T) {
	s := State{Seq: 2, Waiting: []int64{1, 2}}
	want := Rewind{Request: 3, To: 1, Cleared: []int64{1, 2}}
	feed(t, &s, RewindRequested{Seq: 3, To: 1}, want)
	restored, err := Init(StateVersion, EncodeState(s))
	if err != nil {
		t.Fatal(err)
	}
	feed(t, &restored, Recovered{}, want)
	if !reflect.DeepEqual(restored, s) {
		t.Fatalf("recovered state %+v, want %+v", restored, s)
	}
}

func TestOneTurnRoot(t *testing.T) {
	var s State
	feed(t, &s, Opened{OneTurn: true})
	feed(t, &s, Input{Seq: 1, Wake: true}, StartTurn{Turn: 1, Inputs: []int64{1}})
	feed(t, &s, TurnStarted{Seq: 2, Turn: 1}, CallModel{Turn: 1, Step: 1})
	feed(t, &s, Input{Seq: 3, Wake: true})
	feed(t, &s, TurnEnded{Seq: 4, Turn: 1, Code: CodeDone}, EndSession{Code: CodeDone})
	feed(t, &s, SessionEnded{Seq: 5, Code: CodeDone})
	if s.Session != SessionClosed {
		t.Fatalf("session = %v, want closed", s.Session)
	}
}

func TestInitReadsSliceAState(t *testing.T) {
	b, err := os.ReadFile("leancopy/testdata/slice-a-state.bin")
	if err != nil {
		t.Fatal(err)
	}
	want := State{Seq: 6, Parent: "parent", Turn: 1, Phase: Running, Step: 1,
		Started: []int64{1}, Waiting: []int64{6},
		Calls: []Call{{ID: "a", Turn: 1, Status: Started, Opened: 3, EndsTurn: true}}}
	got, err := Init(0, b)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Init = %+v, %v; want %+v", got, err, want)
	}
	encoded := EncodeState(want)
	// Shown (8 bytes), followed by false, an empty queue, false, and an empty input list.
	if !bytes.Equal(encoded, append(append([]byte(nil), b...), make([]byte, 12)...)) {
		t.Fatalf("layout %d does not append its zero fields to %x: %x", StateVersion, b, encoded)
	}
	for _, suffix := range [][]byte{{1}, {2, 0, 0, 0}, {1, 0, 0, 0, 0}} {
		if _, err := Init(0, append(append([]byte(nil), b...), suffix...)); err == nil {
			t.Errorf("Init accepted malformed suffix %x", suffix)
		}
	}
}

// A failed compaction stops its open turn with the failure's cause: history_refused when the
// compaction was the repair of a window a provider refused for good, else context_overflow. The
// stop writes the code, kills each call that may have a process, and ends a turn with no open call
// at once with the same code.
func TestAFailedCompactionStopsItsTurnWithItsCause(t *testing.T) {
	calling := State{Seq: 5, Turn: 1, Phase: Running, Step: 1, Calling: true, Started: []int64{1},
		Compacting: true, Method: "shake", CoversTo: 3}
	running := calling
	running.Calling = false
	running.Calls = []Call{{ID: "a", Placement: PlaceExecutor, Turn: 1, Status: Started, Opened: 3}}
	for _, tc := range []struct {
		event CompactFailed
		code  TurnCode
	}{
		{CompactFailed{}, CodeContextOverflow},
		{CompactFailed{HistoryRefused: true}, CodeHistoryRefused},
	} {
		for _, c := range []struct {
			name  string
			start State
			want  []Effect
		}{
			{"no open call", calling, []Effect{ApplyCancel{Turn: 1, Code: tc.code}, EndTurn{Code: tc.code, Inputs: []int64{1}}}},
			{"a started call", running, []Effect{ApplyCancel{Turn: 1, Kill: []CallID{"a"}, Code: tc.code}, KillTool{Call: "a"}}},
		} {
			s, effects := Step(c.start, tc.event)
			if !reflect.DeepEqual(effects, c.want) {
				t.Errorf("%+v, %s: effects %+v; want %+v", tc.event, c.name, effects, c.want)
			}
			if s.Code != tc.code || s.Cancel != Cancelling || s.Compacting || s.Method != "" || s.CoversTo != 0 {
				t.Errorf("%+v, %s: state %+v; want code %s, a standing cancel and no owed Compact", tc.event, c.name, s, tc.code)
			}
		}
	}
}

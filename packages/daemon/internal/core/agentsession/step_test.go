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
	} {
		t.Run(finished.name, func(t *testing.T) {
			s := State{Seq: 2, Waiting: []int64{2}}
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
	restored, err := Init(EncodeState(s))
	if err != nil {
		t.Fatal(err)
	}
	feed(t, &restored, Recovered{}, want)
	feed(t, &restored, SessionEnded{Seq: 11, Code: CodeClosed})
	if restored.Session != SessionClosed || len(restored.Rewinds) != 0 || restored.RewindWriting || len(restored.Reappending) != 0 {
		t.Fatalf("closed session retained rewind work: %+v", restored)
	}
}

func TestRewindRecovered(t *testing.T) {
	s := State{Seq: 2, Waiting: []int64{1, 2}}
	want := Rewind{Request: 3, To: 1, Cleared: []int64{1, 2}}
	feed(t, &s, RewindRequested{Seq: 3, To: 1}, want)
	restored, err := Init(EncodeState(s))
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
	got, err := Init(b)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Init = %+v, %v; want %+v", got, err, want)
	}
	if got := EncodeState(want); !bytes.Equal(got, b) {
		t.Fatalf("EncodeState = %x; want %x", got, b)
	}
	for _, suffix := range [][]byte{{1}, {2, 0, 0, 0}, {1, 0, 0, 0, 0}} {
		if _, err := Init(append(append([]byte(nil), b...), suffix...)); err == nil {
			t.Errorf("Init accepted malformed suffix %x", suffix)
		}
	}
}

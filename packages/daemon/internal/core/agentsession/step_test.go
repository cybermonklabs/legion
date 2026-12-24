package agentsession

import (
	"reflect"
	"testing"
)

// A failed compaction stops its open turn with the failure's cause: history_refused when the
// compaction was the repair of a window a provider refused for good, else context_overflow. The
// stop writes the code, kills each call that may have a process, and ends a turn with no open call
// at once with the same code.
func TestAFailedCompactionStopsItsTurnWithItsCause(t *testing.T) {
	// The driver compacts before step 1's model call: the core called the model, and a Compact is owed.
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

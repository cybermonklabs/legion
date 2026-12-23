package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A sweep can recover an end lost at restart without treating the answer as a task's take.
func TestAMissedEndOnARestoredTurnDoesNotTakeTheTask(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		streaming bool
	}{
		{name: "idle"},
		{name: "streaming", streaming: true},
		{name: "unanswered", err: errors.New("the shim did not answer get_state")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyHarness(t)
			h.must(StreamTurnStart{Claim: testToken})
			h.must(RequestDeliver{Claim: testToken, Task: "implement the task", Phase: phase.Implementing, Generation: 7})
			before := h.pending()
			h.restart()
			h.conn.SetStreaming(tc.streaming)
			h.conn.FailGetState(tc.err)
			h.observe(runtime.Alive)

			if tc.streaming || tc.err != nil {
				h.wantState(StateWorking)
				if tc.err != nil {
					h.conn.FailGetState(nil)
					h.observe(runtime.Alive)
				} else {
					h.must(StreamTurnEnd{Claim: testToken})
				}
			}
			h.wantState(StateIdle)
			if p := h.pending(); p.ID != before.ID || p.EventID != before.EventID || !p.ConfirmedAt.IsZero() {
				t.Fatalf("pending %+v after the unrelated turn, want the original untaken publication %+v", p, before)
			}
			h.wantPrompts(1)
			h.take()
			if p := h.pending(); p.ConfirmedAt.IsZero() {
				t.Fatal("the task's own card did not take it")
			}
		})
	}
}

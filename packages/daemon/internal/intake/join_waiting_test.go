package intake

import (
	"net/http"
	"testing"
)

// JoinWaiting's status, code and exact words, which the completion route and the workflow both
// answer, and which INFRA-6532's Lean copy and #10082's cutover share: a change of a word is a change
// of this test. A task id of "" names the issue alone.
func TestJoinWaitingSaysTheRunIsFromBeforeTheJoin(t *testing.T) {
	t.Parallel()
	const tail = " waits for its join, so its step has no run until the join ends: this completion is of a run from before the join, and it reports no step that stands. Nothing was recorded; end this turn without completing"
	for _, tc := range []struct {
		task, want string
	}{
		{"c", "task c of LEGION-208" + tail},
		{"", "LEGION-208" + tail},
	} {
		got := JoinWaiting("LEGION-208", tc.task)
		if want := (Refusal{Status: http.StatusConflict, Code: "HANDOFF_JOIN_WAITING", Message: tc.want}); got == nil || got.Status != want.Status ||
			got.Code != want.Code || got.Message != want.Message {
			t.Errorf("JoinWaiting(LEGION-208, %q) = %+v, want %+v", tc.task, got, want)
		}
	}
}

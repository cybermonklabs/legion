package launcher

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

// TestTheEndOfTheLastTryTellsTheDaemonSo holds the fact that the daemon ends a worker on: the line of
// a failed end that used up the new tries says that it is the last try, and a line that says so is one
// the daemon takes.
func TestTheEndOfTheLastTryTellsTheDaemonSo(t *testing.T) {
	t.Parallel()
	retryable := true
	end := journal.End{
		Turn: "turn-9", Number: 4, Run: shimwire.GenerationDir(7), Conversation: "conversation-A", At: time.Unix(1700000000, 0).UTC(),
		Ending: journal.Ending{Reason: launcherwire.EndReasonFailed, LastTry: true,
			Error: journal.TurnError{Code: "529", Message: "API Error: 529 Overloaded", Retryable: &retryable}},
	}
	frame, err := turnEndedFrame(end)
	if err != nil {
		t.Fatalf("the line of the last try: %v", err)
	}
	if !frame.End.LastTry || !frame.End.NextTry.IsZero() || frame.End.Error == nil || frame.End.Error.Code != "529" {
		t.Fatalf("the line's end = %#v, want the error and the last try with no new try", frame.End)
	}
	if err := frame.Validate(); err != nil {
		t.Fatalf("the daemon refuses the line of the last try: %v", err)
	}

	end.Ending = journal.Ending{Reason: launcherwire.EndReasonStopped, LastTry: true}
	if frame, err := turnEndedFrame(end); err != nil || frame.End.LastTry {
		t.Fatalf("the line of a stopped turn = %#v (err %v), want no last try on it", frame.End, err)
	}
}

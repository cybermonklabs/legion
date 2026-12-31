package launcher

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// TestACommandOfTheRoleCarriesItsExitCode holds a caller that acts on one exit code, as the agent's
// login does for a renewal that is refused for good: it must read the code from the error itself.
func TestACommandOfTheRoleCarriesItsExitCode(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := m.Run(ctx, roleCommand{Argv: []string{"/bin/sh", "-c", "exit 76"}})
	exit, ok := commandEnded(err)
	if !ok || exit.Code != 76 || exit.Signal != "" {
		t.Fatalf("a command that exited 76 gave %v, read as %+v (carries an end: %t); want exit 76", err, exit, ok)
	}
	err = m.Run(ctx, roleCommand{Argv: []string{"/bin/sh", "-c", "kill -TERM $$; sleep 30"}})
	exit, ok = commandEnded(err)
	if !ok || exit.Signal == "" {
		t.Fatalf("a command that ended on a signal gave %v, read as %+v (carries an end: %t); want a signal", err, exit, ok)
	}
	if exit, ok := commandEnded(errors.New("something else")); ok {
		t.Fatalf("an error that is no end of a command read as %+v", exit)
	}
}

// TestAnEndGoesOutUnderTheRunAndConversationItRanIn covers the end that a launcher saved and could
// not confirm. The next launcher sends it before its own program has opened anything, and the
// daemon must see the generation and the conversation of the turn, not those of the run that sends it.
func TestAnEndGoesOutUnderTheRunAndConversationItRanIn(t *testing.T) {
	t.Parallel()
	end := journal.End{
		Turn: "turn-9", Number: 4, Run: shimwire.GenerationDir(7), Conversation: "conversation-A",
		Reason: launcherwire.EndReasonStopped, At: time.Unix(1700000000, 0).UTC(), Compaction: true, Cancelled: true,
	}
	frame, err := turnEndedFrame(end)
	if err != nil {
		t.Fatalf("the line of a saved end: %v", err)
	}
	if frame.Generation != 7 || frame.Session != "conversation-A" {
		t.Fatalf("the line carries generation %d and session %q, want 7 and conversation-A", frame.Generation, frame.Session)
	}
	if frame.End.Turn != "turn-9" || frame.End.Number != 4 || !frame.End.Compaction || !frame.End.Cancelled {
		t.Fatalf("the line's end = %#v, want the turn it ran in", frame.End)
	}
	for _, refused := range []journal.End{
		{Turn: "turn-9", Run: "", Conversation: "conversation-A"},
		{Turn: "turn-9", Run: "not-a-run", Conversation: "conversation-A"},
		{Turn: "turn-9", Run: shimwire.GenerationDir(7), Conversation: ""},
	} {
		if _, err := turnEndedFrame(refused); err == nil {
			t.Fatalf("the end %#v made a line, want it refused by name", refused)
		}
	}
}

//go:build linux

package executor

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A call whose fenced tool_started was refused never ran, and the log must end holding that as a
// durable not_started result. The pairing is the point: the result is written through the
// executor's own door moments after that door refused the start, and a driver that finds it adds
// nothing. Without it a driver finding no record has to record that the tool may have run, which
// is false whenever the tool was still held at its gate.
//
// This is the case I had left untested: the result and the refusal of its own tool_started,
// against a real log rather than a fake.
func TestARefusedStartEndsTheCallAsNotStarted(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "refused"

	// The log refuses this executor's tool_started because the epoch is not the session's live
	// lease, with the tool still held at its gate. That is a definitive refusal.
	run := r.command(call, shellArgs{Command: `touch refused-ran`})
	run.Epoch = r.epoch + 7
	err := r.e.Run(ctx, run)
	if err == nil {
		t.Fatal("a Run under an epoch the log refuses started a tool")
	}
	if !errors.Is(err, command.ErrNotStarted) {
		t.Fatalf("the refusal answered %v; a driver keys on errors.Is(err, ErrNotStarted)", err)
	}
	if fileExists(r.file("refused-ran")) {
		t.Fatal("the tool of a refused start ran")
	}

	// The durable result is the half the driver cannot author: the log admits not_started only
	// through the executor's door.
	res := r.result(call)
	if res.Status != event.StatusNotStarted {
		t.Fatalf("the call ended %q; want %q so no reconciliation records that it may have run", res.Status, event.StatusNotStarted)
	}
	if text(res) == "" {
		t.Fatal("the not_started result gives no reason")
	}
}

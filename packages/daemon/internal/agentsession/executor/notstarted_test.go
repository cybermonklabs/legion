//go:build linux

package executor

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A Run under an epoch that is not the session's live lease is refused before anything forks,
// and it ends nothing. The call is not that Run's to end: the live holder may still run it, and
// a result written here would close the call under that holder. The reservation checks the
// lease before it checks whether the call started, so a result written on this refusal could
// even close a call that is running. The model's refused Run writes no row either, and the
// Quint replay compares the log row for row.
//
// The Run still answers ErrNotStarted, since nothing forked, and ErrFenced, which a driver reads
// as its lease lost: it then writes nothing of its own for the call either.
func TestARunUnderALeaseThatIsNotLiveEndsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "refused"

	run := r.command(call, shellArgs{Command: `touch refused-ran`})
	run.Epoch = r.epoch + 7
	err := r.e.Run(ctx, run)
	if err == nil {
		t.Fatal("a Run under an epoch the log refuses started a tool")
	}
	if !errors.Is(err, command.ErrNotStarted) || !errors.Is(err, sessionlog.ErrFenced) {
		t.Fatalf("the refusal answered %v; want ErrNotStarted, since nothing forked, and ErrFenced", err)
	}
	if fileExists(r.file("refused-ran")) {
		t.Fatal("the tool of a refused start ran")
	}
	if res, n, _ := r.log.result(t, r.sid, call); n != 0 {
		t.Fatalf("the log holds %d results for the refused call (%+v); a lease refusal ends nothing", n, res)
	}
	if rec := r.record(call); rec != nil {
		t.Fatalf("the refused call left the record %+v", rec)
	}
}

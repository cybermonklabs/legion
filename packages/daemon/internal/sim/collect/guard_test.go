package collect

import (
	"context"
	"os/exec"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The guard kills a git command whose process group holds more memory than the cap, so a
// collection cannot be run out of memory by one command of it, and it answers what it killed and
// the most memory it read.
func TestTheGuardKillsACommandPastTheMemoryCap(t *testing.T) {
	t.Parallel()
	const held = 2 << 20
	guard := &gitGuard{limit: 1 << 20, rss: func(int) int64 { return held }}
	run := guard.run(context.Background(), exec.Command("sleep", "60"), time.Minute, nil, false)
	if run.killed != raw.GitMemoryCap {
		t.Errorf("the guard killed the command for %q, want %q", run.killed, raw.GitMemoryCap)
	}
	if run.ok() {
		t.Error("the command read as one that exited 0 by itself, and the guard killed it")
	}
	if run.peak != held || guard.mostMemory() != held {
		t.Errorf("the guard read %d bytes of the command and %d of every command it ran, want %d of each",
			run.peak, guard.mostMemory(), held)
	}
}

// The guard kills a git command that outlives its time, so no command of a collection runs for
// ever.
func TestTheGuardKillsACommandPastItsTime(t *testing.T) {
	t.Parallel()
	guard := &gitGuard{limit: DefaultMemoryCap}
	run := guard.run(context.Background(), exec.Command("sleep", "60"), 50*time.Millisecond, nil, false)
	if run.killed != raw.GitTimeout {
		t.Errorf("the guard killed the command for %q, want %q", run.killed, raw.GitTimeout)
	}
	if run.ok() {
		t.Error("the command read as one that exited 0 by itself, and the guard killed it")
	}
}

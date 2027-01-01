package agentrun

import (
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

// When the program behind the adapter dies, the jobs that ran leave r.running at once, and become an item only
// when lose runs. Between the two they are in neither, and the gate still counts them as jobs that run: the
// agent waits for their ends, and a suspend then would leave it with nothing that wakes it.
//
// Control: count only r.running in JobsRunning, and the gate says that nothing runs.
func TestTheGateCountsTheJobsOfADeadProgramBeforeTheyAreAnItem(t *testing.T) {
	t.Parallel()
	kept, err := journal.Open(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = kept.Close() })
	r := &runner{journal: kept, program: idle{}, log: slog.New(slog.DiscardHandler), settings: Settings{Saved: t.TempDir()}, changed: make(chan struct{})}
	r.mu.Lock()
	r.cut, r.dead = []journal.Held{{ID: "job:One", Name: "command `make`"}}, true
	r.mu.Unlock()
	if got := r.AdmissionStatus(); !got.JobsRunning {
		t.Fatalf("the gate says %+v after the program died with a job that ran, before the job is an item; want a job that runs", got)
	}
	r.mu.Lock()
	r.cut, r.dead = nil, false
	r.mu.Unlock()
	if got := r.AdmissionStatus(); got.JobsRunning {
		t.Fatalf("the gate says %+v once the jobs of the dead program were told, want no job that runs", got)
	}
}

// idle is a program that says of no job of its own (Program.Busy).
type idle struct{ Program }

func (idle) Busy() bool { return false }

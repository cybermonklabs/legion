package agentrun

import (
	"log/slog"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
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

// The daemon is told the run's work again each time the items change it (tellWork waits for r.changed): the jobs of a
// dead program that become an item (lose), an item that a turn took and that leaves (forget), and an item that stays
// and is told after a completed turn read it (told). With no wake the daemon keeps the last state it was told, such as
// a result waiting that the model has read, and the quiet period of the issue never starts. A call that changes
// nothing wakes nothing: the insert loop calls told on each of its passes, and a wake on each would start the next
// pass at once, so the loop would never wait.
//
// Controls: take out the notify of lose, of forget or of told, and its case fails; notify on each told or each forget,
// and the case of the second call fails.
func TestTheDaemonIsToldAgainWhenTheItemsChangeTheWork(t *testing.T) {
	t.Parallel()
	newRunner := func(t *testing.T) *runner {
		kept, err := journal.Open(t.TempDir(), time.Now)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = kept.Close() })
		return &runner{journal: kept, program: idle{}, log: slog.New(slog.DiscardHandler), settings: Settings{Saved: t.TempDir()},
			changed: make(chan struct{}), inserted: map[string]bool{}}
	}
	// wakes runs change, which takes r.mu itself, and checks that the run's work changed and that tellWork was woken.
	wakes := func(t *testing.T, r *runner, what string, change func()) {
		t.Helper()
		r.mu.Lock()
		before, changed := r.workNow(), r.changed
		r.mu.Unlock()
		change()
		r.mu.Lock()
		after := r.workNow()
		r.mu.Unlock()
		if after == before {
			t.Fatalf("%s left the run's work at %+v, want a change", what, after)
		}
		select {
		case <-changed:
		default:
			t.Fatalf("%s changed the run's work from %+v to %+v and did not wake tellWork", what, before, after)
		}
	}
	// stays runs change and checks that it did not wake tellWork.
	stays := func(t *testing.T, r *runner, what string, change func()) {
		t.Helper()
		r.mu.Lock()
		changed := r.changed
		r.mu.Unlock()
		change()
		select {
		case <-changed:
			t.Fatalf("%s changed nothing and woke tellWork, which wakes the insert loop again at once", what)
		default:
		}
	}
	t.Run("the jobs of a dead program become an item", func(t *testing.T) {
		t.Parallel()
		r := newRunner(t)
		r.mu.Lock()
		r.cut, r.dead = []journal.Held{{ID: "job:One", Name: "command `make`", State: journal.HeldCut}}, true
		r.mu.Unlock()
		wakes(t, r, "lose", func() { r.lose(nil) })
	})
	t.Run("an item that a turn took leaves", func(t *testing.T) {
		t.Parallel()
		r := newRunner(t)
		it := &item{id: "job:One", blocks: []acp.ContentBlock{acp.TextBlock("done")}}
		r.items = []*item{it}
		wakes(t, r, "told", func() { r.mu.Lock(); r.told(it); r.mu.Unlock() })
		stays(t, r, "a second told of the item that left", func() { r.mu.Lock(); r.told(it); r.mu.Unlock() })
	})
	t.Run("an item that stays is told after a turn read it", func(t *testing.T) {
		t.Parallel()
		r := newRunner(t)
		it := &item{id: "job:One", untold: func() []acp.ContentBlock { return []acp.ContentBlock{acp.TextBlock("more")} }, read: true}
		r.items = []*item{it}
		wakes(t, r, "told", func() { r.mu.Lock(); r.told(it); r.mu.Unlock() })
		stays(t, r, "a second told of the item that stays", func() { r.mu.Lock(); r.told(it); r.mu.Unlock() })
	})
}

// idle is a program that says of no job of its own (Program.Busy).
type idle struct{ Program }

func (idle) Busy() bool { return false }

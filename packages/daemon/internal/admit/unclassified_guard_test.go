package admit

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// lockedLog is a buffer two goroutines' log lines can be written to at once.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// Admission.unclassifiedLogged, the one field of Admission two facts could write at once, is
// written only by the tick's logUnclassified, and the tick runs exclusive. So the test drives two
// writers on purpose: two goroutines call logUnclassified at once, as two ticks would if a tick ran
// shared, with one issue no held word is true of. The issue is logged once in each of 64 rounds,
// and under -race the race detector reports nothing. The negative control removes the field's
// guard (a.mu): the race detector reports the two goroutines' map accesses.
//
// The plan's test applied two ControllerTick facts through Admission.Apply in two transactions of
// their own; their reads of one record serialize them at its row locks before the log, so the two
// calls never overlap, and that control could not fail. This test calls the function the tick
// calls, with nothing else between the two writers.
func TestUnclassifiedLoggedIsGuardedForTwoFactsAtOnce(t *testing.T) {
	t.Parallel()
	const line = "admission: the record holds an issue no held word is true of"
	rows := []record.HeldIssue{{Issue: "LEGION-2", Reason: record.HeldUnclassified}}
	issues := []record.Issue{{Key: "LEGION-2", Phase: phase.Implementing, Status: "in_progress", Generation: 1}}
	for round := range 64 {
		logs := &lockedLog{}
		a := &Admission{unclassifiedLogged: make(map[string]uint64), log: slog.New(slog.NewJSONHandler(logs, nil))}
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 2 {
			wg.Go(func() {
				<-start
				a.logUnclassified(rows, issues)
			})
		}
		close(start)
		wg.Wait()
		if got := strings.Count(logs.String(), line); got != 1 {
			t.Fatalf("round %d: the two writers logged the unclassified issue %d times, want once: %s", round, got, logs.String())
		}
	}
}

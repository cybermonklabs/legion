package supervise

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
)

// A pod slot's claim serves an outside team's tasks from more than one source, so a second task start can find the
// first one's place waiting in the wake pacing. The place's turn asks for every start that waits for it, once for
// each source, and the start it asked for spends the turn.
func TestTheTurnOfAPacedTaskStartAsksForEveryStartThatWaitsForItsPlace(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	firstAhead(h.deps.WakePace.Pacer, 1)
	var mu sync.Mutex
	var asked []string
	start := func(source string, n int) error {
		turn := TaskStartTurn{Key: source, Ask: func() {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, fmt.Sprintf("%s#%d", source, n))
		}}
		return h.insideDecision(h.m, func() error { return h.m.paceTaskStart(turn) })
	}
	for n, source := range []string{"source-1", "source-2", "source-1"} {
		if err := start(source, n+1); !errors.Is(err, ErrTaskStartPaced) {
			t.Fatalf("start %d, from %s = %v, want ErrTaskStartPaced: the burst is spent", n+1, source, err)
		}
	}
	waiting := h.wantWaitingWake(WakeLaunch)
	mu.Lock()
	early := slices.Clone(asked)
	mu.Unlock()
	if len(early) != 0 {
		t.Fatalf("starts asked for before the place's turn: %v, want none", early)
	}

	h.advance(waiting.At.Sub(h.clock.Now()))

	mu.Lock()
	got := slices.Clone(asked)
	mu.Unlock()
	if want := []string{"source-1#1", "source-2#2"}; !slices.Equal(got, want) {
		t.Fatalf("the turn asked for %v, want %v: each start that waited, once for each source", got, want)
	}
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim still waits on wake %+v after its turn, want none", *held)
	}
	if err := start("source-2", 4); err != nil {
		t.Fatalf("the start the turn asked for = %v, want it let out: it spends the turn", err)
	}
	if err := start("source-1", 5); !errors.Is(err, ErrTaskStartPaced) {
		t.Fatalf("a start after the one that spent the turn = %v, want ErrTaskStartPaced: the burst is still spent", err)
	}
}

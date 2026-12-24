package driver

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A driver whose memory budget holds one turn takes no second busy session while the first runs:
// the second waits in the log, unleased, and its turn runs once the first session lets go.
func TestADriverTakesNoSessionItsMemoryBudgetCannotHold(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.", "fake/m1")
	first := r.session(sessionlog.SessionSpec{Agent: "coder"})
	second := r.session(sessionlog.SessionSpec{Agent: "coder"})
	called, release := make(chan string, 2), make(chan struct{})
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		called <- req.lastUser()
		select {
		case <-release:
			return say("done"), nil
		case <-ctx.Done():
			return agentloop.CallResult{}, ctx.Err()
		}
	}
	const window = 10_000
	d, _ := r.start("driver", func(c *Config) {
		p := c.Deployment.Providers["fake"]
		p.Models = map[string]agentdef.ModelEntry{"m1": {ContextWindow: window}}
		c.Deployment.Providers["fake"] = p
		c.MemoryBudget = idleMemory + turnMemory(window)
	})
	r.send(first, "first", "first")
	if got := testwait.Receive(t, "the first session's model call", called); got != "first" {
		t.Fatalf("the first model call was sent %q", got)
	}
	r.send(second, "second", "second")
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the second session to wait for room", func() bool {
		_, _, waiting := d.Admission()
		return waiting == 1
	})
	if owner := r.head(second).LeaseOwner; owner != "" || len(called) != 0 {
		t.Fatalf("with one turn's room taken, the second session is leased to %q and %d more model calls started", owner, len(called))
	}
	close(release)
	if got := testwait.Receive(t, "the second session's model call", called); got != "second" {
		t.Fatalf("the second model call was sent %q", got)
	}
	r.await(first, "the first turn to end", turnEnded(1))
	r.await(second, "the second turn to end", turnEnded(1))
	r.awaitRelease(first)
	r.awaitRelease(second)
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the reservations to end", func() bool {
		reserved, _, waiting := d.Admission()
		return reserved == 0 && waiting == 0
	})
}

// Room goes to waiting sessions oldest first, a newcomer never passes them, a repeated notice keeps
// a waiting session's place, and a smaller reservation lets more sessions in.
func TestAdmissionKeepsTheWaitingOrder(t *testing.T) {
	const turn = 10 << 20
	a := admission{budget: idleMemory + 2*turn}
	ids := make([]uuid.UUID, 5)
	for i := range ids {
		ids[i] = uuid.New()
	}
	for i, want := range []struct{ admitted, queued bool }{{true, false}, {true, false}, {false, true}, {false, true}} {
		if admitted, queued := a.admit(ids[i], turn); admitted != want.admitted || queued != want.queued {
			t.Fatalf("session %d: admitted %v, queued %v; want %v, %v", i, admitted, queued, want.admitted, want.queued)
		}
	}
	if admitted, queued := a.admit(ids[2], turn); admitted || queued {
		t.Fatal("a repeated notice moved a waiting session")
	}
	a.resize(turn, turn/2)
	if got := a.take(turn); len(got) != 0 {
		t.Fatalf("%v started with half a turn's room", got)
	}
	a.resize(turn/2, 0)
	if admitted, _ := a.admit(ids[4], turn/4); admitted {
		t.Fatal("a newcomer passed the waiting sessions")
	}
	if got := a.take(turn); !slices.Equal(got, ids[2:3]) || a.reserved != 2*turn {
		t.Fatalf("room for one turn started %v with %d reserved; want the oldest waiting session and two turns", got, a.reserved)
	}
	a.resize(turn, 0)
	a.resize(turn, 0)
	if got := a.take(turn / 4); !slices.Equal(got, []uuid.UUID{ids[3], ids[4]}) || len(a.waiting) != 0 {
		t.Fatalf("freed room started %v, leaving %v waiting", got, a.waiting)
	}
}

// A model whose catalog gives no context window is reserved for unknownWindow, also beside a
// smaller known one; a deployment that lists no model at all is too.
func TestTheLargestWindowCountsModelsWithNone(t *testing.T) {
	for _, tc := range []struct {
		windows []int
		want    int
	}{{nil, unknownWindow}, {[]int{32_000}, 32_000}, {[]int{1_000_000, 32_000}, 1_000_000}, {[]int{32_000, 0}, unknownWindow}} {
		models := map[string]agentdef.ModelEntry{}
		for i, w := range tc.windows {
			models[string(rune('a'+i))] = agentdef.ModelEntry{ContextWindow: w}
		}
		d := agentdef.Deployment{Providers: map[string]agentdef.Provider{"p": {Models: models}}}
		if got := largestWindow(d); got != tc.want {
			t.Errorf("windows %v: reserved for %d tokens, want %d", tc.windows, got, tc.want)
		}
	}
}

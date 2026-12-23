package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// acquireLog counts the Acquires a driver tries, by session, and closes listening once its Wake
// listens, after which no commit goes unseen.
type acquireLog struct {
	sessionlog.Log
	listening chan struct{}
	mu        sync.Mutex
	tried     map[uuid.UUID]int
}

func (l *acquireLog) Acquire(ctx context.Context, sid uuid.UUID, owner string) (int64, error) {
	l.mu.Lock()
	l.tried[sid]++
	l.mu.Unlock()
	return l.Log.Acquire(ctx, sid, owner)
}

func (l *acquireLog) Wake(ctx context.Context) (<-chan sessionlog.Notice, error) {
	wakes, err := l.Log.Wake(ctx)
	close(l.listening)
	return wakes, err
}

func (l *acquireLog) tries(sid uuid.UUID) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tried[sid]
}

// A commit to a session another driver holds starts no loop and no Acquire in this driver: the
// commit's notice names the live lease's owner, who serves it. A commit to a free session still
// does. Control: a driver that serves every notice tries, and fails, an Acquire of the held
// session for each of its commits.
func TestADriverLeavesASessionAnotherDriverHoldsToIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	holding := make(chan struct{})
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.lastUser() == "hold" {
			close(holding)
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		}
		return say("done"), nil
	}
	r.start("a", nil)
	held := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(held, "hold", "hold")
	testwait.Receive(t, "driver a's model call", holding)
	log := &acquireLog{Log: r.log, listening: make(chan struct{}), tried: map[uuid.UUID]int{}}
	r.start("b", func(c *Config) { c.Log = log })
	testwait.Receive(t, "driver b to listen", log.listening)
	for i := range 5 {
		r.send(held, fmt.Sprintf("more-%d", i), "more")
	}
	free := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(free, "free", "answer")
	// Notices arrive in commit order, and a driver serves them one at a time.
	testwait.Eventually(t, "driver b to try the free session", func() bool { return log.tries(free) > 0 })
	if n := log.tries(held); n != 0 {
		t.Fatalf("driver b tried %d Acquires of the session driver a holds, want none", n)
	}
}

// A close that ends a turn while an input waits for the turn's next model call ends the session
// with that input still pending, as the log keeps it. No turn can take it any more, so the driver
// lets the session go: its loop ends and its lease is released. Control: a driver that counts the
// closed session's waiting input as work keeps the session and renews its lease until it stops.
func TestAClosedSessionWithAWaitingInputLetsItsLeaseGo(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	r.model.script = func(ctx context.Context, _ request) (agentloop.CallResult, error) {
		<-ctx.Done()
		return agentloop.CallResult{}, ctx.Err()
	}
	d, _ := r.start("driver", nil)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	first := r.send(sid, "first", "think hard")
	testwait.Eventually(t, "the model call to start", func() bool { return len(r.model.seen()) == 1 })
	waiting := r.send(sid, "second", "and then this")
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCloseRequested, event.AuthorGateway,
		event.CloseRequested{DeliveryID: "close-1", Reason: "the test closes it"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	if b := decode[event.SessionEnded](t, r.await(sid, "the session to end", kind(event.KindSessionEnded))); b.Code != event.CodeClosed {
		t.Fatalf("the session ended %s, want closed", b.Code)
	}
	end := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1)))
	if end.Code != event.CodeCancelled || len(end.InputSeqs) != 1 || end.InputSeqs[0] != first {
		t.Fatalf("turn 1 ended %+v, want cancelled listing input %d alone, with input %d left waiting", end, first, waiting)
	}
	testwait.Eventually(t, "the driver to let the closed session go", func() bool {
		return d.Held() == 0 && r.head(sid).LeaseOwner == ""
	})
}

// A compiled-in call that runs past its deadline is recorded as a timeout result, and its turn goes
// on to the next model call. Control: a driver that records every compiled-in result as ok or
// error by IsError stores an error result, and the test fails.
func TestACompiledInCallPastItsDeadlineIsATimeoutResult(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	r.agent("coder", "You code.")
	const name = "hang"
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) == 0 {
			return calls(toolCall{"h1", name, `{}`}), nil
		}
		return say("it timed out"), nil
	}
	r.start("driver", nil, WithTools(tools.Tool{
		Name: name, Description: "Hangs until its deadline.", Schema: json.RawMessage(`{"type":"object"}`),
		Placement: event.PlacementDriver, Deadline: 100 * time.Millisecond,
		Run: func(ctx context.Context, _ json.RawMessage) (event.CallToolResult, error) {
			<-ctx.Done()
			return event.CallToolResult{}, ctx.Err()
		},
	}))
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{name}})
	r.send(sid, "d1", "hang")
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); b.Code != event.CodeDone {
		t.Fatalf("turn 1 ended %+v, want done after the timeout result", b)
	}
	res := decode[event.ToolResult](t, r.await(sid, "the call's result", kind(event.KindToolResult)))
	if res.Status != event.StatusTimeout || !res.Result.IsError || res.Refused {
		t.Fatalf("the hanging call's result is %+v, want a timeout", res)
	}
}

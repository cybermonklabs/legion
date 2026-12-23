package driver

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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

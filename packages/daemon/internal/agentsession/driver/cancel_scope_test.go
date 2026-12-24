package driver

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// namespacedExecutors names the workspace executor as one that started a namespaced call, as in
// production, so the driver's session-wide stop path is live on a host without namespaces.
type namespacedExecutors struct {
	sessionlog.Log
	id string
}

func (l namespacedExecutors) ToolExecutors(context.Context, uuid.UUID) ([]string, error) {
	return []string{l.id}, nil
}

type recordingKill struct {
	executor.Commander
	mu    sync.Mutex
	kills []executor.Kill
}

func (e *recordingKill) Kill(ctx context.Context, k executor.Kill) error {
	e.mu.Lock()
	e.kills = append(e.kills, k)
	e.mu.Unlock()
	return e.Commander.Kill(ctx, k)
}

func (e *recordingKill) sessionWide() (n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, k := range e.kills {
		if k.All {
			n++
		}
	}
	return n
}

// A cancel stops only the calls running at that moment: it sends no session-wide stop, which
// would end what earlier finished calls left running. Closing the session sends one. Control:
// a stopToolScopes call after the cancel_applied write fails the first check.
func TestACancelSendsNoSessionWideStop(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) {
		return calls(toolCall{"call", "bash", `{"command":"sleep 30"}`}), nil
	}
	rec := &recordingKill{Commander: r.exec}
	r.start("driver", func(c *Config) {
		c.Log = namespacedExecutors{Log: r.log, id: r.ws.ExecutorID}
		c.Executor = func(context.Context, string) (executor.Commander, error) { return rec, nil }
		c.CurrentExecutor = func(context.Context, string) (executor.Commander, error) { return rec, nil }
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "start", "go")
	r.await(sid, "the tool to start", kind(event.KindToolStarted))
	ctx := testwait.Context(t)
	if _, _, err := r.log.AppendInput(ctx, sid, testOwner, mustEvent(t, event.KindCancelRequested, event.AuthorGateway,
		event.CancelRequested{DeliveryID: "cancel"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	r.await(sid, "the cancelled turn to end", turnEnded(1))
	if n := rec.sessionWide(); n != 0 {
		t.Fatalf("a turn cancel sent %d session-wide stops; want none", n)
	}
	if _, _, err := r.log.AppendInput(ctx, sid, testOwner, mustEvent(t, event.KindCloseRequested, event.AuthorGateway,
		event.CloseRequested{DeliveryID: "close"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	r.await(sid, "the closed session to end", kind(event.KindSessionEnded))
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "session close to send its stop", func() bool {
		return rec.sessionWide() == 1
	})
}

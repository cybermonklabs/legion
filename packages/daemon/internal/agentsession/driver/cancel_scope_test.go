//go:build linux

package driver

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type recordingKill struct {
	command.Commander
	mu    sync.Mutex
	kills []command.Kill
	ends  int
}

func (e *recordingKill) Kill(ctx context.Context, k command.Kill) error {
	e.mu.Lock()
	e.kills = append(e.kills, k)
	e.mu.Unlock()
	return e.Commander.Kill(ctx, k)
}

func (e *recordingKill) EndProcesses(ctx context.Context, r command.EndProcesses) ([]command.IncarnationOutcome, error) {
	e.mu.Lock()
	e.ends++
	e.mu.Unlock()
	return e.Commander.EndProcesses(ctx, r)
}

func (e *recordingKill) endRequests() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.ends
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

func TestACancelSendsNoSessionWideStop(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) {
		return calls(toolCall{"call", "bash", `{"command":"sleep 30"}`}), nil
	}
	rec := &recordingKill{Commander: r.exec}
	r.start("driver", func(c *Config) {
		c.Executor = func(context.Context, string) (command.Commander, error) { return rec, nil }
		c.CurrentExecutor = func(context.Context, string) (command.Commander, error) { return rec, nil }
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
	if n, broad := rec.endRequests(), rec.sessionWide(); n != 0 || broad != 0 {
		t.Fatalf("a turn cancel sent %d end requests and %d all-calls kills; want none", n, broad)
	}
	if _, _, err := r.log.AppendInput(ctx, sid, testOwner, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	// The tool ran, so the stop waits for this executor's evidence, which a rig with no delegated
	// cgroup cannot give. The cancel ended the tool, and a reboot's fence ends that wait.
	r.await(sid, "the driver to ask for evidence", kind(event.KindEvidenceAsked))
	r.fenceByNewBoot(sid)
	r.await(sid, "the stop to complete", kind(event.KindStopComplete))
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "stop to send its end request", func() bool {
		return rec.endRequests() == 1
	})
}

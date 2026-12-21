package driver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/compact"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestNewWindowKeepsUnreadInputs(t *testing.T) {
	t.Parallel()
	const marker = "use the staging database"
	for _, afterShake := range []bool{false, true} {
		name := "quiet_input"
		if afterShake {
			name = "quiet_input_behind_checkpoint"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, rigOptions{})
			r.agent("planner", "You plan.")
			r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("ack"), nil }
			r.start("driver", nil, WithCompactionMethods(compact.NewNewWindow()))
			sid := r.session(sessionlog.SessionSpec{Agent: "planner"})
			r.send(sid, "first", "start planning")
			r.await(sid, "first turn to end", turnEnded(1))
			quiet := mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{
				DeliveryID: "quiet", Source: event.SourceACP, Items: []event.Item{event.Text(event.RoleUser, marker)},
			})
			seq, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, quiet, sessionlog.AppendOpts{})
			if err != nil {
				t.Fatal(err)
			}
			if afterShake {
				compactCoveringInput(t, r, sid, event.MethodShake, seq)
			}
			compactCoveringInput(t, r, sid, event.MethodNewWindow, seq)
			n := len(r.model.seen())
			r.send(sid, "next", "continue")
			r.await(sid, "next turn to end", turnEnded(2))
			seen := r.model.seen()
			if len(seen) != n+1 || strings.Count(seen[n].userText(), marker) != 1 {
				t.Fatalf("first model request after rollover did not carry quiet input seq %d exactly once: %+v", seq, seen[n:])
			}
		})
	}

	t.Run("steering_during_model_call", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, rigOptions{})
		r.agent("coder", "You code.")
		release := filepath.Join(t.TempDir(), "release")
		entered := make(chan struct{}, 1)
		proceed := make(chan struct{})
		r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
			if len(req.results()) > 0 {
				return say("done"), nil
			}
			entered <- struct{}{}
			select {
			case <-proceed:
			case <-ctx.Done():
				return agentloop.CallResult{}, ctx.Err()
			}
			return calls(toolCall{"wait", "bash", fmt.Sprintf(`{"command":"while [ ! -e '%s' ]; do sleep 0.05; done"}`, release)}), nil
		}
		r.start("driver", nil, WithCompactionMethods(compact.NewNewWindow()))
		sid := r.session(sessionlog.SessionSpec{Agent: "coder", Workspace: r.ws})
		r.send(sid, "first", "start")
		testwait.Receive(t, "first model call", entered)
		seq := r.send(sid, "steer", marker)
		close(proceed)
		r.await(sid, "tool to start", kind(event.KindToolStarted))
		compactCoveringInput(t, r, sid, event.MethodNewWindow, seq)
		if err := os.WriteFile(release, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		end := decode[event.TurnEnded](t, r.await(sid, "first turn to end", turnEnded(1)))
		if !slices.Contains(end.InputSeqs, seq) {
			t.Fatalf("turn did not take steering input seq %d: %+v", seq, end)
		}
		seen := r.model.seen()
		if len(seen) != 2 || strings.Count(seen[1].userText(), marker) != 1 {
			t.Fatalf("turn took seq %d, but the model request after rollover did not carry it exactly once: %+v", seq, seen)
		}
	})
}

func compactCoveringInput(t *testing.T, r *rig, sid uuid.UUID, method event.Method, seq int64) {
	t.Helper()
	request := mustEvent(t, event.KindCompactRequested, event.AuthorGateway, event.CompactRequested{DeliveryID: string(method), Method: method})
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, request, sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	cp := decode[event.Checkpoint](t, r.await(sid, string(method)+" checkpoint", func(ev event.Event) bool {
		return ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method == method
	}))
	if cp.CoversToSeq < seq {
		t.Fatalf("%s covers through %d but the tested input is seq %d", method, cp.CoversToSeq, seq)
	}
}

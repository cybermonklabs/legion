package gateway

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestLoadParentAnnouncesDirectChildState(t *testing.T) {
	for _, race := range []bool{false, true} {
		name := "running"
		if race {
			name = "finishes_during_attach"
		}
		t.Run(name, func(t *testing.T) {
			gate := &childAttachGate{headRead: make(chan struct{}), release: make(chan struct{}), endRead: make(chan struct{})}
			r := newRigWith(t, Options{Agent: "default", Executor: "local", LocalWorkdir: "/work", StdioActor: event.Person(testOwner)}, sessionlog.Config{}, func(_ *rig, log Log) Log { gate.Log = log; return gate })
			c := r.dialStdio()
			init := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
			init.ClientCapabilities.Subagents = &acp.SubagentCapabilities{}
			c.initializeWith(init)
			parent := c.newSession()
			child, err := r.log.Create(r.ctx, event.SessionActor(parent), sessionlog.SessionSpec{Agent: "default", Parent: &parent})
			if err != nil {
				t.Fatal(err)
			}
			p := c.prompt(child, "direct", "direct-before-load")
			input := r.waitInput(child, "direct-before-load")
			r.startTurn(child, 1, input)
			r.reply(child, 1, 1, "seen once")
			c.waitUntil("direct reply before parent load", func() bool { return slices.Equal(c.texts(child, "agent"), []string{"seen once"}) })
			states := func() []string {
				var out []string
				for _, n := range c.notifications() {
					u := n.Update.SubagentUpdate
					if u == nil || n.SessionId != acp.SessionId(parent.String()) || u.SessionId != acp.SessionId(child.String()) {
						continue
					}
					state, ok := u.State.Value()
					switch {
					case !ok:
						out = append(out, "missing")
					case state.Running != nil:
						out = append(out, "running")
					case state.Idle != nil:
						out = append(out, "idle")
					}
				}
				return out
			}
			if race {
				r.g.mu.Lock()
				for stream := range r.g.streams[child] {
					gate.pumpCtx = stream.c.ctx
				}
				r.g.mu.Unlock()
				if gate.pumpCtx == nil {
					t.Fatal("direct prompt did not establish a stream")
				}
				gate.target.Store(&child)
			}
			loaded := make(chan error, 1)
			go func() {
				_, err := c.conn.LoadSession(r.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(parent.String()), Cwd: "/work"})
				loaded <- err
			}()
			if race {
				select {
				case <-gate.headRead:
				case <-r.ctx.Done():
					t.Fatal("no child head read")
				}
				r.endTurn(child, 1, event.CodeDone, input)
				select {
				case <-gate.endRead:
				case <-r.ctx.Done():
					t.Fatal("child end not read by existing stream during attach")
				}
				close(gate.release)
			}
			select {
			case err := <-loaded:
				if err != nil {
					t.Fatal(err)
				}
			case <-r.ctx.Done():
				t.Fatal("parent load hung")
			}
			if !race {
				if got := states(); !slices.Equal(got, []string{"running"}) {
					t.Errorf("initial child announcement state = %v, want exactly [running]", got)
				}
				r.endTurn(child, 1, event.CodeDone, input)
			}
			p.wait(t)
			if got := states(); !slices.Equal(got, []string{"running", "idle"}) {
				t.Errorf("child state after load = %v, want exactly [running idle]", got)
			}
			if got := c.texts(child, "agent"); !slices.Equal(got, []string{"seen once"}) {
				t.Errorf("parent load changed existing cursor: %v", got)
			}
		})
	}
}

type childAttachGate struct {
	Log
	target                     atomic.Pointer[uuid.UUID]
	pumpCtx                    context.Context
	headRead, release, endRead chan struct{}
	headOnce, endOnce          sync.Once
}

func (g *childAttachGate) Head(ctx context.Context, sid uuid.UUID) (sessionlog.Head, error) {
	h, err := g.Log.Head(ctx, sid)
	if target := g.target.Load(); err == nil && target != nil && *target == sid && ctx != g.pumpCtx && h.OpenTurn != 0 {
		g.headOnce.Do(func() { close(g.headRead) })
		select {
		case <-g.release:
		case <-ctx.Done():
			return h, ctx.Err()
		}
	}
	return h, err
}

func (g *childAttachGate) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	rows, err := g.Log.Range(ctx, sid, from, to)
	if target := g.target.Load(); err == nil && target != nil && *target == sid && ctx == g.pumpCtx && slices.ContainsFunc(rows, func(e event.Event) bool { return e.Kind == event.KindTurnEnded }) {
		g.endOnce.Do(func() { close(g.endRead) })
	}
	return rows, err
}

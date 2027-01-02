package gateway

import (
	"context"
	"fmt"
	"slices"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAttachMidTurn(t *testing.T) {
	t.Parallel()
	const replies = 500
	snapshot := make(chan struct{})
	releaseSnapshot := make(chan struct{})
	var gate *attachGate
	r := newRigWith(t, Options{Agent: "default", Executor: "local", LocalWorkdir: "/work", StdioActor: event.Person(testOwner)}, sessionlog.Config{},
		func(_ *rig, log Log) Log {
			gate = &attachGate{Log: log, gate: make(chan struct{}, 1), captured: snapshot, release: releaseSnapshot}
			return gate
		})
	writer := r.dialStdio()
	writer.initializePlain()
	sid := writer.newSession()
	p := writer.prompt(sid, "start a stream", "attach-burst")
	input := r.waitInput(sid, "attach-burst")
	r.startTurn(sid, 1, input)
	// Hold the first client's snapshot until the first half commits. These commits cannot
	// notify this connection yet; it must read them on its initial live pump.
	gate.gate <- struct{}{}
	first, second := r.dialStdio(), r.dialStdio()
	first.initializePlain()
	second.initializePlain()
	req := acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work"}
	advance := make(chan struct{})
	half := make(chan struct{})
	done := make(chan error, 1)
	epoch := r.epochs[sid]
	go func() {
		select {
		case <-snapshot:
		case <-r.ctx.Done():
			return
		}
		for step := 1; step <= replies; step++ {
			ev, err := event.New(event.KindModelReply, event.AuthorDriver, event.ModelReply{
				Turn: 1, Step: step, Model: "test-model", API: "test", Provider: "test",
				Items: []event.Item{event.Text(event.RoleAssistant, fmt.Sprint(step))},
			})
			if err == nil {
				_, err = r.log.Write(r.ctx, sid, epoch, ev)
			}
			if err != nil {
				done <- err
				return
			}
			if step == replies/2 {
				close(half)
				select {
				case <-advance:
				case <-r.ctx.Done():
					done <- r.ctx.Err()
					return
				}
			}
		}
		done <- nil
	}()
	loaded := make(chan error, 1)
	go func() {
		_, err := first.conn.LoadSession(r.ctx, req)
		loaded <- err
	}()
	select {
	case <-half:
	case err := <-done:
		t.Fatalf("writer stopped before the second attachment: %v", err)
	case err := <-loaded:
		t.Fatalf("load answered before the snapshot barrier: %v", err)
	case <-r.ctx.Done():
		t.Fatal(r.ctx.Err())
	}
	close(releaseSnapshot)
	if err := testwait.Receive(t, "first load", loaded); err != nil {
		t.Fatal(err)
	}
	first.waitUntil("the initial catch-up without another commit", func() bool {
		return slices.Contains(first.texts(sid, "agent"), "250")
	})
	if _, err := second.conn.LoadSession(r.ctx, req); err != nil {
		t.Fatal(err)
	}
	close(advance)
	if err := testwait.Receive(t, "the last commit", done); err != nil {
		t.Fatal(err)
	}
	r.g.kick(sid)
	for _, c := range []*client{first, second} {
		c.waitUntil("the last of 500 replies", func() bool { return slices.Contains(c.texts(sid, "agent"), "500") })
		got := c.texts(sid, "agent")
		if len(got) != replies {
			t.Fatalf("attach delivered %d replies, want %d", len(got), replies)
		}
		for i, text := range got {
			if text != fmt.Sprint(i+1) {
				t.Fatalf("reply %d = %q; a reply was lost or repeated", i+1, text)
			}
		}
		assertContiguousAgentUpdates(t, c, sid)
	}
	r.endTurn(sid, 1, event.CodeDone, input)
	r.g.kick(sid)
	p.wait(t)
}

type attachGate struct {
	Log
	gate     chan struct{}
	captured chan struct{}
	release  chan struct{}
}

// A connection cannot rely on a notification from before it was attached. Silence that edge
// and wake the registered streams explicitly for the later burst.
func (*attachGate) Follow(context.Context, string) (<-chan sessionlog.Notice, error) {
	return nil, nil
}

func (g *attachGate) Load(ctx context.Context, sid uuid.UUID) (sessionlog.Snapshot, error) {
	snap, err := g.Log.Load(ctx, sid)
	if err != nil {
		return snap, err
	}
	select {
	case <-g.gate:
		close(g.captured)
		select {
		case <-g.release:
		case <-ctx.Done():
			return snap, ctx.Err()
		}
	default:
	}
	return snap, nil
}

func assertContiguousAgentUpdates(t *testing.T, c *client, sid uuid.UUID) {
	t.Helper()
	var prev int64
	for _, n := range c.notifications() {
		if n.SessionId != acp.SessionId(sid.String()) || n.Update.AgentMessageChunk == nil {
			continue
		}
		var seq int64
		if err := n.Meta.Get(legionacp.KeySeq, &seq); err != nil || seq == 0 || prev != 0 && seq != prev+1 {
			t.Fatalf("previous agent update %d, next %d, metadata error %v", prev, seq, err)
		}
		prev = seq
	}
	if prev == 0 {
		t.Fatal("read no committed agent updates")
	}
}

func TestReconnectReplaysFromLast(t *testing.T) {
	t.Parallel()
	for _, afterCheckpoint := range []bool{false, true} {
		name := "after_last"
		if afterCheckpoint {
			name = "after_checkpoint"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			writer := r.dialStdio()
			writer.initialize()
			sid := writer.newSession()
			p := writer.prompt(sid, "start a stream", "reconnect")
			input := r.waitInput(sid, "reconnect")
			r.startTurn(sid, 1, input)
			write := func(step int, text string) int64 {
				return r.write(sid, mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
					Turn: 1, Step: step, Model: "test-model", API: "test", Provider: "test",
					Items: []event.Item{event.Text(event.RoleAssistant, text)},
				}))[0]
			}
			last := write(1, "already seen")
			old := r.dialStdio()
			old.initializePlain()
			req := acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work"}
			if _, err := old.conn.LoadSession(r.ctx, req); err != nil {
				t.Fatal(err)
			}
			old.waitUntil("the last observed answer", func() bool { return slices.Contains(old.texts(sid, "agent"), "already seen") })
			if err := old.wire.Close(); err != nil {
				t.Fatal(err)
			}
			covered := last
			if afterCheckpoint {
				covered = write(2, "later compacted")
			}
			tail := write(3, "missed while away")
			if afterCheckpoint {
				r.write(sid, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
					Method: event.MethodSoft, CoversToSeq: covered, WindowItems: []event.Item{event.Text(event.RoleUser, "checkpoint window")},
				}))
			}
			again := r.dialStdio()
			again.initializePlain()
			if err := req.Meta.Set(legionacp.KeyAfterSeq, last); err != nil {
				t.Fatal(err)
			}
			resp, err := again.conn.LoadSession(r.ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			var result legionacp.LoadResult
			if err := resp.Meta.Get(legionacp.KeyLoad, &result); err != nil || result.FromCheckpoint != afterCheckpoint {
				t.Fatalf("load metadata = %+v (%v), want fromCheckpoint %v", result, err, afterCheckpoint)
			}
			again.waitUntil("the missed answer", func() bool { return slices.Contains(again.texts(sid, "agent"), "missed while away") })
			if got := again.texts(sid, "agent"); !slices.Equal(got, []string{"missed while away"}) {
				t.Fatalf("reload replayed the wrong answers: %q", got)
			}
			for _, n := range again.notifications() {
				if n.Update.AgentMessageChunk == nil {
					continue
				}
				var seq int64
				if err := n.Meta.Get(legionacp.KeySeq, &seq); err != nil || seq != tail || seq != covered+1 {
					t.Fatalf("gap after covered sequence %d: got %d, want %d (%v)", covered, seq, tail, err)
				}
			}
			if afterCheckpoint && !slices.Equal(again.texts(sid, "user"), []string{"checkpoint window"}) {
				t.Fatalf("reload did not show the new checkpoint window: %q", again.texts(sid, "user"))
			}
			write(4, "live after reload")
			again.waitUntil("the live answer", func() bool { return slices.Contains(again.texts(sid, "agent"), "live after reload") })
			r.endTurn(sid, 1, event.CodeDone, input)
			p.wait(t)
		})
	}
}

package gateway

import (
	"fmt"
	"slices"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestReloadProjectsCheckpointsAfterCursor(t *testing.T) {
	for _, tc := range []string{"opted_in_rewind", "plain_rewind", "compaction"} {
		t.Run(tc, func(t *testing.T) {
			r := newRig(t)
			writer := r.dialStdio()
			airClient(writer)
			sid := writer.newSession()
			openForkSource(r, sid, 8)
			var after, checkpoint int64
			if tc == "compaction" {
				after = 8
				checkpoint = r.write(sid, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
					Method: event.MethodSoft, CoversToSeq: after, WindowItems: []event.Item{event.Text(event.RoleUser, "summary already covered")},
				}))[0]
			} else {
				finished := make(chan error, 1)
				go func() {
					_, err := writer.conn.CallExtension(r.ctx, legionacp.MethodRewind, rewindRequest(sid, "after:7", 8))
					finished <- err
				}()
				after = r.waitEvent(sid, event.KindRewindRequested, nil).Seq
				checkpoint = rewindCheckpoint(r, sid, after, 7, after)
				if err := <-finished; err != nil {
					t.Fatal(err)
				}
			}
			again := r.dialStdio()
			switch tc {
			case "opted_in_rewind":
				again.initialize()
			case "compaction":
				init := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
				init.ClientCapabilities.Session = &acp.ClientSessionCapabilities{Compaction: &acp.CompactionCapabilities{}}
				again.initializeWith(init)
			default:
				again.initializePlain()
			}
			req := acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work"}
			if err := req.Meta.Set(legionacp.KeyAfterSeq, after); err != nil {
				t.Fatal(err)
			}
			resp, err := again.conn.LoadSession(r.ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			var load legionacp.LoadResult
			if err := resp.Meta.Get(legionacp.KeyLoad, &load); err != nil || load.HeadSeq != checkpoint || load.FromCheckpoint {
				t.Fatalf("expected incremental reload through checkpoint %d, got %+v (%v)", checkpoint, load, err)
			}
			if tc == "opted_in_rewind" {
				if got := again.rewoundAt(sid); got != checkpoint {
					t.Fatalf("missed replayed rewind at sequence %d; got %d", checkpoint, got)
				}
				return
			}
			var matches int
			for _, n := range again.notifications() {
				var seq int64
				if n.Meta.Get(legionacp.KeySeq, &seq) != nil || seq != checkpoint {
					continue
				}
				if tc == "compaction" {
					if u := n.Update.CompactionUpdate; u != nil && u.CompactionId == acp.CompactionId(fmt.Sprintf("ckpt-%d", checkpoint)) {
						matches++
					}
				} else if n.Update.AgentMessageChunk != nil {
					matches++
				}
			}
			if matches != 1 {
				t.Fatalf("reloaded %d %s checkpoint notifications at seq %d, want exactly one", matches, tc, checkpoint)
			}
			if slices.Contains(again.texts(sid, "user"), "summary already covered") {
				t.Fatal("incremental reconnect redisplayed the snapshot window")
			}
		})
	}
}

func TestAttachMidReplyShowsWholeCommittedReply(t *testing.T) {
	r := newRig(t)
	live := r.dialStdio()
	live.initializePlain()
	sid := live.newSession()
	p := live.prompt(sid, "start streaming", "attach-mid-reply")
	input := r.waitInput(sid, "attach-mid-reply")
	r.startTurn(sid, 1, input)
	r.g.Delta(sid, 1, 1, false, "Hel", r.driverEpoch(sid), true)
	live.waitUntil("prefix on original stream", func() bool { return slices.Contains(live.texts(sid, "agent"), "Hel") })
	fresh := r.dialStdio()
	fresh.initializePlain()
	if _, err := fresh.conn.LoadSession(r.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work"}); err != nil {
		t.Fatal(err)
	}
	r.g.Delta(sid, 1, 1, false, "lo", r.driverEpoch(sid), false)
	live.waitUntil("suffix on original stream", func() bool { return slices.Contains(live.texts(sid, "agent"), "lo") })
	r.reply(sid, 1, 1, "Hello")
	r.reply(sid, 1, 2, "delivery fence")
	r.endTurn(sid, 1, event.CodeDone, input)
	p.wait(t)
	fresh.waitUntil("the committed delivery fence", func() bool { return slices.Contains(fresh.texts(sid, "agent"), "delivery fence") })
	if got := fresh.texts(sid, "agent"); !slices.Equal(got, []string{"Hello", "delivery fence"}) {
		t.Fatalf("mid-reply reload displayed %q instead of the complete committed reply", got)
	}
	if got := live.texts(sid, "agent"); !slices.Equal(got, []string{"Hel", "lo", "delivery fence"}) {
		t.Fatalf("original stream displayed duplicate reply: %q", got)
	}

	// A connection can see the first piece and still miss the rest when another
	// driver takes the lease. The settled reply belongs to that new epoch.
	p = live.prompt(sid, "start an attempt before lease loss", "attach-lease-loss")
	input = r.waitInput(sid, "attach-lease-loss")
	r.startTurn(sid, 2, input)
	oldEpoch := r.driverEpoch(sid)
	r.g.Delta(sid, 2, 1, false, "abandoned fragment", oldEpoch, true)
	live.waitUntil("the first attempt's fragment", func() bool {
		return slices.Contains(live.texts(sid, "agent"), "abandoned fragment")
	})
	if err := r.log.Release(r.ctx, sid, oldEpoch); err != nil {
		t.Fatal(err)
	}
	newEpoch, err := r.log.Acquire(r.ctx, sid, "replacement")
	if err != nil || newEpoch <= oldEpoch {
		t.Fatalf("replacement lease epoch = %d (old %d): %v", newEpoch, oldEpoch, err)
	}
	r.mu.Lock()
	r.epochs[sid] = newEpoch
	r.mu.Unlock()
	r.reply(sid, 2, 1, "replacement answer")
	r.endTurn(sid, 2, event.CodeDone, input)
	p.wait(t)
	if got := live.texts(sid, "agent"); !slices.Equal(got, []string{"Hel", "lo", "delivery fence", "abandoned fragment", "replacement answer"}) {
		t.Fatalf("a fragment from a lost lease suppressed its replacement's committed answer: %q", got)
	}
}

func TestReconnectClearsEndedChildStateAndCancel(t *testing.T) {
	r := newRig(t)
	rich := func() *client {
		c := r.dialStdio()
		init := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
		init.ClientCapabilities.Subagents = &acp.SubagentCapabilities{}
		c.initializeWith(init)
		return c
	}
	owner := rich()
	parent := owner.newSession()
	child, err := r.log.CreateTaskChild(r.ctx, sessionlog.SessionSpec{Agent: "default", Parent: &parent, Key: "finished-child"}, r.driverEpoch(parent), "the child task")
	if err != nil {
		t.Fatal(err)
	}
	input := r.waitInput(child, "task:"+child.String())
	r.startTurn(child, 1, input)
	reply := func(c *client, after *int64) {
		req := acp.LoadSessionRequest{SessionId: acp.SessionId(parent.String()), Cwd: "/work"}
		if after != nil {
			if err := req.Meta.Set(legionacp.KeyAfterSeq, *after); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := c.conn.LoadSession(r.ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	states := func(c *client) []*acp.SessionSubagentUpdate {
		var updates []*acp.SessionSubagentUpdate
		for _, n := range c.notifications() {
			if u := n.Update.SubagentUpdate; u != nil && u.SessionId == acp.SessionId(child.String()) && n.SessionId == acp.SessionId(parent.String()) {
				updates = append(updates, u)
			}
		}
		return updates
	}
	// Use separate connections so this is a capability/state refresh rather than a local reset.
	old := rich()
	var empty int64
	reply(old, &empty)
	if got := states(old); len(got) != 1 {
		t.Fatalf("missing running child announcement: %+v", got)
	} else {
		state, ok := got[0].State.Value()
		caps, has := got[0].Capabilities.Value()
		if !ok || state.Running == nil || !has || caps.Cancel == nil {
			t.Fatalf("running positive control: %+v", got[0])
		}
	}
	if err := old.wire.Close(); err != nil {
		t.Fatal(err)
	}
	r.endTurn(child, 1, event.CodeCancelled, input)
	r.write(child, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeCancelled}))
	fresh := rich()
	reply(fresh, &empty)
	got := states(fresh)
	if len(got) != 1 {
		t.Fatalf("missing settled child refresh: %+v", got)
	}
	state, ok := got[0].State.Value()
	if !ok || state.Idle == nil || state.Idle.Cancelled == nil {
		t.Fatalf("reload did not patch the ended child to idle with its cancelled outcome: %+v", got[0])
	}
	caps, has := got[0].Capabilities.Value()
	if !has || caps.Cancel != nil {
		t.Fatalf("reload did not explicitly remove cancel from the ended child: %+v", got[0])
	}
	if len(fresh.texts(uuid.MustParse(child.String()), "agent")) != 0 {
		t.Fatal("forward child reload replayed old text")
	}
}

package e2e

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	attachBurst  = 500
	attachMiddle = 250
	attachLeave  = 150
	attachHold   = 400
)

func TestAttachMidTurn(t *testing.T) {
	t.Run("load", func(t *testing.T) {
		t.Parallel()
		r := newStdioRig(t, apart)
		sid, w := r.streamSession()
		evs := w.replies(t, attachBurst)
		who := []string{"the client that loaded at the start", "the client that loaded in the middle"}
		clients := []*stdioClient{r.attachStdio(), r.attachStdio()}
		loads := []*asked{newAsked(), newAsked()}
		gates := map[int64]burstGate{}
		for i, at := range []int64{1, attachMiddle} {
			c, a := clients[i], loads[i]
			gates[at] = func(context.Context) error {
				c.ask(a, w.head.Load, func() (legionacp.LoadResult, error) { return c.loadFrom(sid, r.workDir, nil) })
				return nil
			}
		}
		burst := testwait.Receive(t, "the writer's burst", w.burst(r.ctx, evs, gates))
		if burst.err != nil {
			t.Fatal(burst.err)
		}
		last := burst.seqs[len(burst.seqs)-1]
		for i, c := range clients {
			got := loads[i].wait(t, who[i]+"'s session/load")
			requireReplayBeforeAnswer(t, who[i], got, burst.seqs)
			requireSeqs(t, who[i], eventSeqs(c.until(t, who[i], last)), burst.seqs)
			if got.head == got.load.HeadSeq {
				t.Logf("%s: no commit landed during its replay of %d events, so this run could not show a gap there", who[i], got.load.HeadSeq)
			}
		}
	})
	t.Run("resume", func(t *testing.T) {
		t.Parallel()
		r := newStdioRig(t, apart)
		sid, w := r.streamSession()
		evs := w.replies(t, attachBurst)
		early, resumed := r.attachStdio(), r.attachStdio()
		loaded, back := newAsked(), newAsked()
		away := make(chan struct{})
		burst := w.burst(r.ctx, evs, map[int64]burstGate{
			1: func(context.Context) error {
				early.ask(loaded, w.head.Load, func() (legionacp.LoadResult, error) { return early.loadFrom(sid, r.workDir, nil) })
				return nil
			},
			attachLeave: func(ctx context.Context) error {
				if err := waitFor(away)(ctx); err != nil {
					return err
				}
				resumed.ask(back, w.head.Load, func() (legionacp.LoadResult, error) { return resumed.resume(sid, r.workDir) })
				return nil
			},
			attachHold: waitFor(back.done),
		})
		loaded.wait(t, "the early client's session/load")
		requireSeqs(t, "the early client", eventSeqs(early.until(t, "the early client", attachLeave)), seqRange(1, attachLeave))
		early.leave(t)
		close(away)
		got := back.wait(t, "session/resume after a disconnect at seq 150")
		done := testwait.Receive(t, "the writer's burst", burst)
		if done.err != nil {
			t.Fatal(done.err)
		}
		last := done.seqs[len(done.seqs)-1]
		seqs := eventSeqs(resumed.until(t, "the resumed client", last))
		if seqs[0] <= attachLeave {
			t.Fatalf("the resumed client got seq %d, at or before seq %d where the early client left: session/resume replayed", seqs[0], attachLeave)
		}
		if seqs[0] > got.head+1 {
			t.Fatalf("the resumed client's first seq is %d, past the head %d when session/resume answered", seqs[0], got.head)
		}
		requireSeqs(t, "the resumed client", seqs, seqRange(seqs[0], last))
	})
}

const (
	reconnectCovers     = 8
	reconnectSeen       = 20
	reconnectCheckpoint = 25
	reconnectHead       = 40
	reconnectLive       = 10
)

func TestReconnectReplaysFromLast(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cover bool
	}{{"after_last", false}, {"after_checkpoint", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			forEachMode(t, func(t *testing.T, m mode) { reconnect(t, m, tc.cover) })
		})
	}
}

func reconnect(t *testing.T, m mode, cover bool) {
	r := newStdioRig(t, m)
	sid, w := r.streamSession()
	ctx := r.ctx
	replies := w.commit(t, ctx, w.replies(t, reconnectCovers)...)
	opening := w.checkpoint(t, ctx, reconnectCovers)
	replies = append(replies, w.commit(t, ctx, w.replies(t, int(reconnectSeen-w.head.Load()))...)...)
	seen := w.head.Load()

	first := r.attachStdio()
	if _, err := first.loadFrom(sid, r.workDir, nil); err != nil {
		t.Fatal(err)
	}
	shown := first.until(t, "the first connection", seen)
	requireWindowFirst(t, "the first connection", shown, opening)
	requireSeqs(t, "the first connection", eventSeqs(shown), seqsAfter(replies, reconnectCovers))
	first.leave(t)

	replies = append(replies, w.commit(t, ctx, w.replies(t, 10)...)...)
	from, covering := seen, int64(0)
	if cover {
		covering, from = w.checkpoint(t, ctx, reconnectCheckpoint), reconnectCheckpoint
	}
	replies = append(replies, w.commit(t, ctx, w.replies(t, int(reconnectHead-w.head.Load()))...)...)
	head := w.head.Load()

	who := fmt.Sprintf("the client that reconnected after seq %d", seen)
	second := r.attachStdio()
	load, err := second.loadFrom(sid, r.workDir, &seen)
	if err != nil {
		t.Fatal(err)
	}
	if load.HeadSeq != head || load.FromCheckpoint != cover {
		t.Fatalf("%s: session/load answered %+v, want head %d and fromCheckpoint %v", who, load, head, cover)
	}
	atAnswer := second.received()
	replies = append(replies, w.commit(t, ctx, w.replies(t, reconnectLive)...)...)
	want := seqsAfter(replies, from)
	shown = second.until(t, who, want[len(want)-1])
	if cover {
		requireWindowFirst(t, who, shown, covering)
	} else {
		requireNoWindow(t, who, shown)
	}
	seqs := eventSeqs(shown)
	if seqs[0] != from+1 {
		t.Fatalf("%s: the first event after the replay's opening shows seq %d, want %d", who, seqs[0], from+1)
	}
	requireSeqs(t, who, seqs, want)
	requireReplayBeforeAnswer(t, who, answer{load: load, updates: atAnswer}, want)
}

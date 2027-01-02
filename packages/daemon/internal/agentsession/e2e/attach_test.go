package e2e

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	attachBurst   = 500
	attachMiddle  = 250
	attachLeave   = 150
	attachPadding = 2048
	attachMarker  = "reply #1."
)

func TestAttachMidTurn(t *testing.T) {
	t.Run("load", func(t *testing.T) {
		t.Parallel()
		r := newStdioRig(t, apart)
		sid, w := r.streamSession()
		w.padding = attachPadding
		evs := w.replies(t, attachBurst)
		starting, middle := r.attachStdio(), r.attachStdio()
		first, mid := newAsked(), newAsked()
		held := middle.wire.holdAfter(attachMarker)
		burst := w.burst(r.ctx, evs, map[int64]burstGate{
			1: func(context.Context) error {
				first.send(func() (legionacp.LoadResult, error) { return starting.loadFrom(sid, r.workDir, nil) })
				return nil
			},
			attachMiddle: func(ctx context.Context) error {
				mid.send(func() (legionacp.LoadResult, error) { return middle.loadFrom(sid, r.workDir, nil) })
				select {
				case <-held:
					return nil
				case <-mid.done:
					return fmt.Errorf("the middle session/load answered (error %v) before its replay was held", mid.err)
				case <-ctx.Done():
					return ctx.Err()
				}
			},
			attachMiddle + 1: func(context.Context) error {
				middle.wire.free()
				return nil
			},
		})
		done := testwait.Receive(t, "the writer's burst", burst)
		if done.err != nil {
			t.Fatal(done.err)
		}
		last := done.seqs[len(done.seqs)-1]
		for _, tc := range []struct {
			who  string
			c    *stdioClient
			a    *asked
			head int64
		}{
			{"the client that loaded at the start", starting, first, 0},
			{"the client that loaded in the middle", middle, mid, attachMiddle},
		} {
			load := tc.a.wait(t, tc.who+"'s session/load")
			if tc.head != 0 && load.HeadSeq != tc.head {
				t.Fatalf("%s: session/load answered head %d, want %d, the head the writer held through its snapshot", tc.who, load.HeadSeq, tc.head)
			}
			tc.c.reach(t, tc.who, last)
			shown := tc.c.leave(t)
			requireNoWindow(t, tc.who, shown)
			requireSeqs(t, tc.who, eventSeqs(shown), done.seqs)
			requireReplayBeforeAnswer(t, tc.who, shown, load, done.seqs)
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
				loaded.send(func() (legionacp.LoadResult, error) { return early.loadFrom(sid, r.workDir, nil) })
				return nil
			},
			attachLeave: func(ctx context.Context) error {
				if err := waitFor(away)(ctx); err != nil {
					return err
				}
				back.send(func() (legionacp.LoadResult, error) { return resumed.resume(sid, r.workDir) })
				return waitFor(back.done)(ctx)
			},
		})
		load := loaded.wait(t, "the early client's session/load")
		early.reach(t, "the early client", attachLeave)
		shown := early.leave(t)
		requireNoWindow(t, "the early client", shown)
		requireSeqs(t, "the early client", eventSeqs(shown), seqRange(1, attachLeave))
		requireReplayBeforeAnswer(t, "the early client", shown, load, seqRange(1, attachLeave))
		close(away)
		back.wait(t, fmt.Sprintf("session/resume while the writer holds the head at seq %d", attachLeave))
		done := testwait.Receive(t, "the writer's burst", burst)
		if done.err != nil {
			t.Fatal(done.err)
		}
		last := done.seqs[len(done.seqs)-1]
		resumed.reach(t, "the resumed client", last)
		shown = resumed.leave(t)
		requireNoWindow(t, "the resumed client", shown)
		requireSeqs(t, "the resumed client", eventSeqs(shown), seqRange(attachLeave+1, last))
	})
}

const (
	reconnectCovers     = 8
	reconnectSeen       = 20
	reconnectCheckpoint = 25
	reconnectHead       = 40
	reconnectLive       = 10
	reconnectWindow     = 1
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

	who := "the first connection"
	first := r.attachStdio()
	load, err := first.loadFrom(sid, r.workDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	first.reach(t, who, seen)
	shown := first.leave(t)
	want := seqsAfter(replies, reconnectCovers)
	requireWindowFirst(t, who, shown, opening, reconnectWindow)
	requireSeqs(t, who, eventSeqs(shown), want)
	requireReplayBeforeAnswer(t, who, shown, load, want)

	replies = append(replies, w.commit(t, ctx, w.replies(t, 10)...)...)
	from, covering := seen, int64(0)
	if cover {
		covering, from = w.checkpoint(t, ctx, reconnectCheckpoint), reconnectCheckpoint
	}
	replies = append(replies, w.commit(t, ctx, w.replies(t, int(reconnectHead-w.head.Load()))...)...)
	head := w.head.Load()

	who = fmt.Sprintf("the client that reconnected after seq %d", seen)
	second := r.attachStdio()
	load, err = second.loadFrom(sid, r.workDir, &seen)
	if err != nil {
		t.Fatal(err)
	}
	if load.HeadSeq != head || load.FromCheckpoint != cover {
		t.Fatalf("%s: session/load answered %+v, want head %d and fromCheckpoint %v", who, load, head, cover)
	}
	replies = append(replies, w.commit(t, ctx, w.replies(t, reconnectLive)...)...)
	want = seqsAfter(replies, from)
	second.reach(t, who, want[len(want)-1])
	shown = second.leave(t)
	if cover {
		requireWindowFirst(t, who, shown, covering, reconnectWindow)
	} else {
		requireNoWindow(t, who, shown)
	}
	requireSeqs(t, who, eventSeqs(shown), want)
	requireReplayBeforeAnswer(t, who, shown, load, want)
}

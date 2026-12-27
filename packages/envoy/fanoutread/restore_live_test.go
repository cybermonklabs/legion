//go:build natslive

package fanoutread_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A timeout and ErrRecoverInPlace leave the same queued copy debt at recovery in place, so a
// withheld publish produces the refused queued copy without letting it into the restored image.
// The test keeps its stores on disk because its claim rests on a stream snapshot and restore.
func TestCopiedThroughAnswersNotYetForRefusedQueuedCopyDuringOpenRebuild(t *testing.T) {
	w := startWorldOf(t, false, fanouttest.FileStoreSnapshot)
	ctx := testwait.Context(t)
	fake := progressPointClock(t)
	allowReconnect := func(o *natsgo.Options) error {
		o.AllowReconnect = true
		return nil
	}
	conn, proxy := w.rig.ConnectFanout(t, 0, allowReconnect, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond))
	cfg := w.config
	cfg.Pinned = w.rig.KeepPinned(t, proxy.URL())
	cfg.Clock = fake
	cfg.CheckpointEvery = time.Hour
	owner, err := fanouttest.Activate(ctx, func(ctx context.Context) (*scan.Partition, error) {
		return scan.ActivateRouted(ctx, conn, cfg, 1)
	})
	if err != nil {
		t.Fatalf("setup: activate routed owner of partition 1: %v", err)
	}
	t.Cleanup(owner.Close)

	sid := sessionIn(t, 1)
	c := w.heads.Context(sid, native.ProjectScopePerson, false, "INFRA")
	headSubject, err := native.ContextSubject(sid, c.Ctx)
	if err != nil {
		t.Fatalf("setup: context subject: %v", err)
	}
	offered := owner.Seen()
	storedSource := func(seq uint64) protocol.Source {
		t.Helper()
		msg, err := w.ops.Leader(bus.Stream).NextBySubject(ctx, bus.Stream, ">", seq)
		if err != nil || msg.Sequence != seq {
			t.Fatalf("setup: read source %d from %s: %+v, %v", seq, bus.Stream, msg, err)
		}
		return protocol.Source{
			StreamID: w.identity,
			Seq:      msg.Sequence,
			Subject:  msg.Subject,
			StoredAt: msg.Time,
			Header:   msg.Header,
			Data:     msg.Data,
		}
	}
	decide := func(seq uint64) {
		t.Helper()
		if err := owner.Offer(storedSource(seq)); err != nil {
			t.Fatalf("setup: offer source %d: %v", seq, err)
		}
		offered = seq
		if err := owner.Turn(ctx); err != nil {
			t.Fatalf("setup: decide source %d: %v", seq, err)
		}
	}
	regSeq := c.Register()
	for next := offered + 1; next <= regSeq; {
		msg, err := w.ops.Leader(bus.Stream).NextBySubject(ctx, bus.Stream, headSubject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			t.Fatalf("setup: read head sources on %s: %v", headSubject, err)
		}
		if msg.Sequence > regSeq {
			break
		}
		decide(msg.Sequence)
		next = msg.Sequence + 1
	}

	first := w.publish(t, sid)
	decide(first)
	pointAt := fake.Now().Truncate(time.Minute).Add(time.Minute + time.Second)
	fake.Set(pointAt)
	if err := owner.CommitStep(ctx); err != nil {
		t.Fatalf("setup: commit stored source %d: %v", first, err)
	}
	if owner.Settled() != first || !w.copied(t, sid, c.Ctx, first) {
		t.Fatalf("setup: after committing %d, settled=%d copied=%t", first, owner.Settled(), w.copied(t, sid, c.Ctx, first))
	}
	checkpoint := fanouttest.LeaderCheckpoint(t, w.ops, 1)
	if checkpoint.CoveredCopySeq == nil {
		t.Fatal("setup: stored source checkpoint has no mailbox coverage")
	}
	pointKey := store.PointKey(1, checkpoint.MailboxStreamID, checkpoint.SourceStreamID, *checkpoint.CoveredCopySeq, pointAt.Unix()/60)
	point := testwait.Until(t, "the recovery point at S", func() (uint64, bool) {
		msg, err := w.ops.Leader(fanouttest.StateStream).LastBySubject(ctx, fanouttest.StateStream, fanouttest.StateSubject(pointKey))
		if errors.Is(err, bus.ErrNoMessage) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("setup: read recovery point %s: %v", pointKey, err)
		}
		var value struct {
			SourceStart uint64 `json:"source_start"`
		}
		if err := json.Unmarshal(msg.Data, &value); err != nil {
			t.Fatalf("setup: decode recovery point %s: %v", pointKey, err)
		}
		return value.SourceStart, true
	})
	if point != first {
		t.Fatalf("setup: recovery point %s starts after %d, want S=%d", pointKey, point, first)
	}
	t.Run("stored source at or below S answers yes before recovery", func(t *testing.T) {
		w.checkpoint(t, 0, first, nil)
		w.seedReadiness(t, 2, false)
		requireAnswer(t, read(t, false, w.reader, first), true)
	})
	oldImage, err := testnats.SnapshotStream(ctx, w.ops.Conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatalf("setup: snapshot %s: %v", native.MailboxStream, err)
	}

	mailbox, err := native.SessionMailboxSubject(sid, c.Ctx)
	if err != nil {
		t.Fatalf("setup: mailbox subject: %v", err)
	}
	queued := w.publish(t, sid)
	blocked := proxy.Withhold(mailbox, native.HeaderSourceSeq+": "+native.FormatSequence(queued))
	turnCtx, cancel := context.WithCancel(ctx)
	finished := make(chan error, 1)
	joined := false
	t.Cleanup(func() {
		cancel()
		blocked.Drop()
		if !joined {
			testwait.Receive(t, "the turn with the withheld copy to finish", finished)
		}
	})
	if err := owner.Offer(storedSource(queued)); err != nil {
		t.Fatalf("setup: offer queued source %d: %v", queued, err)
	}
	go func() { finished <- owner.Turn(turnCtx) }()
	testwait.Until(t, "the queued source's copy to reach the proxy", func() (bool, bool) {
		select {
		case <-blocked.Held():
			return true, true
		default:
		}
		select {
		case err := <-finished:
			joined = true
			t.Fatalf("setup: the turn ended before its copy reached the proxy: %v", err)
		default:
		}
		return false, false
	})
	fanouttest.RestoreMailbox(t, w.ops, oldImage, "queued-accepted-mailboxes")
	turnErr := testwait.Receive(t, "the turn whose copy cannot store during the restore", finished)
	joined = true
	blocked.Drop()
	cancel()
	if turnErr != nil || owner.Err() != nil || owner.Settled() != first || owner.DecidedThrough() != queued {
		t.Fatalf("setup: refused copy left turn=%v owner=%v settled=%d decided=%d; want settled=%d decided=%d",
			turnErr, owner.Err(), owner.Settled(), owner.DecidedThrough(), first, queued)
	}
	if w.copied(t, sid, c.Ctx, queued) {
		t.Fatalf("setup: restored %s already holds a copy of refused source %d", native.MailboxStream, queued)
	}
	if !w.copied(t, sid, c.Ctx, first) {
		t.Fatalf("setup: restored %s lost stored source %d", native.MailboxStream, first)
	}

	beforeReconnects := conn.Stats().Reconnects
	proxy.Cut()
	testwait.Until(t, "the storage connection to drop", func() (natsgo.Status, bool) {
		status := conn.Status()
		return status, status != natsgo.CONNECTED
	})
	fanouttest.RequireRenewal(t, w.ops, 1, cfg.Holder, owner.Term())
	proxy.Restore()
	testwait.Until(t, "the storage connection to reconnect", func() (uint64, bool) {
		reconnects := conn.Stats().Reconnects
		return reconnects, reconnects > beforeReconnects && conn.IsConnected()
	})
	if began, err := owner.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("setup: recover in place with refused source %d queued: began=%t, err=%v", queued, began, err)
	}
	cp := fanouttest.LeaderCheckpoint(t, w.ops, 1)
	if cp.SourceStreamID != w.identity || cp.SourceSeq != queued || cp.LowestHeldSeq != nil ||
		cp.OpenRebuild == nil || cp.OpenRebuild.StreamID != w.identity || cp.OpenRebuild.After != first ||
		cp.OpenRebuild.Progress != nil || owner.Settled() != first {
		t.Fatalf("setup: partition 1 checkpoint %+v (open=%+v), settled=%d; want SourceSeq=%d, no hold, matching open identity, After=S=%d, Progress:nil and settled=S",
			cp, cp.OpenRebuild, owner.Settled(), queued, first)
	}
	if w.copied(t, sid, c.Ctx, queued) || !w.copied(t, sid, c.Ctx, first) {
		t.Fatalf("setup: mailbox copies after recovery: first(%d)=%t queued(%d)=%t; want true, false",
			first, w.copied(t, sid, c.Ctx, first), queued, w.copied(t, sid, c.Ctx, queued))
	}
	w.checkpoint(t, 0, queued, nil)
	w.seedReadiness(t, 2, false)

	t.Run("stored source at S answers yes while the rebuild is open", func(t *testing.T) {
		requireAnswer(t, read(t, false, w.reader, first), true)
	})
	t.Run("refused queued source in (S, K] answers not yet", func(t *testing.T) {
		answer := read(t, false, w.reader, queued)
		if answer.Copied {
			t.Fatalf("CopiedThrough(%d) answered yes (%+v) while copy for %d was refused and not stored (S=%d, K=%d)", queued, answer, queued, first, queued)
		}
		requireAnswer(t, answer, false)
	})
	t.Run("after rebuild stores the queued copy and closes, answers yes", func(t *testing.T) {
		testwait.Until(t, "the open rebuild to finish", func() (bool, bool) {
			done, err := owner.RebuildStep(ctx)
			if err != nil && !errors.Is(err, store.ErrUndecided) {
				t.Fatalf("setup: rebuild step: %v", err)
			}
			return done, done
		})
		if err := owner.CommitStep(ctx); err != nil {
			t.Fatalf("setup: commit closing checkpoint: %v", err)
		}
		if !w.copied(t, sid, c.Ctx, queued) {
			t.Fatalf("setup: rebuild closed without storing copy of %d", queued)
		}
		w.seedReadiness(t, 2, false)
		requireAnswer(t, read(t, false, w.reader, queued), true)
	})
}

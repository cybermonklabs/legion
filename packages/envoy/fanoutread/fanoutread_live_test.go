//go:build natslive

package fanoutread_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/fanoutread"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestCopiedThroughAnswersYesOnlyOnceEveryCopyAtOrBelowItIsStored(t *testing.T) {
	t.Run("live copies and blocked second partition", func(t *testing.T) { liveCopies(t, false) })
	barrierRows(t, false)
	t.Run("quiet stream takeover floor checkpoint", func(t *testing.T) { quietTakeoverFloor(t, false) })
}

func TestAppliedThroughAnswersYesOnlyOnceEveryCheckpointPassesIt(t *testing.T) {
	t.Run("live copies and blocked second partition", func(t *testing.T) { liveCopies(t, true) })
	barrierRows(t, true)
	t.Run("held session still applied", func(t *testing.T) { heldSession(t, true) })
	t.Run("quiet stream takeover floor checkpoint", func(t *testing.T) { quietTakeoverFloor(t, true) })
}

func TestCopiedThroughAnswersNotYetWhileASessionIsHeldAtOrBelowIt(t *testing.T) {
	heldSession(t, false)
}

func barrierRows(t *testing.T, applied bool) {
	for _, readOnce := range []bool{false, true} {
		t.Run(fmt.Sprintf("read_once=%t", readOnce), func(t *testing.T) {
			w := startWorld(t, readOnce)
			const seq = uint64(10)
			reset := func(t *testing.T) {
				w.seedReadiness(t, 2, readOnce)
				for p := range uint32(2) {
					w.checkpoint(t, p, seq+1, nil)
				}
				if readOnce {
					w.checkpoint(t, listenerwire.RouterSlot, seq+1, nil)
				}
			}
			t.Run("missing second checkpoint", func(t *testing.T) {
				w.checkpoint(t, 0, seq+1, nil)
				if readOnce {
					w.checkpoint(t, listenerwire.RouterSlot, seq+1, nil)
				}
				requireAnswer(t, read(t, applied, w.reader, seq), false)
			})
			for _, row := range []struct {
				name   string
				change func(*listenerwire.FanoutCheckpoint)
			}{
				{"checkpoint below target", func(c *listenerwire.FanoutCheckpoint) { c.SourceSeq = seq - 1 }},
				{"wrong source identity", func(c *listenerwire.FanoutCheckpoint) { c.SourceStreamID = "replaced-notifications" }},
				{"count mismatch", func(c *listenerwire.FanoutCheckpoint) { count := uint64(3); c.Partitions = &count }},
				{"missing checkpoint count", func(c *listenerwire.FanoutCheckpoint) { c.Partitions = nil }},
			} {
				t.Run(row.name, func(t *testing.T) {
					reset(t)
					w.checkpoint(t, 1, seq+1, row.change)
					requireAnswer(t, read(t, applied, w.reader, seq), false)
				})
			}
			t.Run("readiness smaller count than checkpoints", func(t *testing.T) {
				reset(t)
				w.seedReadiness(t, 1, readOnce)
				requireAnswer(t, read(t, applied, w.reader, seq), false)
			})
			t.Run("missing readiness", func(t *testing.T) {
				reset(t)
				kv, err := w.ops.JetStream(fanouttest.StateStream).KeyValue(testwait.Context(t), fanoutready.Bucket)
				if err != nil {
					t.Fatal(err)
				}
				if err := kv.Delete(testwait.Context(t), fanoutready.Key); err != nil {
					t.Fatal(err)
				}
				legacy, err := w.ops.Conn(fanouttest.StateStream).JetStream()
				if err != nil {
					t.Fatal(err)
				}
				testnats.AwaitSettledStream(t, legacy, fanouttest.StateStream)
				requireAnswer(t, read(t, applied, w.reader, seq), false)
			})
			t.Run("yes", func(t *testing.T) {
				reset(t)
				answer := read(t, applied, w.reader, seq)
				requireAnswer(t, answer, true)
				want := 2
				if readOnce {
					want++
				}
				if answer.Partitions != 2 || len(answer.Checkpoints) != want || answer.NotificationsID != w.identity {
					t.Fatalf("answer %+v, want count 2, %d checkpoints, identity %s", answer, want, w.identity)
				}
			})
			if readOnce {
				for _, row := range []struct {
					name   string
					change func(*listenerwire.FanoutCheckpoint)
				}{
					{"router below target", func(c *listenerwire.FanoutCheckpoint) { c.SourceSeq = seq - 1 }},
					{"router count mismatch", func(c *listenerwire.FanoutCheckpoint) { count := uint64(3); c.Partitions = &count }},
				} {
					t.Run(row.name, func(t *testing.T) {
						reset(t)
						w.checkpoint(t, listenerwire.RouterSlot, seq+1, row.change)
						requireAnswer(t, read(t, applied, w.reader, seq), false)
					})
				}
			}
			for _, row := range []struct {
				name string
				data []byte
			}{
				{"no partition count", []byte(`{"service":"envoy-fanout","status":"healthy"}`)},
				{"undecodable readiness", []byte("not JSON")},
				{"wrong readiness service", []byte(`{"service":"envoy-listener","partitions":2}`)},
			} {
				t.Run(row.name, func(t *testing.T) {
					reset(t)
					w.put(t, readinessSubject, row.data)
					requireAnswer(t, read(t, applied, w.reader, seq), false)
				})
			}
			t.Run("unreadable checkpoint", func(t *testing.T) {
				reset(t)
				w.put(t, checkpointPrefix+"1", []byte("not JSON"))
				requireAnswer(t, read(t, applied, w.reader, seq), false)
			})
			t.Run("refused reads", func(t *testing.T) {
				reset(t)
				for subject, conn := range w.denied {
					t.Run(subject, func(t *testing.T) {
						call := fanoutread.CopiedThrough
						if applied {
							call = fanoutread.AppliedThrough
						}
						answer, err := call(testwait.Context(t), conn, seq)
						if err == nil || !strings.Contains(err.Error(), subject) || answer.Copied {
							t.Fatalf("read without %s = %+v, %v; want an error naming the refused subject", subject, answer, err)
						}
					})
				}
			})
			t.Run("stale readiness", func(t *testing.T) {
				reset(t)
				replaceReadiness(t, w, -fanoutready.Freshness-time.Minute, func() { requireAnswer(t, read(t, applied, w.reader, seq), false) })
			})
			if !applied {
				for _, row := range []struct {
					name     string
					identity string
					held     uint64
					want     bool
				}{
					{"held at target", w.identity, seq, false},
					{"held below target", w.identity, seq - 1, false},
					{"held after target", w.identity, seq + 1, true},
					{"hold in another identity", "other-notifications", seq + 1, false},
				} {
					t.Run(row.name, func(t *testing.T) {
						reset(t)
						w.checkpoint(t, 1, seq+2, func(c *listenerwire.FanoutCheckpoint) {
							c.LowestHeldStreamID, c.LowestHeldSeq = row.identity, &row.held
						})
						requireAnswer(t, read(t, applied, w.reader, seq), row.want)
					})
				}
			}
		})
	}
}

func replaceReadiness(t *testing.T, w *world, age time.Duration, check func()) {
	t.Helper()
	js := w.ops.JetStream(fanouttest.StateStream)
	stream, err := js.Stream(testwait.Context(t), fanouttest.StateStream)
	if err != nil {
		t.Fatal(err)
	}
	config := stream.CachedInfo().Config
	config.AllowDirect = false
	if _, err = js.UpdateStream(testwait.Context(t), config); err != nil {
		t.Fatal(err)
	}
	w.rig.AwaitStreamApplied(t, nativeaccounts.StoreAccount, fanouttest.StateStream)
	conn := w.ops.Conn(fanouttest.StateStream)
	sub, err := conn.Subscribe(directPrefix+readinessSubject, func(msg *natsgo.Msg) {
		reply := natsgo.NewMsg(msg.Reply)
		reply.Header.Set(natsgo.JSStream, fanouttest.StateStream)
		reply.Header.Set(natsgo.JSSubject, readinessSubject)
		reply.Header.Set(natsgo.JSSequence, "1")
		reply.Header.Set(natsgo.JSTimeStamp, time.Now().Add(age).UTC().Format(time.RFC3339Nano))
		reply.Data = []byte(`{"service":"envoy-fanout","partitions":2}`)
		_ = msg.RespondMsg(reply)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	w.rig.AwaitAccountInterest(t, nativeaccounts.StoreAccount, directPrefix+readinessSubject)
	check()
	if err := sub.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	config.AllowDirect = true
	if _, err = js.UpdateStream(testwait.Context(t), config); err != nil {
		t.Fatal(err)
	}
	w.rig.AwaitStreamApplied(t, nativeaccounts.StoreAccount, fanouttest.StateStream)
}

func liveCopies(t *testing.T, applied bool) {
	w := startWorld(t, false)
	var sessions [2]string
	var contexts [2]*fanouttest.HeadContext
	for p := range uint32(2) {
		sessions[p] = sessionIn(t, p)
		contexts[p] = w.heads.Context(sessions[p], native.ProjectScopePerson, false, "INFRA")
		contexts[p].Register()
	}
	w.activate(t, 0, nil, true)
	p1, proxy := w.activate(t, 1, nil, false)
	mailbox, err := native.SessionMailboxSubject(sessions[1], contexts[1].Ctx)
	if err != nil {
		t.Fatal(err)
	}
	held := proxy.Withhold(mailbox, `{"test":"progress"}`)
	first := w.publish(t, sessions[0])
	last := w.publish(t, sessions[1])
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p1.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "second partition run", done); err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	testwait.Receive(t, "second partition copy withheld", held.Held())
	requireAnswer(t, read(t, applied, w.reader, last), false)
	if w.copied(t, sessions[1], contexts[1].Ctx, last) {
		t.Fatal("withheld copy is already stored")
	}
	held.Release()
	testwait.Until(t, "barrier through both copies", func() (fanoutread.Answer, bool) {
		answer := read(t, applied, w.reader, last)
		if answer.Copied {
			if !w.copied(t, sessions[0], contexts[0].Ctx, first) || !w.copied(t, sessions[1], contexts[1].Ctx, last) {
				t.Fatal("barrier answered yes before every copy was stored")
			}
		}
		return answer, answer.Copied
	})
}

func heldSession(t *testing.T, applied bool) {
	w := startWorld(t, false)
	sid := sessionIn(t, 1)
	context := w.heads.Context(sid, native.ProjectScopePerson, false, "INFRA")
	context.Register()
	w.activate(t, 0, nil, true)
	p, _ := w.activate(t, 1, nil, false)
	for p.Seen() < context.Landed() {
		if err := p.CopyStep(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.CommitStep(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	seq := w.publish(t, sid)
	p.HoldSession(sid, protocol.HoldUnavailable, context.Ctx, protocol.Position{StreamID: w.identity, Seq: seq}, time.Now())
	after := w.publish(t, "ses_progress_unregistered")
	for p.Seen() < after {
		if err := p.CopyStep(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.CommitStep(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	checkpoint := fanouttest.LeaderCheckpoint(t, w.ops, 1)
	if checkpoint.SourceSeq <= seq || checkpoint.LowestHeldSeq == nil || *checkpoint.LowestHeldSeq > seq {
		t.Fatalf("held checkpoint %+v does not cover the held source %d", checkpoint, seq)
	}
	testwait.Until(t, "partition zero to pass the held source", func() (uint64, bool) {
		c := fanouttest.LeaderCheckpoint(t, w.ops, 0)
		return c.SourceSeq, c.SourceSeq >= seq
	})
	requireAnswer(t, read(t, applied, w.reader, seq), applied)
	if w.copied(t, sid, context.Ctx, seq) {
		t.Fatal("held session already has its copy")
	}
}

func quietTakeoverFloor(t *testing.T, applied bool) {
	w := startWorld(t, false)
	for p := range uint32(2) {
		conn, _ := w.rig.ConnectFanout(t, 0)
		owner, err := store.Acquire(testwait.Context(t), conn, store.Config{
			Partition: p, Partitions: 2, Holder: fmt.Sprintf("quiet-floor-%d", p),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(owner.Release)
	}
	testwait.Until(t, "barrier on quiet floor checkpoints", func() (fanoutread.Answer, bool) {
		answer := read(t, applied, w.reader, 0)
		return answer, answer.Copied
	})
}

func TestCopiedThroughUsesOpenRebuildProgressAndIdentity(t *testing.T) {
	w := startWorld(t, false)
	const target = uint64(10)
	for _, row := range []struct {
		name     string
		after    uint64
		progress *uint64
		identity string
		want     bool
	}{
		{"no progress above the start", 5, nil, w.identity, false},
		{"progress below target", 5, new(uint64(9)), w.identity, false},
		{"progress at target", 5, new(target), w.identity, true},
		{"progress above target", 5, new(uint64(11)), w.identity, true},
		{"start at target", target, nil, w.identity, true},
		{"another rebuild identity", 5, new(target), "other-notifications", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			w.checkpoint(t, 0, target+1, nil)
			w.checkpoint(t, 1, target+1, func(c *listenerwire.FanoutCheckpoint) {
				c.OpenRebuild = &listenerwire.FanoutOpenRebuild{
					StreamID: row.identity, After: row.after, Progress: row.progress,
					RecoveryIDs: []string{}, Gaps: []listenerwire.FanoutRebuildGap{},
				}
			})
			w.seedReadiness(t, 2, false)
			requireAnswer(t, read(t, false, w.reader, target), row.want)
			requireAnswer(t, read(t, true, w.reader, target), true)
		})
	}
}

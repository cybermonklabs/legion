//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A session moved to native under one transfer moves again under a newer one, so the earlier
// transfer's activation stands on an idle head whose records have left ENVOY_NOTIFICATIONS by age:
// a landing wait proves such a head only by a sync, a write of the bucket. A new context's
// registration under the newer open transfer, which no head has activated, commits as its
// activation, and the idle head keeps its revision.
func TestAnOpenTransferActivatesBesideAnEarlierTransfersAgedHead(t *testing.T) {
	const sid = "ses_aged_activation_head"
	r := newRig(t, rigConfig{sessions: []string{sid}})
	histories := catchuptest.NewHistories()
	a := r.start("a", 0, replicaConfig{histories: histories, env: []string{catchup.LandingWaitSetting + "=2s"}})
	g := &gate{t: t, r: r, a: a, histories: histories, sid: sid, keyState: native.TransferOpen}
	earlier := id.New()
	histories.Set(sid, moved(t, earlier))
	earlierKey := g.put(g.key(native.TransferOpen, earlier, ""))
	first, answer := g.register(0, nil)
	g.activation(first, answer, earlierKey)
	idle := r.writer.Head(first.sid, first.ctx)
	resolutionState{expireThrough: r.writer.Landed(first.sid, first.ctx, idle.Revision)}.expireRecords(t, r)
	if records := r.writer.Records(first.sid, first.ctx); len(records) != 0 {
		t.Fatalf("the earlier transfer's head keeps %d records in %s, want none", len(records), bus.Stream)
	}

	newer := id.New()
	move := transition(catchup.ProfileNative, 9, moveReason(t, newer))
	histories.Set(sid, catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}, Newest: move, NewestMove: move})
	key := g.put(g.key(native.TransferOpen, newer, ""))
	second, answer := g.register(1, nil)
	g.activation(second, answer, key)
	if activated := activationsOf(r, newer, first, second); len(activated) != 1 || activated[0] != second.ctx {
		t.Fatalf("the contexts %v hold the activation of transfer %s, want the second, %s, alone", activated, newer, second.ctx)
	}
	if head := r.writer.Head(first.sid, first.ctx); head.Revision != idle.Revision {
		t.Fatalf("the registration moved the earlier transfer's head from revision %d to %d, want it untouched", idle.Revision, head.Revision)
	}
}

// The activation lists the transfer's topic keys from the bucket's subject index, then reads each.
// A listed key whose read finds no message follows no subject only where the index, read again,
// lists no subject under it, under the listing's identity and through its last sequence: the gamma
// key purged after the listing leaves the activation following alpha alone, while the same purge
// under an identity the stream took after the listing, and a stream made again empty after it,
// each answer unavailable and write nothing.
func TestATransferTopicKeyReadAsNoneIsAbsentOnlyUnderTheListingsStream(t *testing.T) {
	purge := func(ctx context.Context, _ *rig, transfers jetstream.Stream, subject string) error {
		return transfers.Purge(ctx, jetstream.WithPurgeSubject(subject))
	}
	for _, row := range []struct {
		name string
		// leave takes the gamma key out of the bucket once the activation has listed it.
		leave     func(ctx context.Context, r *rig, transfers jetstream.Stream, subject string) error
		activates bool
	}{
		{name: "the listing's stream", leave: purge, activates: true},
		{name: "another identity", leave: func(ctx context.Context, r *rig, transfers jetstream.Stream, subject string) error {
			if err := purge(ctx, r, transfers, subject); err != nil {
				return err
			}
			info, err := transfers.Info(ctx)
			if err != nil {
				return err
			}
			config := info.Config
			config.Metadata = maps.Clone(config.Metadata)
			if config.Metadata == nil {
				config.Metadata = map[string]string{}
			}
			config.Metadata[bus.StreamIDMetadataKey] = "a-transfers-stream-after-the-listing"
			_, err = r.js.UpdateStream(ctx, config)
			return err
		}},
		{name: "a stream made again", leave: func(ctx context.Context, r *rig, transfers jetstream.Stream, _ string) error {
			info, err := transfers.Info(ctx)
			if err != nil {
				return err
			}
			if err := r.js.DeleteStream(ctx, info.Config.Name); err != nil {
				return err
			}
			made, err := r.js.CreateStream(ctx, info.Config)
			if err != nil {
				return err
			}
			// Wait for a leader of the new stream, so the read again fails by the rule and not
			// for want of a leader.
			for {
				if _, err := made.Info(ctx); err == nil {
					return nil
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(50 * time.Millisecond):
				}
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			const sid = "ses_absent_transfer_topic"
			r := newRig(t, rigConfig{sessions: []string{sid}})
			a, histories, _ := startGate(r)
			g := &gate{t: t, r: r, a: a, histories: histories, sid: sid, keyState: native.TransferOpen}
			transferID := id.New()
			histories.Set(sid, moved(t, transferID))
			key := g.put(g.key(native.TransferOpen, transferID, ""))
			digest, err := native.TopicDigest(gammaTopic)
			if err != nil {
				t.Fatal(err)
			}
			subject, err := native.TransferTopicKeySubject(sid, transferID, digest)
			if err != nil {
				t.Fatal(err)
			}
			ctx := testnats.Context(t)
			transfers, err := r.js.Stream(ctx, "KV_"+native.TransfersBucket)
			if err != nil {
				t.Fatal(err)
			}
			var left atomic.Bool
			var failed atomic.Pointer[error]
			restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Stream != "KV_"+native.TransfersBucket || read.Subject != subject || left.Load() {
					return leader()
				}
				if err := row.leave(ctx, r, transfers, subject); err != nil {
					failed.Store(&err)
					return bus.SubjectMessage{}, err
				}
				left.Store(true)
				return bus.SubjectMessage{}, bus.ErrNoMessage
			})
			c, answer := g.register(0, nil)
			restore()
			if err := failed.Load(); err != nil {
				t.Fatalf("take the gamma key out after the listing: %v", *err)
			}
			if !left.Load() {
				raw, _ := json.Marshal(answer)
				t.Fatalf("the registration, answered %s, read no topic key of the transfer", raw)
			}
			if !row.activates {
				g.refused(c, answer, listenerwire.CatchupRefusalUnavailable)
				return
			}
			result := admitted(t, "the activation", answer)
			want := &listenerwire.CatchupHeadTransfer{ID: key.TransferID, Start: key.Commit.Start, FloorUnknown: key.Commit.FloorUnknown()}
			if !reflect.DeepEqual(result.Transfer, want) {
				t.Errorf("the activation answered the transfer %+v, want %+v", result.Transfer, want)
			}
			record := c.recordAt(result.Commit.Seq).record
			if topics := r.headTopics(c.sid, c.ctx, record.Follows); !slices.Equal(topics, []string{alphaTopic}) {
				t.Errorf("the activation follows %v once the gamma key left, want %v", topics, []string{alphaTopic})
			}
		})
	}
}

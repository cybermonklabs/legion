//go:build testhooks

package bus

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEveryKeyValueAndStreamReadWhoseReplyTheDropLostAnswersTheLoss(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_lost_reply"
	keyWrites := "$KV." + bucket + "."
	directGet := jsAPI("DIRECT.GET", "KV_"+bucket) + "." + keyWrites
	leaderRead := jsAPI("STREAM.MSG.GET", "KV_"+bucket)
	put := func(t *testing.T, kv KeyValue, key string) uint64 {
		t.Helper()
		revision, err := kv.Put(key, []byte("value"))
		if err != nil {
			t.Fatalf("write %s: %v", key, err)
		}
		return revision
	}
	for _, row := range []struct {
		name    string
		options []ConnectOption
		run     func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue)
	}{
		{"KeyValue.DeleteAt", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			revision := put(t, kv, "fenced")
			lostWhileCut(t, hold, client, "a fenced delete", heldNow(hold, keyWrites+"fenced"), noFlush, runHeld(func() error {
				_, err := kv.DeleteAt(testwait.Context(t), "fenced", revision)
				return err
			}))
			if _, err := kv.Get("fenced"); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("a read of the key once the connection was back = %v, want nats.ErrKeyNotFound: the lost delete landed", err)
			}
		}},
		{"KeyValue.DeleteAtRead of a key it may not read", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			key := strings.Repeat("k", maxSubjectBytes-getOverhead(bucket)+1)
			if err := kv.RefusesRead(key); !errors.Is(err, ErrRefused) {
				t.Fatalf("the handle's read of the row's key = %v, want it refused", err)
			}
			remove := func() error {
				_, err := kv.DeleteAtRead(testwait.Context(t), key)
				return err
			}
			lostWhileCut(t, hold, client, "a delete of a key the handle may not read", heldNow(hold, keyWrites+key), noFlush, runHeld(remove))
			if err := remove(); err != nil {
				t.Fatalf("the delete made again once the connection was back: %v", err)
			}
		}},
		{"KeyValue.GetRevisionFromLeader", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			revision := put(t, kv, "revision")
			read := func() error {
				_, err := kv.GetRevisionFromLeader(testwait.Context(t), "revision", revision)
				return err
			}
			lostWhileCut(t, hold, client, "a leader read of a revision", heldNow(hold, leaderRead), noFlush, runHeld(read))
			if err := read(); err != nil {
				t.Fatalf("the read made again once the connection was back: %v", err)
			}
		}},
		{"KeyValue.newestMessage, under newestMarker", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			put(t, kv, "marked")
			if err := kv.Delete("marked"); err != nil {
				t.Fatalf("delete the key: %v", err)
			}
			lostWhileCut(t, hold, client, "a marker read", heldNow(hold, directGet+"marked"), noFlush, runHeld(func() error {
				_, err := kv.newestMarker("marked")
				return err
			}))
			if revision, err := kv.newestMarker("marked"); err != nil || revision == 0 {
				t.Fatalf("the marker read made again once the connection was back = %d (%v), want the delete marker's revision", revision, err)
			}
		}},
		{"KeyValue.GetLatest", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			revision := put(t, kv, "latest")
			lostWhileCut(t, hold, client, "a read of a key and its revision", heldNow(hold, directGet+"latest"), noFlush, runHeld(func() error {
				_, err := kv.GetLatest("latest")
				return err
			}))
			if latest, err := kv.GetLatest("latest"); err != nil || latest.Revision != revision {
				t.Fatalf("the read made again once the connection was back = %+v (%v), want revision %d", latest, err, revision)
			}
		}},
		{"KeyValue.ReadLeadersState", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			put(t, kv, "led")
			lostWhileCut(t, hold, client, "a read of the leader's state", heldNow(hold, jsAPI("STREAM.INFO", "KV_"+bucket)), noFlush, runHeld(func() error {
				_, err := kv.ReadLeadersState(testwait.Context(t))
				return err
			}))
			if state, err := kv.ReadLeadersState(testwait.Context(t)); err != nil || !state.FromLeader || state.LastSeq == 0 {
				t.Fatalf("the read made again once the connection was back = %+v (%v), want the leader's state of a bucket that holds a key", state, err)
			}
		}},
		{"KeyValue.HeldEntries", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			put(t, kv, "held")
			lostWhileCut(t, hold, client, "a read of what the bucket holds", heldNow(hold, jsAPI("STREAM.INFO", "KV_"+bucket)), noFlush, runHeld(func() error {
				_, err := kv.HeldEntries(testwait.Context(t), ">")
				return err
			}))
			if held, err := kv.HeldEntries(testwait.Context(t), ">"); err != nil || len(held.Entries) != 1 {
				t.Fatalf("the read made again once the connection was back = %d entries (%v), want the one the bucket holds", len(held.Entries), err)
			}
		}},
		{"streamMessageReads.read", []ConnectOption{WithStreamMessageReads()}, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			revision := put(t, kv, "edge")
			for _, read := range []struct {
				what string
				call func() error
			}{
				{"an edge handle's read of a key", func() error { _, err := kv.Get("edge"); return err }},
				{"an edge handle's read of a revision", func() error { _, err := kv.GetRevision("edge", revision); return err }},
			} {
				lostWhileCut(t, hold, client, read.what, heldNow(hold, leaderRead), noFlush, runHeld(read.call))
				if err := read.call(); err != nil {
					t.Fatalf("%s made again once the connection was back: %v", read.what, err)
				}
			}
		}},
		{"Client.HandoverSuccessors", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, _ KeyValue) {
			read := func() error {
				_, err := client.HandoverSuccessors(testwait.Context(t), "ses_caller_loss")
				return err
			}
			lostWhileCut(t, hold, client, "a read of a session's handover successors", heldNow(hold, streamInfoSubject), noFlush, runHeld(read))
			if err := read(); err != nil {
				t.Fatalf("the read made again once the connection was back: %v", err)
			}
		}},
		{"Client.LastStoredSequence", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, _ KeyValue) {
			subject := contracts.AgentSubject(contracts.NoProject, "ses_caller_loss")
			read := func() error {
				_, err := client.LastStoredSequence(testwait.Context(t), subject)
				return err
			}
			lostWhileCut(t, hold, client, "a read of a subject's newest stored sequence", heldNow(hold, streamInfoSubject), withFlush, runHeld(read))
			if err := read(); err != nil {
				t.Fatalf("the read made again once the connection was back: %v", err)
			}
		}},
		{"KeyValue.firstDelivery's watch stop", nil, func(t *testing.T, client *Client, hold *testnats.ReplyHold, kv KeyValue) {
			revision := put(t, kv, "history")
			var history []jetstream.KeyValueEntry
			if err := answeredWhileCut(t, hold, client, "a history read", heldNow(hold, jsAPI("CONSUMER.DELETE", "KV_"+bucket)), noFlush, runHeld(func() error {
				var err error
				history, err = kv.ReadHistory(testwait.Context(t), "history")
				return err
			})); err != nil || len(history) != 1 || history[0].Revision() != revision {
				t.Fatalf("a history read whose watch's stop the drop lost answered %d revisions (%v), want the key's one, at %d", len(history), err, revision)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			t.Cleanup(hold.Restore)
			client, err := ConnectOwningStream([]string{hold.URL()}, append([]ConnectOption{WithReplicas(1)}, row.options...)...)
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			row.run(t, client, hold, lostReplyBucket(t, client))
		})
	}

	t.Run("KeyValue.watchRefused's release", func(t *testing.T) {
		t.Parallel()
		named := watchRefusalCreate("named", "$KV."+watchRefusalBucket+".allowed")
		seed, public := testnats.User(t)
		hold := testnats.StartReplyHold(t, testnats.StartNkeyDenied(t, public, named))
		t.Cleanup(hold.Restore)
		reads := make(chan error, 4)
		client, err := Connect([]string{hold.URL()}, answered(t, WithEnvironment(testnats.SeedOnly(seed)), WithSignalledRecordRead(func(found error) { reads <- found }))...)
		if err != nil {
			t.Fatalf("connect through the hold: %v", err)
		}
		t.Cleanup(client.Close)
		ctx := testwait.Context(t)
		kv, err := EnsureKeyValue(ctx, client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: watchRefusalBucket, Storage: nats.MemoryStorage})
		if err != nil {
			t.Fatalf("create the bucket: %v", err)
		}
		released := make(chan struct{})
		held := &heldWatch{KeyValue: kv.WatchHandle(), started: make(chan struct{}), released: released, release: sync.OnceFunc(func() { close(released) }), built: make(chan watchBuilt, 1)}
		t.Cleanup(held.release)
		watched := runHeld(func() error {
			watcher, err := NewKeyValue(kv.Legacy(), held, kv.Streams()).WatchKeys(ctx, "allowed")
			if err == nil {
				stopWatch(watcher)
			}
			return err
		})
		testwait.Receive(t, "the watch to reach its held construction", held.started)
		refuse(t, client, named)
		if found := testwait.Receive(t, "the watch's read of the record the refusal's signal woke", reads); found == nil {
			t.Fatal("the watch's read of the record found no refusal, so its own create answers it and no release runs")
		}
		if err := testwait.Receive(t, "the refused watch's answer", watched); !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("the watch whose shape's create the grant refused answered %v, want ErrPublishDenied", err)
		}
		stops := heldNow(hold, jsAPI("CONSUMER.DELETE", "KV_"+watchRefusalBucket))
		held.release()
		built := testwait.Receive(t, "what the watch's own create built", held.built)
		if built.err != nil {
			t.Fatalf("the watch's own create = %v, want it allowed: the grant refuses only the consumer named %q", built.err, "named")
		}
		awaitWithheld(t, "the release's stop of the watcher a refused watch built", stops, noFlush, nil)
		hold.Cut()
		if !watcherEnds(t, built.watcher) {
			t.Fatal("the watcher the refused watch built was still running at the test's deadline, with its stop's reply lost")
		}
		hold.Restore()
	})
}

func TestABucketCreateRefusedForNoServerVersionIsSentAgainOnceConnected(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_no_version_create"
	logs := captureLogs()
	var lossHeld atomic.Bool
	lossLetGo := make(chan struct{})
	letLossGo := sync.OnceFunc(func() { close(lossLetGo) })
	t.Cleanup(letLossGo)
	client, hold, gate := redialGatedClient(t, withLifeEndGate(func() {
		if lossHeld.Load() {
			<-lossLetGo
		}
	}))
	conn := client.Connection()
	lookup := armedLookup{JetStreamContext: client.JS(), arm: sync.OnceFunc(func() {
		lossHeld.Store(true)
		dropAtGate(hold, gate, conn)
	})}
	reads := clocktest.New(time.Now())
	var kv KeyValue
	step := runHeld(func() error {
		var err error
		kv, err = ensureKeyValue(withWaitClock(testwait.Context(t), reads), logs.logger, startHangGuard, client, conn, lookup, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
		return err
	})
	waitCap := reads.Now().Add(RequestTimeout)
	testwait.UntilBeforeAnswer(t, "the create refused for no server version to wait for its connection (awaitReconnect's cap armed on the read clock)", "the bucket's ensure", step, func() ([]time.Time, bool) {
		armed := reads.Armed()
		return armed, slices.ContainsFunc(armed, waitCap.Equal)
	})
	refusals := logs.recordsWithMsg(t, refusedAgainLine)
	if len(refusals) != 1 || refusals[0]["request"] != "KV_"+bucket+" create" || refusals[0]["sent"] != float64(0) {
		t.Fatalf("the ensure logged %v, want one %q line naming the create KV_%s create with no send made", refusals, refusedAgainLine, bucket)
	}
	gate.open()
	if err := testwait.Receive(t, "the bucket's ensure once the connection was back", step); err != nil {
		t.Fatalf("the ensure whose create found no server version while NATS reconnected = %v once the connection was back, want the bucket made", err)
	}
	letLossGo()
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("a write through the handle the ensure answered: %v", err)
	}
}

//go:build testhooks

package main

import (
	"context"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/nats-io/nats.go/jetstream"
)

type heldWatch struct {
	mu   sync.Mutex
	gate chan struct{}
}

func (h *heldWatch) wrap(kv bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(kv.Legacy(), heldWatchKV{KeyValue: kv.WatchHandle(), held: h}, kv.Streams())
}

func (h *heldWatch) hold(t *testing.T) {
	t.Helper()
	gate := make(chan struct{})
	h.mu.Lock()
	h.gate = gate
	h.mu.Unlock()
	t.Cleanup(func() { close(gate) })
}

func (h *heldWatch) wait() {
	h.mu.Lock()
	gate := h.gate
	h.mu.Unlock()
	if gate != nil {
		<-gate
	}
}

type heldWatchKV struct {
	jetstream.KeyValue
	held *heldWatch
}

func (kv heldWatchKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := kv.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	updates := make(chan jetstream.KeyValueEntry)
	go func() {
		defer close(updates)
		for entry := range watcher.Updates() {
			kv.held.wait()
			updates <- entry
		}
	}()
	return &heldScanWatcher{KeyWatcher: watcher, updates: updates}, nil
}

func (r *expiryRig) requireRecordBehind(t *testing.T, marked uint64) {
	t.Helper()
	record, held := r.deps.known.Get(r.sessionID)
	if !held || record.Expiry.Owes(session.ExpiryKey{StreamID: r.streamID(t), Sequence: marked}) {
		t.Fatalf("UNKNOWN: the listener's copy holds the record %t of %s and shows the message at %d as owed, want a copy that is behind", held, r.sessionID, marked)
	}
}

func (r *expiryRig) showOnConsumerMadeElsewhere(t *testing.T, marked uint64, answer func(relayedFrame) []string) {
	t.Helper()
	r.removeConsumer(t)
	r.nextListener(t).comeBack(t, expiryReturn{resume: &r.resume})
	requireSequences(t, r.attach(t, answer).receive(t, 1), marked)
	r.awaitStartJudged(t)
}

func TestAMarkIsEndedByWhatTheBucketsLeaderHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		ends func(t *testing.T, rig *expiryRig, marked uint64)
		told bool
	}{
		{"withheld at its next delivery", func(t *testing.T, rig *expiryRig, marked uint64) {
			t.Helper()
			rig.moveRole(t, "ses_expiry_next")
			rig.attach(t, answerReceived)
			rig.awaitCopied(t, marked)
			awaitAcked(t, rig.consumers, rig.sessionID, marked)
		}, false},
		{"answered on a consumer that another listener made", func(t *testing.T, rig *expiryRig, marked uint64) {
			t.Helper()
			rig.showOnConsumerMadeElsewhere(t, marked, answerDone)
			awaitAcked(t, rig.consumers, rig.sessionID, marked)
			rig.awaitWorkAfterReplies(t)
		}, false},
		{"not answered on a consumer that another listener made", func(t *testing.T, rig *expiryRig, marked uint64) {
			t.Helper()
			rig.showOnConsumerMadeElsewhere(t, marked, answerReceived)
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			watch := &heldWatch{}
			rig := expiryRigOn(t, expiryRelay(t), session.WithKnownSessionBucketWrap(watch.wrap))
			rig.join(t, expirySession)
			rig.moveRole(t, rig.sessionID)
			standIn := rig.attach(t, answerReceived)
			marked := rig.storeRoleMail(t)
			standIn.receive(t, 1)
			rig.awaitStartJudged(t)
			standIn.close()
			rig.endRelay(t)

			watch.hold(t)
			next := rig.nextListener(t)
			next.comeBack(t, expiryReturn{resume: &rig.resume})
			shown := next.attach(t, answerReceived)
			requireSequences(t, shown.receive(t, 1), marked)
			next.awaitStartJudged(t)
			shown.close()
			next.endRelay(t)
			rig.requireOwed(t, "with the message shown again by the next listener", marked)
			rig.requireRecordBehind(t, marked)

			row.ends(t, rig, marked)
			rig.endRelay(t)

			last := rig.nextListener(t)
			last.storeBeside(t)
			last.pass(t, walkedAge)
			last.ageOut(t, marked)
			if row.told {
				last.requireLoss(t, "after the marked message left the stream with no answer", expiryReturn{}, marked)
				return
			}
			last.requireNoLoss(t, "after the marked message was settled by a listener whose copy was behind", expiryReturn{})
		})
	}
}

package main

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestALeaseWhoseRecordNaturallyExpiresDuringAnOutageTakesAgainAndDelivers(t *testing.T) {
	uri := testnats.URL(t)
	firstLink := testnats.StartReplyHold(t, uri)
	secondLink := testnats.StartReplyHold(t, uri)
	t.Cleanup(firstLink.Restore)
	t.Cleanup(secondLink.Restore)
	fake := newFakeLeaseClock()
	handle, received := recordingHandler()
	first := newReceiverRig(t, firstLink.URL(), "natural-expiry", "first", handle, testReceiveTiming(), patientLeaseTiming())
	second := newReceiverRig(t, secondLink.URL(), "natural-expiry", "second", nil, testReceiveTiming(), patientLeaseTiming())
	environment := func(string) (string, bool) { return "", false }
	for _, pod := range []struct {
		rig *receiverRig
		url string
	}{{first, firstLink.URL()}, {second, secondLink.URL()}} {
		conn, err := bus.DialContext(t.Context(), "natural-expiry-lease "+pod.rig.lease.instance, []string{pod.url}, environment)
		if err != nil {
			t.Fatalf("dial the reconnecting lease connection: %v", err)
		}
		t.Cleanup(conn.Close)
		bucket, err := openListenerState(t.Context(), conn, 1, listenerStateRequestWait)
		if err != nil {
			t.Fatalf("open the lease bucket on its reconnecting connection: %v", err)
		}
		pod.rig.lease.kv = bucket
	}
	first.lease.now, second.lease.now = fake.now, fake.now
	first.lease.step()
	second.lease.step()
	if !first.lease.Holding() || second.lease.Holding() {
		t.Fatalf("control: first holding %v, second holding %v", first.lease.Holding(), second.lease.Holding())
	}
	entry, err := first.lease.bucket().Get(first.lease.key)
	if err != nil {
		t.Fatalf("read the holder's last lease: %v", err)
	}
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open the bucket administrator: %v", err)
	}
	stream := "KV_" + bus.ListenerStateBucket
	before, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the original bucket incarnation: %v", err)
	}
	firstLink.Cut()
	secondLink.Cut()
	config := before.Config
	config.MaxAge = 100 * time.Millisecond
	config.Duplicates = min(config.Duplicates, config.MaxAge)
	testnats.UpdateStream(t, js, config)
	var expired *natsgo.StreamInfo
	testwait.Eventually(t, "the existing stream to naturally age out its lease without losing sequence history", func() bool {
		info, err := js.StreamInfo(stream)
		if err != nil {
			return false
		}
		expired = info
		return info.State.Msgs == 0 && info.State.FirstSeq > entry.Revision()
	})
	if !expired.Created.Equal(before.Created) || expired.State.LastSeq < entry.Revision() {
		t.Fatalf("expiry changed the bucket incarnation or lost its sequence history: before %+v, after %+v", before, expired)
	}
	kv, err := js.KeyValue(bus.ListenerStateBucket)
	if err != nil {
		t.Fatalf("open the expired bucket without either listener connection: %v", err)
	}
	if _, err := kv.Get(first.lease.key); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the naturally expired key = %v, want key not found", err)
	}
	testnats.UpdateStream(t, js, before.Config)
	firstLink.Restore()
	testwait.Eventually(t, "only the first listener to reconnect after the expiry", func() bool {
		return first.client.ConnectedConn() != nil && first.lease.bucket().Conn().IsConnected()
	})
	fake.advance(first.lease.cfg.ttl)
	first.lease.step()
	if first.lease.Holding() {
		t.Fatal("the reconnected listener took an absent lease before waiting its TTL")
	}
	fake.advance(first.lease.cfg.ttl)
	first.lease.step()
	if status := first.lease.Status(); !status.Holding || status.How != leaseTakenAbsent || !status.Settle {
		t.Fatalf("the reconnected listener did not take the naturally absent record: %+v", status)
	}
	if second.lease.Holding() {
		t.Fatal("the disconnected listener still holds the expired lease")
	}
	first.lease.Start(context.Background(), first.receiver.receiveUp)
	first.receiver.Start(nil)
	first.awaitState(t, receiveActive, 10*time.Second)
	publishDurable(t, first.client, "after the natural lease expiry")
	if got := awaitReceived(t, received, 10*time.Second, "the reconnected listener's delivery"); got.data != "after the natural lease expiry" {
		t.Fatalf("delivered %q, want the message after natural expiry", got.data)
	}
}

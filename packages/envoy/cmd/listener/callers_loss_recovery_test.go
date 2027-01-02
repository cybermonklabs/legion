package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func heldListenerClient(t *testing.T) (*bus.Client, *testnats.ReplyHold) {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the reply hold: %v", err)
	}
	t.Cleanup(client.Close)
	return client, hold
}

func listenerAwaitWithheld(t *testing.T, what string, held *testnats.HeldReplies, answers <-chan error) {
	t.Helper()
	testwait.Until(t, "the hold to withhold the reply of "+what, func() (struct{}, bool) {
		select {
		case err := <-answers:
			t.Fatalf("%s answered %v before the hold withheld its reply", what, err)
		default:
		}
		select {
		case <-held.Withheld():
		default:
			return struct{}{}, false
		}
		return struct{}{}, true
	})
}

func listenerLossAnswered(t *testing.T, hold *testnats.ReplyHold, client *bus.Client, what, prefix string, call func() error) error {
	t.Helper()
	held := hold.Hold(prefix)
	answers := make(chan error, 1)
	go func() { answers <- call() }()
	listenerAwaitWithheld(t, what, held, answers)
	hold.Cut()
	err := testwait.Receive(t, what+" whose reply the drop lost", answers)
	connected := client.Connection().Status() == nats.CONNECTED
	hold.Restore()
	if connected {
		t.Fatalf("%s answered %v only once the client was connected again, want it answered while the client was disconnected", what, err)
	}
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return client.Connection().Status().String(), client.Connection().Status() == nats.CONNECTED
	})
	return err
}

func listenerLostWhileCut(t *testing.T, hold *testnats.ReplyHold, client *bus.Client, what, prefix string, call func() error) {
	t.Helper()
	if err := listenerLossAnswered(t, hold, client, what, prefix, call); !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("%s whose reply the drop lost answered %v, want bus.ErrRequestLostWithConnection", what, err)
	}
}

func TestEveryDPoPCallLostWithItsConnectionAnswersTheLoss(t *testing.T) {
	t.Parallel()

	t.Run("spentProofs.CheckAndSetDPoPProofUsed", func(t *testing.T) {
		t.Parallel()
		client, hold := heldListenerClient(t)
		kv, err := bus.EnsureKeyValue(testwait.Context(t), client.Connection(), client.JS(), &nats.KeyValueConfig{
			Bucket:  bus.DPoPProofBucket,
			Storage: nats.MemoryStorage,
		})
		if err != nil {
			t.Fatalf("open the DPoP proof bucket: %v", err)
		}
		store := newSpentProofs(kv)
		var spend proofSpend
		var used bool
		listenerLostWhileCut(t, hold, client, "spentProofs.CheckAndSetDPoPProofUsed", "$KV."+bus.DPoPProofBucket+".", func() error {
			var err error
			used, err = store.CheckAndSetDPoPProofUsed(withProofSpend(testwait.Context(t), &spend), "jti-loss-1", "", "", "", "https://envoy.example/v1/sessions", time.Time{})
			return err
		})
		if used || spend.key != "" {
			t.Fatalf("after a lost create: used=%v spend=%+v, want used=false and empty spend", used, spend)
		}
		if replay, err := store.CheckAndSetDPoPProofUsed(testwait.Context(t), "jti-loss-1", "", "", "", "https://envoy.example/v1/sessions", time.Time{}); err != nil || !replay {
			t.Fatalf("presenting the same proof after reconnect = (%v, %v), want (true, nil)", replay, err)
		}
		if freshUsed, err := store.CheckAndSetDPoPProofUsed(withProofSpend(testwait.Context(t), &spend), "jti-loss-2", "", "", "", "https://envoy.example/v1/sessions", time.Time{}); err != nil || freshUsed || spend.key == "" {
			t.Fatalf("presenting a fresh proof after reconnect = (%v, %v) spend=%+v, want (false, nil) with spend recorded", freshUsed, err, spend)
		}
	})

	t.Run("proofSpend.release under proofReleasingWriter", func(t *testing.T) {
		t.Parallel()
		client, hold := heldListenerClient(t)
		kv, err := bus.EnsureKeyValue(testwait.Context(t), client.Connection(), client.JS(), &nats.KeyValueConfig{
			Bucket:  bus.DPoPProofBucket,
			Storage: nats.MemoryStorage,
		})
		if err != nil {
			t.Fatalf("open the DPoP proof bucket: %v", err)
		}
		store := newSpentProofs(kv)
		var spend proofSpend
		if used, err := store.CheckAndSetDPoPProofUsed(withProofSpend(testwait.Context(t), &spend), "jti-release-1", "", "", "", "https://envoy.example/v1/sessions", time.Time{}); err != nil || used || spend.key == "" {
			t.Fatalf("record the proof before release: used=%v err=%v spend=%+v", used, err, spend)
		}
		logs := &logtest.Buffer{}
		logger := logging.NewWithWriter("test", logs)
		rec := httptest.NewRecorder()
		writer := &proofReleasingWriter{
			ResponseWriter: rec,
			r:              httptest.NewRequest(http.MethodGet, "/v1/sessions", nil),
			spend:          &spend,
			logger:         logger,
		}
		if err := listenerLossAnswered(t, hold, client, "proofSpend.release", "$KV."+bus.DPoPProofBucket+"."+spend.key, func() error {
			writer.WriteHeader(http.StatusServiceUnavailable)
			return nil
		}); err != nil {
			t.Fatalf("proofReleasingWriter.WriteHeader: %v", err)
		}
		if rec.Code != http.StatusServiceUnavailable || spend.key != "" {
			t.Fatalf("after lost release: code=%d spend=%+v, want 503 and cleared spend", rec.Code, spend)
		}
		if lines := logs.Lines("listener: a 503 could not give its request's DPoP proof back"); !strings.Contains(lines, `"level":"WARN"`) ||
			!strings.Contains(lines, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("proofReleasingWriter logged %q, want a WARN naming %q", logs.String(), bus.ErrRequestLostWithConnection)
		}
		var fresh proofSpend
		if used, err := store.CheckAndSetDPoPProofUsed(withProofSpend(testwait.Context(t), &fresh), "jti-release-2", "", "", "", "https://envoy.example/v1/sessions", time.Time{}); err != nil || used || fresh.key == "" {
			t.Fatalf("record the control proof: used=%v err=%v spend=%+v", used, err, fresh)
		}
		if err := fresh.release(testwait.Context(t)); err != nil {
			t.Fatalf("release the control proof once reconnected: %v", err)
		}
		if used, err := store.CheckAndSetDPoPProofUsed(testwait.Context(t), "jti-release-2", "", "", "", "https://envoy.example/v1/sessions", time.Time{}); err != nil || used {
			t.Fatalf("re-presenting the released control proof = (%v, %v), want (false, nil)", used, err)
		}
	})
}

func TestACopiedBucketReadLostWithItsConnectionIsReadAgainAtTheNextTick(t *testing.T) {
	t.Parallel()
	const bucket = "listener_bucket_read_loss"
	uri := testnats.URL(t)
	direct := testnats.Connect(t, uri)
	t.Cleanup(direct.Close)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	missing := &missingBuckets{}
	logs := &logtest.Buffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	checkCopiedBuckets(context.Background(), logger, js, []string{bucket}, missing)
	if got := missing.list(); !slices.Equal(got, []string{bucket}) {
		t.Fatalf("a read before the bucket exists left missing = %v, want [%s]", got, bucket)
	}
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	hold := testnats.StartReplyHold(t, uri)
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)

	held := hold.Hold("$JS.API.STREAM.INFO.KV_" + bucket)
	ticked := make(chan bucketReads, 1)
	go func() {
		ticked <- checkCopiedBuckets(context.Background(), logger, client.JS(), []string{bucket}, missing)
	}()
	testwait.Receive(t, "the hold to withhold the bucket read's reply", held.Withheld())
	hold.Cut()
	reads := testwait.Receive(t, "the tick whose bucket read the drop lost", ticked)
	if client.Connection().Status() == nats.CONNECTED {
		t.Fatalf("the tick answered %+v only once the client was connected again, want it answered while the client was disconnected", reads)
	}
	if err := reads.unread[bucket]; !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the tick whose read the drop lost left the bucket unread with %v, want bus.ErrRequestLostWithConnection", err)
	}
	if got := missing.list(); !slices.Equal(got, []string{bucket}) {
		t.Fatalf("after the lost read missing = %v, want [%s] as the last read found it", got, bucket)
	}
	if lines := logs.Lines("listener could not read whether its KV buckets exist"); !strings.Contains(lines, `"level":"WARN"`) ||
		!strings.Contains(lines, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the tick whose read the drop lost logged %q, want a WARN naming %q", logs.String(), bus.ErrRequestLostWithConnection)
	}
	hold.Restore()
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return client.Connection().Status().String(), client.Connection().Status() == nats.CONNECTED
	})
	if reads := checkCopiedBuckets(context.Background(), logger, client.JS(), []string{bucket}, missing); !slices.Equal(reads.present, []string{bucket}) || len(missing.list()) != 0 {
		t.Fatalf("the next tick once the connection was back read %+v and left missing = %v, want the bucket present and none missing", reads, missing.list())
	}
}

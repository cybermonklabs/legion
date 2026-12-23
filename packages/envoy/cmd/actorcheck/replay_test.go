package main

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

func replayTestHub(t *testing.T, ttl time.Duration) string {
	t.Helper()
	_, uri := testnats.Start(t)
	js, err := jetstream.New(testnats.Connect(t, uri))
	if err != nil {
		t.Fatal(err)
	}
	_, err = js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{
		Bucket: topology.ActorcheckReplayBucket, TTL: ttl, Storage: jetstream.FileStorage,
	})
	if err != nil {
		t.Fatal(err)
	}
	return uri
}

func TestJetStreamReplaySurvivesVerifierReconnect(t *testing.T) {
	conf := &replayConfig{NATSURL: replayTestHub(t, 4*time.Minute)}
	for _, tc := range []struct {
		thumbprint string
		wantUsed   bool
	}{
		{"key", false},
		{"key", true},
		{"other-key", false},
		{"other-key", true},
	} {
		store, closeStore, err := openReplay(t.Context(), conf)
		if err != nil {
			t.Fatal(err)
		}
		used, err := store.CheckAndSetDPoPProofUsed(t.Context(), "fixture-proof", tc.thumbprint, "", "POST", localTarget, time.Now().Add(time.Minute))
		closeStore()
		if err != nil || used != tc.wantUsed {
			t.Fatalf("replay check = (%t, %v), want (%t, nil)", used, err, tc.wantUsed)
		}
	}
}

func TestReplayRefusesAStreamThatExpiresLiveProofs(t *testing.T) {
	uri := replayTestHub(t, time.Second)
	_, closeStore, err := openReplay(t.Context(), &replayConfig{NATSURL: uri})
	if err == nil {
		closeStore()
		t.Fatal("opened a replay bucket that expires proofs while they can still be accepted")
	}
}

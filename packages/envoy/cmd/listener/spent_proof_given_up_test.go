package main

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASpentProofCreateItsRequestGaveUpOnWritesNothingLater(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	kv, err := ensureSpentProofBucket(t.Context(), client.Conn, js, 1)
	if err != nil {
		t.Fatalf("open the spent-proof bucket: %v", err)
	}
	gate := &proofCreateGate{entered: make(chan struct{}), release: make(chan struct{}), returned: make(chan error, 1)}
	held := newSpentProofs(bus.NewKeyValue(gatedProofLegacy{KeyValue: kv.Legacy(), gate: gate}, gatedProofJS{KeyValue: kv.WatchHandle(), gate: gate}, kv.Streams()))
	const jti, htu = "jti-given-up-create", listenerBrokerOrigin + "/v1/sessions"
	ctx, giveUp := context.WithCancel(t.Context())
	defer giveUp()
	checked := make(chan error, 1)
	go func() {
		_, err := held.CheckAndSetDPoPProofUsed(ctx, jti, "", "", http.MethodGet, htu, time.Time{})
		checked <- err
	}()
	testwait.Receive(t, "the create's first send, held at the gate", (<-chan struct{})(gate.entered))
	giveUp()
	if err := testwait.Receive(t, "the given-up check's answer", (<-chan error)(checked)); err == nil {
		t.Fatal("the check whose request gave up during its create answered that it recorded the proof")
	}
	close(gate.release)
	sent := testwait.Receive(t, "the held send's answer once it went on", (<-chan error)(gate.returned))
	again, err := newSpentProofs(kv).CheckAndSetDPoPProofUsed(t.Context(), jti, "", "", http.MethodGet, htu, time.Time{})
	if err != nil || again {
		t.Fatalf("the proof whose create its request gave up on reads (spent %v, %v) once that create's held send went on (it answered %v); want unspent: the create landed after its request answered, so the retry of that proof is refused as a replay", again, err, sent)
	}
}

type proofCreateGate struct {
	once     sync.Once
	entered  chan struct{}
	release  chan struct{}
	returned chan error
}

func (g *proofCreateGate) hold(send func() (uint64, error)) (uint64, error) {
	first := false
	g.once.Do(func() { first = true })
	if !first {
		return send()
	}
	close(g.entered)
	<-g.release
	revision, err := send()
	g.returned <- err
	return revision, err
}

type gatedProofLegacy struct {
	nats.KeyValue
	gate *proofCreateGate
}

func (k gatedProofLegacy) Create(key string, value []byte) (uint64, error) {
	return k.gate.hold(func() (uint64, error) { return k.KeyValue.Create(key, value) })
}

type gatedProofJS struct {
	jetstream.KeyValue
	gate *proofCreateGate
}

func (k gatedProofJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return k.gate.hold(func() (uint64, error) { return k.KeyValue.Create(ctx, key, value, opts...) })
}

func (k gatedProofJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return k.gate.hold(func() (uint64, error) { return k.KeyValue.Update(ctx, key, value, revision) })
}

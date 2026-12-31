package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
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

func TestASpentProofCreateTheBucketDoesNotAnswerIsAnswered503AtTheRouteBudget(t *testing.T) {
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
	release := sync.OnceFunc(func() { close(gate.release) })
	t.Cleanup(release)
	fake := clocktest.New(time.Now())
	held := newSpentProofs(bus.NewKeyValue(gatedProofLegacy{KeyValue: kv.Legacy(), gate: gate}, gatedProofJS{KeyValue: kv.WatchHandle(), gate: gate}, kv.Streams()))
	held.clock = fake
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const token = "access-token-whose-proof-create-is-not-answered"
	broker.Says(token, sessionAnswer("ses_unanswered_create", "ada@example.com", caller.JKT()))
	tokens := listenerBrokerTokensOver(t, broker.Server.URL, held)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	recorder := httptest.NewRecorder()
	var logged logtest.Buffer
	request := brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", token, `{}`)
	bound := fake.Now().Add(spentProofCreateBound())
	served := make(chan struct{})
	go func() {
		defer close(served)
		apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", &logged)}, next).ServeHTTP(recorder, request)
	}()
	testwait.Receive(t, "the proof's create, held at the gate", (<-chan struct{})(gate.entered))
	fake.AwaitArmedAt(t, "the bound of the proof's create", bound)
	fake.Set(bound.Add(-time.Nanosecond))
	select {
	case <-served:
		t.Fatalf("the presentation was answered %d before the bound of its proof's create; body = %s", recorder.Code, recorder.Body.String())
	default:
	}
	fake.Set(bound)
	testwait.Receive(t, "the presentation's answer once the bound of its proof's create passed", (<-chan struct{})(served))
	release()
	testwait.Receive(t, "the held create's answer once it went on", (<-chan error)(gate.returned))
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
		!strings.Contains(recorder.Body.String(), "this access token could not be checked; try again in a minute") {
		t.Fatalf("status = %d, Retry-After %q, body = %s; want 503, Retry-After 1, the check that could not run",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	assertBrokerRejectionLog(t, logged.String(), brokerTokenCheckFailed, token, request.Header.Get("DPoP"))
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

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A spent-proof create its request gave up on writes nothing after the request has answered, so
// the proof presented again is not refused as a replay. A create sent through the handle given no
// context goes on after its request gave up: with the bucket's stream moved off its keys the check
// gives up, and once the stream takes its keys again the create the request left running lands,
// and the same proof reads as spent. A 503 is what such a check answers (refuseBrokerToken's
// check_failed), and the client and the balancer in front of an edge both send the request again
// with the same proof.
//
// Here no clock decides: the create's first send is held at a gate once it has started, the
// request's context ends while it is held, the check answers, and only then does the send go on.
// Sent under the request's context (bus.KeyValue.CreateWithin) it sends nothing, so the
// proof presented again is unspent.
func TestASpentProofCreateItsRequestGaveUpOnWritesNothingLater(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	// setupPublishTestClient's server is provisioned at one copy, so the bucket opened here is the
	// one-copy spent-proof bucket the provisioning step makes; the listener makes none.
	kv, err := openSpentProofBucket(t.Context(), client.Conn, js)
	if err != nil {
		t.Fatalf("open the spent-proof bucket: %v", err)
	}
	gate := &proofCreateGate{entered: make(chan struct{}), release: make(chan struct{}), returned: make(chan error, 1)}
	held := spentProofs{kv: bus.NewKeyValue(gatedProofLegacy{KeyValue: kv.Legacy(), gate: gate}, gatedProofJS{KeyValue: kv.WatchHandle(), gate: gate}, kv.Streams())}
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
	again, err := spentProofs{kv: kv}.CheckAndSetDPoPProofUsed(t.Context(), jti, "", "", http.MethodGet, htu, time.Time{})
	if err != nil || again {
		t.Fatalf("the proof whose create its request gave up on reads (spent %v, %v) once that create's held send went on (it answered %v); want unspent: the create landed after its request answered, so the retry of that proof is refused as a replay", again, err, sent)
	}
}

// A presentation whose spent-proof create the bucket does not answer is answered at the route
// budget (spentProofCreateBound, 3.5 s in production), below the 5 s the client gives each attempt,
// with the 503 a check that could not run gets: Retry-After: 1, "this access token could not be
// checked; try again in a minute", logged under check_failed. The client then sends the request
// again with a fresh proof, which is judged afresh. The create is held at a gate once its send has
// started, the bound is timed on a fake clock the row moves, and the gate opens only after the
// answer, so no span decides the row.
//
// The control is CheckAndSetDPoPProofUsed with no bound of its own: nothing is armed on the fake
// for the bound, and the row fails at its wait for that timer.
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
	held := spentProofs{kv: bus.NewKeyValue(gatedProofLegacy{KeyValue: kv.Legacy(), gate: gate}, gatedProofJS{KeyValue: kv.WatchHandle(), gate: gate}, kv.Streams()), clock: fake}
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

// proofCreateGate holds the first create a spent-proof bucket handle sends, through its legacy
// handle or its jetstream handle alike: it closes entered, waits for release, sends, and puts the
// send's answer on returned.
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

// gatedProofLegacy is a spent-proof bucket's legacy handle whose first create is held at gate.
type gatedProofLegacy struct {
	nats.KeyValue
	gate *proofCreateGate
}

func (k gatedProofLegacy) Create(key string, value []byte) (uint64, error) {
	return k.gate.hold(func() (uint64, error) { return k.KeyValue.Create(key, value) })
}

// gatedProofJS is gatedProofLegacy's jetstream twin: the create a write under its caller's context
// sends (bus.KeyValue.CreateWithin) is held at the same gate, a Create and the Update a
// stream-message-reads handle sends in its place alike.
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

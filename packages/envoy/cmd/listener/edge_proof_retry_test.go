package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// switchableSpentProofs is a spent-proof store that answers nothing and records nothing while it
// is down, as one that did not reach the bus leaves it, and the in-memory store otherwise.
type switchableSpentProofs struct {
	down atomic.Bool
	spentProofsInMemory
}

func (s *switchableSpentProofs) CheckAndSetDPoPProofUsed(ctx context.Context, jti, jkt, nonce, htm, htu string, exp time.Time) (bool, error) {
	if s.down.Load() {
		return false, errors.New("nats: timeout")
	}
	return s.spentProofsInMemory.CheckAndSetDPoPProofUsed(ctx, jti, jkt, nonce, htm, htu, exp)
}

// The retry reuses its proof, so a 503 from the startup gate, broker or proof store must not
// spend it before the request reaches the route.
func TestBrokerRetryOfAProofAfterAPreAuth503IsServed(t *testing.T) {
	t.Parallel()
	logger := logging.NewWithWriter("test-machine", io.Discard)
	caller := ciphertokentest.NewCaller(t)
	broker := edgeLBBroker(t, caller)
	proxied := func(tokens *brokerTokens, gate *startingGate) http.Handler {
		return v1API(listenerAPIAuth{
			brokers: tokens, trustedProxies: []netip.Prefix{trustedProxyRange}, logger: logger,
		}, gate)
	}
	served := http.NewServeMux()
	served.Handle("/v1/", noContent)
	retry := func(t *testing.T, handler http.Handler, p edgeLBPresentation, first int, between func()) {
		t.Helper()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, p.through("10.129.0.7:40001", forwardedFor("203.0.113.9")))
		if recorder.Code != first {
			t.Fatalf("the first presentation: status %d body %s, want %d", recorder.Code, recorder.Body.String(), first)
		}
		between()
		recorder = httptest.NewRecorder()
		handler.ServeHTTP(recorder, p.through("10.129.0.8:40002", forwardedFor("203.0.113.9")))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("the balancer's retry of the same proof: status %d body %s, want 204", recorder.Code, recorder.Body.String())
		}
	}

	for _, path := range []string{"/v1/registry/ses_collaborator", "/v1/sessions"} {
		t.Run("the closed gate, GET "+path, func(t *testing.T) {
			gate := newStartingGate("v1", logger)
			handler := proxied(edgeLBTokens(t, broker.Server.URL, &spentProofsInMemory{}), gate)
			retry(t, handler, presentEdgeLB(t, caller, http.MethodGet, path, edgeLBToken, ""), http.StatusServiceUnavailable, func() { gate.open(served) })
		})
	}

	t.Run("the broker that did not answer", func(t *testing.T) {
		upstream, err := url.Parse(broker.Server.URL)
		if err != nil {
			t.Fatal(err)
		}
		var down atomic.Bool
		down.Store(true)
		proxy := httputil.NewSingleHostReverseProxy(upstream)
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if down.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			proxy.ServeHTTP(w, r)
		}))
		t.Cleanup(front.Close)
		gate := newStartingGate("v1", logger)
		gate.open(served)
		handler := proxied(edgeLBTokens(t, front.URL, &spentProofsInMemory{}), gate)
		retry(t, handler, presentEdgeLB(t, caller, http.MethodGet, "/v1/sessions", edgeLBToken, ""), http.StatusServiceUnavailable, func() { down.Store(false) })
	})

	t.Run("the spent-proof store that did not answer", func(t *testing.T) {
		store := &switchableSpentProofs{}
		store.down.Store(true)
		gate := newStartingGate("v1", logger)
		gate.open(served)
		handler := proxied(edgeLBTokens(t, broker.Server.URL, store), gate)
		retry(t, handler, presentEdgeLB(t, caller, http.MethodGet, "/v1/sessions", edgeLBToken, ""), http.StatusServiceUnavailable, func() { store.down.Store(false) })
	})
}

type brokerRetryRig struct {
	handler http.Handler
	caller  *ciphertokentest.Caller
}

// faultOnce is a route that answers its first request with fault and every later one 204.
func faultOnce(fault func(http.ResponseWriter)) http.Handler {
	var once sync.Once
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		faulted := false
		once.Do(func() { faulted = true })
		if faulted {
			fault(w)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func newBrokerRetryRig(t *testing.T, routes *http.ServeMux, trusted ...netip.Prefix) *brokerRetryRig {
	t.Helper()
	client := setupPublishTestClient(t)
	caller := ciphertokentest.NewCaller(t)
	broker := edgeLBBroker(t, caller)
	accountFile := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the listener's own account token: %v", err)
	}
	tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: broker.Server.URL, AccountTokenFile: accountFile, Origin: listenerBrokerOrigin})
	if err := tokens.open(t.Context(), client.Conn, 1, withProofsGivenBack(len(trusted) > 0)); err != nil {
		t.Fatalf("open the spent-proof bucket: %v", err)
	}
	logger := logging.NewWithWriter("test-machine", io.Discard)
	gate := newStartingGate("v1", logger)
	gate.open(routes)
	auth := listenerAPIAuth{brokers: tokens, trustedProxies: trusted, logger: logger}
	return &brokerRetryRig{handler: v1API(auth, gate), caller: caller}
}

func retryFaultRoutes() *http.ServeMux {
	busFault := func(w http.ResponseWriter) { writeBusUnavailable(w, errors.New("nats: timeout")) }
	routes := http.NewServeMux()
	routes.Handle("GET /v1/sessions", faultOnce(writeListRefilling))
	routes.Handle("DELETE /v1/sessions/{session}", faultOnce(busFault))
	routes.Handle("POST /v1/messages/send", faultOnce(busFault))
	routes.Handle("GET /v1/registry/{session}", noContent)
	routes.Handle("GET /v1/interests/{session}", faultOnce(func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) }))
	return routes
}

func (r *brokerRetryRig) send(p edgeLBPresentation, peer string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, p.through(peer, forwardedFor("203.0.113.9")))
	return recorder
}

// The trusted proxy retries body-less requests after a 503 without issuing a new proof.
func TestTrustedProxyRetriesABodylessRequestAfterAPostAuth503(t *testing.T) {
	t.Parallel()
	rig := newBrokerRetryRig(t, retryFaultRoutes(), trustedProxyRange)
	for _, tc := range []struct {
		name, method, path, body string
		first                    int
		retried                  int
	}{
		{name: "the refilling list", method: http.MethodGet, path: "/v1/sessions", first: http.StatusServiceUnavailable, retried: http.StatusNoContent},
		{name: "a DELETE the bus did not answer", method: http.MethodDelete, path: "/v1/sessions/ses_collaborator", first: http.StatusServiceUnavailable, retried: http.StatusNoContent},
		{name: "a send the bus did not answer", method: http.MethodPost, path: "/v1/messages/send", body: `{"target_session":"ses_other","message":"hello"}`, first: http.StatusServiceUnavailable, retried: http.StatusUnauthorized},
		{name: "a served read", method: http.MethodGet, path: "/v1/registry/ses_collaborator", first: http.StatusNoContent, retried: http.StatusUnauthorized},
		{name: "a route's 500", method: http.MethodGet, path: "/v1/interests/ses_collaborator", first: http.StatusInternalServerError, retried: http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := presentEdgeLB(t, rig.caller, tc.method, tc.path, edgeLBToken, tc.body)
			if got := rig.send(p, "10.129.0.7:40001"); got.Code != tc.first {
				t.Fatalf("the first presentation: status %d body %s, want %d", got.Code, got.Body.String(), tc.first)
			}
			if got := rig.send(p, "10.129.0.8:40002"); got.Code != tc.retried {
				t.Fatalf("the balancer's retry of the same proof: status %d body %s, want %d", got.Code, got.Body.String(), tc.retried)
			}
			if got := rig.send(p, "10.129.0.9:40003"); got.Code != http.StatusUnauthorized {
				t.Fatalf("the same proof once more: status %d body %s, want 401", got.Code, got.Body.String())
			}
		})
	}
}

// The same 503 leaves a direct or untrusted peer's proof spent.
func TestOnlyATrustedProxyGivesAProofBackOnA503(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		what    string
		trusted []netip.Prefix
		peer    string
		retried int
	}{
		{"a listener reached directly", nil, "35.191.7.7", http.StatusUnauthorized},
		{"a listener behind a trusted proxy", []netip.Prefix{trustedProxyRange}, "10.129.0.7", http.StatusNoContent},
		{"a peer outside the trusted ranges of a listener behind a proxy", []netip.Prefix{trustedProxyRange}, "192.0.2.10", http.StatusUnauthorized},
	} {
		t.Run(row.what, func(t *testing.T) {
			rig := newBrokerRetryRig(t, retryFaultRoutes(), row.trusted...)
			p := presentEdgeLB(t, rig.caller, http.MethodGet, "/v1/sessions", edgeLBToken, "")
			if got := rig.send(p, row.peer+":40001"); got.Code != http.StatusServiceUnavailable {
				t.Fatalf("the first presentation: status %d body %s, want 503", got.Code, got.Body.String())
			}
			if got := rig.send(p, row.peer+":40002"); got.Code != row.retried {
				t.Fatalf("the same proof again: status %d body %s, want %d", got.Code, got.Body.String(), row.retried)
			}
			if got := rig.send(p, row.peer+":40003"); got.Code != http.StatusUnauthorized {
				t.Fatalf("the same proof once more: status %d body %s, want 401", got.Code, got.Body.String())
			}
		})
	}
}

// The hub runs its spent-proof bucket with several copies (ENVOY_NATS_REPLICAS), and a copy that
// has not applied a release yet still holds the record the release deleted. Here the bucket's
// ordinary reads, the direct gets any copy answers, are held to the record from before the release
// (staleCopyLegacy, staleCopyJS), while the stream's leader holds the release's marker. A listener
// that gives proofs back reads its spent-proof bucket from the leader (spentProofHandle), so the
// balancer's retry of the released proof is admitted, and the proof presented once more after it
// is still refused, by the leader's answer of the record the retry wrote. Control: the handle of a
// listener that gives no proof back reads the stale copy and refuses the retry as a replay.
func TestARetryAfterAReleaseIsJudgedByTheLeaderNotAStaleCopy(t *testing.T) {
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
	const jti, htu = "jti-retry-over-a-stale-copy", listenerBrokerOrigin + "/v1/sessions"
	first := &proofSpend{}
	if spent, err := (spentProofs{kv: kv}).CheckAndSetDPoPProofUsed(withProofSpend(t.Context(), first), jti, "", "", http.MethodGet, htu, time.Time{}); err != nil || spent {
		t.Fatalf("the first presentation: spent %v, error %v; want it recorded", spent, err)
	}
	legacyRecord, err := kv.Legacy().Get(first.key)
	if err != nil {
		t.Fatalf("read the first presentation's record: %v", err)
	}
	record, err := kv.WatchHandle().Get(t.Context(), first.key)
	if err != nil {
		t.Fatalf("read the first presentation's record: %v", err)
	}
	if err := first.release(t.Context()); err != nil {
		t.Fatalf("give the proof back: %v", err)
	}
	stale := bus.NewKeyValue(staleCopyLegacy{KeyValue: kv.Legacy(), record: legacyRecord}, staleCopyJS{KeyValue: kv.WatchHandle(), record: record}, kv.Streams())
	present := func(givesBack bool) bool {
		t.Helper()
		handle, err := spentProofHandle(stale, givesBack)
		if err != nil {
			t.Fatalf("the spent-proof handle: %v", err)
		}
		spent, err := spentProofs{kv: handle}.CheckAndSetDPoPProofUsed(withProofSpend(t.Context(), &proofSpend{}), jti, "", "", http.MethodGet, htu, time.Time{})
		if err != nil {
			t.Fatalf("present the proof again: %v", err)
		}
		return spent
	}
	if !present(false) {
		t.Fatal("the control: a create that reads the stale copy admitted the retry, so the copy here is not stale")
	}
	if present(true) {
		t.Fatal("the balancer's retry of a released proof was refused as a replay on a listener that gives proofs back: its create read a copy that had not applied the release")
	}
	if !present(true) {
		t.Fatal("the proof presented once more after its retry was served reads unspent")
	}
}

// staleCopyLegacy is a spent-proof bucket's legacy handle whose reads answer record, the key's value
// before a release, as a copy of a replicated bucket that has not applied the release answers a
// direct get. Its writes go to the bucket.
type staleCopyLegacy struct {
	nats.KeyValue
	record nats.KeyValueEntry
}

func (k staleCopyLegacy) Get(string) (nats.KeyValueEntry, error) { return k.record, nil }

// staleCopyJS is staleCopyLegacy's jetstream twin, whose writes go to the bucket too.
type staleCopyJS struct {
	jetstream.KeyValue
	record jetstream.KeyValueEntry
}

func (k staleCopyJS) Get(context.Context, string) (jetstream.KeyValueEntry, error) {
	return k.record, nil
}

// Create is nats.go's Create (kvs.Create, jetstream/kv.go at v1.55.0) over this copy: a write at
// revision 0, and when the stream refuses it, a read of the key, which this copy answers with the
// live record, so the refusal stands as a write over a live key.
func (k staleCopyJS) Create(ctx context.Context, key string, value []byte, _ ...jetstream.KVCreateOpt) (uint64, error) {
	revision, err := k.Update(ctx, key, value, 0)
	if err == nil {
		return revision, nil
	}
	if entry, readErr := k.Get(ctx, key); errors.Is(readErr, jetstream.ErrKeyDeleted) {
		return k.Update(ctx, key, value, entry.Revision())
	}
	var apiErr *jetstream.APIError
	if errors.As(err, &apiErr) && (apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
		return 0, fmt.Errorf("%w: %w", err, jetstream.ErrKeyExists)
	}
	return 0, err
}

// Both server codes mean another request spent the proof, not that the proof store is unavailable.
func TestSpentProofsReadALostCreateAfterAReleaseAsSpent(t *testing.T) {
	t.Parallel()
	for _, code := range []nats.ErrorCode{nats.JSErrCodeStreamWrongLastSequence, nats.JSErrCodeStreamWrongLastSequenceConstant} {
		if err := fmt.Errorf("record the proof: %w", &nats.APIError{Code: http.StatusBadRequest, ErrorCode: code}); !bus.IsCASConflict(err) {
			t.Errorf("a create refused with error code %d reads as no replay", code)
		}
		store := spentProofs{kv: bus.NewKeyValue(lostCreate{code: code}, lostCreateJS{code: code}, nil)}
		if spent, err := store.CheckAndSetDPoPProofUsed(t.Context(), "jti-lost-create", "", "", http.MethodGet, listenerBrokerOrigin+"/v1/sessions", time.Time{}); err != nil || !spent {
			t.Errorf("a create that lost over a released proof's marker (error code %d) = spent %v, error %v; want spent, no error", code, spent, err)
		}
	}
	for _, err := range []error{errors.New("nats: timeout"), &nats.APIError{Code: http.StatusServiceUnavailable, ErrorCode: nats.JSErrCodeInsufficientResourcesErr}} {
		if bus.IsCASConflict(err) {
			t.Errorf("%v reads as a replay, want a store that did not answer", err)
		}
	}
}

// lostCreate is a spent-proof bucket whose every create is refused with code, as the second write
// of the edge's create is when another presentation wrote over the same delete marker first.
type lostCreate struct {
	nats.KeyValue
	code nats.ErrorCode
}

func (lostCreate) Bucket() string { return bus.DPoPProofBucket }

func (k lostCreate) Create(string, []byte) (uint64, error) {
	return 0, &nats.APIError{Code: http.StatusBadRequest, ErrorCode: k.code, Description: "wrong last sequence"}
}

// lostCreateJS is lostCreate's jetstream twin: every create is refused with code, as the jetstream
// handle reports the second write's refusal.
type lostCreateJS struct {
	jetstream.KeyValue
	code nats.ErrorCode
}

func (k lostCreateJS) Create(context.Context, string, []byte, ...jetstream.KVCreateOpt) (uint64, error) {
	return 0, &jetstream.APIError{Code: http.StatusBadRequest, ErrorCode: jetstream.ErrorCode(k.code), Description: "wrong last sequence"}
}

// The release checks the revision so it cannot erase a later record of the same proof.
func TestBrokerProofReleaseDeletesOnlyTheRecordItsRequestWrote(t *testing.T) {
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
	kv, err = spentProofHandle(kv, true)
	if err != nil {
		t.Fatalf("open the leader-read handle: %v", err)
	}
	store := spentProofs{kv: kv}
	const jti, htu = "jti-release-own-record", listenerBrokerOrigin + "/v1/sessions"
	present := func(ctx context.Context) bool {
		t.Helper()
		spent, err := store.CheckAndSetDPoPProofUsed(ctx, jti, "", "", http.MethodGet, htu, time.Time{})
		if err != nil {
			t.Fatalf("record the proof: %v", err)
		}
		return spent
	}
	spend := &proofSpend{}
	if present(withProofSpend(t.Context(), spend)) {
		t.Fatal("the first presentation read as a replay")
	}
	if err := kv.Delete(spend.key); err != nil {
		t.Fatalf("let the first record leave the bucket: %v", err)
	}
	if present(t.Context()) {
		t.Fatal("the presentation after the first record left read as a replay")
	}
	// The first request's route answers 503 now. Its release is made against its own record's
	// revision, which the key is no longer at, so the bucket refuses it.
	_ = spend.release(t.Context())
	if !present(t.Context()) {
		t.Fatal("the proof reads unspent after the first request's release: the release deleted a record its request did not write")
	}
}

// Holding the first request open until the second spends its proof exposes a shared release record.
func TestTrustedProxyGivesBackOnlyItsOwnRequestsProof(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	first := true
	routes := http.NewServeMux()
	routes.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, _ *http.Request) {
		if first {
			first = false
			close(entered)
			<-release
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	routes.Handle("GET /v1/registry/{session}", noContent)
	rig := newBrokerRetryRig(t, routes, trustedProxyRange)
	finish := sync.OnceFunc(func() { close(release) })
	t.Cleanup(finish)

	a := presentEdgeLB(t, rig.caller, http.MethodGet, "/v1/sessions", edgeLBToken, "")
	b := presentEdgeLB(t, rig.caller, http.MethodGet, "/v1/registry/ses_collaborator", edgeLBToken, "")
	aDone := make(chan int)
	go func() { aDone <- rig.send(a, "10.129.0.7:40001").Code }()
	testwait.Receive(t, "the first request to enter its route", entered)
	if got := rig.send(b, "10.129.0.8:40002").Code; got != http.StatusNoContent {
		t.Fatalf("B: %d, want 204", got)
	}
	finish()
	if got := testwait.Receive(t, "the first request's 503", aDone); got != http.StatusServiceUnavailable {
		t.Fatalf("A: %d, want 503", got)
	}
	if got := rig.send(b, "10.129.0.8:40003").Code; got != http.StatusUnauthorized {
		t.Errorf("B's served proof presented again: %d, want 401", got)
	}
	if got := rig.send(a, "10.129.0.7:40004").Code; got != http.StatusNoContent {
		t.Errorf("the balancer's retry of A: %d, want 204", got)
	}
}

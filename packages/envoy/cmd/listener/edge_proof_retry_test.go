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

	"authelia.com/provider/oauth2/handler/rfc9449"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

type staleCopyLegacy struct {
	nats.KeyValue
	record nats.KeyValueEntry
}

func (k staleCopyLegacy) Get(string) (nats.KeyValueEntry, error) { return k.record, nil }

type staleCopyJS struct {
	jetstream.KeyValue
	record jetstream.KeyValueEntry
}

func (k staleCopyJS) Get(context.Context, string) (jetstream.KeyValueEntry, error) {
	return k.record, nil
}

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

type lostCreate struct {
	nats.KeyValue
	code nats.ErrorCode
}

func (lostCreate) Bucket() string { return bus.DPoPProofBucket }

func (k lostCreate) Create(string, []byte) (uint64, error) {
	return 0, &nats.APIError{Code: http.StatusBadRequest, ErrorCode: k.code, Description: "wrong last sequence"}
}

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

type slowSpentProofs struct {
	store     rfc9449.DPoPReplayStorage
	clock     *clocktest.Fake
	armed     atomic.Bool
	meanwhile func()
}

func (s *slowSpentProofs) CheckAndSetDPoPProofUsed(ctx context.Context, jti, jkt, nonce, htm, htu string, exp time.Time) (bool, error) {
	if s.armed.CompareAndSwap(true, false) {
		s.clock.Advance(oauthwire.MaxValidFor + time.Second)
		if s.meanwhile != nil {
			s.meanwhile()
		}
	}
	return s.store.CheckAndSetDPoPProofUsed(ctx, jti, jkt, nonce, htm, htu, exp)
}

// A broker answer that runs out while the spent-proof store records the request's proof is asked
// for once more (ciphertoken.Verifier.Verify), and the request is decided on the broker's fresh
// answer: served, with nothing given back, so the same proof presented again is refused as a
// replay. Where that second introspection fails, here because the broker answers it 503, the
// broker-token check answers 503 after the proof is spent (refuseBrokerToken). A listener behind a
// trusted proxy gives a body-less request's proof back on that 503, as on a route's 503
// (proofReleasingWriter), so the proxy's retry with that proof is judged afresh, its answer
// introspected again, and served; a request that carries a body keeps its proof spent, and so does
// every request of a listener reached directly, whose retry with the same proof is refused as a
// replay. The store is the spent-proof bucket of a real bus, as each listener opens it. Controls:
// apiAuth writing its refusal of a token through no proofReleasingWriter, and the proxied
// body-less retry after the failed second introspection is refused as a replay, failing its row;
// Verify answering the answer that ran out 503 with no second introspection, and the row asked
// again fails on its 503, each other row on its count of introspections.
func TestATrustedProxyGivesAProofBackWhenItsRanOutAnswerCannotBeAskedForAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		proxied            bool
		method, path, body string
		outage             bool
		first, retried     int
		introspections     int64
	}{
		{name: "a proxied body-less request asked again", proxied: true, method: http.MethodGet, path: "/v1/sessions", first: http.StatusNoContent, retried: http.StatusUnauthorized, introspections: 2},
		{name: "a proxied body-less request", proxied: true, method: http.MethodGet, path: "/v1/sessions", outage: true, first: http.StatusServiceUnavailable, retried: http.StatusNoContent, introspections: 3},
		{name: "a proxied request with a body", proxied: true, method: http.MethodPost, path: "/v1/messages/send", body: `{"target_session":"ses_other","message":"hello"}`, outage: true, first: http.StatusServiceUnavailable, retried: http.StatusUnauthorized, introspections: 3},
		{name: "a body-less request of a listener reached directly", method: http.MethodGet, path: "/v1/sessions", outage: true, first: http.StatusServiceUnavailable, retried: http.StatusUnauthorized, introspections: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var options []bus.ConnectOption
			if tc.proxied {
				options = append(options, bus.WithStreamMessageReads())
			}
			client := setupPublishTestClient(t, options...)
			js, err := client.Conn.JetStream(nats.MaxWait(10 * time.Second))
			if err != nil {
				t.Fatal(err)
			}
			kv, err := ensureSpentProofBucket(t.Context(), client.Conn, js, 1)
			if err != nil {
				t.Fatalf("open the spent-proof bucket: %v", err)
			}
			caller := ciphertokentest.NewCaller(t)
			broker := edgeLBBroker(t, caller)
			clock := clocktest.New(time.Now())
			slow := &slowSpentProofs{store: spentProofs{kv: kv}, clock: clock}
			tokens := listenerBrokerTokensOver(t, broker.Server.URL, slow, func(o *ciphertoken.Options) { o.Now = clock.Now })
			logger := logging.NewWithWriter("test-machine", io.Discard)
			auth := listenerAPIAuth{brokers: tokens, logger: logger}
			first, second := "35.191.7.7:40001", "35.191.7.7:40002"
			if tc.proxied {
				auth.trustedProxies = []netip.Prefix{trustedProxyRange}
				first, second = "10.129.0.7:40001", "10.129.0.8:40002"
			}
			routes := http.NewServeMux()
			routes.Handle("/v1/", noContent)
			gate := newStartingGate("v1", logger)
			gate.open(routes)
			rig := &brokerRetryRig{handler: v1API(auth, gate), caller: caller}

			p := presentEdgeLB(t, caller, tc.method, tc.path, edgeLBToken, tc.body)
			if tc.outage {
				slow.meanwhile = func() {
					broker.Answers(edgeLBToken, func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
				}
			}
			slow.armed.Store(true)
			got := rig.send(p, first)
			if got.Code != tc.first || (tc.outage && got.Header().Get("Retry-After") != "1") {
				t.Fatalf("the presentation whose answer ran out while its proof was recorded: status %d Retry-After %q body %s, want %d (with Retry-After 1 for a 503)",
					got.Code, got.Header().Get("Retry-After"), got.Body.String(), tc.first)
			}
			broker.Answers(edgeLBToken, nil)
			if got := rig.send(p, second); got.Code != tc.retried {
				t.Fatalf("the retry of the same proof: status %d body %s, want %d", got.Code, got.Body.String(), tc.retried)
			}
			if broker.Count() != tc.introspections {
				t.Fatalf("the two presentations cost %d introspections, want %d: the answer that ran out is asked for once more, and the retry introspects again only where that second ask failed", broker.Count(), tc.introspections)
			}
		})
	}
}

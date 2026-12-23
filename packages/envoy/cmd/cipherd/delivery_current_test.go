package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const currentDeliveryPath = "/v1/internal/delivery/current"

func TestTheBinaryReadsOnlyTheCurrentDeliveryGenerationAfterHandover(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github, google := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	googleKey := google.PublishKey(t, "google-key")
	const session = "delivery-current-handover"
	const otherSession = "delivery-current-other"
	const uid = "delivery-current-successor"
	// The pod account's tokens name a configured person, but the account owns the
	// generation. The recipient lookup must not report that token's person as its holder.
	env := append(googleExchangeEnv(t, databaseURL, cluster, github, google, longAccessSeconds),
		"BROKER_SESSION_HANDOVERS="+handoverJSON(t, []handoverDeclaration{{session, "person:" + fleetPerson, "account:" + podAccount, registrarAccount}}),
		"BROKER_SESSION_ACCOUNT_PAIRS=",
	)
	broker := startBroker(t, brokerOptions{Env: env})
	dispatch := accountToken(t, cluster, clusterKey, apiAccount)
	listener := accountToken(t, cluster, clusterKey, listenerAccount)
	registrar := accountToken(t, cluster, clusterKey, registrarAccount)
	key := proofKey(t)
	old := newLiveBroker(broker.Addr, key)
	status, body := old.exchange(t, signInForm(
		mintPersonToken(t, google, googleKey, fleetPerson, deviceAudience, true, signInDomain),
		mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), session))
	oldToken := requireHandoverToken(t, status, body)
	status, oldProof, oldAnswer := old.scalarAnswer(t, oldToken, dispatch)
	oldID := oldProof.SessionBindingID
	if status != http.StatusOK || !oldProof.Active || oldProof.Session != session || oldProof.Person != fleetPerson || oldID == "" || oldProof.SessionBoundAt == nil {
		t.Fatalf("the old token does not carry its original personal binding: %+v", oldProof)
	}

	// Use the projected-account reader and the real verifier, not an introspection stand-in.
	path := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(path, []byte(dispatch), 0o600); err != nil {
		t.Fatal(err)
	}
	// Hold only the verifier's cache clock still, so a slow handover cannot accidentally
	// turn the warm request into another cold one. Proofs and the broker use their own clocks.
	cacheTime := time.Now()
	verifier := func() (*ciphertoken.Verifier, *deliveryIntrospectionCounter) {
		t.Helper()
		requests := new(deliveryIntrospectionCounter)
		v, err := ciphertoken.New(ciphertoken.Options{
			BrokerURL: old.base, Account: ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", path),
			Origins: []string{old.base}, Replay: &spentProofs{}, Address: func(*http.Request) string { return "127.0.0.1" },
			HTTP: &http.Client{Transport: requests}, WaitArm: testwait.BoundArm(t), Now: func() time.Time { return cacheTime },
		})
		if err != nil {
			t.Fatal(err)
		}
		return v, requests
	}
	signer := ciphertokentest.NewCallerWith(t, key)
	verifyOld := func(v *ciphertoken.Verifier) {
		t.Helper()
		caller, err := v.Verify(t.Context(), signer.Signed(t, http.MethodGet, old.base+"/example", oldToken))
		if err != nil || caller.Session != session || caller.Person != fleetPerson || caller.SessionBoundAt.IsZero() {
			t.Fatalf("old token did not still verify as %s for %s: %+v, %v", fleetPerson, session, caller, err)
		}
	}
	warm, warmRequests := verifier()
	verifyOld(warm)
	if got := warmRequests.reads.Load(); got != 1 {
		t.Fatalf("positive control: first verification made %d broker reads, want 1", got)
	}
	checkCurrentDelivery(t, old, dispatch, session, oldID, "person", fleetPerson)
	checkCurrentDelivery(t, old, listener, session, oldID, "person", fleetPerson)
	checkCurrentDeliveryRefusal(t, old, oldToken, deliveryQuery(session, oldID), http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID")
	dpop := signer.Signed(t, http.MethodPost, old.base+currentDeliveryPath, oldToken)
	checkCurrentDeliveryRefusalWithHeader(t, old, "", dpop.Header, deliveryQuery(session, oldID), http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID")
	checkCurrentDeliveryRefusal(t, old, dispatch, deliveryQuery(session, unknownID), http.StatusNotFound, "DELIVERY_PROOF_NOT_CURRENT")

	podKey := proofKey(t)
	pod := newLiveBroker(broker.Addr, podKey)
	thumbprint := ciphertokentest.NewCallerWith(t, podKey).JKT()
	for _, name := range []string{session, otherSession} {
		status, body := pod.registerPodSession(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, uid), name, thumbprint, registrar)
		if status != http.StatusOK || body["session"] != name {
			t.Fatalf("register %s: status=%d, want 200 naming that session", name, status)
		}
	}
	// A registrar has authenticated and registered this pod, but has no query grant.
	checkCurrentDeliveryRefusal(t, old, registrar, deliveryQuery(session, oldID), http.StatusForbidden, "ACCOUNT_NOT_LISTED")
	status, body = pod.exchange(t, exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, uid), session))
	newProof := pod.introspected(t, requireHandoverToken(t, status, body), dispatch)
	newID := newProof.SessionBindingID
	if !newProof.Active || newProof.Session != session || newProof.Person != person || newID == "" || oldID == newID {
		t.Fatalf("handover did not mint the account's different generation with its configured person: %+v", newProof)
	}
	checkCurrentDeliveryRefusal(t, old, dispatch, deliveryQuery(session, oldID), http.StatusNotFound, "DELIVERY_PROOF_NOT_CURRENT")
	checkCurrentDelivery(t, old, dispatch, session, newID, "non_person", "")
	checkCurrentDelivery(t, old, listener, session, newID, "non_person", "")
	// A real pod registration with a session name does not prove any delivery generation;
	// reusing the successor's real ID with that name also proves nothing.
	checkCurrentDeliveryRefusal(t, old, dispatch, deliveryQuery(otherSession, newID), http.StatusNotFound, "DELIVERY_PROOF_NOT_CURRENT")

	verifyOld(warm)
	if got := warmRequests.reads.Load(); got != 1 {
		t.Fatalf("the warm verifier made %d total broker reads; want its one pre-handover read", got)
	}
	cold, coldRequests := verifier()
	verifyOld(cold)
	if got := coldRequests.reads.Load(); got != 1 {
		t.Fatalf("the fresh verifier made %d broker reads after handover, want 1", got)
	}
	status, reread, newAnswer := old.scalarAnswer(t, oldToken, dispatch)
	delete(oldAnswer, "valid_for")
	delete(newAnswer, "valid_for")
	if status != http.StatusOK || !reflect.DeepEqual(newAnswer, oldAnswer) {
		t.Fatalf("uncached scalar introspection changed the old token's original mint proof: %+v", reread)
	}

	// Expire the already-proved successor hold without waiting for the sweeper. The
	// same reply that was positive above must now refuse this exact generation.
	db := connectToBroker(t, databaseURL)
	result, err := db.Exec(testwait.Context(t), `update oauth_session_bindings set expires_at = clock_timestamp() - interval '1 hour'
		where session = $1 and binding_id = $2::text::uuid`, session, newID)
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("expire one proved hold: %v, %v", result, err)
	}
	checkCurrentDeliveryRefusal(t, old, dispatch, deliveryQuery(session, newID), http.StatusNotFound, "DELIVERY_PROOF_NOT_CURRENT")
	if got := storedSessionBindingID(t, db, session); got != newID {
		t.Fatalf("the lapse control did not preserve the row with generation %s, got %s", newID, got)
	}
}

func TestTheBinaryRefusesUnprovedDeliveryGenerationsAndOtherCallers(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	env := append(exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds),
		"BROKER_API_ACCOUNTS=dispatch="+apiAccount+" listener="+listenerAccount+" access-review="+reviewAccount,
	)
	broker := startBroker(t, brokerOptions{Env: env})
	live := newPlainBroker(broker.Addr)
	dispatch := accountToken(t, cluster, clusterKey, apiAccount)
	review := accountToken(t, cluster, clusterKey, reviewAccount)
	reader := newLiveBroker(broker.Addr, proofKey(t))
	status, body := reader.exchange(t, exchangeForm(
		mintPodToken(t, cluster, clusterKey, readerAccount, exchangeAudience, "delivery-current-fixed-reader"), ""))
	token := requireHandoverToken(t, status, body)
	if got := reader.introspected(t, token, dispatch); !got.Active || got.Session != readerSession || got.SessionBindingID != "" {
		t.Fatalf("the fixed reader did not mint its unstamped token: %+v", got)
	}
	db := connectToBroker(t, databaseURL)
	requireHandoverHolder(t, db, readerSession, "account:"+readerAccount, true)
	reservedID := storedSessionBindingID(t, db, readerSession)
	if reservedID == "" {
		t.Fatal("the configured reservation did not produce a stored ID")
	}
	for _, row := range []struct {
		name   string
		bearer string
		status int
		code   string
	}{
		{"authorized reader cannot turn a reservation into proof", dispatch, http.StatusNotFound, "DELIVERY_PROOF_NOT_CURRENT"},
		{"listed but unrelated service lacks the grant", review, http.StatusForbidden, "ACCOUNT_LACKS_POWER"},
		{"missing identity", "", http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID"},
		{"wrong audience", cluster.Mint(t, clusterKey, cluster.Claims(apiAccount, exchangeAudience)), http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID"},
	} {
		t.Run(row.name, func(t *testing.T) {
			checkCurrentDeliveryRefusal(t, live, row.bearer, deliveryQuery(readerSession, reservedID), row.status, row.code)
		})
	}
	for _, body := range []string{
		`{"session":"` + readerSession + `"}`,
		`{"session":"` + readerSession + `","session_binding_id":"forged"}`,
		`{"session":"` + readerSession + `","session_binding_id":"` + reservedID + `","registration_id":"forged"}`,
		`{"session":"` + readerSession + `","session_binding_id":"` + reservedID + `","person":"ada@example.com"}`,
	} {
		checkCurrentDeliveryRefusal(t, live, dispatch, body, http.StatusBadRequest, "INVALID_REQUEST")
	}

	// Historical/imported rows can have IDs but no mint proof. An entirely unrecognized
	// principal must not be returned as non-person even if the stored proof mark is set.
	for _, row := range []struct {
		session   string
		principal string
		proved    bool
	}{
		{"delivery-legacy-person", "person:ada@example.com", false},
		{"delivery-legacy-account", "account:" + podAccount, false},
		{"delivery-ambiguous", "unknown:ada@example.com", true},
		{"delivery-bare-account", "account:", true},
		{"delivery-cut-off-consent", "consented:ada@example.com:", true},
	} {
		var id string
		err := db.QueryRow(testwait.Context(t), `insert into oauth_session_bindings (session, principal, expires_at, bound_at, binding_proved)
			values ($1, $2, clock_timestamp() + interval '1 hour', clock_timestamp(), $3) returning binding_id::text`,
			row.session, row.principal, row.proved).Scan(&id)
		if err != nil || id == "" {
			t.Fatalf("insert %s control: %q, %v", row.session, id, err)
		}
		checkCurrentDeliveryRefusal(t, live, dispatch, deliveryQuery(row.session, id), http.StatusNotFound, "DELIVERY_PROOF_NOT_CURRENT")
	}

	// This test owns its isolated database. Temporarily hide the relation to make
	// the broker's mounted read fail, instead of confusing an outage with no row.
	if _, err := db.Exec(testwait.Context(t), `alter table oauth_session_bindings rename to unavailable_session_bindings`); err != nil {
		t.Fatal(err)
	}
	checkCurrentDeliveryRefusal(t, live, dispatch, deliveryQuery(readerSession, reservedID), http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
	if _, err := db.Exec(testwait.Context(t), `alter table unavailable_session_bindings rename to oauth_session_bindings`); err != nil {
		t.Fatal(err)
	}
	checkCurrentDeliveryRefusal(t, live, dispatch, deliveryQuery(readerSession, reservedID), http.StatusNotFound, "DELIVERY_PROOF_NOT_CURRENT")
}

type deliveryIntrospectionCounter struct {
	reads atomic.Int32
}

func (c *deliveryIntrospectionCounter) RoundTrip(r *http.Request) (*http.Response, error) {
	c.reads.Add(1)
	return brokerTransport.RoundTrip(r)
}

func deliveryQuery(session, id string) string {
	return `{"session":"` + session + `","session_binding_id":"` + id + `"}`
}

func checkCurrentDelivery(t *testing.T, b *liveBroker, bearer, session, id, kind, person string) {
	t.Helper()
	status, header, body := b.sendWithHeader(t, b.plain, brokerCall{
		method: http.MethodPost, path: currentDeliveryPath, bearer: bearer, contentType: "application/json",
		body: deliveryQuery(session, id), shown: session + " (as <account-token>)",
	})
	want := map[string]any{"session": session, "session_binding_id": id, "kind": kind}
	if person != "" {
		want["person"] = person
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); status != http.StatusOK || err != nil || !reflect.DeepEqual(got, want) || header.Get("Cache-Control") != "no-store" {
		t.Fatalf("current delivery proof for %s = %d %s (cache %q); want 200 %v with no-store", session, status, body, header.Get("Cache-Control"), want)
	}
}

func checkCurrentDeliveryRefusal(t *testing.T, b *liveBroker, bearer, request string, status int, code string) {
	t.Helper()
	checkCurrentDeliveryRefusalWithHeader(t, b, bearer, nil, request, status, code)
}

func checkCurrentDeliveryRefusalWithHeader(t *testing.T, b *liveBroker, bearer string, header http.Header, request string, status int, code string) {
	t.Helper()
	got, raw := b.send(t, b.plain, brokerCall{
		method: http.MethodPost, path: currentDeliveryPath, bearer: bearer, contentType: "application/json", header: header,
		body: request, shown: request + " (as <account-token>)",
	})
	var body map[string]any
	err := json.Unmarshal(raw, &body)
	if id, present := body["answer_id"]; present {
		if text, ok := id.(string); !ok || text == "" {
			t.Fatalf("invalid refusal correlation ID: %v", id)
		}
		delete(body, "answer_id")
	}
	if got != status || err != nil || body["code"] != code || len(body) != 2 {
		t.Fatalf("current delivery refusal = %d %s; want %d %s without any proof", got, raw, status, code)
	}
}

//go:build unix

// introspect_binding_nats_test.go drives BROKER_EXCHANGE_INTROSPECTORS through the NATS auth service
// of the REAL compiled broker, on a real Postgres and a real hub that sends every connection to the
// broker's auth callout: a session whose token its row binds to listed accounts alone is refused at
// the hub, one whose row's binding names the auth service (nats) is admitted, and one whose row is
// bound to nothing is admitted, as before the setting.
package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// natsBoundElsewhereAccount is the reader the NATS auth service introspects as, as the broker's
// refusal line names it.
const natsBoundElsewhereAccount = "nats:auth"

// TestTheNATSAuthServiceAdmitsABoundTokenOnlyWhenItsBindingNamesIt: three brokers, each the
// exchange broker of exchangeEnv with the NATS auth service on a hub of its own. podAccount's
// session trades for a token and connects to the hub with it, presenting its proof over the nonce
// the hub sends. Two Dispatches share one broker in the case the setting is for: a token bound to
// listenerAccount alone, the other Dispatch's, is refused at the hub, the refusal logged naming
// the auth service's reader and never the token; the same row bound to listenerAccount and nats is
// admitted; and a row bound to nothing is admitted, as every token was before the setting.
//
// Control: answer the auth service's introspection as listenerAccount, a reader the first row's
// binding names, and the first row fails, the bound token admitted at the hub; answer every bound
// token not live and the second row fails.
func TestTheNATSAuthServiceAdmitsABoundTokenOnlyWhenItsBindingNamesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		binding  string
		admitted bool
		// readers is how the boot's "introspection binding" line spells the row's readers, the
		// auth service as nats; "" for a row that binds nothing, whose boot logs no such line.
		readers string
	}{
		{"a row bound to listed accounts alone is refused at the hub", podAccount + "=" + listenerAccount, false, listenerAccount},
		{"a row whose binding names the auth service is admitted", podAccount + "=" + listenerAccount + ",nats", true, listenerAccount + " nats"},
		{"a row bound to nothing is admitted", "", true, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cluster, github := oidctest.New(t), oidctest.New(t)
			clusterKey := cluster.PublishKey(t, "cluster-key")
			github.PublishKey(t, "github-key")
			keys := testnats.NewCalloutKeys(t)
			hub := testnats.StartWithCallout(t, keys)
			env := append(exchangeEnv(t, storetest.URL(t), cluster, github, longAccessSeconds), calloutSeedEnv(t, keys)...)
			env = append(env, "BROKER_NATS_URLS="+hub)
			if row.binding != "" {
				env = append(env, "BROKER_EXCHANGE_INTROSPECTORS="+row.binding)
			}
			broker := startBroker(t, brokerOptions{Env: env})
			broker.Await(t, "token exchange")
			broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
			// The boot says what it binds, the auth service spelled nats as the setting writes it.
			if row.readers == "" {
				broker.AwaitRecord(t, "introspection bindings", map[string]any{"entries": 0})
			} else {
				broker.AwaitRecord(t, "introspection bindings", map[string]any{"entries": 1})
				broker.AwaitRecord(t, "introspection binding", map[string]any{"account": podAccount, "introspectors": row.readers})
			}

			key := proofKey(t)
			live := newLiveBroker(broker.Addr, key)
			live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID), heldSession, accountToken(t, cluster, clusterKey, registrarAccount))
			token := live.exchanged(t, exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID), heldSession))

			sign := func(nonce []byte) ([]byte, error) {
				proof, err := cipherclient.ConnectionProof(key, token, string(nonce))
				return []byte(proof), err
			}
			conn, err := nats.Connect(hub,
				nats.UserJWT(func() (string, error) { return "-", nil }, sign),
				nats.Token(token), nats.Timeout(10*time.Second), nats.NoReconnect())
			if err == nil {
				conn.Close()
			}
			switch {
			case row.admitted && err != nil:
				t.Fatalf("the session of %s's token, BROKER_EXCHANGE_INTROSPECTORS=%q, was refused at the hub: %v; want it admitted", podAccount, row.binding, err)
			case !row.admitted && err == nil:
				t.Fatalf("the session of %s's token, bound by BROKER_EXCHANGE_INTROSPECTORS=%q to %s alone, was admitted at the hub; want it refused, since the binding does not name the auth service", podAccount, row.binding, listenerAccount)
			case !row.admitted:
				if strings.Contains(broker.Log(), token) {
					t.Fatal("the broker's log holds the bound token itself")
				}
				broker.AwaitRecord(t, boundElsewhereMessage, map[string]any{
					"account": natsBoundElsewhereAccount,
					"bound":   "kubernetes:" + listenerAccount,
					"session": heldSession,
				})
			}
		})
	}
}

// This exercises the compiled broker, its database and the real hub's CONNECT callout.
// It does not stand in for a listener durable or a plugin receipt.
func TestBrokerCalloutRefusesAnothersPreparedDeliveryRegistration(t *testing.T) {
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
	env := append(exchangeEnv(t, storetest.URL(t), cluster, github, longAccessSeconds), calloutSeedEnv(t, keys)...)
	broker := startBroker(t, brokerOptions{Env: append(env, "BROKER_NATS_URLS="+hub)})
	broker.Await(t, "token exchange")
	broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)

	key := proofKey(t)
	live := newLiveBroker(broker.Addr, key)
	live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID),
		heldSession, accountToken(t, cluster, clusterKey, registrarAccount))
	mint := func() string {
		return live.exchanged(t, exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID), heldSession))
	}
	tokenA, tokenB := mint(), mint()
	if tokenA == tokenB {
		t.Fatal("the two real trades returned the same credential")
	}
	listener := accountToken(t, cluster, clusterKey, listenerAccount)
	prepare := func(token string) (id, generation, subject string) {
		t.Helper()
		status, value := live.postJSON(t, "/v1/internal/delivery/registrations", map[string]any{
			"operation": "prepare", "session": heldSession, "token": token,
		}, listener)
		id, _ = value["registration_id"].(string)
		generation, _ = value["session_binding_id"].(string)
		subject, _ = value["subject"].(string)
		if status != http.StatusOK || id == "" || generation == "" || subject != "notifications.envoy.deliver.registered."+id || value["active"] != false {
			t.Fatalf("prepare %s answered %d %+v, want an exact prepared channel", heldSession, status, value)
		}
		return id, generation, subject
	}
	a, genA, subjectA := prepare(tokenA)
	b, genB, subjectB := prepare(tokenB)
	if a == b || genA != genB {
		t.Fatalf("prepare of one generation %s / %s returned channels %s / %s", genA, genB, a, b)
	}
	errs := make(chan error, 4)
	dial := func(token, registration string) (*nats.Conn, error) {
		sign := func(nonce []byte) ([]byte, error) {
			proof, err := cipherclient.RegisteredConnectionProof(key, token, string(nonce), registration)
			return []byte(proof), err
		}
		return nats.Connect(hub, nats.UserJWT(func() (string, error) { return "-", nil }, sign),
			nats.Token(token), nats.Timeout(10*time.Second), nats.NoReconnect(),
			nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { errs <- err }))
	}
	conn, err := dial(tokenA, a)
	if err != nil {
		t.Fatalf("A on its prepared registration %s: %v", a, err)
	}
	defer conn.Close()
	if _, err := conn.SubscribeSync(subjectA); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.SubscribeSync(subjectB); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushTimeout(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errs:
		if !strings.Contains(err.Error(), "Permissions Violation") || !strings.Contains(err.Error(), subjectB) {
			t.Fatalf("normal A subscribe: got %v; want refusal of %s only", err, subjectB)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("normal A CONNECT was not refused a subscription to B's subject %s", subjectB)
	}
	forged, err := dial(tokenA, b)
	if err == nil {
		forged.Close()
		t.Fatalf("the hub admitted A's credential signed over B's registration %s", b)
	}
	if !errors.Is(err, nats.ErrAuthorization) {
		t.Fatalf("A presenting B's registration %s did not reach an admission refusal: %v", b, err)
	}
}

func TestTheMountedBrokerRevokesAWarmRegistrationsConfirmedAddress(t *testing.T) {
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
	env := append(exchangeEnv(t, storetest.URL(t), cluster, github, longAccessSeconds), calloutSeedEnv(t, keys)...)
	env = append(env, registrationPublisherFixture(t, cluster.URL())...)
	broker := startBroker(t, brokerOptions{Env: append(env, "BROKER_NATS_URLS="+hub)})
	broker.Await(t, "token exchange")
	broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
	key := proofKey(t)
	live := newLiveBroker(broker.Addr, key)
	live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID),
		heldSession, accountToken(t, cluster, clusterKey, registrarAccount))
	mintPublisher := func(podName string) (string, http.Header, string) {
		t.Helper()
		sign := func(audience string) string {
			claims := cluster.Claims(listenerAccount, audience)
			claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
			claims["exp"] = time.Now().Add(10 * time.Minute).Unix()
			claims["kubernetes.io"] = map[string]any{
				"namespace": "example-ns", "pod": map[string]any{"name": podName, "uid": podName + "-uid"},
			}
			return cluster.Mint(t, clusterKey, claims)
		}
		token := sign("agent-secrets")
		header := http.Header{}
		header.Set(oauthwire.DeliveryPublisherNATSTokenHeader, sign(namedNATSAudience))
		status, reply := live.postJSON(t, "/v1/internal/delivery/admission", map[string]any{"operation": "open"}, token, header)
		id, _ := reply["publisher_id"].(string)
		if status != http.StatusOK || reply["ready"] != true || id == "" {
			t.Fatalf("opening publisher on %s answered %d %+v", podName, status, reply)
		}
		return token, header, id
	}
	listener, headerA, publisherA := mintPublisher("publisher-a")
	listenerB, headerB, publisherB := mintPublisher("publisher-b")
	mint := func() string {
		return live.exchanged(t, exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID), heldSession))
	}
	prepare := func(token string) (id, gen, subject string) {
		t.Helper()
		request := map[string]any{"operation": "prepare", "session": heldSession, "token": token}
		status, reply := live.postJSON(t, "/v1/internal/delivery/registrations", request, listener)
		id, _ = reply["registration_id"].(string)
		gen, _ = reply["session_binding_id"].(string)
		subject, _ = reply["subject"].(string)
		if status != http.StatusOK || id == "" || gen == "" || subject == "" {
			t.Fatalf("prepare answered %d %+v", status, reply)
		}
		request["operation"], request["registration_id"] = "activate", id
		request["publisher"] = publisherA
		status, reply = live.postJSON(t, "/v1/internal/delivery/registrations", request, listener, headerA)
		if status != http.StatusOK || reply["active"] != true {
			t.Fatalf("activate %s answered %d %+v", id, status, reply)
		}
		return
	}
	tokenA, tokenB := mint(), mint()
	a, generation, subjectA := prepare(tokenA)
	b, same, _ := prepare(tokenB)
	if a == b || generation != same {
		t.Fatalf("the control needs separate registrations of one generation: %s/%s, %s/%s", a, generation, b, same)
	}
	dial := func() (*nats.Conn, error) {
		sign := func(nonce []byte) ([]byte, error) {
			proof, err := cipherclient.RegisteredConnectionProof(key, tokenA, string(nonce), a)
			return []byte(proof), err
		}
		return nats.Connect(hub, nats.UserJWT(func() (string, error) { return "-", nil }, sign),
			nats.Token(tokenA), nats.Timeout(10*time.Second), nats.NoReconnect())
	}
	conn, err := dial()
	if err != nil {
		t.Fatalf("direct NATS A: %v", err)
	}
	defer conn.Close()
	if _, err := conn.SubscribeSync(subjectA); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushTimeout(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	request := map[string]any{"proposal_id": "69dd625e-ef3e-4c15-95fd-f4584764e17d",
		"session": heldSession, "session_binding_id": generation, "stream_id": "test-stream", "stream_sequence": 1, "confirm": true}
	address := func(wants ...string) {
		t.Helper()
		status, reply := live.postJSON(t, "/v1/internal/delivery/addresses", request, listener)
		values, _ := reply["registration_ids"].([]any)
		actual := make(map[any]bool, len(values))
		for _, value := range values {
			actual[value] = true
		}
		if status != http.StatusOK || reply["state"] != "confirmed" || len(actual) != len(wants) {
			t.Fatalf("confirmed address for %v answered %d %+v", wants, status, reply)
		}
		for _, id := range wants {
			if !actual[id] {
				t.Fatalf("confirmed address for %v omitted %s: %+v", wants, id, reply)
			}
		}
	}
	address(a, b)
	live.revoked(t, tokenA, oauthwire.ExchangeClientID, accountToken(t, cluster, clusterKey, apiAccount))
	if err := conn.FlushTimeout(5 * time.Second); err != nil {
		t.Fatalf("revocation must be tested while the original connection is still open: %v", err)
	}
	address(b)
	serve := func(publisher string, want int) {
		t.Helper()
		token, header := listener, headerA
		if publisher == publisherB {
			token, header = listenerB, headerB
		}
		status, reply := live.postJSON(t, "/v1/internal/delivery/registrations", map[string]any{
			"operation": "serve", "session": heldSession, "registration_id": b, "publisher": publisher,
		}, token, header)
		if status != want || (want == http.StatusOK && reply["registration_id"] != b) {
			t.Fatalf("serving %s as %s answered %d %+v, want %d", b, publisher, status, reply, want)
		}
	}
	serve(publisherA, http.StatusOK)
	serve(publisherB, http.StatusForbidden)
	status, reply := live.postJSON(t, "/v1/internal/delivery/registrations", map[string]any{
		"operation": "activate", "session": heldSession, "registration_id": b, "publisher": publisherB, "token": tokenB,
	}, listenerB, headerB)
	if status != http.StatusOK || reply["registration_id"] != b {
		t.Fatalf("moving the same registration to the second publisher answered %d %+v", status, reply)
	}
	serve(publisherA, http.StatusForbidden)
	serve(publisherB, http.StatusOK)
	status, reply = live.postJSON(t, "/v1/internal/delivery/registrations", map[string]any{
		"operation": "close", "session": heldSession, "registration_id": b, "token": tokenB,
	}, listener)
	if status != http.StatusOK || reply["active"] != false {
		t.Fatalf("closing the selected registration answered %d %+v", status, reply)
	}
	serve(publisherB, http.StatusForbidden)
	status, reply = live.postJSON(t, "/v1/internal/delivery/addresses", request, listener)
	if status != http.StatusOK || reply["state"] != "withheld" || reply["registration_ids"] != nil {
		t.Fatalf("an address with no surviving registration answered %d %+v", status, reply)
	}
	if cold, err := dial(); !errors.Is(err, nats.ErrAuthorization) {
		if cold != nil {
			cold.Close()
		}
		t.Fatalf("reopening the revoked registration %s: %v", a, err)
	}
}

func TestTheMountedDeliveryCurrentReportsAStalledReadAndRetriesTheSameBinding(t *testing.T) {
	databaseURL := storetest.URL(t)
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	broker := startBroker(t, brokerOptions{Env: exchangeEnv(t, databaseURL, cluster, github, longAccessSeconds)})
	broker.Await(t, "token exchange")
	live := newLiveBroker(broker.Addr, proofKey(t))
	live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID),
		heldSession, accountToken(t, cluster, clusterKey, registrarAccount))
	live.exchanged(t, exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID), heldSession))
	listener := accountToken(t, cluster, clusterKey, listenerAccount)
	const current = "/v1/internal/delivery/current"
	lookup := map[string]any{"session": heldSession}
	status, body := live.postJSON(t, current, lookup, listener)
	generation, _ := body["session_binding_id"].(string)
	if status != http.StatusOK || generation == "" {
		t.Fatalf("unblocked current lookup answered %d %+v", status, body)
	}
	lookup["session_binding_id"] = generation
	db := connectToBroker(t, databaseURL)
	lock := connectToBroker(t, databaseURL)
	ctx := testwait.Context(t)
	tx, err := lock.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `lock table oauth_session_bindings in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	type response struct {
		status int
		body   map[string]any
	}
	done := make(chan response, 1)
	go func() {
		status, value := live.postJSON(t, current, lookup, listener)
		done <- response{status, value}
	}()
	testwait.Until(t, "the mounted current read to wait on the held session-bindings table", func() (string, bool) {
		var pid int
		err := db.QueryRow(ctx, `select pid from pg_stat_activity where datname=current_database()
			and query like '%from oauth_session_bindings b left join oauth_delivery_registrations r%'
			and $1::int=any(pg_blocking_pids(pid))`, int(lock.PgConn().PID())).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return "no blocked current read", false
		}
		if err != nil {
			t.Fatal(err)
		}
		return "current read is waiting for the fixture lock", true
	})
	refusal := testwait.Receive(t, "the real broker's bounded HTTP reply", done)
	if refusal.status != http.StatusServiceUnavailable || refusal.body["code"] != "DATABASE_UNAVAILABLE" {
		t.Fatalf("stalled current lookup answered %d %+v; want broker HTTP 503 DATABASE_UNAVAILABLE", refusal.status, refusal.body)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	status, body = live.postJSON(t, current, lookup, listener)
	if status != http.StatusOK || body["session_binding_id"] != generation {
		t.Fatalf("retry of %s / %s answered %d %+v", heldSession, generation, status, body)
	}
}

// This TLS stand-in only supplies inventory for the separate registration revocation test.
// The mounted publisher admission probe reads the actual Kubernetes API server.
func registrationPublisherFixture(t *testing.T, issuer string) []string {
	t.Helper()
	const namespace = "example-ns"
	owner := func(kind, name string) []map[string]any {
		return []map[string]any{{"apiVersion": "apps/v1", "kind": kind, "name": name, "uid": name + "-uid", "controller": true}}
	}
	kube := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer mounted-fixture-read-token" {
			http.Error(w, "read credential required", http.StatusUnauthorized)
			return
		}
		name := filepath.Base(r.URL.Path)
		metadata := map[string]any{"name": name, "namespace": namespace, "uid": name + "-uid"}
		value := map[string]any{"metadata": metadata}
		switch r.URL.Path {
		case "/api/v1/namespaces/example-ns/pods/publisher-a", "/api/v1/namespaces/example-ns/pods/publisher-b":
			metadata["ownerReferences"] = owner("ReplicaSet", "fixture-listener-rs")
			value["spec"] = map[string]any{"serviceAccountName": "example-listener", "containers": []map[string]string{{"name": "listener"}}}
		case "/apis/apps/v1/namespaces/example-ns/replicasets/fixture-listener-rs":
			metadata["ownerReferences"] = owner("Deployment", "fixture-listener")
		case "/apis/apps/v1/namespaces/example-ns/deployments/fixture-listener":
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(value)
	}))
	t.Cleanup(kube.Close)
	host, port, err := net.SplitHostPort(kube.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ca, token := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "token")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: kube.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("mounted-fixture-read-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{
		"BROKER_DELIVERY_PUBLISHER_ISSUER=" + issuer,
		`BROKER_DELIVERY_PUBLISHER_WORKLOADS=[{"namespace":"example-ns","service_account":"example-listener","deployment":"fixture-listener","container":"listener"}]`,
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience + " agent-secrets",
		"BROKER_NATS_K8S_AUDIENCE=" + namedNATSAudience,
		"BROKER_DELIVERY_PUBLISHER_KUBE_CA_FILE=" + ca, "BROKER_DELIVERY_PUBLISHER_KUBE_TOKEN_FILE=" + token,
		"KUBERNETES_SERVICE_HOST=" + host, "KUBERNETES_SERVICE_PORT=" + port,
	}
}

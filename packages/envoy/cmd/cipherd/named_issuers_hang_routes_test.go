package main

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestATokenOfAnIssuerWhoseDiscoveryHangsIsAnswered503OnEveryRoute: B's discovery document fails
// at boot, and every later read of it is held by B (oidctest's HoldDiscovery) until the test lets
// it fail. While a read of B is held, a token of B is answered 503 ISSUER_UNAVAILABLE with
// Retry-After, never a 4xx, on every route that checks a ServiceAccount token: enrollment,
// renewal, the token login, the pod-session registration and a service-login route, the
// registrar's own token at that registration; an API account route, GET /v1/pending; and the token
// exchange, whose answer is 503 temporarily_unavailable carrying the code ISSUER_UNAVAILABLE. The
// routes whose keys deadline ends before a read of B does, GET /v1/pending and the token
// exchange, answer while the read is still held; the others answer once the test ends the held
// read with a failure. The control is a token of A, which passes each route first and passes GET
// /v1/pending while the read of B is held.
func TestATokenOfAnIssuerWhoseDiscoveryHangsIsAnswered503OnEveryRoute(t *testing.T) {
	t.Parallel()
	const (
		exchanger       = "system:serviceaccount:legion:legion-exchanger"
		exchangeSession = "example-session-exchange"
	)
	a, b := oidctest.New(t), oidctest.New(t)
	aKey, bKey := a.PublishKey(t, "a-key"), b.PublishKey(t, "b-key")
	b.FailDiscovery(http.StatusServiceUnavailable)
	broker := startBroker(t, brokerOptions{Env: namedIssuersEnv(t, storetest.URL(t), bothIssuers(a, b),
		"BROKER_SERVICE_LOGINS="+namedService+"="+namedDaemonA+"=a,b "+namedService+"="+namedDaemonB+"=a,b",
		"BROKER_API_ACCOUNTS=dispatch="+namedCaller+"=a,b",
		"BROKER_EXCHANGE_K8S_AUDIENCE="+exchangeAudience,
		"BROKER_EXCHANGE_K8S_ISSUER=a,b",
		"BROKER_EXCHANGE_ACCOUNTS="+namedWorker+"=ACME=ada@example.com==a,b "+exchanger+"=ACME=ada@example.com="+exchangeSession+"=a,b",
		"BROKER_POD_REGISTRARS="+namedDaemonA+"="+namedWorker+" "+namedDaemonB+"="+namedWorker,
	)})
	broker.Await(t, "token exchange")
	base := "http://" + broker.Addr

	setup := namedClient{t: t, base: base}
	got, loginOfA := setup.tokenLogin(clusterToken(t, a, aKey, namedDaemonA, ""), proofKey(t))
	if got.status != http.StatusOK || loginOfA.credentialID == "" {
		t.Fatalf("A's token login answered %s, want 200 with a credential, which the pods enroll under", got)
	}
	got, podOfA := setup.enroll(loginOfA, "pod-of-a", clusterToken(t, a, aKey, namedWorker, "pod-of-a"))
	if got.status != http.StatusCreated || podOfA.enrollmentID == "" {
		t.Fatalf("the enrollment of A's pod, which renewal renews, answered %s, want 201", got)
	}

	type cluster struct {
		name   string
		issuer *oidctest.Issuer
		key    *oidctest.Key
		daemon string
	}
	clusterA := cluster{"a", a, aKey, namedDaemonA}
	clusterB := cluster{"b", b, bKey, namedDaemonB}
	routes := []struct {
		name         string
		keysDeadline bool
		pass         int
		call         func(t *testing.T, c cluster) reply
	}{
		{"enrollment", false, http.StatusCreated, func(t *testing.T, c cluster) reply {
			uid := "pod-of-" + c.name + "-" + uuid.NewString()
			got, _ := namedClient{t: t, base: base}.enroll(loginOfA, uid, clusterToken(t, c.issuer, c.key, namedWorker, uid))
			return got
		}},
		{"renewal", false, http.StatusOK, func(t *testing.T, c cluster) reply {
			return namedClient{t: t, base: base}.renew(podOfA, clusterToken(t, c.issuer, c.key, namedWorker, podOfA.runtimeID))
		}},
		{"the token login", false, http.StatusOK, func(t *testing.T, c cluster) reply {
			got, _ := namedClient{t: t, base: base}.tokenLogin(clusterToken(t, c.issuer, c.key, namedDaemonB, ""), proofKey(t))
			return got
		}},
		{"pod-session registration", false, http.StatusOK, func(t *testing.T, c cluster) reply {
			uid := "pod-of-" + c.name + "-registered"
			got, _ := namedClient{t: t, base: base}.registerFor(clusterToken(t, a, aKey, namedDaemonA, ""), clusterToken(t, c.issuer, c.key, namedWorker, uid), namedSession+"-"+c.name)
			return got
		}},
		{"an API account route", true, http.StatusOK, func(t *testing.T, c cluster) reply {
			return namedClient{t: t, base: base}.pending(clusterToken(t, c.issuer, c.key, namedCaller, ""))
		}},
		{"a service-login route", false, http.StatusOK, func(t *testing.T, c cluster) reply {
			return namedClient{t: t, base: base}.register(clusterToken(t, c.issuer, c.key, c.daemon, ""), clusterToken(t, a, aKey, namedWorker, podOfA.runtimeID))
		}},
		{"the token exchange", true, http.StatusOK, func(t *testing.T, c cluster) reply {
			token := mintPodToken(t, c.issuer, c.key, exchanger, exchangeAudience, "pod-"+uuid.NewString())
			live := newLiveBroker(broker.Addr, proofKey(t))
			status, header, answer := live.sendWithHeader(t, live.dpop, formCall("/v1/oauth/token", exchangeForm(token, exchangeSession), ""))
			var body map[string]any
			if err := json.Unmarshal(answer, &body); err != nil {
				t.Fatalf("POST /v1/oauth/token answered %d %s, which is not JSON: %v", status, answer, err)
			}
			accessToken, _ := body["access_token"].(string)
			switch {
			case status == http.StatusOK && accessToken == "":
				t.Fatalf("answered 200 %v, with no access token", body)
			case status == http.StatusServiceUnavailable && (body["error"] != "temporarily_unavailable" || body["access_token"] != nil):
				t.Fatalf("answered 503 %v, want temporarily_unavailable and no access token", body)
			}
			code, _ := body["code"].(string)
			return reply{status: status, code: code, retryAfter: header.Get("Retry-After")}
		}},
	}

	t.Run("a token of A passes each route", func(t *testing.T) {
		for _, route := range routes {
			t.Run(route.name, func(t *testing.T) {
				if got := route.call(t, clusterA); got.status != route.pass {
					t.Fatalf("answered %s, want %d", got, route.pass)
				}
			})
		}
	})

	release := b.HoldDiscovery(t)
	before := b.DiscoveryRequests()
	testwait.Until(t, "the broker's background read of B to reach B's held discovery document", func() (int, bool) {
		reads := b.DiscoveryRequests()
		return reads, reads > before
	})
	answered := make(map[string]chan struct{}, len(routes))
	var sent sync.WaitGroup
	for _, route := range routes {
		done := make(chan struct{})
		answered[route.name] = done
		sent.Go(func() {
			defer close(done)
			t.Run("a token of B gets 503 ISSUER_UNAVAILABLE with Retry-After while a read of B hangs at "+route.name, func(t *testing.T) {
				if got := route.call(t, clusterB); !got.unavailable() {
					t.Fatalf("answered %s, want 503 %s with Retry-After: the broker had not read B's discovery document", got, issuerUnavailable)
				}
			})
		})
	}
	for _, route := range routes {
		if route.keysDeadline {
			testwait.Receive(t, route.name+"'s answer to a token of B while the read of B is held", answered[route.name])
		}
	}
	if got := setup.pending(clusterToken(t, a, aKey, namedCaller, "")); got.status != http.StatusOK {
		t.Errorf("A's token on GET /v1/pending while the read of B is held answered %s, want 200", got)
	}
	release()
	sent.Wait()
}

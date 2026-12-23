package main

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// TestATokenOfAnIssuerWhoseDiscoveryHangsIsAnswered503OnEveryRoute: B's control plane takes each
// connection and answers none (oidctest's HoldDiscovery), so every read of B's discovery document
// runs to its 10-second bound and fails. While the broker cannot read B, a token of B is answered
// 503 ISSUER_UNAVAILABLE with Retry-After, never a 4xx, on every route that checks a ServiceAccount
// token, each answer before that route's own bound: enrollment, renewal, the token login, the
// pod-session registration and a service-login route, the registrar's own token at that
// registration, under wire.RequestDeadline (45 s); an API account route, GET /v1/pending, under
// wire.RelayedDeadline (4 s); and the token exchange, under wire.OAuthDeadline (8 s), whose answer
// is 503 temporarily_unavailable carrying the code ISSUER_UNAVAILABLE. The routes are sent B's
// tokens at the same time, each every half second until one of its calls has waited on a read of
// B under way, which it joined or started: a call answered from the last read's failure, within
// the 5 seconds after it, takes milliseconds, and says nothing of a route whose bound ends before
// a read of B does. The control is a token of A, which passes each route first.
func TestATokenOfAnIssuerWhoseDiscoveryHangsIsAnswered503OnEveryRoute(t *testing.T) {
	t.Parallel()
	const (
		exchanger       = "system:serviceaccount:legion:legion-exchanger"
		exchangeSession = "example-session-exchange"
		waitedOnARead   = time.Second
		routeLimit      = time.Minute
	)
	a, b := oidctest.New(t), oidctest.New(t)
	aKey, bKey := a.PublishKey(t, "a-key"), b.PublishKey(t, "b-key")
	b.HoldDiscovery(t)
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
		name  string
		bound time.Duration
		pass  int
		call  func(t *testing.T, c cluster) reply
	}{
		{"enrollment", wire.RequestDeadline, http.StatusCreated, func(t *testing.T, c cluster) reply {
			uid := "pod-of-" + c.name + "-" + uuid.NewString()
			got, _ := namedClient{t: t, base: base}.enroll(loginOfA, uid, clusterToken(t, c.issuer, c.key, namedWorker, uid))
			return got
		}},
		{"renewal", wire.RequestDeadline, http.StatusOK, func(t *testing.T, c cluster) reply {
			return namedClient{t: t, base: base}.renew(podOfA, clusterToken(t, c.issuer, c.key, namedWorker, podOfA.runtimeID))
		}},
		{"the token login", wire.RequestDeadline, http.StatusOK, func(t *testing.T, c cluster) reply {
			got, _ := namedClient{t: t, base: base}.tokenLogin(clusterToken(t, c.issuer, c.key, namedDaemonB, ""), proofKey(t))
			return got
		}},
		{"pod-session registration", wire.RequestDeadline, http.StatusOK, func(t *testing.T, c cluster) reply {
			uid := "pod-of-" + c.name + "-registered"
			got, _ := namedClient{t: t, base: base}.registerFor(clusterToken(t, a, aKey, namedDaemonA, ""), clusterToken(t, c.issuer, c.key, namedWorker, uid), namedSession+"-"+c.name)
			return got
		}},
		{"an API account route", wire.RelayedDeadline, http.StatusOK, func(t *testing.T, c cluster) reply {
			return namedClient{t: t, base: base}.pending(clusterToken(t, c.issuer, c.key, namedCaller, ""))
		}},
		{"a service-login route", wire.RequestDeadline, http.StatusOK, func(t *testing.T, c cluster) reply {
			return namedClient{t: t, base: base}.register(clusterToken(t, c.issuer, c.key, c.daemon, ""), clusterToken(t, a, aKey, namedWorker, podOfA.runtimeID))
		}},
		{"the token exchange", wire.OAuthDeadline, http.StatusOK, func(t *testing.T, c cluster) reply {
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
	t.Run("a token of B gets 503 ISSUER_UNAVAILABLE with Retry-After before each route's bound", func(t *testing.T) {
		var sent sync.WaitGroup
		for _, route := range routes {
			sent.Go(func() {
				t.Run(route.name, func(t *testing.T) {
					give := time.Now().Add(routeLimit)
					for call := 1; ; call++ {
						started := time.Now()
						got := route.call(t, clusterB)
						took := time.Since(started)
						if !got.unavailable() {
							t.Fatalf("call %d answered %s after %s, want 503 %s with Retry-After: the broker had not read B's discovery document", call, got, took.Round(time.Millisecond), issuerUnavailable)
						}
						if took >= route.bound {
							t.Fatalf("call %d was answered after %s, want before the route's bound, %s", call, took.Round(time.Millisecond), route.bound)
						}
						if took >= waitedOnARead {
							t.Logf("call %d waited %s on a read of B under way and was answered 503 before the route's bound, %s", call, took.Round(time.Millisecond), route.bound)
							return
						}
						if time.Now().After(give) {
							t.Fatalf("no call of B's token waited on a read of B under way within %s; each of %d was answered at once, so the route was never asked while a read of B hung", routeLimit, call)
						}
						time.Sleep(500 * time.Millisecond)
					}
				})
			})
		}
		sent.Wait()
	})
}

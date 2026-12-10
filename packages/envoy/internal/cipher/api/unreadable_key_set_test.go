// unreadable_key_set_test.go drives every route that checks a token against an issuer's key set
// while that set cannot be read, on the real broker api_test.go mounts and the hold rig
// nats_hold_test.go mounts: a check that reached no verdict is answered 503 with Retry-After,
// never a refusal of the token, and a token signed by a key the issuer never published is still
// refused as it is today.
package api_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unreadableRetryAfter is the Retry-After an answer through an unreadable key set carries at the
// default spacing of a key set's failed reads (oidc.DefaultKeysFailureSpacing, 5 s), which every
// rig here keeps.
const unreadableRetryAfter = "5"

// TestEveryRouteThatChecksATokenAnswersAnUnreadableKeySet503: every row of routes() whose caller
// presents an identity token the broker checks against an issuer's key set (api.KeySetRoutes), so
// a route added later to one of those classes is a row here too. "unreadable": the issuer's key
// set fails before the first check, so the check reaches no verdict, and the route answers 503
// with Retry-After 5 and its own body: ISSUER_UNAVAILABLE on a JSON route, issuer_unavailable on
// the NATS writer hold's. "undiscovered": the broker names a second issuer, whose discovery
// document it cannot read, and the token is of that issuer: the route answers it as "unreadable".
// "refused": the set reads and the token is signed by a key the issuer never published, which the
// route refuses as it does today, 401 ACCOUNT_TOKEN_INVALID or 403 not_operator, with no
// Retry-After. The account, service and edge-listener rows run on newTestServer with a token of
// its Kubernetes issuer, the operator rows on newHoldRig with the operator's platform token.
func TestEveryRouteThatChecksATokenAnswersAnUnreadableKeySet503(t *testing.T) {
	t.Parallel()
	unreadable, refused := newTestServer(t), newTestServer(t)
	unreadable.podIssuer.FailKeys(http.StatusServiceUnavailable)
	unreadableHold, refusedHold := newHoldRig(t), newHoldRig(t)
	unreadableHold.issuer.FailKeys(http.StatusServiceUnavailable)
	forger := neverPublished()
	second := oidctest.New(t)
	secondKey := second.PublishKey(t, "second-key")
	second.FailDiscovery(http.StatusServiceUnavailable)
	both := []string{"first", "second"}
	undiscovered, undiscoveredHold := newTestServerWith(t, withNamedIssuers(t, second, both)), newHoldRig(t)
	undiscoveredHold.withNamedIssuers(t, second, both)

	routes := api.KeySetRoutes()
	if len(routes) == 0 {
		t.Fatal("api.KeySetRoutes names no route: routes() has no row of accountAuth, serviceAuth, edgeListenerAuth or operatorAuth")
	}
	for _, route := range routes {
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			// The route authenticates its caller before it reads anything of the path.
			path := concretePath(route.Pattern)
			what := route.Method + " " + path
			switch route.Class {
			case api.KeySetOperator:
				t.Run("unreadable", func(t *testing.T) {
					answeredHoldIssuerUnavailable(t, what, bearerCall(t, unreadableHold.url, route.Method, path, unreadableHold.token(holdOperatorAccount)))
				})
				t.Run("undiscovered", func(t *testing.T) {
					claims := second.Claims(holdOperatorAccount, holdNATSAudience)
					now := time.Now()
					claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(10*time.Minute).Unix()
					answeredHoldIssuerUnavailable(t, what+" with the operator's token of an issuer whose discovery document is not read",
						bearerCall(t, undiscoveredHold.url, route.Method, path, second.Mint(t, secondKey, claims)))
				})
				t.Run("refused", func(t *testing.T) {
					claims := refusedHold.issuer.Claims(holdOperatorAccount, holdNATSAudience)
					now := time.Now()
					claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(10*time.Minute).Unix()
					answeredHoldRefusal(t, what+" with the operator's token signed by a key the issuer never published",
						bearerCall(t, refusedHold.url, route.Method, path, refusedHold.issuer.Mint(t, forger, claims)),
						http.StatusForbidden, "not_operator")
				})
			case api.KeySetAccount, api.KeySetService, api.KeySetEdgeListener:
				// A service's route takes a token of an account BROKER_SERVICE_LOGINS lists; every
				// other class reaches its own list only once the token has verified.
				account := dispatchAccount
				if route.Class == api.KeySetService {
					account = daemonAccount
				}
				t.Run("unreadable", func(t *testing.T) {
					answeredIssuerUnavailable(t, what, bearerCall(t, unreadable.URL, route.Method, path, unreadable.accountToken(t, account, "", time.Hour)))
				})
				t.Run("undiscovered", func(t *testing.T) {
					answeredIssuerUnavailable(t, what+" with "+account+"'s token of an issuer whose discovery document is not read",
						bearerCall(t, undiscovered.URL, route.Method, path, issuedToken(t, second, secondKey, account, "")))
				})
				t.Run("refused", func(t *testing.T) {
					answeredRefusal(t, what+" with "+account+"'s token signed by a key the issuer never published",
						bearerCall(t, refused.URL, route.Method, path, refused.tokenSignedBy(t, forger, account, "", podAudience)),
						http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID")
				})
			default:
				t.Fatalf("api.KeySetRoutes names the class %q, which this test has no rig for: give it one", route.Class)
			}
		})
	}
}

// TestABoundedRouteAnswersAnUnreadableKeySet503BeforeItsBound: every row of api.KeySetRoutes that
// carries a bound (bounded), each below a key-set read's own oidc.DefaultKeysFetchTimeout, 10 s.
// The server has never read its key set, and the issuer's key-set endpoint holds its answer past
// the route's bound (oidctest.Issuer.HoldKeys), so no key can check the caller's token: the check
// stops waiting for the set before the bound ends the request, and the route answers 503
// ISSUER_UNAVAILABLE with Retry-After 5, the outage it is, never a refusal of the token.
//
// The named revert: verify the caller's token on the request's own context, with no keys deadline.
// Each row fails for the missing keys arm; with the real clock it would answer
// 401 ACCOUNT_TOKEN_INVALID at its bound, the answer of a check whose request ended first.
func TestABoundedRouteAnswersAnUnreadableKeySet503BeforeItsBound(t *testing.T) {
	t.Parallel()
	var bounded []api.KeySetRoute
	for _, route := range api.KeySetRoutes() {
		if route.Bound > 0 {
			bounded = append(bounded, route)
		}
	}
	if len(bounded) == 0 {
		t.Fatal("api.KeySetRoutes names no route with a bound: routes() has no bounded row of accountAuth, serviceAuth, edgeListenerAuth or operatorAuth")
	}
	for _, route := range bounded {
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			t.Parallel()
			// A service's route takes a token of an account BROKER_SERVICE_LOGINS lists; every
			// other class reaches its own list only once the token has verified.
			account := dispatchAccount
			switch route.Class {
			case api.KeySetAccount, api.KeySetEdgeListener:
			case api.KeySetService:
				account = daemonAccount
			default:
				t.Fatalf("api.KeySetRoutes names a bounded route of the class %q, which this test has no rig for: give it one", route.Class)
			}
			fake := clocktest.New(time.Now())
			ts := newTestServerOf(t, "", fake, func(*api.Deps) {})
			ts.podIssuer.HoldKeys(t)
			path := concretePath(route.Pattern)
			req := httptest.NewRequest(route.Method, ts.URL+path, nil)
			req.Header.Set("Authorization", "Bearer "+ts.accountToken(t, account, "", time.Hour))
			got := answerAtKeysDeadline(t, ts, fake, req, route.Bound,
				route.Bound-min(2*time.Second, route.Bound/2))
			answeredIssuerUnavailable(t, fmt.Sprintf("%s %s, bounded to %s, with its key-set read held past that bound", route.Method, path, route.Bound), got)
		})
	}
}

// TestATokenExchangeThroughAnUnreadableKeySetAnswers503BeforeItsBound: a pod's RFC 8693 exchange at
// POST /v1/oauth/token, on the server api.Register mounts, so the route's own bound applies
// (wire.OAuthDeadline, 8 s, below a key-set read's own oidc.DefaultKeysFetchTimeout, 10 s). The
// exchange's key set has never been read, and the issuer's key-set endpoint holds its answer past
// that bound (oidctest.Issuer.HoldKeys), so no key can check the pod's subject token: the exchange
// stops waiting for the set at its keys deadline, inside the bound, and answers 503
// temporarily_unavailable ISSUER_UNAVAILABLE with Retry-After 5, the outage it is, before the bound
// ends the request. The route takes its token in the body rather than as a bearer, so
// api.KeySetRoutes names no row of it, and TestABoundedRouteAnswersAnUnreadableKeySet503BeforeItsBound
// does not reach it.
//
// The named revert: exchangeKeysContext (internal/cipher/oauth) answering the exchange's context
// unchanged, so the row fails for the missing keys arm. With the real clock the key lookup would
// wait until the route's bound, not answer before it.
func TestATokenExchangeThroughAnUnreadableKeySetAnswers503BeforeItsBound(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	ts := newTestServerOf(t, "", fake, func(*api.Deps) {}, ciphertest.WithExchangeClock(fake))
	ts.podIssuer.HoldKeys(t)
	subject := ts.audienceToken(t, ciphertest.ExchangeAccount, "pod-uid-exchange", ciphertest.ExchangeAudience, time.Hour)
	// A set the server read at its start would hold the pod's key and answer the check from its
	// cache, so the exchange would never wait for the held read.
	if reads := ts.podIssuer.JWKSFetches(); reads != 0 {
		t.Fatalf("the server's start read the issuer's key set %d times, want none: the exchange's set must hold no key yet", reads)
	}
	const what = "a pod's token exchange whose key set was never read, its read held past the route's bound"
	got := answerAtKeysDeadline(t, ts, fake, ts.keySetExchangeRequest(t, subject), wire.OAuthDeadline, 3*time.Second)
	answeredTemporarilyUnavailable(t, what, got)
}

// TestAnEarlierParentDeadlineKeepsTheKeyReadInsideItsReserve: the API records its full route
// bound, but the parent can end first. Both caller authentication and a token exchange must
// leave their reserve before that earlier end, not before the recorded route end alone.
func TestAnEarlierParentDeadlineKeepsTheKeyReadInsideItsReserve(t *testing.T) {
	t.Parallel()
	for _, exchange := range []bool{false, true} {
		name := "caller"
		if exchange {
			name = "exchange"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// A parent deadline is an instant on the fake too. Keep its wall instant far ahead,
			// so only the fake's move, not the wall clock, can decide the key-set wait.
			fake := clocktest.New(time.Now().Add(time.Hour))
			ts := newTestServerOf(t, "", fake, func(*api.Deps) {}, ciphertest.WithExchangeClock(fake))
			ts.podIssuer.HoldKeys(t)
			parent, cancel := context.WithDeadline(t.Context(), fake.Now().Add(2500*time.Millisecond))
			defer cancel()
			if exchange {
				subject := ts.audienceToken(t, ciphertest.ExchangeAccount, "pod-uid-exchange", ciphertest.ExchangeAudience, time.Hour)
				req := ts.keySetExchangeRequest(t, subject).WithContext(parent)
				got := answerAtKeysDeadline(t, ts, fake, req, wire.OAuthDeadline, 500*time.Millisecond)
				answeredTemporarilyUnavailable(t, "the exchange under an earlier parent deadline", got)
			} else {
				req := httptest.NewRequest(http.MethodGet, ts.URL+"/v1/pending", nil).WithContext(parent)
				req.Header.Set("Authorization", "Bearer "+ts.accountToken(t, dispatchAccount, "", time.Hour))
				got := answerAtKeysDeadline(t, ts, fake, req, wire.RelayedDeadline, 1250*time.Millisecond)
				answeredIssuerUnavailable(t, "the caller under an earlier parent deadline", got)
			}
			if err := parent.Err(); err != nil {
				t.Fatalf("the key-set read ended its parent: %v", err)
			}
		})
	}
}

// keysBoundWriter reads the route's pending bound as the handler writes its answer, before
// handle's deferred cancellation removes it. Reading after the HTTP call would race that cancel.
type keysBoundWriter struct {
	http.ResponseWriter
	fake         *clocktest.Fake
	bound        time.Time
	armedAtReply bool
}

func (w *keysBoundWriter) WriteHeader(status int) {
	for _, at := range w.fake.Armed() {
		if at.Equal(w.bound) {
			w.armedAtReply = true
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

// answerAtKeysDeadline runs the real registered handler, with the issuer's key set held, and
// moves only to the keys deadline after the held read proves both timers have been armed.
func answerAtKeysDeadline(t *testing.T, ts *testServer, fake *clocktest.Fake, req *http.Request, bound, keysWait time.Duration) answered {
	t.Helper()
	boundEnd, keysEnd := fake.Now().Add(bound), fake.Now().Add(keysWait)
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	recorder := httptest.NewRecorder()
	writer := &keysBoundWriter{ResponseWriter: recorder, fake: fake, bound: boundEnd}
	done := make(chan answered, 1)
	go func() {
		ts.handler.ServeHTTP(writer, req.WithContext(ctx))
		done <- answered{status: recorder.Code, header: recorder.Header(), body: recorder.Body.Bytes()}
	}()
	// Each keys deadline is armed before the verifier asks the issuer. Waiting for the actual
	// held fetch also rules out a cached answer and makes a missing keys arm fail here by name.
	testwait.Until(t, "the bounded route's held key-set read to reach its issuer", func() (int, bool) {
		reads := ts.podIssuer.JWKSFetches()
		return reads, reads > 0
	})
	armed := fake.Armed()
	if !slices.ContainsFunc(armed, keysEnd.Equal) || !slices.ContainsFunc(armed, boundEnd.Equal) {
		t.Fatalf("the held key-set read armed %v; want its keys deadline %s and the route bound %s on the same clock", armed, keysEnd, boundEnd)
	}
	fake.Set(keysEnd)
	got := testwait.Receive(t, "the issuer-unavailable answer at the keys deadline, before the route bound", done)
	if !writer.armedAtReply {
		t.Fatal("the route answered with no route bound still armed: its own bound must not end the key-set wait")
	}
	if !fake.Now().Before(boundEnd) {
		t.Fatalf("the route answered at %s; want before its bound %s", fake.Now(), boundEnd)
	}
	return got
}

// keySetExchangeRequest is the same pod trade as exchangeCall, for the registered handler to
// serve directly so the test can observe its pending bound at the answer.
func (ts *testServer) keySetExchangeRequest(t *testing.T, subject string) *http.Request {
	t.Helper()
	target := ts.URL + "/v1/oauth/token"
	form := podExchangeForm(subject, ciphertest.ExchangeSession)
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("DPoP", signedDPoPProof(t, newSigningKey(t), target))
	return req
}

// bodyTokenRow is one route of TestATokenInTheBodyThroughAnUnreadableKeySetIsAnswered503, each
// of its unreadable calls on a rig of its own.
type bodyTokenRow struct {
	name string
	// unreadable sends the route its request with a body token the issuer signed, while the key
	// set that token's check must read cannot be read.
	unreadable func(t *testing.T) answered
	// undiscovered sends it with a body token of a second issuer the broker names, whose
	// discovery document it cannot read (undiscoveredServer); nil for a row whose token is of no
	// issuer the broker names.
	undiscovered func(t *testing.T) answered
	// refused sends it with the body's token signed by a key the issuer never published, the set
	// readable, on ts, the one server the refused rows share, whose token exchange also takes a
	// Google issuer, for the actor row's.
	refused func(t *testing.T, ts *googleRig) answered
	// oauthRoute is the token endpoint, which answers in OAuth's error object.
	oauthRoute bool
	// status and code are the route's refusal of today for refused's token.
	status int
	code   string
}

// TestATokenInTheBodyThroughAnUnreadableKeySetIsAnswered503: the routes that check a token in the
// request body, which no authentication class of routes() marks, each with a row "unreadable",
// where the check meets a key set that cannot be read and the route answers 503 with Retry-After 5
// (ISSUER_UNAVAILABLE, or on the token endpoint OAuth's temporarily_unavailable carrying it), a
// row "undiscovered", where the body's token is of a second issuer the broker names and whose
// discovery document it cannot read, answered as "unreadable", and a row "refused", where a token
// signed by a key the issuer never published is refused as today.
//
// The token login's and the token exchange's sets fail from the start. The pod enrolment, its
// renewal and the pod-session registration first read the set through a check of their own
// setup (the daemon's token login, the pod's enrolment, the registrar's bearer), so their body's
// token is signed by a key the issuer starts publishing after that read, as a rotation does,
// while the set fails: the cached set answers every other token of the request, and the body's
// is the one whose check must read the set and cannot (oidc.Keys.Key). With the set failing
// alone, the registration's bearer would fail first, and the row would prove only the service
// class. The token exchange's actor row's unreadable call runs on a provider with a Google issuer
// (ciphertest.WithGoogleIssuer) whose set fails from the start: the library checks the actor
// token before the subject, so the actor's check is the one that answers. The actor's token is
// Google's, whose issuer the broker reads at boot and names no Kubernetes issuer for, so that row
// has no "undiscovered" call. Every refused row runs on one server, as
// TestEveryRouteThatChecksATokenAnswersAnUnreadableKeySet503's refused rows do: each sets up what
// it sends itself, and the sets stay readable. That server is a Google rig (newGoogleRig), so the
// actor row's refusal is checked against the Google issuer's set there; no other row's token is
// checked against that set.
func TestATokenInTheBodyThroughAnUnreadableKeySetIsAnswered503(t *testing.T) {
	t.Parallel()
	// No refused row signs in on a page, and the exchange reads the cluster issuer's keys through
	// the server's own key set: the refused rows' tokens are all refused for a key the issuer
	// never published, whichever reader misses it.
	shared := newGoogleRigOf(t, serverParts{noPage: true, provider: sharedKeysProvider})
	for _, row := range []bodyTokenRow{
		{
			name: "service token login",
			unreadable: func(t *testing.T) answered {
				ts := newTestServer(t)
				ts.podIssuer.FailKeys(http.StatusServiceUnavailable)
				return ts.tokenLoginCall(t, ts.accountToken(t, daemonAccount, uuid.NewString(), time.Hour))
			},
			refused: func(t *testing.T, ts *googleRig) answered {
				return ts.tokenLoginCall(t, ts.tokenSignedBy(t, neverPublished(), daemonAccount, uuid.NewString(), podAudience))
			},
			status: http.StatusUnauthorized, code: "TOKEN_INVALID",
			undiscovered: func(t *testing.T) answered {
				ts, second, key := undiscoveredServer(t)
				return ts.tokenLoginCall(t, issuerToken(t, second, key, daemonAccount, uuid.NewString(), podAudience))
			},
		},
		{
			name: "pod enrolment",
			unreadable: func(t *testing.T) answered {
				ts := newTestServer(t)
				credentialID, launcherKey := ts.mintServiceLauncherCredential(t)
				return ts.enrolPodCall(t, launcherKey, credentialID, ts.rotatedWhileUnreadable(t))
			},
			refused: func(t *testing.T, ts *googleRig) answered {
				credentialID, launcherKey := ts.mintServiceLauncherCredential(t)
				return ts.enrolPodCall(t, launcherKey, credentialID, neverPublished())
			},
			status: http.StatusForbidden, code: "POD_IDENTITY_MISMATCH",
			undiscovered: func(t *testing.T) answered {
				ts, second, key := undiscoveredServer(t)
				credentialID, launcherKey := ts.mintServiceLauncherCredential(t)
				podUID := uuid.NewString()
				return ts.launcherCall(t, launcherKey, credentialID, http.MethodPost, "/v1/enrollments", map[string]any{
					"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprintOf(t, newSigningKey(t)),
					"pod_token": issuerToken(t, second, key, workerAccount, podUID, podAudience),
				})
			},
		},
		{
			name: "renewal with a pod token",
			unreadable: func(t *testing.T) answered {
				ts := newTestServer(t)
				podUID, pod := ts.enrolDaemonPod(t)
				return ts.renewCall(t, pod, podUID, ts.rotatedWhileUnreadable(t))
			},
			refused: func(t *testing.T, ts *googleRig) answered {
				podUID, pod := ts.enrolDaemonPod(t)
				return ts.renewCall(t, pod, podUID, neverPublished())
			},
			status: http.StatusForbidden, code: "POD_IDENTITY_MISMATCH",
			undiscovered: func(t *testing.T) answered {
				ts, second, key := undiscoveredServer(t)
				podUID, pod := ts.enrolDaemonPod(t)
				return send(t, http.DefaultClient, ts.sessionCall(t, pod.key, pod.id, http.MethodPost, "/v1/enrollments/"+pod.id+"/renew",
					map[string]any{"pod_token": issuerToken(t, second, key, workerAccount, podUID, podAudience)}, nil))
			},
		},
		{
			name: "pod token in the body of a pod-session registration",
			unreadable: func(t *testing.T) answered {
				ts := newTestServer(t)
				registrar := ts.cachedRegistrar(t)
				return ts.registrationCall(t, registrar, ts.tokenSignedBy(t, ts.rotatedWhileUnreadable(t), ciphertest.ExchangeRolesAccount, "pod-uid-rotated", podAudience))
			},
			refused: func(t *testing.T, ts *googleRig) answered {
				registrar := ts.cachedRegistrar(t)
				return ts.registrationCall(t, registrar, ts.tokenSignedBy(t, neverPublished(), ciphertest.ExchangeRolesAccount, "pod-uid-forged", podAudience))
			},
			status: http.StatusUnauthorized, code: "POD_TOKEN_INVALID",
			undiscovered: func(t *testing.T) answered {
				ts, second, key := undiscoveredServer(t)
				return ts.registrationCall(t, ts.accountToken(t, daemonAccount, "", time.Hour), issuerToken(t, second, key, ciphertest.ExchangeRolesAccount, "pod-uid-undiscovered", podAudience))
			},
		},
		{
			name: "token exchange subject token",
			unreadable: func(t *testing.T) answered {
				ts := newTestServer(t)
				ts.podIssuer.FailKeys(http.StatusServiceUnavailable)
				return ts.exchangeCall(t, ts.audienceToken(t, ciphertest.ExchangeAccount, "pod-uid-exchange", ciphertest.ExchangeAudience, time.Hour))
			},
			refused: func(t *testing.T, ts *googleRig) answered {
				return ts.exchangeCall(t, ts.tokenSignedBy(t, neverPublished(), ciphertest.ExchangeAccount, "pod-uid-exchange", ciphertest.ExchangeAudience))
			},
			oauthRoute: true, status: http.StatusBadRequest, code: "invalid_request",
			undiscovered: func(t *testing.T) answered {
				ts, second, key := undiscoveredServer(t)
				return ts.exchangeCall(t, issuerToken(t, second, key, ciphertest.ExchangeAccount, "pod-uid-exchange", ciphertest.ExchangeAudience))
			},
		},
		{
			name: "token exchange actor token",
			unreadable: func(t *testing.T) answered {
				google := newGoogleRig(t)
				google.issuer.FailKeys(http.StatusServiceUnavailable)
				return google.signInCall(t, google.key)
			},
			refused: func(t *testing.T, ts *googleRig) answered {
				return ts.signInCall(t, neverPublished())
			},
			oauthRoute: true, status: http.StatusBadRequest, code: "invalid_request",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Run("unreadable", func(t *testing.T) {
				got := row.unreadable(t)
				if row.oauthRoute {
					answeredTemporarilyUnavailable(t, row.name, got)
					return
				}
				answeredIssuerUnavailable(t, row.name, got)
			})
			if row.undiscovered != nil {
				t.Run("undiscovered", func(t *testing.T) {
					got := row.undiscovered(t)
					what := row.name + " of an issuer whose discovery document is not read"
					if row.oauthRoute {
						answeredTemporarilyUnavailable(t, what, got)
						return
					}
					answeredIssuerUnavailable(t, what, got)
				})
			}
			t.Run("refused", func(t *testing.T) {
				got := row.refused(t, shared)
				what := row.name + " signed by a key the issuer never published"
				if row.oauthRoute {
					answeredOAuthRefusal(t, what, got, row.status, row.code)
					return
				}
				answeredRefusal(t, what, got, row.status, row.code)
			})
		})
	}
}

// undiscoveredServer is a test server that names its own issuer first and a second issuer second,
// at its routes (withNamedIssuers, every entry naming both) and at its token exchange
// (ciphertest.WithSecondCluster), the second's discovery document failing from the start; and the
// second issuer with the key it signs with.
func undiscoveredServer(t *testing.T) (*testServer, *oidctest.Issuer, *oidctest.Key) {
	t.Helper()
	second := oidctest.New(t)
	key := second.PublishKey(t, "second-key")
	second.FailDiscovery(http.StatusServiceUnavailable)
	ts := newProfiledTestServer(t, "", withNamedIssuers(t, second, []string{"first", "second"}), ciphertest.WithSecondCluster(second))
	return ts, second, key
}

// issuerToken is account's projected token of issuer at audience, signed by key, issued a few
// seconds ago and living an hour, bound to podUID ("" for none).
func issuerToken(t *testing.T, issuer *oidctest.Issuer, key *oidctest.Key, account, podUID, audience string) string {
	t.Helper()
	claims := issuer.Claims(account, audience)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	if podUID != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	}
	return issuer.Mint(t, key, claims)
}

// TestTheRetryAfterOfAnUnreadableKeySetIsItsFailureSpacingRoundedUp: the wait an answer through an
// unreadable key set names is that key set's own FailureSpacing, how long it answers its failure
// before it reads the issuer again, in whole seconds rounded up and at least 1: 2.5 s is
// Retry-After 3 and 400 ms is 1, driven on POST /v1/oauth/introspect with a listed Google caller's
// identity token. "refused": a token signed by a key the issuer never published, the set readable,
// is 401 ACCOUNT_TOKEN_INVALID with no Retry-After.
func TestTheRetryAfterOfAnUnreadableKeySetIsItsFailureSpacingRoundedUp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		spacing    time.Duration
		retryAfter string
	}{
		{"2.5 s", 2500 * time.Millisecond, "3"},
		{"400 ms", 400 * time.Millisecond, "1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			g := newGoogleCallerServer(t)
			g.keys.FailureSpacing = row.spacing
			g.issuer.FailKeys(http.StatusServiceUnavailable)
			answeredIssuerUnavailableAfter(t, "introspection with the listed Google caller's token, the key set's FailureSpacing "+row.spacing.String(),
				introspectCall(t, g.URL, g.live(t, listenerGoogleAccount)), row.retryAfter)
		})
	}
	t.Run("refused", func(t *testing.T) {
		// The issuer publishes no key: the forged token names one it never published either way,
		// and the caller's check reads a real, empty key set. The token endpoint is never reached,
		// but its provider stays, since the introspection route is mounted only with one.
		google := oidctest.New(t)
		g := newGoogleCallerServerOf(t, google, serverParts{noPage: true, provider: deviceProvider, noSigningKey: true})
		g.keys.FailureSpacing = 2500 * time.Millisecond
		answeredRefusal(t, "introspection with the listed Google caller's token signed by a key the issuer never published",
			introspectCall(t, g.URL, googleIdentityToken(t, g.issuer, neverPublished(), listenerGoogleAccount)),
			http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID")
	})
}

// TestAGoogleAccountTokenThroughAnUnreadableKeySetIsAnswered503: identityAccount's Google path, a
// caller presenting a machine's Google identity token, on POST /v1/oauth/introspect, where
// BROKER_API_ACCOUNTS lists the account (newGoogleCallerServer), and on GET
// /v1/project-repositories, where an edge-listener entry names it (googleEdgeServerOf).
// "unreadable": the Google issuer's key set fails before the first check, and the route answers
// 503 ISSUER_UNAVAILABLE with Retry-After 5. "refused": the token is signed by a key the issuer
// never published while the set reads, and the route refuses it 401 ACCOUNT_TOKEN_INVALID, as
// today.
func TestAGoogleAccountTokenThroughAnUnreadableKeySetIsAnswered503(t *testing.T) {
	t.Parallel()
	t.Run("POST /v1/oauth/introspect", func(t *testing.T) {
		t.Run("unreadable", func(t *testing.T) {
			g := newGoogleCallerServer(t)
			g.issuer.FailKeys(http.StatusServiceUnavailable)
			answeredIssuerUnavailable(t, "introspection with the listed Google caller's token",
				introspectCall(t, g.URL, googleIdentityToken(t, g.issuer, g.key, listenerGoogleAccount)))
		})
		t.Run("refused", func(t *testing.T) {
			g := newGoogleCallerServer(t)
			answeredRefusal(t, "introspection with the listed Google caller's token signed by a key the issuer never published",
				introspectCall(t, g.URL, googleIdentityToken(t, g.issuer, neverPublished(), listenerGoogleAccount)),
				http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID")
		})
	})
	t.Run("GET "+repositoriesPath, func(t *testing.T) {
		const services = "edge-listener/edge-g/PRIV=google:" + edgeGoogleAccount
		path := repositoriesPath + "?project=PRIV"
		t.Run("unreadable", func(t *testing.T) {
			google := oidctest.New(t)
			key := google.PublishKey(t, "google-key")
			ts, _ := googleEdgeServerOf(t, google, services)
			google.FailKeys(http.StatusServiceUnavailable)
			answeredIssuerUnavailable(t, "the Google edge listener's repositories",
				bearerCall(t, ts.URL, http.MethodGet, path, googleIdentityToken(t, google, key, edgeGoogleAccount)))
		})
		t.Run("refused", func(t *testing.T) {
			google := oidctest.New(t)
			google.PublishKey(t, "google-key")
			ts, _ := googleEdgeServerOf(t, google, services)
			answeredRefusal(t, "the Google edge listener's repositories with its token signed by a key the issuer never published",
				bearerCall(t, ts.URL, http.MethodGet, path, googleIdentityToken(t, google, neverPublished(), edgeGoogleAccount)),
				http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID")
		})
	})
}

// TestTokenLoginsThroughAnUnreadableKeySetSpendNoAddressRequest: a Kubernetes token login whose
// token check reached no verdict, because the issuer's key set could not be read, gives back the
// address request it spent before its token was checked. "unreadable": eleven logins from one
// address, one more than its bucket holds (api.DefaultLauncherLimits), are each answered 503
// ISSUER_UNAVAILABLE with Retry-After 5 and none 429; once the set answers again and
// oidc.DefaultKeysFailureSpacing has passed on the cache's owned clock since its last failed read,
// the next login from that address is answered 200. "refused": a token signed by a key the issuer
// never published, the set readable, is 401 TOKEN_INVALID and keeps its address request: once the
// bucket's ten are spent, the eleventh such login is 429.
func TestTokenLoginsThroughAnUnreadableKeySetSpendNoAddressRequest(t *testing.T) {
	t.Parallel()
	burst := api.DefaultLauncherLimits.PerAddress.Burst
	t.Run("unreadable", func(t *testing.T) {
		age := clocktest.New(time.Now())
		ts := newLeanTestServer(t, serverParts{noPage: true, provider: deviceProvider, keysNow: age.Now}, nil)
		ts.podIssuer.FailKeys(http.StatusServiceUnavailable)
		for i := range burst + 1 {
			got := ts.tokenLoginCall(t, ts.accountToken(t, daemonAccount, "", time.Hour))
			answeredIssuerUnavailableAfter(t, fmt.Sprintf("the daemon's token login %d of %d from one address", i+1, burst+1), got, unreadableRetryAfter)
		}
		ts.podIssuer.FailKeys(0)
		age.Advance(oidc.DefaultKeysFailureSpacing)
		if got := ts.tokenLoginCall(t, ts.accountToken(t, daemonAccount, "", time.Hour)); got.status != http.StatusOK {
			t.Fatalf("the daemon's token login once the key set answers again = %d %s, want 200: the %d logins the outage answered 503 spent none of the address's bucket of %d",
				got.status, got.body, burst+1, burst)
		}
	})
	t.Run("refused", func(t *testing.T) {
		ts := newTestServer(t)
		forger := neverPublished()
		for i := range burst {
			answeredRefusal(t, fmt.Sprintf("the daemon's token login %d of %d signed by a key the issuer never published", i+1, burst),
				ts.tokenLoginCall(t, ts.tokenSignedBy(t, forger, daemonAccount, "", podAudience)), http.StatusUnauthorized, "TOKEN_INVALID")
		}
		got := ts.tokenLoginCall(t, ts.tokenSignedBy(t, forger, daemonAccount, "", podAudience))
		var body wireError
		_ = json.Unmarshal(got.body, &body)
		if got.status != http.StatusTooManyRequests || body.Code != "RATE_LIMITED" {
			t.Fatalf("the daemon's token login %d signed by a key the issuer never published = %d %s, want 429 RATE_LIMITED: each refused token keeps the address request it spent",
				burst+1, got.status, got.body)
		}
	})
}

// bearerCall sends method path to base with token as its bearer and reads the whole answer.
func bearerCall(t *testing.T, base, method, path, token string) answered {
	t.Helper()
	return send(t, http.DefaultClient, request(t, method, base+path, nil, map[string]string{"Authorization": "Bearer " + token}))
}

// neverPublishedSigningKey is made on its first use and then only read. It stays RS256 with the
// same unpublished key id, so every forgery reaches the key cache's key-id check.
var neverPublishedSigningKey = sync.OnceValue(func() *oidctest.Key {
	return oidctest.NewKey(floodKeysTB{}, "never-published")
})

// neverPublished is a signing key no issuer publishes.
func neverPublished() *oidctest.Key {
	return neverPublishedSigningKey()
}

// tokenSignedBy is a projected ServiceAccount token of ts's issuer for account, podUID ("" for
// none) and audience, issued a minute ago and live for an hour (oidctest.Issuer.Claims), signed by
// key rather than by the key the issuer published at the server's start.
func (ts *testServer) tokenSignedBy(t *testing.T, key *oidctest.Key, account, podUID, audience string) string {
	t.Helper()
	claims := ts.podIssuer.Claims(account, audience)
	if podUID != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	}
	return ts.podIssuer.Mint(t, key, claims)
}

// rotatedWhileUnreadable is a signing key ts's issuer starts publishing after the server has read
// its key set, as an issuer rotating its keys does, while the set fails from then on: a token it
// signs names a key id the cached set does not hold, so its check must read the set, and cannot,
// while every token of the key the set holds still verifies from the cache.
func (ts *testServer) rotatedWhileUnreadable(t *testing.T) *oidctest.Key {
	t.Helper()
	key := ts.podIssuer.PublishKey(t, "rotated-"+uuid.NewString())
	ts.podIssuer.FailKeys(http.StatusServiceUnavailable)
	return key
}

// tokenLoginCall posts token to POST /v1/launcher-credentials/token as the daemon's token login,
// with a request object a fresh key signed.
func (ts *testServer) tokenLoginCall(t *testing.T, token string) answered {
	t.Helper()
	return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/launcher-credentials/token",
		jsonBody(t, map[string]any{"token": token, "request": ts.daemonRequest(t, newSigningKey(t))}),
		map[string]string{"Content-Type": "application/json"}))
}

// launcherCall is method path with body signed by the launcher credential launcherID's key, as
// ts.launcher sends it, read whole.
func (ts *testServer) launcherCall(t *testing.T, key *ecdsa.PrivateKey, launcherID, method, path string, body any) answered {
	t.Helper()
	p, err := proof.SignLauncher(key, launcherID, method, ts.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.SignLauncher: %v", err)
	}
	return send(t, http.DefaultClient, request(t, method, ts.URL+path, jsonBody(t, body),
		map[string]string{"Proof": p, "Content-Type": "application/json"}))
}

// enrolPodCall enrols a fresh pod of workerAccount under the launcher credential credentialID,
// its pod token signed by signer.
func (ts *testServer) enrolPodCall(t *testing.T, launcherKey *ecdsa.PrivateKey, credentialID string, signer *oidctest.Key) answered {
	t.Helper()
	podUID := uuid.NewString()
	return ts.launcherCall(t, launcherKey, credentialID, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprintOf(t, newSigningKey(t)),
		"pod_token": ts.tokenSignedBy(t, signer, workerAccount, podUID, podAudience),
	})
}

// enrolDaemonPod enrols a pod of workerAccount under the daemon's token login (enrolPodWith),
// answering the pod's uid and its enrollment: the login and the enrolment have both read ts's key
// set.
func (ts *testServer) enrolDaemonPod(t *testing.T) (podUID string, pod enrolled) {
	t.Helper()
	credentialID, launcherKey := ts.mintServiceLauncherCredential(t)
	podUID = uuid.NewString()
	return podUID, ts.enrolPodWith(t, launcherLogin{id: credentialID, key: launcherKey},
		podEnrolment{account: workerAccount, podUID: podUID, session: "implementer-renewing"})
}

// renewCall renews pod's enrollment, of the pod podUID of workerAccount, as the pod, with its pod
// token signed by signer.
func (ts *testServer) renewCall(t *testing.T, pod enrolled, podUID string, signer *oidctest.Key) answered {
	t.Helper()
	path := "/v1/enrollments/" + pod.id + "/renew"
	return send(t, http.DefaultClient, ts.sessionCall(t, pod.key, pod.id, http.MethodPost, path,
		map[string]any{"pod_token": ts.tokenSignedBy(t, signer, workerAccount, podUID, podAudience)}, nil))
}

// registrationSession is the session name a registration row registers its pod for.
const registrationSession = "implementer-g1"

// cachedRegistrar is daemonAccount's own token after a registration it made of a pod of
// ciphertest.ExchangeRolesAccount, which read ts's key set for both of its tokens.
func (ts *testServer) cachedRegistrar(t *testing.T) string {
	t.Helper()
	registrar := ts.accountToken(t, daemonAccount, "", time.Hour)
	if status, body := ts.registerPodSession(t, registrar, ts.rolesPodToken(t, "pod-uid-cached"), registrationSession); status != http.StatusOK {
		t.Fatalf("the registration that reads the key set = %d %s, want 200", status, body)
	}
	return registrar
}

// registrationCall posts a registration of podToken's pod to POST /v1/oauth/exchange/pod-sessions
// with registrar as the bearer, read whole.
func (ts *testServer) registrationCall(t *testing.T, registrar, podToken string) answered {
	t.Helper()
	return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/oauth/exchange/pod-sessions",
		jsonBody(t, map[string]any{"pod_token": podToken, "session": registrationSession}),
		map[string]string{"Authorization": "Bearer " + registrar, "Content-Type": "application/json"}))
}

// exchangeCall trades subjectToken, a pod's token of ciphertest.ExchangeAccount, at POST
// /v1/oauth/token as a pod's RFC 8693 exchange does, with a DPoP proof of a key of its own.
func (ts *testServer) exchangeCall(t *testing.T, subjectToken string) answered {
	t.Helper()
	return tokenEndpointCall(t, ts.URL, newSigningKey(t), podExchangeForm(subjectToken, ciphertest.ExchangeSession))
}

// googleRig is the test server with a Google issuer at its token exchange
// (ciphertest.WithGoogleIssuer), the issuer standing in for Google, and the key it publishes.
type googleRig struct {
	*testServer
	issuer *oidctest.Issuer
	key    *oidctest.Key
}

// newGoogleRig starts a Google issuer publishing one key and a test server whose token exchange
// takes it.
func newGoogleRig(t *testing.T) *googleRig {
	t.Helper()
	return newGoogleRigOf(t, serverParts{})
}

// newGoogleRigOf is newGoogleRig on a test server leaving out the parts parts names.
func newGoogleRigOf(t *testing.T, parts serverParts) *googleRig {
	t.Helper()
	google := oidctest.New(t)
	key := google.PublishKey(t, "google-key")
	return &googleRig{
		testServer: newLeanTestServer(t, parts, nil, ciphertest.WithGoogleIssuer(google)),
		issuer:     google, key: key,
	}
}

// signInCall is a person's sign-in trade on a machine at POST /v1/oauth/token: the person's own
// Google identity token as the subject, signed by the issuer's key, and the machine's as the
// actor, of the machine the rig lists (ciphertest.GoogleMachineAccount), signed by machineSigner.
func (g *googleRig) signInCall(t *testing.T, machineSigner *oidctest.Key) answered {
	t.Helper()
	const (
		person  = "ada@example.com"
		machine = ciphertest.GoogleMachineAccount
	)
	now := time.Now()
	personToken := g.issuer.Mint(t, g.key, map[string]any{
		"iss": g.issuer.URL(), "sub": "109" + person, "aud": ciphertest.GooglePersonAudience,
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(30 * time.Minute).Unix(),
		"email": person, "email_verified": true, "hd": "example.com",
	})
	machineToken := g.issuer.Mint(t, machineSigner, map[string]any{
		"iss": g.issuer.URL(), "sub": "110" + machine, "aud": ciphertest.GoogleMachineAudience,
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(30 * time.Minute).Unix(),
		"email": machine, "email_verified": true,
	})
	return tokenEndpointCall(t, g.URL, newSigningKey(t), url.Values{
		"grant_type": {cipherclient.GrantTypeTokenExchange}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {personToken}, oauth.FormSubjectTokenType: {oauthwire.SubjectTokenTypePerson},
		"actor_token": {machineToken}, "actor_token_type": {oauthwire.ActorTokenTypeMachine},
		oauthwire.FormSession: {"ada-box-1"},
	})
}

// answeredIssuerUnavailable is answeredIssuerUnavailableAfter at the default spacing of a key
// set's failed reads: Retry-After 5.
func answeredIssuerUnavailable(t *testing.T, what string, got answered) {
	t.Helper()
	answeredIssuerUnavailableAfter(t, what, got, unreadableRetryAfter)
}

// answeredIssuerUnavailableAfter fails t unless got is a JSON route's answer to a check that
// reached no verdict: 503, Retry-After retryAfter, and {"code":"ISSUER_UNAVAILABLE","error":...}
// naming the outage.
func answeredIssuerUnavailableAfter(t *testing.T, what string, got answered, retryAfter string) {
	t.Helper()
	var body wireError
	_ = json.Unmarshal(got.body, &body)
	if got.status != http.StatusServiceUnavailable || got.header.Get("Retry-After") != retryAfter || body.Code != "ISSUER_UNAVAILABLE" || body.Error == "" {
		t.Fatalf("%s while the issuer's key set cannot be read = %d (Retry-After %q) %s, want 503 with Retry-After %s and code ISSUER_UNAVAILABLE naming the outage: the check reached no verdict on the token, so the answer is no refusal of it",
			what, got.status, got.header.Get("Retry-After"), got.body, retryAfter)
	}
}

// answeredHoldIssuerUnavailable is answeredIssuerUnavailable on a route of the NATS writer hold,
// whose body is the hold's refusal: {"error":"issuer_unavailable","message":...}.
func answeredHoldIssuerUnavailable(t *testing.T, what string, got answered) {
	t.Helper()
	var body struct{ Error, Message string }
	_ = json.Unmarshal(got.body, &body)
	if got.status != http.StatusServiceUnavailable || got.header.Get("Retry-After") != unreadableRetryAfter || body.Error != "issuer_unavailable" || body.Message == "" {
		t.Fatalf("%s while the issuer's key set cannot be read = %d (Retry-After %q) %s, want 503 with Retry-After %s and error issuer_unavailable naming the outage: the check reached no verdict on the operator's token, so the answer is no refusal of it",
			what, got.status, got.header.Get("Retry-After"), got.body, unreadableRetryAfter)
	}
}

// answeredTemporarilyUnavailable is answeredIssuerUnavailable at the token endpoint, whose body is
// OAuth's error object: {"error":"temporarily_unavailable","error_description":...,"code":"ISSUER_UNAVAILABLE"}.
func answeredTemporarilyUnavailable(t *testing.T, what string, got answered) {
	t.Helper()
	var body struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
		Code        string `json:"code"`
	}
	_ = json.Unmarshal(got.body, &body)
	if got.status != http.StatusServiceUnavailable || got.header.Get("Retry-After") != unreadableRetryAfter ||
		body.Error != "temporarily_unavailable" || body.Description == "" || body.Code != "ISSUER_UNAVAILABLE" {
		t.Fatalf("%s while the issuer's key set cannot be read = %d (Retry-After %q) %s, want 503 with Retry-After %s, error temporarily_unavailable and code ISSUER_UNAVAILABLE naming the outage: the library reached no verdict on the token, so the answer is no refusal of it",
			what, got.status, got.header.Get("Retry-After"), got.body, unreadableRetryAfter)
	}
}

// answeredRefusal fails t unless got is a JSON route's refusal status code, with no Retry-After:
// a token the issuer never signed is refused, not waited out.
func answeredRefusal(t *testing.T, what string, got answered, status int, code string) {
	t.Helper()
	var body wireError
	_ = json.Unmarshal(got.body, &body)
	if got.status != status || body.Code != code || got.header.Get("Retry-After") != "" {
		t.Fatalf("%s = %d (Retry-After %q) %s, want %d %s with no Retry-After", what, got.status, got.header.Get("Retry-After"), got.body, status, code)
	}
}

// answeredHoldRefusal is answeredRefusal on a route of the NATS writer hold, whose refusal names
// its code in error.
func answeredHoldRefusal(t *testing.T, what string, got answered, status int, code string) {
	t.Helper()
	var body struct{ Error string }
	_ = json.Unmarshal(got.body, &body)
	if got.status != status || body.Error != code || got.header.Get("Retry-After") != "" {
		t.Fatalf("%s = %d (Retry-After %q) %s, want %d %s with no Retry-After", what, got.status, got.header.Get("Retry-After"), got.body, status, code)
	}
}

// answeredOAuthRefusal is answeredRefusal at the token endpoint, whose refusal names its code in
// OAuth's error.
func answeredOAuthRefusal(t *testing.T, what string, got answered, status int, code string) {
	t.Helper()
	var body struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(got.body, &body)
	if got.status != status || body.Error != code || got.header.Get("Retry-After") != "" {
		t.Fatalf("%s = %d (Retry-After %q) %s, want %d %s with no Retry-After", what, got.status, got.header.Get("Retry-After"), got.body, status, code)
	}
}

// introspectCall is POST /v1/oauth/introspect to base with bearer as the caller's own token,
// reading back a token nobody issued, read whole.
func introspectCall(t *testing.T, base, bearer string) answered {
	t.Helper()
	return send(t, http.DefaultClient, request(t, http.MethodPost, base+"/v1/oauth/introspect",
		strings.NewReader(url.Values{"token": {"a-token-nobody-issued"}}.Encode()),
		map[string]string{"Authorization": "Bearer " + bearer, "Content-Type": "application/x-www-form-urlencoded"}))
}

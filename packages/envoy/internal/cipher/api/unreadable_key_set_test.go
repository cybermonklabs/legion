package api_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const unreadableRetryAfter = "5"

// If this test fails because it is brittle, delete it.
func TestEveryRouteThatChecksATokenAnswersAnUnreadableKeySet503(t *testing.T) {
	t.Parallel()
	unreadable, refused := newTestServer(t), newTestServer(t)
	unreadable.podIssuer.FailKeys(http.StatusServiceUnavailable)
	unreadableHold, refusedHold := newHoldRig(t), newHoldRig(t)
	unreadableHold.issuer.FailKeys(http.StatusServiceUnavailable)
	forger := neverPublished(t)
	second := oidctest.New(t)
	secondKey := second.PublishKey(t, "second-key")
	second.FailDiscovery(http.StatusServiceUnavailable)
	both := []string{"first", "second"}
	undiscovered, undiscoveredHold := newTestServerWith(t, withNamedIssuers(t, second, both)), newHoldRig(t)
	undiscoveredHold.withNamedIssuers(t, second, both)

	routes := api.KeySetRoutes()
	if len(routes) == 0 {
		t.Fatal("api.KeySetRoutes names no route: routes() has no row of accountAuth, introspectorAuth, serviceAuth, edgeListenerAuth or operatorAuth")
	}
	for _, route := range routes {
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			path := concretePath(route.Pattern)
			what := route.Method + " " + path
			switch route.Class {
			case api.KeySetOperator, api.KeySetHoldRead:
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
				if route.Class == api.KeySetHoldRead {
					t.Run("Google reader unreadable", func(t *testing.T) {
						rig := newHoldRig(t)
						issuer, key := rig.withGoogleReader()
						issuer.FailKeys(http.StatusServiceUnavailable)
						answeredHoldIssuerUnavailable(t, what+" as Google reader",
							bearerCall(t, rig.url, route.Method, path, issuer.Mint(t, key, holdReaderClaims(issuer))))
					})
				}
			case api.KeySetAccount, api.KeySetService, api.KeySetEdgeListener:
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

// If this test fails because it is brittle, delete it.
func TestABoundedRouteAnswersAnUnreadableKeySet503BeforeItsBound(t *testing.T) {
	t.Parallel()
	var bounded []api.KeySetRoute
	for _, route := range api.KeySetRoutes() {
		if route.Bound > 0 {
			bounded = append(bounded, route)
		}
	}
	if len(bounded) == 0 {
		t.Fatal("api.KeySetRoutes names no route with a bound: routes() has no bounded row of accountAuth, introspectorAuth, serviceAuth, edgeListenerAuth or operatorAuth")
	}
	for _, route := range bounded {
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			t.Parallel()
			account := dispatchAccount
			switch route.Class {
			case api.KeySetAccount, api.KeySetEdgeListener:
			case api.KeySetService:
				account = daemonAccount
			default:
				t.Fatalf("api.KeySetRoutes names a bounded route of the class %q, which this test has no rig for: give it one", route.Class)
			}
			ts := newTestServerOf(t, "", nil, nil, func(*api.Deps) {})
			ts.podIssuer.HoldKeys(t)
			path := concretePath(route.Pattern)
			answeredIssuerUnavailable(t, fmt.Sprintf("%s %s, bounded to %s, with its key-set read held past that bound", route.Method, path, route.Bound),
				bearerCall(t, ts.URL, route.Method, path, ts.accountToken(t, account, "", time.Hour)))
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestATokenExchangeThroughAnUnreadableKeySetAnswers503BeforeItsBound(t *testing.T) {
	t.Parallel()
	ts := newTestServerOf(t, "", nil, nil, func(*api.Deps) {})
	ts.podIssuer.HoldKeys(t)
	subject := ts.audienceToken(t, ciphertest.ExchangeAccount, "pod-uid-exchange", ciphertest.ExchangeAudience, time.Hour)
	if reads := ts.podIssuer.JWKSFetches(); reads != 0 {
		t.Fatalf("the server's start read the issuer's key set %d times, want none: the exchange's set must hold no key yet", reads)
	}
	const what = "a pod's token exchange whose key set was never read, its read held past the route's bound"
	start := time.Now()
	got := ts.exchangeCall(t, subject)
	if elapsed := time.Since(start); elapsed >= wire.OAuthDeadline {
		t.Errorf("%s was answered after %s, want before the route's bound, %s: the exchange stops waiting for the key set at its keys deadline, inside the bound",
			what, elapsed, wire.OAuthDeadline)
	}
	answeredTemporarilyUnavailable(t, what, got)
}

type bodyTokenRow struct {
	name         string
	unreadable   func(t *testing.T) answered
	undiscovered func(t *testing.T) answered
	refused      func(t *testing.T, ts *testServer) answered
	oauthRoute   bool
	status       int
	code         string
}

func TestATokenInTheBodyThroughAnUnreadableKeySetIsAnswered503(t *testing.T) {
	t.Parallel()
	shared := newTestServer(t)
	for _, row := range []bodyTokenRow{
		{
			name: "service token login",
			unreadable: func(t *testing.T) answered {
				ts := newTestServer(t)
				ts.podIssuer.FailKeys(http.StatusServiceUnavailable)
				return ts.tokenLoginCall(t, ts.accountToken(t, daemonAccount, uuid.NewString(), time.Hour))
			},
			refused: func(t *testing.T, ts *testServer) answered {
				return ts.tokenLoginCall(t, ts.tokenSignedBy(t, neverPublished(t), daemonAccount, uuid.NewString(), podAudience))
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
			refused: func(t *testing.T, ts *testServer) answered {
				credentialID, launcherKey := ts.mintServiceLauncherCredential(t)
				return ts.enrolPodCall(t, launcherKey, credentialID, neverPublished(t))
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
			refused: func(t *testing.T, ts *testServer) answered {
				podUID, pod := ts.enrolDaemonPod(t)
				return ts.renewCall(t, pod, podUID, neverPublished(t))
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
			refused: func(t *testing.T, ts *testServer) answered {
				registrar := ts.cachedRegistrar(t)
				return ts.registrationCall(t, registrar, ts.tokenSignedBy(t, neverPublished(t), ciphertest.ExchangeRolesAccount, "pod-uid-forged", podAudience))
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
			refused: func(t *testing.T, ts *testServer) answered {
				return ts.exchangeCall(t, ts.tokenSignedBy(t, neverPublished(t), ciphertest.ExchangeAccount, "pod-uid-exchange", ciphertest.ExchangeAudience))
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
			refused: func(t *testing.T, _ *testServer) answered {
				google := newGoogleRig(t)
				return google.signInCall(t, neverPublished(t))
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

func undiscoveredServer(t *testing.T) (*testServer, *oidctest.Issuer, *oidctest.Key) {
	t.Helper()
	second := oidctest.New(t)
	key := second.PublishKey(t, "second-key")
	second.FailDiscovery(http.StatusServiceUnavailable)
	ts := newProfiledTestServer(t, "", withNamedIssuers(t, second, []string{"first", "second"}), ciphertest.WithSecondCluster(second))
	return ts, second, key
}

func issuerToken(t *testing.T, issuer *oidctest.Issuer, key *oidctest.Key, account, podUID, audience string) string {
	t.Helper()
	claims := issuer.Claims(account, audience)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	if podUID != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	}
	return issuer.Mint(t, key, claims)
}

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
		g := newGoogleCallerServer(t)
		g.keys.FailureSpacing = 2500 * time.Millisecond
		answeredRefusal(t, "introspection with the listed Google caller's token signed by a key the issuer never published",
			introspectCall(t, g.URL, googleIdentityToken(t, g.issuer, neverPublished(t), listenerGoogleAccount)),
			http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID")
	})
}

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
				introspectCall(t, g.URL, googleIdentityToken(t, g.issuer, neverPublished(t), listenerGoogleAccount)),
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
				bearerCall(t, ts.URL, http.MethodGet, path, googleIdentityToken(t, google, neverPublished(t), edgeGoogleAccount)),
				http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID")
		})
	})
}

// If this test fails because it is brittle, delete it.
func TestTokenLoginsThroughAnUnreadableKeySetSpendNoAddressRequest(t *testing.T) {
	t.Parallel()
	burst := api.DefaultLauncherLimits.PerAddress.Burst
	t.Run("unreadable", func(t *testing.T) {
		ts := newTestServer(t)
		ts.podIssuer.FailKeys(http.StatusServiceUnavailable)
		var answeredAt time.Time
		for i := range burst + 1 {
			got := ts.tokenLoginCall(t, ts.accountToken(t, daemonAccount, "", time.Hour))
			answeredAt = time.Now()
			answeredIssuerUnavailableAfter(t, fmt.Sprintf("the daemon's token login %d of %d from one address", i+1, burst+1), got, unreadableRetryAfter)
		}
		ts.podIssuer.FailKeys(0)
		testwait.Eventually(t, "the key set's FailureSpacing to pass since the last login's answer", func() bool {
			return time.Since(answeredAt) >= oidc.DefaultKeysFailureSpacing
		})
		if got := ts.tokenLoginCall(t, ts.accountToken(t, daemonAccount, "", time.Hour)); got.status != http.StatusOK {
			t.Fatalf("the daemon's token login once the key set answers again = %d %s, want 200: the %d logins the outage answered 503 spent none of the address's bucket of %d",
				got.status, got.body, burst+1, burst)
		}
	})
	t.Run("refused", func(t *testing.T) {
		ts := newTestServer(t)
		forger := neverPublished(t)
		for i := range burst {
			answeredRefusal(t, fmt.Sprintf("the daemon's token login %d of %d signed by a key the issuer never published", i+1, burst),
				ts.tokenLoginCall(t, ts.tokenSignedBy(t, forger, daemonAccount, "", podAudience)), http.StatusUnauthorized, "TOKEN_INVALID")
		}
		for i := range 2 {
			got := ts.tokenLoginCall(t, ts.tokenSignedBy(t, forger, daemonAccount, "", podAudience))
			if got.status != http.StatusTooManyRequests || decode[wireError](t, got.body).Code != "RATE_LIMITED" {
				t.Fatalf("denied login %d = %d %s, want 429 RATE_LIMITED after the address bucket is spent", burst+i+1, got.status, got.body)
			}
		}
	})
}

func bearerCall(t *testing.T, base, method, path, token string) answered {
	t.Helper()
	return send(t, http.DefaultClient, request(t, method, base+path, nil, map[string]string{"Authorization": "Bearer " + token}))
}

func neverPublished(t *testing.T) *oidctest.Key {
	t.Helper()
	return oidctest.NewKey(t, "never-published")
}

func (ts *testServer) tokenSignedBy(t *testing.T, key *oidctest.Key, account, podUID, audience string) string {
	t.Helper()
	claims := ts.podIssuer.Claims(account, audience)
	if podUID != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	}
	return ts.podIssuer.Mint(t, key, claims)
}

func (ts *testServer) rotatedWhileUnreadable(t *testing.T) *oidctest.Key {
	t.Helper()
	key := ts.podIssuer.PublishKey(t, "rotated-"+uuid.NewString())
	ts.podIssuer.FailKeys(http.StatusServiceUnavailable)
	return key
}

func (ts *testServer) tokenLoginCall(t *testing.T, token string) answered {
	t.Helper()
	return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/launcher-credentials/token",
		jsonBody(t, map[string]any{"token": token, "request": ts.daemonRequest(t, newSigningKey(t))}),
		map[string]string{"Content-Type": "application/json"}))
}

func (ts *testServer) launcherCall(t *testing.T, key *ecdsa.PrivateKey, launcherID, method, path string, body any) answered {
	t.Helper()
	p, err := proof.SignLauncher(key, launcherID, method, ts.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.SignLauncher: %v", err)
	}
	return send(t, http.DefaultClient, request(t, method, ts.URL+path, jsonBody(t, body),
		map[string]string{"Proof": p, "Content-Type": "application/json"}))
}

func (ts *testServer) enrolPodCall(t *testing.T, launcherKey *ecdsa.PrivateKey, credentialID string, signer *oidctest.Key) answered {
	t.Helper()
	podUID := uuid.NewString()
	return ts.launcherCall(t, launcherKey, credentialID, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprintOf(t, newSigningKey(t)),
		"pod_token": ts.tokenSignedBy(t, signer, workerAccount, podUID, podAudience),
	})
}

func (ts *testServer) enrolDaemonPod(t *testing.T) (podUID string, pod enrolled) {
	t.Helper()
	credentialID, launcherKey := ts.mintServiceLauncherCredential(t)
	podUID = uuid.NewString()
	return podUID, ts.enrolPodWith(t, launcherLogin{id: credentialID, key: launcherKey},
		podEnrolment{account: workerAccount, podUID: podUID, session: "implementer-renewing"})
}

func (ts *testServer) renewCall(t *testing.T, pod enrolled, podUID string, signer *oidctest.Key) answered {
	t.Helper()
	path := "/v1/enrollments/" + pod.id + "/renew"
	return send(t, http.DefaultClient, ts.sessionCall(t, pod.key, pod.id, http.MethodPost, path,
		map[string]any{"pod_token": ts.tokenSignedBy(t, signer, workerAccount, podUID, podAudience)}, nil))
}

const registrationSession = "implementer-g1"

func (ts *testServer) cachedRegistrar(t *testing.T) string {
	t.Helper()
	registrar := ts.accountToken(t, daemonAccount, "", time.Hour)
	if status, body := ts.registerPodSession(t, registrar, ts.rolesPodToken(t, "pod-uid-cached"), registrationSession); status != http.StatusOK {
		t.Fatalf("the registration that reads the key set = %d %s, want 200", status, body)
	}
	return registrar
}

func (ts *testServer) registrationCall(t *testing.T, registrar, podToken string) answered {
	t.Helper()
	return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/oauth/exchange/pod-sessions",
		jsonBody(t, map[string]any{"pod_token": podToken, "session": registrationSession}),
		map[string]string{"Authorization": "Bearer " + registrar, "Content-Type": "application/json"}))
}

func (ts *testServer) exchangeCall(t *testing.T, subjectToken string) answered {
	t.Helper()
	return tokenEndpointCall(t, ts.URL, newSigningKey(t), podExchangeForm(subjectToken, ciphertest.ExchangeSession))
}

type googleRig struct {
	*testServer
	issuer *oidctest.Issuer
	key    *oidctest.Key
}

func newGoogleRig(t *testing.T) *googleRig {
	t.Helper()
	google := oidctest.New(t)
	key := google.PublishKey(t, "google-key")
	return &googleRig{
		testServer: newProfiledTestServer(t, "", func(*api.Deps) {}, ciphertest.WithGoogleIssuer(google)),
		issuer:     google, key: key,
	}
}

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

func answeredIssuerUnavailable(t *testing.T, what string, got answered) {
	t.Helper()
	answeredIssuerUnavailableAfter(t, what, got, unreadableRetryAfter)
}

func answeredIssuerUnavailableAfter(t *testing.T, what string, got answered, retryAfter string) {
	t.Helper()
	var body wireError
	_ = json.Unmarshal(got.body, &body)
	if got.status != http.StatusServiceUnavailable || got.header.Get("Retry-After") != retryAfter || body.Code != "ISSUER_UNAVAILABLE" || body.Error == "" {
		t.Fatalf("%s while the issuer's key set cannot be read = %d (Retry-After %q) %s, want 503 with Retry-After %s and code ISSUER_UNAVAILABLE naming the outage: the check reached no verdict on the token, so the answer is no refusal of it",
			what, got.status, got.header.Get("Retry-After"), got.body, retryAfter)
	}
}

func answeredHoldIssuerUnavailable(t *testing.T, what string, got answered) {
	t.Helper()
	var body struct{ Error, Message string }
	_ = json.Unmarshal(got.body, &body)
	if got.status != http.StatusServiceUnavailable || got.header.Get("Retry-After") != unreadableRetryAfter || body.Error != "issuer_unavailable" || body.Message == "" {
		t.Fatalf("%s while the issuer's key set cannot be read = %d (Retry-After %q) %s, want 503 with Retry-After %s and error issuer_unavailable naming the outage: the check reached no verdict on the operator's token, so the answer is no refusal of it",
			what, got.status, got.header.Get("Retry-After"), got.body, unreadableRetryAfter)
	}
}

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

func answeredRefusal(t *testing.T, what string, got answered, status int, code string) {
	t.Helper()
	var body wireError
	_ = json.Unmarshal(got.body, &body)
	if got.status != status || body.Code != code || got.header.Get("Retry-After") != "" {
		t.Fatalf("%s = %d (Retry-After %q) %s, want %d %s with no Retry-After", what, got.status, got.header.Get("Retry-After"), got.body, status, code)
	}
}

func answeredHoldRefusal(t *testing.T, what string, got answered, status int, code string) {
	t.Helper()
	var body struct{ Error string }
	_ = json.Unmarshal(got.body, &body)
	if got.status != status || body.Error != code || got.header.Get("Retry-After") != "" {
		t.Fatalf("%s = %d (Retry-After %q) %s, want %d %s with no Retry-After", what, got.status, got.header.Get("Retry-After"), got.body, status, code)
	}
}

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

func introspectCall(t *testing.T, base, bearer string) answered {
	t.Helper()
	return send(t, http.DefaultClient, request(t, http.MethodPost, base+"/v1/oauth/introspect",
		strings.NewReader(url.Values{"token": {"a-token-nobody-issued"}}.Encode()),
		map[string]string{"Authorization": "Bearer " + bearer, "Content-Type": "application/x-www-form-urlencoded"}))
}

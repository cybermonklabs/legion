// issuers_test.go drives the routes that check a ServiceAccount token on a broker that trusts two
// named issuers, on the same real broker api_test.go mounts: a token of an issuer the broker cannot
// read is answered 503 ISSUER_UNAVAILABLE on every one of them, a listed account is taken only from
// the issuers its entry names, and a Google token reaches Google's verifier whatever the
// Kubernetes issuers' reads answer.
package api_test

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// withNamedIssuers names the test server's issuers as BROKER_K8S_OIDC_ISSUER's
// first=<URL>,second=<URL> does: first is the server's own issuer, which mints every token the
// server's helpers mint, and second is the given one. The kubernetes provider reads both itself,
// as a broker does, its reads waiting at t's give-up (testwait.BoundArm) as every caller's server
// waits, and builds the server's pod, registration and caller verifiers over them. The service
// logins', the listed callers' and the edge listeners' entries each name the issuers names holds.
func withNamedIssuers(t *testing.T, second *oidctest.Issuer, names []string) func(*api.Deps) {
	return func(d *api.Deps) {
		t.Helper()
		issuers := []oidc.NamedIssuer{{Name: "first", URL: d.Enroll.Issuers[0].URL}, {Name: "second", URL: second.URL()}}
		pods, err := kubernetes.New(kubernetes.Config{Issuers: issuers, Audiences: []string{podAudience}, WaitArm: testwait.BoundArm(t)})
		if err != nil {
			t.Fatalf("kubernetes.New: %v", err)
		}
		d.Enroll.Pod, d.Enroll.Issuers, d.Machine.Issuers = pods.PodVerifier([]string{podAudience}), issuers, issuers
		d.PodRegistrationTokens = pods.PodVerifier([]string{registrationAudience})
		d.Callers = []identity.CallerVerifier{pods.CallerVerifier([]string{podAudience})}
		for account, login := range d.Enroll.ServiceLogins {
			login.Issuers = names
			d.Enroll.ServiceLogins[account] = login
		}
		for account, caller := range d.APIAccounts {
			caller.Issuers = names
			d.APIAccounts[account] = caller
		}
		for i := range d.EdgeListeners {
			d.EdgeListeners[i].Issuers = names
		}
	}
}

// namedEdgeListeners is the edge listeners of services, a BROKER_NATS_SERVICES value whose entries
// may name issuers, read as the broker's start reads them beside a BROKER_K8S_OIDC_ISSUER of
// issuers.
func namedEdgeListeners(t *testing.T, services string, issuers []oidc.NamedIssuer) []api.EdgeListener {
	t.Helper()
	var named []string
	for _, issuer := range issuers {
		named = append(named, issuer.Name+"="+issuer.URL)
	}
	settings, err := boot.Load(func(name string) string {
		return map[string]string{"BROKER_K8S_OIDC_ISSUER": strings.Join(named, ","), "BROKER_K8S_OIDC_AUDIENCE": podAudience}[name]
	})
	if err != nil {
		t.Fatalf("boot.Load: %v", err)
	}
	parsed, err := config.ParseNATSServices(services, settings)
	if err != nil {
		t.Fatal(err)
	}
	return config.NATSCallout{Services: parsed}.EdgeListeners()
}

// issuedToken is issuerToken at the broker's own pod audience.
func issuedToken(t *testing.T, issuer *oidctest.Issuer, key *oidctest.Key, account, podUID string) string {
	t.Helper()
	return issuerToken(t, issuer, key, account, podUID, podAudience)
}

// pendingAs is GET /v1/pending, a route of the listed caller, presenting bearer.
func (ts *testServer) pendingAs(t *testing.T, bearer string) (int, []byte) {
	t.Helper()
	return ts.req(t, http.MethodGet, "/v1/pending?approver="+testApprover, map[string]string{"Authorization": "Bearer " + bearer}, nil)
}

// TestATokenOfAnIssuerTheBrokerCannotReadIsAnswered503OnEveryRoute: while the broker cannot read
// the second issuer — its discovery document, or its key set — a token of that issuer is answered
// 503 ISSUER_UNAVAILABLE with Retry-After at enrollment, renewal, the token login, the pod-session
// registration's body token, a route of the listed caller, the service route, whose caller
// presents its own login token, and the edge listener's GET /v1/project-repositories. Every entry
// names both issuers, so nothing but the read can refuse it, and the first issuer's tokens are
// served throughout.
func TestATokenOfAnIssuerTheBrokerCannotReadIsAnswered503OnEveryRoute(t *testing.T) {
	t.Parallel()
	both := []string{"first", "second"}
	for _, fault := range []struct {
		name  string
		apply func(*oidctest.Issuer)
	}{
		{"discovery document", func(issuer *oidctest.Issuer) { issuer.FailDiscovery(http.StatusServiceUnavailable) }},
		{"key set", func(issuer *oidctest.Issuer) { issuer.FailKeys(http.StatusServiceUnavailable) }},
	} {
		t.Run("its "+fault.name+" cannot be read", func(t *testing.T) {
			second := oidctest.New(t)
			secondKey := second.PublishKey(t, "second-key")
			fault.apply(second)
			ts := newTestServerWith(t, func(d *api.Deps) {
				d.EdgeListeners = []api.EdgeListener{{Account: inCluster(edgeAccount), Projects: []string{"PRIV"}}}
				withNamedIssuers(t, second, both)(d)
			})
			credentialID, launcherKey := ts.mintServiceLauncherCredential(t)
			podUID, pod := uuid.NewString(), newSigningKey(t)
			status, body := ts.launcher(t, launcherKey, credentialID, http.MethodPost, "/v1/enrollments", map[string]any{
				"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprintOf(t, pod), "pod_token": ts.podToken(t, workerAccount, podUID),
			})
			if status != http.StatusCreated {
				t.Fatalf("enrol the first issuer's pod = %d %s, want 201", status, body)
			}
			enrollmentID := decode[wireEnrolled](t, body).EnrollmentID
			renewal := func(token string) answered {
				return send(t, http.DefaultClient, ts.sessionCall(t, pod, enrollmentID, http.MethodPost, "/v1/enrollments/"+enrollmentID+"/renew",
					map[string]any{"pod_token": token}, nil))
			}
			for _, route := range []struct {
				name string
				call func() answered
			}{
				{"enrollment", func() answered {
					uid := uuid.NewString()
					return ts.launcherCall(t, launcherKey, credentialID, http.MethodPost, "/v1/enrollments", map[string]any{
						"kind": "pod", "runtime_id": uid, "thumbprint": thumbprintOf(t, newSigningKey(t)),
						"pod_token": issuedToken(t, second, secondKey, workerAccount, uid),
					})
				}},
				{"renewal", func() answered { return renewal(issuedToken(t, second, secondKey, workerAccount, podUID)) }},
				{"token login", func() answered { return ts.tokenLoginCall(t, issuedToken(t, second, secondKey, daemonAccount, "")) }},
				{"pod-session registration's pod token", func() answered {
					return ts.registrationCall(t, ts.accountToken(t, daemonAccount, "", time.Hour), issuedToken(t, second, secondKey, ciphertest.ExchangeRolesAccount, uuid.NewString()))
				}},
				{"listed caller's route", func() answered {
					return introspectCall(t, ts.URL, issuedToken(t, second, secondKey, dispatchAccount, ""))
				}},
				{"service route", func() answered {
					return ts.registrationCall(t, issuedToken(t, second, secondKey, daemonAccount, ""), ts.rolesPodToken(t, uuid.NewString()))
				}},
				{"edge listener's route", func() answered {
					return bearerCall(t, ts.URL, http.MethodGet, repositoriesPath+"?project=PRIV", issuedToken(t, second, secondKey, edgeAccount, ""))
				}},
			} {
				t.Run(route.name, func(t *testing.T) {
					answeredIssuerUnavailable(t, "a token of the second issuer at the "+route.name, route.call())
				})
			}
			t.Run("the first issuer's tokens are served", func(t *testing.T) {
				if got := introspectCall(t, ts.URL, ts.uiToken); got.status != http.StatusOK {
					t.Fatalf("the listed caller's own token of the first issuer = %d %s, want 200", got.status, got.body)
				}
				if got := renewal(ts.podToken(t, workerAccount, podUID)); got.status != http.StatusOK {
					t.Fatalf("the pod's renewal with its own token of the first issuer = %d %s, want 200", got.status, got.body)
				}
			})
		})
	}
}

// TestATokenLoginWhoseIssuerCannotBeReadSpendsNoAddressBucket: a token login answered 503
// ISSUER_UNAVAILABLE because its issuer's discovery document cannot be read gives back its
// address's request, as one whose key set cannot be read does, since the broker decided nothing
// about the token and the daemon retries it every few seconds through the outage. Four such
// logins from one address with a bucket of two are each answered 503, none 429, and the bucket is
// still whole after them: the first issuer's daemon logs in twice from that address and is refused
// the third time.
func TestATokenLoginWhoseIssuerCannotBeReadSpendsNoAddressBucket(t *testing.T) {
	t.Parallel()
	second := oidctest.New(t)
	secondKey := second.PublishKey(t, "second-key")
	second.FailDiscovery(http.StatusServiceUnavailable)
	ts := newTestServerWith(t, func(d *api.Deps) {
		withNamedIssuers(t, second, []string{"first", "second"})(d)
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 2},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 100},
		}
	})
	for i := range 4 {
		answeredIssuerUnavailable(t, "the second issuer's login "+strconv.Itoa(i+1), ts.tokenLoginCall(t, issuedToken(t, second, secondKey, daemonAccount, "")))
	}
	for i, want := range []int{http.StatusOK, http.StatusOK, http.StatusTooManyRequests} {
		if status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, "", time.Hour), ts.daemonRequest(t, newSigningKey(t))); status != want {
			t.Fatalf("the first issuer's login %d after them = %d %s, want %d: the address's bucket of 2 is whole, and still a bucket", i+1, status, body, want)
		}
	}
}

// TestAListedAccountIsTakenOnlyFromTheIssuersItsEntryNames: an account's entry that names the
// first issuer alone, as an entry naming none is given at load, takes its token of the first
// issuer and answers its token of the second 403 ACCOUNT_NOT_LISTED on the listed caller's route,
// at the token login and on the service route, as it answers an account no entry lists; an entry
// that names both takes both. A login of the second issuer then holds a credential only while its
// entry names that issuer.
func TestAListedAccountIsTakenOnlyFromTheIssuersItsEntryNames(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		names    []string
		takesTwo bool
	}{
		{"an entry naming the first issuer alone", []string{"first"}, false},
		{"an entry naming both issuers", []string{"first", "second"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			second := oidctest.New(t)
			secondKey := second.PublishKey(t, "second-key")
			ts := newTestServerWith(t, withNamedIssuers(t, second, c.names))
			want := func(listed bool) (int, string) {
				if listed {
					return http.StatusOK, ""
				}
				return http.StatusForbidden, "ACCOUNT_NOT_LISTED"
			}
			for _, issuer := range []struct {
				name   string
				token  func(account string) string
				listed bool
			}{
				{"first", func(account string) string { return ts.accountToken(t, account, "", time.Hour) }, true},
				{"second", func(account string) string { return issuedToken(t, second, secondKey, account, "") }, c.takesTwo},
			} {
				t.Run("the listed caller's token of the "+issuer.name+" issuer", func(t *testing.T) {
					status, body := ts.pendingAs(t, issuer.token(dispatchAccount))
					if wantStatus, wantCode := want(issuer.listed); status != wantStatus || wantCode != "" && decode[wireError](t, body).Code != wantCode {
						t.Fatalf("GET /v1/pending = %d %s, want %d %s", status, body, wantStatus, wantCode)
					}
				})
				t.Run("the daemon's token login with a token of the "+issuer.name+" issuer", func(t *testing.T) {
					status, body := ts.tokenLogin(t, issuer.token(daemonAccount), ts.daemonRequest(t, newSigningKey(t)))
					if wantStatus, wantCode := want(issuer.listed); status != wantStatus || wantCode != "" && decode[wireError](t, body).Code != wantCode {
						t.Fatalf("token login = %d %s, want %d %s", status, body, wantStatus, wantCode)
					}
				})
				t.Run("the daemon on the service route with a token of the "+issuer.name+" issuer", func(t *testing.T) {
					// A caller the route takes reaches the registration, which this server refuses
					// 403 POD_ACCOUNT_NOT_LISTED, since no exchange entry lists the pod's account.
					// A caller the route refuses is 403 ACCOUNT_NOT_LISTED.
					wantCode := "ACCOUNT_NOT_LISTED"
					if issuer.listed {
						wantCode = "POD_ACCOUNT_NOT_LISTED"
					}
					status, body := ts.registerPodSession(t, issuer.token(daemonAccount), ts.podToken(t, workerAccount, uuid.NewString()), "example-session")
					if status != http.StatusForbidden || decode[wireError](t, body).Code != wantCode {
						t.Fatalf("POST /v1/oauth/exchange/pod-sessions = %d %s, want 403 %s", status, body, wantCode)
					}
				})
				t.Run("an account no entry lists, with a token of the "+issuer.name+" issuer", func(t *testing.T) {
					if status, body := ts.pendingAs(t, issuer.token(unlistedAccount)); status != http.StatusForbidden || decode[wireError](t, body).Code != "ACCOUNT_NOT_LISTED" {
						t.Fatalf("GET /v1/pending = %d %s, want 403 ACCOUNT_NOT_LISTED", status, body)
					}
				})
			}
		})
	}

	t.Run("a credential of the second issuer's login stops once its entry stops naming that issuer", func(t *testing.T) {
		second := oidctest.New(t)
		secondKey := second.PublishKey(t, "second-key")
		ts := newTestServerWith(t, withNamedIssuers(t, second, []string{"first", "second"}))
		key := newSigningKey(t)
		status, body := ts.tokenLogin(t, issuedToken(t, second, secondKey, daemonAccount, ""), ts.daemonRequest(t, key))
		if status != http.StatusOK {
			t.Fatalf("the second issuer's login = %d %s, want 200", status, body)
		}
		credentialID := decode[wireTokenLogin](t, body).CredentialID
		if got := ts.column(t, `select coalesce(issuer, '') from launcher_credentials where id=$1`, credentialID); !slices.Equal(got, []string{second.URL()}) {
			t.Fatalf("the credential records the issuer %v, want %s", got, second.URL())
		}
		if got := ts.column(t, `select detail->>'issuer' from audit where kind='launcher_credential.token_login'`); !slices.Equal(got, []string{second.URL()}) {
			t.Fatalf("the token_login audit rows name the issuers %v, want %s", got, second.URL())
		}
		firstID, firstKey := ts.mintServiceLauncherCredentialAs(t, otherDaemonAccount)
		if status, body := ts.enrollPodWith(t, key, credentialID); status != http.StatusCreated {
			t.Fatalf("enroll with the second issuer's login while its entry names it = %d %s, want 201", status, body)
		}
		ts.ServiceLogins[daemonAccount] = enroll.ServiceLogin{Service: "legion-daemon", Issuers: []string{"first"}}
		ts.ServiceLogins[otherDaemonAccount] = enroll.ServiceLogin{Service: "legion-daemon", Issuers: []string{"first"}}
		if status, body := ts.enrollPodWith(t, key, credentialID); status != http.StatusUnauthorized || decode[wireError](t, body).Code != "LAUNCHER_INVALID" {
			t.Fatalf("enroll with the second issuer's login once its entry names the first alone = %d %s, want 401 LAUNCHER_INVALID", status, body)
		}
		if status, body := ts.enrollPodWith(t, firstKey, firstID); status != http.StatusCreated {
			t.Fatalf("enroll with the first issuer's login under the same entries = %d %s, want 201: only the credential of the issuer no longer named stops", status, body)
		}
	})
}

// TestTheOperatorIsTakenOnlyFromTheIssuersItsEntryNames: the NATS writer hold's routes take the
// operator's token only from an issuer its entry names: with the operator entry naming the first
// issuer, its token of the first is admitted, and its token of the second is 403 not_operator, as
// another account's token is.
func TestTheOperatorIsTakenOnlyFromTheIssuersItsEntryNames(t *testing.T) {
	t.Parallel()
	hold := newHoldRig(t)
	second := oidctest.New(t)
	secondKey := second.PublishKey(t, "nats-key")
	hold.withNamedIssuers(t, second, []string{"first"})
	if got := bearerCall(t, hold.url, http.MethodGet, "/v1/nats-hold", hold.token(holdOperatorAccount)); got.status == http.StatusForbidden || got.status == http.StatusServiceUnavailable {
		t.Fatalf("GET /v1/nats-hold with the operator's token of the first issuer = %d %s, want it admitted", got.status, got.body)
	}
	claims := second.Claims(holdOperatorAccount, holdNATSAudience)
	now := time.Now()
	claims["iat"], claims["exp"] = now.Add(-5*time.Second).Unix(), now.Add(10*time.Minute).Unix()
	answeredHoldRefusal(t, "GET /v1/nats-hold with the operator's token of the second issuer",
		bearerCall(t, hold.url, http.MethodGet, "/v1/nats-hold", second.Mint(t, secondKey, claims)), http.StatusForbidden, "not_operator")
}

// withNamedIssuers has r's routes verify the operator's token over two named issuers, first, r's
// own, and second, as the auth service's verifier of a broker that names both does, its reads
// waiting at t's give-up as newHoldRig's verifier's do, and take the operator's token from the
// issuers operatorIssuers names, as its entry names them.
func (r *holdRig) withNamedIssuers(t *testing.T, second *oidctest.Issuer, operatorIssuers []string) {
	t.Helper()
	pods, err := kubernetes.New(kubernetes.Config{
		Issuers:   []oidc.NamedIssuer{{Name: "first", URL: r.issuer.URL()}, {Name: "second", URL: second.URL()}},
		Audiences: []string{holdNATSAudience},
		WaitArm:   testwait.BoundArm(t),
	})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	tokens := natscallout.PlatformTokens{Verifiers: []identity.CallerVerifier{pods.CallerVerifier([]string{holdNATSAudience})}}
	r.deps.NATSHold.OperatorToken, r.deps.NATSHold.OperatorIssuers = tokens.Verify, operatorIssuers
	r.restart()
}

// TestAGoogleTokenReachesGoogleWhileAKubernetesIssuerIsUnread: on a broker whose Kubernetes
// issuers are first and second, second's discovery document failing so that a token of it is
// answered 503, a Google identity token reaches Google's verifier and is taken by a listed Google
// caller (accountCaller), by a Google edge listener (edgeListenerCaller) and by the NATS auth
// service (natscallout.PlatformTokens), and no Kubernetes issuer is read for it: the Kubernetes
// verifier answers a token of an issuer it does not name oidc.ErrIssuer, reading nothing.
func TestAGoogleTokenReachesGoogleWhileAKubernetesIssuerIsUnread(t *testing.T) {
	t.Parallel()
	second := oidctest.New(t)
	secondKey := second.PublishKey(t, "second-key")
	second.FailDiscovery(http.StatusServiceUnavailable)
	google := oidctest.New(t)
	googleKey := google.PublishKey(t, "google-key")
	googleKeys, err := oidc.NewKeys(context.Background(), google.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatal(err)
	}
	dispatch := repositoriesDispatch(t)
	ts := newTestServerWith(t, func(d *api.Deps) {
		withNamedIssuers(t, second, []string{"first", "second"})(d)
		d.APIAccounts[ofGoogle(listenerGoogleAccount)] = ciphertest.Caller(t, "listener")
		d.Callers = append(d.Callers, googleCaller(t, google.URL(), googleKeys, machineAudience))
		d.EdgeListeners = edgeListeners(t, "edge-listener/edge-g/PRIV=google:"+edgeGoogleAccount)
		d.ProjectRepositories = projectrepos.New(dispatch.URL, dispatch.Account, nil)
	})
	answeredIssuerUnavailable(t, "the listed caller's token of the unread Kubernetes issuer",
		introspectCall(t, ts.URL, issuedToken(t, second, secondKey, dispatchAccount, "")))
	reads := second.DiscoveryRequests() + second.JWKSFetches()

	t.Run("accountCaller", func(t *testing.T) {
		if got := introspectCall(t, ts.URL, googleIdentityToken(t, google, googleKey, listenerGoogleAccount)); got.status != http.StatusOK {
			t.Fatalf("introspection with the listed Google caller's token = %d %s, want 200", got.status, got.body)
		}
	})
	t.Run("edgeListenerCaller", func(t *testing.T) {
		status, body, err := askRepositories(ts.URL, googleIdentityToken(t, google, googleKey, edgeGoogleAccount), "PRIV")
		if err != nil {
			t.Fatal(err)
		}
		requireRepositories(t, status, body, "PRIV", []string{"acme/pub", "acme/two"})
	})
	t.Run("the NATS auth service", func(t *testing.T) {
		const natsGoogleAudience = "envoy-nats-google"
		pods, err := kubernetes.New(kubernetes.Config{
			Issuers:   []oidc.NamedIssuer{{Name: "first", URL: ts.podIssuer.URL()}, {Name: "second", URL: second.URL()}},
			Audiences: []string{podAudience},
			WaitArm:   testwait.BoundArm(t),
		})
		if err != nil {
			t.Fatalf("kubernetes.New: %v", err)
		}
		tokens := natscallout.PlatformTokens{Verifiers: []identity.CallerVerifier{
			pods.CallerVerifier([]string{holdNATSAudience}), googleCaller(t, google.URL(), googleKeys, natsGoogleAudience),
		}}
		claims := google.Claims(listenerGoogleAccount, natsGoogleAudience)
		claims["email"], claims["email_verified"] = listenerGoogleAccount, true
		caller, err := tokens.Verify(context.Background(), google.Mint(t, googleKey, claims))
		if err != nil || caller.Account != ofGoogle(listenerGoogleAccount) {
			t.Fatalf("the NATS auth service's verification of the Google token = %+v, %v; want the Google account", caller, err)
		}
	})
	if after := second.DiscoveryRequests() + second.JWKSFetches(); after != reads {
		t.Fatalf("the unread Kubernetes issuer was read %d more times for the Google tokens, want none", after-reads)
	}
}

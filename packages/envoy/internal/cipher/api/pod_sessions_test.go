package api_test

import (
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func (ts *testServer) registerPodSession(t *testing.T, bearer, podToken, session string) (int, []byte) {
	t.Helper()
	headers := map[string]string{}
	if bearer != "" {
		headers["Authorization"] = "Bearer " + bearer
	}
	return ts.req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions", headers,
		map[string]any{"pod_token": podToken, "session": session})
}

func TestThePodSessionRouteTakesOnlyARegistrarsOwnLogin(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	podToken := ts.accountToken(t, ciphertest.ExchangeAccount, "pod-uid-registrar", time.Hour)
	for _, c := range []struct {
		name   string
		bearer string
		status int
		code   string
		proves string
	}{
		{
			name: "no token at all", bearer: "",
			status: http.StatusUnauthorized, code: "ACCOUNT_TOKEN_INVALID",
			proves: "the route takes the registrar's own ServiceAccount token, and a request with no Authorization header presents none",
		},
		{
			name: "an account BROKER_SERVICE_LOGINS does not name", bearer: ts.accountToken(t, unlistedAccount, "", time.Hour),
			status: http.StatusForbidden, code: "ACCOUNT_NOT_LISTED",
			proves: "a sound token of this cluster for the right audience, of an account that logs in as no service, registers nothing",
		},
		{
			name: "the listed caller of Dispatch's own routes", bearer: ts.uiToken,
			status: http.StatusForbidden, code: "ACCOUNT_NOT_LISTED",
			proves: "BROKER_API_ACCOUNTS is another authority: being the caller that relays a person's decisions is not being a registrar",
		},
		{
			name: "an expired login token", bearer: ts.accountToken(t, daemonAccount, "", -time.Minute),
			status: http.StatusUnauthorized, code: "ACCOUNT_TOKEN_EXPIRED",
			proves: "a registrar's token is held to its own expiry, as its token login is",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := ts.registerPodSession(t, c.bearer, podToken, "implementer-g1")
			if code := decode[wireError](t, body).Code; status != c.status || code != c.code {
				t.Fatalf("that registration = %d %s, want %d %s: %s", status, body, c.status, c.code, c.proves)
			}
			if rows := ts.column(t, `select pod_uid from oauth_pod_sessions`); len(rows) != 0 {
				t.Fatalf("the refused registration wrote %v", rows)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestThePodSessionRouteRefusesWhatNeedsNoRegistration(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	registrar := ts.accountToken(t, daemonAccount, "", time.Hour)
	for _, c := range []struct {
		name     string
		podToken string
		session  string
		status   int
		code     string
		says     string
		proves   string
	}{
		{
			name: "a pod token nobody signed", podToken: "not.a.token", session: "implementer-g1",
			status: http.StatusUnauthorized, code: "POD_TOKEN_INVALID",
			proves: "the body's token is verified against the cluster issuer, exactly as an enrolling pod's token is",
		},
		{
			name:     "a pod token past its expiry",
			podToken: ts.accountToken(t, ciphertest.ExchangeAccount, "pod-uid-expired", -time.Minute), session: "implementer-g1",
			status: http.StatusUnauthorized, code: "POD_TOKEN_EXPIRED",
			proves: "an expired pod token names no running pod and is refused as expired rather than as unverifiable",
		},
		{
			name:     "a token bound to no pod",
			podToken: ts.accountToken(t, ciphertest.ExchangeAccount, "", time.Hour), session: "implementer-g1",
			status: http.StatusBadRequest, code: "POD_NOT_BOUND",
			says:   ciphertest.ExchangeAccount,
			proves: "a token carrying no kubernetes.io pod uid — the kind `kubectl create token` mints — names no pod to register, and the refusal names the account",
		},
		{
			name:     "a subject no exchange entry lists",
			podToken: ts.accountToken(t, unlistedAccount, "pod-uid-unlisted", time.Hour), session: "implementer-g1",
			status: http.StatusForbidden, code: "POD_ACCOUNT_NOT_LISTED",
			says:   unlistedAccount,
			proves: "a pod of an account no exchange entry lists exchanges nothing, so there is no name to register it for, and the refusal names the account",
		},
		{
			name:     "an entry that fixes a session",
			podToken: ts.accountToken(t, ciphertest.ExchangeAccount, "pod-uid-fixed", time.Hour), session: ciphertest.ExchangeSession,
			status: http.StatusConflict, code: "SESSION_FIXED",
			says:   ciphertest.ExchangeSession,
			proves: "every pod of an account whose entry fixes a session writes under that name with no registration, so the refusal names the name the configuration fixes",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := ts.registerPodSession(t, registrar, c.podToken, c.session)
			if code := decode[wireError](t, body).Code; status != c.status || code != c.code {
				t.Fatalf("that registration = %d %s, want %d %s: %s", status, body, c.status, c.code, c.proves)
			}
			if c.says != "" && !strings.Contains(string(body), c.says) {
				t.Fatalf("the refusal reads %s, which does not name %q: %s", body, c.says, c.proves)
			}
			if rows := ts.column(t, `select pod_uid from oauth_pod_sessions`); len(rows) != 0 {
				t.Fatalf("the refused registration wrote %v", rows)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestThePodSessionRouteRegistersAJobAccountsPod(t *testing.T) {
	t.Parallel()
	job := func(text string) exchange.JobProjects {
		t.Helper()
		list, err := exchange.ParseJobProjects(text)
		if err != nil {
			t.Fatalf("exchange.ParseJobProjects(%q): %v", text, err)
		}
		return list
	}
	const fixed = "example-sweeper"
	registry, err := kubernetesRegistry([]kubernetes.AccountEntry{
		{Account: workerAccount, Job: job(ciphertest.ExchangeProject)},
		{Account: otherAccount, Job: job("public,PRIVA"), Session: fixed},
	})
	if err != nil {
		t.Fatalf("exchange.NewSet: %v", err)
	}
	ts := newTestServerWith(t, withProvider(t, func(config *oauth.Config) {
		config.Exchange = oauth.ExchangeConfig{Registry: registry}
	}))
	registrar := ts.accountToken(t, daemonAccount, "", time.Hour)

	status, body := ts.registerPodSession(t, registrar, ts.accountToken(t, workerAccount, "pod-uid-job", time.Hour), "example-job-1")
	if got := decode[wirePodSession](t, body); status != http.StatusOK || got.PodUID != "pod-uid-job" || got.Session != "example-job-1" {
		t.Fatalf("registering a pod of the job account that fixes no session = %d %s, want 200 answering pod-uid-job under example-job-1", status, body)
	}
	if rows := ts.column(t, `select session from oauth_pod_sessions where pod_uid = 'pod-uid-job'`); !slices.Equal(rows, []string{"example-job-1"}) {
		t.Fatalf("the job pod's registration stored %v, want [example-job-1]", rows)
	}

	status, body = ts.registerPodSession(t, registrar, ts.accountToken(t, otherAccount, "pod-uid-sweeper", time.Hour), fixed)
	if code := decode[wireError](t, body).Code; status != http.StatusConflict || code != "SESSION_FIXED" || !strings.Contains(string(body), fixed) {
		t.Fatalf("registering a pod of the job account that fixes %s = %d %s, want 409 SESSION_FIXED naming %s: its pods write under that name with no registration", fixed, status, body, fixed)
	}
	if rows := ts.column(t, `select session from oauth_pod_sessions where pod_uid = 'pod-uid-sweeper'`); len(rows) != 0 {
		t.Fatalf("the refused registration wrote %v", rows)
	}
}

func TestAPodOfAJobAccountGetsATokenForEachSessionItsEntryLists(t *testing.T) {
	t.Parallel()
	sessions := []string{"example-probe", "example-probe-native", "example-probe-sender"}
	ts := newProfiledTestServer(t, "", func(*api.Deps) {},
		ciphertest.WithJobAccounts(otherAccount+"=public="+strings.Join(sessions, ">")+" "+workerAccount+"=public"))
	registrar := ts.accountToken(t, daemonAccount, "", time.Hour)
	for _, session := range append([]string{"example-job-1"}, sessions...) {
		if status, body := ts.registerPodSession(t, registrar, ts.accountToken(t, workerAccount, "pod-uid-worker", time.Hour), session); status != http.StatusOK {
			t.Fatalf("registering a pod of %s for %s = %d %s, want 200", workerAccount, session, status, body)
		}
		answer, _ := ts.tradeAs(t, newSigningKey(t), ts.machineToken(t, workerAccount, "pod-uid-worker"), session)
		if own := session == "example-job-1"; answer.issued != own {
			t.Errorf("the trade of a pod of %s for %s = %+v, want a token %t: the names of the list are the other account's from the start", workerAccount, session, answer, own)
		}
	}
	token := ts.machineToken(t, otherAccount, "pod-uid-probe")
	var tokens []string
	for _, session := range sessions {
		answer, access := ts.tradeAs(t, newSigningKey(t), token, session)
		if answer.status != http.StatusOK || !answer.issued {
			t.Fatalf("the pod's trade for %s = %+v, want 200 with an access token", session, answer)
		}
		tokens = append(tokens, access)
	}
	for i, access := range tokens {
		if read := ts.introspectToken(t, access); !read.Active || read.Session != sessions[i] || read.Service != otherAccount {
			t.Errorf("the token traded for %s reads back %+v, want it active for that session and the service %s", sessions[i], read, otherAccount)
		}
	}
	for _, session := range []string{"example-probe-other", ""} {
		if answer, _ := ts.tradeAs(t, newSigningKey(t), token, session); answer.status != http.StatusBadRequest || answer.code != "invalid_request" || answer.issued {
			t.Errorf("the pod's trade naming the session %q = %+v, want 400 invalid_request and no token", session, answer)
		}
	}
	held := ts.column(t, `select session from oauth_session_bindings where principal = 'account:`+otherAccount+`' order by session`)
	if !slices.Equal(held, sessions) {
		t.Errorf("the account holds the names %v, want %v", held, sessions)
	}
	status, body := ts.registerPodSession(t, registrar, ts.accountToken(t, otherAccount, "pod-uid-probe", time.Hour), sessions[1])
	if code := decode[wireError](t, body).Code; status != http.StatusConflict || code != "SESSION_FIXED" {
		t.Errorf("registering a pod of the account for %s = %d %s, want 409 SESSION_FIXED: its entry gives it the name", sessions[1], status, body)
	}
}

func withExchangeAccounts(t *testing.T, accounts ...string) func(*api.Deps) {
	t.Helper()
	entries := make([]kubernetes.AccountEntry, 0, len(accounts))
	for _, account := range accounts {
		entries = append(entries, kubernetes.AccountEntry{Account: account, Project: ciphertest.ExchangeProject, Person: ciphertest.ExchangePerson})
	}
	registry, err := kubernetesRegistry(entries)
	if err != nil {
		t.Fatalf("exchange.NewSet: %v", err)
	}
	return withProvider(t, func(config *oauth.Config) {
		config.Exchange = oauth.ExchangeConfig{Registry: registry}
	})
}

type wirePodSession struct {
	PodUID     string `json:"pod_uid"`
	Session    string `json:"session"`
	Thumbprint string `json:"thumbprint"`
	Generation *int64 `json:"generation"`
}

func TestTheRegistrationRouteAnswersTheStoredGeneration(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withExchangeAccounts(t, daemonAccount, workerAccount))
	registrar := ts.accountToken(t, daemonAccount, "", time.Hour)
	podToken := ts.accountToken(t, workerAccount, "pod-uid-issue", time.Hour)
	const kA, kB = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	register := func(fields map[string]any) (int, []byte) {
		fields["pod_token"] = podToken
		return ts.req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
			map[string]string{"Authorization": "Bearer " + registrar}, fields)
	}
	answered := func(what string, status int, body []byte, thumbprint string, generation int64) {
		t.Helper()
		got := decode[wirePodSession](t, body)
		if status != http.StatusOK || got.Thumbprint != thumbprint || got.Generation == nil || *got.Generation != generation {
			t.Fatalf("%s = %d %s, want 200 answering the stored row: thumbprint %s at generation %d", what, status, body, thumbprint, generation)
		}
	}

	status, body := register(map[string]any{"session": "implementer-g1", "thumbprint": kB, "generation": 2})
	answered("a write of generation 2 with kB", status, body, kB, 2)
	status, body = register(map[string]any{"session": "implementer-g1", "thumbprint": kA, "generation": 1})
	answered("a late write of generation 1 with kA after generation 2", status, body, kB, 2)
	status, body = register(map[string]any{"session": "watched-session"})
	if got := decode[wirePodSession](t, body); status != http.StatusOK || got.Thumbprint != "" || got.Generation != nil {
		t.Fatalf("a write that sends no generation = %d %s, want 200 answering no thumbprint and no generation", status, body)
	}

	status, body = register(map[string]any{"session": "refused-session", "thumbprint": kA, "generation": -1})
	if code := decode[wireError](t, body).Code; status != http.StatusBadRequest || code != "GENERATION_INVALID" {
		t.Fatalf("a write of generation -1 = %d %s, want 400 GENERATION_INVALID", status, body)
	}
	if rows := ts.column(t, `select session from oauth_pod_sessions where session = 'refused-session'`); len(rows) != 0 {
		t.Fatalf("the refused write of generation -1 wrote %v", rows)
	}
}

func TestTheRegistrationRouteHoldsTheThumbprintsShape(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withExchangeAccounts(t, daemonAccount, workerAccount))
	registrar := ts.accountToken(t, daemonAccount, "", time.Hour)
	podToken := ts.accountToken(t, workerAccount, "pod-uid-issue", time.Hour)
	register := func(thumbprint string) (int, []byte) {
		return ts.req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
			map[string]string{"Authorization": "Bearer " + registrar},
			map[string]any{"pod_token": podToken, "session": "implementer-g1", "thumbprint": thumbprint})
	}
	for _, malformed := range []string{
		strings.Repeat("A", 42),
		strings.Repeat("A", 44),
		strings.Repeat("A", 42) + "=",
		strings.Repeat("A", 42) + "+",
		strings.Repeat("A", 42) + "/",
		" " + strings.Repeat("A", 42),
	} {
		status, body := register(malformed)
		if code := decode[wireError](t, body).Code; status != http.StatusBadRequest || code != "THUMBPRINT_INVALID" {
			t.Fatalf("a registration naming the thumbprint %q = %d %s, want 400 THUMBPRINT_INVALID", malformed, status, body)
		}
	}
	if rows := ts.column(t, `select pod_uid from oauth_pod_sessions`); len(rows) != 0 {
		t.Fatalf("the refused registrations wrote %v", rows)
	}
	const good = "0123456789abcdefghijklmnopqrstuvwxyzABCDE_-"
	status, body := register(good)
	if registration := decode[wirePodSession](t, body); status != http.StatusOK || registration.Thumbprint != good {
		t.Fatalf("a registration naming the thumbprint %s = %d %s, want 200 answering it back", good, status, body)
	}
}

const (
	registeredMessage = "broker: registered a pod to write under a session name"
	notAppliedMessage = "broker: a pod's session registration was not written: the registration holds a later generation"
)

type registrationRig struct {
	ts                  *testServer
	capture             *logtest.Recorder
	registrar, podToken string
	pod                 string
	seen                int
}

func newRegistrationRig(t *testing.T, pod string) *registrationRig {
	t.Helper()
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts := newTestServerWith(t, withExchangeAccounts(t, daemonAccount, workerAccount))
	return &registrationRig{
		ts: ts, capture: capture, pod: pod,
		registrar: ts.accountToken(t, daemonAccount, "", time.Hour),
		podToken:  ts.accountToken(t, workerAccount, pod, time.Hour),
	}
}

func (r *registrationRig) register(t *testing.T, fields map[string]any) {
	t.Helper()
	fields["pod_token"] = r.podToken
	status, body := r.ts.req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
		map[string]string{"Authorization": "Bearer " + r.registrar}, fields)
	if status != http.StatusOK {
		t.Fatalf("a registration of %s with %v = %d %s, want 200", r.pod, fields, status, body)
	}
}

func (r *registrationRig) logged(t *testing.T) []map[string]any {
	t.Helper()
	records := r.capture.Records()
	var found []map[string]any
	for _, record := range records[r.seen:] {
		fields := map[string]any{"level": record.Level, "msg": record.Message}
		record.Attrs(func(a slog.Attr) bool { fields[a.Key] = a.Value.Any(); return true })
		if fields["pod"] == r.pod {
			found = append(found, fields)
		}
	}
	r.seen = len(records)
	return found
}

func (r *registrationRig) loggedOnly(t *testing.T, what string, want map[string]any) {
	t.Helper()
	want["service"], want["account"], want["pod"] = "legion-daemon", workerAccount, r.pod
	if got := r.logged(t); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("%s logged %v, want exactly %v", what, got, want)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (api_test.newRegistrationRig, logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestARegistrationReplacingAKeyLogsTheKeyItReplaced(t *testing.T) {
	const kA, kB = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	rig := newRegistrationRig(t, "pod-uid-relaunched")
	rig.register(t, map[string]any{"session": "implementer-g1", "thumbprint": kA, "generation": 1})
	rig.loggedOnly(t, "the first write of implementer-g1 with kA at generation 1", map[string]any{
		"level": slog.LevelInfo, "msg": registeredMessage, "session": "implementer-g1", "registrar": daemonAccount,
		"sent_thumbprint": kA, "sent_generation": int64(1), "thumbprint": kA, "generation": int64(1),
	})

	rig.register(t, map[string]any{"session": "implementer-g1", "thumbprint": kA, "generation": 1})
	rig.loggedOnly(t, "a renewal of implementer-g1 with the key it holds, kA at generation 1", map[string]any{
		"level": slog.LevelInfo, "msg": registeredMessage, "session": "implementer-g1", "registrar": daemonAccount,
		"sent_thumbprint": kA, "sent_generation": int64(1), "thumbprint": kA, "generation": int64(1),
	})
	rig.register(t, map[string]any{"session": "implementer-g1", "thumbprint": kB, "generation": 2})
	rig.loggedOnly(t, "a write of implementer-g1 replacing kA with kB at generation 2", map[string]any{
		"level": slog.LevelInfo, "msg": registeredMessage, "session": "implementer-g1", "registrar": daemonAccount,
		"sent_thumbprint": kB, "sent_generation": int64(2), "thumbprint": kB, "generation": int64(2),
		"replaced_thumbprint": kA,
	})
	rig.register(t, map[string]any{"session": "implementer-g1", "generation": 2})
	rig.loggedOnly(t, "a write of implementer-g1 naming no key at generation 2", map[string]any{
		"level": slog.LevelInfo, "msg": registeredMessage, "session": "implementer-g1", "registrar": daemonAccount,
		"sent_thumbprint": "", "sent_generation": int64(2), "thumbprint": kB, "generation": int64(2),
	})
	rig.ts.releases(t, daemonAccount+"'s release of implementer-g1", rig.registrar, []string{"implementer-g1"}, 1, 1)
	rig.register(t, map[string]any{"session": "implementer-g1"})
	rig.loggedOnly(t, "a write of implementer-g1 naming no key and no generation, which takes the released row bound to kB whole", map[string]any{
		"level": slog.LevelInfo, "msg": registeredMessage, "session": "implementer-g1", "registrar": daemonAccount,
		"sent_thumbprint": "", "sent_generation": int64(0), "thumbprint": "", "generation": int64(0),
		"replaced_thumbprint": kB,
	})
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (api_test.newRegistrationRig, logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestARegistrationTheGenerationRuleRefusesLogsALineOfItsOwn(t *testing.T) {
	const kA, kB = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	rig := newRegistrationRig(t, "pod-uid-late")
	rig.register(t, map[string]any{"session": "implementer-g1", "thumbprint": kB, "generation": 2})
	rig.logged(t)

	rig.register(t, map[string]any{"session": "implementer-g1", "thumbprint": kA, "generation": 1})
	rig.loggedOnly(t, "a late write of implementer-g1 with kA at generation 1 after kB at generation 2", map[string]any{
		"level": slog.LevelWarn, "msg": notAppliedMessage, "session": "implementer-g1", "registrar": daemonAccount,
		"sent_thumbprint": kA, "sent_generation": int64(1), "thumbprint": kB, "generation": int64(2),
	})
}

// If this test fails because it is brittle, delete it.
func TestARegistrarRegistersAnyPodButTheOneItRunsIn(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withExchangeAccounts(t, daemonAccount, workerAccount))
	own := ts.accountToken(t, daemonAccount, "pod-uid-daemon", time.Hour)

	t.Run("the pod it runs in", func(t *testing.T) {
		status, body := ts.registerPodSession(t, own, own, "implementer-g1")
		refusal := decode[wireError](t, body)
		if status != http.StatusForbidden || refusal.Code != "POD_CALLER_IS_THE_POD" {
			t.Fatalf("a caller registering the pod it runs in = %d %s, want 403 POD_CALLER_IS_THE_POD", status, body)
		}
		if !strings.Contains(refusal.Error, "pod-uid-daemon") || !strings.Contains(refusal.Error, daemonAccount) {
			t.Fatalf("the refusal reads %q, which does not name pod pod-uid-daemon of %s", refusal.Error, daemonAccount)
		}
		if rows := ts.column(t, `select pod_uid from oauth_pod_sessions`); len(rows) != 0 {
			t.Fatalf("the refused registration wrote %v", rows)
		}
	})

	t.Run("a sibling pod of its own account", func(t *testing.T) {
		sibling := ts.accountToken(t, daemonAccount, "pod-uid-daemon-two", time.Hour)
		status, body := ts.registerPodSession(t, own, sibling, "implementer-g1")
		if registration := decode[wirePodSession](t, body); status != http.StatusOK || registration.PodUID != "pod-uid-daemon-two" {
			t.Fatalf("registering a sibling pod of %s = %d %s, want 200 naming that pod: one generation of a rollout registers the next", daemonAccount, status, body)
		}
	})

	t.Run("a pod of another account", func(t *testing.T) {
		status, body := ts.registerPodSession(t, own, ts.accountToken(t, workerAccount, "pod-uid-worker", time.Hour), "implementer-g2")
		if registration := decode[wirePodSession](t, body); status != http.StatusOK || registration.PodUID != "pod-uid-worker" || registration.Session != "implementer-g2" {
			t.Fatalf("registering a pod of %s = %d %s, want 200 naming that pod and that session", workerAccount, status, body)
		}
		if rows := ts.column(t, `select pod_uid || ' ' || session from oauth_pod_sessions order by pod_uid`); !slices.Equal(rows, []string{"pod-uid-daemon-two implementer-g1", "pod-uid-worker implementer-g2"}) {
			t.Fatalf("oauth_pod_sessions holds %v, want the two registrations the registrar wrote", rows)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestARegistrationRecordsItsPodTokensIssuerURL(t *testing.T) {
	t.Parallel()
	var enrollments *enroll.Service
	ts := newTestServerWith(t, func(d *api.Deps) { enrollments = d.Enroll })
	registrar := ts.accountToken(t, daemonAccount, "", time.Hour)
	evidence := func(session string) []string {
		return ts.column(t, `select coalesce(verified_account, 'NULL') || ' ' || coalesce(verified_issuer, 'NULL')
			from pod_session_registrars where session_name = $1`, session)
	}
	want := []string{ciphertest.ExchangeRolesAccount + " " + ts.podIssuer.URL()}
	for _, c := range []struct{ audience, session, token string }{
		{"the broker's own", "implementer-g1", ts.rolesPodToken(t, "pod-uid-broker-audience")},
		{"the registration's", "reviewer-g1", ts.audienceToken(t, ciphertest.ExchangeRolesAccount, "pod-uid-registration-audience", registrationAudience, time.Hour)},
	} {
		if status, body := ts.registerPodSession(t, registrar, c.token, c.session); status != http.StatusOK {
			t.Fatalf("registering a pod token of %s audience = %d %s, want 200", c.audience, status, body)
		}
		if got := evidence(c.session); !slices.Equal(got, want) {
			t.Errorf("the registration of a pod token of %s audience recorded %v, want %v", c.audience, got, want)
		}
	}
	enrollments.Issuers = nil
	if status, body := ts.registerPodSession(t, registrar, ts.rolesPodToken(t, "pod-uid-broker-audience"), "implementer-g1"); status != http.StatusOK {
		t.Fatalf("a registration whose issuer the broker cannot name = %d %s, want 200", status, body)
	}
	if got := evidence("implementer-g1"); !slices.Equal(got, []string{"NULL NULL"}) {
		t.Errorf("a registration whose issuer the broker cannot name left %v, want both cleared", got)
	}
}

package main

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
)

const bob = "bob@example.com"

const holdUpstreamBody = "the service behind the airlock answered"

const (
	answeredServed      = "served"
	answeredHeld        = "held"
	answeredUncheckable = "uncheckable"
	answeredNeither     = "neither"
)

type holdAnswer struct {
	outcome string
	said    string
}

type holdPlace struct {
	name     string
	wiring   string
	gated    bool
	deadline bool
	probe    func(r *holdRig, t *testing.T, p *holdPerson) holdAnswer
}

func holdPlaces() []holdPlace {
	return []holdPlace{
		{name: "a session route (POST /v1/grants/{id}/values)", wiring: "api.Deps's Hold: holdGate", gated: true, probe: (*holdRig).readGrantValues},
		{name: "a launcher route (POST /v1/enrollments)", wiring: "api.Deps's Hold: holdGate", gated: true, probe: (*holdRig).enrolUnderTheLogin},
		{name: "a token exchange (the machine login's token traded for a session's)", wiring: "exchangeConfig.Hold = holdGate", gated: true, probe: (*holdRig).tradeTheMachineToken},
		{name: "a device-code redemption", wiring: "exchangeConfig.Hold = holdGate", gated: true, probe: (*holdRig).redeemADeviceCode},
		{name: "introspection (POST /v1/oauth/introspect as Dispatch)", wiring: "exchangeConfig.Hold = holdGate", gated: true, probe: (*holdRig).introspectTheSessionToken},
		{name: "an approval-page decision", wiring: "approval.Config's Hold: holdGate", gated: true, probe: (*holdRig).decideOnThePage},
		{name: "an airlock request", wiring: "proxy.Options's Hold: holdGate", gated: true, probe: (*holdRig).askThroughTheAirlock},
		{name: "a device-code redemption of a person Dispatch answers with no deadline", wiring: "projectClient.RequireDeadline = cfg.HoldRequiresDeadline", deadline: true, probe: (*holdRig).redeemWithNoDeadline},
	}
}

const (
	adaExchangeAccount = "system:serviceaccount:example-ns:example-ada-worker"
	bobExchangeAccount = "system:serviceaccount:example-ns:example-bob-worker"
)

type holdPerson struct {
	login                       string
	deploySecret, airlockSecret string

	machineKey    *ecdsa.PrivateKey
	credential    string
	machineToken  string
	enrollment    string
	sessionKey    *ecdsa.PrivateKey
	grant         string
	proxyPassword string
	sessionToken  string
	browser       *ciphertest.Browser
}

func (p *holdPerson) local() string { return strings.Split(p.login, "@")[0] }

func (p *holdPerson) tradeSession() string { return p.local() + "-hold-session" }

type holdUpstream struct {
	*httptest.Server
	calls atomic.Int64
}

type holdRig struct {
	f               approvalFixture
	databaseURL     string
	public          *front
	frontAddr       string
	dispatch        *projectaccesstest.Server
	accessFile      string
	airlock         []string
	profiles        string
	generation      int64
	settings        []string
	booted          []string
	upstream        *holdUpstream
	client          *ciphertest.Client
	pods            podclient.Pods
	launcher        podclient.Launcher
	broker          *brokerProcess
	proxyAddr       string
	made            int
	requireDeadline bool
}

func newHoldRig(t *testing.T) *holdRig {
	t.Helper()
	r := &holdRig{f: newApprovalFixture(t), databaseURL: storetest.URL(t), public: newFront(t)}
	r.frontAddr = strings.TrimPrefix(r.public.URL, "http://")
	secret := func(slug, owner, tier, proxy, value string) string {
		tags := `"owner": "` + owner + `", "tier": "` + tier + `"`
		if proxy != "" {
			tags += `, "proxy": "` + proxy + `"`
		}
		return `{"name": "` + testSecretsPrefix + slug +
			`", "tags": {` + tags + `}, "value": "` + value + `"}`
	}
	r.f.secrets = writeTempFile(t, "memory-secrets.json", []byte(`{"secrets": [`+strings.Join([]string{
		secret("ada-deploy-key", ada, "human", "", "ada-deploy-value"),
		secret("bob-deploy-key", bob, "human", "", "bob-deploy-value"),
		secret("ada-airlock", ada, "agent", "adaairlock", "ada-airlock-value"),
		secret("bob-airlock", bob, "agent", "bobairlock", "bob-airlock-value"),
	}, ",\n")+`]}`))

	r.dispatch = projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull, bob: projectaccess.MemberFull})
	r.accessFile = writeTempFile(t, "dispatch-access-token", []byte(r.dispatch.Token+"\n"))

	r.upstream = &holdUpstream{}
	r.upstream.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r.upstream.calls.Add(1)
		_, _ = io.WriteString(w, holdUpstreamBody)
	}))
	t.Cleanup(r.upstream.Close)
	r.profiles = `{"kinds": [
		{"name": "adaairlock", "hosts": ["ada.hold.airlock.test"], "headers": ["authorization"], "ways": ["swap"]},
		{"name": "bobairlock", "hosts": ["bob.hold.airlock.test"], "headers": ["authorization"], "ways": ["swap"]}
	], "profiles": []}`
	r.airlock = append(airlockEnv(t), "BROKER_AIRLOCK_TEST_DIAL_ALLOW="+strings.TrimPrefix(r.upstream.URL, "http://"))

	r.client = ciphertest.NewClient(t, r.public.URL, r.frontAddr)
	r.client.DPoP = cipherclient.NewDPoPTransport
	r.pods = r.f.pods(t, r.public.URL)
	return r
}

func (r *holdRig) env(holdOn bool) []string {
	env := append(r.f.baseEnv(r.databaseURL, r.public.URL), r.f.signInEnv()...)
	env = append(env, r.airlock...)
	env = append(env,
		"BROKER_MACHINE_LOGIN_URL="+testMachineLoginURL,
		"BROKER_LEASE_SECONDS=3600",
		"BROKER_ACCESS_TOKEN_SECONDS=3600",
		"BROKER_EXCHANGE_K8S_AUDIENCE="+exchangeAudience,
		"BROKER_EXCHANGE_ACCOUNTS="+adaExchangeAccount+"="+project+"="+ada+" "+bobExchangeAccount+"="+project+"="+bob,
	)
	if holdOn {
		env = append(env, "BROKER_PROJECT_ACCESS_URL="+r.dispatch.URL, "BROKER_PROJECT_ACCESS_TOKEN_FILE="+r.accessFile)
	}
	if holdOn && r.requireDeadline {
		env = append(env, "BROKER_HOLD_REQUIRES_DEADLINE=true")
	}
	return env
}

func (r *holdRig) boot(t *testing.T, holdOn bool) {
	t.Helper()
	if r.broker != nil {
		r.broker.stop(t)
	}
	settings := r.env(holdOn)
	raises := r.booted != nil && !slices.Equal(settings, r.settings)
	if raises {
		r.generation++
	}
	env := append(slices.Clone(settings), "BROKER_PROFILES_FILE="+profilesFile(t, atGeneration(t, r.profiles, r.generation)), r.f.giveUp)
	if raises {
		raiseGeneration(t, r.f.served, r.booted, env)
	}
	r.settings, r.booted = settings, env
	r.broker = startBroker(t, brokerOptions{Binary: r.f.served, Env: env})
	r.public.route(t, r.broker)
	r.proxyAddr = airlockProxyAddr(t, r.broker)
	r.client.UIToken = r.f.dispatchToken(t)
	if !holdOn {
		r.broker.AwaitRecord(t, "hold of refused people", map[string]any{"state": "off", "reason": "BROKER_PROJECT_ACCESS_URL is not set"})
		return
	}
	r.broker.AwaitRecord(t, "project access check", map[string]any{"state": "on"})
	r.broker.AwaitRecord(t, "token exchange", nil)
	if lines := recordsWith(r.broker.Log(), "hold of refused people", nil); len(lines) != 0 {
		t.Fatalf("the broker booted with BROKER_PROJECT_ACCESS_URL logged %v, want no line saying the hold is off", lines)
	}
}

func (r *holdRig) name(p *holdPerson, kind string) string {
	r.made++
	return fmt.Sprintf("%s-%s-%d", p.local(), kind, r.made)
}

func (r *holdRig) equip(t *testing.T, p *holdPerson) {
	t.Helper()
	p.machineKey = ciphertest.NewSigningKey(t)
	authorization := r.client.DeviceLogin(t, p.machineKey, p.login, r.name(p, "box"))
	p.credential = r.client.ApproveMachineLogin(t, p.login, authorization.UserCode)
	token, err := r.client.DeviceToken(t, p.machineKey, authorization)
	if err != nil || token.AccessToken == "" {
		t.Fatalf("redeem %s's device code: %v, want the machine login's token pair", p.login, err)
	}
	p.machineToken = token.AccessToken
	p.enrollment, p.sessionKey = r.client.EnrollSession(t, p.machineKey, p.credential, r.name(p, "session"))
	p.grant = r.client.RequestAgentSecret(t, p.sessionKey, p.enrollment, "the hold of the compiled broker", p.airlockSecret)
	status, body := r.client.Session(t, p.sessionKey, p.enrollment, http.MethodPost, "/v1/grants/"+p.grant+"/values", nil)
	var release struct {
		Airlock *struct {
			ProxyPassword string `json:"proxy_password"`
		} `json:"airlock"`
	}
	if err := json.Unmarshal(body, &release); status != http.StatusOK || err != nil || release.Airlock == nil || release.Airlock.ProxyPassword == "" {
		t.Fatalf("%s's release of %s = %d (%v), want 200 carrying the airlock's proxy password", p.login, p.airlockSecret, status, err)
	}
	p.proxyPassword = release.Airlock.ProxyPassword
	status, answer := newLiveBroker(r.frontAddr, p.machineKey).exchange(t, machineTrade(p.machineToken, p.tradeSession(), ""))
	if p.sessionToken, _ = answer["access_token"].(string); status != http.StatusOK || p.sessionToken == "" {
		t.Fatalf("the trade of %s's machine token = %d %v %v, want 200 and a token", p.login, status, answer["error"], answer["error_description"])
	}
	p.browser = ciphertest.NewBrowser(t, r.public.URL, http.DefaultTransport, r.f.issuer)
	p.browser.SignIn(t, r.pendingRecord(t, p), ciphertest.Person(p.login))
}

func (r *holdRig) pendingRecord(t *testing.T, p *holdPerson) string {
	t.Helper()
	pod := r.pods.Enroll(r.launcher, r.name(p, "pod"), approvalPodAccount)
	reply := r.pods.Ask(pod, p.deploySecret)
	if reply.State != "pending" || reply.RecordID == nil || string(reply.Approver) != `"`+p.login+`"` {
		t.Fatalf("a pod's request for %s = %+v (approver %s), want pending on a record %s decides", p.deploySecret, reply, reply.Approver, p.login)
	}
	return *reply.RecordID
}

func (r *holdRig) heldText(person string) string {
	if r.requireDeadline {
		return "Google's Workspace Directory no longer confirms " + person + "; their credentials work again once it does"
	}
	return person + "'s credentials are held by Dispatch; they work again when " + person +
		" signs in to Dispatch, or when Dispatch can confirm " + person + " with Google again"
}

func (r *holdRig) apiAnswer(p *holdPerson, call string, status, served int, body []byte) holdAnswer {
	if status == served {
		return holdAnswer{answeredServed, fmt.Sprintf("%s answered %d", call, status)}
	}
	said := fmt.Sprintf("%s answered %d %s", call, status, strings.TrimSpace(string(body)))
	var refused errorBody
	if json.Unmarshal(body, &refused) == nil && status == http.StatusForbidden && refused.Code == "MEMBERSHIP_HELD" && refused.Error == r.heldText(p.login) {
		return holdAnswer{answeredHeld, said}
	}
	return holdAnswer{answeredNeither, said}
}

func (r *holdRig) readGrantValues(t *testing.T, p *holdPerson) holdAnswer {
	t.Helper()
	status, body := r.client.Session(t, p.sessionKey, p.enrollment, http.MethodPost, "/v1/grants/"+p.grant+"/values", nil)
	return r.apiAnswer(p, "POST /v1/grants/"+p.grant+"/values", status, http.StatusOK, body)
}

func (r *holdRig) enrolUnderTheLogin(t *testing.T, p *holdPerson) holdAnswer {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&ciphertest.NewSigningKey(t).PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	status, body := r.client.Launcher(t, p.machineKey, p.credential, http.MethodPost, "/v1/enrollments",
		map[string]any{"kind": "session", "runtime_id": r.name(p, "session"), "thumbprint": thumbprint})
	return r.apiAnswer(p, "POST /v1/enrollments", status, http.StatusCreated, body)
}

func (r *holdRig) tradeTheMachineToken(t *testing.T, p *holdPerson) holdAnswer {
	t.Helper()
	status, answer := newLiveBroker(r.frontAddr, p.machineKey).exchange(t, machineTrade(p.machineToken, p.tradeSession(), ""))
	token, _ := answer["access_token"].(string)
	description, _ := answer["error_description"].(string)
	said := fmt.Sprintf("the trade answered %d %v %q", status, answer["error"], description)
	switch {
	case status == http.StatusOK && token != "":
		return holdAnswer{answeredServed, fmt.Sprintf("the trade answered %d and a token", status)}
	case status == http.StatusBadRequest && answer["error"] == oauthwire.MembershipHeld && description == r.heldText(p.login) && token == "":
		return holdAnswer{answeredHeld, said}
	}
	return holdAnswer{answeredNeither, said}
}

func (r *holdRig) redeemADeviceCode(t *testing.T, p *holdPerson) holdAnswer {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	authorization := r.client.DeviceLogin(t, key, p.login, r.name(p, "box"))
	r.client.ApproveMachineLogin(t, p.login, authorization.UserCode)
	token, err := r.client.DeviceToken(t, key, authorization)
	if err == nil && token.AccessToken != "" {
		return holdAnswer{answeredServed, "the redemption answered a token pair"}
	}
	var refused *oauth2.RetrieveError
	if !errors.As(err, &refused) {
		return holdAnswer{answeredNeither, fmt.Sprintf("the redemption answered %v", err)}
	}
	said := fmt.Sprintf("the redemption answered %d %s %q", refused.Response.StatusCode, refused.ErrorCode, refused.ErrorDescription)
	if refused.Response.StatusCode == http.StatusBadRequest && refused.ErrorCode == oauthwire.MembershipHeld && refused.ErrorDescription == r.heldText(p.login) {
		return holdAnswer{answeredHeld, said}
	}
	return holdAnswer{answeredNeither, said}
}

func (r *holdRig) redeemWithNoDeadline(t *testing.T, p *holdPerson) holdAnswer {
	t.Helper()
	colleague := p.local() + "-unconfirmed@example.com"
	key := ciphertest.NewSigningKey(t)
	authorization := r.client.DeviceLogin(t, key, colleague, r.name(p, "box"))
	r.client.ApproveMachineLogin(t, colleague, authorization.UserCode)
	token, err := r.client.DeviceToken(t, key, authorization)
	if err == nil && token.AccessToken != "" {
		return holdAnswer{answeredServed, "the redemption of " + colleague + "'s machine login answered a token pair"}
	}
	var refused *oauth2.RetrieveError
	if !errors.As(err, &refused) {
		return holdAnswer{answeredNeither, fmt.Sprintf("the redemption of %s's machine login answered %v", colleague, err)}
	}
	said := fmt.Sprintf("the redemption of %s's machine login answered %d %s %q", colleague, refused.Response.StatusCode, refused.ErrorCode, refused.ErrorDescription)
	if refused.Response.StatusCode == http.StatusInternalServerError && refused.ErrorCode == "server_error" &&
		strings.Contains(refused.ErrorDescription, "whether Dispatch holds "+colleague+" cannot be read: Dispatch's answer that they are not held names no deadline, which this broker requires") {
		return holdAnswer{answeredUncheckable, said}
	}
	return holdAnswer{answeredNeither, said}
}

func (r *holdRig) introspectTheSessionToken(t *testing.T, p *holdPerson) holdAnswer {
	t.Helper()
	status, answer := newPlainBroker(r.frontAddr).introspect(t, p.sessionToken, r.f.dispatchToken(t))
	said := fmt.Sprintf("introspection answered %d active=%v held=%v", status, answer["active"], answer["held"])
	switch {
	case status != http.StatusOK || answer["active"] != true:
		return holdAnswer{answeredNeither, said}
	case answer["held"] == true:
		return holdAnswer{answeredHeld, said}
	}
	return holdAnswer{answeredServed, said}
}

func (r *holdRig) decideOnThePage(t *testing.T, p *holdPerson) holdAnswer {
	t.Helper()
	record := r.pendingRecord(t, p)
	form := ciphertest.DecisionForm(t, p.browser.Page(t, record).Body, record)
	if form == nil {
		t.Fatalf("the page for %s offers %s no decision", record, p.login)
	}
	res := p.browser.FromPage(t, "/approve", ciphertest.Decision(form, "approve"))
	if want := "/approve/" + record + "?decided=" + record; res.Status == http.StatusSeeOther && res.Header.Get("Location") == want {
		return holdAnswer{answeredServed, fmt.Sprintf("the decision answered %d to %s", res.Status, want)}
	}
	text := ciphertest.PageText(t, res.Body)
	said := fmt.Sprintf("the decision answered %d: %s", res.Status, text)
	if res.Status == http.StatusForbidden && strings.Contains(text, r.heldText(p.login)) {
		return holdAnswer{answeredHeld, said}
	}
	return holdAnswer{answeredNeither, said}
}

func (r *holdRig) askThroughTheAirlock(t *testing.T, p *holdPerson) holdAnswer {
	t.Helper()
	proxyURL := &url.URL{Scheme: "http", User: url.UserPassword("agent", p.proxyPassword), Host: r.proxyAddr}
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	defer transport.CloseIdleConnections()
	before := r.upstream.calls.Load()
	res, err := (&http.Client{Transport: transport, Timeout: 30 * time.Second}).Get(r.upstream.URL + "/" + p.local())
	if err != nil {
		return holdAnswer{answeredNeither, fmt.Sprintf("the request through the proxy failed: %v", err)}
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return holdAnswer{answeredNeither, fmt.Sprintf("the proxy's answer could not be read: %v", err)}
	}
	carried := r.upstream.calls.Load() - before
	said := fmt.Sprintf("the proxy answered %d %q, and carried %d requests to the service", res.StatusCode, strings.TrimSpace(string(body)), carried)
	switch {
	case res.StatusCode == http.StatusOK && string(body) == holdUpstreamBody && carried == 1:
		return holdAnswer{answeredServed, said}
	case res.StatusCode == http.StatusForbidden && strings.Contains(string(body), r.heldText(p.login)) && carried == 0:
		return holdAnswer{answeredHeld, said}
	}
	return holdAnswer{answeredNeither, said}
}

func (r *holdRig) expectAtEachPlace(t *testing.T, while string, p *holdPerson, holdsThem bool) {
	t.Helper()
	for _, place := range holdPlaces() {
		want := answeredServed
		switch {
		case place.deadline && r.requireDeadline:
			want = answeredUncheckable
		case holdsThem && place.gated:
			want = answeredHeld
		}
		got := place.probe(r, t, p)
		t.Logf("%s, %s at %s: %s", while, p.login, place.name, got.said)
		if got.outcome != want {
			t.Errorf("%s, the compiled broker %s %s at %s, want %s: %s. main.go wires this place in %s",
				while, verbOf(got.outcome), p.login, place.name, want, got.said, place.wiring)
		}
	}
}

func verbOf(outcome string) string {
	switch outcome {
	case answeredServed:
		return "served"
	case answeredHeld:
		return "held"
	case answeredUncheckable:
		return "refused as uncheckable"
	}
	return "neither served nor held"
}

func TestTheCompiledBrokerHoldsAHeldPerson(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t)
	heldAda := &holdPerson{login: ada, deploySecret: approvalSecretName, airlockSecret: "ADA_AIRLOCK"}
	servedBob := &holdPerson{login: bob, deploySecret: "BOB_DEPLOY_KEY", airlockSecret: "BOB_AIRLOCK"}

	r.boot(t, true)
	r.launcher = r.pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	r.equip(t, heldAda)
	r.equip(t, servedBob)
	for _, p := range []*holdPerson{heldAda, servedBob} {
		r.expectAtEachPlace(t, "with the hold on and Dispatch holding nobody", p, false)
	}
	if t.Failed() {
		t.Fatal("a place did not serve a person Dispatch does not hold, so what the next boot refuses would not be the hold's refusal")
	}

	r.dispatch.SetHeld(ada, true)
	r.boot(t, true)
	r.expectAtEachPlace(t, "with Dispatch holding ada", heldAda, true)
	r.expectAtEachPlace(t, "with Dispatch holding ada", servedBob, false)

	r.boot(t, false)
	asked := r.dispatch.Calls()
	r.expectAtEachPlace(t, "with BROKER_PROJECT_ACCESS_URL unset and Dispatch still holding ada", heldAda, false)
	if calls := r.dispatch.Calls() - asked; calls != 0 {
		t.Errorf("the broker with BROKER_PROJECT_ACCESS_URL unset asked the Dispatch stand-in %d times, want none", calls)
	}

	r.requireDeadline = true
	r.dispatch.SetNotHeldUntil(bob, time.Now().Add(24*time.Hour))
	r.boot(t, true)
	const deadlineBoot = "with BROKER_HOLD_REQUIRES_DEADLINE=true and Dispatch holding ada"
	r.expectAtEachPlace(t, deadlineBoot, heldAda, true)
	r.expectAtEachPlace(t, deadlineBoot, servedBob, false)
}

func TestTheCompiledBrokerKeepsProjectAnswersDuringStop(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newHoldRig(t)
	r.boot(t, true)
	r.launcher = r.pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	person := &holdPerson{login: ada, deploySecret: approvalSecretName, airlockSecret: "ADA_AIRLOCK"}
	r.equip(t, person)
	db := connectToBroker(t, r.databaseURL)
	const standing = `select not_held_until from person_standing where person = $1`
	var previous *time.Time
	testwait.Until(t, "the initial person standing to be stored", func() (string, bool) {
		err := db.QueryRow(ctx, standing, person.login).Scan(&previous)
		return fmt.Sprint(err), err == nil
	})
	deadline := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	r.dispatch.SetNotHeldUntil(person.login, deadline)
	r.boot(t, true)

	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tx.QueryRow(ctx, standing+` for update`, person.login).Scan(&previous); err != nil {
		t.Fatal(err)
	}
	if previous != nil && previous.Equal(deadline) {
		t.Fatal("the refreshed deadline was already stored before the request")
	}
	if got := r.tradeTheMachineToken(t, person); got.outcome != answeredServed {
		t.Fatalf("the request must answer before its standing is stored: %s", got.said)
	}
	testwait.Until(t, "the answered request's standing write to wait on the row lock", func() (string, bool) {
		var waiting bool
		err := tx.QueryRow(ctx, `select exists (
			select from pg_stat_activity
			where datname = current_database() and query like 'insert into person_standing %'
			and pg_backend_pid() = any(pg_blocking_pids(pid)))`).Scan(&waiting)
		return fmt.Sprintf("waiting=%t, error=%v", waiting, err), err == nil && waiting
	})

	r.broker.Terminate(t)
	r.broker.AwaitRecord(t, "broker shutting down", nil)
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	<-timer.C
	if records := recordsWith(r.broker.Log(), answer.PolicyEndedMessage, nil); len(records) != 0 {
		t.Fatalf("the broker ended its answers while the standing write was still blocked:\n%s", r.broker.Log())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r.broker.AwaitRecord(t, answer.PolicyEndedMessage, map[string]any{"all_ended": true})
	if err := r.broker.AwaitExit(t); err != nil {
		t.Fatalf("broker stop: %v\n%s", err, r.broker.Log())
	}
	var stored *time.Time
	if err := db.QueryRow(ctx, standing, person.login).Scan(&stored); err != nil || stored == nil || !stored.Equal(deadline) {
		t.Fatalf("the broker stopped with standing deadline %v, read error %v; want %v", stored, err, deadline)
	}
}

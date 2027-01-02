package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/ciphercontrol"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
)

const (
	exchangeAudience = "example-exchange"
	podAudience      = "example-pods"

	daemon  = "system:serviceaccount:legion:daemon"
	other   = "system:serviceaccount:legion:other-daemon"
	worker  = "system:serviceaccount:legion:worker"
	fixed   = "system:serviceaccount:legion:fixed"
	graces  = "system:serviceaccount:boxes:grace-box"
	adas    = "system:serviceaccount:boxes:ada-box"
	adasPod = "system:serviceaccount:pods:ada-pod"
)

var listing = map[string]string{
	"FAKE_BROKER_EXCHANGE_AUDIENCE": exchangeAudience,
	"FAKE_BROKER_POD_AUDIENCE":      podAudience,
	"FAKE_BROKER_POD_REGISTRARS":    daemon + "=" + worker + " " + daemon + "=" + daemon + " " + daemon + "=" + fixed + " " + daemon + "=" + graces + "x " + other + "=" + worker,
	"FAKE_BROKER_EXCHANGE_ACCOUNTS": daemon + "=ACME=daemon@example.com=legion-daemon:ACME " + worker + "=ACME=worker@example.com " +
		fixed + "=ACME=fixed@example.com=fixed-session " + graces + "=ACME=grace@example.com " + adas + "=ACME=ada@example.com " + adasPod + "=ACME=ADA@Example.com",
	"FAKE_BROKER_SERVICE_LOGINS":    "legion-daemon=" + daemon,
	"FAKE_BROKER_SERVICES":          "legion-worker=" + worker + " another=" + fixed,
	"FAKE_BROKER_SERVICE_ENROLLERS": "legion-daemon=legion-worker",
}

func from(environment map[string]string) func(string) string {
	return func(name string) string { return environment[name] }
}

type client struct {
	url string
	log *bytes.Buffer
}

func start(t *testing.T, environment map[string]string) client {
	t.Helper()
	read, err := readSettings(from(environment))
	if err != nil {
		t.Fatal(err)
	}
	log := &bytes.Buffer{}
	served := httptest.NewServer(newProgram(read, log))
	t.Cleanup(served.Close)
	return client{url: served.URL, log: log}
}

type answer struct {
	status int
	body   map[string]any
}

func (a answer) text(member string) string {
	value, _ := a.body[member].(string)
	return value
}

// said is the status with the refusal's word, or with nothing where the answer is none.
func (a answer) said() string {
	word := a.text("code")
	if word == "" {
		word = a.text("error")
	}
	return strings.TrimSpace(fmt.Sprintf("%d %s", a.status, word))
}

func (c client) send(t *testing.T, method, path string, header map[string]string, body string) answer {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, c.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range header {
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	encoded, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	read := answer{status: response.StatusCode}
	if len(encoded) > 0 {
		if err := json.Unmarshal(encoded, &read.body); err != nil {
			t.Fatalf("%s %s answered %d %s: %v", method, path, response.StatusCode, encoded, err)
		}
	}
	return read
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func newKey(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	key, err := ciphertest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	jkt, err := ciphertest.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return key, jkt
}

type claims map[string]any

// tokenOf is a ServiceAccount's token for audience, good for an hour, with changes made to it.
func tokenOf(t *testing.T, subject, audience, podUID string, changes claims) string {
	t.Helper()
	now := time.Now().Unix()
	said := claims{"sub": subject, "aud": []string{audience}, "iat": now, "exp": now + 3600, "jti": uuid.NewString()}
	if podUID != "" {
		said["kubernetes.io"] = claims{"pod": claims{"uid": podUID}}
	}
	maps.Copy(said, changes)
	encode := base64.RawURLEncoding.EncodeToString
	return encode([]byte(`{"alg":"RS256"}`)) + "." + encode([]byte(asJSON(t, said))) + ".unsigned"
}

func (c client) trade(t *testing.T, form url.Values, key *ecdsa.PrivateKey) answer {
	t.Helper()
	proof, err := ciphertest.SignDPoP(key, http.MethodPost, c.url+"/v1/oauth/token", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return c.send(t, http.MethodPost, "/v1/oauth/token", map[string]string{"Content-Type": "application/x-www-form-urlencoded", "DPoP": proof}, form.Encode())
}

func (c client) introspect(t *testing.T, traded answer) map[string]any {
	t.Helper()
	if traded.text("access_token") == "" {
		t.Fatalf("the trade answered %s, want a token", traded.said())
	}
	return c.send(t, http.MethodPost, "/v1/oauth/introspect",
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Authorization": "Bearer reader"},
		url.Values{"token": {traded.text("access_token")}}.Encode()).body
}

func TestTheProgramPrintsWhereItListens(t *testing.T) {
	t.Parallel()
	certificate, key := selfSigned(t)
	for name, row := range map[string]struct {
		environment map[string]string
		line        string
		scheme      string
	}{
		"http":  {map[string]string{}, `^fake broker listener on 127\.0\.0\.1:(\d+)$`, "http"},
		"https": {map[string]string{"FAKE_BROKER_TLS_CERT": certificate, "FAKE_BROKER_TLS_KEY": key}, `^fake broker listener on 127\.0\.0\.1:(\d+) \(https\)$`, "https"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			printed, stdout := io.Pipe()
			ended := make(chan error, 1)
			go func() {
				err := run(ctx, from(row.environment), stdout)
				stdout.CloseWithError(io.EOF)
				ended <- err
			}()
			lines := bufio.NewScanner(printed)
			if !lines.Scan() {
				t.Fatalf("the program ended with %v before it said where it listens", <-ended)
			}
			port := regexp.MustCompile(row.line).FindStringSubmatch(lines.Text())
			if port == nil {
				t.Fatalf("the program printed %q, want %s", lines.Text(), row.line)
			}
			insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
			response, err := insecure.Get(row.scheme + "://127.0.0.1:" + port[1] + "/healthz")
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"ok":true}` {
				t.Errorf("GET /healthz answered %d %s", response.StatusCode, body)
			}
			stop()
			if err := <-ended; err != nil {
				t.Errorf("the program that was stopped ended with %v", err)
			}
		})
	}
}

func selfSigned(t *testing.T) (certificate, key string) {
	t.Helper()
	served := httptest.NewTLSServer(http.NotFoundHandler())
	defer served.Close()
	pair := served.TLS.Certificates[0]
	encoded, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	certificate, key = filepath.Join(directory, "tls.crt"), filepath.Join(directory, "tls.key")
	for path, block := range map[string]*pem.Block{certificate: {Type: "CERTIFICATE", Bytes: pair.Certificate[0]}, key: {Type: "PRIVATE KEY", Bytes: encoded}} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return certificate, key
}

func TestTheProgramRefusesSettingsThatTheBrokerRefuses(t *testing.T) {
	t.Parallel()
	const unnamed = "system:serviceaccount:legion:default"
	for name, row := range map[string]struct {
		changes map[string]string
		want    string
	}{
		"a port that is none":                   {map[string]string{"FAKE_BROKER_PORT": "08443"}, "FAKE_BROKER_PORT"},
		"a port past the last":                  {map[string]string{"FAKE_BROKER_PORT": "65536"}, "FAKE_BROKER_PORT"},
		"a certificate with no key":             {map[string]string{"FAKE_BROKER_TLS_CERT": "tls.crt"}, "set together"},
		"no pod audience":                       {map[string]string{"FAKE_BROKER_POD_AUDIENCE": " "}, "FAKE_BROKER_POD_AUDIENCE is required"},
		"one audience for both":                 {map[string]string{"FAKE_BROKER_POD_AUDIENCE": exchangeAudience}, "must differ"},
		"a registrar of nothing":                {map[string]string{"FAKE_BROKER_POD_REGISTRARS": daemon}, "is not registrar=account"},
		"a registrar of a default account":      {map[string]string{"FAKE_BROKER_POD_REGISTRARS": daemon + "=" + unnamed}, "default account"},
		"an account with no person":             {map[string]string{"FAKE_BROKER_EXCHANGE_ACCOUNTS": worker + "=ACME"}, "is not account=PROJECT=person[=session]"},
		"an account with an empty session":      {map[string]string{"FAKE_BROKER_EXCHANGE_ACCOUNTS": worker + "=ACME=ada="}, "is not account=PROJECT=person[=session]"},
		"an account listed twice":               {map[string]string{"FAKE_BROKER_EXCHANGE_ACCOUNTS": worker + "=ACME=ada " + worker + "=ACME=eve"}, "twice"},
		"a default account":                     {map[string]string{"FAKE_BROKER_EXCHANGE_ACCOUNTS": unnamed + "=ACME=ada"}, "default account"},
		"a service of no account":               {map[string]string{"FAKE_BROKER_SERVICE_LOGINS": "legion-daemon=worker"}, "is not service="},
		"a service of a default account":        {map[string]string{"FAKE_BROKER_SERVICES": "legion-worker=" + unnamed}, "default account"},
		"an account of two services":            {map[string]string{"FAKE_BROKER_SERVICES": "legion-worker=" + worker + " another=" + worker}, "twice"},
		"an enroller of nothing":                {map[string]string{"FAKE_BROKER_SERVICE_ENROLLERS": "legion-daemon"}, "is not enroller=pod-service"},
		"an enroller that logs in as nobody":    {map[string]string{"FAKE_BROKER_SERVICE_ENROLLERS": "nobody=legion-worker"}, "no FAKE_BROKER_SERVICE_LOGINS entry"},
		"an enroller of a service with no pods": {map[string]string{"FAKE_BROKER_SERVICE_ENROLLERS": "legion-daemon=nobody"}, "no FAKE_BROKER_SERVICES entry"},
	} {
		t.Run(name, func(t *testing.T) {
			environment := maps.Clone(listing)
			maps.Copy(environment, row.changes)
			if err := run(t.Context(), from(environment), io.Discard); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Errorf("the program ended with %v, want a refusal that says %q", err, row.want)
			}
		})
	}
}

func (c client) put(t *testing.T, what, body string) {
	t.Helper()
	if got := c.send(t, http.MethodPut, "/__fixture/"+what, nil, body); got.status != http.StatusOK || got.body["ok"] != true {
		t.Fatalf("PUT /__fixture/%s answered %+v, want ok", what, got)
	}
}

// TestFixtureRowsAreServed puts in the bodies that the browser suite sends.
func TestFixtureRowsAreServed(t *testing.T) {
	t.Parallel()
	c := start(t, nil)
	approver := ciphercontrol.NewApprover(c.url, func() (string, error) { return "account", nil }, http.DefaultClient)
	const thumbprint = "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs"
	c.put(t, "pending", `[
		{"approver":"alice","record_id":"record-old","kind":"agent_secret","identifiers":["KEY"],"requested_at":"2026-09-27T00:00:00Z","reason":"","session":{"request":null,"enrollment":null},"dispatch_scopes":null},
		{"approver":"alice","record_id":"record-late","kind":"agent_secret","identifiers":["KEY"],"requested_at":"2026-09-28T00:00:00.000Z","reason":"","session":{"request":null,"enrollment":null},"dispatch_scopes":null,"expires_at":"2026-09-28T01:00:00Z","state":"expired"},
		{"approver":"bob","record_id":"record-bob","kind":"agent_secret","identifiers":["KEY"],"requested_at":"2026-09-27T00:00:00Z","reason":"","session":{"request":null,"enrollment":null},"dispatch_scopes":null}]`)
	c.put(t, "grants", `[{"listedFor":"alice","grant_id":"11111111-1111-4111-8111-111111111111","granted":"automatic","record_id":null,
		"enrollment":{"kind":"session","runtime_id":"r","operator":"alice","slot":null},"names":["KEY"],"approver":null,"decided_by":null,"expires_at":null,"created_at":"2026-09-27T00:00:00Z"}]`)
	c.put(t, "launcher-credentials", `[{"listedFor":"alice","credential_id":"cred-daemon","host":"worker-7","service":null,"subject":null,"person":null,"approved_by":"alice",
		"issued_at":"2026-09-27T00:00:00Z","expires_at":"2026-10-27T00:00:00Z","expired":false,"dispatch_scopes":null,"reason":""}]`)
	c.put(t, "signins", `[{"person":"alice","signin_id":"11111111-1111-4111-8111-111111111111","machine":"boxes@example-project.iam.gserviceaccount.com","thumbprint":"`+thumbprint+`",
		"created_at":"2026-10-28T09:00:00Z","last_used_at":"2026-11-01T18:30:00Z","approve":false}]`)
	c.put(t, "machine-logins", `[{"code":"ABCD-1234","signInId":"11111111-1111-4111-8111-111111111111","record":{"approver":"alice","decided":null,"dispatch_scopes":null,"enrollment":null,
		"expires_at":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`","identifiers":[],"kind":"person_signin_approve","lifetime_seconds":null,
		"machine_account":"boxes@example-project.iam.gserviceaccount.com","reason":"","record_id":"record-box","requested_at":"2026-09-27T00:00:00Z","rules_version":"",
		"session":{"enrollment":null,"request":null},"service":null,"state":"pending","thumbprint":"`+thumbprint+`"}}]`)

	pending, err := approver.Pending(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"pending":[{"record_id":"record-old","kind":"agent_secret","identifiers":["KEY"],"requested_at":"2026-09-27T00:00:00Z","session":{"request":null,"enrollment":null},"dispatch_scopes":null,"reason":""},` +
		`{"record_id":"record-late","kind":"agent_secret","identifiers":["KEY"],"requested_at":"2026-09-28T00:00:00Z","session":{"request":null,"enrollment":null},"state":"expired","expires_at":"2026-09-28T01:00:00Z","dispatch_scopes":null,"reason":""}]}`; strings.TrimSpace(string(pending.Body)) != want {
		t.Errorf("alice's Inbox is\n\t%s\nwant\n\t%s", pending.Body, want)
	}
	if _, err := approver.Dismiss(t.Context(), "record-late", "alice"); err != nil {
		t.Errorf("dismissing the expired row ended with %v", err)
	}
	grants, err := approver.Grants(t.Context(), "alice")
	if listed, _ := grants.Read(); err != nil || len(listed.Grants) != 1 || listed.Grants[0].Enrollment.Operator != "alice" {
		t.Errorf("alice's grants are %s, %v; want the one put in", grants.Body, err)
	}
	if _, err := approver.RevokeMachineLogin(t.Context(), "cred-daemon", "alice"); err != nil {
		t.Errorf("revoking the machine login ended with %v", err)
	}
	code := "abcd1234"
	if _, err := approver.Approve(t.Context(), "record-box", cipherwire.DecideRequest{Approver: "alice", Code: &code, Scopes: &[]string{"approve"}}, true); err != nil {
		t.Errorf("approving the box's request ended with %v", err)
	}
	if _, err := approver.Deny(t.Context(), "record-box", cipherwire.DecideRequest{Approver: "alice", Code: &code}, false); err == nil {
		t.Error("denying the box's request away from the browser was taken")
	}
	signIns, err := approver.SignIns(t.Context(), "alice")
	if listed, _ := signIns.Read(); err != nil || len(listed.SignIns) != 1 || !listed.SignIns[0].Approve {
		t.Errorf("alice's sign-ins are %s, %v; want the one put in, which then approves", signIns.Body, err)
	}
	response, err := http.Get(c.url + "/__fixture/decisions")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	decisions, _ := io.ReadAll(response.Body)
	if want := `[{"action":"approve","browserHeader":"true","recordId":"record-box","scopes":["approve"]},{"action":"deny","browserHeader":null,"recordId":"record-box","scopes":null}]`; strings.TrimSpace(string(decisions)) != want {
		t.Errorf("the decisions are\n\t%s\nwant\n\t%s", decisions, want)
	}
	c.put(t, "device-grant", `{"served":false}`)
	if capabilities, err := approver.Capabilities(t.Context()); err != nil || capabilities.DeviceGrant {
		t.Errorf("the client reads %+v, %v; want no device grant", capabilities, err)
	}
	if got := c.send(t, http.MethodPut, "/__fixture/pending", nil, `{"approver":"alice"}`); got.said() != "400 INVALID_FIXTURE" {
		t.Errorf("a fixture that is no list answered %s", got.said())
	}
	if got := c.send(t, http.MethodGet, "/v1/nothing", nil, ""); got.said() != "404 NOT_FOUND" {
		t.Errorf("a path that is none answered %s", got.said())
	}
	c.put(t, "reset", "")
	if after, err := approver.Pending(t.Context(), "alice"); err != nil || strings.TrimSpace(string(after.Body)) != `{"pending":[]}` {
		t.Errorf("after a reset alice's Inbox is %s, %v; want it empty", after.Body, err)
	}
}

func (c client) pane(t *testing.T, action, bearer, tokenType, body string) answer {
	t.Helper()
	header := map[string]string{"X-Subject-Token-Type": tokenType}
	if bearer != "" {
		header["Authorization"] = "Bearer " + bearer
	}
	return c.send(t, http.MethodPost, "/v1/oauth/exchange/pane-sessions"+action, header, body)
}

func paneBody(session, thumbprint string, generation int) string {
	return fmt.Sprintf(`{"session":%q,"thumbprint":%q,"generation":%d}`, session, thumbprint, generation)
}

func (c client) registerPane(t *testing.T, bearer, session, thumbprint string, generation int) (machine string) {
	t.Helper()
	got := c.pane(t, "", bearer, "machine", paneBody(session, thumbprint, generation))
	if got.status != http.StatusOK || got.text("machine") == "" {
		t.Fatalf("registering the pane session %s answered %s, want a machine", session, got.said())
	}
	return got.text("machine")
}

func paneTrade(machine, session string) url.Values {
	form := ciphertest.PodExchangeForm(machine, session)
	form.Set("subject_token_type", "urn:envoy:params:oauth:token-type:pane-session")
	return form
}

func (c client) holdsPane(t *testing.T, machine, session string, key *ecdsa.PrivateKey, want string) {
	t.Helper()
	if got := c.trade(t, paneTrade(machine, session), key).said(); got != want {
		t.Errorf("the trade of %s for %s answered %s, want %s", machine, session, got, want)
	}
}

func TestAPaneTradesUnderItsOwnLiveRegistrationAlone(t *testing.T) {
	t.Parallel()
	c := start(t, nil)
	key, jkt := newKey(t)
	otherKey, otherJKT := newKey(t)
	bearer := uuid.NewString()
	registered := c.pane(t, "", bearer, "machine", paneBody("pane-1", jkt, 3))
	machine := registered.text("machine")
	ends, err := time.Parse(time.RFC3339, registered.text("expires_at"))
	if registered.text("session") != "pane-1" || registered.text("thumbprint") != jkt || registered.body["generation"] != 3.0 || err != nil ||
		time.Until(ends) < 23*time.Hour || strings.Contains(machine, bearer) || machine == "" {
		t.Fatalf("the registration answered %+v, want the row for a day, under a name that shows no bearer", registered)
	}
	traded := c.introspect(t, c.trade(t, paneTrade(machine, "pane-1"), key))
	if traded["session"] != "pane-1" || traded["jkt"] != jkt || traded["scope"] != nil || traded["person"] != operator || traded["project_scope"] != "named" {
		t.Errorf("the pane's token is %+v, want its session's own", traded)
	}
	for member, value := range map[string]string{"scope": "read", "actor_token": "an-actor"} {
		asks := func(session string, key *ecdsa.PrivateKey) string {
			form := paneTrade(machine, session)
			form.Set(member, value)
			if member == "actor_token" {
				form.Set("actor_token_type", "urn:ietf:params:oauth:token-type:access_token")
			}
			return c.trade(t, form, key).said()
		}
		if own, otherKeys, otherName := asks("pane-1", key), asks("pane-1", otherKey), asks("pane-2", key); own != "200" || otherKeys != "400 invalid_grant" || otherName != "400 invalid_grant" {
			t.Errorf("with a %s the pane's trade answered %s, another key's %s and another name's %s; want its registration to decide each", member, own, otherKeys, otherName)
		}
	}

	const refused = "400 invalid_grant"
	c.holdsPane(t, machine, "pane-1", otherKey, refused)
	c.holdsPane(t, machine, "pane-2", key, refused)
	c.holdsPane(t, machine, "legion-daemon:ACME", key, refused)
	c.holdsPane(t, bearer, "pane-1", key, refused)
	c.holdsPane(t, c.registerPane(t, uuid.NewString(), "pane-3", jkt, 1), "pane-1", key, refused)

	if lower := c.pane(t, "", bearer, "machine", paneBody("pane-1", otherJKT, 2)); lower.text("thumbprint") != jkt || lower.body["generation"] != 3.0 {
		t.Errorf("a registration of a lower generation answered %+v, want the row that it leaves", lower)
	}
	c.registerPane(t, bearer, "pane-1", otherJKT, 4)
	c.holdsPane(t, machine, "pane-1", key, refused)
	c.holdsPane(t, machine, "pane-1", otherKey, "200")

	release := func(bearer string, generation int) any {
		return c.pane(t, "/release", bearer, "machine", fmt.Sprintf(`{"session":"pane-1","generation":%d}`, generation)).body["released"]
	}
	if got := release(bearer, 3); got != 0.0 {
		t.Errorf("a release of an older generation released %v", got)
	}
	if got := release(uuid.NewString(), 9); got != 0.0 {
		t.Errorf("another machine's release released %v", got)
	}
	c.holdsPane(t, machine, "pane-1", otherKey, "200")
	if got := release(bearer, 4); got != 1.0 {
		t.Errorf("the machine's release released %v", got)
	}
	c.holdsPane(t, machine, "pane-1", otherKey, refused)
	if got := release(bearer, 4); got != 1.0 {
		t.Errorf("the same release again released %v, want the row that it ended", got)
	}
	c.registerPane(t, bearer, "pane-1", jkt, 0)
	c.holdsPane(t, machine, "pane-1", key, "200")
}

func TestAPaneSessionNameBelongsToAPerson(t *testing.T) {
	t.Parallel()
	c := start(t, listing)
	key, jkt := newKey(t)
	secondKey, secondJKT := newKey(t)
	boxes := func(account string) string { return tokenOf(t, account, podAudience, "", nil) }
	graceBox := boxes(graces)
	machine := c.registerPane(t, graceBox, "pane-1", jkt, 1)
	for who, bearer := range map[string]string{"another person's machine": boxes(adas), "a machine that nobody lists": uuid.NewString()} {
		got := c.pane(t, "", bearer, "machine", paneBody("pane-1", jkt, 9))
		if got.said() != "409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR" || strings.Contains(got.text("error"), machine) || !strings.Contains(got.text("error"), "pane-1") {
			t.Errorf("%s was answered %s %s, want a refusal that names the session and not its holder", who, got.said(), got.text("error"))
		}
	}
	second := c.registerPane(t, boxes(graces), "pane-1", secondJKT, 0)
	if second == machine {
		t.Error("two machines of one person have one name")
	}
	c.holdsPane(t, machine, "pane-1", key, "200")
	c.holdsPane(t, second, "pane-1", secondKey, "200")
	c.holdsPane(t, second, "pane-1", key, "400 invalid_grant")
	c.registerPane(t, boxes(adas), "pane-2", jkt, 1)
	c.registerPane(t, boxes(adasPod), "pane-2", jkt, 1)
	c.pane(t, "/release", graceBox, "machine", `{"session":"pane-1","generation":1}`)
	c.holdsPane(t, machine, "pane-1", key, "400 invalid_grant")
	c.holdsPane(t, second, "pane-1", secondKey, "200")
	if got := c.pane(t, "", boxes(adas), "machine", paneBody("pane-1", jkt, 9)).said(); got != "409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR" {
		t.Errorf("after the holder's release another person's machine was answered %s", got)
	}

	c.put(t, "reset", "{}")
	c.holdsPane(t, machine, "pane-1", key, "400 invalid_grant")
	c.registerPane(t, boxes(adas), "pane-1", jkt, 1)
}

func TestAPaneSessionsBodyIsRefusedAsTheBrokerRefusesIt(t *testing.T) {
	t.Parallel()
	c := start(t, nil)
	_, jkt := newKey(t)
	for name, row := range map[string]struct {
		action, bearer, tokenType, body, want string
	}{
		"no bearer":                    {"", "", "machine", paneBody("pane", jkt, 1), "401 MACHINE_TOKEN_INVALID"},
		"no subject token type":        {"", "box", "", paneBody("pane", jkt, 1), "401 MACHINE_TOKEN_INVALID"},
		"a member there is none of":    {"", "box", "machine", `{"session":"pane","thumbprint":"` + jkt + `","pane":"x"}`, "400 INVALID_REQUEST"},
		"a generation with a fraction": {"", "box", "machine", `{"session":"pane","thumbprint":"` + jkt + `","generation":1.5}`, "400 INVALID_REQUEST"},
		"no session":                   {"", "box", "machine", `{"thumbprint":"` + jkt + `"}`, "400 INVALID_REQUEST"},
		"an empty session":             {"", "box", "machine", paneBody("", jkt, 1), "400 INVALID_REQUEST"},
		"a null session":               {"", "box", "machine", `{"session":null,"thumbprint":"` + jkt + `"}`, "400 INVALID_REQUEST"},
		"a session that is a number":   {"", "box", "machine", `{"session":7,"thumbprint":"` + jkt + `"}`, "400 INVALID_REQUEST"},
		"a session with white space":   {"", "box", "machine", paneBody("a pane", jkt, 1), "400 INVALID_REQUEST"},
		"a session with a wildcard":    {"", "box", "machine", paneBody("pane-*", jkt, 1), "400 INVALID_REQUEST"},
		"a session of 201 bytes":       {"", "box", "machine", paneBody(strings.Repeat("p", 201), jkt, 1), "400 INVALID_REQUEST"},
		"a pod's prefix alone":         {"", "box", "machine", paneBody("pod/", jkt, 1), "400 INVALID_REQUEST"},
		"no thumbprint":                {"", "box", "machine", `{"session":"pane"}`, "400 INVALID_REQUEST"},
		"a null thumbprint":            {"", "box", "machine", `{"session":"pane","thumbprint":null}`, "400 INVALID_REQUEST"},
		"a thumbprint that is none":    {"", "box", "machine", paneBody("legion-daemon:ACME", "short", 1), "400 INVALID_REQUEST"},
		"a generation below 0":         {"", "box", "machine", paneBody("pane", jkt, -1), "400 INVALID_REQUEST"},
		"a daemon's session":           {"", "box", "machine", paneBody("legion-daemon:ACME", jkt, 1), "400 SESSION_INVALID"},
		"a pod's session":              {"", "box", "machine", paneBody("pod/1", jkt, 1), "400 SESSION_INVALID"},
		"a release with no bearer":     {"/release", "", "machine", `{"session":"pane"}`, "401 MACHINE_TOKEN_INVALID"},
		"a release with sessions":      {"/release", "box", "machine", `{"session":"pane","sessions":[]}`, "400 INVALID_REQUEST"},
		"a release below 0":            {"/release", "box", "machine", `{"session":"pane","generation":-1}`, "400 INVALID_REQUEST"},
		"a release of a string":        {"/release", "box", "machine", `{"session":"pane","generation":"1"}`, "400 INVALID_REQUEST"},
		"no generation":                {"", "box", "machine", `{"session":"pane","thumbprint":"` + jkt + `"}`, "200"},
		"a release of no generation":   {"/release", "box", "machine", `{"session":"unheld"}`, "200"},
		"a release with white space":   {"/release", "box", "machine", `{"session":"a pane","generation":1}`, "200"},
	} {
		t.Run(name, func(t *testing.T) {
			got := c.pane(t, row.action, row.bearer, row.tokenType, row.body)
			if got.said() != row.want {
				t.Errorf("answered %s, want %s", got.said(), row.want)
			}
			if of := strings.HasPrefix(got.text("error"), "body must be one valid JSON object: "); of != (row.want == "400 INVALID_REQUEST") {
				t.Errorf("the refusal says %q, want the body named where the body is refused and only there", got.text("error"))
			}
			if row.want == "200" && (row.action == "" && got.body["generation"] != 0.0 || row.action != "" && got.body["released"] != 0.0) {
				t.Errorf("answered %+v, want generation 0 of a registration and no row released", got.body)
			}
		})
	}
}

func TestADaemonsTradeWithNoAccountsListed(t *testing.T) {
	t.Parallel()
	c := start(t, nil)
	key, _ := newKey(t)
	token := c.introspect(t, c.trade(t, ciphertest.PodExchangeForm("unchecked", "legion-daemon:ACME"), key))
	if token["scope"] != "legion-status" || asJSON(t, token["projects"]) != `["ACME"]` || token["person"] != operator {
		t.Errorf("the daemon's token is %+v, want ACME's with legion-status", token)
	}
	if got := c.trade(t, ciphertest.PodExchangeForm("unchecked", ""), key).said(); got != "400 invalid_request" {
		t.Errorf("a trade that names no session answered %s", got)
	}
	if got := c.pod(t, "", tokenOf(t, daemon, podAudience, "", nil), "{}").said(); got != "404 NOT_FOUND" {
		t.Errorf("a pod's registration answered %s, want none served", got)
	}
}

func (c client) pod(t *testing.T, action, bearer, body string) answer {
	t.Helper()
	return c.send(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions"+action, map[string]string{"Authorization": "Bearer " + bearer}, body)
}

func podBody(token, session, thumbprint string, generation int) string {
	return fmt.Sprintf(`{"pod_token":%q,"session":%q,"thumbprint":%q,"generation":%d}`, token, session, thumbprint, generation)
}

func TestAPodTradesUnderItsRegistrationAlone(t *testing.T) {
	t.Parallel()
	c := start(t, listing)
	key, jkt := newKey(t)
	otherKey, _ := newKey(t)
	by := tokenOf(t, daemon, podAudience, "daemon-pod", nil)
	subject := func(uid string) string { return tokenOf(t, worker, exchangeAudience, uid, nil) }
	trade := func(uid, session string, key *ecdsa.PrivateKey) answer {
		return c.trade(t, ciphertest.PodExchangeForm(subject(uid), session), key)
	}

	if got := trade("pod-1", "worker-1", key); got.said() != "400 invalid_grant" || !strings.HasPrefix(got.text("error_description"), "pod_session_not_registered: ") {
		t.Errorf("an unregistered pod's trade answered %s %s", got.said(), got.text("error_description"))
	}
	registered := c.pod(t, "", by, podBody(tokenOf(t, worker, podAudience, "pod-1", nil), "worker-1", jkt, 2))
	if registered.status != http.StatusOK || registered.text("pod_uid") != "pod-1" || registered.text("session") != "worker-1" ||
		registered.text("thumbprint") != jkt || registered.body["generation"] != 2.0 {
		t.Fatalf("the registration answered %+v, want the row", registered)
	}
	if line := "fake broker: registered pod pod-1 of " + worker + " for session worker-1 by " + daemon; !strings.Contains(c.log.String(), line) {
		t.Errorf("the program printed %q, want %q", c.log, line)
	}
	token := c.introspect(t, trade("pod-1", "worker-1", key))
	if token["session"] != "worker-1" || token["person"] != "worker@example.com" || asJSON(t, token["projects"]) != `["ACME"]` || token["scope"] != nil || token["jkt"] != jkt {
		t.Errorf("the pod's token is %+v, want its session's own in ACME", token)
	}
	for name, row := range map[string]struct {
		got  answer
		want string
	}{
		"another key":          {trade("pod-1", "worker-1", otherKey), "400 invalid_grant"},
		"another pod":          {trade("pod-2", "worker-1", key), "400 invalid_grant"},
		"another session":      {trade("pod-1", "worker-2", key), "400 invalid_grant"},
		"no pod":               {trade("", "worker-1", key), "400 invalid_grant"},
		"another's fixed name": {trade("pod-1", "fixed-session", key), "400 invalid_grant"},
		"another audience":     {c.trade(t, ciphertest.PodExchangeForm(tokenOf(t, worker, podAudience, "pod-1", nil), "worker-1"), key), "400 invalid_request"},
		"an expired token":     {c.trade(t, ciphertest.PodExchangeForm(tokenOf(t, worker, exchangeAudience, "pod-1", claims{"exp": 1}), "worker-1"), key), "400 invalid_request"},
		"an unlisted account":  {c.trade(t, ciphertest.PodExchangeForm(tokenOf(t, worker+"x", exchangeAudience, "pod-1", nil), "worker-1"), key), "400 invalid_request"},
		"a token that is none": {c.trade(t, ciphertest.PodExchangeForm("none", "worker-1"), key), "400 invalid_request"},
		"a name not its own":   {c.trade(t, ciphertest.PodExchangeForm(tokenOf(t, fixed, exchangeAudience, "", nil), "worker-1"), key), "400 invalid_request"},
	} {
		if got := row.got.said(); got != row.want {
			t.Errorf("a trade with %s answered %s, want %s", name, got, row.want)
		}
	}

	if got := c.pod(t, "", tokenOf(t, other, podAudience, "", nil), podBody(tokenOf(t, worker, podAudience, "pod-3", nil), "worker-1", jkt, 9)).said(); got != "409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR" {
		t.Errorf("another registrar's registration of the name answered %s", got)
	}
	if got := c.pod(t, "/release", tokenOf(t, other, podAudience, "", nil), `{"sessions":["worker-1"]}`).body["released"]; got != 0.0 {
		t.Errorf("another registrar's release released %v", got)
	}
	if got := c.pod(t, "/release", by, `{"sessions":["worker-1","worker-1","worker-9"]}`); got.body["released"] != 1.0 || got.body["sessions"] != 2.0 {
		t.Errorf("the release answered %+v, want one registration of two names", got)
	}
	if got := trade("pod-1", "worker-1", key).said(); got != "400 invalid_grant" {
		t.Errorf("the released pod's trade answered %s", got)
	}

	daemonToken := c.introspect(t, c.trade(t, ciphertest.PodExchangeForm(tokenOf(t, daemon, exchangeAudience, "", nil), ""), key))
	if daemonToken["session"] != "legion-daemon:ACME" || daemonToken["scope"] != "legion-status" {
		t.Errorf("the daemon's token is %+v, want its fixed session's with legion-status", daemonToken)
	}
}

func TestAPodsRegistrationIsRefusedAsTheBrokerRefusesIt(t *testing.T) {
	t.Parallel()
	c := start(t, listing)
	_, jkt := newKey(t)
	by := tokenOf(t, daemon, podAudience, "daemon-pod", nil)
	pod := tokenOf(t, worker, podAudience, "pod-1", nil)
	past := claims{"iat": 1, "exp": 2}
	for name, row := range map[string]struct {
		action, bearer, body, want string
	}{
		"no bearer":                        {"", "", podBody(pod, "s", jkt, 1), "401 ACCOUNT_TOKEN_INVALID"},
		"a bearer for another audience":    {"", tokenOf(t, daemon, exchangeAudience, "", nil), podBody(pod, "s", jkt, 1), "401 ACCOUNT_TOKEN_INVALID"},
		"an expired bearer":                {"", tokenOf(t, daemon, podAudience, "", past), podBody(pod, "s", jkt, 1), "401 ACCOUNT_TOKEN_EXPIRED"},
		"a bearer that lives a day":        {"", tokenOf(t, daemon, podAudience, "", claims{"exp": time.Now().Unix() + 86400}), podBody(pod, "s", jkt, 1), "401 ACCOUNT_TOKEN_TOO_LONG_LIVED"},
		"a member there is none of":        {"", by, `{"pod_token":"` + pod + `","session":"s","pod":"x"}`, "400 INVALID_REQUEST"},
		"a pod token for another audience": {"", by, podBody(tokenOf(t, worker, exchangeAudience, "pod-1", nil), "s", jkt, 1), "401 POD_TOKEN_INVALID"},
		"an expired pod token":             {"", by, podBody(tokenOf(t, worker, podAudience, "pod-1", past), "s", jkt, 1), "401 POD_TOKEN_EXPIRED"},
		"a pod it does not register":       {"", by, podBody(tokenOf(t, adasPod, podAudience, "pod-1", nil), "s", jkt, 1), "403 POD_REGISTRAR_NOT_LISTED"},
		"its own pod":                      {"", by, podBody(tokenOf(t, daemon, podAudience, "daemon-pod", nil), "s", jkt, 1), "403 POD_CALLER_IS_THE_POD"},
		"a thumbprint that is none":        {"", by, podBody(pod, "s", "short", 1), "400 THUMBPRINT_INVALID"},
		"a generation below 0":             {"", by, podBody(pod, "s", jkt, -1), "400 GENERATION_INVALID"},
		"a token of no pod":                {"", by, podBody(tokenOf(t, worker, podAudience, "", nil), "s", jkt, 1), "400 POD_NOT_BOUND"},
		"an account not listed":            {"", by, podBody(tokenOf(t, graces+"x", podAudience, "pod-1", nil), "s", jkt, 1), "403 POD_ACCOUNT_NOT_LISTED"},
		"an account with a fixed session":  {"", by, podBody(tokenOf(t, fixed, podAudience, "pod-1", nil), "s", jkt, 1), "409 SESSION_FIXED"},
		"a session with white space":       {"", by, podBody(pod, "a session", jkt, 1), "400 SESSION_INVALID"},
		"a release of nothing":             {"/release", by, `{}`, "400 SESSIONS_INVALID"},
		"a release of null":                {"/release", by, `{"sessions":[null]}`, "400 INVALID_REQUEST"},
		"a release with no bearer":         {"/release", "", `{"sessions":["s"]}`, "401 ACCOUNT_TOKEN_INVALID"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := c.pod(t, row.action, row.bearer, row.body).said(); got != row.want {
				t.Errorf("answered %s, want %s", got, row.want)
			}
		})
	}
}

// logIn sends c a login as service that is signed for the broker at audience.
func (c client) logIn(t *testing.T, audience, token string, key *ecdsa.PrivateKey, service string) answer {
	t.Helper()
	request, err := ciphertest.SignRequest(key, audience, []ciphertest.AuthorizationDetail{{Type: ciphertest.KindLauncherCredential, Identifier: "cluster.example", Service: service}}, "", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return c.send(t, http.MethodPost, "/v1/launcher-credentials/token", nil, asJSON(t, map[string]string{"token": token, "request": request}))
}

func (c client) asLauncher(t *testing.T, credentialID string, key *ecdsa.PrivateKey, method, path, body string) answer {
	t.Helper()
	proof, err := ciphertest.SignLauncherProof(key, credentialID, method, c.url+path, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return c.send(t, method, path, map[string]string{"Proof": proof}, body)
}

func (c client) asEnrolled(t *testing.T, enrollmentID string, key *ecdsa.PrivateKey, method, path, body string) answer {
	t.Helper()
	proof, err := ciphertest.SignProof(key, enrollmentID, method, c.url+path, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return c.send(t, method, path, map[string]string{"Proof": proof}, body)
}

func TestADaemonLogsInAndEnrollsItsPods(t *testing.T) {
	t.Parallel()
	c := start(t, listing)
	launcherKey, _ := newKey(t)
	login := c.logIn(t, c.url, tokenOf(t, daemon, podAudience, "", nil), launcherKey, "legion-daemon")
	id := login.text("credential_id")
	if login.status != http.StatusOK || id == "" {
		t.Fatalf("the daemon's login answered %s, want a credential", login.said())
	}
	if again := c.logIn(t, c.url, tokenOf(t, daemon, podAudience, "", nil), launcherKey, "legion-daemon"); again.text("credential_id") != id {
		t.Errorf("the daemon's second login answered %+v, want the credential it has", again)
	}

	podKey, podJKT := newKey(t)
	pod := tokenOf(t, worker, podAudience, "pod-1", nil)
	enrolling := asJSON(t, map[string]any{"kind": "pod", "runtime_id": "pod-1", "slot": "main", "thumbprint": podJKT, "session_id": "session-1", "pod_token": pod, "claim": "acme-1"})
	enrolled := c.asLauncher(t, id, launcherKey, http.MethodPost, "/v1/enrollments", enrolling)
	enrollment := enrolled.text("enrollment_id")
	if enrolled.status != http.StatusCreated || enrollment == "" || enrolled.text("slot") != "main" || enrolled.text("lease_expires_at") == "" {
		t.Fatalf("the enrollment answered %d %+v, want it made", enrolled.status, enrolled.body)
	}
	if again := c.asLauncher(t, id, launcherKey, http.MethodPost, "/v1/enrollments", enrolling); again.status != http.StatusOK || again.text("enrollment_id") != enrollment {
		t.Errorf("the same enrollment again answered %+v, want the one it has", again)
	}

	self := c.asEnrolled(t, enrollment, podKey, http.MethodGet, "/v1/enrollments/self", "")
	if self.text("enrollment_id") != enrollment || self.text("kind") != "pod" || asJSON(t, self.body["grants"]) != "[]" || asJSON(t, self.body["projects"]) != "[]" || self.body["operator"] != nil {
		t.Errorf("the pod reads itself as %+v", self)
	}
	for _, body := range []string{"", "{}", asJSON(t, map[string]string{"pod_token": pod})} {
		if renewed := c.asEnrolled(t, enrollment, podKey, http.MethodPost, "/v1/enrollments/"+enrollment+"/renew", body); renewed.text("lease_expires_at") == "" {
			t.Errorf("a renewal with %q answered %s, want a lease", body, renewed.said())
		}
	}
	carried := c.asLauncher(t, id, launcherKey, http.MethodPost, "/v1/enrollments/carried", `{"session_ids":["session-1","session-2"]}`)
	rows, _ := carried.body["carried"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["session_id"] != "session-1" || rows[0].(map[string]any)["enrollment_id"] != enrollment || rows[0].(map[string]any)["state"] != "live" {
		t.Errorf("the carried enrollments are %+v, want session-1's alone", carried)
	}

	for name, row := range map[string]struct {
		got  answer
		want string
	}{
		"a login of another account": {c.logIn(t, c.url, tokenOf(t, worker, podAudience, "", nil), launcherKey, "legion-daemon"), "403 ACCOUNT_NOT_LISTED"},
		"a login as another service": {c.logIn(t, c.url, tokenOf(t, daemon, podAudience, "", nil), launcherKey, "another"), "403 ACCOUNT_NOT_LISTED"},
		"a login for another broker": {c.logIn(t, "http://elsewhere.example", tokenOf(t, daemon, podAudience, "", nil), launcherKey, "legion-daemon"), "400 REQUEST_INVALID"},
		"another runtime key":        {c.asLauncher(t, id, launcherKey, http.MethodPost, "/v1/enrollments", strings.Replace(enrolling, podJKT, "another", 1)), "409 ALREADY_ENROLLED"},
		"another pod":                {c.asLauncher(t, id, launcherKey, http.MethodPost, "/v1/enrollments", strings.Replace(enrolling, `"runtime_id":"pod-1"`, `"runtime_id":"pod-2"`, 1)), "403 POD_IDENTITY_MISMATCH"},
		"a pod it does not launch": {c.asLauncher(t, id, launcherKey, http.MethodPost, "/v1/enrollments",
			strings.Replace(enrolling, pod, tokenOf(t, fixed, podAudience, "pod-1", nil), 1)), "403 POD_NOT_LAUNCHED"},
		"a kind there is none of":    {c.asLauncher(t, id, launcherKey, http.MethodPost, "/v1/enrollments", `{"kind":"box","runtime_id":"r","thumbprint":"t"}`), "400 INVALID_KIND"},
		"a session's slot":           {c.asLauncher(t, id, launcherKey, http.MethodPost, "/v1/enrollments", `{"kind":"session","runtime_id":"r","thumbprint":"t","slot":"main"}`), "400 INVALID_SLOT"},
		"a session's claim":          {c.asLauncher(t, id, launcherKey, http.MethodPost, "/v1/enrollments", `{"kind":"session","runtime_id":"r","thumbprint":"t","claim":"acme-1"}`), "400 INVALID_CLAIM"},
		"a person's session":         {c.asLauncher(t, id, launcherKey, http.MethodPost, "/v1/enrollments", `{"kind":"session","runtime_id":"r","thumbprint":"t","operator":"ada"}`), "403 OPERATOR_MISMATCH"},
		"another launcher's key":     {c.asLauncher(t, id, podKey, http.MethodPost, "/v1/enrollments", enrolling), "401 LAUNCHER_INVALID"},
		"a session's proof":          {c.asEnrolled(t, enrollment, podKey, http.MethodPost, "/v1/enrollments", enrolling), "401 LAUNCHER_INVALID"},
		"no sessions":                {c.asLauncher(t, id, launcherKey, http.MethodPost, "/v1/enrollments/carried", `{"session_ids":[]}`), "400 INVALID_SESSION_IDS"},
		"a launcher's proof":         {c.asLauncher(t, id, launcherKey, http.MethodGet, "/v1/enrollments/self", ""), "401 PROOF_INVALID"},
		"another's renewal":          {c.asEnrolled(t, enrollment, podKey, http.MethodPost, "/v1/enrollments/"+uuid.NewString()+"/renew", ""), "403 NOT_YOURS"},
		"a renewal of no id":         {c.asEnrolled(t, enrollment, podKey, http.MethodPost, "/v1/enrollments/none/renew", ""), "400 ENROLLMENT_ID_INPUT"},
		"a renewal that is no JSON":  {c.asEnrolled(t, enrollment, podKey, http.MethodPost, "/v1/enrollments/"+enrollment+"/renew", "{"), "400 INVALID_RENEWAL"},
		"a renewal's unknown field":  {c.asEnrolled(t, enrollment, podKey, http.MethodPost, "/v1/enrollments/"+enrollment+"/renew", `{"lease":1}`), "400 INVALID_RENEWAL"},
		"a renewal with another key": {c.asEnrolled(t, enrollment, launcherKey, http.MethodPost, "/v1/enrollments/"+enrollment+"/renew", ""), "401 PROOF_INVALID"},
		"a launcher's renewal":       {c.asLauncher(t, id, launcherKey, http.MethodPost, "/v1/enrollments/"+enrollment+"/renew", ""), "401 PROOF_INVALID"},
		"an id that is none":         {c.asLauncher(t, id, launcherKey, http.MethodDelete, "/v1/enrollments/none", ""), "400 ENROLLMENT_ID_INPUT"},
	} {
		if got := row.got.said(); got != row.want {
			t.Errorf("%s was answered %s, want %s", name, got, row.want)
		}
	}

	if ended := c.asLauncher(t, id, launcherKey, http.MethodDelete, "/v1/enrollments/"+enrollment, ""); ended.status != http.StatusNoContent {
		t.Errorf("ending the enrollment answered %s, want 204", ended.said())
	}
	for name, row := range map[string]struct{ method, path, want string }{
		"a renewal of an enrollment that ended": {http.MethodPost, "/v1/enrollments/" + enrollment + "/renew", "401 ENROLLMENT_NOT_LIVE"},
		"a read of an enrollment that ended":    {http.MethodGet, "/v1/enrollments/self", "401 PROOF_INVALID"},
	} {
		// The helper enrolls again only where the words say "not live".
		if got := c.asEnrolled(t, enrollment, podKey, row.method, row.path, ""); got.said() != row.want || !strings.Contains(got.text("error"), "not live") {
			t.Errorf("%s was answered %s %q, want %s and that it is not live", name, got.said(), got.text("error"), row.want)
		}
	}
}

func TestAProofIsTakenOnce(t *testing.T) {
	t.Parallel()
	c := start(t, listing)
	key, _ := newKey(t)
	id := c.logIn(t, c.url, tokenOf(t, daemon, podAudience, "", nil), key, "legion-daemon").text("credential_id")
	proof, err := ciphertest.SignLauncherProof(key, id, http.MethodPost, c.url+"/v1/enrollments/carried", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for range 2 {
		said = append(said, c.send(t, http.MethodPost, "/v1/enrollments/carried", map[string]string{"Proof": proof}, `{"session_ids":["s"]}`).said())
	}
	if !slices.Equal(said, []string{"200", "401 LAUNCHER_INVALID"}) {
		t.Errorf("one proof sent twice was answered %v, want it taken once", said)
	}
}

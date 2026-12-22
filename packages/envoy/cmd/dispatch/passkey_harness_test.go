package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	passkeyOrigin       = "http://dispatch.localhost"
	passkeyServedOrigin = "http://served.localhost"
	passkeyAdmin        = "admin@example.com"
	passkeySigningKey   = "passkey-process-test-signing-key"
	passkeyCeremonyName = "dispatch_passkey_ceremony"
)

// passkeyHarness uses HTTP for every sign-in and administration step. SQL only arranges stored
// boundary states and reads what this process's own database committed.
type passkeyHarness struct {
	database *store.Store
	process  *dispatchProcess
	issuer   *oidctest.Issuer
	admin    *http.Cookie
}

func newPasskeyIssuer(t *testing.T) *oidctest.Issuer {
	t.Helper()
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "passkey-google"), cookieClientID, cookieClientSecret,
		passkeyOrigin+"/auth/callback", passkeyServedOrigin+"/auth/callback")
	return issuer
}

func startPasskeyProcess(t *testing.T, database *store.Store, issuer *oidctest.Issuer, domain string, overrides map[string]string) *dispatchProcess {
	t.Helper()
	env := map[string]string{
		"DISPATCH_IDENTITY":                     "cookie",
		"DISPATCH_SIGNIN_ISSUER":                issuer.URL(),
		"DISPATCH_SIGNIN_CLIENT_ID":             cookieClientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET":         cookieClientSecret,
		"DISPATCH_SIGNIN_DOMAIN":                domain,
		"DISPATCH_TEST_HOOKS":                   "1",
		"DISPATCH_TEST_SIGNIN_DOMAIN_ISSUER":    "1",
		"DISPATCH_TEST_PASSKEY_LINKS_AVAILABLE": "1",
		"DISPATCH_ADMINS":                       passkeyAdmin,
		"DISPATCH_INSECURE_COOKIE":              "1",
		"DISPATCH_SERVER_URL":                   passkeyOrigin,
		"DISPATCH_SERVED_ORIGINS":               passkeyServedOrigin,
	}
	maps.Copy(env, overrides)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		SigningKey: passkeySigningKey, Env: env, Without: []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"},
	})
	process.waitHealthy(t)
	return process
}

func newPasskeyHarness(t *testing.T) *passkeyHarness {
	t.Helper()
	return newPasskeyHarnessWith(t, nil)
}

// newPasskeyHarnessWith is newPasskeyHarness with overrides added to the process's environment, as
// startPasskeyProcess adds them.
func newPasskeyHarnessWith(t *testing.T, overrides map[string]string) *passkeyHarness {
	t.Helper()
	h := &passkeyHarness{database: storetest.Open(t), issuer: newPasskeyIssuer(t)}
	h.process = startPasskeyProcess(t, h.database, h.issuer, "example.com", overrides)
	h.admin = signInWithGoogle(t, h.process, h.issuer, passkeyAdmin, "example.com")
	return h
}

func (h *passkeyHarness) restart(t *testing.T, domain string, overrides map[string]string) {
	t.Helper()
	h.process.Terminate(t)
	h.process.WaitExit(t, "SIGTERM")
	h.process = startPasskeyProcess(t, h.database, h.issuer, domain, overrides)
}

// passkeyRequest sends the Host and Origin of a browser at origin over the process's real socket.
// It never follows redirects, so a sign-in's Set-Cookie stays on the answer being checked.
func passkeyRequest(t *testing.T, process *dispatchProcess, origin, method, path, body string, session *http.Cookie, bearer, key string) httpAnswer {
	t.Helper()
	header := http.Header{}
	if bearer != "" {
		header.Set("Authorization", "Bearer "+bearer)
	}
	if key != "" {
		header.Set("Idempotency-Key", key)
	}
	return passkeyRequestWith(t, process, origin, method, path, body, session, header)
}

// passkeyRequestWith is passkeyRequest with the credential and key headers header names, such as a
// broker token's DPoP presentation and its proof.
func passkeyRequestWith(t *testing.T, process *dispatchProcess, origin, method, path, body string, session *http.Cookie, header http.Header) httpAnswer {
	t.Helper()
	public, err := url.Parse(origin)
	if err != nil || public.Host == "" {
		t.Fatalf("request origin %q: %v", origin, err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, process.url(path), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Host = public.Host
	request.Header.Set("Origin", origin)
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	request.Header.Set("Content-Type", "application/json")
	for name, values := range header {
		request.Header[name] = values
	}
	if session != nil {
		request.AddCookie(session)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s at %s: %v", method, path, origin, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return httpAnswer{status: response.StatusCode, header: response.Header, body: answer}
}

func requirePasskeyStatus(t *testing.T, answer httpAnswer, status int, code string) {
	t.Helper()
	if answer.status != status || answer.code() != code {
		t.Fatalf("answered %s, want %d %s", answer, status, code)
	}
}

func passkeyCookie(t *testing.T, answer httpAnswer, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range (&http.Response{Header: answer.header}).Cookies() {
		if cookie.Name == name && cookie.Value != "" && cookie.MaxAge >= 0 {
			return cookie
		}
	}
	t.Fatalf("answer %s set no live %s cookie: %v", answer, name, answer.header.Values("Set-Cookie"))
	return nil
}

func requireNoPasskeySession(t *testing.T, answer httpAnswer) {
	t.Helper()
	for _, cookie := range (&http.Response{Header: answer.header}).Cookies() {
		if cookie.Name == "dsession" || cookie.Name == "__Host-dsession" {
			t.Errorf("a refusal set a session cookie: %v", answer.header.Values("Set-Cookie"))
		}
	}
}

// signInWithGoogle walks the real code flow with the claims Google's domain rule reads. The
// log and whoami assertion precede every passkey operation in a member-settlement row.
func signInWithGoogle(t *testing.T, process *dispatchProcess, issuer *oidctest.Issuer, email, hd string) *http.Cookie {
	t.Helper()
	issuer.SignInAs(map[string]any{
		"sub": "google-" + email, "email": email, "email_verified": true, "hd": hd,
	})
	started := passkeyRequest(t, process, passkeyOrigin, http.MethodGet, "/auth/start", "", nil, "", "")
	requirePasskeyStatus(t, started, http.StatusFound, "")
	state := passkeyCookie(t, started, "dispatch_oauth_state")
	code, returned := issuer.Authorize(t, started.header.Get("Location"))
	callback := passkeyRequest(t, process, passkeyOrigin, http.MethodGet,
		"/auth/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(returned), "", state, "", "")
	requirePasskeyStatus(t, callback, http.StatusFound, "")
	session := passkeyCookie(t, callback, "dsession")
	person := readPasskeyWhoami(t, process, passkeyOrigin, session)
	if person.Login != email || person.Kind != "user" {
		t.Fatalf("Google signed in as %+v, want user %s", person, email)
	}
	t.Logf("Google code flow and GET /auth/whoami succeeded for %s before the next passkey request", email)
	return session
}

type passkeyWhoami struct {
	Login string `json:"login"`
	Kind  string `json:"kind"`
}

func readPasskeyWhoami(t *testing.T, process *dispatchProcess, origin string, session *http.Cookie) passkeyWhoami {
	t.Helper()
	var answer httpAnswer
	// The page retries this one refusal while the event horizon is being proved; no other
	// status is retried, so authentication and membership failures remain immediate failures.
	testwait.Until(t, "the authenticated page's event head", func() (httpAnswer, bool) {
		answer = passkeyRequest(t, process, origin, http.MethodGet, "/auth/whoami", "", session, "", "")
		return answer, answer.code() != "EVENT_HEAD_UNAVAILABLE"
	})
	requirePasskeyStatus(t, answer, http.StatusOK, "")
	var person passkeyWhoami
	if err := json.Unmarshal(answer.body, &person); err != nil {
		t.Fatal(err)
	}
	return person
}

// passkeyHost is the host of origin: the relying party a ceremony at that origin names.
func passkeyHost(origin string) string {
	parsed, err := url.Parse(origin)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

func (h *passkeyHarness) write(t *testing.T, method, path string, body any, status int) httpAnswer {
	t.Helper()
	answer := passkeyRequest(t, h.process, passkeyOrigin, method, path, encodedBody(t, body), h.admin, "", uuid.NewString())
	requirePasskeyStatus(t, answer, status, "")
	return answer
}

func (h *passkeyHarness) registerMember(t *testing.T, email, kind string) {
	t.Helper()
	h.write(t, http.MethodPut, "/api/v2/members/"+url.PathEscape(email), map[string]any{"member_kind": kind}, http.StatusOK)
}

func (h *passkeyHarness) createProject(t *testing.T, key, owner string) {
	t.Helper()
	h.write(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": key, "name": key}, http.StatusCreated)
	if owner != "" && owner != passkeyAdmin {
		h.write(t, http.MethodPut, "/api/v2/projects/"+key+"/access", map[string]any{"owner": owner}, http.StatusOK)
	}
}

func (h *passkeyHarness) invite(t *testing.T, project, email string) {
	t.Helper()
	h.write(t, http.MethodPut, "/api/v2/projects/"+project+"/access/persons/"+url.PathEscape(email), nil, http.StatusOK)
}

type passkeyAgentToken struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

func (h *passkeyHarness) mintToken(t *testing.T, session *http.Cookie, name string, scopes, projects []string) passkeyAgentToken {
	t.Helper()
	body := map[string]any{"name": name}
	if scopes != nil {
		body["scopes"] = scopes
	}
	if projects != nil {
		body["projects"] = projects
	}
	answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, "/api/v2/me/agent-tokens", encodedBody(t, body), session, "", uuid.NewString())
	requirePasskeyStatus(t, answer, http.StatusCreated, "")
	var token passkeyAgentToken
	if err := json.Unmarshal(answer.body, &token); err != nil || token.ID == "" || token.Token == "" {
		t.Fatalf("mint answered %s, want a token id and its secret: %v", answer, err)
	}
	return token
}

type passkeyLink struct {
	Link      string    `json:"link"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (h *passkeyHarness) makeLink(t *testing.T, email, origin string) passkeyLink {
	t.Helper()
	answer := passkeyRequest(t, h.process, origin, http.MethodPost, passkeyLinkPath(email), "{}", h.admin, "", uuid.NewString())
	requirePasskeyStatus(t, answer, http.StatusCreated, "")
	var link passkeyLink
	if err := json.Unmarshal(answer.body, &link); err != nil || link.ExpiresAt.IsZero() {
		t.Fatalf("mint did not return a link with expiry: %v", err)
	}
	parsed, err := url.Parse(link.Link)
	if err != nil || parsed.Scheme+"://"+parsed.Host != passkeyOrigin || parsed.Path != "/enroll" || parsed.RawQuery != "" {
		t.Fatal("mint did not return the canonical /enroll address")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(parsed.Fragment)
	if err != nil || len(decoded) != 32 || base64.RawURLEncoding.EncodeToString(decoded) != parsed.Fragment {
		t.Fatal("mint token is not 32 bytes of unpadded base64url")
	}
	return link
}

// beginPasskey and finishPasskey keep the ceremony cookie separate from a browser session. A
// caller can retain it to test a replay or send it to another process over the same database.
func beginPasskey(t *testing.T, process *dispatchProcess, origin, kind, body string) (httpAnswer, *http.Cookie) {
	t.Helper()
	answer := passkeyRequest(t, process, origin, http.MethodPost, "/auth/passkey/"+kind+"/begin", body, nil, "", "")
	requirePasskeyStatus(t, answer, http.StatusOK, "")
	return answer, passkeyCookie(t, answer, passkeyCeremonyName)
}

func finishPasskey(t *testing.T, process *dispatchProcess, origin, kind string, body []byte, ceremony *http.Cookie) httpAnswer {
	t.Helper()
	return passkeyRequest(t, process, origin, http.MethodPost, "/auth/passkey/"+kind+"/finish", string(body), ceremony, "", "")
}

func (h *passkeyHarness) enroll(t *testing.T, email string, link passkeyLink, origin string) (*virtualAuthenticator, *http.Cookie) {
	t.Helper()
	begin, ceremony := beginPasskey(t, h.process, origin, "register", enrollmentBody(t, link))
	options := readCeremonyOptions(t, begin.body)
	public, _ := url.Parse(origin)
	if options.Email != email || options.PublicKey.User.Name != email || options.PublicKey.RP.ID != public.Hostname() ||
		options.PublicKey.AuthenticatorSelection.ResidentKey != "required" || options.PublicKey.AuthenticatorSelection.UserVerification != "required" || options.PublicKey.Attestation != "none" {
		t.Fatalf("enrollment options %s do not require a discoverable, verified credential of %s at %s", begin.body, email, origin)
	}
	device := newVirtualAuthenticator(t, public.Hostname(), origin)
	finish := finishPasskey(t, h.process, origin, "register", device.register(t, begin.body), ceremony)
	requirePasskeyStatus(t, finish, http.StatusOK, "")
	var signedIn passkeyWhoami
	if err := json.Unmarshal(finish.body, &signedIn); err != nil || signedIn.Login != email {
		t.Fatalf("enrollment finish %s, want login %s: %v", finish, email, err)
	}
	return device, passkeyCookie(t, finish, "dsession")
}

func (h *passkeyHarness) login(t *testing.T, device *virtualAuthenticator, origin string) *http.Cookie {
	t.Helper()
	begin, ceremony := beginPasskey(t, h.process, origin, "login", "{}")
	finish := finishPasskey(t, h.process, origin, "login", device.assert(t, begin.body), ceremony)
	requirePasskeyStatus(t, finish, http.StatusOK, "")
	return passkeyCookie(t, finish, "dsession")
}

func (h *passkeyHarness) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := h.database.Pool.Exec(testwait.Context(t), query, args...); err != nil {
		t.Fatalf("arrange this process's database: %v", err)
	}
}

func (h *passkeyHarness) count(t *testing.T, table, email string) int64 {
	t.Helper()
	column := "email"
	if table == "user_sessions" {
		column = "login"
	}
	query := "select count(*) from " + table
	var args []any
	if email != "" {
		query += " where " + column + " = $1"
		args = append(args, email)
	}
	var count int64
	if err := h.database.Pool.QueryRow(testwait.Context(t), query, args...).Scan(&count); err != nil {
		t.Fatalf("count %s on this process's database: %v", table, err)
	}
	return count
}

func (h *passkeyHarness) ageLink(t *testing.T, email string, age time.Duration) {
	t.Helper()
	h.exec(t, `update passkey_links set made_at = now() - $2::interval,
		expires_at = now() - $2::interval + interval '7 days' where email = $1`, email, fmt.Sprintf("%f seconds", age.Seconds()))
}

func (h *passkeyHarness) ageConfirmation(t *testing.T, email string, age time.Duration) {
	t.Helper()
	h.exec(t, `update passkey_accounts set confirmed_at = now() - $2::interval where email = $1`, email, fmt.Sprintf("%f seconds", age.Seconds()))
}

func (h *passkeyHarness) setSignCount(t *testing.T, device *virtualAuthenticator, count uint32) {
	t.Helper()
	h.exec(t, `update passkeys set sign_count = $2 where credential_id = $1`, device.id, int64(count))
}

func (h *passkeyHarness) generation(t *testing.T, email string) int64 {
	t.Helper()
	var generation int64
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select generation from user_sessions where login = $1`, email).Scan(&generation); err != nil {
		t.Fatalf("read %s's session generation: %v", email, err)
	}
	return generation
}

// linkToken is the token link carries in its fragment, as the /enroll page sends it, and the 32
// bytes it decodes to, whose SHA-256 is all Dispatch may store of it.
func linkToken(t *testing.T, link passkeyLink) (string, []byte) {
	t.Helper()
	parsed, err := url.Parse(link.Link)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parsed.Fragment)
	if err != nil {
		t.Fatalf("link fragment %q: %v", parsed.Fragment, err)
	}
	return parsed.Fragment, raw
}

// enrollmentBody is the body of the register begin the /enroll page sends for link.
func enrollmentBody(t *testing.T, link passkeyLink) string {
	t.Helper()
	token, _ := linkToken(t, link)
	return encodedBody(t, map[string]string{"token": token})
}

// requirePasskeyRefusal requires answer to be the refusal status and code with no session cookie
// and no live ceremony cookie: a refused ceremony signs nobody in and starts no ceremony.
func requirePasskeyRefusal(t *testing.T, answer httpAnswer, status int, code string) {
	t.Helper()
	requirePasskeyStatus(t, answer, status, code)
	requireNoPasskeySession(t, answer)
	for _, cookie := range (&http.Response{Header: answer.header}).Cookies() {
		if cookie.Name == passkeyCeremonyName && cookie.Value != "" && cookie.MaxAge >= 0 {
			t.Errorf("the refusal set a live ceremony cookie: %v", answer.header.Values("Set-Cookie"))
		}
	}
}

// linkUsed reports whether the row of link records it used.
func (h *passkeyHarness) linkUsed(t *testing.T, link passkeyLink) bool {
	t.Helper()
	_, raw := linkToken(t, link)
	digest := sha256.Sum256(raw)
	var used bool
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select coalesce(bool_or(used_at is not null), false)
		from passkey_links where token_sha256 = $1`, digest[:]).Scan(&used); err != nil {
		t.Fatalf("read whether the link was used: %v", err)
	}
	return used
}

// requireNothingEnrolled requires a person who never enrolled to hold no passkey and no passkey
// account after refused ceremonies, and link to stand unused.
func (h *passkeyHarness) requireNothingEnrolled(t *testing.T, email string, link passkeyLink) {
	t.Helper()
	if passkeys, accounts := h.count(t, "passkeys", email), h.count(t, "passkey_accounts", email); passkeys != 0 || accounts != 0 {
		t.Errorf("%s holds %d passkeys and %d passkey accounts after the refusal, want none", email, passkeys, accounts)
	}
	if h.linkUsed(t, link) {
		t.Errorf("a refused ceremony spent %s's link", email)
	}
}

// unusedLinks is how many links of email no enrollment used.
func (h *passkeyHarness) unusedLinks(t *testing.T, email string) int64 {
	t.Helper()
	var count int64
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select count(*) from passkey_links
		where email = $1 and used_at is null`, email).Scan(&count); err != nil {
		t.Fatalf("count %s's unused links: %v", email, err)
	}
	return count
}

// confirmedAt is the confirmation of email's passkey account as the database writes it, "" while
// it is cleared or the email holds no account.
func (h *passkeyHarness) confirmedAt(t *testing.T, email string) string {
	t.Helper()
	var confirmed string
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select coalesce((select confirmed_at::text
		from passkey_accounts where email = $1), '')`, email).Scan(&confirmed); err != nil {
		t.Fatalf("read %s's passkey confirmation: %v", email, err)
	}
	return confirmed
}

// signCount is the counter stored for device's passkey.
func (h *passkeyHarness) signCount(t *testing.T, device *virtualAuthenticator) int64 {
	t.Helper()
	var count int64
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select sign_count from passkeys where credential_id = $1`, device.id).Scan(&count); err != nil {
		t.Fatalf("read the passkey's stored counter: %v", err)
	}
	return count
}

// requireSessionEnded requires session to be refused as nobody's, as a session whose generation
// has passed is.
func (h *passkeyHarness) requireSessionEnded(t *testing.T, session *http.Cookie) {
	t.Helper()
	answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodGet, "/auth/whoami", "", session, "", "")
	requirePasskeyStatus(t, answer, http.StatusUnauthorized, "NO_IDENTITY")
}

// uninvite takes email off the access list of project.
func (h *passkeyHarness) uninvite(t *testing.T, project, email string) {
	t.Helper()
	h.write(t, http.MethodDelete, "/api/v2/projects/"+project+"/access/persons/"+url.PathEscape(email), nil, http.StatusOK)
}

type passkeyInvitation struct {
	name     string
	invite   func(t *testing.T, h *passkeyHarness, email string)
	withdraw func(t *testing.T, h *passkeyHarness, email string)
}

func passkeyInvitations() []passkeyInvitation {
	return []passkeyInvitation{
		{
			name: "taken_off_the_list",
			invite: func(t *testing.T, h *passkeyHarness, email string) {
				h.createProject(t, "INVITED", passkeyAdmin)
				h.invite(t, "INVITED", email)
			},
			withdraw: func(t *testing.T, h *passkeyHarness, email string) { h.uninvite(t, "INVITED", email) },
		},
	}
}

// passkeyRefusedCaller is a caller an admin route refuses, sending one request as that caller, and
// the refusal it answers.
type passkeyRefusedCaller struct {
	name   string
	send   func(t *testing.T, method, path string) httpAnswer
	status int
	code   string
}

// refusedAdminCallers are callers that are no admin, made on the harness's process: no
// credential; a Workspace member; a Workspace member who owns the project OWNED; and the admin's
// own personal token, which holds person and not approve.
func (h *passkeyHarness) refusedAdminCallers(t *testing.T) []passkeyRefusedCaller {
	t.Helper()
	member := signInWithGoogle(t, h.process, h.issuer, "member@example.com", "example.com")
	owner := signInWithGoogle(t, h.process, h.issuer, "owner@example.com", "example.com")
	h.createProject(t, "OWNED", "owner@example.com")
	personOnly := h.mintToken(t, h.admin, "person without approve", []string{"person"}, nil)
	as := func(session *http.Cookie, bearer string) func(*testing.T, string, string) httpAnswer {
		return func(t *testing.T, method, path string) httpAnswer {
			t.Helper()
			return passkeyRequest(t, h.process, passkeyOrigin, method, path, "{}", session, bearer, uuid.NewString())
		}
	}
	return []passkeyRefusedCaller{
		{name: "no_credential", send: as(nil, ""), status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "a_member", send: as(member, ""), status: http.StatusForbidden, code: "ADMIN_REQUIRED"},
		{name: "a_project_s_owner", send: as(owner, ""), status: http.StatusForbidden, code: "ADMIN_REQUIRED"},
		{name: "a_token_without_approve", send: as(nil, personOnly.Token), status: http.StatusForbidden, code: "OAUTH_SCOPE_REQUIRED"},
	}
}

func (h *passkeyHarness) requireMember(t *testing.T, session *http.Cookie, email, kind string) {
	t.Helper()
	person := readPasskeyWhoami(t, h.process, passkeyOrigin, session)
	if person.Login != email || person.Kind != "user" {
		t.Fatalf("whoami = %+v, want user %s", person, email)
	}
	if kind == "limited" {
		kind = "restricted"
	}
	var stored string
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select member_kind from people where email = $1`, email).Scan(&stored); err != nil || stored != kind {
		t.Fatalf("member kind = %q (error %v), want %q", stored, err, kind)
	}
}

type googlePeopleColumns struct {
	Subject      string
	RefreshToken string
	ConfirmedAt  string
}

func (h *passkeyHarness) googleColumns(t *testing.T, email string) googlePeopleColumns {
	t.Helper()
	var columns googlePeopleColumns
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select coalesce(sub, ''), coalesce(refresh_token, ''),
		coalesce(confirmed_at::text, '') from people where email = $1`, email).
		Scan(&columns.Subject, &columns.RefreshToken, &columns.ConfirmedAt); err != nil {
		t.Fatal(err)
	}
	return columns
}

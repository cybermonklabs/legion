package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/rolefront"
)

const roleGroupForm = "access-broker-{role}@example.com"

func roleGroup(role string) string {
	return strings.ReplaceAll(roleGroupForm, "{role}", role)
}

func enforcedFront(t *testing.T, families ...identity.RoleFamily) identity.RoleFront {
	t.Helper()
	front, err := rolefront.Enforce(roleGroupForm, "wp-")
	if err != nil {
		t.Fatalf("rolefront.Enforce: %v", err)
	}
	return identity.NewRoleFront(front, families...)
}

func withRoleFront(t *testing.T, families ...identity.RoleFamily) func(*api.Deps) {
	t.Helper()
	front := enforcedFront(t, families...)
	return func(d *api.Deps) { d.RoleFront = front }
}

type roleCall struct {
	method, path string
	form         url.Values
	body         any
}

func (ts *testServer) roleCall(t *testing.T, call roleCall, bearer string, header http.Header) (int, []byte) {
	t.Helper()
	var reader io.Reader
	contentType := ""
	switch {
	case call.form != nil:
		reader, contentType = strings.NewReader(call.form.Encode()), "application/x-www-form-urlencoded"
	case call.body != nil:
		encoded, err := json.Marshal(call.body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader, contentType = bytes.NewReader(encoded), "application/json"
	}
	request, err := http.NewRequest(call.method, ts.URL+call.path, reader)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	for name, values := range header {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", call.method, call.path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp.StatusCode, body
}

func groupsOf(roles ...string) string {
	groups := make([]string, 0, len(roles))
	for _, role := range roles {
		groups = append(groups, roleGroup(role))
	}
	return strings.Join(groups, ",")
}

func groupsHeader(roles ...string) http.Header {
	return http.Header{rolefront.Header: {groupsOf(roles...)}}
}

func subjectHeaders(principal string, roles ...string) http.Header {
	return http.Header{rolefront.SubjectRolesHeader: {groupsOf(roles...)}, rolefront.SubjectPrincipalHeader: {principal}}
}

func headers(parts ...http.Header) http.Header {
	merged := http.Header{}
	for _, part := range parts {
		for name, values := range part {
			merged[name] = append(merged[name], values...)
		}
	}
	return merged
}

func flat(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for name, values := range h {
		out[name] = strings.Join(values, ",")
	}
	return out
}

type powerFamily struct {
	role     string
	call     roleCall
	admitted int
	caller   string
}

func powerFamilies() []powerFamily {
	past := time.Now().Add(-3 * time.Hour).UTC()
	period := url.Values{"since": {past.Add(-time.Hour).Format(time.RFC3339)}, "until": {past.Format(time.RFC3339)}}
	return []powerFamily{
		{role: "introspect", call: roleCall{method: http.MethodPost, path: "/v1/oauth/introspect", form: url.Values{"token": {"not-a-token"}}}, admitted: http.StatusOK, caller: "token-reader"},
		{role: "session-serve", call: roleCall{method: http.MethodPost, path: "/v1/oauth/introspect", form: url.Values{"token": {"not-a-token"}, "envoy_path": {"stored"}, "envoy_serves": {"legacy"}}}, admitted: http.StatusOK, caller: "listener"},
		{role: "decision-relay", call: roleCall{method: http.MethodGet, path: "/v1/pending/count?approver=" + url.QueryEscape(testApprover)}, admitted: http.StatusOK, caller: "dispatch"},
		{role: "grant-log", call: roleCall{method: http.MethodGet, path: "/v1/grant-log?" + period.Encode()}, admitted: http.StatusOK, caller: "access-review"},
		{role: "group-set", call: roleCall{method: http.MethodPut, path: "/v1/groups", body: map[string]any{"as_of": past.Format(time.RFC3339), "groups": map[string]any{}}}, admitted: http.StatusServiceUnavailable, caller: "group-sync"},
		{role: "github-app", call: roleCall{method: http.MethodPost, path: "/v1/github/app-operations", body: map[string]any{"operation": "redeliverHookDelivery", "delivery_id": 7}}, admitted: http.StatusServiceUnavailable, caller: "dispatch"},
		{role: "github-app-read", call: roleCall{method: http.MethodPost, path: "/v1/github/app-operations", body: map[string]any{"operation": "getApp"}}, admitted: http.StatusServiceUnavailable, caller: "legion-daemond"},
	}
}

const roleCallerAccount = "system:serviceaccount:example-ns:example-role-caller"

func roleRefused(t *testing.T, what string, status int, body []byte, wantStatus int, wantCode string) {
	t.Helper()
	if got := decode[wireError](t, body); status != wantStatus || got.Code != wantCode {
		t.Fatalf("%s = %d %s, want %d %s", what, status, body, wantStatus, wantCode)
	}
}

func TestEachPowerIsItsListedCallersWithTheRoleFrontOff(t *testing.T) {
	t.Parallel()
	for _, family := range powerFamilies() {
		t.Run(family.role, func(t *testing.T) {
			t.Parallel()
			ts := newTestServerWith(t, func(d *api.Deps) {
				d.APIAccounts[inCluster(roleCallerAccount)] = ciphertest.Caller(t, family.caller)
			})
			listed := ts.accountToken(t, roleCallerAccount, "", time.Hour)
			if status, body := ts.roleCall(t, family.call, listed, nil); status != family.admitted {
				t.Fatalf("%s, listed as %s, with the front off = %d %s, want %d", family.role, family.caller, status, body, family.admitted)
			}
			if status, body := ts.roleCall(t, family.call, listed, groupsHeader()); status != family.admitted {
				t.Fatalf("%s, listed as %s, with a client header naming no group = %d %s, want %d: nothing reads the header", family.role, family.caller, status, body, family.admitted)
			}
			stranger := ts.accountToken(t, unlistedAccount, "", time.Hour)
			status, body := ts.roleCall(t, family.call, stranger, groupsHeader(family.role))
			roleRefused(t, family.role+" of an unlisted caller whose own header names "+roleGroup(family.role), status, body, http.StatusForbidden, "ACCOUNT_NOT_LISTED")
		})
	}
}

func TestEachPowerIsItsRolesUnderAnEnforcingFront(t *testing.T) {
	t.Parallel()
	for _, family := range powerFamilies() {
		t.Run(family.role, func(t *testing.T) {
			t.Parallel()
			ts := newTestServerWith(t, withRoleFront(t))
			token := ts.accountToken(t, roleCallerAccount, "", time.Hour)
			held := []string{family.role}
			if family.role == "session-serve" {
				held = append(held, "introspect")
			}
			if status, body := ts.roleCall(t, family.call, token, groupsHeader(held...)); status != family.admitted {
				t.Fatalf("%s of an unlisted caller in %v = %d %s, want %d: the role admits it", family.role, held, status, body, family.admitted)
			}
			var others []string
			for _, other := range powerFamilies() {
				if other.role != family.role && (family.role != "github-app-read" || other.role != "github-app") && (family.role != "github-app" || other.role != "github-app-read") {
					others = append(others, other.role)
				}
			}
			if family.role == "session-serve" {
				others = []string{"introspect"}
			}
			status, body := ts.roleCall(t, family.call, token, groupsHeader(others...))
			roleRefused(t, family.role+" of a caller in the groups of "+strings.Join(others, ", "), status, body, http.StatusForbidden, "ROLE_REQUIRED")
			status, body = ts.roleCall(t, family.call, token, nil)
			roleRefused(t, family.role+" with no header", status, body, http.StatusForbidden, "ROLE_HEADER_REFUSED")
			status, body = ts.roleCall(t, family.call, token, headers(groupsHeader(family.role), groupsHeader(family.role)))
			roleRefused(t, family.role+" with the header twice", status, body, http.StatusForbidden, "ROLE_HEADER_REFUSED")
			status, body = ts.roleCall(t, family.call, token, http.Header{rolefront.Header: {roleGroup(family.role) + ",not-an-address"}})
			roleRefused(t, family.role+" with an entry that is no address", status, body, http.StatusForbidden, "ROLE_HEADER_REFUSED")
			status, body = ts.roleCall(t, family.call, token, http.Header{rolefront.Header: {roleGroup(family.role) + ", " + roleGroup("introspect")}})
			roleRefused(t, family.role+" with a space after a comma", status, body, http.StatusForbidden, "ROLE_HEADER_REFUSED")
			status, body = ts.roleCall(t, family.call, token, subjectHeaders("wp-example@example-project.iam.gserviceaccount.com", held...))
			roleRefused(t, family.role+" with its roles in the subject header alone", status, body, http.StatusForbidden, "ROLE_HEADER_REFUSED")
		})
	}
}

func TestUnderAnEnforcingFrontAGitHubAppReadCallerNamesOnlyItsAccountsRepositories(t *testing.T) {
	t.Parallel()
	front := withRoleFront(t)
	ts := newTestServerWith(t, func(d *api.Deps) {
		front(d)
		scoped := ciphertest.Caller(t, "legion-daemond")
		scoped.Repositories = []string{"acme/widgets"}
		d.APIAccounts[inCluster(roleCallerAccount)] = scoped
	})
	repository := func(owner, repo string) roleCall {
		return roleCall{method: http.MethodPost, path: "/v1/github/app-operations", body: map[string]any{"operation": "getRepositoryInstallation", "owner": owner, "repo": repo}}
	}
	getApp := roleCall{method: http.MethodPost, path: "/v1/github/app-operations", body: map[string]any{"operation": "getApp"}}
	read := groupsHeader("github-app-read")
	scoped := ts.accountToken(t, roleCallerAccount, "", time.Hour)
	if status, body := ts.roleCall(t, repository("acme", "widgets"), scoped, read); status != http.StatusServiceUnavailable {
		t.Fatalf("a scoped caller naming its repository = %d %s, want 503 APP_OPERATIONS_UNBOUND: past the scope check", status, body)
	}
	status, body := ts.roleCall(t, repository("acme", "gadgets"), scoped, read)
	roleRefused(t, "a scoped caller naming another repository", status, body, http.StatusForbidden, "APP_REPOSITORY_NOT_PERMITTED")
	unscoped := ts.accountToken(t, unlistedAccount, "", time.Hour)
	status, body = ts.roleCall(t, repository("acme", "widgets"), unscoped, read)
	roleRefused(t, "a caller the role alone admits, with no scope, naming a repository", status, body, http.StatusForbidden, "APP_REPOSITORY_NOT_PERMITTED")
	if status, body := ts.roleCall(t, getApp, unscoped, read); status != http.StatusServiceUnavailable {
		t.Fatalf("a caller with no scope making an operation that names no repository = %d %s, want 503 APP_OPERATIONS_UNBOUND: past the scope check", status, body)
	}
	if status, body := ts.roleCall(t, redeliverCall(), unscoped, groupsHeader("github-app")); status != http.StatusServiceUnavailable {
		t.Fatalf("a github-app caller with no scope = %d %s, want 503: github-app is not held to a scope", status, body)
	}
}

func redeliverCall() roleCall {
	return roleCall{method: http.MethodPost, path: "/v1/github/app-operations", body: map[string]any{"operation": "redeliverHookDelivery", "delivery_id": 7}}
}

func TestTheListDecidesNothingUnderAnEnforcingFront(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withRoleFront(t))
	listed := ts.uiToken
	call := roleCall{method: http.MethodGet, path: "/v1/pending/count?approver=" + url.QueryEscape(testApprover)}
	status, body := ts.roleCall(t, call, listed, groupsHeader("introspect"))
	roleRefused(t, "dispatch, listed in BROKER_API_ACCOUNTS, in no decision-relay group", status, body, http.StatusForbidden, "ROLE_REQUIRED")
	if got := decode[wireError](t, body).Error; !strings.Contains(got, roleGroup("decision-relay")) {
		t.Fatalf("the refusal reads %q, want it to name %s", got, roleGroup("decision-relay"))
	}
	if status, body := ts.roleCall(t, call, ts.accountToken(t, unlistedAccount, "", time.Hour), groupsHeader("decision-relay")); status != http.StatusOK {
		t.Fatalf("an account no list names, in the decision-relay group = %d %s, want 200", status, body)
	}
	if status, body := ts.roleCall(t, call, "not-a-token", groupsHeader("decision-relay")); status != http.StatusUnauthorized {
		t.Fatalf("a caller in the group with no sound token = %d %s, want 401: the broker still verifies the caller's own token", status, body)
	}
}

const rolePodPrincipal = "wp-example-worker@example-project.iam.gserviceaccount.com"

func newEnforcingServer(t *testing.T, adjust func(*api.Deps)) *testServer {
	t.Helper()
	return newFamiliesServer(t, nil, adjust)
}

// newFamiliesServer is a test server whose role front enforces and decides families, every family
// for none, wired as cipherd wires one (enroll.Service.ServiceFromRoles, identity.Shared.RoleFront).
func newFamiliesServer(t *testing.T, families []identity.RoleFamily, adjust func(*api.Deps)) *testServer {
	t.Helper()
	front := enforcedFront(t, families...)
	return newProfiledTestServer(t, "", func(d *api.Deps) {
		d.RoleFront = front
		d.Enroll.ServiceFromRoles = front.Decides(identity.RoleServices)
		d.Enroll.ExchangeFromRoles = front.Decides(identity.RoleExchange)
		if adjust != nil {
			adjust(d)
		}
	}, ciphertest.WithRoleFront(front))
}

// registerPod registers a session for pod's token, as registrar, with header.
func registerPod(ts *testServer, t *testing.T, registrar, pod string, header http.Header) (int, []byte) {
	t.Helper()
	return ts.roleCall(t, roleCall{method: http.MethodPost, path: "/v1/oauth/exchange/pod-sessions", body: map[string]any{
		"pod_token": ts.accountToken(t, pod, "pod-uid-"+uuid.NewString(), time.Hour), "session": "implementer-" + uuid.NewString()[:8],
	}}, ts.accountToken(t, registrar, "", time.Hour), header)
}

func TestARegistrarIsItsRoleUnderAnEnforcingFront(t *testing.T) {
	t.Parallel()
	registrarRoles := groupsHeader("service-legion-daemon", "pod-register", "exchange-acme")
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		ts := newTestServer(t)
		if status, body := registerPod(ts, t, daemonAccount, ciphertest.ExchangeRolesAccount, nil); status != http.StatusOK {
			t.Fatalf("a listed registrar with the front off = %d %s, want 200", status, body)
		}
		if status, body := registerPod(ts, t, daemonAccount, ciphertest.ExchangeRolesAccount, headers(groupsHeader("introspect"), subjectHeaders(rolePodPrincipal, "jobs-acme"))); status != http.StatusOK {
			t.Fatalf("a listed registrar whose client headers name no registrar role and a fixed pod, with the front off = %d %s, want 200: nothing reads them", status, body)
		}
		ts.ServiceLogins[sessionAccount] = enroll.ServiceLogin{Service: "example-session"}
		status, body := registerPod(ts, t, sessionAccount, ciphertest.ExchangeRolesAccount, headers(registrarRoles, subjectHeaders(rolePodPrincipal, "exchange-acme")))
		roleRefused(t, "a registrar no pair lists whose client headers name the registrar's roles", status, body, http.StatusForbidden, "POD_REGISTRAR_NOT_LISTED")
	})
	t.Run("enforce", func(t *testing.T) {
		t.Parallel()
		ts := newEnforcingServer(t, nil)
		pod := subjectHeaders(rolePodPrincipal, "exchange-acme")
		if status, body := registerPod(ts, t, daemonAccount, ciphertest.ExchangeRolesAccount, headers(registrarRoles, pod)); status != http.StatusOK {
			t.Fatalf("a registrar in the pod-register group registering a pod of its project = %d %s, want 200", status, body)
		}
		if status, body := registerPod(ts, t, daemonAccount, ciphertest.ExchangeAccount, headers(registrarRoles, pod)); status != http.StatusOK {
			t.Fatalf("a registrar registering a pod whose exchange entry fixes its session, but whose roles fix none = %d %s, want 200: the entry decides nothing", status, body)
		}
		for _, c := range []struct {
			what   string
			header http.Header
			status int
			code   string
		}{
			{what: "a listed registrar in no pod-register group", header: headers(groupsHeader("service-legion-daemon", "exchange-acme", "introspect"), pod), status: http.StatusForbidden, code: "ROLE_REQUIRED"},
			{what: "a listed registrar with no roles header", header: pod, status: http.StatusForbidden, code: "ROLE_HEADER_REFUSED"},
			{what: "a listed registrar whose roles name no service", header: headers(groupsHeader("pod-register", "exchange-acme"), pod), status: http.StatusForbidden, code: "ROLE_REQUIRED"},
			{what: "a pod with no subject roles header", header: headers(registrarRoles, http.Header{rolefront.SubjectPrincipalHeader: {rolePodPrincipal}}), status: http.StatusForbidden, code: "ROLE_HEADER_REFUSED"},
			{what: "a pod whose roles are in the caller's header alone", header: registrarRoles, status: http.StatusForbidden, code: "ROLE_HEADER_REFUSED"},
			{what: "a pod of another project", header: headers(registrarRoles, subjectHeaders(rolePodPrincipal, "exchange-other")), status: http.StatusForbidden, code: "ROLE_REQUIRED"},
			{what: "a pod of two projects", header: headers(registrarRoles, subjectHeaders(rolePodPrincipal, "exchange-acme", "exchange-other")), status: http.StatusForbidden, code: "ROLE_REQUIRED"},
			{what: "a pod of no project", header: headers(registrarRoles, subjectHeaders(rolePodPrincipal, "service-legion-daemon")), status: http.StatusForbidden, code: "ROLE_REQUIRED"},
			{what: "a job's pod, whose session is fixed", header: headers(registrarRoles, subjectHeaders(rolePodPrincipal, "jobs-acme")), status: http.StatusConflict, code: "SESSION_FIXED"},
			{what: "a read-only pod, whose session is fixed", header: headers(registrarRoles, subjectHeaders(rolePodPrincipal, "read-only", "service-legion-daemon")), status: http.StatusConflict, code: "SESSION_FIXED"},
			{what: "a daemon's pod, whose session is fixed", header: headers(registrarRoles, subjectHeaders(rolePodPrincipal, "exchange-acme", "pod-register")), status: http.StatusConflict, code: "SESSION_FIXED"},
		} {
			status, body := registerPod(ts, t, daemonAccount, ciphertest.ExchangeRolesAccount, c.header)
			roleRefused(t, c.what, status, body, c.status, c.code)
		}
		ts.ServiceLogins[sessionAccount] = enroll.ServiceLogin{Service: "example-session"}
		status, body := registerPod(ts, t, sessionAccount, ciphertest.ExchangeRolesAccount, headers(registrarRoles, pod))
		roleRefused(t, "a registrar in the group that no pair lists for the pod's account", status, body, http.StatusForbidden, "POD_REGISTRAR_NOT_LISTED")
		if rows := ts.column(t, `select count(*)::text from oauth_pod_sessions`); !slices.Equal(rows, []string{"2"}) {
			t.Fatalf("oauth_pod_sessions holds %v rows, want the two admitted registrations alone", rows)
		}
	})
}

// serviceLogin is account's token login, with header.
func serviceLogin(ts *testServer, t *testing.T, account string, header http.Header) (int, []byte) {
	t.Helper()
	return ts.req(t, http.MethodPost, "/v1/launcher-credentials/token", flat(header), map[string]any{
		"token": ts.accountToken(t, account, uuid.NewString(), 20*time.Minute), "request": ts.daemonRequest(t, newSigningKey(t)),
	})
}

func TestAServiceIsItsServiceRoleUnderAnEnforcingFront(t *testing.T) {
	t.Parallel()
	daemonPrincipal := "wp-legion-daemon-test@example-project.iam.gserviceaccount.com"
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		ts := newTestServer(t)
		if status, body := serviceLogin(ts, t, daemonAccount, subjectHeaders(daemonPrincipal, "service-other")); status != http.StatusOK {
			t.Fatalf("a listed service whose client header names another service, with the front off = %d %s, want 200: nothing reads it", status, body)
		}
		status, body := serviceLogin(ts, t, unlistedAccount, subjectHeaders(daemonPrincipal, "service-legion-daemon"))
		roleRefused(t, "an unlisted account whose client header names the service, with the front off", status, body, http.StatusForbidden, "ACCOUNT_NOT_LISTED")
	})
	t.Run("enforce", func(t *testing.T) {
		t.Parallel()
		ts := newEnforcingServer(t, nil)
		if status, body := serviceLogin(ts, t, unlistedAccount, subjectHeaders(daemonPrincipal, "service-legion-daemon")); status != http.StatusOK {
			t.Fatalf("an account no list names, in the legion-daemon service's group = %d %s, want 200", status, body)
		}
		for _, c := range []struct {
			what   string
			header http.Header
			status int
			code   string
		}{
			{what: "a listed service in another service's group", header: subjectHeaders(daemonPrincipal, "service-other"), status: http.StatusForbidden, code: "ACCOUNT_NOT_LISTED"},
			{what: "a listed service in no service's group", header: subjectHeaders(daemonPrincipal, "introspect"), status: http.StatusForbidden, code: "ROLE_REQUIRED"},
			{what: "a listed service in two services' groups", header: subjectHeaders(daemonPrincipal, "service-legion-daemon", "service-other"), status: http.StatusForbidden, code: "ROLE_REQUIRED"},
			{what: "a listed service with no subject roles header", header: nil, status: http.StatusForbidden, code: "ROLE_HEADER_REFUSED"},
			{what: "a listed service whose role is in the caller's header alone", header: groupsHeader("service-legion-daemon"), status: http.StatusForbidden, code: "ROLE_HEADER_REFUSED"},
		} {
			status, body := serviceLogin(ts, t, daemonAccount, c.header)
			roleRefused(t, c.what, status, body, c.status, c.code)
		}
	})
}

func TestAPodsEnrollmentIsHeldToItsServiceRoleUnderAnEnforcingFront(t *testing.T) {
	t.Parallel()
	enrolls := func(ts *testServer, t *testing.T, loginHeader, header http.Header) (int, []byte) {
		t.Helper()
		key := newSigningKey(t)
		status, body := ts.req(t, http.MethodPost, "/v1/launcher-credentials/token", flat(loginHeader), map[string]any{
			"token": ts.accountToken(t, daemonAccount, uuid.NewString(), 20*time.Minute), "request": ts.daemonRequest(t, key),
		})
		if status != http.StatusOK {
			t.Fatalf("token login = %d %s, want 200", status, body)
		}
		credentialID := decode[wireTokenLogin](t, body).CredentialID
		podUID := uuid.NewString()
		path := "/v1/enrollments"
		p, err := proof.SignLauncher(key, credentialID, http.MethodPost, ts.URL+path, time.Now())
		if err != nil {
			t.Fatalf("proof.SignLauncher: %v", err)
		}
		sent := flat(header)
		sent["Proof"] = p
		return ts.req(t, http.MethodPost, path, sent, map[string]any{
			"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprintOf(t, newSigningKey(t)), "pod_token": ts.podToken(t, workerAccount, podUID),
		})
	}
	daemonLogin := subjectHeaders("wp-legion-daemon-test@example-project.iam.gserviceaccount.com", "service-legion-daemon")
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		ts := newTestServer(t)
		if status, body := enrolls(ts, t, nil, subjectHeaders(rolePodPrincipal, "service-other")); status != http.StatusCreated {
			t.Fatalf("a pod whose client header names another service, with the front off = %d %s, want 201: nothing reads it", status, body)
		}
	})
	t.Run("enforce", func(t *testing.T) {
		t.Parallel()
		ts := newEnforcingServer(t, nil)
		if status, body := enrolls(ts, t, daemonLogin, subjectHeaders(rolePodPrincipal, "service-legion-daemon")); status != http.StatusCreated {
			t.Fatalf("a pod in the group of the service BROKER_SERVICES binds it to = %d %s, want 201", status, body)
		}
		for _, c := range []struct {
			what   string
			header http.Header
			code   string
		}{
			{what: "a pod in another service's group", header: subjectHeaders(rolePodPrincipal, "service-other"), code: "ROLE_REQUIRED"},
			{what: "a pod in no service's group", header: subjectHeaders(rolePodPrincipal, "exchange-acme"), code: "ROLE_REQUIRED"},
			{what: "a pod with no subject roles header", header: nil, code: "ROLE_HEADER_REFUSED"},
			{what: "a pod whose role is in the caller's header alone", header: groupsHeader("service-legion-daemon"), code: "ROLE_HEADER_REFUSED"},
		} {
			status, body := enrolls(ts, t, daemonLogin, c.header)
			roleRefused(t, c.what, status, body, http.StatusForbidden, c.code)
		}
	})
}

// podTrade is account's pod token exchange naming session, with header.
func podTrade(ts *testServer, t *testing.T, account, session string, header http.Header) exchanged {
	t.Helper()
	sent := flat(header)
	sent["Content-Type"] = "application/x-www-form-urlencoded"
	client := &http.Client{Transport: cipherclient.NewDPoPTransport(newSigningKey(t), http.DefaultTransport)}
	subject := ts.audienceToken(t, account, "pod-uid-"+uuid.NewString(), ciphertest.ExchangeAudience, time.Hour)
	answer := send(t, client, request(t, http.MethodPost, ts.URL+"/v1/oauth/token", strings.NewReader(podExchangeForm(subject, session).Encode()), sent))
	var body struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.Unmarshal(answer.body, &body); err != nil {
		t.Fatalf("decode the exchange's answer, status %d: %v", answer.status, err)
	}
	return exchanged{status: answer.status, code: body.Error, description: body.Description, issued: body.AccessToken != ""}
}

func TestAPodsTradeReadsItsSubjectHeadersUnderAnEnforcingFront(t *testing.T) {
	t.Parallel()
	readerPrincipal := "wp-example-reader@example-project.iam.gserviceaccount.com"
	reader := subjectHeaders(readerPrincipal, "read-only", "service-example-reader")
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		ts := newTestServer(t)
		if got := podTrade(ts, t, ciphertest.ExchangeAccount, ciphertest.ExchangeSession, subjectHeaders(readerPrincipal, "jobs-acme")); !got.issued {
			t.Fatalf("a listed pod whose client header names other roles, with the front off = %+v, want a token: nothing reads it", got)
		}
		if got := podTrade(ts, t, unlistedAccount, "", reader); got.issued || got.status != http.StatusBadRequest {
			t.Fatalf("an unlisted pod whose client header names read-only, with the front off = %+v, want 400: the list decides", got)
		}
	})
	t.Run("enforce", func(t *testing.T) {
		t.Parallel()
		ts := newEnforcingServer(t, nil)
		if got := podTrade(ts, t, unlistedAccount, "", reader); !got.issued {
			t.Fatalf("an account no list names, in the read-only group = %+v, want a token", got)
		}
		if got := podTrade(ts, t, unlistedAccount, "example-reader", reader); !got.issued {
			t.Fatalf("a read-only pod naming the session its principal gives = %+v, want a token", got)
		}
		for _, c := range []struct {
			what    string
			account string
			session string
			header  http.Header
		}{
			{what: "a listed pod with no subject roles header", account: ciphertest.ExchangeAccount, session: ciphertest.ExchangeSession, header: http.Header{rolefront.SubjectPrincipalHeader: {readerPrincipal}}},
			{what: "a pod whose roles are in the caller's header alone", account: unlistedAccount, header: headers(groupsHeader("read-only", "service-example-reader"), http.Header{rolefront.SubjectPrincipalHeader: {readerPrincipal}})},
			{what: "a pod in no scope role's group", account: unlistedAccount, header: subjectHeaders(readerPrincipal, "service-example-reader", "issue-create")},
			{what: "a read-only pod with no principal", account: unlistedAccount, header: http.Header{rolefront.SubjectRolesHeader: {groupsOf("read-only", "service-example-reader")}}},
		} {
			if got := podTrade(ts, t, c.account, c.session, c.header); got.issued || got.status != http.StatusForbidden || got.code != "access_denied" {
				t.Fatalf("%s = %+v, want 403 access_denied", c.what, got)
			}
		}
		if got := podTrade(ts, t, unlistedAccount, "another", reader); got.issued || got.status != http.StatusBadRequest {
			t.Fatalf("a read-only pod naming a session other than its principal's = %+v, want 400", got)
		}
	})
}

func TestTheAppRoleDecidesWhichOperationsACallerMakes(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withRoleFront(t))
	token := ts.accountToken(t, roleCallerAccount, "", time.Hour)
	redeliver := redeliverCall()
	status, body := ts.roleCall(t, redeliver, token, groupsHeader("github-app-read"))
	roleRefused(t, "a redelivery by a caller in the github-app-read group alone", status, body, http.StatusForbidden, "APP_OPERATION_NOT_PERMITTED")
	status, body = ts.roleCall(t, redeliver, token, groupsHeader("github-app-read", "github-app"))
	roleRefused(t, "a redelivery by a caller in both App groups, past the operation check to the broker's own binding", status, body, http.StatusServiceUnavailable, "APP_OPERATIONS_UNBOUND")
	if got := decode[wireError](t, body).Error; !strings.Contains(got, `"dispatch"`) {
		t.Fatalf("the refusal reads %q, want it to name the dispatch binding github-app takes", got)
	}
}

func TestAFamilyTheFrontLeavesOutKeepsItsList(t *testing.T) {
	t.Parallel()
	allBut := func(left identity.RoleFamily) []identity.RoleFamily {
		var families []identity.RoleFamily
		for _, family := range identity.RoleFamilies {
			if family != left {
				families = append(families, family)
			}
		}
		return families
	}
	t.Run("powers", func(t *testing.T) {
		t.Parallel()
		ts := newFamiliesServer(t, allBut(identity.RolePowers), nil)
		call := roleCall{method: http.MethodGet, path: "/v1/pending/count?approver=" + url.QueryEscape(testApprover)}
		if status, body := ts.roleCall(t, call, ts.uiToken, nil); status != http.StatusOK {
			t.Fatalf("dispatch, listed, with no header, the powers family left out = %d %s, want 200: the list decides", status, body)
		}
		status, body := ts.roleCall(t, call, ts.accountToken(t, unlistedAccount, "", time.Hour), groupsHeader("decision-relay"))
		roleRefused(t, "an unlisted caller in the decision-relay group, the powers family left out", status, body, http.StatusForbidden, "ACCOUNT_NOT_LISTED")
	})
	t.Run("registrars", func(t *testing.T) {
		t.Parallel()
		ts := newFamiliesServer(t, allBut(identity.RoleRegistrars), nil)
		if status, body := registerPod(ts, t, daemonAccount, ciphertest.ExchangeRolesAccount, groupsHeader("service-legion-daemon")); status != http.StatusOK {
			t.Fatalf("a listed registrar in no pod-register group, registering a pod with no subject headers, the registrars family left out = %d %s, want 200: the pairs decide", status, body)
		}
		status, body := registerPod(ts, t, daemonAccount, ciphertest.ExchangeAccount, groupsHeader("service-legion-daemon"))
		roleRefused(t, "a pod whose exchange entry fixes its session, the exchange family on and the registrars family left out", status, body, http.StatusConflict, "SESSION_FIXED")
	})
	t.Run("services", func(t *testing.T) {
		t.Parallel()
		ts := newFamiliesServer(t, allBut(identity.RoleServices), nil)
		if status, body := serviceLogin(ts, t, daemonAccount, nil); status != http.StatusOK {
			t.Fatalf("a listed service with no subject headers, the services family left out = %d %s, want 200: BROKER_SERVICE_LOGINS decides", status, body)
		}
		status, body := serviceLogin(ts, t, unlistedAccount, subjectHeaders("wp-legion-daemon-test@example-project.iam.gserviceaccount.com", "service-legion-daemon"))
		roleRefused(t, "an unlisted account in the legion-daemon service's group, the services family left out", status, body, http.StatusForbidden, "ACCOUNT_NOT_LISTED")
	})
	t.Run("exchange", func(t *testing.T) {
		t.Parallel()
		ts := newFamiliesServer(t, allBut(identity.RoleExchange), nil)
		if got := podTrade(ts, t, ciphertest.ExchangeAccount, ciphertest.ExchangeSession, nil); !got.issued {
			t.Fatalf("a listed pod with no subject headers, the exchange family left out = %+v, want a token: the exchange list decides", got)
		}
		reader := subjectHeaders("wp-example-reader@example-project.iam.gserviceaccount.com", "read-only", "service-example-reader")
		if got := podTrade(ts, t, unlistedAccount, "", reader); got.issued || got.status != http.StatusBadRequest {
			t.Fatalf("an unlisted pod in the read-only group, the exchange family left out = %+v, want 400: the exchange list decides", got)
		}
	})
}

func TestUnderAnEnforcingFrontAWorkloadPrincipalTradesOnlyItsProjectedToken(t *testing.T) {
	t.Parallel()
	const principal = "wp-example-reader@example-project.iam.gserviceaccount.com"
	googleRig := func(t *testing.T, front identity.RoleFront) *accountRig {
		t.Helper()
		issuer := oidctest.New(t)
		return &accountRig{issuer: issuer, key: issuer.PublishKey(t, "google-key"), testServer: newProfiledTestServer(t, "", func(d *api.Deps) {
			d.RoleFront = front
			d.Enroll.ServiceFromRoles = front.Decides(identity.RoleServices)
		}, ciphertest.WithRoleFront(front), ciphertest.WithGoogleIssuer(issuer))}
	}
	for _, families := range [][]identity.RoleFamily{nil, {identity.RoleExchange}} {
		r := googleRig(t, enforcedFront(t, families...))
		answer, token := r.tradeForm(t, newSigningKey(t), r.googleForm(r.googleToken(t, principal, "110"+principal, time.Now().Add(-time.Minute)), "", ""))
		if token != "" || answer.status != http.StatusForbidden || answer.code != "access_denied" || !strings.Contains(answer.description, "workload principal") {
			t.Errorf("a Google identity token of the workload principal %s, families %v = %d %s %q, want 403 access_denied naming the workload principal", principal, families, answer.status, answer.code, answer.description)
		}
		if got := podTrade(r.testServer, t, unlistedAccount, "", subjectHeaders(principal, "read-only", "service-example-reader")); !got.issued {
			t.Errorf("the same workload's projected token, in the read-only group, families %v = %+v, want a token: the front's mapping is its one way in", families, got)
		}
	}
	off := googleRig(t, identity.RoleFront{})
	answer, _ := off.tradeForm(t, newSigningKey(t), off.googleForm(off.googleToken(t, principal, "110"+principal, time.Now().Add(-time.Minute)), "", ""))
	if answer.status != http.StatusBadRequest || answer.code == "access_denied" {
		t.Errorf("a Google identity token of %s with the front off = %d %s %q, want 400: no VM entry lists it, and nothing refuses it as a workload principal", principal, answer.status, answer.code, answer.description)
	}
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/rolefront"
)

const (
	listenerRoleForm              = "access-listener-{role}@example.com"
	listenerDispatchRole          = "access-listener-dispatch@example.com"
	listenerAlertsRole            = "access-listener-alerts@example.com"
	listenerPrincipalPrefix       = "wp-"
	listenerWorkloadAccount       = "wp-legion-worker@example-project.iam.gserviceaccount.com"
	frontRefusedMessage           = "listener: identity token refused without a role of the role front"
	serviceAccountRejectedMessage = "listener: service-account token rejected"
)

func enforcedListenerFront(t *testing.T) rolefront.Front {
	t.Helper()
	front, err := rolefront.Enforce(listenerRoleForm, listenerPrincipalPrefix)
	if err != nil {
		t.Fatalf("rolefront.Enforce(%q, %q): %v", listenerRoleForm, listenerPrincipalPrefix, err)
	}
	return front
}

func offListenerFrontWithItsForm(t *testing.T) rolefront.Front {
	t.Helper()
	env := map[string]string{config.RoleFrontEnvVar: "off", config.RoleGroupEnvVar: listenerRoleForm, config.RolePrincipalPrefixEnvVar: listenerPrincipalPrefix}
	front, err := config.ListenerRoleFront(func(key string) string { return env[key] })
	if err != nil || front.Enforced() || front.Group(dispatchRole) != listenerDispatchRole {
		t.Fatalf("an off front with its group form: enforced %t, group %q, error %v; want off with the group %s", front.Enforced(), front.Group(dispatchRole), err, listenerDispatchRole)
	}
	return front
}

func withRoles(request *http.Request, values ...string) *http.Request {
	for _, value := range values {
		request.Header.Add(rolefront.Header, value)
	}
	return request
}

func TestTheListenerRoleFrontIsReadFromItsThreeSettingsAtStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		env       map[string]string
		enforced  bool
		group     string
		workload  bool
		wantError string
	}{
		{name: "unset is off", env: map[string]string{}},
		{name: "off is off, its group form and principal prefix kept", env: map[string]string{config.RoleFrontEnvVar: "off", config.RoleGroupEnvVar: listenerRoleForm, config.RolePrincipalPrefixEnvVar: listenerPrincipalPrefix}, group: listenerDispatchRole, workload: true},
		{name: "enforce with its group form and principal prefix", env: map[string]string{config.RoleFrontEnvVar: " enforce ", config.RoleGroupEnvVar: listenerRoleForm, config.RolePrincipalPrefixEnvVar: listenerPrincipalPrefix}, enforced: true, group: listenerDispatchRole, workload: true},
		{name: "enforce without a group form", env: map[string]string{config.RoleFrontEnvVar: "enforce", config.RolePrincipalPrefixEnvVar: listenerPrincipalPrefix}, wantError: config.RoleGroupEnvVar},
		{name: "enforce without a principal prefix", env: map[string]string{config.RoleFrontEnvVar: "enforce", config.RoleGroupEnvVar: listenerRoleForm}, wantError: config.RolePrincipalPrefixEnvVar},
		{name: "a principal prefix of no service account's name", env: map[string]string{config.RoleFrontEnvVar: "enforce", config.RoleGroupEnvVar: listenerRoleForm, config.RolePrincipalPrefixEnvVar: "WP_"}, wantError: config.RolePrincipalPrefixEnvVar},
		{name: "a mode that is neither", env: map[string]string{config.RoleFrontEnvVar: "on", config.RoleGroupEnvVar: listenerRoleForm, config.RolePrincipalPrefixEnvVar: listenerPrincipalPrefix}, wantError: config.RoleFrontEnvVar},
		{name: "a group form with no role place", env: map[string]string{config.RoleFrontEnvVar: "enforce", config.RoleGroupEnvVar: listenerDispatchRole, config.RolePrincipalPrefixEnvVar: listenerPrincipalPrefix}, wantError: config.RoleGroupEnvVar},
	} {
		t.Run(tc.name, func(t *testing.T) {
			front, err := config.ListenerRoleFront(func(key string) string { return tc.env[key] })
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("error = %v, want one naming %s", err, tc.wantError)
				}
				return
			}
			_, workload := front.WorkloadPrincipal(listenerWorkloadAccount)
			if err != nil || front.Enforced() != tc.enforced || front.Group(dispatchRole) != tc.group || workload != tc.workload {
				t.Fatalf("front enforced %t, group %q, %s a workload principal %t, error %v; want enforced %t, group %q, workload principal %t",
					front.Enforced(), front.Group(dispatchRole), listenerWorkloadAccount, workload, err, tc.enforced, tc.group, tc.workload)
			}
		})
	}

	audienceAlone := func(key string) string {
		if key == "ENVOY_OIDC_GOOGLE_AUDIENCE" {
			return listenerGoogleAudience
		}
		return ""
	}
	if _, _, err := resolveListenerGoogleConfig(audienceAlone, rolefront.Front{}); err == nil || !strings.Contains(err.Error(), "ENVOY_OIDC_GOOGLE_ACCOUNTS is required") {
		t.Fatalf("with the role front off, a Google audience with no accounts: %v, want the refusal of today", err)
	}
	audience, accounts, err := resolveListenerGoogleConfig(audienceAlone, enforcedListenerFront(t))
	if err != nil || audience != listenerGoogleAudience || accounts != nil {
		t.Fatalf("under enforce, a Google audience with no accounts: %q, %q, %v; want the audience alone, since the role front decides who is admitted", audience, accounts, err)
	}

	listed := listenerAPIAuth{accounts: []string{listenerListedSubject}, google: &googleIdentities{audience: listenerGoogleAudience, accounts: []string{listenerGoogleAccount}}}
	if got := describeListenerAPIAuth(listed, "https://issuer.example"); !strings.Contains(got, " for "+listenerListedSubject) || !strings.Contains(got, " for "+listenerGoogleAccount) || strings.Contains(got, config.RoleFrontEnvVar) {
		t.Fatalf("with the role front off, the start line %q, want the account lists of today and no role front", got)
	}
	if got := (dispatchIdentity{principal: rigDispatchPrincipal}).describe(); !strings.Contains(got, rigDispatchPrincipal) || strings.Contains(got, config.RoleFrontEnvVar) {
		t.Fatalf("with the role front off, the role-mark line %q, want the named principal alone", got)
	}
	listed.roleFront = enforcedListenerFront(t)
	if got := describeListenerAPIAuth(listed, "https://issuer.example"); strings.Contains(got, listenerListedSubject) || strings.Contains(got, listenerGoogleAccount) || !strings.Contains(got, config.RoleFrontEnvVar+"=enforce") {
		t.Fatalf("under enforce, the start line %q, want the role front and no account list, which decides nothing", got)
	}
	if got := (dispatchIdentity{principal: rigDispatchPrincipal, front: listed.roleFront}).describe(); strings.Contains(got, rigDispatchPrincipal) || !strings.Contains(got, listenerDispatchRole) {
		t.Fatalf("under enforce, the role-mark line %q, want the group of the role %s and not the named principal", got, dispatchRole)
	}
}

func TestDispatchIsTheRoleFrontsDispatchRoleUnderEnforceAndTheNamedPrincipalOtherwise(t *testing.T) {
	t.Parallel()
	enforced := enforcedListenerFront(t)
	off, err := config.ListenerRoleFront(func(key string) string {
		if key == config.RoleGroupEnvVar {
			return listenerRoleForm
		}
		return ""
	})
	if err != nil {
		t.Fatalf("load the front that is off: %v", err)
	}
	request := func(principal string, roles ...string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/v1/messages/send", nil)
		if principal != "" {
			r = r.WithContext(withVerifiedPrincipal(r.Context(), principal))
		}
		return withRoles(r, roles...)
	}
	for _, tc := range []struct {
		name     string
		identity dispatchIdentity
		request  *http.Request
		admitted bool
		names    string
	}{
		{name: "off: the named principal is Dispatch", identity: dispatchIdentity{principal: rigDispatchPrincipal, front: off}, request: request(rigDispatchPrincipal), admitted: true},
		{name: "off: the named principal stays Dispatch beside a header that names another role", identity: dispatchIdentity{principal: rigDispatchPrincipal, front: off}, request: request(rigDispatchPrincipal, listenerAlertsRole), admitted: true},
		{name: "off: a client header naming the role makes another principal no Dispatch", identity: dispatchIdentity{principal: rigDispatchPrincipal, front: off}, request: request(listenerListedSubject, listenerDispatchRole), names: "proves " + listenerListedSubject},
		{name: "off: a client header naming the role makes no caller Dispatch where no principal is named", identity: dispatchIdentity{front: off}, request: request(rigDispatchPrincipal, listenerDispatchRole), names: "ENVOY_DISPATCH_PRINCIPAL"},
		{name: "enforce: a verified caller with the role is Dispatch, whatever principal is named", identity: dispatchIdentity{principal: rigDispatchPrincipal, front: enforced}, request: request(listenerGoogleAccount, listenerAlertsRole+","+listenerDispatchRole), admitted: true},
		{name: "enforce: a verified caller with the role is Dispatch where no principal is named", identity: dispatchIdentity{front: enforced}, request: request(listenerGoogleAccount, listenerDispatchRole), admitted: true},
		{name: "enforce: the named principal without the role is no Dispatch", identity: dispatchIdentity{principal: rigDispatchPrincipal, front: enforced}, request: request(rigDispatchPrincipal, listenerAlertsRole), names: "no such role"},
		{name: "enforce: a header with no role is no Dispatch", identity: dispatchIdentity{principal: rigDispatchPrincipal, front: enforced}, request: request(rigDispatchPrincipal, ""), names: "no such role"},
		{name: "enforce: a missing header is no Dispatch", identity: dispatchIdentity{principal: rigDispatchPrincipal, front: enforced}, request: request(rigDispatchPrincipal), names: "carries no " + rolefront.Header},
		{name: "enforce: a repeated header is no Dispatch", identity: dispatchIdentity{front: enforced}, request: request(rigDispatchPrincipal, listenerDispatchRole, listenerDispatchRole), names: "more than once"},
		{name: "enforce: a header with an entry that is no address is no Dispatch", identity: dispatchIdentity{front: enforced}, request: request(rigDispatchPrincipal, listenerDispatchRole+",not-an-address"), names: rolefront.Header},
		{name: "enforce: a header with a space after its comma is no Dispatch", identity: dispatchIdentity{front: enforced}, request: request(rigDispatchPrincipal, listenerAlertsRole+", "+listenerDispatchRole), names: rolefront.Header},
		{name: "enforce: a blank entry beside the role is no Dispatch", identity: dispatchIdentity{front: enforced}, request: request(rigDispatchPrincipal, listenerDispatchRole+","), names: rolefront.Header},
		{name: "enforce: a credential that proves no principal is no Dispatch, whatever its header names", identity: dispatchIdentity{front: enforced}, request: request("", listenerDispatchRole), names: "proves no principal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusal := tc.identity.fieldRefusal(tc.request, "source")
			if got := tc.identity.admits(tc.request); got != tc.admitted || (refusal == "") != tc.admitted {
				t.Fatalf("admits %t, refusal %q; want admitted %t", got, refusal, tc.admitted)
			}
			class, _ := roleSendCaller(tc.request, tc.identity, "")
			if tc.admitted {
				if class != eventline.CallerDispatch {
					t.Fatalf("a caller that is Dispatch is counted as %q in the role-send line, want %q", class, eventline.CallerDispatch)
				}
				return
			}
			if !strings.HasPrefix(refusal, "source is taken from ") || !strings.Contains(refusal, tc.names) {
				t.Fatalf("refusal %q, want one that names the field source and %q", refusal, tc.names)
			}
			if tc.identity.front.Enforced() && !strings.Contains(refusal, listenerDispatchRole) {
				t.Fatalf("refusal %q, want one that names the group of the role, %s", refusal, listenerDispatchRole)
			}
			if class == eventline.CallerDispatch {
				t.Fatalf("a caller that is no Dispatch is counted as Dispatch in the role-send line")
			}
		})
	}
}

func TestTheRoleFrontAdmitsAnIdentityTokenOnlyWithARoleOfTheListener(t *testing.T) {
	t.Parallel()
	google := newGoogleStandIn(t, listenerGoogleAccount)
	cluster := newClusterIssuer(t)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const brokerToken = "access-token-of-a-person"
	broker.Says(brokerToken, sessionAnswer("ses_role_front_person", "person@example.com", caller.JKT()))
	listed, unlisted := google.token(t, listenerGoogleAccount, true, listenerGoogleAudience), google.token(t, listenerGoogleOtherEmail, true, listenerGoogleAudience)
	projected, nameless := cluster.token(t, listenerUnlistedSubject), cluster.token(t, "")
	googleNameless := google.tokenWithoutSubject(t, listenerGoogleAccount)
	enforced := enforcedListenerFront(t)

	for _, tc := range []struct {
		name       string
		front      rolefront.Front
		noList     bool
		authorize  string
		broker     bool
		roles      []string
		wantStatus int
		wantReason string
		wantBody   string
	}{
		{name: "off: a listed account is admitted without the header", authorize: listed, wantStatus: http.StatusNoContent},
		{name: "off: a listed account is admitted beside a malformed client header", authorize: listed, roles: []string{"not-an-address"}, wantStatus: http.StatusNoContent},
		{name: "off: an unlisted account stays refused beside a client header naming a role", authorize: unlisted, roles: []string{listenerDispatchRole}, wantStatus: http.StatusUnauthorized},
		{name: "off: an unlisted subject stays refused beside a client header naming a role", authorize: projected, roles: []string{listenerDispatchRole}, wantStatus: http.StatusUnauthorized},
		{name: "off, no subject list: every subject is admitted without the header, as today", noList: true, authorize: projected, wantStatus: http.StatusNoContent},
		{name: "off, no subject list: a token that names no subject is admitted, as today", noList: true, authorize: nameless, roles: []string{listenerDispatchRole}, wantStatus: http.StatusNoContent},
		{name: "off: a listed account's Google token that names no subject is admitted, as today", authorize: googleNameless, roles: []string{listenerDispatchRole}, wantStatus: http.StatusNoContent},
		{name: "enforce: an account with the role of Dispatch is admitted, the account list deciding nothing", front: enforced, authorize: unlisted, roles: []string{listenerDispatchRole}, wantStatus: http.StatusNoContent},
		{name: "enforce: an account with another role of the listener is admitted", front: enforced, authorize: listed, roles: []string{listenerAlertsRole}, wantStatus: http.StatusNoContent},
		{name: "enforce: an account with two roles of the listener is admitted", front: enforced, authorize: listed, roles: []string{listenerAlertsRole + "," + listenerDispatchRole}, wantStatus: http.StatusNoContent},
		{name: "enforce: a subject with a role is admitted, the subject list deciding nothing", front: enforced, authorize: projected, roles: []string{listenerDispatchRole}, wantStatus: http.StatusNoContent},
		{name: "enforce, no subject list: a subject with a role is admitted", front: enforced, noList: true, authorize: projected, roles: []string{listenerDispatchRole}, wantStatus: http.StatusNoContent},
		{name: "enforce, no subject list: a subject without the header is refused, though no list names it", front: enforced, noList: true, authorize: projected, wantStatus: http.StatusForbidden, wantReason: "roles_missing", wantBody: "carries no " + rolefront.Header},
		{name: "enforce, no subject list: a token that names no subject is refused beside a header with a role", front: enforced, noList: true, authorize: nameless, roles: []string{listenerDispatchRole}, wantStatus: http.StatusForbidden, wantReason: "no_subject", wantBody: "names no subject"},
		{name: "enforce: a Google token with a verified address and no subject is refused beside a header with a role", front: enforced, authorize: googleNameless, roles: []string{listenerDispatchRole}, wantStatus: http.StatusForbidden, wantReason: "no_subject", wantBody: "names no subject"},
		{name: "enforce: a listed account without the header is refused", front: enforced, authorize: listed, wantStatus: http.StatusForbidden, wantReason: "roles_missing", wantBody: "carries no " + rolefront.Header},
		{name: "enforce: a subject without the header is refused", front: enforced, authorize: projected, wantStatus: http.StatusForbidden, wantReason: "roles_missing", wantBody: "carries no " + rolefront.Header},
		{name: "enforce: a repeated header is refused", front: enforced, authorize: listed, roles: []string{listenerDispatchRole, listenerDispatchRole}, wantStatus: http.StatusForbidden, wantReason: "roles_repeated", wantBody: "more than once"},
		{name: "enforce: a malformed header is refused", front: enforced, authorize: listed, roles: []string{"not-an-address"}, wantStatus: http.StatusForbidden, wantReason: "roles_malformed", wantBody: rolefront.Header},
		{name: "enforce: a blank entry beside a role is refused", front: enforced, authorize: listed, roles: []string{listenerDispatchRole + ","}, wantStatus: http.StatusForbidden, wantReason: "roles_malformed", wantBody: rolefront.Header},
		{name: "enforce: a space after a comma is refused", front: enforced, authorize: listed, roles: []string{listenerAlertsRole + ", " + listenerDispatchRole}, wantStatus: http.StatusForbidden, wantReason: "roles_malformed", wantBody: rolefront.Header},
		{name: "enforce: a header that names no role of the listener is refused", front: enforced, authorize: listed, roles: []string{"access-dispatch-admin@example.com"}, wantStatus: http.StatusForbidden, wantReason: "no_role", wantBody: config.RoleGroupEnvVar},
		{name: "enforce: an empty header is refused", front: enforced, authorize: listed, roles: []string{""}, wantStatus: http.StatusForbidden, wantReason: "no_role", wantBody: config.RoleGroupEnvVar},
		{name: "enforce: a Google token that does not verify is refused as today", front: enforced, authorize: google.token(t, listenerGoogleAccount, true, "https://another.example"), roles: []string{listenerDispatchRole}, wantStatus: http.StatusUnauthorized},
		{name: "enforce: the shared token is admitted without the header, as today", front: enforced, authorize: rigSharedToken, wantStatus: http.StatusNoContent},
		{name: "enforce: a broker token is admitted without the header, as today", front: enforced, broker: true, wantStatus: http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged logtest.Buffer
			accounts := []string{listenerListedSubject}
			if tc.noList {
				accounts = nil
			}
			auth := listenerAPIAuth{
				token:     rigSharedToken,
				verifier:  cluster.verifier,
				accounts:  accounts,
				google:    google.identities,
				brokers:   listenerBrokerTokens(t, broker),
				roleFront: tc.front,
				logger:    logging.NewWithWriter("test-machine", &logged),
			}
			var request *http.Request
			if tc.broker {
				request = brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", brokerToken, `{}`)
			} else {
				request = bearerRequest("/v1/sessions", "Bearer "+tc.authorize)
			}
			withRoles(request, tc.roles...)
			recorder := httptest.NewRecorder()
			apiAuth(auth, served).ServeHTTP(recorder, request)
			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s; log: %s", recorder.Code, tc.wantStatus, recorder.Body.String(), logged.String())
			}
			if tc.wantBody != "" {
				var refusal listenerwire.APIError
				if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || !strings.Contains(refusal.Error, tc.wantBody) {
					t.Fatalf("body = %s, want an error naming %q", recorder.Body.String(), tc.wantBody)
				}
			}
			assertRejectionLines(t, logged.String(), frontRefusedMessage, tc.wantReason, "", tc.authorize)
		})
	}
}

func TestTheRoleFrontRefusesAGoogleCredentialOfAWorkloadPrincipalUnderEnforce(t *testing.T) {
	t.Parallel()
	google := newGoogleStandIn(t, listenerWorkloadAccount)
	cluster := newClusterIssuer(t)
	keys, err := oidc.NewKeys(testwait.Context(t), cluster.issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("oidc.NewKeys: %v", err)
	}
	googleIssuer := oidc.DiscoveredVerifier(oidc.NewWithKeys(oidc.GoogleIssuer, listenerTestAudience, keys), oidc.WithWaitArm(testwait.BoundArm(t)))
	mintWith := func(issuer string, address map[string]any) string {
		claims := cluster.issuer.Claims("118000000000000000002", listenerTestAudience)
		claims["iss"] = issuer
		for name, value := range address {
			claims[name] = value
		}
		return cluster.issuer.Mint(t, cluster.key, claims)
	}
	mint := func(issuer, account string) string {
		return mintWith(issuer, map[string]any{"email": account, "email_verified": true})
	}
	googleToken, googleIssued := google.token(t, listenerWorkloadAccount, true, listenerGoogleAudience), mint(oidc.GoogleIssuer, listenerWorkloadAccount)
	enforced := enforcedListenerFront(t)

	for _, tc := range []struct {
		name       string
		front      rolefront.Front
		verifier   *oidc.LazyVerifier
		authorize  string
		wantStatus int
		rejected   string
		reason     string
		account    string
	}{
		{name: "off: a listed workload principal's Google identity token is admitted, as today", authorize: googleToken, wantStatus: http.StatusNoContent},
		{name: "enforce: a Google identity token of a workload principal is refused beside the role of Dispatch", front: enforced, authorize: googleToken, wantStatus: http.StatusUnauthorized, rejected: googleRejectedMessage, reason: workloadPrincipalReason, account: listenerWorkloadAccount},
		{name: "enforce: a Google identity token of a workload principal in capitals is refused", front: enforced, authorize: google.token(t, strings.ToUpper(listenerWorkloadAccount), true, listenerGoogleAudience), wantStatus: http.StatusUnauthorized, rejected: googleRejectedMessage, reason: workloadPrincipalReason, account: listenerWorkloadAccount},
		{name: "enforce: a Google identity token of another service account is admitted with the role", front: enforced, authorize: google.token(t, listenerGoogleOtherEmail, true, listenerGoogleAudience), wantStatus: http.StatusNoContent},
		{name: "off: a workload principal's token on a verifier of Google's issuer is admitted, as today", verifier: googleIssuer, authorize: googleIssued, wantStatus: http.StatusNoContent},
		{name: "enforce: a workload principal's token on a verifier of Google's issuer is refused", front: enforced, verifier: googleIssuer, authorize: googleIssued, wantStatus: http.StatusUnauthorized, rejected: serviceAccountRejectedMessage, reason: workloadPrincipalReason, account: listenerWorkloadAccount},
		{name: "off: the same subject's token on a verifier of Google's issuer with no address is admitted, as today", verifier: googleIssuer, authorize: mintWith(oidc.GoogleIssuer, nil), wantStatus: http.StatusNoContent},
		{name: "enforce: the same subject's token on a verifier of Google's issuer with no address is refused", front: enforced, verifier: googleIssuer, authorize: mintWith(oidc.GoogleIssuer, nil), wantStatus: http.StatusUnauthorized, rejected: serviceAccountRejectedMessage, reason: "no_email"},
		{name: "enforce: the workload principal's token on a verifier of Google's issuer with an unverified address is refused", front: enforced, verifier: googleIssuer, authorize: mintWith(oidc.GoogleIssuer, map[string]any{"email": listenerWorkloadAccount, "email_verified": false}), wantStatus: http.StatusUnauthorized, rejected: serviceAccountRejectedMessage, reason: "email_not_verified", account: listenerWorkloadAccount},
		{name: "enforce: another service account's token on a verifier of Google's issuer is admitted with the role", front: enforced, verifier: googleIssuer, authorize: mint(oidc.GoogleIssuer, listenerGoogleOtherEmail), wantStatus: http.StatusNoContent},
		{name: "enforce: the same workload's projected token is admitted with the role", front: enforced, authorize: cluster.token(t, listenerUnlistedSubject), wantStatus: http.StatusNoContent},
		{name: "enforce: a token of the cluster's issuer that names the workload principal's address is admitted with the role", front: enforced, authorize: mint(cluster.issuer.URL(), listenerWorkloadAccount), wantStatus: http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged logtest.Buffer
			verifier := tc.verifier
			if verifier == nil {
				verifier = cluster.verifier
			}
			auth := listenerAPIAuth{
				verifier:  verifier,
				google:    google.identities,
				roleFront: tc.front,
				logger:    logging.NewWithWriter("test-machine", &logged),
			}
			recorder := httptest.NewRecorder()
			apiAuth(auth, served).ServeHTTP(recorder, withRoles(bearerRequest("/v1/sessions", "Bearer "+tc.authorize), listenerDispatchRole))
			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s; log: %s", recorder.Code, tc.wantStatus, recorder.Body.String(), logged.String())
			}
			for _, message := range []string{googleRejectedMessage, serviceAccountRejectedMessage} {
				reason, account := "", ""
				if message == tc.rejected {
					reason, account = tc.reason, tc.account
				}
				assertRejectionLines(t, logged.String(), message, reason, account, tc.authorize)
			}
		})
	}
}

func TestTheMoveRegistrationReadsTakeDispatchFromTheRoleFrontUnderEnforce(t *testing.T) {
	t.Parallel()
	enforced := enforcedListenerFront(t)
	reads := map[string]func(context.Context, http.ResponseWriter, *http.Request, *listenerDeps, string){
		"live move registration":    writeLiveMoveRegistration,
		"stopped move owner":        writeStoppedMoveOwner,
		"stopped move registration": writeStoppedMoveRegistration,
	}
	for _, tc := range []struct {
		name      string
		deps      *listenerDeps
		principal string
		roles     []string
	}{
		{name: "enforce: the named principal without the role", deps: &listenerDeps{dispatchPrincipal: rigDispatchPrincipal, roleFront: enforced}, principal: rigDispatchPrincipal, roles: []string{listenerAlertsRole}},
		{name: "enforce: the named principal without the header", deps: &listenerDeps{dispatchPrincipal: rigDispatchPrincipal, roleFront: enforced}, principal: rigDispatchPrincipal},
		{name: "enforce: a caller that proves no principal beside a header with the role", deps: &listenerDeps{roleFront: enforced}, roles: []string{listenerDispatchRole}},
		{name: "off: another principal beside a client header with the role", deps: &listenerDeps{dispatchPrincipal: rigDispatchPrincipal}, principal: listenerListedSubject, roles: []string{listenerDispatchRole}},
	} {
		for read, write := range reads {
			t.Run(tc.name+"/"+read, func(t *testing.T) {
				request := httptest.NewRequest(http.MethodGet, "/v1/sessions/ses_role_front", nil)
				if tc.principal != "" {
					request = request.WithContext(withVerifiedPrincipal(request.Context(), tc.principal))
				}
				withRoles(request, tc.roles...)
				recorder := httptest.NewRecorder()
				write(request.Context(), recorder, request, tc.deps, "ses_role_front")
				if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "only Dispatch can read") {
					t.Fatalf("status %d body %s, want 403 only Dispatch can read", recorder.Code, recorder.Body.String())
				}
			})
		}
	}
}

func TestTheSendRouteTakesDispatchsFieldsFromTheRoleFrontUnderEnforce(t *testing.T) {
	t.Parallel()
	const (
		target  = "ses_role_front_target"
		message = "approved, go ahead"
	)
	body := func(t *testing.T, source string, fields map[string]any) string {
		t.Helper()
		return messageJSON(t, map[string]any{"target_session": target, "source": source, "message": message}, fields)
	}
	rig := newSenderLimitRig(t)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	rig.deps.roleFront = enforcedListenerFront(t)
	rig.live(t, target, nil)
	issuer := newClusterIssuer(t)
	listener := apiAuth(listenerAPIAuth{
		token:     rigSharedToken,
		verifier:  issuer.verifier,
		accounts:  []string{rigDispatchPrincipal},
		roleFront: rig.deps.roleFront,
		logger:    listenerRigLogger(t, "listener auth"),
	}, rig.mux)
	send := func(t *testing.T, request *http.Request) limitedAnswer {
		t.Helper()
		return serveLimited(t, listener, rig.harness.logs.String, request)
	}
	principal, other := "Bearer "+issuer.token(t, rigDispatchPrincipal), "Bearer "+issuer.token(t, listenerUnlistedSubject)

	t.Run("a caller the front gives another role is refused each field of Dispatch, the named principal too", func(t *testing.T) {
		for _, tc := range []struct {
			field  string
			body   string
			status int
		}{
			{field: "source", body: body(t, "dispatch", nil), status: http.StatusForbidden},
			{field: "role", body: body(t, "agent", map[string]any{"role": "role-front-role"}), status: http.StatusForbidden},
			{field: keepForField, body: body(t, "agent", map[string]any{"role": "role-front-role", "keep_for": "5m"}), status: http.StatusForbidden},
			{field: projectField, body: body(t, "agent", map[string]any{"project": "INFRA"}), status: http.StatusBadRequest},
		} {
			for _, authorize := range []string{principal, other} {
				refused := send(t, withRoles(bearerPost("/v1/messages/send", authorize, tc.body), listenerAlertsRole))
				refusal := requireRefusalNaming(t, "a send with "+tc.field+" from a caller without the role of Dispatch", refused.status, refused.raw, tc.status, tc.field)
				if !strings.Contains(refusal.Error, listenerDispatchRole) {
					t.Fatalf("the refusal of %s reads %q, want it to name the group %s", tc.field, refusal.Error, listenerDispatchRole)
				}
			}
		}
		if held := rig.storedOn(t, contracts.LegacyAgentSubject(target)); held != 0 {
			t.Fatalf("the stream holds %d messages for %s after the refused sends, want none", held, target)
		}
	})

	t.Run("a caller without the header is refused before the route", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		listener.ServeHTTP(recorder, bearerPost("/v1/messages/send", principal, body(t, "dispatch", nil)))
		if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), rolefront.Header) {
			t.Fatalf("a send as source dispatch without the header: status %d body %s, want 403 naming the header %s", recorder.Code, recorder.Body.String(), rolefront.Header)
		}
		if held := rig.storedOn(t, contracts.LegacyAgentSubject(target)); held != 0 {
			t.Fatalf("the stream holds %d messages for %s after the refused send, want none", held, target)
		}
	})

	t.Run("a caller the front gives the role of Dispatch sends source dispatch, though no list names it", func(t *testing.T) {
		send(t, withRoles(bearerPost("/v1/messages/send", other, body(t, "dispatch", nil)), listenerDispatchRole)).
			requireStatus(t, "a send as source dispatch from a caller with the role", http.StatusOK)
		if held := rig.storedOn(t, contracts.LegacyAgentSubject(target)); held != 1 {
			t.Fatalf("the stream holds %d messages for %s, want the one the role sent", held, target)
		}
	})

	t.Run("a caller the front gives the role of Dispatch names a project on a send as source dispatch", func(t *testing.T) {
		send(t, withRoles(bearerPost("/v1/messages/send", other, body(t, "dispatch", map[string]any{"project": "INFRA"})), listenerDispatchRole)).
			requireStatus(t, "a send as source dispatch naming a project from a caller with the role", http.StatusOK)
		projectSubject, _, err := contracts.DispatchSessionCopyNames("INFRA", target)
		if err != nil {
			t.Fatal(err)
		}
		if held := rig.storedOn(t, projectSubject); held != 1 {
			t.Fatalf("the stream holds %d messages on %s, want the one the role sent naming a project", held, projectSubject)
		}
		if held := rig.storedOn(t, contracts.LegacyAgentSubject(target)); held != 1 {
			t.Fatalf("the stream holds %d messages for %s, want only the earlier send without a project", held, target)
		}
	})

	t.Run("the shared token is refused source dispatch whatever its header names", func(t *testing.T) {
		refused := send(t, withRoles(bearerPost("/v1/messages/send", "Bearer "+rigSharedToken, body(t, "dispatch", nil)), listenerDispatchRole))
		requireRefusalNaming(t, "a send as source dispatch on the shared token", refused.status, refused.raw, http.StatusForbidden, "source")
	})

	t.Run("a caller the front gives the role of Dispatch is not refused the role mark or keep_for", func(t *testing.T) {
		for _, tc := range []struct {
			field  string
			fields map[string]any
		}{
			{field: "role", fields: map[string]any{"role": "role-front-role"}},
			{field: keepForField, fields: map[string]any{"role": "role-front-role", "keep_for": "5m"}},
		} {
			answer := send(t, withRoles(bearerPost("/v1/messages/send", other, body(t, "dispatch", tc.fields)), listenerDispatchRole))
			var refusal listenerwire.APIError
			_ = json.Unmarshal([]byte(answer.raw), &refusal)
			if answer.status == http.StatusForbidden || slices.Contains(refusal.Expected, tc.field) {
				t.Fatalf("a send with %s from a caller with the role: status %d body %s, want no refusal of %s", tc.field, answer.status, answer.raw, tc.field)
			}
		}
	})
}

func TestTheMoveRegistrationReadsServeTheRoleFrontsDispatchRoleUnderEnforce(t *testing.T) {
	t.Parallel()
	rig := newRegistrationKeyRig(t)
	reader := openKnownSessionsOn(t, rig.deps.client.Conn, time.Now)
	reader.StopWatch()
	registerVerifiedPodWithKey(t, rig, rig.caller)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	enforced := enforcedListenerFront(t)
	rig.deps.roleFront = enforced
	stoppedDeps := *rig.deps
	stoppedDeps.known = reader
	stoppedRoutes := http.NewServeMux()
	registerV1Routes(stoppedRoutes, &stoppedDeps, "test-machine", listenerRigLogger(t, "registry"))
	issuer := newClusterIssuer(t)
	front := func(routes http.Handler) http.Handler {
		return apiAuth(listenerAPIAuth{verifier: issuer.verifier, roleFront: enforced, logger: listenerRigLogger(t, "listener auth")}, routes)
	}
	live, stopped := front(rig.routes), front(stoppedRoutes)
	roleCaller, named := "Bearer "+issuer.token(t, listenerUnlistedSubject), "Bearer "+issuer.token(t, rigDispatchPrincipal)
	read := func(handler http.Handler, authorize, role, path string) *httptest.ResponseRecorder {
		t.Helper()
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, withRoles(bearerRequest(path, authorize), role))
		return answer
	}
	path := "/v1/registry/" + registrationKeySession

	liveRead := read(live, roleCaller, listenerDispatchRole, path+"?view=live-move-registration")
	requireStatus(t, liveRead, http.StatusOK, "a caller the front gives the role of Dispatch reads the live move registration, though no principal or list names it")
	var key string
	if err := json.Unmarshal(registrationKeyFields(t, liveRead.Body.Bytes())["key_thumbprint"], &key); err != nil || key != rig.caller.JKT() {
		t.Fatalf("the live move registration names key_thumbprint %q (%v), want %q", key, err, rig.caller.JKT())
	}
	requireStatus(t, read(live, named, listenerAlertsRole, path+"?view=live-move-registration"), http.StatusForbidden,
		"the named principal with another role reads the live move registration")
	requireStillRegistered(t, read(stopped, roleCaller, listenerDispatchRole, path+"?view=stopped-move-owner"),
		"a caller the front gives the role of Dispatch passes the gate of the stopped owner while the session is registered")

	stop := httptest.NewRecorder()
	rig.handler.ServeHTTP(stop, brokerTokenRequest(t, rig.caller, http.MethodDelete, "/v1/sessions/"+registrationKeySession, "sandbox-attested-takeover-token", ""))
	requireStatus(t, stop, http.StatusOK, "deregister the source pod")

	owner := read(stopped, roleCaller, listenerDispatchRole, path+"?view=stopped-move-owner")
	requireStatus(t, owner, http.StatusOK, "a caller the front gives the role of Dispatch reads the stopped owner")
	if person := string(registrationKeyFields(t, owner.Body.Bytes())["person"]); person != `"ada@example.com"` {
		t.Fatalf("the stopped owner names person %s, want \"ada@example.com\"", person)
	}
	requireStatus(t, read(stopped, roleCaller, listenerDispatchRole, path+"?view=stopped-move-registration"), http.StatusOK,
		"a caller the front gives the role of Dispatch reads the stopped move registration")
	for _, view := range []string{"stopped-move-owner", "stopped-move-registration"} {
		requireStatus(t, read(stopped, named, listenerAlertsRole, path+"?view="+view), http.StatusForbidden,
			"the named principal with another role reads the "+view+" view")
	}
}

func TestADispatchPostIsTakenFromTheRoleFrontsDispatchRoleUnderEnforce(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	useDispatchPrincipal(d, rigDispatchPrincipal)
	enforced := enforcedListenerFront(t)
	d.roleFront = enforced
	wakes := reportWakes(t, d)
	role := legionclaim.RoleToken("infra", "INFRA-311", "planner")
	issuer := newClusterIssuer(t)
	routes := http.NewServeMux()
	routes.Handle("/v1/messages/publish", publishHandler(d, listenerRigLogger(t, "listener")))
	listener := apiAuth(listenerAPIAuth{verifier: issuer.verifier, accounts: []string{rigDispatchPrincipal}, roleFront: enforced, logger: listenerRigLogger(t, "listener auth")}, routes)
	body, err := json.Marshal(dispatchRolePublish(role))
	if err != nil {
		t.Fatal(err)
	}
	publish := func(handler http.Handler, authorize string, roles ...string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", bytes.NewReader(body))
		request.Host = "127.0.0.1:9020"
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
		request.Header.Set("Authorization", authorize)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, withRoles(request, roles...))
		return recorder
	}
	named, other := "Bearer "+issuer.token(t, rigDispatchPrincipal), "Bearer "+issuer.token(t, listenerUnlistedSubject)

	refusedForDispatchPost(t, "the publish from the named principal with another role", publish(listener, named, listenerAlertsRole))
	if missing := publish(listener, named); missing.Code != http.StatusForbidden || !strings.Contains(missing.Body.String(), rolefront.Header) {
		t.Fatalf("the publish from the named principal without the header: status %d body %s, want 403 naming %s", missing.Code, missing.Body.String(), rolefront.Header)
	}
	off := *d
	off.roleFront = offListenerFrontWithItsForm(t)
	offRoutes := http.NewServeMux()
	offRoutes.Handle("/v1/messages/publish", publishHandler(&off, listenerRigLogger(t, "off listener")))
	refusedForDispatchPost(t, "with the role front off, the publish from another principal beside a client header naming the role",
		publish(apiAuth(listenerAPIAuth{verifier: issuer.verifier, logger: listenerRigLogger(t, "off listener auth")}, offRoutes), other, listenerDispatchRole))
	assertNothingKept(t, client, role)

	answer := publish(listener, other, listenerDispatchRole)
	var result listenerwire.PublishResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &result); answer.Code != http.StatusAccepted || err != nil || !result.Kept || result.EventID == "" {
		t.Fatalf("the publish from a caller the front gives the role of Dispatch: status %d body %s (%v); want 202 kept", answer.Code, answer.Body.String(), err)
	}
	kept := waitForKeptRoleMessage(t, client, role, result.EventID)
	if kept.Source != "dispatch" || kept.SourceSession != "" || kept.SourceEventID != bus.DispatchPostEventID(deliveredPost) {
		t.Fatalf("the kept copy is from %q, session %q, source event %q; want Dispatch's, naming no session and the post %q",
			kept.Source, kept.SourceSession, kept.SourceEventID, bus.DispatchPostEventID(deliveredPost))
	}
	awaitWake(t, wakes, wakeKindRole, role)
}

func TestThePrivateRoutesServeTheRoleFrontsDispatchRoleUnderEnforce(t *testing.T) {
	t.Parallel()
	enforced, off := enforcedListenerFront(t), offListenerFrontWithItsForm(t)
	for _, tc := range []struct {
		name      string
		front     rolefront.Front
		principal string
		roles     []string
		served    bool
	}{
		{name: "enforce: a caller the front gives the role of Dispatch is served as Dispatch", front: enforced, principal: listenerUnlistedSubject, roles: []string{listenerDispatchRole}, served: true},
		{name: "enforce: the named principal with another role is refused", front: enforced, principal: rigDispatchPrincipal, roles: []string{listenerAlertsRole}},
		{name: "off: the named principal is served as Dispatch", principal: rigDispatchPrincipal, served: true},
		{name: "off: another principal beside a client header naming the role is refused", principal: listenerUnlistedSubject, roles: []string{listenerDispatchRole}},
		{name: "off with its group form: the named principal beside a header naming another role is served as Dispatch", front: off, principal: rigDispatchPrincipal, roles: []string{listenerAlertsRole}, served: true},
		{name: "off with its group form: another principal beside a client header naming the role is refused", front: off, principal: listenerUnlistedSubject, roles: []string{listenerDispatchRole}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			private := false
			deps := &listenerDeps{dispatchPrincipal: rigDispatchPrincipal, roleFront: tc.front, consumers: &sessionDelivery{noConsumerGrant: true}}
			privateRoutes{mux: refusalCheckedRoutes{mux}, deps: deps}.Handle("/v1/roles/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				private = dispatchPrivateRequest(r)
				w.WriteHeader(http.StatusNoContent)
			}))
			request := httptest.NewRequest(http.MethodGet, "/v1/roles/role-front-role", nil)
			request = withRoles(request.WithContext(withVerifiedPrincipal(request.Context(), tc.principal)), tc.roles...)
			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, request)
			if tc.served {
				if recorder.Code != http.StatusNoContent || !private {
					t.Fatalf("status %d body %s, Dispatch's private access %t; want the route served with Dispatch's private access", recorder.Code, recorder.Body.String(), private)
				}
				return
			}
			if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "serves its lists, roles and messages to Dispatch alone") || private {
				t.Fatalf("status %d body %s, Dispatch's private access %t; want 403 that the listener serves Dispatch alone", recorder.Code, recorder.Body.String(), private)
			}
		})
	}
}

func TestTheSuccessorsRouteNamesThePrincipalToTheRoleFrontsDispatchRoleUnderEnforce(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	known := openKnownSessionsOn(t, client.Conn, time.Now)
	const replaced, heir = "ses_role_front_successors_replaced", "ses_role_front_successors_heir"
	registerAs(t, known, "person:ada@example.com", replaced, heir)
	writeHandoverRecords(t, client, bus.HandoverSubject("plain-role", replaced, heir))
	enforcedMux := http.NewServeMux()
	registerV1Routes(enforcedMux, &listenerDeps{client: client, known: known, dispatchPrincipal: testDispatchPrincipal, roleFront: enforcedListenerFront(t), clock: heldToTheGiveUp(t)}, "test-machine", logging.New("test"))
	offMux := http.NewServeMux()
	registerV1Routes(offMux, &listenerDeps{client: client, known: known, dispatchPrincipal: testDispatchPrincipal, clock: heldToTheGiveUp(t)}, "test-machine", logging.New("test"))
	const worker = "system:serviceaccount:example-ns:example-worker"

	for _, row := range []struct {
		name      string
		mux       http.Handler
		identity  string
		roles     []string
		principal string
	}{
		{"case: under enforce, the named principal with another role", enforcedMux, testDispatchPrincipal, []string{listenerAlertsRole}, ""},
		{"case: under enforce, the named principal without the header", enforcedMux, testDispatchPrincipal, nil, ""},
		{"case: off, another principal beside a client header naming the role", offMux, worker, []string{listenerDispatchRole}, ""},
		{"control: under enforce, a caller the front gives the role of Dispatch", enforcedMux, worker, []string{listenerDispatchRole}, "person:ada@example.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			row.mux.ServeHTTP(recorder, withRoles(successorsRequest(t.Context(), replaced, row.identity), row.roles...))
			requireStatus(t, recorder, http.StatusOK, "the successors of "+replaced)
			var answer listenerwire.SessionSuccessors
			if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || !slices.Equal(answer.Successors, []string{heir}) || answer.Principal != row.principal {
				t.Errorf("the successors of %s = %s (%v); want [%s] for %q", replaced, recorder.Body.String(), err, heir, row.principal)
			}
		})
	}
}

func TestTheRoleFrontsDispatchRoleGetsTheListenersOwnClaimsUnderEnforce(t *testing.T) {
	t.Parallel()
	d := &listenerDeps{dispatchPrincipal: rigDispatchPrincipal, roleFront: enforcedListenerFront(t), lists: newRoleLists(nil, &roleSides{})}
	request := func(principal string, roles ...string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
		return withRoles(r.WithContext(withVerifiedPrincipal(r.Context(), principal)), roles...)
	}
	if got := d.heldRolesFor(request(rigDispatchPrincipal, listenerAlertsRole)); got != d.lists {
		t.Fatalf("the named principal with another role got a list of the listener's own claims alone, want the list of every side")
	}
	if got := d.heldRolesFor(request(listenerUnlistedSubject, listenerDispatchRole)); got == d.lists || got.sides != nil {
		t.Fatalf("a caller the front gives the role of Dispatch got the list of every side, want the listener's own claims alone")
	}
}

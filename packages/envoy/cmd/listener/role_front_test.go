package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/rolefront"
)

const (
	listenerRoleForm     = "access-listener-{role}@example.com"
	listenerDispatchRole = "access-listener-dispatch@example.com"
	listenerAlertsRole   = "access-listener-alerts@example.com"
	frontRefusedMessage  = "listener: identity token refused without a role of the role front"
)

func enforcedListenerFront(t *testing.T) rolefront.Front {
	t.Helper()
	front, err := rolefront.Enforce(listenerRoleForm)
	if err != nil {
		t.Fatalf("rolefront.Enforce(%q): %v", listenerRoleForm, err)
	}
	return front
}

func withRoles(request *http.Request, values ...string) *http.Request {
	for _, value := range values {
		request.Header.Add(rolefront.Header, value)
	}
	return request
}

func TestTheListenerRoleFrontIsReadFromItsTwoSettingsAtStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		env       map[string]string
		enforced  bool
		group     string
		wantError string
	}{
		{name: "unset is off", env: map[string]string{}},
		{name: "off is off, its group form kept", env: map[string]string{roleFrontSetting: "off", roleGroupSetting: listenerRoleForm}, group: listenerDispatchRole},
		{name: "enforce with its group form", env: map[string]string{roleFrontSetting: " enforce ", roleGroupSetting: listenerRoleForm}, enforced: true, group: listenerDispatchRole},
		{name: "enforce without a group form", env: map[string]string{roleFrontSetting: "enforce"}, wantError: roleGroupSetting},
		{name: "a mode that is neither", env: map[string]string{roleFrontSetting: "on", roleGroupSetting: listenerRoleForm}, wantError: roleFrontSetting},
		{name: "a group form with no role place", env: map[string]string{roleFrontSetting: "enforce", roleGroupSetting: listenerDispatchRole}, wantError: roleGroupSetting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			front, err := loadListenerRoleFront(func(key string) string { return tc.env[key] })
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("error = %v, want one naming %s", err, tc.wantError)
				}
				return
			}
			if err != nil || front.Enforced() != tc.enforced || front.Group(dispatchRole) != tc.group {
				t.Fatalf("front enforced %t, group %q, error %v; want enforced %t, group %q", front.Enforced(), front.Group(dispatchRole), err, tc.enforced, tc.group)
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
	if got := describeListenerAPIAuth(listed, "https://issuer.example"); !strings.Contains(got, " for "+listenerListedSubject) || !strings.Contains(got, " for "+listenerGoogleAccount) || strings.Contains(got, roleFrontSetting) {
		t.Fatalf("with the role front off, the start line %q, want the account lists of today and no role front", got)
	}
	if got := (dispatchIdentity{principal: rigDispatchPrincipal}).describe(); !strings.Contains(got, rigDispatchPrincipal) || strings.Contains(got, roleFrontSetting) {
		t.Fatalf("with the role front off, the role-mark line %q, want the named principal alone", got)
	}
	listed.roleFront = enforcedListenerFront(t)
	if got := describeListenerAPIAuth(listed, "https://issuer.example"); strings.Contains(got, listenerListedSubject) || strings.Contains(got, listenerGoogleAccount) || !strings.Contains(got, roleFrontSetting+"=enforce") {
		t.Fatalf("under enforce, the start line %q, want the role front and no account list, which decides nothing", got)
	}
	if got := (dispatchIdentity{principal: rigDispatchPrincipal, front: listed.roleFront}).describe(); strings.Contains(got, rigDispatchPrincipal) || !strings.Contains(got, listenerDispatchRole) {
		t.Fatalf("under enforce, the role-mark line %q, want the group of the role %s and not the named principal", got, dispatchRole)
	}
}

func TestDispatchIsTheRoleFrontsDispatchRoleUnderEnforceAndTheNamedPrincipalOtherwise(t *testing.T) {
	t.Parallel()
	enforced := enforcedListenerFront(t)
	off, err := loadListenerRoleFront(func(key string) string {
		if key == roleGroupSetting {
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
		{name: "enforce: a verified caller with the role is Dispatch, whatever principal is named", identity: dispatchIdentity{principal: rigDispatchPrincipal, front: enforced}, request: request(listenerGoogleAccount, listenerAlertsRole+", "+listenerDispatchRole), admitted: true},
		{name: "enforce: a verified caller with the role is Dispatch where no principal is named", identity: dispatchIdentity{front: enforced}, request: request(listenerGoogleAccount, listenerDispatchRole), admitted: true},
		{name: "enforce: the named principal without the role is no Dispatch", identity: dispatchIdentity{principal: rigDispatchPrincipal, front: enforced}, request: request(rigDispatchPrincipal, listenerAlertsRole), names: "no such role"},
		{name: "enforce: a header with no role is no Dispatch", identity: dispatchIdentity{principal: rigDispatchPrincipal, front: enforced}, request: request(rigDispatchPrincipal, ""), names: "no such role"},
		{name: "enforce: a missing header is no Dispatch", identity: dispatchIdentity{principal: rigDispatchPrincipal, front: enforced}, request: request(rigDispatchPrincipal), names: rolefront.ErrMissing.Error()},
		{name: "enforce: a repeated header is no Dispatch", identity: dispatchIdentity{front: enforced}, request: request(rigDispatchPrincipal, listenerDispatchRole, listenerDispatchRole), names: rolefront.ErrRepeated.Error()},
		{name: "enforce: a malformed header is no Dispatch", identity: dispatchIdentity{front: enforced}, request: request(rigDispatchPrincipal, listenerDispatchRole+", not-an-address"), names: rolefront.ErrMalformed.Error()},
		{name: "enforce: a credential that proves no principal is no Dispatch, whatever its header names", identity: dispatchIdentity{front: enforced}, request: request("", listenerDispatchRole), names: "proves no principal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusal := tc.identity.fieldRefusal(tc.request, "source")
			if got := tc.identity.admits(tc.request); got != tc.admitted || (refusal == "") != tc.admitted {
				t.Fatalf("admits %t, refusal %q; want admitted %t", got, refusal, tc.admitted)
			}
			if tc.admitted {
				return
			}
			if !strings.HasPrefix(refusal, "source is taken from ") || !strings.Contains(refusal, tc.names) {
				t.Fatalf("refusal %q, want one that names the field source and %q", refusal, tc.names)
			}
			if tc.identity.front.Enforced() && !strings.Contains(refusal, listenerDispatchRole) {
				t.Fatalf("refusal %q, want one that names the group of the role, %s", refusal, listenerDispatchRole)
			}
			class, _ := roleSendCaller(tc.request, tc.identity, "")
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
	projected := cluster.token(t, listenerUnlistedSubject)
	enforced := enforcedListenerFront(t)

	for _, tc := range []struct {
		name       string
		front      rolefront.Front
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
		{name: "enforce: an account with the role of Dispatch is admitted, the account list deciding nothing", front: enforced, authorize: unlisted, roles: []string{listenerDispatchRole}, wantStatus: http.StatusNoContent},
		{name: "enforce: an account with another role of the listener is admitted", front: enforced, authorize: listed, roles: []string{listenerAlertsRole}, wantStatus: http.StatusNoContent},
		{name: "enforce: a subject with a role is admitted, the subject list deciding nothing", front: enforced, authorize: projected, roles: []string{listenerDispatchRole}, wantStatus: http.StatusNoContent},
		{name: "enforce: a listed account without the header is refused", front: enforced, authorize: listed, wantStatus: http.StatusForbidden, wantReason: "roles_missing", wantBody: rolefront.ErrMissing.Error()},
		{name: "enforce: a subject without the header is refused", front: enforced, authorize: projected, wantStatus: http.StatusForbidden, wantReason: "roles_missing", wantBody: rolefront.ErrMissing.Error()},
		{name: "enforce: a repeated header is refused", front: enforced, authorize: listed, roles: []string{listenerDispatchRole, listenerDispatchRole}, wantStatus: http.StatusForbidden, wantReason: "roles_repeated", wantBody: rolefront.ErrRepeated.Error()},
		{name: "enforce: a malformed header is refused", front: enforced, authorize: listed, roles: []string{"not-an-address"}, wantStatus: http.StatusForbidden, wantReason: "roles_malformed", wantBody: rolefront.ErrMalformed.Error()},
		{name: "enforce: a header that names no role of the listener is refused", front: enforced, authorize: listed, roles: []string{"access-dispatch-admin@example.com"}, wantStatus: http.StatusForbidden, wantReason: "no_role", wantBody: roleGroupSetting},
		{name: "enforce: an empty header is refused", front: enforced, authorize: listed, roles: []string{""}, wantStatus: http.StatusForbidden, wantReason: "no_role", wantBody: roleGroupSetting},
		{name: "enforce: a Google token that does not verify is refused as today", front: enforced, authorize: google.token(t, listenerGoogleAccount, true, "https://another.example"), roles: []string{listenerDispatchRole}, wantStatus: http.StatusUnauthorized},
		{name: "enforce: the shared token is admitted without the header, as today", front: enforced, authorize: rigSharedToken, wantStatus: http.StatusNoContent},
		{name: "enforce: a broker token is admitted without the header, as today", front: enforced, broker: true, wantStatus: http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged logtest.Buffer
			auth := listenerAPIAuth{
				token:     rigSharedToken,
				verifier:  cluster.verifier,
				accounts:  []string{listenerListedSubject},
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
	admitted := httptest.NewRequest(http.MethodGet, "/v1/sessions/ses_role_front", nil)
	admitted = withRoles(admitted.WithContext(withVerifiedPrincipal(admitted.Context(), listenerGoogleAccount)), listenerDispatchRole)
	if !(&listenerDeps{roleFront: enforced}).dispatchIdentity().admits(admitted) {
		t.Fatalf("control: under enforce the role of Dispatch is not Dispatch, so the refusals above cannot tell the role from its absence")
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

	t.Run("the shared token is refused source dispatch whatever its header names", func(t *testing.T) {
		refused := send(t, withRoles(bearerPost("/v1/messages/send", "Bearer "+rigSharedToken, body(t, "dispatch", nil)), listenerDispatchRole))
		requireRefusalNaming(t, "a send as source dispatch on the shared token", refused.status, refused.raw, http.StatusForbidden, "source")
	})
}

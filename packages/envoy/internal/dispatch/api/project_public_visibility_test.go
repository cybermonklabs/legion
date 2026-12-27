package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const visibilityTestSubject = "system:serviceaccount:envoy:role-service"

func visibilityTestVerifier(t *testing.T, issuer *serviceTokenIssuer) *oidc.VerifierSet {
	t.Helper()
	return oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "machine", URL: issuer.URL()}}, serviceTokenAudience, oidc.WithWaitArm(testwait.BoundArm(t)))
}

func requirePublicVisibility(t *testing.T, response *httptest.ResponseRecorder, visibility string) {
	t.Helper()
	var answer map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode visibility: %v: %s", err, response.Body.String())
	}
	if response.Code != http.StatusOK || len(answer) != 2 || answer["project"] != "PHASE" || answer["visibility"] != visibility {
		t.Fatalf("visibility = %d %s, want only project PHASE and visibility %s", response.Code, response.Body.String(), visibility)
	}
	if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("ETag") != "" {
		t.Errorf("visibility cache headers = %v, want no-store and no ETag", response.Header())
	}
}

func TestProjectPublicVisibilityTracksCurrentPrivacyState(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	f := newAccessFixture(t, testServerOptions{
		oidc:                     visibilityTestVerifier(t, issuer),
		projectVisibilityReaders: []ServiceSubject{{Issuer: "machine", Subject: visibilityTestSubject}},
		privacyStores:            PrivacyStores{{Issuer: "machine", Subject: privacyTestStoreSubject}: "archive"},
	})
	token := privacyTestToken(t, issuer, visibilityTestSubject)
	read := func() *httptest.ResponseRecorder {
		return agentRequest(t, f.handler, http.MethodGet, "/api/v2/projects/PHASE/public-visibility", nil, token)
	}
	absent := read()
	requirePublicVisibility(t, absent, "private")
	f.project(t, "PHASE")
	requirePublicVisibility(t, read(), "public")
	seedPrivacyPreparation(t, f, "PHASE", "preparing", 8)
	preparing := read()
	requirePublicVisibility(t, preparing, "private")
	if preparing.Body.String() != absent.Body.String() {
		t.Errorf("preparing and absent answers differ: %s / %s", preparing.Body.String(), absent.Body.String())
	}
	privacyTestState(t, agentRequest(t, f.handler, http.MethodGet, "/api/v2/projects/PHASE/privacy-state", nil,
		privacyTestToken(t, issuer, privacyTestStoreSubject)), "PHASE", "preparing", 8)
	seedPrivacyPreparation(t, f, "PHASE", "committed", 9)
	requirePublicVisibility(t, read(), "private")
	if _, err := f.database.Pool.Exec(t.Context(), `update project_privacy_preparations set state = 'cancelled' where project_key = 'PHASE'`); err != nil {
		t.Fatal(err)
	}
	requirePublicVisibility(t, read(), "public")
	f.makePrivate(t, "PHASE")
	private := read()
	requirePublicVisibility(t, private, "private")
	if private.Body.String() != absent.Body.String() {
		t.Errorf("private and absent answers differ: %s / %s", private.Body.String(), absent.Body.String())
	}
	if _, err := f.database.Pool.Exec(t.Context(), `alter table project_privacy_preparations rename to unavailable_privacy_preparations`); err != nil {
		t.Fatal(err)
	}
	unreadable := read()
	if _, err := f.database.Pool.Exec(t.Context(), `alter table unavailable_privacy_preparations rename to project_privacy_preparations`); err != nil {
		t.Fatal(err)
	}
	if unreadable.Code < 500 {
		t.Fatalf("unreadable authority = %d %s, want an error, not a classification", unreadable.Code, unreadable.Body.String())
	}
}

func TestProjectPublicVisibilityReaderHasOnlyItsRoute(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		oidc:                     visibilityTestVerifier(t, issuer),
		projectVisibilityReaders: []ServiceSubject{{Issuer: "machine", Subject: visibilityTestSubject}},
		accessAccounts:           []ServiceSubject{{Issuer: "machine", Subject: serviceTokenSubject}},
	})
	token := privacyTestToken(t, issuer, visibilityTestSubject)
	for _, route := range served.routes() {
		response := agentRequest(t, handler, route.Method, walkTarget(route.Pattern), nil, token)
		if route.Method+" "+route.Pattern == projectPublicVisibilityRoute {
			if response.Code != http.StatusOK {
				t.Errorf("visibility route = %d %s", response.Code, response.Body.String())
			}
		} else if response.Code != http.StatusUnauthorized {
			t.Errorf("reader at %s %s = %d %s, want 401", route.Method, route.Pattern, response.Code, firstLine(response.Body.String()))
		}
	}
	const target = "/api/v2/projects/PHASE/public-visibility"
	for _, query := range []string{"?", "?person=", "?person=someone@example.com", "?session=reader", "?other=", "?&", "?%"} {
		if response := agentRequest(t, handler, http.MethodGet, target+query, nil, token); response.Code != http.StatusBadRequest {
			t.Errorf("query %q = %d %s, want 400", query, response.Code, response.Body.String())
		}
	}
	for _, method := range []string{http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete} {
		if response := agentRequest(t, handler, method, target, nil, token); response.Code < 400 {
			t.Errorf("%s classification = %d, want refusal", method, response.Code)
		}
	}
	for _, subject := range []string{serviceTokenSubject, "unlisted"} {
		if response := agentRequest(t, handler, http.MethodGet, target, nil, privacyTestToken(t, issuer, subject)); response.Code != http.StatusUnauthorized {
			t.Errorf("subject %s = %d %s, want 401", subject, response.Code, response.Body.String())
		}
	}
	broader := privacyTestToken(t, issuer, serviceTokenSubject)
	if response := agentRequest(t, handler, http.MethodGet, "/api/v2/access/person?person=someone@example.com", nil, broader); response.Code != http.StatusOK {
		t.Errorf("existing access account = %d %s, want 200", response.Code, response.Body.String())
	}
	empty, _, _ := newTestServer(t, testServerOptions{oidc: issuer.verifier(t)})
	if response := agentRequest(t, empty, http.MethodGet, target, nil, token); response.Code != http.StatusUnauthorized {
		t.Errorf("bare issuer empty-list fallback = %d %s, want 401", response.Code, response.Body.String())
	}
	if response := agentRequest(t, handler, http.MethodGet, "/ws/live", nil, token); response.Code != http.StatusUnauthorized {
		t.Errorf("visibility reader at live socket = %d %s, want 401", response.Code, response.Body.String())
	}
}

func TestProjectPublicVisibilityUsesVerifiedSTSRoleOnly(t *testing.T) {
	t.Parallel()
	const role = "arn:aws:iam::123456789012:role/role-service"
	issuer := newServiceTokenIssuer(t)
	other := newServiceTokenIssuer(t)
	logged, logger := serverLog()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		logger: logger, oidc: visibilityTestVerifier(t, issuer), oidcSTSIssuers: []string{"machine"},
		projectVisibilityReaders: []ServiceSubject{{Issuer: "machine", Subject: role}},
		accessAccounts:           []ServiceSubject{{Issuer: "machine", Subject: "actual-subject"}},
	})
	for _, tc := range []struct {
		name, subject, audience string
		principal               any
		issuer                  *serviceTokenIssuer
		expired, badSignature   bool
		want                    int
	}{
		{name: "stable role different subject", subject: "actual-subject", principal: role, want: 200},
		{name: "missing role matching subject", subject: role, want: 401},
		{name: "malformed role matching subject", subject: role, principal: "not-a-role", want: 401},
		{name: "different role matching subject", subject: role, principal: "arn:aws:iam::123456789012:role/other", want: 401},
		{name: "wrong claim type", subject: role, principal: 7, want: 401},
		{name: "wrong audience", subject: "actual-subject", principal: role, audience: "envoy-nats", want: 401},
		{name: "wrong issuer", subject: "actual-subject", principal: role, issuer: other, want: 401},
		{name: "expired", subject: "actual-subject", principal: role, expired: true, want: 401},
		{name: "wrong signature", subject: "actual-subject", principal: role, badSignature: true, want: 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mint := tc.issuer
			if mint == nil {
				mint = issuer
			}
			audience := tc.audience
			if audience == "" {
				audience = serviceTokenAudience
			}
			claims := mint.Claims(tc.subject, audience)
			if tc.principal != nil {
				claims["https://sts.amazonaws.com/"] = map[string]any{"principal_id": tc.principal}
			}
			if tc.expired {
				claims["exp"] = time.Now().Add(-time.Hour).Unix()
			}
			signing := mint.signing
			if tc.badSignature {
				signing = other.signing
			}
			token := mint.Mint(t, signing, claims)
			response := agentRequest(t, handler, http.MethodGet, "/api/v2/projects/PHASE/public-visibility", nil, token)
			if response.Code != tc.want {
				t.Errorf("classification = %d %s, want %d", response.Code, response.Body.String(), tc.want)
			}
		})
	}
	claims := issuer.Claims("actual-subject", serviceTokenAudience)
	claims["https://sts.amazonaws.com/"] = map[string]any{"principal_id": role}
	actorRequest := httptest.NewRequest(http.MethodGet, "/api/v2/projects/PHASE/public-visibility", nil)
	actorRequest = actorRequest.WithContext(context.WithValue(actorRequest.Context(), mountKey{}, &mount{name: projectPublicVisibilityRoute}))
	actor, _, err := served.serviceTokenActor(actorRequest, issuer.Mint(t, issuer.signing, claims))
	if err != nil || actor.Service == nil || *actor.Service != "actual-subject" ||
		actor.Credential == nil || actor.Credential.STSRole != oidc.STSRole(role) {
		t.Fatalf("STS actor = %+v, credential=%+v, error=%v; want actual subject and separately typed role", actor, actor.Credential, err)
	}
	before := len(accessLines(t, logged))
	agentRequest(t, handler, http.MethodGet, "/api/v2/projects/PHASE/public-visibility", nil, issuer.Mint(t, issuer.signing, claims))
	fields := strings.Fields(oneAccessLogLine(t, logged, before))
	if !slices.Contains(fields, "caller=machine/actual-subject") {
		t.Errorf("STS access log lost actual subject: %v", fields)
	}
	if response := agentRequest(t, handler, http.MethodGet, "/api/v2/access/person?person=someone@example.com", nil,
		issuer.Mint(t, issuer.signing, claims)); response.Code != http.StatusOK {
		t.Errorf("ordinary list must still match actual subject = %d %s", response.Code, response.Body.String())
	}
	claims = issuer.Claims(role, serviceTokenAudience)
	claims["https://sts.amazonaws.com/"] = map[string]any{"principal_id": role}
	if response := agentRequest(t, handler, http.MethodGet, "/api/v2/access/person?person=someone@example.com", nil,
		issuer.Mint(t, issuer.signing, claims)); response.Code != http.StatusUnauthorized {
		t.Errorf("role must not replace actual subject in other lists = %d %s", response.Code, response.Body.String())
	}
}

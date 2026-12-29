package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	registrationTestAudience = "https://dispatch.example/release-gate"
	registrationTestSubject  = "123456789012345678901"
	registrationTestHash     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func TestCodegraphEngineRegistrationSelectsExactScope(t *testing.T) {
	t.Parallel()
	handler, db, _ := newTestServer(t, testServerOptions{
		admins: []string{"alice"}, codegraphOwnerProject: "CGB",
		codegraphRegistration: registrationTestConfig(),
	})
	createTestProject(t, handler, "CGB")
	call := func(query string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, codegraphRegistrationPath+query, nil, "alice")
	}
	insertRegistrationTestEngine(t, db, false, "v1.0.0", "active", `{"Z":"<&","A":"alpha"}`)
	if answer := call("?hash=" + registrationTestHash + "&test=true"); answer.Code != http.StatusNotFound {
		t.Fatalf("test lookup when only production exists = %d %s, want 404", answer.Code, answer.Body)
	}
	insertRegistrationTestEngine(t, db, true, "v2.0.0", "broken", `{}`)
	for _, row := range []struct {
		test string
		want codegraphRegistrationResponse
	}{
		{"false", codegraphRegistrationResponse{
			Buckets: map[string]string{"us-west1": "example-west", "us-central1": "example-central"},
			Hash:    registrationTestHash, Release: "v1.0.0", State: "active",
			SettingsDigest: "1766553ebda7574ad6a176163906d4118ca9b7d261792b7c0349d634d1145a6c",
		}},
		{"true", codegraphRegistrationResponse{
			Buckets: map[string]string{"us-west1": "example-test-west", "us-central1": "example-test-central"},
			Hash:    registrationTestHash, Release: "v2.0.0", State: "broken", Test: true,
			SettingsDigest: "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
		}},
	} {
		answer := call("?hash=" + registrationTestHash + "&test=" + row.test)
		if answer.Code != http.StatusOK {
			t.Fatalf("registration with test=%s = %d %s, want 200", row.test, answer.Code, answer.Body)
		}
		if got := decodeBody[codegraphRegistrationResponse](t, answer); !reflect.DeepEqual(got, row.want) {
			t.Fatalf("registration with test=%s = %+v, want %+v", row.test, got, row.want)
		}
	}
	for _, query := range []string{
		"?test=false", "?hash=" + registrationTestHash,
		"?hash=" + strings.ToUpper(registrationTestHash) + "&test=false",
		"?hash=" + registrationTestHash + "&test=0",
		"?hash=" + registrationTestHash + "&test=TRUE",
		"?hash=" + registrationTestHash + "&test=false&test=true",
		"?hash=" + registrationTestHash + "&hash=" + registrationTestHash + "&test=true",
	} {
		if answer := call(query); answer.Code != http.StatusBadRequest {
			t.Errorf("registration query %q = %d %s, want 400", query, answer.Code, answer.Body)
		}
	}
	if _, err := db.Pool.Exec(t.Context(), `alter table codegraph_engines rename to unavailable_codegraph_engines`); err != nil {
		t.Fatal(err)
	}
	if answer := call("?hash=" + registrationTestHash + "&test=true"); answer.Code < 500 || answer.Code >= 600 {
		t.Fatalf("registration after a database error = %d %s, want 5xx", answer.Code, answer.Body)
	}
}

func TestCodegraphEngineRegistrationVerifiesGoogleCredentialOnlyHere(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "registration-fixture")
	foreignKey := oidctest.NewKey(t, key.KeyID())
	keys, err := oidc.NewKeys(t.Context(), issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatal(err)
	}
	cfg := registrationTestConfig()
	cfg.TokenVerifier = oidc.NewWithKeys(oidc.GoogleIssuer, registrationTestAudience, keys)
	cfg.Subject = registrationTestSubject
	cfg.Audience = registrationTestAudience
	handler, db, _ := newTestServer(t, testServerOptions{
		codegraphRegistration: cfg,
	})
	insertRegistrationTestEngine(t, db, false, "v1.0.0", "preparing", `{}`)
	path := codegraphRegistrationPath + "?hash=" + registrationTestHash + "&test=false"
	for _, row := range []struct {
		name   string
		mutate func(map[string]any)
		signer *oidctest.Key
		want   int
	}{
		{"valid", nil, key, http.StatusOK},
		{"wrong issuer", func(c map[string]any) { c["iss"] = issuer.URL() }, key, http.StatusUnauthorized},
		{"schemeless issuer", func(c map[string]any) { c["iss"] = "accounts.google.com" }, key, http.StatusUnauthorized},
		{"wrong audience", func(c map[string]any) { c["aud"] = "https://dispatch.example/unrelated" }, key, http.StatusUnauthorized},
		{"multiple audiences", func(c map[string]any) {
			c["aud"] = []string{registrationTestAudience, "https://dispatch.example/unrelated"}
		}, key, http.StatusUnauthorized},
		{"wrong subject", func(c map[string]any) { c["sub"] = "123456789012345678902" }, key, http.StatusUnauthorized},
		{"email is not the subject", func(c map[string]any) { c["sub"] = "gate@example.invalid"; c["email"] = registrationTestSubject }, key, http.StatusUnauthorized},
		{"expired", func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() }, key, http.StatusUnauthorized},
		{"wrong signing key", nil, foreignKey, http.StatusUnauthorized},
	} {
		t.Run(row.name, func(t *testing.T) {
			claims := issuer.Claims(registrationTestSubject, registrationTestAudience)
			claims["iss"] = oidc.GoogleIssuer
			if row.mutate != nil {
				row.mutate(claims)
			}
			token := issuer.Mint(t, row.signer, claims)
			answer := agentRequest(t, handler, http.MethodGet, path, nil, token)
			if answer.Code != row.want {
				t.Fatalf("registration = %d %s, want %d", answer.Code, answer.Body, row.want)
			}
			if row.want != http.StatusOK {
				return
			}
			for _, other := range []string{"/api/v1/whoami", "/api/v2/codegraph-engines"} {
				if answer := agentRequest(t, handler, http.MethodGet, other, nil, token); answer.Code != http.StatusUnauthorized {
					t.Errorf("registration credential on %s = %d %s, want 401", other, answer.Code, answer.Body)
				}
			}
		})
	}
	for _, answer := range []*httptest.ResponseRecorder{
		dispatchRequest(t, handler, http.MethodGet, path, nil, ""),
		agentRequest(t, handler, http.MethodGet, path, nil, "invalid-token"),
	} {
		if answer.Code != http.StatusUnauthorized {
			t.Errorf("registration without valid credentials = %d %s, want 401", answer.Code, answer.Body)
		}
	}
	cfg.TokenVerifier = nil
	unconfigured, _, _ := newTestServer(t, testServerOptions{store: db, codegraphRegistration: cfg})
	claims := issuer.Claims(registrationTestSubject, registrationTestAudience)
	claims["iss"] = oidc.GoogleIssuer
	if answer := agentRequest(t, unconfigured, http.MethodGet, path, nil, issuer.Mint(t, key, claims)); answer.Code != http.StatusUnauthorized {
		t.Errorf("registration with the gate verifier disabled = %d %s, want 401", answer.Code, answer.Body)
	}
}

func TestCodegraphEngineRegistrationAllowsTheOwnerProjectAdmin(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{
		admins: []string{"alice"}, codegraphOwnerProject: brokerTestProject,
		codegraphRegistration: registrationTestConfig(),
	})
	seedProject(t, rig, brokerTestProject, "CodeGraph fixture")
	seedProject(t, rig, "OTHER", "Unrelated fixture")
	insertRegistrationTestEngine(t, rig.database, false, "v1.0.0", "preparing", `{}`)
	caller := newBrokerCaller(t)
	admin := signInApproveAnswer(caller.jkt)
	admin.Projects = []string{brokerTestProject}
	rig.broker.Says("registration-owner-admin", admin)
	admin.Projects = []string{"OTHER"}
	rig.broker.Says("registration-other-admin", admin)
	rig.broker.Says("registration-owner-without-person", liveNamedToken(caller.jkt))
	path := codegraphRegistrationPath + "?hash=" + registrationTestHash + "&test=false"
	t.Run("owner_project_admin", func(t *testing.T) {
		if answer := rig.serve(caller.presenting(t, http.MethodGet, path, "registration-owner-admin", nil)); answer.Code != http.StatusOK {
			t.Fatalf("owner project administrator registration = %d %s, want 200", answer.Code, answer.Body)
		}
	})
	t.Run("other_project_admin_refused", func(t *testing.T) {
		if answer := rig.serve(caller.presenting(t, http.MethodGet, path, "registration-other-admin", nil)); answer.Code != http.StatusForbidden ||
			decodeBody[refusalAnswer](t, answer).Code != apicode.AdminRequired.V1Name() {
			t.Fatalf("other project administrator registration = %d %s, want 403 %s", answer.Code, answer.Body, apicode.AdminRequired.V1Name())
		}
	})
	t.Run("owner_project_without_person_scope_refused", func(t *testing.T) {
		if answer := rig.serve(caller.presenting(t, http.MethodGet, path, "registration-owner-without-person", nil)); answer.Code != http.StatusForbidden ||
			decodeBody[refusalAnswer](t, answer).Code != apicode.OAuthScopeRequired.V1Name() ||
			answer.Header().Get("WWW-Authenticate") != insufficientScopeChallenge(model.ScopePerson) {
			t.Fatalf("owner project administrator without person scope = %d %s, challenge %q, want 403 with a person-scope challenge",
				answer.Code, answer.Body, answer.Header().Get("WWW-Authenticate"))
		}
	})
}

func registrationTestConfig() CodegraphRegistrationConfig {
	return CodegraphRegistrationConfig{
		ProductionBuckets: map[string]string{"us-west1": "example-west", "us-central1": "example-central"},
		TestBuckets:       map[string]string{"us-west1": "example-test-west", "us-central1": "example-test-central"},
	}
}

func insertRegistrationTestEngine(t *testing.T, db *store.Store, test bool, release, state, settings string) {
	t.Helper()
	_, err := db.Pool.Exec(t.Context(), `insert into codegraph_engines
		(test, hash, release, archive_sha256, engine_json, settings, state)
		values ($1, $2, $3, $2, '{}', $4::jsonb, $5)`, test, registrationTestHash, release, settings, state)
	if err != nil {
		t.Fatal(err)
	}
}

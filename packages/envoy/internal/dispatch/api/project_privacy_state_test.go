package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const privacyTestStoreSubject = "system:serviceaccount:stores:archive"

func privacyTestStores() PrivacyStores {
	return PrivacyStores{{Subject: privacyTestStoreSubject}: "archive"}
}

func privacyTestToken(t *testing.T, issuer *serviceTokenIssuer, subject string) string {
	t.Helper()
	return issuer.Mint(t, issuer.signing, issuer.Claims(subject, serviceTokenAudience))
}

func privacyTestState(t *testing.T, response *httptest.ResponseRecorder, project, state string, revision int64) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: %d %s, want 200", project, response.Code, response.Body.String())
	}
	type answer struct {
		Project  string `json:"project"`
		State    string `json:"state"`
		Revision int64  `json:"revision"`
	}
	if got, want := decodeBody[answer](t, response), (answer{project, state, revision}); got != want {
		t.Errorf("privacy state = %+v, want %+v", got, want)
	}
}

func seedPrivacyPreparation(t *testing.T, f accessFixture, project, state string, revision int64) {
	t.Helper()
	if _, err := f.database.Pool.Exec(context.Background(), `
		INSERT INTO project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		VALUES ($1, $2, $3, $4, now())`, project, revision, state, accessOwner); err != nil {
		t.Fatalf("seed %s's privacy preparation: %v", project, err)
	}
}

func privacyTestRefusal(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || gateRefusalOf(response).Code != code {
		t.Errorf("privacy refusal = %d %s, want %d %s", response.Code, response.Body.String(), status, code)
	}
}

func TestThePrivacyStateAnswersOnlyListedStores(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	options := testServerOptions{
		oidc: issuer.verifier(t), accessAccounts: []ServiceSubject{{Subject: serviceTokenSubject}}, privacyStores: privacyTestStores(),
	}
	f := newAccessFixture(t, options)
	f.project(t, "PHASE")
	f.project(t, "HIDDEN")
	f.makePrivate(t, "HIDDEN")
	listed := privacyTestToken(t, issuer, privacyTestStoreSubject)
	read := func(path, token string) *httptest.ResponseRecorder {
		return agentRequest(t, f.handler, http.MethodGet, path, nil, token)
	}
	privacyTestState(t, read("/api/v2/projects/PHASE/privacy-state", listed), "PHASE", "public", 0)
	seedPrivacyPreparation(t, f, "PHASE", "preparing", 8)
	var switched int64
	if err := f.database.Pool.QueryRow(t.Context(), `select revision from project_privacy_preparations where project_key = 'HIDDEN'`).Scan(&switched); err != nil {
		t.Fatalf("read the switch that made HIDDEN private: %v", err)
	}
	privacyTestState(t, read("/api/v2/projects/HIDDEN/privacy-state", listed), "HIDDEN", "preparing", switched)
	switched++
	seedPrivacyPreparation(t, f, "HIDDEN", "committed", switched)
	broker := issuer.mint(t, serviceTokenAudience)
	unlisted := privacyTestToken(t, issuer, "system:serviceaccount:stores:unlisted")
	mint := f.send(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "privacy state probe", "scopes": []string{model.ScopePerson}, "projects": []string{"PHASE"},
	}, accessFull)
	wantAccess(t, "mint a person-scoped agent token", mint, http.StatusCreated, apicode.Code{})
	agent := decodeBody[struct {
		Token string `json:"token"`
	}](t, mint).Token
	for _, version := range []string{"/api/v1", "/api/v2"} {
		prefix := version + "/projects/"
		open := prefix + "PHASE/privacy-state"
		hidden := prefix + "HIDDEN/privacy-state"
		missing := prefix + "MISSING/privacy-state"
		privacyTestState(t, read(open, listed), "PHASE", "preparing", 8)
		privacyTestState(t, read(hidden, listed), "HIDDEN", "private", switched)
		wantAccess(t, "listed store reads an unknown project", read(missing, listed), http.StatusNotFound, apicode.ProjectNotFound)
		wantAccess(t, "access-account credential is not a store credential", read(open, broker), http.StatusUnauthorized, apicode.Unauthorized)
		wantAccess(t, "unlisted service credential cannot read privacy state", read(open, unlisted), http.StatusUnauthorized, apicode.Unauthorized)
		wantAccess(t, "listed store cannot read membership", read(prefix+"PHASE/membership", listed), http.StatusUnauthorized, apicode.Unauthorized)
		wantAccess(t, "access account can read membership", read(prefix+"PHASE/membership", broker), http.StatusOK, apicode.Code{})
		privacyTestRefusal(t, f.send(t, http.MethodGet, open, nil, accessFull), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		privacyTestRefusal(t, read(open, agent), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		body := map[string]any{"revision": 8, "held": "held"}
		for _, token := range []string{broker, unlisted} {
			wantAccess(t, "an unlisted service cannot acknowledge", agentRequest(t, f.handler, http.MethodPut, open+"/acks/archive", body, token),
				http.StatusUnauthorized, apicode.Unauthorized)
		}
		privacyTestRefusal(t, f.send(t, http.MethodPut, open+"/acks/archive", body, accessFull), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		privacyTestRefusal(t, agentRequest(t, f.handler, http.MethodPut, open+"/acks/archive", body, agent), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		for _, path := range []string{hidden, missing} {
			privacyTestRefusal(t, f.send(t, http.MethodGet, path, nil, accessFull), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
			privacyTestRefusal(t, read(path, agent), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
			privacyTestRefusal(t, f.send(t, http.MethodPut, path+"/acks/archive", body, accessFull), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
			privacyTestRefusal(t, agentRequest(t, f.handler, http.MethodPut, path+"/acks/archive", body, agent), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		}
	}
	empty := newAccessFixture(t, testServerOptions{oidc: issuer.verifier(t)})
	empty.project(t, "PHASE")
	wantAccess(t, "a service token with no configured store", agentRequest(t, empty.handler, http.MethodGet,
		"/api/v2/projects/PHASE/privacy-state", nil, listed), http.StatusUnauthorized, apicode.Unauthorized)

	t.Run("the access account reads when listed as a store", func(t *testing.T) {
		options.privacyStores = privacyTestStores()
		options.privacyStores[ServiceSubject{Subject: serviceTokenSubject}] = "broker"
		control := newAccessFixture(t, options)
		control.project(t, "PHASE")
		seedPrivacyPreparation(t, control, "PHASE", "preparing", 8)
		for _, version := range []string{"/api/v1", "/api/v2"} {
			response := agentRequest(t, control.handler, http.MethodGet, version+"/projects/PHASE/privacy-state", nil, broker)
			privacyTestState(t, response, "PHASE", "preparing", 8)
		}
	})
}

func TestAnAcknowledgementRecordsOnlyItsOwnStoreAtTheOpenRevision(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	f := newAccessFixture(t, testServerOptions{oidc: issuer.verifier(t), privacyStores: privacyTestStores()})
	f.project(t, "OPEN")
	f.project(t, "OTHER")
	listed := privacyTestToken(t, issuer, privacyTestStoreSubject)
	ack := func(version, project, store, held string, revision int64) *httptest.ResponseRecorder {
		return agentRequest(t, f.handler, http.MethodPut, version+"/projects/"+project+"/privacy-state/acks/"+store,
			map[string]any{"revision": revision, "held": held}, listed)
	}
	first := ack("/api/v2", "OPEN", "archive", "held", 8)
	if first.Code != http.StatusConflict {
		t.Fatalf("ack with no open preparation: %d %s, want 409", first.Code, first.Body.String())
	}
	const stale = "PRIVACY_REVISION_STALE"
	privacyTestRefusal(t, first, http.StatusConflict, stale)
	seedPrivacyPreparation(t, f, "OPEN", "preparing", 8)
	seedPrivacyPreparation(t, f, "OPEN", "preparing", 7)
	seedPrivacyPreparation(t, f, "OTHER", "preparing", 9)
	wantRows := func(count int) {
		t.Helper()
		var got int
		if err := f.database.Pool.QueryRow(context.Background(), `SELECT count(*) FROM project_privacy_acks`).Scan(&got); err != nil || got != count {
			t.Fatalf("acknowledgements = %d (%v), want %d", got, err, count)
		}
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		privacyTestRefusal(t, ack(version, "OPEN", "transcripts", "held", 8), http.StatusForbidden, "PRIVACY_STORE_REQUIRED")
		privacyTestRefusal(t, ack(version, "OPEN", "archive", "held", 7), http.StatusConflict, stale)
		privacyTestRefusal(t, ack(version, "OTHER", "archive", "held", 8), http.StatusConflict, stale)
		privacyTestRefusal(t, ack(version, "ABSENT", "archive", "held", 8), http.StatusNotFound, "PROJECT_NOT_FOUND")
		wantAccess(t, "an invalid hold is refused", ack(version, "OPEN", "archive", "unknown", 8), http.StatusBadRequest, apicode.InvalidBody)
	}
	wantRows(0)
	wantAccess(t, "v1 records the store's hold", ack("/api/v1", "OPEN", "archive", "held", 8), http.StatusOK, apicode.Code{})
	wantRows(1)
	wantAccess(t, "v2 records the same store's acknowledgement", ack("/api/v2", "OTHER", "archive", "none", 9), http.StatusOK, apicode.Code{})
	wantRows(2)
	var held string
	if err := f.database.Pool.QueryRow(context.Background(), `
		SELECT held FROM project_privacy_acks WHERE project_key = 'OPEN' AND revision = 8 AND store = 'archive'`).Scan(&held); err != nil || held != "held" {
		t.Errorf("OPEN revision 8 archive acknowledgement = %q (%v), want held", held, err)
	}
	if err := f.database.Pool.QueryRow(context.Background(), `
		SELECT held FROM project_privacy_acks WHERE project_key = 'OTHER' AND revision = 9 AND store = 'archive'`).Scan(&held); err != nil || held != "none" {
		t.Errorf("OTHER revision 9 archive acknowledgement = %q (%v), want none", held, err)
	}
	retry := func() *httptest.ResponseRecorder {
		t.Helper()
		request := newDispatchRequest(t, http.MethodPut, "/api/v2/projects/OPEN/privacy-state/acks/archive",
			map[string]any{"revision": 8, "held": "held"}, "")
		request.Header.Set("Authorization", "Bearer "+listed)
		request.Header.Set("Idempotency-Key", "archive-revision-8")
		reply := httptest.NewRecorder()
		f.handler.ServeHTTP(reply, request)
		return reply
	}
	wantAccess(t, "a repeat at the open revision", retry(), http.StatusOK, apicode.Code{})
	seedPrivacyPreparation(t, f, "OPEN", "cancelled", 9)
	privacyTestState(t, agentRequest(t, f.handler, http.MethodGet, "/api/v2/projects/OPEN/privacy-state", nil, listed), "OPEN", "public", 9)
	privacyTestRefusal(t, retry(), http.StatusConflict, stale)
	seedPrivacyPreparation(t, f, "OTHER", "committed", 10)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		privacyTestRefusal(t, ack(version, "OPEN", "archive", "held", 9), http.StatusConflict, stale)
		privacyTestRefusal(t, ack(version, "OTHER", "archive", "held", 10), http.StatusConflict, stale)
	}
	wantRows(2)
}

func TestNoRouteWritesAPreparationBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	f := newAccessFixture(t, testServerOptions{oidc: issuer.verifier(t), testHooks: true, privacyStores: privacyTestStores()})
	f.project(t, "TEST")
	listed := privacyTestToken(t, issuer, privacyTestStoreSubject)
	read := func() *httptest.ResponseRecorder {
		return agentRequest(t, f.handler, http.MethodGet, "/api/v2/projects/TEST/privacy-state", nil, listed)
	}
	privacyTestState(t, read(), "TEST", "public", 0)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		wantAccess(t, "owner's switch stays disabled", f.send(t, http.MethodPut, version+"/projects/TEST/access",
			map[string]any{"visibility": "private"}, accessOwner), http.StatusConflict, apicode.PrivateSwitchUnavailable)
	}
	seen := 0
	for _, route := range (&server{deps: f.deps}).routes() {
		path := readOnlyProbePath(route.Pattern)
		if strings.HasSuffix(path, "/privacy-state/acks/x") {
			path = strings.TrimSuffix(path, "/x") + "/archive"
		}
		request := newDispatchRequest(t, route.Method, path, routeProbePayload(route), accessOwner)
		ctx, cancel := context.WithTimeout(request.Context(), 2*time.Second)
		f.handler.ServeHTTP(httptest.NewRecorder(), request.WithContext(ctx))
		cancel()
		seen++
		var count int
		if err := f.database.Pool.QueryRow(context.Background(), `SELECT count(*) FROM project_privacy_preparations`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("after %s %s: %d preparations (%v), want zero", route.Method, path, count, err)
		}
	}
	if seen == 0 {
		t.Fatal("no mounted routes probed")
	}
	seedPrivacyPreparation(t, f, "TEST", "preparing", 1)
	privacyTestState(t, read(), "TEST", "preparing", 1)
}

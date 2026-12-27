package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func visibilitySettings(issuer string) map[string]string {
	return map[string]string{
		"DISPATCH_OIDC_ISSUER":          "machine=" + issuer,
		"DISPATCH_OIDC_AUDIENCE":        "envoy-dispatch",
		projectVisibilityReadersSetting: "system:serviceaccount:envoy:role-service=machine",
	}
}

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	projectVisibilityReadersSetting: testProjectVisibilityReaderSetting,
	oidcSTSIssuersSetting:           testProjectVisibilitySTSSetting,
	oidcIssuerSocketsSetting:        testProjectVisibilityIssuerSocketsSetting,
	projectVisibilitySocketSetting:  testProjectVisibilitySocketSetting,
})

func testProjectVisibilityReaderSetting(t *testing.T) {
	issuer := oidctest.New(t)
	settings := visibilitySettings(issuer.URL())
	boot := resolveWith(t, settings)
	want := []api.ServiceSubject{{Issuer: "machine", Subject: "system:serviceaccount:envoy:role-service"}}
	if !slices.Equal(boot.ProjectVisibilityReaders, want) {
		t.Fatalf("readers = %v, want %v", boot.ProjectVisibilityReaders, want)
	}
	if got := resolveWith(t, nil).ProjectVisibilityReaders; len(got) != 0 {
		t.Fatalf("unset readers = %v", got)
	}
	handler := routerFor(t, boot, routes.AppContextOptions{Store: storetest.Open(t), OIDC: serviceTokenVerifier(boot, oidc.WithWaitArm(testwait.BoundArm(t)))})
	key := issuer.PublishKey(t, "reader")
	for _, tc := range []struct {
		subject string
		want    int
	}{
		{"system:serviceaccount:envoy:role-service", 200}, {"unlisted", 401},
	} {
		request := httptest.NewRequest(http.MethodGet, "/api/v2/projects/MISSING/public-visibility", nil)
		request.Header.Set("Authorization", "Bearer "+issuer.Mint(t, key, issuer.Claims(tc.subject, "envoy-dispatch")))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != tc.want {
			t.Errorf("subject %s = %d %s, want %d", tc.subject, response.Code, response.Body.String(), tc.want)
		}
	}
	for _, entries := range []string{"role-service", "role-service=unknown", "=machine"} {
		settings[projectVisibilityReadersSetting] = entries
		refusedWith(t, settings, projectVisibilityReadersSetting)
	}
	refusedWith(t, map[string]string{projectVisibilityReadersSetting: "role-service"}, projectVisibilityReadersSetting)
	refusedWith(t, map[string]string{"DISPATCH_OIDC_ISSUER": issuer.URL(), "DISPATCH_OIDC_AUDIENCE": "envoy-dispatch", projectVisibilityReadersSetting: "role-service"}, projectVisibilityReadersSetting)
	settings = visibilitySettings(issuer.URL())
	settings["DISPATCH_OIDC_AUDIENCE"] = "envoy-nats"
	refusedWith(t, settings, "DISPATCH_OIDC_AUDIENCE")
}

func testProjectVisibilitySTSSetting(t *testing.T) {
	const role = "arn:aws:iam::123456789012:role/role-service"
	issuer := oidctest.New(t)
	settings := visibilitySettings(issuer.URL())
	settings[oidcSTSIssuersSetting] = "machine"
	settings[projectVisibilityReadersSetting] = role + "=machine"
	boot := resolveWith(t, settings)
	if !slices.Equal(boot.OIDCSTSIssuers, []string{"machine"}) {
		t.Fatalf("STS aliases = %v", boot.OIDCSTSIssuers)
	}
	handler := routerFor(t, boot, routes.AppContextOptions{Store: storetest.Open(t), OIDC: serviceTokenVerifier(boot, oidc.WithWaitArm(testwait.BoundArm(t)))})
	key := issuer.PublishKey(t, "sts")
	for _, tc := range []struct {
		subject   string
		principal any
		want      int
	}{
		{"different-subject", role, 200}, {role, nil, 401}, {role, "bad-role", 401},
	} {
		claims := issuer.Claims(tc.subject, "envoy-dispatch")
		if tc.principal != nil {
			claims["https://sts.amazonaws.com/"] = map[string]any{"principal_id": tc.principal}
		}
		request := httptest.NewRequest(http.MethodGet, "/api/v2/projects/MISSING/public-visibility", nil)
		request.Header.Set("Authorization", "Bearer "+issuer.Mint(t, key, claims))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != tc.want {
			t.Errorf("STS subject %s = %d %s, want %d", tc.subject, response.Code, response.Body.String(), tc.want)
		}
	}
	for _, names := range []string{"unknown", "machine,machine", "machine,", ",", "https://issuer.example"} {
		settings[oidcSTSIssuersSetting] = names
		refusedWith(t, settings, oidcSTSIssuersSetting)
	}
	refusedWith(t, map[string]string{"DISPATCH_OIDC_ISSUER": issuer.URL(), "DISPATCH_OIDC_AUDIENCE": "envoy-dispatch", oidcSTSIssuersSetting: "machine"}, oidcSTSIssuersSetting)
}

func testProjectVisibilityIssuerSocketsSetting(t *testing.T) {
	settings := visibilitySettings("http://issuer.example:8080")
	settings[oidcIssuerSocketsSetting] = "machine=/run/envoy/issuer/issuer.sock"
	boot := resolveWith(t, settings)
	if got := boot.OIDCIssuerSockets["http://issuer.example:8080"]; got != "/run/envoy/issuer/issuer.sock" {
		t.Fatalf("exact issuer socket = %q", got)
	}
	for _, sockets := range []string{"unknown=/run/a.sock", "machine=/run/a.sock,machine=/run/b.sock", "=/run/a.sock", "/run/a.sock", "machine=relative.sock", "machine="} {
		settings[oidcIssuerSocketsSetting] = sockets
		refusedWith(t, settings, oidcIssuerSocketsSetting)
	}
	refusedWith(t, map[string]string{"DISPATCH_OIDC_ISSUER": "http://issuer.example:8080", "DISPATCH_OIDC_AUDIENCE": "envoy-dispatch", oidcIssuerSocketsSetting: "machine=/run/a.sock"}, oidcIssuerSocketsSetting)
}

func testProjectVisibilitySocketSetting(t *testing.T) {
	settings := visibilitySettings("http://issuer.example:8080")
	settings[projectVisibilitySocketSetting] = "/run/envoy/authority/dispatch.sock"
	if got := resolveWith(t, settings).ProjectVisibilitySocket; got != "/run/envoy/authority/dispatch.sock" {
		t.Fatalf("visibility socket = %q", got)
	}
	settings[projectVisibilitySocketSetting] = "relative.sock"
	refusedWith(t, settings, projectVisibilitySocketSetting)
	refusedWith(t, map[string]string{projectVisibilitySocketSetting: "/run/envoy/dispatch.sock"}, projectVisibilitySocketSetting)
}

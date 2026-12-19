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
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_PROJECT_OWNER_FALLBACK": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_PROJECT_OWNER_FALLBACK": " operator@example.com "}); boot.ProjectOwnerFallback != "operator@example.com" {
			t.Errorf("ProjectOwnerFallback = %q", boot.ProjectOwnerFallback)
		}
		if boot := resolveWith(t, nil); boot.ProjectOwnerFallback != "" {
			t.Errorf("unset: ProjectOwnerFallback = %q", boot.ProjectOwnerFallback)
		}
		for _, value := range []string{"Operator@example.com", "operator", "operator@", "@example.com", "operator@example.com,carol@example.com", "op erator@example.com"} {
			refusedWith(t, map[string]string{"DISPATCH_PROJECT_OWNER_FALLBACK": value}, "DISPATCH_PROJECT_OWNER_FALLBACK must be a lowercase email")
		}
		// Its reader, the boot's owner check (store.EnsureProjectOwners), is
		// TestTheOwnerFallbackGrantsAnOwnerAtBoot, whose two process boots run beside the
		// package's other tests.
	},
	"DISPATCH_PROJECT_REPOSITORY_READERS": func(t *testing.T) {
		const reader, other = "system:serviceaccount:cipher:cipherd", "system:serviceaccount:legion:legion-worker"
		if boot := resolveWith(t, map[string]string{"DISPATCH_PROJECT_REPOSITORY_READERS": " " + reader + "\n\t" + other + " "}); !slices.Equal(boot.ProjectRepositoryReaders, []api.ServiceSubject{{Subject: reader}, {Subject: other}}) {
			t.Errorf("ProjectRepositoryReaders = %q, want each whitespace-separated subject, of no named issuer", boot.ProjectRepositoryReaders)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_PROJECT_REPOSITORY_READERS": " "}); boot.ProjectRepositoryReaders != nil {
			t.Errorf("a blank value: ProjectRepositoryReaders = %q, want none", boot.ProjectRepositoryReaders)
		}
		// Beside named issuers each entry names its issuer, and a token matches it only from that
		// issuer (TestEachListedSubjectIsAdmittedOnlyFromItsOwnIssuer).
		const bare, named = "https://first.example/id/CLUSTER", "cipher=https://first.example/id/CLUSTER,dispatch=https://second.example/id/CLUSTER"
		withIssuers := func(issuers, readers string) map[string]string {
			return map[string]string{"DISPATCH_OIDC_ISSUER": issuers, "DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_PROJECT_REPOSITORY_READERS": readers}
		}
		if boot := resolveWith(t, withIssuers(named, reader+"=cipher "+other+"=dispatch")); !slices.Equal(boot.ProjectRepositoryReaders, []api.ServiceSubject{{Issuer: "cipher", Subject: reader}, {Issuer: "dispatch", Subject: other}}) {
			t.Errorf("entries naming their issuers: ProjectRepositoryReaders = %q, want each subject with its issuer", boot.ProjectRepositoryReaders)
		}
		refusedWith(t, withIssuers(named, reader), `DISPATCH_PROJECT_REPOSITORY_READERS gives the entry "`+reader+`" no issuer, but DISPATCH_OIDC_ISSUER names its issuers, cipher, dispatch`)
		refusedWith(t, withIssuers(named, reader+"=broker"), `DISPATCH_PROJECT_REPOSITORY_READERS names the issuer "broker" in the entry "`+reader+`=broker", which DISPATCH_OIDC_ISSUER does not hold: its issuers are cipher, dispatch`)
		refusedWith(t, withIssuers(named, "=cipher"), `DISPATCH_PROJECT_REPOSITORY_READERS gives the entry "=cipher" no subject`)
		refusedWith(t, withIssuers(bare, reader+"=cipher"), `DISPATCH_PROJECT_REPOSITORY_READERS names the issuer of the entry "`+reader+`=cipher", but DISPATCH_OIDC_ISSUER is unset or one bare issuer URL`)
		refusedWith(t, map[string]string{"DISPATCH_PROJECT_REPOSITORY_READERS": reader + "=cipher"}, "DISPATCH_OIDC_ISSUER is unset or one bare issuer URL")
		// The route the router serves: the listed subject's verified service-account token is
		// admitted and told the project is not held, and with the setting unset it is refused.
		t.Run("router", func(t *testing.T) {
			issuer := oidctest.New(t)
			key := issuer.PublishKey(t, "service-token-key")
			verifier := oidc.NewVerifierSet([]oidc.NamedIssuer{{URL: issuer.URL()}}, "dispatch")
			token := issuer.Mint(t, key, issuer.Claims(reader, "dispatch"))
			database := storetest.Open(t)
			read := func(boot bootConfig) (int, string) {
				request := httptest.NewRequest(http.MethodGet, "/api/v2/access/projects/GONE/repositories", nil)
				request.Header.Set("Authorization", "Bearer "+token)
				response := httptest.NewRecorder()
				routerFor(t, boot, routes.AppContextOptions{Store: database, OIDC: verifier}).ServeHTTP(response, request)
				return response.Code, errorCode(response)
			}
			if status, code := read(resolveWith(t, map[string]string{"DISPATCH_PROJECT_REPOSITORY_READERS": reader})); status != http.StatusNotFound || code != "PROJECT_NOT_FOUND" {
				t.Errorf("listed: the read answered %d %s, want 404 PROJECT_NOT_FOUND", status, code)
			}
			if status, code := read(resolveWith(t, nil)); status != http.StatusForbidden || code != "PROJECT_REPOSITORY_READER_REQUIRED" {
				t.Errorf("unset: the read answered %d %s, want 403 PROJECT_REPOSITORY_READER_REQUIRED", status, code)
			}
		})
	},
})

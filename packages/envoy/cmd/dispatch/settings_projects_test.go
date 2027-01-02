package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type subjectVerifier string

func (subject subjectVerifier) VerifyClaims(context.Context, string, ...any) (string, oidc.Claims, error) {
	return "", oidc.Claims{Subject: string(subject)}, nil
}

func accessAccountsHeld(t *testing.T, boot bootConfig, subject string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/access/person?person=someone@example.com", nil)
	request.Header.Set("Authorization", "Bearer header.payload.signature")
	response := httptest.NewRecorder()
	routerFor(t, boot, routes.AppContextOptions{Store: storetest.Open(t), OIDC: subjectVerifier(subject)}).ServeHTTP(response, request)
	return response
}

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_ADMINS": func(t *testing.T) {
		t.Parallel()
		boot, err := resolveBootConfig(envGetter(headerIdentityEnvironment(map[string]string{
			"DISPATCH_ADMINS": " admin@example.com, ,admin@example.com,other@example.com ",
		})))
		if err != nil || !slices.Equal(boot.Admins, []string{"admin@example.com", "other@example.com"}) {
			t.Errorf("Admins = %v, %v; want admin@example.com and other@example.com", boot.Admins, err)
		}
		if unset := resolveWith(t, nil); unset.Admins != nil {
			t.Errorf("unset: Admins = %v, want nobody", unset.Admins)
		}
		for value, place := range map[string]string{"Carol@example.com": "entry 1", "admin@example.com,carol": "entry 2"} {
			_, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_ADMINS": value}))
			if err == nil || !strings.Contains(err.Error(), "DISPATCH_ADMINS must be a comma-separated list of lowercase emails; "+place) ||
				strings.Contains(strings.ToLower(err.Error()), "carol") {
				t.Errorf("DISPATCH_ADMINS=%q: err = %v, want a refusal naming %s and no value", value, err, place)
			}
		}
		handler := routerFor(t, boot, routes.AppContextOptions{People: peopleStore(t), Store: storetest.Open(t)})
		for login, status := range map[string]int{"admin@example.com": http.StatusOK, "member@example.com": http.StatusForbidden} {
			request := httptest.NewRequest(http.MethodGet, "/api/v2/members", nil)
			request.Header.Set("X-Dispatch-User", login)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != status {
				t.Errorf("GET /api/v2/members as %s: %d %s, want %d", login, response.Code, response.Body.String(), status)
			}
		}
	},
	"DISPATCH_ACCESS_ACCOUNTS": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_ACCESS_ACCOUNTS": " system:serviceaccount:secrets:broker ,, other "})
		if !slices.Equal(boot.AccessAccounts, []core.ServiceSubject{{Subject: "system:serviceaccount:secrets:broker"}, {Subject: "other"}}) {
			t.Errorf("AccessAccounts = %v, want each comma-separated subject, of no named issuer", boot.AccessAccounts)
		}
		if unset := resolveWith(t, nil); unset.AccessAccounts != nil {
			t.Errorf("unset: AccessAccounts = %v, want none", unset.AccessAccounts)
		}
		const broker, named = "system:serviceaccount:secrets:broker", "cipher=https://first.example/id/CLUSTER,dispatch=https://second.example/id/CLUSTER"
		withIssuers := func(accounts string) map[string]string {
			return map[string]string{"DISPATCH_OIDC_ISSUER": named, "DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_ACCESS_ACCOUNTS": accounts}
		}
		if boot := resolveWith(t, withIssuers(broker+"=cipher, other=dispatch")); !slices.Equal(boot.AccessAccounts, []core.ServiceSubject{{Issuer: "cipher", Subject: broker}, {Issuer: "dispatch", Subject: "other"}}) {
			t.Errorf("entries naming their issuers: AccessAccounts = %v, want each subject with its issuer", boot.AccessAccounts)
		}
		refusedWith(t, withIssuers(broker), `DISPATCH_ACCESS_ACCOUNTS gives the entry "`+broker+`" no issuer, but DISPATCH_OIDC_ISSUER names its issuers, cipher, dispatch`)
		refusedWith(t, map[string]string{"DISPATCH_ACCESS_ACCOUNTS": broker + "=cipher"}, "DISPATCH_OIDC_ISSUER is unset or one bare issuer URL")
		if response := accessAccountsHeld(t, boot, broker); response.Code != http.StatusOK {
			t.Errorf("the access answer to a named subject: %d %s, want 200", response.Code, response.Body.String())
		}
		if response := accessAccountsHeld(t, boot, "system:serviceaccount:legion:worker"); response.Code != http.StatusUnauthorized ||
			!strings.Contains(response.Body.String(), "UNAUTHORIZED") {
			t.Errorf("the access answer to another subject: %d %s, want 401 UNAUTHORIZED", response.Code, response.Body.String())
		}
	},
	"DISPATCH_PRIVACY_STORES": func(t *testing.T) {
		t.Parallel()
		const subject = "system:serviceaccount:stores:archive"
		first, second := oidctest.New(t), oidctest.New(t)
		settings := map[string]string{
			"DISPATCH_OIDC_ISSUER":    "first=" + first.URL() + ",second=" + second.URL(),
			"DISPATCH_OIDC_AUDIENCE":  "dispatch",
			"DISPATCH_PRIVACY_STORES": "archive/ " + subject + "=first",
		}
		database := storetest.Open(t)
		for _, tc := range []struct {
			issuer *oidctest.Issuer
			status int
			code   string
		}{
			{first, http.StatusNotFound, "PROJECT_NOT_FOUND"},
			{second, http.StatusUnauthorized, "UNAUTHORIZED"},
		} {
			boot := resolveWith(t, settings)
			handler := routerFor(t, boot, routes.AppContextOptions{Store: database, OIDC: serviceTokenVerifier(boot)})
			request := httptest.NewRequest(http.MethodGet, "/api/v2/projects/GONE/privacy-state", nil)
			token := tc.issuer.Mint(t, tc.issuer.PublishKey(t, "archive"), tc.issuer.Claims(subject, "dispatch"))
			request.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.status || errorCode(response) != tc.code {
				t.Errorf("privacy state from %s: %d %s, want %d %s", tc.issuer.URL(), response.Code, response.Body.String(), tc.status, tc.code)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_PRIVACY_STORES": subject}, "entry 1")
		refusedWith(t, map[string]string{"DISPATCH_PRIVACY_STORES": "archive/" + subject + "=first"}, "one bare issuer URL")
		settings["DISPATCH_PRIVACY_STORES"] = "archive/" + subject
		refusedWith(t, settings, "no issuer")
		settings["DISPATCH_PRIVACY_STORES"] = "archive/" + subject + "=first,other/" + subject + "=first"
		refusedWith(t, settings, "more than one store")
	},
	"DISPATCH_PRIVATE_SWITCH": func(t *testing.T) {
		for value, projects := range map[string][]string{"": nil, " ": nil, "ACME": {"ACME"}, " ACME , BETA,ACME ": {"ACME", "BETA"}} {
			boot := resolveWith(t, map[string]string{"DISPATCH_PRIVATE_SWITCH": value})
			if options := appContextOptions(boot, routes.AppContextOptions{}); !slices.Equal(options.PrivateSwitch, projects) {
				t.Errorf("DISPATCH_PRIVATE_SWITCH=%q: PrivateSwitch = %q, want %q", value, options.PrivateSwitch, projects)
			}
		}
		for _, value := range []string{"on", "ACME,,BETA", "ACME BETA"} {
			refusedWith(t, map[string]string{"DISPATCH_PRIVATE_SWITCH": value}, "invalid DISPATCH_PRIVATE_SWITCH")
		}
		resolveWith(t, map[string]string{"DISPATCH_NATS_DISABLED": "", "NATS_NKEY_SEED": "seed", "DISPATCH_PRIVATE_SWITCH": "ACME"})
	},
	"DISPATCH_PRIVATE_SWITCH_CONFIRMED_BY": func(t *testing.T) {
		const account = "/system:serviceaccount:stores:one"
		for _, row := range []struct {
			confirmedBy, stores string
			waits               bool
		}{
			{"", "", false},
			{" ", "archive" + account, false},
			{" session-databases ", "", true},
			{"session-databases", "archive" + account, true},
			{"", "session-databases" + account, true},
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_PRIVATE_SWITCH_CONFIRMED_BY": row.confirmedBy, "DISPATCH_PRIVACY_STORES": row.stores})
			if boot.SwitchWaitsForSessionDatabases != row.waits {
				t.Errorf("confirmed by %q beside the stores %q: a switch to private waits for the session databases: %t, want %t", row.confirmedBy, row.stores, boot.SwitchWaitsForSessionDatabases, row.waits)
			}
			if row.stores == "" && len(boot.PrivacyStores) != 0 {
				t.Errorf("confirmed by %q alone lets %v speak for a store, want nobody", row.confirmedBy, boot.PrivacyStores)
			}
		}
		for _, value := range []string{"archive", "session-databases" + account} {
			refusedWith(t, map[string]string{"DISPATCH_PRIVATE_SWITCH_CONFIRMED_BY": value}, "invalid DISPATCH_PRIVATE_SWITCH_CONFIRMED_BY")
		}
	},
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
	},
	"DISPATCH_EXCLUSION_ROSTER_READERS": func(t *testing.T) {
		const setting = "DISPATCH_EXCLUSION_ROSTER_READERS"
		if got := resolveWith(t, map[string]string{setting: "ACME=roster-job OTHER=another-job"}).ExclusionRosterReaders; len(got) != 2 || got["ACME"] != "roster-job" || got["OTHER"] != "another-job" {
			t.Errorf("wrong project-to-service grants: %v", got)
		}
		if got := resolveWith(t, nil).ExclusionRosterReaders; len(got) != 0 {
			t.Errorf("unset setting admits a reader: %v", got)
		}
		for _, invalid := range []string{"*=roster-job", "ACME=", "ACME=*", "acme=roster-job", "ACME=roster-job ACME=other-job"} {
			refusedWith(t, map[string]string{setting: invalid}, setting)
		}
	},
	"DISPATCH_PROJECT_REPOSITORY_READERS": func(t *testing.T) {
		t.Parallel()
		const reader, other = "system:serviceaccount:cipher:cipherd", "system:serviceaccount:legion:legion-worker"
		if boot := resolveWith(t, map[string]string{"DISPATCH_PROJECT_REPOSITORY_READERS": " " + reader + "\n\t" + other + " "}); !slices.Equal(boot.ProjectRepositoryReaders, []core.ServiceSubject{{Subject: reader}, {Subject: other}}) {
			t.Errorf("ProjectRepositoryReaders = %q, want each whitespace-separated subject, of no named issuer", boot.ProjectRepositoryReaders)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_PROJECT_REPOSITORY_READERS": " "}); boot.ProjectRepositoryReaders != nil {
			t.Errorf("a blank value: ProjectRepositoryReaders = %q, want none", boot.ProjectRepositoryReaders)
		}
		const bare, named = "https://first.example/id/CLUSTER", "cipher=https://first.example/id/CLUSTER,dispatch=https://second.example/id/CLUSTER"
		withIssuers := func(issuers, readers string) map[string]string {
			return map[string]string{"DISPATCH_OIDC_ISSUER": issuers, "DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_PROJECT_REPOSITORY_READERS": readers}
		}
		if boot := resolveWith(t, withIssuers(named, reader+"=cipher "+other+"=dispatch")); !slices.Equal(boot.ProjectRepositoryReaders, []core.ServiceSubject{{Issuer: "cipher", Subject: reader}, {Issuer: "dispatch", Subject: other}}) {
			t.Errorf("entries naming their issuers: ProjectRepositoryReaders = %q, want each subject with its issuer", boot.ProjectRepositoryReaders)
		}
		refusedWith(t, withIssuers(named, reader), `DISPATCH_PROJECT_REPOSITORY_READERS gives the entry "`+reader+`" no issuer, but DISPATCH_OIDC_ISSUER names its issuers, cipher, dispatch`)
		refusedWith(t, withIssuers(named, reader+"=broker"), `DISPATCH_PROJECT_REPOSITORY_READERS names the issuer "broker" in the entry "`+reader+`=broker", which DISPATCH_OIDC_ISSUER does not hold: its issuers are cipher, dispatch`)
		refusedWith(t, withIssuers(named, "=cipher"), `DISPATCH_PROJECT_REPOSITORY_READERS gives the entry "=cipher" no subject`)
		refusedWith(t, withIssuers(bare, reader+"=cipher"), `DISPATCH_PROJECT_REPOSITORY_READERS names the issuer of the entry "`+reader+`=cipher", but DISPATCH_OIDC_ISSUER is unset or one bare issuer URL`)
		refusedWith(t, map[string]string{"DISPATCH_PROJECT_REPOSITORY_READERS": reader + "=cipher"}, "DISPATCH_OIDC_ISSUER is unset or one bare issuer URL")
		t.Run("router", func(t *testing.T) {
			issuer := oidctest.New(t)
			key := issuer.PublishKey(t, "service-token-key")
			verifier := oidc.NewVerifierSet([]oidc.NamedIssuer{{URL: issuer.URL()}}, "dispatch", oidc.WithWaitArm(testwait.BoundArm(t)))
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
	"DISPATCH_SESSION_MOVE_CONSUMERS": func(t *testing.T) {
		const watch = "system:serviceaccount:agent-sessions:agent-session-watch"
		if boot := resolveWith(t, map[string]string{"DISPATCH_SESSION_MOVE_CONSUMERS": " " + watch + " "}); !slices.Equal(boot.SessionMoveConsumers, []core.ServiceSubject{{Subject: watch}}) {
			t.Errorf("SessionMoveConsumers = %q, want the one subject, of no named issuer", boot.SessionMoveConsumers)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_SESSION_MOVE_CONSUMERS": " "}); boot.SessionMoveConsumers != nil {
			t.Errorf("a blank value: SessionMoveConsumers = %q, want none", boot.SessionMoveConsumers)
		}
		refusedWith(t, map[string]string{"DISPATCH_SESSION_MOVE_CONSUMERS": watch + "=cipher"}, "DISPATCH_OIDC_ISSUER is unset or one bare issuer URL")
	},
	legacyWatchSetting: func(t *testing.T) {
		refusedWith(t, map[string]string{
			legacyWatchSetting:                testLegacyWatch + "=central",
			"DISPATCH_SESSION_MOVE_CONSUMERS": testLegacyWatch + "=central",
			"DISPATCH_OIDC_ISSUER":            "central=https://watch.example",
			"DISPATCH_OIDC_AUDIENCE":          "dispatch",
		}, legacyAccountSetting)
	},
	legacyAccountSetting: func(t *testing.T) {
		refusedWith(t, map[string]string{legacyAccountSetting: testLegacyAccount}, legacyWatchSetting)
	},
})

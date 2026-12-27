package main

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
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
		if !slices.Equal(boot.AccessAccounts, []api.ServiceSubject{{Subject: "system:serviceaccount:secrets:broker"}, {Subject: "other"}}) {
			t.Errorf("AccessAccounts = %v, want each comma-separated subject, of no named issuer", boot.AccessAccounts)
		}
		if unset := resolveWith(t, nil); unset.AccessAccounts != nil {
			t.Errorf("unset: AccessAccounts = %v, want none", unset.AccessAccounts)
		}
		const broker, named = "system:serviceaccount:secrets:broker", "cipher=https://first.example/id/CLUSTER,dispatch=https://second.example/id/CLUSTER"
		withIssuers := func(accounts string) map[string]string {
			return map[string]string{"DISPATCH_OIDC_ISSUER": named, "DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_ACCESS_ACCOUNTS": accounts}
		}
		if boot := resolveWith(t, withIssuers(broker+"=cipher, other=dispatch")); !slices.Equal(boot.AccessAccounts, []api.ServiceSubject{{Issuer: "cipher", Subject: broker}, {Issuer: "dispatch", Subject: "other"}}) {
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
	"DISPATCH_LISTENER_ACCOUNTS": func(t *testing.T) {
		const listed, unlisted = "system:serviceaccount:envoy:listener", "system:serviceaccount:legion:worker"
		const store, reader = "system:serviceaccount:stores:archive", "system:serviceaccount:cipher:cipherd"
		first, second := oidctest.New(t), oidctest.New(t)
		keys := map[*oidctest.Issuer]*oidctest.Key{first: first.PublishKey(t, "listener"), second: second.PublishKey(t, "listener")}
		bare := map[string]string{"DISPATCH_OIDC_ISSUER": first.URL(), "DISPATCH_OIDC_AUDIENCE": "dispatch"}
		with := maps.Clone(bare)
		with["DISPATCH_LISTENER_ACCOUNTS"] = "machine-1/ " + listed + ", ,machine-1/system:serviceaccount:envoy:second"
		beside := maps.Clone(with)
		beside["DISPATCH_PRIVACY_STORES"] = "archive/" + store
		readers := maps.Clone(with)
		readers["DISPATCH_PROJECT_REPOSITORY_READERS"] = reader
		named := maps.Clone(bare)
		named["DISPATCH_OIDC_ISSUER"] = "first=" + first.URL() + ",second=" + second.URL()
		named["DISPATCH_LISTENER_ACCOUNTS"] = "machine-1/" + listed + "=first"
		database := storetest.Open(t)
		var unrestricted []string
		for _, row := range []struct {
			name                         string
			from                         *oidctest.Issuer
			subject                      string
			settings                     map[string]string
			whoami, repositories, report int
			code                         string
		}{
			{"an unlisted account beside no list", first, unlisted, bare, http.StatusOK, http.StatusForbidden, http.StatusUnauthorized, "UNAUTHORIZED"},
			{"an unlisted account beside this list alone", first, unlisted, with, http.StatusOK, http.StatusForbidden, http.StatusUnauthorized, "UNAUTHORIZED"},
			{"the listed account, this list alone", first, listed, with, http.StatusOK, http.StatusForbidden, http.StatusBadRequest, "INVALID_BODY"},
			{"the listed account beside another list", first, listed, beside, http.StatusUnauthorized, http.StatusUnauthorized, http.StatusBadRequest, "INVALID_BODY"},
			{"an unlisted account beside another list", first, unlisted, beside, http.StatusUnauthorized, http.StatusUnauthorized, http.StatusUnauthorized, "UNAUTHORIZED"},
			{"the other list's account", first, store, beside, http.StatusUnauthorized, http.StatusUnauthorized, http.StatusUnauthorized, "UNAUTHORIZED"},
			{"the listed account beside the repository readers", first, listed, readers, http.StatusUnauthorized, http.StatusUnauthorized, http.StatusBadRequest, "INVALID_BODY"},
			{"an unlisted account beside the repository readers", first, unlisted, readers, http.StatusUnauthorized, http.StatusUnauthorized, http.StatusUnauthorized, "UNAUTHORIZED"},
			{"the repository reader", first, reader, readers, http.StatusUnauthorized, http.StatusNotFound, http.StatusUnauthorized, "UNAUTHORIZED"},
			{"the listed account of a named issuer, this list alone", first, listed, named, http.StatusUnauthorized, http.StatusUnauthorized, http.StatusBadRequest, "INVALID_BODY"},
			{"the same subject from the other named issuer", second, listed, named, http.StatusUnauthorized, http.StatusUnauthorized, http.StatusUnauthorized, "UNAUTHORIZED"},
		} {
			boot := resolveWith(t, row.settings)
			handler := routerFor(t, boot, routes.AppContextOptions{Store: database, OIDC: serviceTokenVerifier(boot)})
			call := func(method, path, body string) *httptest.ResponseRecorder {
				request := httptest.NewRequest(method, path, strings.NewReader(body))
				request.Header.Set("Authorization", "Bearer "+row.from.Mint(t, keys[row.from], row.from.Claims(row.subject, "dispatch")))
				request.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response
			}
			read := call(http.MethodGet, "/api/v1/whoami", "")
			if read.Code != row.whoami {
				t.Errorf("%s reads whoami: %d %s, want %d", row.name, read.Code, read.Body.String(), row.whoami)
			}
			if row.subject == unlisted && row.whoami == http.StatusOK {
				unrestricted = append(unrestricted, read.Body.String())
			}
			if read := call(http.MethodGet, "/api/v2/access/projects/GONE/repositories", ""); read.Code != row.repositories {
				t.Errorf("%s reads a project's repositories: %d %s, want %d", row.name, read.Code, read.Body.String(), row.repositories)
			}
			if report := call(http.MethodPost, "/api/v2/delivery-reports", `{}`); report.Code != row.report || errorCode(report) != row.code {
				t.Errorf("%s reports: %d %s, want %d %s", row.name, report.Code, report.Body.String(), row.report, row.code)
			}
		}
		if len(unrestricted) != 2 || unrestricted[0] != unrestricted[1] {
			t.Errorf("an unlisted account reads whoami as %q with no list and with this one, want one answer", unrestricted)
		}
		refusedWith(t, map[string]string{"DISPATCH_LISTENER_ACCOUNTS": listed}, "<machine id>/<subject>")
		refusedWith(t, map[string]string{"DISPATCH_LISTENER_ACCOUNTS": "machine-1/" + listed + "=first"}, "one bare issuer URL")
		with["DISPATCH_LISTENER_ACCOUNTS"] = "machine-1/" + listed + ",machine-2/" + listed
		refusedWith(t, with, "more than one machine id")
		with["DISPATCH_OIDC_ISSUER"], with["DISPATCH_LISTENER_ACCOUNTS"] = "first="+first.URL(), "machine-1/"+listed
		refusedWith(t, with, "no issuer")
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
	"DISPATCH_NEW_ISSUE_LABEL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_NEW_ISSUE_LABEL": " from-the-bar "}); boot.NewIssueLabel != "from-the-bar" {
			t.Errorf("NewIssueLabel = %q", boot.NewIssueLabel)
		}
		if boot := resolveWith(t, map[string]string{}); boot.NewIssueLabel != "" {
			t.Errorf("unset: NewIssueLabel = %q, want the issue to carry no label", boot.NewIssueLabel)
		}
	},
	"DISPATCH_NEW_ISSUE_SESSION": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_NEW_ISSUE_SESSION": " 0199e2a0-1111-7000-8000-000000000001 "}); boot.NewIssueSession != "0199e2a0-1111-7000-8000-000000000001" {
			t.Errorf("NewIssueSession = %q", boot.NewIssueSession)
		}
		if boot := resolveWith(t, map[string]string{}); boot.NewIssueSession != "" {
			t.Errorf("unset: NewIssueSession = %q, want no conversation started", boot.NewIssueSession)
		}
	},
	"DISPATCH_SPEC_ROOTS": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_SPEC_ROOTS": " ACME-1 "}); boot.SpecRoots != "ACME-1" {
			t.Errorf("SpecRoots = %q", boot.SpecRoots)
		}
		if boot := resolveWith(t, map[string]string{}); boot.SpecRoots != "" {
			t.Errorf("unset: SpecRoots = %q, want no root named", boot.SpecRoots)
		}
		documents := docs.New(docs.Deps{Events: events.NewBroker()})
		t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
		refused := map[string]string{"DISPATCH_SPEC_ROOTS": "acme-1"}
		if _, err := api.NewSpecForm(resolveWith(t, refused).SpecRoots, text.Origins{}, documents); err == nil || !strings.Contains(err.Error(), "DISPATCH_SPEC_ROOTS") {
			t.Errorf("DISPATCH_SPEC_ROOTS=acme-1: build the form of The Spec = %v, want a refusal naming DISPATCH_SPEC_ROOTS", err)
		}
		refused["DATABASE_URL"] = storetest.Open(t).Pool.Config().ConnString()
		refused["XDG_CONFIG_HOME"] = t.TempDir()
		for _, backfill := range []string{"backfill-block-ids", "backfill-anchor-blocks"} {
			var stdout, stderr bytes.Buffer
			if code := runSubcommand(context.Background(), []string{backfill}, envGetter(refused), &stdout, &stderr); code != 1 ||
				!strings.Contains(stdout.String(), backfill+": invalid DISPATCH_SPEC_ROOTS") {
				t.Errorf("%s with DISPATCH_SPEC_ROOTS=acme-1: exit %d, stdout %q, want exit 1 and a refusal naming DISPATCH_SPEC_ROOTS", backfill, code, stdout.String())
			}
		}
	},
	"DISPATCH_PARENT_STATUS_RULE_PROJECTS": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE_PROJECTS": " ACME , BETA,ACME "}); !slices.Equal(boot.ParentStatusRuleProjects, []string{"ACME", "BETA"}) {
			t.Errorf("ParentStatusRuleProjects = %q, want [ACME BETA]", boot.ParentStatusRuleProjects)
		}
		for _, overrides := range []map[string]string{{}, {"DISPATCH_PARENT_STATUS_RULE_PROJECTS": " "}} {
			if boot := resolveWith(t, overrides); boot.ParentStatusRuleProjects != nil {
				t.Errorf("%v: ParentStatusRuleProjects = %q, want no project", overrides, boot.ParentStatusRuleProjects)
			}
		}
		for _, value := range []string{"acme", "ACME,,BETA", "ACME BETA"} {
			refusedWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE_PROJECTS": value}, "DISPATCH_PARENT_STATUS_RULE_PROJECTS")
		}
		refusedWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE": "on"}, "DISPATCH_PARENT_STATUS_RULE_PROJECTS")
		if rule, err := api.NewParentStatusRule(t.Context(), nil, resolveWith(t, nil).ParentStatusRuleProjects); err != nil || rule.On() {
			t.Errorf("unset: the rule is on=%t (%v), want the rule off and no error", rule.On(), err)
		}
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice')`); err != nil {
			t.Fatalf("seed the project ACME: %v", err)
		}
		listed := resolveWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE_PROJECTS": "ACME,BETA"}).ParentStatusRuleProjects
		if _, err := api.NewParentStatusRule(t.Context(), database.Pool, listed); err == nil || !strings.Contains(err.Error(), "BETA") {
			t.Errorf("DISPATCH_PARENT_STATUS_RULE_PROJECTS=ACME,BETA with no BETA: the rule answered %v, want a refusal naming BETA", err)
		}
		listed = resolveWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE_PROJECTS": "ACME"}).ParentStatusRuleProjects
		if rule, err := api.NewParentStatusRule(t.Context(), database.Pool, listed); err != nil || !rule.On() {
			t.Errorf("DISPATCH_PARENT_STATUS_RULE_PROJECTS=ACME: the rule is on=%t (%v), want the rule on and no error", rule.On(), err)
		}
	},
})

package main

import (
	"bytes"
	"context"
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

// subjectVerifier is a service-token verifier that takes every token as one its subject signed,
// under the one bare issuer URL, for a case whose reader is a route that admits service accounts by
// subject.
type subjectVerifier string

func (subject subjectVerifier) Verify(context.Context, string) (string, oidc.Claims, error) {
	return "", oidc.Claims{Subject: string(subject)}, nil
}

// accessAccountsHeld is the answer of GET /api/v1/access/person to a service token of subject on
// the router boot builds, which admits the entries DISPATCH_ACCESS_ACCOUNTS names alone.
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
		// Lowercase emails, each trimmed and named once; unset, nobody.
		boot, err := resolveBootConfig(envGetter(headerIdentityEnvironment(map[string]string{
			"DISPATCH_ADMINS": " admin@example.com, ,admin@example.com,other@example.com ",
		})))
		if err != nil || !slices.Equal(boot.Admins, []string{"admin@example.com", "other@example.com"}) {
			t.Errorf("Admins = %v, %v; want admin@example.com and other@example.com", boot.Admins, err)
		}
		if unset := resolveWith(t, nil); unset.Admins != nil {
			t.Errorf("unset: Admins = %v, want nobody", unset.Admins)
		}
		// A refusal names the entry by its place and never by its text, which can be an email.
		for value, place := range map[string]string{"Carol@example.com": "entry 1", "admin@example.com,carol": "entry 2"} {
			_, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_ADMINS": value}))
			if err == nil || !strings.Contains(err.Error(), "DISPATCH_ADMINS must be a comma-separated list of lowercase emails; "+place) ||
				strings.Contains(strings.ToLower(err.Error()), "carol") {
				t.Errorf("DISPATCH_ADMINS=%q: err = %v, want a refusal naming %s and no value", value, err, place)
			}
		}
		// Its reader: the members route admits a person it names and refuses any other.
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
		// Subjects, each trimmed; unset, none.
		boot := resolveWith(t, map[string]string{"DISPATCH_ACCESS_ACCOUNTS": " system:serviceaccount:secrets:broker ,, other "})
		if !slices.Equal(boot.AccessAccounts, []api.ServiceSubject{{Subject: "system:serviceaccount:secrets:broker"}, {Subject: "other"}}) {
			t.Errorf("AccessAccounts = %v, want each comma-separated subject, of no named issuer", boot.AccessAccounts)
		}
		if unset := resolveWith(t, nil); unset.AccessAccounts != nil {
			t.Errorf("unset: AccessAccounts = %v, want none", unset.AccessAccounts)
		}
		// Beside named issuers each entry names its issuer, as DISPATCH_PROJECT_REPOSITORY_READERS's
		// do (serviceSubjects), and a token matches it only from that issuer.
		const broker, named = "system:serviceaccount:secrets:broker", "cipher=https://first.example/id/CLUSTER,dispatch=https://second.example/id/CLUSTER"
		withIssuers := func(accounts string) map[string]string {
			return map[string]string{"DISPATCH_OIDC_ISSUER": named, "DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_ACCESS_ACCOUNTS": accounts}
		}
		if boot := resolveWith(t, withIssuers(broker+"=cipher, other=dispatch")); !slices.Equal(boot.AccessAccounts, []api.ServiceSubject{{Issuer: "cipher", Subject: broker}, {Issuer: "dispatch", Subject: "other"}}) {
			t.Errorf("entries naming their issuers: AccessAccounts = %v, want each subject with its issuer", boot.AccessAccounts)
		}
		refusedWith(t, withIssuers(broker), `DISPATCH_ACCESS_ACCOUNTS gives the entry "`+broker+`" no issuer, but DISPATCH_OIDC_ISSUER names its issuers, cipher, dispatch`)
		refusedWith(t, map[string]string{"DISPATCH_ACCESS_ACCOUNTS": broker + "=cipher"}, "DISPATCH_OIDC_ISSUER is unset or one bare issuer URL")
		// Its reader: the access answers admit a service token whose subject it names, and refuse
		// one it does not: while it names an entry, a token no entry names is a bearer Dispatch does
		// not know there, as on every route.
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
		// Its reader, the boot's owner check (projectowners.EnsureProjectOwners), is
		// TestTheOwnerFallbackGrantsAnOwnerAtBoot, whose two process boots run beside the
		// package's other tests.
	},
	"DISPATCH_NEW_ISSUE_LABEL": func(t *testing.T) {
		// The label an issue the bar files from a person's typed words carries, trimmed as
		// every other name of the table is, and empty when nothing names one.
		if boot := resolveWith(t, map[string]string{"DISPATCH_NEW_ISSUE_LABEL": " from-the-bar "}); boot.NewIssueLabel != "from-the-bar" {
			t.Errorf("NewIssueLabel = %q", boot.NewIssueLabel)
		}
		if boot := resolveWith(t, map[string]string{}); boot.NewIssueLabel != "" {
			t.Errorf("unset: NewIssueLabel = %q, want the issue to carry no label", boot.NewIssueLabel)
		}
	},
	"DISPATCH_NEW_ISSUE_SESSION": func(t *testing.T) {
		// The session that issue is routed to, and that its first message goes to; unset, the
		// issue is still made and no conversation is started on it.
		if boot := resolveWith(t, map[string]string{"DISPATCH_NEW_ISSUE_SESSION": " 0199e2a0-1111-7000-8000-000000000001 "}); boot.NewIssueSession != "0199e2a0-1111-7000-8000-000000000001" {
			t.Errorf("NewIssueSession = %q", boot.NewIssueSession)
		}
		if boot := resolveWith(t, map[string]string{}); boot.NewIssueSession != "" {
			t.Errorf("unset: NewIssueSession = %q, want no conversation started", boot.NewIssueSession)
		}
	},
	"DISPATCH_SPEC_ROOTS": func(t *testing.T) {
		// The issue keys of the roots of The Spec, trimmed, and empty when nothing names one.
		if boot := resolveWith(t, map[string]string{"DISPATCH_SPEC_ROOTS": " ACME-1 "}); boot.SpecRoots != "ACME-1" {
			t.Errorf("SpecRoots = %q", boot.SpecRoots)
		}
		if boot := resolveWith(t, map[string]string{}); boot.SpecRoots != "" {
			t.Errorf("unset: SpecRoots = %q, want no root named", boot.SpecRoots)
		}
		// Its readers: main builds the form of The Spec from it (api.NewSpecForm) before the boot's
		// restoration, and each backfill command builds one for the service it writes through
		// (gatedDocumentService), so a value that is no issue key refuses each of them.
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
		// The projects the parent status rule holds in, their keys separated by commas, each
		// trimmed and a key named twice once; unset or blank, no project.
		if boot := resolveWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE_PROJECTS": " ACME , BETA,ACME "}); !slices.Equal(boot.ParentStatusRuleProjects, []string{"ACME", "BETA"}) {
			t.Errorf("ParentStatusRuleProjects = %q, want [ACME BETA]", boot.ParentStatusRuleProjects)
		}
		for _, overrides := range []map[string]string{{}, {"DISPATCH_PARENT_STATUS_RULE_PROJECTS": " "}} {
			if boot := resolveWith(t, overrides); boot.ParentStatusRuleProjects != nil {
				t.Errorf("%v: ParentStatusRuleProjects = %q, want no project", overrides, boot.ParentStatusRuleProjects)
			}
		}
		// A value that is not a list of project keys refuses startup, naming the setting.
		for _, value := range []string{"acme", "ACME,,BETA", "ACME BETA"} {
			refusedWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE_PROJECTS": value}, "DISPATCH_PARENT_STATUS_RULE_PROJECTS")
		}
		// The setting it replaced, DISPATCH_PARENT_STATUS_RULE, is read no more: a deployment that
		// still sets it is refused at startup, naming this one.
		refusedWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE": "on"}, "DISPATCH_PARENT_STATUS_RULE_PROJECTS")
		// Its reader: main makes the rule from it (api.NewParentStatusRule), which builds the
		// server and runs the repair (TestTheServerAnswersOnlyAfterTheParentStatusRepair boots
		// the binary with it). No project is the rule off, read from no database; a project that
		// no row has refuses, named; a project that a row has is the rule on.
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

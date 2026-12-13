package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_ADMINS": func(t *testing.T) {
		for _, value := range []string{"Admin@example.com", "admin", "admin@example.com,", "admin@example.com,,other@example.com"} {
			refusedWith(t, map[string]string{"DISPATCH_ADMINS": value}, "DISPATCH_ADMINS must be a comma-separated list of lowercase emails")
		}
		database := storetest.Open(t)
		for _, row := range []struct {
			value, login, admin string
		}{
			{" admin@example.com, other@example.com ", "admin@example.com", "true"},
			{" admin@example.com, other@example.com ", "other@example.com", "true"},
			{" admin@example.com, other@example.com ", "stranger@example.com", "false"},
			{"", "admin@example.com", "false"},
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_ADMINS": row.value})
			handler := routerFor(t, boot, routes.AppContextOptions{Store: database})
			response := httptest.NewRecorder()
			request := signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil), row.login)
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"admin":`+row.admin) {
				t.Errorf("DISPATCH_ADMINS=%q, whoami as %s: %d %s, want admin %s", row.value, row.login, response.Code, response.Body, row.admin)
			}
		}
	},
	"DISPATCH_ACCESS_ACCOUNTS": func(t *testing.T) {
		want := []string{"system:serviceaccount:example:broker", "system:serviceaccount:example:listener"}
		issuer := oidctest.New(t)
		signing := issuer.PublishKey(t, "service-token-key")
		database := storetest.Open(t)
		for _, configured := range []bool{true, false} {
			values := map[string]string{
				"DISPATCH_OIDC_ISSUER": issuer.URL(), "DISPATCH_OIDC_AUDIENCE": "dispatch",
			}
			status := http.StatusForbidden
			if configured {
				values["DISPATCH_ACCESS_ACCOUNTS"] = " " + strings.Join(want, ", ") + " "
				status = http.StatusOK
			}
			boot := resolveWith(t, values)
			handler := routerFor(t, boot, routes.AppContextOptions{Store: database, OIDC: serviceTokenVerifier(boot)})
			for _, subject := range want {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/access/person?person=someone@example.com", nil)
				req.Header.Set("Authorization", "Bearer "+issuer.Mint(t, signing, issuer.Claims(subject, "dispatch")))
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, req)
				if response.Code != status {
					t.Errorf("configured=%t, %s: status=%d body=%s, want %d", configured, subject, response.Code, response.Body, status)
				}
			}
		}
	},
	"DISPATCH_CLOSING_CONFIRMERS": func(t *testing.T) {
		const subject = "system:serviceaccount:settings-test:session-watch"
		for _, value := range []string{"daemon=" + subject, "broker=" + subject, "writer=", "Bad_Name=" + subject, "writer=" + subject + ",writer=" + subject} {
			refusedWith(t, map[string]string{"DISPATCH_CLOSING_CONFIRMERS": value}, "DISPATCH_CLOSING_CONFIRMERS")
		}
		issuer := oidctest.New(t)
		signing := issuer.PublishKey(t, "settings-confirmers")
		database := storetest.Open(t)
		since := time.Now().UTC().Truncate(time.Microsecond)
		if _, err := database.Pool.Exec(t.Context(), `insert into projects(key,name,default_assignee,visibility,closing_since)
			values('CNFR','Settings confirmer','alice','private',$1)`, since); err != nil {
			t.Fatal(err)
		}
		for _, configured := range []bool{true, false} {
			values := map[string]string{"DISPATCH_OIDC_ISSUER": issuer.URL(), "DISPATCH_OIDC_AUDIENCE": "dispatch"}
			if configured {
				values["DISPATCH_CLOSING_CONFIRMERS"] = " session-watch = " + subject + " "
			}
			boot := resolveWith(t, values)
			if configured && (len(boot.ClosingConfirmers) != 1 || boot.ClosingConfirmers["session-watch"] != subject) {
				t.Fatalf("the boot parsed confirmers %v", boot.ClosingConfirmers)
			}
			if !configured && len(boot.ClosingConfirmers) != 0 {
				t.Fatalf("unset confirmers = %v", boot.ClosingConfirmers)
			}
			handler := routerFor(t, boot, routes.AppContextOptions{Store: database, OIDC: serviceTokenVerifier(boot)})
			for _, test := range []struct {
				method, path, body string
				status             int
				code               string
			}{
				{http.MethodGet, "/api/v2/projects/CNFR/privacy", "", http.StatusNotFound, "PROJECT_NOT_FOUND"},
				{http.MethodPut, "/api/v1/projects/CNFR/privacy/confirmations/session-watch", `{"closing_since":"` + since.Format(time.RFC3339Nano) + `"}`, http.StatusForbidden, "CLOSING_CONFIRMER_REQUIRED"},
			} {
				if configured {
					test.status, test.code = http.StatusOK, ""
				}
				req := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+issuer.Mint(t, signing, issuer.Claims(subject, "dispatch")))
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, req)
				var refusal struct {
					Code string `json:"code"`
				}
				_ = json.Unmarshal(response.Body.Bytes(), &refusal)
				if response.Code != test.status || (test.code != "" && refusal.Code != test.code) {
					t.Errorf("configured=%t, %s %s = %d %s, want %d %s", configured, test.method, test.path, response.Code, response.Body.String(), test.status, test.code)
				}
			}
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
		// Its reader, the boot's owner check (store.EnsureProjectOwners), is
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
	"DISPATCH_PARENT_STATUS_RULE": func(t *testing.T) {
		// Its reader: R25's fix at boot (api.RunParentStatusFixAtBoot), whose answer is the rule
		// main builds the server with (TestTheServerAnswersOnlyAfterTheParentStatusFix boots the
		// binary with it). Unset or off, the fix answers the rule off and reads nothing, so it is
		// given no database.
		for _, overrides := range []map[string]string{{}, {"DISPATCH_PARENT_STATUS_RULE": "off"}} {
			boot := resolveWith(t, overrides)
			if boot.ParentStatusRule {
				t.Errorf("%v: ParentStatusRule true, want the rule off", overrides)
			}
			if rule, err := api.RunParentStatusFixAtBoot(t.Context(), api.Deps{}, nil, boot.ParentStatusRule); err != nil || rule.On() {
				t.Errorf("%v: the boot's fix answered the rule on=%t and %v, want the rule off and no error", overrides, rule.On(), err)
			}
		}
		// On, the fix runs over the database, which holds no issue, and answers the rule on once
		// its record is there.
		boot := resolveWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE": "on"})
		if !boot.ParentStatusRule {
			t.Error("DISPATCH_PARENT_STATUS_RULE=on: ParentStatusRule false, want the rule on")
		}
		database := storetest.Open(t)
		rule, err := api.RunParentStatusFixAtBoot(t.Context(), api.Deps{Store: database}, storetest.Leases(t, database.Pool), boot.ParentStatusRule)
		if err != nil || !rule.On() {
			t.Errorf("DISPATCH_PARENT_STATUS_RULE=on: the boot's fix answered the rule on=%t and %v, want the rule on and no error", rule.On(), err)
		}
		var recorded bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from parent_status_fix)`).Scan(&recorded); err != nil || !recorded {
			t.Errorf("DISPATCH_PARENT_STATUS_RULE=on: the record of the fix is there=%t (%v), want it written", recorded, err)
		}
		refusedWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE": "yes"}, `DISPATCH_PARENT_STATUS_RULE="yes"`)
	},
})

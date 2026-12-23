package main

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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

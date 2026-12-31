package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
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
		if rule, err := issues.NewParentStatusRule(t.Context(), nil, resolveWith(t, nil).ParentStatusRuleProjects); err != nil || rule.On() {
			t.Errorf("unset: the rule is on=%t (%v), want the rule off and no error", rule.On(), err)
		}
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice')`); err != nil {
			t.Fatalf("seed the project ACME: %v", err)
		}
		listed := resolveWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE_PROJECTS": "ACME,BETA"}).ParentStatusRuleProjects
		if _, err := issues.NewParentStatusRule(t.Context(), database.Pool, listed); err == nil || !strings.Contains(err.Error(), "BETA") {
			t.Errorf("DISPATCH_PARENT_STATUS_RULE_PROJECTS=ACME,BETA with no BETA: the rule answered %v, want a refusal naming BETA", err)
		}
		listed = resolveWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE_PROJECTS": "ACME"}).ParentStatusRuleProjects
		if rule, err := issues.NewParentStatusRule(t.Context(), database.Pool, listed); err != nil || !rule.On() {
			t.Errorf("DISPATCH_PARENT_STATUS_RULE_PROJECTS=ACME: the rule is on=%t (%v), want the rule on and no error", rule.On(), err)
		}
	},
})

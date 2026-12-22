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
	"DISPATCH_CREATE_TASK_PULL_REQUEST": func(t *testing.T) {
		const setting = "DISPATCH_CREATE_TASK_PULL_REQUEST"
		for _, overrides := range []map[string]string{{}, {setting: "off"}} {
			if boot := resolveWith(t, overrides); boot.CreateTaskPullRequest {
				t.Errorf("%v enables creation of a task's pull request", overrides)
			}
		}
		if boot := resolveWith(t, map[string]string{setting: "on"}); !boot.CreateTaskPullRequest {
			t.Error("on does not enable creation of a task's pull request")
		}
		refusedWith(t, map[string]string{setting: "true"}, setting)
	},
	"DISPATCH_CREATE_TASK_QUALIFIED_NEEDS": func(t *testing.T) {
		const setting = "DISPATCH_CREATE_TASK_QUALIFIED_NEEDS"
		for _, overrides := range []map[string]string{{}, {setting: "off"}, {"DISPATCH_CREATE_TASK_PULL_REQUEST": "on"}} {
			if boot := resolveWith(t, overrides); boot.CreateTaskQualifiedNeeds {
				t.Errorf("%v enables creation of qualified needs", overrides)
			}
		}
		if boot := resolveWith(t, map[string]string{setting: "on"}); !boot.CreateTaskQualifiedNeeds || boot.CreateTaskPullRequest {
			t.Error("on must enable qualified needs without enabling pull_request")
		}
		refusedWith(t, map[string]string{setting: "true"}, setting)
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

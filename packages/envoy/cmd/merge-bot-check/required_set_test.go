package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cmd/merge-bot-check/internal/evidence"
)

type requiredSetRecord struct {
	requiredSetIdentity
	Ruleset                 ruleset           `json:"ruleset"`
	Before                  json.RawMessage   `json:"before"`
	MainRules               *[]branchRule     `json:"main_rules"`
	MainProtection          *branchProtection `json:"main_protection"`
	MainProtectionReadError string            `json:"main_protection_read_error,omitempty"`
}

const githubActionsAppID int64 = 15368

func legionRequiredSetFlags() []string {
	return []string{"--ruleset-id", "12331919", "--branch", "main", "--ci-app-id", "15368", "--merge-bot-app-id", "5341240", "--window-app-id", "5341240"}
}

func runRequiredSet(t *testing.T, r requiredSetRecord, raw func(map[string]any)) (int, string) {
	t.Helper()
	r.Target = &requiredSetTarget{RulesetID: 12331919, Branch: "main", CIAppID: githubActionsAppID, CICheck: "ci", MergeBotAppID: legionAppID,
		WindowAppID: legionAppID, WindowCheck: "merge-window"}
	return replayRequiredSet(t, r, raw)
}

func replayRequiredSet(t *testing.T, r requiredSetRecord, raw func(map[string]any), flags ...string) (int, string) {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if raw != nil {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		raw(m)
		if b, err = json.Marshal(m); err != nil {
			t.Fatal(err)
		}
	}
	return replayRequiredSetJSON(t, b, flags...)
}

func replayRequiredSetJSON(t *testing.T, b []byte, flags ...string) (int, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	args := append([]string{"required-set", "--from-file", path}, flags...)
	code := run(t.Context(), args, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func editChecks(edit func([]requiredCheck) []requiredCheck) func(*requiredSetRecord) {
	return func(r *requiredSetRecord) {
		for i, rule := range r.Ruleset.Rules {
			if rule.Type == "required_status_checks" {
				r.Ruleset.Rules[i].Parameters.RequiredChecks = edit(rule.Parameters.RequiredChecks)
			}
		}
		for i, rule := range *r.MainRules {
			if rule.Type == "required_status_checks" {
				(*r.MainRules)[i].Parameters.RequiredChecks = edit(rule.Parameters.RequiredChecks)
			}
		}
	}
}

func withoutCheck(name string) func(*requiredSetRecord) {
	return editChecks(func(checks []requiredCheck) []requiredCheck {
		return slices.DeleteFunc(checks, func(check requiredCheck) bool { return check.Context == name })
	})
}

func checkFrom(name string, app *int64) func(*requiredSetRecord) {
	return editChecks(func(checks []requiredCheck) []requiredCheck {
		for i := range checks {
			if checks[i].Context == name {
				checks[i].IntegrationID = app
			}
		}
		return checks
	})
}

func withCheck(name string, app int64) func(*requiredSetRecord) {
	return editChecks(func(checks []requiredCheck) []requiredCheck {
		return append(checks, requiredCheck{Context: name, IntegrationID: &app})
	})
}

func withBypass(actors ...bypassActor) func(*requiredSetRecord) {
	return func(r *requiredSetRecord) { r.Ruleset.BypassActors = actors }
}

func withProtection(raw string) func(*requiredSetRecord) {
	return func(r *requiredSetRecord) {
		r.MainProtection = &branchProtection{}
		if err := json.Unmarshal([]byte(raw), r.MainProtection); err != nil {
			panic(err)
		}
	}
}

func rulesetRule(r *requiredSetRecord, kind string) int {
	for i, rule := range r.Ruleset.Rules {
		if rule.Type == kind {
			return i
		}
	}
	panic("the base record has no " + kind + " rule")
}

func mainRule(r *requiredSetRecord, kind string) int {
	for i, rule := range *r.MainRules {
		if rule.Type == kind {
			return i
		}
	}
	panic("the base record has no " + kind + " rule on main")
}

func withoutRule(kind string) func(*requiredSetRecord) {
	return func(r *requiredSetRecord) {
		i := rulesetRule(r, kind)
		r.Ruleset.Rules = slices.Delete(r.Ruleset.Rules, i, i+1)
	}
}

func appendJSON[E any](list []E, raw string) []E {
	var element E
	if err := json.Unmarshal([]byte(raw), &element); err != nil {
		panic(err)
	}
	return append(list, element)
}

func withoutRulesetKey(key string) func(map[string]any) {
	return func(m map[string]any) { delete(m["ruleset"].(map[string]any), key) }
}

func withoutParameter(kind, key string) func(map[string]any) {
	return func(m map[string]any) {
		for _, rule := range m["ruleset"].(map[string]any)["rules"].([]any) {
			if rule := rule.(map[string]any); rule["type"] == kind {
				delete(rule["parameters"].(map[string]any), key)
			}
		}
	}
}

func TestRequiredSetFromFile(t *testing.T) {
	t.Parallel()
	const cutoverSet = "ci from App 15368, merge-bot from App 5341240, merge-window from App 5341240"
	for _, tc := range []struct {
		name, base string
		edit       func(*requiredSetRecord)
		code       int
		fault      string
	}{
		{"cutover", "cutover", nil, 0, "ci: ci from App 15368"},
		{"profile-cutover", "profile-cutover", nil, 0, ""},
		{"profile-cutover-rollback", "profile-cutover-rollback", nil, 0, ""},
		{"ruleset-other-id", "cutover", func(r *requiredSetRecord) { r.Ruleset.ID, (*r.MainRules)[0].RulesetID = 25817641, 25817641 }, 3, "ruleset.id: the record holds ruleset 25817641, not 12331919"},
		{"ruleset-disabled", "cutover", func(r *requiredSetRecord) { r.Ruleset.Enforcement = "disabled" }, 1, "enforcement is disabled"},
		{"ruleset-evaluate", "cutover", func(r *requiredSetRecord) { r.Ruleset.Enforcement = "evaluate" }, 1, "enforcement is evaluate"},
		{"ruleset-no-enforcement", "cutover", func(r *requiredSetRecord) { r.Ruleset.Enforcement = "" }, 3, "records no enforcement"},
		{"ruleset-empty", "cutover", func(r *requiredSetRecord) { r.Ruleset.Rules, r.MainRules = nil, &[]branchRule{} }, 3, "ruleset.rules"},
		{"ruleset-no-required-checks", "cutover", withoutRule("required_status_checks"), 3, "enumerated no required checks"},
		{"bypass-null", "cutover", func(r *requiredSetRecord) { r.Ruleset.BypassActors = nil }, 3, "ruleset.bypass_actors"},
		{"bypass-empty", "cutover", func(r *requiredSetRecord) { r.Ruleset.BypassActors = []bypassActor{} }, 1, "ruleset has 0 bypass actors, not exactly one"},
		{"bypass-admin-pull-request", "cutover", withBypass(bypassActor{new(int64(5)), "RepositoryRole", "pull_request"}), 1, `ruleset bypass actor RepositoryRole 5 in mode "pull_request" is not RepositoryRole 5 in mode "always"`},
		{"bypass-admin-always", "cutover", withBypass(bypassActor{new(int64(5)), "RepositoryRole", "always"}), 0, ""},
		{"bypass-admin-twice", "cutover", withBypass(bypassActor{new(int64(5)), "RepositoryRole", "always"}, bypassActor{new(int64(5)), "RepositoryRole", "always"}), 1, "ruleset has 2 bypass actors, not exactly one"},
		{"bypass-admin-exempt", "cutover", withBypass(bypassActor{new(int64(5)), "RepositoryRole", "exempt"}), 1, `ruleset bypass actor RepositoryRole 5 in mode "exempt" is not`},
		{"bypass-admin-no-id", "cutover", withBypass(bypassActor{nil, "RepositoryRole", "always"}), 1, `ruleset bypass actor RepositoryRole with no id in mode "always" is not RepositoryRole 5 in mode "always"`},
		{"bypass-role-2", "cutover", withBypass(bypassActor{new(int64(2)), "RepositoryRole", "pull_request"}), 1, `ruleset bypass actor RepositoryRole 2 in mode "pull_request" is not`},
		{"bypass-role-2-always", "cutover", withBypass(bypassActor{new(int64(2)), "RepositoryRole", "always"}), 1, `ruleset bypass actor RepositoryRole 2 in mode "always" is not`},
		{"bypass-integration", "cutover", withBypass(bypassActor{new(legionAppID), "Integration", "always"}), 1, `ruleset bypass actor Integration 5341240 in mode "always" is not`},
		{"bypass-team", "cutover", withBypass(bypassActor{new(int64(5)), "Team", "pull_request"}), 1, `ruleset bypass actor Team 5 in mode "pull_request" is not`},
		{"bypass-team-always", "cutover", withBypass(bypassActor{new(int64(5)), "Team", "always"}), 1, `ruleset bypass actor Team 5 in mode "always" is not`},
		{"bypass-deploy-key", "cutover", withBypass(bypassActor{nil, "DeployKey", "always"}), 1, `ruleset bypass actor DeployKey with no id in mode "always" is not`},
		{"bypass-user", "cutover", withBypass(bypassActor{new(int64(5)), "User", "pull_request"}), 1, `ruleset bypass actor User 5 in mode "pull_request" is not`},
		{"bypass-org-admin", "cutover", withBypass(bypassActor{new(int64(1)), "OrganizationAdmin", "pull_request"}), 1, `ruleset bypass actor OrganizationAdmin 1 in mode "pull_request" is not`},
		{"bypass-mixed", "cutover", withBypass(bypassActor{new(int64(5)), "RepositoryRole", "always"}, bypassActor{new(legionAppID), "Integration", "always"}), 1, `ruleset bypass actor Integration 5341240 in mode "always" is not`},
		{"main-unread", "cutover", func(r *requiredSetRecord) { r.MainRules = nil }, 3, "holds no rules for main"},
		{"main-no-rules", "cutover", func(r *requiredSetRecord) { r.MainRules = &[]branchRule{} }, 3, "main_rules: no rules were read for main"},
		{"main-other-ruleset", "cutover", func(r *requiredSetRecord) {
			*r.MainRules = appendJSON(*r.MainRules, `{"type":"required_status_checks","ruleset_id":99,"ruleset_source_type":"Repository","ruleset_source":"acme/widgets","parameters":{"required_status_checks":[{"context":"ci-ok","integration_id":15368}]}}`)
		}, 1, "main has a required_status_checks rule from ruleset 99"},
		{"main-not-12331919", "cutover", func(r *requiredSetRecord) { (*r.MainRules)[0].RulesetID = 99 }, 1, "main has a deletion rule from ruleset 99"},
		{"main-extra-check", "cutover", func(r *requiredSetRecord) {
			checks := &(*r.MainRules)[mainRule(r, "required_status_checks")].Parameters.RequiredChecks
			*checks = append(*checks, requiredCheck{Context: "unexpected-check", IntegrationID: new(githubActionsAppID)})
		}, 1, "main's required_status_checks rule from ruleset 12331919 differs"},
		{"main-merge-queue-other-ruleset", "cutover", func(r *requiredSetRecord) {
			*r.MainRules = append(*r.MainRules, branchRule{Type: "merge_queue", RulesetID: 99, SourceType: "Repository", Source: r.Repo})
		}, 1, "main has a merge_queue rule from ruleset 99"},
		{"main-workflows-rule", "cutover", func(r *requiredSetRecord) {
			*r.MainRules = append(*r.MainRules, branchRule{Type: "workflows", RulesetID: 77, SourceType: "Repository", Source: r.Repo})
		}, 1, "main has a workflows rule from ruleset 77"},
		{"protection-required-checks", "cutover", withProtection(`{"http_status":200,"required_status_checks":{"contexts":["ci-ok"],"checks":[{"context":"ci-ok","app_id":15368}]}}`), 1, "main's classic branch protection requires status checks ci-ok"},
		{"protection-unreadable", "cutover", withProtection(`{"http_status":403,"message":"Resource not accessible by integration"}`), 3, "main's classic branch protection is unreadable: HTTP 403"},
		{"protection-not-found", "cutover", withProtection(`{"http_status":404,"message":"Not Found"}`), 3, "main's classic branch protection is unreadable: HTTP 404"},
		{"protection-unrecorded", "cutover", func(r *requiredSetRecord) { r.MainProtection = nil }, 3, "the record holds no classic branch protection for main"},
		{"protection-disabled", "cutover", withProtection(`{"http_status":200,"enabled":false,"required_status_checks":{"contexts":["ci-ok"],"checks":[{"context":"ci-ok","app_id":15368}]}}`), 0, "classic branch protection: HTTP 200 with enabled=false"},
		{"protection-no-required-checks", "cutover", withProtection(`{"http_status":200,"enabled":true}`), 0, "classic branch protection: HTTP 200 with no required_status_checks object"},
		{"lacks-ci", "cutover", withoutCheck("ci"), 1, "ruleset lacks required check ci"},
		{"ci-other-app", "cutover", checkFrom("ci", new(legionAppID)), 1, "ruleset accepts ci from App 5341240, not App 15368"},
		{"ci-any-app", "cutover", checkFrom("ci", nil), 1, "ruleset accepts ci from any App, not only App 15368"},
		{"private-names-is-extra", "cutover", withCheck("private-names", githubActionsAppID), 1, "private-names from App 15368; from the --before record's ci from App 15368, the profile cutover allows exactly " + cutoverSet},
		{"ruleset-merge-queue", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules = appendJSON(r.Ruleset.Rules, `{"type":"merge_queue","parameters":{"max_entries_to_build":5,"max_entries_to_merge":10,"grouping_strategy":"HEADGREEN","merge_method":"SQUASH","min_entries_to_merge":1,"min_entries_to_merge_wait_minutes":0,"check_response_timeout_minutes":180}}`)
			*r.MainRules = append(*r.MainRules, branchRule{Type: "merge_queue", RulesetID: cutoverRulesetID, SourceType: "Repository", Source: r.Repo})
		}, 1, "ruleset 12331919 has a merge_queue rule"},
		{"ruleset-strict", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "required_status_checks")].Parameters.StrictPolicy = new(true)
		}, 1, "ruleset 12331919's required_status_checks rule differs between ruleset.rules[4].parameters.strict_required_status_checks_policy and before.rules[4].parameters.strict_required_status_checks_policy"},
		{"ruleset-strict-null", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "required_status_checks")].Parameters.StrictPolicy = nil
		}, 3, "parameters.strict_required_status_checks_policy"},
		{"ruleset-no-linear-history", "cutover", withoutRule("required_linear_history"), 1, "ruleset 12331919 has no required_linear_history rule"},
		{"ruleset-merge-commit", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "pull_request")].Parameters.AllowedMergeMethods = []string{"merge", "squash"}
		}, 1, "ruleset 12331919 allows merge method merge, not squash alone"},
		{"ruleset-no-pull-request", "cutover", withoutRule("pull_request"), 1, "ruleset 12331919 has no pull_request rule"},
		{"ruleset-merge-methods-null", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "pull_request")].Parameters.AllowedMergeMethods = nil
		}, 3, "allowed_merge_methods"},
		{"ruleset-approving-review-null", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "pull_request")].Parameters.RequiredApprovingReviewCount = nil
		}, 3, "parameters.required_approving_review_count"},
		{"ruleset-two-approving-reviews", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "pull_request")].Parameters.RequiredApprovingReviewCount = new(2)
		}, 1, "ruleset 12331919's pull_request rule differs between ruleset.rules[3].parameters.required_approving_review_count and before.rules[3].parameters.required_approving_review_count"},
		{"cutover-extra-other", "cutover", withCheck("unexpected-check", legionAppID), 1, "unexpected-check from App 5341240"},
		{"cutover-legion-verdict", "cutover", withCheck("legion-verdict", legionAppID), 1, "legion-verdict from App 5341240"},
		{"old-pr-title-required", "cutover", withCheck("pr-title", githubActionsAppID), 1, "pr-title from App 15368"},
		{"merge-bot-other-app", "profile-cutover", checkFrom("merge-bot", new(githubActionsAppID)), 1, "ruleset accepts merge-bot from App 15368, not App 5341240"},
		{"dispatch-verification-added-by-the-write", "cutover", withCheck("Dispatch verification", githubActionsAppID), 1, "Dispatch verification from App 15368"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[requiredSetRecord](t, "required-set", tc.base)
			if tc.edit != nil {
				tc.edit(&r)
			}
			code, text := runRequiredSet(t, r, nil)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
		})
	}
}

// c-required-set of Verification v155 states linear history, squash alone, the approving review
// and the human admin's bypass. Every other setting need only equal the --before record: a value
// that the ruleset, the --before record and the branch all hold passes, whatever it is.
func TestRequiredSetJudgesOnlyWhatV155States(t *testing.T) {
	t.Parallel()
	everywhere := func(kind, key string, value any) func(map[string]any) {
		return func(m map[string]any) {
			setParameter("ruleset", kind, key, value)(m)
			setParameter("before", kind, key, value)(m)
			setMainParameter(kind, key, value)(m)
		}
	}
	withoutEverywhere := func(kind string) func(map[string]any) {
		return func(m map[string]any) {
			without := func(rules []any) []any {
				return slices.DeleteFunc(rules, func(rule any) bool { return rule.(map[string]any)["type"] == kind })
			}
			for _, snapshot := range []string{"ruleset", "before"} {
				s := m[snapshot].(map[string]any)
				s["rules"] = without(s["rules"].([]any))
			}
			m["main_rules"] = without(m["main_rules"].([]any))
		}
	}
	mergeQueueEverywhere := func(m map[string]any) {
		parameters := map[string]any{
			"max_entries_to_build": 5, "max_entries_to_merge": 10, "grouping_strategy": "HEADGREEN", "merge_method": "SQUASH",
			"min_entries_to_merge": 1, "min_entries_to_merge_wait_minutes": 0, "check_response_timeout_minutes": 180,
		}
		for _, snapshot := range []string{"ruleset", "before"} {
			s := m[snapshot].(map[string]any)
			s["rules"] = append(s["rules"].([]any), map[string]any{"type": "merge_queue", "parameters": parameters})
		}
		m["main_rules"] = append(m["main_rules"].([]any), map[string]any{
			"type": "merge_queue", "ruleset_id": 12331919, "ruleset_source_type": "Repository", "ruleset_source": m["repo"], "parameters": parameters,
		})
	}
	bypassEverywhere := func(actors ...any) func(map[string]any) {
		return func(m map[string]any) {
			for _, snapshot := range []string{"ruleset", "before"} {
				m[snapshot].(map[string]any)["bypass_actors"] = append([]any{}, actors...)
			}
		}
	}
	admin := map[string]any{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}
	team := map[string]any{"actor_id": 7, "actor_type": "Team", "bypass_mode": "always"}
	for _, tc := range []struct {
		name  string
		raw   func(map[string]any)
		code  int
		fault string
	}{
		{"code-owner review off", everywhere("pull_request", "require_code_owner_review", false), 0, ""},
		{"last-push approval on", everywhere("pull_request", "require_last_push_approval", true), 0, ""},
		{"strict policy on", everywhere("required_status_checks", "strict_required_status_checks_policy", true), 0, ""},
		{"two approving reviews", everywhere("pull_request", "required_approving_review_count", 2), 0, ""},
		{"no deletion rule", withoutEverywhere("deletion"), 0, ""},
		{"no non_fast_forward rule", withoutEverywhere("non_fast_forward"), 0, ""},
		{"no linear history", withoutEverywhere("required_linear_history"), 1, "ruleset 12331919 has no required_linear_history rule"},
		{"no approving review", everywhere("pull_request", "required_approving_review_count", 0), 1, "ruleset 12331919's pull_request rule requires 0 approving reviews"},
		{"no pull_request rule", withoutEverywhere("pull_request"), 1, "ruleset 12331919 has no pull_request rule"},
		{"merge commits beside squash", everywhere("pull_request", "allowed_merge_methods", []any{"squash", "merge"}), 1, "ruleset 12331919 allows merge method merge, not squash alone"},
		{"rebase alone", everywhere("pull_request", "allowed_merge_methods", []any{"rebase"}), 1, "ruleset 12331919 allows merge method rebase, not squash alone"},
		{"a merge queue", mergeQueueEverywhere, 1, "ruleset 12331919 has a merge_queue rule"},
		{"an empty bypass list", bypassEverywhere(), 1, "ruleset has 0 bypass actors, not exactly one"},
		{"a team beside the admin", bypassEverywhere(admin, team), 1, `ruleset bypass actor Team 7 in mode "always" is not RepositoryRole 5 in mode "always"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, text := runRequiredSet(t, readFixture[requiredSetRecord](t, "required-set", "profile-cutover"), tc.raw)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
		})
	}
}

func TestRequiredSetReadsAnAbsentKeyAsUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		raw   func(map[string]any)
		fault string
	}{
		{"bypass-missing", withoutRulesetKey("bypass_actors"), "ruleset.bypass_actors"},
		{"ruleset-strict-unrecorded", withoutParameter("required_status_checks", "strict_required_status_checks_policy"), "parameters.strict_required_status_checks_policy"},
		{"ruleset-merge-methods-unrecorded", withoutParameter("pull_request", "allowed_merge_methods"), "parameters.allowed_merge_methods"},
		{"ruleset-approving-review-unrecorded", withoutParameter("pull_request", "required_approving_review_count"), "parameters.required_approving_review_count"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, text := runRequiredSet(t, readFixture[requiredSetRecord](t, "required-set", "cutover"), tc.raw)
			checkResult(t, fixtureCase{tc.name, 3, tc.fault}, code, text)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestRequiredSetLiveRead(t *testing.T) {
	t.Parallel()
	const notProtected = `{"message":"Branch not protected","status":"404"}`
	for _, tc := range []struct {
		name             string
		protectionStatus int
		protection       string
		unreadResponse   bool
		ambiguous        string
		code             int
		want             string
	}{
		{name: "main not protected", protectionStatus: http.StatusNotFound, protection: notProtected, code: 0, want: `classic branch protection: HTTP 404 "Branch not protected"`},
		{name: "404 contradicts its status checks", protectionStatus: http.StatusNotFound, protection: `{"message":"Branch not protected","required_status_checks":{"contexts":["ci-ok"],"checks":[]}}`, code: 3, want: `HTTP 404 "Branch not protected" conflicts with main_protection.required_status_checks`},
		{name: "protection the token cannot read", protectionStatus: http.StatusForbidden, protection: `{"message":"Resource not accessible by integration","status":"403"}`, code: 3, want: "main's classic branch protection is unreadable: HTTP 403"},
		{name: "protection hidden as not found", protectionStatus: http.StatusNotFound, protection: `{"message":"Not Found","status":"404"}`, code: 3, want: "main's classic branch protection is unreadable: HTTP 404"},
		{name: "protection that requires a check", protectionStatus: http.StatusOK, protection: `{"required_status_checks":{"contexts":["ci-ok"],"checks":[{"context":"ci-ok","app_id":15368}]}}`, code: 1, want: "main's classic branch protection requires status checks ci-ok"},
		{name: "200 without a status check object", protectionStatus: http.StatusOK, protection: `{"required_status_checks":null}`, code: 0, want: "HTTP 200 with no required_status_checks object"},
		{name: "error object returned as 200", protectionStatus: http.StatusOK, protection: `{"message":"Not Found"}`, unreadResponse: true, code: 3, want: "main_protection"},
		{name: "url-only 200", protectionStatus: http.StatusOK, protection: `{"url":"x"}`, unreadResponse: true, code: 3, want: "main_protection.required_status_checks"},
		{name: "null enabled 200", protectionStatus: http.StatusOK, protection: `{"enabled":null,"required_status_checks":null}`, unreadResponse: true, code: 3, want: "main_protection.enabled"},
		{name: "ambiguous before ID", ambiguous: "before", protectionStatus: http.StatusNotFound, protection: notProtected, unreadResponse: true, code: 3, want: "before.ID"},
		{name: "ambiguous applied source", ambiguous: "branch", protectionStatus: http.StatusNotFound, protection: notProtected, unreadResponse: true, code: 3, want: "main_rules[0].RULESET_SOURCE"},
		{name: "null 200 protection", protectionStatus: http.StatusOK, protection: `null`, unreadResponse: true, code: 3, want: "main_protection"},
		{name: "202 protection", protectionStatus: http.StatusAccepted, protection: `{"required_status_checks":null}`, unreadResponse: true, code: 3, want: "HTTP 202"},
		{name: "duplicate enabled 404 protection", protectionStatus: http.StatusNotFound, protection: `{"message":"Branch not protected","enabled":true,"enabled":false}`, unreadResponse: true, code: 3, want: "main_protection.enabled"},
		{name: "duplicate enabled 200 protection with a check", protectionStatus: http.StatusOK, protection: `{"enabled":true,"enabled":false,"required_status_checks":{"contexts":["ci-ok"],"checks":[]}}`, unreadResponse: true, code: 3, want: "main_protection.enabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture := readFixture[requiredSetRecord](t, "required-set", "cutover")
			if tc.ambiguous == "before" {
				fixture.Before = []byte(strings.Replace(string(fixture.Before), "{", `{"ID":999,`, 1))
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/widgets":
					_, _ = fmt.Fprint(w, `{"full_name":"acme/widgets","default_branch":"main"}`)
				case "/repos/acme/widgets/rulesets/12331919":
					_ = json.NewEncoder(w).Encode(fixture.Ruleset)
				case "/repos/acme/widgets/rules/branches/main":
					applied, err := json.Marshal(fixture.MainRules)
					if err != nil {
						t.Error(err)
						return
					}
					if tc.ambiguous == "branch" {
						applied = []byte(strings.Replace(string(applied), "{", `{"RULESET_SOURCE":"other/repo",`, 1))
					}
					_, _ = w.Write(applied)
				case "/repos/acme/widgets/branches/main/protection":
					w.WriteHeader(tc.protectionStatus)
					_, _ = fmt.Fprint(w, tc.protection)
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			record := filepath.Join(t.TempDir(), "record.json")
			var stdout, stderr bytes.Buffer
			before := filepath.Join(t.TempDir(), "before.json")
			if err := os.WriteFile(before, fixture.Before, 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"required-set", "--repo", "acme/widgets", "--github-api", server.URL, "--profile", fixture.Profile, "--before", before, "--record", record}
			code := run(t.Context(), append(args, legionRequiredSetFlags()...), &stdout, &stderr)
			t.Logf("live exit=%d\n%s%s", code, &stdout, &stderr)
			if code != tc.code || !strings.Contains(stdout.String()+stderr.String(), tc.want) {
				t.Errorf("exit=%d, want %d naming %q: stdout=%s stderr=%s", code, tc.code, tc.want, &stdout, &stderr)
			}
			if tc.unreadResponse {
				if tc.name == "url-only 200" || tc.name == "null enabled 200" {
					data, err := os.ReadFile(record)
					if err != nil {
						t.Fatal(err)
					}
					var saved struct {
						Protection map[string]any `json:"main_protection"`
					}
					if err := json.Unmarshal(data, &saved); err != nil {
						t.Fatal(err)
					}
					delete(saved.Protection, "http_status")
					got, err := json.Marshal(saved.Protection)
					if err != nil || string(got) != tc.protection {
						t.Errorf("recorded protection body = %s, want %s (%v)", got, tc.protection, err)
					}
				}
				stdout.Reset()
				stderr.Reset()
				replay := run(t.Context(), []string{"required-set", "--from-file", record}, &stdout, &stderr)
				t.Logf("replay exit=%d\n%s%s", replay, &stdout, &stderr)
				checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, replay, stdout.String()+stderr.String())
				return
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var recorded requiredSetRecord
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatal(err)
			}
			if recorded.MainRules == nil || len(*recorded.MainRules) != len(*fixture.MainRules) {
				t.Fatalf("record lost main's rules: %+v", recorded.MainRules)
			}
			for _, scope := range []*branchObservation{recorded.MainRulesScope, recorded.MainProtectionScope} {
				if scope == nil || scope.Repo != "acme/widgets" || scope.Branch != "main" {
					t.Fatalf("record lost the scope of a branch response: %+v", scope)
				}
			}
			var wantBefore, gotBefore bytes.Buffer
			if recorded.Profile != fixture.Profile || json.Compact(&wantBefore, fixture.Before) != nil || json.Compact(&gotBefore, recorded.Before) != nil || wantBefore.String() != gotBefore.String() {
				t.Fatalf("record lost its profile or --before record: %q %s", recorded.Profile, recorded.Before)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			var protection struct {
				HTTPStatus int `json:"http_status"`
			}
			if err := json.Unmarshal(fields["main_protection"], &protection); err != nil || protection.HTTPStatus != tc.protectionStatus {
				t.Fatalf("record lost main's classic branch protection: %s", fields["main_protection"])
			}
			stdout.Reset()
			stderr.Reset()
			if replay := run(t.Context(), []string{"required-set", "--from-file", record}, &stdout, &stderr); replay != tc.code {
				t.Fatalf("replay exit=%d, want %d: %s", replay, tc.code, &stderr)
			}
		})
	}
}

func TestRequiredSetHasNoLegionDefaults(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"required-set", "--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("help exit = %d: %s", code, &stderr)
	}
	for _, literal := range []string{"cybermonklabs/legion", "12331919", "5341240", "15368", "ci.yaml", " to main", " on main"} {
		if strings.Contains(stderr.String(), literal) {
			t.Errorf("required-set help names a deployment-specific value %q", literal)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("required-set queried GitHub without --repo: %s", r.URL)
		http.NotFound(w, r)
	}))
	defer server.Close()
	stdout.Reset()
	stderr.Reset()
	before := filepath.Join("testdata", "required-set", "cutover.json")
	code := run(t.Context(), []string{"required-set", "--github-api", server.URL, "--profile", "cutover", "--before", before}, &stdout, &stderr)
	checkResult(t, fixtureCase{"repository omitted", 2, "--repo"}, code, stdout.String()+stderr.String())
}

// --ci-check names ci, here an operator's "release assurance" from App 902: the record keeps the
// name it was read with, and the snapshots must require that check from the CI App.
func TestRequiredSetTakesCIFromTheCICheck(t *testing.T) {
	t.Parallel()
	rename := func(checks []requiredCheck, from, to string) []requiredCheck {
		for i := range checks {
			if checks[i].Context == from {
				checks[i].Context = to
			}
		}
		return checks
	}
	beforeCIFrom := func(app *int64) func(*requiredSetRecord) {
		return editBefore(func(before *ruleset) {
			for i := range before.Rules {
				for j := range before.Rules[i].Parameters.RequiredChecks {
					if check := &before.Rules[i].Parameters.RequiredChecks[j]; check.Context == "release assurance" {
						check.IntegrationID = app
					}
				}
			}
		})
	}
	for _, tc := range []struct {
		name  string
		edit  func(*requiredSetRecord)
		code  int
		fault string
	}{
		{"the record's ci", nil, 0, "ci: release assurance from App 902"},
		{"ci renamed by the write", editChecks(func(checks []requiredCheck) []requiredCheck {
			return rename(checks, "release assurance", "release gate")
		}), 1, "ruleset lacks required check release assurance"},
		{"a second check from the CI App stays", both(withCheck("lint", 902), withBeforeCheck("lint", 902)), 0, "ci: release assurance from App 902"},
		{"a second check from the CI App dropped by the write", withBeforeCheck("lint", 902), 1,
			"ruleset 7462 requires merge-bot from App 903, merge-window from App 903, release assurance from App 902; from the --before record's lint from App 902, release assurance from App 902, the profile cutover allows exactly lint from App 902, merge-bot from App 903, merge-window from App 903, release assurance from App 902"},
		{"a record that requires ci from another App", beforeCIFrom(new(int64(901))), 1, "the --before record accepts release assurance from App 901, not App 902"},
		{"a record whose ci takes any App", beforeCIFrom(nil), 1, "the --before record accepts release assurance from any App, not only App 902"},
		{"a ci the snapshots do not name", func(r *requiredSetRecord) { r.Target.CICheck = "ci" }, 1, "ruleset lacks required check ci"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture := operatorRequiredSetRecord(t)
			fixture.Target.CICheck = "release assurance"
			editChecks(func(checks []requiredCheck) []requiredCheck { return rename(checks, "ci", "release assurance") })(&fixture)
			editBefore(func(before *ruleset) {
				for i := range before.Rules {
					before.Rules[i].Parameters.RequiredChecks = rename(before.Rules[i].Parameters.RequiredChecks, "ci", "release assurance")
				}
			})(&fixture)
			if tc.edit != nil {
				tc.edit(&fixture)
			}
			code, text := replayRequiredSet(t, fixture, nil)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
		})
	}
}

func operatorRequiredSetRecord(t *testing.T) requiredSetRecord {
	t.Helper()
	const rulesetID, ciApp, mergeBotApp = 7462, int64(902), int64(903)
	fixture := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
	fixture.Repo = "acme/widgets"
	fixture.Target = &requiredSetTarget{RulesetID: rulesetID, Branch: "release/stable", CIAppID: ciApp, CICheck: "ci", MergeBotAppID: mergeBotApp,
		WindowAppID: mergeBotApp, WindowCheck: "merge-window"}
	fixture.Ruleset.ID = rulesetID
	fixture.Ruleset.Source = fixture.Repo
	for i := range *fixture.MainRules {
		(*fixture.MainRules)[i].RulesetID = rulesetID
		(*fixture.MainRules)[i].Source = fixture.Repo
	}
	checkFrom("ci", new(ciApp))(&fixture)
	checkFrom("merge-bot", new(mergeBotApp))(&fixture)
	checkFrom("merge-window", new(mergeBotApp))(&fixture)
	var before ruleset
	if err := json.Unmarshal(fixture.Before, &before); err != nil {
		t.Fatal(err)
	}
	before.ID = rulesetID
	before.Source = fixture.Repo
	for i := range before.Rules {
		for j := range before.Rules[i].Parameters.RequiredChecks {
			check := &before.Rules[i].Parameters.RequiredChecks[j]
			if check.Context == "ci" {
				check.IntegrationID = new(ciApp)
			}
		}
	}
	fixture.Before = rulesetJSON(before)
	fixture.MainRulesScope = &branchObservation{Repo: "acme/widgets", Branch: "release/stable"}
	fixture.MainProtectionScope = &branchObservation{Repo: "acme/widgets", Branch: "release/stable"}
	return fixture
}

func TestRequiredSetReplaysAnOperatorRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mergeBotApp int64
		want        fixtureCase
	}{
		{903, fixtureCase{"operator App", 0, "ruleset: 7462 on release/stable"}},
		{904, fixtureCase{"different App", 1, "merge-bot from App 903, not App 904"}},
	} {
		t.Run(tc.want.name, func(t *testing.T) {
			fixture := operatorRequiredSetRecord(t)
			fixture.Target.MergeBotAppID = tc.mergeBotApp
			code, text := replayRequiredSet(t, fixture, nil)
			checkResult(t, tc.want, code, text)
		})
	}
}

func TestRequiredSetNamesTheSelectedRuleset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		want fixtureCase
		edit func(*requiredSetRecord)
	}{
		{fixtureCase{"only the before ruleset applies", 0, "ruleset: 7462 on release/stable"}, nil},
		{fixtureCase{"two rulesets apply", 1, "release/stable has rules from multiple rulesets [7462 8812]"}, func(fixture *requiredSetRecord) {
			other := slices.Clone(*fixture.MainRules)
			for i := range other {
				other[i].RulesetID = 8812
			}
			*fixture.MainRules = append(*fixture.MainRules, other...)
		}},
		{fixtureCase{"one identical rule from another ruleset fails the audit", 1, "required_status_checks rule from ruleset 8812, not only rules from ruleset 7462"}, func(fixture *requiredSetRecord) {
			rule := (*fixture.MainRules)[mainRule(fixture, "required_status_checks")]
			rule.RulesetID = 8812
			*fixture.MainRules = append(*fixture.MainRules, rule)
		}},
		{fixtureCase{"no ruleset applies", 3, "main_rules: no rules were read for release/stable"}, func(fixture *requiredSetRecord) {
			fixture.MainRules = &[]branchRule{}
		}},
	} {
		t.Run(tc.want.name, func(t *testing.T) {
			t.Parallel()
			fixture := operatorRequiredSetRecord(t)
			if tc.edit != nil {
				tc.edit(&fixture)
			}
			code, text := replayRequiredSet(t, fixture, nil)
			checkResult(t, tc.want, code, text)
		})
	}
}

func TestRequiredSetUsesRepositoryDefaults(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, repo, branch string
		flags              []string
	}{
		{"default branch", "acme/widgets", "release/stable", nil},
		{"explicit branch after redirect", "acme/old-widgets", "maintenance", []string{"--branch", "maintenance"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture := operatorRequiredSetRecord(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if next, ok := strings.CutPrefix(r.URL.EscapedPath(), "/repos/acme/old-widgets"); ok {
					http.Redirect(w, r, "/repos/acme/widgets"+next, http.StatusMovedPermanently)
					return
				}
				switch r.URL.EscapedPath() {
				case "/repos/acme/widgets":
					_, _ = fmt.Fprint(w, `{"full_name":"acme/widgets","default_branch":"release/stable"}`)
				case "/repos/acme/widgets/rulesets/7462":
					_ = json.NewEncoder(w).Encode(fixture.Ruleset)
				case "/repos/acme/widgets/rules/branches/" + url.PathEscape(tc.branch):
					_ = json.NewEncoder(w).Encode(fixture.MainRules)
				case "/repos/acme/widgets/branches/" + url.PathEscape(tc.branch) + "/protection":
					w.WriteHeader(http.StatusNotFound)
					_, _ = fmt.Fprint(w, `{"message":"Branch not protected"}`)
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			dir := t.TempDir()
			before, record := filepath.Join(dir, "before.json"), filepath.Join(dir, "record.json")
			if err := os.WriteFile(before, fixture.Before, 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			args := []string{"required-set", "--repo", tc.repo, "--github-api", server.URL,
				"--profile", "cutover", "--before", before, "--record", record, "--ci-app-id", "902", "--merge-bot-app-id", "903", "--window-app-id", "903"}
			code := run(t.Context(), append(args, tc.flags...), &stdout, &stderr)
			want := "ruleset: 7462 on " + tc.branch + " (acme/widgets)"
			checkResult(t, fixtureCase{"live operator repository", 0, want}, code, stdout.String()+stderr.String())

			stdout.Reset()
			stderr.Reset()
			code = run(t.Context(), []string{"required-set", "--from-file", record, "--repo", "acme/widgets"}, &stdout, &stderr)
			checkResult(t, fixtureCase{"replay recorded target", 0, want}, code, stdout.String()+stderr.String())
		})
	}
}

func TestRequiredSetReplayRejectsADifferentRepository(t *testing.T) {
	t.Parallel()
	fixture := operatorRequiredSetRecord(t)
	code, text := replayRequiredSet(t, fixture, nil, "--repo", "other/widgets", "--ruleset-id", "7462", "--branch", "release/stable",
		"--ci-app-id", "902", "--merge-bot-app-id", "903")
	checkResult(t, fixtureCase{"replay names a different repository", 3, `--repo names other/widgets, but the record is for "acme/widgets"`}, code, text)
}

func TestRequiredSetReplayReportsTheAppIDs(t *testing.T) {
	t.Parallel()
	fixture := operatorRequiredSetRecord(t)
	code, text := replayRequiredSet(t, fixture, nil, "--repo", "ACME/Widgets", "--ruleset-id", "7462",
		"--branch", "release/stable", "--ci-app-id", "902", "--merge-bot-app-id", "903")
	t.Logf("matching target exit=%d\n%s", code, text)
	checkResult(t, fixtureCase{"matching replay", 0, "PASS: required-set"}, code, text)
	for _, want := range []string{"--ci-app-id=902", "--merge-bot-app-id=903", "--window-app-id=903", "window check: merge-window"} {
		if !strings.Contains(text, want) {
			t.Errorf("passing summary does not name %q", want)
		}
	}
	if strings.Contains(text, "DISPATCH_APP_ID") {
		t.Errorf("passing summary names DISPATCH_APP_ID, which c-required-set does not read: %s", text)
	}
}

func TestRequiredSetReplayRejectsDifferentRecordedInputs(t *testing.T) {
	t.Parallel()
	fixture := operatorRequiredSetRecord(t)
	for _, tc := range []struct {
		flag, supplied, recorded string
	}{
		{"--ruleset-id", "7463", "7462"},
		{"--branch", "maintenance", "release/stable"},
		{"--branch", "refs/topic", "release/stable"},
		{"--ci-app-id", "901", "902"},
		{"--merge-bot-app-id", "904", "903"},
		{"--window-app-id", "904", "903"},
		{"--window-check", "Legion merge order", "merge-window"},
	} {
		t.Run(tc.flag+"="+tc.supplied, func(t *testing.T) {
			want := fmt.Sprintf("UNKNOWN: %s=%q differs from recorded %q", tc.flag, tc.supplied, tc.recorded)
			code, text := replayRequiredSet(t, fixture, nil, tc.flag, tc.supplied)
			t.Logf("conflicting target exit=%d\n%s", code, text)
			checkResult(t, fixtureCase{"conflicting replay", 3, want}, code, text)
		})
	}
}

func TestRequiredSetReplayInvalidSelectors(t *testing.T) {
	t.Parallel()
	fixture := operatorRequiredSetRecord(t)
	for _, arg := range []string{
		"--branch=", "--ruleset-id=0", "--ci-app-id=0", "--merge-bot-app-id=0", "--window-app-id=0", "--window-check=",
	} {
		t.Run(arg, func(t *testing.T) {
			name, _, _ := strings.Cut(arg, "=")
			code, text := replayRequiredSet(t, fixture, nil, arg)
			checkReplayUsage(t, name, code, text)
		})
	}
}

func TestRequiredSetReplayEmptyLiveOnlyFlags(t *testing.T) {
	t.Parallel()
	fixture := operatorRequiredSetRecord(t)
	const want = "--profile and --before apply to a live run, not to --from-file: the record names its own"
	for _, name := range []string{"--profile", "--before"} {
		t.Run(name, func(t *testing.T) {
			code, text := replayRequiredSet(t, fixture, nil, name+"=")
			lines := strings.Split(strings.TrimSpace(text), "\n")
			t.Logf("exit %d: %s", code, lines[len(lines)-1])
			checkResult(t, fixtureCase{name, 2, want}, code, text)
		})
	}
}

func TestRequiredSetReplayNamesMissingInputs(t *testing.T) {
	t.Parallel()
	fixture := operatorRequiredSetRecord(t)
	flags := []string{"--repo", "acme/widgets", "--ruleset-id", "7462", "--branch", "release/stable",
		"--ci-app-id", "902", "--merge-bot-app-id", "903"}

	code, text := replayRequiredSet(t, fixture, nil, flags...)
	checkResult(t, fixtureCase{"complete audit inputs", 0, "ruleset: 7462 on release/stable (acme/widgets)"}, code, text)
	for _, field := range []string{"repo", "profile", "target", "target.ruleset_id", "target.branch", "target.ci_app_id", "target.ci_check", "target.merge_bot_app_id",
		"target.window_app_id", "target.window_check"} {
		t.Run(field, func(t *testing.T) {
			remove := func(record map[string]any) {
				if key, nested := strings.CutPrefix(field, "target."); nested {
					delete(record["target"].(map[string]any), key)
				} else {
					delete(record, field)
				}
			}
			for _, mode := range []struct {
				name string
				args []string
			}{{"record only", nil}, {"with matching flags", flags}} {
				t.Run(mode.name, func(t *testing.T) {
					code, text := replayRequiredSet(t, fixture, remove, mode.args...)
					t.Logf("deleted %s, exit=%d\n%s", field, code, text)
					checkResult(t, fixtureCase{field, 3, "UNKNOWN: recording is missing " + field}, code, text)
				})
			}
		})
	}
}

func TestRequiredSetReplayRejectsInvalidRepositoryName(t *testing.T) {
	t.Parallel()
	fixture := operatorRequiredSetRecord(t)
	for _, name := range []string{"widgets", " acme/widgets"} {
		t.Run(name, func(t *testing.T) {
			fixture.Repo = name
			code, text := replayRequiredSet(t, fixture, nil)
			t.Logf("repo=%q, exit=%d\n%s", name, code, text)
			checkResult(t, fixtureCase{name, 3, "UNKNOWN: recording repo must name owner/repository"}, code, text)
		})
	}
}

func TestRequiredSetRerecordKeepsReplayInputs(t *testing.T) {
	t.Parallel()
	fixture := operatorRequiredSetRecord(t)
	fixture.Target.MergeBotAppID = 904
	record := filepath.Join(t.TempDir(), "rerecorded.json")
	code, text := replayRequiredSet(t, fixture, nil, "--branch", "release/stable",
		"--ci-app-id", "902", "--merge-bot-app-id", "904", "--record", record)
	want := fixtureCase{"wrong App", 1, "merge-bot from App 903, not App 904"}
	checkResult(t, want, code, text)

	var stdout, stderr bytes.Buffer
	code = run(t.Context(), []string{"required-set", "--from-file", record, "--ruleset-id", "7462"}, &stdout, &stderr)
	checkResult(t, want, code, stdout.String()+stderr.String())
}

func TestRequiredSetReplayBindsIdentityBeforeVerdict(t *testing.T) {
	t.Parallel()
	fixture, err := os.ReadFile("testdata/required-set/profile-cutover.json")
	if err != nil {
		t.Fatal(err)
	}
	withMember := func(data []byte, member string) []byte {
		return []byte(strings.TrimSuffix(strings.TrimSpace(string(data)), "}") + "," + member + "}")
	}
	fixture = withMember(fixture, `"target":{"ruleset_id":12331919,"branch":"main","ci_app_id":15368,"ci_check":"ci","merge_bot_app_id":5341240,"window_app_id":5341240,"window_check":"merge-window"}`)

	code, output := replayRequiredSetJSON(t, fixture)
	t.Logf("intact: exit=%d\n%s", code, output)
	checkResult(t, fixtureCase{"intact", 0, "ruleset: 12331919 on main (cybermonklabs/legion)"}, code, output)

	t.Run("new-github-payload-fields", func(t *testing.T) {
		var fields map[string]any
		if err := json.Unmarshal(fixture, &fields); err != nil {
			t.Fatal(err)
		}
		check := map[string]any{"context": "ci-ok", "app_id": 15368}
		protectionChecks := map[string]any{"contexts": []any{"ci-ok"}, "checks": []any{check}}
		fields["main_protection"] = map[string]any{"http_status": 200, "required_status_checks": protectionChecks}
		verify := func() {
			t.Helper()
			data, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			code, output := replayRequiredSetJSON(t, data)
			t.Logf("exit=%d\n%s", code, output)
			checkResult(t, fixtureCase{"classic protection", 1, "FAIL: main's classic branch protection requires status checks ci-ok"}, code, output)
		}
		verify()
		for _, payload := range []any{
			fields["ruleset"], fields["before"], fields["main_rules"].([]any)[0], fields["main_protection"],
			fields["ruleset"].(map[string]any)["rules"].([]any)[0], protectionChecks, check,
		} {
			payload.(map[string]any)["future_github_field"] = map[string]any{"value": true}
		}
		verify()
	})

	withSource := func(kind, name string) func(map[string]any) {
		return func(fields map[string]any) {
			for _, key := range []string{"ruleset", "before"} {
				snapshot := fields[key].(map[string]any)
				snapshot["source_type"], snapshot["source"] = kind, name
			}
			for _, entry := range fields["main_rules"].([]any) {
				rule := entry.(map[string]any)
				rule["ruleset_source_type"], rule["ruleset_source"] = kind, name
			}
		}
	}

	for _, tc := range []struct {
		name, field string
		edit        func(map[string]any)
		member      string
		bound       bool
	}{
		{name: "missing-before-id", field: "before.id", edit: func(m map[string]any) { delete(m["before"].(map[string]any), "id") }},
		{name: "missing-branch-ruleset-id", field: "main_rules[0].ruleset_id", edit: func(m map[string]any) { delete(m["main_rules"].([]any)[0].(map[string]any), "ruleset_id") }},
		{name: "missing-before-checks", field: "required_status_checks", bound: true, edit: setParameter("before", "required_status_checks", "required_status_checks", nil)},
		{name: "missing-branch-check-parameters", field: "main_rules[4].parameters.required_status_checks", bound: true, edit: func(m map[string]any) {
			delete(m["main_rules"].([]any)[4].(map[string]any), "parameters")
		}},
		{name: "missing-protection-check-lists", field: "main_protection.required_status_checks.contexts", bound: true, edit: func(m map[string]any) {
			m["main_protection"] = map[string]any{"http_status": 200, "required_status_checks": map[string]any{}}
		}},
		{name: "missing-protection-checks", field: "main_protection.required_status_checks.checks", bound: true, edit: func(m map[string]any) {
			m["main_protection"] = map[string]any{"http_status": 200, "required_status_checks": map[string]any{"contexts": []any{}}}
		}},
		{name: "other-repository", field: "ruleset.source", edit: func(m map[string]any) { m["repo"] = "acme/widgets" }},
		{name: "missing-current-source", field: "ruleset.source", edit: withoutRulesetKey("source")},
		{name: "empty-before-source", field: "before.source", edit: func(m map[string]any) { m["before"].(map[string]any)["source"] = "" }},
		{name: "other-before-source", field: "before.source", edit: func(m map[string]any) { m["before"].(map[string]any)["source"] = "acme/widgets" }},
		{name: "null-branch-source", field: "main_rules[0].ruleset_source", edit: func(m map[string]any) {
			m["main_rules"].([]any)[0].(map[string]any)["ruleset_source"] = nil
		}},
		{name: "non-string-branch-source-type", field: "main_rules[0].ruleset_source_type", edit: func(m map[string]any) {
			m["main_rules"].([]any)[0].(map[string]any)["ruleset_source_type"] = 1
		}},
		{name: "conflicting-source-for-same-id", field: "main_rules[0].ruleset_source_type", edit: func(m map[string]any) {
			rule := m["main_rules"].([]any)[0].(map[string]any)
			rule["ruleset_source_type"], rule["ruleset_source"] = "Organization", "cybermonklabs"
		}},
		{name: "organization-only-source", field: `corroborate repository owner "cybermonklabs" but cannot corroborate repo "cybermonklabs/legion"`, edit: withSource("Organization", "cybermonklabs")},
		{name: "enterprise-only-source", field: `Enterprise ruleset sources do not corroborate repo "cybermonklabs/legion"`, edit: withSource("Enterprise", "example-enterprise")},
		{name: "case-folded-repo", field: "Repo", member: `"Repo":"acme/widgets"`},
		{name: "repeated-repo", field: "repo", member: `"repo":"acme/widgets"`},
		{name: "unknown-top-level-key", field: "extra", member: `"extra":true`},
		{name: "unknown-target-key", field: "target.extra", edit: func(m map[string]any) { m["target"].(map[string]any)["extra"] = true }},
		{name: "a-target-with-the-removed-workflow", field: "target.workflow", edit: func(m map[string]any) {
			m["target"].(map[string]any)["workflow"] = ".github/workflows/ci.yaml"
		}},
		{name: "a-target-with-the-removed-ref-prefix", field: "target.ref_prefix", edit: func(m map[string]any) {
			m["target"].(map[string]any)["ref_prefix"] = "automation/merge-bot/"
		}},
		{name: "a-record-with-the-removed-ci-workflow", field: "ci_workflow", member: `"ci_workflow":{"repo":"cybermonklabs/legion","path":".github/workflows/ci.yaml","ref":"main","sha":"e69de29bb2d1d6434b8b29ae775ad8c2e48c5391","text":""}`},
		{name: "a-record-with-a-dispatch-app", field: "dispatch_app_id", member: `"dispatch_app_id":5341305`},
		{name: "a-record-with-a-before-time", field: "before_taken", member: `"before_taken":"2026-12-25T15:50:00Z"`},
		{name: "a-record-with-a-rollback-start", field: "rollback_started", member: `"rollback_started":"2026-12-25T15:58:00Z"`},
		{name: "case-folded-before-id", field: "before.ID", edit: func(m map[string]any) { m["before"].(map[string]any)["ID"] = 99 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var data []byte
			if tc.edit == nil {
				data = withMember(fixture, tc.member)
			} else {
				var fields map[string]any
				if err := json.Unmarshal(fixture, &fields); err != nil {
					t.Fatal(err)
				}
				tc.edit(fields)
				var err error
				data, err = json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
			}
			code, output := replayRequiredSetJSON(t, data)
			t.Logf("exit=%d\n%s", code, output)
			checkResult(t, fixtureCase{tc.name, 3, tc.field}, code, output)
			if strings.Contains(output, "FAIL:") || strings.Contains(output, "ruleset:") != tc.bound || !strings.Contains(output, "UNKNOWN:") {
				t.Fatalf("target summary disagrees with whether the target was bound (%t): %s", tc.bound, output)
			}
		})
	}
}

func TestRequiredSetReplayNamesUnreadEvidence(t *testing.T) {
	t.Parallel()
	drop := func(path ...any) func(map[string]any) {
		return func(m map[string]any) {
			parent := stackValue(m, path[:len(path)-1]...).(map[string]any)
			delete(parent, path[len(path)-1].(string))
		}
	}
	set := func(value any, path ...any) func(map[string]any) {
		return func(m map[string]any) { stackSet(m, value, path...) }
	}
	bothSnapshots := func(field string, value any) func(map[string]any) {
		return func(m map[string]any) {
			for _, key := range []string{"ruleset", "before"} {
				if value == nil {
					drop(key, field)(m)
				} else {
					set(value, key, field)(m)
				}
			}
		}
	}
	protect := withProtection(`{"http_status":200,"required_status_checks":{"contexts":["ci-ok"],"checks":[{"context":"ci-ok","app_id":15368}]}}`)
	for _, tc := range []struct {
		name, want string
		edit       func(*requiredSetRecord)
		raw        func(map[string]any)
	}{
		{name: "missing-current-id", want: "ruleset.id", raw: drop("ruleset", "id")},
		{name: "missing-current-rules", want: "ruleset.rules", raw: drop("ruleset", "rules")},
		{name: "empty-current-rules", want: "ruleset enumerated no rules", raw: set([]any{}, "ruleset", "rules")},
		{name: "missing-before-rules", want: "before.rules", raw: drop("before", "rules")},
		{name: "missing-branch-rules", want: "main_rules", raw: drop("main_rules")},
		{name: "empty-branch-rules", want: "main_rules: no rules were read", raw: set([]any{}, "main_rules")},
		{name: "missing-branch-rule-scope", want: "main_rules_scope", raw: drop("main_rules_scope")},
		{name: "missing-protection-scope", want: "main_protection_scope", raw: drop("main_protection_scope")},
		{name: "retarget-branch", want: "main_rules_scope", raw: set("maintenance", "target", "branch")},
		{name: "protection-from-another-branch", want: "main_protection_scope.branch", raw: func(m map[string]any) {
			set("maintenance", "main_protection_scope", "branch")(m)
		}},
		{name: "rules-from-another-repository", want: "main_rules_scope.repo", raw: func(m map[string]any) {
			set("cybermonklabs/another", "main_rules_scope", "repo")(m)
		}},
		{name: "missing-current-target-kind", want: "ruleset.target", raw: drop("ruleset", "target")},
		{name: "missing-before-target-kind", want: "before.target", raw: drop("before", "target")},
		{name: "missing-both-target-kinds", want: "ruleset.target", raw: bothSnapshots("target", nil)},
		{name: "two-tag-rulesets", want: "ruleset.target", raw: bothSnapshots("target", "tag")},
		{name: "missing-both-names", want: "ruleset.name", raw: bothSnapshots("name", nil)},
		{name: "missing-before-enforcement", want: "before.enforcement", raw: drop("before", "enforcement")},
		{name: "empty-both-conditions", want: "conditions are unread", raw: bothSnapshots("conditions", map[string]any{})},
		{name: "missing-both-ref-includes", want: "conditions.ref_name.include", raw: func(m map[string]any) {
			drop("ruleset", "conditions", "ref_name", "include")(m)
			drop("before", "conditions", "ref_name", "include")(m)
		}},
		{name: "missing-both-ref-excludes", want: "conditions.ref_name.exclude", raw: func(m map[string]any) {
			drop("ruleset", "conditions", "ref_name", "exclude")(m)
			drop("before", "conditions", "ref_name", "exclude")(m)
		}},
		{name: "missing-both-bypass-lists", want: "ruleset.bypass_actors", raw: bothSnapshots("bypass_actors", nil)},
		{name: "empty-current-check-list", want: "ruleset.rules[4].parameters.required_status_checks", raw: setParameter("ruleset", "required_status_checks", "required_status_checks", []any{})},
		{name: "empty-before-check-list", want: "before.rules[4].parameters.required_status_checks", raw: setParameter("before", "required_status_checks", "required_status_checks", []any{})},
		{name: "empty-branch-check-list", want: "main_rules[4].parameters.required_status_checks", raw: setMainParameter("required_status_checks", "required_status_checks", []any{})},
		{name: "missing-both-status-policies", want: "strict_required_status_checks_policy", raw: func(m map[string]any) {
			for _, source := range []string{"ruleset", "before"} {
				setParameter(source, "required_status_checks", "strict_required_status_checks_policy", nil)(m)
			}
		}},
		{name: "missing-pull-request-settings-on-all-reads", want: "required_review_thread_resolution", raw: func(m map[string]any) {
			for _, source := range []string{"ruleset", "before"} {
				setParameter(source, "pull_request", "required_review_thread_resolution", nil)(m)
			}
			drop("main_rules", 3, "parameters", "required_review_thread_resolution")(m)
		}},
		{name: "missing-extra-rule-parameters", want: "enumerated no parameters for update", raw: func(m map[string]any) {
			for _, snapshot := range []string{"ruleset", "before"} {
				s := m[snapshot].(map[string]any)
				s["rules"] = append(s["rules"].([]any), map[string]any{"type": "update"})
			}
			m["main_rules"] = append(m["main_rules"].([]any), map[string]any{
				"type": "update", "ruleset_id": 12331919,
				"ruleset_source_type": "Repository", "ruleset_source": "cybermonklabs/legion",
			})
		}},
		{name: "missing-both-merge-method-lists", want: "allowed_merge_methods", raw: func(m map[string]any) {
			for _, source := range []string{"ruleset", "before"} {
				setParameter(source, "pull_request", "allowed_merge_methods", nil)(m)
			}
		}},
		{name: "missing-protection", want: "no classic branch protection", raw: set(nil, "main_protection")},
		{name: "contradictory-404-check-object", want: `HTTP 404 "Branch not protected" conflicts with main_protection.required_status_checks`, raw: set(map[string]any{
			"contexts": []any{"ci-ok"}, "checks": []any{map[string]any{"context": "ci-ok", "app_id": 15368}},
		}, "main_protection", "required_status_checks")},
		{name: "contradictory-404-enabled", want: `HTTP 404 "Branch not protected" conflicts with main_protection.enabled`, raw: set(true, "main_protection", "enabled")},
		{name: "missing-protection-check-object", want: "main_protection.required_status_checks", edit: protect, raw: drop("main_protection", "required_status_checks")},
		{name: "missing-protection-contexts", want: "main_protection.required_status_checks.contexts", edit: protect, raw: drop("main_protection", "required_status_checks", "contexts")},
		{name: "missing-protection-checks", want: "main_protection.required_status_checks.checks", edit: protect, raw: drop("main_protection", "required_status_checks", "checks")},
		{name: "missing-both-protection-lists", want: "no required status check was read from the branch protection response", edit: protect, raw: func(m map[string]any) {
			drop("main_protection", "required_status_checks", "contexts")(m)
			drop("main_protection", "required_status_checks", "checks")(m)
		}},
		{name: "empty-both-protection-lists", want: "no required status check was read from the branch protection response", edit: protect, raw: func(m map[string]any) {
			for _, list := range []string{"contexts", "checks"} {
				set([]any{}, "main_protection", "required_status_checks", list)(m)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
			if tc.edit != nil {
				tc.edit(&r)
			}
			code, output := runRequiredSet(t, r, tc.raw)
			t.Logf("exit=%d\n%s", code, output)
			checkResult(t, fixtureCase{tc.name, 3, tc.want}, code, output)
			if !strings.Contains(output, "UNKNOWN:") || strings.Contains(output, "PASS:") {
				t.Fatalf("unread evidence produced a conclusive verdict: %s", output)
			}
		})
	}
}

func TestRequiredSetReportsIndependentFindings(t *testing.T) {
	t.Parallel()
	r := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
	r.Ruleset.Enforcement = "disabled"
	withProtection(`{"http_status":403,"message":"Resource not accessible by integration"}`)(&r)
	code, output := runRequiredSet(t, r, nil)
	t.Logf("exit=%d\n%s", code, output)
	for _, want := range []string{
		"ruleset: 12331919 on main",
		"classic branch protection: unread",
		"expected Apps:",
		"FAIL: ruleset 12331919 enforcement is disabled",
		`and the --before record has "active"`,
		"UNKNOWN: main's classic branch protection is unreadable: HTTP 403",
	} {
		checkResult(t, fixtureCase{"independent findings", 3, want}, code, output)
	}
	t.Run("duplicate protection member", func(t *testing.T) {
		code, output := runRequiredSet(t, r, func(m map[string]any) {
			m["main_protection"] = json.RawMessage(`{"http_status":200,"enabled":true,"enabled":false}`)
		})
		t.Logf("exit=%d\n%s", code, output)
		for _, want := range []string{
			"ruleset: 12331919 on main",
			"FAIL: ruleset 12331919 enforcement is disabled",
			`UNKNOWN: recording "main_protection.enabled" is a repeated JSON member`,
		} {
			checkResult(t, fixtureCase{"duplicate protection member", 3, want}, code, output)
		}
	})
	t.Run("unread setting beside independent violations", func(t *testing.T) {
		code, output := runRequiredSet(t, r, setParameter("ruleset", "pull_request", "required_review_thread_resolution", nil))
		for _, want := range []string{
			"ruleset: 12331919 on main",
			"FAIL: ruleset 12331919 enforcement is disabled",
			"UNKNOWN: main's classic branch protection is unreadable: HTTP 403",
			"parameters.required_review_thread_resolution",
		} {
			checkResult(t, fixtureCase{"independent findings", 3, want}, code, output)
		}
	})
	t.Run("unread exclusion beside different inclusions", func(t *testing.T) {
		code, output := runRequiredSet(t, r, func(m map[string]any) {
			includeEvidence([]any{"refs/heads/main"}, []any{"~DEFAULT_BRANCH"})(m)
			for _, snapshot := range []string{"ruleset", "before"} {
				stackSet(m, []any{nil}, snapshot, "conditions", "ref_name", "exclude")
			}
		})
		checkResult(t, fixtureCase{"comparison disagreement", 3, "FAIL: ruleset 12331919 has conditions"}, code, output)
		checkResult(t, fixtureCase{"unread comparison", 3, "conditions.ref_name.exclude[0]"}, code, output)
	})
}

func TestRequiredSetSeventhReview(t *testing.T) {
	t.Parallel()
	t.Run("no required check on any read", func(t *testing.T) {
		r := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
		code, output := runRequiredSet(t, r, func(record map[string]any) {
			without := func(rows []any) []any {
				return slices.DeleteFunc(rows, func(row any) bool {
					return row.(map[string]any)["type"] == "required_status_checks"
				})
			}
			for _, name := range []string{"ruleset", "before"} {
				snapshot := record[name].(map[string]any)
				snapshot["rules"] = without(snapshot["rules"].([]any))
			}
			record["main_rules"] = without(record["main_rules"].([]any))
		})
		t.Logf("exit=%d\n%s", code, output)
		checkResult(t, fixtureCase{"unread checks", 3, "no required status checks were read"}, code, output)
		checkResult(t, fixtureCase{"bound summary", 3, "required checks: unread"}, code, output)
		if strings.Contains(output, "FAIL:") {
			t.Fatal("no check was read, but a policy failure was reported")
		}
	})
	t.Run("before field has the wrong type", func(t *testing.T) {
		r := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
		code, output := runRequiredSet(t, r, func(record map[string]any) {
			setParameter("before", "pull_request", "dismissal_restriction", map[string]any{"enabled": "yes", "allowed_actors": []any{}})(record)
		})
		t.Logf("exit=%d\n%s", code, output)
		checkResult(t, fixtureCase{"unread before value", 3, "before.rules[3].parameters.dismissal_restriction.enabled"}, code, output)
		if strings.Contains(output, "no evidence was read from ruleset.rules[3].parameters.dismissal_restriction.enabled") {
			t.Fatal("the readable side was named as unread")
		}
	})
}

func TestRequiredSetComparisonDoesNotExposeValues(t *testing.T) {
	t.Parallel()
	const canary = "canary-read-without-text"
	left := evidence.FromDecodedJSON("ruleset", map[string]any{
		"mode": "active", "future_check": map[string]any{"verdict": canary},
	})
	right := evidence.FromDecodedJSON("before", map[string]any{"mode": "evaluate"})
	comparison := evidence.Compare(evidence.Shape{}, left, right)
	report, err := json.Marshal(comparison)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("comparison report: %s", report)
	if strings.Contains(string(report), canary) {
		t.Error("a comparison disclosed the recorded value")
	}
	if !strings.Contains(string(report), "ruleset.mode") || !strings.Contains(string(report), "before.mode") {
		t.Error("the comparison omitted the paths of the differing field")
	}

	fixture := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
	exit, output := runRequiredSet(t, fixture, setParameter("before", "pull_request", "dismissal_restriction", map[string]any{
		"enabled": canary, "allowed_actors": []any{map[string]any{"id": 1, "type": "Team"}},
	}))
	t.Logf("mixed comparison exit=%d\n%s", exit, output)
	checkResult(t, fixtureCase{"mixed comparison", 3, "before.rules[3].parameters.dismissal_restriction.enabled"}, exit, output)
	if strings.Contains(output, canary) || !strings.Contains(output, "FAIL:") || !strings.Contains(output, "dismissal_restriction.allowed_actors") {
		t.Error("the diagnostic must name the readable difference without disclosing the unread value")
	}
}

func TestRequiredSetRefusesUnreadSelectors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		raw        func(map[string]any)
	}{
		{"numeric selector in both snapshots", "conditions.ref_name.include[0]", includeEvidence([]any{0}, []any{0})},
		{"numeric selector compared with null", "conditions.ref_name.include[0]", includeEvidence([]any{0}, []any{nil})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
			code, output := runRequiredSet(t, r, tc.raw)
			t.Logf("exit=%d\n%s", code, output)
			checkResult(t, fixtureCase{tc.name, 3, tc.want}, code, output)
		})
	}
}

func TestRequiredSetDecisionRefusesAnUnsetNewField(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, recording string
		wantRead        bool
		wantFailures    int
	}{
		{"present and verified", `{"future_check":"verified"}`, true, 0},
		{"present and different", `{"future_check":"rejected"}`, true, 1},
		{"unset", `{}`, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recording, err := evidenceJSON([]byte(tc.recording))
			if err != nil {
				t.Fatal(err)
			}
			out := evidenceVerdict(func(out *result) {
				if evidence.FromDecodedJSON("record", recording).Field("future_check").Text() != "verified" {
					out.fail("the new check did not verify")
				}
			})
			t.Logf("failures=%q unknown=%q", out.failures, out.unknown)
			if len(out.failures) != tc.wantFailures {
				t.Fatalf("unexpected failures: %+v", out.failures)
			}
			if tc.wantRead && len(out.unknown) != 0 ||
				!tc.wantRead && (len(out.unknown) != 1 || !strings.Contains(out.unknown[0], "record.future_check")) {
				t.Fatalf("incorrect verdict: %+v", out)
			}
		})
	}
}

func TestRequiredSetComparesReadEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
		code int
		want string
	}{
		{"all patterns read", patternEvidence("ABC", "ABC", "ABC"), 0, "PASS: required-set"},
		{"one pattern absent", patternEvidence(nil, "ABC", "ABC"), 1, "pattern"},
		{"all patterns absent", patternEvidence(nil, nil, nil), 3, "parameters.pattern"},
		{"all patterns blank", patternEvidence(" ", "", "\t"), 3, "parameters.pattern"},
		{"one include blank", includeEvidence([]any{""}, []any{"~DEFAULT_BRANCH"}), 1, "conditions"},
		{"both includes blank", includeEvidence([]any{""}, []any{""}), 3, "conditions.ref_name.include[0]"},
		{"both includes null", includeEvidence([]any{nil}, []any{nil}), 3, "conditions.ref_name.include[0]"},
		{"dismissal restriction missing enabled", func(m map[string]any) {
			for _, snapshot := range []string{"ruleset", "before"} {
				setParameter(snapshot, "pull_request", "dismissal_restriction", map[string]any{"allowed_actors": []any{}})(m)
			}
			setMainParameter("pull_request", "dismissal_restriction", map[string]any{"allowed_actors": []any{}})(m)
		}, 3, "parameters.dismissal_restriction.enabled"},
		{"new parameter with unread nested values", func(m map[string]any) {
			value := map[string]any{"selectors": []any{nil}}
			for _, snapshot := range []string{"ruleset", "before"} {
				setParameter(snapshot, "pull_request", "future_parameter", value)(m)
			}
			setMainParameter("pull_request", "future_parameter", value)(m)
		}, 3, "parameters.future_parameter.selectors[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
			code, output := runRequiredSet(t, r, tc.edit)
			t.Logf("exit=%d\n%s", code, output)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, output)
		})
	}
}

func patternEvidence(current, before, branch any) func(map[string]any) {
	return func(record map[string]any) {
		entry := func(pattern any) map[string]any {
			parameters := map[string]any{"operator": "contains"}
			if pattern != nil {
				parameters["pattern"] = pattern
			}
			return map[string]any{"type": "commit_message_pattern", "parameters": parameters}
		}
		for field, pattern := range map[string]any{"ruleset": current, "before": before} {
			snapshot := record[field].(map[string]any)
			snapshot["rules"] = append(snapshot["rules"].([]any), entry(pattern))
		}
		applied := entry(branch)
		applied["ruleset_id"] = 12331919
		applied["ruleset_source_type"] = "Repository"
		applied["ruleset_source"] = record["repo"]
		record["main_rules"] = append(record["main_rules"].([]any), applied)
	}
}

func includeEvidence(current, before []any) func(map[string]any) {
	return func(record map[string]any) {
		stackSet(record, current, "ruleset", "conditions", "ref_name", "include")
		stackSet(record, before, "before", "conditions", "ref_name", "include")
	}
}

package main

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const ciWithoutMergeGroup = "on:\n  pull_request:\n    types: [opened, reopened, synchronize, ready_for_review]\n  workflow_dispatch:\njobs:\n  ci-ok:\n    # A condition that names merge_group is not a trigger.\n    if: github.event_name != 'merge_group'\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\""

func runRequiredSet(t *testing.T, r requiredSetRecord, raw func(map[string]any)) (int, string) {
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
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"required-set", "--from-file", path}, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func withCI(text string) func(*requiredSetRecord) {
	return func(r *requiredSetRecord) { r.CIWorkflow.Text, r.CIWorkflow.SHA = text, gitBlobSHA(text) }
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

const noApprovalFailure = "FAIL: ruleset 12331919 requires no approving review and not Dispatch verification; a pull request would merge on no approval at all\n"

func TestRequiredSetFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, base string
		edit       func(*requiredSetRecord)
		code       int
		fault      string
	}{
		{"pre-cutover-capture", "today", nil, 3, "lacks required check merge-bot"},
		{"today", "cutover-base", nil, 0, ""},
		{"stage-d-a", "cutover", nil, 0, ""},
		{"stage-d-b", "stage-d-b", nil, 0, ""},
		{"one-review-verification-only-in-ruleset", "cutover", func(r *requiredSetRecord) {
			checks := &(*r.MainRules)[0].Parameters.RequiredChecks
			*checks = slices.DeleteFunc(*checks, func(check requiredCheck) bool { return check.Context == "Dispatch verification" })
		}, 1, "ruleset requires Dispatch verification but main does not"},
		{"one-review-verification-only-on-main", "cutover", func(r *requiredSetRecord) {
			checks := &r.Ruleset.Rules[rulesetRule(r, "required_status_checks")].Parameters.RequiredChecks
			*checks = slices.DeleteFunc(*checks, func(check requiredCheck) bool { return check.Context == "Dispatch verification" })
		}, 1, "main requires Dispatch verification but ruleset does not"},
		{"zero-review-no-effective-code-owner-review", "stage-d-b", func(r *requiredSetRecord) {
			(*r.MainRules)[1].Parameters.RequireCodeOwnerReview = false
		}, 1, "main does not require code-owner review"},
		{"legion-verification-is-extra", "cutover-base", withCheck("Legion verification", 5341305), 1, "ruleset has extra required check Legion verification"},
		{"no-review-no-check", "no-review-or-verification", nil, 1, noApprovalFailure},
		{"verification-from-wrong-app", "verification-from-wrong-app", nil, 1, "Dispatch verification from App 5341240, not App 5341305"},
		{"verification-not-required-on-main", "stage-d-b", func(r *requiredSetRecord) {
			checks := &(*r.MainRules)[0].Parameters.RequiredChecks
			*checks = slices.DeleteFunc(*checks, func(check requiredCheck) bool { return check.Context == "Dispatch verification" })
		}, 1, noApprovalFailure},
		{"verification-not-required-in-ruleset", "stage-d-b", func(r *requiredSetRecord) {
			checks := &r.Ruleset.Rules[rulesetRule(r, "required_status_checks")].Parameters.RequiredChecks
			*checks = slices.DeleteFunc(*checks, func(check requiredCheck) bool { return check.Context == "Dispatch verification" })
		}, 1, noApprovalFailure},
		{"dispatch-verification-any-app", "stage-d-b", checkFrom("Dispatch verification", nil), 1, "Dispatch verification from any App, not only App 5341305"},
		{"ruleset-other-id", "cutover", func(r *requiredSetRecord) { r.Ruleset.ID, (*r.MainRules)[0].RulesetID = 25817641, 25817641 }, 1, "holds ruleset 25817641, not 12331919"},
		{"ruleset-disabled", "cutover", func(r *requiredSetRecord) { r.Ruleset.Enforcement, r.MainRules = "disabled", &[]branchRule{} }, 1, "enforcement is disabled"},
		{"ruleset-evaluate", "cutover", func(r *requiredSetRecord) { r.Ruleset.Enforcement, r.MainRules = "evaluate", &[]branchRule{} }, 1, "enforcement is evaluate"},
		{"ruleset-no-enforcement", "cutover", func(r *requiredSetRecord) { r.Ruleset.Enforcement = "" }, 3, "records no enforcement"},
		{"ruleset-empty", "cutover", func(r *requiredSetRecord) { r.Ruleset.Rules, r.MainRules = nil, &[]branchRule{} }, 3, "enumerated no rules"},
		{"ruleset-no-required-checks", "cutover", withoutRule("required_status_checks"), 3, "enumerated no required checks"},
		{"bypass-null", "cutover", func(r *requiredSetRecord) { r.Ruleset.BypassActors = nil }, 3, "ruleset bypass_actors is unreadable"},
		{"bypass-admin-pull-request", "cutover", withBypass(bypassActor{new(int64(5)), "RepositoryRole", "pull_request"}), 0, ""},
		{"bypass-admin-always", "cutover", withBypass(bypassActor{new(int64(5)), "RepositoryRole", "always"}), 1, `ruleset bypass actor RepositoryRole 5 in mode "always" is not RepositoryRole 5 in mode "pull_request"`},
		{"bypass-admin-exempt", "cutover", withBypass(bypassActor{new(int64(5)), "RepositoryRole", "exempt"}), 1, `ruleset bypass actor RepositoryRole 5 in mode "exempt" is not`},
		{"bypass-admin-no-id", "cutover", withBypass(bypassActor{nil, "RepositoryRole", "pull_request"}), 1, `ruleset bypass actor RepositoryRole with no id in mode "pull_request" is not`},
		{"bypass-role-2", "cutover", withBypass(bypassActor{new(int64(2)), "RepositoryRole", "pull_request"}), 1, `ruleset bypass actor RepositoryRole 2 in mode "pull_request" is not`},
		{"bypass-integration", "cutover", withBypass(bypassActor{new(legionAppID), "Integration", "always"}), 1, `ruleset bypass actor Integration 5341240 in mode "always" is not`},
		{"bypass-team", "cutover", withBypass(bypassActor{new(int64(5)), "Team", "pull_request"}), 1, `ruleset bypass actor Team 5 in mode "pull_request" is not`},
		{"bypass-deploy-key", "cutover", withBypass(bypassActor{nil, "DeployKey", "always"}), 1, `ruleset bypass actor DeployKey with no id in mode "always" is not`},
		{"bypass-user", "cutover", withBypass(bypassActor{new(int64(5)), "User", "pull_request"}), 1, `ruleset bypass actor User 5 in mode "pull_request" is not`},
		{"bypass-org-admin", "cutover", withBypass(bypassActor{new(int64(1)), "OrganizationAdmin", "pull_request"}), 1, `ruleset bypass actor OrganizationAdmin 1 in mode "pull_request" is not`},
		{"bypass-mixed", "cutover", withBypass(bypassActor{new(int64(5)), "RepositoryRole", "pull_request"}, bypassActor{new(legionAppID), "Integration", "always"}), 1, `ruleset bypass actor Integration 5341240 in mode "always" is not`},
		{"main-unread", "cutover", func(r *requiredSetRecord) { r.MainRules = nil }, 3, "holds no rules for main"},
		{"main-unread-with-zero-reviews", "stage-d-b", func(r *requiredSetRecord) { r.MainRules = nil }, 3, "UNKNOWN: the record holds no rules for main"},
		{"main-no-rules", "cutover", func(r *requiredSetRecord) { r.MainRules = &[]branchRule{} }, 1, "main lacks required check pr-title"},
		{"main-other-ruleset", "cutover", func(r *requiredSetRecord) {
			*r.MainRules = appendJSON(*r.MainRules, `{"type":"required_status_checks","ruleset_id":99,"parameters":{"required_status_checks":[{"context":"ci-ok","integration_id":15368}]}}`)
		}, 1, "main has required checks from ruleset 99"},
		{"main-not-12331919", "cutover", func(r *requiredSetRecord) { (*r.MainRules)[0].RulesetID = 99 }, 1, "main has required checks from ruleset 99"},
		{"main-extra-check", "cutover", func(r *requiredSetRecord) {
			checks := &(*r.MainRules)[0].Parameters.RequiredChecks
			*checks = append(*checks, requiredCheck{Context: "unexpected-check", IntegrationID: new(githubActionsAppID)})
		}, 1, "main has extra required check unexpected-check"},
		{"main-merge-queue-other-ruleset", "cutover", func(r *requiredSetRecord) {
			*r.MainRules = append(*r.MainRules, branchRule{Type: "merge_queue", RulesetID: 99})
		}, 1, "main has a merge_queue rule from ruleset 99"},
		{"main-workflows-rule", "cutover", func(r *requiredSetRecord) {
			*r.MainRules = append(*r.MainRules, branchRule{Type: "workflows", RulesetID: 77})
		}, 1, "main has a workflows rule from ruleset 77"},
		{"protection-required-checks", "cutover", withProtection(`{"http_status":200,"required_status_checks":{"contexts":["ci-ok"],"checks":[{"context":"ci-ok","app_id":15368}]}}`), 1, "main's classic branch protection requires status checks ci-ok"},
		{"protection-unreadable", "cutover", withProtection(`{"http_status":403,"message":"Resource not accessible by integration"}`), 3, "main's classic branch protection is unreadable: HTTP 403"},
		{"protection-not-found", "cutover", withProtection(`{"http_status":404,"message":"Not Found"}`), 3, "main's classic branch protection is unreadable: HTTP 404"},
		{"protection-unrecorded", "cutover", func(r *requiredSetRecord) { r.MainProtection = nil }, 3, "the record holds no classic branch protection for main"},
		{"protection-disabled", "cutover", withProtection(`{"http_status":200,"enabled":false,"required_status_checks":{"contexts":["ci-ok"],"checks":[{"context":"ci-ok","app_id":15368}]}}`), 0, ""},
		{"protection-no-required-checks", "cutover", withProtection(`{"http_status":200,"enabled":true}`), 0, ""},
		{"lacks-ci-ok", "cutover", withoutCheck("ci-ok"), 1, "ruleset lacks required check ci-ok"},
		{"ci-ok-other-app", "cutover", checkFrom("ci-ok", new(legionAppID)), 1, "ruleset accepts ci-ok from App 5341240, not App 15368"},
		{"ci-ok-any-app", "cutover", checkFrom("ci-ok", nil), 1, "ruleset accepts ci-ok from any App, not only App 15368"},
		{"cutover-extra-private-names", "cutover", withCheck("private-names", githubActionsAppID), 1, "ruleset has extra required check private-names"},
		{"ruleset-merge-queue", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules = appendJSON(r.Ruleset.Rules, `{"type":"merge_queue","parameters":{"max_entries_to_build":5,"max_entries_to_merge":10,"grouping_strategy":"HEADGREEN","merge_method":"SQUASH","min_entries_to_merge":1,"min_entries_to_merge_wait_minutes":0,"check_response_timeout_minutes":180}}`)
			*r.MainRules = append(*r.MainRules, branchRule{Type: "merge_queue", RulesetID: cutoverRulesetID})
		}, 1, "ruleset 12331919 has a merge_queue rule"},
		{"ruleset-strict", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "required_status_checks")].Parameters.StrictPolicy = new(true)
		}, 1, "ruleset 12331919's strict_required_status_checks_policy is true"},
		{"ruleset-strict-null", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "required_status_checks")].Parameters.StrictPolicy = nil
		}, 3, "ruleset 12331919 records no strict_required_status_checks_policy"},
		{"ruleset-no-linear-history", "cutover", withoutRule("required_linear_history"), 1, "ruleset 12331919 has no required_linear_history rule"},
		{"ruleset-merge-commit", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "pull_request")].Parameters.AllowedMergeMethods = []string{"merge", "squash"}
		}, 1, "ruleset 12331919 allows merge method merge, not squash alone"},
		{"ruleset-no-pull-request", "cutover", withoutRule("pull_request"), 1, "ruleset 12331919 has no pull_request rule"},
		{"ruleset-merge-methods-null", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "pull_request")].Parameters.AllowedMergeMethods = nil
		}, 3, "ruleset 12331919's pull_request rule records no allowed_merge_methods"},
		{"ruleset-approving-review-null", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "pull_request")].Parameters.RequiredApprovingReviewCount = nil
		}, 3, "ruleset 12331919's pull_request rule records no required_approving_review_count"},
		{"ruleset-no-approving-review-legion-verification", "cutover-base", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "pull_request")].Parameters.RequiredApprovingReviewCount = new(0)
			withCheck("Legion verification", 5341305)(r)
		}, 1, "ruleset has extra required check Legion verification"},
		{"ruleset-two-approving-reviews", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "pull_request")].Parameters.RequiredApprovingReviewCount = new(2)
		}, 1, "requires 2 approving reviews"},
		{"cutover-extra-other", "cutover", withCheck("unexpected-check", legionAppID), 1, "unexpected-check"},
		{"cutover-legion-verdict", "cutover", withCheck("legion-verdict", legionAppID), 1, "legion-verdict"},
		{"ci-no-merge-group", "cutover", withCI(ciWithoutMergeGroup), 1, ".github/workflows/ci.yaml has no merge_group trigger"},
		{"lacks-pr-title", "cutover", withoutCheck("pr-title"), 1, "lacks required check pr-title"},
		{"lacks-merge-bot", "cutover", withoutCheck("merge-bot"), 1, "lacks required check merge-bot"},
		{"pr-title-other-app", "cutover", checkFrom("pr-title", new(legionAppID)), 1, "pr-title from App 5341240"},
		{"merge-bot-other-app", "cutover", checkFrom("merge-bot", new(githubActionsAppID)), 1, "merge-bot from App 15368"},
		{"merge-bot-any-app", "cutover", checkFrom("merge-bot", nil), 1, "merge-bot from any App"},
		{"dispatch-verification-other-app-with-review", "cutover", checkFrom("Dispatch verification", new(githubActionsAppID)), 1, "Dispatch verification from App 15368"},
		{"ci-merge-group", "cutover", withCI("on:\n  pull_request:\n    types: [opened]\n  merge_group:\n    types: [checks_requested]\njobs: {}"), 0, ""},
		{"ci-merge-group-list", "cutover", withCI("on: [pull_request, merge_group]\njobs: {}"), 0, ""},
		{"ci-merge-group-scalar", "cutover", withCI("on: merge_group\njobs: {}"), 0, ""},
		{"ci-alias-list", "cutover", withCI("run-name: &event merge_group\non: [pull_request, *event]\njobs: {}"), 0, ""},
		{"ci-alias-key", "cutover", withCI("run-name: &event merge_group\non:\n  pull_request: {}\n  *event : {types: [checks_requested]}\njobs: {}"), 0, ""},
		{"ci-alias-on", "cutover", withCI("jobs:\n  test:\n    strategy:\n      matrix:\n        events: &events [pull_request, merge_group]\non: *events"), 0, ""},
		{"ci-alias-on-key", "cutover", withCI("run-name: &key on\n*key : [pull_request, merge_group]\njobs: {}"), 0, ""},
		{"ci-merge-key", "cutover", withCI("jobs:\n  test:\n    strategy:\n      matrix:\n        events: &events {merge_group: {}}\non:\n  <<: *events\n  pull_request: {}"), 3, "merge key"},
		{"ci-missing", "cutover", func(r *requiredSetRecord) { r.CIWorkflow = workflowFile{} }, 3, "holds no text"},
		{"ci-other-path", "cutover", func(r *requiredSetRecord) { r.CIWorkflow.Path = ".github/workflows/pr-title.yaml" }, 1, "holds .github/workflows/pr-title.yaml at main, not .github/workflows/ci.yaml at main"},
		{"ci-other-ref", "cutover", func(r *requiredSetRecord) { r.CIWorkflow.Ref = "refs/heads/not-main" }, 1, "holds .github/workflows/ci.yaml at refs/heads/not-main, not .github/workflows/ci.yaml at main"},
		{"ci-sha-mismatch", "cutover", func(r *requiredSetRecord) { r.CIWorkflow.SHA = "0000000000000000000000000000000000000001" }, 1, "text has git blob hash 958b0a80a9269d65f8d3b693de466e167ca5b95c, not its sha 0000000000000000000000000000000000000001"},
		{"ci-block-scalar", "cutover", withCI("on: |\n  merge_group\njobs: {}"), 3, "names an event as a block scalar"},
		{"ci-no-triggers", "cutover", withCI("name: ci\njobs: {}"), 3, "has no on: key"},
		{"ci-not-yaml", "cutover", withCI("on: [pull_request\njobs: {}"), 3, "not YAML"},
		{"ci-not-mapping", "cutover", withCI("- on: merge_group"), 3, "not a YAML mapping"},
		{"ci-two-documents", "cutover", withCI("on: pull_request\njobs: {}\n---\non: merge_group\njobs: {}"), 3, "more than one YAML document"},
		{"ci-duplicate-on", "cutover", withCI("on: pull_request\non: merge_group\njobs: {}"), 3, `repeats the key "on"`},
		{"ci-duplicate-event", "cutover", withCI("on:\n  pull_request: {}\n  pull_request: {types: [opened]}\njobs: {}"), 3, `repeats the key "pull_request"`},
		{"ci-on-null", "cutover", withCI("on: null\njobs: {}"), 3, "names an event that is not a non-empty string"},
		{"ci-on-empty", "cutover", withCI("on:\njobs: {}"), 3, "names an event that is not a non-empty string"},
		{"ci-on-empty-string", "cutover", withCI("on: ''\njobs: {}"), 3, "names an event that is not a non-empty string"},
		{"ci-on-empty-list", "cutover", withCI("on: []\njobs: {}"), 3, "names no event"},
		{"ci-list-null-entry", "cutover", withCI("on: [pull_request, ~]\njobs: {}"), 3, "names an event that is not a non-empty string"},
		{"ci-map-empty-key", "cutover", withCI("on:\n  pull_request: {}\n  '': {}\njobs: {}"), 3, "names an event that is not a non-empty string"},
		{"ci-map-complex-key", "cutover", withCI("on:\n  pull_request: {}\n  ? [merge_group]\n  : {}\njobs: {}"), 3, "has a key that is not a scalar"},
		{"ci-second-document-not-yaml", "cutover", withCI("on: pull_request\njobs: {}\n---\non: [merge_group"), 3, "not YAML"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[requiredSetRecord](t, "required-set", tc.base)
			if tc.edit != nil {
				tc.edit(&r)
			}
			code, text := runRequiredSet(t, r, nil)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
			if tc.name == "main-unread-with-zero-reviews" && strings.Contains(text, "FAIL:") {
				t.Errorf("unread main rules produced a failure instead of UNKNOWN: %s", text)
			}
		})
	}
}

func TestRequiredSetMatchesOneJobWorkflow(t *testing.T) {
	const workflow = "on:\n  pull_request:\n  push:\n    branches: [main, 'automation/merge-bot/**']\njobs:\n  ci:\n    runs-on: ubuntu-24.04\n    steps:\n      - name: Build and test\n        run: bazel test //...\n"
	for _, tc := range []struct {
		name, text string
		edit       func(*requiredSetRecord)
		code       int
		fault      string
	}{
		{"ci and the merge bot required", workflow, nil, 0, ""},
		{"optional checks from their own Apps", workflow, func(r *requiredSetRecord) {
			withCheck("private-names", 15368)(r)
			withCheck("Dispatch verification", 5341305)(r)
		}, 0, ""},
		{"unreadable YAML does not imply a split workflow", "on: [\n", nil, 3, "UNKNOWN: .github/workflows/ci.yaml: not YAML"},
		{"unreadable jobs do not imply a split workflow", "on: [push, pull_request]\njobs: []\n", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "pull_request")].Parameters.RequiredApprovingReviewCount = new(0)
			withCheck("Dispatch verification", 5341305)(r)
			rule := branchRule{Type: "pull_request", RulesetID: cutoverRulesetID}
			rule.Parameters.RequiredApprovingReviewCount = new(0)
			rule.Parameters.RequireCodeOwnerReview = true
			*r.MainRules = append(*r.MainRules, rule)
		}, 3, "UNKNOWN: .github/workflows/ci.yaml: its jobs"},
		{"merge bot from the wrong App", workflow, checkFrom("merge-bot", new(int64(15368))), 1, "merge-bot from App 15368"},
		{"merge bot is not optional", workflow, withoutCheck("merge-bot"), 1, "lacks required check merge-bot"},
		{"ci from the wrong App", workflow, checkFrom("ci", new(int64(5341240))), 1, "ci from App 5341240"},
		{"stale check names", workflow, withCheck("ci-ok", 15368), 1, "extra required check ci-ok"},
		{"no required ci", workflow, func(r *requiredSetRecord) {
			withoutCheck("ci")(r)
		}, 1, "lacks required check ci"},
		{"ci not required on main", workflow, func(r *requiredSetRecord) {
			(*r.MainRules)[0].Parameters.RequiredChecks = nil
		}, 1, "main lacks required check ci"},
		{"missing push", strings.Replace(workflow, "  push:\n    branches: [main, 'automation/merge-bot/**']\n", "", 1), nil, 1, "no push trigger"},
		{"old queue trigger", strings.Replace(workflow, "  push:", "  merge_group:\n  push:", 1), nil, 1, "has a merge_group trigger"},
		{"a second job is not the new layout", workflow + "  other: {runs-on: ubuntu-24.04}\n", nil, 1, "lacks required check ci-ok"},
		{"renaming the only job is not the new layout", strings.Replace(workflow, "  ci:\n", "  ci:\n    name: other\n", 1), nil, 1, "lacks required check ci-ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := readFixture[requiredSetRecord](t, "required-set", "cutover-base")
			withCI(tc.text)(&r)
			for _, legacy := range []string{"ci-ok", "pr-title"} {
				withoutCheck(legacy)(&r)
			}
			withCheck("ci", 15368)(&r)
			if tc.edit != nil {
				tc.edit(&r)
			}
			code, text := runRequiredSet(t, r, nil)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
			if tc.code == 3 && strings.Contains(text, "FAIL:") {
				t.Errorf("unreadable workflow produced a ruleset failure: %s", text)
			}
		})
	}
}

func TestRequiredSetKeepsCodeOwnerReview(t *testing.T) {
	t.Parallel()
	const setting = "require_code_owner_review"
	for _, state := range []struct {
		name, fixture string
	}{
		{"today", "cutover-base"},
		{"stage-d-a", "cutover"},
		{"stage-d-b", "stage-d-b"},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[requiredSetRecord](t, "required-set", state.fixture)
			pullRequest := rulesetRule(&r, "pull_request")
			for _, tc := range []struct {
				fixtureCase
				raw func(map[string]any)
			}{
				{fixtureCase{"enabled", 0, ""}, nil},
				{fixtureCase{"disabled", 1, "ruleset 12331919's pull_request rule requires require_code_owner_review to be true"}, func(m map[string]any) {
					rules := m["ruleset"].(map[string]any)["rules"].([]any)
					rules[pullRequest].(map[string]any)["parameters"].(map[string]any)[setting] = false
				}},
				{fixtureCase{"absent", 3, "ruleset 12331919's pull_request rule records no require_code_owner_review"}, withoutParameter("pull_request", setting)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					code, text := runRequiredSet(t, r, tc.raw)
					checkResult(t, tc.fixtureCase, code, text)
				})
			}
		})
	}
}

// TestRequiredSetReadsAnAbsentKeyAsUnknown holds records that lack a key: an absent key must read
// UNKNOWN as null does, never as a default that passes.
func TestRequiredSetReadsAnAbsentKeyAsUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		raw   func(map[string]any)
		fault string
	}{
		{"bypass-missing", withoutRulesetKey("bypass_actors"), "ruleset bypass_actors is unreadable"},
		{"ruleset-strict-unrecorded", withoutParameter("required_status_checks", "strict_required_status_checks_policy"), "ruleset 12331919 records no strict_required_status_checks_policy"},
		{"ruleset-merge-methods-unrecorded", withoutParameter("pull_request", "allowed_merge_methods"), "ruleset 12331919's pull_request rule records no allowed_merge_methods"},
		{"ruleset-approving-review-unrecorded", withoutParameter("pull_request", "required_approving_review_count"), "ruleset 12331919's pull_request rule records no required_approving_review_count"},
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
		edit             func(*requiredSetRecord)
		sha, contents    string
		protectionStatus int
		protection       string
		code             int
		want             string
	}{
		{name: "no merge_group trigger", edit: withCI(ciWithoutMergeGroup), protectionStatus: http.StatusNotFound, protection: notProtected, code: 1, want: "has no merge_group trigger"},
		{name: "contents GitHub did not send", contents: `{"path":".github/workflows/ci.yaml","sha":"abc123","encoding":"none","content":""}`, protectionStatus: http.StatusNotFound, protection: notProtected, code: 3, want: "ci.yaml"},
		{name: "text that does not hash to its sha", sha: "abc123", protectionStatus: http.StatusNotFound, protection: notProtected, code: 3, want: "whose git blob hash is 958b0a80a9269d65f8d3b693de466e167ca5b95c, not its sha abc123"},
		{name: "main not protected", protectionStatus: http.StatusNotFound, protection: notProtected, code: 0, want: "PASS: required-set"},
		{name: "protection the token cannot read", protectionStatus: http.StatusForbidden, protection: `{"message":"Resource not accessible by integration","status":"403"}`, code: 3, want: "main's classic branch protection is unreadable: HTTP 403"},
		{name: "protection hidden as not found", protectionStatus: http.StatusNotFound, protection: `{"message":"Not Found","status":"404"}`, code: 3, want: "main's classic branch protection is unreadable: HTTP 404"},
		{name: "protection that requires a check", protectionStatus: http.StatusOK, protection: `{"required_status_checks":{"contexts":["ci-ok"],"checks":[{"context":"ci-ok","app_id":15368}]}}`, code: 1, want: "main's classic branch protection requires status checks ci-ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture := readFixture[requiredSetRecord](t, "required-set", "cutover")
			if tc.edit != nil {
				tc.edit(&fixture)
			}
			sha := cmp.Or(tc.sha, fixture.CIWorkflow.SHA)
			contents := cmp.Or(tc.contents, fmt.Sprintf(`{"path":".github/workflows/ci.yaml","sha":%q,"encoding":"base64","content":%q}`, sha, base64.StdEncoding.EncodeToString([]byte(fixture.CIWorkflow.Text))))
			var ref string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/widgets/rulesets/12331919":
					_ = json.NewEncoder(w).Encode(fixture.Ruleset)
				case "/repos/acme/widgets/rules/branches/main":
					_ = json.NewEncoder(w).Encode(fixture.MainRules)
				case "/repos/acme/widgets/branches/main/protection":
					w.WriteHeader(tc.protectionStatus)
					_, _ = fmt.Fprint(w, tc.protection)
				case "/repos/acme/widgets/contents/.github/workflows/ci.yaml":
					ref = r.URL.Query().Get("ref")
					_, _ = fmt.Fprint(w, contents)
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			record := filepath.Join(t.TempDir(), "record.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"required-set", "--repo", "acme/widgets", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
			if code != tc.code || !strings.Contains(stdout.String()+stderr.String(), tc.want) {
				t.Fatalf("exit=%d, want %d naming %q: stdout=%s stderr=%s", code, tc.code, tc.want, &stdout, &stderr)
			}
			if ref != "main" {
				t.Fatalf("ci.yaml read at ref %q, want main", ref)
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var recorded requiredSetRecord
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatal(err)
			}
			if tc.contents == "" && (recorded.CIWorkflow.SHA != sha || recorded.CIWorkflow.Ref != "main" || recorded.CIWorkflow.Text != fixture.CIWorkflow.Text) {
				t.Fatalf("record lost the ci.yaml it read: %+v", recorded.CIWorkflow)
			}
			if recorded.MainRules == nil || len(*recorded.MainRules) != len(*fixture.MainRules) {
				t.Fatalf("record lost main's rules: %+v", recorded.MainRules)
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

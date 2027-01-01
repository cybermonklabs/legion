package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cmd/merge-bot-check/internal/evidence"
)

const (
	ciBuildStep      = "Build and test"
	ciInventoryStep  = "Check test inventory against the comparison base"
	ciSelectionStep  = "Select affected targets with bazel-diff"
	ciOOMStep        = "Check for runner out-of-memory kills"
	ciSelectionStart = "success() || (!cancelled() && github.event_name == 'push' &&"
	ciSelectionEnd   = "github.ref == 'refs/heads/main' && steps.inventory.outcome == 'failure')"
)

func TestCurrentSingleJobInventory(t *testing.T) {
	t.Parallel()
	text := readRepositoryCIWorkflow(t)
	const (
		waitLine       = "      - wait: free-disk\n"
		oomLine        = "      - name: " + ciOOMStep + "\n"
		freeDiskLine   = "      - name: Free disk space\n"
		buildLine      = "      - name: " + ciBuildStep + "\n"
		inventoryLine  = "      - name: " + ciInventoryStep + "\n"
		selectionLine  = "      - name: " + ciSelectionStep + "\n"
		selectionIf    = "        if: >-\n          " + ciSelectionStart + "\n          " + ciSelectionEnd + "\n"
		selectionError = `step "Select affected targets with bazel-diff" must run on success or after a failed main inventory check`
		ignoresError   = "        continue-on-error: true\n"
		skipLine       = "        if: false\n"
	)
	for _, tc := range []struct {
		name, old, replacement string
		want                   []string
	}{
		{"wait_for_unstarted_step", waitLine, "      - wait: never-started\n", []string{`wait "never-started" has no earlier background step`}},
		{"missing_free_disk_wait", waitLine, "", []string{`ci has no wait for "free-disk"`}},
		{"oom_continues_on_error", oomLine, oomLine + ignoresError, []string{`step "Check for runner out-of-memory kills" continues on error`}},
		{"build_continues_on_error", buildLine, buildLine + ignoresError, []string{`step "Build and test" continues on error`}},
		{"build_skips_successful_runs", buildLine, buildLine + "        if: ${{ false }}\n", []string{`step "Build and test" must use the default success condition`}},
		{"inventory_continues_on_error", inventoryLine, inventoryLine + ignoresError, []string{`step "Check test inventory against the comparison base" continues on error`}},
		{"inventory_skips_successful_runs", inventoryLine, inventoryLine + skipLine, []string{`step "Check test inventory against the comparison base" must use the default success condition`}},
		{"selection_continues_on_error", selectionLine, selectionLine + ignoresError, []string{`step "Select affected targets with bazel-diff" continues on error`}},
		{"selection_skips_successful_runs", selectionIf, skipLine, []string{selectionError}},
		{"selection_recovers_on_another_branch", selectionIf, strings.Replace(selectionIf, "refs/heads/main", "refs/heads/other", 1), []string{selectionError}},
		{"selection_stops_after_inventory_failure", selectionIf, "", []string{selectionError}},
		{"renamed_build_step", buildLine, "      - name: Replacement build\n", []string{`ci has no step "Build and test"`}},
		{"added_executable_step", freeDiskLine, "      - name: Check something new\n        run: 'true'\n" + freeDiskLine, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if count := strings.Count(text, tc.old); count != 1 {
				t.Fatalf("control found %d occurrences of %q in ci.yaml, want one", count, tc.old)
			}
			changed := strings.Replace(text, tc.old, tc.replacement, 1)
			got := checkCurrentSingleJobInventory(t, changed)
			if len(got.unknown) != 0 || !slices.Equal(got.failures, tc.want) {
				t.Fatalf("inventory failures %q, unknown %q, want %q", got.failures, got.unknown, tc.want)
			}
			if len(got.failures) > 0 {
				t.Log(got.failures[0])
			}
		})
	}
	if t.Failed() {
		return
	}
	t.Run("intact", func(t *testing.T) {
		got := checkCurrentSingleJobInventory(t, text)
		if len(got.unknown) != 0 {
			t.Fatalf("UNKNOWN: %s", strings.Join(got.unknown, "\n"))
		}
		if len(got.failures) != 0 {
			t.Fatalf("FAIL: %s", strings.Join(got.failures, "\n"))
		}
	})
}

func checkCurrentSingleJobInventory(t *testing.T, text string) result {
	t.Helper()
	workflow, err := evidence.FromYAML(text)
	if err != nil {
		t.Fatal(err)
	}
	return evidenceVerdict(func(out *result) {
		steps := workflow.Field("jobs").Field("ci").Field("steps").Items(false, "ci has no steps")
		started := make(map[string]bool)
		requiredSteps := []string{ciInventoryStep, ciSelectionStep, ciBuildStep, ciOOMStep}
		seenSteps := make(map[string]bool, len(requiredSteps))
		var waitedForFreeDisk bool
		for _, step := range steps {
			if wait := step.Field("wait"); !wait.Missing() {
				id := wait.Text()
				if !step.Field("run").Missing() || !step.Field("uses").Missing() {
					out.fail("wait %q also declares run or uses", id)
					return
				}
				if !started[id] {
					out.fail("wait %q has no earlier background step", id)
					return
				}
				waitedForFreeDisk = waitedForFreeDisk || id == "free-disk"
				continue
			}
			if background := step.Field("background"); !background.Missing() && background.Boolean() {
				started[step.Field("id").Text()] = true
			}
			if name := step.Field("name").OptionalText(); slices.Contains(requiredSteps, name) {
				seenSteps[name] = true
				if tolerate := step.Field("continue-on-error"); !tolerate.Missing() && tolerate.Boolean() {
					out.fail("step %q continues on error", name)
					return
				}
				condition := step.Field("if")
				if name == ciSelectionStep {
					if condition.Missing() || !condition.IsText() || condition.Text() != ciSelectionStart+" "+ciSelectionEnd {
						out.fail("step %q must run on success or after a failed main inventory check", name)
						return
					}
				} else if name != ciOOMStep && !usesDefaultSuccessCondition(condition) {
					out.fail("step %q must use the default success condition", name)
					return
				}
			}
		}
		if !waitedForFreeDisk {
			out.fail(`ci has no wait for "free-disk"`)
		}
		for _, name := range requiredSteps {
			if !seenSteps[name] {
				out.fail("ci has no step %q", name)
			}
		}
	})
}

func usesDefaultSuccessCondition(condition evidence.Value) bool {
	if condition.Missing() {
		return true
	}
	if !condition.IsText() {
		return condition.Boolean()
	}
	text := strings.TrimSpace(condition.Text())
	const open, close = "${{", "}}"
	if strings.HasPrefix(text, open) && strings.HasSuffix(text, close) {
		text = strings.TrimSpace(text[len(open) : len(text)-len(close)])
	}
	return strings.EqualFold(text, "true") || strings.EqualFold(text, "success()")
}

func readRepositoryCIWorkflow(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".github", "workflows", "ci.yaml"))
	if err != nil {
		t.Fatalf("read the repository's ci.yaml (the test's data names //:.github/workflows/ci.yaml): %v", err)
	}
	return string(text)
}

const testDispatchApp int64 = 5341305

func editBefore(edit func(*ruleset)) func(*requiredSetRecord) {
	return func(r *requiredSetRecord) {
		var before ruleset
		if err := json.Unmarshal(r.Before, &before); err != nil {
			panic(err)
		}
		edit(&before)
		r.Before = rulesetJSON(before)
	}
}

func withBeforeCheck(name string, app int64) func(*requiredSetRecord) {
	return editBefore(func(before *ruleset) {
		for i, rule := range before.Rules {
			if rule.Type == "required_status_checks" {
				before.Rules[i].Parameters.RequiredChecks = append(rule.Parameters.RequiredChecks, requiredCheck{Context: name, IntegrationID: &app})
			}
		}
	})
}

func setMainParameter(kind, key string, value any) func(map[string]any) {
	return func(m map[string]any) {
		for _, rule := range m["main_rules"].([]any) {
			if rule := rule.(map[string]any); rule["type"] == kind {
				rule["parameters"].(map[string]any)[key] = value
			}
		}
	}
}

func rulesetJSON(rules ruleset) json.RawMessage {
	b, err := json.Marshal(rules)
	if err != nil {
		panic(err)
	}
	return b
}

func setParameter(field, kind, key string, value any) func(map[string]any) {
	return func(m map[string]any) {
		for _, rule := range m[field].(map[string]any)["rules"].([]any) {
			if rule := rule.(map[string]any); rule["type"] == kind {
				parameters := rule["parameters"].(map[string]any)
				if value == nil {
					delete(parameters, key)
				} else {
					parameters[key] = value
				}
			}
		}
	}
}

func editMainChecks(edit func([]requiredCheck) []requiredCheck) func(*requiredSetRecord) {
	return func(r *requiredSetRecord) {
		for i, rule := range *r.MainRules {
			if rule.Type == "required_status_checks" {
				(*r.MainRules)[i].Parameters.RequiredChecks = edit(rule.Parameters.RequiredChecks)
			}
		}
	}
}

func addMainCheck(name string, app int64) func(*requiredSetRecord) {
	return editMainChecks(func(checks []requiredCheck) []requiredCheck {
		return append(checks, requiredCheck{Context: name, IntegrationID: &app})
	})
}

func dropMainCheck(name string) func(*requiredSetRecord) {
	return editMainChecks(func(checks []requiredCheck) []requiredCheck {
		return slices.DeleteFunc(checks, func(check requiredCheck) bool { return check.Context == name })
	})
}

func both(edits ...func(*requiredSetRecord)) func(*requiredSetRecord) {
	return func(r *requiredSetRecord) {
		for _, edit := range edits {
			edit(r)
		}
	}
}

// Each recorded read of c-required-set's negative control in Verification v155, each under its
// profile, and the two profiles' passing reads.
func TestRequiredSetProfiles(t *testing.T) {
	t.Parallel()
	const (
		cutover    = "profile-cutover"
		rollback   = "profile-cutover-rollback"
		cutoverSet = "ci from App 15368, merge-bot from App 5341240, merge-window from App 5341240"
	)
	withMergeQueue := func(r *requiredSetRecord) {
		r.Ruleset.Rules = appendJSON(r.Ruleset.Rules, `{"type":"merge_queue","parameters":{"max_entries_to_build":5,"max_entries_to_merge":10,"grouping_strategy":"HEADGREEN","merge_method":"SQUASH","min_entries_to_merge":1,"min_entries_to_merge_wait_minutes":0,"check_response_timeout_minutes":180}}`)
		*r.MainRules = append(*r.MainRules, branchRule{Type: "merge_queue", RulesetID: cutoverRulesetID, SourceType: "Repository", Source: r.Repo})
	}
	beforeCheckFrom := func(name string, app int64) func(*requiredSetRecord) {
		return editBefore(func(before *ruleset) {
			for i := range before.Rules {
				for j := range before.Rules[i].Parameters.RequiredChecks {
					if check := &before.Rules[i].Parameters.RequiredChecks[j]; check.Context == name {
						check.IntegrationID = &app
					}
				}
			}
		})
	}
	emptyBypass := func(r *requiredSetRecord) { r.Ruleset.BypassActors = []bypassActor{} }
	requiresACheck := withProtection(`{"http_status":200,"required_status_checks":{"contexts":["ci"],"checks":[{"context":"ci","app_id":15368}]}}`)
	admin := bypassActor{new(int64(5)), "RepositoryRole", "always"}
	for _, tc := range []struct {
		name, base string
		edit       func(*requiredSetRecord)
		raw        func(map[string]any)
		code       int
		fault      string
	}{
		{"cutover", cutover, nil, nil, 0, "ci: ci from App 15368"},
		{"cutover-rollback", rollback, nil, nil, 0, "ci: ci from App 15368"},
		{"cutover-keeps-dispatch-verification", cutover, both(withCheck("Dispatch verification", testDispatchApp), withBeforeCheck("Dispatch verification", testDispatchApp)), nil, 0, ""},
		{"cutover-rollback-keeps-dispatch-verification", rollback, both(withCheck("Dispatch verification", testDispatchApp), withBeforeCheck("Dispatch verification", testDispatchApp)), nil, 0, ""},
		{"main-lists-the-required-checks-in-another-order", cutover, editMainChecks(func(checks []requiredCheck) []requiredCheck { slices.Reverse(checks); return checks }), nil, 0, ""},

		{"ci-missing-after-the-cutover", cutover, withoutCheck("ci"), nil, 1, "ruleset lacks required check ci"},
		{"ci-missing-on-main-after-the-cutover", cutover, dropMainCheck("ci"), nil, 1, "main lacks required check ci"},
		{"ci-replaced-by-the-rollback", rollback, both(withoutCheck("ci"), withCheck("lint", githubActionsAppID)), nil, 1, "ruleset lacks required check ci"},
		{"ci-from-another-app-after-the-cutover", cutover, checkFrom("ci", new(legionAppID)), nil, 1, "ruleset accepts ci from App 5341240, not App 15368"},

		{"merge-bot-missing", cutover, withoutCheck("merge-bot"), nil, 1, "ruleset lacks required check merge-bot"},
		{"merge-window-missing", cutover, withoutCheck("merge-window"), nil, 1, "ruleset lacks required check merge-window"},
		{"merge-window-missing-on-main", cutover, dropMainCheck("merge-window"), nil, 1, "main lacks required check merge-window"},
		{"merge-bot-from-another-app", cutover, checkFrom("merge-bot", new(githubActionsAppID)), nil, 1, "ruleset accepts merge-bot from App 15368, not App 5341240"},
		{"merge-window-from-another-app", cutover, checkFrom("merge-window", new(testDispatchApp)), nil, 1, "ruleset accepts merge-window from App 5341305, not App 5341240"},
		{"merge-bot-from-any-app", cutover, checkFrom("merge-bot", nil), nil, 1, "ruleset accepts merge-bot from any App, not only App 5341240"},
		{"merge-window-from-any-app", cutover, checkFrom("merge-window", nil), nil, 1, "ruleset accepts merge-window from any App, not only App 5341240"},
		{"merge-bot-also-from-another-app", cutover, withCheck("merge-bot", githubActionsAppID), nil, 1, "ruleset accepts merge-bot from App 15368, not App 5341240"},
		{"merge-bot-from-app-0", cutover, checkFrom("merge-bot", new(int64(0))), nil, 1, "ruleset accepts merge-bot from App 0, not App 5341240"},
		{"merge-bot-kept-by-the-rollback", rollback, withCheck("merge-bot", legionAppID), nil, 1, "ruleset requires merge-bot, which the profile cutover-rollback removes"},
		{"merge-window-kept-by-the-rollback", rollback, withCheck("merge-window", legionAppID), nil, 1, "ruleset requires merge-window, which the profile cutover-rollback removes"},
		{"merge-bot-kept-on-main-by-the-rollback", rollback, addMainCheck("merge-bot", legionAppID), nil, 1, "main requires merge-bot, which the profile cutover-rollback removes"},

		{"merge-queue-rule-after-the-cutover", cutover, withMergeQueue, nil, 1, "ruleset 12331919 has a merge_queue rule"},
		{"merge-queue-rule-after-the-rollback", rollback, withMergeQueue, nil, 1, "ruleset 12331919 has a merge_queue rule"},
		{"merge-queue-rule-on-main-from-another-ruleset", cutover, func(r *requiredSetRecord) {
			*r.MainRules = append(*r.MainRules, branchRule{Type: "merge_queue", RulesetID: 99, SourceType: "Repository", Source: r.Repo})
		}, nil, 1, "main has a merge_queue rule from ruleset 99"},

		{"merge-method-other-than-squash", cutover, nil, setParameter("ruleset", "pull_request", "allowed_merge_methods", []any{"squash", "rebase"}), 1, "ruleset 12331919 allows merge method rebase, not squash alone"},
		{"merge-method-other-than-squash-after-the-rollback", rollback, nil, setParameter("ruleset", "pull_request", "allowed_merge_methods", []any{"merge"}), 1, "ruleset 12331919 allows merge method merge, not squash alone"},

		{"bypass-list-empty", cutover, emptyBypass, nil, 1, "ruleset has 0 bypass actors, not exactly one"},
		{"bypass-list-empty-after-the-rollback", rollback, emptyBypass, nil, 1, "ruleset has 0 bypass actors, not exactly one"},
		{"bypass-list-names-another-actor", cutover, withBypass(admin, bypassActor{new(legionAppID), "Integration", "always"}), nil, 1, `ruleset bypass actor Integration 5341240 in mode "always" is not RepositoryRole 5 in mode "always"`},
		{"bypass-list-names-another-actor-alone", rollback, withBypass(bypassActor{new(int64(1)), "OrganizationAdmin", "always"}), nil, 1, `ruleset bypass actor OrganizationAdmin 1 in mode "always" is not RepositoryRole 5 in mode "always"`},
		{"bypass-list-names-the-admin-twice", cutover, withBypass(admin, admin), nil, 1, "ruleset has 2 bypass actors, not exactly one"},
		{"bypass-admin-in-mode-pull-request", cutover, withBypass(bypassActor{new(int64(5)), "RepositoryRole", "pull_request"}), nil, 1, `ruleset bypass actor RepositoryRole 5 in mode "pull_request" is not RepositoryRole 5 in mode "always"`},

		{"classic-protection-requires-a-check", cutover, requiresACheck, nil, 1, "main's classic branch protection requires status checks ci"},
		{"classic-protection-requires-a-check-after-the-rollback", rollback, requiresACheck, nil, 1, "main's classic branch protection requires status checks ci"},

		{"a-pull-request-parameter-changed-since-the-record", cutover, nil, setParameter("before", "pull_request", "dismiss_stale_reviews_on_push", true), 1, "ruleset 12331919's pull_request rule differs between ruleset.rules[3].parameters.dismiss_stale_reviews_on_push and before.rules[3].parameters.dismiss_stale_reviews_on_push"},
		{"a-pull-request-parameter-the-check-names-no-field-for", cutover, nil, setParameter("ruleset", "pull_request", "require_extra_approval_for_unattributed_changes", false), 1, "pull_request rule differs between ruleset.rules[3].parameters.require_extra_approval_for_unattributed_changes and before.rules[3].parameters.require_extra_approval_for_unattributed_changes"},
		{"a-nested-pull-request-parameter", rollback, nil, setParameter("ruleset", "pull_request", "dismissal_restriction", map[string]any{"enabled": true, "allowed_actors": []any{}}), 1, "pull_request rule differs between ruleset.rules[3].parameters.dismissal_restriction.enabled and before.rules[3].parameters.dismissal_restriction.enabled"},
		{"the-approving-review-count-changed", cutover, nil, setParameter("ruleset", "pull_request", "required_approving_review_count", 2), 1, "pull_request rule differs between ruleset.rules[3].parameters.required_approving_review_count and before.rules[3].parameters.required_approving_review_count"},
		{"code-owner-review-turned-off-by-the-write", cutover, nil, setParameter("ruleset", "pull_request", "require_code_owner_review", false), 1, "pull_request rule differs between ruleset.rules[3].parameters.require_code_owner_review and before.rules[3].parameters.require_code_owner_review"},
		{"last-push-approval-turned-on-by-the-write", rollback, nil, setParameter("ruleset", "pull_request", "require_last_push_approval", true), 1, "pull_request rule differs between ruleset.rules[3].parameters.require_last_push_approval and before.rules[3].parameters.require_last_push_approval"},
		{"strict-policy-turned-on-by-the-write", cutover, nil, setParameter("ruleset", "required_status_checks", "strict_required_status_checks_policy", true), 1, "required_status_checks rule differs between ruleset.rules[4].parameters.strict_required_status_checks_policy and before.rules[4].parameters.strict_required_status_checks_policy"},
		{"a-required-checks-parameter-changed", rollback, nil, setParameter("ruleset", "required_status_checks", "do_not_enforce_on_create", true), 1, "required_status_checks rule differs between ruleset.rules[4].parameters.do_not_enforce_on_create and before.rules[4].parameters.do_not_enforce_on_create"},
		{"the-deletion-rule-removed-by-the-write", cutover, withoutRule("deletion"), nil, 1, "ruleset 12331919 has 0 deletion rules, and the --before record has 1"},
		{"the-non-fast-forward-rule-removed-by-the-write", rollback, withoutRule("non_fast_forward"), nil, 1, "ruleset 12331919 has 0 non_fast_forward rules, and the --before record has 1"},
		{"the-linear-history-rule-removed-by-the-write", cutover, withoutRule("required_linear_history"), nil, 1, "ruleset 12331919 has no required_linear_history rule"},
		{"a-rule-added-since-the-record", cutover, func(r *requiredSetRecord) {
			r.Ruleset.Rules = append(r.Ruleset.Rules, rulesetEntry{Type: "creation"})
		}, nil, 1, "ruleset 12331919 has 1 creation rules, and the --before record has 0"},
		{"another-check-added-by-the-cutover", cutover, withCheck("lint", githubActionsAppID), nil, 1, "ruleset 12331919 requires ci from App 15368, lint from App 15368, merge-bot from App 5341240, merge-window from App 5341240; from the --before record's ci from App 15368, the profile cutover allows exactly " + cutoverSet},
		{"another-check-added-by-the-rollback", rollback, withCheck("lint", githubActionsAppID), nil, 1, "the profile cutover-rollback allows exactly ci from App 15368"},
		{"dispatch-verification-added-by-the-write", cutover, withCheck("Dispatch verification", testDispatchApp), nil, 1, "the profile cutover allows exactly " + cutoverSet},
		{"dispatch-verification-dropped-by-the-write", cutover, withBeforeCheck("Dispatch verification", testDispatchApp), nil, 1, "ruleset 12331919 requires " + cutoverSet + "; from the --before record's Dispatch verification from App 5341305, ci from App 15368, the profile cutover allows exactly Dispatch verification from App 5341305, " + cutoverSet},
		{"dispatch-verification-moved-to-another-app", rollback, both(withCheck("Dispatch verification", legionAppID), withBeforeCheck("Dispatch verification", testDispatchApp)), nil, 1, "the profile cutover-rollback allows exactly Dispatch verification from App 5341305, ci from App 15368"},
		{"conditions-changed-after-the-record", cutover, nil, func(m map[string]any) {
			include := m["ruleset"].(map[string]any)["conditions"].(map[string]any)["ref_name"].(map[string]any)
			include["include"] = append(include["include"].([]any), "refs/heads/staging")
		}, 1, "ruleset 12331919 has conditions that differ between ruleset.conditions.ref_name.include and before.conditions.ref_name.include"},
		{"name-changed-after-the-record", cutover, func(r *requiredSetRecord) { r.Ruleset.Name = "main-renamed" }, nil, 1, `ruleset 12331919 has name "main-renamed", and the --before record has "main"`},
		{"enforcement-changed-after-the-record", rollback, func(r *requiredSetRecord) { r.Ruleset.Enforcement = "evaluate" }, nil, 1, `ruleset 12331919 has enforcement "evaluate", and the --before record has "active"`},
		{"bypass-list-changed-by-the-write", cutover, editBefore(func(before *ruleset) {
			before.BypassActors = append(before.BypassActors, bypassActor{new(int64(7)), "Team", "always"})
		}), nil, 1, "ruleset 12331919's bypass_actors are [RepositoryRole 5 in mode always], and the --before record's are [RepositoryRole 5 in mode always; Team 7 in mode always]"},
		{"a-record-with-an-empty-bypass-list", cutover, editBefore(func(before *ruleset) { before.BypassActors = []bypassActor{} }), nil, 1, "ruleset 12331919's bypass_actors are [RepositoryRole 5 in mode always], and the --before record's are []"},
		{"main-has-a-pull-request-rule-from-another-ruleset", cutover, func(r *requiredSetRecord) {
			*r.MainRules = appendJSON(*r.MainRules, `{"type":"pull_request","ruleset_id":99,"ruleset_source_type":"Repository","ruleset_source":"cybermonklabs/legion","parameters":{"required_approving_review_count":0,"require_code_owner_review":false,"allowed_merge_methods":["merge"]}}`)
		}, nil, 1, "main has a pull_request rule from ruleset 99, not only rules from ruleset 12331919"},
		{"main-holds-only-the-required-checks-rule", cutover, func(r *requiredSetRecord) {
			*r.MainRules = slices.DeleteFunc(*r.MainRules, func(rule branchRule) bool { return rule.Type != "required_status_checks" })
		}, nil, 1, "main holds 0 deletion rules from ruleset 12331919, and the ruleset has 1, so GitHub does not apply the ruleset to main as recorded"},
		{"main-pull-request-parameter-differs", cutover, nil, setMainParameter("pull_request", "dismiss_stale_reviews_on_push", true), 1, "main's pull_request rule from ruleset 12331919 differs between main_rules[3].parameters.dismiss_stale_reviews_on_push and ruleset.rules[3].parameters.dismiss_stale_reviews_on_push"},

		{"a-post-cutover-ruleset-as-the-record", cutover, func(r *requiredSetRecord) { r.Before = rulesetJSON(r.Ruleset) }, nil, 1, "the --before record already requires merge-bot, so it is not the ruleset before the profile cutover adds it"},
		{"a-pre-cutover-ruleset-as-the-rollback-record", rollback, func(r *requiredSetRecord) { r.Before = rulesetJSON(r.Ruleset) }, nil, 1, "the --before record lacks required check merge-bot"},
		{"a-rollback-record-whose-merge-window-takes-another-app", rollback, beforeCheckFrom("merge-window", githubActionsAppID), nil, 1, "the --before record accepts merge-window from App 15368, not App 5341240"},

		{"a-read-that-github-refused", cutover, nil, func(m map[string]any) {
			m["read_error"] = "GitHub GET /repos/cybermonklabs/legion/rulesets/12331919: HTTP 403"
		}, 3, "UNKNOWN: GitHub GET /repos/cybermonklabs/legion/rulesets/12331919: HTTP 403"},
		{"classic-protection-refused", cutover, withProtection(`{"http_status":403,"message":"Resource not accessible by integration"}`), nil, 3, "main's classic branch protection is unreadable: HTTP 403"},
		{"a-record-whose-ci-comes-from-another-app", cutover, beforeCheckFrom("ci", 902), nil, 1, "the --before record accepts ci from App 902, not App 15368"},
		{"a-record-of-another-ruleset", cutover, nil, func(m map[string]any) { m["before"].(map[string]any)["id"] = 99 }, 3, "before.id: the --before record holds ruleset 99, not 12331919"},
		{"no-record", cutover, func(r *requiredSetRecord) { r.Before = nil }, nil, 3, "the record holds no --before record of ruleset 12331919"},
		{"a-record-that-is-not-a-ruleset", cutover, func(r *requiredSetRecord) { r.Before = json.RawMessage(`[1]`) }, nil, 3, `"before" is not an object`},
		{"a-record-with-no-rules", cutover, editBefore(func(before *ruleset) { before.Rules = []rulesetEntry{} }), nil, 3, "the --before record of ruleset 12331919 enumerated no rules"},
		{"target-changed-after-the-record", cutover, func(r *requiredSetRecord) { r.Ruleset.Target = "tag" }, nil, 3, `ruleset.target is "tag"`},
		{"a-record-with-no-bypass-list", cutover, nil, func(m map[string]any) { delete(m["before"].(map[string]any), "bypass_actors") }, 3, "before.bypass_actors"},
		{"a-record-with-an-empty-required-check-list", cutover, nil, setParameter("before", "required_status_checks", "required_status_checks", []any{}), 3, "before.rules[4].parameters.required_status_checks"},
		{"bypass-null", cutover, func(r *requiredSetRecord) { r.Ruleset.BypassActors = nil }, nil, 3, "ruleset.bypass_actors"},
		{"bypass-absent", cutover, nil, withoutRulesetKey("bypass_actors"), 3, "ruleset.bypass_actors"},
		{"conditions-unread-in-both-reads", cutover, nil, func(m map[string]any) {
			delete(m["ruleset"].(map[string]any), "conditions")
			delete(m["before"].(map[string]any), "conditions")
		}, 3, "ruleset 12331919's conditions are unread"},
		{"a-record-with-no-conditions", cutover, nil, func(m map[string]any) { delete(m["before"].(map[string]any), "conditions") }, 3,
			"the --before record holds no conditions"},
		{"a-removed-profile", cutover, func(r *requiredSetRecord) { r.Profile = "trigger-removed" }, nil, 3, `the record names the profile "trigger-removed", not one of cutover, cutover-rollback`},
		{"another-removed-profile", rollback, func(r *requiredSetRecord) { r.Profile = "cutover-rollback-unwritten" }, nil, 3, `the record names the profile "cutover-rollback-unwritten", not one of cutover, cutover-rollback`},
		{"no-profile", cutover, func(r *requiredSetRecord) { r.Profile = "" }, nil, 3, "recording is missing profile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[requiredSetRecord](t, "required-set", tc.base)
			if tc.edit != nil {
				tc.edit(&r)
			}
			code, text := runRequiredSet(t, r, tc.raw)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
		})
	}
}

func TestRequiredSetProfileArguments(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	before := filepath.Join(dir, "before.json")
	if err := os.WriteFile(before, []byte(`{"id":12331919}`), 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join("testdata", "required-set", "profile-cutover.json")
	type argumentCase struct {
		name  string
		args  []string
		fault string
	}
	// The line ends after the second profile: no other profile follows it.
	const twoProfiles = "--profile must be one of cutover, cutover-rollback\n"
	cases := []argumentCase{
		{"no profile", []string{"--before", before}, twoProfiles},
		{"an unknown profile", []string{"--profile", "stage", "--before", before}, twoProfiles},
		{"the removed profile trigger-removed", []string{"--profile", "trigger-removed", "--before", before}, twoProfiles},
		{"the removed profile cutover-rollback-unwritten", []string{"--profile", "cutover-rollback-unwritten", "--before", before}, twoProfiles},
		{"no record taken before the write", []string{"--profile", "cutover"}, "--before must name the ruleset JSON taken before the write"},
		{"a profile beside a recorded input", []string{"--from-file", record, "--profile", "cutover"}, "the record names its own"},
		{"a record beside a recorded input", []string{"--from-file", record, "--before", before}, "the record names its own"},
	}
	for _, removed := range []string{"workflow", "before-taken", "rollback-started", "ci-job", "merge-bot-check", "ref-prefix"} {
		cases = append(cases, argumentCase{"the removed flag --" + removed, []string{"--profile", "cutover", "--before", before, "--" + removed, "x"}, "flag provided but not defined: -" + removed})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			args := append([]string{"required-set", "--repo", "acme/widgets", "--github-api", "http://127.0.0.1:1"}, legionRequiredSetFlags()...)
			code := run(t.Context(), append(args, tc.args...), &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), tc.fault) {
				t.Fatalf("exit=%d, want 2 naming %q: stdout=%s stderr=%s", code, tc.fault, &stdout, &stderr)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestRequiredSetHelpNamesTheTwoProfilesAndTheKeptFlags(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"required-set", "--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("help exit = %d: %s%s", code, &stdout, &stderr)
	}
	help := stdout.String() + stderr.String()
	for _, want := range []string{
		"cutover:", "cutover-rollback:", "one of cutover, cutover-rollback", "merge-bot", "merge-window",
		"-repo", "-profile", "-before", "-ci-app-id", "-ci-check", "-merge-bot-app-id", "-window-app-id", "-window-check", "-ruleset-id", "-branch", "-from-file",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("required-set help does not name %q:\n%s", want, help)
		}
	}
	for _, gone := range []string{
		"trigger-removed", "cutover-rollback-unwritten", "DISPATCH_APP_ID",
		"-workflow", "-before-taken", "-rollback-started", "-ci-job", "-merge-bot-check", "-ref-prefix",
	} {
		if strings.Contains(help, gone) {
			t.Errorf("required-set help names %q, which v155 removed:\n%s", gone, help)
		}
	}
}

// legionRequiredSetServer answers the reads of a live required-set run from a fixture of
// cybermonklabs/legion, and refuses the read of the path refuse with HTTP 403.
func legionRequiredSetServer(t *testing.T, fixture requiredSetRecord, refuse string) *httptest.Server {
	t.Helper()
	const repoPath = "/repos/cybermonklabs/legion"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == refuse {
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case repoPath:
			_, _ = fmt.Fprint(w, `{"full_name":"cybermonklabs/legion","default_branch":"main"}`)
		case repoPath + "/rulesets/12331919":
			_ = json.NewEncoder(w).Encode(fixture.Ruleset)
		case repoPath + "/rules/branches/main":
			_ = json.NewEncoder(w).Encode(fixture.MainRules)
		case repoPath + "/branches/main/protection":
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"message":"Branch not protected","status":"404"}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// The run line of c-required-set in Verification v177 passes --repo, --profile, --before,
// --merge-bot-app-id, --window-app-id and --ci-app-id alone: the ruleset comes from the --before
// record, the branch from GitHub's default branch and the window's check is merge-window by
// default. A read GitHub refuses is UNKNOWN, live and in replay.
func TestRequiredSetV155RunLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, profile, fixture, refuse string
		code                           int
		want                           string
	}{
		{"cutover", "cutover", "profile-cutover", "", 0, "PASS: required-set"},
		{"cutover-rollback", "cutover-rollback", "profile-cutover-rollback", "", 0, "PASS: required-set"},
		{"cutover with the ruleset read refused", "cutover", "profile-cutover", "/repos/cybermonklabs/legion/rulesets/12331919", 3,
			"UNKNOWN: GitHub GET /repos/cybermonklabs/legion/rulesets/12331919: HTTP 403"},
		{"cutover-rollback with the branch rules read refused", "cutover-rollback", "profile-cutover-rollback", "/repos/cybermonklabs/legion/rules/branches/main", 3,
			"UNKNOWN: GitHub GET /repos/cybermonklabs/legion/rules/branches/main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture := readFixture[requiredSetRecord](t, "required-set", tc.fixture)
			server := legionRequiredSetServer(t, fixture, tc.refuse)
			dir := t.TempDir()
			before, record := filepath.Join(dir, "before.json"), filepath.Join(dir, "record.json")
			if err := os.WriteFile(before, fixture.Before, 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"required-set", "--repo", "cybermonklabs/legion", "--profile", tc.profile, "--before", before,
				"--merge-bot-app-id", "5341240", "--window-app-id", "5341240", "--ci-app-id", "15368", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
			checkResult(t, fixtureCase{"live", tc.code, tc.want}, code, stdout.String()+stderr.String())
			stdout.Reset()
			stderr.Reset()
			code = run(t.Context(), []string{"required-set", "--from-file", record}, &stdout, &stderr)
			checkResult(t, fixtureCase{"replay", tc.code, tc.want}, code, stdout.String()+stderr.String())
		})
	}
}

// v155 names no Dispatch verification, so a live run reads no DISPATCH_APP_ID and its record
// holds no Dispatch App.
func TestRequiredSetReadsNoDispatchApp(t *testing.T) {
	t.Setenv("DISPATCH_APP_ID", "Dispatch")
	fixture := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
	server := legionRequiredSetServer(t, fixture, "")
	dir := t.TempDir()
	before, record := filepath.Join(dir, "before.json"), filepath.Join(dir, "record.json")
	if err := os.WriteFile(before, fixture.Before, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"required-set", "--repo", "cybermonklabs/legion", "--profile", "cutover", "--before", before,
		"--merge-bot-app-id", "5341240", "--window-app-id", "5341240", "--ci-app-id", "15368", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
	checkResult(t, fixtureCase{"DISPATCH_APP_ID=Dispatch", 0, "PASS: required-set"}, code, stdout.String()+stderr.String())
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if app, found := fields["dispatch_app_id"]; found {
		t.Fatalf("the record holds dispatch_app_id %s", app)
	}
}

const mergeOrderCheck = "Legion merge order"

// windowTarget records the window's App and check in a record's target, as a live run with
// --window-app-id and --window-check records them.
func windowTarget(app int64, check string) func(map[string]any) {
	return func(m map[string]any) {
		target := m["target"].(map[string]any)
		target["window_app_id"] = app
		target["window_check"] = check
	}
}

func renameCheck(from, to string) func(*requiredSetRecord) {
	return editChecks(func(checks []requiredCheck) []requiredCheck {
		for i := range checks {
			if checks[i].Context == from {
				checks[i].Context = to
			}
		}
		return checks
	})
}

func beforeCheckApp(name string, app int64) func(*requiredSetRecord) {
	return editBefore(func(before *ruleset) {
		for i := range before.Rules {
			for j := range before.Rules[i].Parameters.RequiredChecks {
				if check := &before.Rules[i].Parameters.RequiredChecks[j]; check.Context == name {
					check.IntegrationID = &app
				}
			}
		}
	})
}

// Verification v177's c-required-set takes merge-bot from the App of the broker profile that posts
// it and merge-window from the App that Dispatch posts it with, each from the deployment's
// settings. The window's check is the one --window-check names: merge-window until the window's
// writer switch, then Legion merge order.
func TestRequiredSetTakesTheWindowCheckFromItsOwnApp(t *testing.T) {
	t.Parallel()
	const (
		cutover  = "profile-cutover"
		rollback = "profile-cutover-rollback"
	)
	window := windowTarget(testDispatchApp, "merge-window")
	order := windowTarget(testDispatchApp, mergeOrderCheck)
	for _, tc := range []struct {
		name, base string
		edit       func(*requiredSetRecord)
		raw        func(map[string]any)
		code       int
		fault      string
	}{
		{"cutover with each check from its App", cutover, checkFrom("merge-window", new(testDispatchApp)), window, 0,
			"expected Apps: --ci-app-id=15368 --merge-bot-app-id=5341240 --window-app-id=5341305"},
		{"cutover names the window's check", cutover, checkFrom("merge-window", new(testDispatchApp)), window, 0, "window check: merge-window"},
		{"merge-window from the merge-bot App", cutover, nil, window, 1, "ruleset accepts merge-window from App 5341240, not App 5341305"},
		{"merge-bot from the window's App", cutover, both(checkFrom("merge-window", new(testDispatchApp)), checkFrom("merge-bot", new(testDispatchApp))), window, 1,
			"ruleset accepts merge-bot from App 5341305, not App 5341240"},
		{"the two Apps swapped", cutover, checkFrom("merge-bot", new(testDispatchApp)), window, 1,
			"FAIL: ruleset accepts merge-bot from App 5341305, not App 5341240\nFAIL: ruleset accepts merge-window from App 5341240, not App 5341305"},
		{"Legion merge order in the place of merge-window", cutover, both(renameCheck("merge-window", mergeOrderCheck), checkFrom(mergeOrderCheck, new(testDispatchApp))), window, 1,
			"ruleset lacks required check merge-window"},
		{"after the writer switch, Legion merge order", cutover, both(renameCheck("merge-window", mergeOrderCheck), checkFrom(mergeOrderCheck, new(testDispatchApp))), order, 0,
			"PASS: required-set"},
		{"after the writer switch, merge-window in its place", cutover, checkFrom("merge-window", new(testDispatchApp)), order, 1,
			"ruleset lacks required check Legion merge order"},
		{"after the writer switch, Legion merge order from the merge-bot App", cutover, renameCheck("merge-window", mergeOrderCheck), order, 1,
			"ruleset accepts Legion merge order from App 5341240, not App 5341305"},
		{"rollback of each check from its App", rollback, beforeCheckApp("merge-window", testDispatchApp), window, 0, "PASS: required-set"},
		{"rollback record whose merge-window takes the merge-bot App", rollback, nil, window, 1,
			"the --before record accepts merge-window from App 5341240, not App 5341305"},
		{"rollback that keeps the window's check", rollback, both(beforeCheckApp("merge-window", testDispatchApp), withCheck("merge-window", testDispatchApp)), window, 1,
			"ruleset requires merge-window, which the profile cutover-rollback removes"},
		{"a record with no window App", cutover, nil, func(m map[string]any) { delete(m["target"].(map[string]any), "window_app_id") }, 3,
			"UNKNOWN: recording is missing target.window_app_id"},
		{"a record with no window check", cutover, nil, func(m map[string]any) { delete(m["target"].(map[string]any), "window_check") }, 3,
			"UNKNOWN: recording is missing target.window_check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[requiredSetRecord](t, "required-set", tc.base)
			if tc.edit != nil {
				tc.edit(&r)
			}
			code, text := runRequiredSet(t, r, tc.raw)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
		})
	}
}

// A replay compares --window-app-id and --window-check with the record, and refuses a value no
// record can hold.
func TestRequiredSetReplayComparesTheWindowSettings(t *testing.T) {
	t.Parallel()
	fixture := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
	checkFrom("merge-window", new(testDispatchApp))(&fixture)
	fixture.Target = &requiredSetTarget{RulesetID: 12331919, Branch: "main", CIAppID: githubActionsAppID, CICheck: "ci", MergeBotAppID: legionAppID}
	window := windowTarget(testDispatchApp, "merge-window")
	for _, tc := range []struct {
		flags []string
		code  int
		want  string
	}{
		{[]string{"--window-app-id", "5341305", "--window-check", "merge-window"}, 0, "PASS: required-set"},
		{[]string{"--window-app-id", "5341240"}, 3, `UNKNOWN: --window-app-id="5341240" differs from recorded "5341305"`},
		{[]string{"--window-check", mergeOrderCheck}, 3, `UNKNOWN: --window-check="Legion merge order" differs from recorded "merge-window"`},
	} {
		t.Run(strings.Join(tc.flags, " "), func(t *testing.T) {
			code, text := replayRequiredSet(t, fixture, window, tc.flags...)
			checkResult(t, fixtureCase{"replay", tc.code, tc.want}, code, text)
		})
	}
	for _, arg := range []string{"--window-app-id=0", "--window-check="} {
		t.Run(arg, func(t *testing.T) {
			name, _, _ := strings.Cut(arg, "=")
			code, text := replayRequiredSet(t, fixture, window, arg)
			checkReplayUsage(t, name, code, text)
		})
	}
}

func TestRequiredSetWindowArguments(t *testing.T) {
	t.Parallel()
	before := filepath.Join(t.TempDir(), "before.json")
	if err := os.WriteFile(before, []byte(`{"id":12331919}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		args  []string
		fault string
	}{
		{"no window App", nil, "--window-app-id must be a positive GitHub App ID"},
		{"window App 0", []string{"--window-app-id", "0"}, "--window-app-id must be a positive GitHub App ID"},
		{"an empty window check", []string{"--window-app-id", "5341305", "--window-check="}, "--window-check must name the window's check"},
		{"the window check named merge-bot", []string{"--window-app-id", "5341305", "--window-check", "merge-bot"}, "--window-check names merge-bot"},
		{"ci named as the window check", []string{"--window-app-id", "5341305", "--window-check", mergeOrderCheck, "--ci-check", mergeOrderCheck},
			"--ci-check names Legion merge order"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			args := []string{"required-set", "--repo", "acme/widgets", "--github-api", "http://127.0.0.1:1", "--profile", "cutover", "--before", before,
				"--ruleset-id", "12331919", "--branch", "main", "--ci-app-id", "15368", "--merge-bot-app-id", "5341240"}
			code := run(t.Context(), append(args, tc.args...), &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), tc.fault) {
				t.Fatalf("exit=%d, want 2 naming %q: stdout=%s stderr=%s", code, tc.fault, &stdout, &stderr)
			}
		})
	}
}

// A recorded round trip: the cutover's write and then its rollback, each read live with
// --window-check merge-window and the two Apps, merge-bot from 5341240 and merge-window from
// 5341305. The rollback's --before record is the ruleset the cutover's run read, and the rollback
// puts back the ruleset from before the cutover.
func TestRequiredSetRoundTripWithTheWindowApp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	apps := []string{"--ci-app-id", "15368", "--merge-bot-app-id", "5341240", "--window-app-id", "5341305", "--window-check", "merge-window"}
	stage := func(name, profile string, fixture requiredSetRecord, before []byte) []byte {
		t.Helper()
		server := legionRequiredSetServer(t, fixture, "")
		beforePath, record := filepath.Join(dir, name+"-before.json"), filepath.Join(dir, name+".json")
		if err := os.WriteFile(beforePath, before, 0o600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		args := append([]string{"required-set", "--repo", "cybermonklabs/legion", "--profile", profile, "--before", beforePath,
			"--github-api", server.URL, "--record", record}, apps...)
		code := run(t.Context(), args, &stdout, &stderr)
		checkResult(t, fixtureCase{name + " live", 0, "PASS: required-set"}, code, stdout.String()+stderr.String())
		stdout.Reset()
		stderr.Reset()
		code = run(t.Context(), []string{"required-set", "--from-file", record}, &stdout, &stderr)
		checkResult(t, fixtureCase{name + " replay", 0, "PASS: required-set"}, code, stdout.String()+stderr.String())
		var saved struct {
			Ruleset json.RawMessage `json:"ruleset"`
		}
		data, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &saved); err != nil {
			t.Fatal(err)
		}
		return saved.Ruleset
	}
	cut := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
	checkFrom("merge-window", new(testDispatchApp))(&cut)
	afterCutover := stage("cutover", "cutover", cut, cut.Before)

	back := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
	var pre ruleset
	if err := json.Unmarshal(back.Before, &pre); err != nil {
		t.Fatal(err)
	}
	back.Ruleset = pre
	both(dropMainCheck("merge-bot"), dropMainCheck("merge-window"))(&back)
	stage("rollback", "cutover-rollback", back, afterCutover)
}

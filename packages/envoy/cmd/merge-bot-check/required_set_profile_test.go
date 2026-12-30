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
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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
		record := readFixture[requiredSetRecord](t, "required-set", "cutover-base")
		withCI(text)(&record)
		code, output := runRequiredSet(t, record, nil)
		checkResult(t, fixtureCase{code: 0}, code, output)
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

func withDispatchApp(app *int64) func(*requiredSetRecord) {
	return func(r *requiredSetRecord) { r.DispatchAppID = app }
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

// Each recorded read of c-required-set's negative control, each under its profile, and the four
// profiles' passing reads.
func TestRequiredSetProfiles(t *testing.T) {
	t.Parallel()
	const (
		cutover    = "profile-cutover"
		removed    = "profile-trigger-removed"
		rollback   = "profile-cutover-rollback"
		unwritten  = "profile-cutover-rollback-unwritten"
		triggered  = stagingOn + ciJobs + "\n"
		untriggerd = "on:\n  pull_request:\n" + ciJobs + "\n"
	)
	later := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, base string
		edit       func(*requiredSetRecord)
		raw        func(map[string]any)
		code       int
		fault      string
	}{
		{"cutover", cutover, nil, nil, 0, ""},
		{"trigger-removed", removed, nil, nil, 0, ""},
		{"cutover-rollback", rollback, nil, nil, 0, ""},
		{"cutover-rollback-unwritten", unwritten, nil, nil, 0, ""},
		{"cutover-with-dispatch-verification", cutover, both(withCheck("Dispatch verification", testDispatchApp), withBeforeCheck("Dispatch verification", testDispatchApp)), nil, 0, ""},
		{"cutover-rollback-with-dispatch-verification", rollback, both(withCheck("Dispatch verification", testDispatchApp), withBeforeCheck("Dispatch verification", testDispatchApp)), nil, 0, ""},

		{"cutover-requires-ci-beside-merge-bot", cutover, withCheck("ci", githubActionsAppID), nil, 1, "ruleset has extra required check ci"},
		{"cutover-requires-ci-in-place-of-merge-bot", cutover, both(withoutCheck("merge-bot"), withCheck("ci", githubActionsAppID)), nil, 1, "ruleset lacks required check merge-bot"},
		{"trigger-removed-requires-ci", removed, withCheck("ci", githubActionsAppID), nil, 1, "ruleset has extra required check ci"},
		{"cutover-rollback-requires-merge-bot", rollback, withCheck("merge-bot", legionAppID), nil, 1, "ruleset has extra required check merge-bot"},
		{"cutover-rollback-lacks-ci", rollback, both(withoutCheck("ci"), withCheck("Dispatch verification", testDispatchApp)), nil, 1, "ruleset lacks required check ci"},
		{"private-names-in-cutover", cutover, withCheck("private-names", githubActionsAppID), nil, 1, "ruleset has extra required check private-names"},
		{"legion-verification-from-app-5341240", cutover, withCheck("Legion verification", legionAppID), nil, 1, "ruleset has extra required check Legion verification"},
		{"legion-verification-from-app-5341305", rollback, withCheck("Legion verification", testDispatchApp), nil, 1, "ruleset has extra required check Legion verification"},

		{"unwritten-after-a-cutover-write-whose-removal-of-merge-bot-failed", unwritten, func(r *requiredSetRecord) {
			withCheck("merge-bot", legionAppID)(r)
			r.Ruleset.UpdatedAt = &later
		}, nil, 1, "ruleset has extra required check merge-bot"},
		{"unwritten-required-checks-differ-from-the-record", unwritten, withCheck("merge-bot", legionAppID), nil, 1, "the profile cutover-rollback-unwritten allows exactly ci from App 15368"},
		{"unwritten-ruleset-written-after-the-record", unwritten, func(r *requiredSetRecord) { r.Ruleset.UpdatedAt = &later }, nil, 1, "was written at 2026-12-25T17:00:00Z, after the --before record's 2026-12-24T19:13:50Z"},
		{"unwritten-record-taken-after-the-rollback-started", unwritten, func(r *requiredSetRecord) { r.BeforeTaken = &later }, nil, 1, "the --before record was taken at 2026-12-25T17:00:00Z, after the rollback started at 2026-12-25T15:58:00Z"},
		{"unwritten-taken-time-unrecorded", unwritten, func(r *requiredSetRecord) { r.BeforeTaken = nil }, nil, 3, "recording is missing before_taken"},
		{"unwritten-rollback-start-unrecorded", unwritten, func(r *requiredSetRecord) { r.RollbackStarted = nil }, nil, 3, "recording is missing rollback_started"},
		{"unwritten-updated-at-unread", unwritten, func(r *requiredSetRecord) { r.Ruleset.UpdatedAt = nil }, nil, 3, "updated_at is unread"},

		{"cutover-main-still-requires-ci", cutover, addMainCheck("ci", githubActionsAppID), nil, 1, "main has extra required check ci"},
		{"cutover-main-lacks-merge-bot", cutover, dropMainCheck("merge-bot"), nil, 3, "required_status_checks"},
		{"trigger-removed-main-still-requires-ci", removed, addMainCheck("ci", githubActionsAppID), nil, 1, "main has extra required check ci"},
		{"trigger-removed-main-lacks-merge-bot", removed, dropMainCheck("merge-bot"), nil, 3, "required_status_checks"},

		{"cutover-with-the-report-job", cutover, withCI(triggered + "  report: {runs-on: ubuntu-24.04}\n"), nil, 0, ""},
		{"trigger-removed-with-the-report-job", removed, withCI(untriggerd + "  report: {runs-on: ubuntu-24.04}\n"), nil, 0, ""},
		{"cutover-rollback-with-the-report-job", rollback, withCI(triggered + "  report: {runs-on: ubuntu-24.04}\n"), nil, 0, ""},
		{"cutover-rollback-unwritten-with-the-report-job", unwritten, withCI(triggered + "  report: {runs-on: ubuntu-24.04}\n"), nil, 0, ""},
		{"cutover-with-another-job", cutover, withCI(triggered + "  publish: {runs-on: ubuntu-24.04}\n"), nil, 1, `has the job "publish"; a staging push's run lists ci, and may list "report", and may list prepare-packages and package-part together, and no other job`},
		{"trigger-removed-with-another-job", removed, withCI(untriggerd + "  publish: {runs-on: ubuntu-24.04}\n"), nil, 1, `has the job "publish"; a staging push's run lists ci, and may list "report", and may list prepare-packages and package-part together, and no other job`},
		{"cutover-rollback-with-another-job", rollback, withCI(triggered + "  publish: {runs-on: ubuntu-24.04}\n"), nil, 1, `has the job "publish"; a staging push's run lists ci, and may list "report", and may list prepare-packages and package-part together, and no other job`},
		{"cutover-rollback-unwritten-with-another-job", unwritten, withCI(triggered + "  publish: {runs-on: ubuntu-24.04}\n"), nil, 1, `has the job "publish"; a staging push's run lists ci, and may list "report", and may list prepare-packages and package-part together, and no other job`},

		{"cutover-with-the-trigger-absent", cutover, withCI(untriggerd), nil, 1, "has no push trigger for automation/merge-bot/**"},
		{"trigger-removed-with-the-trigger-present", removed, withCI(triggered), nil, 1, "has a push trigger, but under the profile trigger-removed it has none"},
		{"cutover-rollback-with-the-trigger-absent", rollback, withCI(untriggerd), nil, 1, "has no push trigger for automation/merge-bot/**"},

		{"merge-bot-with-no-integration-id", cutover, checkFrom("merge-bot", nil), nil, 1, "ruleset accepts merge-bot from any App, not only App 5341240"},
		{"merge-bot-from-another-app", cutover, checkFrom("merge-bot", new(githubActionsAppID)), nil, 1, "ruleset accepts merge-bot from App 15368, not App 5341240"},
		{"ci-from-another-app", rollback, checkFrom("ci", new(legionAppID)), nil, 1, "ruleset accepts ci from App 5341240, not App 15368"},

		{"merge-queue-rule", cutover, func(r *requiredSetRecord) {
			r.Ruleset.Rules = appendJSON(r.Ruleset.Rules, `{"type":"merge_queue","parameters":{"max_entries_to_build":5,"max_entries_to_merge":10,"grouping_strategy":"HEADGREEN","merge_method":"SQUASH","min_entries_to_merge":1,"min_entries_to_merge_wait_minutes":0,"check_response_timeout_minutes":180}}`)
		}, nil, 1, "ruleset 12331919 has a merge_queue rule"},
		{"merge-method-other-than-squash", cutover, nil, setParameter("ruleset", "pull_request", "allowed_merge_methods", []any{"squash", "rebase"}), 1, "ruleset 12331919 allows merge method rebase, not squash alone"},
		{"no-deletion-rule", cutover, withoutRule("deletion"), nil, 1, "ruleset 12331919 has no deletion rule"},
		{"no-non-fast-forward-rule", cutover, withoutRule("non_fast_forward"), nil, 1, "ruleset 12331919 has no non_fast_forward rule"},
		{"no-required-linear-history-rule", cutover, withoutRule("required_linear_history"), nil, 1, "ruleset 12331919 has no required_linear_history rule"},
		{"approval-of-the-last-push", cutover, nil, setParameter("ruleset", "pull_request", "require_last_push_approval", true), 1, "requires an approval of the last push"},

		{"a-pull-request-parameter-changed-since-the-record", cutover, nil, setParameter("before", "pull_request", "dismiss_stale_reviews_on_push", true), 1, "ruleset 12331919's pull_request rule differs between ruleset.rules[3].parameters.dismiss_stale_reviews_on_push and before.rules[3].parameters.dismiss_stale_reviews_on_push"},
		{"a-pull-request-parameter-the-check-names-no-field-for", cutover, nil, setParameter("ruleset", "pull_request", "require_extra_approval_for_unattributed_changes", false), 1, "pull_request rule differs between ruleset.rules[3].parameters.require_extra_approval_for_unattributed_changes and before.rules[3].parameters.require_extra_approval_for_unattributed_changes"},
		{"a-nested-pull-request-parameter", rollback, nil, setParameter("ruleset", "pull_request", "dismissal_restriction", map[string]any{"enabled": true, "allowed_actors": []any{}}), 1, "pull_request rule differs between ruleset.rules[3].parameters.dismissal_restriction.enabled and before.rules[3].parameters.dismissal_restriction.enabled"},
		{"a-required-pull-request-parameter-only-in-the-record", cutover, nil, setParameter("ruleset", "pull_request", "required_review_thread_resolution", nil), 3, "parameters.required_review_thread_resolution"},
		{"the-approving-review-count-changed", cutover, nil, setParameter("ruleset", "pull_request", "required_approving_review_count", 0), 1, "pull_request rule differs between ruleset.rules[3].parameters.required_approving_review_count and before.rules[3].parameters.required_approving_review_count"},
		{"a-required-checks-parameter-changed", removed, nil, setParameter("ruleset", "required_status_checks", "do_not_enforce_on_create", true), 1, "required_status_checks rule differs between ruleset.rules[4].parameters.do_not_enforce_on_create and before.rules[4].parameters.do_not_enforce_on_create"},
		{"a-rule-added-since-the-record", cutover, func(r *requiredSetRecord) {
			r.Ruleset.Rules = append(r.Ruleset.Rules, rulesetEntry{Type: "creation"})
		}, nil, 1, "ruleset 12331919 has 1 creation rules, and the --before record has 0"},
		{"a-record-of-another-ruleset", cutover, nil, func(m map[string]any) { m["before"].(map[string]any)["id"] = 99 }, 3, "before.id: the --before record holds ruleset 99, not 12331919"},
		{"no-record", cutover, func(r *requiredSetRecord) { r.Before = nil }, nil, 3, "the record holds no --before record of ruleset 12331919"},
		{"a-record-that-is-not-a-ruleset", cutover, func(r *requiredSetRecord) { r.Before = json.RawMessage(`[1]`) }, nil, 3, `"before" is not an object`},
		{"a-record-with-no-rules", cutover, editBefore(func(before *ruleset) { before.Rules = []rulesetEntry{} }), nil, 3, "the --before record of ruleset 12331919 enumerated no rules"},

		{"conditions-changed-after-the-record", cutover, nil, func(m map[string]any) {
			include := m["ruleset"].(map[string]any)["conditions"].(map[string]any)["ref_name"].(map[string]any)
			include["include"] = append(include["include"].([]any), "refs/heads/staging")
		}, 1, "ruleset 12331919 has conditions that differ between ruleset.conditions.ref_name.include and before.conditions.ref_name.include"},
		{"name-changed-after-the-record", cutover, func(r *requiredSetRecord) { r.Ruleset.Name = "main-renamed" }, nil, 1, `ruleset 12331919 has name "main-renamed", and the --before record has "main"`},
		{"target-changed-after-the-record", cutover, func(r *requiredSetRecord) { r.Ruleset.Target = "tag" }, nil, 3, `ruleset.target is "tag"`},
		{"a-record-with-an-empty-bypass-list", cutover, editBefore(func(before *ruleset) { before.BypassActors = []bypassActor{} }), nil, 3, "no bypass actor was read from before.bypass_actors"},
		{"a-record-with-no-bypass-list", cutover, nil, func(m map[string]any) { delete(m["before"].(map[string]any), "bypass_actors") }, 3, "before.bypass_actors"},
		{"a-record-with-an-empty-required-check-list", cutover, nil, setParameter("before", "required_status_checks", "required_status_checks", []any{}), 3, "before.rules[4].parameters.required_status_checks"},
		{"a-post-cutover-ruleset-as-the-record", cutover, func(r *requiredSetRecord) { r.Before = rulesetJSON(r.Ruleset) }, nil, 1, "the --before record has extra required check merge-bot"},
		{"a-pre-cutover-ruleset-as-the-rollback-record", rollback, func(r *requiredSetRecord) { r.Before = rulesetJSON(r.Ruleset) }, nil, 1, "the --before record has extra required check ci"},
		{"dispatch-verification-dropped-by-the-write", cutover, withBeforeCheck("Dispatch verification", testDispatchApp), nil, 1, "ruleset 12331919 requires merge-bot from App 5341240; from the --before record's Dispatch verification from App 5341305, ci from App 15368, the profile cutover allows exactly Dispatch verification from App 5341305, merge-bot from App 5341240"},
		{"dispatch-verification-added-by-the-write", cutover, withCheck("Dispatch verification", testDispatchApp), nil, 1, "the profile cutover allows exactly merge-bot from App 5341240"},
		{"main-has-a-pull-request-rule-from-another-ruleset", cutover, func(r *requiredSetRecord) {
			*r.MainRules = appendJSON(*r.MainRules, `{"type":"pull_request","ruleset_id":99,"ruleset_source_type":"Repository","ruleset_source":"cybermonklabs/legion","parameters":{"required_approving_review_count":0,"require_code_owner_review":false,"allowed_merge_methods":["merge"]}}`)
		}, nil, 1, "main has a pull_request rule from ruleset 99, not only rules from ruleset 12331919"},
		{"main-holds-only-the-required-checks-rule", cutover, func(r *requiredSetRecord) {
			*r.MainRules = slices.DeleteFunc(*r.MainRules, func(rule branchRule) bool { return rule.Type != "required_status_checks" })
		}, nil, 1, "main holds 0 deletion rules from ruleset 12331919, and the ruleset has 1, so GitHub does not apply the ruleset to main as recorded"},
		{"main-pull-request-parameter-differs", cutover, nil, setMainParameter("pull_request", "dismiss_stale_reviews_on_push", true), 1, "main's pull_request rule from ruleset 12331919 differs between main_rules[3].parameters.dismiss_stale_reviews_on_push and ruleset.rules[3].parameters.dismiss_stale_reviews_on_push"},
		{"dispatch-app-5341240-pinned-on-both-reads", cutover, both(withDispatchApp(new(legionAppID)), withCheck("Dispatch verification", legionAppID), withBeforeCheck("Dispatch verification", legionAppID)), nil, 0, ""},
		{"dispatch-verification-from-5341305-while-the-dispatch-app-is-5341240", cutover, both(withDispatchApp(new(legionAppID)), withCheck("Dispatch verification", testDispatchApp), withBeforeCheck("Dispatch verification", testDispatchApp)), nil, 1, "ruleset accepts Dispatch verification from App 5341305, not App 5341240"},
		{"dispatch-verification-with-no-dispatch-app", cutover, both(withDispatchApp(nil), withCheck("Dispatch verification", testDispatchApp), withBeforeCheck("Dispatch verification", testDispatchApp)), nil, 3, "recording is missing dispatch_app_id"},

		{"conditions-unread-in-both-reads", cutover, nil, func(m map[string]any) {
			delete(m["ruleset"].(map[string]any), "conditions")
			delete(m["before"].(map[string]any), "conditions")
		}, 3, "ruleset 12331919's conditions are unread"},
		{"a-record-with-no-conditions", cutover, nil, func(m map[string]any) { delete(m["before"].(map[string]any), "conditions") }, 3,
			"the --before record holds no conditions"},
		{"a-recorded-dispatch-app-of-0", cutover, both(withDispatchApp(new(int64(0))), withCheck("Dispatch verification", legionAppID), withBeforeCheck("Dispatch verification", legionAppID)), nil, 3,
			"the record's dispatch_app_id 0 is not an App id"},
		{"a-recorded-dispatch-app-and-pins-of-minus-1", cutover, both(withDispatchApp(new(int64(-1))), withCheck("Dispatch verification", -1), withBeforeCheck("Dispatch verification", -1)), nil, 3,
			"the record's dispatch_app_id -1 is not an App id"},
		{"an-integration-id-of-0", cutover, checkFrom("merge-bot", new(int64(0))), nil, 1, "ruleset accepts merge-bot from App 0, which is no App"},
		{"main-lists-the-required-checks-in-another-order", cutover, both(withCheck("Dispatch verification", testDispatchApp), withBeforeCheck("Dispatch verification", testDispatchApp),
			editMainChecks(func(checks []requiredCheck) []requiredCheck { slices.Reverse(checks); return checks })), nil, 0, ""},
		{"bypass-empty", cutover, func(r *requiredSetRecord) { r.Ruleset.BypassActors = []bypassActor{} }, nil, 3, "no bypass actor was read from ruleset.bypass_actors"},
		{"bypass-second-entry", cutover, withBypass(bypassActor{new(int64(5)), "RepositoryRole", "always"}, bypassActor{new(int64(5)), "RepositoryRole", "always"}), nil, 1, "ruleset has 2 bypass actors, not exactly one"},
		{"bypass-admin-in-mode-pull-request", cutover, withBypass(bypassActor{new(int64(5)), "RepositoryRole", "pull_request"}), nil, 1, `ruleset bypass actor RepositoryRole 5 in mode "pull_request" is not RepositoryRole 5 in mode "always"`},
		{"bypass-null", cutover, func(r *requiredSetRecord) { r.Ruleset.BypassActors = nil }, nil, 3, "ruleset.bypass_actors"},
		{"bypass-absent", cutover, nil, withoutRulesetKey("bypass_actors"), 3, "ruleset.bypass_actors"},
		{"classic-protection-requires-a-check", cutover, withProtection(`{"http_status":200,"required_status_checks":{"contexts":["ci"],"checks":[{"context":"ci","app_id":15368}]}}`), nil, 1, "main's classic branch protection requires status checks ci"},
		{"classic-protection-refused", cutover, withProtection(`{"http_status":403,"message":"Resource not accessible by integration"}`), nil, 3, "main's classic branch protection is unreadable: HTTP 403"},

		{"an-unknown-profile", cutover, func(r *requiredSetRecord) { r.Profile = "stage" }, nil, 3, `the record names the profile "stage", not one of cutover, cutover-rollback, cutover-rollback-unwritten, trigger-removed`},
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
	for _, tc := range []struct {
		name  string
		args  []string
		fault string
	}{
		{"no profile", []string{"--before", before}, "--profile must be one of cutover, cutover-rollback, cutover-rollback-unwritten, trigger-removed"},
		{"an unknown profile", []string{"--profile", "stage", "--before", before}, "--profile must be one of"},
		{"no record taken before the write", []string{"--profile", "cutover"}, "--before must name the ruleset JSON taken before the write"},
		{"unwritten with no times", []string{"--profile", "cutover-rollback-unwritten", "--before", before}, "--before-taken must be an RFC 3339 time"},
		{"unwritten with no rollback start", []string{"--profile", "cutover-rollback-unwritten", "--before", before, "--before-taken", "2026-12-25T15:50:00Z"}, "--rollback-started must be an RFC 3339 time"},
		{"a time that is not RFC 3339", []string{"--profile", "cutover", "--before", before, "--before-taken", "yesterday"}, "--before-taken must be an RFC 3339 time"},
		{"workflow outside Actions directory", []string{"--profile", "cutover", "--before", before, "--workflow", "docs/verify.yml"}, "--workflow must name a .yml or .yaml file directly under .github/workflows/"},
		{"a profile beside a recorded input", []string{"--from-file", record, "--profile", "cutover"}, "the record names its own"},
		{"a record beside a recorded input", []string{"--from-file", record, "--before", before}, "the record names its own"},
	} {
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

// The Dispatch App comes from DISPATCH_APP_ID, as c-required-set names it, and the record keeps it
// for the replay.
func TestRequiredSetRecordsTheDispatchApp(t *testing.T) {
	fixture := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
	repoPath := "/repos/" + fixture.Repo
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case repoPath:
			_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, fixture.Repo)
		case repoPath + "/rulesets/12331919":
			_ = json.NewEncoder(w).Encode(fixture.Ruleset)
		case repoPath + "/rules/branches/main":
			_ = json.NewEncoder(w).Encode(fixture.MainRules)
		case repoPath + "/branches/main/protection":
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"message":"Branch not protected","status":"404"}`)
		case repoPath + "/contents/.github/workflows/ci.yaml":
			_, _ = fmt.Fprintf(w, `{"path":".github/workflows/ci.yaml","sha":%q,"encoding":"base64","content":%q}`, fixture.CIWorkflow.SHA, base64.StdEncoding.EncodeToString([]byte(fixture.CIWorkflow.Text)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	before := filepath.Join(t.TempDir(), "before.json")
	if err := os.WriteFile(before, fixture.Before, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		env  string
		code int
		want string
		app  *int64
	}{
		{"5341240", 0, "PASS: required-set", new(legionAppID)},
		{"", 0, "PASS: required-set", nil},
		{"Dispatch", 3, `UNKNOWN: DISPATCH_APP_ID "Dispatch" is not an App id`, nil},
	} {
		t.Run(cmp.Or(tc.env, "unset"), func(t *testing.T) {
			t.Setenv("DISPATCH_APP_ID", tc.env)
			record := filepath.Join(t.TempDir(), "record.json")
			var stdout, stderr bytes.Buffer
			args := []string{"required-set", "--repo", fixture.Repo, "--github-api", server.URL, "--profile", "cutover", "--before", before, "--record", record}
			code := run(t.Context(), append(args, legionRequiredSetFlags()...), &stdout, &stderr)
			if code != tc.code || !strings.Contains(stdout.String()+stderr.String(), tc.want) {
				t.Fatalf("exit=%d, want %d naming %q: %s%s", code, tc.code, tc.want, &stdout, &stderr)
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var recorded requiredSetRecord
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(recorded.DispatchAppID, tc.app) {
				t.Fatalf("recorded dispatch_app_id %v, want %v", recorded.DispatchAppID, tc.app)
			}
		})
	}
}

package main

import (
	"bytes"
	"cmp"
	"crypto/sha1"
	"encoding/base64"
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

// readyCI is the draft-skipping name a workflow gives the job that emits the check "ci", written
// out here rather than built by the code under test.
const readyCI = "${{ (github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft) && 'ci' || 'ci (not run)' }}"

// plannedCI is the name of that job beside the two package helpers, which also tests a draft's run
// when prepare-packages read that the pull request is ready at the run's head.
const plannedCI = "${{ (github.event_name == 'push' || github.event_name == 'pull_request' && (!github.event.pull_request.draft || needs.prepare-packages.outputs.ready == 'true')) && 'ci' || 'ci (not run)' }}"

type requiredSetRecord struct {
	requiredSetIdentity
	Ruleset                 ruleset           `json:"ruleset"`
	Before                  json.RawMessage   `json:"before"`
	MainRules               *[]branchRule     `json:"main_rules"`
	MainProtection          *branchProtection `json:"main_protection"`
	MainProtectionReadError string            `json:"main_protection_read_error,omitempty"`
}

const ciJobs = "\njobs:\n  ci:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\""

const (
	githubActionsAppID int64 = 15368
	stagingPush              = "  push:\n    branches: ['automation/merge-bot/**']\n"
	stagingOn                = "on:\n  pull_request:\n" + stagingPush
)

func legionRequiredSetFlags() []string {
	return []string{"--ruleset-id", "12331919", "--branch", "main", "--workflow", ".github/workflows/ci.yaml",
		"--ci-app-id", "15368", "--merge-bot-app-id", "5341240", "--ci-job", "ci", "--ci-check", "ci",
		"--merge-bot-check", "merge-bot", "--ref-prefix", "automation/merge-bot/"}
}

func runRequiredSet(t *testing.T, r requiredSetRecord, raw func(map[string]any)) (int, string) {
	t.Helper()
	r.Target = &requiredSetTarget{
		RulesetID: 12331919, Branch: "main", Workflow: ".github/workflows/ci.yaml",
		CIAppID: githubActionsAppID, MergeBotAppID: legionAppID,
		CIJob: "ci", CICheck: "ci", MergeBotCheck: "merge-bot", RefPrefix: "automation/merge-bot/",
	}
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

func withCI(text string) func(*requiredSetRecord) {
	return func(r *requiredSetRecord) {
		r.CIWorkflow.Text = text
		r.CIWorkflow.SHA = fmt.Sprintf("%x", sha1.Sum(fmt.Appendf(nil, "blob %d\x00%s", len(text), text)))
	}
}

// withCI hashes each fixture workflow with gitBlobSHA, the function the audit checks the
// recorded SHA with, so the fixtures alone cannot catch a wrong hash. These values are what
// `git hash-object --stdin` printed for each text.
func TestGitBlobSHAMatchesGit(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"":                       "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391",
		"hello\n":                "ce013625030ba8dba906f756967f9e9ca394464a",
		"on:\n  pull_request:\n": "18863022c3efb8a7e4a742cdf8ab6a4c99d65688",
	} {
		if got, err := gitBlobSHA(text, want); err != nil || got != want {
			t.Errorf("gitBlobSHA(%q) = %s, %v; want %s", text, got, err, want)
		}
	}
}

// withCIJobSteps replaces the ci job's steps with one step, keeping the fixture's triggers and
// runner, so a case says only what shape of step the audit is being shown.
func withCIJobSteps(step string) func(*requiredSetRecord) {
	return withCI("on:\n" +
		"  pull_request:\n    types: [opened, reopened, synchronize, ready_for_review]\n" +
		"  push:\n    branches: ['automation/merge-bot/**']\n" +
		"jobs:\n  ci:\n    runs-on: ubuntu-24.04\n    steps:\n" + step)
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
	for _, tc := range []struct {
		name, base string
		edit       func(*requiredSetRecord)
		code       int
		fault      string
	}{
		{"cutover-base", "cutover-base", nil, 0, ""},
		{"cutover", "cutover", nil, 0, ""},
		{"stage-d-b", "stage-d-b", nil, 0, ""},
		{"legion-verification-is-extra", "cutover-base", withCheck("Legion verification", 5341305), 1, "ruleset has extra required check Legion verification"},
		{"no-review-or-verification", "no-review-or-verification", nil, 1, "requires 0 approving reviews while the Dispatch check is not required"},
		{"verification-from-wrong-app", "verification-from-wrong-app", nil, 1, "Dispatch verification from App 5341240, not App 5341305"},
		{"verification-not-required-on-main", "stage-d-b", func(r *requiredSetRecord) {
			checks := &(*r.MainRules)[mainRule(r, "required_status_checks")].Parameters.RequiredChecks
			*checks = slices.DeleteFunc(*checks, func(check requiredCheck) bool { return check.Context == "Dispatch verification" })
		}, 1, "requires 0 approving reviews while the Dispatch check is not required"},
		{"verification-not-required-in-ruleset", "stage-d-b", func(r *requiredSetRecord) {
			checks := &r.Ruleset.Rules[rulesetRule(r, "required_status_checks")].Parameters.RequiredChecks
			*checks = slices.DeleteFunc(*checks, func(check requiredCheck) bool { return check.Context == "Dispatch verification" })
		}, 1, "requires 0 approving reviews while the Dispatch check is not required"},
		{"dispatch-verification-any-app", "stage-d-b", checkFrom("Dispatch verification", nil), 1, "Dispatch verification from any App, not only App 5341305"},
		{"ruleset-other-id", "cutover", func(r *requiredSetRecord) { r.Ruleset.ID, (*r.MainRules)[0].RulesetID = 25817641, 25817641 }, 3, "ruleset.id: the record holds ruleset 25817641, not 12331919"},
		{"ruleset-disabled", "cutover", func(r *requiredSetRecord) { r.Ruleset.Enforcement = "disabled" }, 1, "enforcement is disabled"},
		{"ruleset-evaluate", "cutover", func(r *requiredSetRecord) { r.Ruleset.Enforcement = "evaluate" }, 1, "enforcement is evaluate"},
		{"ruleset-no-enforcement", "cutover", func(r *requiredSetRecord) { r.Ruleset.Enforcement = "" }, 3, "records no enforcement"},
		{"ruleset-empty", "cutover", func(r *requiredSetRecord) { r.Ruleset.Rules, r.MainRules = nil, &[]branchRule{} }, 3, "ruleset.rules"},
		{"ruleset-no-required-checks", "cutover", withoutRule("required_status_checks"), 3, "enumerated no required checks"},
		{"bypass-null", "cutover", func(r *requiredSetRecord) { r.Ruleset.BypassActors = nil }, 3, "ruleset.bypass_actors"},
		{"bypass-empty", "cutover", func(r *requiredSetRecord) { r.Ruleset.BypassActors = []bypassActor{} }, 3, "no bypass actor was read"},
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
		}, 1, "main has extra required check unexpected-check"},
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
		{"lacks-ci", "stage-d-b", withoutCheck("ci"), 1, "ruleset lacks required check ci"},
		{"ci-other-app", "cutover", checkFrom("ci", new(legionAppID)), 1, "ruleset accepts ci from App 5341240, not App 15368"},
		{"ci-any-app", "cutover", checkFrom("ci", nil), 1, "ruleset accepts ci from any App, not only App 15368"},
		{"private-names-is-extra", "cutover", withCheck("private-names", githubActionsAppID), 1, "ruleset has extra required check private-names"},
		{"ruleset-merge-queue", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules = appendJSON(r.Ruleset.Rules, `{"type":"merge_queue","parameters":{"max_entries_to_build":5,"max_entries_to_merge":10,"grouping_strategy":"HEADGREEN","merge_method":"SQUASH","min_entries_to_merge":1,"min_entries_to_merge_wait_minutes":0,"check_response_timeout_minutes":180}}`)
			*r.MainRules = append(*r.MainRules, branchRule{Type: "merge_queue", RulesetID: cutoverRulesetID, SourceType: "Repository", Source: r.Repo})
		}, 1, "ruleset 12331919 has a merge_queue rule"},
		{"ruleset-strict", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "required_status_checks")].Parameters.StrictPolicy = new(true)
		}, 1, "ruleset 12331919's strict_required_status_checks_policy is true"},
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
		{"ruleset-no-approving-review-legion-verification", "cutover-base", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "pull_request")].Parameters.RequiredApprovingReviewCount = new(0)
			withCheck("Legion verification", 5341305)(r)
		}, 1, "ruleset has extra required check Legion verification"},
		{"ruleset-two-approving-reviews", "cutover", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "pull_request")].Parameters.RequiredApprovingReviewCount = new(2)
		}, 1, "requires 2 approving reviews"},
		{"cutover-extra-other", "cutover", withCheck("unexpected-check", legionAppID), 1, "unexpected-check"},
		{"cutover-legion-verdict", "cutover", withCheck("legion-verdict", legionAppID), 1, "legion-verdict"},
		{"ci-push", "cutover", withCI("on: [pull_request, push]" + ciJobs), 1, ".github/workflows/ci.yaml has a push trigger"},
		{"old-pr-title-required", "cutover", withCheck("pr-title", githubActionsAppID), 1, "ruleset has extra required check pr-title"},
		{"merge-bot-is-extra-under-cutover-rollback", "cutover", withCheck("merge-bot", legionAppID), 1, "ruleset has extra required check merge-bot"},
		{"merge-bot-other-app", "profile-cutover", withCheck("merge-bot", githubActionsAppID), 1, "merge-bot from App 15368"},
		{"dispatch-verification-other-app-with-review", "cutover", withCheck("Dispatch verification", githubActionsAppID), 1, "Dispatch verification from App 15368"},
		{"ci-merge-group", "cutover", withCI("on: [pull_request, merge_group]" + ciJobs), 1, "has a merge_group trigger"},
		{"ci-unsupported-event", "cutover", withCI("on: [pull_request, workflow_dispatch]" + ciJobs), 1, "has a workflow_dispatch trigger"},
		{"ci-pr-list", "cutover", withCI("on: [pull_request]" + ciJobs), 1, "has no push trigger for automation/merge-bot/**"},
		{"ci-staging-push", "cutover", withCI(stagingOn + ciJobs), 0, ""},
		{"ci-push-scalar-only", "cutover", withCI("on: push" + ciJobs), 1, "has no pull_request trigger"},
		{"ci-alias-list", "cutover", withCI("x-branch: &staging 'automation/merge-bot/**'\non:\n  pull_request:\n  push:\n    branches: [*staging]" + ciJobs), 0, ""},
		{"ci-alias-key", "cutover", withCI("run-name: &event pull_request\non:\n  *event : {}\n" + stagingPush + ciJobs), 0, ""},
		{"ci-alias-on", "cutover", withCI("x-events: &events {pull_request: {}, push: {branches: ['automation/merge-bot/**']}}\non: *events" + ciJobs), 0, ""},
		{"ci-alias-on-key", "cutover", withCI("run-name: &key on\n*key :\n  pull_request:\n" + stagingPush + ciJobs), 0, ""},
		{"ci-merge-key", "cutover", withCI("jobs:\n  test:\n    strategy:\n      matrix:\n        events: &events {merge_group: {}}\non:\n  <<: *events\n  pull_request: {}"), 3, "merge key"},
		{"ci-missing", "cutover", func(r *requiredSetRecord) { r.CIWorkflow = workflowFile{} }, 3, "holds no text"},
		{"ci-other-path", "cutover", func(r *requiredSetRecord) { r.CIWorkflow.Path = ".github/workflows/unrelated.yaml" }, 3, "holds .github/workflows/unrelated.yaml at main, not .github/workflows/ci.yaml at main"},
		{"ci-other-ref", "cutover", func(r *requiredSetRecord) { r.CIWorkflow.Ref = "refs/heads/not-main" }, 3, "holds .github/workflows/ci.yaml at refs/heads/not-main, not .github/workflows/ci.yaml at main"},
		{"ci-sha-mismatch", "cutover", func(r *requiredSetRecord) { r.CIWorkflow.SHA = "0000000000000000000000000000000000000001" }, 3, "whose git blob hash is 6cf76a90494465bc909eefd83adb9aa64044bcdc, not its sha 0000000000000000000000000000000000000001"},
		{"ci-sha256-repository", "cutover", func(r *requiredSetRecord) {
			r.CIWorkflow.SHA = "3b8edf27639f1e0493633fa5c3e0839473b2d454a9d6fb97049992bfb9e4266e"
		}, 0, ""},
		{"ci-sha256-mismatch", "cutover", func(r *requiredSetRecord) {
			r.CIWorkflow.SHA = "0000000000000000000000000000000000000000000000000000000000000001"
		}, 3, "whose git blob hash is 3b8edf27639f1e0493633fa5c3e0839473b2d454a9d6fb97049992bfb9e4266e, not its sha 0000000000000000000000000000000000000000000000000000000000000001"},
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
		// A wait step runs nothing of its own, so the audit reads it; a step that declares
		// none of run, uses or wait is a shape the audit cannot read and must refuse.
		{"ci-wait-step", "cutover", withCIJobSteps("      - wait: free-disk\n"), 0, ""},
		{"ci-wait-empty", "cutover", withCIJobSteps("      - wait: ''\n"), 3, "is not a non-empty string"},
		{"ci-step-without-execution", "cutover", withCIJobSteps("      - name: Nothing at all\n"), 3, "is not a non-empty string"},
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

func TestRequiredSetMatchesOneJobWorkflow(t *testing.T) {
	const workflow = stagingOn + ciJobs + "\n"
	for _, tc := range []struct {
		name, text string
		edit       func(*requiredSetRecord)
		code       int
		fault      string
	}{
		{"ci is required", workflow, nil, 0, ""},
		{"Dispatch verification from its own App", workflow, both(withCheck("Dispatch verification", 5341305), withBeforeCheck("Dispatch verification", 5341305)), 0, ""},
		{"private-names is not in any profile", workflow, withCheck("private-names", 15368), 1, "extra required check private-names"},
		{"merge-bot beside ci is not cutover-rollback's set", workflow, withCheck("merge-bot", legionAppID), 1, "extra required check merge-bot"},
		{"unreadable YAML", "on: [\n", nil, 3, "UNKNOWN: .github/workflows/ci.yaml: not YAML"},
		{"unreadable jobs", "on: [push, pull_request]\njobs: []\n", func(r *requiredSetRecord) {
			r.Ruleset.Rules[rulesetRule(r, "pull_request")].Parameters.RequiredApprovingReviewCount = new(0)
			(*r.MainRules)[mainRule(r, "pull_request")].Parameters.RequiredApprovingReviewCount = new(0)
			editBefore(func(before *ruleset) {
				for i := range before.Rules {
					if before.Rules[i].Type == "pull_request" {
						before.Rules[i].Parameters.RequiredApprovingReviewCount = new(0)
					}
				}
			})(r)
			withCheck("Dispatch verification", 5341305)(r)
			withBeforeCheck("Dispatch verification", 5341305)(r)
		}, 3, "UNKNOWN: .github/workflows/ci.yaml: its jobs"},
		{"ci from the wrong App", workflow, checkFrom("ci", new(int64(5341240))), 1, "ci from App 5341240"},
		{"stale check names", workflow, withCheck("ci-ok", 15368), 1, "extra required check ci-ok"},
		{"staging status is not a pull request check", workflow, withCheck("legion/full-suite", legionAppID), 1, "extra required check legion/full-suite"},
		{"no required ci", workflow, func(r *requiredSetRecord) {
			withoutCheck("ci")(r)
			withCheck("Dispatch verification", 5341305)(r)
		}, 1, "lacks required check ci"},
		{"ci not required on main", workflow, func(r *requiredSetRecord) {
			(*r.MainRules)[mainRule(r, "required_status_checks")].Parameters.RequiredChecks = nil
			addMainCheck("different-check", githubActionsAppID)(r)
		}, 1, "main lacks required check ci"},
		{"no ci job", stagingOn + "jobs:\n  other: {runs-on: ubuntu-24.04}\n", nil, 1, "has no job ci"},
		{"missing pull request", strings.Replace(workflow, "  pull_request:\n", "", 1), nil, 1, "has no pull_request trigger"},
		{"missing staging push", strings.Replace(workflow, stagingPush, "", 1), nil, 1, "has no push trigger for automation/merge-bot/**"},
		{"old queue trigger", strings.Replace(workflow, "  pull_request:\n", "  pull_request:\n  merge_group:\n", 1), nil, 1, "has a merge_group trigger"},
		{"a second pull-request job fails", workflow + "  other: {runs-on: ubuntu-24.04}\n", nil, 1, `unexpected job "other"`},
		{"renaming the pull-request check fails", strings.Replace(workflow, "  ci:\n", "  ci:\n    name: other\n", 1), nil, 1, `job "ci" must keep the check name "ci"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := readFixture[requiredSetRecord](t, "required-set", "cutover-base")
			withCI(tc.text)(&r)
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

func TestRequiredSetRunsCIOnStagingPushes(t *testing.T) {
	t.Parallel()
	const workflow = `
on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
  push:
    branches: ['automation/merge-bot/**']
jobs:
  ci:
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
`
	const (
		push       = "  push:\n    branches: ['automation/merge-bot/**']\n"
		mainCache  = "  main-cache:\n    if: github.event_name == 'push' && github.ref == 'refs/heads/main'\n    runs-on: ubuntu-24.04\n"
		notStaging = "has a push trigger other than branches: ['automation/merge-bot/**'] alone"
	)
	for _, tc := range []struct {
		name, text string
		code       int
		fault      string
	}{
		{"ci runs on pull requests and staging pushes", workflow, 0, ""},
		{"no staging push trigger", strings.Replace(workflow, push, "", 1), 1, "has no push trigger for automation/merge-bot/**"},
		{"pushes to main", strings.Replace(workflow, "['automation/merge-bot/**']", "[main]", 1), 1, notStaging},
		{"pushes to main start no staging run", strings.Replace(workflow, "['automation/merge-bot/**']", "[main]", 1), 1, "has no push trigger for automation/merge-bot/**"},
		{"pushes to main beside staging pushes", strings.Replace(workflow, "['automation/merge-bot/**']", "[main, 'automation/merge-bot/**']", 1), 1, notStaging},
		{"pushes to every automation branch", strings.Replace(workflow, "automation/merge-bot/**", "automation/**", 1), 1, notStaging},
		{"pushes to one level of staging branches", strings.Replace(workflow, "automation/merge-bot/**", "automation/merge-bot/*", 1), 1, notStaging},
		{"tag pushes", strings.Replace(workflow, push, push+"    tags: ['*']\n", 1), 1, notStaging},
		{"a path filter on staging pushes", strings.Replace(workflow, push, push+"    paths: ['docs/**']\n", 1), 1, notStaging},
		{"a push trigger with no filter", strings.Replace(workflow, push, "  push:\n", 1), 1, notStaging},
		{"main cache job beside ci", workflow + mainCache, 1, `unexpected job "main-cache"`},
		{"additional unguarded job", workflow + "  extra: {runs-on: ubuntu-24.04}\n", 1, `unexpected job "extra"`},
		{"old report job is no longer accepted", workflow + "  ci-ok:\n    if: always() && github.event_name == 'push'\n", 1, `unexpected job "ci-ok"`},
		{"required check limited to pull requests", strings.Replace(workflow, "  ci:\n", "  ci:\n    if: github.event_name == 'pull_request'\n", 1), 1, `job "ci" must run on every pull request and every push to automation/merge-bot/**`},
		{"required check waits for another job", strings.Replace(workflow, "  ci:\n", "  ci:\n    needs: [main-cache]\n", 1) + mainCache, 1, `job "ci" must not depend on other jobs`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[requiredSetRecord](t, "required-set", "cutover-base")
			withCI(tc.text)(&r)
			code, text := runRequiredSet(t, r, nil)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
		})
	}
}

func TestRequiredSetPackageJobs(t *testing.T) {
	t.Parallel()
	const prepare = "  prepare-packages:\n    if: " + ciPrepareCondition + "\n    runs-on: ubuntu-24.04\n    steps: [{run: 'prepare'}]\n"
	const worker = `  package-part:
    needs: prepare-packages
    if: github.event_name == 'pull_request' && needs.prepare-packages.outputs.parts != ''
    strategy:
      fail-fast: false
      matrix:
        part: ${{ fromJSON(needs.prepare-packages.outputs.parts) }}
    runs-on: ubuntu-24.04
    steps: *checks
`
	const workflow = `on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
` + stagingPush + `jobs:
  ci:
    name: ` + plannedCI + `
    needs: [prepare-packages, package-part]
    if: (!cancelled() || needs.prepare-packages.result == 'cancelled' || needs.package-part.result == 'cancelled') && (github.event_name == 'push' || github.event_name == 'pull_request' && (!github.event.pull_request.draft || needs.prepare-packages.outputs.ready == 'true'))
    runs-on: ubuntu-24.04
    steps: &checks
      - run: 'test'
` + prepare + worker
	const (
		ciNeeds   = "    needs: [prepare-packages, package-part]\n"
		partNeeds = "    needs: prepare-packages\n"
		partSteps = "    steps: *checks\n"
		ignore    = "    continue-on-error: true\n"
		reuse     = "    uses: ./.github/workflows/shared.yml\n"
		matrix    = "    strategy: {matrix: {part: [1, 2]}}\n"
	)
	for _, tc := range []struct {
		name, old, replacement string
		code                   int
		fault                  string
	}{
		{"native jobs with shared steps", "", "", 0, ""},
		{"only prepare", worker, "", 1, `unexpected job "prepare-packages"`},
		{"only worker", prepare, "", 1, `unexpected job "package-part"`},
		{"renamed ci", "  ci:\n", "  other:\n", 1, "has no job ci"},
		{"renamed worker", "  package-part:\n", "  other:\n", 1, `unexpected job "other"`},
		{"extra job", worker, worker + "  extra: {if: false}\n", 1, `unexpected job "extra"`},
		{"named prepare", "  prepare-packages:\n", "  prepare-packages:\n    name: ci\n", 1, `job "prepare-packages" must not set a name`},
		{"named worker", partNeeds, partNeeds + "    name: package-part\n", 1, `job "package-part" must not set a name`},
		{"unnamed ci", "    name: " + plannedCI + "\n", "", 1, `job "ci" must use the name`},
		{"draft passes as ci", plannedCI, "ci", 1, `job "ci" must use the name`},
		{"ci's name reads only the event's draft flag", plannedCI, readyCI, 1, `job "ci" must use the name`},
		{"prepare depends on ci", "  prepare-packages:\n", "  prepare-packages:\n    needs: ci\n", 1, `job "prepare-packages" must not depend`},
		{"worker missing needs", partNeeds, "", 1, `job "package-part" must have needs: prepare-packages`},
		{"worker depends on ci", partNeeds, "    needs: ci\n", 1, `job "package-part" must have needs`},
		{"ci missing needs", ciNeeds, "", 1, `job "ci" must have needs`},
		{"ci ignores worker", ciNeeds, "    needs: [prepare-packages]\n", 1, `job "ci" must have needs`},
		{"ci repeats worker", ciNeeds, "    needs: [package-part, package-part]\n", 1, `job "ci" must have needs`},
		{"prepare threshold", "!inputs.selection", "!inputs.selection && github.event.pull_request.changed_files >= 6", 1, `job "prepare-packages" must run with if:`},
		{"prepare ignores selection", " && (!inputs.selection || inputs.selection == 'required')", "", 1, `job "prepare-packages" must run with if:`},
		{"prepare skips drafts", "(github.event.pull_request.draft || ", "(", 1, `job "prepare-packages" must run with if:`},
		{"prepare skips explicit required", "(!inputs.selection || inputs.selection == 'required')", "!inputs.selection", 1, `job "prepare-packages" must run with if:`},
		{"worker on push", "github.event_name == 'pull_request' && needs.", "needs.", 1, `job "package-part" must run with if:`},
		{"worker on empty parts", "outputs.parts != ''", "outputs.parts == ''", 1, `job "package-part" must run with if:`},
		{"ci skips after skipped helpers", ciJoinCondition, ciPlannedReadyCondition, 1, `job "ci" must run with if:`},
		{"ci reads only the event's draft flag", "    if: " + ciJoinCondition + "\n", "    if: (!cancelled() || needs.prepare-packages.result == 'cancelled' || needs.package-part.result == 'cancelled') && (" + ciReadyCondition + ")\n", 1, `job "ci" must run with if:`},
		{"ci skips on push", ") && (github.event_name == 'push' || ", ") && (", 1, `job "ci" must run with if:`},
		{"ci skips on failure", "!cancelled()", "success()", 1, `job "ci" must run with if:`},
		{"ci skips cancelled workers", " || needs.package-part.result == 'cancelled'", "", 1, `job "ci" must run with if:`},
		{"ci ignores superseding heads", ciJoinCondition, "always() && (" + ciPlannedReadyCondition + ")", 1, `job "ci" must run with if:`},
		{"missing ci condition", "    if: " + ciJoinCondition + "\n", "", 1, `job "ci" must run with if:`},
		{"missing prepare condition", "    if: " + ciPrepareCondition + "\n", "", 1, `job "prepare-packages" must run with if:`},
		{"missing worker condition", "    if: " + ciPartCondition + "\n", "", 1, `job "package-part" must run with if:`},
		{"missing ready trigger", ", ready_for_review", "", 1, "leaves out ready_for_review"},
		{"missing staging trigger", stagingPush, "", 1, "has no push trigger"},
		{"ci ignores errors", ciNeeds, ciNeeds + ignore, 1, `job "ci" must not set continue-on-error`},
		{"prepare ignores errors", "  prepare-packages:\n", "  prepare-packages:\n" + ignore, 1, `job "prepare-packages" must not set continue-on-error`},
		{"worker ignores errors", partNeeds, partNeeds + ignore, 1, `job "package-part" must not set continue-on-error`},
		{"ci matrix", ciNeeds, ciNeeds + matrix, 1, `job "ci" must not set a strategy`},
		{"prepare matrix", "  prepare-packages:\n", "  prepare-packages:\n" + matrix, 1, `job "prepare-packages" must not set a strategy`},
		{"missing worker strategy", "    strategy:\n", "    other:\n", 1, "strategy.matrix.part"},
		{"wrong matrix dimension", "        part:", "        other:", 1, "strategy.matrix.part"},
		{"extra matrix dimension", "        part:", "        other: [1, 2]\n        part:", 1, "strategy.matrix.part"},
		{"empty parts", "${{ fromJSON(needs.prepare-packages.outputs.parts) }}", "[]", 1, "strategy.matrix.part"},
		{"reusable ci", ciNeeds, ciNeeds + reuse, 3, "jobs.ci.uses"},
		{"reusable prepare", "    steps: [{run: 'prepare'}]\n", reuse, 3, "jobs.prepare-packages.uses"},
		{"reusable worker", partSteps, reuse, 3, "jobs.package-part.uses"},
		{"missing prepare steps", "    steps: [{run: 'prepare'}]\n", "", 3, "jobs.prepare-packages.steps"},
		{"missing worker steps", partSteps, "", 3, "jobs.package-part.steps"},
		{"conflicting shared step", "- run: 'test'", "- {run: 'test', uses: other}", 3, "jobs.package-part.steps[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.old != "" && strings.Count(workflow, tc.old) != 1 {
				t.Fatalf("expected one occurrence of %q", tc.old)
			}
			record := readFixture[requiredSetRecord](t, "required-set", "cutover-base")
			withCI(strings.Replace(workflow, tc.old, tc.replacement, 1))(&record)
			code, output := runRequiredSet(t, record, nil)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, output)
		})
	}
}

// The partitioned layout needs a CI job apart from its two helpers: a configured CI job key that
// names a helper must not let the helper stand in for the join job that emits the check.
func TestRequiredSetCIJobIsNotAPackageHelper(t *testing.T) {
	t.Parallel()
	const helpers = `  prepare-packages:
    if: ` + ciPrepareCondition + `
    runs-on: ubuntu-24.04
    steps: [{run: 'prepare'}]
  package-part:
    needs: prepare-packages
    if: github.event_name == 'pull_request' && needs.prepare-packages.outputs.parts != ''
    strategy:
      fail-fast: false
      matrix:
        part: ${{ fromJSON(needs.prepare-packages.outputs.parts) }}
    runs-on: ubuntu-24.04
    steps: [{run: 'test'}]
`
	const triggers = `on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
  push:
    branches: ['automation/merge-bot/**']
jobs:
`
	const join = `  validate:
    name: ` + plannedCI + `
    needs: [prepare-packages, package-part]
    if: (!cancelled() || needs.prepare-packages.result == 'cancelled' || needs.package-part.result == 'cancelled') && (github.event_name == 'push' || github.event_name == 'pull_request' && (!github.event.pull_request.draft || needs.prepare-packages.outputs.ready == 'true'))
    runs-on: ubuntu-24.04
    steps: [{run: 'test'}]
`
	const lone = `  package-part:
    name: ci
    runs-on: ubuntu-24.04
    steps: [{run: 'test'}]
`
	for _, tc := range []struct {
		name, job, jobs string
		code            int
		fault           string
	}{
		{"ci job is the prepare helper", "prepare-packages", helpers, 1, `job "prepare-packages" cannot be both the CI job and a package helper`},
		{"ci job is the part helper", "package-part", helpers, 1, `job "package-part" cannot be both the CI job and a package helper`},
		{"separate join job", "validate", join + helpers, 0, "PASS: required-set"},
		{"missing join job", "validate", helpers, 1, "has no job validate"},
		{"single job named like a helper", "package-part", lone, 0, "PASS: required-set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			record := readFixture[requiredSetRecord](t, "required-set", "cutover-base")
			withCI(triggers + tc.jobs)(&record)
			record.Target = &requiredSetTarget{
				RulesetID: 12331919, Branch: "main", Workflow: ".github/workflows/ci.yaml",
				CIAppID: githubActionsAppID, MergeBotAppID: legionAppID,
				CIJob: tc.job, CICheck: "ci", MergeBotCheck: "merge-bot", RefPrefix: "automation/merge-bot/",
			}
			code, output := replayRequiredSet(t, record, nil)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, output)
		})
	}
}

func TestRequiredSetAcceptsTheRepositorysCIWorkflow(t *testing.T) {
	t.Parallel()
	text := readRepositoryCIWorkflow(t)
	_, ci, _ := strings.Cut(text, "\n  ci:\n")
	_, guard, _ := strings.Cut(ci, "    if:")
	prefix, _, _ := strings.Cut(guard, "github.event_name == 'push'")
	for _, tc := range []struct {
		name, old, new string
		code           int
		fault          string
	}{
		{"as it is", "", "", 0, ""},
		{"without ready_for_review", ", ready_for_review]", "]", 1, `the trigger leaves out ready_for_review`},
		{"with branches-ignore: [main]", "    types: [opened, synchronize, reopened, ready_for_review]\n", "    types: [opened, synchronize, reopened, ready_for_review]\n    branches-ignore: [main]\n", 1, "has a branches-ignore filter"},
		{"with paths: ['docs/**']", "    types: [opened, synchronize, reopened, ready_for_review]\n", "    types: [opened, synchronize, reopened, ready_for_review]\n    paths: ['docs/**']\n", 1, "has a paths filter"},
		{"without the staging push trigger", "  push:\n    branches: ['automation/merge-bot/**']\n", "", 1, "has no push trigger for automation/merge-bot/**"},
		{"with pushes to main again", "branches: ['automation/merge-bot/**']", "branches: [main]", 1, "has a push trigger other than branches: ['automation/merge-bot/**'] alone"},
		{"with ci kept off staging pushes", "    if:" + prefix + "github.event_name == 'push'", "    if:" + prefix + "false", 1, "must run with if:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			workflow := text
			if tc.old != "" {
				if workflow = strings.Replace(workflow, tc.old, tc.new, 1); workflow == text {
					t.Fatalf("the repository's ci.yaml holds no %q to replace", tc.old)
				}
			}
			r := readFixture[requiredSetRecord](t, "required-set", "cutover-base")
			withCI(workflow)(&r)
			code, out := runRequiredSet(t, r, nil)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, out)
		})
	}
}

func TestRequiredSetSkipsDraftsOnlyUnderTheDraftName(t *testing.T) {
	t.Parallel()
	const (
		draftName      = `${{ (github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft) && 'ci' || 'ci (not run)' }}`
		draftCondition = "github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft"
		needsCondition = `must run with if: github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft`
		skippedDraft   = `job "ci" skips a draft under the check name "ci", which GitHub reports as a passing check`
		keepName       = `job "ci" must keep the check name "ci", or skip only a draft under the name ` + draftName
	)
	const workflow = `
on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
  push:
    branches: ['automation/merge-bot/**']
jobs:
  ci:
    name: ` + draftName + `
    if: ` + draftCondition + `
    runs-on: ubuntu-24.04
    steps:
      - run: "true"
`
	for _, tc := range []struct {
		name, text string
		code       int
		fault      string
	}{
		{"main's job skips drafts under the draft name", workflow, 0, ""},
		{"the full check may also call this job", strings.Replace(workflow, "on:\n", "on:\n  workflow_call:\n", 1), 0, ""},
		{"a call cannot replace a pull request", strings.Replace(workflow, "  pull_request:\n", "  workflow_call:\n", 1), 1, "has no pull_request trigger"},
		{"the same job without the staging push trigger", strings.Replace(workflow, "  push:\n    branches: ['automation/merge-bot/**']\n", "", 1), 1, "has no push trigger for automation/merge-bot/**"},
		{"a condition that also skips a ready pull request", strings.Replace(workflow, draftCondition+"\n", draftCondition+" && github.actor != 'dependabot[bot]'\n", 1), 1, needsCondition},
		{"a condition that skips every pull request", strings.Replace(workflow, "    if: "+draftCondition, "    if: github.event_name == 'push' || github.event_name == 'pull_request' && false", 1), 1, needsCondition},
		{"a condition that skips staging pushes", strings.Replace(workflow, "    if: "+draftCondition, "    if: github.event_name == 'pull_request' && !github.event.pull_request.draft", 1), 1, needsCondition},
		{"no condition", strings.Replace(workflow, "    if: "+draftCondition+"\n", "", 1), 1, needsCondition},
		{"the draft name on every pull request", strings.Replace(workflow, "    if: "+draftCondition, "    if: github.event_name == 'push' || github.event_name == 'pull_request'", 1), 1, needsCondition},
		{"the check name ci on a job that skips drafts", strings.Replace(workflow, "    name: "+draftName, "    name: ci", 1), 1, skippedDraft},
		{"no name on a job that skips drafts", strings.Replace(workflow, "    name: "+draftName+"\n", "", 1), 1, skippedDraft},
		{"a name that gives a ready pull request another check", strings.Replace(workflow, "&& 'ci' ||", "&& 'ci-renamed' ||", 1), 1, keepName},
		{"a name that does not test for a draft", strings.Replace(workflow, " && !github.event.pull_request.draft)", ")", 1), 1, keepName},
		{"main's old name, which no staging push takes", strings.Replace(workflow, "    name: "+draftName, "    name: ${{ github.event_name == 'pull_request' && !github.event.pull_request.draft && 'ci' || 'ci (not run)' }}", 1), 1, keepName},
		{"no ready_for_review", strings.Replace(workflow, ", ready_for_review]", "]", 1), 1, "must run on the pull_request types opened, synchronize, reopened, ready_for_review, but the trigger leaves out ready_for_review"},
		{"GitHub's default pull_request types", strings.Replace(workflow, "  pull_request:\n    types: [opened, synchronize, reopened, ready_for_review]\n", "  pull_request:\n", 1), 1, "the trigger leaves out ready_for_review"},
		{"ready_for_review alone", strings.Replace(workflow, "[opened, synchronize, reopened, ready_for_review]", "[ready_for_review]", 1), 1, "the trigger leaves out opened, synchronize, reopened"},
		{"more types than main's", strings.Replace(workflow, "ready_for_review]", "ready_for_review, labeled]", 1), 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.code != 0 && tc.text == workflow {
				t.Fatal("the refusal changes nothing in its workflow")
			}
			r := readFixture[requiredSetRecord](t, "required-set", "cutover-base")
			withCI(tc.text)(&r)
			code, text := runRequiredSet(t, r, nil)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
		})
	}
}

// The ci job's if is read whatever it says: a condition that can skip a ready pull request or a
// staging push fails.
func TestRequiredSetChecksTheCICondition(t *testing.T) {
	t.Parallel()
	const (
		workflow = stagingOn + "jobs:\n  ci:\n    name: ci\n    runs-on: ubuntu-24.04\n    steps:\n      - run: 'true'\n"
		everyRun = `job "ci" must run on every pull request and every push to automation/merge-bot/**, with no if, or skip only a draft with if: github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft`
		runsOn   = "    runs-on: ubuntu-24.04\n"
		trigger  = "  pull_request:\n"
	)
	for _, tc := range []struct {
		name, old, new string
		code           int
		fault          string
	}{
		{"no condition", "", "", 0, ""},
		{"the pull_request condition", runsOn, "    if: github.event_name == 'pull_request'\n" + runsOn, 1, everyRun},
		{"the push condition", runsOn, "    if: github.event_name == 'push'\n" + runsOn, 1, everyRun},
		{"a label skips a pull request", runsOn, "    if: \"!contains(github.event.pull_request.labels.*.name, 'skip-ci')\"\n" + runsOn, 1, everyRun},
		{"a condition that is false", runsOn, "    if: false\n" + runsOn, 1, everyRun},
		{"a condition on the draft alone", runsOn, "    if: \"!github.event.pull_request.draft\"\n" + runsOn, 1, everyRun},
		{"a draft compared with false", runsOn, "    if: github.event.pull_request.draft == false\n" + runsOn, 1, everyRun},
		{"the draft condition in an expression", runsOn, "    if: ${{ github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft }}\n" + runsOn, 1, everyRun},
		{"a merge_group condition", runsOn, "    if: github.event_name != 'merge_group'\n" + runsOn, 1, everyRun},
		{"types that leave out synchronize", trigger, "  pull_request:\n    types: [opened, reopened]\n", 1, "must run on the pull_request types opened, synchronize, reopened, but the trigger leaves out synchronize"},
		{"one type as a string", trigger, "  pull_request:\n    types: opened\n", 1, "the trigger leaves out synchronize, reopened"},
		{"GitHub's default types listed", trigger, "  pull_request:\n    types: [opened, synchronize, reopened]\n", 0, ""},
		{"types this check cannot read", trigger, "  pull_request:\n    types: {opened: true}\n", 3, "UNKNOWN: .github/workflows/ci.yaml's pull_request trigger: its types are not a string or a list of strings"},
		{"a pull_request trigger that is not a mapping", trigger, "  pull_request: opened\n", 3, "UNKNOWN: .github/workflows/ci.yaml's pull_request trigger: not a YAML mapping"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text := workflow
			if tc.old != "" {
				if text = strings.Replace(workflow, tc.old, tc.new, 1); text == workflow {
					t.Fatalf("the workflow holds no %q to replace", tc.old)
				}
			}
			r := readFixture[requiredSetRecord](t, "required-set", "cutover-base")
			withCI(text)(&r)
			code, out := runRequiredSet(t, r, nil)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, out)
		})
	}
}

// A pull_request filter applies to the whole workflow, and ci must run for every pull request into
// main, so the trigger takes no branch or path filter at all, whatever its value.
func TestRequiredSetRefusesEveryPullRequestFilter(t *testing.T) {
	t.Parallel()
	const (
		types    = "    types: [opened, synchronize, reopened]\n"
		workflow = "on:\n  pull_request:\n" + types + stagingPush + "jobs:\n  ci:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: 'true'\n"
	)
	refused := func(key string) string {
		return fmt.Sprintf(`.github/workflows/ci.yaml's pull_request trigger has a %s filter, but job "ci" must run for every pull request into main, so the trigger takes no branch or path filter`, key)
	}
	for _, tc := range []struct {
		name, filter string
		code         int
		fault        string
	}{
		{"no filter", "", 0, ""},
		{"branches naming main", "    branches: [main]\n", 1, refused("branches")},
		{"branches with an empty pattern", "    branches: ['main', '']\n", 1, refused("branches")},
		{"branches with a bare negation", "    branches: ['main', '!']\n", 1, refused("branches")},
		{"branches with a star before an optional letter", "    branches: ['ma*?in']\n", 1, refused("branches")},
		{"an empty branches list", "    branches: []\n", 1, refused("branches")},
		{"null branches", "    branches:\n", 1, refused("branches")},
		{"branches-ignore naming main", "    branches-ignore: [main]\n", 1, refused("branches-ignore")},
		{"an empty branches-ignore list", "    branches-ignore: []\n", 1, refused("branches-ignore")},
		{"paths", "    paths: ['docs/**']\n", 1, refused("paths")},
		{"an empty paths list", "    paths: []\n", 1, refused("paths")},
		{"paths-ignore", "    paths-ignore: ['docs/**']\n", 1, refused("paths-ignore")},
		{"an empty paths-ignore list", "    paths-ignore: []\n", 1, refused("paths-ignore")},
		{"a key this check does not read", "    tags: [v1]\n", 3, `UNKNOWN: .github/workflows/ci.yaml's pull_request trigger has the key "tags", which this check does not read`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[requiredSetRecord](t, "required-set", "cutover-base")
			text := strings.Replace(workflow, types, types+tc.filter, 1)
			if tc.filter != "" && text == workflow {
				t.Fatal("the filter changes nothing in its workflow")
			}
			withCI(text)(&r)
			code, out := runRequiredSet(t, r, nil)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, out)
		})
	}
}

func TestRequiredSetRefusesTheSplitLayout(t *testing.T) {
	t.Parallel()
	r := readFixture[requiredSetRecord](t, "required-set", "cutover-base")
	withoutCheck("ci")(&r)
	withCheck("ci-ok", githubActionsAppID)(&r)
	withCheck("pr-title", githubActionsAppID)(&r)
	withCheck("merge-bot", legionAppID)(&r)
	withCI("on: merge_group\njobs:\n  ci-ok: {runs-on: ubuntu-24.04}\n  pr-title: {runs-on: ubuntu-24.04}\n")(&r)
	code, text := runRequiredSet(t, r, nil)
	checkResult(t, fixtureCase{"split layout", 1, "ruleset has extra required check ci-ok"}, code, text)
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
				{fixtureCase{"absent", 3, "parameters.require_code_owner_review"}, withoutParameter("pull_request", setting)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					code, text := runRequiredSet(t, r, tc.raw)
					checkResult(t, tc.fixtureCase, code, text)
				})
			}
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

func TestRequiredSetLiveRead(t *testing.T) {
	t.Parallel()
	const notProtected = `{"message":"Branch not protected","status":"404"}`
	for _, tc := range []struct {
		name             string
		edit             func(*requiredSetRecord)
		sha, contents    string
		protectionStatus int
		protection       string
		unreadResponse   bool
		ambiguous        string
		code             int
		want             string
	}{
		{name: "push trigger", edit: withCI("on: [pull_request, push]" + ciJobs), protectionStatus: http.StatusNotFound, protection: notProtected, code: 1, want: "has a push trigger"},
		{name: "contents GitHub did not send", contents: `{"path":".github/workflows/ci.yaml","sha":"abc123","encoding":"none","content":""}`, protectionStatus: http.StatusNotFound, protection: notProtected, code: 3, want: "ci.yaml"},
		{name: "text that does not hash to its sha", sha: "0000000000000000000000000000000000000001", protectionStatus: http.StatusNotFound, protection: notProtected, code: 3, want: "whose git blob hash is 6cf76a90494465bc909eefd83adb9aa64044bcdc, not its sha 0000000000000000000000000000000000000001"},
		{name: "a SHA-256 repository's ci.yaml at its 64-digit sha", sha: "3b8edf27639f1e0493633fa5c3e0839473b2d454a9d6fb97049992bfb9e4266e", protectionStatus: http.StatusNotFound, protection: notProtected, code: 0, want: `classic branch protection: HTTP 404 "Branch not protected"`},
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
			fixture := readFixture[requiredSetRecord](t, "required-set", "cutover-base")
			if tc.edit != nil {
				tc.edit(&fixture)
			}
			if tc.ambiguous == "before" {
				fixture.Before = []byte(strings.Replace(string(fixture.Before), "{", `{"ID":999,`, 1))
			}
			sha := cmp.Or(tc.sha, fixture.CIWorkflow.SHA)
			contents := cmp.Or(tc.contents, fmt.Sprintf(`{"path":".github/workflows/ci.yaml","sha":%q,"encoding":"base64","content":%q}`, sha, base64.StdEncoding.EncodeToString([]byte(fixture.CIWorkflow.Text))))
			var ref string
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
			if tc.contents == "" && (recorded.CIWorkflow.SHA != sha || recorded.CIWorkflow.Repo != "acme/widgets" || recorded.CIWorkflow.Ref != "main" || recorded.CIWorkflow.Text != fixture.CIWorkflow.Text) {
				t.Fatalf("record lost the ci.yaml it read: %+v", recorded.CIWorkflow)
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
	before := filepath.Join("testdata", "required-set", "cutover-base.json")
	code := run(t.Context(), []string{"required-set", "--github-api", server.URL, "--profile", "cutover", "--before", before}, &stdout, &stderr)
	checkResult(t, fixtureCase{"repository omitted", 2, "--repo"}, code, stdout.String()+stderr.String())
}

func TestRequiredSetUsesOperatorCheckAndJobNames(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, job, check, prefix, diagnostic string
		code                                 int
	}{
		{"matching deployment", "validate", "release assurance", "scratch/candidate/", "PASS: required-set", 0},
		{"wrong job", "wrong_job", "release assurance", "scratch/candidate/", `unexpected job "validate"`, 1},
		{"wrong check", "validate", "other assurance", "scratch/candidate/", "must keep the check name", 1},
		{"wrong trigger", "validate", "release assurance", "scratch/another/", "has no push trigger for scratch/another/**", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := operatorRequiredSetRecord(t)
			fixture.Target.CIJob, fixture.Target.CICheck = "", ""
			fixture.Target.MergeBotCheck, fixture.Target.RefPrefix = "", ""
			editChecks(func(checks []requiredCheck) []requiredCheck {
				checks[0].Context = "queue approval"
				return checks
			})(&fixture)
			before := strings.ReplaceAll(string(fixture.Before), `"context":"ci"`, `"context":"release assurance"`)
			fixture.Before = json.RawMessage(before)
			withCI(`on:
  pull_request:
  push:
    branches: ['scratch/candidate/**']
jobs:
  validate:
    name: release assurance
    runs-on: [self-hosted, linux]
    steps:
      - run: "true"
`)(&fixture)
			code, text := replayRequiredSet(t, fixture, nil,
				"--ci-job", test.job, "--ci-check", test.check, "--merge-bot-check", "queue approval", "--ref-prefix", test.prefix)
			checkResult(t, fixtureCase{test.name, test.code, test.diagnostic}, code, text)
		})
	}
}

func operatorRequiredSetRecord(t *testing.T) requiredSetRecord {
	t.Helper()
	const rulesetID, ciApp, mergeBotApp = 7462, int64(902), int64(903)
	fixture := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
	fixture.Repo = "acme/widgets"
	fixture.Target = &requiredSetTarget{
		RulesetID: rulesetID, Branch: "release/stable", Workflow: ".github/workflows/verify.yml",
		CIAppID: ciApp, MergeBotAppID: mergeBotApp,
		CIJob: "ci", CICheck: "ci", MergeBotCheck: "merge-bot", RefPrefix: "automation/merge-bot/",
	}
	fixture.Ruleset.ID = rulesetID
	fixture.Ruleset.Source = fixture.Repo
	for i := range *fixture.MainRules {
		(*fixture.MainRules)[i].RulesetID = rulesetID
		(*fixture.MainRules)[i].Source = fixture.Repo
	}
	checkFrom("merge-bot", new(mergeBotApp))(&fixture)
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
	fixture.CIWorkflow.Repo = "acme/widgets"
	fixture.CIWorkflow.Ref = "release/stable"
	fixture.CIWorkflow.Path = ".github/workflows/verify.yml"
	return fixture
}

func TestRequiredSetReplaysAnOperatorRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mergeBotApp int64
		want        fixtureCase
	}{
		{903, fixtureCase{"operator App", 0, "at release/stable"}},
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
				case "/repos/acme/widgets/contents/.github/workflows/verify.yml":
					if ref := r.URL.Query().Get("ref"); ref != tc.branch {
						t.Errorf("workflow read at ref %q, want %q", ref, tc.branch)
					}
					_, _ = fmt.Fprintf(w, `{"path":".github/workflows/verify.yml","sha":%q,"encoding":"base64","content":%q}`,
						fixture.CIWorkflow.SHA, base64.StdEncoding.EncodeToString([]byte(fixture.CIWorkflow.Text)))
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
				"--profile", "cutover", "--before", before, "--record", record, "--workflow", ".github/workflows/verify.yml",
				"--ci-app-id", "902", "--merge-bot-app-id", "903", "--ci-job", "ci", "--ci-check", "ci",
				"--merge-bot-check", "merge-bot", "--ref-prefix", "automation/merge-bot/"}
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
		"--workflow", ".github/workflows/verify.yml", "--ci-app-id", "902", "--merge-bot-app-id", "903")
	checkResult(t, fixtureCase{"replay names a different repository", 3, `--repo names other/widgets, but the record is for "acme/widgets"`}, code, text)
}

func TestRequiredSetReplayReportsTheAppIDs(t *testing.T) {
	t.Parallel()
	fixture := operatorRequiredSetRecord(t)
	fixture.DispatchAppID = new(int64(905))
	code, text := replayRequiredSet(t, fixture, nil, "--repo", "ACME/Widgets", "--ruleset-id", "7462",
		"--branch", "release/stable", "--workflow", ".github/workflows/verify.yml",
		"--ci-app-id", "902", "--merge-bot-app-id", "903")
	t.Logf("matching target exit=%d\n%s", code, text)
	checkResult(t, fixtureCase{"matching replay", 0, "PASS: required-set"}, code, text)
	for _, want := range []string{"--ci-app-id=902", "--merge-bot-app-id=903", "DISPATCH_APP_ID=905"} {
		if !strings.Contains(text, want) {
			t.Errorf("passing summary does not name %q", want)
		}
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
		{"--workflow", ".github/workflows/other.yml", ".github/workflows/verify.yml"},
		{"--ci-app-id", "901", "902"},
		{"--merge-bot-app-id", "904", "903"},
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
		"--branch=", "--workflow=", "--ci-job=", "--ci-check=", "--merge-bot-check=", "--ref-prefix=",
		"--ruleset-id=0", "--ci-app-id=0", "--merge-bot-app-id=0",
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
	const want = "--profile, --before, --before-taken and --rollback-started apply to a live run, not to --from-file: the record names its own"
	for _, name := range []string{"--profile", "--before", "--before-taken", "--rollback-started"} {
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
		"--workflow", ".github/workflows/verify.yml", "--ci-app-id", "902", "--merge-bot-app-id", "903"}

	code, text := replayRequiredSet(t, fixture, nil, flags...)
	checkResult(t, fixtureCase{"complete audit inputs", 0, "ruleset: 7462 on release/stable (acme/widgets)"}, code, text)
	for _, field := range []string{"repo", "profile", "target", "target.ruleset_id", "target.branch", "target.workflow", "target.ci_app_id", "target.merge_bot_app_id"} {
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

func TestRequiredSetReplayNamesMissingConditionalInputs(t *testing.T) {
	t.Parallel()
	target := &requiredSetTarget{
		RulesetID: 12331919, Branch: "main", Workflow: ".github/workflows/ci.yaml",
		CIAppID: 15368, MergeBotAppID: 5341240,
		CIJob: "ci", CICheck: "ci", MergeBotCheck: "merge-bot", RefPrefix: "automation/merge-bot/",
	}
	for _, tc := range []struct{ field, fixture string }{
		{"dispatch_app_id", "profile-cutover"},
		{"before_taken", "profile-cutover-rollback-unwritten"},
		{"rollback_started", "profile-cutover-rollback-unwritten"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			record := readFixture[requiredSetRecord](t, "required-set", tc.fixture)
			record.Target = target
			if tc.field == "dispatch_app_id" {
				withCheck("Dispatch verification", testDispatchApp)(&record)
				withBeforeCheck("Dispatch verification", testDispatchApp)(&record)
			}
			code, text := replayRequiredSet(t, record, nil)
			checkResult(t, fixtureCase{"complete conditional inputs", 0, "PASS: required-set"}, code, text)
			code, text = replayRequiredSet(t, record, func(record map[string]any) { delete(record, tc.field) })
			t.Logf("deleted %s, exit=%d\n%s", tc.field, code, text)
			checkResult(t, fixtureCase{tc.field, 3, "recording is missing " + tc.field}, code, text)
		})
	}
}

func TestRequiredSetRerecordKeepsReplayInputs(t *testing.T) {
	t.Parallel()
	fixture := operatorRequiredSetRecord(t)
	fixture.Target.MergeBotAppID = 904
	record := filepath.Join(t.TempDir(), "rerecorded.json")
	code, text := replayRequiredSet(t, fixture, nil, "--branch", "release/stable", "--workflow", ".github/workflows/verify.yml",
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
	fixture = withMember(fixture, `"target":{"ruleset_id":12331919,"branch":"main","workflow":".github/workflows/ci.yaml","ci_app_id":15368,"merge_bot_app_id":5341240,"ci_job":"ci","ci_check":"ci","merge_bot_check":"merge-bot","ref_prefix":"automation/merge-bot/"}`)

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
		{name: "missing-workflow-path", field: "ci_workflow.path", edit: func(m map[string]any) { delete(m["ci_workflow"].(map[string]any), "path") }},
		{name: "missing-workflow-ref", field: "ci_workflow.ref", edit: func(m map[string]any) { delete(m["ci_workflow"].(map[string]any), "ref") }},
		{name: "missing-workflow-sha", field: "ci_workflow.sha", edit: func(m map[string]any) { delete(m["ci_workflow"].(map[string]any), "sha") }},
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
		{name: "missing-ci-job", field: "target.ci_job", edit: func(m map[string]any) { delete(m["target"].(map[string]any), "ci_job") }},
		{name: "unknown-workflow-key", field: "ci_workflow.extra", edit: func(m map[string]any) { m["ci_workflow"].(map[string]any)["extra"] = true }},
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
		fixture    string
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
		{name: "retarget-branch-and-workflow", want: "main_rules_scope", raw: func(m map[string]any) {
			set("maintenance", "target", "branch")(m)
			set("maintenance", "ci_workflow", "ref")(m)
		}},
		{name: "protection-from-another-branch", want: "main_protection_scope.branch", raw: func(m map[string]any) {
			set("maintenance", "main_protection_scope", "branch")(m)
		}},
		{name: "rules-from-another-repository", want: "main_rules_scope.repo", raw: func(m map[string]any) {
			set("cybermonklabs/another", "main_rules_scope", "repo")(m)
		}},
		{name: "missing-workflow-repo", want: "ci_workflow.repo", raw: drop("ci_workflow", "repo")},
		{name: "missing-workflow-text", want: "ci_workflow.text", raw: drop("ci_workflow", "text")},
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
		{name: "empty-both-bypass-lists", want: "no bypass actor", raw: bothSnapshots("bypass_actors", []any{})},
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
		{name: "missing-update-time", want: "updated_at is unread", fixture: "profile-cutover-rollback-unwritten", raw: drop("before", "updated_at")},
		{name: "empty-workflow-trigger-list", want: "names no event", edit: withCI("on: []" + ciJobs)},
		{name: "missing-workflow-jobs", want: "enumerated no jobs", edit: withCI(stagingOn)},
		{name: "empty-workflow-jobs", want: "enumerated no jobs", edit: withCI(stagingOn + "jobs: {}\n")},
		{name: "empty-workflow-job", want: `job "ci" enumerated no fields`, edit: withCI(stagingOn + "jobs:\n  ci: {}\n")},
		{name: "empty-workflow-push-branch-list", want: "push trigger enumerated no branches", edit: withCI("on:\n  pull_request:\n  push:\n    branches: []" + ciJobs)},
		{name: "empty-workflow-pr-type-list", want: "pull_request trigger enumerated no types", edit: withCI("on:\n  pull_request:\n    types: []\n" + stagingPush + ciJobs)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := readFixture[requiredSetRecord](t, "required-set", cmp.Or(tc.fixture, "profile-cutover"))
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
		"triggers: pull_request, push",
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
	t.Run("zero reviews with no verification evidence", func(t *testing.T) {
		r := readFixture[requiredSetRecord](t, "required-set", "no-review-or-verification")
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
	for _, tc := range []struct {
		name, workflow, want string
		exit                 int
	}{
		{"job with only metadata", stagingOn + "jobs:\n  ci:\n    name: ci\n    runs-on: ubuntu-24.04\n", "jobs.ci.steps", 3},
		{"unrecognized activity", "on:\n  pull_request:\n    types: [opened, synchronize, reopened, unrecognized_event]\n" + stagingPush + ciJobs, "unrecognized_event", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
			withCI(tc.workflow)(&r)
			code, output := runRequiredSet(t, r, nil)
			t.Logf("exit=%d\n%s", code, output)
			checkResult(t, fixtureCase{tc.name, tc.exit, tc.want}, code, output)
		})
	}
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

func TestRequiredSetNeedsEvidenceThatTheJobCanRun(t *testing.T) {
	t.Parallel()
	const job = stagingOn + "jobs:\n  ci:\n"
	for _, tc := range []struct {
		name, body, want string
		exit             int
	}{
		{"missing runner", "    steps: [{run: 'true'}]\n", "jobs.ci.runs-on", 3},
		{"metadata only", "    name: ci\n    runs-on: ubuntu-24.04\n", "jobs.ci.steps", 3},
		{"unread reusable job", "    uses: nonsense\n", "jobs.ci.uses", 3},
		{"referenced workflow without its check evidence", "    uses: ./.github/workflows/shared.yml\n", "jobs.ci.uses", 3},
		{"conflicting step", "    runs-on: ubuntu-24.04\n    steps: [{run: 'true', uses: actions/checkout@v4}]\n", "jobs.ci.steps[0]", 3},
		{"readable runner and step", "    runs-on: [self-hosted, linux]\n    steps: [{run: 'true'}]\n", "PASS: required-set", 0},
		// GitHub selects a self-hosted runner group with a mapping, which is neither a label
		// nor a list of labels: https://docs.github.com/en/actions/writing-workflows/workflow-syntax-for-github-actions#jobsjob_idruns-on
		{"a self-hosted runner group", "    runs-on:\n      group: builders\n      labels: [linux, x64]\n    steps: [{run: 'true'}]\n", "PASS: required-set", 0},
		{"a runner group alone", "    runs-on: {group: builders}\n    steps: [{run: 'true'}]\n", "PASS: required-set", 0},
		{"runner labels alone in a mapping", "    runs-on: {labels: [linux]}\n    steps: [{run: 'true'}]\n", "PASS: required-set", 0},
		{"a runner mapping that names neither", "    runs-on: {other: x}\n    steps: [{run: 'true'}]\n", "jobs.ci.runs-on", 3},
		{"a runner group that is not a name", "    runs-on: {group: [builders]}\n    steps: [{run: 'true'}]\n", "jobs.ci.runs-on.group", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
			withCI(job + tc.body)(&fixture)
			exit, output := runRequiredSet(t, fixture, nil)
			t.Logf("exit=%d\n%s", exit, output)
			checkResult(t, fixtureCase{tc.name, tc.exit, tc.want}, exit, output)
			if tc.exit == 3 && (strings.Contains(output, "FAIL:") || strings.Contains(output, "PASS:")) {
				t.Fatal("unreadable execution evidence produced a conclusive verdict")
			}
		})
	}
}

func TestRequiredSetRefusesUnreadSelectorsAndEvents(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		edit       func(*requiredSetRecord)
		raw        func(map[string]any)
	}{
		{"numeric selector in both snapshots", "conditions.ref_name.include[0]", nil, includeEvidence([]any{0}, []any{0})},
		{"numeric selector compared with null", "conditions.ref_name.include[0]", nil, includeEvidence([]any{0}, []any{nil})},
		{"blank workflow event", "on.pull_request.types[3]", withCI(
			"on:\n  pull_request:\n    types: [opened, synchronize, reopened, '']\n" + stagingPush + ciJobs), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := readFixture[requiredSetRecord](t, "required-set", "profile-cutover")
			if tc.edit != nil {
				tc.edit(&r)
			}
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

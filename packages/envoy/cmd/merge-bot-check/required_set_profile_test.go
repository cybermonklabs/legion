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
)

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
		{"unwritten-taken-time-unrecorded", unwritten, func(r *requiredSetRecord) { r.BeforeTaken = nil }, nil, 3, "holds no time the --before record was taken or the rollback started"},
		{"unwritten-rollback-start-unrecorded", unwritten, func(r *requiredSetRecord) { r.RollbackStarted = nil }, nil, 3, "holds no time the --before record was taken or the rollback started"},
		{"unwritten-updated-at-unread", unwritten, func(r *requiredSetRecord) { r.Ruleset.UpdatedAt = nil }, nil, 3, "updated_at is unread"},

		{"cutover-main-still-requires-ci", cutover, addMainCheck("ci", githubActionsAppID), nil, 1, "main has extra required check ci"},
		{"cutover-main-lacks-merge-bot", cutover, dropMainCheck("merge-bot"), nil, 1, "main lacks required check merge-bot"},
		{"trigger-removed-main-still-requires-ci", removed, addMainCheck("ci", githubActionsAppID), nil, 1, "main has extra required check ci"},
		{"trigger-removed-main-lacks-merge-bot", removed, dropMainCheck("merge-bot"), nil, 1, "main lacks required check merge-bot"},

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

		{"a-pull-request-parameter-changed-since-the-record", cutover, nil, setParameter("before", "pull_request", "dismiss_stale_reviews_on_push", true), 1, "ruleset 12331919's pull_request rule has dismiss_stale_reviews_on_push false, and the --before record has true; the profile cutover changes only its required check ci to merge-bot"},
		{"a-pull-request-parameter-the-check-names-no-field-for", cutover, nil, setParameter("ruleset", "pull_request", "require_extra_approval_for_unattributed_changes", false), 1, "pull_request rule has require_extra_approval_for_unattributed_changes false, and the --before record has true"},
		{"a-nested-pull-request-parameter", rollback, nil, setParameter("ruleset", "pull_request", "dismissal_restriction", map[string]any{"enabled": true, "allowed_actors": []any{}}), 1, `pull_request rule has dismissal_restriction {"allowed_actors":[],"enabled":true}, and the --before record has {"allowed_actors":[],"enabled":false}`},
		{"a-pull-request-parameter-only-in-the-record", cutover, nil, setParameter("ruleset", "pull_request", "required_review_thread_resolution", nil), 1, "pull_request rule has required_review_thread_resolution none, and the --before record has false"},
		{"the-approving-review-count-changed", cutover, nil, setParameter("ruleset", "pull_request", "required_approving_review_count", 0), 1, "pull_request rule has required_approving_review_count 0, and the --before record has 1"},
		{"a-required-checks-parameter-changed", removed, nil, setParameter("ruleset", "required_status_checks", "do_not_enforce_on_create", true), 1, "required_status_checks rule has do_not_enforce_on_create true, and the --before record has false"},
		{"a-rule-added-since-the-record", cutover, func(r *requiredSetRecord) {
			r.Ruleset.Rules = append(r.Ruleset.Rules, rulesetEntry{Type: "creation"})
		}, nil, 1, "ruleset 12331919 has 1 creation rules, and the --before record has 0"},
		{"a-record-of-another-ruleset", cutover, nil, func(m map[string]any) { m["before"].(map[string]any)["id"] = 99 }, 1, "the --before record holds ruleset 99, not 12331919"},
		{"no-record", cutover, func(r *requiredSetRecord) { r.Before = nil }, nil, 3, "the record holds no --before record of ruleset 12331919"},
		{"a-record-that-is-not-a-ruleset", cutover, func(r *requiredSetRecord) { r.Before = json.RawMessage(`[1]`) }, nil, 3, "the --before record is not a ruleset"},
		{"a-record-with-no-rules", cutover, func(r *requiredSetRecord) { r.Before = json.RawMessage(`{"id":12331919,"rules":[]}`) }, nil, 3, "the --before record of ruleset 12331919 enumerated no rules"},

		{"conditions-changed-after-the-record", cutover, nil, func(m map[string]any) {
			include := m["ruleset"].(map[string]any)["conditions"].(map[string]any)["ref_name"].(map[string]any)
			include["include"] = append(include["include"].([]any), "refs/heads/staging")
		}, 1, `ruleset 12331919 has conditions {"ref_name":{"exclude":[],"include":["~DEFAULT_BRANCH","refs/heads/staging"]}}, and the --before record has {"ref_name":{"exclude":[],"include":["~DEFAULT_BRANCH"]}}`},
		{"name-changed-after-the-record", cutover, func(r *requiredSetRecord) { r.Ruleset.Name = "main-renamed" }, nil, 1, `ruleset 12331919 has name "main-renamed", and the --before record has "main"`},
		{"target-changed-after-the-record", cutover, func(r *requiredSetRecord) { r.Ruleset.Target = "tag" }, nil, 1, `ruleset 12331919 has target "tag", and the --before record has "branch"`},
		{"a-record-with-an-empty-bypass-list", cutover, editBefore(func(before *ruleset) { before.BypassActors = []bypassActor{} }), nil, 1, "ruleset 12331919's bypass_actors are [RepositoryRole 5 in mode always], and the --before record's are []"},
		{"a-record-with-no-bypass-list", cutover, nil, func(m map[string]any) { delete(m["before"].(map[string]any), "bypass_actors") }, 3, "the --before record holds no bypass_actors"},
		{"a-record-with-no-required-checks", cutover, nil, setParameter("before", "required_status_checks", "required_status_checks", nil), 1, "the --before record requires no checks, so it is not ruleset 12331919 before the write; the profile cutover starts from ci from App 15368"},
		{"a-post-cutover-ruleset-as-the-record", cutover, func(r *requiredSetRecord) { r.Before = rulesetJSON(r.Ruleset) }, nil, 1, "the --before record has extra required check merge-bot"},
		{"a-pre-cutover-ruleset-as-the-rollback-record", rollback, func(r *requiredSetRecord) { r.Before = rulesetJSON(r.Ruleset) }, nil, 1, "the --before record has extra required check ci"},
		{"dispatch-verification-dropped-by-the-write", cutover, withBeforeCheck("Dispatch verification", testDispatchApp), nil, 1, "ruleset 12331919 requires merge-bot from App 5341240; from the --before record's Dispatch verification from App 5341305, ci from App 15368, the profile cutover allows exactly Dispatch verification from App 5341305, merge-bot from App 5341240"},
		{"dispatch-verification-added-by-the-write", cutover, withCheck("Dispatch verification", testDispatchApp), nil, 1, "the profile cutover allows exactly merge-bot from App 5341240"},
		{"main-has-a-pull-request-rule-from-another-ruleset", cutover, func(r *requiredSetRecord) {
			*r.MainRules = appendJSON(*r.MainRules, `{"type":"pull_request","ruleset_id":99,"parameters":{"required_approving_review_count":0,"require_code_owner_review":false,"allowed_merge_methods":["merge"]}}`)
		}, nil, 1, "main has a pull_request rule from ruleset 99, not only rules from ruleset 12331919"},
		{"main-holds-only-the-required-checks-rule", cutover, func(r *requiredSetRecord) {
			*r.MainRules = slices.DeleteFunc(*r.MainRules, func(rule branchRule) bool { return rule.Type != "required_status_checks" })
		}, nil, 1, "main holds 0 deletion rules from ruleset 12331919, and the ruleset has 1, so GitHub does not apply the ruleset to main as recorded"},
		{"main-pull-request-parameter-differs", cutover, nil, setMainParameter("pull_request", "dismiss_stale_reviews_on_push", true), 1, "main's pull_request rule from ruleset 12331919 has dismiss_stale_reviews_on_push true, and the ruleset has false"},
		{"dispatch-app-5341240-pinned-on-both-reads", cutover, both(withDispatchApp(new(legionAppID)), withCheck("Dispatch verification", legionAppID), withBeforeCheck("Dispatch verification", legionAppID)), nil, 0, ""},
		{"dispatch-verification-from-5341305-while-the-dispatch-app-is-5341240", cutover, both(withDispatchApp(new(legionAppID)), withCheck("Dispatch verification", testDispatchApp), withBeforeCheck("Dispatch verification", testDispatchApp)), nil, 1, "ruleset accepts Dispatch verification from App 5341305, not App 5341240"},
		{"dispatch-verification-with-no-dispatch-app", cutover, both(withDispatchApp(nil), withCheck("Dispatch verification", testDispatchApp), withBeforeCheck("Dispatch verification", testDispatchApp)), nil, 3, "a read requires Dispatch verification, and the record names no DISPATCH_APP_ID"},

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
		{"bypass-empty", cutover, func(r *requiredSetRecord) { r.Ruleset.BypassActors = []bypassActor{} }, nil, 1, "ruleset has 0 bypass actors, not exactly one"},
		{"bypass-second-entry", cutover, withBypass(bypassActor{new(int64(5)), "RepositoryRole", "always"}, bypassActor{new(int64(5)), "RepositoryRole", "always"}), nil, 1, "ruleset has 2 bypass actors, not exactly one"},
		{"bypass-admin-in-mode-pull-request", cutover, withBypass(bypassActor{new(int64(5)), "RepositoryRole", "pull_request"}), nil, 1, `ruleset bypass actor RepositoryRole 5 in mode "pull_request" is not RepositoryRole 5 in mode "always"`},
		{"bypass-null", cutover, func(r *requiredSetRecord) { r.Ruleset.BypassActors = nil }, nil, 3, "ruleset bypass_actors is unreadable"},
		{"bypass-absent", cutover, nil, withoutRulesetKey("bypass_actors"), 3, "ruleset bypass_actors is unreadable"},
		{"classic-protection-requires-a-check", cutover, withProtection(`{"http_status":200,"required_status_checks":{"contexts":["ci"],"checks":[{"context":"ci","app_id":15368}]}}`), nil, 1, "main's classic branch protection requires status checks ci"},
		{"classic-protection-refused", cutover, withProtection(`{"http_status":403,"message":"Resource not accessible by integration"}`), nil, 3, "main's classic branch protection is unreadable: HTTP 403"},

		{"an-unknown-profile", cutover, func(r *requiredSetRecord) { r.Profile = "stage" }, nil, 3, `the record names the profile "stage", not one of cutover, cutover-rollback, cutover-rollback-unwritten, trigger-removed`},
		{"no-profile", cutover, func(r *requiredSetRecord) { r.Profile = "" }, nil, 3, `the record names the profile ""`},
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets":
			_, _ = fmt.Fprint(w, `{"full_name":"acme/widgets","default_branch":"main"}`)
		case "/repos/acme/widgets/rulesets/12331919":
			_ = json.NewEncoder(w).Encode(fixture.Ruleset)
		case "/repos/acme/widgets/rules/branches/main":
			_ = json.NewEncoder(w).Encode(fixture.MainRules)
		case "/repos/acme/widgets/branches/main/protection":
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"message":"Branch not protected","status":"404"}`)
		case "/repos/acme/widgets/contents/.github/workflows/ci.yaml":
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
			args := []string{"required-set", "--repo", "acme/widgets", "--github-api", server.URL, "--profile", "cutover", "--before", before, "--record", record}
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

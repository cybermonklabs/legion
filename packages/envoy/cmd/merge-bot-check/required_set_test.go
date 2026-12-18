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
	"strconv"
	"strings"
	"testing"
)

func TestRequiredSetFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"today", 3, "ci-ok"},
		{"cutover-base", 0, ""},
		{"cutover", 0, ""},
		{"cutover-changed-settings", 1, "the cutover's write (version 101 at 2026-12-18T06:00:00Z) changed max_entries_to_build from 5 to 50"},
		{"cutover-changed-merge", 1, "the cutover's write (version 101 at 2026-12-18T06:00:00Z) changed max_entries_to_merge from 20 to 10"},
		{"cutover-keeps-raised-settings", 1, "the cutover's write (version 101 at 2026-12-18T06:00:00Z) leaves 50 entries to build and 10 to merge, not 5 and 10"},
		{"cutover-changes-queue-mode", 1, "the cutover's write (version 101 at 2026-12-18T06:00:00Z) changed the merge queue's check_response_timeout_minutes, grouping_strategy, merge_method, min_entries_to_merge, min_entries_to_merge_wait_minutes"},
		{"history-without-merge-bot-write", 3, "version 100, the newest in the history of ruleset 12331919, holds other rules than the ruleset read"},
		{"oldest-retained-requires-merge-bot", 3, "the write that made merge-bot required is older than GitHub's history"},
		{"history-empty", 3, "the history of ruleset 12331919 holds no version"},
		{"ruleset-other-id", 1, "holds ruleset 25817641, not 12331919"},
		{"ruleset-disabled", 1, "enforcement is disabled"},
		{"ruleset-evaluate", 1, "enforcement is evaluate"},
		{"ruleset-no-enforcement", 3, "records no enforcement"},
		{"ruleset-empty", 3, "enumerated no rules"},
		{"ruleset-no-required-checks", 3, "enumerated no required checks"},
		{"bypass-null", 3, "ruleset bypass_actors is unreadable"},
		{"bypass-missing", 3, "ruleset bypass_actors is unreadable"},
		{"bypass-admin-pull-request", 0, ""},
		{"bypass-admin-always", 1, `ruleset bypass actor RepositoryRole 5 in mode "always" is not RepositoryRole 5 in mode "pull_request"`},
		{"bypass-admin-exempt", 1, `ruleset bypass actor RepositoryRole 5 in mode "exempt" is not`},
		{"bypass-admin-no-id", 1, `ruleset bypass actor RepositoryRole with no id in mode "pull_request" is not`},
		{"bypass-role-2", 1, `ruleset bypass actor RepositoryRole 2 in mode "pull_request" is not`},
		{"bypass-integration", 1, `ruleset bypass actor Integration 5341240 in mode "always" is not`},
		{"bypass-team", 1, `ruleset bypass actor Team 5 in mode "pull_request" is not`},
		{"bypass-deploy-key", 1, `ruleset bypass actor DeployKey with no id in mode "always" is not`},
		{"bypass-user", 1, `ruleset bypass actor User 5 in mode "pull_request" is not`},
		{"bypass-org-admin", 1, `ruleset bypass actor OrganizationAdmin 1 in mode "pull_request" is not`},
		{"bypass-mixed", 1, `ruleset bypass actor Integration 5341240 in mode "always" is not`},
		{"main-unread", 3, "holds no rules for main"},
		{"main-no-rules", 1, "main lacks required check pr-title"},
		{"main-other-ruleset", 1, "main has required checks from ruleset 99"},
		{"main-not-12331919", 1, "main has required checks from ruleset 99"},
		{"main-extra-check", 1, "main has extra required check ci-ok"},
		{"main-no-merge-queue", 1, "main has no merge_queue rule from ruleset 12331919"},
		{"main-merge-queue-other-ruleset", 1, "main has no merge_queue rule from ruleset 12331919"},
		{"main-workflows-rule", 1, "main has a workflows rule from ruleset 77"},
		{"protection-required-checks", 1, "main's classic branch protection requires status checks ci-ok"},
		{"protection-unreadable", 3, "main's classic branch protection is unreadable: HTTP 403"},
		{"protection-not-found", 3, "main's classic branch protection is unreadable: HTTP 404"},
		{"protection-unrecorded", 3, "the record holds no classic branch protection for main"},
		{"protection-disabled", 0, ""},
		{"protection-no-required-checks", 0, ""},
		{"cutover-extra-ci-ok", 1, "ci-ok"},
		{"cutover-extra-other", 1, "unexpected-check"},
		{"cutover-legion-verdict", 1, "legion-verdict"},
		{"cutover-private-names", 1, "private-names"},
		{"lacks-pr-title", 1, "lacks required check pr-title"},
		{"lacks-merge-bot", 1, "lacks required check merge-bot"},
		{"pr-title-other-app", 1, "pr-title from App 5341240"},
		{"merge-bot-other-app", 1, "merge-bot from App 15368"},
		{"merge-bot-any-app", 1, "merge-bot from any App"},
		{"legion-verification-other-app", 1, "Legion verification from App 15368"},
		{"ci-merge-group", 1, "still has a merge_group trigger"},
		{"ci-merge-group-list", 1, "still has a merge_group trigger"},
		{"ci-merge-group-scalar", 1, "still has a merge_group trigger"},
		{"ci-alias-list", 1, "still has a merge_group trigger"},
		{"ci-alias-key", 1, "still has a merge_group trigger"},
		{"ci-alias-on", 1, "still has a merge_group trigger"},
		{"ci-alias-on-key", 1, "still has a merge_group trigger"},
		{"ci-merge-key", 3, "merge key"},
		{"ci-missing", 3, "holds no text"},
		{"ci-other-path", 1, "holds .github/workflows/pr-title.yaml at main, not .github/workflows/ci.yaml at main"},
		{"ci-other-ref", 1, "holds .github/workflows/ci.yaml at refs/heads/not-main, not .github/workflows/ci.yaml at main"},
		{"ci-sha-mismatch", 1, "text has git blob hash ac26fa9d764705add7cb6a0dcfdab86a08fdf9a2, not its sha 0000000000000000000000000000000000000001"},
		{"ci-block-scalar", 3, "names an event as a block scalar"},
		{"ci-no-triggers", 3, "has no on: key"},
		{"ci-not-yaml", 3, "not YAML"},
		{"ci-not-mapping", 3, "not a YAML mapping"},
		{"ci-two-documents", 3, "more than one YAML document"},
		{"ci-duplicate-on", 3, `repeats the key "on"`},
		{"ci-duplicate-event", 3, `repeats the key "pull_request"`},
		{"ci-on-null", 3, "names an event that is not a non-empty string"},
		{"ci-on-empty", 3, "names an event that is not a non-empty string"},
		{"ci-on-empty-string", 3, "names an event that is not a non-empty string"},
		{"ci-on-empty-list", 3, "names no event"},
		{"ci-list-null-entry", 3, "names an event that is not a non-empty string"},
		{"ci-map-empty-key", 3, "names an event that is not a non-empty string"},
		{"ci-map-complex-key", 3, "has a key that is not a scalar"},
		{"ci-second-document-not-yaml", 3, "not YAML"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "required-set", tc)
		})
	}
}

func TestRequiredSetLiveRead(t *testing.T) {
	t.Parallel()
	const notProtected = `{"message":"Branch not protected","status":"404"}`
	for _, tc := range []struct {
		name, fixture, sha, contents string
		protectionStatus             int
		historyStatus                int
		protection                   string
		code                         int
		want                         string
	}{
		{name: "merge_group trigger", fixture: "ci-merge-group", protectionStatus: http.StatusNotFound, protection: notProtected, code: 1, want: "merge_group"},
		{name: "contents GitHub did not send", fixture: "ci-merge-group", contents: `{"path":".github/workflows/ci.yaml","sha":"abc123","encoding":"none","content":""}`, protectionStatus: http.StatusNotFound, protection: notProtected, code: 3, want: "ci.yaml"},
		{name: "text that does not hash to its sha", fixture: "cutover", sha: "abc123", protectionStatus: http.StatusNotFound, protection: notProtected, code: 3, want: "whose git blob hash is ac26fa9d764705add7cb6a0dcfdab86a08fdf9a2, not its sha abc123"},
		{name: "main not protected", fixture: "cutover", protectionStatus: http.StatusNotFound, protection: notProtected, code: 0, want: "PASS: required-set"},
		{name: "protection the token cannot read", fixture: "cutover", protectionStatus: http.StatusForbidden, protection: `{"message":"Resource not accessible by integration","status":"403"}`, code: 3, want: "main's classic branch protection is unreadable: HTTP 403"},
		{name: "protection hidden as not found", fixture: "cutover", protectionStatus: http.StatusNotFound, protection: `{"message":"Not Found","status":"404"}`, code: 3, want: "main's classic branch protection is unreadable: HTTP 404"},
		{name: "protection that requires a check", fixture: "cutover", protectionStatus: http.StatusOK, protection: `{"required_status_checks":{"contexts":["ci-ok"],"checks":[{"context":"ci-ok","app_id":15368}]}}`, code: 1, want: "main's classic branch protection requires status checks ci-ok"},
		{name: "a history GitHub refuses", fixture: "cutover", protectionStatus: http.StatusNotFound, protection: notProtected, historyStatus: http.StatusForbidden, code: 3, want: "GitHub refused the history of ruleset 12331919: HTTP 403"},
		{name: "a cutover write that raised a queue setting", fixture: "cutover-changed-settings", protectionStatus: http.StatusNotFound, protection: notProtected, code: 1, want: "changed max_entries_to_build from 5 to 50"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture := readFixture[requiredSetRecord](t, "required-set", tc.fixture)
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
				case "/repos/acme/widgets/rulesets/12331919/history":
					if tc.historyStatus != 0 {
						w.WriteHeader(tc.historyStatus)
						_, _ = fmt.Fprint(w, `{"message":"Must have admin rights to Repository."}`)
						return
					}
					versions := []rulesetVersion{}
					for _, v := range fixture.RulesetHistory.Versions {
						v.State = nil
						versions = append(versions, v)
					}
					_ = json.NewEncoder(w).Encode(versions)
				default:
					if id, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/rulesets/12331919/history/"); ok {
						for _, v := range fixture.RulesetHistory.Versions {
							if strconv.FormatInt(v.VersionID, 10) == id {
								_ = json.NewEncoder(w).Encode(v)
								return
							}
						}
					}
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
			// The record's field name is part of its format, so read it as a reader of the file would.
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

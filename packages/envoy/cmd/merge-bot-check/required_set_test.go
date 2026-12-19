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
	"strings"
	"testing"
)

func TestRequiredSetFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"today", 3, "lacks required check merge-bot"},
		{"cutover-base", 0, ""},
		{"cutover", 0, ""},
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
		{"main-extra-check", 1, "main has extra required check unexpected-check"},
		{"main-merge-queue-other-ruleset", 1, "main has a merge_queue rule from ruleset 99"},
		{"main-workflows-rule", 1, "main has a workflows rule from ruleset 77"},
		{"protection-required-checks", 1, "main's classic branch protection requires status checks ci-ok"},
		{"protection-unreadable", 3, "main's classic branch protection is unreadable: HTTP 403"},
		{"protection-not-found", 3, "main's classic branch protection is unreadable: HTTP 404"},
		{"protection-unrecorded", 3, "the record holds no classic branch protection for main"},
		{"protection-disabled", 0, ""},
		{"protection-no-required-checks", 0, ""},
		{"lacks-ci-ok", 1, "ruleset lacks required check ci-ok"},
		{"ci-ok-other-app", 1, "ruleset accepts ci-ok from App 5341240, not App 15368"},
		{"ci-ok-any-app", 1, "ruleset accepts ci-ok from any App, not only App 15368"},
		{"lacks-private-names", 1, "ruleset lacks required check private-names"},
		{"private-names-other-app", 1, "ruleset accepts private-names from App 5341240, not App 15368"},
		{"private-names-any-app", 1, "ruleset accepts private-names from any App, not only App 15368"},
		{"ruleset-merge-queue", 1, "ruleset 12331919 has a merge_queue rule"},
		{"ruleset-strict", 1, "ruleset 12331919's strict_required_status_checks_policy is true"},
		{"ruleset-strict-unrecorded", 3, "ruleset 12331919 records no strict_required_status_checks_policy"},
		{"ruleset-no-linear-history", 1, "ruleset 12331919 has no required_linear_history rule"},
		{"ruleset-merge-commit", 1, "ruleset 12331919 allows merge method merge, not squash alone"},
		{"ruleset-no-pull-request", 1, "ruleset 12331919 has no pull_request rule"},
		{"ruleset-merge-methods-unrecorded", 3, "ruleset 12331919's pull_request rule records no allowed_merge_methods"},
		{"ruleset-no-approving-review", 1, "ruleset 12331919's pull_request rule requires 0 approving reviews while Legion verification is not required"},
		{"ruleset-approving-review-unrecorded", 3, "ruleset 12331919's pull_request rule records no required_approving_review_count"},
		{"ruleset-no-approving-review-legion-verification", 0, ""},
		{"cutover-extra-other", 1, "unexpected-check"},
		{"cutover-legion-verdict", 1, "legion-verdict"},
		{"ci-no-merge-group", 1, ".github/workflows/ci.yaml has no merge_group trigger"},
		{"lacks-pr-title", 1, "lacks required check pr-title"},
		{"lacks-merge-bot", 1, "lacks required check merge-bot"},
		{"pr-title-other-app", 1, "pr-title from App 5341240"},
		{"merge-bot-other-app", 1, "merge-bot from App 15368"},
		{"merge-bot-any-app", 1, "merge-bot from any App"},
		{"legion-verification-other-app", 1, "Legion verification from App 15368"},
		{"ci-merge-group", 0, ""},
		{"ci-merge-group-list", 0, ""},
		{"ci-merge-group-scalar", 0, ""},
		{"ci-alias-list", 0, ""},
		{"ci-alias-key", 0, ""},
		{"ci-alias-on", 0, ""},
		{"ci-alias-on-key", 0, ""},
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
		protection                   string
		code                         int
		want                         string
	}{
		{name: "no merge_group trigger", fixture: "ci-no-merge-group", protectionStatus: http.StatusNotFound, protection: notProtected, code: 1, want: "has no merge_group trigger"},
		{name: "contents GitHub did not send", fixture: "ci-merge-group", contents: `{"path":".github/workflows/ci.yaml","sha":"abc123","encoding":"none","content":""}`, protectionStatus: http.StatusNotFound, protection: notProtected, code: 3, want: "ci.yaml"},
		{name: "text that does not hash to its sha", fixture: "cutover", sha: "abc123", protectionStatus: http.StatusNotFound, protection: notProtected, code: 3, want: "whose git blob hash is 958b0a80a9269d65f8d3b693de466e167ca5b95c, not its sha abc123"},
		{name: "main not protected", fixture: "cutover", protectionStatus: http.StatusNotFound, protection: notProtected, code: 0, want: "PASS: required-set"},
		{name: "protection the token cannot read", fixture: "cutover", protectionStatus: http.StatusForbidden, protection: `{"message":"Resource not accessible by integration","status":"403"}`, code: 3, want: "main's classic branch protection is unreadable: HTTP 403"},
		{name: "protection hidden as not found", fixture: "cutover", protectionStatus: http.StatusNotFound, protection: `{"message":"Not Found","status":"404"}`, code: 3, want: "main's classic branch protection is unreadable: HTTP 404"},
		{name: "protection that requires a check", fixture: "cutover", protectionStatus: http.StatusOK, protection: `{"required_status_checks":{"contexts":["ci-ok"],"checks":[{"context":"ci-ok","app_id":15368}]}}`, code: 1, want: "main's classic branch protection requires status checks ci-ok"},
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

package main

import (
	"bytes"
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
		{"today", 1, "ci-ok"},
		{"cutover-base", 0, ""},
		{"cutover", 0, ""},
		{"ruleset-other-id", 1, "holds ruleset 25817641, not 12331919"},
		{"ruleset-disabled", 1, "enforcement is disabled"},
		{"ruleset-evaluate", 1, "enforcement is evaluate"},
		{"ruleset-no-enforcement", 3, "records no enforcement"},
		{"ruleset-empty", 3, "enumerated no rules"},
		{"ruleset-no-required-checks", 3, "enumerated no required checks"},
		{"main-unread", 3, "holds no rules for main"},
		{"main-no-rules", 1, "main lacks required check pr-title"},
		{"main-other-ruleset", 1, "main has required checks from ruleset 99"},
		{"main-not-12331919", 1, "main has required checks from ruleset 99"},
		{"main-extra-check", 1, "main has extra required check ci-ok"},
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

func TestRequiredSetLiveReadsCIWorkflowOnMain(t *testing.T) {
	t.Parallel()
	fixture := readFixture[requiredSetRecord](t, "required-set", "ci-merge-group")
	for _, tc := range []struct {
		name     string
		contents string
		code     int
		want     string
	}{
		{"merge_group trigger", fmt.Sprintf(`{"path":".github/workflows/ci.yaml","sha":"abc123","encoding":"base64","content":%q}`, base64.StdEncoding.EncodeToString([]byte(fixture.CIWorkflow.Text))), 1, "merge_group"},
		{"contents GitHub did not send", `{"path":".github/workflows/ci.yaml","sha":"abc123","encoding":"none","content":""}`, 3, "ci.yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var ref string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/widgets/rulesets/12331919":
					_ = json.NewEncoder(w).Encode(fixture.Ruleset)
				case "/repos/acme/widgets/rules/branches/main":
					_ = json.NewEncoder(w).Encode(fixture.MainRules)
				case "/repos/acme/widgets/contents/.github/workflows/ci.yaml":
					ref = r.URL.Query().Get("ref")
					_, _ = fmt.Fprint(w, tc.contents)
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			record := filepath.Join(t.TempDir(), "record.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"required-set", "--repo", "acme/widgets", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
			if code != tc.code || !strings.Contains(stderr.String(), tc.want) {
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
			if tc.code == 1 && (recorded.CIWorkflow.SHA != "abc123" || recorded.CIWorkflow.Ref != "main" || recorded.CIWorkflow.Text != fixture.CIWorkflow.Text) {
				t.Fatalf("record lost the ci.yaml it read: %+v", recorded.CIWorkflow)
			}
			if tc.code == 1 && (recorded.MainRules == nil || len(*recorded.MainRules) != len(*fixture.MainRules)) {
				t.Fatalf("record lost main's rules: %+v", recorded.MainRules)
			}
			stdout.Reset()
			stderr.Reset()
			if replay := run(t.Context(), []string{"required-set", "--from-file", record}, &stdout, &stderr); replay != tc.code {
				t.Fatalf("replay exit=%d, want %d: %s", replay, tc.code, &stderr)
			}
		})
	}
}

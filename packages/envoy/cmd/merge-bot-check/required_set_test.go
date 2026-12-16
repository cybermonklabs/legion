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
		// ruleset 12331919 and ci.yaml on main as read on 2026-12-16, before the cutover
		{"today", 1, "ci-ok"},
		{"cutover-base", 0, ""},
		{"cutover", 0, ""},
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
		{"ci-merge-group", 1, "merge_group"},
		{"ci-merge-group-list", 1, "merge_group"},
		{"ci-merge-group-scalar", 1, "merge_group"},
		{"ci-missing", 3, "ci.yaml"},
		{"ci-no-triggers", 3, "ci.yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "required-set", tc)
		})
	}
}

// The live read takes ci.yaml from main beside the ruleset, and the record replays to the same verdict.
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
			stdout.Reset()
			stderr.Reset()
			if replay := run(t.Context(), []string{"required-set", "--from-file", record}, &stdout, &stderr); replay != tc.code {
				t.Fatalf("replay exit=%d, want %d: %s", replay, tc.code, &stderr)
			}
		})
	}
}

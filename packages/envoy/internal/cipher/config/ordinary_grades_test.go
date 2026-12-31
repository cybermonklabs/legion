package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The ordinary grade configuration names the writer, the broker's own GitHub App installation
// and secret, the protected workflow and the publication bucket, and nothing else: the evidence
// and clearance buckets, their issuers, the maker IDs and the download hosts are gone.
func TestOrdinaryGradeConfiguration(t *testing.T) {
	const valid = `{
		"writer": {"service": "grade-writer", "issuer": "https://issuer.example", "subject": "system:serviceaccount:example:writer"},
		"github_installation_id": 171974194,
		"github_owner": "example",
		"github_app_secret": "LINUX_ORDINARY_GRADE_APP",
		"protected_workflow": "example/grader/.github/workflows/grade.yml",
		"protected_workflow_ref": "refs/tags/reviewed",
		"publication_bucket": "example-grade-copies"
	}`
	services := map[string]string{"system:serviceaccount:example:writer": "grade-writer"}
	load := func(contents string) (*OrdinaryGrades, error) {
		path := filepath.Join(t.TempDir(), "ordinary-grade.json")
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		return loadOrdinaryGrades(path, services)
	}
	got, err := load(valid)
	if err != nil || got.GitHubAppSecret != "LINUX_ORDINARY_GRADE_APP" || got.PublicationBucket != "example-grade-copies" ||
		got.GitHubInstallationID != 171974194 {
		t.Fatalf("valid configuration = %+v, %v", got, err)
	}
	for _, tc := range []struct{ name, old, new string }{
		{"a removed evidence bucket", `"publication_bucket"`, `"evidence_bucket": "example-evidence", "publication_bucket"`},
		{"removed download hosts", `"publication_bucket"`, `"download_hosts": ["example.blob.core.windows.net"], "publication_bucket"`},
		{"a secret name that is not an agent secret name", `"LINUX_ORDINARY_GRADE_APP"`, `"linux-ordinary-grade-app"`},
		{"no publication bucket", `,
		"publication_bucket": "example-grade-copies"`, ``},
		{"a publication bucket with a doubled dot", `"example-grade-copies"`, `"example..copies"`},
		{"an address for a publication bucket", `"example-grade-copies"`, `"10.0.0.1"`},
		{"no installation", `171974194`, `0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.Replace(valid, tc.old, tc.new, 1)
			if changed == valid {
				t.Fatalf("fixture edit %q did not apply", tc.old)
			}
			if got, err := load(changed); err == nil {
				t.Fatalf("configuration with %s loaded: %+v", tc.name, got)
			}
		})
	}
}

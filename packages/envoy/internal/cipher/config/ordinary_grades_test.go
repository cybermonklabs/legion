package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The ordinary grade configuration names the writer, the broker's own GitHub App installation
// and secret, the protected workflow and the publication bucket, and nothing else: the evidence
// and clearance buckets, their issuers, the maker IDs and the download hosts are gone. Every name
// here is invented.
func TestOrdinaryGradeConfiguration(t *testing.T) {
	const valid = `{
		"writer": {"service": "grade-writer", "issuer": "https://container.googleapis.com/v1/projects/example-project/locations/example-region/clusters/example-cluster", "subject": "system:serviceaccount:example:writer"},
		"github_installation_id": 12345678,
		"github_owner": "example",
		"github_app_secret": "EXAMPLE_GRADE_APP",
		"protected_workflow": "example/grader/.github/workflows/grade.yml",
		"protected_workflow_ref": "refs/tags/reviewed",
		"publication_bucket": "example-grade-copies",
		"shared_layout_repository": "example/shared-grades"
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
	want := OrdinaryGrades{
		Writer: OrdinaryGradeWriter{Service: "grade-writer",
			Issuer:  "https://container.googleapis.com/v1/projects/example-project/locations/example-region/clusters/example-cluster",
			Subject: "system:serviceaccount:example:writer"},
		GitHubInstallationID: 12345678, GitHubOwner: "example", GitHubAppSecret: "EXAMPLE_GRADE_APP",
		ProtectedWorkflow: "example/grader/.github/workflows/grade.yml", ProtectedWorkflowRef: "refs/tags/reviewed",
		PublicationBucket: "example-grade-copies", SharedLayoutRepository: "example/shared-grades",
	}
	if err != nil || got == nil || *got != want {
		t.Fatalf("valid configuration = %+v, %v; want %+v", got, err, want)
	}
	for _, tc := range []struct{ name, old, new string }{
		{"a removed evidence bucket", `"publication_bucket"`, `"evidence_bucket": "example-evidence", "publication_bucket"`},
		{"removed download hosts", `"publication_bucket"`, `"download_hosts": ["example.blob.core.windows.net"], "publication_bucket"`},
		{"a secret name that is not an agent secret name", `"EXAMPLE_GRADE_APP"`, `"example-grade-app"`},
		{"no publication bucket", `
		"publication_bucket": "example-grade-copies",`, ``},
		{"a publication bucket with a doubled dot", `"example-grade-copies"`, `"example..copies"`},
		{"an address for a publication bucket", `"example-grade-copies"`, `"10.0.0.1"`},
		{"no installation", `12345678`, `0`},
		{"a shared layout repository with no owner", `"example/shared-grades"`, `"shared-grades"`},
		{"a shared layout repository with a path", `"example/shared-grades"`, `"example/shared-grades/more"`},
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
	// Each member the deployment writes is required: the file without it is refused.
	for _, field := range []string{"writer", "writer.service", "writer.issuer", "writer.subject", "github_installation_id",
		"github_owner", "github_app_secret", "protected_workflow", "protected_workflow_ref", "publication_bucket",
		"shared_layout_repository"} {
		t.Run("without "+field, func(t *testing.T) {
			var object map[string]any
			if err := json.Unmarshal([]byte(valid), &object); err != nil {
				t.Fatal(err)
			}
			members := object
			name := field
			if member, ok := strings.CutPrefix(field, "writer."); ok {
				members, name = object["writer"].(map[string]any), member
			}
			if _, ok := members[name]; !ok {
				t.Fatalf("fixture has no field %s", field)
			}
			delete(members, name)
			changed, err := json.MarshalIndent(object, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if got, err := load(string(changed) + "\n"); err == nil {
				t.Fatalf("configuration without %s loaded: %+v", field, got)
			}
		})
	}
}

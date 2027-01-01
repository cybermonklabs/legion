package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The ordinary grade configuration names the writer, the broker's own GitHub App installation
// and secret, the protected workflow, the publication bucket, the shared layout repository, the
// optional shared launcher's GitHub account and the installers, and nothing else: the evidence and
// clearance buckets, their issuers, the maker IDs and the download hosts are gone. An installer is
// a person, by their email in lower case: a
// Kubernetes service account, and a machine identity, which is what an experiment pod's session
// enrolls with, cannot be named. Every name here is invented.
func TestOrdinaryGradeConfiguration(t *testing.T) {
	t.Parallel()
	const (
		issuer     = "https://container.googleapis.com/v1/projects/example-project/locations/example-region/clusters/example-cluster"
		installer  = `{"operator": "operator@example.com"}`
		installers = `"installers": [` + installer + `]`
	)
	const valid = `{
		"writer": {"service": "grade-writer", "issuer": "` + issuer + `", "subject": "system:serviceaccount:example:writer"},
		"github_installation_id": 12345678,
		"github_owner": "example",
		"github_app_secret": "EXAMPLE_GRADE_APP",
		"protected_workflow": "example/grader/.github/workflows/grade.yml",
		"protected_workflow_ref": "refs/tags/reviewed",
		"publication_bucket": "example-grade-copies",
		"shared_layout_repository": "example/shared-grades",
		` + installers + `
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
		Writer:               OrdinaryGradeWriter{Service: "grade-writer", Issuer: issuer, Subject: "system:serviceaccount:example:writer"},
		GitHubInstallationID: 12345678, GitHubOwner: "example", GitHubAppSecret: "EXAMPLE_GRADE_APP",
		ProtectedWorkflow: "example/grader/.github/workflows/grade.yml", ProtectedWorkflowRef: "refs/tags/reviewed",
		PublicationBucket: "example-grade-copies", SharedLayoutRepository: "example/shared-grades",
		Installers: []OrdinaryGradeInstaller{{Operator: "operator@example.com"}},
	}
	if err != nil || got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("valid configuration = %+v, %v; want %+v", got, err, want)
	}
	// The shared launcher's account is optional: the valid file has none, and with one the
	// configuration names it.
	withLauncher, err := load(strings.Replace(valid, `"publication_bucket"`, `"shared_launcher_actor_id": 98765, "publication_bucket"`, 1))
	if want := 98765; err != nil || withLauncher == nil || withLauncher.SharedLauncherActorID != int64(want) {
		t.Fatalf("configuration with a shared launcher = %+v, %v; want the account %d", withLauncher, err, want)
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
		{"no installer", installers, `"installers": []`},
		{"an installer with no operator", installer, `{}`},
		{"an installer whose operator is not in lower case", `"operator@example.com"`, `"Operator@example.com"`},
		{"an installer whose operator is not an email", `"operator@example.com"`, `"operator"`},
		{"an installer that is a service account", `"operator@example.com"`, `"system:serviceaccount:example:installer"`},
		{"an installer that is a machine identity", `"operator@example.com"`, `"experiments@example.invalid#thumbprint"`},
		{"an installer named twice", installers, `"installers": [` + installer + `, ` + installer + `]`},
		{"an installer named by issuer and subject", installer, `{"issuer": "` + issuer + `", "subject": "system:serviceaccount:example:installer"}`},
		{"a negative shared launcher account", `"publication_bucket"`, `"shared_launcher_actor_id": -1, "publication_bucket"`},
		{"a shared launcher account as a login", `"publication_bucket"`, `"shared_launcher_actor_id": "launcher[bot]", "publication_bucket"`},
		{"an installer with another member", installer, `{"operator": "operator@example.com", "kind": "pod"}`},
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
		"shared_layout_repository", "installers"} {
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

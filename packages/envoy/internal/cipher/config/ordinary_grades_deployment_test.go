package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// deployedOrdinaryGradeConfig is the exact file that theorem-labs/agent-infra PR #26804 (head
// 00d6c0f0) mounts for the broker: its ordinaryGradeConfigFile output, json.MarshalIndent with two
// spaces and a final newline. Its SHA-256 is the checksum/ordinary-grades annotation in that PR's
// committed Deployment testdata.
const deployedOrdinaryGradeConfig = `{
  "writer": {
    "service": "linux-podless-flush",
    "issuer": "https://container.googleapis.com/v1/projects/theorem-agent-infra/locations/us-central1/clusters/theorem-us-central1",
    "subject": "system:serviceaccount:linux-analysis:linux-podless-flush"
  },
  "github_installation_id": 171974194,
  "github_owner": "theorem-labs",
  "github_app_secret": "LINUX_ORDINARY_GRADE_APP",
  "protected_workflow": "theorem-labs/machcsl-linux-task/.github/workflows/linux-grade.yaml",
  "protected_workflow_ref": "refs/tags/linux-grade",
  "publication_bucket": "theorem-linux-grades"
}
`

// The broker loads the file the deployment writes to the exact configuration, and refuses that
// file without any one of the members the deployment writes.
func TestOrdinaryGradeConfigurationOfTheDeployedFile(t *testing.T) {
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(deployedOrdinaryGradeConfig))); got != "1e6f0f18455213e3e3675e2e05b5b7373fd05a3fa420a82b674d6b4c86440194" {
		t.Fatalf("fixture is not the exact #26804 file: sha256 %s", got)
	}
	services := map[string]string{"system:serviceaccount:linux-analysis:linux-podless-flush": "linux-podless-flush"}
	load := func(contents string) (*OrdinaryGrades, error) {
		path := filepath.Join(t.TempDir(), "ordinary-grades.json")
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		return loadOrdinaryGrades(path, services)
	}
	got, err := load(deployedOrdinaryGradeConfig)
	want := OrdinaryGrades{
		Writer: OrdinaryGradeWriter{Service: "linux-podless-flush",
			Issuer:  "https://container.googleapis.com/v1/projects/theorem-agent-infra/locations/us-central1/clusters/theorem-us-central1",
			Subject: "system:serviceaccount:linux-analysis:linux-podless-flush"},
		GitHubInstallationID: 171974194, GitHubOwner: "theorem-labs", GitHubAppSecret: "LINUX_ORDINARY_GRADE_APP",
		ProtectedWorkflow: "theorem-labs/machcsl-linux-task/.github/workflows/linux-grade.yaml", ProtectedWorkflowRef: "refs/tags/linux-grade",
		PublicationBucket: "theorem-linux-grades",
	}
	if err != nil || got == nil || *got != want {
		t.Fatalf("the #26804 configuration = %+v, %v; want %+v", got, err, want)
	}
	// Each member #26804 writes is required: the file without it is refused.
	for _, field := range []string{"writer", "writer.service", "writer.issuer", "writer.subject", "github_installation_id",
		"github_owner", "github_app_secret", "protected_workflow", "protected_workflow_ref", "publication_bucket"} {
		t.Run("without "+field, func(t *testing.T) {
			var object map[string]any
			if err := json.Unmarshal([]byte(deployedOrdinaryGradeConfig), &object); err != nil {
				t.Fatal(err)
			}
			switch field {
			case "writer.service", "writer.issuer", "writer.subject":
				delete(object["writer"].(map[string]any), field[len("writer."):])
			default:
				if _, ok := object[field]; !ok {
					t.Fatalf("fixture has no field %s", field)
				}
				delete(object, field)
			}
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

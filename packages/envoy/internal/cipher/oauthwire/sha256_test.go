package oauthwire_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func TestARunOfASHA256RepositoryCarriesItsCommits(t *testing.T) {
	t.Parallel()
	const repository = "example-org/example-repo"
	tested, ran := strings.Repeat("c7", 32), strings.Repeat("d8", 32)
	run := oauthwire.CIRun{
		Repository: repository, WorkflowRef: repository + "/.github/workflows/ci-results.yaml@refs/heads/main", JobWorkflowSHA: ran,
		Ref: "refs/heads/legion/ACME-1", SHA: tested, EventName: "push", RunID: "7", RunAttempt: "1",
		RunnerEnvironment: "github-hosted", CheckRunID: "97",
	}
	read, err := oauthwire.ParseCIRun(run)
	if err != nil || read.SHA != tested || read.JobWorkflowSHA != ran {
		t.Fatalf("ParseCIRun(a SHA-256 repository's run) = %+v, %v; want its commits %s and %s", read, err, tested, ran)
	}
	short := run
	short.SHA = tested[:63]
	if _, err := oauthwire.ParseCIRun(short); err == nil || !strings.Contains(err.Error(), "sha claim") {
		t.Errorf("ParseCIRun(a run whose sha is 63 digits) = %v, want a refusal naming sha", err)
	}
}

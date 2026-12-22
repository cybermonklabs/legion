package oauthwire_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// TestARunOfASHA256RepositoryCarriesItsCommits: GitHub's token for a run of a SHA-256 repository
// names the commit it tested and the commit of the job's workflow in 64 hex digits, and the run
// reads as one of a SHA-1 repository does; 63 digits are still refused. It fails at main, which
// takes 40 digits alone, so no CI job of such a repository could write a result.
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

package sandbox

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
)

func TestTheWorkspaceDirIsTheAgentContainersWorkingDirectory(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := workerSpec(t)
	want, err := rolestart.WorkspaceDir(spec.Repository, spec.Issue)
	if err != nil {
		t.Fatal(err)
	}
	if got := workerOf(t, r, spec).WorkingDir; got != want || got == "" {
		t.Fatalf("the agent's container starts in %q, want the WorkspaceDir %q", got, want)
	}
}

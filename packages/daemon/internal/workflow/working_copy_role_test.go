package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The working copy line names the same directory in every phase when the runtime gives
// every role the issue workspace.
func TestWorkingCopyNamesTheIssueWorkspaceInEveryPhase(t *testing.T) {
	t.Parallel()
	dir := func(key string, repo ghrepo.Repository, _ claim.Role) string {
		return "/workspaces/" + repo.String() + "/" + key
	}
	const want = "Working copy: branch legion/LEGION-208, directory /workspaces/acme/widgets/LEGION-208."
	for _, at := range []phase.Phase{phase.Admitted, phase.Implementing, phase.Testing, phase.Reviewing, phase.Merging} {
		issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: at}
		if got := WorkingCopy(issue, dir).String(); got != want {
			t.Errorf("the working copy line at %s = %q, want %q", at, got, want)
		}
	}
}

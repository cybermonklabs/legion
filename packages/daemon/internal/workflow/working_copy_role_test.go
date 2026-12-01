package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The working copy line of a start names the issue's workspace in every phase, reviewing
// included: every role of the issue works in that one workspace, and the directory is asked of
// the issue and its repository alone.
func TestWorkingCopyNamesTheIssueWorkspaceInEveryPhase(t *testing.T) {
	t.Parallel()
	dir := func(key string, repo ghrepo.Repository) string { return "/workspaces/" + repo.String() + "/" + key }
	const want = "Working copy: branch legion/LEGION-208, directory /workspaces/acme/widgets/LEGION-208."
	for _, at := range []phase.Phase{phase.Admitted, phase.Implementing, phase.Testing, phase.Reviewing, phase.Merging} {
		issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: at}
		if got := WorkingCopy(issue, dir).String(); got != want {
			t.Errorf("the working copy line at %s = %q, want %q", at, got, want)
		}
	}
}

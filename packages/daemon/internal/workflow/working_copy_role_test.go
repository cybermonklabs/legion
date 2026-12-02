package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The working copy line of a start names the directory of the worker of the issue's phase
// (RoleFor): the reviewer's own clone in reviewing, and the issue's workspace in every phase
// another role works, admitted included, which RoleFor answers the architect for, as the line
// named before the reviewer had a clone of its own.
func TestWorkingCopyNamesTheDirectoryOfThePhasesWorker(t *testing.T) {
	t.Parallel()
	dir := func(key string, _ ghrepo.Repository, role claim.Role) string {
		if role == claim.RoleReviewer {
			return "/reviews/" + key
		}
		return "/workspaces/" + key
	}
	for _, tc := range []struct {
		at   phase.Phase
		want string
	}{
		{phase.Admitted, "Working copy: branch legion/LEGION-208, directory /workspaces/LEGION-208."},
		{phase.Implementing, "Working copy: branch legion/LEGION-208, directory /workspaces/LEGION-208."},
		{phase.Reviewing, "Working copy: branch legion/LEGION-208, directory /reviews/LEGION-208."},
	} {
		issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: tc.at}
		if got := WorkingCopy(issue, dir).String(); got != tc.want {
			t.Errorf("the working copy line at %s = %q, want %q", tc.at, got, tc.want)
		}
	}
}

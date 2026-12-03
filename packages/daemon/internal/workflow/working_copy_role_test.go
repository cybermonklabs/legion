package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The working copy of a start names the directory of the worker of the issue's phase (RoleFor):
// the reviewer's own clone in reviewing, and the issue's workspace in every phase another role
// works, admitted included, which RoleFor answers the architect for, as the working copy named it
// before the reviewer had a clone of its own. The directory is the field of the standing the task
// states (texts.Standing).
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
		{phase.Admitted, "/workspaces/LEGION-208"},
		{phase.Implementing, "/workspaces/LEGION-208"},
		{phase.Reviewing, "/reviews/LEGION-208"},
	} {
		issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: tc.at}
		want := texts.Standing{Branch: "legion/LEGION-208", Directory: tc.want}
		if got := WorkingCopy(issue, dir).Facts(); !reflect.DeepEqual(got, want) {
			t.Errorf("the working copy at %s = %+v, want %+v", tc.at, got, want)
		}
	}
}

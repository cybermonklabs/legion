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
		_, part, ok := claim.BranchTask(claim.IssueBranch(key))
		if role == claim.RoleReviewer && (!ok || part == "") {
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

	reviewing := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: phase.Reviewing}
	for _, tc := range []struct {
		branch string
		want   string
	}{
		{"", "Working copy: branch legion/LEGION-208, directory /reviews/LEGION-208."},
		{"legion/LEGION-208", "Working copy: branch legion/LEGION-208, directory /reviews/LEGION-208."},
		{"legion/LEGION-208.b", "Working copy: branch legion/LEGION-208.b, directory /workspaces/LEGION-208.b."},
		{"legion/LEGION-208.b.2", "Working copy: branch legion/LEGION-208.b.2, directory /workspaces/LEGION-208.b.2."},
	} {
		got, err := taskWorkingCopy(reviewing, tc.branch, dir)
		if err != nil {
			t.Fatalf("taskWorkingCopy(%q): %v", tc.branch, err)
		}
		if got.String() != tc.want {
			t.Errorf("taskWorkingCopy in reviewing for %q = %q, want %q", tc.branch, got.String(), tc.want)
		}
	}

	engine := stepEngine(nil)
	engine.cfg.WorkspaceDir = dir
	const rest = "\nContinue root. Issue: LEGION-208. Phase: reviewing."
	repo := ghrepo.MustParse("acme/widgets")
	if got, want := engine.WorkingCopyAtSend("Working copy: branch legion/LEGION-208.b, directory /reviews/LEGION-208.b."+rest, "LEGION-208", repo, claim.RoleReviewer),
		"Working copy: branch legion/LEGION-208.b, directory /workspaces/LEGION-208.b."+rest; got != want {
		t.Errorf("WorkingCopyAtSend for a reviewer's task branch = %q, want %q", got, want)
	}
}

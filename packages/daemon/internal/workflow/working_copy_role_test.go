package workflow

import (
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// The working copy line of a start names the directory the engine's WorkspaceDir gives the name of
// the start's working copy for the role the line is for: at a composing the worker of the issue's
// phase (RoleFor), which is the architect at admitted, and at a send the role of the process the
// task goes to. The name is the issue's key for the issue's own branch, and the task's
// <KEY>.<part> for a task's branch of its own, for the reviewer too. Which directory a role gets
// for a name is the daemon's rule (engineWorkspaceDir, which the daemon's workspace_dir_test.go
// tests), so the stand-in here writes the role and the name it is asked into the directory it
// answers, and records each question workflow asks it.
func TestWorkingCopyNamesTheDirectoryOfThePhasesWorker(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	// question is one call of the stand-in: the working copy's name, the repository and the role.
	type question struct {
		name string
		repo ghrepo.Repository
		role claim.Role
	}
	var asked []question
	dir := func(name string, on ghrepo.Repository, role claim.Role) string {
		asked = append(asked, question{name, on, role})
		return "/" + string(role) + "/" + name
	}
	// askedOnce fails unless workflow called the stand-in exactly once since the last check, with
	// want.
	askedOnce := func(what string, want question) {
		t.Helper()
		if len(asked) != 1 || asked[0] != want {
			t.Errorf("%s asked the workspace directory %v, want once %v", what, asked, want)
		}
		asked = nil
	}

	for _, tc := range []struct {
		at   phase.Phase
		role claim.Role
		want string
	}{
		{phase.Admitted, claim.RoleArchitect, "Working copy: branch legion/LEGION-208, directory /architect/LEGION-208."},
		{phase.Implementing, claim.RoleImplementer, "Working copy: branch legion/LEGION-208, directory /implementer/LEGION-208."},
		{phase.Reviewing, claim.RoleReviewer, "Working copy: branch legion/LEGION-208, directory /reviewer/LEGION-208."},
	} {
		issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: tc.at}
		if got := WorkingCopy(issue, dir).String(); got != tc.want {
			t.Errorf("the working copy line at %s = %q, want %q", tc.at, got, tc.want)
		}
		askedOnce("the working copy line at "+string(tc.at), question{"LEGION-208", repo, tc.role})
	}

	reviewing := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: phase.Reviewing}
	for _, tc := range []struct {
		branch string
		name   string
		want   string
	}{
		{"", "LEGION-208", "Working copy: branch legion/LEGION-208, directory /reviewer/LEGION-208."},
		{"legion/LEGION-208", "LEGION-208", "Working copy: branch legion/LEGION-208, directory /reviewer/LEGION-208."},
		{"legion/LEGION-208.b", "LEGION-208.b", "Working copy: branch legion/LEGION-208.b, directory /reviewer/LEGION-208.b."},
		{"legion/LEGION-208.b.2", "LEGION-208.b.2", "Working copy: branch legion/LEGION-208.b.2, directory /reviewer/LEGION-208.b.2."},
	} {
		got, err := taskWorkingCopy(reviewing, tc.branch, dir)
		if err != nil {
			t.Fatalf("taskWorkingCopy(%q): %v", tc.branch, err)
		}
		if got.String() != tc.want {
			t.Errorf("taskWorkingCopy in reviewing for %q = %q, want %q", tc.branch, got.String(), tc.want)
		}
		askedOnce("taskWorkingCopy in reviewing for "+strconv.Quote(tc.branch), question{tc.name, repo, claim.RoleReviewer})
	}

	engine := stepEngine(nil)
	engine.cfg.WorkspaceDir = dir
	const rest = "\nContinue root. Issue: LEGION-208. Phase: reviewing."
	if got, want := engine.WorkingCopyAtSend("Working copy: branch legion/LEGION-208.b, directory /implementer/LEGION-208.b."+rest, "LEGION-208", repo, claim.RoleReviewer),
		"Working copy: branch legion/LEGION-208.b, directory /reviewer/LEGION-208.b."+rest; got != want {
		t.Errorf("WorkingCopyAtSend of a task branch's task to the reviewer = %q, want %q", got, want)
	}
	askedOnce("WorkingCopyAtSend of a task branch's task to the reviewer", question{"LEGION-208.b", repo, claim.RoleReviewer})
}

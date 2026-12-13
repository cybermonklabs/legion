package workflow

import (
	"reflect"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The working copy line of a start names the directory the engine's WorkspaceDir gives the name of
// the start's working copy on the issue's recorded repository, in every phase and for every role,
// the reviewer included, at a composing and at a send alike. The name is the issue's key for the
// issue's own branch, and the task's <KEY>.<part> for a task's branch of its own. Which directory
// a name gets is the daemon's rule (engineWorkspaceDir, which the daemon's workspace_dir_test.go
// tests), so the stand-in here writes the name it is asked into the directory it answers, and
// records each question workflow asks it.
func TestWorkingCopyNamesTheDirectoryOfItsName(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	// question is one call of the stand-in: the working copy's name and the repository.
	type question struct {
		name string
		repo ghrepo.Repository
	}
	var asked []question
	dir := func(name string, on ghrepo.Repository) string {
		asked = append(asked, question{name, on})
		return "/workspaces/" + name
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

	issueStanding := texts.Standing{Branch: "legion/LEGION-208", Directory: "/workspaces/LEGION-208"}
	for _, at := range []phase.Phase{phase.Admitted, phase.Implementing, phase.Reviewing} {
		issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: at}
		if got := WorkingCopy(issue, dir).Facts(); !reflect.DeepEqual(got, issueStanding) {
			t.Errorf("the working copy at %s = %+v, want %+v", at, got, issueStanding)
		}
		askedOnce("the working copy line at "+string(at), question{"LEGION-208", repo})
	}

	reviewing := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: phase.Reviewing}
	for _, tc := range []struct {
		branch string
		name   string
		want   texts.Standing
	}{
		{"", "LEGION-208", issueStanding},
		{"legion/LEGION-208", "LEGION-208", issueStanding},
		{"legion/LEGION-208.b", "LEGION-208.b", texts.Standing{Branch: "legion/LEGION-208.b", Directory: "/workspaces/LEGION-208.b"}},
		{"legion/LEGION-208.b.2", "LEGION-208.b.2", texts.Standing{Branch: "legion/LEGION-208.b.2", Directory: "/workspaces/LEGION-208.b.2"}},
	} {
		got, err := taskWorkingCopy(reviewing, tc.branch, dir)
		if err != nil {
			t.Fatalf("taskWorkingCopy(%q): %v", tc.branch, err)
		}
		if !reflect.DeepEqual(got.Facts(), tc.want) {
			t.Errorf("taskWorkingCopy in reviewing for %q = %+v, want %+v", tc.branch, got.Facts(), tc.want)
		}
		askedOnce("taskWorkingCopy in reviewing for "+strconv.Quote(tc.branch), question{tc.name, repo})
	}

	engine := stepEngine(nil)
	engine.cfg.WorkspaceDir = dir
	const rest = "\nContinue root. Issue: LEGION-208. Phase: reviewing."
	if got, want := engine.WorkingCopyAtSend("Working copy: branch legion/LEGION-208.b, directory /moved/LEGION-208.b."+rest, "LEGION-208", repo),
		"Working copy: branch legion/LEGION-208.b, directory /workspaces/LEGION-208.b."+rest; got != want {
		t.Errorf("WorkingCopyAtSend of a task branch's task = %q, want %q", got, want)
	}
	askedOnce("WorkingCopyAtSend of a task branch's task", question{"LEGION-208.b", repo})
}

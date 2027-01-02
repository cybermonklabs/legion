package workflow

import (
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestWorkingCopyNamesTheDirectoryOfItsName(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	type question struct {
		name string
		repo ghrepo.Repository
	}
	var asked []question
	dir := func(name string, on ghrepo.Repository) string {
		asked = append(asked, question{name, on})
		return "/workspaces/" + name
	}
	askedOnce := func(what string, want question) {
		t.Helper()
		if len(asked) != 1 || asked[0] != want {
			t.Errorf("%s asked the workspace directory %v, want once %v", what, asked, want)
		}
		asked = nil
	}

	const issueLine = "Working copy: branch legion/LEGION-208, directory /workspaces/LEGION-208."
	for _, at := range []phase.Phase{phase.Admitted, phase.Implementing, phase.Reviewing} {
		issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: at}
		if got := WorkingCopy(issue, dir).String(); got != issueLine {
			t.Errorf("the working copy line at %s = %q, want %q", at, got, issueLine)
		}
		askedOnce("the working copy line at "+string(at), question{"LEGION-208", repo})
	}

	reviewing := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: phase.Reviewing}
	for _, tc := range []struct {
		branch string
		name   string
		want   string
	}{
		{"", "LEGION-208", issueLine},
		{"legion/LEGION-208", "LEGION-208", issueLine},
		{"legion/LEGION-208.b", "LEGION-208.b", "Working copy: branch legion/LEGION-208.b, directory /workspaces/LEGION-208.b."},
		{"legion/LEGION-208.b.2", "LEGION-208.b.2", "Working copy: branch legion/LEGION-208.b.2, directory /workspaces/LEGION-208.b.2."},
	} {
		got, err := taskWorkingCopy(reviewing, phase.Reviewing, tc.branch, dir)
		if err != nil {
			t.Fatalf("taskWorkingCopy(%q): %v", tc.branch, err)
		}
		if got.String() != tc.want {
			t.Errorf("taskWorkingCopy in reviewing for %q = %q, want %q", tc.branch, got.String(), tc.want)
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

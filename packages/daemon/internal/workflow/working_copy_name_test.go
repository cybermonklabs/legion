package workflow

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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

func TestImportedWorkingCopyKeepsItsHeadBranchAtSend(t *testing.T) {
	t.Parallel()
	engine := stepEngine(nil)
	engine.cfg.WorkspaceDir = func(name string, repo ghrepo.Repository) string {
		return "/work/" + repo.String() + "/" + name
	}
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", Phase: phase.Reviewing}
	const branch = "legion/LEGION-208.b"
	w := Walk{Task: "b", Branch: "deps/widgets#1", PullRequestWork: true}
	at, err := walkWorkingCopy(issue, issue.Phase, w, engine.cfg.WorkspaceDir)
	if err != nil {
		t.Fatal(err)
	}
	const offer = "`legion working-copy --branch legion/LEGION-208.b --ref 'deps/widgets#1'`"
	if got := at.offer; !strings.HasPrefix(got, offer) {
		t.Fatalf("imported checkout offer = %q, want %q", got, offer)
	}
	text := taskOpening(issue, at)
	_, rest, _ := strings.Cut(text, "\n")
	repo := ghrepo.MustParse("new/widgets")
	want := "Working copy: branch 'deps/widgets#1', directory /work/new/widgets/LEGION-208.b.\n" + rest
	if got := engine.WorkingCopyAtSendForBranch(text, issue.Key, repo, branch); got != want {
		t.Fatalf("sent = %q, want %q", got, want)
	}
}

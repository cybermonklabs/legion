package shim_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A daemon of an earlier release sends `adopt-working-copy` ahead of a phase task, naming the
// incoming role's identity and the task's branch, and `start-at-branch` for a next change, naming
// the issue's branch and the merge it starts from. Its shim answered both itself: it re-authored
// the working copy every role of the issue shares, and moved it to the branch. A role of another
// phase can stand in that working copy with an edit in its undescribed working-copy commit. This
// shim answers neither frame: it passes each line to Oh My Pi unchanged, as it passes every frame
// that is not its own, and leaves the working copy as it was — the edited file's bytes, the
// working-copy commit and its author, and jj's operation head. Oh My Pi refuses each as a command
// it does not know, which that daemon reads as a refusal of the adoption or of the start.
//
// The test waits for the frames' handling by what the shim did with them, never by time: an answer
// of the shim's own to either frame, or Oh My Pi's answer to the get_state sent after them, which
// the shim forwards in the order it reads them.
func TestAnOlderDaemonsAdoptAndStartFramesChangeNoWorkingCopy(t *testing.T) {
	useCommandBudget(t)
	f := newWorkFixture(t)
	const edit = "testers-edit.txt"
	f.write(edit)
	// The other role's own jj records its edit in the working-copy commit, as any command it runs
	// does.
	f.jj(f.ws, "status", "-R", f.ws)
	before := readCopy(f, edit)
	if before.description != "" || before.author != "tester <tester@example.test>" {
		t.Fatalf("test setup: the working copy is %+v, want an undescribed commit authored by tester", before)
	}

	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	cfg := config(t, path, child)
	cfg.Env = append(fixtureenv.Isolated(f.home), fakeOMPEnv+"=1", "FAKE_OMP_MARKER="+child.marker,
		"FAKE_OMP_LOG="+child.log, "LEGION_WORKSPACE="+f.ws, "JJ_USER=tester", "JJ_EMAIL=tester@example.test")
	run(t, cfg, newClock())
	p := daemon.accept(t)
	p.open(t)

	older := []string{
		fmt.Sprintf(`{"type":"adopt-working-copy","id":"adopt-1","jjUser":"legion-implementer[bot]","jjEmail":"implementer@example.test","timeoutMs":%d,"branch":"legion/%s"}`,
			commandBudgetMillis(t), workIssue),
		fmt.Sprintf(`{"type":"start-at-branch","id":"start-1","bookmark":"legion/%s","base":"main","mergedHead":"%s","timeoutMs":%d}`,
			workIssue, f.jjRead("legion/"+workIssue), commandBudgetMillis(t)),
	}
	for _, line := range older {
		p.sendLine(t, line)
	}
	p.send(t, shimwire.GetState{ID: "after"})
	for handled := false; !handled; {
		frame := p.next(t)
		switch frame.FrameType() {
		case "adopt-working-copy-result", "start-at-branch-result":
			t.Errorf("the shim answered the older daemon's %s itself: %s", frame.FrameType(), p.last)
		}
		if response, ok := frame.(shimwire.Response); ok && response.ID == "after" {
			handled = true
		}
	}

	after := readCopy(f, edit)
	if after.op != before.op {
		t.Errorf("jj's operation head moved from %s to %s: the shim ran jj in the working copy", before.op, after.op)
	}
	if after.commit != before.commit || after.author != before.author {
		t.Errorf("the working-copy commit is %s by %s, want %s by %s: the shim rewrote the other role's commit",
			after.commit, after.author, before.commit, before.author)
	}
	if after.file != before.file {
		t.Errorf("%s holds %q, want the other role's %q", edit, after.file, before.file)
	}
	var passed []string
	for _, frame := range child.received(t) {
		if raw, ok := frame.(shimwire.Raw); ok {
			passed = append(passed, string(raw.JSON))
		}
	}
	if !slices.Equal(passed, older) {
		t.Errorf("Oh My Pi read %v, want the older daemon's two lines passed on unchanged, in order: %q", frameTypes(child.received(t)), older)
	}
}

// copyState is what the test compares of the fixture's working copy: jj's operation head, the
// working-copy commit, its author and description, each read without a snapshot, and the bytes of
// one file.
type copyState struct {
	op, commit, author, description, file string
}

func readCopy(f *workFixture, file string) copyState {
	f.t.Helper()
	read := func(args ...string) string {
		f.t.Helper()
		return f.jj(f.ws, append([]string{"--ignore-working-copy", "-R", f.ws}, args...)...)
	}
	body, err := os.ReadFile(filepath.Join(f.ws, file))
	if err != nil {
		f.t.Fatal(err)
	}
	return copyState{
		op:          read("op", "log", "-n", "1", "--no-graph", "-T", "id"),
		commit:      read("log", "-r", "@", "--no-graph", "-T", "commit_id"),
		author:      read("log", "-r", "@", "--no-graph", "-T", `author.name() ++ " <" ++ author.email() ++ ">"`),
		description: read("log", "-r", "@", "--no-graph", "-T", "description"),
		file:        string(body),
	}
}

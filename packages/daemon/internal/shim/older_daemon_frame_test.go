package shim_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A daemon of an earlier release sent `adopt-working-copy` ahead of a phase task, naming the
// incoming role's identity and the task's branch, and its shim re-authored the working copy every
// role of the issue shares. A role of another phase can stand in that working copy with an edit in
// its undescribed working-copy commit. This shim answers no such frame: it passes the line to Oh My
// Pi as it passes every frame that is not its own, and leaves the working copy as it was — the
// edited file's bytes, the working-copy commit and its author, and jj's operation head.
//
// The test waits for the frame's handling by what the shim did with it, never by time: an answer of
// the shim's own to the frame, or Oh My Pi's record of the line ahead of the get_state sent after
// it, which the shim forwards in the order it reads them.
func TestAnOlderDaemonsAdoptionFrameChangesNoWorkingCopy(t *testing.T) {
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
		"FAKE_OMP_LOG="+child.log, "LEGION_WORKSPACE="+f.ws)
	run(t, cfg, newClock())
	p := daemon.accept(t)
	p.open(t)

	adoption := fmt.Sprintf(`{"type":"adopt-working-copy","id":"adopt-1","jjUser":"legion-implementer[bot]","jjEmail":"implementer@example.test","timeoutMs":%d,"branch":"legion/%s"}`,
		commandBudgetMillis(t), workIssue)
	p.sendLine(t, adoption)
	p.send(t, shimwire.GetState{ID: "after"})
	forwarded := func() bool {
		for _, frame := range child.received(t) {
			if raw, ok := frame.(shimwire.Raw); ok && string(raw.JSON) == adoption {
				return true
			}
		}
		return false
	}
	for handled := false; !handled; {
		frame := p.next(t)
		if frame.FrameType() == "adopt-working-copy-result" {
			t.Errorf("the shim answered the older daemon's adoption itself: %s", p.last)
			handled = true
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
	if !forwarded() {
		t.Errorf("Oh My Pi read %v, want the older daemon's line passed on unchanged: %s", frameTypes(child.received(t)), adoption)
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

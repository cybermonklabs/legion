package reaper

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// pipes makes the three stdio pipes a launch hands over, and returns the ends the caller keeps.
func pipes(t *testing.T) (stdio [3]*os.File, in *os.File, out, errOut *os.File) {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, f := range []*os.File{inR, inW, outR, outW, errR, errW} {
			_ = f.Close()
		}
	})
	return [3]*os.File{inR, outW, errW}, inW, outR, errR
}

// The reaper forks the tool, so the process the tool calls its parent is the reaper, not the
// executor that asked for it. The three descriptors the caller passed are the tool's stdio.
func TestTheReaperIsTheParentAndTheStdioIsTheCallers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, c := dialIn(t, dir, 7)
	id := uuid.New()
	if err := c.Claim(id); err != nil {
		t.Fatal(err)
	}
	stdio, in, out, _ := pipes(t)
	child, err := c.Launch(id, []string{"/bin/sh", "-c", `read line; echo "$line from $PPID"; read release`}, dir, stdio, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(in, "hello\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	words := strings.Fields(strings.TrimSpace(line))
	if len(words) != 3 || words[0] != "hello" {
		t.Fatalf("the tool answered %q; want its standard input back with its parent", line)
	}
	parent, err := strconv.Atoi(words[2])
	if err != nil {
		t.Fatal(err)
	}
	if parent != os.Getpid() && parent != child.PID {
		// The reaper is this supervisor; in process it is this test binary. What must never
		// happen is a parent that is neither the reaper nor the child's own group.
		t.Fatalf("the tool's parent is %d; the reaper is %d", parent, os.Getpid())
	}
	if !s.Live() {
		t.Fatal("the reaper does not own the child it forked")
	}
	if _, err := io.WriteString(in, "release\n"); err != nil {
		t.Fatal(err)
	}
}

// A launch must carry exactly three descriptors. None, too few and too many are each refused, and
// nothing forks: a tool whose stdio the caller did not fully name must never run.
func TestALaunchNeedsExactlyThreeRights(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, c := dialIn(t, dir, 7)
	stdio, _, _, _ := pipes(t)
	for name, rights := range map[string][]*os.File{
		"none":  {},
		"two":   {stdio[0], stdio[1]},
		"four":  {stdio[0], stdio[1], stdio[2], stdio[2]},
		"a nil": {stdio[0], nil, stdio[2]},
	} {
		id := uuid.New()
		if err := c.Claim(id); err != nil {
			t.Fatal(err)
		}
		if _, err := c.launchFiles(id, []string{"/bin/true"}, dir, nil, false, rights, false); !errors.Is(err, ErrRights) {
			t.Fatalf("a launch with %s answered %v; want ErrRights", name, err)
		}
		if held, err := c.Attempts(); err != nil {
			t.Fatal(err)
		} else {
			for _, at := range held {
				if at.AttemptID == id && at.State == StateStarted {
					t.Fatalf("a launch with %s started a process", name)
				}
			}
		}
	}
}

// The descriptors a launch receives are close-on-exec in the reaper, so no tool inherits the
// stdio of another, and the reaper keeps none of them after the fork.
func TestALaunchLeavesNoDescriptorsBehind(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, c := dialIn(t, dir, 7)
	before := openDescriptors(t)
	for range 8 {
		id := uuid.New()
		if err := c.Claim(id); err != nil {
			t.Fatal(err)
		}
		// Every end is closed in this iteration, so what the count measures afterwards is what
		// the reaper kept, not what this test still holds.
		ends, child := launchAndClose(t, c, id, dir)
		testwait.Eventually(t, "the child to exit", func() bool { return !procAlive(child.PID) })
		for _, f := range ends {
			_ = f.Close()
		}
	}
	testwait.Eventually(t, "the reaper to hold no more descriptors than it started with", func() bool {
		return openDescriptors(t) <= before+2
	})
	if s.Live() {
		t.Fatal("the reaper still reports a live child after every launch exited")
	}
}

// launchAndClose launches one tool and closes the three ends the reaper was given, returning the
// three this side keeps so the caller can close them too.
func launchAndClose(t *testing.T, c *Client, id uuid.UUID, dir string) ([]*os.File, Child) {
	t.Helper()
	var handed, kept []*os.File
	for range 3 {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		handed = append(handed, r)
		kept = append(kept, w)
	}
	child, err := c.Launch(id, []string{"/bin/true"}, dir, [stdioRights]*os.File{handed[0], handed[1], handed[2]}, false)
	for _, f := range handed {
		_ = f.Close()
	}
	if err != nil {
		for _, f := range kept {
			_ = f.Close()
		}
		t.Fatal(err)
	}
	return kept, child
}

func openDescriptors(t *testing.T) int {
	t.Helper()
	names, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(names)
}

func procAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

func dialIn(t *testing.T, dir string, generation int64) (*Supervisor, *Client) {
	t.Helper()
	s := listenTest(t, dir, generation)
	c, err := Dial(filepath.Join(dir, "reap.sock"), generation)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return s, c
}

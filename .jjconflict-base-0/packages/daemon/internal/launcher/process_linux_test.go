//go:build linux

package launcher

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// A microVM role-init's descendants are listed every process after its ancestors, by depth and then
// by pid, which is the order its stop signals them in (descendantsIn): a process of role-init's own
// subtree whose parent is a zombie still counts, each one's depth is its parent chain's length, and
// neither a process outside the subtree nor a chain that loops without reaching role-init is in it.
func TestARoleInitsDescendantsAreListedEveryProcessAfterItsAncestors(t *testing.T) {
	t.Parallel()
	const self = 10
	read := map[int]descendant{}
	for _, process := range []descendant{
		{pid: self, parent: 1, live: true},
		// A shell's loop: the shell, its sleep, and a sleep of the sleep's.
		{pid: 40, parent: self, live: true},
		{pid: 12, parent: 40, live: true},
		{pid: 11, parent: 12, live: true},
		{pid: 50, parent: self, live: true},
		// A zombie child of role-init's and a live child of a zombie's.
		{pid: 60, parent: self},
		{pid: 61, parent: 60, live: true},
		// Outside the subtree: the container's other processes and a chain that loops.
		{pid: 20, parent: 1, live: true},
		{pid: 21, parent: 20, live: true},
		{pid: 30, parent: 31, live: true},
		{pid: 31, parent: 30, live: true},
	} {
		read[process.pid] = process
	}
	want := []descendant{
		{pid: 40, parent: self, depth: 1, live: true},
		{pid: 50, parent: self, depth: 1, live: true},
		{pid: 60, parent: self, depth: 1},
		{pid: 12, parent: 40, depth: 2, live: true},
		{pid: 61, parent: 60, depth: 2, live: true},
		{pid: 11, parent: 12, depth: 3, live: true},
	}
	if got := descendantsIn(read, self); !slices.Equal(got, want) {
		t.Errorf("descendantsIn = %+v, want %+v", got, want)
	}
}

// A process lives while any of its threads does (liveTask): a leader whose own stat says it runs
// is its own live task; a leader its stat shows exited (Z, or X as it goes), which is how Linux
// shows a thread-group leader that has exited ahead of its other threads, lives through any other
// thread whose own stat says it runs, which liveTask names; and a process every thread of which has
// exited, or that has no thread list left to read, is gone. The tree is a fake /proc of the case's
// own in the kernel's layout, <pid>/stat and <pid>/task/<tid>/stat, each with a command that holds
// a space and a parenthesis, so the state is read past the command (statStateParentAndGroup).
func TestAProcessLivesWhileAnyOfItsThreadsDoes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stat := func(path string, pid int, state string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, fmt.Appendf(nil, "%d (a b)) %s 1 %d 0 0\n", pid, state, pid), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		pid     int
		leader  string
		threads map[int]string
		want    int
	}{
		{"a running leader", 100, "S", map[int]string{100: "S", 101: "Z"}, 100},
		{"an exited leader whose other thread runs", 200, "Z", map[int]string{200: "Z", 201: "Z", 202: "R"}, 202},
		{"a dying leader whose other thread sleeps", 300, "X", map[int]string{300: "X", 301: "D"}, 301},
		{"an exited leader whose threads have all exited", 400, "Z", map[int]string{400: "Z", 401: "X"}, 0},
		{"an exited leader with no thread list", 500, "Z", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(root, strconv.Itoa(tc.pid))
			stat(filepath.Join(dir, "stat"), tc.pid, tc.leader)
			for tid, state := range tc.threads {
				stat(filepath.Join(dir, "task", strconv.Itoa(tid), "stat"), tid, state)
			}
			state, _, _, ok := statStateParentAndGroup(root, tc.pid)
			if !ok || state != tc.leader {
				t.Fatalf("the leader's stat reads %q (ok %t), want %q", state, ok, tc.leader)
			}
			if got := liveTask(root, tc.pid, state); got != tc.want {
				t.Errorf("liveTask = %d, want %d", got, tc.want)
			}
		})
	}
}

//go:build linux

package launcher

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/testskip"
)

// requireNamespaceParents skips where the kernel cannot name a user namespace's parent. gVisor answers
// NS_GET_PARENT with ENOTTY, and each case that calls this walks a user namespace's parents: through
// the launcher's sweep of the processes left in a user namespace it holds, or through its own reading
// of its roles' user namespaces. Any other answer, an error such as EPERM included, lets the case run
// and judge that itself, as does a /proc/self/ns/user this cannot open. In GitHub Actions the ENOTTY
// answer fails the case instead (testskip.SkipOutsideCI).
func requireNamespaceParents(t *testing.T) {
	t.Helper()
	own, err := os.Open("/proc/self/ns/user")
	if err != nil {
		return
	}
	defer func() { _ = own.Close() }()
	parent, err := namespaceParent(own)
	if parent != nil {
		_ = parent.Close()
	}
	if errors.Is(err, unix.ENOTTY) {
		testskip.SkipOutsideCI(t, "this kernel cannot name a user namespace's parent (NS_GET_PARENT: %v), as under gVisor, and this case walks a user namespace's parents", err)
	}
}

func TestARoleInitsDescendantsAreListedEveryProcessAfterItsAncestors(t *testing.T) {
	t.Parallel()
	const self = 10
	read := map[int]descendant{}
	for _, process := range []descendant{
		{pid: self, parent: 1, live: true},
		{pid: 40, parent: self, live: true},
		{pid: 12, parent: 40, live: true},
		{pid: 11, parent: 12, live: true},
		{pid: 50, parent: self, live: true},
		{pid: 60, parent: self},
		{pid: 61, parent: 60, live: true},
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

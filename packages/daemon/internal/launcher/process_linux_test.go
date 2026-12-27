//go:build linux

package launcher

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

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

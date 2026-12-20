//go:build linux

package process

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeStat(t *testing.T, root string, pid int, comm, state string, parent, group, session int) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fields := make([]string, 20)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0], fields[1], fields[2], fields[3], fields[19] = state, strconv.Itoa(parent), strconv.Itoa(group), strconv.Itoa(session), "123"
	line := strconv.Itoa(pid) + " (" + comm + ") " + strings.Join(fields, " ") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeChildren writes thread tid of pid's children file, as the kernel lists it.
func writeChildren(t *testing.T, root string, pid, tid int, children ...int) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid), "task", strconv.Itoa(tid))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var line strings.Builder
	for _, child := range children {
		line.WriteString(strconv.Itoa(child) + " ")
	}
	if err := os.WriteFile(filepath.Join(dir, "children"), []byte(line.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLiveSessionWalksEveryThreadsDescendantsAndIgnoresExitedProcesses(t *testing.T) {
	root := t.TempDir()
	self := os.Getpid()
	// This process's two threads each forked a child; an orphan of session 10 reparented to it.
	writeChildren(t, root, self, self, 10, 12, 16)
	writeChildren(t, root, self, self+1, 20, 17)
	writeStat(t, root, 10, "leader", "S", self, 10, 10)
	writeChildren(t, root, 10, 10, 11, 13, 14, 15)
	writeStat(t, root, 11, "bash) a (b", "R", 10, 11, 10)
	writeChildren(t, root, 11, 11)
	writeStat(t, root, 12, "sibling", "S", self, 12, 12)
	writeChildren(t, root, 12, 12)
	writeStat(t, root, 13, "zombie", "Z", 10, 10, 10) // its parent, the leader, reaps it
	writeStat(t, root, 14, "dead", "X", 10, 10, 10)
	writeStat(t, root, 15, "dead", "x", 10, 10, 10)
	// 16 is listed but already gone.
	writeStat(t, root, 17, "orphan", "Z", self, 17, 10)
	// A member that left the session keeps its child in it.
	writeStat(t, root, 20, "left", "S", self, 20, 20)
	writeChildren(t, root, 20, 20, 21)
	writeStat(t, root, 21, "kept", "S", 20, 21, 10)
	writeChildren(t, root, 21, 21)
	live, orphans, err := liveSession(root, 10, time.Now().Add(time.Minute))
	wantLive := []member{{pid: 10, start: "123"}, {pid: 11, start: "123"}, {pid: 21, start: "123"}}
	if err != nil || !reflect.DeepEqual(live, wantLive) {
		t.Fatalf("live = %+v, %v; want %+v (every thread's descendants, not zombies, other sessions or vanished processes)", live, err, wantLive)
	}
	if want := []member{{pid: 17, start: "123"}}; !reflect.DeepEqual(orphans, want) {
		t.Fatalf("orphans = %+v, want only the exited member whose parent is this process: %+v", orphans, want)
	}
	fields, comm, err := StatAfterComm(root, 11)
	if err != nil || comm != "bash) a (b" || fields[3] != "10" {
		t.Fatalf("StatAfterComm = %v, %q, %v; want the full comm and session 10", fields, comm, err)
	}
}

func TestLiveSessionNeverReapsTheLeader(t *testing.T) {
	root := t.TempDir()
	self := os.Getpid()
	writeChildren(t, root, self, self, 10)
	writeStat(t, root, 10, "leader", "Z", self, 10, 10)
	if live, orphans, err := liveSession(root, 10, time.Now().Add(time.Minute)); err != nil || len(live) != 0 || len(orphans) != 0 {
		t.Fatalf("liveSession = %+v, %+v, %v; want the exited leader left to os/exec", live, orphans, err)
	}
}

func TestLiveSessionDoesNotTreatUnreadableMembershipAsEmpty(t *testing.T) {
	self := os.Getpid()
	for _, stat := range []string{"11 no comm\n", "11 (short) S 1\n", "11 (bad session) S 1 11 invalid 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 123\n"} {
		t.Run(strings.TrimSpace(stat), func(t *testing.T) {
			root := t.TempDir()
			writeChildren(t, root, self, self, 11)
			if err := os.MkdirAll(filepath.Join(root, "11"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "11", "stat"), []byte(stat), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := liveSession(root, 10, time.Now().Add(time.Minute)); err == nil {
				t.Fatal("unreadable session membership was reported as an empty session")
			}
		})
	}
	t.Run("children file holds a non-pid", func(t *testing.T) {
		root := t.TempDir()
		writeChildren(t, root, self, self)
		if err := os.WriteFile(filepath.Join(root, strconv.Itoa(self), "task", strconv.Itoa(self), "children"), []byte("11 x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := liveSession(root, 10, time.Now().Add(time.Minute)); err == nil {
			t.Fatal("an unreadable children file was reported as an empty session")
		}
	})
	// A kernel built without CONFIG_PROC_CHILDREN has the thread's directory but no children
	// file: that cannot read as "no children".
	t.Run("a running thread has no children file", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, strconv.Itoa(self), "task", strconv.Itoa(self)), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, _, err := liveSession(root, 10, time.Now().Add(time.Minute)); err == nil || !strings.Contains(err.Error(), "lists no children") {
			t.Fatalf("liveSession = %v, want an error naming the missing children file", err)
		}
	})
	if _, _, err := liveSession(filepath.Join(t.TempDir(), "missing"), 10, time.Now().Add(time.Minute)); err == nil {
		t.Fatal("missing /proc was reported as an empty session")
	}
	if _, _, err := liveSession(t.TempDir(), 10, time.Now().Add(time.Minute)); err == nil {
		t.Fatal("a /proc without this process's task directory was reported as an empty session")
	}
}

func TestLiveSessionHonorsCleanupBound(t *testing.T) {
	root := t.TempDir()
	self := os.Getpid()
	writeChildren(t, root, self, self, 10)
	writeStat(t, root, 10, "leader", "S", self, 10, 10)
	if _, _, err := liveSession(root, 10, time.Now().Add(-time.Second)); err == nil || !strings.Contains(err.Error(), "cleanup bound") {
		t.Fatalf("expired session walk returned %v, want a cleanup-bound error", err)
	}
}

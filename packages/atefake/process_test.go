package atefake

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
)

// Once the fake reaps a group's leader, the leader's number is free, and a
// signal to that number can reach a group that a new process made. Until
// then the leader is a zombie that still answers signal 0. The fake ends a
// cgroup through cgroup.kill, which names no process, so the cgroup rows check
// that no signal by number came after the reap and that the cgroup is gone.
// The leader starts a child that does not exit on its own. After the fake
// cleans up, the test checks that the child is gone or is a zombie, because
// the child's new parent may not reap it.
// Where the fake cannot make a cgroup, a link to a directory that holds
// cgroup.events stands for one: kill writes cgroup.kill through the link, reads
// "populated 0" and removes the link. The link kills no process, so those rows
// do not check the child.
func TestGroupKillComesBeforeTheLeaderIsReaped(t *testing.T) {
	for _, row := range []struct {
		name           string
		orphan, cgroup bool
	}{
		{name: "leader of a running actor exits"},
		{name: "leader of an orphaned execution exits", orphan: true},
		{name: "leader of a running actor in a cgroup exits", cgroup: true},
		{name: "leader of an orphaned execution in a cgroup exits", orphan: true, cgroup: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.cgroup && runtime.GOOS != "linux" {
				t.Skip("cgroup v2 needs Linux")
			}
			var mu sync.Mutex
			kills := map[int][]bool{}
			real := killGroup
			killGroup = func(pgid int, sig syscall.Signal) error {
				if sig == syscall.SIGKILL {
					mu.Lock()
					kills[pgid] = append(kills[pgid], syscall.Kill(pgid, 0) == nil)
					mu.Unlock()
				}
				return real(pgid, sig)
			}
			t.Cleanup(func() { killGroup = real })
			s, c := fixture(t, Config{
				Workers: map[string]map[string]string{"a": nil, "b": nil},
				Templates: map[string]Template{"test": {Command: []string{
					"sh", "-c", `sleep 1000 & echo $$ $! > "$ATEFAKE_VOLUME/pid.tmp" && mv "$ATEFAKE_VOLUME/pid.tmp" "$ATEFAKE_VOLUME/pid"; while [ ! -e "$ATEFAKE_VOLUME/exit" ]; do sleep .01; done`,
				}}},
			})
			ref, uid := actor(t, c, nil)
			_, err := resume(t.Context(), c, ref, uid)
			must(t, err)
			paths, err := s.Paths(ref)
			must(t, err)
			t.Cleanup(func() { _ = os.WriteFile(filepath.Join(paths.Volume, "exit"), nil, 0600) })
			var pid, childPID int
			if !eventually(func() bool {
				data, err := os.ReadFile(filepath.Join(paths.Volume, "pid"))
				if err != nil {
					return false
				}
				_, err = fmt.Sscan(string(data), &pid, &childPID)
				return err == nil
			}) {
				t.Fatal("the actor's leader did not write its process ID and its child's")
			}
			child, err := os.FindProcess(childPID)
			must(t, err)
			childEnded := false
			t.Cleanup(func() {
				if !childEnded {
					_ = child.Kill()
				}
				_ = child.Release()
			})
			var fake cgroup
			var fakeDir string
			if row.cgroup {
				fake, fakeDir = fakeCgroup(t)
			}
			s.mu.Lock()
			proc := s.actors[refID(ref)].proc
			proc.signals.Lock()
			group, forced := proc.group, row.cgroup && proc.group == ""
			if forced {
				group, proc.group = fake, fake
			}
			proc.signals.Unlock()
			s.mu.Unlock()
			if !row.cgroup && group != "" {
				t.Skip("the process has a cgroup, so the fake ends its group through cgroup.kill, not by number")
			}
			if row.orphan {
				must(t, s.SetNodeGone("a"))
				_, err := c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
				must(t, err)
				s.mu.Lock()
				_, orphaned := s.orphans[proc]
				s.mu.Unlock()
				if !orphaned {
					t.Fatal("RevertActor on a gone node did not orphan the execution")
				}
			}
			must(t, os.WriteFile(filepath.Join(paths.Volume, "exit"), nil, 0600))
			if !eventually(func() bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				if row.orphan {
					return len(s.orphans) == 0
				}
				return s.actors[refID(ref)].record.Status.State == crashed
			}) {
				t.Fatal("the fake did not clean up after the leader exited")
			}
			if forced {
				t.Log("the link kills no process, so the test does not check the child")
			} else if eventually(func() bool { return ended(t, childPID) }) {
				childEnded = true
			} else {
				t.Errorf("child %d of leader %d still runs after the fake cleaned up", childPID, pid)
			}
			if row.cgroup {
				if _, err := os.Lstat(string(group)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("cgroup %s is still there after its leader exited: %v", group, err)
				}
			}
			if forced {
				if data, err := os.ReadFile(filepath.Join(fakeDir, "cgroup.kill")); err != nil || string(data) != "1" {
					t.Fatalf("the fake did not write 1 to cgroup.kill: %q, %v", data, err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if !row.cgroup && len(kills[pid]) == 0 {
				t.Fatalf("the fake sent no SIGKILL to group %d after its leader exited", pid)
			}
			for i, unreaped := range kills[pid] {
				if !unreaped {
					t.Errorf("SIGKILL %d of %d to group %d came after the fake reaped the leader", i+1, len(kills[pid]), pid)
				}
			}
		})
	}
}

func fakeCgroup(t *testing.T) (cgroup, string) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 0\nfrozen 0\n"), 0600))
	link := filepath.Join(t.TempDir(), "atefake-cgroup")
	must(t, os.Symlink(dir, link))
	return cgroup(link), dir
}

func ended(t *testing.T, pid int) bool {
	t.Helper()
	if exited(pid) {
		return true
	}
	if runtime.GOOS != "linux" {
		return false
	}
	data, err := readProcessFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return true
	}
	must(t, err)
	stat := string(data)
	end := strings.LastIndexByte(stat, ')')
	if end < 0 || end+2 >= len(stat) {
		t.Fatalf("unreadable stat of process %d: %q", pid, stat)
	}
	return stat[end+2] == 'Z' || stat[end+2] == 'X'
}

// When the fake cannot wait for the leader to exit, reap waits through
// cmd.Wait, which frees the leader's number, so it cannot kill the rest of the
// process group. It writes a line about that through its descriptor for the
// actor's pid1.log, because a new open can fail for the same lack of
// descriptors; the test moves pid1.log away to check that. In a cgroup, stop
// later ends the rest of the group through cgroup.kill, and the line says so.
func TestReapLogsAnExitWaitThatFailed(t *testing.T) {
	for _, row := range []struct {
		name   string
		cgroup bool
		want   string
	}{
		{name: "leader without a cgroup", want: "the fake does not kill the rest of its process group"},
		{name: "leader in a cgroup", cgroup: true, want: "the fake kills the rest of its cgroup when it stops the process"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.cgroup && runtime.GOOS != "linux" {
				t.Skip("cgroup v2 needs Linux")
			}
			release := make(chan struct{})
			real := waitExited
			waitExited = func(int) error {
				<-release
				return syscall.EMFILE
			}
			t.Cleanup(func() { waitExited = real })
			s, c := fixture(t, Config{Templates: map[string]Template{"test": {Command: []string{
				"sh", "-c", `while [ ! -e "$ATEFAKE_VOLUME/exit" ]; do sleep .01; done`,
			}}}})
			releaseOnce := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseOnce)
			var fake cgroup
			if row.cgroup {
				fake, _ = fakeCgroup(t)
			}
			ref, uid := actor(t, c, nil)
			_, err := resume(t.Context(), c, ref, uid)
			must(t, err)
			paths, err := s.Paths(ref)
			must(t, err)
			t.Cleanup(func() { _ = os.WriteFile(filepath.Join(paths.Volume, "exit"), nil, 0600) })
			moved := filepath.Join(paths.Share, "pid1.log.moved")
			must(t, os.Rename(filepath.Join(paths.Share, "pid1.log"), moved))
			s.mu.Lock()
			proc := s.actors[refID(ref)].proc
			pid, group := proc.cmd.Process.Pid, proc.group
			if row.cgroup && group == "" {
				group, proc.group = fake, fake
			}
			s.mu.Unlock()
			releaseOnce()
			if !row.cgroup && group != "" {
				t.Skip("the process has a cgroup, so the line names the cgroup")
			}
			must(t, os.WriteFile(filepath.Join(paths.Volume, "exit"), nil, 0600))
			if !eventually(func() bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				return s.actors[refID(ref)].record.Status.State == crashed
			}) {
				t.Fatal("the fake did not reap the leader after it exited")
			}
			data, err := os.ReadFile(moved)
			must(t, err)
			for line := range strings.SplitSeq(string(data), "\n") {
				if strings.Contains(line, "process "+strconv.Itoa(pid)+" ") && strings.Contains(line, syscall.EMFILE.Error()) && strings.Contains(line, row.want) {
					return
				}
			}
			t.Fatalf("the process's log has no line that names process %d, the error %q and %q:\n%s", pid, syscall.EMFILE.Error(), row.want, data)
		})
	}
}

// The process helpers of these tests read /proc only on Linux. exited works
// everywhere, and processState is what frozen uses where there is no /proc.
func TestProcessHelpersSeeStoppedAndExitedProcesses(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	must(t, cmd.Start())
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	_, err := exec.LookPath("ps")
	ps := err == nil
	if exited(pid) || ps && processState(t, pid) == 'T' || frozen(t, pid) {
		t.Fatalf("running process %d reads as exited or stopped", pid)
	}
	must(t, cmd.Process.Signal(syscall.SIGSTOP))
	if !eventually(func() bool { return frozen(t, pid) }) {
		t.Fatalf("stopped process %d does not read as frozen", pid)
	}
	if ps && processState(t, pid) != 'T' {
		t.Fatalf("ps does not report stopped process %d as T", pid)
	}
	must(t, cmd.Process.Kill())
	if !eventually(func() bool { return ps && processState(t, pid) == 'Z' || !ps }) || exited(pid) {
		t.Fatalf("unreaped process %d reads as exited", pid)
	}
	_ = cmd.Wait()
	if !exited(pid) || ps && processState(t, pid) != 0 {
		t.Fatalf("reaped process %d does not read as exited", pid)
	}
	if !ps {
		t.Log("ps is not installed, so processState was not checked")
	}
}

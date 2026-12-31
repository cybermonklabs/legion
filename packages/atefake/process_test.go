package atefake

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
)

// Once the fake reaps a group's leader, the leader's number is free, and a
// signal to that number can reach a group that a new process made. Until
// then the leader is a zombie that still answers signal 0.
func TestGroupKillComesBeforeTheLeaderIsReaped(t *testing.T) {
	for _, row := range []struct {
		name   string
		orphan bool
	}{
		{name: "leader of a running actor exits"},
		{name: "leader of an orphaned execution exits", orphan: true},
	} {
		t.Run(row.name, func(t *testing.T) {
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
					"sh", "-c", `echo $$ > "$ATEFAKE_VOLUME/pid.tmp" && mv "$ATEFAKE_VOLUME/pid.tmp" "$ATEFAKE_VOLUME/pid"; while [ ! -e "$ATEFAKE_VOLUME/exit" ]; do sleep .01; done`,
				}}},
			})
			ref, uid := actor(t, c, nil)
			_, err := resume(t.Context(), c, ref, uid)
			must(t, err)
			paths, err := s.Paths(ref)
			must(t, err)
			var pid int
			if !eventually(func() bool {
				data, err := os.ReadFile(filepath.Join(paths.Volume, "pid"))
				if err != nil {
					return false
				}
				pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
				return err == nil
			}) {
				t.Fatal("the actor's leader did not write its process ID")
			}
			if row.orphan {
				must(t, s.SetNodeGone("a"))
				_, err := c.RevertActor(t.Context(), &ateapi.RevertActorRequest{Actor: ref})
				must(t, err)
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
			mu.Lock()
			defer mu.Unlock()
			if len(kills[pid]) == 0 {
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

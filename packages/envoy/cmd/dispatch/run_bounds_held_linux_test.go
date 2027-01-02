//go:build memory && testhooks

package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/testwait"
)

const speedServerCPUs = 9

func parentPID(pid int) int {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw[strings.LastIndexByte(string(raw), ')')+1:]))
	if len(fields) < 2 {
		return 0
	}
	parent, _ := strconv.Atoi(fields[1])
	return parent
}

func processTree(root int) []int {
	entries, _ := os.ReadDir("/proc")
	children := map[int][]int{}
	for _, entry := range entries {
		if pid, err := strconv.Atoi(entry.Name()); err == nil {
			parent := parentPID(pid)
			children[parent] = append(children[parent], pid)
		}
	}
	tree := []int{root}
	for index := 0; index < len(tree); index++ {
		tree = append(tree, children[tree[index]]...)
	}
	return tree
}

func holdTree(root int, cpus *unix.CPUSet) (int, error) {
	for range 100 {
		threads, moved := 0, 0
		for _, pid := range processTree(root) {
			tasks, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
			if err != nil {
				continue
			}
			for _, task := range tasks {
				tid, err := strconv.Atoi(task.Name())
				var now unix.CPUSet
				if err != nil || unix.SchedGetaffinity(tid, &now) != nil {
					continue
				}
				threads++
				if now == *cpus {
					continue
				}
				if err := unix.SchedSetaffinity(tid, cpus); err != nil && !errors.Is(err, unix.ESRCH) {
					return 0, fmt.Errorf("thread %d of process %d: %w", tid, pid, err)
				}
				moved++
			}
		}
		if moved == 0 {
			return threads, nil
		}
	}
	return 0, fmt.Errorf("the processes under %d kept starting threads on other CPUs", root)
}

func cpuSetOf(cpus []int) *unix.CPUSet {
	var set unix.CPUSet
	for _, cpu := range cpus {
		set.Set(cpu)
	}
	return &set
}

func (s *runServer) launchHeld(t *testing.T, env ...string) *unix.CPUSet {
	t.Helper()
	var given unix.CPUSet
	if err := unix.SchedGetaffinity(0, &given); err != nil {
		t.Fatalf("read this test's CPUs: %v", err)
	}
	var cpus []int
	for cpu := range len(given) * 64 {
		if given.IsSet(cpu) {
			cpus = append(cpus, cpu)
		}
	}
	if len(cpus) < 2*speedServerCPUs {
		t.Logf("c29: this test has %d CPUs, fewer than %d, so the server runs on all of them, not held to %d as in a server container",
			len(cpus), 2*speedServerCPUs, speedServerCPUs)
		s.launch(t, env...)
		return nil
	}
	var backend int
	if err := s.memory.database.Pool.QueryRow(testwait.Context(t), `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatalf("read a Postgres backend's process: %v", err)
	}
	postmaster := parentPID(backend)
	for _, root := range []int{postmaster, os.Getpid()} {
		if _, err := holdTree(root, cpuSetOf(cpus[speedServerCPUs:])); err != nil {
			t.Fatalf("hold Postgres and this test to CPUs %v: %v", cpus[speedServerCPUs:], err)
		}
	}
	s.launch(t, append(env, "GOMAXPROCS="+strconv.Itoa(speedServerCPUs))...)
	held := cpuSetOf(cpus[:speedServerCPUs])
	threads, err := holdTree(s.command.Process.Pid, held)
	if err != nil {
		t.Fatalf("hold the server to CPUs %v: %v", cpus[:speedServerCPUs], err)
	}
	t.Logf("c29: the server %d and its processes, %d threads, run on CPUs %v with GOMAXPROCS %d, as in a server container; Postgres's postmaster %d and its processes, and this test, run on CPUs %v",
		s.command.Process.Pid, threads, cpus[:speedServerCPUs], speedServerCPUs, postmaster, cpus[speedServerCPUs:])
	return held
}

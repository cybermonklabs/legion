// Package lifecycle records what the throwaway server controls observe of each server process
// a proof starts: its start, its readiness, its first use by the test and the completion of its
// Wait. It reads the support's own records and the running process; it starts and stops nothing.
package lifecycle

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// File is the name of the record in TEST_UNDECLARED_OUTPUTS_DIR that bazel/postgres/server_stop.py reads.
const File = "control-lifecycle.jsonl"

// Record appends one observation to File under an exclusive lock, so parallel subtests' lines
// never interleave. It fails t when Bazel gave the test no outputs directory.
func Record(t testing.TB, event, service string, pid int, endpoint, detail string) {
	t.Helper()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		t.Fatal("TEST_UNDECLARED_OUTPUTS_DIR is unset: the control's lifecycle evidence has nowhere to go")
	}
	line, err := json.Marshal(struct {
		Event    string `json:"event"`
		Service  string `json:"service"`
		PID      int    `json:"pid"`
		Endpoint string `json:"endpoint"`
		At       int64  `json:"at"`
		Detail   string `json:"detail,omitempty"`
	}{event, service, pid, endpoint, time.Now().UnixNano(), detail})
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(dir, File), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN) }()
	if _, err := file.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

// Log keeps what the process wrote, read from the file the process itself wrote, beside File.
func Log(t testing.TB, service string, pid int, text []byte) {
	t.Helper()
	path := filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), service+"-"+strconv.Itoa(pid)+".log")
	if err := os.WriteFile(path, text, 0o600); err != nil {
		t.Error(err)
	}
}

// Process is one server process a support helper starts for a proof test.
type Process struct {
	t                         testing.TB
	Service, Endpoint, Output string
	PID                       int
}

// Observe must be called before the helper that starts the process. Its cleanup is registered
// first, so it runs after the helper's own cleanup, which waits for exec.Cmd.Wait: a direct child
// whose Wait has returned has been reaped and is gone from /proc, while a signalled child that no
// Wait reaped stays there as a zombie. The earlier t.TempDir keeps a log the process wrote under the
// test's temporary directory until this cleanup has read it.
func Observe(t testing.TB, service string) *Process {
	t.Helper()
	t.TempDir()
	p := &Process{t: t, Service: service}
	t.Cleanup(p.waited)
	return p
}

func (p *Process) waited() {
	if p.PID == 0 {
		return
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(p.PID)); err == nil {
		p.t.Errorf("%s pid %d is still a process after its helper's cleanup", p.Service, p.PID)
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		p.t.Error(err)
		return
	}
	if p.t.Failed() {
		return
	}
	Record(p.t, "wait", p.Service, p.PID, p.Endpoint, "helper cleanup returned and its direct child was reaped")
	if p.Output == "" {
		return
	}
	text, err := os.ReadFile(p.Output)
	if err != nil {
		p.t.Error(err)
		return
	}
	Log(p.t, p.Service, p.PID, text)
}

// Ready names the process by the support's own process-ready timing line whose pid's command line
// holds argument, a value only this server was given (its port, its socket directory). It reads
// /proc only for the pids those lines name, never every process on the machine.
func (p *Process) Ready(endpoint, output, argument string) {
	p.t.Helper()
	text, err := os.ReadFile(filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "services-start.jsonl"))
	if err != nil {
		p.t.Fatal(err)
	}
	for _, raw := range strings.Split(strings.TrimSpace(string(text)), "\n") {
		var row struct {
			Service string `json:"service"`
			Part    string `json:"part"`
			PID     int    `json:"pid"`
		}
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			p.t.Fatal(err)
		}
		if row.Service != p.Service || row.Part != "process-ready" {
			continue
		}
		command, err := os.ReadFile("/proc/" + strconv.Itoa(row.PID) + "/cmdline")
		if err != nil || !slices.Contains(strings.Split(string(command), "\x00"), argument) {
			continue
		}
		if p.PID != 0 && p.PID != row.PID {
			p.t.Fatalf("two live %s processes, %d and %d, hold %s", p.Service, p.PID, row.PID, argument)
		}
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(row.PID) + "/stat")
		if err != nil {
			p.t.Fatal(err)
		}
		// comm is parenthesized and can itself contain a ')'; ppid follows state after it.
		fields := strings.Fields(string(stat)[strings.LastIndexByte(string(stat), ')')+1:])
		if len(fields) < 2 || fields[1] != strconv.Itoa(os.Getpid()) {
			p.t.Fatalf("the ready %s pid %d is not a direct child of this test process", p.Service, row.PID)
		}
		p.PID = row.PID
	}
	if p.PID == 0 {
		p.t.Fatalf("no live %s process holds %s among the support's process-ready records", p.Service, argument)
	}
	p.Endpoint, p.Output = endpoint, output
	Record(p.t, "start", p.Service, p.PID, endpoint, "live child holds "+argument)
	Record(p.t, "ready", p.Service, p.PID, endpoint, "the support's own process-ready record")
}

// Used records that the test has used the ready server.
func (p *Process) Used(detail string) {
	Record(p.t, "used", p.Service, p.PID, p.Endpoint, detail)
}

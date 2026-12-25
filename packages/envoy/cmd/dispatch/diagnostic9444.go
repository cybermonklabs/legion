package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const diagnostic9444Directory = "/work/diag/observations"

var diagnostic9444State struct {
	sync.Mutex
	file       *os.File
	began      time.Time
	test       string
	shard      string
	outputsDir string
	giveUp     time.Time
}

type diagnostic9444Identity struct {
	PID       int    `json:"pid"`
	ParentPID int    `json:"parent_pid"`
	ID        string `json:"id"`
	Start     string `json:"proc_start"`
	Signal    string `json:"signal"`
}

func init() {
	if info, err := os.Stat(diagnostic9444Directory); err != nil || !info.IsDir() {
		return
	}
	file, err := os.CreateTemp(diagnostic9444Directory, fmt.Sprintf("process-%d-*.jsonl", os.Getpid()))
	if err != nil {
		diagnostic9444Error("open process observations")
		return
	}
	diagnostic9444State.file = file
	diagnostic9444State.began = time.Now()
	diagnostic9444State.test = os.Getenv("ENVOY_DIAGNOSTIC9444_TEST")
	diagnostic9444State.shard = os.Getenv("TEST_SHARD_INDEX")
	if shard := os.Getenv("ENVOY_DIAGNOSTIC9444_SHARD"); shard != "" {
		diagnostic9444State.shard = shard
	}
	diagnostic9444State.outputsDir = os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if directory := os.Getenv("ENVOY_DIAGNOSTIC9444_OUTPUTS_DIR"); directory != "" {
		diagnostic9444State.outputsDir = directory
	}
	diagnostic9444State.giveUp, _ = time.Parse(time.RFC3339Nano, os.Getenv("ENVOY_DIAGNOSTIC9444_GIVE_UP_AT"))
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGUSR1)
	go func() {
		var once sync.Once
		for range signals {
			once.Do(func() { diagnostic9444Stacks("SIGUSR1") })
		}
	}()
	executable, executableErr := os.Executable()
	mode := "server-or-test"
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		mode = "migrate"
	}
	diagnostic9444Record("identity", map[string]any{"ppid": os.Getppid(), "executable": executable, "executable_available": executableErr == nil, "mode": mode, "build_commit": buildCommit, "stack_signal": "SIGUSR1"})
	id := os.Getenv("ENVOY_DIAGNOSTIC9444_ID")
	if id == "" {
		return
	}
	if filepath.Base(id) != id {
		diagnostic9444Record("receiver_unavailable", map[string]any{"error": "invalid capture identity"})
		return
	}
	start, err := diagnostic9444ProcessStart(os.Getpid())
	if err != nil {
		diagnostic9444Record("receiver_unavailable", map[string]any{"error": "read process start identity"})
		return
	}
	identity := diagnostic9444Identity{PID: os.Getpid(), ParentPID: os.Getppid(), ID: id, Start: start, Signal: "SIGUSR1"}
	body, err := json.Marshal(identity)
	if err != nil {
		diagnostic9444Error("encode stack receiver identity")
		return
	}
	temporary, err := os.CreateTemp(diagnostic9444Directory, fmt.Sprintf("receiver-%d-*.tmp", os.Getpid()))
	if err != nil {
		diagnostic9444Error("open stack receiver identity")
		return
	}
	n, writeErr := temporary.Write(body)
	closeErr := temporary.Close()
	path := filepath.Join(diagnostic9444Directory, "receiver-"+id+".json")
	if writeErr != nil || n != len(body) || closeErr != nil {
		_ = os.Remove(temporary.Name())
		diagnostic9444Error("write stack receiver identity")
		return
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		_ = os.Remove(temporary.Name())
		diagnostic9444Error("publish stack receiver identity")
		return
	}
	diagnostic9444Record("receiver_available", map[string]any{"path": filepath.Base(path), "signal": "SIGUSR1", "proc_start": start})
}

func diagnostic9444Error(stage string) {
	_, _ = fmt.Fprintln(os.Stderr, "DIAGNOSTIC9444_CAPTURE_ERROR: "+stage)
}

func diagnostic9444Record(event string, fields map[string]any) {
	diagnostic9444State.Lock()
	defer diagnostic9444State.Unlock()
	if diagnostic9444State.file == nil {
		return
	}
	now := time.Now()
	fields["event"] = event
	fields["at"] = now.UTC().Format(time.RFC3339Nano)
	fields["elapsed_ns"] = now.Sub(diagnostic9444State.began).Nanoseconds()
	fields["pid"] = os.Getpid()
	if _, set := fields["test"]; !set {
		fields["test"] = diagnostic9444State.test
	}
	fields["shard"] = diagnostic9444State.shard
	fields["outputs_dir"] = diagnostic9444State.outputsDir
	if !diagnostic9444State.giveUp.IsZero() {
		if _, set := fields["remaining_ns"]; !set {
			fields["give_up_at"] = diagnostic9444State.giveUp.UTC().Format(time.RFC3339Nano)
			fields["remaining_ns"] = diagnostic9444State.giveUp.Sub(now).Nanoseconds()
		}
	}
	body, err := json.Marshal(fields)
	if err != nil {
		diagnostic9444Error("encode process observation")
		return
	}
	n, err := diagnostic9444State.file.Write(append(body, '\n'))
	if err != nil || n != len(body)+1 {
		diagnostic9444Error("write process observation")
	}
}

func diagnostic9444Mark(phase string) {
	diagnostic9444Record("phase", map[string]any{"phase": phase})
}

func diagnostic9444ProcessStart(pid int) (string, error) {
	body, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	end := strings.LastIndex(string(body), ") ")
	if end < 0 {
		return "", fmt.Errorf("process stat has no command terminator")
	}
	fields := strings.Fields(string(body[end+2:]))
	if len(fields) < 20 {
		return "", fmt.Errorf("process stat has no start time")
	}
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return "", err
	}
	return fields[19], nil
}

func diagnostic9444StackFile(directory string) (path string, size int, truncated bool, err error) {
	body := make([]byte, 1<<20)
	for {
		size = runtime.Stack(body, true)
		if size < len(body) || len(body) >= 16<<20 {
			break
		}
		body = make([]byte, 2*len(body))
	}
	truncated = size == len(body)
	file, err := os.CreateTemp(directory, fmt.Sprintf("stacks-%d-*.txt", os.Getpid()))
	if err != nil {
		return "", size, truncated, err
	}
	path = file.Name()
	n, writeErr := file.Write(body[:size])
	closeErr := file.Close()
	switch {
	case writeErr != nil:
		err = writeErr
	case n != size:
		err = fmt.Errorf("stack capture short write: %d of %d", n, size)
	case closeErr != nil:
		err = closeErr
	}
	return path, size, truncated, err
}

func diagnostic9444Stacks(trigger string) {
	path, size, truncated, err := diagnostic9444StackFile(diagnostic9444Directory)
	fields := map[string]any{"trigger": trigger, "bytes": size, "truncated": truncated, "available": err == nil}
	if path != "" {
		fields["path"] = filepath.Base(path)
	}
	if err != nil {
		fields["error"] = err.Error()
		diagnostic9444Error("write goroutine stacks")
	}
	diagnostic9444Record("stacks", fields)
}

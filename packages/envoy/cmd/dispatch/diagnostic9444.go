package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

const diagnostic9444Directory = "/work/diag/observations"

var diagnostic9444State struct {
	sync.Mutex
	file  *os.File
	began time.Time
}

func init() {
	if info, err := os.Stat(diagnostic9444Directory); err != nil || !info.IsDir() {
		return
	}
	file, err := os.CreateTemp(diagnostic9444Directory, fmt.Sprintf("process-%d-*.jsonl", os.Getpid()))
	if err != nil {
		return
	}
	diagnostic9444State.file = file
	diagnostic9444State.began = time.Now()
	executable, _ := os.Executable()
	mode := "server-or-test"
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		mode = "migrate"
	}
	diagnostic9444Record("identity", map[string]any{"pid": os.Getpid(), "ppid": os.Getppid(), "executable": executable, "mode": mode, "build_commit": buildCommit})
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for at := range ticker.C {
			body := make([]byte, 1<<20)
			var size int
			for {
				size = runtime.Stack(body, true)
				if size < len(body) || len(body) >= 16<<20 {
					break
				}
				body = make([]byte, 2*len(body))
			}
			path := filepath.Join(diagnostic9444Directory, fmt.Sprintf("stacks-%d-%d.txt", os.Getpid(), at.UnixNano()))
			err := os.WriteFile(path, body[:size], 0o600)
			diagnostic9444Record("stacks", map[string]any{"path": filepath.Base(path), "bytes": size, "truncated": size == len(body), "available": err == nil})
		}
	}()
}

func diagnostic9444Record(event string, fields map[string]any) {
	diagnostic9444State.Lock()
	defer diagnostic9444State.Unlock()
	if diagnostic9444State.file == nil {
		return
	}
	fields["event"] = event
	fields["at"] = time.Now().UTC().Format(time.RFC3339Nano)
	fields["elapsed_ns"] = time.Since(diagnostic9444State.began).Nanoseconds()
	fields["pid"] = os.Getpid()
	body, err := json.Marshal(fields)
	if err == nil {
		_, _ = diagnostic9444State.file.Write(append(body, '\n'))
	}
}

func diagnostic9444Mark(phase string) {
	diagnostic9444Record("phase", map[string]any{"phase": phase})
}

func diagnostic9444Probe(pid int, output []byte) {
	if diagnostic9444State.file == nil {
		return
	}
	path := filepath.Join(diagnostic9444Directory, fmt.Sprintf("probe-output-%d.log", pid))
	err := os.WriteFile(path, output, 0o600)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "DIAGNOSTIC9444_CAPTURE_ERROR: probe output write failed")
	}
	diagnostic9444Record("probe_output", map[string]any{"child_pid": pid, "path": filepath.Base(path), "bytes": len(output), "available": err == nil})
}

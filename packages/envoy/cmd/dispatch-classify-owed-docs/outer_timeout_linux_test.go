//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestClassifierOuterTimeoutKillsCPUWorker(t *testing.T) {
	// Adopt and reap this test's orphan rather than rely on the pod's PID 1.
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Fatalf("set child subreaper: %v", err)
	}
	defer unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0)
	tmp := t.TempDir()
	pidFile := filepath.Join(tmp, "worker.pid")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	jobs := filepath.Join("..", "..", "loadtest", "jobs")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	parent := exec.CommandContext(ctx, "bash", "-c", `
		source "$1/classify-owed-docs.sh"
		run_bounded_classify_stage 7 "$1/classify-output-allowlist.jq" \
			"$2/raw.json" "$2/stdio.jsonl" "$2/safe.json" "$3" "-test.run=^TestHelperWorkerProcess$"
	`, "_", jobs, tmp, self)
	parent.Env = append(os.Environ(), "CLASSIFIER_TEST_HELPER=outer-coordinator", "CLASSIFIER_TEST_PID_FILE="+pidFile)
	var output bytes.Buffer
	parent.Stdout = &output
	parent.Stderr = &output
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer parent.Process.Kill()
	workerPID := 0
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if _, err := fmt.Sscan(string(raw), &workerPID); err == nil && workerPID > 0 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if workerPID <= 0 {
		_ = parent.Process.Kill()
		_ = parent.Wait()
		t.Fatalf("worker did not start: %s", output.String())
	}
	reaped := false
	defer func() {
		if !reaped {
			_ = syscall.Kill(workerPID, syscall.SIGKILL)
			_, _ = syscall.Wait4(workerPID, nil, 0, nil)
		}
	}()
	err = parent.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || (exitErr.ExitCode() != 124 && exitErr.ExitCode() != 137) {
		t.Fatalf("outer timeout: err=%v output=%s", err, output.String())
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var status syscall.WaitStatus
		got, err := syscall.Wait4(workerPID, &status, syscall.WNOHANG, nil)
		if err != nil {
			t.Fatalf("wait for adopted worker: %v", err)
		}
		if got == workerPID {
			reaped = true
			if !status.Signaled() || (status.Signal() != syscall.SIGTERM && status.Signal() != syscall.SIGKILL) {
				t.Fatalf("worker termination: %v", status)
			}
			if err := syscall.Kill(workerPID, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("worker remains after reap: %v", err)
			}
			t.Log("real wrapper timeout terminated the coordinator and CPU worker; worker reaped")
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("CPU worker survived the real outer timeout")
}

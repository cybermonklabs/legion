//go:build diagnostic9444smoke

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDiagnostic9444TriggerLifecycle(t *testing.T) {
	fired := make(chan time.Time, 2)
	end := time.Now().Add(5*time.Second + 30*time.Millisecond)
	trigger := newDiagnostic9444Trigger(end, func(context.Context, time.Time, []string) { fired <- time.Now() })
	t.Cleanup(trigger.stop)
	if at := testwait.Receive(t, "the independent pre-cancel trigger", fired); !at.Before(end) {
		t.Fatalf("snapshot at %s did not precede give-up %s", at, end)
	}
	trigger.stop()
	select {
	case <-fired:
		t.Fatal("one deadline caused duplicate captures")
	default:
	}
	stopped := newDiagnostic9444Trigger(time.Now().Add(time.Hour), func(context.Context, time.Time, []string) { fired <- time.Now() })
	stopped.stop()
	select {
	case <-fired:
		t.Fatal("stopping the timer caused a capture")
	default:
	}
}

func TestDiagnostic9444SignalPreservesChildLifetime(t *testing.T) {
	if os.Getenv("DIAGNOSTIC9444_SMOKE_CHILD") == "1" {
		fmt.Println("diagnostic child ready")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil || line != "exit normally\n" {
			t.Fatalf("normal exit input: %q %v", line, err)
		}
		fmt.Println("diagnostic child normal exit")
		return
	}
	if diagnostic9444State.file == nil {
		t.Fatal("create /work/diag/observations before running this smoke")
	}
	command := exec.Command(os.Args[0], "-test.run=^TestDiagnostic9444SignalPreservesChildLifetime$", "-test.timeout=20s")
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "DIAGNOSTIC9444_SMOKE_CHILD=1"}
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close() })
	process := cmdtest.Start(t, "instrumented smoke child", command)
	process.WaitForOutput(t, "diagnostic child ready")
	var child cmdtest.Diagnostic9444Child
	for _, live := range cmdtest.Diagnostic9444Children() {
		if live.Process == command.Process {
			child = live
		}
	}
	if child.Process == nil || child.ID == "" {
		t.Fatal("the running child has no captured identity")
	}
	if !diagnostic9444SignalChild(child) {
		t.Fatal("the confirmed child did not receive the stack request")
	}
	var stackPath string
	testwait.Until(t, "a successful child stack receipt and its complete file", func() (string, bool) {
		files, err := filepath.Glob(filepath.Join(diagnostic9444Directory, fmt.Sprintf("process-%d-*.jsonl", command.Process.Pid)))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(string(body), "\n") {
				var receipt struct {
					Event     string `json:"event"`
					Trigger   string `json:"trigger"`
					Path      string `json:"path"`
					Bytes     int    `json:"bytes"`
					Available bool   `json:"available"`
					Truncated bool   `json:"truncated"`
				}
				if json.Unmarshal([]byte(line), &receipt) != nil || receipt.Event != "stacks" || receipt.Trigger != "SIGUSR1" {
					continue
				}
				if !receipt.Available || receipt.Truncated {
					t.Fatalf("child stack capture was unavailable or truncated: %s", line)
				}
				stackPath = filepath.Join(diagnostic9444Directory, receipt.Path)
				stacks, err := os.ReadFile(stackPath)
				if err != nil || len(stacks) != receipt.Bytes || !strings.Contains(string(stacks), "TestDiagnostic9444SignalPreservesChildLifetime") {
					t.Fatalf("child stacks disagree with receipt: bytes=%d receipt=%d error=%v", len(stacks), receipt.Bytes, err)
				}
				return stackPath, true
			}
		}
		return "waiting for child stack receipt", false
	})
	select {
	case <-process.Exited:
		t.Fatal("SIGUSR1 terminated the child")
	default:
	}
	if _, err := input.Write([]byte("exit normally\n")); err != nil {
		t.Fatal(err)
	}
	process.WaitExit(t, "normal stdin instruction after stack capture")
	if code := command.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("child normal exit = %d, want 0:\n%s", code, process.Output)
	}
	if !strings.Contains(process.Output.String(), "diagnostic child normal exit") {
		t.Fatal("the child did not reach its normal exit path")
	}
	t.Logf("nonterminating signal smoke: pid=%d stacks=%s exit=0", command.Process.Pid, stackPath)
}

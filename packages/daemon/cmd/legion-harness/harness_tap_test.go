package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestHarnessTapPassesSignalsToItsAgent(t *testing.T) {
	t.Parallel()
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			log, ready := filepath.Join(dir, "tap.jsonl"), filepath.Join(dir, "ready")
			cmd := exec.CommandContext(testwait.Context(t), harnessExecutable(t), "tap", "--log", log, "--", "sh", "-c", `echo $$ >"$0.tmp" && mv "$0.tmp" "$0" && exec sleep 3600`, ready)
			cmd.Env = append(os.Environ(), testMainEnv+"=1")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			var agentPID int
			t.Cleanup(func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
				if agentPID > 0 {
					_ = syscall.Kill(agentPID, syscall.SIGKILL)
				}
			})
			testwait.Eventually(t, "the tap agent to start", func() bool {
				data, err := os.ReadFile(ready)
				if err != nil {
					return false
				}
				agentPID, err = strconv.Atoi(strings.TrimSpace(string(data)))
				return err == nil && agentPID > 0
			})
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			err := cmd.Wait()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 143 {
				t.Fatalf("legion-harness tap after %v: %v, want exit status 143 (stderr %q)", sig, err, stderr.String())
			}
			agentPID = 0
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			_, last, ok := bytes.Cut(bytes.TrimSpace(data), []byte{'\n'})
			if !ok {
				last = bytes.TrimSpace(data)
			}
			if i := bytes.LastIndexByte(last, '\n'); i >= 0 {
				last = last[i+1:]
			}
			var record struct {
				Dir  string `json:"dir"`
				Exit int    `json:"exit"`
			}
			if err := json.Unmarshal(last, &record); err != nil || record.Dir != "exit" || record.Exit != 143 {
				t.Fatalf("last tap record = %s (%v), want the agent's exit 143", last, err)
			}
		})
	}
}

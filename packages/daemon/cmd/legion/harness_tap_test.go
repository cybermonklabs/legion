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
	"time"
)

// SIGTERM or SIGHUP sent to `legion harness tap` reaches its agent as SIGTERM: the tap exits with
// the agent's status, 143, and the log's last record is the agent's exit. main ends the command's
// context on SIGTERM; SIGHUP, which a client's closing terminal sends, only the tap's own handler
// catches.
func TestHarnessTapPassesSignalsToItsAgent(t *testing.T) {
	t.Parallel()
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			log, ready := filepath.Join(dir, "tap.jsonl"), filepath.Join(dir, "ready")
			// The agent writes its pid, which exec keeps for sleep, and then only a signal ends it.
			cmd := exec.Command(legionCopy(t), "harness", "tap", "--log", log, "--", "sh", "-c", `echo $$ >"$0.tmp" && mv "$0.tmp" "$0" && exec sleep 3600`, ready)
			cmd.Env = append(os.Environ(), testMainEnv+"=1")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				// A tap that did not pass the signal on leaves its agent behind; end both.
				_ = cmd.Process.Kill()
				if pid, err := strconv.Atoi(strings.TrimSpace(readFileOrEmpty(ready))); err == nil {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			})
			for deadline := time.Now().Add(time.Minute); readFileOrEmpty(ready) == ""; time.Sleep(50 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("the agent did not start within a minute; stderr %q", stderr.String())
				}
			}
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			err := cmd.Wait()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 143 {
				t.Fatalf("legion harness tap after %v: %v, want exit status 143 (stderr %q)", sig, err, stderr.String())
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
			var last struct {
				Dir  string `json:"dir"`
				Exit *int   `json:"exit"`
			}
			if err := json.Unmarshal(lines[len(lines)-1], &last); err != nil || last.Dir != "exit" || last.Exit == nil || *last.Exit != 143 {
				t.Fatalf("the log's last record is %s (%v), want the agent's exit 143", lines[len(lines)-1], err)
			}
		})
	}
}

func readFileOrEmpty(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}

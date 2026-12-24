//go:build linux

package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestFallbackNeverSignalsAnUnidentifiedProcessGroup(t *testing.T) {
	ctx := testwait.Context(t)
	unrelated := exec.CommandContext(ctx, "/bin/sleep", "30")
	unrelated.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := unrelated.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = unrelated.Process.Kill()
		_ = unrelated.Wait()
	}()
	pid := unrelated.Process.Pid
	birth, live := toolwrap.StartTime(pid)
	if !live {
		t.Fatal("the unrelated group leader was not alive before the control")
	}
	e := &Executor{}
	// Simulate an unaccounted-for leader and a recorded group number that
	// now belongs to a different, live process group.
	if err := e.stopRecordedGroup(&toolwrap.Record{Call: "lost", PID: 0, PGID: pid}); err == nil {
		t.Fatal("cleanup was confirmed without identifying the original leader")
	}
	if !toolwrap.Alive(pid, birth) {
		t.Fatal("cleanup signalled an unrelated process group")
	}
}

func TestToolNamespaceKeepsDetachedWorkUntilStop(t *testing.T) {
	ctx := testwait.Context(t)
	if err := toolwrap.CheckNamespace(ctx, toolwrapBin); err != nil {
		if os.Getenv("LEGION_REQUIRE_TOOL_NAMESPACE") != "" {
			t.Fatal(err)
		}
		t.Skipf("private tool namespace unavailable: %v", err)
	}
	// The trapping case's grace is long enough that a stop waiting it out fails the bound below.
	const grace = 10 * time.Second
	for _, mode := range []string{"normal", "cancel", "timeout", "trap"} {
		t.Run(mode, func(t *testing.T) {
			work := t.TempDir()
			script := `setsid /bin/sh -c 'echo $$ > detached; exec sleep 30' &
				while [ ! -s detached ]; do sleep 0.01; done
				pid=$(cat detached)
				while [ "$(cat /proc/$pid/comm 2>/dev/null)" != sleep ]; do sleep 0.01; done
				case "$MODE" in
				normal) exit 0;;
				trap) trap 'echo stopped > stopped; exit 7' TERM; : > trapped; sleep 30 & wait; exit 1;;
				*) exec sleep 30;;
				esac`
			spec := toolwrap.Spec{Session: uuid.New(), Call: "detached", Epoch: 1,
				Record: filepath.Join(work, "record"), Output: filepath.Join(work, "output"), Dir: work,
				Argv: []string{"/bin/sh", "-c", script}, Env: []string{"PATH=/usr/bin:/bin", "MODE=" + mode},
			}
			if mode == "timeout" {
				spec.Deadline = 1000
			}
			if mode == "trap" {
				spec.Grace = grace.Milliseconds()
			}
			cmd := exec.CommandContext(ctx, toolwrapBin, toolwrap.ModeNamespace)
			cmd.SysProcAttr = toolwrap.NamespaceAttrs()
			cmd.Env = []string{}
			var diagnostics bytes.Buffer
			cmd.Stderr = &diagnostics
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
			spec.NamespacePID = cmd.Process.Pid
			spec.NamespaceStart, _ = toolwrap.StartTime(cmd.Process.Pid)
			if err := json.NewEncoder(in).Encode(spec); err != nil {
				t.Fatal(err)
			}
			if _, err := in.Write([]byte(toolwrap.GoLine)); err != nil {
				t.Fatal(err)
			}
			_ = in.Close()
			testwait.Eventually(t, "detached child to announce its existence", func() bool {
				data, _ := os.ReadFile(filepath.Join(work, "detached"))
				return strings.TrimSpace(string(data)) != ""
			})
			if mode == "normal" {
				testwait.Eventually(t, "normal result reporting the retained process", func() bool {
					r, _ := toolwrap.ReadRecord(spec.Record)
					return r != nil && r.State == toolwrap.StateExited && len(r.Background) == 1 && r.Background[0].Command == "sleep"
				})
			}
			if mode == "trap" {
				testwait.Eventually(t, "tool to trap SIGTERM", func() bool {
					_, err := os.Stat(filepath.Join(work, "trapped"))
					return err == nil
				})
			}
			var signalled time.Time
			if mode != "timeout" {
				if !toolwrap.Alive(spec.NamespacePID, spec.NamespaceStart) {
					t.Fatal("namespace init was not alive before the stop")
				}
				signalled = time.Now()
				if err := toolwrap.SignalKnown(spec.NamespacePID, spec.NamespaceStart, syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("tool namespace init: %v; %s", err, &diagnostics)
			}
			stopTook := time.Since(signalled)
			if toolwrap.Alive(spec.NamespacePID, spec.NamespaceStart) {
				t.Fatal("the namespace init remained alive after its stop")
			}
			r, err := toolwrap.ReadRecord(spec.Record)
			if err != nil || r == nil || r.State != toolwrap.StateExited {
				t.Fatalf("record after stop: %+v, %v", r, err)
			}
			if (mode == "timeout" && r.Ended != toolwrap.EndedTimeout) || ((mode == "cancel" || mode == "trap") && r.Ended != toolwrap.EndedCancelled) {
				t.Fatalf("record after %s: %+v", mode, r)
			}
			if mode == "trap" {
				// SIGTERM reached the tool, which kept its own exit code, and the detached
				// sleep in another session, so the namespace emptied before the grace ran out.
				stopped, err := os.ReadFile(filepath.Join(work, "stopped"))
				code := -1
				if r.ExitCode != nil {
					code = *r.ExitCode
				}
				if err != nil || string(stopped) != "stopped\n" || code != 7 || r.Signal != "" {
					t.Fatalf("trapping tool after cancel: file %q, %v; exit code %d, signal %q", stopped, err, code, r.Signal)
				}
				if stopTook >= grace {
					t.Fatalf("stop took %v, not less than the %v grace", stopTook, grace)
				}
			}
		})
	}
}

func BenchmarkToolwrapStepWithMask(b *testing.B) {
	for _, tc := range []struct {
		name            string
		mask, namespace bool
	}{
		{name: "plain"},
		{name: "masked", mask: true},
		{name: "contained_masked", mask: true, namespace: true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			if tc.namespace {
				ctx, cancel := context.WithTimeout(b.Context(), 10*time.Second)
				err := toolwrap.CheckNamespace(ctx, toolwrapBin)
				cancel()
				if err != nil {
					if os.Getenv("LEGION_REQUIRE_TOOL_NAMESPACE") == "1" {
						b.Fatal(err)
					}
					b.Skipf("cannot time private namespaces: %v", err)
				}
			}
			work := b.TempDir()
			spec := toolwrap.Spec{Call: "bench", Record: filepath.Join(work, "record"), Output: filepath.Join(work, "output"), Dir: work,
				Argv: []string{"/bin/sh", "-c", `printf 'small step: %s\n' "$CRED"`}, Env: []string{"CRED=sample-value"}}
			if tc.mask {
				spec.SecretEnv = []string{"CRED"}
			}
			run := func() error {
				ctx, cancel := context.WithTimeout(b.Context(), 10*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, toolwrapBin)
				cmd.Env = []string{}
				if tc.namespace {
					cmd.Args = append(cmd.Args, toolwrap.ModeNamespace)
					cmd.SysProcAttr = toolwrap.NamespaceAttrs()
				}
				in, err := cmd.StdinPipe()
				if err != nil {
					return err
				}
				if err := cmd.Start(); err != nil {
					_ = in.Close()
					return err
				}
				if tc.namespace {
					spec.NamespacePID = cmd.Process.Pid
					spec.NamespaceStart, _ = toolwrap.StartTime(cmd.Process.Pid)
				}
				err = json.NewEncoder(in).Encode(spec)
				if err == nil {
					_, err = in.Write([]byte(toolwrap.GoLine))
				}
				return errors.Join(err, in.Close(), cmd.Wait())
			}
			if err := run(); err != nil {
				b.Fatal(err)
			}
			out, err := os.ReadFile(spec.Output)
			want := "small step: sample-value\n"
			if tc.mask {
				want = "small step: [redacted:CRED]\n"
			}
			if err != nil || string(out) != want {
				b.Fatalf("benchmark witness: output %q, error %v; want %q", out, err, want)
			}
			for b.Loop() {
				if err := run(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

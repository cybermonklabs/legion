package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// restartStandin runs the operator binary with a sibling that records its argv and, when
// named, first takes the old daemon's state lock without waiting.
func restartStandin(t *testing.T, ctx context.Context, team, lock string) (*exec.Cmd, string) {
	t.Helper()
	env := os.Environ()
	var binary string
	if os.Getenv("TEST_SRCDIR") != "" || os.Getenv("LEGION_TEST_FIXTURE_CLI") != "" {
		binary = legionForForwardTest(t)
	} else {
		// Plain go test has no prebuilt fixture. Run this test binary as legion, but
		// give it its own directory so it looks for the stand-in beside itself.
		executable := legionCopy(t)
		binary = filepath.Join(t.TempDir(), "legion")
		if err := os.Link(executable, binary); err != nil {
			if err := copyFixtureExecutable(executable, binary); err != nil {
				t.Fatal(err)
			}
		}
		env = append(env, testMainEnv+"=1")
	}
	dir := filepath.Dir(binary)
	source := filepath.Join(dir, "standin.go")
	const program = `package main
import ("encoding/json"; "fmt"; "os"; "syscall")
func main() {
 if path := os.Getenv("RESTART_LOCK"); path != "" {
  f, err := os.OpenFile(path, os.O_RDWR, 0); if err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(2) }
  defer f.Close(); if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(2) }
 }
 data, err := json.Marshal(os.Args[1:]); if err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(2) }
 if err := os.WriteFile(os.Getenv("RESTART_ARGS"), data, 0600); err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(2) }
}
`
	if err := os.WriteFile(source, []byte(program), 0600); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "legiond"), source)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build restart stand-in: %v\n%s", err, out)
	}
	marker := filepath.Join(dir, "restart-args.json")
	cmd := exec.CommandContext(ctx, binary, "restart", team)
	cmd.Env = append(env, "RESTART_LOCK="+lock, "RESTART_ARGS="+marker)
	return cmd, marker
}

func assertRestartRefused(t *testing.T, team, reason string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	cmd, marker := restartStandin(t, ctx, team, "")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), reason) {
		t.Fatalf("restart = %v, %q", err, out)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restart ran legiond: %v", err)
	}
}

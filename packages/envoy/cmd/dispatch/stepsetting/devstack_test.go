package stepsetting

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

const devStack = "packages/envoy/scripts/dev-stack.sh"

type devStackRun struct {
	stderr string
	served <-chan string
	exited <-chan struct{}
	err    error
}

// startDevStack runs the dev-stack.sh at script with the prebuilt binaries, as dev-stack.sh
// --binaries runs them, on the postgres service's server, and stops it, which drops the databases
// it made, when the test ends.
func startDevStack(t *testing.T, script string) *devStackRun {
	t.Helper()
	binaries := runfile(t, "STEPSETTING_DEV_STACK_BIN")
	tool(t, "LEGION_TEST_PG_DSN")
	run := &devStackRun{stderr: filepath.Join(t.TempDir(), "dev-stack.log")}
	stderr, err := os.Create(run.stderr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stderr.Close() })
	command := exec.Command("bash", script, "--binaries", binaries)
	command.Env = childEnv("TMPDIR=" + testtmp.Dir(t, "dev-stack.XXXXXX/box-two/helper.sock"))
	command.Stderr = stderr
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatalf("start %s: %v", script, err)
	}
	served, exited := make(chan string, 1), make(chan struct{})
	run.served, run.exited = served, exited
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if url, ok := strings.CutPrefix(strings.TrimSpace(scanner.Text()), "export DISPATCH_URL="); ok {
				served <- url
			}
		}
		run.err = command.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = command.Process.Signal(syscall.SIGTERM)
		if _, ok := testwait.Within(run.exited, 40*time.Second); !ok {
			_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
			<-exited
		}
	})
	return run
}

// dispatchURL is the Dispatch URL of the exports dev-stack.sh prints once its Dispatch serves, or
// the error of its exit before then.
func (r *devStackRun) dispatchURL(t *testing.T) (string, error) {
	t.Helper()
	select {
	case url := <-r.served:
		return url, nil
	case <-r.exited:
		if r.err == nil {
			return "", errors.New("dev-stack.sh exited 0")
		}
		return "", r.err
	case <-testwait.Context(t).Done():
		t.Fatalf("dev-stack.sh printed no exports and did not exit before the test's give-up; its stderr:\n%s", r.log(t))
		return "", nil
	}
}

func (r *devStackRun) log(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile(r.stderr)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestDispatchFromDevStackAnswersTheStepOff(t *testing.T) {
	run := startDevStack(t, filepath.Join(checkout(t), devStack))
	url, err := run.dispatchURL(t)
	if err != nil {
		t.Fatalf("dev-stack.sh exited before its Dispatch served (%v); the end of its stderr:\n%s", err, lastLines(run.log(t), 80))
	}
	requireStepOff(t, url)
}

func TestDispatchFromACopyOfDevStackWithoutTheStepLineIsRefused(t *testing.T) {
	root, tree := checkout(t), t.TempDir()
	script := copyWithoutStepLines(t, root, devStack, tree)
	for _, rel := range []string{"packages/envoy/scripts/lib", "scripts/e2e/lib"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(tree, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, rel), filepath.Join(tree, rel)); err != nil {
			t.Fatal(err)
		}
	}
	run := startDevStack(t, script)
	if url, err := run.dispatchURL(t); err == nil {
		t.Fatalf("Dispatch from a copy of %s without its %s line served at %s", devStack, step, url)
	}
	const refusal = step + " is unset"
	if log := run.log(t); !strings.Contains(log, refusal) {
		t.Fatalf("dev-stack.sh from a copy without the %s line exited, and its stderr names no %q; its end:\n%s", step, refusal, lastLines(log, 80))
	}
	t.Logf("Dispatch refused to start, naming the setting: %q", refusal)
}

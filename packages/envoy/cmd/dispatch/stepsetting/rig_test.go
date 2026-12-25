package stepsetting

import (
	"bufio"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The binary is the -tags testhooks build that single-node-acceptance.sh builds and starts.
func TestDispatchFromTheAcceptanceRigAnswersTheStepOff(t *testing.T) {
	root := checkout(t)
	binary := filepath.Join(runfile(t, "STEPSETTING_BINARIES"), "dispatch-testhooks")
	server, err := url.Parse(tool(t, "LEGION_TEST_PG_DSN"))
	if err != nil {
		t.Fatalf("LEGION_TEST_PG_DSN is no URL: %v", err)
	}
	server.Path, server.RawQuery = "", ""
	work := t.TempDir()
	driver, err := filepath.Abs(filepath.Join("testdata", "acceptance-rig.sh"))
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command("bash", driver, root, binary, work, server.String())
	command.Env = childEnv()
	command.Stderr = os.Stderr
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatalf("start the acceptance rig: %v", err)
	}
	served, exited := make(chan string, 1), make(chan struct{})
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if base, ok := strings.CutPrefix(scanner.Text(), "dispatch_base="); ok {
				served <- base
			}
		}
		_ = command.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		stdin.Close()
		if _, ok := testwait.Within((<-chan struct{})(exited), 30*time.Second); !ok {
			_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
			<-exited
		}
	})
	select {
	case base := <-served:
		requireStepOff(t, base)
	case <-exited:
		log, _ := os.ReadFile(filepath.Join(work, "evidence", "logs", "dispatch.log"))
		t.Fatalf("the acceptance rig exited before its Dispatch served; the end of the server's log:\n%s", lastLines(string(log), 80))
	case <-testwait.Context(t).Done():
		t.Fatal("the acceptance rig's Dispatch did not serve before the test's give-up")
	}
}

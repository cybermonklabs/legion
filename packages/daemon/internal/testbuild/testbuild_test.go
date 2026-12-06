package testbuild

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// childPlanEnv gives this package's re-executed child a startup plan, so the child test checks
// that Main ignores a real plan rather than merely finding none for internal/testbuild.
const childPlanEnv = "LEGION_TEST_BUILD_CHILD_PLAN"

// blockedServerEnv gives a child started as a top-level run (no parentProcessEnv) a plan that
// prepares the Dispatch template and builds nothing, for
// TestTheDispatchTemplatesPreparationHoldsNoTestBackForAServerThatNeverAnswers.
const blockedServerEnv = "LEGION_TEST_BUILD_BLOCKED_SERVER"

func TestMain(m *testing.M) {
	switch {
	case os.Getenv(childPlanEnv) != "":
		startPlans[testBinary()] = startPlan{
			commands: []string{"./cmd/dispatch", "./cmd/listener"}, dispatchTemplate: true,
		}
	case os.Getenv(blockedServerEnv) != "":
		startPlans[testBinary()] = startPlan{dispatchTemplate: true}
	}
	os.Exit(Main(m.Run))
}

// A re-executed child inherits Main's process marker. Even when its package has a start plan,
// Main must start no builds or template warm-up and leave the private temporary directory empty.
func TestMainStartsNothingInAReexecutedChild(t *testing.T) {
	t.Parallel()
	if os.Getenv(childPlanEnv) != "" {
		shared.mu.Lock()
		prebuilds, builds := shared.prebuilds, len(shared.builds)
		shared.mu.Unlock()
		if prebuilds != nil || builds != 0 || dispatchPrepared != nil {
			t.Fatalf("a re-executed child started background work: %d builds, prebuild context %t, template warm-up %t",
				builds, prebuilds != nil, dispatchPrepared != nil)
		}
		return
	}
	if os.Getenv(parentProcessEnv) == "" {
		t.Fatal("Main did not mark this process before its tests ran")
	}
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(testwait.Context(t), self, "-test.run=^TestMainStartsNothingInAReexecutedChild$", "-test.count=1")
	child.Env = append(os.Environ(), childPlanEnv+"=1", "TMPDIR="+dir, "GOTMPDIR="+dir)
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("the re-executed child failed: %v\n%s", err, output)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("the re-executed child left %d file(s) in its private temporary directory: %v", len(files), files)
	}
}

// The Dispatch template's preparation at the start of a run holds no test back. The child is a
// top-level run whose plan prepares the template, and its LEGION_TEST_PG_DSN names a server that
// takes the connection and never answers, so the preparation's first statement waits on that
// connection. The child's test runs all the same: once the parent has seen the server take the
// connection, the child finds the preparation still under way. Its run then ends and exits, which
// it can only do once Main has ended the preparation still blocked on the server and waited for it.
func TestTheDispatchTemplatesPreparationHoldsNoTestBackForAServerThatNeverAnswers(t *testing.T) {
	t.Parallel()
	const name = "TestTheDispatchTemplatesPreparationHoldsNoTestBackForAServerThatNeverAnswers"
	if os.Getenv(blockedServerEnv) != "" {
		if dispatchPrepared == nil {
			t.Fatal("Main started no preparation of the Dispatch template")
		}
		word, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil || word != "held\n" {
			t.Fatalf("read the parent's word that the server holds the connection: %q, %v", word, err)
		}
		select {
		case <-dispatchPrepared:
			t.Fatal("the Dispatch template's preparation returned while the server held its connection unanswered")
		default:
		}
		return
	}
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := server.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(testwait.Context(t), self, "-test.run=^"+name+"$", "-test.count=1", "-test.v")
	// The child is a run of its own, not a child of this one: it carries no parentProcessEnv.
	child.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, parentProcessEnv+"=") }),
		blockedServerEnv+"=1", "LEGION_TEST_PG_DSN=postgres://legion@"+server.Addr().String()+"/legion?sslmode=disable")
	var output bytes.Buffer
	child.Stdout, child.Stderr = &output, &output
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	conn := testwait.Receive(t, "the child's preparation to connect to the server that never answers", accepted)
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := io.WriteString(stdin, "held\n"); err != nil {
		t.Fatalf("tell the child the server holds its connection: %v", err)
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("the child's run failed, or did not end before the test's deadline: %v\n%s", err, output.String())
	}
	if !strings.Contains(output.String(), "--- PASS: "+name) {
		t.Fatalf("the child's run passed no test %s:\n%s", name, output.String())
	}
}

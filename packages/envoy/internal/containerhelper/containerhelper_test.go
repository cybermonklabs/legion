package containerhelper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/rpc"
	"net/rpc/jsonrpc"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// roleEnv makes this test binary, started by one of its tests, play a part instead of running its
// tests: "helper" runs run with fakeStart over its standard input and output, writing dir/closed
// once its removal begins, and "parent" starts a helper as a test binary does and calls
// Helper.Start on it, until it is killed. dirEnv names the directory their markers are in.
const (
	roleEnv = "CONTAINERHELPER_TEST_ROLE"
	dirEnv  = "CONTAINERHELPER_TEST_DIR"
)

// FakeArgs and FakeReply are a start's arguments and reply in these tests: net/rpc serves a method
// whose argument types are exported.
type FakeArgs struct{ Log string }

func (a FakeArgs) LogPath() string { return a.Log }
func (FakeArgs) What() string      { return "fake" }

type FakeReply struct{ ID, URL string }

func (r FakeReply) StartID() string { return r.ID }

func TestMain(m *testing.M) {
	switch os.Getenv(roleEnv) {
	case "helper":
		dir := os.Getenv(dirEnv)
		os.Exit(run("fake", fakeStart(dir), func() { _ = os.WriteFile(filepath.Join(dir, "closed"), nil, 0o644) }))
	case "parent":
		os.Exit(runParent(os.Getenv(dirEnv)))
	}
	os.Exit(testwait.Run(m))
}

// fakeStart is a Starter with no Docker: what a start runs is the file dir/container, which it
// writes first, as Docker creates a container before the server in it is ready. It then writes
// dir/starting and waits, ignoring ctx as a start already under way at Docker would, for at most a
// minute until the test writes dir/proceed. Its removal removes dir/container.
func fakeStart(dir string) Starter[FakeArgs, FakeReply] {
	return func(_ context.Context, _ FakeArgs, _ *os.File) (FakeReply, func() error, error) {
		ctr := filepath.Join(dir, "container")
		if err := os.WriteFile(ctr, nil, 0o644); err != nil {
			return FakeReply{}, nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "starting"), nil, 0o644); err != nil {
			return FakeReply{}, nil, errors.Join(err, os.Remove(ctr))
		}
		proceed := filepath.Join(dir, "proceed")
		proceeded := func() bool { _, err := os.Stat(proceed); return err == nil }
		deadline := time.Now().Add(time.Minute)
		waitErr := testwait.InHelper("fakeStart", "the test to write "+proceed, func() bool { return proceeded() || time.Now().After(deadline) })
		if waitErr != nil || !proceeded() {
			return FakeReply{}, nil, errors.Join(errors.New("the test wrote no proceed"), waitErr, os.Remove(ctr))
		}
		return FakeReply{ID: "fake", URL: "nats://127.0.0.1:2"}, func() error { return os.Remove(ctr) }, nil
	}
}

// pipes is a child's standard output and input as the one connection a net/rpc client uses.
type pipes struct {
	io.Reader
	io.WriteCloser
}

// startHelper starts this binary as a helper in dir, as a test binary starts an image helper
// command, and answers it and an RPC client of it.
func startHelper(dir string) (*exec.Cmd, *rpc.Client, error) {
	helper := exec.Command(os.Args[0])
	helper.Env = append(os.Environ(), roleEnv+"=helper", dirEnv+"="+dir)
	helper.Stderr = os.Stderr
	stdin, err := helper.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	stdout, err := helper.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := helper.Start(); err != nil {
		return nil, nil, err
	}
	return helper, jsonrpc.NewClient(pipes{stdout, stdin}), nil
}

// callStart calls Helper.Start on client, answering its reply.
func callStart(client *rpc.Client) (FakeReply, error) {
	var reply FakeReply
	err := client.Call("Helper.Start", FakeArgs{}, &reply)
	return reply, err
}

// runParent is a test binary that starts a helper, records its process id in dir/helper.pid, and
// calls Helper.Start; the test kills it while the start waits.
func runParent(dir string) int {
	helper, client, err := startHelper(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "parent: start the helper: %v\n", err)
		return 2
	}
	if err := os.WriteFile(filepath.Join(dir, "helper.pid"), []byte(strconv.Itoa(helper.Process.Pid)), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "parent: %v\n", err)
		return 2
	}
	_, err = callStart(client)
	fmt.Fprintf(os.Stderr, "parent: Start answered %v before the test killed this process\n", err)
	return 2
}

// waitFor waits for path to exist (testwait.Eventually, a minute), failing t naming why when it does
// not.
func waitFor(t *testing.T, path, why string) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%s: %s to appear", why, path), func() bool {
		_, err := os.Stat(path)
		return err == nil
	})
}

// waitGone waits for path to be gone (testwait.Eventually, a minute), failing t with message when it
// stays.
func waitGone(t *testing.T, path, message string) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%s to be gone (%s)", path, message), func() bool {
		_, err := os.Stat(path)
		return errors.Is(err, os.ErrNotExist)
	})
}

// A start answers its reply, a Stop removes what it ran, and what a later start ran is removed
// when the test binary closes the helper's input, after which the helper exits 0. Its control is
// the file the fake start writes: present after each start, gone after each removal.
func TestAStartAStopAndTheInputsEnd(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "proceed"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	helper, client, err := startHelper(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = helper.Process.Kill() })
	ctr := filepath.Join(dir, "container")

	reply, err := callStart(client)
	if err != nil || reply.ID != "fake" || reply.URL != "nats://127.0.0.1:2" {
		t.Fatalf("Start answered %+v, %v; want the fake start's reply", reply, err)
	}
	if _, err := os.Stat(ctr); err != nil {
		t.Fatalf("after Start, what it ran is missing: %v", err)
	}
	var removed bool
	if err := client.Call("Helper.Stop", reply.ID, &removed); err != nil || !removed {
		t.Fatalf("Stop answered removed=%v, %v", removed, err)
	}
	if _, err := os.Stat(ctr); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("after Stop, what the start ran is still there (%v)", err)
	}
	if err := client.Call("Helper.Stop", reply.ID, &removed); err == nil || !strings.Contains(err.Error(), "fake") {
		t.Fatalf("a second Stop of %s answered %v; want an error naming it", reply.ID, err)
	}

	if _, err := callStart(client); err != nil {
		t.Fatalf("a second Start: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	waitGone(t, ctr, "the helper left what a start ran behind after its input ended")
	if err := helper.Wait(); err != nil {
		t.Fatalf("the helper exited with %v after its input ended and it removed what it ran", err)
	}
}

// A test binary killed while a Start runs leaves no container: when the start ends, the helper's
// reply goes to a pipe nobody reads, and the helper must still remove the container before it
// exits. Without SIGPIPE ignored (run), that write kills the helper first and the container stays.
func TestATestBinaryKilledDuringAStartLeavesNoContainer(t *testing.T) {
	dir := t.TempDir()
	parent := exec.Command(os.Args[0])
	parent.Env = append(os.Environ(), roleEnv+"=parent", dirEnv+"="+dir)
	parent.Stderr = os.Stderr
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if pid, err := os.ReadFile(filepath.Join(dir, "helper.pid")); err == nil {
			if n, err := strconv.Atoi(string(pid)); err == nil {
				_ = syscall.Kill(n, syscall.SIGKILL)
			}
		}
	})
	waitFor(t, filepath.Join(dir, "starting"), "the parent's Start never reached the helper's starter")
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = parent.Wait()
	if err := os.WriteFile(filepath.Join(dir, "proceed"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	waitGone(t, filepath.Join(dir, "container"), "the helper left its container behind after its test binary died during the start")
}

// A helper signalled while a Start runs waits for that start and removes its container, though
// the start ends after the removal began: without that wait the helper exits first, and the
// container the start made stays with no one to remove it.
func TestASignalledHelperRemovesTheContainerOfAStartStillRunning(t *testing.T) {
	dir := t.TempDir()
	helper, client, err := startHelper(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = helper.Process.Kill() })
	go func() { _, _ = callStart(client) }()
	waitFor(t, filepath.Join(dir, "starting"), "the Start never reached the helper's starter")
	if err := helper.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	// The start ends only after the helper's removal began (dir/closed): without the wait for it,
	// the helper has already exited by then and left the container.
	waitFor(t, filepath.Join(dir, "closed"), "the signalled helper never began its removal")
	if err := os.WriteFile(filepath.Join(dir, "proceed"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	waitGone(t, filepath.Join(dir, "container"), "the signalled helper left the container of a start that ended after its removal began")
	if err := helper.Wait(); err != nil {
		t.Fatalf("the signalled helper exited with %v after removing the start's container", err)
	}
}

// flakyTermination is a removal that fails its first fails calls and then succeeds, counting each
// call.
type flakyTermination struct {
	fails, calls int
}

func (f *flakyTermination) terminate() error {
	f.calls++
	if f.calls <= f.fails {
		return errors.New("the Docker daemon refused the removal")
	}
	return nil
}

// helperWith is a Helper holding one run, id, whose removal is term, and that run's open log.
func helperWith(t *testing.T, id string, term *flakyTermination) (*Helper[FakeArgs, FakeReply], *os.File) {
	t.Helper()
	log, err := os.Create(filepath.Join(t.TempDir(), "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	return &Helper[FakeArgs, FakeReply]{running: map[string]*running{id: {terminate: term.terminate, log: log}}}, log
}

// A run whose removal fails at Stop stays this process's, so removeAll removes it when the
// process ends: with no reaper container, nothing else would. Its log stays open until then.
func TestAContainerWhoseRemovalFailsIsRemovedAtTheEnd(t *testing.T) {
	term := &flakyTermination{fails: 1}
	h, log := helperWith(t, "c1", term)

	var removed bool
	err := h.Stop("c1", &removed)
	if err == nil || removed || !strings.Contains(err.Error(), "c1") {
		t.Fatalf("Stop after a failed removal answered removed=%v, %v; want an error naming c1", removed, err)
	}
	if _, ok := h.running["c1"]; !ok {
		t.Fatal("Stop forgot c1 though its removal failed, so removeAll cannot see it")
	}
	if _, err := log.Stat(); err != nil {
		t.Fatalf("Stop closed c1's log though its removal failed: %v", err)
	}

	if err := h.removeAll(); err != nil {
		t.Fatalf("removeAll: %v", err)
	}
	if term.calls != 2 {
		t.Fatalf("c1 was removed %d times, want 2: the failed Stop, then removeAll", term.calls)
	}
	if len(h.running) != 0 {
		t.Fatalf("removeAll left %v registered after removing it", h.running)
	}
	if _, err := log.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("c1's log is still open after its removal (write answered %v)", err)
	}
}

// A run whose removal fails at removeAll too stays registered, and removeAll answers the error
// naming it; one removed at Stop is not removed again. A run with no log is removed as one with a
// log is.
func TestRemoveAllKeepsAndNamesAContainerItCouldNotRemove(t *testing.T) {
	term := &flakyTermination{fails: 2}
	h, _ := helperWith(t, "c1", term)
	var removed bool
	_ = h.Stop("c1", &removed)
	err := h.removeAll()
	if err == nil || !strings.Contains(err.Error(), "c1") {
		t.Fatalf("removeAll after two failed removals answered %v; want an error naming c1", err)
	}
	if _, ok := h.running["c1"]; !ok {
		t.Fatal("removeAll forgot c1 though its removal failed")
	}

	done := &flakyTermination{}
	h2 := &Helper[FakeArgs, FakeReply]{running: map[string]*running{"c2": {terminate: done.terminate}}}
	if err := h2.Stop("c2", &removed); err != nil || !removed {
		t.Fatalf("Stop of a run with no log answered removed=%v, %v", removed, err)
	}
	if err := h2.removeAll(); err != nil || done.calls != 1 {
		t.Fatalf("removeAll after a removed run answered %v with %d removals, want nil and 1", err, done.calls)
	}
}

// A start that ends after removeAll began puts its run where removeAll's drain removes it, so a
// removal that fails there is removeAll's error, and the helper exits non-zero, instead of a
// failure only the gone test binary would have read while the helper exits 0.
func TestALateStartWhoseRemovalFailsFailsTheEnd(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	term := &flakyTermination{fails: 1}
	log := filepath.Join(t.TempDir(), "server.log")
	h := &Helper[FakeArgs, FakeReply]{ctx: context.Background(), running: map[string]*running{}, start: func(context.Context, FakeArgs, *os.File) (FakeReply, func() error, error) {
		close(entered)
		<-release
		return FakeReply{ID: "late"}, term.terminate, nil
	}}
	started := make(chan error, 1)
	go func() { started <- h.Start(FakeArgs{Log: log}, &FakeReply{}) }()
	testwait.Receive(t, "the late start to enter its starter", entered)
	ended := make(chan error, 1)
	go func() { ended <- h.removeAll() }()
	testwait.Eventually(t, "removeAll to close the helper", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.closed
	})
	close(release)
	if err := testwait.Receive(t, "the late Start to answer", started); err == nil || !strings.Contains(err.Error(), "late") {
		t.Fatalf("the late Start answered %v; want an error naming what it ran", err)
	}
	err := testwait.Receive(t, "removeAll to answer", ended)
	if err == nil || !strings.Contains(err.Error(), "late") {
		t.Fatalf("removeAll answered %v after the late start's removal failed; want an error naming what it ran", err)
	}
	if term.calls != 1 {
		t.Fatalf("the late start's run was removed %d times, want once, by removeAll", term.calls)
	}
	if _, ok := h.running["late"]; !ok {
		t.Fatal("removeAll forgot the late start's run though its removal failed")
	}
}

package paneuser_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// switchTo is a Switch whose helper is the shell script body: `legion worker-shim host <op>` is
// that script, run as this process's own user, which is what a switch with no sudo runs, and the
// end of a helper that does not stop is the real one (paneusertest.StandIn).
func switchTo(t *testing.T, body string) paneuser.Switch {
	t.Helper()
	return paneusertest.StandIn(t, paneuser.Account{Name: "pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}, body).Switch
}

// hosted runs the self-test op through host and answers how it ended. Its wait is under
// testwait.DefaultSpan (testwait.Receive): a Host that holds its caller fails the row at the end
// of that span, or as the test binary's deadline nears where that is sooner, and one a loaded
// machine makes slow still passes.
func hosted(t *testing.T, ctx context.Context, host paneuser.Switch, answer func(line []byte) error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- host.Host(ctx, paneuser.OpSelfTest, nil, answer) }()
	return testwait.Receive(t, "the self-test op's answer", done)
}

// runsOn is a helper that runs past any context's end, until the test that started it ends: it
// opens life (lifeOf), runs then, and reads life until end-of-file. A pid a test waits for is
// written in then, once life is open: an open of a FIFO for reading waits for a writer, and none
// comes once the test binary has died, so a helper that opened it only after that would wait for
// ever.
func runsOn(life, then string) string {
	return "exec 3<" + shellprefix.Literal(life) + "\n" + then + "read -r _ <&3\n"
}

// holdsItsOutput is a helper that reads its request, as the real one always does first, answers
// and exits at once, and leaves a process of the pane user's holding its output until the test
// that started it ends. The helper opens life before it starts that process, which reads it, and
// writes that process's pid to holderFile after (runsOn).
func holdsItsOutput(life, holderFile string) string {
	return "read -r _\necho '{\"kind\":\"done\"}'\nexec 3<" + shellprefix.Literal(life) + "\nread -r _ <&3 &\necho $! >" + shellprefix.Literal(holderFile) + "\n"
}

// Host stops at its context and bounds what it reads: the helper runs as the pane user, so how
// long it takes, how long anything it started holds its output open, and how long a line of that
// output is are all the pane user's to choose, and none of them may hold the daemon or grow its
// memory.
func TestHostStopsAtItsContext(t *testing.T) {
	// Not parallel: it gives the self-test op a bound that ends after the test binary's deadline
	// (paneusertest.Bound), so a Host that holds its caller until that bound fails a row when
	// testwait gives up, rather than answering at the bound as a Host that let go would.
	span := 24 * time.Hour
	if deadline, ok := t.Deadline(); ok {
		span = time.Until(deadline) + time.Hour
	}
	paneusertest.Bound(t, paneuser.OpSelfTest, span)

	t.Run("a helper that runs on past the context's end", func(t *testing.T) {
		t.Parallel()
		callerEnded := errors.New("the caller's context ended")
		host := switchTo(t, runsOn(lifeOf(t), ""))
		ctx, stop := context.WithTimeoutCause(context.Background(), 200*time.Millisecond, callerEnded)
		defer stop()
		if err := hosted(t, ctx, host, func([]byte) error { return nil }); !errors.Is(err, callerEnded) {
			t.Errorf("the op answered %v, want the end of the caller's context: %v", err, callerEnded)
		}
	})

	t.Run("a helper whose output something it started holds open", func(t *testing.T) {
		t.Parallel()
		// The helper answers and exits, and the process it left holds its output: the daemon may
		// signal none of them. A helper that exited before it read its request would fail the
		// daemon's write of it, which is no case this row reads.
		holderFile := filepath.Join(t.TempDir(), "holder")
		t.Cleanup(func() {
			if pid, ok := paneusertest.PIDIn(holderFile); ok {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		})
		host := switchTo(t, holdsItsOutput(lifeOf(t), holderFile))
		var lines []string
		err := hosted(t, context.Background(), host, func(line []byte) error {
			lines = append(lines, string(line))
			return nil
		})
		pid, ok := paneusertest.PIDIn(holderFile)
		if !ok {
			t.Fatalf("the holder wrote no pid; the op answered %v", err)
		}
		if err != nil {
			t.Errorf("the op answered %v, want the helper's own answer and no error", err)
		}
		if len(lines) != 1 {
			t.Errorf("the op read the lines %q, want the one the helper wrote", lines)
		}
		if state, running := paneusertest.Running(pid); !running {
			t.Errorf("the process holding the helper's output was gone (state %q) when the op answered: the op waited for it", state)
		}
	})

	t.Run("a line the helper wrote as it stopped, read once the stop's span has passed", func(t *testing.T) {
		t.Parallel()
		// Host reads nothing while its answer function runs, so an answer function that returns
		// only once the stop's span has passed stands for a daemon stalled as a whole for that
		// span: the line the helper wrote as it stopped waits in the pipe, and the read finds its
		// deadline passed. Host sets that deadline before it closes the helper's input, so it has
		// passed once the row has seen the helper answer its stop and waited the span. The helper
		// then waits on life until the row has its line, so no exit of the helper's sets a later
		// deadline before that read.
		life := lifeOf(t)
		stopped := filepath.Join(t.TempDir(), "stopped")
		host := switchTo(t, runsOn(life, "read -r _\n"+
			"echo '{\"kind\":\"answer\"}'\n"+
			"read -r _\n"+
			"echo '{\"kind\":\"stopped\"}'\n"+
			": >"+shellprefix.Literal(stopped)+"\n"))
		span := procgroup.StopGraceNow() + procgroup.WaitDelayNow()
		giveUp := time.Now().Add(testwait.Remaining(t))
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		var lines []string
		err := hosted(t, ctx, host, func(line []byte) error {
			lines = append(lines, string(line))
			switch len(lines) {
			case 1:
				stop()
				if !testwait.Holds(time.Until(giveUp), testwait.Poll, func() bool {
					_, err := os.Stat(stopped)
					return err == nil
				}) {
					return errors.New("the helper never answered its stop")
				}
				time.Sleep(span)
			case 2:
				return release(life)
			}
			return nil
		})
		if want := []string{`{"kind":"answer"}`, `{"kind":"stopped"}`}; !slices.Equal(lines, want) {
			t.Errorf("the op read the lines %q and answered %v, want %q: a read past the stop's span takes what the pipe held", lines, err, want)
		}
	})

	t.Run("a line past the bound", func(t *testing.T) {
		t.Parallel()
		// One line of 8 MiB and no newline in it, which the daemon must refuse rather than hold.
		host := switchTo(t, "yes 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx' | tr -d '\\n' | head -c 8388608\n")
		var read int
		err := hosted(t, context.Background(), host, func(line []byte) error {
			read += len(line)
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "line") {
			t.Errorf("the op answered %v, want a refusal naming the line it would not read", err)
		}
		if read != 0 {
			t.Errorf("the op handed %d bytes of one line to its caller, want none: a line past the bound is refused unread", read)
		}
	})

	t.Run("a helper that does not stop, whose end answers a megabyte of error", func(t *testing.T) {
		t.Parallel()
		// The end helper is the pane user's too, so what it answers it could not end is that
		// user's to write: the op's error carries a bounded part of it and names the bytes cut.
		// The end answered it ended nothing, so the switch kills the process it started, which
		// here, with no sudo, is the stopped helper itself.
		const mark = "pane-chose:"
		const long = 1 << 20
		end := "printf '{\"kind\":\"" + paneuser.LineDone + "\",\"error\":\"" + mark + "'\n" +
			"head -c " + strconv.Itoa(long) + " /dev/zero | tr '\\0' Q\n" +
			"printf '\"}\\n'\n"
		helper := paneusertest.StandInWithEnd(t, paneuser.Account{Name: "pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}, end, paneusertest.Stops())
		ctx, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer stop()

		err := hosted(t, ctx, helper.Switch, func([]byte) error { return nil })

		if err == nil {
			t.Fatal("the op answered no error, want the end of its context and what the end answered")
		}
		paneusertest.CutToTheBound(t, err.Error(), mark, "Q", len(mark)+long)
	})
}

// heldSpell is how long held waits before it reads: a reply the daemon sent before held ran would
// reach a helper that makes its file of the replies within milliseconds of reading it.
const heldSpell = 500 * time.Millisecond

// HostOneHeld reads the one answer of a helper that holds after it until the daemon replies, as
// the self-test's helper does: held runs on that answer while the helper still runs and before
// any reply has reached it, which is when the daemon reads the helper's own /proc entry, and then
// one reply reaches the helper, which releases it, and the op ends with no error. The helper here
// answers its own pid and waits for a reply; it then closes its output, so the op's read of it
// ends, and keeps the reply and every further line the daemon writes until its input ends, in a
// file it makes only once it has read the reply, so the row reads that exactly one came.
//
// Held waits heldSpell and then reads that the file is not there yet, which a reply sent before
// held ran would have made. The read of the helper's stat alone could not tell: with no sudo the
// helper is the switch's own child, which /proc shows until the op reaps it, after it exited too.
func TestHostOneHeldRunsHeldWhileTheHelperRunsAndReleasesItWithOneReply(t *testing.T) {
	t.Parallel()
	kept := filepath.Join(t.TempDir(), "replies")
	host := switchTo(t, paneusertest.AnswersItsOwnPID(paneuser.SelfTestAnswer{},
		"read -r reply || exit 3\n"+
			"exec >&-\n"+
			"{ printf '%s\\n' \"$reply\"; cat; } >"+shellprefix.Literal(kept)+"\n"))
	// state and running are what paneusertest.Running read of the helper inside held, and replied
	// whether the file the helper makes once it read a reply was there by then.
	var state string
	var running, replied bool
	var answer paneuser.SelfTestAnswer
	err := paneusertest.Ended(t, paneuser.OpSelfTest, func() error {
		var err error
		answer, err = paneuser.HostOneHeld(context.Background(), host, paneuser.OpSelfTest, nil, func(answered paneuser.SelfTestAnswer) {
			time.Sleep(heldSpell)
			_, missing := os.Stat(kept)
			replied = !errors.Is(missing, fs.ErrNotExist)
			state, running = paneusertest.Running(answered.PID)
		})
		return err
	})

	if err != nil {
		t.Fatalf("the held op answered %v, want the helper released by the reply and no error", err)
	}
	if answer.PID <= 0 {
		t.Fatalf("the held op read the pid %d, want the helper's own", answer.PID)
	}
	if replied {
		t.Errorf("the helper had read a reply %s into held, want held run before any reply is sent", heldSpell)
	}
	if !running {
		t.Errorf("held read the helper's /proc/%d/stat as %q, want a helper that still runs", answer.PID, state)
	}
	replies, err := os.ReadFile(kept)
	if err != nil {
		t.Fatalf("read what the helper kept of the daemon's replies: %v", err)
	}
	if string(replies) != "{}\n" {
		t.Errorf("the helper was written %q after its request, want one reply line, {}", replies)
	}
}

// A released helper's exit is the pane user's to time. Its answer is read whole once its output
// closes, and the op then waited for the helper's exit no longer than procgroup's delay, a second
// in the product: a helper still running then was answered as ended (INFRA-7852). The real
// self-test helper exits on the reply and sudo holds the output until its command exits, so in
// the product only the daemon's lag in seeing that exit is exposed; this stand-in closes its
// output and then takes three seconds to exit, which holds that gap open. The op waits for a
// released helper's own exit until the op's bound.
func TestHostOneHeldWaitsForAReleasedHelpersSlowExit(t *testing.T) {
	t.Parallel()
	host := switchTo(t, paneusertest.AnswersItsOwnPID(paneuser.SelfTestAnswer{},
		"read -r reply || exit 3\n"+
			"exec >&-\n"+
			"cat >/dev/null\n"+
			"sleep "+strconv.Itoa(slowExit)+"\n"))
	err := paneusertest.Ended(t, paneuser.OpSelfTest, func() error {
		_, err := paneuser.HostOneHeld(context.Background(), host, paneuser.OpSelfTest, nil, func(paneuser.SelfTestAnswer) {})
		return err
	})
	if err != nil {
		t.Fatalf("the held op of a helper that exits %d s after its release answered %v, want no error: its exit is its own until the op's bound", slowExit, err)
	}
}

// slowExit is how many seconds the slow helper takes to exit once released: past procgroup's
// delay, a second in the product.
const slowExit = 3

// The control of the row above, and of the fix's bound: a released helper that does not exit is
// still ended at its op's bound and reaped, so the wait for a released helper's own exit holds no
// act past that bound. The bound is long enough that, at a switch that waits only procgroup's
// delay, the helper is ended before it and the error names the end, not the bound. The row fails
// where the helper did not answer within the bound, which reaches no released helper.
//
// Not parallel: it gives the self-test a bound of its own (paneusertest.Bound).
func TestHostOneHeldEndsAReleasedHelperThatDoesNotExitAtItsBound(t *testing.T) {
	paneusertest.Bound(t, paneuser.OpSelfTest, releasedBound)
	helper := paneusertest.StandIn(t, paneuser.Account{Name: "pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()},
		paneusertest.AnswersItsOwnPID(paneuser.SelfTestAnswer{},
			"read -r reply || exit 3\n"+
				"exec >&-\n"+
				"trap '' TERM\n"+
				"exec sleep 86400\n"))
	released := false
	err := paneusertest.Ended(t, paneuser.OpSelfTest, func() error {
		_, err := paneuser.HostOneHeld(context.Background(), helper.Switch, paneuser.OpSelfTest, nil, func(paneuser.SelfTestAnswer) { released = true })
		return err
	})
	if !released {
		t.Fatalf("the helper did not answer within the bound of %s, so the row reached no released helper: %v", releasedBound, err)
	}
	paneusertest.NamesTheBound(t, err, paneuser.OpSelfTest)
	helper.Reaped(t)
}

// releasedBound is the self-test's bound in the control: long past procgroup's delay and the
// end a switch that waits only that delay runs, so such a switch answers before it.
const releasedBound = 30 * time.Second

// lifeOf is a FIFO this test binary holds open for writing until t ends or the binary does, by
// its cleanup or by the kernel's close of a dead process's files: a helper that has it open gets
// end-of-file then (runsOn), so a helper that runs on past an op's context still ends with its
// test.
func lifeOf(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "life")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	// Read and write, so the open waits for no reader. Go opens it close-on-exec, so no helper
	// holds it too.
	life, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = life.Close() })
	return path
}

// release writes a line to life, which a helper that reads it takes, and goes on.
func release(life string) error {
	writer, err := os.OpenFile(life, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer writer.Close()
	_, err = writer.WriteString("\n")
	return err
}

// helperChildEnv names, for TestAHelperChild, the directory its helpers write their pids to.
const helperChildEnv = "PANEUSER_HELPER_CHILD_DIR"

// TestAHelperChild starts the two helpers of TestHostStopsAtItsContext that run on past an op,
// and waits for TestAKilledTestBinaryLeavesNoHelper, which runs it in a binary of its own, to kill
// that binary.
func TestAHelperChild(t *testing.T) {
	t.Parallel()
	dir := os.Getenv(helperChildEnv)
	if dir == "" {
		t.Skip(helperChildEnv + " is not set: this test is the child of TestAKilledTestBinaryLeavesNoHelper")
	}
	life := lifeOf(t)
	runner := switchTo(t, runsOn(life, "echo $$ >"+shellprefix.Literal(filepath.Join(dir, "runner"))+"\n"))
	go func() {
		_ = runner.Host(context.Background(), paneuser.OpSelfTest, nil, func([]byte) error { return nil })
	}()
	holder := switchTo(t, holdsItsOutput(life, filepath.Join(dir, "holder")))
	_ = holder.Host(context.Background(), paneuser.OpSelfTest, nil, func([]byte) error { return nil })
	time.Sleep(time.Hour)
}

// A test binary that dies without running its cleanups, as Go's timeout panic and Bazel's kill at
// its test timeout end one, leaves none of its helpers running.
func TestAKilledTestBinaryLeavesNoHelper(t *testing.T) {
	t.Parallel()
	// The child's temporary directory, under both names a test reads one by (t.TempDir reads
	// GOTMPDIR first), is this test's own: the kill leaves the child no cleanup to remove what it
	// made there.
	dir := t.TempDir()
	child := exec.Command(os.Args[0], "-test.run=^TestAHelperChild$", "-test.count=1", "-test.timeout=5m")
	child.Env = append(os.Environ(), helperChildEnv+"="+dir, "TMPDIR="+dir, "GOTMPDIR="+dir)
	said, err := os.Create(filepath.Join(dir, "said"))
	if err != nil {
		t.Fatal(err)
	}
	defer said.Close()
	child.Stdout, child.Stderr = said, said
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pids := map[string]int{}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		for _, pid := range pids {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		if t.Failed() {
			output, _ := os.ReadFile(said.Name())
			t.Logf("the child said:\n%s", output)
		}
	})
	for _, name := range []string{"runner", "holder"} {
		pids[name] = testwait.Until(t, "the child's "+name+" to write its pid", func() (int, bool) {
			return paneusertest.PIDIn(filepath.Join(dir, name))
		})
		// A pid of no process reads as ended after the kill too.
		if state, running := paneusertest.Running(pids[name]); !running {
			t.Fatalf("the child's %s, pid %d, did not run before the kill (state %q)", name, pids[name], state)
		}
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	for name, pid := range pids {
		testwait.Eventually(t, "the child's "+name+" to end with the child", func() bool {
			_, running := paneusertest.Running(pid)
			return !running
		})
	}
}

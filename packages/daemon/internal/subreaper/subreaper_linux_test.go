package subreaper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// helperEnv names the case the test binary runs when it is re-executed as a helper. A helper is a
// process of its own because Serve makes its caller a subreaper and reaps every exited child the
// guard does not hold: in the test binary itself that would take the children of every other test
// of the package, and the orphans of the machine's other processes would never reach it.
const helperEnv = "LEGION_SUBREAPER_TEST_HELPER"

// helperBoundEnv carries R/2 in Go's duration form, where R is testwait.Remaining(t) in
// helperCommand. runHelper reads it once and makes a monotonic wait-allocation deadline.
// h.share() allocates half the time remaining to that deadline to each explicit wait only.
// It does not bound the helper's whole runtime or guarantee completion by R/2.
// Diagnostics reach the parent before its context kills the helper only if work outside those
// shares leaves enough time: startup, guarded's cmd.Wait, together's twenty rounds and foreground
// sleeps, noSpin's one-second sleep, polling/scheduling overrun, printing and exit all reduce
// the nominal R/2 headroom. A missing, invalid or non-positive duration is refused at once.
const helperBoundEnv = "LEGION_SUBREAPER_TEST_HELPER_BOUND"

// helperDirEnv names the parent-owned directory in which the helper writes its release file.
const helperDirEnv = "LEGION_SUBREAPER_TEST_HELPER_DIR"

func TestMain(m *testing.M) {
	if helper := os.Getenv(helperEnv); helper != "" {
		os.Exit(runHelper(helper))
	}
	os.Exit(m.Run())
}

// runHelper runs one case and prints its `key=value` lines. Its exit status is 0 whenever the case
// ran to the end, so every verdict is the test's, read from those lines.
func runHelper(helper string) int {
	bound, err := helperBoundOf(os.Getenv(helperBoundEnv))
	dir := os.Getenv(helperDirEnv)
	if err != nil {
		fmt.Println("helper-error=" + err.Error())
		return 0
	}
	h := &helperRun{guard: NewGuard(), deadline: time.Now().Add(bound), dir: dir}
	if dir == "" {
		fmt.Printf("helper-error=%s is not set: the test that starts a helper supplies its directory there\n", helperDirEnv)
		return 0
	}
	info, err := os.Stat(dir)
	if err != nil {
		fmt.Printf("helper-error=%s=%q: %v\n", helperDirEnv, dir, err)
		return 0
	}
	if !info.IsDir() {
		fmt.Printf("helper-error=%s=%q is not a directory\n", helperDirEnv, dir)
		return 0
	}
	h.guard.passed = h.record
	switch helper {
	case "orphan":
		err = h.orphan(true, nil)
	case "orphan-delayed-record":
		err = h.orphan(true, h.newRecordDelay())
	case "orphan-no-subreaper":
		err = h.orphan(false, nil)
	case "together":
		err = h.together(nil, false)
	case "together-delayed-record":
		err = h.together(h.newRecordDelay(), false)
	case "together-delayed-error":
		err = h.together(h.newRecordDelay(), true)
	case "no-spin":
		err = h.noSpin()
	case "retry":
		err = h.retry()
	default:
		err = fmt.Errorf("no helper case %q", helper)
	}
	if h.delay != nil {
		// Release the reaper before it is stopped: on an error path together and orphan return
		// without releasing it, and a reaper parked in record on the delay would make h.stop hang.
		h.delay.done()
	}
	if h.stop != nil {
		h.stop()
	}
	if strings.Contains(h.order(), "stop-hung") {
		err = errors.Join(err, fmt.Errorf("the reaper's stop did not return within its share of the wait-allocation deadline %s; last read: %s", h.deadline.Format(time.RFC3339Nano), h.order()))
	}
	// The order of the steps noted on the way here (helperRun.events), which
	// TestAHelperErrorWithTheReaperParkedReachesTheTest reads.
	fmt.Println("release-order=" + h.order())
	if err != nil {
		fmt.Println("helper-error=" + strings.ReplaceAll(err.Error(), "\n", " "))
	}
	return 0
}

// helperBoundOf parses the positive duration used to set the helper's wait-allocation deadline.
func helperBoundOf(value string) (time.Duration, error) {
	if value == "" {
		return 0, fmt.Errorf("%s is not set: the test that starts a helper hands it its share of the test binary's deadline there", helperBoundEnv)
	}
	bound, err := time.ParseDuration(value)
	if err != nil || bound <= 0 {
		return 0, fmt.Errorf("%s=%q is no positive Go duration", helperBoundEnv, value)
	}
	return bound, nil
}

// recordDelay stops the reaper between its Wait4, which makes an orphan absent from /proc, and
// helperRun.record, which records the pid the pass reaped. It makes the callback order in the
// together and orphan cases certain: an orphan can be gone before the test has seen the
// callback's record. done is idempotent (sync.Once), and runHelper calls it before it stops the
// reaper, so a helper that returns an error while the reaper is parked in record never leaves it stuck.
type recordDelay struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	// released notes the release, the one time done makes it, before the reaper can go on.
	released func()
}

// newRecordDelay is a delay whose release h notes as "released" (helperRun.events).
func (h *helperRun) newRecordDelay() *recordDelay {
	return &recordDelay{entered: make(chan struct{}, 1), release: make(chan struct{}), released: func() { h.note("released") }}
}

// wait waits, bounded, for the reaper to enter its record.
func (d *recordDelay) wait(bound time.Duration) bool {
	select {
	case <-d.entered:
		return true
	default:
	}
	if bound <= 0 {
		return false
	}
	select {
	case <-d.entered:
		return true
	case <-time.After(bound):
		return false
	}
}

func (d *recordDelay) done() {
	d.once.Do(func() {
		d.released()
		close(d.release)
	})
}

// helperRun is one helper's guard and every pass its reaper made.
type helperRun struct {
	guard *Guard
	stop  func()
	// deadline allocates explicit waits, not the helper's whole runtime (helperBoundEnv).
	deadline time.Time
	// dir belongs to the test that starts the helper (helperDirEnv).
	dir string

	delay *recordDelay

	mu          sync.Mutex
	passes      int
	eventPasses int
	reaped      []int
	reapWake    map[int]string
	// events are the steps around a parked reaper in the order they first happened (note):
	// "parked" as the reaper enters the delay in its record, "error" as together returns the error
	// it forces, "released" as the delay lets the reaper go, "stop" as the helper enters its stop,
	// and then "stopped" once the stop returned, or "stop-hung" when it had not within its share.
	events []string
}

// share allocates half the time left before the helper's wait-allocation deadline.
func (h *helperRun) share() time.Duration {
	return time.Until(h.deadline) / 2
}

func (h *helperRun) record(reaped []int, woke string) {
	if h.delay != nil && len(reaped) != 0 {
		h.note("parked")
		h.delay.entered <- struct{}{}
		<-h.delay.release
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.passes++
	if woke == "sigchld" || woke == "done" {
		h.eventPasses++
	}
	h.reaped = append(h.reaped, reaped...)
	for _, pid := range reaped {
		if h.reapWake == nil {
			h.reapWake = make(map[int]string)
		}
		h.reapWake[pid] = woke
	}
	fmt.Printf("pass-wake=%s reaped=%v\n", woke, reaped)
}

// note adds event to h.events the first time it happens: a later one of the same name, such as a
// second stop or a later reaping pass that finds the delay already released, changes no order.
func (h *helperRun) note(event string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Contains(h.events, event) {
		h.events = append(h.events, event)
	}
}

// order is h.events as one field, comma-separated.
func (h *helperRun) order() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.events, ",")
}

// counts are how many passes the reaper has made and how many times it reaped pid.
func (h *helperRun) counts(pid int) (passes, reapedPID int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, got := range h.reaped {
		if got == pid {
			reapedPID++
		}
	}
	return h.passes, reapedPID
}

// serve starts the guard's reaper, printing each line it logs, and gives h the reaper's stop with
// its entry and its return noted. A stop entered while the reaper is parked in its record cannot
// return, so the noted stop takes h.share() of the remaining wait-allocation deadline. It notes
// "stop-hung" if that wait's last read found no return. The helper can still print its lines and
// exit with the reaper left parked, provided work outside the explicit waits leaves time before
// the parent context kills it.
func (h *helperRun) serve() error {
	stop, err := h.guard.Serve(func(format string, args ...any) { fmt.Printf("reaper-log="+format+"\n", args...) })
	if err != nil {
		return err
	}
	h.stop = func() {
		h.note("stop")
		returned := make(chan struct{})
		go func() {
			stop()
			close(returned)
		}()
		bound := h.share()
		select {
		case <-returned:
			h.note("stopped")
			return
		default:
		}
		if bound <= 0 {
			h.note("stop-hung")
			return
		}
		select {
		case <-returned:
			h.note("stopped")
		case <-time.After(bound):
			h.note("stop-hung")
		}
	}
	return nil
}

// guarded runs script under /bin/sh through the guard, as a caller that waits for its own child
// does, and answers the first line it printed, its pid, and its wait's own error.
func (h *helperRun) guarded(script string) (first string, pid int, waited error) {
	var out bytes.Buffer
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Stdout = &out
	pid, err := h.guard.Start(cmd)
	if err != nil {
		return "", 0, err
	}
	waited = cmd.Wait()
	h.guard.Done(pid)
	first, _, _ = strings.Cut(out.String(), "\n")
	return strings.TrimSpace(first), pid, waited
}

// orphan starts, through the guard, a shell that starts a loop in the background and exits, so the
// loop is orphaned while it still runs, and reports whose child the loop became and, once it ends,
// whether it was reaped (gone from /proc) and by how many of the reaper's passes. The loop runs
// until the helper has read its parent and written its release file, or until the helper is gone,
// so that read never meets an orphan that has already ended and been reaped.
//
// delayed, the forced control, holds the reaper after Wait4 made the orphan absent from /proc and
// before record runs, so a count read right after awaitGone would read 0. awaitReaps below waits
// for the record instead.
func (h *helperRun) orphan(subreaper bool, delay *recordDelay) error {
	h.delay = delay
	if subreaper {
		if err := h.serve(); err != nil {
			return err
		}
	}
	release := h.dir + "/release"
	// Written after the read of the orphan's parent below, and here on every return before it, so
	// the orphan ends on every path.
	defer func() { _ = os.WriteFile(release, nil, 0o600) }()
	first, _, waited := h.guarded(fmt.Sprintf(`/bin/sh -c 'while [ ! -e "$1" ] && kill -0 "$2" 2>/dev/null; do /bin/sleep 0.01; done' orphan %s %d </dev/null >/dev/null 2>&1 & echo $!`,
		shellprefix.Literal(release), os.Getpid()))
	if waited != nil {
		return fmt.Errorf("the shell's own wait: %w", waited)
	}
	orphan, err := strconv.Atoi(first)
	if err != nil {
		return fmt.Errorf("the shell printed %q, not the orphan's pid", first)
	}
	parent, _, _, err := statOf(orphan)
	if err != nil {
		return err
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		return fmt.Errorf("release the orphan: %w", err)
	}
	fmt.Printf("orphan-parent-is-self=%t\n", parent == os.Getpid())
	if !subreaper {
		return nil
	}
	fmt.Printf("orphan=%s\n", awaitGone(orphan, h.share()))
	if delay != nil {
		if !delay.wait(h.share()) {
			return fmt.Errorf("the reaper did not enter its record within its share of the wait-allocation deadline %s; last read: record not entered", h.deadline.Format(time.RFC3339Nano))
		}
		delay.done()
	}
	reaps := h.awaitReaps(orphan, 1)
	fmt.Printf("orphan-reaps=%d\n", reaps)
	return nil
}

// together runs rounds in which a guarded child and the orphan it leaves end at the same moment,
// and reports, for every round, the guarded child's status as its own wait read it, how many of the
// reaper's passes reaped the orphan, and whether any reaped the guarded child. The orphan is
// started by a subshell that exits at once, so it comes to this process long before it ends and is
// never the guarded shell's child when it ends, which the shell's own waits would otherwise reap.
//
// delayed, the forced control, holds the reaper after Wait4 reaped the orphan and before record
// runs. The test releases that callback, then waits for its record: the callback's order after
// Wait4 is an implementation detail of Serve, not the test's result.
func (h *helperRun) together(delay *recordDelay, injectError bool) error {
	h.delay = delay
	if err := h.serve(); err != nil {
		return err
	}
	const rounds = 20
	failures := 0
	for round := range rounds {
		first, pid, waited := h.guarded("(/bin/sleep 0.2 </dev/null >/dev/null 2>&1 & echo $!); /bin/sleep 0.2; exit 5")
		var exit *exec.ExitError
		status := "not an exit"
		if errors.As(waited, &exit) {
			status = strconv.Itoa(exit.ExitCode())
		} else if waited != nil {
			status = waited.Error()
		}
		orphan, err := strconv.Atoi(first)
		if err != nil {
			return fmt.Errorf("round %d: the shell printed %q, not the sleep's pid", round, first)
		}
		gone := awaitGone(orphan, h.share())
		if delay != nil {
			if !delay.wait(h.share()) {
				return fmt.Errorf("round %d: the reaper did not enter its record within its share of the wait-allocation deadline %s; last read: record not entered", round, h.deadline.Format(time.RFC3339Nano))
			}
			if injectError {
				// The reaper is parked in record on the delay's release. This returns the error
				// path's own way (without delay.done()), so the control proves runHelper releases
				// the delay before it stops the reaper; otherwise stop would hang and this error
				// line would never be printed. The error is a step of the release order that
				// TestAHelperErrorWithTheReaperParkedReachesTheTest reads (helperRun.events).
				h.note("error")
				return fmt.Errorf("round %d: a forced helper error while the reaper is parked in its record", round)
			}
			delay.done()
		}
		orphanReaps := h.awaitReaps(orphan, 1)
		_, childReaps := h.counts(pid)
		if status != "5" || gone != "reaped" || orphanReaps != 1 || childReaps != 0 {
			failures++
			fmt.Printf("together-round-%d=status %s, orphan %s, orphan reaped by %d passes, guarded child reaped by %d passes\n",
				round, status, gone, orphanReaps, childReaps)
		}
	}
	fmt.Printf("together-rounds=%d together-failures=%d\n", rounds, failures)
	return nil
}

// noSpin holds a guarded child that has exited, unwaited, for a while, and reports how many passes
// the reaper made meanwhile; then it waits for the child, reports the status that wait read, and
// whether the reaper made a pass for the Done that followed.
func (h *helperRun) noSpin() error {
	if err := h.serve(); err != nil {
		return err
	}
	// The reaper's first pass, which Serve makes at once, is over before the child starts, so the
	// second below can hold at most the one pass the child's SIGCHLD makes.
	if !h.awaitPasses(1) {
		return fmt.Errorf("the reaper made no first pass within its share of the wait-allocation deadline %s; last read: no completed pass", h.deadline.Format(time.RFC3339Nano))
	}
	cmd := exec.Command("/bin/sh", "-c", "exit 7")
	pid, err := h.guard.Start(cmd)
	if err != nil {
		return err
	}
	if state := awaitZombie(pid, h.share()); state != "zombie" {
		return fmt.Errorf("the guarded child did not become a zombie within its share of the wait-allocation deadline %s; last read: %s", h.deadline.Format(time.RFC3339Nano), state)
	}
	before, _ := h.counts(pid)
	time.Sleep(time.Second)
	held, reaps := h.counts(pid)
	fmt.Printf("passes-while-held=%d held-child-reaps=%d\n", held-before, reaps)
	waited := cmd.Wait()
	h.guard.Done(pid)
	var exit *exec.ExitError
	if errors.As(waited, &exit) {
		fmt.Printf("status=%d\n", exit.ExitCode())
	} else {
		fmt.Printf("status=%v\n", waited)
	}
	var after int
	passed := testwait.Holds(h.share(), testwait.Poll, func() bool {
		after, _ = h.counts(pid)
		return after > held
	})
	fmt.Printf("pass-after-done=%t\n", passed)
	return nil
}

// retry holds all three inputs to Serve's select. Kernel SIGCHLDs reach a forwarding channel
// first, which the helper stops forwarding before recovery. The shell starts and completes
// through the guard, so its one Done is the only producer on again. Each forwarded signal and
// that Done must have a completed, recorded pass before /proc is restored. Stopping the forwarder,
// rather than checking for an instantaneously empty channel, also excludes a signal delivered
// late. Finally, the retry clock is a fake that fires only when the helper advances it.
//
// If an event-driven pass does remain outstanding, the helper still recovers /proc after its
// event-drain share and reports which wake reaped the orphan. The test rejects that event-driven
// reap, as well as a reaper that never retries and leaves the orphan a zombie.
func (h *helperRun) retry() error {
	h.guard.mu.Lock()
	h.guard.proc = "/proc/no-such-directory"
	h.guard.mu.Unlock()
	exits := make(chan os.Signal, 1)
	stopSignals := forwardChildSignals(exits)
	defer stopSignals()
	retries := clocktest.New(time.Unix(0, 0))
	h.guard.exits, h.guard.clock = exits, retries
	if err := h.serve(); err != nil {
		return err
	}
	first, _, waited := h.guarded("/bin/sleep 0.3 </dev/null >/dev/null 2>&1 & echo $!")
	if waited != nil {
		return fmt.Errorf("the shell's own wait: %w", waited)
	}
	orphan, err := strconv.Atoi(first)
	if err != nil {
		return fmt.Errorf("the shell printed %q, not the sleep's pid", first)
	}
	if state := awaitZombie(orphan, h.share()); state != "zombie" {
		return fmt.Errorf("the orphan did not become a zombie within its share of the wait-allocation deadline %s; last read: %s", h.deadline.Format(time.RFC3339Nano), state)
	}
	forwarded := stopSignals()
	// No producer remains: the forwarder has joined, and guarded already made its one Done.
	// Each successful forward and that Done wake exactly one pass, even if both were queued
	// while an earlier pass was running. The unmoved fake cannot add a retry pass here.
	drained := testwait.Holds(h.share(), testwait.Poll, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.eventPasses == forwarded+1
	})
	fmt.Printf("retry-events-drained=%t forwarded-signals=%d done-events=1\n", drained, forwarded)
	h.guard.mu.Lock()
	h.guard.proc = "/proc"
	h.guard.mu.Unlock()
	fmt.Println("retry-recovered=true")
	retries.Advance(lastRetry)
	gone := awaitGone(orphan, h.share())
	if gone == "reaped" {
		h.awaitReaps(orphan, 1)
	}
	h.mu.Lock()
	woke := h.reapWake[orphan]
	h.mu.Unlock()
	fmt.Printf("orphan=%s\norphan-wake=%s\n", gone, woke)
	return nil
}

// forwardChildSignals forwards SIGCHLDs with the same one-slot, nonblocking delivery that
// signal.Notify uses. Its stop unregisters and joins the sole forwarder, and returns the number
// successfully queued. After it returns, no pending or late kernel signal can refill exits.
func forwardChildSignals(exits chan<- os.Signal) func() int {
	raw := make(chan os.Signal, 1)
	signal.Notify(raw, syscall.SIGCHLD)
	quit, joined := make(chan struct{}), make(chan struct{})
	forwarded := 0
	go func() {
		defer close(joined)
		for {
			select {
			case <-quit:
				return
			case event := <-raw:
				select {
				case exits <- event:
					forwarded++
				default:
				}
			}
		}
	}()
	var once sync.Once
	return func() int {
		once.Do(func() {
			signal.Stop(raw)
			close(quit)
			<-joined
		})
		return forwarded
	}
}

// awaitPasses waits, bounded, for the reaper to have made n passes.
func (h *helperRun) awaitPasses(n int) bool {
	return testwait.Holds(h.share(), testwait.Poll, func() bool {
		passes, _ := h.counts(0)
		return passes >= n
	})
}

// awaitReaps waits, bounded, for h.record to name pid at least n times. Wait4 makes pid absent
// from /proc before Serve calls that callback, so awaitGone is not the condition that proves the
// pass's report is ready.
func (h *helperRun) awaitReaps(pid, n int) int {
	var reaps int
	testwait.Holds(h.share(), testwait.Poll, func() bool {
		_, reaps = h.counts(pid)
		return reaps >= n
	})
	return reaps
}

// statOf reads pid's parent, process group and state from /proc.
func statOf(pid int) (parent, group int, state string, err error) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, 0, "", err
	}
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return 0, 0, "", fmt.Errorf("an unreadable stat for %d: %q", pid, stat)
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 3 {
		return 0, 0, "", fmt.Errorf("an unreadable stat for %d: %q", pid, stat)
	}
	parent, _ = strconv.Atoi(fields[1])
	group, _ = strconv.Atoi(fields[2])
	return parent, group, fields[0], nil
}

// awaitGone waits for pid to leave /proc: "reaped" once it has, "zombie" when it is still there,
// exited and unreaped, at bound, and "running" when it has not ended by then.
func awaitGone(pid int, bound time.Duration) string {
	deadline := time.Now().Add(bound)
	for {
		_, _, state, err := statOf(pid)
		expired := !time.Now().Before(deadline)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return "reaped"
		case expired && state == "Z":
			return "zombie"
		case expired:
			return "running"
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// awaitZombie waits, within bound, for pid, a child that exits at once, to be a zombie.
func awaitZombie(pid int, bound time.Duration) string {
	deadline := time.Now().Add(bound)
	for {
		_, _, state, err := statOf(pid)
		switch {
		case err != nil:
			return err.Error()
		case state == "Z":
			return "zombie"
		case !time.Now().Before(deadline):
			return "state " + state
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// helperCommand gives a helper a parent-owned directory and its explicit waits a deadline.
func helperCommand(t *testing.T, name string) (*exec.Cmd, context.Context) {
	t.Helper()
	ctx := testwait.Context(t)
	R := testwait.Remaining(t)
	if R/2 <= 0 {
		t.Fatalf("no positive helper wait-allocation bound remains in %s", R)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.CommandContext(ctx, exe, "-test.run=^$")
	helper.Env = append(os.Environ(),
		helperEnv+"="+name,
		helperBoundEnv+"="+(R/2).String(),
		helperDirEnv+"="+t.TempDir(),
	)
	return helper, ctx
}

// runCase runs the test binary as the helper of name and answers its `key=value` lines and its
// whole output for a failure's message. helperCommand gives explicit waits R/2 through
// helperBoundEnv; h.share() allocates half the remaining wait-allocation deadline to each wait,
// not to the whole helper runtime. Diagnostics precede the parent's testwait.Context kill only
// when work outside those shares leaves enough time: startup, guarded's cmd.Wait, together's
// twenty rounds and foreground sleeps, noSpin's one-second sleep, polling/scheduling overrun,
// printing and exit. Those costs reduce the nominal R/2 headroom; the shares do not guarantee
// completion by R/2.
func runCase(t *testing.T, name string) (map[string]string, string) {
	t.Helper()
	helper, _ := helperCommand(t, name)
	out, err := helper.CombinedOutput()
	if err != nil {
		t.Fatalf("the %s helper: %v\n%s", name, err, out)
	}
	report := map[string]string{}
	for line := range strings.Lines(string(out)) {
		for field := range strings.FieldsSeq(line) {
			if key, value, ok := strings.Cut(field, "="); ok && !strings.Contains(line, "-round-") {
				report[key] = value
			}
		}
	}
	if report["helper-error"] != "" || strings.Contains(string(out), "helper-error=") {
		t.Fatalf("the %s helper failed:\n%s", name, out)
	}
	return report, string(out)
}

// A process that serves its guard takes in the orphan a child of its own leaves, and reaps it once
// it ends, once. The delayed-record control stops the reaper after Wait4 made the orphan absent
// from /proc and before the callback records it, so the count read right after awaitGone would
// read 0: orphan reads it through awaitReaps instead. The no-subreaper control runs the same child
// without Serve: the orphan then goes to another process, which is what makes the first answer the
// subreaper's doing.
func TestAnOrphanComesToTheGuardsProcessAndIsReapedThere(t *testing.T) {
	for _, helper := range []string{"orphan", "orphan-delayed-record"} {
		report, out := runCase(t, helper)
		if report["orphan-parent-is-self"] != "true" {
			t.Errorf("%s: the orphan's parent is not the process that serves the guard\n%s", helper, out)
		}
		if report["orphan"] != "reaped" || report["orphan-reaps"] != "1" {
			t.Errorf("%s: the orphan is %q and was reaped by %q passes, want reaped by one\n%s", helper, report["orphan"], report["orphan-reaps"], out)
		}
	}
	control, out := runCase(t, "orphan-no-subreaper")
	if control["orphan-parent-is-self"] != "false" {
		t.Errorf("without Serve the orphan's parent is still the helper, so the case above shows nothing of Serve's\n%s", out)
	}
}

// A guarded child and the orphan it leaves behind end at the same moment, twenty times over: each
// time the guarded child's own wait reads its exit 5, the reaper never reaps the guarded child, and
// it reaps the orphan exactly once. The delayed record control stops the reaper after Wait4 made
// the orphan absent from /proc and before the callback records it, forcing that callback order.
// The test must wait for that record, rather than treating disappearance from /proc
// as proof that it has happened.
func TestAGuardedChildAndAnOrphanEndingTogetherAreEachReapedOnce(t *testing.T) {
	for _, helper := range []string{"together", "together-delayed-record"} {
		report, out := runCase(t, helper)
		if report["together-rounds"] != "20" || report["together-failures"] != "0" {
			t.Errorf("%s: rounds %q, failures %q, want 20 rounds and none failed\n%s", helper, report["together-rounds"], report["together-failures"], out)
		}
	}
}

// A helper that returns an error while the reaper is parked in its record (the delayed round of
// the together case, forced by together-delayed-error) reaches the test with its error line, and
// its runHelper releases the parked reaper before it stops it. A runHelper that stopped the reaper
// without releasing it, or before releasing it, would enter a stop that cannot return.
//
// The verdict is the order in which the helper's steps happened (release-order), never how long
// they took: the reaper parked in its record, together returned its forced error, the delay let
// the reaper go, the stop was entered, and the stop returned. A machine that holds the helper back
// at any of these steps changes no order. A missing release, or a stop entered first, shows as a
// stop with no release before it. h.share() allocates half the remaining wait-allocation deadline
// to explicit waits only; if stop has not returned at its share's last read, the helper notes
// stop-hung. Diagnostics precede the parent's testwait.Context kill only when work outside those
// shares leaves enough time: startup, guarded's cmd.Wait, together's twenty rounds and foreground
// sleeps, noSpin's one-second sleep, polling/scheduling overrun, printing and exit. Those costs
// reduce the nominal R/2 headroom. The shares neither bound the whole helper runtime nor
// guarantee completion by R/2; the parent's context supplies the outer deadline when it has one.
func TestAHelperErrorWithTheReaperParkedReachesTheTest(t *testing.T) {
	helper, ctx := helperCommand(t, "together-delayed-error")
	out, err := helper.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("the helper did not exit on its own before the test binary's deadline less its margin, so h.stop hung on the parked reaper: %v\n%s", err, out)
	}
	if err != nil {
		t.Fatalf("the helper: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "helper-error=") {
		t.Fatalf("the helper printed no helper-error line, so its forced error never reached the test\n%s", out)
	}
	order := ""
	for line := range strings.Lines(string(out)) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "release-order="); ok {
			order = value
		}
	}
	if order != releaseOrder {
		t.Errorf("the helper's steps came in the order %q, want %q: the parked reaper must be released before the helper enters its stop, and that stop must then return\n%s", order, releaseOrder, out)
	}
	t.Logf("release-order=%s", order)
}

// releaseOrder is the order of a helper's steps around a parked reaper that releases it before its
// stop (helperRun.events, TestAHelperErrorWithTheReaperParkedReachesTheTest).
const releaseOrder = "parked,error,released,stop,stopped"

// A guarded child that has exited and that its wait has not read yet is passed over, and costs the
// reaper no more than the pass its SIGCHLD makes: over a second of it the reaper makes at most that
// one pass, where a reaper that looped until no exited child was left would make thousands. The
// wait then reads the child's own exit 7, and its Done makes one more pass, which shows the
// counter counts.
func TestTheReaperDoesNotSpinOnAnExitedGuardedChild(t *testing.T) {
	report, out := runCase(t, "no-spin")
	passes, err := strconv.Atoi(report["passes-while-held"])
	if err != nil || passes > 1 {
		t.Errorf("the reaper made %q passes while a guarded child it must pass over had exited, want at most 1\n%s", report["passes-while-held"], out)
	}
	if report["held-child-reaps"] != "0" {
		t.Errorf("the reaper reaped the guarded child %q times, want none\n%s", report["held-child-reaps"], out)
	}
	if report["status"] != "7" {
		t.Errorf("the guarded child's own wait read %q, want its exit 7\n%s", report["status"], out)
	}
	if report["pass-after-done"] != "true" {
		t.Errorf("no pass followed the guarded child's Done, so the count above may count nothing\n%s", out)
	}
}

// A pass that fails is tried again on a clock of its own. The helper (retry) accounts for every
// delivered SIGCHLD and the shell's Done before recovering /proc, and joins the signal forwarder
// so no late signal can arrive afterwards. Only then does it advance the retry clock. The real
// orphan must be reaped, and the pass that reaped it must report "retry", not SIGCHLD or Done.
func TestAFailedPassIsTriedAgainWithNoFurtherEvent(t *testing.T) {
	report, out := runCase(t, "retry")
	if report["orphan"] != "reaped" {
		t.Errorf("the orphan is %q once passes could succeed again, want reaped by a retried pass\n%s", report["orphan"], out)
	}
	if report["orphan-wake"] != "retry" {
		t.Errorf("the orphan was reaped by wake %q, want retry: a SIGCHLD or Done pass proves nothing of timer retry\n%s", report["orphan-wake"], out)
	}
	t.Logf("orphan-wake=%s\n%s", report["orphan-wake"], out)
	if !strings.Contains(out, "trying again in") {
		t.Errorf("no pass failed, so the case shows nothing of the retry\n%s", out)
	}
}

// Once a guarded child's own wait has reaped it, and before that wait's Done, the kernel may give
// its pid to a new child started through the same guard. The earlier Done must leave the new
// child held, or a pass could take the new child's exit from its own wait. The pid is held twice
// through hold, the record Start makes, once for each child, and released as Done releases it:
// a hold that marked the pid rather than counting it leaves it held 0 times after the first Done.
func TestAnEarlierDoneLeavesALaterChildOfTheSamePidHeld(t *testing.T) {
	g := NewGuard()
	const pid = 4242
	g.mu.Lock()
	g.hold(pid) // the first child, whose wait has reaped it but not yet called Done
	g.hold(pid)
	g.mu.Unlock()
	g.Done(pid)
	g.mu.Lock()
	held := g.pids[pid]
	g.mu.Unlock()
	if held != 1 {
		t.Fatalf("after the first child's Done the pid is held %d times, want 1, the second child's", held)
	}
	g.Done(pid)
	g.mu.Lock()
	_, left := g.pids[pid]
	g.mu.Unlock()
	if left {
		t.Fatal("after both Dones the pid is still recorded")
	}
}

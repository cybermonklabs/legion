package subreaper

import (
	"bufio"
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

const helperEnv = "LEGION_SUBREAPER_TEST_HELPER"

const helperBoundEnv = "LEGION_SUBREAPER_TEST_HELPER_BOUND"

const helperDirEnv = "LEGION_SUBREAPER_TEST_HELPER_DIR"

func TestMain(m *testing.M) {
	if helper := os.Getenv(helperEnv); helper != "" {
		os.Exit(runHelper(helper))
	}
	os.Exit(testwait.Run(m))
}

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
	case "drain-reparented":
		err = h.drainReparented()
	case "drain-past-a-stuck-entry":
		err = h.drainPastAStuckEntry(true)
	case "drain-past-a-failure-to-no-child":
		err = h.drainPastAStuckEntry(false)
	default:
		err = fmt.Errorf("no helper case %q", helper)
	}
	if h.delay != nil {
		h.delay.done()
	}
	if h.stop != nil {
		h.stop()
	}
	if strings.Contains(h.order(), "stop-hung") {
		err = errors.Join(err, fmt.Errorf("the reaper's stop did not return within its share of the wait-allocation deadline %s; last read: %s", h.deadline.Format(time.RFC3339Nano), h.order()))
	}
	fmt.Println("release-order=" + h.order())
	if err != nil {
		fmt.Println("helper-error=" + strings.ReplaceAll(err.Error(), "\n", " "))
	}
	return 0
}

func helperBoundOf(value string) (time.Duration, error) {
	if value == "" {
		return 0, fmt.Errorf("%s is not set: the test that starts a helper hands it its share of the test's testwait bound (testwait.Remaining) there", helperBoundEnv)
	}
	bound, err := time.ParseDuration(value)
	if err != nil || bound <= 0 {
		return 0, fmt.Errorf("%s=%q is no positive Go duration", helperBoundEnv, value)
	}
	return bound, nil
}

type recordDelay struct {
	entered  chan struct{}
	release  chan struct{}
	once     sync.Once
	released func()
}

func (h *helperRun) newRecordDelay() *recordDelay {
	return &recordDelay{entered: make(chan struct{}, 1), release: make(chan struct{}), released: func() { h.note("released") }}
}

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

type helperRun struct {
	guard    *Guard
	stop     func()
	deadline time.Time
	dir      string

	delay *recordDelay

	mu          sync.Mutex
	passes      int
	eventPasses int
	reaped      []int
	reapWake    map[int]string
	events      []string
}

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

func (h *helperRun) note(event string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Contains(h.events, event) {
		h.events = append(h.events, event)
	}
}

func (h *helperRun) order() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.events, ",")
}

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

func (h *helperRun) orphan(subreaper bool, delay *recordDelay) error {
	h.delay = delay
	if subreaper {
		if err := h.serve(); err != nil {
			return err
		}
	}
	release := h.dir + "/release"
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

func (h *helperRun) noSpin() error {
	if err := h.serve(); err != nil {
		return err
	}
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

func (h *helperRun) drainReparented() error {
	if err := h.serve(); err != nil {
		return err
	}
	cmd := exec.Command("/bin/sh", "-c", `setsid /bin/sleep 61 </dev/null >/dev/null 2>&1 & echo $!; exec /bin/sleep 60`)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	pid, err := h.guard.Start(cmd)
	if err != nil {
		return err
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	go func() {
		_ = cmd.Wait()
		h.guard.Done(pid)
	}()
	if err != nil {
		return fmt.Errorf("read the detached grandchild's pid: %w", err)
	}
	grandchild, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		return fmt.Errorf("the shell printed %q, not the detached grandchild's pid", line)
	}
	parent, _, _, err := statOf(grandchild)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), h.share())
	defer cancel()
	drained := h.guard.KillChildren(ctx)
	fmt.Printf("grandchild-parent-was-self=%t drain-failed=%t grandchild=%s\n", parent == os.Getpid(), drained != nil, awaitGone(grandchild, 0))
	return drained
}

func (h *helperRun) drainPastAStuckEntry(hide bool) error {
	tasks := h.dir + "/proc/" + strconv.Itoa(os.Getpid()) + "/task"
	if err := os.MkdirAll(tasks+"/1/children", 0o700); err != nil {
		return err
	}
	children := []*exec.Cmd{exec.Command("/bin/sleep", "60")}
	if hide {
		children = append(children, exec.Command("/bin/sleep", "60"))
	}
	defer func() {
		for _, cmd := range children {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		}
	}()
	for _, cmd := range children {
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
	}
	writer := children[0]
	if err := os.MkdirAll(tasks+"/2", 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(tasks+"/2/children", []byte(strconv.Itoa(writer.Process.Pid)+" "), 0o600); err != nil {
		return err
	}
	h.guard.proc = h.dir + "/proc"
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	drained := h.guard.KillChildren(ctx)
	hidden := "none"
	if hide {
		hidden = awaitGone(children[1].Process.Pid, 0)
	}
	fmt.Printf("stuck-writer=%s stuck-hidden=%s stuck-failed=%t stuck-unreadable-reported=%t stuck-bound-reported=%t\n",
		awaitGone(writer.Process.Pid, time.Second), hidden, drained != nil,
		errors.Is(drained, syscall.EISDIR), errors.Is(drained, context.DeadlineExceeded))
	return nil
}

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

func (h *helperRun) awaitPasses(n int) bool {
	return testwait.Holds(h.share(), testwait.Poll, func() bool {
		passes, _ := h.counts(0)
		return passes >= n
	})
}

func (h *helperRun) awaitReaps(pid, n int) int {
	var reaps int
	testwait.Holds(h.share(), testwait.Poll, func() bool {
		_, reaps = h.counts(pid)
		return reaps >= n
	})
	return reaps
}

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

func TestAGuardedChildAndAnOrphanEndingTogetherAreEachReapedOnce(t *testing.T) {
	for _, helper := range []string{"together", "together-delayed-record"} {
		report, out := runCase(t, helper)
		if report["together-rounds"] != "20" || report["together-failures"] != "0" {
			t.Errorf("%s: rounds %q, failures %q, want 20 rounds and none failed\n%s", helper, report["together-rounds"], report["together-failures"], out)
		}
	}
}

func TestAHelperErrorWithTheReaperParkedReachesTheTest(t *testing.T) {
	helper, ctx := helperCommand(t, "together-delayed-error")
	out, err := helper.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("the helper did not exit on its own before its testwait.Context ended: %v\n%s", err, out)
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

const releaseOrder = "parked,error,released,stop,stopped"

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

func TestTheDrainKillsADetachedGrandchildThatComesToTheGuard(t *testing.T) {
	report, out := runCase(t, "drain-reparented")
	if report["grandchild-parent-was-self"] != "false" {
		t.Errorf("the grandchild was the guard's child before the drain, so the case shows nothing of a reparenting\n%s", out)
	}
	if report["drain-failed"] != "false" || report["grandchild"] != "reaped" {
		t.Errorf("the drain failed %q and left the detached grandchild %q, want no failure and the grandchild killed and reaped\n%s",
			report["drain-failed"], report["grandchild"], out)
	}
}

func TestTheDrainGoesOnPastAnEntryItCannotStopAndReportsIt(t *testing.T) {
	report, out := runCase(t, "drain-past-a-stuck-entry")
	if report["stuck-writer"] != "reaped" {
		t.Errorf("the writer listed after an unreadable entry is %q, want killed and reaped\n%s", report["stuck-writer"], out)
	}
	if report["stuck-hidden"] != "running" {
		t.Errorf("the child the listing hides is %q, want running, so the drain ran on to its bound\n%s", report["stuck-hidden"], out)
	}
	if report["stuck-unreadable-reported"] != "true" || report["stuck-bound-reported"] != "true" {
		t.Errorf("the drain's error names the unreadable entry %q and its bound %q, want both\n%s",
			report["stuck-unreadable-reported"], report["stuck-bound-reported"], out)
	}
}

func TestADrainThatLeavesNoChildReportsNoFailure(t *testing.T) {
	report, out := runCase(t, "drain-past-a-failure-to-no-child")
	if report["stuck-writer"] != "reaped" {
		t.Errorf("the writer listed after an unreadable entry is %q, want killed and reaped\n%s", report["stuck-writer"], out)
	}
	if report["stuck-failed"] != "false" {
		t.Errorf("the drain failed %q although no child was left at its end, want no failure\n%s", report["stuck-failed"], out)
	}
}

func TestAnEarlierDoneLeavesALaterChildOfTheSamePidHeld(t *testing.T) {
	g := NewGuard()
	const pid = 4242
	g.mu.Lock()
	g.hold(pid)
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

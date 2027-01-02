package subreaper

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

const helperEnv = "LEGION_SUBREAPER_TEST_HELPER"

const helperBoundEnv = "LEGION_SUBREAPER_TEST_HELPER_BOUND"

const helperDirEnv = "LEGION_SUBREAPER_TEST_HELPER_DIR"

const helperNonChildEnv = "LEGION_SUBREAPER_TEST_HELPER_NON_CHILD"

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
		err = h.orphan()
	case "together":
		err = h.together()
	case "no-spin":
		err = h.noSpin()
	case "retry":
		err = h.retry()
	case "scope-control", "scope-end":
		err = h.taskScope(helper == "scope-end")
	case "retry-shipped-timer":
		err = h.retryOnTheShippedTimer()
	case "drain-reparented":
		err = h.drainReparented()
	case "drain-past-a-stuck-entry":
		err = h.drainPastAStuckEntry(true)
	case "drain-past-a-failure-to-no-child":
		err = h.drainPastAStuckEntry(false)
	case "drain-with-no-children-file":
		err = h.drainWithNoChildrenFile()
	default:
		err = fmt.Errorf("no helper case %q", helper)
	}
	if h.stop != nil {
		h.stop()
	}
	if strings.Contains(h.order(), "stop-hung") {
		err = errors.Join(err, fmt.Errorf("the reaper's stop did not return within its share of the wait-allocation deadline %s; last read: %s", h.deadline.Format(time.RFC3339Nano), h.order()))
	}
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

type helperRun struct {
	guard    *Guard
	stop     func()
	deadline time.Time
	dir      string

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

func (h *helperRun) orphan() error {
	if err := h.serve(); err != nil {
		return err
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
	fmt.Printf("orphan=%s\n", awaitGone(orphan, h.share()))
	reaps := h.awaitReaps(orphan, 1)
	fmt.Printf("orphan-reaps=%d\n", reaps)
	return nil
}

func (h *helperRun) taskScope(prove bool) error {
	stop, err := h.guard.Serve(func(string, ...any) {})
	if err != nil {
		return err
	}
	defer stop()
	line, _, err := h.guarded(`/usr/bin/setsid /bin/sh -c 'echo "$$"; exec /usr/bin/env -i /bin/sleep 600 >/dev/null' </dev/null &`)
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(line)
	if err != nil || pid <= 1 {
		return fmt.Errorf("the writer did not report its pid: %q", line)
	}
	writer, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer writer.Release()
	defer writer.Kill()
	parent, group, _, err := statOf(pid)
	if err != nil || parent != os.Getpid() || group != pid {
		return fmt.Errorf("process %d did not join the guarded scope in its own group: parent=%d, group=%d, %v", pid, parent, group, err)
	}
	fmt.Println("writer-was-detached=true")
	if prove {
		stop()
		ctx, cancel := context.WithDeadline(context.Background(), h.deadline)
		defer cancel()
		if err := h.guard.EndScope(ctx); err != nil {
			return err
		}
	}
	_, _, _, err = statOf(pid)
	fmt.Printf("writer-ended=%t\n", errors.Is(err, os.ErrNotExist))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (h *helperRun) together() error {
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

func (h *helperRun) retryOnTheShippedTimer() error {
	const missing = "/proc/no-such-directory"
	var failedAt, reapedAt time.Time
	failed := 0
	record := h.guard.passed
	h.guard.passed = func(reaped []int, woke string) {
		h.guard.mu.Lock()
		read := h.guard.proc
		h.guard.proc = "/proc"
		h.guard.mu.Unlock()
		h.mu.Lock()
		if read == missing {
			failed++
			failedAt = time.Now()
		}
		if len(reaped) > 0 {
			reapedAt = time.Now()
		}
		h.mu.Unlock()
		record(reaped, woke)
	}
	h.guard.exits = make(chan os.Signal, 1)
	if err := h.serve(); err != nil {
		return err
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
	if !h.awaitPasses(2) {
		return fmt.Errorf("the start's and the shell's Done passes did not both run within their share of the wait-allocation deadline %s", h.deadline.Format(time.RFC3339Nano))
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		return fmt.Errorf("release the orphan: %w", err)
	}
	if state := awaitZombie(orphan, h.share()); state != "zombie" {
		return fmt.Errorf("the orphan did not become a zombie within its share of the wait-allocation deadline %s; last read: %s", h.deadline.Format(time.RFC3339Nano), state)
	}
	h.guard.mu.Lock()
	h.guard.proc = missing
	h.guard.mu.Unlock()
	h.guard.again <- struct{}{}
	gone := awaitGone(orphan, h.share())
	if gone == "reaped" {
		h.awaitReaps(orphan, 1)
	}
	h.mu.Lock()
	woke, failures, wait := h.reapWake[orphan], failed, reapedAt.Sub(failedAt)
	h.mu.Unlock()
	fmt.Printf("failed-passes=%d\norphan=%s\norphan-wake=%s\nretry-wait=%s\n", failures, gone, woke, wait)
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
	defer func() { _ = cmd.Process.Kill() }()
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	drained := h.guard.KillChildren(ctx)
	left := awaitGone(grandchild, 0)
	if left == "running" {
		_ = syscall.Kill(grandchild, syscall.SIGKILL)
	}
	fmt.Printf("grandchild-parent-was-self=%t drain-failed=%t grandchild=%s\n", parent == os.Getpid(), drained != nil, left)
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

func (h *helperRun) drainWithNoChildrenFile() error {
	proc := h.dir + "/proc"
	if err := os.MkdirAll(proc+"/"+strconv.Itoa(os.Getpid())+"/task/1", 0o700); err != nil {
		return err
	}
	writer := exec.Command("/bin/sleep", "60")
	if err := writer.Start(); err != nil {
		return err
	}
	defer func() { _ = writer.Process.Kill() }()
	go func() { _ = writer.Wait() }()
	if err := os.Mkdir(proc+"/"+strconv.Itoa(writer.Process.Pid), 0o700); err != nil {
		return err
	}
	nonChild := os.Getenv(helperNonChildEnv)
	if _, err := strconv.Atoi(nonChild); err != nil {
		return fmt.Errorf("%s=%q is no pid: the test hands this case a live process that is not the helper's child", helperNonChildEnv, nonChild)
	}
	if err := os.Mkdir(proc+"/"+nonChild, 0o700); err != nil {
		return err
	}
	h.guard.proc = proc
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	drained := h.guard.KillChildren(ctx)
	fmt.Printf("unlisted-writer=%s unlisted-failed=%t\n", awaitGone(writer.Process.Pid, time.Second), drained != nil)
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

func helperCommand(t *testing.T, name string) *exec.Cmd {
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
	return helper
}

func runCase(t *testing.T, name string, env ...string) (map[string]string, string) {
	t.Helper()
	helper := helperCommand(t, name)
	helper.Env = append(helper.Env, env...)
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
	report, out := runCase(t, "orphan")
	if report["orphan-parent-is-self"] != "true" {
		t.Errorf("the orphan's parent is not the process that serves the guard\n%s", out)
	}
	if report["orphan"] != "reaped" || report["orphan-reaps"] != "1" {
		t.Errorf("the orphan is %q and was reaped by %q passes, want reaped by one\n%s", report["orphan"], report["orphan-reaps"], out)
	}
}

func TestTaskScopeEndsDetachedChildAndLeavesUnrelatedProcess(t *testing.T) {
	helper := exec.CommandContext(testwait.Context(t), "/bin/sleep", "600")
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = helper.Process.Kill()
		_ = helper.Wait()
	})
	for _, tc := range []struct {
		name, ended string
	}{
		{"scope-control", "false"},
		{"scope-end", "true"},
	} {
		report, out := runCase(t, tc.name)
		if report["writer-was-detached"] != "true" || report["writer-ended"] != tc.ended {
			t.Fatalf("%s did not observe the expected detached writer state:\n%s", tc.name, out)
		}
		if err := helper.Process.Signal(syscall.Signal(0)); err != nil {
			t.Fatalf("%s stopped an unrelated process: %v", tc.name, err)
		}
	}
}

func TestAGuardedChildAndAnOrphanEndingTogetherAreEachReapedOnce(t *testing.T) {
	report, out := runCase(t, "together")
	if report["together-rounds"] != "20" || report["together-failures"] != "0" {
		t.Errorf("rounds %q, failures %q, want 20 rounds and none failed\n%s", report["together-rounds"], report["together-failures"], out)
	}
}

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

func TestAFailedPassIsTriedAgainByTheShippedTimerAlone(t *testing.T) {
	report, out := runCase(t, "retry-shipped-timer")
	if report["failed-passes"] != "1" {
		t.Errorf("%q passes failed, want exactly the one that would have reaped the orphan\n%s", report["failed-passes"], out)
	}
	if report["orphan"] != "reaped" || report["orphan-wake"] != "retry" {
		t.Errorf("the orphan is %q, reaped by wake %q, want reaped by the pass the shipped retry timer woke\n%s", report["orphan"], report["orphan-wake"], out)
	}
	t.Logf("the retried pass came %s after the failed one\n%s", report["retry-wait"], out)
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

func TestTheDrainFindsTheChildrenOfAThreadWithNoChildrenFile(t *testing.T) {
	nonChild := exec.Command("/bin/sh", "-c", `read -r question && echo "$question"`)
	ask, err := nonChild.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	answers, err := nonChild.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := nonChild.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = nonChild.Process.Kill()
		_ = nonChild.Wait()
	})
	report, out := runCase(t, "drain-with-no-children-file", helperNonChildEnv+"="+strconv.Itoa(nonChild.Process.Pid))
	if report["unlisted-writer"] != "reaped" || report["unlisted-failed"] != "false" {
		t.Errorf("with no children file for a live thread the writer is %q and the drain failed %q, want the writer killed and reaped and no failure\n%s",
			report["unlisted-writer"], report["unlisted-failed"], out)
	}
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(answers).ReadString('\n')
		answer <- line
	}()
	_, asked := io.WriteString(ask, "after-the-drain\n")
	if got := testwait.Receive(t, "the non-child's answer after the drain", answer); asked != nil || got != "after-the-drain\n" {
		t.Errorf("the test's own shell, listed in the fake /proc but not the helper's child, answered %q after the drain (asking it: %v), want %q: the drain killed it\n%s",
			got, asked, "after-the-drain\n", out)
	}
}

func TestTheFallbackVisitsEachProcessOnce(t *testing.T) {
	proc := t.TempDir()
	for _, name := range []string{"41", "42", "self"} {
		if err := os.Mkdir(proc+"/"+name, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(proc)
	if err != nil {
		t.Fatal(err)
	}
	listing := []os.DirEntry{entries[0], entries[0], entries[1], entries[2]}
	var visited []int
	killEachProcessThatIsAChild(listing, func(pid int) error {
		visited = append(visited, pid)
		return nil
	}, func(err error) { t.Fatal(err) })
	if want := []int{41, 42}; !slices.Equal(visited, want) {
		t.Fatalf("processes handed to the child killer = %v, want %v", visited, want)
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

package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const stoppedHelperTraceEnv = "LEGION_TEST_STOPPED_HELPER_TRACE"

const stoppedHelperHoldEnv = "LEGION_TEST_STOPPED_HELPER_HOLD"

const stoppedHelperAnswerSpare = 5 * time.Second

var stoppedHelperRevision string

type stoppedHelperClock struct {
	trace                   string
	start, deadline, cutoff int64
	deadlineAt              time.Time
	margin                  time.Duration
}

func startStoppedHelperClock(t *testing.T) stoppedHelperClock {
	t.Helper()
	trace := os.Getenv(stoppedHelperTraceEnv)
	if trace == "" {
		trace = filepath.Join(t.TempDir(), "trace.jsonl")
	}
	if err := os.WriteFile(trace, nil, 0o600); err != nil {
		t.Fatalf("start the trace %s: %v", trace, err)
	}
	deadline, bounded := t.Deadline()
	timeout := flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration)
	if !bounded || timeout <= 0 {
		t.Fatalf("this test binary runs with no deadline (-test.timeout %s), so it has no cutoff before its deadline to hold the stopped helper's cleanup to", timeout)
	}
	c := stoppedHelperClock{trace: trace, deadlineAt: deadline, deadline: paneusertest.MonotonicOf(deadline), margin: testwait.Margin()}
	c.start = c.deadline - int64(timeout)
	c.cutoff = c.deadline - int64(c.margin)
	t.Cleanup(func() { c.log(t) })
	c.record("binary_timer_started", c.start, map[string]any{"timeout": timeout.String()})
	c.record("binary_deadline", c.deadline, nil)
	c.record("cutoff", c.cutoff, map[string]any{"before_deadline": c.margin.String(), "as": "testwait.Margin"})
	c.recordNamespace("namespace")
	c.record("test_executable", paneusertest.Monotonic(), map[string]any{"revision": stoppedHelperRevision, "go": runtime.Version()})
	return c
}

func (c stoppedHelperClock) record(event string, mono int64, with map[string]any) {
	stoppedHelperRecord(c.trace, event, mono, with)
}

func stoppedHelperRecord(trace, event string, mono int64, with map[string]any) {
	if err := paneusertest.Record(trace, event, mono, with); err != nil {
		fmt.Fprintf(os.Stderr, "the stopped helper's test could not record %s: %v\n", event, err)
	}
}

func (c stoppedHelperClock) recordNamespace(event string) {
	namespace, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		namespace = "unread: " + err.Error()
	}
	visible := 0
	if names, err := stoppedHelperProcNames(); err == nil {
		for _, name := range names {
			if _, err := strconv.Atoi(name); err == nil {
				visible++
			}
		}
	}
	with := map[string]any{"pid_namespace": namespace, "visible_processes": visible}
	if run, wait, err := paneusertest.SchedStat(); err == nil {
		with["run_ns"], with["wait_ns"] = run, wait
	}
	if load, err := os.ReadFile("/proc/loadavg"); err == nil {
		with["loadavg"] = strings.TrimSpace(string(load))
	}
	c.record(event, paneusertest.Monotonic(), with)
}

func (c stoppedHelperClock) hold(t *testing.T) {
	t.Helper()
	release := os.Getenv(stoppedHelperHoldEnv)
	if release == "" {
		return
	}
	c.record("held", paneusertest.Monotonic(), map[string]any{"until": filepath.Base(release)})
	for {
		if _, err := os.Stat(release); err == nil {
			break
		}
		if paneusertest.Monotonic() > c.cutoff {
			t.Fatalf("%s names %s, which did not appear before the cutoff at %s", stoppedHelperHoldEnv, release, c.at(c.cutoff))
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.recordNamespace("released")
}

func stoppedHelperProcNames() ([]string, error) {
	dir, err := os.Open("/proc")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.Readdirnames(-1)
}

func (c stoppedHelperClock) at(mono int64) string {
	return fmt.Sprintf("+%.3fs", time.Duration(mono-c.start).Seconds())
}

func (c stoppedHelperClock) log(t *testing.T) {
	events, err := paneusertest.ReadTrace(c.trace)
	if err != nil {
		t.Errorf("read the trace %s: %v", c.trace, err)
	}
	slices.SortStableFunc(events, func(a, b paneusertest.TraceEvent) int { return cmp.Compare(a.Mono, b.Mono) })
	for _, event := range events {
		with, _ := json.Marshal(event.With)
		t.Logf("trace %s %s pid %d %s", c.at(event.Mono), event.Event, event.PID, with)
	}
}

type stoppedHelperSwitch struct {
	trace, act string
	inner      paneuser.Switch
}

func (s stoppedHelperSwitch) Host(ctx context.Context, op string, request any, answer func(line []byte) error) error {
	deadline, _ := ctx.Deadline()
	stoppedHelperRecord(s.trace, s.act+"_act_host_started", paneusertest.Monotonic(), map[string]any{"op": op, "bound_deadline_mono_ns": paneusertest.MonotonicOf(deadline)})
	stop := context.AfterFunc(ctx, func() {
		cause := context.Cause(ctx)
		with := map[string]any{"cause": fmt.Sprint(cause)}
		var bound *paneuser.BoundError
		if errors.As(cause, &bound) {
			with["bound_op"], with["bound"] = bound.Op, bound.Bound.String()
		}
		stoppedHelperRecord(s.trace, s.act+"_operation_ended", paneusertest.Monotonic(), with)
	})
	err := s.inner.Host(ctx, op, request, answer)
	stop()
	stoppedHelperRecord(s.trace, s.act+"_act_host_returned", paneusertest.Monotonic(), map[string]any{"error": fmt.Sprint(err)})
	return err
}

type stoppedHelperTrace []paneusertest.TraceEvent

func (events stoppedHelperTrace) first(name string) (paneusertest.TraceEvent, bool) {
	for _, event := range events {
		if event.Event == name {
			return event, true
		}
	}
	return paneusertest.TraceEvent{}, false
}

func (events stoppedHelperTrace) store(name string, n int) (paneusertest.TraceEvent, bool) {
	for _, event := range events {
		if count, ok := event.With["n"].(float64); ok && event.Event == name && int(count) == n {
			return event, true
		}
	}
	return paneusertest.TraceEvent{}, false
}

func (c stoppedHelperClock) check(t *testing.T) {
	t.Helper()
	read, err := paneusertest.ReadTrace(c.trace)
	if err != nil {
		t.Fatalf("read the trace %s: %v", c.trace, err)
	}
	events := stoppedHelperTrace(read)
	late := func(what string, event paneusertest.TraceEvent, ok bool) {
		t.Helper()
		switch {
		case !ok:
			t.Errorf("the trace records no event where %s, want one before the cutoff at %s", what, c.at(c.cutoff))
		case event.Mono > c.cutoff:
			t.Errorf("%s at %s, %.3fs after the cutoff at %s (%s before the test binary's deadline at %s)",
				what, c.at(event.Mono), time.Duration(event.Mono-c.cutoff).Seconds(), c.at(c.cutoff), c.margin, c.at(c.deadline))
		}
	}
	took, tookOK := events.store("store_lock_taken", 2)
	late("the second act took the store lock", took, tookOK)
	left, leftOK := events.store("store_lock_released", 2)
	late("the second act let go of the store lock", left, leftOK)
	exited, exitedOK := events.first("stopped_helper_exited")
	late("the stopped helper exited", exited, exitedOK)
	reaped, reapedOK := events.first("stopped_helper_reaped")
	late("the stopped helper was reaped", reaped, reapedOK)
	if missed, ok := events.first("missed_at_cutoff"); ok {
		t.Errorf("at the cutoff %s the store lock was still held, and the second act had not taken it: %v", c.at(missed.Mono), missed.With)
	}

	held, heldOK := events.store("store_lock_taken", 1)
	stopped, stoppedOK := events.first("stopped_helper_stopped")
	expired, expiredOK := events.first("first_operation_ended")
	ended, endedOK := events.first("end_started")
	released, releasedOK := events.store("store_lock_released", 1)
	switch {
	case !heldOK || !stoppedOK || !expiredOK || !endedOK || !releasedOK:
		t.Errorf("the trace records the stopped helper's act taking the store lock %t, the helper stopped %t, its operation ending %t, the end starting %t and the act letting go of the lock %t; want all of them",
			heldOK, stoppedOK, expiredOK, endedOK, releasedOK)
	case expired.With["bound_op"] != paneuser.OpWorkspace || expired.With["bound"] != paneusertest.RowBound.String():
		t.Errorf("the stopped helper's operation ended at %s with %v, want the end of its %s bound of %s", c.at(expired.Mono), expired.With, paneuser.OpWorkspace, paneusertest.RowBound)
	case held.Mono >= expired.Mono || stopped.Mono >= expired.Mono:
		t.Errorf("the stopped helper's act took the store lock at %s and the helper stopped at %s, and its operation ended at %s; want the helper stopped, holding the lock, when its bound passed",
			c.at(held.Mono), c.at(stopped.Mono), c.at(expired.Mono))
	case ended.Mono < expired.Mono || exitedOK && exited.Mono < expired.Mono:
		t.Errorf("the end started at %s and the helper exited at %s, before its operation ended at %s; want both after its bound passed", c.at(ended.Mono), c.at(exited.Mono), c.at(expired.Mono))
	case exitedOK && reapedOK && reaped.Mono < exited.Mono:
		t.Errorf("the stopped helper was reaped at %s, before it exited at %s", c.at(reaped.Mono), c.at(exited.Mono))
	case tookOK && released.Mono > took.Mono:
		t.Errorf("the second act took the store lock at %s, before the stopped helper's act let go of it at %s", c.at(took.Mono), c.at(released.Mono))
	}
	if expiredOK && tookOK {
		t.Logf("from the operation's end at %s to the second act's take of the store lock at %s: %.3fs; the cutoff is %.3fs after the operation's end",
			c.at(expired.Mono), c.at(took.Mono), time.Duration(took.Mono-expired.Mono).Seconds(), time.Duration(c.cutoff-expired.Mono).Seconds())
	}
}

func (c stoppedHelperClock) recordProcPasses() {
	for range 3 {
		for _, style := range []string{"list", "getsid", "stat"} {
			began := paneusertest.Monotonic()
			entries := stoppedHelperProcPass(style)
			c.record("proc_pass", began, map[string]any{"style": style, "entries": entries, "ns": paneusertest.Monotonic() - began})
		}
	}
}

func stoppedHelperProcPass(style string) int {
	names, err := stoppedHelperProcNames()
	if err != nil {
		return 0
	}
	entries := 0
	for _, name := range names {
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 1 {
			continue
		}
		entries++
		switch style {
		case "getsid":
			_, _ = unix.Getsid(pid)
		case "stat":
			_, _ = os.ReadFile("/proc/" + name + "/stat")
		}
	}
	return entries
}

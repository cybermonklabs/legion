//go:build !race

package api

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
)

// A probe, never merged: whether both CPU sources the priority list's bound would judge a read by
// give values on this machine. One is this process's CPU (cputest.Process, getrusage). The other is
// the database backend's own utime and stime, the 14th and 15th fields of its /proc/self/stat,
// which it reads itself through pg_read_file. It also reads /proc/self/schedstat, the source
// #10639 uses now, to show where it is missing. Each line it prints starts with PROBE.
func TestProbeCPUSources(t *testing.T) {
	ctx := context.Background()
	corpus := seedListCorpus(t)
	forced := newForcedPlan(t, corpus.database, "force_custom_plan")
	target := "/api/v1/issues?advances=" + corpus.priorities[0]
	forced.read(t, target)

	read := func(path string) (string, error) {
		var text string
		err := forced.store.Pool.QueryRow(ctx, "select pg_read_file($1)", path).Scan(&text)
		return text, err
	}
	var backendPID int
	if err := forced.store.Pool.QueryRow(ctx, "select pg_backend_pid()").Scan(&backendPID); err != nil {
		t.Fatalf("PROBE pg_backend_pid: %v", err)
	}
	stat, statErr := read("/proc/self/stat")
	schedstat, schedErr := read("/proc/self/schedstat")
	t.Logf("PROBE backend pid %d; /proc/self/stat %q (err %v); /proc/self/schedstat %q (err %v)", backendPID, stat, statErr, schedstat, schedErr)

	// ticks is the backend's utime+stime in clock ticks, and its pid as /proc/self/stat names it.
	ticks := func() (int64, int, error) {
		text, err := read("/proc/self/stat")
		if err != nil {
			return 0, 0, err
		}
		pid, _ := strconv.Atoi(strings.Fields(text)[0])
		after := strings.Fields(text[strings.LastIndexByte(text, ')')+1:])
		utime, err := strconv.ParseInt(after[11], 10, 64)
		if err != nil {
			return 0, pid, err
		}
		stime, err := strconv.ParseInt(after[12], 10, 64)
		return utime + stime, pid, err
	}
	schedNS := func() int64 {
		text, err := read("/proc/self/schedstat")
		if err != nil || len(strings.Fields(text)) == 0 {
			return -1
		}
		ns, _ := strconv.ParseInt(strings.Fields(text)[0], 10, 64)
		return ns
	}

	// The process source moves under work of this process's own.
	before := cputest.Process()
	deadline := time.Now().Add(100 * time.Millisecond)
	for spin := 0; time.Now().Before(deadline); spin++ {
		_ = spin * spin
	}
	t.Logf("PROBE process CPU %s at start; a 100 ms spin moved it %s", before, cputest.Process()-before)

	var processTotal, backendTotal time.Duration
	var schedTotal int64
	const reads = 30
	for i := range reads {
		process := cputest.Process()
		backend, pid, err := ticks()
		if err != nil {
			t.Fatalf("PROBE /proc/self/stat utime+stime unreadable: %v", err)
		}
		sched := schedNS()
		began := time.Now()
		forced.read(t, target)
		wall := time.Since(began)
		processDelta := cputest.Process() - process
		backendAfter, _, err := ticks()
		if err != nil {
			t.Fatalf("PROBE /proc/self/stat utime+stime unreadable: %v", err)
		}
		backendDelta := time.Duration(backendAfter-backend) * 10 * time.Millisecond
		schedDelta := int64(-1)
		if sched >= 0 {
			schedDelta = schedNS() - sched
		}
		processTotal += processDelta
		backendTotal += backendDelta
		if schedDelta > 0 {
			schedTotal += schedDelta
		}
		t.Logf("PROBE read %d: wall %s; process CPU %s; backend stat pid %d, utime+stime %d ticks (%s); backend schedstat %d ns",
			i, wall.Round(time.Microsecond), processDelta.Round(time.Microsecond), pid, backendAfter-backend, backendDelta, schedDelta)
	}
	t.Logf("PROBE over %d reads: process CPU %s a read, backend stat %s a read, backend schedstat %s a read",
		reads, (processTotal / reads).Round(time.Microsecond), (backendTotal / reads).Round(time.Microsecond), (time.Duration(schedTotal) / reads).Round(time.Microsecond))
}

//go:build catchupload

package loadrun

import (
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// TestFullServedProcess is the server of TestFullServed that runs as a program of its own, and does nothing in an ordinary
// run. An empty server is hardly larger than the copy that starts it, so this one holds more.
func TestFullServedProcess(t *testing.T) {
	path := os.Getenv("FULL_SERVED")
	if path == "" {
		return
	}
	held := make([]byte, 256<<20)
	for i := 0; i < len(held); i += os.Getpagesize() {
		held[i] = 1
	}
	nothing := func() {}
	opts := must(natsserver.ConfigureOptions(flag.NewFlagSet("nats-server", flag.ContinueOnError), []string{"-c", path}, nothing, nothing, nothing))
	opts.NoSigs, opts.NoLog = true, true
	server := must(natsserver.NewServer(opts))
	server.Start()
	server.WaitForShutdown()
	fmt.Fprintln(os.Stderr, len(held))
}

// TestFullServed has n1 run once as every server of an ordinary run does and once as a program that a copy of the test
// binary starts, which is how a slowed one runs. What is measured, halted and stopped has to be the server each time.
func TestFullServed(t *testing.T) {
	r := fullRulesRun(t)
	logs, roots := t.TempDir(), make([]string, 3)
	for i := range roots {
		roots[i] = t.TempDir()
	}
	r.cluster = startPlainCluster(t, roots, logs, "always")
	sound := func(when string) {
		t.Helper()
		if len(r.missing) != 0 {
			t.Fatalf("%s: without a result are %q", when, r.missing)
		}
	}
	r.judgeMeasured("servers of the test binary")
	sound("servers of the test binary")
	r.c.ServerProcs, r.control = plainServerProcs/2, "control hold: "
	if r.judgeMeasured("servers with too many processors"); len(r.missing) != 3 {
		t.Errorf("servers with too many processors count beside a fault: without a result are %q", r.missing)
	}
	r.c.ServerProcs, r.control, r.missing = plainServerProcs, "", nil

	// The exec's keep the process that the copy has started.
	program := filepath.Join(t.TempDir(), "nats-server")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nexec env FULL_SERVED=\"$2\" '"+os.Args[0]+"' '-test.run=^TestFullServedProcess$' -test.timeout=0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.cluster.further = map[int][]string{0: {"PLAIN_SERVER_BINARY=" + program}}
	again := func() *plainProcess {
		r.cluster.startMember(t, 0)
		return r.cluster.running()[0]
	}
	r.cluster.running()[0].stop(t)
	served := again()
	r.judgeMeasured("a program of its own")
	sound("a program of its own")

	copied := &plainProcess{name: served.name, cmd: served.cmd, ended: served.ended}
	r.cluster.takeIn(0, copied)
	if r.judgeMeasured("the copy that has started it"); len(r.missing) != 1 {
		t.Errorf("the copy counts as the server: without a result are %q", r.missing)
	}
	r.cluster.takeIn(0, served)
	r.c.Halted, r.missing = 2*time.Second, nil
	if r.halt(copied); len(r.missing) != 1 {
		t.Errorf("a halt of the copy counts as one of the server: without a result are %q", r.missing)
	}
	r.missing = nil

	answers := func(within time.Duration) bool {
		for until := time.Now().Add(within); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
			var said struct{}
			if fullMonitored(r.cluster.monitor[0], "/varz", &said) == nil {
				return true
			}
		}
		return false
	}
	r.halt(served)
	sound("a halt")
	if !answers(20 * time.Second) {
		t.Fatal("n1 does not go on after its halt")
	}

	r.c.Halted = time.Hour
	r.halt(served)
	sound("a halt before a stop")
	served.stop(t)

	served = again()
	served.signal(t, syscall.SIGKILL)
	select {
	case <-served.ended:
	case <-time.After(20 * time.Second):
		t.Fatal("the copy goes on although its server is killed")
	}
	if answers(time.Second) {
		t.Error("n1 answers after its kill")
	}
}

// TestFullJudgeEveryServer gives n1 one minute at the limit of its processors and one below it, n2 two quiet ones, and has
// n3 use nothing at all.
func TestFullJudgeEveryServer(t *testing.T) {
	from := time.Unix(1_000_000, 0)
	for _, row := range []struct {
		procs  int
		uses   [2]float64
		bounds bool
		broken int
	}{
		{2, [2]float64{1.9, 1.5}, false, 0},
		{5, [2]float64{4.6, 1.5}, true, 1},
	} {
		r := fullRulesRun(t)
		r.c.ServerProcs = row.procs
		cpu := [3]float64{1, 1, 1}
		for second := range 121 {
			r.samples = append(r.samples, plainSample{at: fullSeconds(from, float64(second)), cpu: cpu, resident: [3]uint64{1 << 30, 1 << 30, 1 << 30}})
			cpu[0] += row.uses[min(second/60, 1)]
			cpu[1] += 0.5
		}
		r.judgeEveryServer("1", "rules", from, fullSeconds(from, 120), 3.5, 0.7)
		if len(r.missing) != 1 || !strings.Contains(r.missing[0], "n3 used 0.000") {
			t.Errorf("of %d processors: without a result are %q", row.procs, r.missing)
		}
		if broken := r.brokenBounds(); len(broken) != row.broken {
			t.Errorf("of %d processors: broken are %q", row.procs, broken)
		}
		for i, want := range []float64{1, 0} {
			name := plainMember(i)
			limit := slices.IndexFunc(r.checks, func(check plainCheck) bool { return strings.Contains(check.What, "minutes in which "+name+" used") })
			worst := slices.IndexFunc(r.checks, func(check plainCheck) bool {
				return strings.HasSuffix(check.What, "processors of "+name+" in its worst minute")
			})
			if limit < 0 || worst < 0 {
				t.Fatalf("%s has no line of its own: %+v", name, r.checks)
			}
			if r.checks[limit].Got != want || r.checks[worst].Judged != row.bounds {
				t.Errorf("of %d processors: %+v and %+v, want %g minutes at the limit and a bound: %t", row.procs, r.checks[limit], r.checks[worst], want, row.bounds)
			}
		}
	}
}

// TestFullReportDisks has n1 begin anew after half the time, so that each of its numbers falls.
func TestFullReportDisks(t *testing.T) {
	r := fullRulesRun(t)
	from := time.Unix(1_000_000, 0)
	for i, own := range []fullOwn{{5e6, 1e6, 10, 100}, {9e6, 3e6, 12, 300}, {1e6, 0, 1, 5}, {4e6, 2e6, 3, 105}} {
		at := fullSeconds(from, float64(i))
		r.currentRows().row("disk-own", at, "rules", "n1", own.read, own.written, own.faults, own.calls)
		r.currentRows().row("disks", at, "rules", "n1", 10*i, 1e6*i, 0)
	}
	r.reportDisks("1", "rules", from, fullSeconds(from, 10))
	for what, want := range map[string]float64{
		"rules: read by n1 from its disk":                                          0.8,
		"rules: major faults of n1":                                                5,
		"rules: calls of n1 to write to anything":                                  30.5,
		"rules: written by n1, while its disk wrote 0.3 MB a second for everybody": 0.4,
	} {
		i := slices.IndexFunc(r.checks, func(check plainCheck) bool { return check.What == what })
		if i < 0 || math.Abs(r.checks[i].Got-want) > 1e-6 {
			t.Errorf("%s is to be %g: %+v", what, want, r.checks)
		}
	}
}

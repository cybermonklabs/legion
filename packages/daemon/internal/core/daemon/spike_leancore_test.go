//go:build leancore && cgo

package daemon_test

// The lean-core spike (throwaway): the composed step daemon.StepWorkflow answered by the
// Lean-compiled Daemon.stepWorkflow (leanstep), driven on its own answers, over the inputs
// TestWorkflowStepAgreesWithLean compares; and the time per step of each.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/daemon/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/leanstep"
	"golang.org/x/sys/unix"
)

func jsonRoundTrip(t testing.TB, s daemon.WorkflowState) daemon.WorkflowState {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var out daemon.WorkflowState
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

type spikeRun struct {
	name  string
	l     daemon.Limits
	start daemon.WorkflowState
	evs   []daemon.WorkflowEvent
}

// spikeRuns are TestWorkflowStepAgreesWithLean's fixed runs and its 48 fixed seeds, then
// SPIKE_EXTRA_SEEDS more seeds after them.
func spikeRuns(t testing.TB) []spikeRun {
	var runs []spikeRun
	add := func(name string, l daemon.Limits, s daemon.WorkflowState, evs []daemon.WorkflowEvent) {
		runs = append(runs, spikeRun{name, l, s, evs})
	}
	l, s, evs := wfFaultRun()
	add("the planted faults' run", l, s, evs)
	l, s, evs = wfRunAgainRun()
	add("a fail with no step before it runs again", l, s, evs)
	l, s, evs = wfStartPointRun(false)
	add("busy start work point", l, s, evs)
	l, s, evs = wfStartPointRun(true)
	add("free start work point", l, s, evs)
	seeds := uint64(wfSeedCount)
	if v := os.Getenv("SPIKE_EXTRA_SEEDS"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		seeds += n
	}
	for seed := wfSeedBase; seed < wfSeedBase+seeds; seed++ {
		l, s, evs := generateWorkflow(seed)
		add(fmt.Sprintf("seed %d", seed), l, s, evs)
	}
	return runs
}

// strictDiff is the first path where a and b differ, telling a nil list from an empty one.
func strictDiff(path string, a, b reflect.Value) (string, bool) {
	switch a.Kind() {
	case reflect.Struct:
		for i := range a.NumField() {
			if d, ok := strictDiff(path+"."+a.Type().Field(i).Name, a.Field(i), b.Field(i)); ok {
				return d, true
			}
		}
	case reflect.Slice:
		if a.IsNil() != b.IsNil() && a.Len() == 0 && b.Len() == 0 {
			return fmt.Sprintf("%s: Go %s, Lean %s", path, nilOrEmpty(a), nilOrEmpty(b)), true
		}
		if a.Len() != b.Len() {
			return fmt.Sprintf("%s: length Go %d, Lean %d", path, a.Len(), b.Len()), true
		}
		for i := range a.Len() {
			if d, ok := strictDiff(fmt.Sprintf("%s[%d]", path, i), a.Index(i), b.Index(i)); ok {
				return d, true
			}
		}
	case reflect.Map, reflect.Pointer, reflect.Interface:
		if !reflect.DeepEqual(a.Interface(), b.Interface()) {
			return path + ": differs", true
		}
	default:
		if !a.Equal(b) {
			return fmt.Sprintf("%s: Go %#v, Lean %#v", path, a, b), true
		}
	}
	return "", false
}

func nilOrEmpty(v reflect.Value) string {
	if v.IsNil() {
		return "nil"
	}
	return "empty"
}

// stripPath drops the indices of a strictDiff path, so the same field of different elements counts once.
func stripPath(d string) string {
	field, _, _ := strings.Cut(d, ":")
	var b strings.Builder
	depth := 0
	for _, r := range field {
		switch {
		case r == '[':
			depth++
		case r == ']':
			depth--
		case depth == 0:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// TestSpikeLeanCoreAgrees drives each run twice: on daemon.StepWorkflow, and on the Lean-compiled step
// fed its own decoded answers, as a daemon running the Lean step would. After each event it compares
// the two next states and effects three ways: their leancodec encodings (what the comparison test
// compares), the Go values strictly (nil and empty lists apart), and their JSON (what the runner saves).
func TestSpikeLeanCoreAgrees(t *testing.T) {
	if err := leanstep.Init(); err != nil {
		t.Fatal(err)
	}
	runs := spikeRuns(t)
	// SPIKE_CONTROL plants a fault on the Go side, so the run shows each check can fail: fault (a
	// delivery's close does not reach the table: the encodings must differ) or emptyfornil (empty
	// lists for nil: only the strict and JSON checks may differ).
	goStep := wfStepFunc(daemon.StepWorkflow)
	switch os.Getenv("SPIKE_CONTROL") {
	case "fault":
		goStep = wfDeliveryKeepsEntry
	case "emptyfornil":
		goStep = wfEmptyForNil
	}
	events, encDiffer, strictDiffer, jsonDiffer, runsFailed := 0, 0, 0, 0, 0
	strictFields, jsonFields := map[string]int{}, map[string]int{}
	var firstStrict, firstJSON []string
	for _, run := range runs {
		gs, ls := run.start, run.start
		for i, e := range run.evs {
			// SPIKE_JSON_LOAD saves and loads each chain's state through JSON before each step, as
			// the runner does between applies, so a list the store wrote as [] loads empty, not nil.
			if os.Getenv("SPIKE_JSON_LOAD") != "" {
				gs, ls = jsonRoundTrip(t, gs), jsonRoundTrip(t, ls)
			}
			gNext, gEff := goStep(run.l, gs, e)
			lNext, lEff, err := leanstep.StepWorkflow(run.l, ls, e)
			if err != nil {
				t.Errorf("%s: events[%d]: %v", run.name, i, err)
				runsFailed++
				break
			}
			events++
			goBytes, leanBytes := leancopy.EncodeWorkflowStep(gNext, gEff), leancopy.EncodeWorkflowStep(lNext, lEff)
			if !bytes.Equal(goBytes, leanBytes) {
				encDiffer++
				d, err := stepDiffer(leancopy.DecodeWorkflowStep, "State", goBytes, leanBytes)
				t.Errorf("%s: events[%d] (%s %s): the encodings differ: %v %v", run.name, i, e.Part, wfEventKind(e), d.String(), err)
				runsFailed++
				break
			}
			d, differ := strictDiff("State", reflect.ValueOf(gNext), reflect.ValueOf(lNext))
			if !differ {
				d, differ = strictDiff("effects", reflect.ValueOf(nonNilEffects(gEff)), reflect.ValueOf(nonNilEffects(lEff)))
			}
			if differ {
				strictDiffer++
				strictFields[stripPath(d)]++
				if len(firstStrict) < 5 {
					firstStrict = append(firstStrict, fmt.Sprintf("%s events[%d]: %s", run.name, i, d))
				}
			}
			gj, err1 := json.Marshal(struct {
				S daemon.WorkflowState
				E []daemon.WorkflowEffect
			}{gNext, nonNilEffects(gEff)})
			lj, err2 := json.Marshal(struct {
				S daemon.WorkflowState
				E []daemon.WorkflowEffect
			}{lNext, nonNilEffects(lEff)})
			if err1 != nil || err2 != nil {
				t.Fatalf("json: %v %v", err1, err2)
			}
			if !bytes.Equal(gj, lj) {
				jsonDiffer++
				jsonFields[stripPath(d)]++
				if len(firstJSON) < 3 {
					firstJSON = append(firstJSON, fmt.Sprintf("%s events[%d]: %s", run.name, i, d))
				}
			}
			gs, ls = gNext, lNext
		}
	}
	if os.Getenv("SPIKE_JSON_LOAD") != "" {
		t.Log("each step's input was saved and loaded through JSON")
	}
	t.Logf("runs %d (failed %d), events %d: encodings differ %d, Go values differ strictly %d, JSON differs %d",
		len(runs), runsFailed, events, encDiffer, strictDiffer, jsonDiffer)
	t.Logf("strict differences by field: %v", strictFields)
	t.Logf("JSON differences by field: %v", jsonFields)
	for _, s := range firstStrict {
		t.Logf("strict: %s", s)
	}
	for _, s := range firstJSON {
		t.Logf("json: %s", s)
	}
}

// TestSpikeLeanCoreRefusesGarbage: bytes that do not decode come back as an error, not a crash.
func TestSpikeLeanCoreRefusesGarbage(t *testing.T) {
	l, s, evs := wfFaultRun()
	run, ev := leancopy.EncodeWorkflowRun(l, s), leancopy.EncodeWorkflowEvent(evs[0])
	if _, err := leanstep.StepWorkflowBytes(run, ev); err != nil {
		t.Fatalf("a good step: %v", err)
	}
	for name, c := range map[string][2][]byte{
		"empty run": {nil, ev}, "truncated run": {run[:len(run)/2], ev}, "run with a byte more": {append(slices.Clone(run), 0), ev},
		"empty event": {run, nil}, "truncated event": {run, ev[:len(ev)/2]}, "bad UTF-8": {run, []byte{1, 1, 0xff}},
	} {
		_, err := leanstep.StepWorkflowBytes(c[0], c[1])
		t.Logf("%s: %v", name, err)
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// TestSpikeLeanCoreConcurrent runs every run of spikeRuns at once, one goroutine each, on the Lean
// step and on Go, and compares every step: the runner applies events of different issues at once.
func TestSpikeLeanCoreConcurrent(t *testing.T) {
	if err := leanstep.Init(); err != nil {
		t.Fatal(err)
	}
	runs := spikeRuns(t)
	var wg sync.WaitGroup
	errs := make(chan string, len(runs))
	var steps atomic.Int64
	for _, run := range runs {
		wg.Go(func() {
			gs, ls := run.start, run.start
			for i, e := range run.evs {
				gNext, gEff := daemon.StepWorkflow(run.l, gs, e)
				lNext, lEff, err := leanstep.StepWorkflow(run.l, ls, e)
				if err != nil {
					errs <- fmt.Sprintf("%s events[%d]: %v", run.name, i, err)
					return
				}
				if !bytes.Equal(leancopy.EncodeWorkflowStep(gNext, gEff), leancopy.EncodeWorkflowStep(lNext, lEff)) {
					errs <- fmt.Sprintf("%s events[%d]: the encodings differ", run.name, i)
					return
				}
				steps.Add(1)
				gs, ls = gNext, lNext
			}
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	t.Logf("%d runs at once, %d steps agreed; %s", len(runs), steps.Load(), procStatus())
}

// nonNilEffects treats a nil effect list as empty: StepWorkflow returns nil for no effects, and
// DecodeWorkflowStep reads an empty list as nil, so the list itself is no difference.
func nonNilEffects(f []daemon.WorkflowEffect) []daemon.WorkflowEffect {
	if f == nil {
		return []daemon.WorkflowEffect{}
	}
	return f
}

type spikeSample struct {
	goNs, leanNs, leanBytesNs, encodeNs, decodeNs float64
	runBytes, answerBytes                         int
}

func median(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[len(s)/2]
}

func quantile(xs []float64, q float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	i := int(q * float64(len(s)-1))
	return s[i]
}

// spikeCPU says the timing reads the calling thread's CPU clock (SPIKE_CLOCK=cpu), not the wall
// clock: on a shared box whose load average is several times its CPU count, the wall clock counts
// the time the thread waited for a CPU.
var spikeCPU = os.Getenv("SPIKE_CLOCK") == "cpu"

func spikeNow() int64 {
	if !spikeCPU {
		return time.Now().UnixNano()
	}
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &ts); err != nil {
		panic(err)
	}
	return ts.Nano()
}

func timeIt(reps int, f func()) float64 {
	ts := make([]float64, reps)
	for i := range ts {
		began := spikeNow()
		f()
		ts[i] = float64(spikeNow() - began)
	}
	return median(ts)
}

// TestSpikeLeanCoreTiming times each event of spikeRuns, from the state Go's step reaches before it:
// daemon.StepWorkflow; the Lean step whole (encode, cgo call, decode); the Lean step over bytes alone;
// and the encode and the decode. Each event's time is the median of SPIKE_REPS calls (default 9).
func TestSpikeLeanCoreTiming(t *testing.T) {
	if os.Getenv("SPIKE_TIMING") == "" {
		t.Skip("SPIKE_TIMING unset")
	}
	// The thread CPU clock reads this goroutine's thread only while it stays on it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := leanstep.Init(); err != nil {
		t.Fatal(err)
	}
	reps := 9
	if v := os.Getenv("SPIKE_REPS"); v != "" {
		reps, _ = strconv.Atoi(v)
	}
	runs := spikeRuns(t)
	type input struct {
		l daemon.Limits
		s daemon.WorkflowState
		e daemon.WorkflowEvent
	}
	var inputs []input
	for _, run := range runs {
		s := run.start
		for _, e := range run.evs {
			inputs = append(inputs, input{run.l, s, e})
			s, _ = daemon.StepWorkflow(run.l, s, e)
		}
	}
	// Warm up both paths and the Lean runtime.
	for _, in := range inputs {
		daemon.StepWorkflow(in.l, in.s, in.e)
		if _, _, err := leanstep.StepWorkflow(in.l, in.s, in.e); err != nil {
			t.Fatal(err)
		}
	}
	runtime.GC()
	var samples []spikeSample
	for _, in := range inputs {
		run, ev := leancopy.EncodeWorkflowRun(in.l, in.s), leancopy.EncodeWorkflowEvent(in.e)
		answer, err := leanstep.StepWorkflowBytes(run, ev)
		if err != nil {
			t.Fatal(err)
		}
		var sm spikeSample
		sm.runBytes, sm.answerBytes = len(run), len(answer)
		sm.goNs = timeIt(reps, func() { daemon.StepWorkflow(in.l, in.s, in.e) })
		sm.leanNs = timeIt(reps, func() { leanstep.StepWorkflow(in.l, in.s, in.e) })
		sm.leanBytesNs = timeIt(reps, func() { leanstep.StepWorkflowBytes(run, ev) })
		sm.encodeNs = timeIt(reps, func() { leancopy.EncodeWorkflowRun(in.l, in.s); leancopy.EncodeWorkflowEvent(in.e) })
		sm.decodeNs = timeIt(reps, func() { leancopy.DecodeWorkflowStep(answer) })
		samples = append(samples, sm)
	}
	col := func(f func(spikeSample) float64) []float64 {
		out := make([]float64, len(samples))
		for i, s := range samples {
			out[i] = f(s)
		}
		return out
	}
	report := func(name string, xs []float64) string {
		sum := 0.0
		for _, x := range xs {
			sum += x
		}
		return fmt.Sprintf("| %s | %.1f | %.1f | %.1f | %.1f | %.1f |", name, median(xs)/1000, quantile(xs, 0.9)/1000,
			quantile(xs, 0.99)/1000, quantile(xs, 1)/1000, sum/float64(len(xs))/1000)
	}
	lines := []string{
		fmt.Sprintf("composed step, %d events of %d runs, median of %d calls per event, GOMAXPROCS=%d, clock=%s", len(samples), len(runs), reps,
			runtime.GOMAXPROCS(0), map[bool]string{true: "thread CPU", false: "wall"}[spikeCPU]),
		"| path | median µs | p90 µs | p99 µs | max µs | mean µs |",
		"| --- | --- | --- | --- | --- | --- |",
		report("Go daemon.StepWorkflow", col(func(s spikeSample) float64 { return s.goNs })),
		report("Lean, whole (encode + cgo + decode)", col(func(s spikeSample) float64 { return s.leanNs })),
		report("Lean, cgo call over bytes only", col(func(s spikeSample) float64 { return s.leanBytesNs })),
		report("Go encode of run and event", col(func(s spikeSample) float64 { return s.encodeNs })),
		report("Go decode of the answer", col(func(s spikeSample) float64 { return s.decodeNs })),
		fmt.Sprintf("run bytes: median %.0f, max %.0f; answer bytes: median %.0f, max %.0f",
			median(col(func(s spikeSample) float64 { return float64(s.runBytes) })), quantile(col(func(s spikeSample) float64 { return float64(s.runBytes) }), 1),
			median(col(func(s spikeSample) float64 { return float64(s.answerBytes) })), quantile(col(func(s spikeSample) float64 { return float64(s.answerBytes) }), 1)),
	}
	ratios := make([]float64, len(samples))
	for i, s := range samples {
		ratios[i] = s.leanNs / s.goNs
	}
	lines = append(lines, fmt.Sprintf("Lean whole / Go per event: median %.2fx, p90 %.2fx, p99 %.2fx", median(ratios), quantile(ratios, 0.9), quantile(ratios, 0.99)))
	for _, l := range lines {
		t.Log(l)
	}
	if out := os.Getenv("SPIKE_OUT"); out != "" {
		if err := os.WriteFile(out, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSpikeDump writes one step's run and event bytes (seed 6532, events[5]) to SPIKE_DUMP, for a
// C-only loop over the exports.
func TestSpikeDump(t *testing.T) {
	dir := os.Getenv("SPIKE_DUMP")
	if dir == "" {
		t.Skip("SPIKE_DUMP unset")
	}
	l, s, evs := generateWorkflow(wfSeedBase)
	for _, e := range evs[:5] {
		s, _ = daemon.StepWorkflow(l, s, e)
	}
	if err := os.WriteFile(dir+"/run.bin", leancopy.EncodeWorkflowRun(l, s), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/ev.bin", leancopy.EncodeWorkflowEvent(evs[5]), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSpikeLeanCoreMemory steps every event of spikeRuns SPIKE_MEM_ROUNDS times (default 20) on the
// path SPIKE_MODE names (go or lean) and logs the process's resident set: the caller compares the two
// modes' peak (VmHWM) from the same binary.
func TestSpikeLeanCoreMemory(t *testing.T) {
	mode := os.Getenv("SPIKE_MODE")
	if mode == "" {
		t.Skip("SPIKE_MODE unset")
	}
	rounds := 20
	if v := os.Getenv("SPIKE_MEM_ROUNDS"); v != "" {
		rounds, _ = strconv.Atoi(v)
	}
	runs := spikeRuns(t)
	t.Logf("before: %s", procStatus())
	if mode != "go" && mode != "leanlink" {
		if err := leanstep.Init(); err != nil {
			t.Fatal(err)
		}
		t.Logf("after Lean init: %s", procStatus())
	}
	steps := 0
	for round := range rounds {
		for _, run := range runs {
			s := run.start
			for _, e := range run.evs {
				switch mode {
				case "go":
					s, _ = daemon.StepWorkflow(run.l, s, e)
				case "leanlink":
					// The comparison tests' harness: a handle per step on leanlink's one Lean thread.
					h, err := leancopy.Workflow.Load(leancopy.EncodeWorkflowRun(run.l, s))
					if err != nil {
						t.Fatal(err)
					}
					out, err := h.Step(leancopy.EncodeWorkflowEvent(e))
					h.Close()
					if err != nil {
						t.Fatal(err)
					}
					if s, _, err = leancopy.DecodeWorkflowStep(out); err != nil {
						t.Fatal(err)
					}
				case "leanbytes":
					// The cgo call alone, the state advanced by Go.
					if _, err := leanstep.StepWorkflowBytes(leancopy.EncodeWorkflowRun(run.l, s), leancopy.EncodeWorkflowEvent(e)); err != nil {
						t.Fatal(err)
					}
					s, _ = daemon.StepWorkflow(run.l, s, e)
				default:
					next, _, err := leanstep.StepWorkflow(run.l, s, e)
					if err != nil {
						t.Fatal(err)
					}
					s = next
				}
				steps++
			}
		}
		if round == 0 || round == rounds/2 || round == rounds-1 {
			t.Logf("after round %d (%d steps): %s", round+1, steps, procStatus())
		}
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	t.Logf("mode %s: %d steps; %s; Go heap in use %d KiB, total Go allocated %d MiB", mode, steps, procStatus(),
		ms.HeapInuse/1024, ms.TotalAlloc/(1<<20))
}

func procStatus() string {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err.Error()
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "VmRSS") || strings.HasPrefix(line, "VmHWM") || strings.HasPrefix(line, "Threads") {
			out = append(out, strings.Join(strings.Fields(line), " "))
		}
	}
	return strings.Join(out, ", ")
}

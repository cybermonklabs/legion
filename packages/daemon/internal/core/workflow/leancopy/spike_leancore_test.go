//go:build leancopy && leancore && cgo

package leancopy_test

// The lean-core spike (throwaway): workflow.Step answered by the Lean-compiled Workflow.step
// (leanstep.StepIssue), driven on its own answers, over TestStepAgreesWithLean's fixed cases and
// fixed seeds; and the time per step of each.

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
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/leanstep"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
	"golang.org/x/sys/unix"
)

type spikeIssueRun struct {
	name   string
	start  workflow.State
	events []workflow.Event
}

func spikeIssueRuns() []spikeIssueRun {
	var runs []spikeIssueRun
	for _, c := range stepCases() {
		runs = append(runs, spikeIssueRun{"case " + c.name, c.start, c.events})
	}
	for seed := stepSeedBase; seed < stepSeedBase+stepSeedCount; seed++ {
		for _, r := range seedRuns(seed) {
			runs = append(runs, spikeIssueRun{fmt.Sprintf("seed %d (%s)", seed, r.family), r.start, r.events})
		}
	}
	return runs
}

func spikeStrict(path string, a, b reflect.Value) (string, bool) {
	switch a.Kind() {
	case reflect.Struct:
		for i := range a.NumField() {
			if d, ok := spikeStrict(path+"."+a.Type().Field(i).Name, a.Field(i), b.Field(i)); ok {
				return d, true
			}
		}
	case reflect.Slice:
		if a.IsNil() != b.IsNil() && a.Len() == 0 && b.Len() == 0 {
			return path + ": nil in one, empty in the other", true
		}
		if a.Len() != b.Len() {
			return fmt.Sprintf("%s: length %d and %d", path, a.Len(), b.Len()), true
		}
		for i := range a.Len() {
			if d, ok := spikeStrict(fmt.Sprintf("%s[%d]", path, i), a.Index(i), b.Index(i)); ok {
				return d, true
			}
		}
	case reflect.Map, reflect.Pointer, reflect.Interface:
		if !reflect.DeepEqual(a.Interface(), b.Interface()) {
			return path + ": differs", true
		}
	default:
		if !a.Equal(b) {
			return fmt.Sprintf("%s: %#v and %#v", path, a, b), true
		}
	}
	return "", false
}

func spikeNonNil(f []workflow.Effect) []workflow.Effect {
	if f == nil {
		return []workflow.Effect{}
	}
	return f
}

// TestSpikeLeanIssueAgrees: SPIKE_CONTROL=fault plants passKeptOnReturn on the Go side.
func TestSpikeLeanIssueAgrees(t *testing.T) {
	if err := leanstep.Init(); err != nil {
		t.Fatal(err)
	}
	goStep := workflow.Step
	if os.Getenv("SPIKE_CONTROL") == "fault" {
		goStep = passKeptOnReturn
	}
	runs := spikeIssueRuns()
	events, encDiffer, strictDiffer, jsonDiffer, failed := 0, 0, 0, 0, 0
	var firstStrict []string
	for _, run := range runs {
		gs, ls := run.start, run.start
		for i, e := range run.events {
			gNext, gEff := goStep(gs, e)
			lNext, lEff, err := leanstep.StepIssue(ls, e)
			if err != nil {
				t.Errorf("%s: events[%d]: %v", run.name, i, err)
				failed++
				break
			}
			events++
			goBytes, leanBytes := leancopy.EncodeStep(gNext, gEff), leancopy.EncodeStep(lNext, lEff)
			if !bytes.Equal(goBytes, leanBytes) {
				encDiffer++
				failed++
				d, err := differ(goBytes, leanBytes)
				if failed <= 5 {
					t.Errorf("%s: events[%d] (%s): the encodings differ: %v %v", run.name, i, e.Kind, d.String(), err)
				}
				break
			}
			d, ok := spikeStrict("State", reflect.ValueOf(gNext), reflect.ValueOf(lNext))
			if !ok {
				d, ok = spikeStrict("effects", reflect.ValueOf(spikeNonNil(gEff)), reflect.ValueOf(spikeNonNil(lEff)))
			}
			if ok {
				strictDiffer++
				if len(firstStrict) < 5 {
					firstStrict = append(firstStrict, fmt.Sprintf("%s events[%d]: %s", run.name, i, d))
				}
			}
			gj, _ := json.Marshal([]any{gNext, spikeNonNil(gEff)})
			lj, _ := json.Marshal([]any{lNext, spikeNonNil(lEff)})
			if !bytes.Equal(gj, lj) {
				jsonDiffer++
			}
			gs, ls = gNext, lNext
		}
	}
	t.Logf("runs %d (failed %d), events %d: encodings differ %d, Go values differ strictly %d, JSON differs %d",
		len(runs), failed, events, encDiffer, strictDiffer, jsonDiffer)
	for _, s := range firstStrict {
		t.Logf("strict: %s", s)
	}
}

func spikeMedian(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[len(s)/2]
}

func spikeQuantile(xs []float64, q float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[int(q*float64(len(s)-1))]
}

// spikeClockCPU: SPIKE_CLOCK=cpu reads the thread's CPU clock instead of the wall clock.
var spikeClockCPU = os.Getenv("SPIKE_CLOCK") == "cpu"

func spikeClock() int64 {
	if !spikeClockCPU {
		return time.Now().UnixNano()
	}
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &ts); err != nil {
		panic(err)
	}
	return ts.Nano()
}

func spikeTime(reps int, f func()) float64 {
	ts := make([]float64, reps)
	for i := range ts {
		began := spikeClock()
		f()
		ts[i] = float64(spikeClock() - began)
	}
	return spikeMedian(ts)
}

func TestSpikeLeanIssueTiming(t *testing.T) {
	if os.Getenv("SPIKE_TIMING") == "" {
		t.Skip("SPIKE_TIMING unset")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := leanstep.Init(); err != nil {
		t.Fatal(err)
	}
	reps := 9
	if v := os.Getenv("SPIKE_REPS"); v != "" {
		reps, _ = strconv.Atoi(v)
	}
	type input struct {
		s workflow.State
		e workflow.Event
	}
	var inputs []input
	runs := spikeIssueRuns()
	for _, run := range runs {
		s := run.start
		for _, e := range run.events {
			inputs = append(inputs, input{s, e})
			s, _ = workflow.Step(s, e)
		}
	}
	for _, in := range inputs {
		workflow.Step(in.s, in.e)
		if _, _, err := leanstep.StepIssue(in.s, in.e); err != nil {
			t.Fatal(err)
		}
	}
	goNs, leanNs, bytesNs, stateBytes := make([]float64, len(inputs)), make([]float64, len(inputs)), make([]float64, len(inputs)), make([]float64, len(inputs))
	for i, in := range inputs {
		st, ev := leancopy.EncodeState(in.s), leancopy.EncodeEvent(in.e)
		stateBytes[i] = float64(len(st))
		goNs[i] = spikeTime(reps, func() { workflow.Step(in.s, in.e) })
		leanNs[i] = spikeTime(reps, func() { leanstep.StepIssue(in.s, in.e) })
		bytesNs[i] = spikeTime(reps, func() { leanstep.StepIssueBytes(st, ev) })
	}
	row := func(name string, xs []float64) string {
		sum := 0.0
		for _, x := range xs {
			sum += x
		}
		return fmt.Sprintf("| %s | %.1f | %.1f | %.1f | %.1f | %.1f |", name, spikeMedian(xs)/1000, spikeQuantile(xs, 0.9)/1000,
			spikeQuantile(xs, 0.99)/1000, spikeQuantile(xs, 1)/1000, sum/float64(len(xs))/1000)
	}
	ratios := make([]float64, len(inputs))
	for i := range inputs {
		ratios[i] = leanNs[i] / goNs[i]
	}
	lines := []string{
		fmt.Sprintf("per-issue step, %d events of %d runs, median of %d calls per event", len(inputs), len(runs), reps),
		"| path | median µs | p90 µs | p99 µs | max µs | mean µs |",
		"| --- | --- | --- | --- | --- | --- |",
		row("Go workflow.Step", goNs),
		row("Lean, whole (encode + cgo + decode)", leanNs),
		row("Lean, cgo call over bytes only", bytesNs),
		fmt.Sprintf("state bytes: median %.0f, max %.0f", spikeMedian(stateBytes), spikeQuantile(stateBytes, 1)),
		fmt.Sprintf("Lean whole / Go per event: median %.2fx, p90 %.2fx, p99 %.2fx", spikeMedian(ratios), spikeQuantile(ratios, 0.9), spikeQuantile(ratios, 0.99)),
	}
	for _, l := range lines {
		t.Log(l)
	}
	if out := os.Getenv("SPIKE_OUT"); out != "" {
		if err := os.WriteFile(out, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

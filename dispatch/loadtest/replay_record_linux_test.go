package main

import (
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	pinnedGeneratorDispatchPID = "LOADTEST_TEST_PINNED_GENERATOR_DISPATCH_PID"
	pinnedGeneratorRecord      = "LOADTEST_TEST_PINNED_GENERATOR_RECORD"
)

func TestAPinnedGeneratorMeasuresSaturationAgainstDispatchsCPUs(t *testing.T) {
	if pid := os.Getenv(pinnedGeneratorDispatchPID); pid != "" {
		writePinnedGeneratorRecord(t, pid, os.Getenv(pinnedGeneratorRecord))
		return
	}
	t.Parallel()
	var own unix.CPUSet
	if err := unix.SchedGetaffinity(os.Getpid(), &own); err != nil {
		t.Fatal(err)
	}
	if own.Count() < 2 {
		t.Skipf("a generator on fewer CPUs than Dispatch takes 2 CPUs, and this process may run on %d", own.Count())
	}
	first := 0
	for !own.IsSet(first) {
		first++
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "record.json")
	generator := exec.CommandContext(t.Context(), "taskset", "-c", strconv.Itoa(first), self, "-test.run=^"+t.Name()+"$", "-test.count=1")
	generator.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(),
		pinnedGeneratorDispatchPID + "=" + strconv.Itoa(os.Getpid()),
		pinnedGeneratorRecord + "=" + out,
	}
	if said, err := generator.CombinedOutput(); err != nil {
		t.Fatalf("the pinned generator: %v\n%s", err, said)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		GeneratorCPUs int          `json:"generator_cpus"`
		Replay        replayRecord `json:"replay"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	if got.GeneratorCPUs != 1 {
		t.Fatalf("the generator counts %d CPUs of its own, want the 1 that taskset gave it", got.GeneratorCPUs)
	}
	if got.Replay.SaturationCores != float64(own.Count()) || got.Replay.Saturated {
		t.Fatalf("Dispatch at 1 core, on %d CPUs of its own: measured against %v cores from %s, saturated %v %v; want %d and not saturated",
			own.Count(), got.Replay.SaturationCores, got.Replay.SaturationCoresFrom, got.Replay.Saturated, got.Replay.SaturatedReasons, own.Count())
	}
}

func writePinnedGeneratorRecord(t *testing.T, dispatchPID, out string) {
	pid, err := strconv.Atoi(dispatchPID)
	if err != nil {
		t.Fatal(err)
	}
	rr := &replayRun{
		setup: &replaySetup{opt: replayOptions{rate: 1}},
		pid:   pid,
		meta:  replayMetaRecord{Inputs: replayInputs{GOMAXPROCS: math.MaxInt32}},
	}
	start := time.Unix(1_700_000_000, 0)
	var ss []sample
	for i := range 20 {
		ss = append(ss, sample{At: start.Add(time.Duration(i) * time.Second), CPUTicks: map[string]float64{"dispatch": float64(i) * clkTck}, InWindow: true})
	}
	record, err := json.Marshal(map[string]any{"generator_cpus": runtime.NumCPU(), "replay": rr.record(ss, 20)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, record, 0o600); err != nil {
		t.Fatal(err)
	}
}

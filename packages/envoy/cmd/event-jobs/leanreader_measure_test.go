package main

// Measurement only (never merged): the phases of the toolchain import test on the build service,
// in its old shape (both toolchains in one part) and in the repaired shape (one toolchain per
// part). Each test fails at its end so that CI prints its log.

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestLeanReaderMeasureBefore1(t *testing.T)    { measureBefore(t) }
func TestLeanReaderMeasureBefore2(t *testing.T)    { measureBefore(t) }
func TestLeanReaderMeasureBefore3(t *testing.T)    { measureBefore(t) }
func TestLeanReaderMeasureMatching1(t *testing.T)  { measureMatching(t) }
func TestLeanReaderMeasureMatching2(t *testing.T)  { measureMatching(t) }
func TestLeanReaderMeasureMatching3(t *testing.T)  { measureMatching(t) }
func TestLeanReaderMeasureDifferent1(t *testing.T) { measureDifferent(t) }
func TestLeanReaderMeasureDifferent2(t *testing.T) { measureDifferent(t) }
func TestLeanReaderMeasureDifferent3(t *testing.T) { measureDifferent(t) }

func measureStart(t *testing.T) time.Time {
	begun := time.Now()
	if deadline, bounded := t.Deadline(); bounded {
		t.Logf("budget: %.2f s to the test binary's deadline; each Lean process ends %.2f s before it (CleanupShare), so %.2f s for Lean",
			time.Until(deadline).Seconds(), testwait.CleanupShare().Seconds(), (time.Until(deadline) - testwait.CleanupShare()).Seconds())
	}
	measureCgroup(t, "at start")
	t.Cleanup(func() {
		measureCgroup(t, "at end")
		t.Errorf("measurement only: this failure makes CI print the log (%.2f s in the test)", time.Since(begun).Seconds())
	})
	return begun
}

func measurePhase(t *testing.T, begun time.Time, name string, run func()) {
	t.Helper()
	start := time.Now()
	defer func() {
		t.Logf("phase %s: %.2f s, ended %.2f s into the test", name, time.Since(start).Seconds(), time.Since(begun).Seconds())
	}()
	run()
}

func measureCgroup(t *testing.T, when string) {
	t.Helper()
	var parts []string
	for _, name := range []string{"cpu.max", "memory.max", "memory.peak", "memory.events", "io.stat"} {
		data, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", name))
		if err != nil {
			parts = append(parts, name+"=UNKNOWN")
			continue
		}
		parts = append(parts, name+"=["+strings.Join(strings.Fields(string(data)), " ")+"]")
	}
	t.Logf("cgroup %s: NumCPU=%d %s", when, runtime.NumCPU(), strings.Join(parts, " "))
}

// measureBefore is TestLeanReaderToolchainImport as it was on main at d2752e0d, with its phases timed.
func measureBefore(t *testing.T) {
	begun := measureStart(t)
	r24 := readerToolchain(t, "LEAN_READER_R24")
	r26 := readerToolchain(t, "LEAN_READER_R26")
	var project, leanPath string
	measurePhase(t, begun, "stage", func() {
		project = stageLeanFixture(t, "ImportedSorryAxTerm")
		const r26Pin = "theorem-labs/lean4:v4.36-r26-507b0038b9\n"
		if err := os.WriteFile(filepath.Join(project, "lean-toolchain"), []byte(r26Pin), 0o600); err != nil {
			t.Fatal(err)
		}
		leanPath = filepath.Join(project, ".lake", "build", "lib", "lean")
		if err := os.MkdirAll(leanPath, 0o700); err != nil {
			t.Fatal(err)
		}
	})
	measurePhase(t, begun, "r26_compile", func() {
		build := fixtureLeanCommand(t, r26, project, r26, "-o", filepath.Join(leanPath, "Helpers.olean"), "Helpers.lean")
		if output, err := build.CombinedOutput(); err != nil {
			t.Fatalf("compile the r26 import: %v\n%s", err, output)
		}
	})
	t.Run("MatchingToolchain", func(t *testing.T) {
		var got readerAnswer
		measurePhase(t, begun, "r26_reader", func() { got = runLeanReader(t, r26, project, readerWitness) })
		assertLeanOracleAnswer(t, got, r26ImportAnswer)
	})
	t.Run("DifferentToolchain", func(t *testing.T) {
		measureDifferentToolchain(t, begun, r24, project, leanPath)
	})
}

func measureMatching(t *testing.T) {
	begun := measureStart(t)
	r26 := readerToolchain(t, "LEAN_READER_R26")
	var project string
	measurePhase(t, begun, "stage", func() { project, _ = stageR26Import(t) })
	var got readerAnswer
	measurePhase(t, begun, "r26_reader", func() { got = runLeanReader(t, r26, project, readerWitness) })
	assertLeanOracleAnswer(t, got, r26ImportAnswer)
}

func measureDifferent(t *testing.T) {
	begun := measureStart(t)
	r24 := readerToolchain(t, "LEAN_READER_R24")
	var project, leanPath string
	measurePhase(t, begun, "stage", func() { project, leanPath = stageR26Import(t) })
	measureDifferentToolchain(t, begun, r24, project, leanPath)
}

func measureDifferentToolchain(t *testing.T, begun time.Time, r24, project, leanPath string) {
	var output []byte
	var err error
	var exitCode int
	measurePhase(t, begun, "r24_compile", func() {
		cmd := fixtureLeanCommand(t, r24, project, r24, readerWitness)
		cmd.Env = append(cmd.Env, "LEAN_PATH="+leanPath)
		output, err = cmd.CombinedOutput()
		exitCode = -1
		if cmd.ProcessState != nil {
			exitCode = cmd.ProcessState.ExitCode()
		}
	})
	var got readerAnswer
	measurePhase(t, begun, "r24_reader", func() { got = runLeanReader(t, r24, project, readerWitness) })
	if err != nil {
		if exitCode != 1 || !bytes.Contains(output, []byte("incompatible header")) {
			t.Fatalf("r24 compiler did not report a toolchain mismatch: %v\n%s", err, output)
		}
		if got.HeaderErrors == 0 {
			t.Errorf("r24 reader accepted an import that the r24 compiler refused: %s", output)
		}
		return
	}
	assertLeanOracleAnswer(t, got, r26ImportAnswer)
}

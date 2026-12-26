package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fixtureControl struct {
	Mode  string
	Trace string
}

type fixtureInvocation struct {
	Command   string
	Temporary string
	Args      []string
}

func init() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "build", "list", "test":
			os.Exit(actionrunnerChild(os.Args[1:]))
		}
	}
}

func actionrunnerChild(args []string) int {
	var control fixtureControl
	if args[0] == "build" {
		if strings.HasPrefix(args[len(args)-1], "fixture-sdk-fail:") {
			control.Mode = "sdk-fail"
			control.Trace = strings.TrimPrefix(args[len(args)-1], "fixture-sdk-fail:")
		} else {
			control.Trace = strings.TrimPrefix(args[len(args)-1], "fixture-sdk-ok:")
		}
	} else {
		raw, err := os.ReadFile("control.json")
		if err != nil || json.Unmarshal(raw, &control) != nil {
			return 91
		}
		if raw, err := os.ReadFile("source.go"); err != nil || string(raw) != "package fixture\n" {
			return 92
		}
	}
	tmp := os.Getenv("TMPDIR")
	trace, err := os.OpenFile(control.Trace, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 93
	}
	err = json.NewEncoder(trace).Encode(fixtureInvocation{Command: args[0], Temporary: tmp, Args: args})
	closeErr := trace.Close()
	if err != nil || closeErr != nil {
		return 94
	}
	for _, cache := range []string{"cache", "modcache", "gopath"} {
		dir := filepath.Join(tmp, cache)
		if os.MkdirAll(dir, 0o700) != nil || os.WriteFile(filepath.Join(dir, "retained"), []byte("cache-fixture"), 0o600) != nil {
			return 95
		}
	}
	if args[0] == "list" {
		if control.Mode == "list-fail" {
			return 23
		}
		if control.Mode != "list-empty" {
			fmt.Fprintln(os.Stdout, "example.test/fixture example.test")
		}
		return 0
	}
	if control.Mode == "compile-fail" || control.Mode == "compile-delete-fail" {
		if control.Mode == "compile-delete-fail" {
			if os.RemoveAll(filepath.Join(tmp, "cache")) != nil {
				return 96
			}
		}
		if control.Mode == "compile-fail" {
			<-time.NewTimer(600 * time.Millisecond).C
		}
		return 29
	}
	if control.Mode == "sdk-fail" {
		return 31
	}
	for i, arg := range args {
		if arg == "-o" && i+1 < len(args) {
			if os.WriteFile(args[i+1], []byte("fixture-output"), 0o600) != nil {
				return 97
			}
			return 0
		}
	}
	return 98
}

func TestCoverageRunPreservesSuccessAndCleanup(t *testing.T) {
	args, trace, out, _ := coverageFixture(t, "ok")
	err, diagnostic := captureRun(t, args)
	if err != nil {
		t.Fatal(err)
	}
	if diagnostic != "" {
		t.Fatalf("successful coverage emitted %d diagnostic bytes", len(diagnostic))
	}
	if raw, err := os.ReadFile(out); err != nil || string(raw) != "fixture-output" {
		t.Fatalf("output = %q, %v", raw, err)
	}
	invocations := readFixtureTrace(t, trace)
	if len(invocations) != 2 || invocations[0].Command != "list" || invocations[1].Command != "test" {
		t.Fatalf("invocations = %+v", invocations)
	}
	var coverpkg bool
	for _, arg := range invocations[1].Args {
		if arg == "-coverpkg=example.test/fixture" {
			coverpkg = true
		}
		if arg == "-work" {
			t.Fatal("coverage retained Go work data")
		}
	}
	if !coverpkg {
		t.Fatalf("compile args = %q", invocations[1].Args)
	}
	assertRemoved(t, invocations[0].Temporary)
}

func TestCoverageRunObservesFailuresBeforeCleanup(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		code     int
		children int
	}{
		{mode: "list-fail", code: 23, children: 1},
		{mode: "compile-fail", code: 29, children: 2},
		{mode: "compile-delete-fail", code: 29, children: 2},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			args, trace, out, _ := coverageFixture(t, tc.mode)
			err, diagnostic := captureRun(t, args)
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != tc.code {
				t.Fatalf("child error = %v, want exit %d", err, tc.code)
			}
			assertFailureReport(t, diagnostic)
			invocations := readFixtureTrace(t, trace)
			if len(invocations) != tc.children {
				t.Fatalf("children = %d, want %d", len(invocations), tc.children)
			}
			if got := reportTemporary(t, diagnostic); got != invocations[0].Temporary {
				t.Fatalf("reported temporary = %q, child used %q", got, invocations[0].Temporary)
			}
			if measurementsAvailable(t, diagnostic) {
				src := reportSubtotal(t, diagnostic, "src")
				if src.files != 2 || src.logicalBytes <= 16 {
					t.Fatalf("remaining staged sources = %+v", src)
				}
				cache := reportSubtotal(t, diagnostic, "cache")
				if tc.mode == "compile-delete-fail" {
					if cache.files != 0 {
						t.Fatalf("child-deleted cache still reported: %+v", cache)
					}
				} else if cache.files != 1 || cache.logicalBytes != 13 {
					t.Fatalf("remaining cache = %+v", cache)
				}
				if tc.mode == "compile-fail" {
					if attempts := reportSamplingAttempts(t, diagnostic); attempts < 2 || attempts > 14400 {
						t.Fatalf("live child sampling attempts = %d", attempts)
					}
				}
			}
			assertRemoved(t, invocations[0].Temporary)
			if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed child left output: %v", err)
			}
		})
	}
}

func TestCoverageRunObservesStagingFailure(t *testing.T) {
	args, trace, _, dir := coverageFixture(t, "ok")
	missing := filepath.Join(dir, "missing.go")
	mapping, err := os.OpenFile(args[9], os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := fmt.Fprintf(mapping, "%s\tpkg/missing.go\n", missing)
	closeErr := mapping.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("mapping write: %v, close: %v", writeErr, closeErr)
	}
	err, diagnostic := captureRun(t, args)
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) || pathErr.Path != missing || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging error = %v", err)
	}
	assertFailureReport(t, diagnostic)
	if measurementsAvailable(t, diagnostic) {
		if src := reportSubtotal(t, diagnostic, "src"); src.files != 2 {
			t.Fatalf("partially staged sources = %+v", src)
		}
	}
	assertRemoved(t, reportTemporary(t, diagnostic))
	if _, err := os.Stat(trace); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging failure launched a child: %v", err)
	}
}

func TestCoverageRunPreservesListResultErrors(t *testing.T) {
	for _, mode := range []string{"list-empty", "modules-write-fail"} {
		t.Run(mode, func(t *testing.T) {
			args, trace, _, dir := coverageFixture(t, mode)
			if mode == "modules-write-fail" {
				args[8] = filepath.Join(dir, "missing-parent", "modules")
			}
			err, diagnostic := captureRun(t, args)
			if err == nil {
				t.Fatal("list result failure returned success")
			}
			if mode == "modules-write-fail" && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("modules write error = %v", err)
			}
			if invocations := readFixtureTrace(t, trace); len(invocations) != 1 || invocations[0].Command != "list" {
				t.Fatalf("list result error launched compile: %+v", invocations)
			}
			assertFailureReport(t, diagnostic)
			assertRemoved(t, reportTemporary(t, diagnostic))
		})
	}
}

func TestSDKRunHasNoCoverageDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		mode string
		code int
	}{{"ok", 0}, {"fail", 31}} {
		t.Run(tc.mode, func(t *testing.T) {
			dir := t.TempDir()
			setFixtureTemp(t, dir)
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			trace := filepath.Join(dir, "trace")
			args := []string{"sdk", executable, dir, filepath.Join(dir, "out"), "fixture-sdk-" + tc.mode + ":" + trace}
			err, diagnostic := captureRun(t, args)
			if tc.code == 0 && err != nil {
				t.Fatal(err)
			}
			if tc.code != 0 {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != tc.code {
					t.Fatalf("SDK error = %v", err)
				}
			}
			if diagnostic != "" {
				t.Fatalf("SDK emitted coverage diagnostics: %q", diagnostic)
			}
			invocations := readFixtureTrace(t, trace)
			if len(invocations) != 1 || invocations[0].Command != "build" {
				t.Fatalf("SDK invocations = %+v", invocations)
			}
			assertRemoved(t, invocations[0].Temporary)
		})
	}
}

func TestRunRejectsInvalidModeWithoutDiagnostics(t *testing.T) {
	if err, diagnostic := captureRun(t, []string{"wrong"}); err == nil || diagnostic != "" {
		t.Fatalf("invalid input: err = %v, diagnostic = %q", err, diagnostic)
	}
}

func coverageFixture(t *testing.T, mode string) ([]string, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	setFixtureTemp(t, dir)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(dir, "trace")
	control, err := json.Marshal(fixtureControl{Mode: mode, Trace: trace})
	if err != nil {
		t.Fatal(err)
	}
	controlPath := filepath.Join(dir, "control.json")
	sourcePath := filepath.Join(dir, "source.go")
	listPath := filepath.Join(dir, "sources")
	for path, content := range map[string][]byte{
		controlPath: control,
		sourcePath:  []byte("package fixture\n"),
		listPath:    []byte(controlPath + "\tpkg/control.json\n" + sourcePath + "\tpkg/source.go\n"),
	} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "out")
	return []string{"coverage", executable, dir, out, "pkg", dir, "atomic", "unused", filepath.Join(dir, "modules"), listPath}, trace, out, dir
}

func setFixtureTemp(t *testing.T, dir string) {
	t.Helper()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, dir)
	}
}

func captureRun(t *testing.T, args []string) (error, string) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr-")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = old }()
	t.Setenv("ACTIONRUNNER_FIXTURE_SECRET", "fixture-secret https://credentials.example/")
	started := time.Now()
	runErr := run(args)
	t.Logf("fixture elapsed: %s", time.Since(started))
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(io.LimitReader(f, 16385))
	if err != nil {
		t.Fatal(err)
	}
	return runErr, string(raw)
}

func readFixtureTrace(t *testing.T, path string) []fixtureInvocation {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var invocations []fixtureInvocation
	decoder := json.NewDecoder(f)
	for {
		var invocation fixtureInvocation
		if err := decoder.Decode(&invocation); errors.Is(err, io.EOF) {
			return invocations
		} else if err != nil {
			t.Fatal(err)
		}
		invocations = append(invocations, invocation)
	}
}

func reportTemporary(t *testing.T, report string) string {
	t.Helper()
	for line := range strings.Lines(report) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "temporary_tree="); ok {
			path, err := strconv.Unquote(value)
			if err != nil {
				t.Fatal(err)
			}
			return path
		}
	}
	t.Fatal("failure report has no temporary-tree identity")
	return ""
}

func assertFailureReport(t *testing.T, report string) {
	t.Helper()
	if len(report) == 0 || len(report) > 8192 {
		t.Fatalf("failure diagnostic size = %d", len(report))
	}
	if strings.Contains(report, "fixture-secret") || strings.Contains(report, "https://credentials.example/") {
		t.Fatal("diagnostics exposed fixture contents or inherited input")
	}
}

func measurementsAvailable(t *testing.T, report string) bool {
	t.Helper()
	root, err := openDiagnosticRoot(t.TempDir())
	if root != nil {
		root.Close()
	}
	if errors.Is(err, errFilesystemUnavailable) {
		if !strings.Contains(report, "samples unavailable") || !strings.Contains(report, "incomplete=unavailable") {
			t.Fatalf("fallback did not report unavailable measurements: %q", report)
		}
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}

func assertRemoved(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary tree %q remains: %v", path, err)
	}
}

func reportSubtotal(t *testing.T, report, name string) treeSubtotal {
	t.Helper()
	prefix := "remaining_subtotal=" + name + " nested=true "
	for line := range strings.Lines(report) {
		if tail, ok := strings.CutPrefix(line, prefix); ok {
			var total treeSubtotal
			if _, err := fmt.Sscanf(tail, "entries=%d files=%d directories=%d logical_file_bytes=%d allocated_bytes=%d", &total.entries, &total.files, &total.directories, &total.logicalBytes, &total.allocatedBytes); err != nil {
				t.Fatal(err)
			}
			return total
		}
	}
	t.Fatalf("no remaining subtotal for %q", name)
	return treeSubtotal{}
}

func reportSamplingAttempts(t *testing.T, report string) int {
	t.Helper()
	for line := range strings.Lines(report) {
		if strings.HasPrefix(line, "samples attempts=") {
			var attempts int
			if _, err := fmt.Sscanf(line, "samples attempts=%d", &attempts); err != nil {
				t.Fatal(err)
			}
			return attempts
		}
	}
	t.Fatal("no live sample counters")
	return 0
}

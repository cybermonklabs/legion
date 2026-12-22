//go:build unix

package cmdtest

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

const (
	// buildPathsEnv names the file TestBuildChild appends each path it was handed to.
	buildPathsEnv = "CMDTEST_BUILD_PATHS"
	// goLogEnv names the file the go stand-in (goStandIn) appends each build it is asked for to,
	// goRealEnv the go it then runs, and goFailOnceEnv a file whose presence makes it fail the next
	// build, once, removing the file.
	goLogEnv      = "CMDTEST_GO_LOG"
	goRealEnv     = "CMDTEST_GO_REAL"
	goFailOnceEnv = "CMDTEST_GO_FAIL_ONCE"
)

func TestPrebuiltCommandSelection(t *testing.T) {
	// Not parallel: it uses t.Setenv to change process-wide build settings.
	root := t.TempDir()
	t.Setenv("TEST_SRCDIR", root)
	t.Setenv("ENVOY_TEST_BINARIES", `{"command":"envoy-listener","binaries":[{"flags":[],"path":"_main/default"},{"flags":["-ldflags","-X main.flag=1"],"path":"_main/variant"}]}`)
	t.Setenv("ENVOY_TEST_GO_OVERLAY", "")

	for _, row := range []struct {
		command Command
		want    string
	}{
		{Command{Name: "envoy-listener"}, filepath.Join(root, "_main/default")},
		{Command{Name: "envoy-listener", Flags: []string{"-ldflags", "-X main.flag=1"}}, filepath.Join(root, "_main/variant")},
		// Dir and Target say where the host go finds the package; the manifest names the binary.
		{Command{Name: "envoy-listener", Dir: "other"}, filepath.Join(root, "_main/default")},
		{Command{Name: "envoy-listener", Target: "./other"}, filepath.Join(root, "_main/default")},
	} {
		got, configured, err := prebuiltCommand(row.command)
		if err != nil || !configured || got != row.want {
			t.Errorf("prebuiltCommand(%+v) = %q, %t, %v; want %q", row.command, got, configured, err, row.want)
		}
	}
	for _, command := range []Command{
		{Name: "envoy-listener", Flags: []string{"-ldflags", "-X main.flag=2"}},
		{Name: "another-command"},
		{Name: "envoy-listener", Env: []string{"X=1"}},
	} {
		if _, configured, err := prebuiltCommand(command); !configured || err == nil {
			t.Errorf("prebuiltCommand(%+v): configured %t, error %v; want refusal", command, configured, err)
		}
	}
	t.Setenv("ENVOY_TEST_GO_OVERLAY", "changed.json")
	if _, configured, err := prebuiltCommand(Command{Name: "envoy-listener"}); !configured || err == nil {
		t.Errorf("prebuiltCommand with an overlay: configured %t, error %v; want refusal", configured, err)
	}
	t.Setenv("ENVOY_TEST_GO_OVERLAY", "")
	t.Setenv("ENVOY_TEST_BINARIES", `{"command":"envoy-listener","binaries":[{"flags":[],"path":"../outside"}]}`)
	if _, configured, err := prebuiltCommand(Command{Name: "envoy-listener"}); !configured || err == nil {
		t.Errorf("prebuiltCommand with an outside path: configured %t, error %v; want refusal", configured, err)
	}
}

func TestPrebuiltCommandManifestNamesTheCommand(t *testing.T) {
	// Not parallel: it uses t.Setenv to change process-wide build settings.
	root := t.TempDir()
	t.Setenv("TEST_SRCDIR", root)
	t.Setenv("ENVOY_TEST_BINARIES", `{"command":"another-command","binaries":[{"flags":[],"path":"_main/other"}]}`)
	t.Setenv("ENVOY_TEST_GO_OVERLAY", "")

	got, configured, err := prebuiltCommand(Command{Name: "another-command"})
	if want := filepath.Join(root, "_main/other"); err != nil || !configured || got != want {
		t.Fatalf("prebuiltCommand(another-command) = %q, %t, %v; want %q", got, configured, err, want)
	}
	if _, configured, err := prebuiltCommand(Command{Name: "envoy-listener"}); !configured || err == nil {
		t.Errorf("prebuiltCommand for an undeclared command: configured %t, error %v; want refusal", configured, err)
	}
	for _, raw := range []string{`{`, `{"binaries":[{"flags":[],"path":"_main/other"}]}`} {
		t.Setenv("ENVOY_TEST_BINARIES", raw)
		if _, configured, err := prebuiltCommand(Command{}); !configured || err == nil {
			t.Errorf("prebuiltCommand with manifest %q: configured %t, error %v; want refusal", raw, configured, err)
		}
	}
}

// TestPrebuiltCommandManifestOfSeveralCommands: ENVOY_TEST_BINARIES may be an array of entries,
// one per command, and each command's binaries are found by its name. A command the array does
// not name is refused, as is an array that names a command twice or has an entry with no command.
func TestPrebuiltCommandManifestOfSeveralCommands(t *testing.T) {
	// Not parallel: it uses t.Setenv to change process-wide build settings.
	root := t.TempDir()
	t.Setenv("TEST_SRCDIR", root)
	t.Setenv("ENVOY_TEST_GO_OVERLAY", "")
	t.Setenv("ENVOY_TEST_BINARIES", ` [{"command":"first","binaries":[{"flags":[],"path":"_main/first"},{"flags":["-tags","x"],"path":"_main/first_x"}]},
		{"command":"second","binaries":[{"flags":[],"path":"_main/second"}]}]`)

	for _, row := range []struct {
		command Command
		want    string
	}{
		{Command{Name: "first"}, filepath.Join(root, "_main/first")},
		{Command{Name: "first", Flags: []string{"-tags", "x"}}, filepath.Join(root, "_main/first_x")},
		{Command{Name: "second"}, filepath.Join(root, "_main/second")},
	} {
		got, configured, err := prebuiltCommand(row.command)
		if err != nil || !configured || got != row.want {
			t.Errorf("prebuiltCommand(%+v) = %q, %t, %v; want %q", row.command, got, configured, err, row.want)
		}
	}
	for _, row := range []struct {
		command Command
		want    string
	}{
		{Command{Name: "third"}, `no declared binaries for command "third"`},
		{Command{Name: "second", Flags: []string{"-tags", "x"}}, "no declared binary for second"},
	} {
		if _, configured, err := prebuiltCommand(row.command); !configured || err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("prebuiltCommand(%+v): configured %t, error %v; want a refusal saying %q", row.command, configured, err, row.want)
		}
	}
	for _, row := range []struct{ raw, want string }{
		{`[]`, `no declared binaries for command "first"`},
		{`[{"command":"first","binaries":[]},{"command":"first","binaries":[]}]`, `names command "first" more than once`},
		{`[{"command":"first","binaries":[]},{"binaries":[]}]`, "an entry that names no command"},
		{`[{"command":"first","binaries":[]},null]`, "an entry that names no command"},
		{`[{"command":"first"`, "parse ENVOY_TEST_BINARIES"},
	} {
		t.Setenv("ENVOY_TEST_BINARIES", row.raw)
		if _, configured, err := prebuiltCommand(Command{Name: "first"}); !configured || err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("manifest %q: configured %t, error %v; want a refusal saying %q", row.raw, configured, err, row.want)
		}
	}
}

func TestPrebuiltCommandKeepsFlagBoundaries(t *testing.T) {
	// Not parallel: it uses t.Setenv to change process-wide build settings.
	t.Setenv("TEST_SRCDIR", t.TempDir())
	t.Setenv("ENVOY_TEST_BINARIES", `{"command":"example","binaries":[{"flags":[],"path":"_main/default"},{"flags":["-ldflags","-X main.flag=1"],"path":"_main/variant"}]}`)
	t.Setenv("ENVOY_TEST_GO_OVERLAY", "")

	for _, flags := range [][]string{nil, {}, {"-ldflags", "-X main.flag=1"}} {
		if _, configured, err := prebuiltCommand(Command{Name: "example", Flags: flags}); !configured || err != nil {
			t.Errorf("declared flags %q: configured %t, error %v; want a declared binary", flags, configured, err)
		}
	}
	for _, flags := range [][]string{{""}, {"-ldflags\n-X main.flag=1"}} {
		if _, configured, err := prebuiltCommand(Command{Name: "example", Flags: flags}); !configured || err == nil {
			t.Errorf("undeclared flags %q: configured %t, error %v; want refusal", flags, configured, err)
		}
	}
	t.Setenv("ENVOY_TEST_BINARIES", `{"command":"example","binaries":[{"flags":[],"path":"_main/first"},{"flags":[],"path":"_main/second"}]}`)
	if _, configured, err := prebuiltCommand(Command{Name: "example"}); !configured || err == nil {
		t.Errorf("duplicate declared flags: configured %t, error %v; want refusal", configured, err)
	}
	for _, raw := range []string{
		`{"command":"example","binaries":[{"path":"_main/first"}]}`,
		`{"command":"example","binaries":[{"flags":null,"path":"_main/first"}]}`,
	} {
		t.Setenv("ENVOY_TEST_BINARIES", raw)
		if _, configured, err := prebuiltCommand(Command{Name: "example"}); !configured || err == nil {
			t.Errorf("manifest %q with no flag list: configured %t, error %v; want refusal", raw, configured, err)
		}
	}
	t.Setenv("ENVOY_TEST_BINARIES", `{"command":"example","binaries":[{"flags":[null],"path":"_main/first"}]}`)
	if _, configured, err := prebuiltCommand(Command{Name: "example", Flags: []string{""}}); !configured || err == nil {
		t.Errorf("null flag element: configured %t, error %v; want refusal", configured, err)
	}
}

func TestPrebuiltCommandDoesNotLogEnvironmentValues(t *testing.T) {
	// Not parallel: it uses t.Setenv to change process-wide build settings.
	t.Setenv("ENVOY_TEST_BINARIES", `{"command":"example","binaries":[]}`)
	const value = "private-test-environment-value"
	_, configured, err := prebuiltCommand(Command{Name: "example", Env: []string{"TOKEN=" + value}})
	if !configured || err == nil {
		t.Fatalf("configured %t, error %v; want refusal", configured, err)
	}
	if strings.Contains(err.Error(), value) {
		t.Fatal("the refusal exposes an environment value")
	}
}

const prebuiltRefusalChildEnv = "CMDTEST_PREBUILT_REFUSAL_CHILD"

func TestPrebuiltRefusalChild(t *testing.T) {
	t.Parallel()
	if os.Getenv(prebuiltRefusalChildEnv) == "" {
		t.Skip("subprocess of the prebuilt refusal control")
	}
	c := Command{Name: "example", Flags: []string{"-unsupported"}}
	StartBuild(c)()
	BuildCommand(t, c)
	t.Fatal("the undeclared build unexpectedly succeeded")
}

func TestPrebuiltRefusalsDoNotRunHostGo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	goPath := filepath.Join(dir, "go")
	if err := testexec.WriteFile(goPath, []byte("#!/bin/sh\nprintf 'called\\n' > \"$CMDTEST_PREBUILT_MARKER\"\nexit 97\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, manifest, errorText string
		configured, wantGo        bool
	}{
		{name: "unconfigured control", wantGo: true},
		{name: "empty manifest", configured: true, errorText: "parse ENVOY_TEST_BINARIES"},
		{name: "unknown flags", configured: true, manifest: `{"command":"example","binaries":[{"flags":[],"path":"_main/example"}]}`, errorText: "no declared binary"},
		{name: "array without the command", configured: true, manifest: `[{"command":"other","binaries":[{"flags":["-unsupported"],"path":"_main/other"}]}]`, errorText: `no declared binaries for command "example"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "go-called")
			cmd := exec.Command(os.Args[0], "-test.run=^TestPrebuiltRefusalChild$", "-test.v", "-test.count=1")
			for _, entry := range os.Environ() {
				key, _, _ := strings.Cut(entry, "=")
				switch key {
				case "PATH", "ENVOY_TEST_BINARIES", "ENVOY_TEST_GO_OVERLAY", "TEST_SRCDIR", "TEST_WORKSPACE", "TEST_TARGET", buildChildEnv, prebuiltRefusalChildEnv, "CMDTEST_PREBUILT_MARKER":
					continue
				}
				cmd.Env = append(cmd.Env, entry)
			}
			cmd.Env = append(cmd.Env,
				"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
				buildChildEnv+"=main",
				prebuiltRefusalChildEnv+"=1",
				"CMDTEST_PREBUILT_MARKER="+marker,
			)
			if row.configured {
				cmd.Env = append(cmd.Env, "ENVOY_TEST_BINARIES="+row.manifest)
			}
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("child error %v; want test failure:\n%s", err, out)
			}
			got, readErr := os.ReadFile(marker)
			if row.wantGo {
				if readErr != nil || string(got) != "called\n" {
					t.Fatalf("host-go control: marker %q, error %v; want called:\n%s", got, readErr, out)
				}
			} else if !errors.Is(readErr, os.ErrNotExist) {
				t.Fatalf("configured refusal ran host go or could not read marker: %q, %v\n%s", got, readErr, out)
			}
			if row.errorText != "" && !strings.Contains(string(out), row.errorText) {
				t.Fatalf("child did not report %q:\n%s", row.errorText, out)
			}
		})
	}
}

// TestBuildChild is the test the build rows' processes run: two subtests, each a test of its own,
// each asking BuildCommand for hello, running it, and appending the path it was handed to
// buildPathsEnv's file. It is skipped where buildChildEnv is unset.
func TestBuildChild(t *testing.T) {
	t.Parallel()
	if os.Getenv(buildChildEnv) == "" {
		t.Skip("subprocess of the build rows")
	}
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			c := Command{Name: "hello", Dir: filepath.Join("testdata", "hello")}
			binary := BuildCommand(t, c)
			if out, err := exec.Command(binary).Output(); err != nil || string(out) != "hello\n" {
				t.Fatalf("%s printed %q (%v); want hello", binary, out, err)
			}
			f, err := os.OpenFile(os.Getenv(buildPathsEnv), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString(binary + "\n"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// buildRun is what one run of a build row's process left: the paths its tests were handed, the
// builds the go stand-in was asked for, the process's pid, exit code and output.
type buildRun struct {
	paths, builds []string
	pid, exit     int
	out           string
}

// runBuildChild runs this test binary's TestBuildChild as a process of its own, with mode as
// buildChildEnv, the go stand-in first on PATH, and env added to its environment.
func runBuildChild(t *testing.T, mode string, env ...string) buildRun {
	t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	stand := filepath.Join(dir, "bin")
	if err := os.Mkdir(stand, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(filepath.Join(stand, "go"), []byte(goStandIn), 0o700); err != nil {
		t.Fatal(err)
	}
	paths, log := filepath.Join(dir, "paths"), filepath.Join(dir, "builds")
	cmd := exec.Command(os.Args[0], "-test.run=^TestBuildChild$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), buildChildEnv+"="+mode, buildPathsEnv+"="+paths, goLogEnv+"="+log, goRealEnv+"="+real,
		"PATH="+stand+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	run := buildRun{pid: cmd.Process.Pid, out: string(out)}
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		run.exit = exitErr.ExitCode()
	case err != nil:
		t.Fatalf("run the build row's process: %v", err)
	}
	run.paths, run.builds = readLines(t, paths), readLines(t, log)
	return run
}

// goStandIn is a go that appends each build it is asked for to goLogEnv's file, fails it once
// where goFailOnceEnv's file is there, and otherwise runs goRealEnv's go.
const goStandIn = `#!/bin/sh
if [ "$1" = build ]; then
  echo "$*" >>"$` + goLogEnv + `"
  if [ -n "$` + goFailOnceEnv + `" ] && [ -e "$` + goFailOnceEnv + `" ]; then
    rm -f "$` + goFailOnceEnv + `"
    echo "go stand-in: this build fails, once" >&2
    exit 1
  fi
fi
exec "$` + goRealEnv + `" "$@"
`

// readLines is path's lines, none where it does not exist.
func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	if text := strings.TrimSpace(string(data)); text != "" {
		return strings.Split(text, "\n")
	}
	return nil
}

// requireGone fails t where path is still there.
func requireGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s is still there after its process ended (%v)", path, err)
	}
}

// TestATestProcessUnderMainBuildsEachCommandOnce: under Main, two tests that ask for one build are
// handed one binary, which go built once, in a subdirectory of the process's own directory
// (cmdtest-<pid>-*), and that directory is gone once the process has ended.
func TestATestProcessUnderMainBuildsEachCommandOnce(t *testing.T) {
	t.Parallel()
	run := runBuildChild(t, "main")
	if run.exit != 0 || len(run.paths) != 2 {
		t.Fatalf("the process exited %d with paths %q; want 0 and two:\n%s", run.exit, run.paths, run.out)
	}
	if run.paths[0] != run.paths[1] || len(run.builds) != 1 {
		t.Fatalf("two tests were handed %q after %d builds; want one binary, built once", run.paths, len(run.builds))
	}
	processDir := filepath.Dir(filepath.Dir(run.paths[0]))
	if want := processDirPrefix + strconv.Itoa(run.pid) + "-"; !strings.HasPrefix(filepath.Base(processDir), want) {
		t.Fatalf("the binary is under %s; want a directory named %s*", processDir, want)
	}
	requireGone(t, processDir)
}

// TestAFailedBuildFailsEveryTestThatAsksUnderMain: under Main, a build that fails fails the test
// that asked with go's own output, and every later test that asks for the same build with that
// output too, without building it again.
func TestAFailedBuildFailsEveryTestThatAsksUnderMain(t *testing.T) {
	t.Parallel()
	failOnce := filepath.Join(t.TempDir(), "fail-once")
	if err := os.WriteFile(failOnce, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run := runBuildChild(t, "main", goFailOnceEnv+"="+failOnce)
	if run.exit != 1 || !strings.Contains(run.out, "--- FAIL: TestBuildChild/first") || !strings.Contains(run.out, "--- FAIL: TestBuildChild/second") || strings.Count(run.out, "go stand-in: this build fails, once") != 2 {
		t.Fatalf("the process exited %d; want 1, both tests failing, each with go's output:\n%s", run.exit, run.out)
	}
	if len(run.builds) != 1 || len(run.paths) != 0 {
		t.Fatalf("%d builds, paths %q; want one build and no path", len(run.builds), run.paths)
	}
}

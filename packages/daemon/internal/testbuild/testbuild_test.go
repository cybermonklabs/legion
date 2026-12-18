package testbuild

import (
	"debug/buildinfo"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

func TestBazelBinaryUsesDeclaredRunfile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	relative := filepath.Join("_main", "tools", "dispatch")
	binary := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(binary), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(binary, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	lookup := func(key string) string {
		switch key {
		case "LEGION_TEST_BUILD_BAZEL":
			return "1"
		case "TEST_SRCDIR":
			return root
		case "LEGION_TEST_BUILD_DISPATCH":
			return relative
		default:
			return ""
		}
	}
	got, active, err := bazelBinary("./cmd/dispatch", lookup)
	if err != nil || !active || got != binary {
		t.Fatalf("Bazel binary = %q, %t, %v; want %q, true, nil", got, active, err, binary)
	}
	if _, active, err := bazelBinary("./cmd/listener", lookup); !active || err == nil {
		t.Fatalf("missing listener runfile = active %t, error %v; want a refusal", active, err)
	}
	if _, active, err := bazelBinary("./cmd/dispatch", func(key string) string {
		if key == RootEnv {
			return "/another/checkout"
		}
		return lookup(key)
	}); !active || err == nil {
		t.Fatalf("an alternate checkout under Bazel = active %t, error %v; want a refusal", active, err)
	}
	if _, active, err := bazelBinary("./cmd/dispatch", func(key string) string {
		if key == PrebuiltEnv {
			return "/another/binary-directory"
		}
		return lookup(key)
	}); !active || err == nil {
		t.Fatalf("a prebuilt directory under Bazel = active %t, error %v; want a refusal", active, err)
	}
	if _, active, err := bazelBinary("./cmd/not-declared", lookup); !active || err == nil || !strings.Contains(err.Error(), "not-declared") {
		t.Fatalf("unknown command = active %t, error %v; want a refusal naming it", active, err)
	}
	if _, active, err := bazelBinary("./cmd/dispatch", func(string) string { return "" }); active || err != nil {
		t.Fatalf("plain Go run = active %t, error %v; want the local build path", active, err)
	}
}

func TestBazelBinarySurvivesFixtureGuard(t *testing.T) {
	t.Parallel()
	const child = "LEGION_TEST_BUILD_GUARD_CHILD"
	if os.Getenv(child) == "1" {
		if err := fixtureenv.Guard(); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("LEGION_TESTBUILD_BAZEL") != "" {
			t.Fatal("the guard retained the non-test-input control")
		}
		got, active, err := bazelBinary("./cmd/dispatch", os.Getenv)
		want := filepath.Join(os.Getenv("TEST_SRCDIR"), "_main", "dispatch")
		if err != nil || !active || got != want {
			t.Fatalf("guarded Bazel binary = %q, %t, %v; want %q, true, nil", got, active, err, want)
		}
		return
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "_main"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(filepath.Join(root, "_main", "dispatch"), []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestBazelBinarySurvivesFixtureGuard$")
	cmd.Env = append(os.Environ(),
		child+"=1",
		"LEGION_TEST_BUILD_BAZEL=1",
		"LEGION_TEST_BUILD_DISPATCH=_main/dispatch",
		"LEGION_TESTBUILD_BAZEL=discard",
		"LEGION_E2E_REPO_ROOT=",
		"LEGION_E2E_PREBUILT_ENVOY=",
		"GO_TEST_RUN_FROM_BAZEL=",
		"TEST_SRCDIR="+root,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("guarded subprocess: %v\n%s", err, output)
	}
}

func TestBazelEnvoyBinariesArePlain(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_BUILD_BAZEL") == "" {
		t.Skip("Bazel executable runfiles are not configured")
	}
	for _, tc := range []struct {
		command string
		pkg     string
	}{
		{"./cmd/dispatch", "github.com/sjawhar/envoy/cmd/dispatch"},
		{"./cmd/listener", "github.com/sjawhar/envoy/cmd/listener"},
		{"./cmd/dev-oidc-issuer", "github.com/sjawhar/envoy/cmd/dev-oidc-issuer"},
		{"./internal/testnats/cmd/fixturebuckets", "github.com/sjawhar/envoy/internal/testnats/cmd/fixturebuckets"},
		{"./internal/testnats/cmd/natsd", "github.com/sjawhar/envoy/internal/testnats/cmd/natsd"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			t.Parallel()
			binary, configured, err := bazelBinary(tc.command, os.Getenv)
			if err != nil || !configured {
				t.Fatalf("resolve %s: configured=%t, error=%v", tc.command, configured, err)
			}
			info, err := buildinfo.ReadFile(binary)
			if err != nil {
				t.Fatalf("read build information for %s: %v", binary, err)
			}
			if info.Path != tc.pkg {
				t.Errorf("binary package = %q, want %q", info.Path, tc.pkg)
			}
			for _, setting := range info.Settings {
				if setting.Key == "-race" && setting.Value == "true" {
					t.Errorf("%s was built with the race detector", tc.command)
				}
			}
		})
	}
}

// TestAPrebuiltDispatchIsTakenOnlyAsTheTesthooksBuild builds one empty program twice as a build
// Job's dispatch, without and with -tags testhooks: PrebuiltEnv's untagged dispatch is refused,
// naming the variable and the build command, and the tagged one is taken.
func TestAPrebuiltDispatchIsTakenOnlyAsTheTesthooksBuild(t *testing.T) {
	t.Parallel()
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command on PATH builds the two prebuilt programs")
	}
	source := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(source, []byte("package main\n\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	build := func(flags ...string) string {
		dir := t.TempDir()
		args := append(append([]string{"build"}, flags...), "-o", filepath.Join(dir, "dispatch"), source)
		cmd := exec.CommandContext(t.Context(), goTool, args...)
		cmd.Dir = filepath.Dir(source)
		cmd.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off")
		if os.Getenv("GOCACHE") == "" && os.Getenv("XDG_CACHE_HOME") == "" && os.Getenv("HOME") == "" {
			cmd.Env = append(cmd.Env, "GOCACHE="+t.TempDir())
		}
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, output)
		}
		return dir
	}
	untagged, tagged := build(), build("-tags", "testhooks")
	_, err = prebuiltBinary(untagged, "./cmd/dispatch")
	if err == nil || !strings.Contains(err.Error(), PrebuiltEnv) || !strings.Contains(err.Error(), "go build -tags testhooks") {
		t.Errorf("untagged prebuilt dispatch: error %v, want a refusal naming %s and `go build -tags testhooks`", err, PrebuiltEnv)
	}
	if got, err := prebuiltBinary(tagged, "./cmd/dispatch"); err != nil || got != filepath.Join(tagged, "dispatch") {
		t.Errorf("tagged prebuilt dispatch: %q, %v; want %q taken", got, err, filepath.Join(tagged, "dispatch"))
	}
}

// TestBuiltWithTesthooksReadsTheTagsSetting reads the build settings `go version -m` prints for an
// untagged build, a testhooks build and a build with testhooks among other tags.
func TestBuiltWithTesthooksReadsTheTagsSetting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		settings string
		want     bool
	}{
		{"build\tCGO_ENABLED=0\n", false},
		{"build\t-tags=memory\nbuild\tCGO_ENABLED=0\n", false},
		{"build\t-tags=testhooks\nbuild\tCGO_ENABLED=0\n", true},
		{"build\t-tags=memory,testhooks\n", true},
	} {
		info, err := debug.ParseBuildInfo("go\tgo1.27.3\npath\tgithub.com/sjawhar/envoy/cmd/dispatch\n" + tc.settings)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.settings, err)
		}
		if got := builtWithTesthooks(info); got != tc.want {
			t.Errorf("builtWithTesthooks(%q) = %t, want %t", tc.settings, got, tc.want)
		}
	}
}

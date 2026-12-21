package testbuild

import (
	"debug/buildinfo"
	"os"
	"os/exec"
	"path/filepath"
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
		{"./cmd/merge-window", "github.com/sjawhar/envoy/cmd/merge-window"},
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

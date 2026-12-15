package testbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
	if err := os.WriteFile(binary, []byte("binary"), 0o755); err != nil {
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
	if err := os.WriteFile(filepath.Join(root, "_main", "dispatch"), []byte("binary"), 0o755); err != nil {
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
		"TEST_SRCDIR="+root,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("guarded subprocess: %v\n%s", err, output)
	}
}

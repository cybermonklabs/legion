package testbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testgo"
)

// TestAPrebuiltDispatchIsTakenOnlyAsTheTesthooksBuild builds one empty program twice as a build
// Job's dispatch, without and with -tags testhooks: PrebuiltEnv's untagged dispatch is refused,
// naming the variable and the build command, and the tagged one is taken.
func TestAPrebuiltDispatchIsTakenOnlyAsTheTesthooksBuild(t *testing.T) {
	t.Parallel()
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("find go to build both prebuilt fixtures: %v", err)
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
		if _, err := testgo.Output(cmd); err != nil {
			t.Fatalf("go %s: %v", strings.Join(args, " "), err)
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

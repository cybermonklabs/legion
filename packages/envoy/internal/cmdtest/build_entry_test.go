package cmdtest

import (
	"slices"
	"strings"
	"testing"
)

func useBuildDir(t *testing.T) {
	t.Helper()
	before := builds
	builds = t.TempDir()
	t.Cleanup(func() { builds = before })
}

func TestABuildIsFoundAgainUntilWhatTheGoCommandGetsChanges(t *testing.T) {
	// Not parallel: t.Setenv.
	useBuildDir(t)
	t.Setenv("GOFLAGS", "-tags=before")
	t.Setenv("ENVOY_TEST_GO_OVERLAY", "")
	command := Command{Name: "one", Dir: t.TempDir()}
	given := Command{Name: "two", Dir: command.Dir, Env: []string{"PATH=/go/bin"}}
	find := func() (*builtBinary, []string) {
		t.Helper()
		c, _, binary, err := buildEntry(command)
		if err != nil {
			t.Fatal(err)
		}
		return binary, c.Env
	}
	first, _ := find()
	t.Setenv("DISPATCH_TEST_SLOT_HOLDER", "1")
	t.Setenv("ENVOY_LOG_LEVEL", "debug")
	t.Setenv("CMD_DISPATCH_TEST_RUNS_PROCESSES_AT_ONCE", "1")
	t.Setenv("PWD", "/another/directory")
	again, env := find()
	if again != first {
		t.Error("a setting of Dispatch or Envoy, or the directory of the test, made the program be built again")
	}
	if !slices.Contains(env, "GOFLAGS=-tags=before") {
		t.Errorf("the go command gets no GOFLAGS: %q", env)
	}
	if dirs := slices.DeleteFunc(slices.Clone(env), func(entry string) bool { return !strings.HasPrefix(entry, "PWD=") }); !slices.Equal(dirs, []string{"PWD=" + command.Dir}) {
		t.Errorf("the go command gets %q, want the directory it runs in, %s", dirs, command.Dir)
	}
	for _, entry := range env {
		for _, prefix := range []string{"DISPATCH_", "ENVOY_", "CMD_DISPATCH_"} {
			if strings.HasPrefix(entry, prefix) {
				t.Errorf("the go command gets %s, which does not tell one build from another", entry)
			}
		}
	}
	t.Setenv("ENVOY_TEST_GO_OVERLAY", "/overlay.json")
	overlaid, _ := find()
	if overlaid == first {
		t.Error("a build with an overlay found the program built without it")
	}
	t.Setenv("GOFLAGS", "-tags=other")
	if other, _ := find(); other == overlaid {
		t.Error("a build with other GOFLAGS found the program built before")
	}
	command = given
	before, _ := find()
	t.Setenv("PATH", "/other/bin")
	if other, _ := find(); other == before {
		t.Error("a build by another go than before found the program built before")
	}
}

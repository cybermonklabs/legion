package cmdtest

import (
	"os"
	"path/filepath"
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

func dirOfAGoThatWrites(t *testing.T, text string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/sh\nuntil [ \"$1\" = -o ]; do shift || exit; done\nprintf "+text+" >\"$2\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestABuildIsFoundAgainUntilWhatTheGoCommandGetsChanges(t *testing.T) {
	// Not parallel: t.Setenv.
	useBuildDir(t)
	usual, other := dirOfAGoThatWrites(t, "usual"), dirOfAGoThatWrites(t, "other")
	t.Setenv("PATH", usual)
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
	if tagged, _ := find(); tagged == overlaid {
		t.Error("a build with other GOFLAGS found the program built before")
	}
	command = given
	before, _ := find()
	t.Setenv("PATH", t.TempDir()+string(filepath.ListSeparator)+usual)
	if again, _ := find(); again != before {
		t.Error("a PATH that finds the same go made the program be built again")
	}
	t.Setenv("PATH", other)
	if again, _ := find(); again == before {
		t.Error("a build by another go than before found the program built before")
	}
}

func TestABuildIsMadeByTheGoThatWasFoundWhenItWasAskedFor(t *testing.T) {
	// Not parallel: t.Setenv.
	useBuildDir(t)
	first, later, system := dirOfAGoThatWrites(t, "first"), dirOfAGoThatWrites(t, "later"), os.Getenv("PATH")
	for _, niced := range []bool{false, true} {
		t.Setenv("PATH", first)
		c, _, _, err := buildEntry(Command{Name: "one", Dir: t.TempDir(), Env: []string{"PATH=" + later}})
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", later+string(filepath.ListSeparator)+system)
		path, failure := runBuild(c, "", niced)
		if program, err := os.ReadFile(path); string(program) != "first" {
			t.Errorf("early %t: the program is %q (%v; %s), want the one that the go found first writes", niced, program, err, failure)
		}
	}
}

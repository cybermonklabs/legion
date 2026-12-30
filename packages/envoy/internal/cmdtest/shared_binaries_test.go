package cmdtest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestABuildTakesTheProgramThatTheCallerBuiltFromTheSameSettings(t *testing.T) {
	// Not parallel: t.Setenv.
	dir, path := t.TempDir(), filepath.Join(t.TempDir(), "one")
	if err := os.WriteFile(path, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFLAGS", "-tags=before")
	command := Command{Name: "one", Dir: dir, Flags: []string{"-tags", "a"}}
	named := sharedBinary{Name: "one", Dir: dir, Flags: command.Flags, GoEnv: goSettings(os.Environ()), Path: path}
	list := func(binaries ...sharedBinary) {
		t.Helper()
		raw, err := json.Marshal(binaries)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(sharedBinariesEnv, string(raw))
	}
	taken := func(c Command, overlay string) bool {
		t.Helper()
		c.Env = os.Environ()
		got, err := sharedPath(c, overlay)
		if err != nil {
			t.Fatal(err)
		}
		return got != ""
	}
	code := Run(func() int {
		if taken(command, "") {
			t.Errorf("without %s a build took a program that nobody named", sharedBinariesEnv)
		}
		list(named)
		t.Setenv("DISPATCH_TEST_SLOT_HOLDER", "1")
		if got := BuildCommand(t, command); got != path {
			t.Errorf("the build is %s, want the program that the caller built, %s", got, path)
		}
		for what, other := range map[string]Command{
			"another name":      {Name: "two", Dir: dir, Flags: command.Flags},
			"another directory": {Name: "one", Dir: t.TempDir(), Flags: command.Flags},
			"another target":    {Name: "one", Dir: dir, Target: "./two", Flags: command.Flags},
			"other flags":       {Name: "one", Dir: dir, Flags: []string{"-tags", "b"}},
		} {
			if taken(other, "") {
				t.Errorf("a build with %s took the program", what)
			}
		}
		if taken(command, "/overlay.json") {
			t.Error("a build with an overlay took the program built without it")
		}
		elsewhere := named
		elsewhere.GoEnv = []string{"GOFLAGS=-tags=other"}
		if list(elsewhere); taken(command, "") {
			t.Error("a build took a program that the caller built with other GOFLAGS")
		}
		for what, spoil := range map[string]func(*sharedBinary){
			"no flag list":    func(b *sharedBinary) { b.Flags = nil },
			"no go settings":  func(b *sharedBinary) { b.GoEnv = nil },
			"a relative path": func(b *sharedBinary) { b.Path = "shared_binaries_test.go" },
			"no file":         func(b *sharedBinary) { b.Path = path + ".gone" },
		} {
			wrong := named
			spoil(&wrong)
			list(wrong)
			if got, err := sharedPath(Command{Name: "one", Dir: dir, Flags: command.Flags, Env: os.Environ()}, ""); err == nil {
				t.Errorf("an entry with %s gave the program %q", what, got)
			}
		}
		list(named, named)
		if _, err := sharedPath(Command{Name: "one", Dir: dir, Flags: command.Flags, Env: os.Environ()}, ""); err == nil {
			t.Error("a program named twice was taken")
		}
		list(named)
		t.Setenv("HOME", dir)
		if taken(command, "") {
			t.Error("a build whose HOME, where go keeps settings too, changed after the start took the program")
		}
		return 0
	})
	if code != 0 {
		t.Errorf("the run ended with %d", code)
	}
}

package cmdtest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestABuildTakesTheProgramThatTheCallerBuiltFromTheSameSettings(t *testing.T) {
	// Not parallel: t.Setenv, t.Chdir.
	useBuildDir(t)
	dir, path := t.TempDir(), filepath.Join(t.TempDir(), "one")
	if err := os.WriteFile(path, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	command := func() Command {
		return Command{Name: "one", Dir: dir, Flags: []string{"-tags", "a"}, Env: []string{"HOME=/home/caller", "CC=older", "PATH=/go/bin", "TMPDIR=/tmp/of-the-test", "CC=cc"}, goCommand: "/go/bin/go"}
	}
	named := sharedBinary{
		Name: "one", Dir: dir, Flags: []string{"-tags", "a"}, Path: path,
		Env: map[string]string{"HOME": "/home/caller", "CC": "cc", "PATH": "/go/bin", "TMPDIR": "/tmp/of-the-caller"}, Unread: []string{"TMPDIR"},
	}
	list := func(binaries ...sharedBinary) {
		t.Helper()
		raw, err := json.Marshal(binaries)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(sharedBinariesEnv, string(raw))
	}
	find := func(c Command, overlay string) string {
		t.Helper()
		got, err := sharedPath(c, overlay)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	list(named)
	if got, _ := runBuild(command(), "", false); got == path {
		t.Error("a build took a program that the caller built without the server's stamp")
	}
	stamped := named
	var err error
	if stamped.Flags, err = stampedFlags(named.Flags); err != nil {
		t.Fatal(err)
	}
	list(stamped)
	if got, failure := runBuild(command(), "", false); got != path {
		t.Fatalf("the build is %q (%s), want the program that the caller built, %s", got, failure, path)
	}
	list(named)
	for what, change := range map[string]func(*Command){
		"another name":      func(c *Command) { c.Name = "two" },
		"another directory": func(c *Command) { c.Dir = filepath.Dir(dir) },
		"another target":    func(c *Command) { c.Target = "./two" },
		"other flags":       func(c *Command) { c.Flags = []string{"-tags", "b"} },
		"another value":     func(c *Command) { c.Env = append(c.Env, "HOME=/home/other") },
		"a variable more":   func(c *Command) { c.Env = append(c.Env, "CPATH=/include") },
		"a variable less":   func(c *Command) { c.Env = slices.Delete(c.Env, 0, 1) },
		"another go":        func(c *Command) { c.goCommand = "/other/bin/go" },
	} {
		c := command()
		if change(&c); find(c, "") != "" {
			t.Errorf("a build with %s took the program", what)
		}
	}
	if find(command(), "/overlay.json") != "" {
		t.Error("a build with an overlay took the program built without it")
	}
	unsaid := named
	unsaid.Unread = nil
	if list(unsaid); find(command(), "") != "" {
		t.Error("a build took the program although the entry does not say that TMPDIR may differ")
	}

	t.Chdir(filepath.Dir(path))
	for what, spoil := range map[string]func(*sharedBinary){
		"no flag list":    func(b *sharedBinary) { b.Flags = nil },
		"no environment":  func(b *sharedBinary) { b.Env = nil },
		"a relative path": func(b *sharedBinary) { b.Path = filepath.Base(path) },
		"no file":         func(b *sharedBinary) { b.Path = path + ".gone" },
		"a directory":     func(b *sharedBinary) { b.Path = dir },
	} {
		wrong := named
		spoil(&wrong)
		list(wrong)
		if got, err := sharedPath(command(), ""); err == nil {
			t.Errorf("an entry with %s gave the program %q", what, got)
		}
	}
	list(named, named)
	if got, err := sharedPath(command(), ""); err == nil {
		t.Errorf("a program named twice gave %q", got)
	}
}

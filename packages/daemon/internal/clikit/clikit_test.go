package clikit

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/programfile"
	"github.com/sjawhar/envoy/testexec"
)

func TestSiblingPrefersTheExecutableBesideThisBinary(t *testing.T) {
	// Not parallel: PATH is process-wide.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	self, err = filepath.EvalSymlinks(self)
	if err != nil {
		t.Fatal(err)
	}
	name := "legion-sibling-" + filepath.Base(filepath.Dir(t.TempDir()))
	file := filepath.Join(filepath.Dir(self), name)
	if err := programfile.Write(file, os.O_EXCL, 0700, strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(file) })
	other := filepath.Join(t.TempDir(), name)
	if err := testexec.WriteFile(other, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(other))
	got, err := Sibling(name)
	if err != nil || got != file {
		t.Fatalf("sibling = %q, %v; want %q", got, err, file)
	}
}

func TestSiblingRefusesAnExecutableOnlyOnPath(t *testing.T) {
	// Not parallel: PATH is process-wide.
	dir := t.TempDir()
	name := "legiond-sibling-lookup-fixture"
	path := filepath.Join(dir, name)
	if err := testexec.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	_, err = Sibling(name)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(filepath.Dir(self), name)) {
		t.Fatalf("missing sibling refusal = %v; must not use %s", err, path)
	}
}

func TestSiblingFollowsTheExecutableSymlink(t *testing.T) {
	t.Parallel()
	realDir := t.TempDir()
	self := filepath.Join(realDir, "legion")
	sibling := filepath.Join(realDir, "legiond")
	for _, path := range []string{self, sibling} {
		if err := testexec.WriteFile(path, []byte("#!/bin/sh\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "legion")
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	got, err := siblingOf(link, "legiond")
	if err != nil || got != sibling {
		t.Fatalf("sibling of symlink = %q, %v; want %q", got, err, sibling)
	}
}

func TestExecSiblingPreservesArgumentsEnvironmentAndStreams(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	operator := filepath.Join(dir, "operator")
	if err := os.Link(self, operator); err != nil {
		src, err := os.Open(self)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = src.Close() }()
		if err := programfile.Write(operator, os.O_EXCL, 0700, src); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\nIFS= read -r input\nprintf 'stdin=%s env=%s args=%s|%s\\n' \"$input\" \"$PRESERVED\" \"$1\" \"$2\"\nprintf 'stderr-ok' >&2\n"
	if err := testexec.WriteFile(filepath.Join(dir, "legiond"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(operator, "-test.run=^TestExecSiblingHelper$")
	cmd.Env = append(os.Environ(), "CLIKIT_EXEC_HELPER=1", "PRESERVED=value")
	cmd.Stdin = strings.NewReader("hello\n")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("exec: %v, stderr %q", err, stderr.String())
	}
	if stdout.String() != "stdin=hello env=value args=one|two words\n" || stderr.String() != "stderr-ok" {
		t.Fatalf("stdout=%q, stderr=%q", stdout.String(), stderr.String())
	}
}

func TestExecSiblingHelper(t *testing.T) {
	t.Parallel()
	if os.Getenv("CLIKIT_EXEC_HELPER") == "" {
		return
	}
	if err := ExecSibling("legiond", "one", "two words"); err != nil {
		t.Fatal(err)
	}
}

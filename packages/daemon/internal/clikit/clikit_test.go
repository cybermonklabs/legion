package clikit

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSiblingPrefersTheExecutableBesideThisBinary(t *testing.T) {
	// Not parallel: PATH is process-wide.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(filepath.Dir(self), "legion-sibling-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(file.Name()) })
	if err := file.Chmod(0700); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), filepath.Base(file.Name()))
	if err := os.WriteFile(other, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(other))
	got, err := Sibling(filepath.Base(file.Name()))
	if err != nil || got != file.Name() {
		t.Fatalf("sibling = %q, %v; want %q", got, err, file.Name())
	}
}

func TestSiblingRefusesAnExecutableOnlyOnPath(t *testing.T) {
	// Not parallel: PATH is process-wide.
	dir := t.TempDir()
	name := "legiond-sibling-lookup-fixture"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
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
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0700); err != nil {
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
		data, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(operator, data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\nIFS= read -r input\nprintf 'stdin=%s env=%s args=%s|%s\\n' \"$input\" \"$PRESERVED\" \"$1\" \"$2\"\nprintf 'stderr-ok' >&2\n"
	if err := os.WriteFile(filepath.Join(dir, "legiond"), []byte(script), 0700); err != nil {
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

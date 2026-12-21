package hosttool_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testexec"
)

func TestPathNamesTheProgramBehindAMiseShim(t *testing.T) {
	installs, shims, later := t.TempDir(), t.TempDir(), t.TempDir()
	program := script(t, installs, "tool", "exit 0\n")
	mise := script(t, t.TempDir(), "mise", "[ \"$1 $2\" = 'which tool' ] && echo '"+program+"' && exit 0\nexit 1\n")
	for _, name := range []string{"tool", "unnamed"} {
		if err := os.Symlink(mise, filepath.Join(shims, name)); err != nil {
			t.Fatal(err)
		}
	}
	fifo := filepath.Join(shims, "plain")
	if err := syscall.Mkfifo(fifo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fifo, 0o755); err != nil {
		t.Fatal(err)
	}
	fallback := script(t, later, "unnamed", "exit 0\n")
	plain := script(t, later, "plain", "exit 0\n")
	workdir := t.TempDir()
	t.Chdir(workdir)
	if err := os.Mkdir(filepath.Join(workdir, "relative"), 0o755); err != nil {
		t.Fatal(err)
	}
	script(t, filepath.Join(workdir, "relative"), "plain", "exit 0\n")
	t.Setenv("PATH", strings.Join([]string{"relative", shims, later}, string(filepath.ListSeparator)))
	for name, want := range map[string]string{"tool": program, "unnamed": fallback, "plain": plain} {
		if got, err := hosttool.Path(name); err != nil || got != want {
			t.Errorf("Path(%q) = %q, %v; want %q", name, got, err, want)
		}
	}
	if got, err := hosttool.Path("missing"); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("Path(\"missing\") = %q, %v; want an error naming missing", got, err)
	}
}

// script writes an executable shell script named name holding body into dir.
func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := testexec.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

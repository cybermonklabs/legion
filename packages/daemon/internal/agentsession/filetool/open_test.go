package filetool

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func writeTestFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOpenVerifiedTakesOnlyTheRegularFileItSaw(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	regular := filepath.Join(dir, "regular")
	if err := os.WriteFile(regular, []byte("text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	targets, unlock, err := lockTargets(map[string]bool{regular: false})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	held := targets[regular]
	entry := func(name string) target {
		return target{name: filepath.Join(held.dir.f.Name(), name), base: name, dir: held.dir}
	}

	f, state, err := openVerified(held, os.O_RDONLY, true)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil || string(data) != "text\n" || !state.info.Mode().IsRegular() {
		t.Fatalf("read %q, %v, mode %v", data, err, state.info.Mode())
	}
	w, _, err := openVerified(held, os.O_WRONLY, true)
	if err != nil {
		t.Fatal(err)
	}
	if flags, err := unix.FcntlInt(w.Fd(), unix.F_GETFL, 0); err != nil || flags&unix.O_NONBLOCK != 0 {
		t.Fatalf("the descriptor handed back is still non-blocking: %#x, %v", flags, err)
	}
	_ = w.Close()

	if err := os.Symlink(regular, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(dir, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(regular, filepath.Join(dir, "second")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		what, base string
		single     bool
		want       string
	}{
		{"a symbolic link", "link", false, "not a regular file"},
		{"a FIFO", "fifo", false, "not a regular file"},
		{"a file of two links, for replacement", "regular", true, "multiple hard links"},
	} {
		done := make(chan error, 1)
		go func() {
			f, _, err := openVerified(entry(tc.base), os.O_WRONLY, tc.single)
			if f != nil {
				_ = f.Close()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s was opened: %v; want a refusal naming %q", tc.what, err, tc.want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("opening %s blocked", tc.what)
		}
	}
	if _, _, err := openVerified(entry("missing"), os.O_RDONLY, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing file = %v; want ErrNotExist", err)
	}
}

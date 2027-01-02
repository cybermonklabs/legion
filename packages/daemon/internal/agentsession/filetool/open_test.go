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

func TestOpenVerifiedRefusesAnEntrySwappedAfterInspection(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	held := filepath.Join(dir, "held")
	if err := os.WriteFile(held, []byte("held\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	targets, unlock, err := lockTargets(map[string]bool{held: false})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	heldDir := targets[held].dir
	for _, tc := range []struct {
		what, base string
		swap       func(path string) error
		refused    func(err error) bool
	}{
		{"an entry left alone", "kept", func(string) error { return nil }, nil},
		{"a FIFO", "to-fifo", func(path string) error {
			if err := os.Remove(path); err != nil {
				return err
			}
			return unix.Mkfifo(path, 0o600)
		}, func(err error) bool { return strings.Contains(err.Error(), "not a regular file") }},
		{"another regular file", "to-file", func(path string) error {
			if err := os.WriteFile(path+".new", []byte("other\n"), 0o644); err != nil {
				return err
			}
			return os.Rename(path+".new", path)
		}, func(err error) bool { return strings.Contains(err.Error(), "changed while it was opened") }},
		{"a symbolic link to the inspected file", "to-link", func(path string) error {
			if err := os.Rename(path, path+".moved"); err != nil {
				return err
			}
			return os.Symlink(filepath.Base(path)+".moved", path)
		}, func(err error) bool { return errors.Is(err, unix.ELOOP) }},
	} {
		path := filepath.Join(dir, tc.base)
		if err := os.WriteFile(path, []byte("inspected\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		entry := target{name: path, base: tc.base, dir: heldDir}
		var seen unix.Stat_t
		if err := heldDir.lstat(tc.base, &seen); err != nil {
			t.Fatal(err)
		}
		if err := tc.swap(path); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			f, _, err := openSeen(entry, &seen, os.O_RDONLY, false)
			if f != nil {
				_ = f.Close()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if tc.refused == nil && err != nil {
				t.Errorf("%s was refused: %v", tc.what, err)
			}
			if tc.refused != nil && (err == nil || !tc.refused(err)) {
				t.Errorf("%s swapped in after inspection was opened: %v; want the open to refuse it", tc.what, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("opening %s swapped in after inspection blocked", tc.what)
		}
	}
}

package fileerr

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Each class of a failed read, over a path made of a made-up credential: the words name the class
// and none of the path, and Err unwraps to the read's error.
func TestClassNamesNoPath(t *testing.T) {
	const pasted = "madeUpFileCredential0123456789"
	dir := t.TempDir()
	unreadable := filepath.Join(dir, pasted+"-unreadable")
	directory := filepath.Join(dir, pasted+"-directory")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, path, want string }{
		{"missing", filepath.Join(dir, pasted), "it does not exist"},
		{"a directory", directory, "it is a directory"},
		{"unreadable", unreadable, "permission is denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			if tc.path == unreadable {
				err = &os.PathError{Op: "open", Path: tc.path, Err: fs.ErrPermission}
			} else {
				_, err = os.ReadFile(tc.path)
			}
			if err == nil {
				t.Fatalf("ReadFile(%s) read it", tc.name)
			}
			wrapped := Err(err)
			if got := wrapped.Error(); got != tc.want || Class(err) != tc.want || strings.Contains(got, pasted[:10]) {
				t.Fatalf("Err(%v) = %q, want %q", err, got, tc.want)
			}
			if !errors.Is(wrapped, err) {
				t.Fatalf("Err(%v) does not unwrap to it", err)
			}
			if tc.path == unreadable && !errors.Is(wrapped, fs.ErrPermission) {
				t.Fatal("wrapped error does not identify permission denial")
			}
		})
	}
	if _, err := os.ReadFile(filepath.Join(dir, pasted)); !errors.Is(Err(err), fs.ErrNotExist) {
		t.Fatal("Err(a missing file's error) is not fs.ErrNotExist")
	}
}

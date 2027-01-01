package notes

import (
	"errors"
	"io/fs"
	"testing"
)

// A GitHub tree entry is a note only when it is a blob of mode 100644 or
// 100755 named *.md directly inside the directory.
func TestGitKindAndIsNote(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		objectType, mode, path string
		kind                   Kind
		note                   bool
	}{
		"blob 100644":          {objectType: "blob", mode: "100644", path: "a.md", kind: KindFile, note: true},
		"blob 100755":          {objectType: "blob", mode: "100755", path: "a.md", kind: KindFile, note: true},
		"symlink 120000":       {objectType: "blob", mode: "120000", path: "a.md", kind: KindSymlink},
		"tree 040000":          {objectType: "tree", mode: "040000", path: "a.md", kind: KindDirectory},
		"submodule 160000":     {objectType: "commit", mode: "160000", path: "a.md", kind: KindSubmodule},
		"blob of another mode": {objectType: "blob", mode: "100600", path: "a.md", kind: KindOther},
		"unknown object type":  {objectType: "tag", mode: "100644", path: "a.md", kind: KindOther},
		"nested path":          {objectType: "blob", mode: "100644", path: "a/b.md", kind: KindFile},
		"not markdown":         {objectType: "blob", mode: "100644", path: "notes.txt", kind: KindFile},
	} {
		t.Run(name, func(t *testing.T) {
			kind := GitKind(tc.objectType, tc.mode)
			if kind != tc.kind {
				t.Fatalf("GitKind(%q, %q) = %v, want %v", tc.objectType, tc.mode, kind, tc.kind)
			}
			if got := IsNote(tc.path, kind); got != tc.note {
				t.Errorf("IsNote(%q, %v) = %t, want %t", tc.path, kind, got, tc.note)
			}
		})
	}
}

// A checkout entry is a note only when it is a regular file, whatever its
// permission bits, named *.md.
func TestFileKindAndIsNote(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mode fs.FileMode
		kind Kind
		note bool
	}{
		"regular file 0644": {mode: 0o644, kind: KindFile, note: true},
		"regular file 0755": {mode: 0o755, kind: KindFile, note: true},
		"symbolic link":     {mode: fs.ModeSymlink | 0o777, kind: KindSymlink},
		"directory":         {mode: fs.ModeDir | 0o755, kind: KindDirectory},
		"named pipe":        {mode: fs.ModeNamedPipe | 0o644, kind: KindOther},
	} {
		t.Run(name, func(t *testing.T) {
			kind := FileKind(tc.mode)
			if kind != tc.kind {
				t.Fatalf("FileKind(%v) = %v, want %v", tc.mode, kind, tc.kind)
			}
			if got := IsNote("a.md", kind); got != tc.note {
				t.Errorf("IsNote(%q, %v) = %t, want %t", "a.md", kind, got, tc.note)
			}
		})
	}
}

func TestCheckSize(t *testing.T) {
	t.Parallel()
	const path = ".dispatch/architecture/note.md"
	const oneMiB = 1 << 20
	for _, tc := range []struct {
		name string
		size int64
		want error
	}{
		{"at bound", oneMiB, nil},
		{"one byte over", oneMiB + 1, ErrFileTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CheckSize(path, tc.size); !errors.Is(got, tc.want) {
				t.Errorf("CheckSize(%d) = %v, want %v", tc.size, got, tc.want)
			}
		})
	}
}

func TestCheckSet(t *testing.T) {
	t.Parallel()
	const dir = ".dispatch/spec"
	const maxNotes, sixteenMiB = 1000, 16 << 20
	for _, tc := range []struct {
		name  string
		files int
		size  int64
		want  error
	}{
		{"at both bounds", maxNotes, sixteenMiB, nil},
		{"one file over", maxNotes + 1, 1, ErrSetTooLarge},
		{"one byte over", 1, sixteenMiB + 1, ErrSetTooLarge},
		{"over both bounds", maxNotes + 1, sixteenMiB + 1, ErrSetTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CheckSet(dir, tc.files, tc.size); !errors.Is(got, tc.want) {
				t.Errorf("CheckSet(%d files, %d bytes) = %v, want %v", tc.files, tc.size, got, tc.want)
			}
		})
	}
}

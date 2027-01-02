package procreap

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDescendantsFollowTheirAncestors(t *testing.T) {
	t.Parallel()
	const self = 10
	read := map[int]Descendant{}
	for _, p := range []Descendant{
		{PID: self, Parent: 1, Live: true},
		{PID: 40, Parent: self, Live: true},
		{PID: 12, Parent: 40, Live: true},
		{PID: 11, Parent: 12, Live: true},
		{PID: 50, Parent: self, Live: true},
		{PID: 60, Parent: self},
		{PID: 61, Parent: 60, Live: true},
		{PID: 20, Parent: 1, Live: true},
		{PID: 21, Parent: 20, Live: true},
		{PID: 30, Parent: 31, Live: true},
		{PID: 31, Parent: 30, Live: true},
	} {
		read[p.PID] = p
	}
	want := []Descendant{
		{PID: 40, Parent: self, Depth: 1, Live: true},
		{PID: 50, Parent: self, Depth: 1, Live: true},
		{PID: 60, Parent: self, Depth: 1},
		{PID: 12, Parent: 40, Depth: 2, Live: true},
		{PID: 61, Parent: 60, Depth: 2, Live: true},
		{PID: 11, Parent: 12, Depth: 3, Live: true},
	}
	if got := descendantsIn(read, self); !slices.Equal(got, want) {
		t.Fatalf("descendants = %+v, want %+v", got, want)
	}
}

func TestAncestorCanBePIDOne(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "77"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "77", "stat"), []byte("77 (child) S 1 77\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !descends(root, 77, 1, 1) {
		t.Fatal("a child of PID 1 was not attributed to PID 1")
	}
	if descends(root, 77, 2, 1) {
		t.Fatal("a child of PID 1 was attributed to PID 2")
	}
}

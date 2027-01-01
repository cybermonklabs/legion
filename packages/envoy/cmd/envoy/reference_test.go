package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/cobra/doc"
)

var updateReference = flag.Bool("update-reference", false, "write docs/ from the output of cobra/doc")

// TestReferencePages is c-contract-output part (6): docs/ holds the Markdown that cobra/doc writes
// for the command tree envoy runs, byte for byte, and no other file. The pages carry no "Auto
// generated" line, since its date would change them each day. go test -run TestReferencePages
// -update-reference writes them again.
func TestReferencePages(t *testing.T) {
	generated := t.TempDir()
	root := newProgram(migration).Root
	var noDate func(*cobra.Command)
	noDate = func(cmd *cobra.Command) {
		cmd.DisableAutoGenTag = true
		for _, child := range cmd.Commands() {
			noDate(child)
		}
	}
	noDate(root)
	if err := doc.GenMarkdownTree(root, generated); err != nil {
		t.Fatal(err)
	}
	want := referencePages(t, generated)
	if len(want) == 0 {
		t.Fatal("cobra/doc wrote no page: UNKNOWN")
	}
	if *updateReference {
		for name := range referencePages(t, "docs") {
			if err := os.Remove(filepath.Join("docs", name)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.MkdirAll("docs", 0o755); err != nil {
			t.Fatal(err)
		}
		for name, page := range want {
			if err := os.WriteFile(filepath.Join("docs", name), page, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	got := referencePages(t, "docs")
	for _, name := range sortedNames(want) {
		page, ok := got[name]
		switch {
		case !ok:
			t.Errorf("docs/%s is missing: cobra/doc writes it for the tree", name)
		case !bytes.Equal(page, want[name]):
			t.Errorf("docs/%s is not the output of cobra/doc for the tree:\n--- docs/%s\n%s\n--- cobra/doc\n%s", name, name, page, want[name])
		}
	}
	for _, name := range sortedNames(got) {
		if _, ok := want[name]; !ok {
			t.Errorf("docs/%s is no page that cobra/doc writes for the tree", name)
		}
	}
	t.Logf("%d pages of cobra/doc, %d files in docs/", len(want), len(got))
}

func referencePages(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return map[string][]byte{}
	}
	if err != nil {
		t.Fatal(err)
	}
	pages := map[string][]byte{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			t.Errorf("%s/%s is not a Markdown page", dir, entry.Name())
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		pages[entry.Name()] = data
	}
	return pages
}

func sortedNames(pages map[string][]byte) []string {
	names := make([]string, 0, len(pages))
	for name := range pages {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

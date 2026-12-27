package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// canonical is a JSON file decoded and encoded again, so two files compare by their values and not
// by how they were indented.
func canonical(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// TestAlterChangesOnlyTheFilesEachCopyNames: each copy holds every file of the passing record, and
// differs from it in exactly the files its entry names and in no other, so a copy's failure comes
// from its own alteration.
func TestAlterChangesOnlyTheFilesEachCopyNames(t *testing.T) {
	t.Parallel()
	into, made := copies(t)
	if len(made) != len(alteredCopies)+len(benignCopies) {
		t.Fatalf("alter made %d copies, want %d altered and %d benign", len(made), len(alteredCopies), len(benignCopies))
	}
	passing, err := os.ReadDir(recordPass)
	if err != nil {
		t.Fatal(err)
	}
	for _, copy := range made {
		if len(copy.Files) == 0 || copy.What == "" {
			t.Errorf("%s names no file it changes or no description: %+v", copy.Name, copy)
		}
		for _, entry := range passing {
			name := entry.Name()
			if name == "README.md" {
				continue
			}
			path := filepath.Join(into, copy.Name, name)
			if _, err := os.Stat(path); err != nil {
				if slices.Contains(copy.Files, name) {
					continue // the alteration removes the file
				}
				t.Errorf("%s lacks %s, which it does not name: %v", copy.Name, name, err)
				continue
			}
			same := bytes.Equal(canonical(t, path), canonical(t, filepath.Join(recordPass, name)))
			if changed := slices.Contains(copy.Files, name); changed == same {
				t.Errorf("%s: %s changed %t, want %t", copy.Name, name, !same, changed)
			}
		}
	}
}

// TestAlterRefusesADirectoryThatHoldsFiles: earlier copies are never mixed with new ones.
func TestAlterRefusesADirectoryThatHoldsFiles(t *testing.T) {
	t.Parallel()
	into := t.TempDir()
	if err := os.WriteFile(filepath.Join(into, "left"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := alter(recordPass, into); err == nil {
		t.Fatal("alter wrote into a directory that already held a file")
	}
}

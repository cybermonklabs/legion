package countedtest

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestADeclaredBinaryIsTheRunfileItsVariableNames(t *testing.T) {
	t.Parallel()
	srcdir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(srcdir, "_main", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcdir, "_main", "pkg", "counted"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	binary, err := declared(srcdir, "COUNTED", "_main/pkg/counted")
	if want := filepath.Join(srcdir, "_main", "pkg", "counted"); err != nil || binary != want {
		t.Errorf("declared = %q, %v, want %q", binary, err, want)
	}
	for _, row := range []struct{ name, path, refusal string }{
		{"a variable that names no binary", "", "COUNTED names none"},
		{"a binary the runfiles do not hold", "_main/pkg/other", "its data does not hold it"},
	} {
		if _, err := declared(srcdir, "COUNTED", row.path); err == nil || !strings.Contains(err.Error(), row.refusal) {
			t.Errorf("%s: declared refused with %v, want a refusal naming %q", row.name, err, row.refusal)
		}
	}
}

func TestTheListOfCountedPackagesNamesEachWithItsModule(t *testing.T) {
	t.Parallel()
	packages, err := readPackages(strings.NewReader("example.com/m/a example.com/m\nslices\n"))
	if want := map[string]string{"example.com/m/a": "example.com/m", "slices": ""}; err != nil || !maps.Equal(packages, want) {
		t.Errorf("readPackages = %v, %v, want %v", packages, err, want)
	}
	for _, row := range []struct{ name, list, refusal string }{
		{"an empty list", "", "lists no package"},
		{"a package listed twice", "slices\nslices\n", "listed twice"},
		{"a line with a third field", "example.com/m/a example.com/m extra\n", "after one space"},
		{"a line with no import path", " example.com/m\n", "after one space"},
	} {
		if _, err := readPackages(strings.NewReader(row.list)); err == nil || !strings.Contains(err.Error(), row.refusal) {
			t.Errorf("%s: readPackages refused with %v, want a refusal naming %q", row.name, err, row.refusal)
		}
	}
}

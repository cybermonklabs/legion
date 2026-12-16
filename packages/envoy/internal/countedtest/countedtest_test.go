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
	for _, actions := range []bool{false, true} {
		binary, held, err := declared(srcdir, actions, "COUNTED", "_main/pkg/counted")
		if want := filepath.Join(srcdir, "_main", "pkg", "counted"); err != nil || !held || binary != want {
			t.Errorf("under Bazel, in Actions %t: declared = %q, %t, %v, want %q", actions, binary, held, err, want)
		}
	}
	for _, row := range []struct {
		name, srcdir, path string
		actions            bool
		refusal            string
	}{
		{"under Bazel, a variable that names no binary", srcdir, "", false, "COUNTED names none"},
		{"under Bazel, a binary the runfiles do not hold", srcdir, "_main/pkg/other", false, "its data does not hold it"},
		{"under go test in an Actions job", "", "", true, "a CI job builds no counted test binary with the host go"},
	} {
		if _, held, err := declared(row.srcdir, row.actions, "COUNTED", row.path); !held || err == nil || !strings.Contains(err.Error(), row.refusal) {
			t.Errorf("%s: declared answered %t, %v, want a refusal naming %q", row.name, held, err, row.refusal)
		}
	}
	if binary, held, err := declared("", false, "COUNTED", ""); held || err != nil || binary != "" {
		t.Errorf("under go test outside Actions: declared = %q, %t, %v, want nothing, so the test builds its own", binary, held, err)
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

func TestABinaryThatMustCountItsImportsCountsExactlyThose(t *testing.T) {
	t.Parallel()
	imports := "example.com/m example.com/m\nexample.com/m/a example.com/m\nexample.com/n example.com/n\n"
	for _, row := range []struct{ name, counted, refusal string }{
		{"the imports, counted", imports, ""},
		{"one import left uncounted", "example.com/m example.com/m\nexample.com/m/a example.com/m\n", "leaves uncounted [example.com/n]"},
		{"a package counted that the package does not import", imports + "slices\n", "counts [slices], which the package does not import"},
	} {
		binary := filepath.Join(t.TempDir(), "counted")
		if err := os.WriteFile(binary+".packages", []byte(row.counted), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(binary+".imports", []byte(imports), 0o644); err != nil {
			t.Fatal(err)
		}
		counted, err := CountedImports(binary)
		if row.refusal == "" {
			if err != nil || len(counted) != 3 || counted["example.com/m/a"] != "example.com/m" {
				t.Errorf("%s: CountedImports = %v, %v, want the three imports with their modules", row.name, counted, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), row.refusal) {
			t.Errorf("%s: CountedImports refused with %v, want a refusal naming %q", row.name, err, row.refusal)
		}
	}
	if _, err := CountedImports(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Errorf("CountedImports of a binary with no lists beside it answered no error")
	}
}

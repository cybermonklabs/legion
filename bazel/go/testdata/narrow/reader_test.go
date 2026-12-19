package narrow

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
)

// The files a Go test of this package finds in its directory of the runfiles, which is its working
// directory: its package's test_files and what it declares (bazel/go/defs.bzl).

func TestReadsItsFixture(t *testing.T) {
	got, err := os.ReadFile("testdata/fixture.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(got), "fixture") {
		t.Fatalf("testdata/fixture.txt = %q, want the fixture's text", got)
	}
}

// A file of the package's test_files, beside it and under testdata, is in the runfiles: a document
// under testdata is a fixture, and stays.
func TestHoldsItsTestFiles(t *testing.T) {
	for _, name := range []string{"reader_test.go", "testdata/fixture.txt", "testdata/kept.md"} {
		if _, err := os.Stat(name); err != nil {
			t.Errorf("%s is not in the runfiles: %v", name, err)
		}
	}
}

// The package's BUILD file and its top-level documents are in no default data, so an edit to one
// of them alone re-keys no test of the package.
func TestHoldsNoBuildFileNorDocument(t *testing.T) {
	for _, name := range []string{"BUILD.bazel", "README.md"} {
		if _, err := os.Stat(name); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is in the runfiles (%v), though no data of this test names it", name, err)
		}
	}
}

// A test that reads its package's BUILD file or a document declares it, and finds it.
func TestDeclaredBuildFileAndDocument(t *testing.T) {
	for _, name := range []string{"BUILD.bazel", "README.md"} {
		if _, err := os.Stat(name); err != nil {
			t.Errorf("%s is not in the runfiles though this test declares :all_files: %v", name, err)
		}
	}
}

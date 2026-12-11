package agentloop

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// maxTestFileLines is the most lines a test file of this package holds, so each topic's tests
// sit in a file of their own that a reader can hold whole.
const maxTestFileLines = 1500

// No test file of this package is over maxTestFileLines lines, live_test.go included, which
// builds only under its tag but is read here as a file like any other.
func TestNoAgentloopTestFileIsOver1500Lines(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(files, "layout_test.go") || !slices.Contains(files, "live_test.go") {
		t.Fatalf("the test files read are %v, which leaves out this one or live_test.go", files)
	}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		lines := bytes.Count(data, []byte("\n"))
		if len(data) > 0 && data[len(data)-1] != '\n' {
			lines++
		}
		if lines > maxTestFileLines {
			t.Errorf("%s is %d lines, over %d: split it by topic", name, lines, maxTestFileLines)
		}
	}
}

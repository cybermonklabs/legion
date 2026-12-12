package contracttest_test

//ci:reads packages/test-fixtures/testdata/cases/answer-route.json TestCasesFindsRepositoryPastNestedGoWorkspace reads it through contracttest.Cases, by its path from the repository's root

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/contracttest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows of contracttest.Cases. A failure of Cases fails its test, so the rows that hold a
// failure run a copy of this test binary (casesChild) in a repository of their own: a directory
// holding .git and the table under testdata/cases, which the copy's Cases finds as its root.

// casesChildEnv names the repository the copy runs Cases in; casesTableEnv, the table it reads.
const (
	casesChildEnv = "CONTRACTTEST_CASES_CHILD"
	casesTableEnv = "CONTRACTTEST_CASES_TABLE"
)

// casesChildGuard is the copy's -timeout, a hang guard only: a copy reads one small table and runs
// a subtest per case, which took under a second on a workstation.
const casesChildGuard = 2 * time.Minute

// TestCasesChild is the copy the rows below start (casesChild): in the repository casesChildEnv
// names, it runs Cases over the table casesTableEnv names, answering each case with its input.
func TestCasesChild(t *testing.T) {
	repository := os.Getenv(casesChildEnv)
	if repository == "" {
		t.Skip(casesChildEnv + " is not set: this test is the copy that TestCasesFailsNamingTheCase and TestCasesFailsNamingAMalformedTable start")
	}
	t.Chdir(repository)
	contracttest.Cases(t, os.Getenv(casesTableEnv), func(t *testing.T, input json.RawMessage) any {
		return input
	})
}

// casesChild writes table as testdata/cases/<rule>.json in a repository of its own, runs Cases over
// it in a copy of this test binary, and returns what the copy printed and whether it passed.
func casesChild(t *testing.T, rule, table string) (string, bool) {
	t.Helper()
	repository := t.TempDir()
	path := "testdata/cases/" + rule + ".json"
	for _, directory := range []string{".git", filepath.Dir(filepath.FromSlash(path))} {
		if err := os.MkdirAll(filepath.Join(repository, directory), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if table != "" {
		if err := os.WriteFile(filepath.Join(repository, filepath.FromSlash(path)), []byte(table), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], casesChildGuard, "^TestCasesChild$",
		casesChildEnv+"="+repository, casesTableEnv+"="+path)
	return stdout + stderr, err == nil
}

// Each case runs as a subtest named by the case: the case whose answer is not its want fails, and
// its failure names the case and the table, while the other case passes. The TypeScript twin is
// the row "fails the case whose answer is not its want, naming it" of
// packages/test-fixtures/src/contracts.test.ts.
func TestCasesFailsNamingTheCase(t *testing.T) {
	output, passed := casesChild(t, "echo", `{
  "rule": "echo",
  "source": "packages/envoy/contracttest/cases_test.go#TestCasesChild",
  "cases": [
    {"name": "kept", "input": {"n": 1}, "want": {"n": 1}},
    {"name": "changed", "input": 2, "want": 3}
  ]
}`)
	if passed {
		t.Fatalf("Cases passed a case whose answer is not its want:\n%s", output)
	}
	for _, line := range []string{
		"--- PASS: TestCasesChild/kept",
		"--- FAIL: TestCasesChild/changed",
		`contracttest: case "changed" of testdata/cases/echo.json: got 2, want 3`,
	} {
		if !strings.Contains(output, line) {
			t.Errorf("the copy printed no %q:\n%s", line, output)
		}
	}
}

// A table that is missing, is not JSON or is not of the table's shape fails the test that reads
// it, naming the table and how, and runs no case.
func TestCasesFailsNamingAMalformedTable(t *testing.T) {
	for _, row := range []struct {
		name, rule, table, says string
	}{
		{"a missing table", "gone", "", "does not exist"},
		{"no JSON", "broken", `{"rule": "broken",`, "is not JSON"},
		{"no object", "listed", `[1, 2]`, "is malformed: it is no object"},
		{"a key the table does not know", "extra",
			`{"rule": "extra", "source": "a.go#b", "cases": [{"name": "one", "input": 1, "want": 1}], "note": "x"}`,
			"is malformed: it holds the key note"},
		{"an empty source", "sourceless", `{"rule": "sourceless", "source": " ", "cases": [{"name": "one", "input": 1, "want": 1}]}`,
			"is malformed: its source is no string"},
		{"a rule that is not the file's name", "named", `{"rule": "other", "source": "a.go#b", "cases": [{"name": "one", "input": 1, "want": 1}]}`,
			"is malformed: its rule other is not its file's name"},
		{"an empty cases list", "empty", `{"rule": "empty", "source": "a.go#b", "cases": []}`, "is malformed: it holds no case"},
		{"a case with no input", "inputless", `{"rule": "inputless", "source": "a.go#b", "cases": [{"name": "one", "want": null}]}`,
			"is malformed: case 0: it has no input"},
		{"a case with no want", "wantless", `{"rule": "wantless", "source": "a.go#b", "cases": [{"name": "one", "input": null}]}`,
			"is malformed: case 0: it has no want"},
		{"two cases of one name", "twice",
			`{"rule": "twice", "source": "a.go#b", "cases": [{"name": "one", "input": 1, "want": 1}, {"name": "one", "input": 2, "want": 2}]}`,
			"is malformed: two cases are named one"},
	} {
		t.Run(row.name, func(t *testing.T) {
			output, passed := casesChild(t, row.rule, row.table)
			if passed {
				t.Fatalf("Cases passed the table:\n%s", output)
			}
			if want := "contracttest: case table testdata/cases/" + row.rule + ".json " + row.says; !strings.Contains(output, want) {
				t.Errorf("the copy printed no %q:\n%s", want, output)
			}
			if strings.Contains(output, "=== RUN   TestCasesChild/") {
				t.Errorf("the copy ran a case of a table it refused:\n%s", output)
			}
		})
	}
}

// A nested go.work is not a repository marker. Cases climbs past it to find the table.
func TestCasesFindsRepositoryPastNestedGoWorkspace(t *testing.T) {
	const table = "packages/test-fixtures/testdata/cases/answer-route.json"
	raw, err := os.ReadFile(filepath.Join("..", "..", "test-fixtures", "testdata", "cases", "answer-route.json"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	nested := filepath.Join(root, "packages", "envoy")
	for _, directory := range []string{filepath.Join(root, ".git"), nested, filepath.Dir(filepath.Join(root, table))} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(nested, "go.work"), []byte("go 1.27.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, table), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(nested)
	contracttest.Cases(t, "packages/test-fixtures/testdata/cases/answer-route.json", routeCase)
}

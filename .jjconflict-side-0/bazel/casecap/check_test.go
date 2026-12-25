package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// In-memory durations; no sleep. Completes in milliseconds.
func TestGoCaseCap(t *testing.T) {
	for _, tc := range []struct {
		name, records, fragment, wantText string
		want                              int
	}{
		{"within", `{"case":"TestA","status":"pass","seconds":59}`, "", "", 0},
		{"at cap", `{"case":"TestA","status":"pass","seconds":60}`, "", "", 0},
		{"default over", `{"case":"TestA","status":"pass","seconds":61}`, "", `["TestA"] took 61 s; cap 60 s (default)`, 1},
		{"fragment", `{"case":"TestA","status":"pass","seconds":61}`, "[\"TestA\"]\t122\n", "", 0},
		{"late skip", `{"case":"TestA","status":"skip","seconds":123}`, "[\"TestA\"]\t122\n", `cap 122 s (`, 1},
		{"missing", "MISSING", "", "cannot read records", 2},
		{"incomplete", `{"case":"TestA","status":"pass","seconds":1}` + "\n", "", "missing completion footer", 2},
		{"malformed", `{"case":"TestA","status":"pass","seconds":null}`, "", "malformed Go record", 2},
		{"malformed second record beats over-cap", "{\"case\":\"TestA\",\"status\":\"pass\",\"seconds\":61}\n{}", "", "malformed Go record", 2},
		{"row after footer", "{\"complete\":true}\n{}", "", "after completion footer", 2},
		{"missing declared fragment", `{"case":"TestA","status":"pass","seconds":1}`, "MISSING", "cannot read caps", 2},
		{"legitimate empty shard", "", "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := tc.records
			if !strings.HasSuffix(records, "\n") && records != "MISSING" {
				if records != "" {
					records += "\n"
				}
				records += "{\"complete\":true}\n"
			}
			checkFixture(t, "go", records, tc.fragment, tc.wantText, tc.want)
		})
	}
}

// Fabricated Bun 1.4.4 report shapes; completes in milliseconds.
func TestBunCaseCap(t *testing.T) {
	row := `<testcase name="row" file="a.test.ts" line="42" time="61.0"/>`
	wrap := func(body string, count string) string {
		return `<testsuites name="bun test" tests="` + count + `"><testsuite name="a.test.ts"><testsuite name="nested">` + body + `</testsuite></testsuite></testsuites>`
	}
	fragment := "[\"packages/example/a.test.ts\",\"nested\",\"row\"]\t122\n"
	checkFixture(t, "bun", wrap(row, "1"), "", `["packages/example/a.test.ts","nested","row"] took 61 s; cap 60 s`, 1)
	checkFixture(t, "bun", wrap(row, "1"), fragment, "", 0)
	checkFixture(t, "bun", wrap(row+row, "2"), fragment, "ambiguous exception", 2)
	checkFixture(t, "bun", wrap(row+row, "2"), "", "took 61 s", 1)
	checkFixture(t, "bun", wrap(row, "2"), "", "says 2 tests but holds 1", 2)
	checkFixture(t, "bun", wrap("", "0"), "", "no cases", 2)
	checkFixture(t, "bun", `<testsuites name="Bazel" tests="1"/>`, "", "not from bun test", 2)
	checkFixture(t, "bun", wrap(`<testcase name="row" file="a.test.ts" line="42" time="61"><skipped/></testcase>`, "1"), "", "took 61 s", 1)
	checkFixture(t, "bun", wrap(strings.Replace(row, ` line="42"`, "", 1), "1"), fragment, "", 0)
	checkFixture(t, "bun", wrap(strings.Replace(row, "61.0", "5.501", 1), "1"), "", "cap 5.5 s (Bun command default)", 1, "--bun-default", "5.5")
	checkFixture(t, "bun", wrap(row, "1"), "[\"TestGo\"]\t122\n"+fragment, "", 0)
}

func checkFixture(t *testing.T, runner, records, fragment, wantText string, want int, extra ...string) {
	t.Helper()
	dir := t.TempDir()
	recordPath := filepath.Join(dir, "records")
	if records != "MISSING" {
		if err := os.WriteFile(recordPath, []byte(records), 0600); err != nil {
			t.Fatal(err)
		}
	}
	caps := "default"
	if fragment != "" {
		caps = filepath.Join(dir, "caps.tsv")
		if fragment != "MISSING" {
			if err := os.WriteFile(caps, []byte(fragment), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	args := []string{"--runner", runner, "--target", "//packages/example:test", "--caps", caps, "--records", recordPath}
	if runner == "bun" {
		args = append(args, "--bun-directory", "packages/example")
	}
	var out bytes.Buffer
	if got := run(append(args, extra...), &out); got != want || !strings.Contains(out.String(), wantText) {
		t.Errorf("exit %d, want %d; diagnostics %q, want substring %q", got, want, out.String(), wantText)
	}
}

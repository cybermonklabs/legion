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
		{"slot wait", `{"case":"TestA","status":"pass","seconds":103,"wait":100}`, "", "", 0},
		{"only a slot wait", `{"case":"TestA","status":"pass","seconds":100,"wait":100}`, "", "", 0},
		{"own work beside a slot wait", `{"case":"TestA","status":"pass","seconds":111,"wait":50}`, "", `["TestA"] took 111 s, 50 s of it waiting for a slot other tests share, 61 s of its own; cap 60 s (default)`, 1},
		{"zero wait", `{"case":"TestA","status":"pass","seconds":61,"wait":0}`, "", `["TestA"] took 61 s; cap 60 s (default)`, 1},
		{"wait above the case's time", `{"case":"TestA","status":"pass","seconds":103,"wait":104}`, "", "TestA waited 104 s for a slot in 103 s", 2},
		{"negative wait", `{"case":"TestA","status":"pass","seconds":61,"wait":-100}`, "", "TestA waited -100 s for a slot in 61 s", 2},
		{"wait as text", `{"case":"TestA","status":"pass","seconds":103,"wait":"100"}`, "", "malformed Go record", 2},
		{"wait on the footer", "{\"case\":\"TestA\",\"status\":\"pass\",\"seconds\":1}\n{\"complete\":true,\"wait\":1}\n", "", "malformed Go record", 2},
		{"missing", "MISSING", "", "cannot read records", 2},
		{"incomplete", `{"case":"TestA","status":"pass","seconds":1}` + "\n", "", "missing completion footer", 2},
		{"malformed", `{"case":"TestA","status":"pass","seconds":null}`, "", "malformed Go record", 2},
		{"malformed second record beats over-cap", "{\"case\":\"TestA\",\"status\":\"pass\",\"seconds\":61}\n{}", "", "malformed Go record", 2},
		{"row after footer", "{\"complete\":true,\"outside_seconds\":0}\n{}", "", "after completion footer", 2},
		{"missing declared fragment", `{"case":"TestA","status":"pass","seconds":1}`, "MISSING", "cannot read caps", 2},
		{"legitimate empty shard", "", "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := tc.records
			if !strings.HasSuffix(records, "\n") && records != "MISSING" {
				if records != "" {
					records += "\n"
				}
				records += "{\"complete\":true,\"outside_seconds\":0}\n"
			}
			checkFixture(t, "go", records, tc.fragment, tc.wantText, tc.want)
		})
	}
}

// Fabricated Bun 1.4.4 report shapes; completes in milliseconds.
func TestBunCaseCap(t *testing.T) {
	row := `<testcase name="row" file="a.test.ts" line="42" time="61.0"/>`
	wrap := func(body string, count string) string {
		return `<testsuites name="bun test" tests="` + count + `"><testsuite name="a.test.ts" file="a.test.ts" time="1"><testsuite name="nested">` + body + `</testsuite></testsuite></testsuites>`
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

func TestBunOutsideCaseCap(t *testing.T) {
	for _, tc := range []struct {
		name, suiteTime, wantText string
		want                      int
	}{
		{"slow hook", "65.02", `["","packages/example/a.test.ts"] took`, 1},
		{"slow module load", "65.02", `["","packages/example/a.test.ts"] took`, 1},
		{"59 second hook", "59.02", "", 0},
		{"exact cap", "60.02", "", 0},
		{"fast hook and rows", "0.03", "", 0},
		{"missing suite time", "", "invalid Bun file duration", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const rows = `<testcase name="one" file="a.test.ts" line="1" time="0.01"/>` +
				`<testsuite name="nested" time="0.01"><testcase name="two" file="a.test.ts" line="2" time="0.01"/></testsuite>`
			report := `<testsuites name="bun test" tests="2"><testsuite name="a.test.ts" file="a.test.ts" time="` + tc.suiteTime + `">` + rows + `</testsuite></testsuites>`
			checkFixture(t, "bun", report, "", tc.wantText, tc.want, "--bun-default", "1")
		})
	}
}

func TestBunOutsideCaseCapDoesNotCreditOverlappingRows(t *testing.T) {
	const report = `<testsuites name="bun test" tests="2"><testsuite name="a.test.ts" file="a.test.ts" time="99">
<testcase name="one" file="a.test.ts" time="34"/><testcase name="two" file="a.test.ts" time="34"/>
</testsuite></testsuites>`
	timings, charges := bunClockFixture(t, `{"version":1,"files":{"a.test.ts":99000}}`, "[\"packages/example/a.test.ts\",34000000000]\n")
	checkFixture(t, "bun", report, "", `["","packages/example/a.test.ts"] took 65 s`, 1,
		"--bun-timings", timings, "--bun-charges", charges)
}

func TestBunOutsideCaseCapIncludesFilesMissingFromJUnit(t *testing.T) {
	const report = `<testsuites name="bun test" tests="1" time="65">
<testsuite name="a.test.ts" file="a.test.ts" time="1"><testcase name="one" file="a.test.ts" time="0.01"/></testsuite>
</testsuites>`
	timings, charges := bunClockFixture(t, `{"version":1,"files":{"a.test.ts":1000,"no-rows.test.ts":65000}}`, "[\"packages/example/a.test.ts\",0]\n")
	checkFixture(t, "bun", report, "", `["","packages/example/no-rows.test.ts"] took 65 s`, 1,
		"--bun-timings", timings, "--bun-charges", charges)
}

func TestBunOutsideCaseCapRejectsImpossibleCharges(t *testing.T) {
	const report = `<testsuites name="bun test" tests="1">
<testsuite name="a.test.ts" file="a.test.ts" time="65.058"><testcase name="one" file="a.test.ts" time="0.01"/></testsuite>
</testsuites>`
	timings, charges := bunClockFixture(t, `{"version":1,"files":{"a.test.ts":65058}}`, "[\"packages/example/a.test.ts\",72200000000]\n")
	checkFixture(t, "bun", report, "", "exceed the file time", 2,
		"--bun-timings", timings, "--bun-charges", charges)
}

func TestBunOutsideCaseCapRequiresChargeRecordAndExcludesReportWrite(t *testing.T) {
	const report = `<testsuites name="bun test" tests="1">
<testsuite name="a.test.ts" file="a.test.ts" time="61"><testcase name="one" file="a.test.ts" time="0.01"/></testsuite>
</testsuites>`
	const timings = `{"version":1,"files":{"a.test.ts":61000}}`
	const row = "[\"packages/example/a.test.ts\",20000000]\n"
	for _, tc := range []struct {
		charges, wantText string
		want              int
	}{
		{"", "missing Bun charge record", 2},
		{row, "cap 60 s", 1},
		{row + "[\"\",\"packages/example/a.test.ts\",1000000000]\n", "", 0},
	} {
		timingsPath, chargesPath := bunClockFixture(t, timings, tc.charges)
		checkFixture(t, "bun", report, "", tc.wantText, tc.want, "--bun-timings", timingsPath, "--bun-charges", chargesPath)
	}
}

func bunClockFixture(t *testing.T, timings, charges string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	timingPath, chargePath := filepath.Join(dir, "timings.json"), filepath.Join(dir, "charges.jsonl")
	if err := os.WriteFile(timingPath, []byte(timings), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(chargePath, []byte(charges), 0600); err != nil {
		t.Fatal(err)
	}
	return timingPath, chargePath
}

func TestGoOutsideCaseCap(t *testing.T) {
	const row = "{\"case\":\"TestA\",\"status\":\"pass\",\"seconds\":0.01}\n"
	checkFixture(t, "go", row+`{"complete":true,"outside_seconds":65}`+"\n", "", `[""] took 65 s; cap 60 s`, 1)
	checkFixture(t, "go", row+`{"complete":true,"outside_seconds":0.01}`+"\n", "", "", 0)
	checkFixture(t, "go", row+`{"complete":true,"outside_seconds":65}`+"\n", "[\"\"]\t65\n", "invalid case identity", 2)
	checkFixture(t, "go", row+`{"complete":true}`+"\n", "", "malformed Go record", 2)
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
		timingPath, chargePath := bunClockFixture(t, `{"version":1,"files":{"a.test.ts":65000}}`, "[\"packages/example/a.test.ts\",20000000]\n")
		args = append(args, "--bun-directory", "packages/example", "--bun-timings", timingPath, "--bun-charges", chargePath)
	}
	var out bytes.Buffer
	if got := run(append(args, extra...), &out); got != want || !strings.Contains(out.String(), wantText) {
		t.Errorf("exit %d, want %d; diagnostics %q, want substring %q", got, want, out.String(), wantText)
	}
}

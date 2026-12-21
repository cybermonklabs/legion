package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

func TestGoCasesKeepTheirOwnNestedTerminalEvents(t *testing.T) {
	t.Parallel()
	data := readFixture(t, "testdata/capture-go/events.jsonl")
	cases, err := goCases(data, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []citarget.Case{{Name: "TestNested", Status: "fail"}, {Name: "TestNested/passes", Status: "pass"}, {Name: "TestNested/skips", Status: "skip"}, {Name: "TestNested/fails", Status: "fail"}, {Name: "TestAnother", Status: "pass"}} {
		if !slices.Contains(cases, want) {
			t.Fatalf("captured Go event missing: %+v, got %+v", want, cases)
		}
	}
	if _, err := goCases(append(slices.Clone(data), []byte(`{"Action":`)...), false); err == nil {
		t.Fatal("partial Go event stream became successful empty data")
	}
	t.Run("Go metadata does not discard terminal cases", func(t *testing.T) {
		cases, err := goCases([]byte("{\"Action\":\"attr\",\"Test\":\"TestA\",\"Key\":\"owner\",\"Value\":\"checks\"}\n{\"Action\":\"artifacts\",\"Test\":\"TestA\"}\n{\"Action\":\"pass\",\"Test\":\"TestA\"}\n"), false)
		if err != nil || !slices.Equal(cases, []citarget.Case{{Name: "TestA", Status: "pass"}}) {
			t.Fatalf("metadata-bearing test2json stream gave %+v, %v", cases, err)
		}
	})
}

func TestCaseBearingLogsNeedStructuredReports(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	if err := os.MkdirAll(filepath.Join(directory, "testlogs", "checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(directory, "testlogs", "checks", "test.log"), "Running 12 tests using 4 workers\n")
	var event bazelEvent
	id := citarget.ResultID{Label: "//example:checks", Configuration: citarget.ConfigurationID{ID: "cfg"}, Run: 1, Shard: 1, Attempt: 1}
	event.ID.Result = &id
	event.Result.Outputs = append(event.Result.Outputs, struct {
		Name string `json:"name"`
		URI  string `json:"uri"`
	}{Name: "test.log", URI: "file:///captured/testlogs/checks/test.log"})
	reader := bazelCases{directory: directory}
	if cases, err := reader.read("sh_test rule", event); err == nil || !strings.Contains(err.Error(), "case-bearing runner") {
		t.Fatalf("Playwright log without its report gave %+v, %v", cases, err)
	}
}

func TestGoHarnessKeepsCasesFromSeparatePackages(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	const output = "test.outputs/go-test.jsonl"
	relative := filepath.Join("checks", output)
	if err := os.MkdirAll(filepath.Join(directory, "testlogs", "checks", "test.outputs"), 0o755); err != nil {
		t.Fatal(err)
	}
	payload := "{\"Package\":\"example/one\",\"Test\":\"TestRoundTrip\",\"Action\":\"pass\"}\n" +
		"{\"Package\":\"example/two\",\"Test\":\"TestRoundTrip\",\"Action\":\"fail\"}\n"
	writeFile(t, filepath.Join(directory, "testlogs", relative), payload)
	var event bazelEvent
	event.ID.Result = &citarget.ResultID{Label: "//example:checks"}
	event.Result.Outputs = append(event.Result.Outputs, struct {
		Name string `json:"name"`
		URI  string `json:"uri"`
	}{Name: output, URI: "file:///captured/testlogs/" + relative})
	reader := bazelCases{directory: directory}
	got, err := reader.read("sh_test rule", event)
	want := []citarget.Case{
		{Name: "example/one / TestRoundTrip", Status: "pass"},
		{Name: "example/two / TestRoundTrip", Status: "fail"},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("harness cases = %+v, %v; want %+v", got, err, want)
	}
}

func TestReporterReadsNamedFormalAndForcedOrderStreams(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	outputs := filepath.Join(directory, "testlogs", "checks", "test.outputs")
	if err := os.MkdirAll(outputs, 0o755); err != nil {
		t.Fatal(err)
	}
	var event bazelEvent
	event.ID.Result = &citarget.ResultID{Label: "//example:checks"}
	for _, row := range []struct{ file, payload string }{
		{"forced-order-example-8RCm.jsonl", `{"Package":"example/one","Test":"TestForkOrder","Action":"fail"}`},
		{"formal-models.jsonl", `{"Package":"models:example","Test":"Safe","Action":"pass"}`},
		{"forced-order-example-jPQs.jsonl", `{"Package":"example/two","Test":"TestForkOrder","Action":"pass"}`},
	} {
		writeFile(t, filepath.Join(outputs, row.file), row.payload+"\n")
		event.Result.Outputs = append(event.Result.Outputs, struct {
			Name string `json:"name"`
			URI  string `json:"uri"`
		}{Name: "test.outputs/" + row.file, URI: "file:///captured/testlogs/checks/test.outputs/" + row.file})
	}
	reader := bazelCases{directory: directory}
	got, err := reader.read("sh_test rule", event)
	want := []citarget.Case{
		{Name: "example/one / TestForkOrder", Status: "fail"},
		{Name: "example/two / TestForkOrder", Status: "pass"},
		{Name: "models:example / Safe", Status: "pass"},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("named wrapper outputs gave %+v, %v; want %+v", got, err, want)
	}
}

// TestGoResultAssociationsKeepIdentityAndErrors reads Go results whose capture associates a
// test2json stream with each result identity (go-cases.jsonl): the first association of an
// identity wins, out of order too. A missing or unsafe stream withholds its whole target, a
// malformed shared index refuses the invocation, and a wrapper takes its cases from an
// association where it has one and from its JUnit report where it has none.
func TestGoResultAssociationsKeepIdentityAndErrors(t *testing.T) {
	t.Parallel()
	captured := readFixture(t, "testdata/capture-go/events.jsonl")
	first := citarget.ResultID{Label: "//example:go_test", Configuration: citarget.ConfigurationID{ID: "cfg"}, Run: 1, Shard: 1, Attempt: 1}
	second := first
	second.Run = 2
	association := func(id citarget.ResultID, events string) string {
		encoded, err := json.Marshal(map[string]any{"id": id, "events": events})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded) + "\n"
	}
	// junit is a JUnit report of one case, as a wrapper's inner go test writes it.
	const junit = `<testsuites><testsuite name="wrapper_inner.TestFromJUnit"><testcase classname="wrapper_inner" name="TestFromJUnit"></testcase></testsuite></testsuites>`
	for _, row := range []struct {
		name, kind, associations, want string
		cases                          [2][]citarget.Case
		badIndex                       bool
	}{
		{name: "out of order and first duplicate wins", kind: "go_test rule", associations: association(second, "two.jsonl") + association(first, "one.jsonl") + association(first, "../wrong.jsonl"),
			cases: [2][]citarget.Case{nil, {{Name: "TestSecond", Status: "pass"}}}},
		{name: "missing identity", kind: "go_test rule", associations: association(second, "two.jsonl"), want: "no case stream"},
		{name: "no association file", kind: "go_test rule", want: "no case stream"},
		{name: "malformed association", kind: "go_test rule", associations: "{", want: "malformed Go result/case association: unexpected EOF", badIndex: true},
		{name: "unsafe events path", kind: "go_test rule", associations: association(first, "../one.jsonl"), want: "local file"},
		{name: "missing events file", kind: "go_test rule", associations: association(first, "absent.jsonl"), want: "no such file"},
		{name: "a wrapper's association gives its cases whatever its kind", kind: "sh_test rule", associations: association(first, "one.jsonl") + association(second, "two.jsonl"),
			cases: [2][]citarget.Case{nil, {{Name: "TestSecond", Status: "pass"}}}},
		{name: "a wrapper with no association reads its JUnit", kind: "sh_test rule",
			cases: [2][]citarget.Case{{{Name: "wrapper_inner.TestFromJUnit / wrapper_inner / TestFromJUnit", Status: "pass"}}, {{Name: "wrapper_inner.TestFromJUnit / wrapper_inner / TestFromJUnit", Status: "pass"}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			for _, made := range []string{"cases", filepath.Join("testlogs", "example", "go_test")} {
				if err := os.MkdirAll(filepath.Join(directory, made), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			writeFile(t, filepath.Join(directory, "configs.json"), "[]")
			if row.associations != "" {
				writeFile(t, filepath.Join(directory, "go-cases.jsonl"), row.associations)
			}
			writeFile(t, filepath.Join(directory, "cases", "one.jsonl"), string(captured))
			writeFile(t, filepath.Join(directory, "cases", "two.jsonl"), "{\"Action\":\"pass\",\"Test\":\"TestSecond\"}\n")
			writeFile(t, filepath.Join(directory, "testlogs", "example", "go_test", "test.xml"), junit)
			var bep, records bytes.Buffer
			fmt.Fprintf(&bep, `{"id":{"targetConfigured":{"label":"//example:go_test"}},"configured":{"targetKind":%q}}`+"\n", row.kind)
			for _, id := range []citarget.ResultID{first, second} {
				var event bazelEvent
				event.ID.Result, event.Result.Status = &id, "PASSED"
				event.Result.Outputs = append(event.Result.Outputs, struct {
					Name string `json:"name"`
					URI  string `json:"uri"`
				}{Name: "test.xml", URI: "file:///captured/testlogs/example/go_test/test.xml"})
				if err := json.NewEncoder(&bep).Encode(event); err != nil {
					t.Fatal(err)
				}
				if err := json.NewEncoder(&records).Encode(citarget.Record{ID: id, Status: "PASSED", Execution: "executed"}); err != nil {
					t.Fatal(err)
				}
			}
			bep.WriteString(lastMessageEvent)
			writeFile(t, filepath.Join(directory, "bep.json"), bep.String())
			writeFile(t, filepath.Join(directory, "test-results.jsonl"), records.String())
			loaded, err := readBazelResults(directory, "checks", otherSHA, nil)
			if row.badIndex {
				if err == nil || !strings.Contains(err.Error(), row.want) || len(loaded.batches) != 0 || len(loaded.problems) != 0 {
					t.Fatalf("invalid shared index gave %+v, %v; want whole invocation refused with %q", loaded, err, row.want)
				}
				return
			}
			if row.want != "" {
				if err != nil || len(loaded.batches) != 0 || len(loaded.problems) != 1 ||
					loaded.problems[0].label != first.Label || !strings.Contains(loaded.problems[0].err.Error(), row.want) {
					t.Fatalf("invalid target stream gave %+v, %v; want no rows and one withheld target with %q", loaded, err, row.want)
				}
				return
			}
			batches := loaded.batches
			if err != nil || len(batches) != 1 || len(batches[0].Records) != 2 {
				t.Fatalf("Go associations gave %+v, %v", batches, err)
			}
			for index, record := range batches[0].Records {
				want := row.cases[index]
				if want == nil {
					if !slices.Contains(record.Cases, citarget.Case{Name: "TestNested/fails", Status: "fail"}) {
						t.Errorf("result %d took no case of its own stream one.jsonl: %+v", index, record.Cases)
					}
				} else if !slices.Equal(record.Cases, want) {
					t.Errorf("result %d gave cases %+v, want %+v", index, record.Cases, want)
				}
			}
		})
	}
}

// TestPlaywrightCasesKeepProjectsRetriesAndSkips reads a copy of tools/bazelci's captured
// two-project Playwright report (testdata/playwright-projects/command.txt).
func TestPlaywrightCasesKeepProjectsRetriesAndSkips(t *testing.T) {
	t.Parallel()
	cases, err := playwrightCases(readFixture(t, "testdata/playwright-projects/report.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 6 {
		t.Fatalf("captured two-project report cases=%d, want six: %+v", len(cases), cases)
	}
	passes, skips := 0, 0
	for _, test := range cases {
		switch test.Status {
		case "pass":
			passes++
		case "skip":
			skips++
		}
	}
	if passes != 4 || skips != 2 {
		t.Fatalf("captured eventual outcomes: %d pass, %d skip; %+v", passes, skips, cases)
	}
}

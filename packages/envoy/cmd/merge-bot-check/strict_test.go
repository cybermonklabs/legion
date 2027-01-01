package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

type strictClosedShape struct {
	closedObject
	Name    string     `json:"name"`
	Tester  string     `json:"tester" enum:"github|build"`
	Count   int64      `json:"count"`
	When    time.Time  `json:"when"`
	Ended   *time.Time `json:"ended"`
	Items   []string   `json:"items"`
	Comment string     `json:"comment,omitempty"`
}

type strictOpenShape struct {
	openObject
	ID int64 `json:"id"`
}

func strictShapeJSON(changes ...string) string {
	fields := map[string]any{
		"name":   "a",
		"tester": "build",
		"count":  1,
		"when":   "2026-12-24T10:00:00Z",
		"ended":  nil,
		"items":  []string{"x"},
	}
	for _, change := range changes {
		key, value, _ := strings.Cut(change, "=")
		if value == "" {
			delete(fields, key)
			continue
		}
		var parsed any
		if err := json.Unmarshal([]byte(value), &parsed); err != nil {
			panic(err)
		}
		fields[key] = parsed
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func TestDecodeStrictNamesTheGapAtItsPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, path, reason string
	}{
		{"a required key absent", strictShapeJSON("name="), "name", "is absent"},
		{"an optional key absent", strictShapeJSON("comment="), "", ""},
		{"null outside a pointer", strictShapeJSON(`items=null`), "items", "is null, and only a pointer takes null"},
		{"null into a pointer", strictShapeJSON(`ended=null`), "", ""},
		{"a key the shape does not hold", strictShapeJSON(`extra="x"`), "extra", "is a key the shape does not hold"},
		{"an enum outside its values", strictShapeJSON(`tester="shadow"`), "tester", "is not one of github, build"},
		{"a number where a string belongs", strictShapeJSON(`name=7`), "name", "is not a string"},
		{"a string where a number belongs", strictShapeJSON(`count="7"`), "count", "is not a number"},
		{"a time that is not RFC 3339", strictShapeJSON(`when="yesterday"`), "when", "is not an RFC 3339 time"},
		{"a list where an object belongs", `[]`, "", "is not an object"},
		{"not JSON", `{`, "", "is not JSON"},
		{"empty", ``, "", "is empty"},
		{"two documents", `{} {}`, "", "holds more than one JSON document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, g := decodeStrict[strictClosedShape]("the shape", []byte(tc.body), true)
			if tc.reason == "" {
				if len(g) > 0 {
					t.Fatalf("want no gap, got %v", g)
				}
				return
			}
			if !slices.ContainsFunc(g, func(x gap) bool { return x.path == tc.path && x.reason == tc.reason }) {
				t.Fatalf("want a gap at %q reading %q, got %v", tc.path, tc.reason, g)
			}
			for _, x := range g {
				if x.source != "the shape" {
					t.Fatalf("gap %v names no source", x)
				}
			}
		})
	}
}

func TestDecodeStrictLeavesAnOpenShapesExtraKeys(t *testing.T) {
	t.Parallel()
	row, g := decodeStrict[strictOpenShape]("a row", []byte(`{"id":7,"added_by_github":"later"}`), true)
	if len(g) > 0 {
		t.Fatalf("an open shape takes a key GitHub adds: %v", g)
	}
	if row.ID != 7 {
		t.Fatalf("id %d", row.ID)
	}
}

func TestDecodeStrictKeepsALargeGenerationWhole(t *testing.T) {
	t.Parallel()
	const generation = 1766570000000001
	body := []byte(`{"name":"bep.json","generation":1766570000000001,"size":1,"sha256":"ab"}`)
	object, g := decodeStrict[dispatchBuildObject]("an object", body, true)
	if len(g) > 0 {
		t.Fatalf("gaps %v", g)
	}
	if object.Generation != generation {
		t.Fatalf("generation %d, want %d: a read that rounds the generation reads another object", object.Generation, generation)
	}
}

func TestGapsScopeWhatTheyLeaveUnread(t *testing.T) {
	t.Parallel()
	var g gaps
	g.at("stagings", "is absent")
	g.item("stagings[1].sha", "s2", "is absent")
	if !g.whole() {
		t.Fatal("an unscoped gap leaves the source unread")
	}
	if about := g.about("s2"); len(about) != 2 {
		t.Fatalf("a scoped gap reaches its own key and the unscoped ones, got %v", about)
	}
	var scoped gaps
	scoped.item("stagings[1].sha", "s2", "is absent")
	if scoped.whole() {
		t.Fatal("an item gap leaves the rest of the list readable")
	}
	if reached := scoped.reaching("s1"); len(reached) != 0 {
		t.Fatalf("a source the verdict does not reach is not read, got %v", reached)
	}
	if reached := scoped.reaching("s1", "s2"); len(reached) != 1 {
		t.Fatalf("the verdict reaches s2, got %v", reached)
	}
}

func TestUniqueByScopesARepeatedKey(t *testing.T) {
	t.Parallel()
	jobs := []dispatchBuildJob{{Run: "a"}, {Run: "b"}, {Run: "a"}}
	byRun, g := uniqueBy("jobs", jobs, func(j dispatchBuildJob) string { return j.Run })
	if len(byRun) != 2 {
		t.Fatalf("indexed %d jobs", len(byRun))
	}
	if len(g) != 1 || g[0].path != "jobs[2]" || g[0].scope != "a" {
		t.Fatalf("want one gap at jobs[2] scoped to a, got %v", g)
	}
}

func TestReadTargetReportsLeavesTheOmittedFieldsAlone(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "strict", "target-reports.json"))
	if err != nil {
		t.Fatal(err)
	}
	batches, g := readTargetReports("the target-report route", raw)
	if len(g) > 0 {
		t.Fatalf("the fixture must read clean: %v", g)
	}
	if len(batches) != 1 || len(batches[0].Reports) != 2 {
		t.Fatalf("read %d batches", len(batches))
	}
	if batches[0].Reports[0].Failure != "" || batches[0].Reports[0].MissingOutput {
		t.Fatal("a report that omits failure and missing_output holds neither")
	}
}

func TestReadDispatchStagingsScopesARepeatedIdentity(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "strict", "dispatch-stagings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	stagings := tree["stagings"].([]any)
	tree["stagings"] = append(stagings, stagings[0])
	doubled, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	_, g := readDispatchStagings("the staging route", doubled)
	if !slices.Contains(g.paths(), "stagings[1]") {
		t.Fatalf("a repeated staging is a gap at the row that repeats it, got %v", g)
	}
	if g.whole() {
		t.Fatalf("a repeated identity is scoped to that identity, got %v", g)
	}
}

// TestReadDispatchStagingsReadsEveryEndOfABuildJob: the mirror reads each end that Dispatch's
// staging view gives a build Job, also deleted, and a gap at the end for any other.
func TestReadDispatchStagingsReadsEveryEndOfABuildJob(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "strict", "dispatch-stagings.json"))
	if err != nil {
		t.Fatal(err)
	}
	const end = `"end": "complete"`
	if !strings.Contains(string(raw), end) {
		t.Fatalf("the fixture holds no %s, so this test changes nothing", end)
	}
	for _, tc := range []struct {
		end string
		gap bool
	}{{"running", false}, {"complete", false}, {"lost", false}, {"deleted", false}, {"gone", true}} {
		t.Run(tc.end, func(t *testing.T) {
			t.Parallel()
			_, g := readDispatchStagings("the staging route", []byte(strings.Replace(string(raw), end, `"end": "`+tc.end+`"`, 1)))
			atEnd := slices.ContainsFunc(g.paths(), func(path string) bool { return strings.HasSuffix(path, "].end") })
			if atEnd != tc.gap || !tc.gap && len(g) > 0 {
				t.Fatalf("the end %q reads with the gaps %v; want a gap at the end: %t", tc.end, g, tc.gap)
			}
		})
	}
}

// TestReadDispatchStagingsReadsEveryRoleOfABuildJob: the mirror reads each role that Dispatch's
// staging view gives a build Job, the inventory Job's too, and a gap at the role for any other.
func TestReadDispatchStagingsReadsEveryRoleOfABuildJob(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "strict", "dispatch-stagings.json"))
	if err != nil {
		t.Fatal(err)
	}
	const role = `"role": "plan"`
	if !strings.Contains(string(raw), role) {
		t.Fatalf("the fixture holds no %s, so this test changes nothing", role)
	}
	for _, tc := range []struct {
		role string
		gap  bool
	}{{"plan", false}, {"inventory", false}, {"part", false}, {"survey", true}} {
		t.Run(tc.role, func(t *testing.T) {
			t.Parallel()
			_, g := readDispatchStagings("the staging route", []byte(strings.Replace(string(raw), role, `"role": "`+tc.role+`"`, 1)))
			atRole := slices.ContainsFunc(g.paths(), func(path string) bool { return strings.HasSuffix(path, "].role") })
			if atRole != tc.gap || !tc.gap && len(g) > 0 {
				t.Fatalf("the role %q reads with the gaps %v; want a gap at the role: %t", tc.role, g, tc.gap)
			}
		})
	}
}

func TestBuildExitReadsTheFirstFieldOfGroupExit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		exit       int
		gap        bool
	}{
		{"one field", "0", 0, false},
		{"two fields", "3 0", 3, false},
		{"empty", "", 0, true},
		{"not a number", "killed", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exit, g := buildExit(dispatchBuildJob{Run: "r1", GroupExit: tc.text}, "group_exit")
			if tc.gap != (len(g) > 0) {
				t.Fatalf("gaps %v", g)
			}
			if exit != tc.exit {
				t.Fatalf("exit %d, want %d", exit, tc.exit)
			}
			for _, x := range g {
				if x.scope != "r1" {
					t.Fatalf("an unreadable exit is scoped to its part, got %v", x)
				}
			}
		})
	}
}

func TestReadObjectRefusesAnotherGeneration(t *testing.T) {
	t.Parallel()
	want := dispatchBuildObject{Name: "bep.json", Generation: 17, Size: 20, SHA256: "ab"}
	for _, tc := range []struct {
		name string
		got  objectRead
		path string
	}{
		{"absent", objectRead{Name: "bep.json"}, "objects[0]"},
		{"another generation", objectRead{Name: "bep.json", Generation: 18, Size: 20, SHA256: "ab", Present: true}, "objects[0].generation"},
		{"another size", objectRead{Name: "bep.json", Generation: 17, Size: 21, SHA256: "ab", Present: true}, "objects[0].size"},
		{"another digest", objectRead{Name: "bep.json", Generation: 17, Size: 20, SHA256: "cd", Present: true}, "objects[0].sha256"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := readObject("objects[0]", want, tc.got)
			if !slices.Contains(g.paths(), tc.path) {
				t.Fatalf("want a gap at %s, got %v", tc.path, g)
			}
			if g.whole() {
				t.Fatalf("an object's gap is scoped to that object, got %v", g)
			}
		})
	}
	if g := readObject("objects[0]", want, objectRead{Name: "bep.json", Generation: 17, Size: 20, SHA256: "AB", Present: true}); len(g) > 0 {
		t.Fatalf("a digest differing only in case is the same digest: %v", g)
	}
}

const bepOneShardPassed = `{"id":{"started":{"uuid":"u1","command":"test"}},"started":{"uuid":"u1","command":"test"}}
{"id":{"testResult":{"label":"//pkg:a_test","run":1,"shard":1,"attempt":1}},"testResult":{"status":"PASSED","testActionOutput":[{"name":"test.xml","uri":"file:///out/pkg/a_test/shard_1_of_2/test.xml"}]}}
{"id":{"testResult":{"label":"//pkg:a_test","run":1,"shard":2,"attempt":1}},"testResult":{"status":"PASSED","testActionOutput":[{"name":"test.xml","uri":"file:///out/pkg/a_test/shard_2_of_2/test.xml"}]}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS","code":0}},"lastMessage":true}
`

const bepTwoRunsPassed = `{"id":{"started":{"uuid":"u2","command":"test"}},"started":{"uuid":"u2","command":"test"}}
{"id":{"testResult":{"label":"//pkg:flaky_test","run":1,"shard":1,"attempt":1}},"testResult":{"status":"PASSED","testActionOutput":[{"name":"test.xml","uri":"file:///out/pkg/flaky_test/run_1_of_2/test.xml"}]}}
{"id":{"testResult":{"label":"//pkg:flaky_test","run":2,"shard":1,"attempt":1}},"testResult":{"status":"PASSED","testActionOutput":[{"name":"test.xml","uri":"file:///out/pkg/flaky_test/run_2_of_2/test.xml"}]}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS","code":0}},"lastMessage":true}
`

const bepTwoAttemptsOfOneShard = `{"id":{"started":{"uuid":"u3","command":"test"}},"started":{"uuid":"u3","command":"test"}}
{"id":{"testResult":{"label":"//pkg:retried_test","run":1,"shard":1,"attempt":1}},"testResult":{"status":"FAILED","testActionOutput":[{"name":"test.xml","uri":"file:///out/pkg/retried_test/shard_1_of_1/test.xml"}]}}
{"id":{"testResult":{"label":"//pkg:retried_test","run":1,"shard":1,"attempt":2}},"testResult":{"status":"PASSED","testActionOutput":[{"name":"test.xml","uri":"file:///out/pkg/retried_test/shard_1_of_1/test.xml"}]}}
{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS","code":0}},"lastMessage":true}
`

const junitEmptySuite = `<testsuite name="empty"/>`

const junitOneCase = `<testsuites><testsuite name="pkg/a_test" tests="1"><testcase name="TestOne" status="run"/></testsuite></testsuites>`

func TestReadBEPPositionsNamesEveryShard(t *testing.T) {
	t.Parallel()
	positions, g := readBEPPositions("bep.json", strings.NewReader(bepOneShardPassed))
	if len(g) > 0 {
		t.Fatalf("gaps %v", g)
	}
	read := positions["//pkg:a_test"]
	if len(read) != 2 || read[0].Directory != "shard_1_of_2" || read[1].Directory != "shard_2_of_2" {
		t.Fatalf("positions %+v", read)
	}
}

func TestReadBEPPositionsRefusesAStreamWithNoLastMessage(t *testing.T) {
	t.Parallel()
	short := strings.TrimSuffix(bepOneShardPassed, `{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"SUCCESS","code":0}},"lastMessage":true}`+"\n")
	_, g := readBEPPositions("bep.json", strings.NewReader(short))
	if len(g) != 1 || g[0].scope != "" {
		t.Fatalf("a stream that stops short is whole evidence of nothing, got %v", g)
	}
}

// The target-report producer sets missing_output and leaves result empty when ANY run or shard
// position of a target lacks valid XML, so a reader that takes any XML for the target as the
// target's evidence reads an incomplete report as a complete one.
func TestReadJUnitPositionsNeedsEveryPosition(t *testing.T) {
	t.Parallel()
	positions, g := readBEPPositions("bep.json", strings.NewReader(bepOneShardPassed))
	if len(g) > 0 {
		t.Fatal(g)
	}
	target := "//pkg:a_test"
	for _, tc := range []struct {
		name        string
		files       map[string]string
		gapAt       string
		finalStatus string
	}{
		{"every position parsed", map[string]string{"shard_1_of_2": junitOneCase, "shard_2_of_2": junitOneCase}, "", "PASSED"},
		{"one listed position cannot be fetched", map[string]string{"shard_1_of_2": junitOneCase}, "//pkg:a_test.shard_2_of_2", ""},
		{"one position zero bytes", map[string]string{"shard_1_of_2": junitOneCase, "shard_2_of_2": ""}, "//pkg:a_test.shard_2_of_2", ""},
		{"one position unparseable", map[string]string{"shard_1_of_2": junitOneCase, "shard_2_of_2": "<testsuites>"}, "//pkg:a_test.shard_2_of_2", ""},
		{"one position holds another root", map[string]string{"shard_1_of_2": junitOneCase, "shard_2_of_2": "<coverage/>"}, "//pkg:a_test.shard_2_of_2", ""},
		{"one position holds a second root", map[string]string{"shard_1_of_2": junitOneCase, "shard_2_of_2": junitEmptySuite + "<coverage/>"}, "//pkg:a_test.shard_2_of_2", ""},
		{"one position holds a suppressed case", map[string]string{"shard_1_of_2": junitOneCase, "shard_2_of_2": `<testsuite><testcase name="DISABLED_test_not_run" status="notrun" result="suppressed"/></testsuite>`}, "", "SKIPPED"},
		{"one position repeats status", map[string]string{"shard_1_of_2": junitOneCase, "shard_2_of_2": `<testsuite><testcase name="disabled" status="notrun" status="run"/></testsuite>`}, "//pkg:a_test.shard_2_of_2", ""},
		{"one position repeats result", map[string]string{"shard_1_of_2": junitOneCase, "shard_2_of_2": `<testsuite><testcase name="disabled" result="suppressed" result="completed"/></testsuite>`}, "//pkg:a_test.shard_2_of_2", ""},
		{"one position has a same-namespace status alias", map[string]string{"shard_1_of_2": junitOneCase, "shard_2_of_2": `<testsuite xmlns="urn:fixture"><testcase name="disabled" status="notrun" xmlns:x="urn:fixture" x:status="run"/></testsuite>`}, "", "SKIPPED"},
		{"one position has a same-namespace result alias", map[string]string{"shard_1_of_2": junitOneCase, "shard_2_of_2": `<testsuite xmlns="urn:fixture"><testcase name="disabled" result="suppressed" xmlns:x="urn:fixture" x:result="completed"/></testsuite>`}, "", "SKIPPED"},
		{"one position puts a case outside a suite", map[string]string{"shard_1_of_2": junitOneCase, "shard_2_of_2": `<testsuites><testcase name="orphan"/></testsuites>`}, "//pkg:a_test.shard_2_of_2", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			junit, read := readJUnitPositions("the test reports", target, positions[target], func(testPosition) bool { return true }, func(at testPosition) ([]byte, error) {
				text, held := tc.files[at.Directory]
				if !held {
					return nil, os.ErrNotExist
				}
				return []byte(text), nil
			})
			cases := junit.Cases
			if tc.gapAt == "" {
				if len(read) > 0 {
					t.Fatalf("every position parsed, and the reader gives %v", read)
				}
				if len(cases) != 2 {
					t.Fatalf("read %d cases over two positions", len(cases))
				}
				if cases[0].Status != "PASSED" || cases[1].Status != tc.finalStatus {
					t.Fatalf("position results %q and %q, want PASSED and %s", cases[0].Status, cases[1].Status, tc.finalStatus)
				}
				return
			}
			if !slices.Contains(read.paths(), tc.gapAt) {
				t.Fatalf("want a gap at %s, got %v", tc.gapAt, read)
			}
			if read.whole() {
				t.Fatalf("a position's gap is scoped to its target, got %v", read)
			}
			if read[0].scope != target {
				t.Fatalf("gap %v is not scoped to the target", read[0])
			}
		})
	}
}

// A legitimately sharded or repeated target reads as complete evidence: every position parsed,
// its cases read from each one, and no gap.
func TestReadJUnitPositionsReadsEveryPositionOfAWholeTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stream, target string
		directories          []string
	}{
		{"two shards", bepOneShardPassed, "//pkg:a_test", []string{"shard_1_of_2", "shard_2_of_2"}},
		{"two runs", bepTwoRunsPassed, "//pkg:flaky_test", []string{"run_1_of_2", "run_2_of_2"}},
		{"two attempts of one shard", bepTwoAttemptsOfOneShard, "//pkg:retried_test", []string{"shard_1_of_1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			positions, g := readBEPPositions("bep.json", strings.NewReader(tc.stream))
			if len(g) > 0 {
				t.Fatal(g)
			}
			read := positions[tc.target]
			if len(read) != len(tc.directories) {
				t.Fatalf("the stream names %d positions, want %d", len(read), len(tc.directories))
			}
			for i, directory := range tc.directories {
				if read[i].Directory != directory {
					t.Fatalf("position %d is %q, want %q", i, read[i].Directory, directory)
				}
			}
			junit, gaps := readJUnitPositions("the test reports", tc.target, read, func(testPosition) bool { return true }, func(testPosition) ([]byte, error) {
				return []byte(junitOneCase), nil
			})
			cases := junit.Cases
			if len(gaps) > 0 {
				t.Fatalf("a target whose every position parsed is complete evidence: %v", gaps)
			}
			if len(cases) != len(tc.directories) {
				t.Fatalf("read %d cases over %d positions", len(cases), len(tc.directories))
			}
			for i, c := range cases {
				if c.Positions != tc.target+"."+tc.directories[i] {
					t.Fatalf("case %d came from %q", i, c.Positions)
				}
			}
		})
	}
}

// Dispatch accepts a well-formed suite with no case, so a position whose XML parses is whole
// evidence even when it holds no testcase. Only a target with no position at all is a gap.
func TestReadJUnitPositionsTakesAWellFormedSuiteWithNoCase(t *testing.T) {
	t.Parallel()
	positions, g := readBEPPositions("bep.json", strings.NewReader(bepOneShardPassed))
	if len(g) > 0 {
		t.Fatal(g)
	}
	target := "//pkg:a_test"
	junit, read := readJUnitPositions("the test reports", target, positions[target], func(testPosition) bool { return true }, func(at testPosition) ([]byte, error) {
		if at.Directory == "shard_2_of_2" {
			return []byte(junitEmptySuite), nil
		}
		return []byte(junitOneCase), nil
	})
	cases := junit.Cases
	if len(read) > 0 {
		t.Fatalf("a suite with no case is a whole position: %v", read)
	}
	if len(cases) != 1 {
		t.Fatalf("read %d cases, want the one the other position holds", len(cases))
	}
}

// A position the manifest lists no object for is PROVEN absent: the producer serves it as
// missing_output with an empty result, and the reader must not read it as unread.
func TestReadJUnitPositionsProvesAnUnlistedPositionAbsent(t *testing.T) {
	t.Parallel()
	positions, g := readBEPPositions("bep.json", strings.NewReader(bepOneShardPassed))
	if len(g) > 0 {
		t.Fatal(g)
	}
	target := "//pkg:a_test"
	junit, read := readJUnitPositions("the test reports", target, positions[target],
		func(at testPosition) bool { return at.Directory == "shard_1_of_2" },
		func(at testPosition) ([]byte, error) {
			if at.Directory != "shard_1_of_2" {
				t.Fatalf("a position the manifest does not list opens no object: %s", at.Directory)
			}
			return []byte(junitOneCase), nil
		})
	if len(read) > 0 {
		t.Fatalf("an unlisted position is proven absent, not unread: %v", read)
	}
	if len(junit.Missing) != 1 || junit.Missing[0] != target+".shard_2_of_2" {
		t.Fatalf("missing %v", junit.Missing)
	}
	if len(junit.Cases) != 1 {
		t.Fatalf("read %d cases from the listed position", len(junit.Cases))
	}
}

func TestReadJUnitPositionsRefusesATargetWithNoPosition(t *testing.T) {
	t.Parallel()
	_, g := readJUnitPositions("the test reports", "//pkg:a_test", nil, nil, func(testPosition) ([]byte, error) {
		t.Fatal("a target with no position opens no file")
		return nil, nil
	})
	if len(g) != 1 || g[0].scope != "//pkg:a_test" {
		t.Fatalf("gaps %v", g)
	}
}

func TestRequirePinnedBaselineRefusesAnEmptyRead(t *testing.T) {
	t.Parallel()
	if g := requirePinnedBaseline("the baseline", approvedBaselineRuns, approvedBaselineMinutes); len(g) > 0 {
		t.Fatalf("the pin must read clean: %v", g)
	}
	if g := requirePinnedBaseline("the baseline", 0, approvedBaselineMinutes); len(g) != 1 || g[0].reason != "enumerated nothing" {
		t.Fatalf("an instrument that enumerated nothing is UNKNOWN, got %v", g)
	}
	if g := requirePinnedBaseline("the baseline", 12216, approvedBaselineMinutes); len(g) != 1 {
		t.Fatalf("a baseline that is not the approved one is a gap, got %v", g)
	}
}

func TestGitBlobTellsAbsentFromUnread(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "checker@example.invalid"},
		{"config", "user.name", "checker"},
	} {
		gitRun(t, dir, args...)
	}
	if err := os.WriteFile(filepath.Join(dir, "held.txt"), []byte("held\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", "held.txt")
	gitRun(t, dir, "commit", "-q", "-m", "one")
	text, present, g := gitBlob(t.Context(), dir, "HEAD", "held.txt")
	if len(g) > 0 || !present || text != "held\n" {
		t.Fatalf("present=%v text=%q gaps=%v", present, text, g)
	}
	if _, present, g = gitBlob(t.Context(), dir, "HEAD", "absent.txt"); len(g) > 0 || present {
		t.Fatalf("a path the tree does not hold is absent, not unread: present=%v gaps=%v", present, g)
	}
	if _, present, g = gitBlob(t.Context(), dir, "no-such-ref", "held.txt"); len(g) != 1 || present {
		t.Fatalf("a ref the checkout does not hold is unread, not absent: present=%v gaps=%v", present, g)
	}
}

// TestStrictShapesRoundTrip holds the record contract: a strict decode, a recording of what was
// decoded and a second strict decode give the same shape and the same bytes, so --record loses
// nothing the first read held.
func TestStrictShapesRoundTrip(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fixture string
		read    func([]byte) (any, gaps)
	}{
		{"dispatch-stagings.json", func(raw []byte) (any, gaps) {
			read, g := decodeStrict[dispatchStagings]("the staging route", raw, true)
			return read, g
		}},
		{"dispatch-journal.json", func(raw []byte) (any, gaps) {
			read, g := decodeStrict[dispatchJournal]("the journal route", raw, true)
			return read, g
		}},
		{"target-reports.json", func(raw []byte) (any, gaps) {
			read, g := decodeStrict[dispatchTargetReports]("the target-report route", raw, true)
			return read, g
		}},
		{"github-list.json", func(raw []byte) (any, gaps) {
			read, g := decodeStrict[listPages]("a recorded GitHub list", raw, true)
			return read, g
		}},
		{"audit-rows.json", func(raw []byte) (any, gaps) {
			read, g := decodeStrict[auditLogRead]("the audit read", raw, true)
			return read, g
		}},
		{"query-run.json", func(raw []byte) (any, gaps) {
			read, g := decodeStrict[queryRunFile]("the query run", raw, true)
			return read, g
		}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()
			raw, err := os.ReadFile(filepath.Join("testdata", "strict", tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			first, g := tc.read(raw)
			if len(g) > 0 {
				t.Fatalf("the fixture must read clean: %v", g)
			}
			recorded, err := json.MarshalIndent(first, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			second, again := tc.read(recorded)
			if len(again) > 0 {
				t.Fatalf("the recording must read clean: %v", again)
			}
			rerecorded, err := json.MarshalIndent(second, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if string(recorded) != string(rerecorded) {
				t.Fatalf("a recording of the record differs:\n%s\n%s", recorded, rerecorded)
			}
		})
	}
}

func TestReadListPagesFollowsTheServerCursor(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/runs" && r.URL.Query().Get("page") == "1":
			w.Header().Set("Link", fmt.Sprintf(`<http://%s/repositories/42/runs?after=cursor>; rel="next"`, r.Host))
			_, _ = fmt.Fprint(w, `{"total_count":2,"items":[{"id":1}]}`)
		case r.URL.Path == "/repositories/42/runs" && r.URL.Query().Get("after") == "cursor":
			_, _ = fmt.Fprint(w, `{"total_count":2,"items":[{"id":2}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := apiClient{github: srv.URL, http: srv.Client()}
	pages, err := c.readListPages(t.Context(), listRead{key: "items"}, "/runs")
	if err != nil {
		t.Fatal(err)
	}
	rows, g := listRows[strictOpenShape](pages, false)
	if len(g) != 0 || len(rows) != 2 || rows[0].ID != 1 || rows[1].ID != 2 {
		t.Fatalf("read %+v, gaps %v; want IDs 1 and 2 from both pages", rows, g)
	}
}

func TestReadListPagesRejectsARepeatedNextLink(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Link", fmt.Sprintf(`<http://%s/runs?page=1&per_page=100>; rel="next"`, r.Host))
		_, _ = fmt.Fprint(w, `[{"id":1}]`)
	}))
	defer srv.Close()
	c := apiClient{github: srv.URL, http: srv.Client()}
	_, err := c.readListPages(t.Context(), listRead{maxPages: 3}, "/runs")
	if err == nil || requests.Load() != 1 || !strings.Contains(err.Error(), "repeats") {
		t.Fatalf("read made %d requests and returned %v; want a repeated link error without rereading the page", requests.Load(), err)
	}
}

func TestReadListPagesRefusesAnOffOriginRedirect(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = fmt.Fprint(w, `{"total_count":2,"items":[{"id":2}]}`)
	}))
	defer foreign.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			http.Redirect(w, r, foreign.URL+"/runs", http.StatusFound)
			return
		}
		w.Header().Set("Link", fmt.Sprintf(`<http://%s/runs?page=2>; rel="next"`, r.Host))
		_, _ = fmt.Fprint(w, `{"total_count":2,"items":[{"id":1}]}`)
	}))
	defer api.Close()
	c := apiClient{github: api.URL, http: api.Client(), githubToken: "test-token"}
	_, err := c.readListPages(t.Context(), listRead{key: "items"}, "/runs")
	if err == nil || !strings.Contains(err.Error(), "redirect") || requests.Load() != 0 {
		t.Fatalf("read returned %v and sent %d requests to the other origin; want a redirect error without a request", err, requests.Load())
	}
}

func TestDecodeStrictRefusesAmbiguousMembers(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{"id":7,"id":9}`, `{"id":7,"ID":9}`, `{"ID":9,"id":7}`, `{"id":7,"\u0069d":9}`} {
		if row, g := decodeStrict[strictOpenShape]("the row", []byte(raw), false); row.ID != 0 || len(g) == 0 {
			t.Errorf("decoded %s as %+v with gaps %v; want no identity from an ambiguous row", raw, row, g)
		}
	}
	const object = `{"name":"bep.json","generation":7,"generation":9,"size":123,"sha256":"abc"}`
	if row, g := decodeStrict[dispatchBuildObject]("the object", []byte(object), true); row.Generation != 0 || !slices.Contains(g.paths(), "generation") {
		t.Errorf("decoded %+v with gaps %v; want no generation from an ambiguous object", row, g)
	}
	const data = `{"id":7,"Extra":1,"extra":2}`
	if row, g := decodeStrict[strictOpenShape]("the row", []byte(data), false); row.ID != 7 || len(g) != 0 {
		t.Errorf("decoded %+v with gaps %v; distinct extra keys of an open row must remain allowed", row, g)
	}
}

func TestReadListPagesPreservesIncompleteFromEveryPage(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "1":
			w.Header().Set("Link", fmt.Sprintf(`<http://%s/items?page=2>; rel="next"`, r.Host))
			_, _ = fmt.Fprint(w, `{"total_count":2,"incomplete_results":false,"items":[{"id":1}]}`)
		case "2":
			_, _ = fmt.Fprint(w, `{"total_count":2,"incomplete_results":true,"items":[{"id":2}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := apiClient{github: srv.URL, http: srv.Client()}
	pages, err := c.readListPages(t.Context(), listRead{key: "items"}, "/items")
	if err != nil {
		t.Fatal(err)
	}
	if g := pages.complete(); len(pages.Rows) != 2 || !slices.Contains(g.paths(), "incomplete_results") {
		t.Fatalf("read %+v with gaps %v; the second page must make the list incomplete", pages, g)
	}
}

func TestReadListPagesFollowsNextAcrossMultipleLinkFields(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "1":
			w.Header().Add("Link", fmt.Sprintf(`<http://%s/items?page=2>; rel="last"`, r.Host))
			w.Header().Add("Link", fmt.Sprintf(`<http://%s/items?page=2>; rel="next"`, r.Host))
			_, _ = fmt.Fprint(w, `[{"id":1}]`)
		case "2":
			_, _ = fmt.Fprint(w, `[{"id":2}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := apiClient{github: srv.URL, http: srv.Client()}
	pages, err := c.readListPages(t.Context(), listRead{}, "/items")
	if err != nil {
		t.Fatal(err)
	}
	rows, g := listRows[strictOpenShape](pages, false)
	if len(g) != 0 || len(rows) != 2 || rows[0].ID != 1 || rows[1].ID != 2 {
		t.Fatalf("read %+v with gaps %v; want both pages", rows, g)
	}
}

func TestStagingWindowRejectsIncompleteGitHubCollections(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/project/actions/runs":
			_, _ = fmt.Fprint(w, `{"total_count":0,"incomplete_results":true,"workflow_runs":[]}`)
		case "/repos/acme/project/actions/runs/123/attempts/1/jobs":
			_, _ = fmt.Fprint(w, `{"total_count":0,"incomplete_results":true,"jobs":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := apiClient{github: srv.URL, http: srv.Client()}
	p := windowPush{Ref: "refs/heads/automation/merge-bot/1", After: "abcdef"}
	if runs, _, err := c.windowRuns(t.Context(), "acme/project", *fixtureActions(t), p); err == nil || !strings.Contains(err.Error(), "incomplete_results") {
		t.Errorf("read runs %v, err %v; want an incomplete workflow-run error", runs, err)
	}
	if jobs, _, err := c.windowJobs(t.Context(), "acme/project", 123); err == nil || !strings.Contains(err.Error(), "incomplete_results") {
		t.Errorf("read jobs %v, err %v; want an incomplete job error", jobs, err)
	}
}

func TestReadJUnitMatchesProducerCaseStatus(t *testing.T) {
	t.Parallel()
	xml := `<testsuite><testcase name="pass" status="run"/><testcase name="skip"><skipped/></testcase><testcase name="fail"><failure/></testcase></testsuite>`
	cases, err := readJUnit([]byte(xml))
	if err != nil || len(cases) != 3 {
		t.Fatalf("read %+v, %v; want three JUnit cases", cases, err)
	}
	for i, want := range []string{"PASSED", "SKIPPED", "FAILED"} {
		if cases[i].Status != want {
			t.Errorf("case %s has status %q, want %q", cases[i].Name, cases[i].Status, want)
		}
	}
}

func TestReadJUnitSuppressionAttributeSpellings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, attrs, child, status string
	}{
		{"normal result", `status="run" result="completed"`, "", "PASSED"},
		{"qualified normal result", `x:status="run" x:result="completed"`, "", "PASSED"},
		{"unrelated attribute", `status="run" x:note="suppressed"`, "", "PASSED"},
		{"skipped child", `status="run" result="completed"`, "<skipped/>", "SKIPPED"},
		{"status only", `status="notrun"`, "", "SKIPPED"},
		{"result only", `result="suppressed"`, "", "SKIPPED"},
		{"skipped result only", `result="skipped"`, "", "SKIPPED"},
		{"both markers", `status="notrun" result="suppressed"`, "", "SKIPPED"},
		{"qualified status only", `x:status="notrun"`, "", "SKIPPED"},
		{"qualified result only", `x:result="suppressed"`, "", "SKIPPED"},
		{"qualified skipped result only", `x:result="skipped"`, "", "SKIPPED"},
		{"both qualified", `x:status="notrun" y:result="suppressed"`, "", "SKIPPED"},
		{"unqualified suppression then qualified run", `status="notrun" x:status="run"`, "", "SKIPPED"},
		{"qualified run then unqualified suppression", `x:status="run" status="notrun"`, "", "SKIPPED"},
		{"qualified suppression then unqualified run", `x:status="notrun" status="run"`, "", "SKIPPED"},
		{"unqualified run then qualified suppression", `status="run" x:status="notrun"`, "", "SKIPPED"},
		{"unqualified suppression then qualified completion", `result="suppressed" x:result="completed"`, "", "SKIPPED"},
		{"qualified completion then unqualified suppression", `x:result="completed" result="suppressed"`, "", "SKIPPED"},
		{"qualified suppression then unqualified completion", `x:result="suppressed" result="completed"`, "", "SKIPPED"},
		{"unqualified completion then qualified suppression", `result="completed" x:result="suppressed"`, "", "SKIPPED"},
		{"entity spelling", `x:result="supp&#114;essed"`, "", "SKIPPED"},
		{"failure takes precedence", `x:status="notrun" result="suppressed"`, "<skipped/><failure/>", "FAILED"},
		{"error takes precedence", `status="notrun" x:result="suppressed"`, "<error/><skipped/>", "FAILED"},
		{"repeated status", `status="notrun" status="run"`, "", ""},
		{"repeated status reversed", `status="run" status="notrun"`, "", ""},
		{"repeated result", `result="suppressed" result="completed"`, "", ""},
		{"repeated result reversed", `result="completed" result="suppressed"`, "", ""},
		{"repeated namespace name", `x:status="notrun" z:status="run"`, "", ""},
		{"repeated qualified result", `x:result="completed" x:result="suppressed"`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			xml := `<testsuite xmlns="urn:fixture" xmlns:x="urn:fixture" xmlns:y="urn:fixture" xmlns:z="urn:fixture">` +
				`<testcase name="case" classname="suite" ` + tc.attrs + `>` + tc.child + `</testcase></testsuite>`
			cases, err := readJUnit([]byte(xml))
			if tc.status == "" {
				if len(cases) != 0 || err == nil || !strings.Contains(err.Error(), "repeats attribute") {
					t.Fatalf("read %+v, %v; repeated attributes must leave the position unreadable", cases, err)
				}
				return
			}
			want := junitCase{Name: "case", Class: "suite", Status: tc.status, Failed: tc.status == "FAILED"}
			if err != nil || len(cases) != 1 || cases[0] != want {
				t.Fatalf("read %+v, %v; want %+v", cases, err, want)
			}
		})
	}
}

func TestReadJUnitPositionsRequiresUnambiguousOutcomes(t *testing.T) {
	t.Parallel()
	const target = "//pkg:a_test"
	const path = target + ".shard_1_of_2"
	position := testPosition{Directory: "shard_1_of_2"}
	for _, tc := range []struct {
		name, report, reason string
	}{
		{"uppercase status", `<testsuite><testcase name="case" status="NOTRUN"/></testsuite>`, `status="NOTRUN"`},
		{"mixed-case result", `<testsuite><testcase name="case" result="Suppressed"/></testsuite>`, `result="Suppressed"`},
		{"padded status", `<testsuite><testcase name="case" status=" notrun "/></testsuite>`, `status=" notrun "`},
		{"cancelled result", `<testsuite><testcase name="case" result="cancelled"/></testsuite>`, `result="cancelled"`},
		{"interrupted status", `<testsuite><testcase name="case" status="interrupted"/></testsuite>`, `status="interrupted"`},
		{"empty result", `<testsuite><testcase name="case" result=""/></testsuite>`, `result=""`},
		{"foreign result beside completion", `<testsuite xmlns:x="urn:runner"><testcase name="case" result="completed" x:result="deferred-by-runner"/></testsuite>`, `result="deferred-by-runner"`},
		{"foreign skipped", `<testsuite xmlns:p="urn:x"><testcase name="case" p:skipped="true"/></testsuite>`, ""},
		{"foreign status", `<testsuite xmlns:p="urn:x"><testcase name="case" p:status="notrun"/></testsuite>`, ""},
		{"foreign result", `<testsuite xmlns:p="urn:x"><testcase name="case" p:result="suppressed"/></testsuite>`, ""},
		{"foreign time alongside canonical time", `<testsuite xmlns:p="urn:metrics"><testcase name="case" time="0.1" p:time="0.2"/></testsuite>`, ""},
		{"foreign note", `<testsuite xmlns:p="urn:metrics"><testcase name="case" p:note="label"/></testsuite>`, ""},
		{"foreign extension", `<testsuite xmlns:p="urn:metrics"><testcase name="case" p:elapsed_nanos="20"/></testsuite>`, ""},
		{"foreign group", `<testsuite xmlns:p="urn:x"><testcase name="case" p:group="smoke"/></testsuite>`, ""},
		{"foreign name alongside the case name", `<testsuite xmlns:p="urn:x"><testcase name="case" p:name="other"/></testsuite>`, ""},
		{"foreign name alone", `<testsuite xmlns:p="urn:x"><testcase p:name="other"/></testsuite>`, "without a name"},
		{"foreign status alongside report alias", `<testsuite xmlns="urn:junit" xmlns:x="urn:junit" xmlns:y="urn:other"><testcase name="case" x:status="run" y:status="notrun"/></testsuite>`, ""},
		{"XML status outside the report namespace", `<testsuite><testcase name="case" xml:status="notrun"/></testsuite>`, ""},
		{"report URI cannot make XML status JUnit", `<xml:testsuite><xml:testcase name="case" xml:status="notrun"/></xml:testsuite>`, "reserved namespace"},
		{"XML namespace cannot supply testcase name", `<xml:testsuite><xml:testcase name="case" xml:name="other"/></xml:testsuite>`, "reserved namespace"},
		{"XML namespace cannot supply testcase classname", `<xml:testsuite><xml:testcase name="case" classname="suite" xml:classname="other"/></xml:testsuite>`, "reserved namespace"},
		{"Schema instance namespace cannot be the report namespace", `<i:testsuite xmlns:i="http://www.w3.org/2001/XMLSchema-instance"><i:testcase name="case"/></i:testsuite>`, "reserved namespace"},
		{"nil testcase", `<testsuite xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><testcase name="case" xsi:nil="true"/></testsuite>`, `xsi:nil="true"`},
		{"nil testcase with alias and numeric boolean", `<testsuite xmlns:i="http://www.w3.org/2001/XMLSchema-instance"><testcase name="case" i:nil="&#x9;1"/></testsuite>`, "is nil"},
		{"malformed nil value", `<testsuite xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><testcase name="case" xsi:nil="yes"/></testsuite>`, `invalid xsi:nil value "yes"`},
		{"nil false", `<testsuite xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><testcase name="case" xsi:nil="false"/></testsuite>`, ""},
		{"nil zero", `<testsuite xmlns:i="http://www.w3.org/2001/XMLSchema-instance"><testcase name="case" i:nil="0"/></testsuite>`, ""},
		{"vendor nil with the xsi prefix", `<testsuite xmlns:xsi="urn:vendor"><testcase name="case" xsi:nil="true"/></testsuite>`, ""},
		{"nil without the Schema instance namespace", `<testsuite><testcase name="case" nil="true"/></testsuite>`, `unrecognised JUnit testcase attribute "nil"`},
		{"nil suite inside report list", `<testsuites xmlns:i="http://www.w3.org/2001/XMLSchema-instance"><testsuite i:nil="true"/></testsuites>`, `JUnit <testsuite> is nil`},
		{"nil suite list", `<testsuites xmlns:i="http://www.w3.org/2001/XMLSchema-instance" i:nil="true"/>`, `JUnit <testsuites> is nil`},
		{"ambiguous testcase name", `<testsuite xmlns="urn:junit" xmlns:p="urn:junit"><testcase name="case" p:name="other"/></testsuite>`, `repeats attribute "name"`},
		{"ambiguous testcase classname", `<testsuite xmlns="urn:junit" xmlns:p="urn:junit"><testcase name="case" classname="" p:classname="other"/></testsuite>`, `repeats attribute "classname"`},
		{"defaulted status", `<!DOCTYPE testsuite [<!ATTLIST testcase status CDATA "notrun">]><testsuite><testcase name="case"/></testsuite>`, "DOCTYPE"},
		{"defaulted qualified result", `<!DOCTYPE testsuite [<!ATTLIST testcase x:result CDATA "suppressed">]><testsuite xmlns:x="urn:runner"><testcase name="case"/></testsuite>`, "DOCTYPE"},
		{"namespace bound to decoder's declaration marker", `<testsuite xmlns:x="x&#109;lns"><testcase name="case" x:status="notrun"/></testsuite>`, "namespace"},
		{"namespace declarations on a running case", `<?xml version="1.0"?><testsuite><testcase name="case" status="run" xmlns:status="notrun" xmlns:result="suppressed"/></testsuite>`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read, g := readJUnitPositions("the report", target, []testPosition{position}, func(testPosition) bool { return true }, func(testPosition) ([]byte, error) {
				return []byte(tc.report), nil
			})
			if tc.reason == "" {
				status := "PASSED"
				switch tc.name {
				case "foreign skipped", "foreign status", "foreign result",
					"foreign status alongside report alias", "XML status outside the report namespace":
					status = "SKIPPED"
				}
				want := junitCase{Name: "case", Status: status, Positions: path}
				if len(g) != 0 || len(read.Missing) != 0 || len(read.Cases) != 1 || read.Cases[0] != want {
					t.Fatalf("read %+v with gaps %v; want %+v and no gaps", read, g, want)
				}
				return
			}
			if len(read.Cases) != 0 || len(read.Missing) != 0 || len(g) != 1 ||
				g[0].path != path || g[0].scope != target || !strings.Contains(g[0].reason, tc.reason) {
				t.Fatalf("read %+v with gaps %v; want only a gap at %s explaining %q", read, g, path, tc.reason)
			}
		})
	}
}

func TestReadListPagesRejectsAmbiguousEnvelope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key, body, field string
	}{
		{"repeated workflow incomplete flag", "workflow_runs", `{"total_count":0,"incomplete_results":true,"incomplete_results":false,"workflow_runs":[]}`, "incomplete_results"},
		{"repeated jobs incomplete flag", "jobs", `{"total_count":0,"incomplete_results":true,"incomplete_results":false,"jobs":[]}`, "incomplete_results"},
		{"incomplete flag case alias", "jobs", `{"total_count":0,"incomplete_results":true,"Incomplete_Results":false,"jobs":[]}`, "Incomplete_Results"},
		{"repeated total", "jobs", `{"total_count":1,"total_count":0,"jobs":[]}`, "total_count"},
		{"repeated row list", "jobs", `{"total_count":0,"jobs":null,"jobs":[]}`, "jobs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			c := apiClient{github: srv.URL, http: srv.Client()}
			var err error
			switch tc.key {
			case "workflow_runs":
				_, _, err = c.windowRuns(t.Context(), "acme/project", *fixtureActions(t), windowPush{})
			default:
				_, _, err = c.windowJobs(t.Context(), "acme/project", 123)
			}
			if err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("the read returned %v, want a gap naming the ambiguous %s member", err, tc.field)
			}
		})
	}
}

func TestReadJUnitRecognisesResolvedCaseOutcomes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, attrs, child, want, reason string
	}{
		{"disabled", `disabled="true"`, "", "SKIPPED", ""},
		{"uppercase disabled", `DISABLED="true"`, "", "SKIPPED", ""},
		{"qualified disabled", `x:disabled="true"`, "", "SKIPPED", ""},
		{"enabled", `disabled="false"`, "", "PASSED", ""},
		{"explicit skipped flag", `skipped="1"`, "", "SKIPPED", ""},
		{"unknown testcase attribute", `x:future-outcome="true"`, "", "", "future-outcome"},
		{"unknown disabled value", `x:disabled="future"`, "", "", "disabled"},
		{"uppercase skipped", "", "<SKIPPED/>", "SKIPPED", ""},
		{"uppercase disabled child", "", "<DISABLED/>", "SKIPPED", ""},
		{"mixed case skipped", "", "<Skipped/>", "SKIPPED", ""},
		{"qualified mixed case skipped", "", "<x:Skipped/>", "SKIPPED", ""},
		{"mixed case failure", "", "<Failure/>", "FAILED", ""},
		{"uppercase failure", "", "<FAILURE/>", "FAILED", ""},
		{"qualified mixed case failure", "", "<x:Failure/>", "FAILED", ""},
		{"mixed case error", "", "<Error/>", "FAILED", ""},
		{"uppercase error", "", "<ERROR/>", "FAILED", ""},
		{"failed rerun cannot default to a pass", "", "<rerunError/>", "FAILED", ""},
		{"rerunFailure alone cannot default to a pass", "", "<rerunFailure/>", "FAILED", ""},
		{"qualified failure takes precedence", `disabled="true"`, "<x:Skipped/><x:FAILURE/>", "FAILED", ""},
		{"qualified mixed case error", "", "<x:Error/>", "FAILED", ""},
		{"unrecognised testcase child", "", "<x:Deferred/>", "", "Deferred"},
		{"standard testcase metadata", "", "<properties/><system-out/><system-err/>", "PASSED", ""},
		{"empty testcase", "", "", "PASSED", ""},
		{"output contains a skipped element", "", "<system-out><skipped/></system-out>", "PASSED", ""},
		{"output contains a failure element", "", "<system-out><failure/></system-out>", "PASSED", ""},
		{"mixed case output contains a skipped element", "", "<System-Out><skipped/></System-Out>", "PASSED", ""},
		{"testcase text says skipped", "", "skipped", "PASSED", ""},
		{"testcase CDATA says skipped", "", "<![CDATA[skipped]]>", "PASSED", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			xml := `<testsuite xmlns="urn:fixture" xmlns:x="urn:fixture"><testcase name="case" ` + tc.attrs + `>` + tc.child + `</testcase></testsuite>`
			cases, err := readJUnit([]byte(xml))
			if tc.want == "" {
				if len(cases) != 0 || err == nil || !strings.Contains(err.Error(), tc.reason) {
					t.Fatalf("read %+v, %v; want a gap identifying %s", cases, err, tc.reason)
				}
				return
			}
			if err != nil || len(cases) != 1 || cases[0].Status != tc.want {
				t.Fatalf("read %+v, %v; want exactly one %s case", cases, err, tc.want)
			}
		})
	}
}

func TestReadJUnitRequiresBoundQualifiedNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, xml, outcome, reason string
	}{
		{"missing prefix", `<testsuite><testcase name="case" :status="notrun" result="completed"/></testsuite>`, "", "qualified name"},
		{"malformed qualified result", `<testsuite><testcase name="case" :result="suppressed"/></testsuite>`, "", "qualified name"},
		{"invalid local name", `<testsuite xmlns:p="urn:runner"><testcase name="case" p:1result="suppressed"/></testsuite>`, "", "qualified name"},
		{"unbound outcome prefix", `<testsuite><testcase name="case" status="run" result="completed" zephyr27:result="suppressed"/></testsuite>`, "", "unbound XML namespace prefix"},
		{"same spelling with declared prefix", `<testsuite xmlns="zephyr27" xmlns:zephyr27="zephyr27"><testcase name="case" status="run" result="completed" zephyr27:result="suppressed"/></testsuite>`, "SKIPPED", ""},
		{"declaration on the testcase", `<testsuite xmlns="urn:runner"><testcase name="case" p:disabled="1" xmlns:p="urn:runner"/></testsuite>`, "SKIPPED", ""},
		{"scope ends with its declaring element", `<testsuite><properties xmlns:p="urn:runner"/><testcase name="case" p:status="notrun"/></testsuite>`, "", "unbound XML namespace prefix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cases, err := readJUnit([]byte(tc.xml))
			if tc.reason != "" {
				if len(cases) != 0 || err == nil || !strings.Contains(err.Error(), tc.reason) {
					t.Fatalf("read %+v, %v; want a gap naming %q", cases, err, tc.reason)
				}
				return
			}
			if err != nil || len(cases) != 1 || cases[0].Status != tc.outcome {
				t.Fatalf("read %+v, %v; want one %s case", cases, err, tc.outcome)
			}
		})
	}
}

func TestReadJUnitSeparatesSuiteMetadataFromCaseOutcomes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, xml, reason string
	}{
		{"suite status", `<testsuite status="notrun"><testcase name="case"/></testsuite>`, "status"},
		{"qualified suite-list result", `<testsuites xmlns="urn:fixture" xmlns:p="urn:fixture" p:result="suppressed"><testsuite><testcase name="case"/></testsuite></testsuites>`, `testcase outcome attribute "result"`},
		{"foreign suite-list result", `<testsuites xmlns:p="urn:fixture" p:result="suppressed"><testsuite><testcase name="case"/></testsuite></testsuites>`, `testcase outcome attribute "result"`},
		{"foreign suite count", `<testsuite xmlns:p="urn:fixture" p:skipped="extension-value"><testcase name="case"/></testsuite>`, `invalid skipped count "extension-value"`},
		{"XML result outside the report namespace", `<testsuite xml:result="suppressed"><testcase name="case"/></testsuite>`, `testcase outcome attribute "result"`},
		{"same report URI suite count", `<testsuite xmlns="urn:fixture" xmlns:p="urn:fixture" p:skipped="0"><testcase name="case"/></testsuite>`, ""},
		{"unknown suite attribute", `<testsuite outcome="notrun"><testcase name="case"/></testsuite>`, "outcome"},
		{"invalid suite count", `<testsuite disabled="true"><testcase name="case"/></testsuite>`, "disabled"},
		{"suite counts and an empty testcase", `<testsuites tests="1" skipped="0"><testsuite tests="1" disabled="0" errors="0" failures="0"><testcase name="case"/></testsuite></testsuites>`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cases, err := readJUnit([]byte(tc.xml))
			if tc.reason != "" {
				if len(cases) != 0 || err == nil || !strings.Contains(err.Error(), tc.reason) {
					t.Fatalf("read %+v, %v; want a gap naming %s", cases, err, tc.reason)
				}
				return
			}
			if err != nil || len(cases) != 1 || cases[0].Status != "PASSED" {
				t.Fatalf("read %+v, %v; want the empty testcase to pass", cases, err)
			}
		})
	}
}

func TestReadJUnitBindsCaseIdentityInTheReportNamespace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, report string }{
		{"qualified report identity", `<testsuite xmlns="urn:junit" xmlns:p="urn:junit"><testcase p:name="case" p:classname="suite"/></testsuite>`},
		{"name is case-sensitive", `<testsuite><testcase name="case" Name="label" classname="suite"/></testsuite>`},
		{"classname is case-sensitive", `<testsuite><testcase name="case" classname="suite" ClassName="label"/></testsuite>`},
		{"qualified case variant", `<testsuite xmlns="urn:junit" xmlns:p="urn:junit"><testcase p:Name="label" name="case" classname="suite"/></testsuite>`},
		{"XML namespace attributes leave ordinary identities intact", `<testsuite><testcase name="case" classname="suite" xml:name="label" xml:classname="label"/></testsuite>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cases, err := readJUnit([]byte(tc.report))
			want := []junitCase{{Name: "case", Class: "suite", Status: "PASSED"}}
			if err != nil || !slices.Equal(cases, want) {
				t.Fatalf("read %+v, %v; want %+v", cases, err, want)
			}
		})
	}
	if cases, err := readJUnit([]byte(`<testsuite><testcase Name="label"/></testsuite>`)); len(cases) != 0 || err == nil || !strings.Contains(err.Error(), "without a name") {
		t.Errorf("read %+v, %v; a differently cased name cannot supply identity", cases, err)
	}
}

func TestReadJUnitDiscoversCasesOnlyInReportStructure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, xml, testcase string
	}{
		{"a suite in captured output supplies no cases", `<testsuite><system-out><TestSuite><TestCase name="case"/></TestSuite></system-out></testsuite>`, ""},
		{"captured suite outcomes do not affect the real case", `<testsuite><system-out><TestSuite status="notrun"/></system-out><testcase name="real"/></testsuite>`, "real"},
		{"captured testcases inside the real case are not outcomes", `<testsuite><testcase name="real"><system-out><TestCase name="fake"><failure/></TestCase></system-out></testcase></testsuite>`, "real"},
		{"a suite in the report list supplies its cases", `<testsuites><TestSuite><TestCase name="real"/></TestSuite></testsuites>`, "real"},
		{"a nested suite supplies its direct cases", `<testsuite><testsuite><testcase name="real"/></testsuite></testsuite>`, "real"},
		{"a prefix bound to the report namespace keeps report metadata opaque", `<testsuite xmlns="urn:junit" xmlns:p="urn:junit"><p:system-out><testcase name="fake"><failure/></testcase></p:system-out><p:testcase name="real"><p:system-err><failure/></p:system-err></p:testcase></testsuite>`, "real"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want []junitCase
			if tc.testcase != "" {
				want = []junitCase{{Name: tc.testcase, Status: "PASSED"}}
			}
			cases, err := readJUnit([]byte(tc.xml))
			if err != nil || !slices.Equal(cases, want) {
				t.Fatalf("read %+v, %v; want %+v and no gap", cases, err, want)
			}
		})
	}
}

func TestReadJUnitUnexpectedReportStructureLeavesPositionUnreadable(t *testing.T) {
	t.Parallel()
	const target = "//pkg:a_test"
	const positionPath = target + ".shard_1_of_2"
	position := testPosition{Directory: "shard_1_of_2"}
	for _, tc := range []struct {
		name, report, at string
	}{
		{"a wrapper conceals a failed case beside a passing case", `<testsuite><testcases><testcase name="bad"><failure/></testcase></testcases><testcase name="good"/></testsuite>`, "testcases"},
		{"a wrapper conceals a failed suite", `<testsuites><testcases><testsuite><testcase name="bad"><failure/></testcase></testsuite></testcases></testsuites>`, "testcases"},
		{"a suite list is not a nested suite", `<testsuite><testsuites><testsuite><testcase name="case"/></testsuite></testsuites></testsuite>`, "testsuites"},
		{"foreign suite output conceals a failed case", `<testsuite xmlns:p="urn:extension"><p:system-out><testcase name="bad"><failure/></testcase></p:system-out><testcase name="good"/></testsuite>`, "system-out"},
		{"foreign testcase output conceals a failure", `<testsuite xmlns:p="urn:extension"><testcase name="case"><p:system-err><failure/></p:system-err></testcase></testsuite>`, "system-err"},
		{"foreign suite under a report list", `<testsuites xmlns:p="urn:extension"><p:testsuite><testcase name="case"/></p:testsuite></testsuites>`, "testsuite"},
		{"foreign retry history cannot conceal an outcome", `<testsuite xmlns:p="urn:extension"><testcase name="case"><p:flakyFailure><failure/></p:flakyFailure></testcase></testsuite>`, "flakyFailure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read, gaps := readJUnitPositions("the report", target, []testPosition{position}, func(testPosition) bool { return true }, func(testPosition) ([]byte, error) {
				return []byte(tc.report), nil
			})
			if len(read.Cases) != 0 || len(read.Missing) != 0 || len(gaps) != 1 ||
				gaps[0].path != positionPath || gaps[0].scope != target || !strings.Contains(gaps[0].reason, tc.at) {
				t.Fatalf("read %+v with gaps %v; want one gap at %s identifying %s", read, gaps, positionPath, tc.at)
			}
		})
	}
}

func TestReadJUnitKeepsXMLMetadataOutsideOutcomeDecision(t *testing.T) {
	t.Parallel()
	xml := `<testsuite xmlns:xml="http://www.w3.org/XML/1998/namespace" xml:base="https://example.com/"><testcase name="case" xml:space="preserve" xml:lang="en" xml:id="case-1"/></testsuite>`
	if cases, err := readJUnit([]byte(xml)); err != nil || len(cases) != 1 || cases[0].Status != "PASSED" {
		t.Errorf("read %+v, %v; XML metadata must keep the case readable", cases, err)
	}
	xml = `<testsuite xmlns:p="urn:fixture"><testcase name="case" p:space="preserve"/></testsuite>`
	if cases, err := readJUnit([]byte(xml)); err != nil || len(cases) != 1 || cases[0].Status != "PASSED" {
		t.Errorf("read %+v, %v; foreign space must remain metadata", cases, err)
	}
	xml = `<testsuite xmlns:p="http://www.w3.org/XML/1998/namespace"><testcase name="case" p:future-outcome="deferred"/></testsuite>`
	if cases, err := readJUnit([]byte(xml)); len(cases) != 0 || err == nil || !strings.Contains(err.Error(), "reserved namespace") {
		t.Errorf("read %+v, %v; only the xml prefix can bind the reserved XML namespace", cases, err)
	}
}

func TestReadJUnitOutcomeNeedsKnownValue(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"status", "result"} {
		for _, prefix := range []string{"", "fresh:"} {
			name := prefix + field
			t.Run(name, func(t *testing.T) {
				xml := `<testsuite xmlns="urn:another-writer" xmlns:fresh="urn:another-writer"><testcase name="case" ` + name +
					`="future-` + field + `"/></testsuite>`
				cases, err := readJUnit([]byte(xml))
				if len(cases) != 0 || err == nil || !strings.Contains(err.Error(), field+`="future-`+field+`"`) {
					t.Fatalf("read %+v, %v; want an unreadable position naming the unsupported %s value", cases, err, field)
				}
			})
		}
	}
}

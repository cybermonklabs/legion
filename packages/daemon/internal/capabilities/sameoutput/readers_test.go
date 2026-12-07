package sameoutput

//ci:reads packages/daemon/internal/capabilities/testdata/cases/capability-redaction-patterns.json TestTheHarnessReadsTheRedactionTablesAsTheOldReadersDid hands it to contracttest.Cases in its child, TestRedactionReadersChild
//ci:reads packages/daemon/internal/capabilities/testdata/cases/capability-redaction-branches.json TestTheHarnessReadsTheRedactionTablesAsTheOldReadersDid hands it to contracttest.Cases in its child, TestRedactionReadersChild

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/contracttest"
	"github.com/sjawhar/legion/daemon/internal/capabilities/fixturetext"
)

// Row 10d of R44: the old readers of capability-redaction.json (oldreaders_test.go) beside their
// replacement, contracttest.Cases over the two tables the fixture's patterns and branches moved
// into. A reader that refuses a table fails the test that runs it, so both run in a copy of this
// test binary (TestRedactionReadersChild), which logs what each took, and this test compares the
// logs.

const (
	// patternsTable and branchesTable are the moved tables, by their paths from the repository's
	// root, as the tests that read them name them.
	patternsTable = "packages/daemon/internal/capabilities/testdata/cases/capability-redaction-patterns.json"
	branchesTable = "packages/daemon/internal/capabilities/testdata/cases/capability-redaction-branches.json"
	// readersJobsEnv names the file of the jobs the copy runs, and readersLogEnv the file it logs to.
	readersJobsEnv = "SAMEOUTPUT_READERS_JOBS"
	readersLogEnv  = "SAMEOUTPUT_READERS_LOG"
	// generatedTables is how many tables seed 6472 makes.
	generatedTables = 1000
	// readersChildGuard is the copy's -timeout, a hang guard only: the copy reads about 1,000 small
	// tables twice, which took under ten seconds on a workstation.
	readersChildGuard = 5 * time.Minute
)

// sentinel is what the copy answers each case of a table: no want is it, so Cases fails each case
// and prints the case's name and want, which this test reads from the copy's output.
var sentinel = map[string]string{"sameoutput": "sentinel"}

// readersJob is one table both readers read: the old layout at contracts/fixtures/
// capability-redaction.json three directories above Old, which the old reader runs from, and the
// harness layout at Path under Root, which Cases runs from ("" for this test's own directory, in
// the repository).
type readersJob struct {
	Name      string `json:"name"`
	Generated bool   `json:"generated"`
	Branches  bool   `json:"branches"`
	Old       string `json:"old"`
	Root      string `json:"root"`
	Path      string `json:"path"`
}

// readersRecord is one line of the copy's log: a reader took a job's table, with the cases the old
// reader read, or Cases handed the copy one case's input, in the table's order.
type readersRecord struct {
	Job    int             `json:"job"`
	Reader string          `json:"reader"`
	Event  string          `json:"event"`
	Cases  json.RawMessage `json:"cases,omitempty"`
	Input  json.RawMessage `json:"input,omitempty"`
}

// TestRedactionReadersChild is the copy TestTheHarnessReadsTheRedactionTablesAsTheOldReadersDid
// starts: for each job it runs the old reader from the job's directory and Cases over the job's
// table, each in a subtest of its own, and logs what each took. A reader that refuses the table
// fails its subtest before it logs, and each case Cases runs fails on sentinel.
func TestRedactionReadersChild(t *testing.T) {
	jobsFile := os.Getenv(readersJobsEnv)
	if jobsFile == "" {
		t.Skip(readersJobsEnv + " is not set: this test is the copy that TestTheHarnessReadsTheRedactionTablesAsTheOldReadersDid starts")
	}
	raw, err := os.ReadFile(jobsFile)
	if err != nil {
		t.Fatal(err)
	}
	var jobs []readersJob
	if err := json.Unmarshal(raw, &jobs); err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(os.Getenv(readersLogEnv))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	log := func(record readersRecord) {
		line, err := json.Marshal(record)
		if err == nil {
			_, err = logFile.Write(append(line, '\n'))
		}
		if err != nil {
			t.Fatalf("log %+v: %v", record, err)
		}
	}
	for i, job := range jobs {
		t.Run(fmt.Sprintf("old/%d", i), func(t *testing.T) {
			t.Chdir(job.Old)
			var read any
			if job.Branches {
				read = redactionBranches(t)
			} else {
				read = redactionPatterns(t)
			}
			cases, err := json.Marshal(read)
			if err != nil {
				t.Fatal(err)
			}
			log(readersRecord{Job: i, Reader: "old", Event: "took", Cases: cases})
		})
		t.Run(fmt.Sprintf("harness/%d", i), func(t *testing.T) {
			if job.Root != "" {
				t.Chdir(job.Root)
			}
			contracttest.Cases(t, job.Path, func(t *testing.T, input json.RawMessage) any {
				log(readersRecord{Job: i, Reader: "harness", Event: "input", Input: input})
				return sentinel
			})
			log(readersRecord{Job: i, Reader: "harness", Event: "took"})
		})
	}
	log(readersRecord{Job: len(jobs), Event: "done"})
}

// harnessCase is one case as Cases read it: its name and want from the line Cases printed for it,
// its input from the copy's log.
type harnessCase struct {
	name        string
	input, want json.RawMessage
}

// readersRun is what the copy logged and printed for one job.
type readersRun struct {
	oldTook, harnessTook bool
	oldCases             json.RawMessage
	inputs               []json.RawMessage
	named                []harnessCase
	said                 []string
}

// casePrinted is the line Cases prints for a case whose answer, sentinel, is not its want.
var casePrinted = regexp.MustCompile(`contracttest: case ("(?:[^"\\]|\\.)*") of .+?: got \{"sameoutput":"sentinel"\}, want (.*)$`)

// jobRun is the line `go test -v` prints as a subtest of the copy's starts, naming its job.
var jobRun = regexp.MustCompile(`^=== RUN   TestRedactionReadersChild/(old|harness)/(\d+)`)

// runReaders runs the jobs in a copy of this test binary and returns what it logged and printed
// for each.
func runReaders(t *testing.T, directory string, jobs []readersJob) []readersRun {
	t.Helper()
	jobsFile, logFile := filepath.Join(directory, "jobs.json"), filepath.Join(directory, "log.jsonl")
	raw, err := json.Marshal(jobs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jobsFile, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), readersChildGuard+time.Minute)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRedactionReadersChild$", "-test.v", "-test.timeout="+readersChildGuard.String())
	child.Env = append(os.Environ(), readersJobsEnv+"="+jobsFile, readersLogEnv+"="+logFile)
	output, _ := child.CombinedOutput()

	runs := make([]readersRun, len(jobs))
	logged, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("the copy logged nothing (%v):\n%s", err, output)
	}
	done := false
	for line := range strings.Lines(string(logged)) {
		var record readersRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("the copy's log holds %q: %v", line, err)
		}
		if record.Event == "done" {
			done = true
			continue
		}
		run := &runs[record.Job]
		switch {
		case record.Reader == "old":
			run.oldTook, run.oldCases = true, record.Cases
		case record.Event == "input":
			run.inputs = append(run.inputs, record.Input)
		default:
			run.harnessTook = true
		}
	}
	if !done {
		t.Fatalf("the copy stopped before its last job:\n%s", output)
	}
	job, reader := -1, ""
	lines := bufio.NewScanner(strings.NewReader(string(output)))
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		line := lines.Text()
		if match := jobRun.FindStringSubmatch(line); match != nil {
			job, _ = strconv.Atoi(match[2])
			reader = match[1]
			continue
		}
		if job < 0 || job >= len(runs) {
			continue
		}
		if match := casePrinted.FindStringSubmatch(line); match != nil && reader == "harness" {
			name, err := strconv.Unquote(match[1])
			if err != nil {
				t.Fatalf("the copy printed a case name Go cannot unquote: %s", line)
			}
			runs[job].named = append(runs[job].named, harnessCase{name: name, want: json.RawMessage(match[2])})
		} else if trimmed := strings.TrimSpace(line); strings.Contains(trimmed, "fixture") || strings.Contains(trimmed, "contracttest: case table") {
			runs[job].said = append(runs[job].said, reader+": "+trimmed)
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	for i := range runs {
		if len(runs[i].named) != len(runs[i].inputs) {
			t.Fatalf("%s: Cases handed the copy %d inputs and printed %d cases:\n%s", jobs[i].Name, len(runs[i].inputs), len(runs[i].named), output)
		}
		for k := range runs[i].named {
			runs[i].named[k].input = runs[i].inputs[k]
		}
	}
	return runs
}

// patternInput and branchInput are a case's input as the tests that read the moved tables decode
// it, with json.Unmarshal: patternCase in capabilities_test.go and redactionBranch in
// capability_reports_test.go, a member of another name left out, a member of another type refused.
type patternInput struct {
	Pattern string `json:"pattern"`
	Detail  string `json:"detail"`
	Pad     *int   `json:"pad"`
}

type branchInput struct {
	Row        string `json:"row"`
	Upstream   string `json:"upstream"`
	Credential string `json:"credential"`
}

// readCases is each case Cases took as the reading tests read it, or why they refuse it:
// parts-valued texts are joined before decoding the input and its wanted string.
func readCases(branches bool, named []harnessCase) ([]any, string) {
	read := make([]any, 0, len(named))
	for _, c := range named {
		var want string
		if err := fixturetext.Decode(c.want, &want); err != nil {
			return nil, fmt.Sprintf("case %q: its want %s is no string", c.name, c.want)
		}
		var input any = &patternInput{}
		if branches {
			input = &branchInput{}
		}
		if err := fixturetext.Decode(c.input, input); err != nil {
			return nil, fmt.Sprintf("case %q: its input %s does not decode: %v", c.name, c.input, err)
		}
		read = append(read, input, want)
	}
	return read, ""
}

// caseTableFault is how the table at path is malformed in the case-table form, as R9 states the
// form (docs/contracts.md, "Case tables"), or "": an empty case list, a case without a name (none,
// or none that is a string with something in it), an input or a want, or two cases of one name.
func caseTableFault(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Cases []map[string]json.RawMessage `json:"cases"`
	}
	if json.Unmarshal(raw, &table) != nil {
		return ""
	}
	if len(table.Cases) == 0 {
		return "an empty case list"
	}
	seen := map[string]bool{}
	for _, c := range table.Cases {
		var name string
		if raw, held := c["name"]; !held || json.Unmarshal(raw, &name) != nil || strings.TrimSpace(name) == "" {
			return "a case without a name"
		}
		for key, fault := range map[string]string{"input": "a case without an input", "want": "a case without a want"} {
			if _, held := c[key]; !held {
				return fault
			}
		}
		if seen[name] {
			return "two cases of one name"
		}
		seen[name] = true
	}
	return ""
}

// allowedDifference is a difference row 10d allows: the finding or requirement it names, the
// inputs it changes, and whether it allows a job's verdicts.
type allowedDifference struct {
	names, inputs string
	allows        func(job readersJob, fault string, oldTook, newReads bool) bool
}

// allowedDifferences is every difference row 10d allows. Each names a finding or a requirement,
// or the test fails.
var allowedDifferences = []allowedDifference{{
	names:  "R9 (dispatch://INFRA-7112/spec#b-r9)",
	inputs: "a generated table the case-table form makes malformed (an empty case list, a case without a name, an input or a want, two cases of one name), which json.Unmarshal in the old reader takes with zero values and the harness refuses",
	allows: func(job readersJob, fault string, oldTook, newReads bool) bool {
		return job.Generated && fault != "" && oldTook && !newReads
	},
}}

// namesARequirement is whether text opens with a requirement (R9) or a finding (F-contracts-064).
var namesARequirement = regexp.MustCompile(`^(R\d+|F-[a-z]+-\d+)\b`)

// Row 10d of R44: contracttest.Cases takes each table the old readers take, and reads each case as
// they read it: its name (the pattern, ": " and the old name; the old branch reader read no name),
// its input (pattern, detail and pad with its presence; row, upstream text and credential) and its
// want. The tables are the old fixture at the merge base (testdata/capability-redaction.json) beside
// the two moved tables, and 1,000 tables seed 6472 makes, each written in both layouts. A difference
// allowedDifferences does not allow fails, naming the table.
func TestTheHarnessReadsTheRedactionTablesAsTheOldReadersDid(t *testing.T) {
	for _, allowed := range allowedDifferences {
		if !namesARequirement.MatchString(allowed.names) {
			t.Fatalf("an allowed difference names no finding and no requirement: %q (%s)", allowed.names, allowed.inputs)
		}
	}
	directory := t.TempDir()
	kept, err := os.ReadFile(filepath.Join("testdata", "capability-redaction.json"))
	if err != nil {
		t.Fatal(err)
	}
	kept, err = fixturetext.Join(kept)
	if err != nil {
		t.Fatal(err)
	}
	recorded := writeOld(t, filepath.Join(directory, "old", "recorded"), kept)
	jobs := []readersJob{
		{Name: "the recorded patterns", Old: recorded, Path: patternsTable},
		{Name: "the recorded branches", Branches: true, Old: recorded, Path: branchesTable},
	}
	r := rand.New(rand.NewPCG(6472, 0))
	for i := range generatedTables {
		branches, old, harness := generatedTable(r, i)
		job := readersJob{
			Name:      fmt.Sprintf("generated table %d (seed 6472)", i),
			Generated: true,
			Branches:  branches,
			Old:       writeOld(t, filepath.Join(directory, "old", strconv.Itoa(i)), old),
			Root:      filepath.Join(directory, "harness", strconv.Itoa(i)),
		}
		job.Path = patternsTable
		if job.Branches {
			job.Path = branchesTable
		}
		for _, made := range []string{filepath.Join(job.Root, ".git"), filepath.Dir(filepath.Join(job.Root, job.Path))} {
			if err := os.MkdirAll(made, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(job.Root, job.Path), harness, 0o644); err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, job)
	}

	runs := runReaders(t, directory, jobs)

	verdicts := map[string]int{}
	for i, job := range jobs {
		run := runs[i]
		read, refusal := readCases(job.Branches, run.named)
		newReads := run.harnessTook && refusal == ""
		if !run.harnessTook {
			refusal = strings.Join(run.said, "; ")
		}
		switch {
		case run.oldTook && newReads:
			verdicts["both take"]++
			if problem := sameCases(t, job, run.oldCases, read, run.named); problem != "" {
				t.Errorf("%s: %s", job.Name, problem)
			}
		case !run.oldTook && !newReads:
			verdicts["both refuse"]++
		default:
			table := filepath.Join(job.Root, job.Path)
			if job.Root == "" {
				table = filepath.Join("..", "..", "..", "..", "..", job.Path)
			}
			fault := caseTableFault(t, table)
			allowed := slices.IndexFunc(allowedDifferences, func(a allowedDifference) bool {
				return a.allows(job, fault, run.oldTook, newReads)
			})
			if allowed < 0 {
				t.Errorf("%s: the old reader took it: %t (%s), and the harness read it: %t (%s); no allowed difference allows that",
					job.Name, run.oldTook, strings.Join(run.said, "; "), newReads, refusal)
				continue
			}
			verdicts[fmt.Sprintf("old takes, harness refuses %s, as %s allows", fault, allowedDifferences[allowed].names)]++
		}
	}
	if !runs[0].oldTook || !runs[1].oldTook || !runs[0].harnessTook || !runs[1].harnessTook {
		t.Errorf("a reader refused a recorded table: %+v, %+v", runs[0].said, runs[1].said)
	}
	for _, verdict := range slices.Sorted(maps.Keys(verdicts)) {
		t.Logf("%d tables: %s", verdicts[verdict], verdict)
	}
}

// writeOld writes fixture as contracts/fixtures/capability-redaction.json under directory and
// returns the directory three below it, which the old readers read it from.
func writeOld(t *testing.T, directory string, fixture []byte) string {
	t.Helper()
	fixtures := filepath.Join(directory, "contracts", "fixtures")
	from := filepath.Join(directory, "a", "b", "c")
	for _, made := range []string{fixtures, from} {
		if err := os.MkdirAll(made, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fixtures, "capability-redaction.json"), fixture, 0o644); err != nil {
		t.Fatal(err)
	}
	return from
}

// sameCases is how the cases Cases read differ from what the old reader read, or "".
func sameCases(t *testing.T, job readersJob, oldCases json.RawMessage, read []any, named []harnessCase) string {
	t.Helper()
	if job.Branches {
		var old []redactionBranch
		if err := json.Unmarshal(oldCases, &old); err != nil {
			t.Fatal(err)
		}
		if len(old) != len(named) {
			return fmt.Sprintf("the old reader read %d branches and the harness %d cases", len(old), len(named))
		}
		for k, was := range old {
			input, want := *read[2*k].(*branchInput), read[2*k+1].(string)
			if input != (branchInput{Row: was.Row, Upstream: was.Upstream, Credential: was.Credential}) || want != was.Redacted {
				return fmt.Sprintf("case %q reads %+v and want %q, and the old reader %+v", named[k].name, input, want, was)
			}
		}
		return ""
	}
	var old []redactionCase
	if err := json.Unmarshal(oldCases, &old); err != nil {
		t.Fatal(err)
	}
	if len(old) != len(named) {
		return fmt.Sprintf("the old reader read %d patterns and the harness %d cases", len(old), len(named))
	}
	pads := oldPads(t, job)
	for k, was := range old {
		input, want := *read[2*k].(*patternInput), read[2*k+1].(string)
		pad := 0
		if input.Pad != nil {
			pad = *input.Pad
		}
		switch {
		case named[k].name != was.Pattern+": "+was.Name:
			return fmt.Sprintf("case %q is named otherwise than the old reader's %q: %q", named[k].name, was.Pattern, was.Name)
		case input.Pattern != was.Pattern || input.Detail != was.Detail || pad != was.Pad || want != was.Want:
			return fmt.Sprintf("case %q reads %+v (pad %d) and want %q, and the old reader %+v", named[k].name, input, pad, want, was)
		case (input.Pad != nil) != pads[k]:
			return fmt.Sprintf("case %q holds a pad: %t, and its old case: %t", named[k].name, input.Pad != nil, pads[k])
		}
	}
	return ""
}

// oldPads is, for each pattern of the job's old table, whether it holds a pad: what the old reader,
// which reads an absent pad as 0, does not say.
func oldPads(t *testing.T, job readersJob) []bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(job.Old, "..", "..", "..", "contracts", "fixtures", "capability-redaction.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Patterns []map[string]json.RawMessage `json:"patterns"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	held := make([]bool, len(fixture.Patterns))
	for k, pattern := range fixture.Patterns {
		_, held[k] = pattern["pad"]
	}
	return held
}

// textRunes are what a generated text is made of: letters and punctuation, control runes,
// multi-byte runes and space runes.
var textRunes = []rune("abcXYZ019 -:./@*\"\\\x00\x01\x07\x1b\x7f\u0080\u009b\u009f\ufffd\ufffe\uffff\ufdd0é€日😀\u212a\t\n\u2028\u3000")

// generatedText is up to twelve runes of textRunes, one text in eight empty.
func generatedText(r *rand.Rand) string {
	if r.IntN(8) == 0 {
		return ""
	}
	runes := make([]rune, 1+r.IntN(12))
	for i := range runes {
		runes[i] = textRunes[r.IntN(len(textRunes))]
	}
	return string(runes)
}

// tableFaults are the faults a generated table is given, one at most each: none, for four tables
// in eleven; an empty case list; a case without a name, an input or a want; two cases of one name;
// a member neither reader knows; a member of another type.
var tableFaults = []string{"", "", "", "", "empty", "nameless", "inputless", "wantless", "twice", "unknown", "mistyped"}

// mistypedValues are values of another type than a member's: a string member's, and a pad's.
var mistypedValues = map[bool][]any{false: {7, true, []any{}, map[string]any{}}, true: {"12", true, 1.5, []any{}, map[string]any{}}}

// generatedTable is table i of the seed, a patterns table or a branches table of one to five cases
// with one fault of tableFaults at most, in the old layout and in the harness layout.
func generatedTable(r *rand.Rand, i int) (branches bool, old, harness []byte) {
	branches = r.IntN(2) == 1
	fault := tableFaults[r.IntN(len(tableFaults))]
	count := 1 + r.IntN(5)
	if fault == "twice" {
		count = max(count, 2)
	}
	legacy := make([]map[string]any, count)
	cases := make([]map[string]any, count)
	for k := range count {
		if branches {
			legacy[k] = map[string]any{"name": generatedText(r), "row": generatedText(r), "upstream": generatedText(r), "credential": generatedText(r), "redacted": generatedText(r)}
			cases[k] = map[string]any{
				"name":  legacy[k]["name"],
				"input": map[string]any{"row": legacy[k]["row"], "upstream": legacy[k]["upstream"], "credential": legacy[k]["credential"]},
				"want":  legacy[k]["redacted"],
			}
			continue
		}
		legacy[k] = map[string]any{"pattern": generatedText(r), "name": generatedText(r), "detail": generatedText(r), "want": generatedText(r)}
		input := map[string]any{"pattern": legacy[k]["pattern"], "detail": legacy[k]["detail"]}
		switch r.IntN(3) {
		case 1:
			legacy[k]["pad"], input["pad"] = 0, 0
		case 2:
			pad := 1 + r.IntN(1100)
			legacy[k]["pad"], input["pad"] = pad, pad
		}
		cases[k] = map[string]any{"name": legacy[k]["pattern"].(string) + ": " + legacy[k]["name"].(string), "input": input, "want": legacy[k]["want"]}
	}
	inputKeys, wantKey := []string{"pattern", "detail", "pad"}, "want"
	if branches {
		inputKeys, wantKey = []string{"row", "upstream", "credential"}, "redacted"
	}
	var legacyList, caseList any = legacy, cases
	k := r.IntN(count)
	switch fault {
	case "empty":
		legacyList, caseList = []any{}, []any{}
	case "nameless":
		delete(legacy[k], "name")
		delete(cases[k], "name")
	case "inputless":
		for _, key := range inputKeys {
			delete(legacy[k], key)
		}
		delete(cases[k], "input")
	case "wantless":
		delete(legacy[k], wantKey)
		delete(cases[k], "want")
	case "twice":
		other := (k + 1) % count
		for _, key := range []string{"name", "pattern"} {
			if value, held := legacy[other][key]; held {
				legacy[k][key] = value
			}
		}
		cases[k]["name"] = cases[other]["name"]
		if !branches {
			cases[k]["input"].(map[string]any)["pattern"] = legacy[other]["pattern"]
		}
	case "unknown":
		note := generatedText(r)
		legacy[k]["note"] = note
		cases[k]["input"].(map[string]any)["note"] = note
	case "mistyped":
		members := append([]string{"list", "name", wantKey}, inputKeys...)
		member := members[r.IntN(len(members))]
		values := mistypedValues[member == "pad"]
		value := values[r.IntN(len(values))]
		switch member {
		case "list":
			legacyList, caseList = "x", "x"
		case "name":
			legacy[k]["name"], cases[k]["name"] = value, value
		case wantKey:
			legacy[k][wantKey], cases[k]["want"] = value, value
		default:
			legacy[k][member] = value
			cases[k]["input"].(map[string]any)[member] = value
		}
	}
	list, rule := "patterns", "capability-redaction-patterns"
	if branches {
		list, rule = "branches", "capability-redaction-branches"
	}
	old, err := json.Marshal(map[string]any{"note": fmt.Sprintf("generated table %d", i), list: legacyList})
	if err != nil {
		panic(err)
	}
	harness, err = json.Marshal(map[string]any{
		"rule":   rule,
		"source": "packages/daemon/internal/capabilities/capabilities.go#cleanDetail",
		"cases":  caseList,
	})
	if err != nil {
		panic(err)
	}
	return branches, old, harness
}

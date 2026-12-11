package cievidence_test

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/cievidence"
)

var (
	testHead   = cievidence.Head{Owner: "cybermonklabs", Repo: "legion", SHA: "b3931ac9d5a1f3b0c7e2a4d6f8091a2b3c4d5e6f"}
	observedAt = time.Date(2026, 12, 7, 11, 21, 0, 0, time.UTC)
)

// everyFieldRun is a check run with every field set, as a webhook or a read gives one.
func everyFieldRun(id int64) cievidence.CheckRun {
	return cievidence.CheckRun{
		ID: id, AppID: 15368, AppSlug: "github-actions", Name: "envoy-go (leg 5)",
		Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess,
		StartedAt: observedAt, CompletedAt: observedAt.Add(7 * time.Minute),
		URL: "https://github.com/cybermonklabs/legion/actions/runs/1/job/2", CheckSuiteID: 41200330001,
		WorkflowEvent: "pull_request", Output: cievidence.CutOutput("The legs passed", "312 packages ran."),
		Unresolved: true, Read: &cievidence.ReadPoint{Boundary: 1765100000000001, ReadAt: observedAt.Add(time.Hour)},
		Seq: 1765100000000002,
	}
}

// everyFieldStatus is a commit status with every field set, in state.
func everyFieldStatus(context string, id int64, state cievidence.StatusState) cievidence.Status {
	return cievidence.Status{
		ID: id, Context: context, State: state, CreatedAt: observedAt.Add(time.Duration(id) * time.Second),
		TargetURL: "https://example.test/" + context, Description: "the " + string(state) + " of " + context,
		CreatorLogin: "legion-tester[bot]", CreatorID: 271000,
	}
}

// TestTheEvidenceCheckCarriesEveryFieldResultsCIReads reads the fields of ciRun, the check run
// Dispatch's results read derives a result from (internal/dispatch/api/results_ci.go), and holds
// the contract's check run to a field for each of them and for each field the contract adds (App
// id, start time, check-suite id, workflow run event, unresolved state), each kept through a
// revision. A field results_ci.go adds to ciRun fails the test until the contract names where it
// is kept.
func TestTheEvidenceCheckCarriesEveryFieldResultsCIReads(t *testing.T) {
	ciRunFields := map[string]string{
		"id": "ID", "name": "Name", "status": "Status", "conclusion": "Conclusion", "completedAt": "CompletedAt",
		"htmlURL": "URL", "title": "Output.Title", "summary": "Output.Summary", "appSlug": "AppSlug",
	}
	addedFields := []string{"AppID", "StartedAt", "CheckSuiteID", "WorkflowEvent", "Unresolved"}

	file := parseFile(t, filepath.Join(moduleRoot, "internal/dispatch/api/results_ci.go"))
	spec := typeSpec(file, "ciRun")
	if spec == nil {
		t.Fatal("results_ci.go declares no ciRun")
	}
	var read []string
	for _, field := range spec.Type.(*ast.StructType).Fields.List {
		for _, name := range field.Names {
			read = append(read, name.Name)
			if _, ok := ciRunFields[name.Name]; !ok {
				t.Errorf("the results read reads ciRun.%s, which the contract's check run keeps nowhere: give it a field and name it here", name.Name)
			}
		}
	}
	for name := range ciRunFields {
		if !slices.Contains(read, name) {
			t.Errorf("ciRun has no field %s now: take it out of the list", name)
		}
	}

	run := everyFieldRun(9101)
	revision := revisionOf(run)
	decoded := roundTrip(t, revision).Record.CheckRuns[0]
	for _, path := range append(slices.Sorted(maps.Values(ciRunFields)), addedFields...) {
		value, ok := fieldAt(reflect.ValueOf(decoded), path)
		switch {
		case !ok:
			t.Errorf("the contract's check run has no field %s", path)
		case value.IsZero():
			t.Errorf("the check run's %s is lost through a revision: %+v", path, decoded)
		}
	}
}

// fieldAt is the field of value at path, its names joined by '.', and whether it has one.
func fieldAt(value reflect.Value, path string) (reflect.Value, bool) {
	for _, name := range strings.Split(path, ".") {
		value = value.FieldByName(name)
		if !value.IsValid() {
			return value, false
		}
	}
	return value, true
}

// TestTheOutputIsCutAt2000Characters holds the output title and summary of a check run to 2,000
// characters together, the title's first: characters and not bytes, so a title of two-byte or
// four-byte characters keeps 2,000 of them.
func TestTheOutputIsCutAt2000Characters(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		title, summary         string
		wantTitle, wantSummary string
	}{
		{name: "both under the bound", title: "Build", summary: "All 12 jobs passed.", wantTitle: "Build", wantSummary: "All 12 jobs passed."},
		{name: "both at the bound together", title: strings.Repeat("é", 1000), summary: strings.Repeat("ü", 1000),
			wantTitle: strings.Repeat("é", 1000), wantSummary: strings.Repeat("ü", 1000)},
		{name: "a title of two-byte characters over the bound", title: strings.Repeat("é", 2500), summary: "lost",
			wantTitle: strings.Repeat("é", 2000)},
		{name: "the summary cut to what the title leaves", title: strings.Repeat("ü", 1500), summary: strings.Repeat("𝄞", 1000),
			wantTitle: strings.Repeat("ü", 1500), wantSummary: strings.Repeat("𝄞", 500)},
		{name: "a title at the bound and a summary", title: strings.Repeat("a", 2000), summary: "b", wantTitle: strings.Repeat("a", 2000)},
		{name: "a byte that is no UTF-8 counts as one character", title: "a\xffb", summary: strings.Repeat("c", 1998),
			wantTitle: "a\uFFFDb", wantSummary: strings.Repeat("c", 1997)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := cievidence.CutOutput(tc.title, tc.summary)
			if got.Title != tc.wantTitle || got.Summary != tc.wantSummary {
				t.Fatalf("CutOutput is a title of %d characters and a summary of %d, want %d and %d",
					utf8.RuneCountInString(got.Title), utf8.RuneCountInString(got.Summary),
					utf8.RuneCountInString(tc.wantTitle), utf8.RuneCountInString(tc.wantSummary))
			}
			if together := utf8.RuneCountInString(got.Title) + utf8.RuneCountInString(got.Summary); together > cievidence.OutputRunes {
				t.Fatalf("the output holds %d characters, above %d", together, cievidence.OutputRunes)
			}
			run := everyFieldRun(9102)
			run.Output = got
			if decoded := roundTrip(t, revisionOf(run)).Record.CheckRuns[0].Output; decoded != got {
				t.Fatalf("the output read back from a revision is %d and %d characters, want %d and %d",
					utf8.RuneCountInString(decoded.Title), utf8.RuneCountInString(decoded.Summary),
					utf8.RuneCountInString(got.Title), utf8.RuneCountInString(got.Summary))
			}
		})
	}
	if bytes := len(cievidence.CutOutput(strings.Repeat("é", 2500), "").Title); bytes != 4000 {
		t.Errorf("a title of 2,000 two-byte characters is %d bytes, want 4000: the bound is in characters", bytes)
	}
}

// TestEachCommitStatusKeepsItsStateCreatedAtAndCreator holds a commit status of each state GitHub
// gives, pending among them, to every field the contract names for it, each kept through a
// revision under the names a reader reads.
func TestEachCommitStatusKeepsItsStateCreatedAtAndCreator(t *testing.T) {
	statusMembers := map[string]string{
		"Context": "context", "State": "state", "CreatedAt": "created_at", "TargetURL": "target_url",
		"Description": "description", "CreatorLogin": "creator_login", "CreatorID": "creator_id", "ID": "id",
	}
	statusType := reflect.TypeFor[cievidence.Status]()
	if statusType.NumField() != len(statusMembers) {
		t.Errorf("the contract's status has %d fields, want %d: name a new one here", statusType.NumField(), len(statusMembers))
	}
	for _, state := range []cievidence.StatusState{cievidence.StatePending, cievidence.StateSuccess, cievidence.StateFailure, cievidence.StateError} {
		t.Run(string(state), func(t *testing.T) {
			status := everyFieldStatus("ci/"+string(state), 7001, state)
			revision := revisionOf(everyFieldRun(9103))
			revision.Record.Statuses = []cievidence.Status{status}
			text, err := cievidence.EncodeRevision(revision)
			if err != nil {
				t.Fatal(err)
			}
			decoded := decode(t, revision, text).Record.Statuses[0]
			if decoded != status {
				t.Fatalf("the status read back is %+v, want %+v", decoded, status)
			}
			var members struct {
				Record struct {
					Statuses []map[string]json.RawMessage `json:"statuses"`
				} `json:"record"`
			}
			plain := inflate(t, text)
			if err := json.Unmarshal(plain, &members); err != nil {
				t.Fatal(err)
			}
			for field, member := range statusMembers {
				value, ok := fieldAt(reflect.ValueOf(decoded), field)
				if !ok || value.IsZero() {
					t.Errorf("the status has no %s, or loses it: %+v", field, decoded)
				}
				if _, ok := members.Record.Statuses[0][member]; !ok {
					t.Errorf("the revision's text names the status's %s by no member %q: %s", field, member, plain)
				}
			}
		})
	}
}

// TestAReadAnswerCarriesItsBoundaryAndReadTime holds a read answer to GitHub's state of each run
// and status at its read, of any status, with its snapshot boundary and read time, through its
// text, and each run the record takes from it to the answer's read point, which orders it against
// what the record holds.
func TestAReadAnswerCarriesItsBoundaryAndReadTime(t *testing.T) {
	queued := everyFieldRun(9201)
	queued.Status, queued.Conclusion, queued.CompletedAt, queued.Unresolved, queued.Read, queued.Seq = cievidence.RunQueued, "", time.Time{}, false, nil, 0
	completed := everyFieldRun(9202)
	completed.Unresolved, completed.Read, completed.Seq = false, nil, 0
	answer := cievidence.ReadAnswer{
		Head:      testHead,
		Read:      cievidence.ReadPoint{Boundary: 1765100000000040, ReadAt: observedAt.Add(2 * time.Hour)},
		CheckRuns: []cievidence.CheckRun{queued, completed},
		Statuses:  []cievidence.Status{everyFieldStatus("ci/preview", 7002, cievidence.StatePending)},
	}
	text, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	var decoded cievidence.ReadAnswer
	if err := json.Unmarshal(text, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, answer) {
		t.Fatalf("the answer read back is %+v, want %+v", decoded, answer)
	}
	runs := answer.Runs()
	if len(runs) != len(answer.CheckRuns) {
		t.Fatalf("Runs gives %d runs of the answer's %d", len(runs), len(answer.CheckRuns))
	}
	for i, run := range runs {
		if run.Read == nil || *run.Read != answer.Read {
			t.Errorf("run %d of the answer carries the read point %v, want %+v", run.ID, run.Read, answer.Read)
		}
		if answer.CheckRuns[i].Read != nil {
			t.Errorf("Runs changed the answer's own run %d", run.ID)
		}
		if i > 0 && run.Read == runs[i-1].Read {
			t.Errorf("runs %d and %d share one read point, want one of its own each", runs[i-1].ID, run.ID)
		}
	}
	// The boundary orders the answer against what the record holds: a differing completion the
	// record took at the boundary is settled by it, one taken after it is not.
	differing := completed
	differing.Conclusion = cievidence.ConclusionFailure
	differing.Seq = answer.Read.Boundary
	if got := cievidence.CompareRun(differing, runs[1]); got != cievidence.Newer {
		t.Errorf("the answer against a differing completion taken at its boundary is %s, want newer", got)
	}
	differing.Seq = answer.Read.Boundary + 1
	if got := cievidence.CompareRun(differing, runs[1]); got != cievidence.Unresolved {
		t.Errorf("the answer against a differing completion taken after its boundary is %s, want unresolved", got)
	}
}

// TestARecordWithNoSuiteEncodesAsBefore holds a record of no check suite, its suites nil or empty,
// to the JSON the contract wrote before it had suites, byte for byte: neither the record's JSON
// nor its revision's text names check_suites. A revision's text as a writer from before suites
// wrote it decodes to the record with no suite.
func TestARecordWithNoSuiteEncodesAsBefore(t *testing.T) {
	// preSuiteRecord and preSuiteText are a record and a revision's text in the shape the contract
	// wrote them before it had check suites.
	type preSuiteRecord struct {
		Head      cievidence.Head       `json:"head"`
		CheckRuns []cievidence.CheckRun `json:"check_runs"`
		Statuses  []cievidence.Status   `json:"statuses"`
	}
	type preSuiteText struct {
		Kind        string         `json:"kind"`
		Seq         uint64         `json:"seq"`
		LowestSeq   uint64         `json:"lowest_seq"`
		Settled     bool           `json:"settled"`
		Complete    bool           `json:"complete"`
		AnswersRead bool           `json:"answers_read"`
		Record      preSuiteRecord `json:"record"`
	}
	withRuns := revisionOf(everyFieldRun(9901), everyFieldRun(9902))
	withRuns.Record.Statuses = []cievidence.Status{everyFieldStatus("ci/preview", 7501, cievidence.StateSuccess)}
	bare := cievidence.Revision{Seq: 7, LowestSeq: 7, Complete: true, Record: cievidence.Record{Head: testHead}}
	for _, base := range []struct {
		name     string
		revision cievidence.Revision
	}{{"a record of runs and statuses", withRuns}, {"a record of no run and no status", bare}} {
		for _, none := range []struct {
			name   string
			suites []cievidence.CheckSuite
		}{{"nil", nil}, {"empty", []cievidence.CheckSuite{}}} {
			t.Run(base.name+", its suites "+none.name, func(t *testing.T) {
				revision := base.revision
				revision.Record.CheckSuites = none.suites
				before := preSuiteRecord{Head: revision.Record.Head, CheckRuns: revision.Record.CheckRuns, Statuses: revision.Record.Statuses}
				record, err := json.Marshal(revision.Record)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(record), `"check_suites"`) {
					t.Fatalf("the record's JSON names check_suites: %s", record)
				}
				wantRecord, err := json.Marshal(before)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(record, wantRecord) {
					t.Fatalf("the record's JSON is\n%s\nwant, as before suites,\n%s", record, wantRecord)
				}
				text, err := cievidence.EncodeRevision(revision)
				if err != nil {
					t.Fatal(err)
				}
				wantText, err := json.Marshal(preSuiteText{
					Kind: "ci-revision", Seq: revision.Seq, LowestSeq: revision.LowestSeq, Settled: revision.Settled,
					Complete: revision.Complete, AnswersRead: revision.AnswersRead, Record: before,
				})
				if err != nil {
					t.Fatal(err)
				}
				if plain := inflate(t, text); !bytes.Equal(plain, wantText) {
					t.Fatalf("the revision's text is\n%s\nwant, as before suites,\n%s", plain, wantText)
				}
				want := revision
				want.Record.CheckSuites = nil
				if decoded := decode(t, revision, deflate(t, wantText)); !reflect.DeepEqual(decoded, want) {
					t.Fatalf("the revision's text as written before suites reads back as\n%+v\nwant\n%+v", decoded, want)
				}
			})
		}
	}
}

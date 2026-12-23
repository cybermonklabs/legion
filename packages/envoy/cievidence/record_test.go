package cievidence_test

import (
	"encoding/json"
	"reflect"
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

func everyFieldRun(id int64) cievidence.CheckRun {
	return cievidence.CheckRun{
		ID: id, AppID: 15368, AppSlug: "github-actions", Name: "envoy-go (leg 5)",
		Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess,
		StartedAt: observedAt, CompletedAt: observedAt.Add(7 * time.Minute),
		URL: "https://github.com/cybermonklabs/legion/actions/runs/1/job/2", CheckSuiteID: 41200330001,
		WorkflowEvent: "pull_request", Output: cievidence.CutOutput("The legs passed", "312 packages ran."),
		Unresolved: true, Read: &cievidence.ReadPoint{Boundary: 1765100000000001, BoundaryEpoch: 1766000000123456, ReadAt: observedAt.Add(time.Hour)},
		Seq: 1765100000000002, Epoch: 1766000000123456,
	}
}

func everyFieldStatus(context string, id int64, state cievidence.StatusState) cievidence.Status {
	return cievidence.Status{
		ID: id, Context: context, State: state, CreatedAt: observedAt.Add(time.Duration(id) * time.Second),
		TargetURL: "https://example.test/" + context, Description: "the " + string(state) + " of " + context,
		CreatorLogin: "legion-tester[bot]", CreatorID: 271000,
	}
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
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
	statusMembers := []string{"context", "state", "created_at", "target_url", "description", "creator_login", "creator_id", "id"}
||||||| 31582146
	statusMembers := map[string]string{
		"Context": "context", "State": "state", "CreatedAt": "created_at", "TargetURL": "target_url",
		"Description": "description", "CreatorLogin": "creator_login", "CreatorID": "creator_id", "ID": "id",
	}
	statusType := reflect.TypeFor[cievidence.Status]()
	if statusType.NumField() != len(statusMembers) {
		t.Errorf("the contract's status has %d fields, want %d: name a new one here", statusType.NumField(), len(statusMembers))
	}
=======
	type wireStatus struct {
		Context      string    `json:"context"`
		State        string    `json:"state"`
		CreatedAt    time.Time `json:"created_at"`
		TargetURL    string    `json:"target_url"`
		Description  string    `json:"description"`
		CreatorLogin string    `json:"creator_login"`
		CreatorID    int64     `json:"creator_id"`
		ID           int64     `json:"id"`
	}
>>>>>>> f18118e6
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
					Statuses []wireStatus `json:"statuses"`
				} `json:"record"`
			}
			plain := inflate(t, text)
			if err := json.Unmarshal(plain, &members); err != nil {
				t.Fatal(err)
			}
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
			for _, member := range statusMembers {
				if _, ok := members.Record.Statuses[0][member]; !ok {
					t.Errorf("the revision's status has no %q: %s", member, plain)
				}
||||||| 31582146
			for field, member := range statusMembers {
				value, ok := fieldAt(reflect.ValueOf(decoded), field)
				if !ok || value.IsZero() {
					t.Errorf("the status has no %s, or loses it: %+v", field, decoded)
				}
				if _, ok := members.Record.Statuses[0][member]; !ok {
					t.Errorf("the revision's text names the status's %s by no member %q: %s", field, member, plain)
				}
=======
			want := wireStatus{
				Context: status.Context, State: string(state), CreatedAt: status.CreatedAt,
				TargetURL: status.TargetURL, Description: status.Description,
				CreatorLogin: status.CreatorLogin, CreatorID: status.CreatorID, ID: status.ID,
			}
			if got := members.Record.Statuses; len(got) != 1 || got[0] != want {
				t.Errorf("wire statuses = %+v, want one entry %+v", got, want)
>>>>>>> f18118e6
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
		Read:      cievidence.ReadPoint{Boundary: 1765100000000040, BoundaryEpoch: 1766000000123456, ReadAt: observedAt.Add(2 * time.Hour)},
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
	runs := decoded.Runs()
	if len(runs) != len(decoded.CheckRuns) {
		t.Fatalf("Runs gives %d runs of the answer's %d", len(runs), len(decoded.CheckRuns))
	}
	for i, run := range runs {
		if run.Read == nil || *run.Read != answer.Read {
			t.Fatalf("run %d of the answer carries the read point %v, want %+v", run.ID, run.Read, answer.Read)
		}
		if decoded.CheckRuns[i].Read != nil {
			t.Errorf("Runs changed the answer's own run %d", run.ID)
		}
	}
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
	runs[0].Read.Boundary++
	if runs[1].Read.Boundary != answer.Read.Boundary {
		t.Error("changing the first run's read boundary changed the second run")
	}
	if got := answer.Runs()[0].Read.Boundary; got != answer.Read.Boundary {
		t.Errorf("changing a returned boundary changed a subsequent Runs result to %d", got)
||||||| 31582146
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
=======
	runs[0].Read.Boundary++
	if runs[1].Read.Boundary != answer.Read.Boundary || decoded.Read.Boundary != answer.Read.Boundary {
		t.Errorf("changing one returned read point changed another: runs = %+v, answer = %+v", runs, decoded.Read)
>>>>>>> f18118e6
	}
}

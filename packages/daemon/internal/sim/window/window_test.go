package window

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func at(t *testing.T, s string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatalf("parse time %q: %v", s, err)
	}
	return parsed.UTC()
}

// Every section of a window file of the format this package writes (Format) — span, reach, parts,
// caps, P0 bounds, boots, down spans, pauses, issues with all fact courses and recorded timelines,
// repositories with base commits, queue settings, merge groups, pull requests, reviews, checks,
// queue stays, verdicts and complete reads, interned path sets, signals, unreadable inputs, raw
// file hashes, and the validation section — writes to gzip-compressed JSON and reads back equal
// to what was written, with a matching sha256, and the text Write writes is one the fast reading
// reads whole, with no fall back to json/v2.
func TestAWindowFileReadsBackAsItWasWritten(t *testing.T) {
	t.Parallel()
	intern := NewPathInterner()
	baseSet := intern.Intern([]string{"cmd/app/main.go", "pkg/a.go"})
	headSet := intern.Intern([]string{"pkg/a.go", "pkg/b.go"})

	want := Window{
		Format:       Format,
		Project:      "ACME",
		From:         at(t, "2001-03-05T10:00:00Z"),
		To:           at(t, "2001-03-05T16:00:00Z"),
		Before:       Duration(2 * time.Hour),
		After:        Duration(time.Hour),
		Parts:        []Part{{From: at(t, "2001-03-05T10:00:00Z"), To: at(t, "2001-03-05T16:00:00Z"), Release: "legion-v20.42.5", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Rule: "legion-v20.42.5"}},
		Caps:         []CapAt{{At: at(t, "2001-03-05T08:00:00Z"), Cap: 4}},
		P0Bounds:     []BoundAt{{At: at(t, "2001-03-05T10:00:00Z"), Bound: 2}},
		TickInterval: Duration(5 * time.Minute),
		GateSteps:    []string{"spec"},
		Boots: []Boot{
			{At: at(t, "2001-03-05T08:00:00Z"), Started: at(t, "2001-03-05T08:00:05Z"), Stopped: at(t, "2001-03-05T11:00:00Z")},
			{At: at(t, "2001-03-05T11:05:00Z"), Started: at(t, "2001-03-05T11:05:04Z"), Holding: at(t, "2001-03-05T11:05:02Z"), CaughtUp: at(t, "2001-03-05T11:05:03Z")},
		},
		DownSpans:        []Span{{From: at(t, "2001-03-05T11:00:00Z"), To: at(t, "2001-03-05T11:05:00Z")}},
		Pauses:           []PauseSpan{{Pause: 7, Reason: "maintenance", From: at(t, "2001-03-05T12:00:00Z"), To: at(t, "2001-03-05T12:10:00Z")}},
		DefaultAssignee:  "person-1",
		DefaultAssignees: []AssigneeAt{{At: at(t, "2001-03-05T13:00:00Z"), Assignee: "person-2"}},
		Issues: map[string]*Issue{
			"ACME-1": {
				Key:              "ACME-1",
				Project:          "ACME",
				Repo:             "acme/repo-1",
				Created:          at(t, "2001-03-05T09:00:00Z"),
				Priority:         []PriorityAt{{At: at(t, "2001-03-05T10:00:00Z"), Priority: "P1"}},
				ResolvedPriority: []ResolvedAt{{At: at(t, "2001-03-05T10:00:00Z"), Priority: "P1", Recorded: true}},
				Rank:             []RankAt{{At: at(t, "2001-03-05T10:00:00Z"), Rank: "a0"}},
				Status:           []StatusAt{{At: at(t, "2001-03-05T10:00:00Z"), Status: "todo"}, {At: at(t, "2001-03-05T14:00:00Z"), Status: "done"}},
				Labels:           []LabelsAt{{At: at(t, "2001-03-05T10:00:00Z"), Labels: []string{"legion"}}},
				Parents:          []ParentLink{{Parent: "OTHERA-1", From: at(t, "2001-03-05T10:00:00Z")}},
				Children:         []ChildFiling{{Child: "ACME-2", At: at(t, "2001-03-05T10:30:00Z")}},
				BlockedBy:        []BlockLink{{Blocker: "ACME-9", From: at(t, "2001-03-05T10:05:00Z"), To: at(t, "2001-03-05T10:15:00Z")}},
				Predecessors:     []PredecessorLink{{Predecessor: "ACME-0", From: at(t, "2001-03-05T10:00:00Z")}},
				Gates:            []GateEvent{{At: at(t, "2001-03-05T10:01:00Z"), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1, Open: true}},
				Holds:            []HoldSpan{{Start: at(t, "2001-03-05T10:20:00Z"), End: at(t, "2001-03-05T10:25:00Z"), EndedBy: "released", From: "implementing", Role: "implementer", Reason: "died"}},
				Asks:             []Ask{{ID: "ask-1", Kind: "question", AskedOf: "person-1", Opened: at(t, "2001-03-05T10:02:00Z"), Answered: at(t, "2001-03-05T10:04:00Z"), State: "answered", AnsweredBy: "person-1"}},
				Timeline: IssueTimeline{
					Entries: []Entry{{At: at(t, "2001-03-05T10:00:00Z"), Tree: "ACME-0", Generation: 1,
						Trees: []TreeAt{{At: at(t, "2001-03-05T11:00:00Z"), Tree: "ACME-1"}}}},
					Slots:    []SlotSpan{{Start: at(t, "2001-03-05T10:00:01Z"), End: at(t, "2001-03-05T13:00:00Z"), Kind: "queued_root", Reason: "past_review"}},
					Moves:    []PhaseMove{{At: at(t, "2001-03-05T10:00:02Z"), From: "admitted", To: "planning", RecordedFrom: "admitted", RecordedTo: "planning", Trigger: "gate_opened"}},
					Segments: []WorkSegment{{Phase: "planning", Role: "planner", Start: at(t, "2001-03-05T10:00:02Z"), End: at(t, "2001-03-05T10:30:00Z"), EndedBy: "move", Outcome: "planner_completed"}},
					Turns:    []Turn{{Role: "planner", Generation: 1, Start: at(t, "2001-03-05T10:01:00Z"), End: at(t, "2001-03-05T10:29:00Z"), EndedBy: "ended"}},
					Waits:    []Wait{{Kind: "link", Start: at(t, "2001-03-05T10:05:00Z"), End: at(t, "2001-03-05T10:15:00Z"), EndedBy: "blocker_done", On: []string{"ACME-9"}}},
					Pods:     []PodSpan{{Pod: "legion-acme-acme-1", Start: at(t, "2001-03-05T10:00:10Z"), End: at(t, "2001-03-05T13:15:00Z"), Released: true}},
					Leaves:   []Leave{{At: at(t, "2001-03-05T14:00:00Z"), Status: "done"}},
					Lingers:  []Linger{{At: at(t, "2001-03-05T14:00:00Z"), Until: at(t, "2001-03-05T15:00:00Z"), Closed: at(t, "2001-03-05T15:00:01Z")}},
					Ready:    []time.Time{at(t, "2001-03-05T13:30:00Z")},
					MergeForwards: []MergeForwardRound{
						{Start: at(t, "2001-03-05T13:10:00Z"), End: at(t, "2001-03-05T13:20:00Z"), Phase: "merging"},
					},
					MergeStateReads: []MergeStateRead{
						{At: at(t, "2001-03-05T13:05:00Z"), ReadAt: at(t, "2001-03-05T13:04:59Z"), Repo: "acme/repo-1", PullRequest: 10, HeadSHA: "1111111111111111111111111111111111111111", Base: "main", BaseSHA: "0000000000000000000000000000000000000001", Mergeable: "MERGEABLE", MergeState: "CLEAN"},
					},
					QueueDrops:   []QueueDrop{{At: at(t, "2001-03-05T13:25:00Z"), Line: "workflow: a pull request in merging left the merge queue; the daemon reads it from GitHub once"}},
					FreshRetries: []FreshRetry{{At: at(t, "2001-03-05T10:40:00Z"), Phase: "implementing", Role: "implementer"}},
				},
			},
			"ACME-2": {Key: "ACME-2", Project: "ACME", BlockedBy: []BlockLink{}},
			"ACME-3": {Key: "ACME-3", Project: "ACME"},
		},
		Repositories: map[string]*Repository{
			"acme/repo-1": {
				BaseBranch:     "main",
				RecordedFacts:  []RecordedFact{{Kind: "draft", From: at(t, "2001-03-05T10:00:00Z"), To: at(t, "2001-03-05T16:00:00Z")}},
				UnreadSpans:    []UnreadSpan{{Kind: "stack", Subject: "#10", From: at(t, "2001-03-05T13:00:00Z"), To: at(t, "2001-03-05T13:30:00Z"), Why: "stack trunk unavailable"}},
				RequiredChecks: []RequiredChecksAt{{Branch: "main", From: at(t, "2001-03-05T10:00:00Z"), Contexts: []string{"ci/test"}, Read: true}},
				Permissions:    []PermissionSpan{{Login: "alice", From: at(t, "2001-03-05T10:00:00Z"), To: at(t, "2001-03-05T16:00:00Z"), Level: "write"}},
				BaseCommits: []BaseCommit{
					{SHA: "0000000000000000000000000000000000000001", At: at(t, "2001-03-05T09:00:00Z"), Committed: at(t, "2001-03-05T08:59:00Z"), Branch: "main", PR: 5, Event: true, PathSet: baseSet},
				},
				QueueSettings: []QueueSettings{
					{Branch: "main", From: at(t, "2001-03-05T00:00:00Z"), Source: "history", Params: &QueueParams{MergeMethod: "SQUASH", MaxEntriesToBuild: 5, MinEntriesToMerge: 1, MaxEntriesToMerge: 4, MinEntriesToMergeWaitMinutes: 5, GroupingStrategy: "ALLGREEN", CheckResponseTimeoutMinutes: 60}},
				},
				MostGroupsAtOnce: []GroupsAtOnce{{Branch: "main", Count: 2, At: at(t, "2001-03-05T13:40:00Z")}},
				MergeGroups: []MergeGroup{
					{PullRequest: 10, Base: "main", BaseSHA: "0000000000000000000000000000000000000001", HeadBranch: "gh-readonly-queue/main/pr-10-0000000000000000000000000000000000000001", Start: at(t, "2001-03-05T13:35:00Z"), End: at(t, "2001-03-05T13:55:00Z"), Conclusion: "success",
						Runs: []CheckRun{{ID: 500, Name: "CI", HeadSHA: "2222222222222222222222222222222222222222", Status: "completed", Conclusion: "success", Attempt: 1, Created: at(t, "2001-03-05T13:35:00Z"), Started: at(t, "2001-03-05T13:35:10Z"), Ended: at(t, "2001-03-05T13:55:00Z")}}},
				},
				PullRequests: []PullRequest{
					{
						Number: 10, Issue: "ACME-1", State: "closed", Author: "person-agent[bot]", Base: "main",
						Created: at(t, "2001-03-05T11:00:00Z"), Closed: at(t, "2001-03-05T14:00:00Z"), Merged: at(t, "2001-03-05T14:00:00Z"),
						MergeCommit: "3333333333333333333333333333333333333333",
						HeadRef:     "legion/ACME-1", LinkedIssue: "ACME-1",
						Drafts:    []DraftAt{{At: at(t, "2001-03-05T11:00:00Z"), Draft: true}, {At: at(t, "2001-03-05T11:05:00Z")}},
						Bases:     []BaseAt{{At: at(t, "2001-03-05T11:00:00Z"), Name: "main"}},
						Stacks:    []StackAt{{At: at(t, "2001-03-05T11:00:00Z"), Number: 7, Trunk: "main"}, {At: at(t, "2001-03-05T12:00:00Z")}},
						CheckRuns: []HeadCheckRun{{Head: "1111111111111111111111111111111111111111", ID: 401, Name: "ci/test", AppID: 7, AppSlug: "legion-reviewer", Status: "completed", Conclusion: "success", Started: at(t, "2001-03-05T11:01:00Z"), Completed: at(t, "2001-03-05T11:10:00Z")}},
						Statuses:  []HeadStatus{{Head: "1111111111111111111111111111111111111111", Context: "ci/status", State: "success", At: at(t, "2001-03-05T11:10:00Z")}},
						Heads: []PRHead{
							{SHA: "1111111111111111111111111111111111111111", At: at(t, "2001-03-05T11:00:00Z"), From: "commit", Tip: "0000000000000000000000000000000000000001", MergeBase: "0000000000000000000000000000000000000001", PathSet: headSet,
								Before: "0000000000000000000000000000000000000002", Verdicts: []HeadVerdict{{Base: 0, Conflict: true, PathCount: 1}}},
						},
						Reviews: []Review{
							{ID: 699, At: at(t, "2001-03-05T12:00:00Z"), Actor: "person-2", Head: "1111111111111111111111111111111111111111", State: "approved", Dismissed: at(t, "2001-03-05T12:10:00Z")},
							{ID: 700, At: at(t, "2001-03-05T12:30:00Z"), Actor: "person-1", Head: "1111111111111111111111111111111111111111", State: "approved"},
						},
						Checks: []CheckRun{
							{ID: 400, Name: "CI", HeadSHA: "1111111111111111111111111111111111111111", Status: "completed", Conclusion: "success", Attempt: 1, Created: at(t, "2001-03-05T11:01:00Z"), Started: at(t, "2001-03-05T11:01:05Z"), Ended: at(t, "2001-03-05T11:10:00Z")},
						},
						QueueStays: []QueueStay{
							{Entered: at(t, "2001-03-05T13:34:00Z"), Exited: at(t, "2001-03-05T14:00:00Z"), EventID: 800, ExitCause: "merged", ExitCauseSource: "github", GitHubReason: "merged", Merged: true, MergeCommit: "3333333333333333333333333333333333333333"},
						},
					},
				},
				HeadSHAs:      []string{"1111111111111111111111111111111111111111", "4444444444444444444444444444444444444444"},
				PairVerdicts:  []PairVerdict{{PR1: 10, Head1: 0, PR2: 11, Head2: 1, Conflict: true, PathCount: 2}},
				CompleteReads: []time.Time{at(t, "2001-03-05T10:00:00Z"), at(t, "2001-03-05T10:05:00.5Z"), at(t, "2001-03-05T10:05:00.5Z")},
			},
		},
		Paths:    intern.Paths,
		PathSets: intern.PathSets,
		Signals: SignalSeries{
			Recorded: map[string][]Span{"provider": {{From: at(t, "2001-03-05T10:00:00Z"), To: at(t, "2001-03-05T16:00:00Z")}}},
			Provider: []ProviderMinute{{Minute: at(t, "2001-03-05T10:00:00Z"), Uncached: 120000, Limit: new(int64(6000000)), LimitSource: new("deployment-log"), LimitScope: new("Claude"), Own: 0, Provider: 1}},
			Kills:    []GuardKill{{At: at(t, "2001-03-05T10:20:00Z"), Pod: "legion-acme-acme-1", Role: "implementer", PID: 4242, Source: "both"}},
			KillMatch: &KillMatchSummary{
				Both: 1,
			},
			Asks: []SignalAsk{{Issue: "ACME-1", ID: "ask-1", Kind: "question", AskedOf: "person-1", Opened: at(t, "2001-03-05T10:02:00Z"), Answered: at(t, "2001-03-05T10:04:00Z"), State: "answered"}},
		},
		Unreadable:       []UnreadableInput{{Kind: "ancestor", Subject: "OTHERA-99", Reason: "not-found", Detail: "ancestor history missing"}},
		MissingAncestors: []string{"OTHERA-99"},
		RawFiles:         map[string]string{"log.jsonl": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
		Collector:        "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Validation: &Validation{
			RemovalReasons: []ValidationRemovalReason{
				{Repo: "acme/repo-1", PR: 10, EventID: 800, At: at(t, "2001-03-05T14:00:00Z"), GitHubReason: "merged", GitHubClass: "merged", ClassifierClass: "merged"},
			},
		},
	}

	out := filepath.Join(t.TempDir(), "window.json.gz")
	sum, size, err := Write(out, want)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(sum) != 64 || size <= 0 {
		t.Fatalf("Write returned sha256=%q size=%d; want 64-hex sha256 and positive size", sum, size)
	}
	gotSum, gotSize, err := SHA256(out)
	if err != nil {
		t.Fatalf("SHA256: %v", err)
	}
	if gotSum != sum || gotSize != size {
		t.Fatalf("SHA256 returned (%s, %d), Write returned (%s, %d)", gotSum, gotSize, sum, size)
	}
	got, readSum, err := Read(out, sum)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if readSum != sum {
		t.Fatalf("Read returned sha256 %s, want %s", readSum, sum)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Read round-trip mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
	if _, fast := decodeWindow(gunzipped(t, out)); !fast {
		t.Error("the fast reading left the text Write wrote to json/v2")
	}
	// Deterministic write: writing the same window again yields the exact same sha256 and size.
	out2 := filepath.Join(t.TempDir(), "window2.json.gz")
	sum2, size2, err := Write(out2, want)
	if err != nil {
		t.Fatalf("second Write: %v", err)
	}
	if sum2 != sum || size2 != size {
		t.Fatalf("second Write gave (%s, %d), want (%s, %d)", sum2, size2, sum, size)
	}
}

// gunzipped is the text of the gzip-compressed file at path.
func gunzipped(t *testing.T, path string) []byte {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatalf("gunzip %s: %v", path, err)
	}
	defer gz.Close()
	text, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("gunzip %s: %v", path, err)
	}
	return text
}

// A path set is held in memory as the plain path indices in increasing order, and the file holds
// it as its first index and the difference between each later index and the one before it: a
// window whose sets are runs of near indices writes small numbers, which is what keeps a recorded
// window's file inside the size a file store takes.
func TestAWindowFileHoldsItsPathSetsAsDifferences(t *testing.T) {
	t.Parallel()
	paths := make([]string, 101)
	for i := range paths {
		paths[i] = "pkg/f" + strconv.Itoa(i) + ".go"
	}
	sets := [][]int{{}, {0}, {0, 2, 3}, {1, 4, 100}, {100}}
	differences := [][]int{{}, {0}, {0, 2, 1}, {1, 3, 96}, {100}}

	want := Window{
		Format:       Format,
		Project:      "ACME",
		From:         at(t, "2001-03-05T10:00:00Z"),
		To:           at(t, "2001-03-05T12:00:00Z"),
		Parts:        []Part{{From: at(t, "2001-03-05T10:00:00Z"), To: at(t, "2001-03-05T12:00:00Z"), Release: "legion-v20.42.5", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Rule: "legion-v20.42.5"}},
		Caps:         []CapAt{{At: at(t, "2001-03-05T10:00:00Z"), Cap: 2}},
		TickInterval: Duration(5 * time.Minute),
		Issues:       map[string]*Issue{},
		Paths:        paths,
		PathSets:     sets,
	}

	out := filepath.Join(t.TempDir(), "window.json.gz")
	sum, _, err := Write(out, want)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, _, err := Read(out, sum)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if !reflect.DeepEqual(got.PathSets, sets) {
		t.Errorf("Read gives the path sets %v; want the plain indices %v", got.PathSets, sets)
	}

	var held struct {
		PathSets [][]int `json:"pathSets"`
	}
	if err := json.Unmarshal(gunzipped(t, out), &held); err != nil {
		t.Fatalf("decode the written file: %v", err)
	}
	if !reflect.DeepEqual(held.PathSets, differences) {
		t.Errorf("the file holds the path sets %v; want the differences %v", held.PathSets, differences)
	}
}

// Read refuses a window file of another format number, which a file built before the path sets
// were written as differences (format 1) is, refuses a file whose sha256 differs from the
// caller's expected sha256, and accepts uncompressed hand-written JSON files.
func TestAWindowFileRefusesAnotherFormatOrAWrongSha256(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	valid := Window{
		Format:       Format,
		Project:      "ACME",
		From:         at(t, "2001-03-05T10:00:00Z"),
		To:           at(t, "2001-03-05T12:00:00Z"),
		Parts:        []Part{{From: at(t, "2001-03-05T10:00:00Z"), To: at(t, "2001-03-05T12:00:00Z"), Release: "legion-v20.42.5", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Rule: "legion-v20.42.5"}},
		Caps:         []CapAt{{At: at(t, "2001-03-05T10:00:00Z"), Cap: 2}},
		TickInterval: Duration(5 * time.Minute),
		Issues:       map[string]*Issue{},
	}

	gzPath := filepath.Join(dir, "w.json.gz")
	sum, _, err := Write(gzPath, valid)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}

	wrongSum := strings.Repeat("0", 64)
	if wrongSum == sum {
		wrongSum = strings.Repeat("1", 64)
	}
	if _, _, err := Read(gzPath, wrongSum); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("Read with wrong sha256 returned %v; want error naming sha256", err)
	}

	badFormatPath := filepath.Join(dir, "bad-format.json")
	rawJSON, err := json.Marshal(valid)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	oldJSON := strings.Replace(string(rawJSON), `"format":`+strconv.Itoa(Format), `"format":1`, 1)
	if err := os.WriteFile(badFormatPath, []byte(oldJSON), 0o644); err != nil {
		t.Fatalf("write bad format: %v", err)
	}
	if _, _, err := Read(badFormatPath, ""); err == nil || !strings.Contains(err.Error(), "format 1") || !strings.Contains(err.Error(), "build the window again") {
		t.Fatalf("Read with format 1 returned %v; want error naming format 1 and saying to build the window again", err)
	}

	// Uncompressed hand-written JSON of the format this package writes reads back cleanly.
	plainPath := filepath.Join(dir, "plain.json")
	if err := os.WriteFile(plainPath, rawJSON, 0o644); err != nil {
		t.Fatalf("write plain: %v", err)
	}
	got, _, err := Read(plainPath, "")
	if err != nil {
		t.Fatalf("Read uncompressed plain JSON: %v", err)
	}
	if got.Project != "ACME" || got.Format != Format {
		t.Fatalf("Read uncompressed got project=%q format=%d", got.Project, got.Format)
	}
}

// A repository's complete reads read back as their course in time order, two reads of one moment
// included, and CompleteReadAt is the newest of them at or before a moment, none before the first.
// Read refuses a course out of time order or holding the zero time, naming the repository and the
// place, and a repository that holds none has no complete read at any moment.
func TestAWindowFileHoldsEachRepositorysCompleteReadsInTimeOrder(t *testing.T) {
	t.Parallel()
	first, second := at(t, "2001-03-05T10:00:00Z"), at(t, "2001-03-05T10:20:00Z")
	repo := &Repository{CompleteReads: []time.Time{first, second, second}}
	for _, row := range []struct {
		clock string
		want  time.Time
		found bool
	}{
		{"2001-03-05T09:59:59Z", time.Time{}, false},
		{"2001-03-05T10:00:00Z", first, true},
		{"2001-03-05T10:19:59Z", first, true},
		{"2001-03-05T10:20:00Z", second, true},
		{"2001-03-05T13:00:00Z", second, true},
	} {
		if got, found := repo.CompleteReadAt(at(t, row.clock)); found != row.found || !got.Equal(row.want) {
			t.Errorf("CompleteReadAt(%s) = %v, %t; want %v, %t", row.clock, got, found, row.want, row.found)
		}
	}
	if _, found := (&Repository{}).CompleteReadAt(second); found {
		t.Error("a repository that holds no complete read has one")
	}
	dir := t.TempDir()
	for _, row := range []struct {
		name, reads, refusal string
	}{
		{"in time order", `["2001-03-05T10:00:00Z","2001-03-05T10:20:00Z","2001-03-05T10:20:00Z"]`, ""},
		{"out of time order", `["2001-03-05T10:20:00Z","2001-03-05T10:00:00Z"]`,
			"the repository acme/repo-1: completeReads stands out of time order at place 1"},
		{"the zero time", `["2001-03-05T10:00:00Z","0001-01-01T00:00:00Z"]`,
			"the repository acme/repo-1: completeReads holds no time at place 1"},
	} {
		path := filepath.Join(dir, strings.ReplaceAll(row.name, " ", "-")+".json")
		text := `{"format":3,"project":"ACME","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z",` +
			`"tickInterval":"5m0s","repositories":{"acme/repo-1":{"baseBranch":"main","completeReads":` + row.reads + `}}}`
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		got, _, err := Read(path, "")
		if row.refusal != "" {
			if err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Errorf("%s: Read gave %v; want a refusal naming %q", row.name, err, row.refusal)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: Read: %v", row.name, err)
		}
		if reads := got.Repositories["acme/repo-1"].CompleteReads; !reflect.DeepEqual(reads, repo.CompleteReads) {
			t.Errorf("%s: Read gave the complete reads %v; want %v", row.name, reads, repo.CompleteReads)
		}
	}
}

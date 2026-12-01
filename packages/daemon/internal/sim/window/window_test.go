package window

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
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

// Every section of a format-1 window file — span, reach, parts, caps, P0 bounds, boots, down
// spans, pauses, issues with all fact courses and recorded timelines, repositories with base
// commits, queue settings, merge groups, pull requests, reviews, checks, queue stays and verdicts,
// interned path sets, signals, unreadable inputs, raw file hashes, and the validation section —
// writes to gzip-compressed JSON and reads back equal to what was written, with a matching sha256.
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
				Key:                  "ACME-1",
				Project:              "ACME",
				Repo:                 "acme/repo-1",
				Priority:             []PriorityAt{{At: at(t, "2001-03-05T10:00:00Z"), Priority: "P1"}},
				ResolvedPriority:     []PriorityAt{{At: at(t, "2001-03-05T10:00:00Z"), Priority: "P1"}},
				ResolvedFromDispatch: true,
				Rank:                 []RankAt{{At: at(t, "2001-03-05T10:00:00Z"), Rank: "a0"}},
				Status:               []StatusAt{{At: at(t, "2001-03-05T10:00:00Z"), Status: "todo"}, {At: at(t, "2001-03-05T14:00:00Z"), Status: "done"}},
				Labels:               []LabelsAt{{At: at(t, "2001-03-05T10:00:00Z"), Labels: []string{"legion"}}},
				Parents:              []ParentLink{{Parent: "OTHERA-1", From: at(t, "2001-03-05T10:00:00Z")}},
				Children:             []ChildFiling{{Child: "ACME-2", At: at(t, "2001-03-05T10:30:00Z")}},
				BlockedBy:            []BlockLink{{Blocker: "ACME-9", From: at(t, "2001-03-05T10:05:00Z"), To: at(t, "2001-03-05T10:15:00Z")}},
				Predecessors:         []PredecessorLink{{Predecessor: "ACME-0", From: at(t, "2001-03-05T10:00:00Z")}},
				Gates:                []GateEvent{{At: at(t, "2001-03-05T10:01:00Z"), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1, Open: true}},
				Holds:                []HoldSpan{{Start: at(t, "2001-03-05T10:20:00Z"), End: at(t, "2001-03-05T10:25:00Z"), EndedBy: "released", From: "implementing", Role: "implementer", Reason: "died"}},
				Asks:                 []Ask{{ID: "ask-1", Kind: "question", AskedOf: "person-1", Opened: at(t, "2001-03-05T10:02:00Z"), Answered: at(t, "2001-03-05T10:04:00Z"), State: "answered", AnsweredBy: "person-1"}},
				Timeline: IssueTimeline{
					Entries:  []Entry{{At: at(t, "2001-03-05T10:00:00Z"), Tree: "ACME-1", Generation: 1}},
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
		},
		Repositories: map[string]*Repository{
			"acme/repo-1": {
				BaseBranch: "main",
				BaseCommits: []BaseCommit{
					{SHA: "0000000000000000000000000000000000000001", At: at(t, "2001-03-05T09:00:00Z"), Committed: at(t, "2001-03-05T08:59:00Z"), Branch: "main", PR: 5, Event: true, PathSet: baseSet},
				},
				QueueSettings: []QueueSettings{
					{From: at(t, "2001-03-05T00:00:00Z"), Source: "history", Params: &QueueParams{MergeMethod: "SQUASH", MaxEntriesToBuild: 5, MinEntriesToMerge: 1, MaxEntriesToMerge: 4, MinEntriesToMergeWaitMinutes: 5, GroupingStrategy: "ALLGREEN", CheckResponseTimeoutMinutes: 60}},
				},
				MostGroupsAtOnce: &GroupsAtOnce{Count: 2, At: at(t, "2001-03-05T13:40:00Z")},
				MergeGroups: []MergeGroup{
					{PullRequest: 10, Base: "main", BaseSHA: "0000000000000000000000000000000000000001", HeadBranch: "gh-readonly-queue/main/pr-10-0000000000000000000000000000000000000001", Start: at(t, "2001-03-05T13:35:00Z"), End: at(t, "2001-03-05T13:55:00Z"), Conclusion: "success",
						Runs: []CheckRun{{ID: 500, Name: "CI", HeadSHA: "2222222222222222222222222222222222222222", Status: "completed", Conclusion: "success", Attempt: 1, Created: at(t, "2001-03-05T13:35:00Z"), Started: at(t, "2001-03-05T13:35:10Z"), Ended: at(t, "2001-03-05T13:55:00Z")}}},
				},
				PullRequests: []PullRequest{
					{
						Number: 10, Issue: "ACME-1", State: "closed", Author: "person-agent[bot]", Base: "main",
						Created: at(t, "2001-03-05T11:00:00Z"), Closed: at(t, "2001-03-05T14:00:00Z"), Merged: at(t, "2001-03-05T14:00:00Z"),
						MergeCommit: "3333333333333333333333333333333333333333",
						Heads: []PRHead{
							{SHA: "1111111111111111111111111111111111111111", At: at(t, "2001-03-05T11:00:00Z"), From: "commit", Tip: "0000000000000000000000000000000000000001", MergeBase: "0000000000000000000000000000000000000001", PathSet: headSet,
								Verdicts: []HeadVerdict{{Base: 0, Conflict: true, PathCount: 1}}},
						},
						Reviews: []Review{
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
				HeadSHAs:     []string{"1111111111111111111111111111111111111111", "4444444444444444444444444444444444444444"},
				PairVerdicts: []PairVerdict{{PR1: 10, Head1: 0, PR2: 11, Head2: 1, Conflict: true, PathCount: 2}},
			},
		},
		Paths:    intern.Paths,
		PathSets: intern.PathSets,
		Signals: SignalSeries{
			Recorded: map[string][]Span{"provider": {{From: at(t, "2001-03-05T10:00:00Z"), To: at(t, "2001-03-05T16:00:00Z")}}},
			Provider: []ProviderMinute{{Minute: at(t, "2001-03-05T10:00:00Z"), Uncached: 120000, Limit: new(int64(6000000)), LimitSource: new("gateway"), LimitScope: new("Claude"), Own: 0, Provider: 1}},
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

// Read refuses a window file of another format number, refuses a file whose sha256 differs from
// the caller's expected sha256, and accepts uncompressed hand-written format-1 JSON files.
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
	badJSON := strings.Replace(string(rawJSON), `"format":1`, `"format":2`, 1)
	if err := os.WriteFile(badFormatPath, []byte(badJSON), 0o644); err != nil {
		t.Fatalf("write bad format: %v", err)
	}
	if _, _, err := Read(badFormatPath, ""); err == nil || !strings.Contains(err.Error(), "format 2") {
		t.Fatalf("Read with format 2 returned %v; want error naming format 2", err)
	}

	// Uncompressed hand-written JSON with format 1 reads back cleanly.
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

// A written window file interns repeated paths and path sets once at the top level and stores
// verdicts as integer indices, holding no path list inside any commit, head or verdict.
func TestAWindowFileHoldsNoPathList(t *testing.T) {
	t.Parallel()
	intern := NewPathInterner()
	setA := intern.Intern([]string{"pkg/alpha.go", "pkg/beta.go"})
	setB := intern.Intern([]string{"pkg/beta.go", "pkg/alpha.go"})
	if setA != setB {
		t.Fatalf("same paths in different order interned to %d and %d; want same index", setA, setB)
	}
	setC := intern.Intern([]string{"pkg/beta.go", "pkg/gamma.go"})

	w := Window{
		Format:       Format,
		Project:      "ACME",
		From:         at(t, "2001-03-05T10:00:00Z"),
		To:           at(t, "2001-03-05T12:00:00Z"),
		Parts:        []Part{{From: at(t, "2001-03-05T10:00:00Z"), To: at(t, "2001-03-05T12:00:00Z"), Release: "legion-v20.42.5", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Rule: "legion-v20.42.5"}},
		Caps:         []CapAt{{At: at(t, "2001-03-05T10:00:00Z"), Cap: 2}},
		TickInterval: Duration(5 * time.Minute),
		Issues:       map[string]*Issue{},
		Paths:        intern.Paths,
		PathSets:     intern.PathSets,
		Repositories: map[string]*Repository{
			"acme/repo-1": {
				BaseBranch: "main",
				BaseCommits: []BaseCommit{
					{SHA: "0000000000000000000000000000000000000001", At: at(t, "2001-03-05T10:00:00Z"), Branch: "main", PathSet: setA},
					{SHA: "0000000000000000000000000000000000000002", At: at(t, "2001-03-05T10:30:00Z"), Branch: "main", PathSet: setC},
				},
				PullRequests: []PullRequest{
					{
						Number: 1, Issue: "ACME-1", Base: "main",
						Heads: []PRHead{
							{SHA: "1111111111111111111111111111111111111111", At: at(t, "2001-03-05T10:05:00Z"), From: "commit", Tip: "0000000000000000000000000000000000000002", MergeBase: "0000000000000000000000000000000000000001", PathSet: setB,
								Verdicts: []HeadVerdict{{Base: 1, Conflict: true, PathCount: 1}}},
						},
					},
				},
			},
		},
	}

	out := filepath.Join(t.TempDir(), "compact.json.gz")
	if _, _, err := Write(out, w); err != nil {
		t.Fatalf("Write: %v", err)
	}

	// Decompress and inspect raw JSON structure directly.
	f, err := os.Open(out)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gz.Close()
	body, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("read gzip: %v", err)
	}

	// Each distinct path appears exactly once in the entire serialized JSON.
	for _, p := range []string{"pkg/alpha.go", "pkg/beta.go", "pkg/gamma.go"} {
		if n := strings.Count(string(body), p); n != 1 {
			t.Errorf("path %q appears %d times in written JSON; want 1 (interned once)", p, n)
		}
	}

	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("unmarshal raw JSON: %v", err)
	}
	// Inside repositories, no object may carry a "paths" key.
	var checkNoPaths func(path string, v any)
	checkNoPaths = func(loc string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				if k == "paths" {
					t.Errorf("found path list key %q at %s; repositories must store pathSet indices only", k, loc)
				}
				checkNoPaths(loc+"."+k, val)
			}
		case []any:
			for i, elem := range x {
				checkNoPaths(loc+"["+string(rune('0'+i%10))+"]", elem)
			}
		}
	}
	checkNoPaths("repositories", decoded["repositories"])
}

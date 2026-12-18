package raw

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func rawFixture(name string) string {
	return filepath.Join("testdata", "raw", name)
}

func mustAt(t *testing.T, s string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return parsed.UTC()
}

func TestRawBuildKeepsAuthoritativeCreationAcrossEventNormalization(t *testing.T) {
	t.Parallel()
	detail := `{"key":"ACME-1","project":"ACME","status":"done","priority":0,"resolved_priority":0,` +
		`"rank":"z","parent":"CURRENT-1","blocked_by":["CURRENT-2"],"created_at":"2001-03-05T08:15:00Z"}`
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile:                    jsonLines(bootLine),
		RawIssuesDir + "/ACME-1.json": detail,
		RawIssuesDir + "/ACME-2.json": strings.Replace(detail, "ACME-1", "ACME-2", 1),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(
			`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T10:20:00Z","payload":{"key":"ACME-1","status":"todo","priority":2,"rank":"a0","parent":null,"blocked_by":[],"changed":["status"]}}`,
			`{"id":102,"seq":2,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:30:00Z","payload":{"key":"ACME-1","status":"todo","priority":2,"rank":"a0","parent":null,"blocked_by":[],"changed":["status"]}}`,
		),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	issue := w.Issues["ACME-1"]
	if issue == nil {
		t.Fatal("the event-backed issue is absent")
	}
	if want := mustAt(t, "2001-03-05T08:15:00Z"); !issue.Created.Equal(want) {
		t.Errorf("Created = %s, want the detail's %s", issue.Created, want)
	}
	if len(issue.Status) != 1 || issue.Status[0].Status != "todo" ||
		!issue.Status[0].At.Equal(mustAt(t, "2001-03-05T10:20:00Z")) {
		t.Errorf("Status = %+v, want the normalized event course, not today's detail", issue.Status)
	}
	if len(issue.Rank) != 1 || issue.Rank[0].Rank != "a0" ||
		len(issue.Priority) != 1 || issue.Priority[0].Priority != "P2" ||
		len(issue.Parents) != 0 || len(issue.BlockedBy) != 0 {
		t.Errorf("collection-current detail changed historical rank, priority or links: %+v", issue)
	}
	if w.Issues["ACME-2"] != nil {
		t.Error("a detail without events or daemon history introduced an issue")
	}
}

func TestLegacyRawWithoutIssueMetadataKeepsCreationUnknown(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"issue.created", "issue.updated", "reopen"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			event := func(seq int, eventType, status, at string) string {
				return fmt.Sprintf(`{"id":%d,"seq":%d,"issue_key":"ACME-1","project":"ACME","type":%q,"actor":{"kind":"user","id":"person-1"},"created_at":%q,"payload":{"key":"ACME-1","status":%q,"priority":2,"rank":"a0","parent":null,"blocked_by":[],"changed":["status"]}}`,
					100+seq, seq, eventType, at, status)
			}
			var events string
			if kind == "reopen" {
				events = jsonLines(
					event(1, "issue.updated", "done", "2001-03-05T09:30:00Z"),
					event(2, "issue.updated", "todo", "2001-03-05T10:00:00Z"),
				)
			} else {
				events = jsonLines(event(1, kind, "todo", "2001-03-05T10:00:00Z"))
			}
			dir := writeRawDir(t, shortWindow(t), map[string]string{
				RawLogFile:                     jsonLines(bootLine),
				RawEventsDir + "/ACME-1.jsonl": events,
			})
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if issue := w.Issues["ACME-1"]; issue == nil || !issue.Created.IsZero() {
				t.Fatalf("an issue without authoritative metadata acquired creation: %+v", issue)
			}
		})
	}
}

func TestRawIssueDetailsRequireManifestIntegrity(t *testing.T) {
	t.Parallel()
	const name = RawIssuesDir + "/ACME-1.json"
	const detail = `{"key":"ACME-1","status":"todo","priority":2,"resolved_priority":2,"created_at":"2001-03-05T08:15:00Z"}`
	for _, manifested := range []bool{false, true} {
		t.Run(fmt.Sprintf("manifested=%t", manifested), func(t *testing.T) {
			t.Parallel()
			files := map[string]string{RawLogFile: jsonLines(bootLine)}
			if manifested {
				files[name] = detail
			}
			dir := writeRawDir(t, shortWindow(t), files)
			if err := os.MkdirAll(filepath.Join(dir, RawIssuesDir), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(detail+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			want := "not listed in raw.json"
			if manifested {
				want = "sha256"
			}
			if _, err := Build(dir, BuildOptions{}); err == nil || !strings.Contains(err.Error(), name) ||
				!strings.Contains(err.Error(), want) {
				t.Fatalf("Build = %v, want %s refusal naming %s", err, want, name)
			}
		})
	}
}

func TestRawBuildPreservesDependencyKnowledge(t *testing.T) {
	t.Parallel()
	at := mustAt(t, "2001-03-05T10:20:00Z")
	for _, test := range []struct {
		name  string
		field string
		read  bool
		links []window.BlockLink
	}{
		{name: "missing"},
		{name: "null", field: `,"blocked_by":null`},
		{name: "empty", field: `,"blocked_by":[]`, read: true},
		{name: "linked", field: `,"blocked_by":["ACME-2"]`, read: true,
			links: []window.BlockLink{{Blocker: "ACME-2", From: at}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			event := fmt.Sprintf(`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T10:20:00Z","payload":{"key":"ACME-1","status":"todo","priority":2,"rank":"a0","changed":["status"]%s}}`, test.field)
			dir := writeRawDir(t, shortWindow(t), map[string]string{
				RawLogFile:                     jsonLines(bootLine),
				RawEventsDir + "/ACME-1.jsonl": jsonLines(event),
				RawIssuesDir + "/ACME-1.json":  `{"key":"ACME-1","status":"done","priority":0,"resolved_priority":0,"rank":"z","blocked_by":["CURRENT-1"],"created_at":"2001-03-05T08:15:00Z"}`,
			})
			built, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			before, err := json.Marshal(built)
			if err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "window.json.gz")
			sum, size, err := window.Write(out, built)
			if err != nil {
				t.Fatal(err)
			}
			other := filepath.Join(t.TempDir(), "window.json.gz")
			otherSum, otherSize, err := window.Write(other, built)
			if err != nil {
				t.Fatal(err)
			}
			if sum != otherSum || size != otherSize {
				t.Errorf("identical windows wrote different digests or sizes: %s/%d, %s/%d", sum, size, otherSum, otherSize)
			}
			after, err := json.Marshal(built)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(before, after) {
				t.Error("Write changed its input window")
			}
			read, _, err := window.Read(out, sum)
			if err != nil {
				t.Fatal(err)
			}
			for _, stage := range []struct {
				name string
				w    window.Window
			}{{"built", built}, {"round trip", read}} {
				issue := stage.w.Issues["ACME-1"]
				if issue == nil {
					t.Fatalf("%s issue is absent", stage.name)
				}
				wantReads := []window.BlockedByReadAt{{From: at, Read: test.read}}
				if !reflect.DeepEqual(issue.BlockedByReads, wantReads) || !reflect.DeepEqual(issue.BlockedBy, test.links) {
					t.Errorf("%s dependencies = %+v, reads %+v; want %+v, reads %+v",
						stage.name, issue.BlockedBy, issue.BlockedByReads, test.links, wantReads)
				}
				if !issue.Created.Equal(mustAt(t, "2001-03-05T08:15:00Z")) {
					t.Errorf("%s creation = %s, want the immutable detail fact", stage.name, issue.Created)
				}
			}
		})
	}
}

// Inventory over every clause of R2's list of inputs: each row names the clause, the format field
// that holds it, and verifies that Build on testdata/raw/r2-complete fills that field with the
// hand-written expected value.
func TestTheInputHoldsEveryFactThatR2Names(t *testing.T) {
	t.Parallel()
	w, err := Build(rawFixture("r2-complete"), BuildOptions{})
	if err != nil {
		t.Fatalf("Build(r2-complete): %v", err)
	}

	prByNum := func(repo string, num int) *window.PullRequest {
		r := w.Repositories[repo]
		if r == nil {
			t.Fatalf("missing repository %s", repo)
		}
		for i := range r.PullRequests {
			if r.PullRequests[i].Number == num {
				return &r.PullRequests[i]
			}
		}
		t.Fatalf("missing PR #%d in %s", num, repo)
		return nil
	}

	rows := []struct {
		clause string
		field  string
		check  func(t *testing.T)
	}{
		{
			clause: "arrival with priority and rank over time",
			field:  "Issues[key].Timeline.Entries, Priority, ResolvedPriority, Rank",
			check: func(t *testing.T) {
				iss := w.Issues["ACME-1"]
				if iss == nil {
					t.Fatal("missing ACME-1")
				}
				wantEntries := []window.Entry{{At: mustAt(t, "2001-03-05T10:00:00Z"), Tree: "ACME-1", Generation: 1}}
				if !reflect.DeepEqual(iss.Timeline.Entries, wantEntries) {
					t.Errorf("Entries = %+v, want %+v", iss.Timeline.Entries, wantEntries)
				}
				wantPrio := []window.PriorityAt{
					{At: mustAt(t, "2001-03-05T10:00:00Z"), Priority: "P1"},
					{At: mustAt(t, "2001-03-05T10:05:00Z"), Priority: "P0"},
				}
				if !reflect.DeepEqual(iss.Priority, wantPrio) {
					t.Errorf("Priority = %+v, want %+v", iss.Priority, wantPrio)
				}
				// Every event of ACME-1 carries resolved_priority, so each stretch of its
				// resolved course is Dispatch's own, not one the reader rebuilt.
				wantResolved := []window.ResolvedAt{
					{At: mustAt(t, "2001-03-05T10:00:00Z"), Priority: "P1", Recorded: true},
					{At: mustAt(t, "2001-03-05T10:05:00Z"), Priority: "P0", Recorded: true},
				}
				if !reflect.DeepEqual(iss.ResolvedPriority, wantResolved) {
					t.Errorf("ResolvedPriority = %+v, want %+v", iss.ResolvedPriority, wantResolved)
				}
				wantRank := []window.RankAt{
					{At: mustAt(t, "2001-03-05T10:00:00Z"), Rank: "a0"},
					{At: mustAt(t, "2001-03-05T10:05:00Z"), Rank: "a1"},
				}
				if !reflect.DeepEqual(iss.Rank, wantRank) {
					t.Errorf("Rank = %+v, want %+v", iss.Rank, wantRank)
				}
			},
		},
		{
			clause: "each blocked_by link with its lifetime",
			field:  "Issues[key].BlockedBy",
			check: func(t *testing.T) {
				want := []window.BlockLink{{Blocker: "ACME-9", From: mustAt(t, "2001-03-05T10:05:00Z"), To: mustAt(t, "2001-03-05T10:12:00Z")}}
				if got := w.Issues["ACME-1"].BlockedBy; !reflect.DeepEqual(got, want) {
					t.Errorf("BlockedBy = %+v, want %+v", got, want)
				}
			},
		},
		{
			clause: "each parent and child with its lifetime",
			field:  "Issues[key].Parents and Issues[parent].Children",
			check: func(t *testing.T) {
				wantParent := []window.ParentLink{{Parent: "ACME-1", From: mustAt(t, "2001-03-05T10:20:00Z"), To: mustAt(t, "2001-03-05T11:00:00Z")}}
				if got := w.Issues["ACME-2"].Parents; !reflect.DeepEqual(got, wantParent) {
					t.Errorf("ACME-2.Parents = %+v, want %+v", got, wantParent)
				}
				wantChildren := []window.ChildFiling{{Child: "ACME-2", At: mustAt(t, "2001-03-05T10:20:00Z")}}
				if got := w.Issues["ACME-1"].Children; !reflect.DeepEqual(got, wantChildren) {
					t.Errorf("ACME-1.Children = %+v, want %+v", got, wantChildren)
				}
			},
		},
		{
			clause: "each turn of each role with its start and end",
			field:  "Issues[key].Timeline.Turns",
			check: func(t *testing.T) {
				want := []window.Turn{
					{Role: "planner", Generation: 1, Start: mustAt(t, "2001-03-05T10:01:00Z"), End: mustAt(t, "2001-03-05T10:10:00Z"), EndedBy: "ended"},
					{Role: "implementer", Generation: 1, Start: mustAt(t, "2001-03-05T10:16:00Z"), End: mustAt(t, "2001-03-05T10:26:00Z"), EndedBy: "ended"},
					{Role: "tester", Generation: 1, Start: mustAt(t, "2001-03-05T10:31:00Z"), End: mustAt(t, "2001-03-05T10:38:00Z"), EndedBy: "ended"},
				}
				if got := w.Issues["ACME-1"].Timeline.Turns; !reflect.DeepEqual(got, want) {
					t.Errorf("Turns = %+v, want %+v", got, want)
				}
			},
		},
		{
			clause: "each work segment of each phase with its length, role and outcome",
			field:  "Issues[key].Timeline.Segments",
			check: func(t *testing.T) {
				segs := w.Issues["ACME-1"].Timeline.Segments
				if len(segs) < 3 {
					t.Fatalf("expected at least 3 segments, got %d: %+v", len(segs), segs)
				}
				// Planning segment: 10:00:10 -> 10:15:00, planner, outcome planner_completed.
				var foundPlanning bool
				for _, s := range segs {
					if s.Phase == "planning" {
						foundPlanning = true
						if s.Role != "planner" || !s.Start.Equal(mustAt(t, "2001-03-05T10:00:10Z")) || !s.End.Equal(mustAt(t, "2001-03-05T10:15:00Z")) || s.Outcome != "planner_completed" {
							t.Errorf("planning segment = %+v", s)
						}
					}
				}
				if !foundPlanning {
					t.Errorf("no planning segment in %+v", segs)
				}
			},
		},
		{
			clause: "each check of a pull request with its length and result",
			field:  "Repositories[repo].PullRequests[].Checks",
			check: func(t *testing.T) {
				pr := prByNum("acme/repo-1", 10)
				want := []window.CheckRun{{
					ID: 6001, Name: "CI", HeadSHA: "1111111111111111111111111111111111111111",
					Status: "completed", Conclusion: "success", Attempt: 1,
					Created: mustAt(t, "2001-03-05T10:31:00Z"), Started: mustAt(t, "2001-03-05T10:31:10Z"), Ended: mustAt(t, "2001-03-05T10:41:10Z"),
				}}
				if !reflect.DeepEqual(pr.Checks, want) {
					t.Errorf("Checks = %+v, want %+v", pr.Checks, want)
				}
			},
		},
		{
			clause: "each review and test send-back with its cause",
			field:  "Issues[key].Timeline.Moves[].Cause",
			check: func(t *testing.T) {
				var causes []string
				for _, m := range w.Issues["ACME-1"].Timeline.Moves {
					if m.Cause != "" {
						causes = append(causes, m.Cause)
					}
				}
				want := []string{"test_failed", "review_changes"}
				if !reflect.DeepEqual(causes, want) {
					t.Errorf("send-back causes = %v, want %v", causes, want)
				}
			},
		},
		{
			clause: "each merge outcome",
			field:  "Repositories[repo].PullRequests[].Merged, MergeCommit and BaseCommits",
			check: func(t *testing.T) {
				pr := prByNum("acme/repo-1", 10)
				if pr.Issue != "ACME-1" || !pr.Merged.Equal(mustAt(t, "2001-03-05T12:00:00Z")) || pr.MergeCommit != "3333333333333333333333333333333333333333" {
					t.Errorf("PR #10 merge = (issue=%q merged=%v commit=%q)", pr.Issue, pr.Merged, pr.MergeCommit)
				}
				commits := w.Repositories["acme/repo-1"].BaseCommits
				if len(commits) != 3 || commits[2].SHA != "3333333333333333333333333333333333333333" || !commits[2].Event {
					t.Errorf("BaseCommits = %+v", commits)
				}
			},
		},
		{
			clause: "each queue entry and exit with its cause",
			field:  "Repositories[repo].PullRequests[].QueueStays",
			check: func(t *testing.T) {
				pr := prByNum("acme/repo-1", 10)
				want := []window.QueueStay{
					{Entered: mustAt(t, "2001-03-05T11:25:00Z"), Exited: mustAt(t, "2001-03-05T11:36:00Z"), EventID: 802, ExitCause: "failed-checks", ExitCauseSource: "classifier"},
					{Entered: mustAt(t, "2001-03-05T11:46:00Z"), Exited: mustAt(t, "2001-03-05T12:00:01Z"), EventID: 805, ExitCause: "merged", ExitCauseSource: "classifier", Merged: true, MergeCommit: "3333333333333333333333333333333333333333"},
				}
				if !reflect.DeepEqual(pr.QueueStays, want) {
					t.Errorf("QueueStays = %+v, want %+v", pr.QueueStays, want)
				}
			},
		},
		{
			clause: "other projects' entries",
			field:  "Repositories[repo].PullRequests[].OtherProject",
			check: func(t *testing.T) {
				pr := prByNum("acme/repo-1", 20)
				if !pr.OtherProject || pr.Issue != "" || len(pr.QueueStays) != 1 || pr.QueueStays[0].ExitCause != "merged" {
					t.Errorf("other-project PR #20 = %+v", pr)
				}
			},
		},
		{
			clause: "each group built on gh-readonly-queue/ with its checks' result",
			field:  "Repositories[repo].MergeGroups",
			check: func(t *testing.T) {
				groups := w.Repositories["acme/repo-1"].MergeGroups
				if len(groups) != 2 {
					t.Fatalf("len(MergeGroups) = %d, want 2: %+v", len(groups), groups)
				}
				if groups[0].PullRequest != 10 || groups[0].Conclusion != "failure" || groups[1].PullRequest != 10 || groups[1].Conclusion != "success" {
					t.Errorf("MergeGroups = %+v", groups)
				}
			},
		},
		{
			clause: "the queue's settings and their source (history and taken with mostGroupsAtOnce)",
			field:  "Repositories[repo].QueueSettings and MostGroupsAtOnce",
			check: func(t *testing.T) {
				qs1 := w.Repositories["acme/repo-1"].QueueSettings
				if len(qs1) != 1 || qs1[0].Source != "history" || qs1[0].Params.MaxEntriesToBuild != 5 || qs1[0].Params.MaxEntriesToMerge != 4 {
					t.Errorf("acme/repo-1 QueueSettings = %+v", qs1)
				}
				repo2 := w.Repositories["acme/repo-2"]
				if repo2 == nil || len(repo2.QueueSettings) != 1 || repo2.QueueSettings[0].Source != "taken" || repo2.QueueSettings[0].Params.GroupingStrategy != "HEADGREEN" {
					t.Errorf("acme/repo-2 QueueSettings = %+v", repo2)
				}
				if len(repo2.MostGroupsAtOnce) != 1 || repo2.MostGroupsAtOnce[0].Branch != "main" || repo2.MostGroupsAtOnce[0].Count != 2 {
					t.Errorf("acme/repo-2 MostGroupsAtOnce = %+v, want Count 2 of main", repo2.MostGroupsAtOnce)
				}
			},
		},
		{
			clause: "git head-against-base verdicts and pair verdicts without path lists",
			field:  "Paths, PathSets, PullRequests[].Heads[].Verdicts, Repositories[].PairVerdicts",
			check: func(t *testing.T) {
				pr := prByNum("acme/repo-1", 10)
				if len(pr.Heads) != 1 || pr.Heads[0].PathSet < 0 || len(pr.Heads[0].Verdicts) != 1 || pr.Heads[0].Verdicts[0].Base != 1 {
					t.Errorf("PR #10 Heads = %+v", pr.Heads)
				}
				pairs := w.Repositories["acme/repo-1"].PairVerdicts
				if len(pairs) != 1 || !pairs[0].Conflict || pairs[0].PathCount != 1 {
					t.Errorf("PairVerdicts = %+v", pairs)
				}
			},
		},
		{
			clause: "signals series (provider, kills, asks) and pod lifetimes",
			field:  "Signals.Provider, Signals.Kills, Signals.Asks, Issues[key].Timeline.Pods",
			check: func(t *testing.T) {
				if len(w.Signals.Provider) != 1 || w.Signals.Provider[0].Uncached != 100000 {
					t.Errorf("Provider = %+v", w.Signals.Provider)
				}
				if len(w.Signals.Kills) != 1 || w.Signals.KillMatch == nil || w.Signals.KillMatch.Both != 1 {
					t.Errorf("Kills = %+v, KillMatch = %+v", w.Signals.Kills, w.Signals.KillMatch)
				}
				if len(w.Signals.Asks) != 1 || w.Signals.Asks[0].AskedOf != "person-1" {
					t.Errorf("Asks = %+v", w.Signals.Asks)
				}
				pods := w.Issues["ACME-1"].Timeline.Pods
				if len(pods) != 1 || !pods[0].Released || !pods[0].Start.Equal(mustAt(t, "2001-03-05T10:00:06Z")) || !pods[0].End.Equal(mustAt(t, "2001-03-05T11:25:00Z")) {
					t.Errorf("Pods = %+v", pods)
				}
			},
		},
	}

	for _, row := range rows {
		t.Run(row.clause, func(t *testing.T) {
			if row.field == "" {
				t.Fatal("row names no field")
			}
			row.check(t)
		})
	}
}

// The reader keeps each daemon boot (start, started, stopped, reconcile hold/caught-up) and each
// down span between one process's stop (or last line) and the next process's start.
func TestTheReaderKeepsADownSpanAndEachBoot(t *testing.T) {
	t.Parallel()
	w, err := Build(rawFixture("boots-and-parts"), BuildOptions{})
	if err != nil {
		t.Fatalf("Build(boots-and-parts): %v", err)
	}
	wantBoots := []window.Boot{
		{
			At:      mustAt(t, "2001-03-05T09:30:00Z"),
			Started: mustAt(t, "2001-03-05T09:30:10Z"),
			Stopped: mustAt(t, "2001-03-05T11:00:00Z"),
		},
		{
			At:       mustAt(t, "2001-03-05T11:10:00Z"),
			Started:  mustAt(t, "2001-03-05T11:10:15Z"),
			Holding:  mustAt(t, "2001-03-05T11:10:05Z"),
			CaughtUp: mustAt(t, "2001-03-05T11:10:08Z"),
		},
	}
	if !reflect.DeepEqual(w.Boots, wantBoots) {
		t.Errorf("Boots =\n  %+v\nwant\n  %+v", w.Boots, wantBoots)
	}
	wantDown := []window.Span{{From: mustAt(t, "2001-03-05T11:00:00Z"), To: mustAt(t, "2001-03-05T11:10:00Z")}}
	if !reflect.DeepEqual(w.DownSpans, wantDown) {
		t.Errorf("DownSpans = %+v, want %+v", w.DownSpans, wantDown)
	}
}

// Where Dispatch recorded no resolved_priority on an issue's events, the reader rebuilds its
// resolved priority from its ancestors' events across projects (P0 parent OTHERA-1 -> P2 later),
// each stretch of the course reading as rebuilt rather than recorded, and lists an ancestor whose
// history is missing (OTHERA-99) in MissingAncestors and Unreadable.
func TestTheReaderRebuildsResolvedPriorityFromTheAncestorsEvents(t *testing.T) {
	t.Parallel()
	w, err := Build(rawFixture("ancestors"), BuildOptions{})
	if err != nil {
		t.Fatalf("Build(ancestors): %v", err)
	}
	iss1 := w.Issues["ACME-1"]
	if iss1 == nil {
		t.Fatal("missing ACME-1")
	}
	wantResolved := []window.ResolvedAt{
		{At: mustAt(t, "2001-03-05T10:00:00Z"), Priority: "P0"},
		{At: mustAt(t, "2001-03-05T11:00:00Z"), Priority: "P2"},
	}
	if !reflect.DeepEqual(iss1.ResolvedPriority, wantResolved) {
		t.Errorf("ACME-1.ResolvedPriority = %+v, want %+v", iss1.ResolvedPriority, wantResolved)
	}
	if !slices.Contains(w.MissingAncestors, "OTHERA-99") {
		t.Errorf("MissingAncestors = %v, want OTHERA-99", w.MissingAncestors)
	}
	foundUnreadable := slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool {
		return u.Kind == "ancestor" && u.Subject == "OTHERA-99"
	})
	if !foundUnreadable {
		t.Errorf("Unreadable = %+v, want entry for missing ancestor OTHERA-99", w.Unreadable)
	}
}

// Each part starts at its boot's process-start marker, before readiness, and a part with no
// matching completed boot in the window's reach is refused.
func TestTheReaderTakesEachPartsRuleFromItsBootLine(t *testing.T) {
	t.Parallel()
	w, err := Build(rawFixture("boots-and-parts"), BuildOptions{})
	if err != nil {
		t.Fatalf("Build(boots-and-parts): %v", err)
	}
	wantParts := []window.Part{
		{
			From:    mustAt(t, "2001-03-05T09:30:00Z"),
			To:      mustAt(t, "2001-03-05T11:10:00Z"),
			Release: "legion-v19.57.3",
			Commit:  "1111111111111111111111111111111111111111",
			Rule:    "legion-v19.57.3",
		},
		{
			From:    mustAt(t, "2001-03-05T11:10:00Z"),
			To:      mustAt(t, "2001-03-05T13:00:00Z"),
			Release: "legion-v20.42.5",
			Commit:  "2222222222222222222222222222222222222222",
			Rule:    "legion-v20.42.5",
		},
	}
	if !reflect.DeepEqual(w.Parts, wantParts) {
		t.Errorf("Parts =\n  %+v\nwant\n  %+v", w.Parts, wantParts)
	}

	// Now build a raw dir whose configured part has no boot line at or after its Start: must fail.
	dir := t.TempDir()
	logData := []byte(`{"time":"2001-03-05T09:30:10Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}` + "\n")
	if err := os.WriteFile(filepath.Join(dir, "log.jsonl"), logData, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(logData)
	manifest := RawManifest{
		Format:       RawFormat,
		Project:      "ACME",
		From:         mustAt(t, "2001-03-05T10:00:00Z"),
		To:           mustAt(t, "2001-03-05T12:00:00Z"),
		Before:       window.Duration(time.Hour),
		TickInterval: window.Duration(5 * time.Minute),
		Parts: []RawPart{{
			Start:   mustAt(t, "2001-03-05T11:00:00Z"),
			Release: "legion-v20.42.5",
			Commit:  "2222222222222222222222222222222222222222",
			Rule:    "legion-v20.42.5",
		}},
		Files: map[string]string{"log.jsonl": hex.EncodeToString(sum[:])},
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, RawManifestFile), manifestBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(dir, BuildOptions{}); err == nil || !strings.Contains(err.Error(), "boot") {
		t.Fatalf("Build with unbooted part returned %v; want refusal naming boot line", err)
	}
}

// The reader extracts every reviewed event from a pull request's timeline with its head commit,
// review state, actor and submission time.
func TestTheReaderTakesEachReviewFromTheTimeline(t *testing.T) {
	t.Parallel()
	w, err := Build(rawFixture("removals-and-reviews"), BuildOptions{})
	if err != nil {
		t.Fatalf("Build(removals-and-reviews): %v", err)
	}
	repo := w.Repositories["acme/repo-1"]
	if repo == nil || len(repo.PullRequests) != 1 {
		t.Fatalf("Repositories[acme/repo-1] = %+v", repo)
	}
	want := []window.Review{
		{ID: 710, At: mustAt(t, "2001-03-05T10:20:00Z"), Actor: "person-1", Head: "1111111111111111111111111111111111111111", State: "changes_requested"},
		{ID: 711, At: mustAt(t, "2001-03-05T10:35:00Z"), Actor: "person-1", Head: "2222222222222222222222222222222222222222", State: "approved"},
	}
	if got := repo.PullRequests[0].Reviews; !reflect.DeepEqual(got, want) {
		t.Errorf("Reviews =\n  %+v\nwant\n  %+v", got, want)
	}
}

// A review the timeline's review_dismissed event names keeps the time of its dismissal, and the
// state it stood in until then, which that event gives: GitHub's REST answer calls the review
// dismissed whenever it is read, so its state alone would take the approval back from its
// submission. person-1's approval #711 of 10:35 was dismissed at 10:50, and the approval #712 of
// 11:00 stands to the end. person-2's review #713 GitHub calls dismissed, and no event of the
// timeline names its dismissal, so it keeps that state and no time.
func TestTheReaderKeepsTheTimeOfEachReviewsDismissal(t *testing.T) {
	t.Parallel()
	const head = "2222222222222222222222222222222222222222"
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawTimelinesDir + "/acme__repo-1/10.jsonl": jsonLines(`[` +
			`{"event":"committed","sha":"` + head + `","committer":{"date":"2001-03-05T10:30:00Z"}},` +
			`{"event":"reviewed","id":711,"user":{"login":"person-1"},"state":"dismissed","submitted_at":"2001-03-05T10:35:00Z","commit_id":"` + head + `"},` +
			`{"event":"review_dismissed","id":9101,"actor":{"login":"person-1"},"created_at":"2001-03-05T10:50:00Z","commit_id":null,` +
			`"dismissed_review":{"state":"approved","review_id":711,"dismissal_message":"text 1"}},` +
			`{"event":"reviewed","id":712,"user":{"login":"person-1"},"state":"approved","submitted_at":"2001-03-05T11:00:00Z","commit_id":"` + head + `"},` +
			`{"event":"reviewed","id":713,"user":{"login":"person-2"},"state":"dismissed","submitted_at":"2001-03-05T11:10:00Z","commit_id":"` + head + `"}` +
			`]`),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	repo := w.Repositories["acme/repo-1"]
	if repo == nil || len(repo.PullRequests) != 1 {
		t.Fatalf("Repositories[acme/repo-1] = %+v", repo)
	}
	want := []window.Review{
		{ID: 711, At: mustAt(t, "2001-03-05T10:35:00Z"), Actor: "person-1", Head: head, State: "approved",
			Dismissed: mustAt(t, "2001-03-05T10:50:00Z")},
		{ID: 712, At: mustAt(t, "2001-03-05T11:00:00Z"), Actor: "person-1", Head: head, State: "approved"},
		{ID: 713, At: mustAt(t, "2001-03-05T11:10:00Z"), Actor: "person-2", Head: head, State: "dismissed"},
	}
	if got := repo.PullRequests[0].Reviews; !reflect.DeepEqual(got, want) {
		t.Errorf("Reviews =\n  %+v\nwant\n  %+v", got, want)
	}
}

// When --removal-reasons is supplied, Build uses GitHub's GraphQL reason where provided (marking
// ExitCauseSource "github"), falls back to the REST classifier otherwise (marking ExitCauseSource
// "classifier"), and stores the GraphQL-vs-classifier comparison in Validation, which ForRun
// strips so no simulation run reads it. Without --removal-reasons, Validation is nil and every
// removal uses the classifier.
func TestBuildKeepsTheRemovalReasonsApartFromEveryRun(t *testing.T) {
	t.Parallel()
	withReasons, err := Build(rawFixture("removals-and-reviews"), BuildOptions{
		RemovalReasonsPath: rawFixture("removals-and-reviews-reasons.json"),
	})
	if err != nil {
		t.Fatalf("Build with removal reasons: %v", err)
	}
	stays := withReasons.Repositories["acme/repo-1"].PullRequests[0].QueueStays
	if len(stays) != 2 {
		t.Fatalf("len(QueueStays) = %d, want 2: %+v", len(stays), stays)
	}
	// Stay 1 had GraphQL reason "failed_checks" (even though REST classifier saw no group and said "conflict").
	if stays[0].ExitCause != "failed-checks" || stays[0].ExitCauseSource != "github" || stays[0].GitHubReason != "failed_checks" {
		t.Errorf("stay 0 = %+v; want failed-checks from github (failed_checks)", stays[0])
	}
	// Stay 2 had no GraphQL reason, so REST classifier gives "dequeued" from "classifier".
	if stays[1].ExitCause != "dequeued" || stays[1].ExitCauseSource != "classifier" || stays[1].GitHubReason != "" {
		t.Errorf("stay 1 = %+v; want dequeued from classifier", stays[1])
	}
	if withReasons.Validation == nil || len(withReasons.Validation.RemovalReasons) != 1 {
		t.Fatalf("Validation = %+v, want 1 RemovalReason record", withReasons.Validation)
	}
	wantVal := window.ValidationRemovalReason{
		Repo: "acme/repo-1", PR: 10, EventID: 9002, At: mustAt(t, "2001-03-05T10:45:00Z"),
		GitHubReason: "failed_checks", GitHubClass: "failed-checks", ClassifierClass: "conflict",
	}
	if got := withReasons.Validation.RemovalReasons[0]; got != wantVal {
		t.Errorf("Validation.RemovalReasons[0] = %+v, want %+v", got, wantVal)
	}
	// ForRun strips Validation while preserving run inputs.
	forRun := withReasons.ForRun()
	if forRun.Validation != nil {
		t.Errorf("ForRun().Validation = %+v, want nil", forRun.Validation)
	}
	if len(forRun.Repositories["acme/repo-1"].PullRequests[0].QueueStays) != 2 {
		t.Errorf("ForRun dropped QueueStays")
	}
	// The reasons file is an input the window was built from, so its sha256 stands in RawFiles
	// beside the raw directory's own files.
	reasons, err := os.ReadFile(rawFixture("removals-and-reviews-reasons.json"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(reasons)
	if got, want := withReasons.RawFiles[RemovalReasonsInput], hex.EncodeToString(sum[:]); got != want {
		t.Errorf("RawFiles[%q] = %q, want the reasons file's sha256 %s", RemovalReasonsInput, got, want)
	}

	// Without --removal-reasons, Validation is nil and both stays come from the classifier.
	withoutReasons, err := Build(rawFixture("removals-and-reviews"), BuildOptions{})
	if err != nil {
		t.Fatalf("Build without removal reasons: %v", err)
	}
	if withoutReasons.Validation != nil {
		t.Errorf("Validation without --removal-reasons = %+v, want nil", withoutReasons.Validation)
	}
	if got, held := withoutReasons.RawFiles[RemovalReasonsInput]; held {
		t.Errorf("RawFiles[%q] = %q without --removal-reasons, want no such input", RemovalReasonsInput, got)
	}
	staysNoFile := withoutReasons.Repositories["acme/repo-1"].PullRequests[0].QueueStays
	if staysNoFile[0].ExitCause != "conflict" || staysNoFile[0].ExitCauseSource != "classifier" {
		t.Errorf("stay 0 without reasons = %+v; want conflict from classifier", staysNoFile[0])
	}
}

// raw.json lists each repository the collector was told to read nothing of, with the issues that
// name it, and each other input it could not read, with why; the window lists each as an input it
// lacks, the skipped repository by its name with the issues that name it.
func TestBuildListsEachSkippedRepositoryAndEachUnreadInput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logData := []byte(`{"time":"2001-03-05T09:30:10Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}` + "\n")
	if err := os.WriteFile(filepath.Join(dir, RawLogFile), logData, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(logData)
	manifest := RawManifest{
		Format:       RawFormat,
		Project:      "ACME",
		From:         mustAt(t, "2001-03-05T10:00:00Z"),
		To:           mustAt(t, "2001-03-05T12:00:00Z"),
		Before:       window.Duration(time.Hour),
		TickInterval: window.Duration(5 * time.Minute),
		Parts:        []RawPart{{Start: mustAt(t, "2001-03-05T09:00:00Z"), Release: "legion-v20.42.5", Rule: "legion-v20.42.5"}},
		Skipped:      []RawSkipped{{Repo: "acme/repo-2", Issues: []string{"ACME-3", "ACME-7"}}, {Repo: "acme/repo-4"}},
		Unread: []window.UnreadableInput{{Kind: "merges", Subject: "acme/repo-1:legion/ACME-9", Reason: "http-404",
			Detail: "GitHub answered 404 Not Found"}},
		Files: map[string]string{RawLogFile: hex.EncodeToString(sum[:])},
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, RawManifestFile), manifestBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []window.UnreadableInput{
		{Kind: "repository", Subject: "acme/repo-2", Reason: "skipped", Detail: "named by ACME-3, ACME-7"},
		{Kind: "repository", Subject: "acme/repo-4", Reason: "skipped"},
		{Kind: "merges", Subject: "acme/repo-1:legion/ACME-9", Reason: "http-404", Detail: "GitHub answered 404 Not Found"},
	}
	if !reflect.DeepEqual(w.Unreadable, want) {
		t.Errorf("Unreadable =\n  %+v\nwant\n  %+v", w.Unreadable, want)
	}
}

// A read issue of another project supplies the link and rank without claiming
// the pull request as work of the window's project.
func TestAPullRequestLinkedFromAnotherProjectKeepsItsReadIssue(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawEventsDir + "/OTHERA-5.jsonl": jsonLines(
			`{"id":501,"seq":1,"issue_key":"OTHERA-5","project":"OTHERA","type":"issue.created","actor":{"kind":"user","id":"person-2"},"created_at":"2001-03-05T10:05:00Z","payload":{"key":"OTHERA-5","project":"OTHERA","status":"in_progress","rank":"a0","priority":1,"labels":[],"parent":null,"blocked_by":[],"external_links":[{"url":"https://github.com/acme/repo-1/pull/20"}],"changed":["status"]}}`,
		),
		RawPullsDir + "/acme__repo-1/20.json": `{"number":20,"state":"closed","draft":false,"user":{"login":"person-2"},` +
			`"head":{"ref":"other/feat","sha":"2222222222222222222222222222222222222222"},` +
			`"base":{"ref":"main","sha":"0000000000000000000000000000000000000001"},` +
			`"created_at":"2001-03-05T10:50:00Z","closed_at":"2001-03-05T11:45:00Z","merged_at":"2001-03-05T11:45:00Z",` +
			`"merge_commit_sha":"4444444444444444444444444444444444444444"}`,
	})

	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	pulls := w.Repositories["acme/repo-1"].PullRequests
	if len(pulls) != 1 {
		t.Fatalf("PullRequests = %+v, want one", pulls)
	}
	if pulls[0].Issue != "" || pulls[0].LinkedIssue != "OTHERA-5" || pulls[0].OtherProject {
		t.Errorf("PR #20 = %+v; want linked OTHERA-5, no window-project issue and no unknown-project marker", pulls[0])
	}
}

// An ancestor the window holds no event of is one of the window's missing inputs alone: the
// filing of a child under it makes it no issue of the window, which holds nothing else of it.
func TestAMissingAncestorIsNoIssueOfTheWindow(t *testing.T) {
	t.Parallel()
	w, err := Build(rawFixture("ancestors"), BuildOptions{})
	if err != nil {
		t.Fatalf("Build(ancestors): %v", err)
	}
	if iss, held := w.Issues["OTHERA-99"]; held {
		t.Errorf("Issues[OTHERA-99] = %+v, want no issue: the window holds no event of it", iss)
	}
	if !slices.Contains(w.MissingAncestors, "OTHERA-99") {
		t.Errorf("MissingAncestors = %v, want OTHERA-99", w.MissingAncestors)
	}
	// The child whose parent it is stays, with its filing recorded on no issue of the window.
	if w.Issues["ACME-2"] == nil {
		t.Error("Issues[ACME-2] is missing; the window holds its events")
	}
}

// The window file holds each repository path once, in Window.Paths, and each set of them once, in
// Window.PathSets, which base commits and pull request heads name by index: no commit, head or
// verdict of a window Build writes holds a path list. Each path set's indices are sorted, whatever
// order their paths were first read in, so PathSetSharesPath answers on a written window read back.
func TestAWindowFileHoldsNoPathList(t *testing.T) {
	t.Parallel()
	// pkg/beta.go is read first, in the first base commit, so the second commit's set names it by
	// the lower index while naming pkg/alpha.go, read later, by the higher one.
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawMergesDir + "/acme__repo-1.jsonl": jsonLines(
			`{"sha":"0000000000000000000000000000000000000001","at":"2001-03-05T09:00:00Z","committed":"2001-03-05T08:59:00Z","branch":"main","pr":5,"event":true}`,
			`{"sha":"0000000000000000000000000000000000000002","at":"2001-03-05T10:30:00Z","committed":"2001-03-05T10:29:00Z","branch":"main","pr":6,"event":true}`,
			`{"sha":"0000000000000000000000000000000000000003","at":"2001-03-05T11:30:00Z","committed":"2001-03-05T11:29:00Z","branch":"main","pr":7,"event":true}`,
		),
		RawGitDir + "/acme__repo-1.jsonl": jsonLines(
			`{"kind":"commit","sha":"0000000000000000000000000000000000000001","paths":["pkg/beta.go"]}`,
			`{"kind":"commit","sha":"0000000000000000000000000000000000000002","paths":["pkg/alpha.go","pkg/beta.go"]}`,
			`{"kind":"commit","sha":"0000000000000000000000000000000000000003","paths":["pkg/gamma.go"]}`,
			`{"kind":"done","pr":0}`,
			`{"kind":"pull","pr":10,"merge":"","base":"main","baseChanges":[],"heads":1}`,
			`{"kind":"head","pr":10,"sha":"1111111111111111111111111111111111111111","at":"2001-03-05T10:05:00Z","from":"commit"}`,
			`{"kind":"done","pr":10}`,
			`{"kind":"reading","pr":10,"sha":"1111111111111111111111111111111111111111","tip":"0000000000000000000000000000000000000003","mergeBase":"0000000000000000000000000000000000000001","paths":["pkg/beta.go"],"verdicts":[{"base":"0000000000000000000000000000000000000002","conflict":true,"pathCount":1}]}`,
			`{"kind":"done","pr":10}`,
		),
	})

	built, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	out := filepath.Join(t.TempDir(), "window.json.gz")
	sum, _, err := window.Write(out, built)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	w, _, err := window.Read(out, sum)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	repo := w.Repositories["acme/repo-1"]
	if len(repo.BaseCommits) != 3 || len(repo.PullRequests) != 1 || len(repo.PullRequests[0].Heads) != 1 {
		t.Fatalf("repository = %+v", repo)
	}
	head := repo.PullRequests[0].Heads[0]
	for _, row := range []struct {
		what  string
		set   int
		paths []string
		share bool
	}{
		{what: "the first base commit", set: repo.BaseCommits[0].PathSet, paths: []string{"pkg/beta.go"}, share: true},
		{what: "the second base commit", set: repo.BaseCommits[1].PathSet, paths: []string{"pkg/alpha.go", "pkg/beta.go"}, share: true},
		{what: "the third base commit", set: repo.BaseCommits[2].PathSet, paths: []string{"pkg/gamma.go"}, share: false},
	} {
		if got := w.PathSetPaths(row.set); !reflect.DeepEqual(got, row.paths) {
			t.Errorf("the paths of %s = %v, want %v", row.what, got, row.paths)
		}
		if got := w.PathSetSharesPath(head.PathSet, row.set); got != row.share {
			t.Errorf("the head shares a path with %s = %v, want %v", row.what, got, row.share)
		}
	}

	body := readGzip(t, out)
	for _, path := range []string{"pkg/alpha.go", "pkg/beta.go", "pkg/gamma.go"} {
		if n := strings.Count(body, path); n != 1 {
			t.Errorf("the path %q is written %d times; want once, interned in paths", path, n)
		}
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatalf("unmarshal the written window: %v", err)
	}
	var holdsPaths func(where string, v any)
	holdsPaths = func(where string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for key, val := range x {
				if key == "paths" {
					t.Errorf("%s holds a path list; a repository names path sets by index alone", where)
				}
				holdsPaths(where+"."+key, val)
			}
		case []any:
			for _, elem := range x {
				holdsPaths(where, elem)
			}
		}
	}
	holdsPaths("repositories", decoded["repositories"])
}

// readGzip is the gzip-compressed file at path, decompressed.
func readGzip(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatalf("read %s as gzip: %v", path, err)
	}
	defer reader.Close()
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(body)
}

// renamedPull is the pull request #10 of the repository as GitHub serves it, whose base names
// the canonical repository acme/repo-1 whatever name it was read under, merged where merged
// says so: the read under the old name came first, before the merge, and the read under the
// canonical name after it.
func renamedPull(head, base, merge string, merged bool) string {
	state, closed, mergedAt, commit := "open", "null", "null", "null"
	if merged {
		state, closed, mergedAt, commit = "closed", `"2001-03-05T11:30:00Z"`, `"2001-03-05T11:30:00Z"`, `"`+merge+`"`
	}
	return fmt.Sprintf(`{"number":10,"state":%q,"draft":false,"user":{"login":"person-1"},`+
		`"head":{"ref":"legion/ACME-1","sha":%q},"base":{"ref":"main","sha":%q,"repo":{"full_name":"acme/repo-1"}},`+
		`"created_at":"2001-03-05T10:10:00Z","closed_at":%s,"merged_at":%s,"merge_commit_sha":%s}`,
		state, head, base, closed, mergedAt, commit)
}

// GitHub renamed the repository acme-old/repo-1 to acme/repo-1 and answers a read of either name
// with the same pull requests, so a collection that read both names holds every pull request of
// it twice. The canonical name is the one its pull requests carry, and the window holds one
// repository under it: each pull request, run and base commit once, the copy read under the
// canonical name; the issue that named the old name names the canonical one; and the fold stands
// among the window's inputs.
func TestARenamedRepositorysPullRequestsAreReadOnce(t *testing.T) {
	t.Parallel()
	head, base, merge := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)
	timeline := jsonLines(fmt.Sprintf(`[{"event":"committed","sha":%q,"committer":{"date":"2001-03-05T10:05:00Z"}}]`, head))
	runs := jsonLines(fmt.Sprintf(`{"total_count":1,"workflow_runs":[{"id":9100,"name":"CI","event":"pull_request",`+
		`"head_branch":"legion/ACME-1","head_sha":%q,"status":"completed","conclusion":"success","run_attempt":1,`+
		`"created_at":"2001-03-05T10:20:00Z","run_started_at":"2001-03-05T10:21:00Z","updated_at":"2001-03-05T10:30:00Z",`+
		`"pull_requests":[{"number":10}]}]}`, head))
	merges := jsonLines(fmt.Sprintf(`{"sha":%q,"at":"2001-03-05T11:30:00Z","branch":"main","pr":10,"event":true}`, merge))
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(
			`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},` +
				`"created_at":"2001-03-05T10:00:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"a0",` +
				`"priority":1,"labels":["legion"],"repo":"acme-old/repo-1","parent":null,"blocked_by":[],"changed":["status"]}}`,
		),
		RawPullsDir + "/acme-old__repo-1/10.json":           renamedPull(head, base, merge, false),
		RawPullsDir + "/acme__repo-1/10.json":               renamedPull(head, base, merge, true),
		RawTimelinesDir + "/acme-old__repo-1/10.jsonl":      timeline,
		RawTimelinesDir + "/acme__repo-1/10.jsonl":          timeline,
		RawRunsDir + "/acme-old__repo-1/pull_request.jsonl": runs,
		RawRunsDir + "/acme__repo-1/pull_request.jsonl":     runs,
		RawMergesDir + "/acme-old__repo-1.jsonl":            merges,
		RawMergesDir + "/acme__repo-1.jsonl":                merges,
	})

	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := slices.Sorted(maps.Keys(w.Repositories)); !slices.Equal(got, []string{"acme/repo-1"}) {
		t.Fatalf("the window holds the repositories %v, want acme/repo-1 alone", got)
	}
	repo := w.Repositories["acme/repo-1"]
	if len(repo.PullRequests) != 1 || repo.PullRequests[0].Number != 10 {
		t.Fatalf("the repository holds the pull requests %+v, want #10 alone", repo.PullRequests)
	}
	pull := repo.PullRequests[0]
	if pull.MergeCommit != merge || !pull.Merged.Equal(mustAt(t, "2001-03-05T11:30:00Z")) {
		t.Errorf("#10 merged %s as %q, want the copy read under acme/repo-1, merged 2001-03-05T11:30:00Z as %q",
			pull.Merged, pull.MergeCommit, merge)
	}
	if len(pull.Checks) != 1 || len(pull.Heads) != 1 {
		t.Errorf("#10 holds the checks %+v and the heads %+v, want one of each", pull.Checks, pull.Heads)
	}
	if len(repo.BaseCommits) != 1 || repo.BaseCommits[0].SHA != merge {
		t.Errorf("the repository holds the base commits %+v, want %s alone", repo.BaseCommits, merge)
	}
	if got := w.Issues["ACME-1"].Repo; got != "acme/repo-1" {
		t.Errorf("ACME-1 names the repository %q, want the canonical acme/repo-1", got)
	}
	want := window.UnreadableInput{Kind: "repository", Subject: "acme-old/repo-1", Reason: "renamed",
		Detail: "GitHub renamed it to acme/repo-1; 1 pull request both names hold is kept once"}
	if !slices.Contains(w.Unreadable, want) {
		t.Errorf("the window's inputs are %+v, want %+v among them", w.Unreadable, want)
	}
}

// A repository's canonical name is the one every pull request of it carries, so a directory
// whose pull requests name two repositories is no repository the reader can place: it refuses
// the window rather than folding it into either.
func TestARawDirectoryWhosePullRequestsNameTwoRepositoriesIsRefused(t *testing.T) {
	t.Parallel()
	head, base, merge := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)
	other := strings.Replace(renamedPull(head, base, merge, true), `"full_name":"acme/repo-1"`, `"full_name":"acme/repo-9"`, 1)
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile:                            jsonLines(bootLine),
		RawPullsDir + "/acme__repo-1/10.json": renamedPull(head, base, merge, true),
		RawPullsDir + "/acme__repo-1/11.json": strings.Replace(other, `"number":10`, `"number":11`, 1),
	})
	_, err := Build(dir, BuildOptions{})
	if err == nil || !strings.Contains(err.Error(), "acme/repo-9") || !strings.Contains(err.Error(), "acme/repo-1") {
		t.Fatalf("Build = %v, want a refusal naming both acme/repo-1 and acme/repo-9", err)
	}
}

// The collector's git file names the paths a head changes in the reading of that head, and the
// heads of one pull request change the same files over and over: the file of a fortnight of one
// repository names a few tens of thousands of distinct paths in millions of places. The build
// holds what the reader read of the directory until the window is built, so what a file costs
// the build is what the reader holds of it. The reader holds each path of a file once, so that
// cost follows the distinct paths of the file and not the places they stand in.
//
// The heap is read around the reading, so this one does not run beside another test.
func TestTheReaderHoldsAPathEveryReadingNamesOnce(t *testing.T) {
	const heads, paths = 200, 150
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile:                        jsonLines(bootLine),
		RawGitDir + "/acme__repo-1.jsonl": readingsOfTheSamePaths(heads, paths),
	})

	before := heldBytes()
	data, err := readRawDir(dir)
	if err != nil {
		t.Fatalf("readRawDir: %v", err)
	}
	held := heldBytes() - before
	runtime.KeepAlive(data)

	// A copy of a path in each of the 30,000 places those readings name weighs the file at over
	// two megabytes; each path held once, the places holding their 16-byte headers alone, it
	// weighs about six hundred kilobytes. The limit stands between the two.
	const limit = 1 << 20
	if held > limit {
		t.Errorf("the reader holds %d bytes of a git file whose %d readings each name the same %d paths, want under %d: each path held once",
			held, heads, paths, limit)
	}
}

// heldBytes is what the heap holds now: the bytes of everything still reachable, read after two
// collections, the second of which clears what the first left floating.
func heldBytes() uint64 {
	var stats runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

// readingsOfTheSamePaths is a git file of one pull request whose every head was read against the
// same base commit and names the same paths, as the heads of a pull request that is pushed again
// and again do.
func readingsOfTheSamePaths(heads, paths int) string {
	named := make([]string, paths)
	for i := range named {
		named[i] = fmt.Sprintf("packages/acme/internal/sim/raw/testdata/collected/%03d/a-file-whose-name-is-as-long-as-the-real-ones-%03d.go", i, i)
	}
	encoded, err := json.Marshal(named)
	if err != nil {
		panic(err)
	}
	base := strings.Repeat("b", 40)
	lines := []string{fmt.Sprintf(`{"kind":"pull","pr":10,"merge":"","base":"main","baseChanges":[],"heads":%d}`, heads)}
	for i := range heads {
		sha := fmt.Sprintf("%040x", i+1)
		lines = append(lines,
			fmt.Sprintf(`{"kind":"head","pr":10,"sha":"%s","at":"2001-03-05T10:%02d:00Z","from":"commit"}`, sha, i%60),
			fmt.Sprintf(`{"kind":"reading","pr":10,"sha":"%s","tip":"%s","mergeBase":"%s","paths":%s,"verdicts":[{"base":"%s","conflict":false,"pathCount":0}]}`,
				sha, base, base, encoded, base))
	}
	return jsonLines(append(lines, `{"kind":"done","pr":10}`)...)
}

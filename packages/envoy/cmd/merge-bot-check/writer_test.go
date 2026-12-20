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
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func sha(prefix string) string { return strings.Repeat(prefix, 10) }

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return t
}

func atp(s string) *time.Time {
	t := at(s)
	return &t
}

func botActor() *runActor {
	bot := stagingBot
	return &bot
}

var otherBot = &runActor{Login: "sjawhar-agent[bot]", ID: 329211056}

func mergedPull(number int, head, commit, mergedAt string, by *runActor) writerPull {
	pull := writerPull{Number: number, MergedAt: atp(mergedAt), MergeCommitSHA: commit, MergedBy: by}
	pull.Head.SHA = head
	return pull
}

func botRun(id int64, conclusion, startedAt string) writerCheckRun {
	run := writerCheckRun{ID: id, Name: "merge-bot", Status: "completed", Conclusion: conclusion, StartedAt: at(startedAt)}
	run.App.ID = legionAppID
	return run
}

// commitOf is the recorded commit named sha on main.
func commitOf(r *writerRecord, name string) *mainCommit {
	return &r.Main[slices.IndexFunc(r.Main, func(c mainCommit) bool { return c.SHA == name })]
}

var pusher = &runActor{Login: "sjawhar", ID: 5074378}

// insertBelow puts commit name, committed at committed, on main between above and above's first
// parent, as an update of main of kind (pr_merge or push) at landed would.
func insertBelow(r *writerRecord, above, name, committed, landed, kind string) {
	i := slices.IndexFunc(r.Main, func(m mainCommit) bool { return m.SHA == above })
	parent := r.Main[i].Parents[0]
	r.Main[i].Parents = []string{name}
	r.Main = slices.Insert(r.Main, i+1, mainCommit{SHA: name, Parents: []string{parent}, CommittedAt: at(committed)})
	j := slices.IndexFunc(r.Activity, func(a mainUpdate) bool { return a.After == above })
	r.Activity[j].Before = name
	actor := botActor()
	if kind == "push" {
		actor = pusher
	}
	r.Activity = slices.Insert(r.Activity, j+1, mainUpdate{Before: parent, After: name, Timestamp: at(landed), Type: kind, Actor: actor})
}

// removeCommit takes commit name off main, as if its update of main had never happened.
func removeCommit(r *writerRecord, name string) {
	i := slices.IndexFunc(r.Main, func(m mainCommit) bool { return m.SHA == name })
	parent := r.Main[i].Parents[0]
	r.Main[i-1].Parents = []string{parent}
	r.Main = slices.Delete(r.Main, i, i+1)
	j := slices.IndexFunc(r.Activity, func(a mainUpdate) bool { return a.After == name })
	r.Activity[j-1].Before = parent
	r.Activity = slices.Delete(r.Activity, j, j+1)
	delete(r.Merges, name)
}

func withoutRun(id int64) func(writerCheckRun) bool {
	return func(run writerCheckRun) bool { return run.ID == id }
}

// unconfirmed leaves the found-done row of #104 unsettled, as the journal holds it before the bot
// confirms the merge.
func unconfirmed(r *writerRecord) {
	r.Journal[1].Action, r.Journal[1].ConfirmedAt, r.Journal[1].Layers[0].Commit = "success_posted", nil, ""
}

// landAt moves the update of main that brought commit name to landed.
func landAt(r *writerRecord, name, landed string) {
	r.Activity[slices.IndexFunc(r.Activity, func(a mainUpdate) bool { return a.After == name })].Timestamp = at(landed)
}

// mergingAtDayEnd adds #108's unit, written before midnight and confirmed after it.
func mergingAtDayEnd(r *writerRecord) {
	insertBelow(r, sha("c107"), sha("c108"), "2026-12-23T00:00:01Z", "2026-12-23T00:00:01Z", "pr_merge")
	r.Journal = append(r.Journal, writerJournalRow{
		ID: 4, Staging: "019b4a00-0000-7000-8000-000000000003", Action: "success_posted", MainBefore: sha("c104"),
		Layers:     []mergebot.MergeLayer{{Number: 108, Head: sha("a108"), Commit: sha("c108")}},
		IntendedAt: at("2026-12-22T23:59:58.5Z"), PostedAt: atp("2026-12-22T23:59:59.2Z"), ConfirmedAt: atp("2026-12-23T00:00:02Z"),
	})
	r.Merges[sha("c108")] = []writerPull{mergedPull(108, sha("a108"), sha("c108"), "2026-12-23T00:00:01Z", botActor())}
	r.Checks[sha("a108")] = []writerCheckRun{botRun(9110, "success", "2026-12-22T23:59:59Z")}
}

// failurePostedAtDayEnd moves #105's refused unit to just before midnight, with its refusal and
// failure post after it.
func failurePostedAtDayEnd(r *writerRecord) {
	j := &r.Journal[2]
	j.IntendedAt, j.PostedAt = at("2026-12-22T23:59:58.3Z"), atp("2026-12-22T23:59:59Z")
	j.RefusedAt, j.FailurePostedAt = atp("2026-12-23T00:00:02.1Z"), atp("2026-12-23T00:00:03.2Z")
	for i := range r.Checks[sha("a105")] {
		run := &r.Checks[sha("a105")][i]
		run.StartedAt = map[int64]time.Time{9105: at("2026-12-22T23:59:59Z"), 9106: at("2026-12-23T00:00:03Z")}[run.ID]
	}
}

// untimed clears the refusal and failure-post times of #105's row, as a release before them wrote it.
func untimed(r *writerRecord) {
	r.Journal[2].RefusedAt, r.Journal[2].FailurePostedAt = nil, nil
}

// outsideLanding makes #105 merge as c1b0 after GitHub refused the bot's merge call, and the bot
// refuse that merge as outside its landing and post failure.
func outsideLanding(r *writerRecord) {
	insertBelow(r, sha("c107"), sha("c1b0"), "2026-12-22T04:00:05Z", "2026-12-22T04:00:05Z", "pr_merge")
	j := &r.Journal[2]
	j.Layers[0].Commit = sha("c1b0")
	j.RefusedKind, j.RefusedReason = mergebot.RefusedMergedOutside, "merged outside the landing: #105 merged at its tested head onto another parent"
	r.OpenPulls = slices.DeleteFunc(r.OpenPulls, func(p writerPull) bool { return p.Number == 105 })
	r.Checks[sha("a105")] = slices.DeleteFunc(r.Checks[sha("a105")], withoutRun(9106))
	r.Merges[sha("c1b0")] = []writerPull{mergedPull(105, sha("a105"), sha("c1b0"), "2026-12-22T04:00:05Z", botActor())}
}

// stackFailed makes row k a stack whose merge GitHub failed at refused, with its failure posted a
// second later.
func stackFailed(r *writerRecord, k int, top int, refused string) {
	j := &r.Journal[k]
	j.Action, j.ConfirmedAt = "failure_posted", nil
	j.RefusedKind, j.RefusedReason = mergebot.RefusedStackMergeFailed, fmt.Sprintf("GitHub failed the stack merge of #%d: merge conflict", top)
	j.RefusedAt, j.FailurePostedAt = atp(refused), new(at(refused).Add(time.Second))
}

// stackPartial makes the stack #102+#103 one whose merge GitHub failed after #102 merged: the row
// carries #102's commit, #103 stays open with failure posted, and #104 merges on #102.
func stackPartial(r *writerRecord) {
	stackFailed(r, 0, 103, "2026-12-22T02:00:11Z")
	r.Journal[0].Layers[1].Commit = ""
	r.Journal[1].MainBefore = sha("c102")
	removeCommit(r, sha("c103"))
	r.Checks[sha("a103")] = append(r.Checks[sha("a103")], botRun(9113, "failure", "2026-12-22T02:00:12Z"))
	open := writerPull{Number: 103}
	open.Head.SHA = sha("a103")
	r.OpenPulls = append(r.OpenPulls, open)
}

// runWriter replays r.
func runWriter(t *testing.T, r writerRecord) (int, string) {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"writer", "--from-file", path}, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func TestWriterLostRequestWatchAtDayEnd(t *testing.T) {
	for _, tc := range []struct {
		name, ended string
		want        int
	}{
		{name: "watch still open", want: 0},
		{name: "watch ended before day end", ended: "2026-12-22T23:00:00Z", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := readFixture[writerRecord](t, "writer", "day-pass")
			stackPartial(&r)
			j := &r.Journal[0]
			j.Action, j.RefusedKind, j.RefusedReason = "success_posted", "", ""
			j.RefusedAt, j.FailurePostedAt = nil, nil
			r.Checks[sha("a103")] = slices.DeleteFunc(r.Checks[sha("a103")], withoutRun(9113))
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			var record map[string]any
			if err := json.Unmarshal(b, &record); err != nil {
				t.Fatal(err)
			}
			row := record["journal"].([]any)[0].(map[string]any)
			row["request_lost_at"] = "2026-12-22T02:00:02Z"
			row["layers"].([]any)[0].(map[string]any)["watch_ended_at"] = "2026-12-22T02:00:07Z"
			if tc.ended != "" {
				layer := row["layers"].([]any)[1].(map[string]any)
				layer["watch_ended_at"] = tc.ended
			}
			b, err = json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "record.json")
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"writer", "--from-file", path}, &stdout, &stderr)
			if code != tc.want || (tc.want == 1 && !strings.Contains(stdout.String()+stderr.String(), "stands at the day's end")) {
				t.Fatalf("writer exit = %d, want %d; %s%s", code, tc.want, stdout.String(), stderr.String())
			}
		})
	}
}

// A stack row whose merge-async 202 was lost keeps #102 and #103 watched. The next group journals
// the same layers at the same heads (row 1 of day-pass), which ends the old row's watch on each
// layer with no commit recorded there, and merges them. Each merge belongs to the newer row alone.
// The control is day-pass with no lost row.
func TestWriterCountsANewerUnitsMergeOfAWatchedLayerOnce(t *testing.T) {
	for _, withLostRow := range []bool{false, true} {
		r := readFixture[writerRecord](t, "writer", "day-pass")
		if withLostRow {
			started, ended := at("2026-12-22T01:00:01Z"), at("2026-12-22T02:00:02Z")
			r.Journal = append([]writerJournalRow{{
				ID: 9, Staging: "019b4a00-0000-7000-8000-000000000000", Action: "success_posted", MainBefore: sha("0a0a"),
				Layers: []mergebot.MergeLayer{
					{Number: 102, Head: sha("a102"), WatchStartedAt: started, WatchEndedAt: ended},
					{Number: 103, Head: sha("a103"), WatchStartedAt: started, WatchEndedAt: ended},
				},
				IntendedAt: at("2026-12-22T01:00:00.25Z"), PostedAt: atp("2026-12-22T01:00:00.9Z"), RequestLostAt: atp("2026-12-22T01:00:01Z"),
			}}, r.Journal...)
			r.Checks[sha("a102")] = append(r.Checks[sha("a102")], botRun(9100, "success", "2026-12-22T01:00:00.5Z"))
			r.Checks[sha("a103")] = append(r.Checks[sha("a103")], botRun(9101, "success", "2026-12-22T01:00:00.5Z"))
		}
		if code, out := runWriter(t, r); code != 0 || strings.Contains(out, "journal rows, not one") {
			t.Errorf("with the lost row %t: writer exit = %d, want 0\n%s", withLostRow, code, out)
		}
	}
}

// At the rollback's handover drain posts failure on each layer a lost-request row still watches,
// and GitHub may then finish the merge it accepted on the success the bot posted before its call
// (spec v116 "No success stands"): the bot finds #103 merged under the watch, at its tested head
// on #102's commit, with drain's failure (check run 9120) between its success and its merge. That
// day passes. The same failure before the merge of a row that holds no lost request fails, and so
// does a failure posted on the lost row's head after the merge (check run 9121): only drain's
// failure before the merge is accepted.
func TestWriterAcceptsAMergeGitHubFinishedAfterTheHandover(t *testing.T) {
	for _, tc := range []struct {
		name        string
		lost, after bool
		want        int
	}{
		{name: "watched row", lost: true, want: 0},
		{name: "watched row, failure after the merge", lost: true, after: true, want: 1},
		{name: "row with no lost request", want: 1},
	} {
		r := readFixture[writerRecord](t, "writer", "day-pass")
		j := &r.Journal[0]
		if tc.lost {
			j.Action, j.ConfirmedAt, j.RequestLostAt = "success_posted", nil, atp("2026-12-22T02:00:02Z")
			for i, ended := range []string{"2026-12-22T02:00:05.5Z", "2026-12-22T02:00:06.5Z"} {
				j.Layers[i].WatchStartedAt, j.Layers[i].WatchEndedAt = at("2026-12-22T02:00:02Z"), at(ended)
			}
		}
		r.Checks[sha("a103")] = append(r.Checks[sha("a103")], botRun(9120, "failure", "2026-12-22T02:00:05.8Z"))
		if tc.after {
			r.Checks[sha("a103")] = append(r.Checks[sha("a103")], botRun(9121, "failure", "2026-12-22T02:00:07Z"))
		}
		if code, out := runWriter(t, r); code != tc.want {
			t.Errorf("%s: writer exit = %d, want %d\n%s", tc.name, code, tc.want, out)
		}
	}
}

func TestWriterFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, base string
		edit       func(*writerRecord)
		code       int
		fault      string
	}{
		{"day-pass", "day-pass", nil, 0, "found done: #104 at " + sha("a104") + " onto " + sha("c103") + ", merged 2026-12-22T03:00:03Z, 3s after its merge-bot success (check run 9104)"},
		{"empty", "empty", nil, 3, "main's first-parent history holds no commit on 2026-12-22"},
		{"merging-at-day-end", "day-pass", mergingAtDayEnd, 0, ""},
		{"other-actor", "day-pass", func(r *writerRecord) { r.Merges[sha("c104")][0].MergedBy = otherBot }, 1, "#104's merged_by is sjawhar-agent[bot] (329211056), not legion-implementer[bot] (343353655)"},
		{"no-journal-row", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c107"), sha("c1b0"), "2026-12-22T06:00:00Z", "2026-12-22T06:00:00Z", "pr_merge")
			r.Merges[sha("c1b0")] = []writerPull{mergedPull(110, sha("a110"), sha("c1b0"), "2026-12-22T06:00:00Z", botActor())}
		}, 1, "commit " + sha("c1b0") + " on main (#110, merged by legion-implementer[bot] at 2026-12-22T06:00:00Z) has no journal row"},
		// A write that is no pull request's merge, committed before the day, under the day's first
		// bot merge: it lands on the day and does not end the walk.
		{"direct-push-below-merge", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c102"), sha("d0d1"), "2026-12-21T23:50:00Z", "2026-12-22T01:59:00Z", "push")
			r.Merges[sha("d0d1")] = []writerPull{}
			r.Journal[0].MainBefore = sha("d0d1")
		}, 1, "commit " + sha("d0d1") + " on main (no pull request's merge, pushed by sjawhar at 2026-12-22T01:59:00Z) has no journal row"},
		// The merge queue committed a group before main moved to it: a commit committed before the
		// day lands on it, and so does each commit below it.
		{"committed-before-day-landed-on-day", "day-pass", func(r *writerRecord) {
			commitOf(r, sha("c102")).CommittedAt = at("2026-12-21T23:59:00Z")
		}, 0, "main: 3 commits on 2026-12-22"},
		{"landed-on-day-below-it", "day-pass", func(r *writerRecord) {
			commitOf(r, sha("c102")).CommittedAt = at("2026-12-21T23:59:00Z")
			insertBelow(r, sha("c102"), sha("c1b2"), "2026-12-21T23:55:00Z", "2026-12-22T01:00:00Z", "pr_merge")
			r.Merges[sha("c1b2")] = []writerPull{mergedPull(112, sha("a112"), sha("c1b2"), "2026-12-22T01:00:00Z", botActor())}
			r.Journal[0].MainBefore = sha("c1b2")
		}, 1, "commit " + sha("c1b2") + " on main (#112, merged by legion-implementer[bot] at 2026-12-22T01:00:00Z) has no journal row"},
		{"success-before-read", "day-pass", func(r *writerRecord) { r.Checks[sha("a104")][0].StartedAt = at("2026-12-22T02:59:00Z") }, 1, "#104's merge-bot success (check run 9104) was posted at 2026-12-22T02:59:00Z, before its row read main at 2026-12-22T03:00:00.4Z"},
		{"read-main-not-held", "day-pass", func(r *writerRecord) { r.Journal[1].MainBefore = sha("c102") }, 1, "the row of #104 read main at " + sha("c102") + ", which main no longer held: " + sha("c103") + " replaced it at 2026-12-22T02:00:06Z"},
		{"read-main-off-main", "day-pass", func(r *writerRecord) { r.Journal[1].MainBefore = sha("a104") }, 1, "the row of #104 read main at " + sha("a104") + ", a commit not on main's first-parent history"},
		// The bot's row names the commit main held when the row was written; no caller rewrites it
		// with a later read.
		{"read-main-rewritten", "day-pass", func(r *writerRecord) { r.Journal[1].IntendedAt = at("2026-12-22T02:00:05.5Z") }, 1, "the row of #104 read main at " + sha("c103") + ", which reached main only at 2026-12-22T02:00:06Z, after the row's write at 2026-12-22T02:00:05.5Z"},
		// A success posted before main held the row's main_before, on which the pull request merged.
		{"stale-success-rewritten", "day-pass", func(r *writerRecord) {
			j := &r.Journal[1]
			j.IntendedAt, j.PostedAt, j.ConfirmedAt = at("2026-12-22T02:00:05.5Z"), atp("2026-12-22T02:00:08.3Z"), atp("2026-12-22T02:00:09Z")
			commitOf(r, sha("c104")).CommittedAt = at("2026-12-22T02:00:07Z")
			r.Merges[sha("c104")][0].MergedAt = atp("2026-12-22T02:00:07Z")
			landAt(r, sha("c104"), "2026-12-22T02:00:07Z")
			r.Checks[sha("a104")][0].StartedAt = at("2026-12-22T02:00:05Z")
			r.Checks[sha("a104")] = append(r.Checks[sha("a104")], botRun(9204, "success", "2026-12-22T02:00:08Z"))
		}, 1, "the row of #104 read main at " + sha("c103") + ", which reached main only at 2026-12-22T02:00:06Z, after the row's write at 2026-12-22T02:00:05.5Z"},
		// A commit reaches main when the update of main that brought it happens, whatever its
		// committer date and its merged_at.
		{"read-main-landed-after-write", "day-pass", func(r *writerRecord) { landAt(r, sha("c103"), "2026-12-22T03:00:01Z") }, 1, "the row of #104 read main at " + sha("c103") + ", which reached main only at 2026-12-22T03:00:01Z, after the row's write at 2026-12-22T03:00:00.4Z"},
		{"tip-not-on-github-main", "day-pass", func(r *writerRecord) { r.GitHubMain, r.TipCompare = sha("c1b0"), "diverged" }, 3, "origin/main's tip " + sha("c107") + " is not on GitHub's main " + sha("c1b0") + ": GitHub compares them as diverged"},
		{"tip-behind-github-main", "day-pass", func(r *writerRecord) { r.GitHubMain, r.TipCompare = sha("c1b0"), "ahead" }, 0, ""},
		{"tip-compare-unread", "day-pass", func(r *writerRecord) { r.GitHubMain = sha("c1b0") }, 3, "whether origin/main's tip " + sha("c107") + " is on GitHub's main " + sha("c1b0") + " was not read"},
		{"bypass-actor", "day-pass", func(r *writerRecord) {
			r.Ruleset.BypassActors = []bypassActor{{new(int64(123)), "Integration", "always"}}
		}, 1, `ruleset bypass actor Integration 123 in mode "always" is not RepositoryRole 5 in mode "pull_request"`},
		{"bypass-null", "day-pass", func(r *writerRecord) { r.Ruleset.BypassActors = nil }, 3, "ruleset bypass_actors is unreadable"},
		{"found-done-other-head", "day-pass", func(r *writerRecord) {
			r.Merges[sha("c104")][0].Head.SHA = sha("a1f4")
			r.Checks[sha("a1f4")] = []writerCheckRun{botRun(9204, "success", "2026-12-22T03:00:00Z")}
		}, 1, "found done: #104 merged at " + sha("a1f4") + ", not at " + sha("a104") + ", the head its group tested"},
		{"found-done-other-parent", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c104"), sha("c1b1"), "2026-12-22T02:30:00Z", "2026-12-22T02:30:00Z", "pr_merge")
			r.Merges[sha("c1b1")] = []writerPull{mergedPull(111, sha("a111"), sha("c1b1"), "2026-12-22T02:30:00Z", &runActor{Login: "sjawhar", ID: 5074378})}
		}, 1, "found done: #104's squash commit " + sha("c104") + " is on " + sha("c1b1") + ", not on " + sha("c103") + ", the commit its row read on main"},
		{"success-standing", "day-pass", func(r *writerRecord) {
			r.Checks[sha("a106")] = append(r.Checks[sha("a106")], botRun(9108, "success", "2026-12-22T05:00:00Z"))
		}, 1, "a merge-bot success from App 5341240 (check run 9108, posted 2026-12-22T05:00:00Z) stands at the day's end on #106's head " + sha("a106") + ", which the bot is not merging"},
		{"merged-outside-landing", "day-pass", outsideLanding, 1, "commit " + sha("c1b0") + " on main (#105) is in a failure_posted journal row the bot did not confirm as its merge"},
		{"layer-missing", "day-pass", func(r *writerRecord) { r.Journal[0].Layers = r.Journal[0].Layers[:1] }, 1, "commit " + sha("c103") + " on main (#103, merged by legion-implementer[bot] at 2026-12-22T02:00:06Z) has no journal row"},
		{"layer-other-head", "day-pass", func(r *writerRecord) {
			r.Merges[sha("c103")][0].Head.SHA = sha("a1f3")
			r.Checks[sha("a1f3")] = []writerCheckRun{botRun(9203, "success", "2026-12-22T02:00:01Z")}
		}, 1, "#103 merged at " + sha("a1f3") + ", not at " + sha("a103") + ", the head its group tested"},
		{"layer-wrong-parent", "day-pass", func(r *writerRecord) { slices.Reverse(r.Journal[0].Layers) }, 1, "#103's squash commit " + sha("c103") + " is on " + sha("c102") + ", not on " + sha("0a0a") + ", the commit its row read on main"},
		{"history-unreadable", "day-pass", func(r *writerRecord) { r.Main = nil }, 3, "origin/main's first-parent history was not read"},
		{"history-no-boundary", "day-pass", func(r *writerRecord) { r.Main = r.Main[:4] }, 3, "origin/main's first-parent history ends at " + sha("c102") + ", and none of it landed before 2026-12-22T00:00:00Z"},
		{"merges-unread", "day-pass", func(r *writerRecord) { delete(r.Merges, sha("c103")) }, 3, "the pull request GitHub merged as " + sha("c103") + ", on origin/main's first-parent history, was not read"},
		{"not-fetched-past-day", "day-pass", func(r *writerRecord) { r.Main, r.TipCompare = r.Main[1:], "ahead" }, 3, "origin/main was not fetched past the day's end: its tip " + sha("c104") + " landed at 2026-12-22T03:00:03Z, and GitHub's main is " + sha("c107")},
		{"checks-unreadable", "day-pass", func(r *writerRecord) { delete(r.Checks, sha("a104")) }, 3, "merge-bot check runs at #104's merged head " + sha("a104") + " were not read"},
		{"standing-after-refusal", "day-pass", func(r *writerRecord) {
			r.Checks[sha("a105")] = slices.DeleteFunc(r.Checks[sha("a105")], withoutRun(9106))
		}, 1, "a merge-bot success from App 5341240 (check run 9105, posted 2026-12-22T04:00:00Z) stands at the day's end on #105's head " + sha("a105") + ", which the bot is not merging"},
		{"standing-row-open", "day-pass", func(r *writerRecord) {
			r.Checks[sha("a105")] = slices.DeleteFunc(r.Checks[sha("a105")], withoutRun(9106))
			j := &r.Journal[2]
			j.Action, j.RefusedKind, j.RefusedReason, j.RefusedAt, j.FailurePostedAt = "success_posted", "", "", nil, nil
		}, 3, "the journal has not settled the bot's merge of #105 at " + sha("a105") + ", on which merge-bot success (check run 9105) stands at the day's end"},
		// The bot refused #105 and posted its failure after midnight: it was landing #105 then.
		{"failure-posted-after-day-end", "day-pass", failurePostedAtDayEnd, 0, ""},
		{"merge-unconfirmed", "day-pass", unconfirmed, 3, "commit " + sha("c104") + " on main is the merge of #104 at " + sha("a104") + ", whose journal row the bot has not confirmed"},
		{"merge-unconfirmed-other-actor", "day-pass", func(r *writerRecord) {
			unconfirmed(r)
			r.Merges[sha("c104")][0].MergedBy = otherBot
		}, 1, "#104's merged_by is sjawhar-agent[bot] (329211056), not legion-implementer[bot] (343353655)"},
		{"merge-unconfirmed-other-parent", "day-pass", func(r *writerRecord) {
			unconfirmed(r)
			r.Journal[1].MainBefore = sha("c102")
		}, 1, "#104's squash commit " + sha("c104") + " is on " + sha("c103") + ", not on " + sha("c102") + ", the commit its row read on main"},
		{"merge-unconfirmed-success-replaced", "day-pass", func(r *writerRecord) {
			unconfirmed(r)
			r.Checks[sha("a104")] = append(r.Checks[sha("a104")], botRun(9200, "failure", "2026-12-22T03:00:10Z"))
		}, 1, "merge-bot failure (check run 9200, posted 2026-12-22T03:00:10Z) replaced the success that let #104 merge at " + sha("a104")},
		{"chain-broken", "day-pass", func(r *writerRecord) { r.Journal[2].MainBefore = sha("c103") }, 1, "the row of #105 read main at " + sha("c103") + ", but the bot's merge before it made " + sha("c104") + " and the journal holds no stop between them"},
		{"success-replaced", "day-pass", func(r *writerRecord) {
			r.Checks[sha("a104")] = append(r.Checks[sha("a104")], botRun(9200, "failure", "2026-12-22T03:00:10Z"))
		}, 1, "merge-bot failure (check run 9200, posted 2026-12-22T03:00:10Z) replaced the success that let #104 merge at " + sha("a104")},
		{"success-after-merge-only", "day-pass", func(r *writerRecord) { r.Checks[sha("a104")][0].StartedAt = at("2026-12-22T03:00:05Z") }, 1, "#104 merged at " + sha("a104") + " with no merge-bot check run of App 5341240 posted before its merge"},
		{"gate-not-success", "day-pass", func(r *writerRecord) { r.Checks[sha("a104")][0].Conclusion = "failure" }, 1, "the merge-bot run that let #104 merge (check run 9104) is failure, not success"},
		{"commit-in-two-rows", "day-pass", func(r *writerRecord) {
			other := r.Journal[1]
			other.ID = 5
			r.Journal = slices.Insert(r.Journal, 2, other)
		}, 1, "commit " + sha("c104") + " on main is the squash commit of 2 journal rows, not one"},
		{"squash-two-parents", "day-pass", func(r *writerRecord) { commitOf(r, sha("c104")).Parents = []string{sha("c103"), sha("d0d0")} }, 1, "#104's squash commit " + sha("c104") + " has 2 parents, not one"},
		{"layer-commit-off-main", "day-pass", func(r *writerRecord) { r.Journal[1].Layers[0].Commit = sha("c1ff") }, 1, "#104's squash commit " + sha("c1ff") + " is not on main's first-parent history"},
		{"read-before-day-end", "day-pass", func(r *writerRecord) { r.ReadAt = at("2026-12-22T23:00:00Z") }, 3, "the reading began at 2026-12-22T23:00:00Z, before the day's end"},
		{"journal-unread", "day-pass", func(r *writerRecord) { r.Journal = nil }, 3, "the merge journal was not read"},
		{"history-not-a-chain", "day-pass", func(r *writerRecord) { commitOf(r, sha("c104")).Parents = []string{sha("c102")} }, 3, "origin/main's recorded history is not one first-parent chain at " + sha("c104")},
		{"stray-success-after-failure", "day-pass", func(r *writerRecord) {
			r.Checks[sha("a105")] = append(r.Checks[sha("a105")], botRun(9300, "success", "2026-12-22T05:00:00Z"))
		}, 1, "a merge-bot success from App 5341240 (check run 9300, posted 2026-12-22T05:00:00Z) stands at the day's end on #105's head " + sha("a105") + ", which the bot is not merging"},
		{"stray-success-swept", "day-pass", func(r *writerRecord) {
			r.Checks[sha("a105")] = append(r.Checks[sha("a105")], botRun(9300, "success", "2026-12-22T05:00:00Z"), botRun(9301, "failure", "2026-12-23T00:00:10Z"))
		}, 1, "a merge-bot success from App 5341240 (check run 9300, posted 2026-12-22T05:00:00Z) stands at the day's end on #105's head " + sha("a105") + ", which the bot is not merging"},
		{"neutral-standing", "day-pass", func(r *writerRecord) {
			r.Checks[sha("a106")] = append(r.Checks[sha("a106")], botRun(9108, "neutral", "2026-12-22T05:00:00Z"))
		}, 1, "a merge-bot neutral from App 5341240 (check run 9108, posted 2026-12-22T05:00:00Z) stands at the day's end on #106's head " + sha("a106") + ", which the bot is not merging"},
		{"gave-up-failure-after-day-end-untimed", "day-pass", func(r *writerRecord) {
			untimed(r)
			for i := range r.Checks[sha("a105")] {
				if run := &r.Checks[sha("a105")][i]; run.ID == 9106 {
					run.StartedAt = at("2026-12-23T00:00:03Z")
				}
			}
		}, 3, "the journal does not show when the bot gave up #105 at " + sha("a105") + ", whose merge-bot success (check run 9105) stood at the day's end"},
		{"refused-row-unsettled", "day-pass", func(r *writerRecord) {
			r.Checks[sha("a105")] = slices.DeleteFunc(r.Checks[sha("a105")], withoutRun(9106))
			r.Journal[2].Action, r.Journal[2].FailurePostedAt = "success_posted", nil
		}, 3, "the journal has not settled the bot's merge of #105 at " + sha("a105")},
		// The bot refused #105 at 04:00 and its failure post went out only after midnight: its
		// success stood at the day's end on a head the bot had stopped merging.
		{"refused-before-day-end-failure-after", "day-pass", func(r *writerRecord) {
			r.Journal[2].FailurePostedAt = atp("2026-12-23T00:00:03.2Z")
			for i := range r.Checks[sha("a105")] {
				if run := &r.Checks[sha("a105")][i]; run.ID == 9106 {
					run.StartedAt = at("2026-12-23T00:00:03Z")
				}
			}
		}, 1, "a merge-bot success from App 5341240 (check run 9105, posted 2026-12-22T04:00:00Z) stands at the day's end on #105's head " + sha("a105") + ", which the bot is not merging: it gave up the merge at 2026-12-22T04:00:01.4Z"},
		// A row a release before the journal's times wrote.
		{"failure-posted-after-day-end-untimed", "day-pass", func(r *writerRecord) {
			failurePostedAtDayEnd(r)
			untimed(r)
		}, 3, "the journal does not show when the bot gave up #105 at " + sha("a105") + ", whose merge-bot success (check run 9105) stood at the day's end"},
		// The kind decides a refusal, not its words.
		{"merged-outside-kind-only", "day-pass", func(r *writerRecord) {
			outsideLanding(r)
			r.Journal[2].RefusedReason = "every layer merged, at another head"
		}, 1, "commit " + sha("c1b0") + " on main (#105) is in a failure_posted journal row the bot did not confirm as its merge"},
		{"refusal-words-without-kind", "day-pass", func(r *writerRecord) {
			outsideLanding(r)
			r.Journal[2].RefusedKind = mergebot.RefusedByGitHub
		}, 0, ""},
		// A refusal an older release recorded holds no kind, and its words decide nothing.
		{"refusal-without-kind", "day-pass", func(r *writerRecord) { r.Journal[2].RefusedKind = "" }, 3, "the journal row of #105 records a refusal with no kind: Pull Request is not mergeable"},
		{"refusal-kind-unknown", "day-pass", func(r *writerRecord) { r.Journal[2].RefusedKind = "lost_race" }, 3, `the journal row of #105 records refusal kind "lost_race", which this check does not know`},
		// The bot stopped with the stack #102+#103 written and unsettled; GitHub merged it on the next
		// day. The route lists the row on that day, since it was unsettled at the day's start, and the
		// day reads the commits as the row's, not as commits with no journal row.
		{"stack-pending-from-day-before", "day-pass", func(r *writerRecord) {
			j := &r.Journal[0]
			j.Action, j.ConfirmedAt = "success_posted", nil
			j.IntendedAt, j.PostedAt = at("2026-12-21T23:59:00Z"), atp("2026-12-21T23:59:01Z")
			j.Layers[0].Commit, j.Layers[1].Commit = "", ""
			r.Journal[1].MainBefore = sha("c103")
		}, 3, "commit " + sha("c102") + " on main is the merge of #102 at " + sha("a102") + ", whose journal row the bot has not confirmed"},
		// A stack whose merge GitHub failed after its lowest layer merged: that layer is the bot's merge.
		{"stack-partial-lower-layer", "day-pass", stackPartial, 0, ""},
		{"stack-partial-other-parent", "day-pass", func(r *writerRecord) {
			stackPartial(r)
			insertBelow(r, sha("c102"), sha("c1b3"), "2026-12-22T01:00:00Z", "2026-12-22T01:00:00Z", "pr_merge")
			r.Merges[sha("c1b3")] = []writerPull{mergedPull(113, sha("a113"), sha("c1b3"), "2026-12-22T01:00:00Z", &runActor{Login: "sjawhar", ID: 5074378})}
		}, 1, "#102's squash commit " + sha("c102") + " is on " + sha("c1b3") + ", not on " + sha("0a0a") + ", the commit its row read on main"},
		{"stack-run-gap", "day-pass", func(r *writerRecord) {
			stackFailed(r, 0, 103, "2026-12-22T02:00:11Z")
			r.Journal[0].Layers[0].Commit = ""
		}, 1, "the row of #102+#103 holds #103's squash commit " + sha("c103") + ", but #102, a layer below it, did not merge"},
		// The bot never posts failure on a merged head: a layer of its merged run that merged after
		// midnight was in flight then.
		{"stack-merged-at-day-end", "day-pass", func(r *writerRecord) {
			mergingAtDayEnd(r)
			stackFailed(r, 3, 109, "2026-12-23T00:00:30Z")
			r.Journal[3].Layers = append(r.Journal[3].Layers, mergebot.MergeLayer{Number: 109, Head: sha("a109")})
			r.Checks[sha("a109")] = []writerCheckRun{botRun(9111, "success", "2026-12-22T23:59:59Z"), botRun(9112, "failure", "2026-12-22T23:59:59Z")}
		}, 0, ""},
		// The route lists a row on the day its layer landed, though the bot wrote it the day before.
		{"stack-row-from-day-before", "day-pass", func(r *writerRecord) {
			stackPartial(r)
			j := &r.Journal[0]
			j.IntendedAt, j.PostedAt = at("2026-12-21T23:59:00Z"), atp("2026-12-21T23:59:01Z")
			j.Layers[0].LandedAt = at("2026-12-22T02:00:05Z")
		}, 0, ""},
		// A commit that is no pull request's merge lands when it was pushed: one pushed after
		// midnight belongs to the next day, one pushed between two of the day's merges to the day.
		{"push-after-day-end", "day-pass", func(r *writerRecord) {
			r.Main = slices.Insert(r.Main, 0, mainCommit{SHA: sha("d0d2"), Parents: []string{sha("c107")}, CommittedAt: at("2026-12-23T00:08:00Z")})
			r.Activity = slices.Insert(r.Activity, 0, mainUpdate{Before: sha("c107"), After: sha("d0d2"), Timestamp: at("2026-12-23T00:08:00Z"), Type: "push", Actor: pusher})
			r.Merges[sha("d0d2")], r.GitHubMain = []writerPull{}, sha("d0d2")
		}, 0, "main: 3 commits on 2026-12-22"},
		{"push-between-merges", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c104"), sha("d0d3"), "2026-12-22T02:30:00Z", "2026-12-22T02:30:00Z", "push")
			r.Merges[sha("d0d3")] = []writerPull{}
		}, 1, "commit " + sha("d0d3") + " on main (no pull request's merge, pushed by sjawhar at 2026-12-22T02:30:00Z) has no journal row"},
		// A squash commit merged into another branch before, then pushed onto main on the day,
		// lands with the push, not with its old merge.
		{"old-squash-pushed", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c102"), sha("e150"), "2026-12-20T12:00:00Z", "2026-12-22T01:00:00Z", "push")
			r.Merges[sha("e150")] = []writerPull{mergedPull(150, sha("a150"), sha("e150"), "2026-12-20T12:00:00Z", pusher)}
			r.Journal[0].MainBefore = sha("e150")
		}, 1, "commit " + sha("e150") + " on main (#150's merge commit, pushed by sjawhar at 2026-12-22T01:00:00Z) has no journal row"},
		{"activity-unread", "day-pass", func(r *writerRecord) { r.Activity = nil }, 3, "main's activity log was not read"},
		{"activity-gap", "day-pass", func(r *writerRecord) {
			r.Activity = slices.DeleteFunc(r.Activity, func(a mainUpdate) bool { return a.After == sha("c103") })
		}, 3, "no update of main in its activity log brought " + sha("c103")},
		// A force push put z001 and z002 on main in place of c104: the update that brought z002
		// brought z001 too.
		{"force-push", "day-pass", func(r *writerRecord) {
			i := slices.IndexFunc(r.Main, func(m mainCommit) bool { return m.SHA == sha("c104") })
			r.Main = slices.Replace(r.Main, i, i+1,
				mainCommit{SHA: sha("z002"), Parents: []string{sha("z001")}, CommittedAt: at("2026-12-22T05:00:01Z")},
				mainCommit{SHA: sha("z001"), Parents: []string{sha("c103")}, CommittedAt: at("2026-12-22T05:00:00Z")})
			commitOf(r, sha("c107")).Parents = []string{sha("z002")}
			j := slices.IndexFunc(r.Activity, func(a mainUpdate) bool { return a.After == sha("c107") })
			r.Activity[j].Before = sha("z002")
			r.Activity = slices.Insert(r.Activity, j+1, mainUpdate{ID: 505, Before: sha("c104"), After: sha("z002"), Timestamp: at("2026-12-22T05:00:02Z"), Type: "force_push", Actor: pusher})
			r.Merges[sha("z001")], r.Merges[sha("z002")] = []writerPull{}, []writerPull{}
			r.ForceBases = map[string]string{sha("c104") + "..." + sha("z002"): sha("c103")}
		}, 1, "commit " + sha("z001") + " on main (no pull request's merge, pushed by sjawhar at 2026-12-22T05:00:02Z) has no journal row"},
		// sjawhar pushed e0f1 on the day; just after midnight main took d0ad on it, was forced back to
		// e0f1, and took c107: the rewind brought nothing, and the push still dates e0f1.
		{"rewind-after-outside-push", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c107"), sha("e0f1"), "2026-12-22T06:00:00Z", "2026-12-22T06:00:00Z", "push")
			r.Merges[sha("e0f1")] = []writerPull{}
			j := slices.IndexFunc(r.Activity, func(a mainUpdate) bool { return a.After == sha("c107") })
			r.Activity = slices.Insert(r.Activity, j+1,
				mainUpdate{ID: 506, Before: sha("d0ad"), After: sha("e0f1"), Timestamp: at("2026-12-23T00:03:00Z"), Type: "force_push", Actor: pusher},
				mainUpdate{ID: 505, Before: sha("e0f1"), After: sha("d0ad"), Timestamp: at("2026-12-23T00:01:00Z"), Type: "pr_merge", Actor: botActor()})
			r.ForceBases = map[string]string{sha("d0ad") + "..." + sha("e0f1"): sha("e0f1")}
		}, 1, "commit " + sha("e0f1") + " on main (no pull request's merge, pushed by sjawhar at 2026-12-22T06:00:00Z) has no journal row"},
		// The log lost the push of e0f1, and a force push put c107 on it: the force push brought only
		// c107, and nothing dates e0f1.
		{"force-push-over-log-gap", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c107"), sha("e0f1"), "2026-12-22T06:00:00Z", "2026-12-22T06:00:00Z", "push")
			r.Merges[sha("e0f1")] = []writerPull{}
			r.Activity = slices.DeleteFunc(r.Activity, func(a mainUpdate) bool { return a.After == sha("e0f1") })
			j := slices.IndexFunc(r.Activity, func(a mainUpdate) bool { return a.After == sha("c107") })
			r.Activity[j].Before, r.Activity[j].Type = sha("dead"), "force_push"
			r.ForceBases = map[string]string{sha("dead") + "..." + sha("c107"): sha("e0f1")}
		}, 3, "no update of main in its activity log brought " + sha("e0f1")},
		// GitHub stamps merged_at up to a second after main moved: the update dates the commit.
		{"merged-at-trails-update", "day-pass", func(r *writerRecord) {
			r.Merges[sha("c103")][0].MergedAt = atp("2026-12-22T02:00:07Z")
			r.Journal[1].IntendedAt = at("2026-12-22T02:00:06.6Z")
		}, 0, ""},
		{"merged-at-past-midnight-before-the-day", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c102"), sha("c100"), "2026-12-21T23:59:58Z", "2026-12-21T23:59:59Z", "pr_merge")
			r.Merges[sha("c100")] = []writerPull{mergedPull(100, sha("a100"), sha("c100"), "2026-12-22T00:00:00Z", botActor())}
			r.Journal[0].MainBefore = sha("c100")
		}, 0, ""},
		{"merged-at-past-midnight-standing", "day-pass", func(r *writerRecord) {
			mergingAtDayEnd(r)
			landAt(r, sha("c108"), "2026-12-22T23:59:59Z")
			r.Merges[sha("c108")][0].MergedAt = atp("2026-12-23T00:00:00Z")
			r.Journal[3].ConfirmedAt = atp("2026-12-22T23:59:59.6Z")
		}, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[writerRecord](t, "writer", tc.base)
			if tc.edit != nil {
				tc.edit(&r)
			}
			code, text := runWriter(t, r)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
		})
	}
}

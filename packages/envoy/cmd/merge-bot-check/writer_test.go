package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

// legionWriter is the operator the day and interval fixtures were recorded under. A record made
// before the writer target was recorded takes it from these flags; a record that holds it is
// replayed against them.
var legionWriter = writerTarget{
	Branch:    "main",
	RulesetID: 12331919,
	AppID:     5341240,
	Check:     "merge-bot",
	Bot:       runActor{Login: "legion-implementer[bot]", ID: 343353655},
}

func writerTargetFlags(target writerTarget) []string {
	return []string{
		"--branch", target.Branch,
		"--ruleset-id", strconv.FormatInt(target.RulesetID, 10),
		"--merge-bot-app-id", strconv.FormatInt(target.AppID, 10),
		"--merge-bot-check", target.Check,
		"--bot-login", target.Bot.Login,
		"--bot-user-id", strconv.FormatInt(target.Bot.ID, 10),
	}
}

func botActor() *runActor {
	bot := legionWriter.Bot
	return &bot
}

var otherBot = &runActor{Login: "sjawhar-agent[bot]", ID: 329211056}

func mergedPull(number int, head, commit, mergedAt string, by *runActor) writerPull {
	pull := writerPull{Number: number, MergedAt: atp(mergedAt), MergeCommitSHA: commit, MergedBy: by}
	pull.Head.SHA = head
	return pull
}

func botRun(id int64, conclusion, startedAt string) writerCheckRun {
	run := writerCheckRun{ID: id, Name: legionWriter.Check, Status: "completed", Conclusion: conclusion, StartedAt: at(startedAt), CompletedAt: atp(startedAt)}
	run.App.ID = legionWriter.AppID
	return run
}

func commitOf(r *writerRecord, name string) *mainCommit {
	return &r.Main[slices.IndexFunc(r.Main, func(c mainCommit) bool { return c.SHA == name })]
}

var pusher = &runActor{Login: "sjawhar", ID: 5074378}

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

func unconfirmed(r *writerRecord) {
	r.Journal[1].Action, r.Journal[1].ConfirmedAt, r.Journal[1].Layers[0].Commit = "success_posted", nil, ""
}

func landAt(r *writerRecord, name, landed string) {
	r.Activity[slices.IndexFunc(r.Activity, func(a mainUpdate) bool { return a.After == name })].Timestamp = at(landed)
}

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

func failurePostedAtDayEnd(r *writerRecord) {
	j := &r.Journal[2]
	j.IntendedAt, j.PostedAt = at("2026-12-22T23:59:58.3Z"), atp("2026-12-22T23:59:59Z")
	j.RefusedAt, j.FailurePostedAt = atp("2026-12-23T00:00:02.1Z"), atp("2026-12-23T00:00:03.2Z")
	for i := range r.Checks[sha("a105")] {
		run := &r.Checks[sha("a105")][i]
		run.StartedAt = map[int64]time.Time{9105: at("2026-12-22T23:59:59Z"), 9106: at("2026-12-23T00:00:03Z")}[run.ID]
	}
}

func untimed(r *writerRecord) {
	r.Journal[2].RefusedAt, r.Journal[2].FailurePostedAt = nil, nil
}

// openPull is a pull request the record read as open, with the dates that place it before the
// interval's end, so that its recorded head is the head it held there.
func openPull(number int, head string) writerPull {
	pull := writerPull{Number: number, CreatedAt: atp("2026-12-21T22:00:00Z"), UpdatedAt: atp("2026-12-22T05:00:00Z")}
	pull.Head.SHA = head
	return pull
}

func outsideLanding(r *writerRecord) {
	insertBelow(r, sha("c107"), sha("c1b0"), "2026-12-22T04:00:05Z", "2026-12-22T04:00:05Z", "pr_merge")
	j := &r.Journal[2]
	j.Layers[0].Commit = sha("c1b0")
	j.RefusedKind, j.RefusedReason = mergebot.RefusedMergedOutside, "merged outside the landing: #105 merged at its tested head onto another parent"
	r.OpenPulls = slices.DeleteFunc(r.OpenPulls, func(p writerPull) bool { return p.Number == 105 })
	r.Checks[sha("a105")] = slices.DeleteFunc(r.Checks[sha("a105")], withoutRun(9106))
	r.Merges[sha("c1b0")] = []writerPull{mergedPull(105, sha("a105"), sha("c1b0"), "2026-12-22T04:00:05Z", botActor())}
}

func stackFailed(r *writerRecord, k int, top int, refused string) {
	j := &r.Journal[k]
	j.Action, j.ConfirmedAt = "failure_posted", nil
	j.RefusedKind, j.RefusedReason = mergebot.RefusedStackMergeFailed, fmt.Sprintf("GitHub failed the stack merge of #%d: merge conflict", top)
	j.RefusedAt, j.FailurePostedAt = atp(refused), new(at(refused).Add(time.Second))
}

func stackPartial(r *writerRecord) {
	stackFailed(r, 0, 103, "2026-12-22T02:00:11Z")
	r.Journal[0].Layers[1].Commit = ""
	r.Journal[1].MainBefore = sha("c102")
	removeCommit(r, sha("c103"))
	r.Checks[sha("a103")] = append(r.Checks[sha("a103")], botRun(9113, "failure", "2026-12-22T02:00:12Z"))
	r.OpenPulls = append(r.OpenPulls, openPull(103, sha("a103")))
}

// mergedWhileTheBotPostedFailure gives #104's merge two journal rows: the row of the bot's call,
// whose failure the bot posted while GitHub merged, and the row that then counted that merge.
func mergedWhileTheBotPostedFailure(r *writerRecord) {
	call := &r.Journal[1]
	call.Action, call.ConfirmedAt, call.FailurePostedAt = "failure_posted", nil, atp("2026-12-22T03:00:05Z")
	r.Journal = slices.Insert(r.Journal, 2, writerJournalRow{
		ID: 4, Staging: call.Staging, Action: "found_done", MainBefore: call.MainBefore,
		Layers:     []mergebot.MergeLayer{{Number: 104, Head: sha("a104"), Commit: sha("c104")}},
		IntendedAt: at("2026-12-22T03:01:00.2Z"), ConfirmedAt: atp("2026-12-22T03:01:00.6Z"),
	})
}

func runWriter(t *testing.T, r any, flags ...string) (int, string) {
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
	code := run(t.Context(), append([]string{"writer", "--from-file", path}, flags...), &stdout, &stderr)
	return code, stdout.String() + stderr.String()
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
		{"direct-push-below-merge", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c102"), sha("d0d1"), "2026-12-21T23:50:00Z", "2026-12-22T01:59:00Z", "push")
			r.Merges[sha("d0d1")] = []writerPull{}
			r.Journal[0].MainBefore = sha("d0d1")
		}, 1, "commit " + sha("d0d1") + " on main (no pull request's merge, pushed by sjawhar at 2026-12-22T01:59:00Z) has no journal row"},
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
		{"read-main-off-main", "day-pass", func(r *writerRecord) { r.Journal[1].MainBefore = sha("a104") }, 1, "the row of #104 read main at " + sha("a104") + ", a commit not on its first-parent history down to " + sha("0a0a")},
		{"read-main-rewritten", "day-pass", func(r *writerRecord) { r.Journal[1].IntendedAt = at("2026-12-22T02:00:05.5Z") }, 1, "the row of #104 read main at " + sha("c103") + ", which reached main only at 2026-12-22T02:00:06Z, after the row's write at 2026-12-22T02:00:05.5Z"},
		{"stale-success-rewritten", "day-pass", func(r *writerRecord) {
			j := &r.Journal[1]
			j.IntendedAt, j.PostedAt, j.ConfirmedAt = at("2026-12-22T02:00:05.5Z"), atp("2026-12-22T02:00:08.3Z"), atp("2026-12-22T02:00:09Z")
			commitOf(r, sha("c104")).CommittedAt = at("2026-12-22T02:00:07Z")
			r.Merges[sha("c104")][0].MergedAt = atp("2026-12-22T02:00:07Z")
			landAt(r, sha("c104"), "2026-12-22T02:00:07Z")
			r.Checks[sha("a104")][0].StartedAt = at("2026-12-22T02:00:05Z")
			r.Checks[sha("a104")] = append(r.Checks[sha("a104")], botRun(9204, "success", "2026-12-22T02:00:08Z"))
		}, 1, "the row of #104 read main at " + sha("c103") + ", which reached main only at 2026-12-22T02:00:06Z, after the row's write at 2026-12-22T02:00:05.5Z"},
		{"read-main-landed-after-write", "day-pass", func(r *writerRecord) { landAt(r, sha("c103"), "2026-12-22T03:00:01Z") }, 1, "the row of #104 read main at " + sha("c103") + ", which reached main only at 2026-12-22T03:00:01Z, after the row's write at 2026-12-22T03:00:00.4Z"},
		{"tip-not-on-github-main", "day-pass", func(r *writerRecord) { r.GitHubMain, r.TipCompare = sha("c1b0"), "diverged" }, 3, "origin/main's tip " + sha("c107") + " is not on GitHub's main " + sha("c1b0") + ": GitHub compares them as diverged"},
		{"tip-behind-github-main", "day-pass", func(r *writerRecord) { r.GitHubMain, r.TipCompare = sha("c1b0"), "ahead" }, 0, ""},
		{"tip-compare-unread", "day-pass", func(r *writerRecord) { r.GitHubMain = sha("c1b0") }, 3, "whether origin/main's tip " + sha("c107") + " is on GitHub's main " + sha("c1b0") + " was not read"},
		{"bypass-actor", "day-pass", func(r *writerRecord) {
			r.Ruleset.BypassActors = []bypassActor{{new(int64(123)), "Integration", "always"}}
		}, 1, `ruleset bypass actor Integration 123 in mode "always" is not RepositoryRole 5 in mode "always"`},
		{"bypass-admin-always", "day-pass", func(r *writerRecord) {
			r.Ruleset.BypassActors = []bypassActor{{new(int64(5)), "RepositoryRole", "always"}}
		}, 0, ""},
		{"bypass-admin-pull-request", "day-pass", func(r *writerRecord) {
			r.Ruleset.BypassActors = []bypassActor{{new(int64(5)), "RepositoryRole", "pull_request"}}
		}, 1, `ruleset bypass actor RepositoryRole 5 in mode "pull_request" is not RepositoryRole 5 in mode "always"`},
		{"bypass-empty", "day-pass", func(r *writerRecord) { r.Ruleset.BypassActors = []bypassActor{} }, 1, "ruleset has 0 bypass actors, not exactly one"},
		{"bypass-two-actors", "day-pass", func(r *writerRecord) {
			r.Ruleset.BypassActors = append(r.Ruleset.BypassActors, bypassActor{new(int64(5)), "RepositoryRole", "always"})
		}, 1, "ruleset has 2 bypass actors, not exactly one"},
		{"bypass-null", "day-pass", func(r *writerRecord) { r.Ruleset.BypassActors = nil }, 3, "ruleset bypass_actors is unreadable"},
		{"found-done-other-head", "day-pass", func(r *writerRecord) {
			r.Merges[sha("c104")][0].Head.SHA = sha("a1f4")
			r.Checks[sha("a1f4")] = []writerCheckRun{botRun(9204, "success", "2026-12-22T03:00:00Z")}
		}, 1, "found done: #104 merged at " + sha("a1f4") + ", not at " + sha("a104") + ", the head its group tested"},
		{"found-done-other-parent", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c104"), sha("c1b1"), "2026-12-22T02:30:00Z", "2026-12-22T02:30:00Z", "pr_merge")
			r.Merges[sha("c1b1")] = []writerPull{mergedPull(111, sha("a111"), sha("c1b1"), "2026-12-22T02:30:00Z", &runActor{Login: "sjawhar", ID: 5074378})}
		}, 1, "commit " + sha("c1b1") + " on main (#111, merged by sjawhar at 2026-12-22T02:30:00Z) has no journal row"},
		{"success-standing", "day-pass", func(r *writerRecord) {
			r.Checks[sha("a106")] = append(r.Checks[sha("a106")], botRun(9108, "success", "2026-12-22T05:00:00Z"))
		}, 1, "a merge-bot success from App 5341240 (check run 9108, posted 2026-12-22T05:00:00Z) stands at the day's end on #106's head " + sha("a106") + ", which the bot is not merging"},
		{"merged-outside-landing", "day-pass", outsideLanding, 1, "commit " + sha("c1b0") + " on main (#105) is in a failure_posted journal row the bot did not confirm as its merge"},
		{"layer-missing", "day-pass", func(r *writerRecord) { r.Journal[0].Layers = r.Journal[0].Layers[:1] }, 1, "commit " + sha("c103") + " on main (#103, merged by legion-implementer[bot] at 2026-12-22T02:00:06Z) has no journal row"},
		{"layer-other-head", "day-pass", func(r *writerRecord) {
			r.Merges[sha("c103")][0].Head.SHA = sha("a1f3")
			r.Checks[sha("a1f3")] = []writerCheckRun{botRun(9203, "success", "2026-12-22T02:00:01Z")}
		}, 1, "#103 merged at " + sha("a1f3") + ", not at " + sha("a103") + ", the head its group tested"},
		{"layer-wrong-parent", "day-pass", func(r *writerRecord) { slices.Reverse(r.Journal[0].Layers) }, 1, "#103's squash commit " + sha("c103") + " is on " + sha("c102") + ", which holds the bot's merge of #102 (" + sha("c102") + ") above " + sha("0a0a") + ", the commit its row read"},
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
		{"failure-posted-after-day-end", "day-pass", failurePostedAtDayEnd, 0, ""},
		{"merge-unconfirmed", "day-pass", unconfirmed, 3, "commit " + sha("c104") + " on main is the merge of #104 at " + sha("a104") + ", whose journal row the bot has not confirmed"},
		{"merge-unconfirmed-other-actor", "day-pass", func(r *writerRecord) {
			unconfirmed(r)
			r.Merges[sha("c104")][0].MergedBy = otherBot
		}, 1, "#104's merged_by is sjawhar-agent[bot] (329211056), not legion-implementer[bot] (343353655)"},
		{"merge-unconfirmed-other-parent", "day-pass", func(r *writerRecord) {
			unconfirmed(r)
			r.Journal[1].MainBefore = sha("c102")
		}, 1, "#104's squash commit " + sha("c104") + " is on " + sha("c103") + ", which holds the bot's merge of #103 (" + sha("c103") + ") above " + sha("c102") + ", the commit its row read"},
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
		{"merge-in-a-failure-row-and-its-count", "day-pass", mergedWhileTheBotPostedFailure, 0, "main: 3 commits on 2026-12-22"},
		{"merge-in-two-rows-at-other-heads", "day-pass", func(r *writerRecord) {
			mergedWhileTheBotPostedFailure(r)
			r.Journal[2].Layers[0].Head = sha("a1f4")
			r.Checks[sha("a1f4")] = []writerCheckRun{}
		}, 1, "commit " + sha("c104") + " on main is the squash commit of 2 journal rows, not one"},
		{"merge-in-two-rows-of-other-stagings", "day-pass", func(r *writerRecord) {
			mergedWhileTheBotPostedFailure(r)
			r.Journal[2].Staging = "019b4a00-0000-7000-8000-000000000009"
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
		{"refused-before-day-end-failure-after", "day-pass", func(r *writerRecord) {
			r.Journal[2].FailurePostedAt = atp("2026-12-23T00:00:03.2Z")
			for i := range r.Checks[sha("a105")] {
				if run := &r.Checks[sha("a105")][i]; run.ID == 9106 {
					run.StartedAt = at("2026-12-23T00:00:03Z")
				}
			}
		}, 1, "a merge-bot success from App 5341240 (check run 9105, posted 2026-12-22T04:00:00Z) stands at the day's end on #105's head " + sha("a105") + ", which the bot is not merging: it gave up the merge at 2026-12-22T04:00:01.4Z"},
		{"failure-posted-after-day-end-untimed", "day-pass", func(r *writerRecord) {
			failurePostedAtDayEnd(r)
			untimed(r)
		}, 3, "the journal does not show when the bot gave up #105 at " + sha("a105") + ", whose merge-bot success (check run 9105) stood at the day's end"},
		{"merged-outside-kind-only", "day-pass", func(r *writerRecord) {
			outsideLanding(r)
			r.Journal[2].RefusedReason = "every layer merged, at another head"
		}, 1, "commit " + sha("c1b0") + " on main (#105) is in a failure_posted journal row the bot did not confirm as its merge"},
		{"refusal-words-without-kind", "day-pass", func(r *writerRecord) {
			outsideLanding(r)
			r.Journal[2].RefusedKind = mergebot.RefusedByGitHub
		}, 0, ""},
		{"refusal-without-kind", "day-pass", func(r *writerRecord) { r.Journal[2].RefusedKind = "" }, 3, "the journal row of #105 records a refusal with no kind: Pull Request is not mergeable"},
		{"refusal-kind-unknown", "day-pass", func(r *writerRecord) { r.Journal[2].RefusedKind = "lost_race" }, 3, `the journal row of #105 records refusal kind "lost_race", which this check does not know`},
		{"stack-pending-from-day-before", "day-pass", func(r *writerRecord) {
			j := &r.Journal[0]
			j.Action, j.ConfirmedAt = "success_posted", nil
			j.IntendedAt, j.PostedAt = at("2026-12-21T23:59:00Z"), atp("2026-12-21T23:59:01Z")
			j.Layers[0].Commit, j.Layers[1].Commit = "", ""
			r.Journal[1].MainBefore = sha("c103")
		}, 3, "commit " + sha("c102") + " on main is the merge of #102 at " + sha("a102") + ", whose journal row the bot has not confirmed"},
		{"stack-partial-lower-layer", "day-pass", stackPartial, 0, ""},
		{"stack-partial-other-parent", "day-pass", func(r *writerRecord) {
			stackPartial(r)
			insertBelow(r, sha("c102"), sha("c1b3"), "2026-12-22T01:00:00Z", "2026-12-22T01:00:00Z", "pr_merge")
			r.Merges[sha("c1b3")] = []writerPull{mergedPull(113, sha("a113"), sha("c1b3"), "2026-12-22T01:00:00Z", &runActor{Login: "sjawhar", ID: 5074378})}
		}, 1, "commit " + sha("c1b3") + " on main (#113, merged by sjawhar at 2026-12-22T01:00:00Z) has no journal row"},
		{"stack-run-gap", "day-pass", func(r *writerRecord) {
			stackFailed(r, 0, 103, "2026-12-22T02:00:11Z")
			r.Journal[0].Layers[0].Commit = ""
		}, 1, "the row of #102+#103 holds #103's squash commit " + sha("c103") + ", but #102, a layer below it, did not merge"},
		{"stack-merged-at-day-end", "day-pass", func(r *writerRecord) {
			mergingAtDayEnd(r)
			stackFailed(r, 3, 109, "2026-12-23T00:00:30Z")
			r.Journal[3].Layers = append(r.Journal[3].Layers, mergebot.MergeLayer{Number: 109, Head: sha("a109")})
			r.Checks[sha("a109")] = []writerCheckRun{botRun(9111, "success", "2026-12-22T23:59:59Z"), botRun(9112, "failure", "2026-12-22T23:59:59Z")}
		}, 0, ""},
		{"stack-row-from-day-before", "day-pass", func(r *writerRecord) {
			stackPartial(r)
			j := &r.Journal[0]
			j.IntendedAt, j.PostedAt = at("2026-12-21T23:59:00Z"), atp("2026-12-21T23:59:01Z")
			j.Layers[0].LandedAt = at("2026-12-22T02:00:05Z")
		}, 0, ""},
		{"push-after-day-end", "day-pass", func(r *writerRecord) {
			r.Main = slices.Insert(r.Main, 0, mainCommit{SHA: sha("d0d2"), Parents: []string{sha("c107")}, CommittedAt: at("2026-12-23T00:08:00Z")})
			r.Activity = slices.Insert(r.Activity, 0, mainUpdate{Before: sha("c107"), After: sha("d0d2"), Timestamp: at("2026-12-23T00:08:00Z"), Type: "push", Actor: pusher})
			r.Merges[sha("d0d2")], r.GitHubMain = []writerPull{}, sha("d0d2")
		}, 0, "main: 3 commits on 2026-12-22"},
		{"push-between-merges", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c104"), sha("d0d3"), "2026-12-22T02:30:00Z", "2026-12-22T02:30:00Z", "push")
			r.Merges[sha("d0d3")] = []writerPull{}
		}, 1, "commit " + sha("d0d3") + " on main (no pull request's merge, pushed by sjawhar at 2026-12-22T02:30:00Z) has no journal row"},
		{"old-squash-pushed", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c102"), sha("e150"), "2026-12-20T12:00:00Z", "2026-12-22T01:00:00Z", "push")
			r.Merges[sha("e150")] = []writerPull{mergedPull(150, sha("a150"), sha("e150"), "2026-12-20T12:00:00Z", pusher)}
			r.Journal[0].MainBefore = sha("e150")
		}, 1, "commit " + sha("e150") + " on main (#150's merge commit, pushed by sjawhar at 2026-12-22T01:00:00Z) has no journal row"},
		{"activity-unread", "day-pass", func(r *writerRecord) { r.Activity = nil }, 3, "main's activity log was not read"},
		{"activity-gap", "day-pass", func(r *writerRecord) {
			r.Activity = slices.DeleteFunc(r.Activity, func(a mainUpdate) bool { return a.After == sha("c103") })
		}, 3, "no update of main in its activity log brought " + sha("c103")},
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
		{"rewind-after-outside-push", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c107"), sha("e0f1"), "2026-12-22T06:00:00Z", "2026-12-22T06:00:00Z", "push")
			r.Merges[sha("e0f1")] = []writerPull{}
			j := slices.IndexFunc(r.Activity, func(a mainUpdate) bool { return a.After == sha("c107") })
			r.Activity = slices.Insert(r.Activity, j+1,
				mainUpdate{ID: 506, Before: sha("d0ad"), After: sha("e0f1"), Timestamp: at("2026-12-23T00:03:00Z"), Type: "force_push", Actor: pusher},
				mainUpdate{ID: 505, Before: sha("e0f1"), After: sha("d0ad"), Timestamp: at("2026-12-23T00:01:00Z"), Type: "pr_merge", Actor: botActor()})
			r.ForceBases = map[string]string{sha("d0ad") + "..." + sha("e0f1"): sha("e0f1")}
		}, 1, "commit " + sha("e0f1") + " on main (no pull request's merge, pushed by sjawhar at 2026-12-22T06:00:00Z) has no journal row"},
		{"force-push-over-log-gap", "day-pass", func(r *writerRecord) {
			insertBelow(r, sha("c107"), sha("e0f1"), "2026-12-22T06:00:00Z", "2026-12-22T06:00:00Z", "push")
			r.Merges[sha("e0f1")] = []writerPull{}
			r.Activity = slices.DeleteFunc(r.Activity, func(a mainUpdate) bool { return a.After == sha("e0f1") })
			j := slices.IndexFunc(r.Activity, func(a mainUpdate) bool { return a.After == sha("c107") })
			r.Activity[j].Before, r.Activity[j].Type = sha("dead"), "force_push"
			r.ForceBases = map[string]string{sha("dead") + "..." + sha("c107"): sha("e0f1")}
		}, 3, "no update of main in its activity log brought " + sha("e0f1")},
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
			code, text := runWriter(t, r, writerTargetFlags(legionWriter)...)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
		})
	}
}

// TestWriterFollowsALandingPastAMovedMain checks the writer against a landing that goes on past a
// main that another merge moved: a row's first layer may sit on a later commit of main than the
// one its row read, main may move between a row's read and its write, and a row may read main
// above the bot's merge before it. Only the other merge, which no journal row records, fails the
// day, also where the bot made it. A first layer below the commit its row read still fails.
func TestWriterFollowsALandingPastAMovedMain(t *testing.T) {
	t.Parallel()
	other := func(r *writerRecord, name string, number int, landed string, by *runActor) {
		insertBelow(r, sha("c104"), sha(name), landed, landed, "pr_merge")
		r.Merges[sha(name)] = []writerPull{mergedPull(number, sha(fmt.Sprintf("a%d", number)), sha(name), landed, by)}
	}
	for _, tc := range []struct {
		name          string
		edit          func(r *writerRecord)
		fault, absent string
	}{
		{"squash-above-its-read", func(r *writerRecord) { other(r, "c1c0", 120, "2026-12-22T03:00:01Z", pusher) },
			"commit " + sha("c1c0") + " on main (#120, merged by sjawhar at 2026-12-22T03:00:01Z) has no journal row", "#104's squash commit"},
		{"other-merge-between-the-read-and-the-write", func(r *writerRecord) { other(r, "c1c3", 123, "2026-12-22T02:59:59Z", pusher) },
			"commit " + sha("c1c3") + " on main (#123, merged by sjawhar at 2026-12-22T02:59:59Z) has no journal row", "which main no longer held"},
		{"read-above-the-last-merge", func(r *writerRecord) {
			other(r, "c1c1", 121, "2026-12-22T02:30:00Z", pusher)
			r.Journal[1].MainBefore = sha("c1c1")
		}, "commit " + sha("c1c1") + " on main (#121, merged by sjawhar at 2026-12-22T02:30:00Z) has no journal row", "no stop between them"},
		{"squash-above-an-unrecorded-merge-of-the-bot", func(r *writerRecord) { other(r, "c1c2", 122, "2026-12-22T03:00:01Z", botActor()) },
			"commit " + sha("c1c2") + " on main (#122, merged by legion-implementer[bot] at 2026-12-22T03:00:01Z) has no journal row", "#104's squash commit"},
		{"squash-below-its-read", func(r *writerRecord) { r.Journal[1].MainBefore = sha("c104") },
			"found done: #104's squash commit " + sha("c104") + " is on " + sha("c103") + ", not on " + sha("c104") + ", the commit its row read", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[writerRecord](t, "writer", "day-pass")
			tc.edit(&r)
			code, text := runWriter(t, r)
			checkResult(t, fixtureCase{tc.name, 1, tc.fault}, code, text)
			if tc.absent != "" && strings.Contains(text, tc.absent) {
				t.Errorf("the writer blames the bot's landing past a moved main (%q): %s", tc.absent, text)
			}
		})
	}
}

package raw

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// A merge queue's settings are read from its ruleset's history: the settings of each version from
// its time on, oldest first, a version that holds no merge queue rule holding none. Where GitHub
// refused the history, as it refuses every credential the record's collection holds (the captured
// refusal), the settings are the branch's merge queue rule read at collection, named taken, known
// to hold from the ruleset's last change on, read from the captured branch rules and ruleset.
// Beside them stands the evidence of the build limit that ran: the most groups whose runs were in
// progress at once, from the merge_group runs of the queue's base alone, a group of several runs
// counted once and a group that ends as another starts not counted with it. Inputs that hold both
// a history and its refusal, or neither, and a version not read whole, are refused.
func TestTheQueueSettingsAreReadFromTheRulesetHistory(t *testing.T) {
	t.Parallel()
	moment := func(stamp string) time.Time { return at(t, stamp) }
	params := func(build, merge int) *QueueParams {
		return &QueueParams{MergeMethod: "SQUASH", MaxEntriesToBuild: build, MinEntriesToMerge: 1, MaxEntriesToMerge: merge, GroupingStrategy: "ALLGREEN",
			CheckResponseTimeoutMinutes: 180}
	}
	version := func(id int64, stamp string, queue *QueueParams) RulesetVersion {
		return RulesetVersion{ID: id, Updated: moment(stamp), State: &Ruleset{ID: 12331919, Name: "main", MergeQueue: queue}}
	}

	t.Run("a history read", func(t *testing.T) {
		t.Parallel()
		got, err := ReadQueueSettings(SettingsInputs{Versions: []RulesetVersion{
			version(3, "2026-11-20T09:00:00Z", nil),
			version(1, "2026-11-01T09:00:00Z", params(5, 4)),
			version(2, "2026-11-15T12:30:00Z", params(3, 2)),
		}})
		if err != nil {
			t.Fatal(err)
		}
		want := []QueueSettings{
			{From: moment("2026-11-01T09:00:00Z"), Params: params(5, 4), Source: SettingsHistory},
			{From: moment("2026-11-15T12:30:00Z"), Params: params(3, 2), Source: SettingsHistory},
			{From: moment("2026-11-20T09:00:00Z"), Source: SettingsHistory},
		}
		if !sameReading(got, want) {
			t.Errorf("the settings read as\n  %s\nwant\n  %s", describeReading(got), describeReading(want))
		}
	})

	t.Run("a refused history read", func(t *testing.T) {
		t.Parallel()
		refusal, err := ParseRefusal(capturedFile(t, "github/ruleset-history-refused.http"))
		if err != nil {
			t.Fatal(err)
		}
		branch, found, err := ParseBranchRules(capturedFile(t, "github/rules-branch-main.json"))
		if err != nil || !found {
			t.Fatalf("the captured rules of main read as %v, %v", found, err)
		}
		ruleset, err := ParseRuleset(capturedFile(t, "github/ruleset.json"))
		if err != nil {
			t.Fatal(err)
		}
		readAt := moment("2026-12-01T20:45:22Z")
		got, err := ReadQueueSettings(SettingsInputs{Refusal: &refusal, Branch: branch, ReadAt: readAt, Ruleset: &ruleset})
		if err != nil {
			t.Fatal(err)
		}
		want := []QueueSettings{{Params: params(5, 4), Source: SettingsTaken, ReadAt: readAt, UnchangedSince: moment("2026-11-30T20:51:01.699Z")}}
		if !sameReading(got, want) {
			t.Errorf("the settings read as\n  %s\nwant\n  %s", describeReading(got), describeReading(want))
		}
	})

	t.Run("inputs that cannot say the settings", func(t *testing.T) {
		t.Parallel()
		refusal := &Refusal{Status: 403, Message: "Resource not accessible by integration"}
		for _, tc := range []struct {
			name    string
			in      SettingsInputs
			refusal string
		}{
			{"both a history and its refusal", SettingsInputs{Versions: []RulesetVersion{version(1, "2026-11-01T09:00:00Z", params(5, 4))}, Refusal: refusal},
				"both versions"},
			{"neither", SettingsInputs{}, "no version"},
			{"a version not read whole", SettingsInputs{Versions: []RulesetVersion{{ID: 4, Updated: moment("2026-11-01T09:00:00Z")}}}, "not read whole"},
			{"two versions of one time", SettingsInputs{Versions: []RulesetVersion{version(1, "2026-11-01T09:00:00Z", params(5, 4)),
				version(2, "2026-11-01T09:00:00Z", params(3, 2))}}, "of one time"},
			{"taken settings read at no time", SettingsInputs{Refusal: refusal}, "no time"},
		} {
			if got, err := ReadQueueSettings(tc.in); err == nil || !strings.Contains(err.Error(), tc.refusal) {
				t.Errorf("%s: the settings read as %s, %v; want a refusal naming %q", tc.name, describeReading(got), err, tc.refusal)
			}
		}
	})

	t.Run("the most groups at once", func(t *testing.T) {
		t.Parallel()
		group := func(number int, base, start, end string) Run {
			return Run{Event: "merge_group", HeadBranch: "gh-readonly-queue/" + base + "/pr-" + strconv.Itoa(number) + "-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				Created: moment(start), Started: moment(start), Updated: moment(end),
				Group: &QueueGroup{Base: base, PullRequest: number, BaseSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}
		}
		_, captured, err := ParseRuns(capturedFile(t, "github/runs-merge-group.json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name string
			runs []Run
			want GroupsAtOnce
		}{
			{"two groups that overlap, a third that starts as the second ends, and a second run of the first group", []Run{
				group(1, "main", "2026-11-23T10:00:00Z", "2026-11-23T10:30:00Z"),
				group(2, "main", "2026-11-23T10:10:00Z", "2026-11-23T10:20:00Z"),
				group(3, "main", "2026-11-23T10:20:00Z", "2026-11-23T10:25:00Z"),
				group(1, "main", "2026-11-23T10:05:00Z", "2026-11-23T10:28:00Z"),
				group(4, "release", "2026-11-23T10:12:00Z", "2026-11-23T10:18:00Z"),
				{Event: "pull_request", HeadBranch: "fix/x", Created: moment("2026-11-23T10:12:00Z"), Started: moment("2026-11-23T10:12:00Z"),
					Updated: moment("2026-11-23T10:18:00Z")},
			}, GroupsAtOnce{Count: 2, At: moment("2026-11-23T10:10:00Z")}},
			{"the captured page, a failed group and a passed one that ran beside it", captured,
				GroupsAtOnce{Count: 2, At: moment("2026-11-23T15:10:40Z")}},
			{"no run", nil, GroupsAtOnce{}},
		} {
			if got := MostGroupsAtOnce(tc.runs, "main"); !sameReading(got, tc.want) {
				t.Errorf("%s: the most groups at once read as %s, want %s", tc.name, describeReading(got), describeReading(tc.want))
			}
		}
	})
}

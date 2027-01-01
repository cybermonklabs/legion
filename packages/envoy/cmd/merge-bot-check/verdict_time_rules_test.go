package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func verdictDayAt(clock string) time.Time {
	t, err := time.Parse(time.RFC3339, "2026-12-07T"+clock+":00Z")
	if err != nil {
		panic(err)
	}
	return t
}

func TestVerdictTimeTakesNoSourceEventOrSampleFromADerivedPeerReadRow(t *testing.T) {
	t.Parallel()
	manifest := readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest").Events
	plain := withoutVerdictLabelWriter(readFixture[verdictTimeRecord](t, "verdict-time", "pass"))
	plain.SourceManifest = slices.Clone(manifest)
	derived := withoutVerdictLabelWriter(readFixture[verdictTimeRecord](t, "verdict-time", "pass"))
	derived.SourceManifest = slices.Clone(manifest)
	at := time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC)
	derived.Decisions = append(derived.Decisions, journalRow{Number: 12, Head: "h12b", Kind: peerReadDecisionKind, Source: "dispatch",
		EventAt: at, DecidedAt: &at, Verdict: "free", Changed: true})
	want, got := checkVerdictTime(&plain, options{}), checkVerdictTime(&derived, options{})
	timing := func(summary []string) []string {
		return slices.DeleteFunc(slices.Clone(summary), func(line string) bool {
			return !strings.HasPrefix(line, "events on ") && !strings.HasPrefix(line, "decision time of ")
		})
	}
	if len(want.failures) != 0 || len(want.unknown) != 0 {
		t.Fatalf("the control day with its manifest: failures %q, unknown %q; want neither", want.failures, want.unknown)
	}
	if len(got.failures) != 0 || len(got.unknown) != 0 || len(timing(want.summary)) != 2 || !slices.Equal(timing(got.summary), timing(want.summary)) {
		t.Fatalf("with a derived row: failures %q, unknown %q, timing %q; want no failure and the timing %q", got.failures, got.unknown, timing(got.summary), timing(want.summary))
	}
}

func TestVerdictTimeReadsADerivedRowWhoseTimesDisagreeAsUnknown(t *testing.T) {
	t.Parallel()
	at := func(day, h, m, s int) *time.Time {
		v := time.Date(2026, 12, day, h, m, s, 0, time.UTC)
		return &v
	}
	for _, tc := range []struct {
		name             string
		eventAt, decided *time.Time
		unknown          bool
	}{
		{"decided after midnight", at(7, 23, 59, 59), at(8, 0, 0, 1), true},
		{"decided before midnight", at(8, 0, 0, 1), at(7, 23, 59, 59), true},
		{"no decided_at", at(7, 12, 0, 0), nil, true},
		{"the same instant before midnight", at(7, 23, 59, 59), at(7, 23, 59, 59), false},
		{"the same instant after midnight", at(8, 0, 0, 1), at(8, 0, 0, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := withoutVerdictLabelWriter(readFixture[verdictTimeRecord](t, "verdict-time", "pass"))
			r.SourceManifest = readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest").Events
			r.Decisions = append(r.Decisions, journalRow{Number: 12, Head: "h12b", Kind: peerReadDecisionKind, Source: "dispatch",
				EventAt: *tc.eventAt, DecidedAt: tc.decided, Verdict: "free", Changed: true})
			out := checkVerdictTime(&r, options{})
			named := slices.ContainsFunc(out.unknown, func(u string) bool { return strings.Contains(u, "derived peer_read_decision row of #12") })
			if named != tc.unknown || len(out.failures) != 0 {
				t.Fatalf("unknown %q, failures %q; want the derived row named UNKNOWN: %t, and no failure", out.unknown, out.failures, tc.unknown)
			}
		})
	}
}

func requiring(checks ...string) *rulesetState {
	rule := branchRule{Type: "required_status_checks"}
	for _, check := range checks {
		rule.Parameters.RequiredChecks = append(rule.Parameters.RequiredChecks, requiredCheck{Context: check})
	}
	return &rulesetState{Target: "branch", Enforcement: "active", Rules: []branchRule{rule},
		Conditions: rulesetConditions{RefName: &githubapp.RulesetRefNameCondition{Include: []string{"~DEFAULT_BRANCH"}}}}
}

func contexts(required requiredSet) []string {
	var names []string
	for _, check := range required {
		names = append(names, check.Context)
	}
	return names
}

// TestHoldsLeavesOutExactlyTheMergeOutputChecks holds the check to the journal's rule: Dispatch's
// journal records a required run unless mergewindow.IsMergeOutputRun names it, which under rules
// that pin no App is mergewindow.IsMergeOutputCheck, so a name added to that set leaves the
// check's facts of a verdict too. Each expectation is written here rather than read from that
// function, so a change to what it classifies fails this test instead of moving with it.
func TestHoldsLeavesOutExactlyTheMergeOutputChecks(t *testing.T) {
	cases := []struct {
		name string
		// held says the journal records a required run of this check as a fact of a verdict.
		held bool
	}{
		{"ci-ok", true},
		{"merge-windows", true},
		{checknames.DispatchVerificationCheck, true},
		{checknames.LegionVerificationCheck, true},
		{checknames.LegionVerdictCheck, true},
		// The window writes these three itself, so they are its output, not its input.
		{checknames.MergeOrderCheck, false},
		{checknames.MergeWindowCheck, false},
		{checknames.MergeBotCheck, false},
	}
	names := make([]string, 0, len(cases))
	for _, tc := range cases {
		names = append(names, tc.name)
	}
	required := requiredChecks(requiring(names...).Rules)
	var held, left int
	for _, tc := range cases {
		if got := required.holds(verdictCheckRun{Name: tc.name}, 903); got != tc.held {
			t.Errorf("holds(%q) = %v, want %v: the journal leaves out exactly the merge-output checks", tc.name, got, tc.held)
		}
		if tc.held {
			held++
		} else {
			left++
		}
	}
	if held == 0 || left == 0 {
		t.Fatalf("held %d and left out %d of %d required names; the cases must hold some and leave out some", held, left, len(cases))
	}
	for _, tc := range cases {
		if got := mergewindow.IsMergeOutputCheck(tc.name); got == tc.held {
			t.Errorf("mergewindow.IsMergeOutputCheck(%q) = %v: the journal's rule and this test's expectations have parted", tc.name, got)
		}
	}
}

// The journal takes merge-bot only from an App other than the bot's own that the rules take it
// from (mergewindow.IsMergeOutputRun), and holds asks the same of the operator's own bot App:
// under rules that take merge-bot from App 15368 and from the bot's App 903, a run of App 15368
// is a fact of a verdict, and a run of App 903 or of an App the rules do not name is not.
func TestHoldsTakesMergeBotOnlyFromAnotherPinnedApp(t *testing.T) {
	actions, bot := int64(15368), int64(903)
	required := requiredSet{{Context: checknames.MergeBotCheck, IntegrationID: &actions}, {Context: checknames.MergeBotCheck, IntegrationID: &bot}}
	for _, tc := range []struct {
		app  int64
		want bool
	}{{actions, true}, {bot, false}, {3, false}} {
		run := verdictCheckRun{Name: checknames.MergeBotCheck}
		run.App.ID = tc.app
		if got := required.holds(run, bot); got != tc.want {
			t.Errorf("holds(merge-bot of App %d) = %v, want %v", tc.app, got, tc.want)
		}
	}
}

// TestRequiredAtReadsTheVersionInForce holds requiredAt to the version of each ruleset in force at
// the time it reads, the last one written at or before it, and to no ruleset made after it.
func TestRequiredAtReadsTheVersionInForce(t *testing.T) {
	t.Parallel()
	day := verdictDayAt("00:00")
	r := verdictTimeRecord{Repo: "acme/widgets", Day: "2026-12-07",
		verdictTimeTarget: verdictTimeTarget{Branch: "main", MergeBotAppID: 903}, Rulesets: []dayRuleset{
			{ID: 1, SourceType: "Repository", CreatedAt: day.AddDate(0, -1, 0), Versions: []rulesetVersion{
				{VersionID: 1, UpdatedAt: day.AddDate(0, 0, -6), State: requiring("ci-ok")},
				{VersionID: 2, UpdatedAt: verdictDayAt("12:00"), State: requiring("ci-ok", "lint")},
			}},
			{ID: 2, SourceType: "Repository", CreatedAt: verdictDayAt("15:00"), Versions: []rulesetVersion{
				{VersionID: 3, UpdatedAt: verdictDayAt("15:00"), State: requiring("e2e")},
			}},
		}}
	for _, tc := range []struct {
		clock string
		want  []string
	}{
		{"00:00", []string{"ci-ok"}},
		{"11:59", []string{"ci-ok"}},
		{"12:00", []string{"ci-ok", "lint"}},
		{"14:59", []string{"ci-ok", "lint"}},
		{"15:00", []string{"ci-ok", "lint", "e2e"}},
	} {
		if got := contexts(r.requiredAt(verdictDayAt(tc.clock))); !slices.Equal(got, tc.want) {
			t.Errorf("required at %s = %v, want %v", tc.clock, got, tc.want)
		}
	}
	if faults := r.rulesetFaults(day); len(faults) != 0 {
		t.Errorf("faults %v, want none", faults)
	}
}

// TestNeededVersionsAreTheOneInForceAndTheDays holds the collection to the versions a day needs:
// the one in force when it began, and each one written during it.
func TestNeededVersionsAreTheOneInForceAndTheDays(t *testing.T) {
	t.Parallel()
	day := verdictDayAt("00:00")
	end := day.AddDate(0, 0, 1)
	for _, tc := range []struct {
		name    string
		history []time.Time
		want    []time.Time
	}{
		{"older versions, one during the day and one after", []time.Time{end, verdictDayAt("05:00"), day.AddDate(0, 0, -6), day.AddDate(0, 0, -17)},
			[]time.Time{day.AddDate(0, 0, -6), verdictDayAt("05:00")}},
		{"a version written as the day began", []time.Time{day, day.AddDate(0, 0, -6)}, []time.Time{day}},
		{"a ruleset made during the day", []time.Time{verdictDayAt("15:00")}, []time.Time{verdictDayAt("15:00")}},
		{"a ruleset made after the day", []time.Time{end}, nil},
	} {
		var history []rulesetVersion
		for i, written := range tc.history {
			history = append(history, rulesetVersion{VersionID: int64(i + 1), UpdatedAt: written})
		}
		var got []time.Time
		for _, v := range neededVersions(history, day, end) {
			got = append(got, v.UpdatedAt)
		}
		if !slices.EqualFunc(got, tc.want, time.Time.Equal) {
			t.Errorf("%s: needed %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestOnBranchAppliesTheConditions holds each condition the check applies to whether a ruleset's
// rules hold on the operator's branch of acme/widgets, and refuses the ones it cannot apply.
func TestOnBranchAppliesTheConditions(t *testing.T) {
	t.Parallel()
	refs := func(include, exclude []string) *githubapp.RulesetRefNameCondition {
		return &githubapp.RulesetRefNameCondition{Include: include, Exclude: exclude}
	}
	type onBranchCase struct {
		name  string
		state rulesetState
		on    bool
		err   string
	}
	for _, branch := range []struct{ name, pattern, other string }{
		{"main", "refs/heads/ma*", "release/stable"},
		{"release/stable", "refs/heads/release/st*", "main"},
	} {
		cases := []onBranchCase{
			{"the default branch", rulesetState{Enforcement: "active", Target: "branch", Conditions: rulesetConditions{RefName: refs([]string{"~DEFAULT_BRANCH"}, nil)}}, true, ""},
			{"the branch by name", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/" + branch.name}, nil)}}, true, ""},
			{"another operator's branch by name", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/" + branch.other}, nil)}}, false, ""},
			{"every branch", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil)}}, true, ""},
			{"a pattern", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{branch.pattern}, nil)}}, true, ""},
			{"another branch", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/release"}, nil)}}, false, ""},
			{"the branch excluded", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, []string{"refs/heads/" + branch.name})}}, false, ""},
			{"no ref name condition", rulesetState{Enforcement: "active"}, false, ""},
			{"ref filter without inclusions", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs(nil, []string{"refs/heads/release"})}}, false, ""},
			{"evaluate", rulesetState{Enforcement: "evaluate", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil)}}, false, ""},
			{"disabled", rulesetState{Enforcement: "disabled", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil)}}, false, ""},
			{"tags", rulesetState{Enforcement: "active", Target: "tag", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil)}}, false, ""},
			{"the repository by name", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil), RepositoryName: &repositoryNameCondition{Include: []string{"wid*"}}}}, true, ""},
			{"another repository", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil), RepositoryName: &repositoryNameCondition{Include: []string{"gadgets"}}}}, false, ""},
			{"repository properties", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil), RepositoryProperty: json.RawMessage(`{"include":[]}`)}}, false,
				"its conditions name repository ids or properties, which the check cannot apply"},
			{"a pattern the check cannot read", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/["}, nil)}}, false,
				`"refs/heads/["`},
			{"zero intervening path segments", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/**/*"}, nil)}}, true, ""},
			{"a terminal double star does not cross a slash", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/**"}, nil)}}, false, ""},
			{"an unread exclusion is not a non-match", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/release"}, []string{"refs/heads/["})}}, false,
				`"refs/heads/["`},
			{"an unread inclusion is not hidden by a match", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"~ALL", "~UNKNOWN"}, nil)}}, false,
				`"~UNKNOWN"`},
			{"repository syntax is unchanged", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil), RepositoryName: &repositoryNameCondition{Include: []string{"wid**"}}}}, false,
				`"wid**"`},
		}
		if branch.name == "main" {
			// Character sets, read against main's own name.
			cases = append(cases, []onBranchCase{
				{"a negated set includes main", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/[!z]ain"}, nil)}}, true, ""},
				{"a negated set excludes main", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/[!m]ain"}, nil)}}, false, ""},
				{"an inner bracket and caret are literal set members", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/[m[^]ain"}, nil)}}, true, ""},
				{"a leading bracket set includes main", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/[]m]ain"}, nil)}}, true, ""},
				{"a leading bracket set does not include main", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/[]x]ain"}, nil)}}, false, ""},
				{"a negated leading bracket set includes main", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/[!]]*"}, nil)}}, true, ""},
			}...)
		}
		for _, tc := range cases {
			t.Run(branch.name+"/"+tc.name, func(t *testing.T) {
				on, err := tc.state.onBranch("acme/widgets", branch.name)
				if on != tc.on || (err != nil) != (tc.err != "") || !strings.Contains(errorText(err), tc.err) {
					t.Errorf("on %s %t, error %q; want %t, error containing %q", branch.name, on, errorText(err), tc.on, tc.err)
				}
			})
		}
	}
}

// TestRulesetFaultsNameWhatTheDayCannotRead holds the check to UNKNOWN where the record cannot say
// what main's rules required: a ruleset that stood when the day began with no version then, a
// version with no state, and conditions the check cannot apply.
func TestRulesetFaultsNameWhatTheDayCannotRead(t *testing.T) {
	t.Parallel()
	day := verdictDayAt("00:00")
	cannot := requiring("ci-ok")
	cannot.Conditions.RepositoryID = json.RawMessage(`{"repository_ids":[1]}`)
	r := verdictTimeRecord{Repo: "acme/widgets", Day: "2026-12-07", verdictTimeTarget: verdictTimeTarget{Branch: "main", MergeBotAppID: 903}, Rulesets: []dayRuleset{
		{ID: 1, CreatedAt: day.AddDate(0, -1, 0), Versions: []rulesetVersion{{VersionID: 1, UpdatedAt: verdictDayAt("05:00"), State: requiring("ci-ok")}}},
		{ID: 2, CreatedAt: day.AddDate(0, -1, 0), Versions: []rulesetVersion{{VersionID: 2, UpdatedAt: day.AddDate(0, 0, -1)}}},
		{ID: 3, CreatedAt: verdictDayAt("15:00"), Versions: []rulesetVersion{{VersionID: 3, UpdatedAt: verdictDayAt("15:00"), State: cannot}}},
	}}
	want := []string{
		"ruleset 1 stood when 2026-12-07 began, and the record holds no version of it in force then",
		"ruleset 2 version 2 holds no state",
		"ruleset 3 version 3: its conditions name repository ids or properties, which the check cannot apply",
	}
	if got := r.rulesetFaults(day); !slices.Equal(got, want) {
		t.Errorf("faults %q, want %q", got, want)
	}
}

// TestHistoryPathByTheRulesetsSource holds the history read to the path of the ruleset's source.
func TestHistoryPathByTheRulesetsSource(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		rs        dayRuleset
		path, err string
	}{
		{dayRuleset{ID: 7, SourceType: "Repository", Source: "acme/widgets"}, "/repos/acme/widgets/rulesets/7/history", ""},
		{dayRuleset{ID: 8, SourceType: "Organization", Source: "acme"}, "/orgs/acme/rulesets/8/history", ""},
		{dayRuleset{ID: 9, SourceType: "Enterprise", Source: "big"}, "", `ruleset 9 is of Enterprise "big", whose history GitHub gives no repository`},
	} {
		path, err := tc.rs.historyPath("acme/widgets")
		if path != tc.path || errorText(err) != tc.err {
			t.Errorf("ruleset %d: %q, %q; want %q, %q", tc.rs.ID, path, errorText(err), tc.path, tc.err)
		}
	}
}

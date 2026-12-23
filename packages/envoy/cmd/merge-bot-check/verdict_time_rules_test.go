package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func verdictDayAt(clock string) time.Time {
	t, err := time.Parse(time.RFC3339, "2026-12-07T"+clock+":00Z")
	if err != nil {
		panic(err)
	}
	return t
}

// TestVerdictTimeKeepsTheLabelWhileOnlyAPeerIsUnread holds #12 held, then unread with a
// peer_read_until (another pull request's facts unread), then held, with one label write at the
// first held. The label is deliberately unchanged only for an unread verdict decided strictly
// before peer_read_until; an absent, null, equal or expired deadline, or another verdict, still
// needs the label's removal.
func TestVerdictTimeKeepsTheLabelWhileOnlyAPeerIsUnread(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, verdict, peerReadUntil string
		fail                         bool
	}{
		{"before the peer deadline", "unread", `,"peer_read_until":"2026-12-07T10:20:00Z"`, false},
		{"absent peer deadline", "unread", ``, true},
		{"null peer deadline", "unread", `,"peer_read_until":null`, true},
		{"at the peer deadline", "unread", `,"peer_read_until":"2026-12-07T10:10:02Z"`, true},
		{"past the peer deadline", "unread", `,"peer_read_until":"2026-12-07T10:05:00Z"`, true},
		{"a free verdict", "free", `,"peer_read_until":"2026-12-07T10:20:00Z"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var r verdictTimeRecord
			if err := json.Unmarshal([]byte(`{"decisions":[
				{"number":12,"head":"h","kind":"push","source":"github","event_at":"2026-12-07T10:00:02Z","decided_at":"2026-12-07T10:00:04Z","verdict":"held","changed":true},
				{"number":12,"head":"h","kind":"push","source":"github","event_at":"2026-12-07T10:10:00Z","decided_at":"2026-12-07T10:10:02Z","verdict":"`+tc.verdict+`","changed":true`+tc.peerReadUntil+`},
				{"number":12,"head":"h","kind":"push","source":"github","event_at":"2026-12-07T10:20:00Z","decided_at":"2026-12-07T10:20:03Z","verdict":"held","changed":true}]}`), &r); err != nil {
				t.Fatal(err)
			}
			var p dayPull
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{"number":12,"issue_events":[
				{"id":1,"event":"labeled","created_at":"2026-12-07T10:00:05Z","label":{"name":%q},"performed_via_github_app":{"id":%d}}]}`,
				heldLabel, labelWriterAppID)), &p); err != nil {
				t.Fatal(err)
			}
			var out result
			r.checkLabelWrites(day, day.AddDate(0, 0, 1), map[int]*dayPull{12: &p}, &out)
			want := "#12 changed to " + tc.verdict + " at 2026-12-07T10:10:02Z"
			failed := slices.ContainsFunc(out.failures, func(f string) bool { return strings.HasPrefix(f, want) })
			if failed != tc.fail || len(out.failures) > 1 {
				t.Fatalf("failures %q; want a failure starting %q: %t, and no other", out.failures, want, tc.fail)
			}
		})
	}
}

// TestVerdictTimeMatchesTheLabelOnADerivedPeerReadRow holds #12 held with its label written, then
// a derived row (source dispatch, kind peer_read_decision, event_at == decided_at) that the merge
// window writes when a peer-read decision changes and no source-event row covers that head. The
// row's verdict is held to the label like any changed decision, whatever its changed field says.
func TestVerdictTimeMatchesTheLabelOnADerivedPeerReadRow(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, verdict, peerReadUntil string
		fail                         bool
	}{
		{"a free verdict needs the label's removal", "free", ``, true},
		{"an unread verdict before its peer deadline keeps the label", "unread", `,"peer_read_until":"2026-12-07T10:20:00Z"`, false},
		{"an unread verdict past its peer deadline needs the label's removal", "unread", `,"peer_read_until":"2026-12-07T10:05:00Z"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var r verdictTimeRecord
			if err := json.Unmarshal([]byte(`{"decisions":[
				{"number":12,"head":"h","kind":"push","source":"github","event_at":"2026-12-07T10:00:02Z","decided_at":"2026-12-07T10:00:04Z","verdict":"held","changed":true},
				{"number":12,"head":"h","kind":"peer_read_decision","source":"dispatch","event_at":"2026-12-07T10:10:02Z","decided_at":"2026-12-07T10:10:02Z","verdict":"`+tc.verdict+`","changed":false`+tc.peerReadUntil+`}]}`), &r); err != nil {
				t.Fatal(err)
			}
			var p dayPull
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{"number":12,"issue_events":[
				{"id":1,"event":"labeled","created_at":"2026-12-07T10:00:05Z","label":{"name":%q},"performed_via_github_app":{"id":%d}}]}`,
				heldLabel, labelWriterAppID)), &p); err != nil {
				t.Fatal(err)
			}
			var out result
			r.checkLabelWrites(day, day.AddDate(0, 0, 1), map[int]*dayPull{12: &p}, &out)
			want := "#12 changed to " + tc.verdict + " at 2026-12-07T10:10:02Z"
			failed := slices.ContainsFunc(out.failures, func(f string) bool { return strings.HasPrefix(f, want) })
			if failed != tc.fail || len(out.failures) > 1 {
				t.Fatalf("failures %q; want a failure starting %q: %t, and no other", out.failures, want, tc.fail)
			}
		})
	}
}

// TestVerdictTimeTakesNoSourceEventOrSampleFromADerivedPeerReadRow adds a derived peer-read row to
// a passing day with its independent source-event manifest: the row joins no source event, is no
// manifest event and adds no decision-time sample, so the day's counts and percentiles stay as
// they were.
func TestVerdictTimeTakesNoSourceEventOrSampleFromADerivedPeerReadRow(t *testing.T) {
	t.Parallel()
	manifest := readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest").Events
	plain := readFixture[verdictTimeRecord](t, "verdict-time", "pass")
	plain.SourceManifest = slices.Clone(manifest)
	derived := readFixture[verdictTimeRecord](t, "verdict-time", "pass")
	derived.SourceManifest = slices.Clone(manifest)
	at := time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC)
	derived.Decisions = append(derived.Decisions, journalRow{Number: 12, Head: "h12b", Kind: "peer_read_decision", Source: "dispatch",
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

// TestVerdictTimeReadsADerivedRowWhoseTimesDisagreeAsUnknown: a derived peer-read row's event_at
// picks the day that judges its label, so one whose decided_at differs from it, as across the
// day's last midnight, or is missing, makes the day UNKNOWN; one at the same instant on either
// side of midnight is read as written.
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
			r := readFixture[verdictTimeRecord](t, "verdict-time", "pass")
			r.SourceManifest = readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest").Events
			r.Decisions = append(r.Decisions, journalRow{Number: 12, Head: "h12b", Kind: "peer_read_decision", Source: "dispatch",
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
		Conditions: rulesetConditions{RefName: &nameCondition{Include: []string{"~DEFAULT_BRANCH"}}}}
}

func contexts(required requiredSet) []string {
	var names []string
	for _, check := range required {
		names = append(names, check.Context)
	}
	return names
}

// TestHoldsLeavesOutExactlyTheMergeOutputChecks holds the check to the journal's rule: Dispatch's
// journal records a required run unless mergewindow.IsMergeOutputCheck names it, so a name added
// to that set leaves the check's facts of a verdict too.
func TestHoldsLeavesOutExactlyTheMergeOutputChecks(t *testing.T) {
	names := []string{"ci-ok", "merge-windows", checknames.DispatchVerificationCheck, checknames.LegionVerificationCheck,
		checknames.LegionVerdictCheck, checknames.MergeOrderCheck, checknames.MergeWindowCheck, checknames.MergeBotCheck}
	required := requiredChecks(requiring(names...).Rules)
	var held, left int
	for _, name := range names {
		got := required.holds(verdictCheckRun{Name: name})
		if want := !mergewindow.IsMergeOutputCheck(name); got != want {
			t.Errorf("holds(%q) = %v, want %v: the journal leaves out exactly the merge-output checks", name, got, want)
		}
		if got {
			held++
		} else {
			left++
		}
	}
	if held == 0 || left == 0 {
		t.Fatalf("held %d and left out %d of %d required names; the cases must hold some and leave out some", held, left, len(names))
	}
}

// TestRequiredAtReadsTheVersionInForce holds requiredAt to the version of each ruleset in force at
// the time it reads, the last one written at or before it, and to no ruleset made after it.
func TestRequiredAtReadsTheVersionInForce(t *testing.T) {
	t.Parallel()
	day := verdictDayAt("00:00")
	r := verdictTimeRecord{Repo: "acme/widgets", Day: "2026-12-07", Rulesets: []dayRuleset{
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

// TestOnMainAppliesTheConditions holds each condition the check applies to whether a ruleset's
// rules hold on main of acme/widgets, and refuses the ones it cannot apply.
func TestOnMainAppliesTheConditions(t *testing.T) {
	t.Parallel()
	refs := func(include, exclude []string) *nameCondition {
		return &nameCondition{Include: include, Exclude: exclude}
	}
	for _, tc := range []struct {
		name  string
		state rulesetState
		on    bool
		err   string
	}{
		{"the default branch", rulesetState{Enforcement: "active", Target: "branch", Conditions: rulesetConditions{RefName: refs([]string{"~DEFAULT_BRANCH"}, nil)}}, true, ""},
		{"main by name", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/main"}, nil)}}, true, ""},
		{"every branch", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil)}}, true, ""},
		{"a pattern", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/ma*"}, nil)}}, true, ""},
		{"another branch", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/release"}, nil)}}, false, ""},
		{"main excluded", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, []string{"refs/heads/main"})}}, false, ""},
		{"no ref name condition", rulesetState{Enforcement: "active"}, false, ""},
		{"evaluate", rulesetState{Enforcement: "evaluate", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil)}}, false, ""},
		{"disabled", rulesetState{Enforcement: "disabled", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil)}}, false, ""},
		{"tags", rulesetState{Enforcement: "active", Target: "tag", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil)}}, false, ""},
		{"the repository by name", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil), RepositoryName: refs([]string{"wid*"}, nil)}}, true, ""},
		{"another repository", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil), RepositoryName: refs([]string{"gadgets"}, nil)}}, false, ""},
		{"repository properties", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"~ALL"}, nil), RepositoryProperty: json.RawMessage(`{"include":[]}`)}}, false,
			"its conditions name repository ids or properties, which the check cannot apply"},
		{"a pattern the check cannot read", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/["}, nil)}}, false,
			`its pattern "refs/heads/[" is one the check cannot read`},
		{"a pattern across path segments", rulesetState{Enforcement: "active", Conditions: rulesetConditions{RefName: refs([]string{"refs/heads/**/*"}, nil)}}, false,
			`its pattern "refs/heads/**/*" is one the check cannot read`},
	} {
		on, err := tc.state.onMain("acme/widgets")
		if on != tc.on || errorText(err) != tc.err {
			t.Errorf("%s: on main %t, error %q; want %t, %q", tc.name, on, errorText(err), tc.on, tc.err)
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
	r := verdictTimeRecord{Repo: "acme/widgets", Day: "2026-12-07", Rulesets: []dayRuleset{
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

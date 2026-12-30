package policygate

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// TestPrintedReportIsTheSameWhateverIsRecorded: who reads the output must not learn that a session or a
// live grant is recorded. The first run of each deployment has none.
func TestPrintedReportIsTheSameWhateverIsRecorded(t *testing.T) {
	named := policy.Requester{Person: true, Operator: bob, Named: []string{"PRIV"}}
	for _, tc := range []struct {
		name, owner string
		tags        map[string]string
		holder      policy.Requester
		controls    bool
		moves       bool // Whether the conversion moves an approval, which is an expected difference.
	}{
		{name: "an App of one person", holder: policy.Requester{Person: true, Operator: decisionOwner}, controls: true},
		{name: "a shared App", owner: policy.OwnerShared, holder: policy.Requester{Person: true, Operator: decisionOwner}, moves: true},
		// Without a recorded session, nobody on the list names the project.
		{name: "a shared App of a private project, with a list", owner: policy.OwnerShared,
			tags: map[string]string{policy.TagProject: "PRIV", policy.TagRequesters: bob}, holder: named, controls: true, moves: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, _ := termFixture(t, tc.owner, "", "", tc.tags, policy.ProjectPrivate, false, nil, policytest.ProfilesFile(`{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",`+scopedGitHub+`}`))
			printed := func(held []HeldGrant, principals ...policy.Requester) (report, summary []byte, count Count) {
				t.Helper()
				in.Principals, in.HeldGrants = principals, held
				r, err := Run(t.Context(), in, tc.controls)
				moves := slices.ContainsFunc(r.ExpectedDifferences, func(d Difference) bool { return d.Gate != requestsRoute })
				if err != nil || r.ExitCode() != 0 || moves != tc.moves {
					t.Fatalf("exit %d, %v, an approval moves: %t, want %t: %+v, %q", r.ExitCode(), err, moves, tc.moves, r.Differences, r.Unknown)
				}
				count, r.Duration = r.Sources["principals"], 0
				if report, err = json.Marshal(r.Printed()); err != nil {
					t.Fatal(err)
				}
				if summary, err = r.Summary(); err != nil {
					t.Fatal(err)
				}
				return report, summary, count
			}
			report, summary, few := printed(nil)
			same := func(what string, gotReport, gotSummary []byte) {
				t.Helper()
				if !bytes.Equal(gotReport, report) || !bytes.Equal(gotSummary, summary) {
					t.Errorf("%s changes what is printed:\n%s\n%s\nwithout it:\n%s\n%s", what, gotReport, gotSummary, report, summary)
				}
			}
			for _, more := range []policy.Requester{
				named,
				{Person: true, Operator: "dee@example.com"},
				{Holder: "a-session", Operator: "cy@example.com"},
				{Person: true, Operator: "dee@example.com", Restricted: true},
				{Holder: "a-machine", Service: "recorded-service"},
				{Holder: "a-login"},
				{Person: true, Operator: bob, Named: []string{"PRIV"}, Withheld: []string{decisionRead}},
			} {
				gotReport, gotSummary, many := printed(nil, more)
				if many <= few {
					t.Fatalf("%+v added no principal to the comparison, so this shows nothing", more)
				}
				same("a recorded session of "+principalSort(more), gotReport, gotSummary)
			}
			grant := HeldGrant{Requester: tc.holder, Names: []requests.HeldName{recorded(in, decisionRead, policy.Automatic, "")}}
			_, _, alone := printed(nil, tc.holder)
			gotReport, gotSummary, with := printed([]HeldGrant{grant, grant}, tc.holder)
			if with != alone {
				t.Fatalf("a held grant changed the callers that are compared: %d and %d", with, alone)
			}
			same("a live grant", gotReport, gotSummary)
		})
	}
}

// said is what one output of a run says of it: whether there is a difference, whether an input is unknown, and
// the exit code.
type said struct {
	differs, unknown bool
	exit             int
}

// printedBytes is all that a run prints of r, but for how long it took. The full report, the summary and the
// receipt must each say want, so that no one of them shows a difference and leaves out an unknown input beside
// it, or the other way round. Where they name the unknown input, reason must be in its text.
func printedBytes(t *testing.T, r Report, want said, reason string) string {
	t.Helper()
	r.Duration = 0
	r = r.Printed()
	report, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := r.Summary()
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := r.Receipt()
	if err != nil {
		t.Fatal(err)
	}
	for _, output := range []struct {
		text []byte
		keys []string
	}{
		{report, []string{"differences", "unknown", "controls", "tokens"}},
		{summary, []string{"differences", "unknown", "exit_code"}},
		{receipt, []string{"attempted", "controls", "controls_caught", "differences", "exit_code", "failed_revocations", "minted", "revoked", "samples", "samples_read", "uncertain", "unknowns"}},
	} {
		var values map[string]json.RawMessage
		if err := json.Unmarshal(output.text, &values); err != nil {
			t.Fatal(err)
		}
		for _, key := range output.keys {
			if _, ok := values[key]; !ok {
				t.Errorf("no %q in %s, which would read as none below", key, output.text)
			}
		}
	}
	var full Report
	var line struct {
		Differences int      `json:"differences"`
		Unknown     []string `json:"unknown"`
		ExitCode    int      `json:"exit_code"`
	}
	var numbers map[string]int
	if err := errors.Join(json.Unmarshal(report, &full), json.Unmarshal(summary, &line), json.Unmarshal(receipt, &numbers)); err != nil {
		t.Fatal(err)
	}
	named := func(unknown []string) bool {
		return slices.ContainsFunc(unknown, func(u string) bool { return strings.Contains(u, reason) })
	}
	for output, got := range map[string]said{
		"full report": {slices.ContainsFunc(full.Differences, func(d Difference) bool { return d.Before == "automatic" }), named(full.Unknown), full.ExitCode()},
		"summary":     {line.Differences == 1, named(line.Unknown), line.ExitCode},
		"receipt":     {numbers["differences"] == 1, numbers["unknowns"] == 1, numbers["exit_code"]},
	} {
		if got != want {
			t.Errorf("the %s says %+v, want %+v:\n%s\n%s\n%s", output, got, want, report, summary, receipt)
		}
	}
	return string(report) + "\n" + string(summary) + "\n" + string(receipt)
}

// TestPrintedReportIsTheSameForEachRecordAndListOrder: for an App of a private project, a run prints and exits
// as it does on a database that records nothing, whoever is recorded and in whatever order. Each order of the
// requesters tag gives the same bytes too, since the loader sorts the tag. It does so with the
// conversion as it is, with an automatic permit that lost one caller, with a policy that Cedar cannot evaluate,
// and with both at once.
func TestPrintedReportIsTheSameForEachRecordAndListOrder(t *testing.T) {
	bothOrders := []string{decisionOwner + " " + bob, bob + " " + decisionOwner}
	session := func(person string, withheld ...string) policy.Requester {
		return policy.Requester{Person: true, Operator: person, Named: []string{"PRIV"}, Withheld: withheld}
	}
	pod := func(person string) policy.Requester {
		return policy.Requester{Holder: "a-pod-of-" + person, Operator: person, Service: decisionService, Named: []string{"PRIV"}}
	}
	records := []struct {
		name    string
		callers []policy.Requester
	}{
		{"ada", []policy.Requester{session(decisionOwner)}},
		{"bob", []policy.Requester{session(bob)}},
		{"both", []policy.Requester{session(decisionOwner), session(bob)}},
		{"both, the other first", []policy.Requester{session(bob), session(decisionOwner)}},
		{"several", []policy.Requester{pod(bob), session("cy@example.com"), session(bob, decisionRead), pod(decisionOwner), session(bob), session(decisionOwner)}},
	}
	const (
		group         = "group:" + decisionGroup
		ada, robert   = `Person::"` + decisionOwner + `"`, `Person::"` + bob + `"`
		nobody        = `Person::"nobody@example.invalid"`
		service, none = `Service::"` + decisionService + `"`, `Service::"no-service"`
	)
	for _, app := range []struct {
		name, owner, table string
		lists              []string // The requesters tag, in each order.
		judge              string
		loses, instead     string // What the automatic permit loses, and gets for it.
	}{
		{"the owner's App", decisionOwner, decisionOwner, bothOrders, "", "principal in " + ada, "principal in " + nobody},
		{"a shared App", policy.OwnerShared, decisionOwner, bothOrders, "600", ada, nobody},
		{"a shared App that goes to a group", policy.OwnerShared, group, bothOrders, "", robert, nobody},
		// Each of these answers only a caller that is the person and the service together.
		{"a service's App, for a person", decisionService, decisionOwner, []string{bob}, "", robert, nobody},
		{"a person's App, for a service", decisionOwner, decisionOwner, []string{decisionService}, "", service, none},
	} {
		lose := func(t *testing.T, rows *policyrev.Rows) { changePolicy(t, rows, usePermit+"1", app.loses, app.instead) }
		fail := func(_ *testing.T, rows *policyrev.Rows) {
			rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "changed/fails", Effect: "forbid",
				Text: `forbid (principal, action == Action::"use", resource == Profile::"` + decisionRead + `") when { principal.listsPrivate && !(context.target has path) && 9223372036854775807 + 1 > 0 };`})
		}
		const failed = "Cedar evaluation failed for policies changed/fails"
		for _, run := range []struct {
			name   string
			change func(*testing.T, *policyrev.Rows)
			says   said
		}{
			{"the conversion as it is", func(*testing.T, *policyrev.Rows) {}, said{false, false, 0}},
			{"a permit without one caller", lose, said{true, false, 1}},
			{"a policy that fails", fail, said{false, true, 3}},
			{"both", func(t *testing.T, rows *policyrev.Rows) { lose(t, rows); fail(t, rows) }, said{true, true, 1}},
		} {
			t.Run(app.name+", "+run.name, func(t *testing.T) {
				t.Parallel()
				gate := func(list string) func(...policy.Requester) (Report, string) {
					t.Helper()
					tags := map[string]string{policy.TagProject: "PRIV", policy.TagRequesters: list}
					if app.judge != "" {
						tags[policy.TagJudge] = app.judge
					}
					in, _ := termFixture(t, app.owner, "", "", tags, policy.ProjectPrivate, app.judge != "", nil, policytest.ProfilesFile(`{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",`+scopedGitHub+`}`))
					in.Owners[decisionApp] = app.table
					in.Groups = fixtureDirectory{groups: map[string][]string{decisionGroup: {decisionOwner}}}
					in.Convert = func(of cedarconvert.Inputs) (policyrev.PolicyChange, error) {
						change, err := cedarconvert.Convert(of)
						if err == nil {
							run.change(t, &change.Put)
						}
						return change, err
					}
					return func(callers ...policy.Requester) (Report, string) {
						t.Helper()
						in.Principals = callers
						r, err := Run(t.Context(), in, true)
						text := printedBytes(t, r, run.says, failed)
						if err != nil || r.ExitCode() != run.says.exit || slices.ContainsFunc(r.Controls, func(c ControlResult) bool { return !c.Caught }) {
							t.Fatalf("requesters %q: exit %d, %v; want %d and each control caught: %s", list, r.ExitCode(), err, run.says.exit, text)
						}
						return r, text
					}
				}
				var firstOrder string
				for i, list := range app.lists {
					ask := gate(list)
					empty, want := ask()
					if empty.Sources["recorded callers"] != 0 {
						t.Fatalf("%d recorded callers without a record", empty.Sources["recorded callers"])
					}
					if i == 0 {
						firstOrder = want
					} else if want != firstOrder {
						t.Errorf("requesters %q print:\n%s\nand %q print:\n%s", list, want, app.lists[0], firstOrder)
					}
					for _, record := range records {
						r, text := ask(record.callers...)
						if r.Sources["recorded callers"] < Count(len(record.callers)) {
							t.Fatalf("%s: %d recorded callers were compared, want %d", record.name, r.Sources["recorded callers"], len(record.callers))
						}
						// Without this the equal texts below could come from callers that change nothing.
						if record.name == "several" && run.says.differs && len(r.Differences) <= len(empty.Differences) {
							t.Fatalf("%s: the recorded callers show no difference of their own, so this compares nothing", record.name)
						}
						if text != want {
							t.Errorf("requesters %q, %s: a record changes what is printed:\n%s\nwithout it:\n%s", list, record.name, text, want)
						}
					}
				}
			})
		}
	}
}

// TestADifferenceThatOneRecordedCallerShowsIsReported: nobody but a recorded session is both the person and the
// service that a policy refuses. The run still exits 1, and says no more than it does where the gate's own
// callers show the same change.
func TestADifferenceThatOneRecordedCallerShowsIsReported(t *testing.T) {
	const service = "a-service-of-the-records"
	refused := func(who string, callers ...policy.Requester) (r Report, printed string) {
		t.Helper()
		in, _ := termFixture(t, policy.OwnerShared, "", "", map[string]string{policy.TagProject: "PRIV", policy.TagRequesters: bob}, policy.ProjectPrivate, false, nil,
			policytest.ProfilesFile(`{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",`+scopedGitHub+`}`))
		in.Principals = callers
		in.Convert = func(of cedarconvert.Inputs) (policyrev.PolicyChange, error) {
			change, err := cedarconvert.Convert(of)
			change.Put.Policies = append(change.Put.Policies, policyrev.PolicyRow{ID: "changed/refuses", Effect: "forbid",
				Text: `forbid (principal, action == Action::"use", resource == Profile::"` + decisionRead + `") when { ` + who + ` };`})
			return change, err
		}
		r, err := Run(t.Context(), in, false)
		if err != nil || len(r.Unknown) != 0 {
			t.Fatalf("%v, unknown %q", err, r.Unknown)
		}
		text, err := json.Marshal(r.Printed().Differences)
		if err != nil {
			t.Fatal(err)
		}
		return r, string(text)
	}
	const both = `principal in Person::"` + bob + `" && principal in Service::"` + service + `"`
	if r, _ := refused(both); r.ExitCode() != 0 {
		t.Fatalf("the gate's own callers show the difference, so this says nothing of a recorded one: %+v", r.Differences)
	}
	r, text := refused(both, policy.Requester{Holder: "a-pod", Operator: bob, Service: service, Named: []string{"PRIV"}})
	if r.ExitCode() != 1 || slices.ContainsFunc(r.Differences, func(d Difference) bool { return d.Case.Principal != "a-pod" }) {
		t.Fatalf("exit %d, differences %+v; want 1, and those of the recorded session alone", r.ExitCode(), r.Differences)
	}
	if everyBob, want := refused(`principal in Person::"` + bob + `"`); everyBob.ExitCode() != 1 || text != want {
		t.Errorf("the output tells a difference of one recorded session from one of the gate's own callers:\n%s\n%s", text, want)
	}
}

// TestARefusedQuestionIsReportedWithoutItsText: what Cedar says of a question that it does not take can quote
// the question, so none of it is printed. No session of the broker is a person without a login: this one only
// makes Cedar refuse in a whole run. The real difference beside it stays, for an App whose judge adds lifetimes.
func TestARefusedQuestionIsReportedWithoutItsText(t *testing.T) {
	in, rows := termFixture(t, policy.OwnerShared, "", "", map[string]string{policy.TagProject: "PRIV", policy.TagRequesters: bob, policy.TagJudge: "600"}, policy.ProjectPrivate, true, nil,
		policytest.ProfilesFile(`{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",`+scopedGitHub+`}`))
	in.Convert = func(of cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		change, err := cedarconvert.Convert(of)
		if err == nil {
			changePolicy(t, &change.Put, usePermit+"1", bob, "nobody@example.invalid")
		}
		return change, err
	}
	run := func(callers ...policy.Requester) Report {
		t.Helper()
		in.Principals = callers
		r, err := Run(t.Context(), in, false)
		if err != nil || r.ExitCode() != 1 || len(r.Differences) == 0 {
			t.Fatalf("exit %d, %v, differences %+v; want the lost permit reported", r.ExitCode(), err, r.Differences)
		}
		return r.Printed()
	}
	nameless := policy.Requester{Holder: "person:cy@example.com", Person: true, Named: []string{"PRIV"}}
	without, with := run(), run(nameless)
	if len(without.Unknown) != 0 || !reflect.DeepEqual(with.Differences, without.Differences) {
		t.Errorf("the refused question changes the differences: %+v, want %+v; unknown without it %q", with.Differences, without.Differences, without.Unknown)
	}
	if len(with.Unknown) == 0 || slices.ContainsFunc(with.Unknown, func(u string) bool { return !strings.HasSuffix(u, ": "+errCedarQuestion.Error()) }) {
		t.Errorf("unknown %q, want each to end %q", with.Unknown, errCedarQuestion)
	}

	compiled := decisionSnapshot(t, rows).Compiled()
	use := cedarpolicy.Request{Action: policy.ActionUse, Name: decisionRead, ResourceType: "Profile", Requester: policy.Requester{Person: true, Operator: bob}}
	for _, tc := range []struct {
		name, quotes string
		change       func(*cedarpolicy.Request)
		want         error
	}{
		{"a person with no login", "no operator login", func(r *cedarpolicy.Request) {
			r.Requester = nameless
			r.Requester.ProjectStates = map[string]policy.ProjectState{"PRIV": policy.ProjectPrivate}
		}, errCedarQuestion},
		{"a lifetime", "-7 seconds", func(r *cedarpolicy.Request) {
			r.Requester.ProjectStates, r.Lifetime = map[string]policy.ProjectState{"PRIV": policy.ProjectPrivate}, policy.Lifetime{Seconds: -7}
		}, errCedarQuestion},
		{"the validator's own words", "Workload", func(r *cedarpolicy.Request) { r.Action, r.Requester = "administer", policy.Requester{Holder: "a-pod"} }, errCedarQuestion},
		{"a project with no state", decisionRead, func(*cedarpolicy.Request) {}, policy.ErrNoProjectState},
		{"a name that is not served", "NO_SUCH_NAME", func(r *cedarpolicy.Request) { r.Name = "NO_SUCH_NAME" }, policy.ErrUnknownSecret},
	} {
		asked := use
		tc.change(&asked)
		answer := compiled.Authorize(asked)
		if answer.Err == nil || !strings.Contains(answer.Err.Error(), tc.quotes) {
			t.Errorf("%s: Cedar's error is %v, want one that quotes %q", tc.name, answer.Err, tc.quotes)
		}
		if got := cedarAnswerError(answer); got == nil || got.Error() != tc.want.Error() {
			t.Errorf("%s: reported as %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPrintedDifferencesNameTheSortOfACaller(t *testing.T) {
	difference := func(principal, sort, variant string) Difference {
		return Difference{Gate: "by-name", Case: Case{Principal: principal, sort: sort, Profile: decisionRead, Variant: variant}, Before: "automatic", After: "deny"}
	}
	r := Report{
		Sources: map[string]Count{"credentials": 3, "persons": 7, "named_services": 1, "decisions": 40},
		Differences: []Difference{
			difference(bob, principalSort(policy.Requester{Person: true, Operator: bob}), "session"),
			difference("cy@example.com", principalSort(policy.Requester{Operator: "cy@example.com"}), "session"),
			difference("svc", principalSort(policy.Requester{Service: "svc"}), "session"),
			difference(decisionAccount, accountOfSettings, "session"),
			difference("somebody", "", "session"),
		},
		ExpectedDifferences: []Difference{difference(bob, "a person", "session"), difference("svc", "a service", "session")},
		Controls:            []ControlResult{{Name: "a-control", Caught: true, Differences: []Difference{difference(bob, "a person", "session"), difference("svc", "a service", "session")}}},
	}
	before := r.ExitCode()
	printed := r.Printed()
	var principals []string
	for _, d := range printed.Differences {
		principals = append(principals, d.Case.Principal)
	}
	if want := []string{"", "a person", "a service", decisionAccount}; !reflect.DeepEqual(principals, want) {
		t.Errorf("printed the principals %q, want %q", principals, want)
	}
	bare := []Difference{{Gate: "by-name", Case: Case{Profile: decisionRead}}}
	if !reflect.DeepEqual(printed.ExpectedDifferences, bare) || !reflect.DeepEqual(printed.Controls[0].Differences, bare) {
		t.Errorf("an expected difference or one of a control shows more than its App and profile: %+v, %+v", printed.ExpectedDifferences, printed.Controls)
	}
	if want := map[string]Count{"credentials": 3, "decisions": 1}; !reflect.DeepEqual(printed.Sources, want) {
		t.Errorf("printed the totals %v, want %v", printed.Sources, want)
	}
	if printed.ExitCode() != before || len(r.Differences) != 5 || r.Differences[0].Case.Principal != bob || len(r.Controls[0].Differences) != 2 || r.Sources["persons"] != 7 {
		t.Errorf("the printed form changed the report itself or its exit code: %+v", r)
	}
}

package policygate

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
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

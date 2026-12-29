package policygate

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// refusedHumanProfile is refused today for an account its App does not list, and is held to more
// than an agent-tier App.
const refusedHumanProfile = `{"name":"EXAMPLE_REFUSED","source":"EXAMPLE_APP","tier":"human","github":{"accounts":["elsewhere"],"permissions":{"metadata":"read"}}}`

// dropPolicy and changePolicy fail the test when the conversion wrote no such policy, so that a case
// cannot pass for a fault it did not make.
func dropPolicy(t *testing.T, rows *policyrev.Rows, id string) {
	t.Helper()
	before := len(rows.Policies)
	rows.Policies = slices.DeleteFunc(rows.Policies, func(p policyrev.PolicyRow) bool { return p.ID == id })
	if len(rows.Policies) != before-1 {
		t.Fatalf("the conversion wrote %d policies named %s, want 1", before-len(rows.Policies), id)
	}
}

func changePolicy(t *testing.T, rows *policyrev.Rows, id, old, now string) {
	t.Helper()
	i := slices.IndexFunc(rows.Policies, func(p policyrev.PolicyRow) bool { return p.ID == id })
	if i < 0 || strings.Count(rows.Policies[i].Text, old) != 1 {
		t.Fatalf("the conversion wrote no %s that holds %q once", id, old)
	}
	rows.Policies[i].Text = strings.Replace(rows.Policies[i].Text, old, now, 1)
}

func TestGateComparesWhatEachFloorLeavesOpen(t *testing.T) {
	const app, laterApp, read, refused = "the App", "a later App", decisionRead, "EXAMPLE_REFUSED"
	later := laterProfile(decisionApp)
	const asked, withheld = "floor", "floor of a withheld use"
	judged := map[string]string{policy.TagJudge: "600"}
	for _, tc := range []struct {
		name, owner, tier string
		tags              map[string]string
		change            func(*testing.T, *policyrev.Rows)
		names, variants   []string // each name differs in each variant
		principal         string   // who finds each difference, where the case says
	}{
		{name: "agent tier", owner: decisionOwner, tier: policy.TierAgent},
		{name: "human tier", owner: decisionOwner, tier: policy.TierHuman},
		{name: "human tier with a judge", owner: decisionOwner, tier: policy.TierHuman, tags: judged},
		{name: "admin with a judge", owner: decisionOwner, tier: policy.TierHuman, tags: map[string]string{
			policy.TagJudge: "600", policy.TagAdmin: policy.AdminTrue, policy.TagRequesters: decisionOwner, policy.TagMaxGrant: "1h",
		}},
		{name: "shared", owner: policy.OwnerShared, tier: policy.TierAgent},
		{name: "a service's own", owner: decisionService, tier: policy.TierAgent},
		{
			name: "the judge let into an App it was never given", owner: decisionOwner, tier: policy.TierHuman,
			change: func(t *testing.T, rows *policyrev.Rows) {
				changePolicy(t, rows, "converted/EXAMPLE_APP/floor", `context.decision == "person"`, `context.decision == "judge" || context.decision == "person"`)
			},
			names: []string{app, later, read, refused}, variants: []string{asked, withheld},
		},
		{
			name: "the judge kept from an App it decides", owner: decisionOwner, tier: policy.TierHuman, tags: judged,
			change: func(t *testing.T, rows *policyrev.Rows) {
				changePolicy(t, rows, "converted/EXAMPLE_APP/floor", `context.decision == "judge" || `, "")
			},
			names: []string{app, later, read, refused}, variants: []string{asked, withheld},
		},
		{
			name: "a human-tier App's floor lost", owner: decisionOwner, tier: policy.TierHuman,
			change: func(t *testing.T, rows *policyrev.Rows) { dropPolicy(t, rows, "converted/EXAMPLE_APP/floor") },
			names:  []string{app, later, read, refused}, variants: []string{asked, withheld},
		},
		{
			name: "a floor that binds the App and none of its profiles", owner: decisionOwner, tier: policy.TierHuman,
			change: func(t *testing.T, rows *policyrev.Rows) {
				changePolicy(t, rows, "converted/EXAMPLE_APP/floor", `resource in Credential::`, `resource == Credential::`)
			},
			names: []string{later, read, refused}, variants: []string{asked, withheld},
		},
		{
			name: "a floor that spares a session's grant", owner: decisionOwner, tier: policy.TierHuman,
			change: func(t *testing.T, rows *policyrev.Rows) {
				changePolicy(t, rows, "converted/EXAMPLE_APP/floor", `context.decision == "person"`, `context.decision == "person" || context.session`)
			},
			names: []string{app, later, read, refused}, variants: []string{asked, withheld},
		},
		{
			name: "a floor that binds workloads alone", owner: decisionOwner, tier: policy.TierHuman,
			change: func(t *testing.T, rows *policyrev.Rows) {
				changePolicy(t, rows, "converted/EXAMPLE_APP/floor", `forbid (principal,`, `forbid (principal is Workload,`)
			},
			names: []string{app, later, read, refused}, variants: []string{asked, withheld}, principal: "policy-gate-floor@example.com",
		},
		{
			name: "a floor that binds persons alone", owner: decisionOwner, tier: policy.TierHuman,
			change: func(t *testing.T, rows *policyrev.Rows) {
				changePolicy(t, rows, "converted/EXAMPLE_APP/floor", `forbid (principal,`, `forbid (principal is Person,`)
			},
			names: []string{app, later, read, refused}, variants: []string{asked, withheld}, principal: "policy-gate-floor",
		},
		{
			name: "a floor that spares a workload acting for a person", owner: decisionOwner, tier: policy.TierHuman,
			change: func(t *testing.T, rows *policyrev.Rows) {
				changePolicy(t, rows, "converted/EXAMPLE_APP/floor", `context.decision == "person"`,
					`context.decision == "person" || principal is Workload && principal in Person::"policy-gate-floor@example.com"`)
			},
			names: []string{app, later, read, refused}, variants: []string{asked, withheld}, principal: "policy-gate-floor-for-a-person",
		},
		{
			name: "a withholding floor that binds workloads alone", owner: decisionOwner, tier: policy.TierAgent,
			change: func(t *testing.T, rows *policyrev.Rows) {
				changePolicy(t, rows, "converted/withheld-floor", `forbid (principal,`, `forbid (principal is Workload,`)
			},
			names: []string{app, later, laterApp, read}, variants: []string{withheld}, principal: "policy-gate-floor@example.com",
		},
		{
			name: "a refused profile's own floor lost", owner: decisionOwner, tier: policy.TierAgent,
			change: func(t *testing.T, rows *policyrev.Rows) {
				dropPolicy(t, rows, "converted/EXAMPLE_APP/floor/EXAMPLE_REFUSED")
			},
			names: []string{refused}, variants: []string{asked, withheld},
		},
		{
			name: "the withholding floor lost", owner: decisionOwner, tier: policy.TierAgent,
			change: func(t *testing.T, rows *policyrev.Rows) { dropPolicy(t, rows, "converted/withheld-floor") },
			names:  []string{app, later, laterApp, read}, variants: []string{withheld},
		},
		{
			name: "a withholding floor of today's Apps alone", owner: decisionOwner, tier: policy.TierAgent,
			change: func(t *testing.T, rows *policyrev.Rows) {
				changePolicy(t, rows, "converted/withheld-floor", `, resource) when`, `, resource in Credential::"EXAMPLE_APP") when`)
			},
			names: []string{laterApp}, variants: []string{withheld},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := decisionFixture(t, tc.owner, tc.tier, tc.tags, policytest.ProfilesFile(decisionProfile, refusedHumanProfile))
			rows := decisionRows(t, in)
			if tc.change != nil {
				tc.change(t, &rows)
			}
			report := Report{Sources: map[string]Count{}}
			if err := compareFloors(t.Context(), in, decisionSnapshot(t, rows), nil, &report); err != nil {
				t.Fatal(err)
			}
			if report.Sources["floors"] != 5 {
				t.Fatalf("asked of %d names, want the App, its two profiles, a later profile and a later App", report.Sources["floors"])
			}
			var got, want []string
			for _, d := range report.Differences {
				name := d.Case.Profile
				if name == "" {
					name = app
				}
				if d.Case.Credential != decisionApp {
					name = laterApp
				}
				got = append(got, name+": "+d.Case.Variant)
				if tc.principal != "" && d.Case.Principal != tc.principal {
					t.Errorf("%s: %s: found as %q, want %q alone to find it", name, d.Case.Variant, d.Case.Principal, tc.principal)
				}
			}
			for _, name := range tc.names {
				for _, variant := range tc.variants {
					want = append(want, name+": "+variant)
				}
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("what the floors leave open differs in %q; want %q: %+v", got, want, report.Differences)
			}
		})
	}
}

// An App that today's broker refuses keeps its floor in the converted rows: it holds a profile that somebody
// adds to the App later.
func TestGateComparesTheFloorOfAnAppNobodyIsServed(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierHuman, nil, policytest.ProfilesFile(decisionProfile))
	in.Unserved = map[string]string{decisionApp: "refused in this test"}
	in.Served = func(string) bool { return false }
	for _, lost := range []bool{false, true} {
		rows := decisionRows(t, in)
		var want []string
		if lost {
			dropPolicy(t, &rows, "converted/EXAMPLE_APP/floor")
			want = []string{"", laterProfile(decisionApp)}
		}
		report := Report{Sources: map[string]Count{}}
		if err := compareFloors(t.Context(), in, decisionSnapshot(t, rows), nil, &report); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, d := range report.Differences {
			if d.Case.Credential != decisionApp {
				t.Errorf("floor lost %t: a difference of another App: %+v", lost, d)
			}
			got = append(got, d.Case.Profile)
		}
		slices.Sort(got)
		if got = slices.Compact(got); !slices.Equal(got, want) || report.Sources["floors"] != 3 {
			t.Errorf("floor lost %t: differences of the profiles %q over %d names, want %q over the App, a later profile and a later App", lost, got, report.Sources["floors"], want)
		}
	}
}

// TestAFloorWithoutAnAnswerHidesNoDifference: Cedar cannot evaluate a policy that only a floor's question about the
// App itself reaches. The comparisons after the floors still run, so the owner's lost permit shows beside it.
func TestAFloorWithoutAnAnswerHidesNoDifference(t *testing.T) {
	in, _ := termFixture(t, decisionOwner, "", "", nil, policy.ProjectPrivate, false, nil, policytest.ProfilesFile(`{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",`+scopedGitHub+`}`))
	in.Convert = func(of cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		change, err := cedarconvert.Convert(of)
		if err == nil {
			dropPolicy(t, &change.Put, usePermit+"1")
			change.Put.Policies = append(change.Put.Policies, policyrev.PolicyRow{ID: "changed/fails", Effect: "forbid",
				Text: `forbid (principal, action == Action::"use", resource == Credential::"` + decisionApp + `") when { 9223372036854775807 + 1 > 0 };`})
		}
		return change, err
	}
	r, err := Run(t.Context(), in, false)
	lost := func(d Difference) bool { return d.Gate == "decisions" && strings.HasPrefix(d.Before, policy.Automatic) }
	if want := []string{"floor of EXAMPLE_APP: Cedar evaluation failed for policies changed/fails"}; err != nil || r.ExitCode() != 1 || !slices.ContainsFunc(r.Differences, lost) || !slices.Equal(r.Unknown, want) {
		t.Fatalf("exit %d, %v, differences %+v, unknown %q; want 1, the lost permit, and unknown %q", r.ExitCode(), err, r.Differences, r.Unknown, want)
	}
}

// TestRunMakesTheChecksNoDecisionShows: what these checks read changes no request and no decision of
// today, so only a whole run shows that each of them is made.
func TestRunMakesTheChecksNoDecisionShows(t *testing.T) {
	const absent = `{"name":"ABSENT_READ","source":"ABSENT_APP","github":{"accounts":["acme"],"permissions":{"metadata":"read"}}}`
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *policyrev.Rows)
		want   []string // the variants of every difference
	}{
		{"as converted", func(*testing.T, *policyrev.Rows) {}, nil},
		{"an App's row that names another store secret", func(_ *testing.T, rows *policyrev.Rows) { rows.Credentials[0].StoreID = "another-app" }, []string{"credential store_id"}},
		{"a row of an App nobody listed", func(_ *testing.T, rows *policyrev.Rows) {
			extra := rows.Credentials[0]
			extra.Name = "EXTRA_APP"
			rows.Credentials = append(rows.Credentials, extra)
		}, []string{"credential row"}},
		{"a row of a profile nobody wrote", func(_ *testing.T, rows *policyrev.Rows) {
			extra := rows.Profiles[0]
			extra.Name = "EXTRA_READ"
			rows.Profiles = append(rows.Profiles, extra)
		}, []string{"profile row"}},
		{"a profile's row that is a binding", func(_ *testing.T, rows *policyrev.Rows) { rows.Profiles[0].BindingAppID = "999" }, []string{"binding"}},
		{"a floor that lets the judge in", func(t *testing.T, rows *policyrev.Rows) {
			changePolicy(t, rows, "converted/EXAMPLE_APP/floor", `context.decision == "person"`, `context.decision == "judge" || context.decision == "person"`)
		}, []string{"floor", "floor", "floor", "floor of a withheld use", "floor of a withheld use", "floor of a withheld use"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := decisionFixture(t, decisionOwner, policy.TierHuman, nil, policytest.ProfilesFile(decisionProfile, absent))
			in.Principals = []policy.Requester{{Person: true, Operator: decisionOwner}}
			rows := decisionRows(t, in)
			tc.change(t, &rows)
			in.Convert = func(cedarconvert.Inputs) (policyrev.PolicyChange, error) {
				return policyrev.PolicyChange{Put: rows}, nil
			}
			report, err := Run(t.Context(), in, false)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, d := range report.Differences {
				got = append(got, d.Case.Variant)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("a whole run found the differences %q; want %q: %+v", got, tc.want, report.Differences)
			}
			if !slices.ContainsFunc(report.Unknown, func(u string) bool { return strings.Contains(u, "ABSENT_READ") }) {
				t.Errorf("a whole run says nothing of the profile whose source is not listed: %q", report.Unknown)
			}
		})
	}
}

// TestAFloorIsComparedForTheLifetimeThatGetsAnAnswer: Cedar cannot evaluate a policy for one of the two lifetimes
// that a floor is asked for. The other one is still compared, whichever comes first.
func TestAFloorIsComparedForTheLifetimeThatGetsAnAnswer(t *testing.T) {
	const second, session = `!context.session`, `context.session`
	for _, tc := range []struct{ name, unanswered, answered string }{
		{"no answer for a second", second, session},
		{"no answer for a session", session, second},
	} {
		for _, differs := range []bool{false, true} {
			in, _ := termFixture(t, decisionOwner, "", "", nil, policy.ProjectPrivate, false, nil, policytest.ProfilesFile(`{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",`+scopedGitHub+`}`))
			in.Convert = func(of cedarconvert.Inputs) (policyrev.PolicyChange, error) {
				change, err := cedarconvert.Convert(of)
				forbid := func(id, when string) {
					change.Put.Policies = append(change.Put.Policies, policyrev.PolicyRow{ID: id, Effect: "forbid",
						Text: `forbid (principal, action == Action::"use", resource == Credential::"` + decisionApp + `") when { ` + when + ` };`})
				}
				forbid("changed/fails", tc.unanswered+` && 9223372036854775807 + 1 > 0`)
				if differs {
					forbid("changed/automatic", tc.answered+` && context.decision == "automatic"`)
				}
				return change, err
			}
			exit, want := 3, []string(nil)
			if differs {
				exit, want = 1, []string{"EXAMPLE_APP floor: automatic, judge, person, then judge, person"}
			}
			r, err := Run(t.Context(), in, false)
			var got []string
			for _, d := range r.Differences {
				got = append(got, d.Case.Credential+" "+d.Case.Variant+": "+d.Before+", then "+d.After)
			}
			unknown := []string{"floor of EXAMPLE_APP: Cedar evaluation failed for policies changed/fails"}
			if err != nil || r.ExitCode() != exit || !slices.Equal(got, want) || !slices.Equal(r.Unknown, unknown) {
				t.Errorf("%s, a difference for the other %t: exit %d, %v, differences %q, unknown %q; want exit %d, differences %q and unknown %q",
					tc.name, differs, r.ExitCode(), err, got, r.Unknown, exit, want, unknown)
			}
		}
	}
}

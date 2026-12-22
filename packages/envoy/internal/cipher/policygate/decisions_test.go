package policygate

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const (
	decisionApp          = "EXAMPLE_APP"
	decisionRead         = "EXAMPLE_READ"
	decisionOwner        = "ada@example.com"
	decisionService      = "example-service"
	decisionGroup        = "eng@example.com"
	decisionProfile      = `{"name":"EXAMPLE_READ","source":"EXAMPLE_APP","github":{"accounts":["acme"],"permissions":{"metadata":"read","pull_requests":"read"}}}`
	decisionHumanProfile = `{"name":"EXAMPLE_REVIEW","source":"EXAMPLE_APP","tier":"human","github":{"accounts":["acme"],"permissions":{"metadata":"read","pull_requests":"read"}}}`
)

func decisionFixture(t *testing.T, owner, tier string, tags map[string]string, file string) Inputs {
	t.Helper()
	stored := policytest.TypeSecret(decisionApp, owner, tier, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS))
	stored.Tags[policy.TagGitHubOwners] = "acme"
	for tag, value := range tags {
		stored.Tags[tag] = value
	}
	return decisionFixtureFrom(t, stored, file)
}

func decisionFixtureFrom(t *testing.T, stored memory.Secret, file string) Inputs {
	t.Helper()
	groups := groupstest.New()
	groups.Set(decisionGroup, decisionOwner)
	loader := policytest.Loader(memory.New(stored), decisionService)
	loader.Groups = groups
	loader.Profiles = policytest.Profiles(t, file, decisionService)
	loader.Configuration.ProjectChecks = true
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	source, ok := raw.Secrets[decisionApp]
	if !ok {
		t.Fatalf("fixture source %s refused: %+v", decisionApp, raw.Refused)
	}
	return Inputs{Inputs: cedarconvert.Inputs{Set: loader.ApplyProfiles(raw), Profiles: loader.Profiles,
		Sources: map[string]policy.Secret{decisionApp: source}, Values: map[string]string{decisionApp: stored.Value}},
		Groups: groups, Served: func(name string) bool { return name == decisionApp }}
}

func decisionRows(t *testing.T, in Inputs) policyrev.Rows {
	t.Helper()
	change, err := cedarconvert.Convert(in.Inputs)
	if err != nil {
		t.Fatal(err)
	}
	return change.Put
}

func decisionSnapshot(t *testing.T, rows policyrev.Rows) *cedarpolicy.Snapshot {
	t.Helper()
	snapshot, err := cedarpolicy.NewSnapshot(1, rows)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestLifetimeEquivalencePerDecisionKind(t *testing.T) {
	for _, row := range []struct {
		name, owner, tier, max, judge string
		judgeSeconds, maxSeconds      int
		requester                     policy.Requester
		want                          []decisionResult
	}{
		{"automatic", policy.OwnerShared, policy.TierAgent, "1800s", "", 0, 1800, policy.Requester{Holder: "anonymous"}, []decisionResult{
			{MaxSeconds: 1800}, {MaxSeconds: 1800}, {Kind: "automatic", Seconds: 1800}, {MaxSeconds: 1800},
		}},
		{"judge", decisionOwner, policy.TierAgent, "1800s", "600", 600, 1800, policy.Requester{Holder: "anonymous"}, []decisionResult{
			{Kind: "judge", Approver: decisionOwner, Seconds: 600}, {Kind: "judge", Approver: decisionOwner, Seconds: 600},
			{Kind: "judge", Approver: decisionOwner, Seconds: 600}, {MaxSeconds: 600}, {MaxSeconds: 600}, {MaxSeconds: 600}, {MaxSeconds: 600},
		}},
		{"person", decisionOwner, policy.TierHuman, "1800s", "", 0, 1800, policy.Requester{Person: true, Operator: decisionOwner}, []decisionResult{
			{Kind: "person", Approver: decisionOwner, Seconds: 900}, {MaxSeconds: 1800}, {Kind: "person", Approver: decisionOwner, Seconds: 1800}, {MaxSeconds: 1800},
		}},
		{"judge above max-grant", decisionOwner, policy.TierAgent, "600s", "900", 900, 600, policy.Requester{Holder: "anonymous"}, []decisionResult{
			{MaxSeconds: 600}, {MaxSeconds: 600}, {MaxSeconds: 600}, {MaxSeconds: 600},
			{Kind: "judge", Approver: decisionOwner, Seconds: 600}, {MaxSeconds: 600}, {MaxSeconds: 600},
		}},
		{"withheld judge", policy.OwnerShared, policy.TierAgent, "", "60", 60, 0, policy.Requester{Holder: "anonymous", Withheld: []string{decisionRead}}, []decisionResult{
			{Kind: "judge", Approver: record.AnyoneApprover, Seconds: 60}, {Kind: "judge", Approver: record.AnyoneApprover, Seconds: 60},
			{Kind: "judge", Approver: record.AnyoneApprover, Seconds: 60}, {MaxSeconds: 60}, {MaxSeconds: 60},
		}},
		{"automatic session", policy.OwnerShared, policy.TierAgent, "", "", 0, 0, policy.Requester{Holder: "anonymous"}, []decisionResult{
			{Kind: "automatic", Seconds: 43200}, {Kind: "automatic", Session: true},
		}},
		{"automatic session default", policy.OwnerShared, policy.TierAgent, "", "", 0, 0, policy.Requester{Holder: "anonymous"}, []decisionResult{
			{Kind: "automatic", Session: true}, {Kind: "automatic", Session: true},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			tags := map[string]string{}
			if row.max != "" {
				tags[policy.TagMaxGrant] = row.max
			}
			if row.judge != "" {
				tags[policy.TagJudge] = row.judge
			}
			if row.name == "automatic session default" {
				tags[policy.TagDefaultGrant] = policy.DefaultGrantSession
			}
			in := decisionFixture(t, row.owner, row.tier, tags, policytest.ProfilesFile(decisionProfile))
			secret, ok := in.Set.Secrets[decisionRead]
			if !ok {
				t.Fatalf("fixture does not serve %s", decisionRead)
			}
			rows := decisionRows(t, in)
			snapshot := decisionSnapshot(t, rows)
			inputs := []decisionLifetime{{}, {session: true}}
			if row.judgeSeconds > 0 {
				inputs = append(inputs, decisionLifetime{seconds: row.judgeSeconds}, decisionLifetime{seconds: row.judgeSeconds + 1})
			}
			if row.maxSeconds > 0 {
				inputs = append(inputs, decisionLifetime{seconds: row.maxSeconds}, decisionLifetime{seconds: row.maxSeconds + 1})
			}
			if row.judgeSeconds > 0 {
				inputs = append(inputs, decisionLifetime{seconds: 3600})
			}
			for i, requested := range inputs {
				before, err := legacyDecision(in.Set, secret, row.requester, requested)
				if err != nil || before != row.want[i] {
					t.Fatalf("legacy at %+v = %+v, %v; want %+v", requested, before, err, row.want[i])
				}
				after, err := convertedDecision(snapshot, in.Groups, secret, row.requester, requested)
				if err != nil || after != row.want[i] {
					t.Fatalf("converted at %+v = %+v, %v; want %+v", requested, after, err, row.want[i])
				}
			}
			if row.name == "judge above max-grant" {
				for i := range rows.Policies {
					if rows.Policies[i].ID == "converted/EXAMPLE_APP/use/EXAMPLE_READ/2" {
						rows.Policies[i].Text = strings.ReplaceAll(rows.Policies[i].Text, `"900`, `"600`)
					}
				}
				var report Report
				if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), []policy.Requester{row.requester}, &report); err != nil {
					t.Fatal(err)
				}
				if len(report.Differences) == 0 {
					t.Fatal("folding the judge bound into max-grant registered no difference")
				}
			}
		})
	}
}

func TestConversionRulesHoldInGate(t *testing.T) {
	for _, row := range []struct {
		name, owner, tier string
		tags              map[string]string
		requester         policy.Requester
		profile, rule     string
	}{
		{"judge", decisionOwner, policy.TierAgent, map[string]string{policy.TagJudge: "60"}, policy.Requester{Holder: "anonymous"}, decisionProfile, "use/EXAMPLE_READ/2"},
		{"human person", decisionOwner, policy.TierHuman, nil, policy.Requester{Person: true, Operator: decisionOwner}, decisionProfile, "floor"},
		{"withheld group", "group:" + decisionGroup, policy.TierAgent, nil, policy.Requester{Person: true, Operator: decisionOwner, Withheld: []string{decisionRead}}, decisionProfile, "use/EXAMPLE_READ/3"},
		{"human service", decisionService, policy.TierAgent, nil, policy.Requester{Holder: "runner", Service: decisionService}, decisionHumanProfile, "use/EXAMPLE_REVIEW/1"},
		{"human profile", decisionOwner, policy.TierAgent, nil, policy.Requester{Person: true, Operator: decisionOwner}, decisionHumanProfile, "floor/EXAMPLE_REVIEW"},
		{"withholding without a record", policy.OwnerShared, policy.TierAgent, nil, policy.Requester{Holder: "anonymous"}, decisionProfile, "withheld-floor"},
	} {
		t.Run(row.name, func(t *testing.T) {
			in := decisionFixture(t, row.owner, row.tier, row.tags, policytest.ProfilesFile(row.profile))
			if len(in.Set.Secrets) != 1 {
				t.Fatalf("fixture must serve exactly one profile: %+v", in.Set.Refused)
			}
			rows := decisionRows(t, in)
			principals := []policy.Requester{row.requester, {Holder: "restricted", Restricted: true}}
			var report Report
			if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), principals, &report); err != nil || len(report.Differences) != 0 {
				t.Fatalf("baseline differences: %+v (%v)", report.Differences, err)
			}
			before := len(rows.Policies)
			id := "converted/" + decisionApp + "/" + row.rule
			if row.rule == "withheld-floor" {
				id = "converted/withheld-floor"
			}
			rows.Policies = slices.DeleteFunc(rows.Policies, func(p policyrev.PolicyRow) bool { return p.ID == id })
			if len(rows.Policies) != before-1 {
				t.Fatalf("control policy %s missing", row.rule)
			}
			if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), principals, &report); err != nil || len(report.Differences) == 0 {
				t.Fatalf("removed %s: differences %+v (%v)", row.rule, report.Differences, err)
			}
			if row.rule == "withheld-floor" && !strings.HasPrefix(report.Differences[0].Case.Variant, "withheld ") {
				t.Fatalf("difference did not come from a synthetic withholding: %+v", report.Differences[0])
			}
		})
	}
}

func TestAccountPrincipalNeedsNoProjectStates(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, map[string]string{policy.TagProject: "PRIVATE"}, policytest.ProfilesFile(decisionProfile))
	bindDecisionAppOperation(&in)
	in.Legacy.FieldSecrets = []string{decisionApp}
	in.Legacy.FieldRequesters = []string{decisionService}
	snap := decisionSnapshot(t, decisionRows(t, in))
	requester := policy.Requester{Holder: decisionAccount}
	for _, resource := range []string{decisionApp, decisionApp + ".app-operations." + decisionService} {
		answer, err := snap.Decide(policy.ActionAppOperation, resource, requester, policy.Lifetime{}, policy.Target{Repository: "acme/widgets"}, false, in.Groups)
		if err != nil || answer.Kind != policy.Automatic {
			t.Fatalf("%s: %+v (%v)", resource, answer, err)
		}
	}
	for _, action := range []policy.Action{policy.ActionAppField, "administer"} {
		owner := policy.Requester{Holder: decisionAccount, Operator: decisionOwner}
		owner.Person = action == "administer"
		answer, err := snap.Decide(action, decisionApp, owner, policy.Lifetime{}, policy.Target{}, false, in.Groups)
		if err != nil || answer.Kind != policy.Automatic {
			t.Fatalf("%s: %+v (%v)", action, answer, err)
		}
	}
	if _, err := snap.Decide(policy.ActionUse, decisionRead, requester, policy.Lifetime{Seconds: 1}, policy.Target{}, false, in.Groups); !errors.Is(err, policy.ErrNoProjectState) {
		t.Fatalf("by-name use should need the missing project state, got %v", err)
	}
}

func TestDecisionGateCatchesAppFieldAndByNameScopeChanges(t *testing.T) {
	profile := strings.Replace(decisionProfile, `"permissions"`, `"repositories":["acme/widgets"],"permissions"`, 1)
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(profile))
	in.Legacy.FieldSecrets = []string{decisionApp}
	owner := policy.Requester{Person: true, Operator: decisionOwner}
	outsider := policy.Requester{Holder: "outside"}
	rows := decisionRows(t, in)
	var report Report
	if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), []policy.Requester{owner, outsider}, &report); err != nil || len(report.Differences) != 0 {
		t.Fatalf("baseline: differences %+v (%v)", report.Differences, err)
	}
	for i := range rows.Profiles {
		if rows.Profiles[i].Name == decisionRead {
			rows.Profiles[i].GitHub = []byte(strings.Replace(string(rows.Profiles[i].GitHub), `,"repositories":["acme/widgets"]`, "", 1))
			rows.Profiles[i].Allow = []byte(`[]`)
			rows.Profiles[i].ProxyKind = "wrong-kind"
		}
	}
	rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "control/app-field", Effect: "permit", Text: `permit (principal == Workload::"outside", action == Action::"app-field", resource == Credential::"EXAMPLE_APP") when { context.decision == "automatic" };`})
	if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), []policy.Requester{owner, outsider}, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Differences) != 4 {
		t.Fatalf("want independent App-field, GitHub scope, proxy kind and allow differences, got %+v", report.Differences)
	}
	var variants []string
	for _, d := range report.Differences {
		variants = append(variants, d.Case.Variant)
	}
	if !slices.Equal(variants, []string{"github scope", "proxy kind", "proxy allow", ""}) ||
		report.Differences[3].Case.Operation != string(policy.ActionAppField) {
		t.Fatalf("wrong differences: %+v", report.Differences)
	}
}

func TestDecisionGateCatchesChangedDenialReason(t *testing.T) {
	in := decisionFixture(t, decisionService, policy.TierAgent, map[string]string{policy.TagProject: "PRIVATE"}, policytest.ProfilesFile(decisionProfile))
	rows := decisionRows(t, in)
	principals := []policy.Requester{{Holder: "outside", ProjectStates: map[string]policy.ProjectState{"PRIVATE": policy.ProjectPrivate}}}
	var report Report
	if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), principals, &report); err != nil || len(report.Differences) != 0 {
		t.Fatalf("baseline: differences %+v (%v)", report.Differences, err)
	}
	rows.Credentials[0].Attributes.Project = ""
	if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), principals, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Differences) == 0 {
		t.Fatal("the decisions gate did not detect a change in the reason for a denial")
	}
	for _, diff := range report.Differences {
		if diff.Before != "deny: project-not-named" || diff.After != "deny: no-policy-permits" {
			t.Fatalf("wanted only denial reason changes, got %+v", diff)
		}
	}
}

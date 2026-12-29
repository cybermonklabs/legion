package policygate

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const (
	decisionApp          = "EXAMPLE_APP"
	decisionRead         = "EXAMPLE_READ"
	decisionReview       = "EXAMPLE_REVIEW"
	decisionOwner        = "ada@example.com"
	decisionService      = "example-service"
	decisionGroup        = "eng@example.com"
	decisionProfile      = `{"name":"EXAMPLE_READ","source":"EXAMPLE_APP","github":{"accounts":["acme"],"permissions":{"metadata":"read","pull_requests":"read"}}}`
	decisionHumanProfile = `{"name":"EXAMPLE_REVIEW","source":"EXAMPLE_APP","tier":"human","github":{"accounts":["acme"],"permissions":{"metadata":"read","pull_requests":"read"}}}`
	decisionAccount      = "google:fixture@example.iam.gserviceaccount.com"
)

// decisionFixture stores decisionApp with tags, and others beside it, and serves them through file.
func decisionFixture(t *testing.T, owner, tier string, tags map[string]string, file string, others ...memory.Secret) Inputs {
	t.Helper()
	stored := policytest.TypeSecret(decisionApp, owner, tier, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS))
	stored.Tags[policy.TagGitHubOwners] = "acme"
	for tag, value := range tags {
		stored.Tags[tag] = value
	}
	return decisionFixtureFrom(t, stored, file, others...)
}

func decisionFixtureFrom(t *testing.T, stored memory.Secret, file string, others ...memory.Secret) Inputs {
	t.Helper()
	groups := groupstest.New()
	groups.Set(decisionGroup, decisionOwner)
	loader := policytest.Loader(memory.New(append([]memory.Secret{stored}, others...)...), decisionService)
	loader.Groups = groups
	loader.Profiles = policytest.Profiles(t, file, decisionService)
	loader.Configuration.ProjectChecks = true
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := raw.Secrets[decisionApp]; !ok || len(raw.Secrets) != 1+len(others) {
		t.Fatalf("fixture source %s or one beside it refused: %+v", decisionApp, raw.Refused)
	}
	in := Inputs{Inputs: cedarconvert.Inputs{Set: loader.ApplyProfiles(raw), Profiles: loader.Profiles,
		Sources: make(map[string]policy.Secret), AppIDs: make(map[string]string), Owners: make(map[string]string)},
		Groups: groups, Served: func(name string) bool { _, stored := raw.Secrets[name]; return stored }}
	for name, source := range raw.Secrets {
		owner := source.Owner
		if !policy.ValidPersonOwner(owner) && !policy.ValidGroupOwner(owner) {
			owner = decisionOwner
		}
		in.Sources[name], in.AppIDs[name], in.Owners[name] = source, "123456", owner
	}
	return in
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
	ownerSession := policy.Requester{Holder: "owner-session", Operator: decisionOwner}
	withheldOwner := ownerSession
	withheldOwner.Withheld = []string{decisionRead}
	for _, row := range []struct {
		name, owner, tier, max, judge string
		judgeSeconds, maxSeconds      int
		requester                     policy.Requester
		want                          []decisionResult
	}{
		{"automatic", decisionOwner, policy.TierAgent, "1800s", "", 0, 1800, ownerSession, []decisionResult{
			{MaxSeconds: 1800}, {MaxSeconds: 1800}, {Kind: "automatic", Seconds: 1800}, {MaxSeconds: 1800},
		}},
		{"judge", decisionOwner, policy.TierAgent, "1800s", "600", 600, 1800, policy.Requester{Holder: "anonymous"}, []decisionResult{
			{Kind: "judge", Approver: decisionOwner, Seconds: 600}, {Kind: "judge", Approver: decisionOwner, Seconds: 600},
			{Kind: "judge", Approver: decisionOwner, Seconds: 600}, {MaxSeconds: 600}, {MaxSeconds: 600}, {MaxSeconds: 600}, {MaxSeconds: 600},
		}},
		{"judge disabled", decisionOwner, policy.TierAgent, "1800s", "600", 600, 1800, policy.Requester{Holder: "anonymous"}, []decisionResult{
			{MaxSeconds: 1800}, {MaxSeconds: 1800},
			{Kind: "person", Approver: decisionOwner, Seconds: 600}, {Kind: "person", Approver: decisionOwner, Seconds: 601},
			{Kind: "person", Approver: decisionOwner, Seconds: 1800}, {MaxSeconds: 1800}, {MaxSeconds: 1800},
		}},
		{"person", decisionOwner, policy.TierHuman, "1800s", "", 0, 1800, policy.Requester{Person: true, Operator: decisionOwner}, []decisionResult{
			{Kind: "person", Approver: decisionOwner, Seconds: 900}, {MaxSeconds: 1800}, {Kind: "person", Approver: decisionOwner, Seconds: 1800}, {MaxSeconds: 1800},
		}},
		{"judge above max-grant", decisionOwner, policy.TierAgent, "600s", "900", 900, 600, policy.Requester{Holder: "anonymous"}, []decisionResult{
			{MaxSeconds: 600}, {MaxSeconds: 600}, {MaxSeconds: 600}, {MaxSeconds: 600},
			{Kind: "judge", Approver: decisionOwner, Seconds: 600}, {MaxSeconds: 600}, {MaxSeconds: 600},
		}},
		{"withheld judge", decisionOwner, policy.TierAgent, "", "60", 60, 0, withheldOwner, []decisionResult{
			{Kind: "judge", Approver: decisionOwner, Seconds: 60}, {Kind: "judge", Approver: decisionOwner, Seconds: 60},
			{Kind: "judge", Approver: decisionOwner, Seconds: 60}, {MaxSeconds: 60}, {MaxSeconds: 60},
		}},
		{"automatic session", decisionOwner, policy.TierAgent, "", "", 0, 0, ownerSession, []decisionResult{
			{Kind: "automatic", Seconds: 43200}, {Kind: "automatic", Session: true},
		}},
		{"automatic session default", decisionOwner, policy.TierAgent, "", "", 0, 0, ownerSession, []decisionResult{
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
			in.JudgeEnabled = row.judge != "" && row.name != "judge disabled"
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
				before, err := legacyDecision(in.Set, secret, row.requester, requested, in.JudgeEnabled)
				if err != nil || before != row.want[i] {
					t.Fatalf("legacy at %+v = %+v, %v; want %+v", requested, before, err, row.want[i])
				}
				after, err := convertedDecision(snapshot, in.Groups, secret, row.requester, requested, in.JudgeEnabled)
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

func TestSharedAppGatePreservesAutomaticUseAndRequiresApprovalRouting(t *testing.T) {
	profile := strings.Replace(decisionProfile, `"permissions"`, `"repositories":["acme/widgets"],"permissions"`, 1)
	in := decisionFixture(t, policy.OwnerShared, policy.TierAgent, nil, policytest.ProfilesFile(profile))
	in.Owners[decisionApp] = " ADA@EXAMPLE.COM "
	in.Legacy.FieldSecrets = []string{decisionApp}
	in.Principals = []policy.Requester{{Holder: "shared-app-outsider"}}
	for _, tc := range []struct {
		name   string
		mutate func(*policyrev.Rows)
		before string
		after  string
	}{
		{
			name: "automatic permit removed",
			mutate: func(rows *policyrev.Rows) {
				rows.Policies = slices.DeleteFunc(rows.Policies, func(p policyrev.PolicyRow) bool {
					return p.ID == "converted/EXAMPLE_APP/use/EXAMPLE_READ/1"
				})
			},
			before: "automatic for 1s",
			after:  "person by ada@example.com for 1s",
		},
		{
			name: "still routes to anyone",
			mutate: func(rows *policyrev.Rows) {
				rows.Credentials[0].Attributes.Owner = policy.OwnerShared
			},
			before: "person by anyone for 1s",
			after:  "person by anyone for 1s",
		},
		{
			name: "routes to the wrong person",
			mutate: func(rows *policyrev.Rows) {
				rows.Credentials[0].Attributes.Owner = "other@example.com"
			},
			before: "person by anyone for 1s",
			after:  "person by other@example.com for 1s",
		},
		{
			name: "changes the approval lifetime",
			mutate: func(rows *policyrev.Rows) {
				rows.Credentials[0].Attributes.Legacy[policy.TagDefaultGrant] = policy.DefaultGrantSession
			},
			before: "person by anyone for 43200s",
			after:  "person by ada@example.com for session",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			control := in
			control.Convert = func(inputs cedarconvert.Inputs) (policyrev.PolicyChange, error) {
				change, err := cedarconvert.Convert(inputs)
				if err == nil {
					tc.mutate(&change.Put)
				}
				return change, err
			}
			report, err := Run(t.Context(), control, false)
			if err != nil {
				t.Fatal(err)
			}
			if report.ExitCode() != 1 || !slices.ContainsFunc(report.Differences, func(d Difference) bool {
				return d.Case.Principal == "shared-app-outsider" && d.Case.Profile == decisionRead &&
					d.Before == tc.before && d.After == tc.after
			}) {
				t.Fatalf("mutation did not block the matching use decision: %+v", report.Differences)
			}
		})
	}

	report, err := Run(t.Context(), in, false)
	if err != nil || report.ExitCode() != 0 {
		t.Fatalf("unmodified shared App: %+v (%v)", report, err)
	}
	if got := report.Owners[decisionApp]; got.Owner != decisionOwner || got.Source != "table" {
		t.Fatalf("shared App owner = %+v, want %s from the table", got, decisionOwner)
	}
	if !slices.ContainsFunc(report.ExpectedDifferences, func(d Difference) bool {
		return d.Case.Principal == "shared-app-outsider" && d.Case.Profile == decisionRead &&
			d.Case.Variant == "withheld 1s" && d.Before == "person by anyone for 1s" &&
			d.After == "person by ada@example.com for 1s"
	}) {
		t.Fatalf("missing intended approval routing change: %+v", report.ExpectedDifferences)
	}
}

func TestDecisionGatePreservesServiceWithholding(t *testing.T) {
	in := decisionFixture(t, decisionService, policy.TierAgent, nil, policytest.ProfilesFile(decisionHumanProfile))
	service := policy.Requester{Holder: "service-runner", Service: decisionService}
	rows := decisionRows(t, in)
	rows.Policies = append(rows.Policies, policyrev.PolicyRow{
		ID: "control/service-approval", Effect: "permit",
		Text: `permit (principal in Service::"example-service", action == Action::"use", resource == Profile::"EXAMPLE_REVIEW") when { context.decision == "person" && context.withheld };`,
	})
	var report Report
	if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), []policy.Requester{service}, &report); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(report.Differences, func(d Difference) bool {
		return d.Case.Variant == "withheld 1s" && d.Before == "deny: no-policy-permits" && d.After == "person by ada@example.com for 1s"
	}) {
		t.Fatalf("a withheld service gained an approval path without a blocking difference: %+v", report.Differences)
	}

	report = Report{}
	if err := compareDecisions(t.Context(), in, decisionSnapshot(t, decisionRows(t, in)), []policy.Requester{service}, &report); err != nil || len(report.Differences) != 0 || len(report.ExpectedDifferences) != 0 {
		t.Fatalf("intact service policy: %+v (%v)", report, err)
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
		{"human profile", decisionOwner, policy.TierAgent, nil, policy.Requester{Person: true, Operator: decisionOwner}, decisionHumanProfile, "floor/EXAMPLE_REVIEW"},
		{"withholding without a record", decisionOwner, policy.TierAgent, nil, policy.Requester{Holder: "owner-session", Operator: decisionOwner}, decisionProfile, "withheld-floor"},
	} {
		t.Run(row.name, func(t *testing.T) {
			in := decisionFixture(t, row.owner, row.tier, row.tags, policytest.ProfilesFile(row.profile))
			in.JudgeEnabled = row.name == "judge"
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

func bindDecisionAppOperation(in *Inputs) {
	in.Legacy.AppOperations = map[string]config.AppOperationBinding{decisionService: {Source: decisionApp, AppID: "123456"}}
	in.APIAccounts = map[string][]string{decisionService: {decisionAccount}}
	in.Legacy.Repositories = map[string][]string{decisionAccount: {"acme/widgets"}}
}

func TestAccountPrincipalNeedsNoProjectStates(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, map[string]string{policy.TagProject: "PRIVATE"}, policytest.ProfilesFile(decisionProfile))
	bindDecisionAppOperation(&in)
	in.Legacy.FieldSecrets = []string{decisionApp}
	in.Legacy.FieldRequesters = []string{decisionService}
	snap := decisionSnapshot(t, decisionRows(t, in))
	requester := policy.Requester{Holder: decisionAccount}
	profile := decisionApp + ".app-operations." + decisionService
	if answer, err := snap.Decide(policy.ActionAppOperation, profile, requester, policy.Lifetime{}, policy.Target{Repository: "acme/widgets"}, false, in.Groups); err != nil || answer.Kind != policy.Automatic {
		t.Fatalf("%s: %+v (%v)", profile, answer, err)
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

// The comparison takes today's answer to the github_app field from the broker's own checks. So the
// converted rows of an App the field serves and of one it refuses must both agree with it, and a permit
// planted for a refused App must be named as a difference, once for its owner and once for its owner who
// withholds it. The rows must change no other answer either, with the App withheld or its profile, except
// the use of an App served by its own name.
func TestDecisionGateHoldsTheAppFieldToTheBrokersAnswer(t *testing.T) {
	plain := policytest.ProfilesFile(decisionProfile)
	const proxied = `{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",` + scopedGitHub
	other := policytest.TypeSecret("OTHER_APP", decisionOwner, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS))
	for _, tc := range []struct {
		name, file string
		tags       map[string]string
		others     []memory.Secret
		want       int
		losesUse   bool // the conversion gives an App served by its own name no permit for use
	}{
		{name: "untagged", file: plain},
		{name: "proxy tag alone", file: policytest.KindsFileOf(declaredKinds, proxied+`}`), tags: map[string]string{policy.TagProxy: "github"}},
		{name: "proxy-narrowed", file: policytest.KindsFileOf(declaredKinds, proxied+`,"proxy":"github","allow":[{"method":"GET","pathPrefix":"/repos/acme/widgets"}]}`),
			tags: map[string]string{policy.TagProxyNarrowed: policy.ProxyNarrowedTrue}, want: 2},
		{name: "project-channels", file: plain, tags: map[string]string{policy.TagProjectChannels: policy.ProjectChannelsSlack}, want: 2},
		{name: "served by its own name", file: policytest.ProfilesFile(`{"name":"EXAMPLE_LOGIN","source":"EXAMPLE_APP","loginAlias":true}`), want: 2, losesUse: true},
		{name: "superseded", file: policytest.ProfilesFile(decisionProfile, strings.Replace(decisionProfile, `"EXAMPLE_READ","source":"EXAMPLE_APP"`, `"EXAMPLE_APP","source":"OTHER_APP"`, 1)),
			tags: map[string]string{policy.TagSupersededBy: "OTHER_APP"}, others: []memory.Secret{other}, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := decisionFixture(t, decisionOwner, policy.TierAgent, tc.tags, tc.file, tc.others...)
			in.Legacy.FieldSecrets = []string{decisionApp}
			in.Legacy.FieldRequesters = []string{decisionService}
			principals := []policy.Requester{{Person: true, Operator: decisionOwner}, {Person: true, Operator: decisionOwner, Withheld: []string{decisionApp}}, {Holder: "listed-service", Service: decisionService}}
			differences := func(rows policyrev.Rows) (field, rest []Difference) {
				t.Helper()
				var report Report
				if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), principals, &report); err != nil {
					t.Fatal(err)
				}
				for _, d := range report.Differences {
					if d.Case.Operation == string(policy.ActionAppField) {
						field = append(field, d)
					} else {
						rest = append(rest, d)
					}
				}
				return field, rest
			}
			rows := decisionRows(t, in)
			field, rest := differences(rows)
			notUse := func(d Difference) bool { return d.Case.Operation != string(policy.ActionUse) }
			if len(field) != 0 || (len(rest) != 0) != tc.losesUse || slices.ContainsFunc(rest, notUse) {
				t.Fatalf("the converted rows change the field's answer %+v, or other answers %+v; want changes of use alone, and any at all %t", field, rest, tc.losesUse)
			}
			rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "control/app-field", Effect: "permit",
				Text: `permit (principal in Person::"` + decisionOwner + `", action == Action::"app-field", resource == Credential::"` + decisionApp + `") when { context.decision == "automatic" };`})
			found, _ := differences(rows)
			if len(found) != tc.want || slices.ContainsFunc(found, func(d Difference) bool { return d.Before != automaticWord(false) || d.After != automaticWord(true) }) {
				t.Fatalf("a planted field permit gave %+v, want %d difference(s)", found, tc.want)
			}
		})
	}
}

// forbidField is a policy that refuses the github_app field of decisionApp for a token that reaches repository.
func forbidField(repository string) policyrev.PolicyRow {
	return policyrev.PolicyRow{ID: "control/forbid-field", Effect: "forbid",
		Text: `forbid (principal, action == Action::"app-field", resource == Credential::"` + decisionApp + `") when { ` +
			`context.target has repository && context.target.repository == GitHubRepository::"` + repository + `" };`}
}

// The permit of the github_app field is the App's own, and it is answered for the token of one profile. So
// a policy that reads a repository can change the answer for one profile and leave the App's own as it was.
func TestDecisionGateAsksTheAppFieldForTheTokenOfEachProfile(t *testing.T) {
	const github = `,"source":"EXAMPLE_APP","github":{"value":"token","accounts":["acme"],"permissions":{"metadata":"read"},"repositories":`
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(
		`{"name":"EXAMPLE_READ"`+github+`["acme/gadgets","acme/widgets"]}}`, `{"name":"EXAMPLE_ONE"`+github+`["acme/gadgets"]}}`))
	in.Legacy.FieldSecrets = []string{decisionApp}
	owner, other := policy.Requester{Person: true, Operator: decisionOwner}, policy.Requester{Person: true, Operator: bob}
	if untouched := decided(t, in, decisionRows(t, in), owner, other); len(untouched.Differences) != 0 {
		t.Fatalf("the conversion as it is differs: %+v", untouched.Differences)
	}
	for _, tc := range []struct {
		name          string
		policy        policyrev.PolicyRow
		profile       string
		before, after bool
	}{
		{"a repository of one profile refused", forbidField("acme/widgets"), decisionRead, true, false},
		{"one repository given to somebody else", policyrev.PolicyRow{ID: "control/app-field", Effect: "permit",
			Text: `permit (principal in Person::"` + bob + `", action == Action::"app-field", resource == Credential::"EXAMPLE_APP") when { ` +
				`context.decision == "automatic" && context.target has repository && context.target.repository == GitHubRepository::"acme/gadgets" };`}, "EXAMPLE_ONE", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := decisionRows(t, in)
			rows.Policies = append(rows.Policies, tc.policy)
			got := decided(t, in, rows, owner, other).Differences
			if len(got) != 1 || got[0].Case.Profile != tc.profile || got[0].Case.Operation != string(policy.ActionAppField) ||
				got[0].Before != automaticWord(tc.before) || got[0].After != automaticWord(tc.after) {
				t.Fatalf("got %+v, want the field of %s alone, %s before and %s after", got, tc.profile, automaticWord(tc.before), automaticWord(tc.after))
			}
		})
	}
}

// TestDecisionGateAsksWithTheAppItselfWithheld: the load refuses an entry named as the dotted App
// github.first, so that name withholds github.first and nothing else. With a converted row for the entry
// it would withhold github.second instead, and an owner who withholds github.first would still be served
// its profiles at once.
func TestDecisionGateAsksWithTheAppItselfWithheld(t *testing.T) {
	const first, second = "github.first", "github.second"
	app := func(name string) memory.Secret {
		stored := policytest.TypeSecret(name, decisionOwner, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS))
		stored.Tags[policy.TagGitHubOwners] = "acme"
		return stored
	}
	file := policytest.Declaring(policytest.ProfilesFile(decisionProfile, `{"name":"`+first+`","source":"`+second+`",`+scopedGitHub+`}`), "first", "second")
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, file, app(first), app(second))
	differences := func(rows policyrev.Rows) []Difference {
		t.Helper()
		var report Report
		if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), []policy.Requester{{Person: true, Operator: decisionOwner}}, &report); err != nil {
			t.Fatal(err)
		}
		return report.Differences
	}
	rows := decisionRows(t, in)
	if found := differences(rows); len(found) != 0 {
		t.Fatalf("the converted rows differ: %+v", found)
	}
	github, err := json.Marshal(in.Profiles.Lookup(first).GitHub)
	if err != nil {
		t.Fatal(err)
	}
	rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{Name: first, Credential: second, GitHub: github, Allow: json.RawMessage("null")})
	other := func(d Difference) bool {
		return d.Case.Credential != first || !strings.HasPrefix(d.Case.Variant, "source withheld ") ||
			!strings.HasPrefix(d.Before, "person by ") || !strings.HasPrefix(d.After, "automatic for ")
	}
	if found := differences(rows); len(found) == 0 || slices.ContainsFunc(found, other) {
		t.Fatalf("a row for the refused entry gave %+v; want %s's profiles automatic for an owner who withholds it, and nothing else", found, first)
	}
}

// The applied set still serves an App whose value the run could not use. The run reports that App as
// unknown with its reason, so a difference in who may use its github_app field would be a false one.
func TestDecisionGateComparesNoAppFieldOfAnUncheckedApp(t *testing.T) {
	for _, tc := range []struct {
		name     string
		unserved map[string]string
	}{
		{"value malformed", map[string]string{decisionApp: policy.ReasonValueMalformed}},
		{"value not bound", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(decisionProfile))
			in.Legacy.FieldSecrets = []string{decisionApp}
			in.Unserved, in.Served = tc.unserved, func(string) bool { return false }
			var report Report
			if err := compareDecisions(t.Context(), in, decisionSnapshot(t, decisionRows(t, in)), []policy.Requester{{Person: true, Operator: decisionOwner}}, &report); err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(report.Differences, func(d Difference) bool { return d.Case.Operation == string(policy.ActionAppField) }) {
				t.Fatalf("an App the run could not check has a field difference: %+v", report.Differences)
			}
		})
	}
}

func TestDecisionGateCatchesChangedDenialReason(t *testing.T) {
	in := decisionFixture(t, decisionOwner, policy.TierAgent, map[string]string{policy.TagProject: "PRIVATE"}, policytest.ProfilesFile(decisionProfile))
	rows := decisionRows(t, in)
	principals := []policy.Requester{{Holder: "outside", ProjectStates: map[string]policy.ProjectState{
		"PRIVATE": policy.ProjectPrivate,
		"MISSING": policy.ProjectMissing,
	}}}
	var report Report
	if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), principals, &report); err != nil || len(report.Differences) != 0 {
		t.Fatalf("baseline: differences %+v (%v)", report.Differences, err)
	}
	rows.Credentials[0].Attributes.Project = "MISSING"
	if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), principals, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Differences) == 0 {
		t.Fatal("the decisions gate did not detect a change in the reason for a denial")
	}
	for _, diff := range report.Differences {
		if diff.Before != "deny: project-not-named" || diff.After != "deny: project-missing" {
			t.Fatalf("wanted only denial reason changes, got %+v", diff)
		}
	}
}

// Both sides must read the same membership facts: the legacy evaluator reads the set's own
// reader (policy.Set.Groups), and the converted side the reader the gate holds.
func TestGateDecidesGroupMembershipFromTheSameReader(t *testing.T) {
	in := decisionFixture(t, "group:"+decisionGroup, policy.TierAgent, nil, policytest.ProfilesFile(decisionProfile))
	secret, ok := in.Set.Secrets[decisionRead]
	if !ok {
		t.Fatalf("fixture does not serve %s", decisionRead)
	}
	directory, ok := in.Groups.(*groupstest.Directory)
	if !ok {
		t.Fatalf("fixture group reader is %T", in.Groups)
	}
	snapshot := decisionSnapshot(t, decisionRows(t, in))
	member := policy.Requester{Holder: "member-session", Operator: decisionOwner}
	nonmember := policy.Requester{Holder: "nonmember-session", Operator: "bob@example.com"}
	approval := decisionResult{Kind: "person", Approver: "group:" + decisionGroup, Seconds: 43200}
	for _, tc := range []struct {
		name  string
		r     policy.Requester
		stale bool
		want  decisionResult
	}{
		{"member", member, false, decisionResult{Kind: policy.Automatic, Seconds: 43200}},
		{"nonmember", nonmember, false, approval},
		{"stale membership", member, true, approval},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.stale {
				directory.MarkStale(decisionGroup)
				defer directory.Set(decisionGroup, decisionOwner)
			}
			before, err := legacyDecision(in.Set, secret, tc.r, decisionLifetime{}, false)
			if err != nil || before != tc.want {
				t.Fatalf("legacy = %+v, %v; want %+v", before, err, tc.want)
			}
			after, err := convertedDecision(snapshot, in.Groups, secret, tc.r, decisionLifetime{}, false)
			if err != nil || after != tc.want {
				t.Fatalf("converted = %+v, %v; want %+v", after, err, tc.want)
			}
		})
	}
}

// The converted side's unsigned default lifetime must come from the converted rows alone, so the
// gate shows that a profile keeps its own tier once the profiles file is gone.
func TestGateReadsTheProfileTierFromTheConvertedRows(t *testing.T) {
	for _, tc := range []struct {
		name, file, profile string
		seconds             int
		drop                bool
	}{
		{name: "explicit human tier", file: decisionHumanProfile, profile: decisionReview, seconds: 900},
		{name: "tier inherited from the credential", file: decisionProfile, profile: decisionRead, seconds: 43200},
		{name: "conversion drops the tier", file: decisionHumanProfile, profile: decisionReview, seconds: 900, drop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(tc.file))
			secret, ok := in.Set.Secrets[tc.profile]
			if !ok {
				t.Fatalf("fixture does not serve %s", tc.profile)
			}
			rows := decisionRows(t, in)
			if tc.drop {
				// With today's file still in the inputs, only a converted-side read of it can
				// hide the dropped tier.
				changeProfile(t, &rows, tc.profile, func(row *policyrev.ProfileRow) { row.Tier = "" })
			} else {
				in.Profiles = policy.Profiles{}
			}
			requester := policy.Requester{Person: true, Operator: decisionOwner}
			before, err := legacyDecision(in.Set, secret, requester, decisionLifetime{}, false)
			if err != nil || before.Seconds != tc.seconds {
				t.Fatalf("legacy unsigned default = %+v, %v; want %d seconds", before, err, tc.seconds)
			}
			var report Report
			if err := compareDecisions(t.Context(), in, decisionSnapshot(t, rows), []policy.Requester{requester}, &report); err != nil {
				t.Fatal(err)
			}
			if !tc.drop {
				if len(report.Differences) != 0 {
					t.Fatalf("converted rows alone did not reproduce the default lifetime: %+v", report.Differences)
				}
				return
			}
			if !slices.ContainsFunc(report.Differences, func(d Difference) bool {
				return d.Case.Profile == tc.profile && d.Case.Variant == "unsigned" &&
					strings.HasSuffix(d.Before, "for 900s") && strings.HasSuffix(d.After, "for 43200s")
			}) {
				t.Fatalf("dropping the converted tier registered no difference: %+v", report.Differences)
			}
		})
	}
}

// A refused login alias leaves its source served by its own name, with no profile and so no
// converted permit. The comparison must report that, not skip the credential.
func TestGateComparesAnAppServedByItsOwnName(t *testing.T) {
	stored := policytest.TypeSecret(decisionApp, decisionOwner, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS))
	stored.Tags[policy.TagGitHubOwners] = "acme"
	in := decisionFixtureFrom(t, stored, policytest.ProfilesFile(`{"name":"EXAMPLE_LOGIN","source":"`+decisionApp+`","loginAlias":true}`))
	served, ok := in.Set.Secrets[decisionApp]
	if !ok || served.Profile != nil {
		t.Fatalf("fixture does not serve %s by its own name: %+v", decisionApp, in.Set.Secrets)
	}
	owner := policy.Requester{Person: true, Operator: decisionOwner}
	var report Report
	if err := compareDecisions(t.Context(), in, decisionSnapshot(t, decisionRows(t, in)), []policy.Requester{owner}, &report); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(report.Differences, func(d Difference) bool {
		return d.Case.Credential == decisionApp && d.Case.Profile == decisionApp &&
			strings.HasPrefix(d.Before, "automatic ") && strings.HasPrefix(d.After, "deny")
	}) {
		t.Fatalf("the by-name credential was compared by nothing: %+v", report.Differences)
	}
}

// The default Served, which every caller that supplies none gets, must count an App the applied
// set serves by its own name, as the conversion sources do; otherwise the comparison above is
// skipped for exactly the credential it exists to catch.
func TestGateDefaultServedCountsAnAppServedByItsOwnName(t *testing.T) {
	stored := policytest.TypeSecret(decisionApp, decisionOwner, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS))
	stored.Tags[policy.TagGitHubOwners] = "acme"
	in := decisionFixtureFrom(t, stored, policytest.ProfilesFile(`{"name":"EXAMPLE_LOGIN","source":"`+decisionApp+`","loginAlias":true}`))
	in.Served = nil
	in.Principals = []policy.Requester{{Person: true, Operator: decisionOwner}}
	report, err := Run(t.Context(), in, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(report.Differences, func(d Difference) bool {
		return d.Case.Credential == decisionApp && strings.HasPrefix(d.Before, "automatic ")
	}) {
		t.Fatalf("the default Served skipped the by-name App: %+v", report.Differences)
	}
}

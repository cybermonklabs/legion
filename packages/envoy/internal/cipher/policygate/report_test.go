package policygate

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

func TestPolicyGateSummaryIsCanonicalAndReportsUnknown(t *testing.T) {
	r := Report{
		Sources: map[string]Count{"z": 1, "a": 2}, Unknown: []string{"persons group people@example.com"},
		ExpectedDifferences: []Difference{{Gate: "decisions", Before: "person by anyone for 1s", After: "person by ada@example.com for 1s"}},
		Unserved:            []Case{{Credential: "PENDING_APP", Before: "pending", After: "pending"}},
	}
	if got := r.ExitCode(); got != 3 {
		t.Fatalf("exit = %d, want 3", got)
	}
	b, err := r.Summary()
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"sources":{"a":2,"z":1}`)) || bytes.ContainsRune(b, '\n') || !strings.Contains(string(b), `"unknown":["persons group people@example.com"]`) {
		t.Fatalf("summary lost source evidence or is not canonical: %s", b)
	}
	if decoded["differences"] != float64(0) || decoded["expected_differences"] != float64(1) || decoded["unserved"] != float64(1) {
		t.Fatalf("summary did not separate nonblocking cases from differences: %s", b)
	}
	r.AllowUnknown = true
	if got := r.ExitCode(); got != 0 {
		t.Fatalf("exit = %d, want 0 for a report without stored decisions or live grants", got)
	}
	r.Controls = []ControlResult{{Name: "negative control", Caught: false}}
	if got := r.ExitCode(); got != 1 {
		t.Fatalf("exit = %d, want 1 for a missed control", got)
	}
}

func TestPolicyGateRecordsOutsidersCoverProjects(t *testing.T) {
	in := Inputs{
		Inputs: cedarconvert.Inputs{Set: policy.NewSet(nil)},
		Projects: func(_ context.Context, r policy.Requester, keys []string) (policy.Requester, error) {
			if !slices.Equal(keys, []string{"PRIVATE"}) {
				t.Fatalf("project-state lookup = %v", keys)
			}
			r.ProjectStates = map[string]policy.ProjectState{"PRIVATE": policy.ProjectPrivate}
			return r, nil
		},
	}
	rows := policyrev.Rows{Credentials: []policyrev.CredentialRow{{Name: "APP", Attributes: policyrev.CredentialAttributes{Project: "PRIVATE"}}}}
	r := Report{Sources: map[string]Count{}}
	got := gatePrincipals(context.Background(), in, rows, &r)
	// Both the grant's project and the private-channel marker are independent policy inputs.
	var combinations [2][2][2]bool
	var restricted bool
	for _, p := range got {
		if p.Restricted {
			restricted = true
			continue
		}
		if p.Service != "" {
			continue
		}
		combinations[asIndex(p.Person)][asIndex(slices.Contains(p.Projects, "PRIVATE"))][asIndex(p.ListsPrivate())] = true
	}
	want := [2][2][2]bool{{{true, true}, {true, true}}, {{true, true}, {true, true}}}
	if combinations != want || !restricted || len(r.Unknown) != 0 {
		t.Fatalf("project combinations = %v, restricted = %t, unknown = %v", combinations, restricted, r.Unknown)
	}
}

func TestPolicyGateAppliesTheServingProfilesWithoutReplacingSources(t *testing.T) {
	const name = "github.example.widgets"
	const value = `{"app_id":"321","kms_key_version":"projects/example/locations/global/keyRings/apps/cryptoKeys/github/cryptoKeyVersions/1"}`
	store := memory.New()
	secret := policytest.Secret(name, decisionOwner, policy.TierAgent, value)
	secret.Tags[policy.TagType] = policy.TypeGitHubAppKMS
	secret.Tags[policy.TagGitHubOwners] = "acme"
	store.Put(secret)
	loader := policytest.Loader(store)
	loader.Profiles = policytest.Profiles(t, policytest.Declaring(policytest.ProfilesFile(), "example"))
	base, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := loader.ApplyProfiles(base)
	current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Secrets) != 5 || !reflect.DeepEqual(got.Secrets, current.Get().Secrets) {
		t.Fatalf("gate profiles = %v, serving profiles = %v", got.Secrets, current.Get().Secrets)
	}
	if _, ok := base.Secrets[name]; !ok || len(base.Secrets) != 1 {
		t.Fatalf("applying profiles destroyed raw sources: %v", base.Secrets)
	}
}

func TestPolicyGateRejectsOwnerlessAppSources(t *testing.T) {
	const missingApp, sharedApp = "MISSING_OWNER_APP", "SHARED_OWNER_APP"
	in := decisionFixture(t, decisionService, policy.TierAgent, nil, policytest.ProfilesFile(decisionHumanProfile))
	in.Sources[missingApp] = policy.Secret{Name: missingApp, Source: policy.TypeSource(policy.TypeGitHubApp, missingApp)}
	in.Sources[sharedApp] = policy.Secret{Name: sharedApp, Source: policy.TypeSource(policy.TypeGitHubAppKMS, sharedApp), Owner: policy.OwnerShared}
	in.Owners[decisionApp] = decisionService
	in.Owners[sharedApp] = policy.OwnerShared
	in.AllowUnknown = true

	report, err := Run(t.Context(), in, true)
	if err != nil {
		t.Fatal(err)
	}
	if report.ExitCode() != 3 || report.AllowUnknown {
		t.Fatalf("ownerless Apps must block the gate even with AllowUnknown: %+v", report)
	}
	var names []string
	for _, line := range report.Unknown {
		name, reason, ok := strings.Cut(line, ": ")
		if !ok || reason == "" {
			t.Fatalf("missing owner refusal reason: %q", line)
		}
		names = append(names, name)
	}
	if !slices.Equal(names, []string{decisionApp, missingApp, sharedApp}) {
		t.Fatalf("owner refusals = %v, want %s, %s, and %s", report.Unknown, decisionApp, missingApp, sharedApp)
	}
	if len(report.Sources) != 0 || len(report.Owners) != 0 || len(report.Differences) != 0 || len(report.Controls) != 0 {
		t.Fatalf("the gate counted or compared cases after refusing owners: %+v", report)
	}
}

// TestGateAccountsForEveryProfileItLeavesOut: no comparison reaches a profile without a converted
// row, so each is listed with a reason that explains it, or stops the run.
func TestGateAccountsForEveryProfileItLeavesOut(t *testing.T) {
	github := func(name, source string) string {
		return `{"name":"` + name + `","source":"` + source + `","github":{"accounts":["acme"],"permissions":{"metadata":"read"}}}`
	}
	in := decisionFixture(t, decisionOwner, policy.TierAgent, nil, policytest.ProfilesFile(decisionProfile,
		github("ABSENT_READ", "ABSENT_APP"), github("MISTYPED_READ", "MISTYPED_APP"), github("PENDING_READ", "PENDING_APP"), github("TOKENS_READ", "TOKENS")))
	in.Sources["PENDING_APP"] = policy.Secret{Name: "PENDING_APP", Source: policy.TypeSource(policy.TypeGitHubApp, "PENDING_APP"), Tier: policy.TierAgent}
	in.Owners["PENDING_APP"], in.Unserved = decisionOwner, map[string]string{"PENDING_APP": policy.ReasonPendingValue}
	in.OtherSources = map[string]string{"TOKENS": policy.TypeGitHubInstallations, "MISTYPED_APP": "github-apps"} // refused, pending or served alike
	rows := decisionRows(t, in)
	report := Report{AllowUnknown: true}
	nameUnconvertedProfiles(in, rows, &report)
	want := []UnconvertedProfile{
		{Profile: "PENDING_READ", Source: "PENDING_APP", Reason: policy.ReasonPendingValue},
		{Profile: "TOKENS_READ", Source: "TOKENS", Reason: "its source is a secret of type " + policy.TypeGitHubInstallations + ", not a GitHub App"},
	}
	if !slices.Equal(report.NotConverted, want) || len(report.Differences) != 0 {
		t.Fatalf("explained omissions %+v, differences %+v; want %+v and none", report.NotConverted, report.Differences, want)
	}
	for _, words := range [][2]string{{"ABSENT_READ", "ABSENT_APP is not in the secret listing"}, {"MISTYPED_READ", "MISTYPED_APP is a listed secret of type github-apps"}} {
		if !slices.ContainsFunc(report.Unknown, func(u string) bool { return strings.Contains(u, words[0]) && strings.Contains(u, words[1]) }) {
			t.Errorf("unknown %q; want %s unknown, since its source %s", report.Unknown, words[0], words[1])
		}
	}
	if len(report.Unknown) != 2 || report.ExitCode() != 3 {
		t.Fatalf("exit %d, unknown %q; want 3 for the two profiles nothing explains", report.ExitCode(), report.Unknown)
	}
	rows.Profiles = slices.DeleteFunc(rows.Profiles, func(p policyrev.ProfileRow) bool { return p.Name == decisionRead })
	report = Report{}
	nameUnconvertedProfiles(in, rows, &report)
	if len(report.Differences) != 1 || report.Differences[0].Case.Profile != decisionRead || report.Differences[0].Case.Variant != "profile row" || report.ExitCode() != 1 {
		t.Fatalf("exit %d, differences %+v; want the served App's lost profile alone", report.ExitCode(), report.Differences)
	}
}

func TestPolicyGateReportsLegacyUnservedAppAndChecksItsAdministration(t *testing.T) {
	const name, reason = "PENDING_APP", "owner-tag-missing"
	in := Inputs{Inputs: cedarconvert.Inputs{
		Set:      policy.NewSet(nil),
		Sources:  map[string]policy.Secret{name: {Name: name, Source: policy.TypeSource(policy.TypeGitHubAppKMS, name), Tier: policy.TierAgent}},
		Owners:   map[string]string{name: decisionOwner},
		Unserved: map[string]string{name: reason},
	}}
	control := in
	control.Convert = func(inputs cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		change, err := cedarconvert.Convert(inputs)
		change.Put.Policies = slices.DeleteFunc(change.Put.Policies, func(p policyrev.PolicyRow) bool {
			return p.ID == "converted/PENDING_APP/administer"
		})
		return change, err
	}
	mutated, err := Run(t.Context(), control, false)
	if err != nil {
		t.Fatal(err)
	}
	if mutated.ExitCode() != 1 || !slices.ContainsFunc(mutated.Differences, func(d Difference) bool {
		return d.Case.Credential == name && d.Case.Principal == "person:"+decisionOwner &&
			d.Case.Operation == "administer" && d.Before == "automatic" && d.After == "deny"
	}) {
		t.Fatalf("removing the table owner's administration did not block the gate: %+v", mutated)
	}
	if len(mutated.Unserved) != 1 {
		t.Fatalf("the administration change did not change the legacy refusal: %+v", mutated.Unserved)
	}

	// The App's own project does not hide the permit, though no principal here holds a state for it.
	control.Sources = map[string]policy.Secret{name: {Name: name, Source: policy.TypeSource(policy.TypeGitHubAppKMS, name), Tier: policy.TierAgent, Project: "PRIVATE"}}
	control.Convert = func(inputs cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		change, err := cedarconvert.Convert(inputs)
		change.Put.Policies = append(change.Put.Policies, policyrev.PolicyRow{
			ID: "control/unserved-use", Effect: "permit",
			Text: `permit (principal, action == Action::"use", resource == Credential::"PENDING_APP") when { context.decision == "automatic" && resource.projectState == "public" };`,
		})
		return change, err
	}
	mutated, err = Run(t.Context(), control, false)
	if err != nil || mutated.ExitCode() != 1 || len(mutated.Unserved) != 0 || !slices.ContainsFunc(mutated.Differences, func(d Difference) bool {
		return d.Gate == "unserved" && d.Case.Credential == name && d.Before == reason && d.After == "automatic"
	}) {
		t.Fatalf("the App gained an automatic use policy without a blocking difference: %+v (%v)", mutated, err)
	}

	for _, permit := range []struct{ kind, text string }{
		{"person", `permit (principal, action == Action::"use", resource == Credential::"PENDING_APP") when { context.decision == "person" };`},
		{"judge", `@judgeSeconds("2") permit (principal, action == Action::"use", resource == Credential::"PENDING_APP") when { context.decision == "judge" && context.lifetime <= duration("2s") };`},
	} {
		control.Convert = func(inputs cedarconvert.Inputs) (policyrev.PolicyChange, error) {
			change, err := cedarconvert.Convert(inputs)
			change.Put.Policies = append(change.Put.Policies, policyrev.PolicyRow{
				ID: "control/unserved-" + permit.kind, Effect: "permit", Text: permit.text,
			})
			return change, err
		}
		mutated, err = Run(t.Context(), control, false)
		if err != nil || mutated.ExitCode() != 1 || len(mutated.Unserved) != 0 || !slices.ContainsFunc(mutated.Differences, func(d Difference) bool {
			return d.Case.Credential == name && d.Before == reason && d.After == permit.kind
		}) {
			t.Fatalf("unserved App gained a %s use permit without a blocking difference: %+v (%v)", permit.kind, mutated, err)
		}
	}

	control.Convert = func(inputs cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		change, err := cedarconvert.Convert(inputs)
		change.Put.Profiles = append(change.Put.Profiles, policyrev.ProfileRow{Name: "UNSERVED_PROFILE", Credential: name})
		return change, err
	}
	mutated, err = Run(t.Context(), control, false)
	if err != nil || mutated.ExitCode() != 1 || len(mutated.Unserved) != 0 || !slices.ContainsFunc(mutated.Differences, func(d Difference) bool {
		return d.Case.Credential == name && d.Case.Profile == "UNSERVED_PROFILE"
	}) {
		t.Fatalf("give a legacy-unserved App a profile: %+v (%v)", mutated, err)
	}

	report, err := Run(t.Context(), in, false)
	if err != nil || report.ExitCode() != 3 || !slices.Contains(report.Unknown, "GitHub profiles and access words") || report.Sources["credentials"] != 1 || report.Sources["profiles"] != 0 {
		t.Fatalf("converted legacy-unserved App: %+v (%v)", report, err)
	}
	if len(report.Unserved) != 1 || report.Unserved[0].Credential != name ||
		report.Unserved[0].Before != reason || report.Unserved[0].After != reason {
		t.Fatalf("missing legacy refusal: %+v", report.Unserved)
	}
	if got := report.Owners[name]; got.Owner != decisionOwner || got.Source != "table" {
		t.Fatalf("unserved App owner = %+v, want %s from the table", got, decisionOwner)
	}
}

func asIndex(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestValueRefusedCredentialUnservedOnBothSides(t *testing.T) {
	in := requestFixture(t, "FIRST_APP", "SECOND_APP")
	in.Served = func(name string) bool { return name == "FIRST_APP" }
	r := requestGateReport(t, in, func(rows *policyrev.Rows) {
		changeProfile(t, rows, "SECOND_APP_READ", func(row *policyrev.ProfileRow) { row.GitHub = json.RawMessage(`null`) })
	}, requestPrincipal)
	if r.ExitCode() != 0 || r.ProfileCases["requests/SECOND_APP_READ"] != 0 {
		t.Fatalf("unserved credential leaked into request parity: %+v", r)
	}
	in.Served = func(string) bool { return true }
	r = requestGateReport(t, in, func(rows *policyrev.Rows) {
		changeProfile(t, rows, "SECOND_APP_READ", func(row *policyrev.ProfileRow) { row.GitHub = json.RawMessage(`null`) })
	}, requestPrincipal)
	if r.ExitCode() != 1 || !slices.ContainsFunc(r.Differences, func(d Difference) bool { return d.Case.Profile == "SECOND_APP_READ" }) {
		t.Fatalf("the same fault was not detected when served: %+v", r)
	}
}

// A credential the gate cannot bind is compared by no gate, so the verdict must fail closed
// while every bindable App is still compared.
func TestGateFailsClosedForACredentialNoGateCouldCompare(t *testing.T) {
	in := requestFixture(t, "BOUND_APP", "UNBOUND_APP")
	in.NotCompared = map[string]string{"UNBOUND_APP": "value-not-bound"}
	in.Served = func(name string) bool { return name == "BOUND_APP" }
	in.Principals = []policy.Requester{requestPrincipal}
	// AllowUnknown starts true, as it does on a database with no recorded decision: fail-closed
	// must clear it, not merely append to Unknown.
	in.AllowUnknown = true
	report, err := Run(t.Context(), in, false)
	if err != nil {
		t.Fatal(err)
	}
	if report.ExitCode() != 3 || report.AllowUnknown {
		t.Fatalf("an uncomparable credential did not fail the gate closed: exit %d, %+v", report.ExitCode(), report)
	}
	if !slices.ContainsFunc(report.Unknown, func(u string) bool {
		return strings.Contains(u, "UNBOUND_APP") && strings.Contains(u, "value-not-bound")
	}) {
		t.Fatalf("Unknown names neither the uncompared credential nor its reason: %v", report.Unknown)
	}
	if report.ProfileCases["requests/BOUND_APP_READ"] == 0 {
		t.Fatalf("the bindable App was dropped from the comparison: %+v", report.ProfileCases)
	}
}

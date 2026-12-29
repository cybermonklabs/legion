package cedarconvert

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const kmsValue = `{"app_id":"321","kms_key_version":"projects/example/locations/global/keyRings/apps/cryptoKeys/github/cryptoKeyVersions/1"}`
const testApp = "EXAMPLE_APP"
const testAppID = "321"

func fixture(owner string) Inputs {
	source := policy.Secret{Name: testApp, Source: policy.TypeSource(policy.TypeGitHubAppKMS, "test-store-id"), Owner: owner, Tier: policy.TierAgent, GitHubOwners: "acme other"}
	served := source
	served.Name = "EXAMPLE_READ"
	served.Profile = &policy.Profile{Name: served.Name, Source: source.Name, GitHub: &policy.GitHubBlock{Accounts: []string{"acme"}, Repositories: []string{"acme/widgets"}, Permissions: map[string]string{"pull_requests": "write"}, Value: "token"}}
	tableOwner := owner
	if owner == policy.OwnerShared {
		tableOwner = "ada@example.com"
	}
	return Inputs{Set: policy.NewSet(map[string]policy.Secret{served.Name: served}), Sources: map[string]policy.Secret{source.Name: source}, Owners: map[string]string{source.Name: tableOwner}, AppIDs: map[string]string{source.Name: testAppID}}
}

func TestConvertReadsAppIDs(t *testing.T) {
	in := fixture("ada@example.com")
	if rows := converted(t, in); rows.Credentials[0].Attributes.AppID != testAppID {
		t.Fatalf("credential App ID = %q, want %q", rows.Credentials[0].Attributes.AppID, testAppID)
	}
	delete(in.AppIDs, testApp)
	change, err := Convert(in)
	if err == nil || !strings.Contains(err.Error(), testApp+": missing validated GitHub App ID") ||
		!reflect.DeepEqual(change, policyrev.PolicyChange{}) {
		t.Fatalf("missing App ID: change = %+v, err = %v", change, err)
	}
}

func converted(t *testing.T, in Inputs) policyrev.Rows {
	t.Helper()
	change, err := Convert(in)
	if err != nil {
		t.Fatal(err)
	}
	if change.Name != "github-apps" || change.Author != "broker:conversion" || change.Via != "conversion" || len(change.Removed) != 0 {
		t.Fatalf("bad conversion metadata: %+v", change)
	}
	for _, row := range change.Put.Policies {
		if convertedUseHasTarget(row) {
			t.Errorf("converted use permit has a target condition: %s", row.Text)
		}
		p, err := cedarpolicy.ParsePolicy(row.ID, row.Text)
		if err != nil {
			t.Fatalf("%s: %v", row.ID, err)
		}
		if err := cedarpolicy.CheckAnnotations(p); err != nil {
			t.Fatalf("%s: %v", row.ID, err)
		}
	}
	return change.Put
}

func textFor(t *testing.T, rows policyrev.Rows, id string) string {
	t.Helper()
	for _, p := range rows.Policies {
		if p.ID == id {
			return p.Text
		}
	}
	t.Fatalf("policy %q missing", id)
	return ""
}

func renameSource(in Inputs, name, typ, appID string) Inputs {
	source := in.Sources[testApp]
	delete(in.Sources, testApp)
	delete(in.AppIDs, testApp)
	owner := in.Owners[testApp]
	delete(in.Owners, testApp)
	source.Name, source.Source = name, policy.TypeSource(typ, "test-store-id")
	in.Sources[name], in.AppIDs[name] = source, appID
	in.Owners[name] = owner
	for k, served := range in.Set.Secrets {
		served.Source = source.Source
		served.Profile.Source = name
		in.Set.Secrets[k] = served
	}
	return in
}

func TestOwnerTableRejectsMissingInvalidAndMismatchedOwners(t *testing.T) {
	in := fixture("ada@example.com")
	for _, tc := range []struct{ name, legacy, owner string }{
		{"A_CHANGED_PERSON", "ada@example.com", "other@example.com"},
		{"B_CHANGED_GROUP", "group:team@example.com", "group:other@example.com"},
		{"C_EMPTY", policy.OwnerShared, ""},
		{"D_SERVICE", policy.OwnerShared, "example-service"},
		{"E_SERVICE_ACCOUNT", policy.OwnerShared, "worker@project.iam.gserviceaccount.com"},
		{"F_SHARED", policy.OwnerShared, policy.OwnerShared},
		{"G_UNLISTED", policy.OwnerShared, ""},
		{"H_PERSON_TO_GROUP", "Eng@Example.com ", "group:eng@example.com"},
		{"I_GROUP_TO_PERSON", "Group:Eng@Example.com ", "eng@example.com"},
	} {
		in.Sources[tc.name] = policy.Secret{Name: tc.name, Source: policy.TypeSource(policy.TypeGitHubAppKMS, tc.name), Owner: tc.legacy}
		if tc.name != "G_UNLISTED" {
			in.Owners[tc.name] = tc.owner
		}
	}
	in.Unserved = map[string]string{"G_UNLISTED": "legacy refusal"}
	delete(in.AppIDs, testApp)

	change, err := Convert(in)
	if !reflect.DeepEqual(change, policyrev.PolicyChange{}) {
		t.Errorf("Convert returned rows with invalid owners: %+v", change)
	}
	var refused *InvalidOwnersError
	if !errors.As(err, &refused) {
		t.Fatalf("Convert returned %v; want InvalidOwnersError before checking App IDs", err)
	}
	var names []string
	for _, problem := range refused.Problems {
		names = append(names, problem.Name)
		if problem.Reason == "" {
			t.Errorf("no reason given for %s", problem.Name)
		}
		if strings.Contains(problem.Name, "CHANGED") || strings.Contains(problem.Name, "_TO_") {
			if problem.Reason != "owner-table-differs" {
				t.Errorf("%s = %q; want owner-table-differs", problem.Name, problem.Reason)
			}
		}
	}
	if want := []string{"A_CHANGED_PERSON", "B_CHANGED_GROUP", "C_EMPTY", "D_SERVICE", "E_SERVICE_ACCOUNT", "F_SHARED", "G_UNLISTED", "H_PERSON_TO_GROUP", "I_GROUP_TO_PERSON"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("invalid owners = %v; want %v", names, want)
	}
}

func TestOwnerTableCanonicalizesMatchingPersonAndGroup(t *testing.T) {
	for _, tc := range []struct{ tag, table, want string }{
		{"ada@example.com", " Ada@Example.com ", "ada@example.com"},
		{"Group:Eng@Example.com ", "group:eng@example.com", "group:eng@example.com"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			in := fixture(tc.want)
			source := in.Sources[testApp]
			source.Owner = tc.tag
			in.Sources[testApp] = source
			in.Owners[testApp] = tc.table
			if got := converted(t, in).Credentials[0].Attributes.Owner; got != tc.want {
				t.Fatalf("credential owner = %q; want %q", got, tc.want)
			}
		})
	}
}

func TestOwnerTableRejectsNoncanonicalGroupSpellings(t *testing.T) {
	for _, value := range []string{"Group:eng@example.com", "group:ENG@example.com", " group:eng@example.com", "group:eng@example.com "} {
		t.Run(value, func(t *testing.T) {
			in := fixture("group:eng@example.com")
			source := in.Sources[testApp]
			source.Owner = "Group:Eng@Example.com "
			in.Sources[testApp] = source
			in.Owners[testApp] = value
			err := CheckOwners(in)
			if err == nil || !strings.Contains(err.Error(), testApp) ||
				strings.Contains(err.Error(), value) || !strings.Contains(err.Error(), "group:<lowercase email>") {
				t.Fatalf("owner check = %v; want the credential and the group syntax, and not the rejected spelling", err)
			}
		})
	}
}

// An owner value can be anything that somebody wrote in the table, so no message holds it.
func TestOwnerTableDiagnosticsLeaveOutRejectedValues(t *testing.T) {
	for _, tc := range []struct{ name, value, want string }{
		{name: "empty", want: "(owner table value is empty)"},
		{name: "shortcut", value: "me-myself"},
		{name: "embedded newline", value: "not\nan owner"},
		{name: "long value", value: strings.Repeat("not-an-owner", 1024)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := fixture(policy.OwnerShared)
			in.Owners[testApp] = tc.value
			in.AppIDs[testApp] = "stored-value-do-not-print"
			_, err := Convert(in)
			var refused *InvalidOwnersError
			if !errors.As(err, &refused) || len(refused.Problems) != 1 {
				t.Fatalf("Convert = %v; want one owner problem", err)
			}
			message := err.Error()
			if !strings.Contains(message, testApp) || !strings.Contains(message, tc.want) ||
				strings.Contains(message, "stored-value-do-not-print") ||
				(tc.value != "" && strings.Contains(message, tc.value)) || len(message) > 512 {
				t.Errorf("unsafe or incomplete diagnostic (%d bytes): %.128q", len(message), message)
			}
		})
	}
}

// A key of the table is printed only where it reads as a credential's name.
func TestOwnerTableDiagnosticsNameOnlyKeysThatReadAsCredentials(t *testing.T) {
	for _, tc := range []struct {
		key     string
		printed bool
	}{
		{"UNKNOWN_APP", true},
		{"not\nan App", false},
		{"ada@example.com", false},
		{strings.Repeat("unknown-name", 1024), false},
	} {
		in := fixture(policy.OwnerShared)
		in.Owners[tc.key] = "bob@example.com"
		err := CheckOwners(in)
		if err == nil {
			t.Fatal("owner check accepted unknown key")
		}
		message := err.Error()
		if strings.Contains(message, tc.key) != tc.printed || strings.Contains(message, "bob@example.com") ||
			!tc.printed && !strings.Contains(message, fmt.Sprintf("<omitted %d bytes>", len(tc.key))) || len(message) > 512 {
			t.Errorf("unsafe or incomplete diagnostic (%d bytes): %.128q", len(message), message)
		}
	}
}

// TestARefusedAppsFloorFollowsItsTags: nothing is served from an App today's broker refuses, so its
// floor is for the profile somebody adds once the App is mended. A tier it does not know is a
// person's.
func TestARefusedAppsFloorFollowsItsTags(t *testing.T) {
	const person, judged = `unless { context.decision == "person" };`, `unless { context.decision == "judge" || context.decision == "person" };`
	for _, tc := range []struct {
		name, tier string
		judge      uint32
		admin      bool
		want       string // the end of its floor, "" for none
	}{
		{"agent", policy.TierAgent, 0, false, ""},
		{"human", policy.TierHuman, 0, false, person},
		{"human with a judge", policy.TierHuman, 600, false, judged},
		{"admin with a judge", policy.TierHuman, 600, true, person},
		{"a tier that is none", "robot", 0, false, person},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := operationsFixture("321")
			in.Unserved, in.Set = map[string]string{testApp: "legacy refusal"}, policy.NewSet(nil)
			delete(in.AppIDs, testApp)
			source := in.Sources[testApp]
			source.Tier, source.Judge, source.Admin = tc.tier, tc.judge, tc.admin
			in.Sources[testApp] = source
			var floor string
			for _, p := range converted(t, in).Policies {
				if p.ID == "converted/EXAMPLE_APP/floor" {
					floor = p.Text
				}
			}
			if (floor == "") != (tc.want == "") || !strings.HasSuffix(floor, tc.want) {
				t.Fatalf("floor of a refused App = %q; want it to end in %q", floor, tc.want)
			}
		})
	}
}

func TestLegacyUnservedAppGetsCredentialAndAdministrationOnly(t *testing.T) {
	in := operationsFixture("321")
	in.Profiles = policytest.Profiles(t, policytest.ProfilesFile(policytest.AppProfile(testApp)))
	in.Legacy.FieldSecrets = []string{testApp}
	in.Legacy.FieldRequesters = []string{"allowed@example.com"}
	in.Unserved = map[string]string{testApp: "legacy refusal"}
	in.Set = policy.NewSet(nil)
	delete(in.AppIDs, testApp)
	source := in.Sources[testApp]
	source.Owner, source.Tier = "", policy.TierHuman
	in.Sources[testApp] = source
	const served = "OTHER_APP"
	in.Sources[served] = policy.Secret{Name: served, Source: policy.TypeSource(policy.TypeGitHubAppKMS, "other-store-id"), Owner: "ada@example.com", Tier: policy.TierAgent}
	in.Owners[served], in.AppIDs[served] = "ada@example.com", testAppID
	rows := converted(t, in)
	if len(rows.Credentials) != 2 || rows.Credentials[0].Name != testApp ||
		rows.Credentials[0].StoreID != "test-store-id" || rows.Credentials[0].Attributes.Owner != "ada@example.com" ||
		rows.Credentials[0].Attributes.AppID != "" {
		t.Fatalf("credential-only conversion = %+v", rows.Credentials)
	}
	var policies []string
	for _, p := range rows.Policies {
		if slices.Contains(p.Credentials, testApp) {
			policies = append(policies, p.ID)
		}
	}
	// Its human tier binds it though today's broker refuses it: a forbid, and no permit but its owner's.
	if len(rows.Profiles) != 0 || !slices.Equal(policies, []string{"converted/EXAMPLE_APP/administer", "converted/EXAMPLE_APP/floor"}) {
		t.Fatalf("refused App has profiles %+v and policies %v", rows.Profiles, policies)
	}
	snap, err := cedarpolicy.NewSnapshot(1, rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []policy.Action{"administer", policy.ActionUse, policy.ActionAppField, policy.ActionAppOperation} {
		a := snap.Compiled().Authorize(cedarpolicy.Request{
			Action: action, Name: testApp, ResourceType: "Credential", Decision: "automatic", Withheld: true,
			Requester: policy.Requester{Operator: "ada@example.com", Person: true},
		})
		var forbids []string
		if action == policy.ActionUse {
			forbids = []string{"converted/EXAMPLE_APP/floor", "converted/withheld-floor"}
		}
		if a.Err != nil || len(a.Errors) != 0 || !slices.Equal(a.Forbids, forbids) || (a.Kind == "automatic") != (action == "administer") {
			t.Errorf("%s = %+v", action, a)
		}
	}
}

func TestConvertedByNameRules(t *testing.T) {
	const head = `permit (principal, action == Action::"use", resource == Profile::"EXAMPLE_READ")`
	const project = ` && (resource.projectState == "none" || resource.projectState == "public" || (resource.projectState == "private" && principal.projects.contains(resource.project))) && !(resource.projectChannels != "" && !resource.proxied && principal.listsPrivate)`
	for _, tc := range []struct {
		name, owner, tier string
		admin             bool
		judge             uint32
		automatic, floor  string
	}{
		{name: "person", owner: "ada@example.com", automatic: ` && principal in Person::"ada@example.com"`},
		{name: "group", owner: "group:eng@example.com", automatic: ` && principal in Group::"eng@example.com"`},
		{name: "human", owner: "ada@example.com", tier: policy.TierHuman, automatic: ` && principal in Person::"ada@example.com"`, floor: `context.decision == "person"`},
		{name: "human-group", owner: "group:eng@example.com", tier: policy.TierHuman, automatic: ` && principal in Group::"eng@example.com"`, floor: `context.decision == "person"`},
		{name: "human-judged", owner: "ada@example.com", tier: policy.TierHuman, judge: 600, automatic: ` && principal in Person::"ada@example.com"`, floor: `context.decision == "judge" || context.decision == "person"`},
		{name: "admin", owner: "ada@example.com", tier: policy.TierHuman, admin: true, automatic: ` && principal in Person::"ada@example.com"`, floor: `context.decision == "person"`},
		{name: "admin-judged", owner: "ada@example.com", tier: policy.TierHuman, admin: true, judge: 600, automatic: ` && principal in Person::"ada@example.com"`, floor: `context.decision == "person"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := fixture(tc.owner)
			s := in.Set.Secrets["EXAMPLE_READ"]
			if tc.tier != "" {
				s.Tier = tc.tier
			}
			s.Admin, s.Judge = tc.admin, tc.judge
			in.Set.Secrets[s.Name] = s
			raw := in.Sources[testApp]
			raw.Tier, raw.Admin, raw.Judge = s.Tier, s.Admin, s.Judge
			in.Sources[testApp] = raw
			rows := converted(t, in)
			if got := rows.Credentials[0].Attributes.Owner; got != tc.owner {
				t.Fatalf("credential owner = %q; want %q", got, tc.owner)
			}
			if got, want := textFor(t, rows, "converted/EXAMPLE_APP/use/EXAMPLE_READ/1"), head+` when { context.decision == "automatic"`+tc.automatic+project+` };`; got != want {
				t.Fatalf("automatic\n got %s\nwant %s", got, want)
			}
			// It leaves nobody out: a group nobody has read may hold the requester or not, and a person
			// may approve either way.
			if got, want := textFor(t, rows, "converted/EXAMPLE_APP/use/EXAMPLE_READ/3"), head+` when { context.decision == "person"`+project+` };`; got != want {
				t.Fatalf("person\n got %s\nwant %s", got, want)
			}
			has := func(id string) bool {
				return slices.ContainsFunc(rows.Policies, func(p policyrev.PolicyRow) bool { return p.ID == id })
			}
			if got, want := has("converted/EXAMPLE_APP/use/EXAMPLE_READ/2"), tc.judge != 0 && !tc.admin; got != want {
				t.Fatalf("the App has a judge permit: %t, want %t", got, want)
			}
			if got, want := has("converted/EXAMPLE_APP/floor"), tc.floor != ""; got != want {
				t.Fatalf("the App has a floor: %t, want %t", got, want)
			}
			if tc.floor != "" {
				if got, want := textFor(t, rows, "converted/EXAMPLE_APP/floor"), `forbid (principal, action == Action::"use", resource in Credential::"EXAMPLE_APP") unless { `+tc.floor+` };`; got != want {
					t.Fatalf("floor\n got %s\nwant %s", got, want)
				}
			}
			if got := textFor(t, rows, "converted/withheld-floor"); got != `forbid (principal, action == Action::"use", resource) when { context.withheld } unless { context.decision == "judge" || context.decision == "person" };` {
				t.Fatal(got)
			}
		})
	}
}

// TestAServicesRuleIsItsOwn: no person approves for a service, so its App has the one permit, in the
// service's scope, and the condition holds only what anybody would have to meet.
func TestAServicesRuleIsItsOwn(t *testing.T) {
	in := fixture("example-service")
	in.Owners[testApp] = "ada@example.com"
	rows := converted(t, in)
	const want = `permit (principal in Service::"example-service", action == Action::"use", resource == Profile::"EXAMPLE_READ") when { context.decision == "automatic" && (resource.projectState == "none" || resource.projectState == "public" || (resource.projectState == "private" && principal.projects.contains(resource.project))) && !(resource.projectChannels != "" && !resource.proxied && principal.listsPrivate) };`
	if got := textFor(t, rows, "converted/EXAMPLE_APP/use/EXAMPLE_READ/1"); got != want {
		t.Fatalf("automatic\n got %s\nwant %s", got, want)
	}
	if slices.ContainsFunc(rows.Policies, func(p policyrev.PolicyRow) bool {
		return p.ID != "converted/EXAMPLE_APP/use/EXAMPLE_READ/1" && strings.HasPrefix(p.ID, "converted/EXAMPLE_APP/use/")
	}) {
		t.Fatalf("a service's App has another use permit: %+v", rows.Policies)
	}
}

func TestMixedRequestersOnePermitPerKind(t *testing.T) {
	in := fixture("ada@example.com")
	s := in.Set.Secrets["EXAMPLE_READ"]
	s.Requesters = "ada@example.com group:eng@example.com legion-daemon"
	in.Set.Secrets[s.Name] = s
	rows := converted(t, in)
	want := `(principal in [Person::"ada@example.com"] || principal in [Group::"eng@example.com"] || principal in [Service::"legion-daemon"])`
	for _, kind := range []string{"1", "3"} {
		if got := textFor(t, rows, "converted/EXAMPLE_APP/use/EXAMPLE_READ/"+kind); !strings.Contains(got, want) {
			t.Fatal(got)
		}
	}
}

func TestLifetimeConjunctsPerDecisionKind(t *testing.T) {
	for _, tc := range []struct {
		cap     time.Duration
		judge   uint32
		grant   string
		seconds string
	}{{600 * time.Second, 900, "600s", "900"}, {1800 * time.Second, 600, "1800s", "600"}} {
		t.Run(tc.grant, func(t *testing.T) {
			in := fixture("ada@example.com")
			s := in.Set.Secrets["EXAMPLE_READ"]
			s.MaxGrant, s.Judge = tc.cap, tc.judge
			in.Set.Secrets[s.Name] = s
			rows := converted(t, in)
			for _, kind := range []string{"1", "2", "3"} {
				got := textFor(t, rows, "converted/EXAMPLE_APP/use/EXAMPLE_READ/"+kind)
				if !strings.Contains(got, `@maxGrant("`+tc.grant+`")`) || strings.Count(got, `(!context.session && context.lifetime <= duration("`+tc.grant+`"))`) != 1 {
					t.Fatal(got)
				}
				wantJudge := kind == "2"
				if strings.Contains(got, `@judgeSeconds("`+tc.seconds+`")`) != wantJudge || strings.Contains(got, `context.lifetime <= duration("`+tc.seconds+`s")`) != wantJudge {
					t.Fatal(got)
				}
			}
		})
	}
}

func TestUppercaseNamesConvert(t *testing.T) {
	in := renameSource(fixture("ada@example.com"), "WIDGETS_WORKER_APP", policy.TypeGitHubAppKMS, testAppID)
	in.Sources["GITHUB_APP_ADA"] = policy.Secret{Name: "GITHUB_APP_ADA", Source: policy.TypeSource(policy.TypeGitHubApp, "other-test-id"), Owner: "ada@example.com", Tier: policy.TierAgent}
	in.AppIDs["GITHUB_APP_ADA"] = "123"
	in.Owners["GITHUB_APP_ADA"] = "ada@example.com"
	in.Legacy.FieldSecrets = []string{"WIDGETS_WORKER_APP", "GITHUB_APP_ADA"}
	in.Legacy.FieldRequesters = []string{"example-service"}
	rows := converted(t, in)
	if len(rows.Credentials) != 2 || rows.Credentials[0].Name != "GITHUB_APP_ADA" || rows.Credentials[0].Attributes.AppID != "123" || rows.Credentials[1].Attributes.AppID != "321" {
		t.Fatalf("credentials: %+v", rows.Credentials)
	}
}

func accessWordsFixture(t *testing.T) Inputs {
	t.Helper()
	const app = "github.example"
	file := policytest.Declaring(policytest.ProfilesFile(), "example")
	profiles := policytest.Profiles(t, file)
	stored := policytest.Secret(app, "ada@example.com", policy.TierAgent, kmsValue)
	stored.Tags[policy.TagType] = policy.TypeGitHubAppKMS
	stored.Tags[policy.TagGitHubOwners] = "acme"
	local := memory.New(stored)
	loader := policytest.Loader(local)
	loader.Profiles = profiles
	sources, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	set := policytest.ProfiledCurrent(t, local, file).Get()
	return Inputs{Set: set, Profiles: profiles, Sources: sources.Secrets, Owners: map[string]string{app: "ada@example.com"}, AppIDs: map[string]string{app: testAppID}}
}

func TestAccessWordsBecomeProfileRows(t *testing.T) {
	in := accessWordsFixture(t)
	rows := converted(t, in)
	var names []string
	for _, p := range rows.Profiles {
		names = append(names, p.Name)
	}
	if !reflect.DeepEqual(names, []string{"github.example.admin-read", "github.example.push", "github.example.read", "github.example.review", "github.example.write"}) {
		t.Fatal(names)
	}
}

// TestAnEntryRefusedByItsNameGetsNoRow: the load refuses an entry named as a dotted App, or shaped as an
// access word, and that name stands for itself. A row would make it withhold the entry's source instead.
// An entry refused for another reason keeps its row, which holds the limits it would be served under.
func TestAnEntryRefusedByItsNameGetsNoRow(t *testing.T) {
	const first, second, elsewhere = "github.first", "github.second", "EXAMPLE_ELSEWHERE"
	app := func(name string) memory.Secret {
		stored := policytest.TypeSecret(name, "ada@example.com", policy.TierAgent, policy.TypeGitHubAppKMS, kmsValue)
		stored.Tags[policy.TagGitHubOwners] = "acme"
		return stored
	}
	entry := func(name, account string) string {
		return `{"name":"` + name + `","source":"` + second + `","github":{"accounts":["` + account + `"],"permissions":{"metadata":"read"}}}`
	}
	loader := policytest.Loader(memory.New(app(first), app(second)))
	loader.Profiles = policytest.Profiles(t, policytest.Declaring(policytest.ProfilesFile(
		entry(first, "acme"), entry("github.absent.read", "acme"), entry(elsewhere, "elsewhere")), "first", "second"))
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rows := converted(t, Inputs{
		Set: loader.ApplyProfiles(raw), Profiles: loader.Profiles, Sources: raw.Secrets,
		Owners: map[string]string{first: "ada@example.com", second: "ada@example.com"}, AppIDs: map[string]string{first: testAppID, second: testAppID},
	})
	want := []string{elsewhere}
	for _, word := range policy.AccessWords() {
		want = append(want, first+"."+word, second+"."+word)
	}
	slices.Sort(want)
	var names []string
	for _, p := range rows.Profiles {
		names = append(names, p.Name)
	}
	if !slices.Equal(names, want) {
		t.Fatalf("converted profiles %v; want %v", names, want)
	}
}

// blockFixture is an App with one profile whose proxy block, the text proxy, is its own, in a file
// that declares no kind.
func blockFixture(t *testing.T, proxy string) Inputs {
	t.Helper()
	stored := policytest.TypeSecret(testApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubAppKMS, kmsValue)
	stored.Tags[policy.TagGitHubOwners] = "acme"
	loader := policytest.Loader(memory.New(stored))
	loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(
		`{"name":"EXAMPLE_READ","source":"EXAMPLE_APP","github":{"accounts":["acme"],"permissions":{"metadata":"read"}},"proxy":`+proxy+`}`,
		`{"name":"OTHER_TOKEN","proxy":{"hosts":["api.example.com"]}}`))
	raw, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return Inputs{
		Set: loader.ApplyProfiles(raw), Profiles: loader.Profiles, Sources: raw.Secrets,
		Owners: map[string]string{testApp: "ada@example.com"}, AppIDs: map[string]string{testApp: testAppID},
	}
}

// TestAProxyBlockMovesWithItsProfile: the block's limits leave the file with the profile's entry,
// so the row holds each one, and what the block left out as what it means.
func TestAProxyBlockMovesWithItsProfile(t *testing.T) {
	for _, tc := range []struct{ name, proxy, want string }{
		{
			"hosts alone", `{"hosts":["api.github.com"]}`,
			`{"name":"eqxamplexread","hosts":["api.github.com"],"headers":["authorization"],"variables":[],"ways":["swap","mint"],"allow":null}`,
		},
		{
			"nothing allowed", `{"hosts":["api.github.com"],"headers":[],"allow":[]}`,
			`{"name":"eqxamplexread","hosts":["api.github.com"],"headers":[],"variables":[],"ways":["swap","mint"],"allow":[]}`,
		},
		{
			"every limit", `{"hosts":["uploads.github.com","api.github.com"],"headers":["Authorization"],"allow":[{"method":"GET","pathPrefix":"/repos/acme"}]}`,
			`{"name":"eqxamplexread","hosts":["uploads.github.com","api.github.com"],"headers":["Authorization"],"variables":[],"ways":["swap","mint"],"allow":[{"method":"GET","pathPrefix":"/repos/acme"}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := converted(t, blockFixture(t, tc.proxy))
			if len(rows.Profiles) != 1 {
				t.Fatalf("converted profiles %+v; want the App's one", rows.Profiles)
			}
			row := rows.Profiles[0]
			if row.ProxyKind != "eqxamplexread" || string(row.PrivateKind) != tc.want || string(row.Allow) != "null" {
				t.Fatalf("kind %q %s, own allow %s; want %s and no allow of the profile's own", row.ProxyKind, row.PrivateKind, row.Allow, tc.want)
			}
		})
	}
}

// TestWithholdingFloorCoversAnAppAddedLater: the floor names no App, so one added after the
// conversion, with a permit that asks nothing of withholding, is withheld all the same.
func TestWithholdingFloorCoversAnAppAddedLater(t *testing.T) {
	none := converted(t, Inputs{Set: policy.NewSet(nil)})
	if len(none.Policies) != 1 || none.Policies[0].ID != "converted/withheld-floor" || len(none.Policies[0].Credentials) != 0 {
		t.Fatalf("a conversion of no App wrote %+v; want the floor alone", none.Policies)
	}
	rows := converted(t, fixture("ada@example.com"))
	later := rows.Credentials[0]
	later.Name, later.StoreID = "LATER_APP", "later-store-id"
	rows.Credentials = append(rows.Credentials, later)
	rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{Name: "LATER_READ", Credential: "LATER_APP"})
	rows.Policies = append(rows.Policies, policyrev.PolicyRow{ID: "later/use", Effect: "permit", Credentials: []string{"LATER_APP"},
		Text: `permit (principal, action == Action::"use", resource == Profile::"LATER_READ") when { context.decision == "automatic" };`})
	snapshot, err := cedarpolicy.NewSnapshot(1, rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, withheld := range [][]string{nil, {"LATER_READ"}} {
		r := policy.Requester{Holder: "session", Operator: "ada@example.com", Withheld: withheld}
		d, err := snapshot.Decide(policy.ActionUse, "LATER_READ", r, policy.Lifetime{Seconds: 1}, policy.Target{}, false, nil)
		if err != nil || (d.Outcome == policy.Automatic) != (withheld == nil) {
			t.Errorf("withheld %v: %+v, %v", withheld, d, err)
		}
	}
}

func operationsFixture(appID string) Inputs {
	in := fixture("ada@example.com")
	in.Legacy.AppOperations = map[string]config.AppOperationBinding{"dispatch": {Source: testApp, AppID: appID}}
	in.Legacy.Repositories = map[string][]string{"google:scoped@example.com": {"Acme/Widgets", "OTHER/*"}}
	in.APIAccounts = map[string][]string{"dispatch": {"google:unscoped@example.com", "google:scoped@example.com"}, "legion-daemond": {"not-bound"}}
	return in
}

func TestConvertedUseTestsNoTarget(t *testing.T) {
	rows := converted(t, fixture("ada@example.com"))
	for _, row := range rows.Policies {
		if row.Effect == "permit" && strings.Contains(row.Text, `Action::"use"`) {
			row.Text = strings.TrimSuffix(row.Text, ";") + ` when { context.target has repository };`
			if !convertedUseHasTarget(row) {
				t.Fatal("target-condition control did not fire")
			}
			return
		}
	}
	t.Fatal("converted no use permits")
}

func convertedUseHasTarget(row policyrev.PolicyRow) bool {
	return row.Effect == "permit" && strings.Contains(row.Text, `Action::"use"`) &&
		strings.Contains(row.Text, "context.target")
}

func TestAppOperationPatternsGuardedOnProfile(t *testing.T) {
	in := operationsFixture("321")
	in.Legacy.Repositories["google:scoped@example.com"] = []string{"acme/widgets", "tools/*"}
	rows := converted(t, in)
	const profile = testApp + ".app-operations.dispatch"
	found := false
	for _, row := range rows.Profiles {
		if row.Name != profile {
			continue
		}
		data, err := json.Marshal(row)
		if err != nil || !strings.Contains(string(data), `"binding_app_id":"321"`) {
			t.Errorf("binding not preserved in profile: %s (%v)", data, err)
		}
		found = true
	}
	if !found {
		t.Fatal("conversion did not write the binding profile")
	}
	for _, row := range rows.Policies {
		if strings.Contains(row.Text, `Action::"app-operation"`) && !strings.Contains(row.Text, `resource == Profile::"`+profile+`"`) {
			t.Errorf("app operation escaped the binding profile: %s", row.Text)
		}
	}
	snap, err := cedarpolicy.NewSnapshot(1, rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		repo, operation string
		allowed         bool
	}{
		{"acme/widgets", "getRepositoryInstallation", true},
		{"tools/x", "getRepositoryInstallation", true},
		{"acme/other", "getRepositoryInstallation", false},
		{"", "getApp", true},
	} {
		answer := snap.Compiled().Authorize(cedarpolicy.Request{
			Action: policy.ActionAppOperation, Name: profile, ResourceType: "Profile",
			Requester: policy.Requester{Holder: "google:scoped@example.com"}, Decision: "automatic",
			Target: cedarpolicy.Target{Repository: tc.repo, Operation: tc.operation},
		})
		if answer.Err != nil || len(answer.Errors) != 0 || (answer.Kind == "automatic") != tc.allowed {
			t.Errorf("%+v: %+v", tc, answer)
		}
	}

	// Reuse the converted row and replace only its repository guard.
	const scopedID = "converted/" + testApp + "/app-operation/dispatch/1"
	term := `(context.target.repository == GitHubRepository::"acme/widgets" || context.target.repository in GitHubAccount::"tools")`
	for _, tc := range []struct {
		guard string
		valid bool
	}{
		{"context.target has repository && " + term, true},
		{"!(context.target has repository) || " + term, false},
	} {
		changed := rows
		changed.Policies = slices.Clone(rows.Policies)
		i := slices.IndexFunc(changed.Policies, func(row policyrev.PolicyRow) bool { return row.ID == scopedID })
		if i < 0 {
			t.Fatal("missing scoped binding permit")
		}
		before := changed.Policies[i].Text
		prefix, _, ok := strings.Cut(before, " when { (if context.target has repository then ")
		if !ok {
			t.Fatalf("control could not replace the guard: %s", before)
		}
		changed.Policies[i].Text = prefix + " when { " + tc.guard + " };"
		control, err := cedarpolicy.NewSnapshot(1, changed)
		if (err == nil) != tc.valid {
			t.Fatalf("guard %q: validation error %v, want valid %t", tc.guard, err, tc.valid)
		}
		if tc.valid {
			answer := control.Compiled().Authorize(cedarpolicy.Request{
				Action: policy.ActionAppOperation, Name: profile, ResourceType: "Profile",
				Requester: policy.Requester{Holder: "google:scoped@example.com"}, Decision: "automatic",
				Target: cedarpolicy.Target{Operation: "getApp"},
			})
			if answer.Err != nil || len(answer.Errors) != 0 || answer.Kind != "" {
				t.Fatalf("former guard did not refuse the owner-only operation: %+v", answer)
			}
		}
	}
}

func TestAppOperationEntryOfAnotherAppKeepsPermits(t *testing.T) {
	rows := converted(t, operationsFixture("123"))
	const profile = testApp + ".app-operations.dispatch"
	if len(rows.Profiles) != 2 || rows.Profiles[0].Name != profile || rows.Profiles[0].BindingAppID != "123" {
		t.Fatalf("mismatched binding profiles: %+v", rows.Profiles)
	}
	for _, n := range []string{"1", "2"} {
		if text := textFor(t, rows, "converted/"+testApp+"/app-operation/dispatch/"+n); !strings.Contains(text, `resource == Profile::"`+profile+`"`) {
			t.Fatalf("binding permit has wrong resource: %s", text)
		}
	}
}

func TestUnscopedAccountHasNoRepositoryCondition(t *testing.T) {
	rows := converted(t, operationsFixture("321"))
	if len(rows.Profiles) != 2 || rows.Profiles[0].Name != testApp+".app-operations.dispatch" {
		t.Fatalf("matched binding profiles: %+v", rows.Profiles)
	}
	snap, err := cedarpolicy.NewSnapshot(1, rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		account, repo, resource string
		allow                   bool
	}{
		{"google:unscoped@example.com", "outside/example", testApp + ".app-operations.dispatch", true},
		{"google:scoped@example.com", "acme/widgets", testApp + ".app-operations.dispatch", true},
		{"google:scoped@example.com", "other/another", testApp + ".app-operations.dispatch", true},
		{"ada@example.com", "acme/widgets", testApp + ".app-operations.dispatch", false},
		{"google:scoped@example.com", "acme/another", testApp + ".app-operations.dispatch", false},
		{"google:scoped@example.com", "acme/widgets", testApp, false},
		{"google:scoped@example.com", "", testApp + ".app-operations.dispatch", true},
		{"not-bound", "", testApp + ".app-operations.dispatch", false},
	} {
		answer := snap.Compiled().Authorize(cedarpolicy.Request{Action: policy.ActionAppOperation, Name: tc.resource, Requester: policy.Requester{Holder: tc.account}, Target: cedarpolicy.Target{Repository: tc.repo}, Decision: "automatic"})
		if answer.Err != nil || len(answer.Errors) != 0 || (answer.Kind == "automatic") != tc.allow {
			t.Fatalf("%+v: %+v", tc, answer)
		}
	}
}

func TestFieldOwnerPermitOnlyForPersonOwner(t *testing.T) {
	for _, owner := range []string{"ada@example.com", "group:team@example.com", policy.OwnerShared} {
		in := fixture(owner)
		in.Legacy.FieldSecrets = []string{testApp}
		in.Legacy.FieldRequesters = []string{"allowed-service", "allowed@example.com"}
		snap, err := cedarpolicy.NewSnapshot(1, converted(t, in))
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			r     policy.Requester
			allow bool
		}{
			{policy.Requester{Operator: "ada@example.com", Person: true}, owner == "ada@example.com"},
			{policy.Requester{Service: "outside-service", Holder: "fixture"}, false},
			{policy.Requester{Service: "allowed-service", Holder: "fixture"}, true},
			{policy.Requester{Operator: "allowed@example.com", Person: true}, true},
		} {
			a := snap.Compiled().Authorize(cedarpolicy.Request{Action: policy.ActionAppField, Name: testApp, Requester: tc.r, Groups: administrationTestGroups{}, Decision: "automatic"})
			if a.Err != nil || len(a.Errors) != 0 || (a.Kind == "automatic") != tc.allow {
				t.Fatalf("owner %s %+v: %+v", owner, tc, a)
			}
		}
	}
}

func TestFieldPermitsOnlyForAnAppTheFieldRouteTakes(t *testing.T) {
	both := []string{"converted/EXAMPLE_APP/app-field/owner", "converted/EXAMPLE_APP/app-field/requester/1"}
	profile := func(change func(*policy.Secret)) func(Inputs) {
		return func(in Inputs) {
			served := in.Set.Secrets["EXAMPLE_READ"]
			change(&served)
			in.Set.Secrets["EXAMPLE_READ"] = served
		}
	}
	for _, tc := range []struct {
		name   string
		change func(Inputs)
		want   []string
	}{
		{"untagged", func(Inputs) {}, both},
		{"proxy tag alone", profile(func(s *policy.Secret) { s.Proxy = "github" }), both},
		{"proxy-narrowed", profile(func(s *policy.Secret) { s.ProxyNarrowed = true }), nil},
		{"project-channels", profile(func(s *policy.Secret) { s.ProjectChannels = policy.ProjectChannelsSlack }), nil},
		{"served by its own name", func(in Inputs) {
			delete(in.Set.Secrets, "EXAMPLE_READ")
			in.Set.Secrets[testApp] = in.Sources[testApp]
		}, nil},
		{"superseded", func(in Inputs) {
			taken := in.Set.Secrets["EXAMPLE_READ"]
			taken.Name = testApp
			taken.Profile = &policy.Profile{Name: testApp, Source: "OTHER_APP", GitHub: taken.Profile.GitHub}
			in.Set.Secrets[testApp] = taken
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := fixture("ada@example.com")
			in.Legacy.FieldSecrets = []string{testApp}
			in.Legacy.FieldRequesters = []string{"allowed-service"}
			tc.change(in)
			var permits []string
			for _, p := range converted(t, in).Policies {
				if strings.Contains(p.ID, "/app-field/") {
					permits = append(permits, p.ID)
				}
			}
			if !slices.Equal(permits, tc.want) {
				t.Fatalf("field permits %v, want %v", permits, tc.want)
			}
		})
	}
}

func TestInstallationsSecretIsNotMoved(t *testing.T) {
	in := renameSource(fixture("ada@example.com"), "INSTALLATION_TOKENS", policy.TypeGitHubInstallations, "not decoded")
	delete(in.Owners, "INSTALLATION_TOKENS")
	rows := converted(t, in)
	if len(rows.Credentials)+len(rows.Profiles) != 0 {
		t.Fatalf("moved a stored set of installation tokens: %+v", rows)
	}
}

func TestOutputIsDeterministic(t *testing.T) {
	in := operationsFixture("321")
	first := converted(t, in)
	for i := range 12 {
		if next := converted(t, in); !reflect.DeepEqual(first, next) {
			t.Fatalf("different output at conversion %d", i)
		}
	}
}

func TestLongLegacyNamesGetDistinctValidPolicyIDs(t *testing.T) {
	const prefix = "github.example."
	first := prefix + strings.Repeat("a", 170) + "one"
	second := prefix + strings.Repeat("a", 170) + "two"
	file := policytest.Declaring(policytest.ProfilesFile(), "example")
	profiles := policytest.Profiles(t, file)
	local := memory.New()
	appIDs := make(map[string]string, 2)
	owners := make(map[string]string, 2)
	for _, name := range []string{first, second} {
		stored := policytest.Secret(name, "ada@example.com", policy.TierAgent, kmsValue)
		stored.Tags[policy.TagType] = policy.TypeGitHubAppKMS
		stored.Tags[policy.TagGitHubOwners] = "acme"
		local.Put(stored)
		appIDs[name] = testAppID
		owners[name] = "ada@example.com"
	}
	loader := policytest.Loader(local)
	loader.Profiles = profiles
	sources, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	set := policytest.ProfiledCurrent(t, local, file).Get()
	in := Inputs{Set: set, Profiles: profiles, Sources: sources.Secrets, Owners: owners, AppIDs: appIDs}
	rows := converted(t, in)
	if len(rows.Credentials) != 2 || len(rows.Profiles) != 10 {
		t.Fatalf("converted %d credentials and %d profiles; want both credentials and their five access words each", len(rows.Credentials), len(rows.Profiles))
	}
	if repeated := converted(t, in); !reflect.DeepEqual(repeated, rows) {
		t.Fatal("long names gave different policy IDs on a repeated conversion")
	}
	snap, err := cedarpolicy.NewSnapshot(1, rows)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool, 10)
	wantPrefix := ("converted/" + first)[:190]
	for _, row := range rows.Profiles {
		answer := snap.Compiled().Authorize(cedarpolicy.Request{
			Action: policy.ActionUse, Name: row.Name, ResourceType: "Profile",
			Requester: policy.Requester{Operator: "ada@example.com", Holder: "fixture"},
			Decision:  "automatic",
		})
		if answer.Kind != "automatic" || len(answer.Policies) != 1 || answer.Err != nil || len(answer.Errors) != 0 {
			t.Fatalf("which policies decided for %s: %+v", row.Name, answer)
		}
		id := answer.Policies[0]
		if len(id) != 255 || id[:190] != wantPrefix || id[190] != ':' || seen[id] {
			t.Fatalf("Cedar reported a malformed or repeated long ID: %q", id)
		}
		seen[id] = true
		if text := textFor(t, rows, id); !strings.Contains(text, `resource == Profile::"`+row.Name+`"`) {
			t.Fatalf("deciding ID %s did not round-trip to the profile policy", id)
		}
	}
}

func TestConvertedUseAgreesWithLegacyPolicy(t *testing.T) {
	const read = `{"name":"EXAMPLE_READ","source":"EXAMPLE_APP","github":{"accounts":["acme"],"permissions":{"metadata":"read","pull_requests":"read"}}}`
	const review = `{"name":"EXAMPLE_REVIEW","source":"EXAMPLE_APP","tier":"human","github":{"accounts":["acme"],"repositories":["acme/other"],"permissions":{"metadata":"read","pull_requests":"write"}}}`
	file := policytest.ProfilesFile(read, review)
	for _, tc := range []struct {
		name, owner, tier, tableOwner, operator, service string
		admin, withhold                                  bool
	}{
		{name: "human-tier-owner", owner: "ada@example.com", tier: policy.TierHuman},
		{name: "admin-owner", owner: "ada@example.com", tier: policy.TierHuman, admin: true},
		{name: "withheld-owner", owner: "ada@example.com", tier: policy.TierAgent, withhold: true},
		{name: "agent-tier-non-owner", owner: "other@example.com", tier: policy.TierAgent},
		{name: "human-profile-on-agent-source", owner: "ada@example.com", tier: policy.TierAgent},
		{name: "shared-table-owner", owner: policy.OwnerShared, tier: policy.TierAgent, tableOwner: "ada@example.com"},
		{name: "shared-non-owner", owner: policy.OwnerShared, tier: policy.TierAgent, tableOwner: "ada@example.com", operator: "other@example.com"},
		{name: "shared-service", owner: policy.OwnerShared, tier: policy.TierAgent, tableOwner: "ada@example.com", service: "example-service"},
		{name: "shared-withheld", owner: policy.OwnerShared, tier: policy.TierAgent, tableOwner: "group:team@example.com", withhold: true},
		{name: "service-owner", owner: "example-service", tier: policy.TierAgent, tableOwner: "ada@example.com", service: "example-service"},
		{name: "service-withheld", owner: "example-service", tier: policy.TierAgent, tableOwner: "ada@example.com", service: "example-service", withhold: true},
		{name: "table-owner-of-service", owner: "example-service", tier: policy.TierAgent, tableOwner: "ada@example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := policytest.Secret(testApp, tc.owner, tc.tier, kmsValue)
			stored.Tags[policy.TagType] = policy.TypeGitHubAppKMS
			stored.Tags[policy.TagGitHubOwners] = "acme"
			stored.Tags[policy.TagJudge] = "900"
			stored.Tags[policy.TagMaxGrant] = "600s"
			if tc.admin {
				stored.Tags[policy.TagAdmin] = policy.AdminTrue
				stored.Tags[policy.TagRequesters] = "ada@example.com"
			}
			profiles := policytest.Profiles(t, file, "example-service")
			loader := policytest.Loader(memory.New(stored), "example-service")
			loader.Profiles = profiles
			raw, err := loader.Load(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			set := loader.ApplyProfiles(raw)
			tableOwner := tc.tableOwner
			if tableOwner == "" {
				tableOwner = tc.owner
			}
			rows := converted(t, Inputs{Set: set, Profiles: profiles, Sources: raw.Secrets, Owners: map[string]string{testApp: tableOwner}, AppIDs: map[string]string{testApp: testAppID}})
			snap, err := cedarpolicy.NewSnapshot(1, rows)
			if err != nil {
				t.Fatal(err)
			}
			r := policy.Requester{Operator: "ada@example.com", Holder: "fixture"}
			if tc.operator != "" {
				r.Operator = tc.operator
			}
			if tc.service != "" {
				r.Operator, r.Service = "", tc.service
			}
			if tc.withhold {
				r.Withheld = []string{"EXAMPLE_READ"}
			}
			for _, name := range []string{"EXAMPLE_READ", "EXAMPLE_REVIEW"} {
				old, err := set.Evaluate(name, r)
				if err != nil {
					t.Fatal(err)
				}
				got, err := snap.Decide(policy.ActionUse, name, r, policy.Lifetime{Seconds: 1}, policy.Target{}, false, set.Groups())
				wantApprover := old.Approver
				if tc.owner == policy.OwnerShared && old.Outcome == policy.Approval {
					if wantApprover != "anyone" {
						t.Fatalf("%s: legacy shared approval = %+v", name, old)
					}
					wantApprover = tableOwner
				}
				if err != nil || got.Outcome != old.Outcome || got.Approver != wantApprover {
					t.Fatalf("%s: legacy = %+v, Cedar = %+v (%v); want approver %q", name, old, got, err, wantApprover)
				}
				if got.Source != "" {
					t.Fatalf("%s: the rows' own decision names the source %q; where a secret is kept is the store's listing to say", name, got.Source)
				}
			}
		})
	}
}

func TestOnlyCredentialOwnerCanAdminister(t *testing.T) {
	for _, owner := range []string{"ada@example.com", "group:team@example.com"} {
		t.Run(owner, func(t *testing.T) {
			in := fixture(owner)
			snap, err := cedarpolicy.NewSnapshot(1, converted(t, in))
			if err != nil {
				t.Fatal(err)
			}
			// administer applies to Credential and Profile alone: no person administers Broker::"cipher",
			// and the schema refuses the request itself, which cedarpolicy's TestAdministerOnBrokerRefused
			// pins.
			for _, person := range []string{"ada@example.com", "outside@example.com"} {
				a := snap.Compiled().Authorize(cedarpolicy.Request{
					Action: "administer", Name: testApp, ResourceType: "Credential",
					Requester: policy.Requester{Operator: person, Person: true},
					Groups:    administrationTestGroups{}, Decision: "automatic",
				})
				want := person == "ada@example.com"
				if a.Err != nil || len(a.Errors) != 0 || (a.Kind == "automatic") != want ||
					(want && len(a.Policies) != 1) || (!want && len(a.Policies) != 0) {
					t.Errorf("%s on Credential for %s: %+v, want one owner's permit: %t", owner, person, a, want)
				}
			}
		})
	}
}

type administrationTestGroups struct{}

func (administrationTestGroups) Membership(group, login string) (bool, bool) {
	return group == "team@example.com" && login == "ada@example.com", true
}

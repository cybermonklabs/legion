package cedarconvert

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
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
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const kmsValue = `{"app_id":"321","kms_key_version":"projects/example/locations/global/keyRings/apps/cryptoKeys/github/cryptoKeyVersions/1"}`
const testApp = "EXAMPLE_APP"

func fixture(owner string) Inputs {
	source := policy.Secret{Name: testApp, Source: policy.TypeSource(policy.TypeGitHubAppKMS, "test-store-id"), Owner: owner, Tier: policy.TierAgent, GitHubOwners: "acme other"}
	served := source
	served.Name = "EXAMPLE_READ"
	served.Profile = &policy.Profile{Name: served.Name, Source: source.Name, GitHub: &policy.GitHubBlock{Accounts: []string{"acme"}, Repositories: []string{"acme/widgets"}, Permissions: map[string]string{"pull_requests": "write"}, Value: "token"}}
	tableOwner := owner
	if owner == policy.OwnerShared {
		tableOwner = "ada@example.com"
	}
	return Inputs{Set: policy.NewSet(map[string]policy.Secret{served.Name: served}), Sources: map[string]policy.Secret{source.Name: source}, Owners: map[string]string{source.Name: tableOwner}, Values: map[string]string{source.Name: kmsValue}}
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

func renameSource(in Inputs, name, typ, value string) Inputs {
	source := in.Sources[testApp]
	delete(in.Sources, testApp)
	delete(in.Values, testApp)
	owner := in.Owners[testApp]
	delete(in.Owners, testApp)
	source.Name, source.Source = name, policy.TypeSource(typ, "test-store-id")
	in.Sources[name], in.Values[name] = source, value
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
	in.Values[testApp] = "not an App value"

	change, err := Convert(in)
	if !reflect.DeepEqual(change, policyrev.PolicyChange{}) {
		t.Errorf("Convert returned rows with invalid owners: %+v", change)
	}
	var refused *InvalidOwnersError
	if !errors.As(err, &refused) {
		t.Fatalf("Convert returned %v; want InvalidOwnersError before parsing values", err)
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
				!strings.Contains(err.Error(), `"`+value+`"`) || !strings.Contains(err.Error(), "group:<lowercase email>") {
				t.Fatalf("owner check = %v; want credential, rejected spelling, and group syntax", err)
			}
		})
	}
}

func TestOwnerTableDiagnosticsQuoteAndBoundRejectedValues(t *testing.T) {
	for _, tc := range []struct{ name, value, want, forbidden string }{
		{name: "empty", want: `(owner table value is empty), value ""`},
		{name: "shortcut", value: "me", want: `"me"`},
		{name: "embedded newline", value: "not\nan owner", want: `"not\nan owner"`, forbidden: "\n"},
		{name: "long value", value: strings.Repeat("not-an-owner", 1024), want: "bytes", forbidden: "not-an-owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := fixture(policy.OwnerShared)
			in.Owners[testApp] = tc.value
			in.Values[testApp] = "stored-value-do-not-print"
			_, err := Convert(in)
			var refused *InvalidOwnersError
			if !errors.As(err, &refused) || len(refused.Problems) != 1 {
				t.Fatalf("Convert = %v; want one owner problem", err)
			}
			message := err.Error()
			if !strings.Contains(message, testApp) || !strings.Contains(message, tc.want) ||
				strings.Contains(message, "stored-value-do-not-print") ||
				(tc.forbidden != "" && strings.Contains(message, tc.forbidden)) || len(message) > 512 {
				t.Errorf("unsafe or incomplete diagnostic (%d bytes): %.128q", len(message), message)
			}
		})
	}
}

func TestOwnerTableDiagnosticsTreatUnknownKeysAsData(t *testing.T) {
	for _, tc := range []struct{ key, want string }{
		{"not\nan App", `"not\nan App"`},
		{strings.Repeat("unknown-name", 1024), ""},
	} {
		in := fixture(policy.OwnerShared)
		in.Owners[tc.key] = "ada@example.com"
		err := CheckOwners(in)
		if err == nil {
			t.Fatal("owner check accepted unknown key")
		}
		message := err.Error()
		if !strings.Contains(message, tc.want) || !strings.Contains(message, `value "ada@example.com"`) ||
			strings.Contains(message, tc.key) || len(message) > 512 {
			t.Errorf("unsafe or incomplete diagnostic (%d bytes): %.128q", len(message), message)
		}
	}
}

func TestLegacyUnservedAppGetsCredentialAndAdministrationOnly(t *testing.T) {
	in := operationsFixture("321")
	in.Profiles = policytest.Profiles(t, policytest.ProfilesFile(policytest.AppProfile(testApp)))
	in.Legacy.FieldSecrets = []string{testApp}
	in.Legacy.FieldRequesters = []string{"allowed@example.com"}
	in.Unserved = map[string]string{testApp: "legacy refusal"}
	in.Set = policy.NewSet(nil)
	delete(in.Values, testApp)
	source := in.Sources[testApp]
	source.Owner, source.Tier = "", policy.TierHuman
	in.Sources[testApp] = source
	const served = "OTHER_APP"
	in.Sources[served] = policy.Secret{Name: served, Source: policy.TypeSource(policy.TypeGitHubAppKMS, "other-store-id"), Owner: "ada@example.com", Tier: policy.TierAgent}
	in.Owners[served], in.Values[served] = "ada@example.com", kmsValue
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
	if len(rows.Profiles) != 0 || !slices.Equal(policies, []string{"converted/EXAMPLE_APP/administer"}) {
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
		if a.Err != nil || len(a.Errors) != 0 || len(a.Forbids) != 0 || (a.Kind == "automatic") != (action == "administer") {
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
		automatic, person string
		floor             string
	}{
		{name: "person", owner: "ada@example.com", automatic: ` && principal in Person::"ada@example.com"`, person: ` && (!(principal in Person::"ada@example.com") || context.withheld)`},
		{name: "group", owner: "group:eng@example.com", automatic: ` && principal in Group::"eng@example.com"`, person: ` && (!(principal in Group::"eng@example.com") || context.withheld)`},
		{name: "human", owner: "ada@example.com", tier: policy.TierHuman, automatic: ` && principal in Person::"ada@example.com"`, floor: `context.decision == "judge" || context.decision == "person"`},
		{name: "human-group", owner: "group:eng@example.com", tier: policy.TierHuman, automatic: ` && principal in Group::"eng@example.com"`, floor: `context.decision == "judge" || context.decision == "person"`},
		{name: "admin", owner: "ada@example.com", tier: policy.TierHuman, admin: true, automatic: ` && principal in Person::"ada@example.com"`, floor: `context.decision == "person"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := fixture(tc.owner)
			s := in.Set.Secrets["EXAMPLE_READ"]
			if tc.tier != "" {
				s.Tier = tc.tier
			}
			s.Admin = tc.admin
			in.Set.Secrets[s.Name] = s
			raw := in.Sources[testApp]
			raw.Tier, raw.Admin = s.Tier, s.Admin
			in.Sources[testApp] = raw
			rows := converted(t, in)
			if got := rows.Credentials[0].Attributes.Owner; got != tc.owner {
				t.Fatalf("credential owner = %q; want %q", got, tc.owner)
			}
			if got, want := textFor(t, rows, "converted/EXAMPLE_APP/use/EXAMPLE_READ/1"), head+` when { context.decision == "automatic"`+tc.automatic+project+` };`; got != want {
				t.Fatalf("automatic\n got %s\nwant %s", got, want)
			}
			if got, want := textFor(t, rows, "converted/EXAMPLE_APP/use/EXAMPLE_READ/3"), head+` when { context.decision == "person"`+tc.person+project+` };`; got != want {
				t.Fatalf("person\n got %s\nwant %s", got, want)
			}
			if tc.floor != "" {
				if got, want := textFor(t, rows, "converted/EXAMPLE_APP/floor"), `forbid (principal, action == Action::"use", resource in Credential::"EXAMPLE_APP") unless { `+tc.floor+` };`; got != want {
					t.Fatalf("floor\n got %s\nwant %s", got, want)
				}
			}
			if got := textFor(t, rows, "converted/withheld-floor"); got != `forbid (principal, action == Action::"use", resource) when { context.withheld && resource in [Credential::"EXAMPLE_APP"] } unless { context.decision == "judge" || context.decision == "person" };` {
				t.Fatal(got)
			}
		})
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

func TestProductionNamesConvert(t *testing.T) {
	in := renameSource(fixture("ada@example.com"), "LEGION_IMPLEMENT_APP", policy.TypeGitHubAppKMS, kmsValue)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	value, err := json.Marshal(map[string]string{"app_id": "123", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))})
	if err != nil {
		t.Fatal(err)
	}
	in.Sources["GITHUB_APP_SJAWHAR"] = policy.Secret{Name: "GITHUB_APP_SJAWHAR", Source: policy.TypeSource(policy.TypeGitHubApp, "other-test-id"), Owner: "ada@example.com", Tier: policy.TierAgent}
	in.Values["GITHUB_APP_SJAWHAR"] = string(value)
	in.Owners["GITHUB_APP_SJAWHAR"] = "ada@example.com"
	in.Legacy.FieldSecrets = []string{"LEGION_IMPLEMENT_APP", "GITHUB_APP_SJAWHAR"}
	in.Legacy.FieldRequesters = []string{"example-service"}
	rows := converted(t, in)
	if len(rows.Credentials) != 2 || rows.Credentials[0].Name != "GITHUB_APP_SJAWHAR" || rows.Credentials[0].Attributes.AppID != "123" || rows.Credentials[1].Attributes.AppID != "321" {
		t.Fatalf("credentials: %+v", rows.Credentials)
	}
}

func TestAppValueProfileGetsNoSelectionPermit(t *testing.T) {
	in := fixture("ada@example.com")
	in.Set.Secrets["EXAMPLE_READ"].Profile.GitHub.Value = "app"
	rows := converted(t, in)
	for _, p := range rows.Policies {
		if strings.Contains(p.ID, "/select/") {
			t.Fatal(p)
		}
	}
	textFor(t, rows, "converted/EXAMPLE_APP/use/EXAMPLE_READ/1")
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
	return Inputs{Set: set, Profiles: profiles, Sources: sources.Secrets, Owners: map[string]string{app: "ada@example.com"}, Values: map[string]string{app: kmsValue}}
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

func TestEveryConvertedAnnotationValid(t *testing.T) {
	rows := converted(t, accessWordsFixture(t))
	snap, err := cedarpolicy.NewSnapshot(1, rows)
	if err != nil {
		t.Fatal(err)
	}
	answer := snap.Compiled().Authorize(cedarpolicy.Request{
		Action: policy.ActionUse, Name: "github.example", ResourceType: "Credential",
		Requester: policy.Requester{Operator: "ada@example.com", Holder: "fixture"},
		Target:    cedarpolicy.Target{Repository: "acme/widgets", Method: "POST", Path: "/graphql", GraphQLType: "query"},
		Decision:  "automatic",
	})
	if answer.Kind != "automatic" || len(answer.Policies) != 5 || answer.Err != nil || len(answer.Errors) != 0 {
		t.Fatalf("GraphQL should match all five access words: %+v", answer)
	}
	for _, id := range answer.Policies {
		got, ok := snap.Compiled().GitHubPermissions(id)
		if !ok || got == "" {
			t.Fatalf("%s lost its GitHub permission annotation", id)
		}
		if strings.Contains(id, ".admin-read/") && !strings.Contains(got, "packages:read") {
			t.Fatalf("admin-read lost its packages permission: %s", got)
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

func TestAppOperationEntryOfAnotherAppGetsNoPermit(t *testing.T) {
	rows := converted(t, operationsFixture("123"))
	if len(rows.Profiles) != 2 || rows.Profiles[0].Name != testApp+".app-operations.dispatch.mismatch" {
		t.Fatalf("mismatched binding profiles: %+v", rows.Profiles)
	}
	for _, p := range rows.Policies {
		if strings.Contains(p.Text, `Action::"app-operation"`) {
			t.Fatal(p)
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
		{"google:unscoped@example.com", "outside/example", testApp, true},
		{"google:scoped@example.com", "acme/widgets", testApp, true},
		{"google:scoped@example.com", "other/another", testApp, true},
		{"ada@example.com", "acme/widgets", testApp, false},
		{"google:scoped@example.com", "acme/another", testApp, false},
		{"google:scoped@example.com", "", testApp, false},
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
	values := make(map[string]string, 2)
	owners := make(map[string]string, 2)
	for _, name := range []string{first, second} {
		stored := policytest.Secret(name, "ada@example.com", policy.TierAgent, kmsValue)
		stored.Tags[policy.TagType] = policy.TypeGitHubAppKMS
		stored.Tags[policy.TagGitHubOwners] = "acme"
		local.Put(stored)
		values[name] = kmsValue
		owners[name] = "ada@example.com"
	}
	loader := policytest.Loader(local)
	loader.Profiles = profiles
	sources, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	set := policytest.ProfiledCurrent(t, local, file).Get()
	in := Inputs{Set: set, Profiles: profiles, Sources: sources.Secrets, Owners: owners, Values: values}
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
	for _, name := range []string{first, second} {
		answer := snap.Compiled().Authorize(cedarpolicy.Request{
			Action: policy.ActionUse, Name: name, ResourceType: "Credential",
			Requester: policy.Requester{Operator: "ada@example.com", Holder: "fixture"},
			Target:    cedarpolicy.Target{Repository: "acme/widgets", GraphQLType: "query"},
			Decision:  "automatic",
		})
		if answer.Kind != "automatic" || len(answer.Policies) != 5 || answer.Err != nil || len(answer.Errors) != 0 {
			t.Fatalf("which policies decided for %s: %+v", name, answer)
		}
		for _, id := range answer.Policies {
			if len(id) != 255 || id[:190] != wantPrefix || id[190] != ':' || seen[id] {
				t.Fatalf("Cedar reported a malformed or repeated long ID: %q", id)
			}
			seen[id] = true
			text := textFor(t, rows, id)
			if !strings.Contains(text, `resource == Credential::"`+name+`"`) {
				t.Fatalf("deciding ID %s did not round-trip to the credential's policy", id)
			}
		}
	}
}

func TestSelectionProxyAndPermissionBoundaries(t *testing.T) {
	in := fixture("ada@example.com")
	s := in.Set.Secrets["EXAMPLE_READ"]
	s.Proxy = "github"
	s.Profile.ProxyKind = "github"
	s.Profile.Allow = []proxyrules.Allow{{Method: "GET", PathPrefix: "/repos/acme/widgets/pulls", Host: "api.github.com"}, {Method: "POST", PathPrefix: "/graphql"}}
	in.Set.Secrets[s.Name] = s
	in.Profiles = profilesWithProxy(t)
	snap, err := cedarpolicy.NewSnapshot(1, converted(t, in))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		repo, host, method, path, permission string
		allow                                bool
	}{
		{"acme/widgets", "api.github.com", "GET", "/repos/acme/widgets/pulls", "pull_requests:read", true},
		{"acme/widgets", "api.github.com", "GET", "/repos/acme/widgets/pulls/1", "pull_requests:write", true},
		{"acme/widgets", "api.github.com", "GET", "/repos/acme/widgets/pulls-extra", "pull_requests:read", false},
		{"acme/widgets", "api.github.com", "GET", "/repos/acme/widgets/issues", "pull_requests:read", false},
		{"acme/widgets", "api.github.com", "POST", "/repos/acme/widgets/pulls", "pull_requests:write", false},
		{"acme/widgets", "github.com", "GET", "/repos/acme/widgets/pulls", "pull_requests:read", false},
		{"acme/widgets", "api.github.com", "GET", "/repos/acme/widgets/pulls", "pull_requests:admin", false},
		{"acme/elsewhere", "api.github.com", "GET", "/repos/acme/widgets/pulls", "pull_requests:read", false},
		{"acme/widgets", "api.github.com", "POST", "/graphql", "", true},
	} {
		target := cedarpolicy.Target{Repository: tc.repo, Host: tc.host, Method: tc.method, Path: tc.path}
		if tc.permission != "" {
			target.RequestType = []string{tc.permission}
		} else {
			target.GraphQLType = "query"
		}
		ans := snap.Compiled().Authorize(cedarpolicy.Request{Action: policy.ActionUse, Name: testApp, ResourceType: "Credential", Requester: policy.Requester{Operator: "ada@example.com", Holder: "fixture"}, Target: target, Decision: "automatic"})
		if ans.Err != nil || len(ans.Errors) != 0 || (ans.Kind == "automatic") != tc.allow {
			t.Fatalf("%+v: %+v", tc, ans)
		}
	}
}

func profilesWithProxy(t *testing.T) policy.Profiles {
	t.Helper()
	return policytest.Profiles(t, policytest.KindsFileOf(`[{"name":"github","hosts":["api.github.com","github.com"],"ways":["mint"],"allow":[{"method":"GET","pathPrefix":"/repos/"},{"method":"POST","pathPrefix":"/graphql"}]}]`))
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
			rows := converted(t, Inputs{Set: set, Profiles: profiles, Sources: raw.Secrets, Owners: map[string]string{testApp: tableOwner}, Values: map[string]string{testApp: kmsValue}})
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
				if err != nil || got.Outcome != old.Outcome || got.Approver != wantApprover || got.Source != old.Source {
					t.Fatalf("%s: legacy = %+v, Cedar = %+v (%v); want approver %q", name, old, got, err, wantApprover)
				}
				target := cedarpolicy.Target{Repository: "acme/widgets", RequestType: []string{"pull_requests:read"}}
				if name == "EXAMPLE_REVIEW" {
					target.Repository = "acme/other"
					target.RequestType = []string{"pull_requests:write"}
				}
				request := cedarpolicy.Request{Action: policy.ActionUse, Name: testApp, ResourceType: "Credential", Requester: r, Target: target, Decision: "automatic", Withheld: set.Withholds(r, name)}
				auto := snap.Compiled().Authorize(request)
				if auto.Err != nil || len(auto.Errors) != 0 || (auto.Kind == "automatic") != (old.Outcome == policy.Automatic) {
					t.Fatalf("%s: legacy = %+v, selection = %+v", name, old, auto)
				}
				request.Decision = "judge"
				judge := snap.Compiled().Authorize(request)
				wantJudge := old.Outcome == policy.Approval && !tc.admin
				if judge.Err != nil || len(judge.Errors) != 0 || (judge.Kind == "judge") != wantJudge {
					t.Fatalf("%s: legacy = %+v, selection judge = %+v (want %t)", name, old, judge, wantJudge)
				}
				if wantJudge {
					t.Run("TestSelectionJudgePermitKeepsJudgeCap/"+name, func(t *testing.T) {
						text := textFor(t, rows, "converted/EXAMPLE_APP/select/"+name+"/2")
						if strings.Contains(text, "@maxGrant") || !strings.Contains(text, `@judgeSeconds("900")`) || !strings.Contains(text, `context.lifetime <= duration("900s")`) {
							t.Fatalf("selection judge cap: %s", text)
						}
					})
					request.Lifetime.Seconds = 900
					atCap := snap.Compiled().Authorize(request)
					request.Lifetime.Seconds++
					aboveCap := snap.Compiled().Authorize(request)
					if atCap.Err != nil || len(atCap.Errors) != 0 || atCap.Kind != "judge" ||
						aboveCap.Err != nil || len(aboveCap.Errors) != 0 || aboveCap.Kind != "" {
						t.Fatalf("%s: selection judge at 900s = %+v, at 901s = %+v", name, atCap, aboveCap)
					}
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
			for _, target := range []struct{ name, typ string }{{testApp, "Credential"}, {"cipher", "Broker"}} {
				for _, person := range []string{"ada@example.com", "outside@example.com"} {
					a := snap.Compiled().Authorize(cedarpolicy.Request{
						Action: "administer", Name: target.name, ResourceType: target.typ,
						Requester: policy.Requester{Operator: person, Person: true},
						Groups:    administrationTestGroups{}, Decision: "automatic",
					})
					want := target.typ == "Credential" && person == "ada@example.com"
					if a.Err != nil || len(a.Errors) != 0 || (a.Kind == "automatic") != want ||
						(want && len(a.Policies) != 1) || (!want && len(a.Policies) != 0) {
						t.Errorf("%s on %s for %s: %+v, want one owner's permit: %t", owner, target.typ, person, a, want)
					}
				}
			}
		})
	}
}

type administrationTestGroups struct{}

func (administrationTestGroups) Membership(group, login string) (bool, bool) {
	return group == "team@example.com" && login == "ada@example.com", true
}

package config_test

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/groups"
)

func gateEnv(owners string) map[string]string {
	return map[string]string{
		"BROKER_DATABASE_URL":        "postgres://example",
		"BROKER_SECRETS_PREFIX":      "example/agent-secrets/",
		"BROKER_SECRETS_STORE":       "memory",
		"BROKER_MEMORY_SECRETS_FILE": "/not-mounted/memory.json",
		"BROKER_POLICY_GATE_PERSONS": "records",
		"BROKER_POLICY_GATE_OWNERS":  owners,
	}
}

func TestLoadGateInputsReadsOnlyGateSettings(t *testing.T) {
	values := gateEnv(writeOwnerTable(t, `{}`))
	maps.Copy(values, map[string]string{
		"BROKER_PROFILES_FILE":             "/not-mounted/profiles.json",
		"BROKER_VM_SERVICES":               "vm-worker=fixture-reader@fixture-project.iam.gserviceaccount.com",
		"BROKER_JUDGE_MODEL_URL":           " https://model.example ",
		"BROKER_JUDGE_DISPATCH_TOKEN_FILE": "/not-mounted/judge-token",
		"BROKER_SERVICES":                  "worker=system:serviceaccount:example:worker",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE": "/not-mounted/signin-client",
		"BROKER_NATS_URLS":                 "nats://not-present.example:4222",
		"BROKER_NATS_SEED_FILE":            "/not-mounted/nats-seed",
	})
	allowed := append(config.PolicySettings(),
		"BROKER_DATABASE_URL", "BROKER_PROFILES_FILE", "BROKER_KMS_APP_SECRETS", "BROKER_DIRECTORY_ACCOUNT",
		"BROKER_DIRECTORY_URL", "BROKER_POLICY_GATE_PERSONS", "BROKER_POLICY_GATE_OWNERS", "BROKER_PERSON_ROSTER_GROUPS",
		"BROKER_API_ACCOUNTS", "BROKER_GITHUB_APP_OPERATIONS", "BROKER_GITHUB_APP_REPOSITORIES",
		"BROKER_JUDGE_MODEL_URL",
	)
	var seen []string
	in, err := config.LoadGateInputs(func(key string) string {
		if !slices.Contains(allowed, key) {
			t.Errorf("gate read unrelated setting %s", key)
		}
		seen = append(seen, key)
		return values[key]
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range config.PolicySettings() {
		if !slices.Contains(seen, key) {
			t.Errorf("gate did not read policy setting %s", key)
		}
	}
	if got := in.Configuration.RegisteredServices; !slices.Equal(got, []string{"vm-worker", "worker"}) {
		t.Errorf("registered services = %v, want vm-worker and worker", got)
	}
	if !in.JudgeEnabled {
		t.Error("configured serving judge was treated as disabled")
	}
	if in.Database.DatabaseURL != "postgres://example" || in.ProfilesFile != "/not-mounted/profiles.json" || in.Persons != "records" {
		t.Errorf("database URL, profiles, persons = (%q, %q, %q), want the configured paths and records mode", in.Database.DatabaseURL, in.ProfilesFile, in.Persons)
	}
}

func TestLoadGateInputsLeavesUnconfiguredJudgeDisabled(t *testing.T) {
	values := gateEnv(writeOwnerTable(t, `{}`))
	values["BROKER_JUDGE_MODEL_URL"] = " \t "
	in, err := config.LoadGateInputs(func(key string) string { return values[key] })
	if err != nil || in.JudgeEnabled {
		t.Fatalf("blank serving judge URL: enabled %v, error %v", in.JudgeEnabled, err)
	}
}

func TestLoadGateInputsPreservesOwnerTableStrings(t *testing.T) {
	values := gateEnv(writeOwnerTable(t, `{
		"APP":"ada@example.com","github.widget":"group:people@example.com",
		"EMPTY_APP":"","SHARED_APP":"shared","ME_APP":"me","SERVICE_APP":"worker",
		"PADDED_APP":" ada@example.com "
	}`))
	in, err := config.LoadGateInputs(func(key string) string { return values[key] })
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"APP": "ada@example.com", "github.widget": "group:people@example.com",
		"EMPTY_APP": "", "SHARED_APP": "shared", "ME_APP": "me", "SERVICE_APP": "worker",
		"PADDED_APP": " ada@example.com ",
	}
	if !maps.Equal(in.Owners, want) {
		t.Fatalf("owners = %q, want %q", in.Owners, want)
	}
}

func TestLoadGateInputsRejectsBadOwnerTables(t *testing.T) {
	for _, tc := range []struct{ name, data string }{
		{"setting absent", ""},
		{"file absent", ""},
		{"root null", `null`},
		{"root array", `[]`},
		{"null owner", `{"APP":null}`},
		{"boolean owner", `{"APP":true}`},
		{"number owner", `{"APP":1}`},
		{"object owner", `{"APP":{}}`},
		{"array owner", `{"APP":[]}`},
		{"duplicate", `{"APP":"ada@example.com","APP":"ada@example.com"}`},
		{"escaped duplicate", `{"APP":"ada@example.com","\u0041PP":"ada@example.com"}`},
		{"truncated", `{"APP":"ada@example.com"`},
		{"trailing token", `{} {}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := ""
			switch tc.name {
			case "setting absent":
			case "file absent":
				path = filepath.Join(t.TempDir(), "absent.json")
			default:
				path = writeOwnerTable(t, tc.data)
			}
			values := gateEnv(path)
			if _, err := config.LoadGateInputs(func(key string) string { return values[key] }); err == nil || !strings.Contains(err.Error(), "BROKER_POLICY_GATE_OWNERS") {
				t.Errorf("LoadGateInputs = %v, want a refusal naming the owner table setting", err)
			}
		})
	}
}

func writeOwnerTable(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "owners.json")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGateStoreOpenConfigReadsRuntimeSettingsSeparately(t *testing.T) {
	values := map[string]string{
		"BROKER_DATABASE_URL":        "postgres://example",
		"BROKER_SECRETS_STORE":       "onepassword",
		"BROKER_SECRETS_PREFIX":      "example-",
		"BROKER_ONEPASSWORD_VAULT":   "abcdefghijklmnopqrstuvwxyz",
		"BROKER_POLICY_GATE_PERSONS": "records",
		"BROKER_POLICY_GATE_OWNERS":  writeOwnerTable(t, `{}`),
	}
	getenv := func(key string) string { return values[key] }
	in, err := config.LoadGateInputs(getenv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.StoreOpenConfig(getenv); err == nil || !strings.Contains(err.Error(), "BROKER_ONEPASSWORD_TOKEN_FILE") {
		t.Errorf("opening config without a token file = %v, want a refusal naming the file setting", err)
	}
	values["BROKER_ONEPASSWORD_TOKEN_FILE"] = "/not-mounted/onepassword-token"
	values["BROKER_ONEPASSWORD_DAILY_REQUESTS"] = "100"
	if _, err := in.StoreOpenConfig(getenv); err != nil {
		t.Errorf("open config with the store settings: %v", err)
	}
}

func TestLoadGateInputsParsesExistingAuthoritySettings(t *testing.T) {
	const version = "projects/example/locations/global/keyRings/apps/cryptoKeys/widget/cryptoKeyVersions/1"
	const google = "google:caller@fixture-project.iam.gserviceaccount.com"
	const pod = "system:serviceaccount:example:dispatch"
	values := gateEnv(writeOwnerTable(t, `{}`))
	maps.Copy(values, map[string]string{
		"BROKER_KMS_APP_SECRETS":             "github.widget=" + version,
		"BROKER_DIRECTORY_ACCOUNT":           " reader@fixture-project.iam.gserviceaccount.com ",
		"BROKER_DIRECTORY_URL":               " http://127.0.0.1:12345/// ",
		"BROKER_PERSON_ROSTER_GROUPS":        "engineering=engineers@example.com",
		"BROKER_POLICY_GATE_PERSONS":         "group:people@example.com",
		"BROKER_API_ACCOUNTS":                "dispatch=" + google + " dispatch=" + pod + "=central,edge",
		"BROKER_GITHUB_APP_OPERATIONS":       "dispatch=github.widget:42",
		"BROKER_GITHUB_APP_REPOSITORIES":     google + "=example/widget,other/*",
		"BROKER_GITHUB_APP_FIELD_REQUESTERS": "worker",
		"BROKER_GITHUB_APP_FIELD_SECRETS":    "github.widget",
	})
	in, err := config.LoadGateInputs(func(key string) string { return values[key] })
	if err != nil {
		t.Fatal(err)
	}
	if in.DirectoryAccount != "reader@fixture-project.iam.gserviceaccount.com" || in.DirectoryURL != "http://127.0.0.1:12345" || in.Persons != "group:people@example.com" {
		t.Errorf("directory = (%q, %q), persons = %q", in.DirectoryAccount, in.DirectoryURL, in.Persons)
	}
	if !maps.Equal(in.KMSAppSecrets, map[string]string{"github.widget": version}) {
		t.Errorf("KMS bindings = %v", in.KMSAppSecrets)
	}
	if !maps.Equal(in.PersonRosterGroups, map[string]string{"engineering": "engineers@example.com"}) {
		t.Errorf("roster groups = %v", in.PersonRosterGroups)
	}
	if want := map[string][]string{"dispatch": {google, pod}}; !reflect.DeepEqual(in.APIAccounts, want) {
		t.Errorf("API accounts = %v, want %v", in.APIAccounts, want)
	}
	want := config.LegacyGitHubInputs{
		AppOperations:   map[string]config.AppOperationBinding{"dispatch": {Source: "github.widget", AppID: "42"}},
		Repositories:    map[string][]string{google: {"example/widget", "other/*"}},
		FieldRequesters: []string{"worker"},
		FieldSecrets:    []string{"github.widget"},
	}
	if !reflect.DeepEqual(in.Legacy, want) {
		t.Errorf("legacy GitHub settings = %+v, want %+v", in.Legacy, want)
	}
}

func TestLoadGateInputsRejectsInvalidAuthority(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"BROKER_KMS_APP_SECRETS", "github.widget=not-a-version"},
		{"BROKER_DIRECTORY_URL", "http://external.example"},
		{"BROKER_DIRECTORY_ACCOUNT", "person@example.com"},
		{"BROKER_API_ACCOUNTS", "not-a-caller=system:serviceaccount:example:robot"},
		{"BROKER_API_ACCOUNTS", "dispatch=system:serviceaccount:example:robot="},
		{"BROKER_GITHUB_APP_REPOSITORIES", "system:serviceaccount:example:unlisted=example/widget"},
		{"BROKER_GITHUB_APP_OPERATIONS", "dispatch=github.widget:not-a-number"},
		{"BROKER_GITHUB_APP_FIELD", "disabled"},
		{"BROKER_PERSON_ROSTER_GROUPS", "engineering=not-an-email"},
		{"BROKER_DATABASE_URL", ""},
	} {
		t.Run(tc.key+"/"+tc.value, func(t *testing.T) {
			values := gateEnv(writeOwnerTable(t, `{}`))
			values[tc.key] = tc.value
			if _, err := config.LoadGateInputs(func(key string) string { return values[key] }); err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Errorf("LoadGateInputs with %s = %v, want refusal naming the setting", tc.value, err)
			}
		})
	}
}

func TestGatePersonsRejectsRecordsWithADirectory(t *testing.T) {
	values := gateEnv(writeOwnerTable(t, `{}`))
	values["BROKER_DIRECTORY_ACCOUNT"] = "reader@fixture-project.iam.gserviceaccount.com"
	if _, err := config.LoadGateInputs(func(key string) string { return values[key] }); err == nil || !strings.Contains(err.Error(), "BROKER_DIRECTORY_ACCOUNT") {
		t.Errorf("records with a directory = %v, want refusal naming the account setting", err)
	}
}

func TestDirectoryMembersEnumeratesOnlyFreshReads(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/admin/directory/v1/groups/people@example.com/members":
			io.WriteString(w, `{"members":[{"email":"Zoe@Example.com","type":"USER"},{"email":"eng@example.com","type":"GROUP"},{"email":"ada@example.com","type":"USER"}]}`)
		case "/admin/directory/v1/groups/empty@example.com/members":
			io.WriteString(w, `{"members":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	now := time.Now()
	reader := groups.Reader{
		BaseURL: server.URL, HTTP: server.Client(), Now: func() time.Time { return now },
		Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fixture-groups"}),
	}
	reader.Want([]string{"people@example.com", "empty@example.com", "missing@example.com"})
	reader.WaitReads(t.Context())
	if got, fresh := reader.Members("people@example.com"); !fresh || !slices.Equal(got, []string{"ada@example.com", "zoe@example.com"}) {
		t.Errorf("Members(people) = (%v, %v), want the fresh user members", got, fresh)
	}
	if got, fresh := reader.Members("empty@example.com"); !fresh || len(got) != 0 {
		t.Errorf("Members(empty) = (%v, %v), want a fresh empty group", got, fresh)
	}
	if got, fresh := reader.Members("missing@example.com"); fresh || len(got) != 0 {
		t.Errorf("Members(missing) = (%v, %v), want an unread group", got, fresh)
	}
	now = now.Add(groups.StaleAfter + time.Second)
	if got, fresh := reader.Members("people@example.com"); fresh || len(got) != 0 {
		t.Errorf("Members(stale people) = (%v, %v), want no stale members", got, fresh)
	}
}

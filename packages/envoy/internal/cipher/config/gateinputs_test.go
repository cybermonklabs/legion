package config_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/groups"
)

func gateEnv() map[string]string {
	return map[string]string{
		"BROKER_DATABASE_URL":        "postgres://example",
		"BROKER_SECRETS_PREFIX":      "example/agent-secrets/",
		"BROKER_SECRETS_STORE":       "memory",
		"BROKER_MEMORY_SECRETS_FILE": "/not-mounted/memory.json",
	}
}

func TestLoadGateInputsReadsOnlyGateSettings(t *testing.T) {
	values := gateEnv()
	maps.Copy(values, map[string]string{
		"BROKER_PROFILES_FILE":             "/not-mounted/profiles.json",
		"BROKER_VM_SERVICES":               "vm-worker=fixture-reader@fixture-project.iam.gserviceaccount.com",
		"BROKER_SERVICES":                  "worker=system:serviceaccount:example:worker",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE": "/not-mounted/signin-client",
		"BROKER_NATS_URLS":                 "nats://not-present.example:4222",
		"BROKER_NATS_SEED_FILE":            "/not-mounted/nats-seed",
	})
	allowed := append(config.PolicySettings(),
		"BROKER_DATABASE_URL", "BROKER_PROFILES_FILE", "BROKER_KMS_APP_SECRETS", "BROKER_DIRECTORY_ACCOUNT",
		"BROKER_DIRECTORY_URL", "BROKER_SIGNIN_DOMAIN", "BROKER_POLICY_GATE_PERSONS", "BROKER_PERSON_ROSTER_GROUPS",
		"BROKER_API_ACCOUNTS", "BROKER_GITHUB_APP_OPERATIONS", "BROKER_GITHUB_APP_REPOSITORIES",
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
	if in.Database.DatabaseURL != "postgres://example" || in.ProfilesFile != "/not-mounted/profiles.json" || in.Persons != "directory" {
		t.Errorf("database URL, profiles, persons = (%q, %q, %q), want the configured paths and default directory mode", in.Database.DatabaseURL, in.ProfilesFile, in.Persons)
	}
}

func TestGateStoreOpenConfigReadsRuntimeSettingsSeparately(t *testing.T) {
	values := map[string]string{
		"BROKER_DATABASE_URL":      "postgres://example",
		"BROKER_SECRETS_STORE":     "onepassword",
		"BROKER_SECRETS_PREFIX":    "example-",
		"BROKER_ONEPASSWORD_VAULT": "abcdefghijklmnopqrstuvwxyz",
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
	values := gateEnv()
	maps.Copy(values, map[string]string{
		"BROKER_KMS_APP_SECRETS":             "github.widget=" + version,
		"BROKER_DIRECTORY_ACCOUNT":           " reader@fixture-project.iam.gserviceaccount.com ",
		"BROKER_DIRECTORY_URL":               " http://127.0.0.1:12345/// ",
		"BROKER_SIGNIN_DOMAIN":               " example.com ",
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
	if in.DirectoryAccount != "reader@fixture-project.iam.gserviceaccount.com" || in.DirectoryURL != "http://127.0.0.1:12345" || in.SignInDomain != "example.com" || in.Persons != "group:people@example.com" {
		t.Errorf("directory = (%q, %q, %q), persons = %q", in.DirectoryAccount, in.DirectoryURL, in.SignInDomain, in.Persons)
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
			values := gateEnv()
			values[tc.key] = tc.value
			if _, err := config.LoadGateInputs(func(key string) string { return values[key] }); err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Errorf("LoadGateInputs with %s = %v, want refusal naming the setting", tc.value, err)
			}
		})
	}
}

func TestGatePersonsRejectsRecordsWithADirectory(t *testing.T) {
	const account = "reader@fixture-project.iam.gserviceaccount.com"
	if err := config.ValidateGatePersons("records", account); err == nil || !strings.Contains(err.Error(), "BROKER_DIRECTORY_ACCOUNT") {
		t.Errorf("records with a directory = %v, want refusal naming the account setting", err)
	}
	for _, mode := range []string{"directory", "group:people@example.com"} {
		if err := config.ValidateGatePersons(mode, account); err != nil {
			t.Errorf("%s with a directory: %v", mode, err)
		}
	}
	if err := config.ValidateGatePersons("records", ""); err != nil {
		t.Errorf("records without a directory: %v", err)
	}
}

func TestDirectoryPersonsReadsTheBasicProjectionWithItsOwnScope(t *testing.T) {
	const account = "reader@fixture-project.iam.gserviceaccount.com"
	const scope = "https://www.googleapis.com/auth/admin.directory.user.readonly"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/projects/-/serviceAccounts/" + account + ":generateAccessToken":
			var body struct{ Scope []string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !slices.Equal(body.Scope, []string{scope}) || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer fixture-own" {
				t.Errorf("mint request = (%s, %s, %v, %v), want the reader token with the users-only scope", r.Method, r.Header.Get("Authorization"), body.Scope, err)
				http.Error(w, "wrong mint input", http.StatusBadRequest)
				return
			}
			fmt.Fprintf(w, `{"accessToken":"fixture-users","expireTime":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "/admin/directory/v1/users":
			q := r.URL.Query()
			if r.Method != http.MethodGet || q.Get("domain") != "example.com" || q.Get("projection") != "basic" || r.Header.Get("Authorization") != "Bearer fixture-users" {
				t.Errorf("users request = (%s, %v, %s), want a basic read of example.com using the reader token", r.Method, q, r.Header.Get("Authorization"))
				http.Error(w, "wrong users input", http.StatusBadRequest)
				return
			}
			switch q.Get("pageToken") {
			case "":
				io.WriteString(w, `{"kind":"admin#directory#users","users":[{"primaryEmail":"Zoe@Example.com"},{"primaryEmail":"held@example.com","suspended":true}],"nextPageToken":"next+/="}`)
			case "next+/=":
				io.WriteString(w, `{"kind":"admin#directory#users","users":[{"primaryEmail":"ada@example.com"},{"primaryEmail":"zoe@example.com"}]}`)
			default:
				http.Error(w, "wrong page", http.StatusBadRequest)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	reader := groups.Reader{
		BaseURL: server.URL,
		Domain:  "example.com",
		HTTP:    server.Client(),
		Source:  oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "wrong-group-token"}),
		PersonsSource: groups.NewTokenSource(groups.TokenOptions{
			Account: account, Scopes: []string{groups.PersonsScope}, IAMCredentialsURL: server.URL, HTTP: server.Client(),
			Default: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fixture-own"}),
		}),
	}
	got, err := reader.Persons(t.Context())
	if err != nil || !slices.Equal(got, []string{"ada@example.com", "zoe@example.com"}) {
		t.Fatalf("Persons = (%v, %v), want the unique active primary emails from both pages", got, err)
	}
}

func TestDirectoryPersonsDiscardsAnIncompleteList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pageToken") == "" {
			io.WriteString(w, `{"users":[{"primaryEmail":"ada@example.com"}],"nextPageToken":"next"}`)
			return
		}
		http.Error(w, "directory page unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	reader := groups.Reader{
		BaseURL: server.URL, Domain: "example.com", HTTP: server.Client(),
		PersonsSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fixture-users"}),
	}
	if got, err := reader.Persons(t.Context()); len(got) != 0 || err == nil {
		t.Errorf("Persons = (%v, %v), want an error and no partial roster", got, err)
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

package oauthwire_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

var storedClaims = []string{
	"session", "person", "service", "machine", "project_scope", "projects", "project",
	"account_issuer", "account_subject", "credential_created_at", "as_of", "held_for", "ci",
	"credential_id", "operator", "record_id", "host", "dispatch_scopes", "act",
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	"introspectors", "person_pod", "sandbox_uid", "instance", "prior_registration",
	"owner", "binding_generation", "legion_owner",
	"envoy_path", "envoy_path_problem", "envoy_paths", "envoy_member",
	"person_signin_id", "session_registration",
=======
	"introspectors", "person_pod", "sandbox_uid", "agent_enrolled",
	"actor_uid", "owner", "binding_generation", "legion_owner",
	"envoy_path", "envoy_path_problem", "envoy_paths",
	"person_signin_id", "session_registration", "binding_id",
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
}

type claimRow struct {
	name   string
	claims []string
	typed  oauthwire.Claims
	stored string
}

var exampleRun = oauthwire.CIRun{
	Repository: "example-org/example-repo", WorkflowRef: "example-org/example-repo/.github/workflows/ci-results.yaml@refs/heads/main",
	JobWorkflowSHA: "89abcdef0123456789abcdef0123456789abcdef", Ref: "refs/heads/topic", SHA: "0123456789abcdef0123456789abcdef01234567",
	EventName: "push", RunID: "7", RunAttempt: "1", RunnerEnvironment: "github-hosted", CheckRunID: "97",
}

func claimRows() []claimRow {
	personScopes, noScopes := []string{oauthwire.ScopePerson}, []string{}
	return []claimRow{{
		name:   "an exchanged named token, its one project also under the legacy claim",
		claims: []string{"session", "person", "service", "project_scope", "projects", "project"},
		typed: oauthwire.Claims{Session: "implementer-g1", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopeNamed,
			Projects: []string{"ACME"}, LegacyProject: "ACME"},
		stored: `{"session":"implementer-g1","person":"ada@example.com","service":"","project_scope":"named","projects":"ACME","project":"ACME"}`,
	}, {
		name:   "a token with an owner and generation",
		claims: []string{"owner", "binding_generation"},
		typed: oauthwire.Claims{Session: "example-session", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopeNamed,
			Projects: []string{"ACME"}, LegacyProject: "ACME", Owner: "example-owner", BindingGeneration: 3},
		stored: `{"session":"example-session","person":"ada@example.com","service":"","project_scope":"named","projects":"ACME","project":"ACME","owner":"example-owner","binding_generation":3}`,
	}, {
		name:   "a Legion role's token: its owner stands apart from an actor's",
		claims: []string{"legion_owner"},
		typed: oauthwire.Claims{Session: "legion-acme-acme-1-implementer", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopeNamed,
			Projects: []string{"ACME"}, LegacyProject: "ACME", LegionOwner: "legion-acme"},
		stored: legionRoleStored,
	}, {
		name:   "a read entry's token: an empty person and an empty list are held, not missing",
		claims: []string{"person", "service", "projects"},
		typed: oauthwire.Claims{Session: "reader-1", Service: "example-reader", ProjectScope: oauthwire.ProjectScopeNone,
			Projects: []string{}},
		stored: `{"session":"reader-1","person":"","service":"example-reader","project_scope":"none","projects":""}`,
	}, {
		name:   "a person's sign-in on a machine: the machine, the account, the credential's creation time and the act claim",
		claims: []string{"machine", "account_issuer", "account_subject", "credential_created_at", "credential_id", "act"},
		typed: oauthwire.Claims{Session: "ada-box-1", Person: "ada@example.com", Machine: "example-fleet@example-project.iam.gserviceaccount.com",
			ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{"ACME", "BETA"},
			AccountIssuer: "https://accounts.google.com", AccountSubject: "109000000000000000001", CredentialCreatedAt: 1794900000,
			CredentialID: "11111111-2222-4333-8444-555555555555", Act: &oauthwire.Actor{Subject: "109000000000000000002", Act: &oauthwire.Actor{Subject: "prior-actor"}}},
		stored: `{"session":"ada-box-1","person":"ada@example.com","service":"","machine":"example-fleet@example-project.iam.gserviceaccount.com",` +
			`"project_scope":"person","projects":"ACME BETA","account_issuer":"https://accounts.google.com","account_subject":"109000000000000000001",` +
			`"credential_created_at":1794900000,"credential_id":"11111111-2222-4333-8444-555555555555",` +
			`"act":{"sub":"109000000000000000002","act":{"sub":"prior-actor"}}}`,
	}, {
		name:   "a token narrowed to reading at a cut",
		claims: []string{"as_of"},
		typed: oauthwire.Claims{Session: "ada-read", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopeReadPerson,
			Projects: []string{}, AsOf: "2026-11-18T09:30:00.123456Z"},
		stored: `{"session":"ada-read","person":"ada@example.com","service":"","project_scope":"read-person","projects":"","as_of":"2026-11-18T09:30:00.123456Z"}`,
	}, {
		name:   "an agent box's token traded under its person's session name: the person it is held to",
		claims: []string{"held_for"},
		typed: oauthwire.Claims{Session: "ada-box-1", Service: "example-fleet@example-project.iam.gserviceaccount.com",
			ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{}, HeldFor: "ada@example.com"},
		stored: `{"session":"ada-box-1","person":"","service":"example-fleet@example-project.iam.gserviceaccount.com",` +
			`"project_scope":"person","projects":"","held_for":"ada@example.com"}`,
	}, {
		name:   "a result entry's run",
		claims: []string{"ci"},
		typed: oauthwire.Claims{Session: "ci-results:example-org/example-repo/.github/workflows/ci-results.yaml", Person: "ada@example.com",
			ProjectScope: oauthwire.ProjectScopeResults, Projects: []string{"ACME"}, CI: &exampleRun},
		stored: `{"session":"ci-results:example-org/example-repo/.github/workflows/ci-results.yaml","person":"ada@example.com","service":"",` +
			`"project_scope":"results","projects":"ACME","ci":{"repository":"example-org/example-repo",` +
			`"workflow_ref":"example-org/example-repo/.github/workflows/ci-results.yaml@refs/heads/main",` +
			`"job_workflow_sha":"89abcdef0123456789abcdef0123456789abcdef","ref":"refs/heads/topic",` +
			`"sha":"0123456789abcdef0123456789abcdef01234567","event_name":"push","run_id":"7","run_attempt":"1",` +
			`"runner_environment":"github-hosted","check_run_id":"97"}}`,
	}, {
		name:   "a machine login's approval: no exchange decided it, so session, person, service and projects are missing",
		claims: []string{"credential_id", "operator", "record_id", "host"},
		typed: oauthwire.Claims{CredentialID: "11111111-2222-4333-8444-555555555555", Operator: "ada@example.com",
			RecordID: "22222222-3333-4444-8555-666666666666", Host: "example-host"},
		stored: `{"credential_id":"11111111-2222-4333-8444-555555555555","operator":"ada@example.com",` +
			`"record_id":"22222222-3333-4444-8555-666666666666","host":"example-host"}`,
	}, {
		name:   "a Dispatch sign-in's approval: its approved scopes",
		claims: []string{"dispatch_scopes"},
		typed: oauthwire.Claims{CredentialID: "11111111-2222-4333-8444-555555555555", Operator: "ada@example.com",
			RecordID: "22222222-3333-4444-8555-666666666666", Host: "example-host", DispatchScopes: &personScopes},
		stored: `{"credential_id":"11111111-2222-4333-8444-555555555555","operator":"ada@example.com",` +
			`"record_id":"22222222-3333-4444-8555-666666666666","host":"example-host","dispatch_scopes":["person"]}`,
	}, {
		name:   "a Dispatch sign-in approved with no scope: an empty list is held, not missing",
		claims: []string{"dispatch_scopes"},
		typed: oauthwire.Claims{CredentialID: "11111111-2222-4333-8444-555555555555", Operator: "ada@example.com",
			RecordID: "22222222-3333-4444-8555-666666666666", Host: "example-host", DispatchScopes: &noScopes},
		stored: `{"credential_id":"11111111-2222-4333-8444-555555555555","operator":"ada@example.com",` +
			`"record_id":"22222222-3333-4444-8555-666666666666","host":"example-host","dispatch_scopes":[]}`,
	}, {
		name:   "an approval whose operator and host are empty: both are held beside the record",
		claims: []string{"operator", "host"},
		typed:  oauthwire.Claims{RecordID: "22222222-3333-4444-8555-666666666666"},
		stored: `{"record_id":"22222222-3333-4444-8555-666666666666","operator":"","host":""}`,
	}, {
		name:   "a sign-in's token traded from its approval: the login's claims carried beside the exchange's",
		claims: []string{"session", "person", "service", "project_scope", "projects", "credential_id", "operator", "record_id", "host", "dispatch_scopes"},
		typed: oauthwire.Claims{Session: "ada-signin", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopeConsented,
			Projects: []string{}, AccountIssuer: "https://accounts.google.com", AccountSubject: "109000000000000000001",
			CredentialCreatedAt: 1794900000, CredentialID: "11111111-2222-4333-8444-555555555555", Operator: "ada@example.com",
			RecordID: "22222222-3333-4444-8555-666666666666", Host: "example-host", DispatchScopes: &personScopes},
		stored: `{"session":"ada-signin","person":"ada@example.com","service":"","project_scope":"consented","projects":"",` +
			`"account_issuer":"https://accounts.google.com","account_subject":"109000000000000000001","credential_created_at":1794900000,` +
			`"credential_id":"11111111-2222-4333-8444-555555555555","operator":"ada@example.com",` +
			`"record_id":"22222222-3333-4444-8555-666666666666","host":"example-host","dispatch_scopes":["person"]}`,
	}, {
		name:   "a token bound to two listed introspectors",
		claims: []string{"introspectors"},
		typed:  oauthwire.Claims{Introspectors: []string{"kubernetes:system:serviceaccount:example:dispatch", "google:dispatch@example.com"}},
		stored: `{"introspectors":"kubernetes:system:serviceaccount:example:dispatch google:dispatch@example.com"}`,
	}, {
		name:   "a person's pod token is distinct from the person's own decision",
		claims: []string{"person_pod"},
		typed:  oauthwire.Claims{Person: "ada@example.com", PersonPod: true},
		stored: `{"person":"ada@example.com","person_pod":true}`,
	}, {
		name:   "a person's pod token attested to its controller Sandbox",
		claims: []string{"person_pod", "sandbox_uid"},
		typed:  oauthwire.Claims{Person: "ada@example.com", PersonPod: true, SandboxUID: "sandbox-uid-1"},
		stored: `{"person":"ada@example.com","person_pod":true,"sandbox_uid":"sandbox-uid-1"}`,
	}, {
		name:   "an OIDC issuer's token for the session registered for its instance",
		claims: []string{"instance"},
		typed:  oauthwire.Claims{Person: "ada@example.com", Instance: "019a0000-1234-7000-8000-000000000001"},
		stored: `{"person":"ada@example.com","instance":"019a0000-1234-7000-8000-000000000001"}`,
	}, {
		name:   "an attested pod's write token names the legacy registration it may replace",
		claims: []string{"prior_registration"},
		typed: oauthwire.Claims{Person: "ada@example.com", PersonPod: true, SandboxUID: "sandbox-uid-1",
			PriorRegistration: &oauthwire.PriorRegistration{Principal: "service:system:serviceaccount:example:legacy", KeyThumbprint: "old-key"}},
		stored: `{"person":"ada@example.com","person_pod":true,"sandbox_uid":"sandbox-uid-1",` +
			`"prior_registration":{"principal":"service:system:serviceaccount:example:legacy","key_thumbprint":"old-key"}}`,
	}, {
		name:   "a session's told path with its problem, and what its program can run",
		claims: []string{"envoy_path", "envoy_path_problem", "envoy_paths"},
		typed:  oauthwire.Claims{Session: "ada-box-1", Path: "native", PathProblem: "program_too_old", Programs: []string{"legacy"}},
		stored: `{"session":"ada-box-1","envoy_path":"native","envoy_path_problem":"program_too_old","envoy_paths":"legacy"}`,
	}, {
		name:   "a program that can run both paths, told only that its path could not be read",
		claims: []string{"envoy_path_problem", "envoy_paths"},
		typed:  oauthwire.Claims{Session: "ada-box-1", PathProblem: "try_again", Programs: []string{"legacy", "native"}},
		stored: `{"session":"ada-box-1","envoy_path_problem":"try_again","envoy_paths":"legacy native"}`,
	}, {
		name:   "a path word of a later broker, which this one keeps as it is",
		claims: []string{"envoy_path"},
		typed:  oauthwire.Claims{Session: "ada-box-1", Path: "example-later-path"},
		stored: `{"session":"ada-box-1","envoy_path":"example-later-path"}`,
	}, {
		name:   "the token of a program that knows the word member, and of a person who is limited",
		claims: []string{"envoy_member"},
		typed: oauthwire.Claims{Session: "ada-box-1", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopePerson,
			Projects: []string{}, Member: "limited"},
		stored: `{"session":"ada-box-1","person":"ada@example.com","service":"","project_scope":"person","projects":"","envoy_member":"limited"}`,
	}, {
		name:   "the records a token's right rests on beside its credential",
		claims: []string{"person_signin_id", "session_registration"},
		typed: oauthwire.Claims{Session: "ada-box-1", PersonSignInID: "33333333-4444-4555-8666-777777777777",
			Registration: `["pod","pod-uid-1","implementer-g1"]`},
		stored: `{"session":"ada-box-1","person_signin_id":"33333333-4444-4555-8666-777777777777",` +
			`"session_registration":"[\"pod\",\"pod-uid-1\",\"implementer-g1\"]"}`,
	}, {
		name:   "the broker attests to an enrolled session",
		claims: []string{"agent_enrolled"},
		typed:  oauthwire.Claims{Session: "enrolled-session", AgentEnrolled: true},
		stored: `{"session":"enrolled-session","agent_enrolled":true}`,
	}, {
		name:   "a session holding no claim",
		typed:  oauthwire.Claims{},
		stored: `{}`,
	}}
}

const legionRoleStored = `{"session":"legion-acme-acme-1-implementer","person":"ada@example.com","service":"","project_scope":"named","projects":"ACME","project":"ACME","legion_owner":"legion-acme"}`

func TestAReaderWithoutTheLegionOwnerClaimTakesALegionRolesToken(t *testing.T) {
	t.Parallel()
	stored := decodeObject(t, []byte(legionRoleStored))
	read, err := oauthwire.ReadClaims(stored)
	if err != nil || read.Session != "legion-acme-acme-1-implementer" || !slices.Equal(read.Projects, []string{"ACME"}) || read.Owner != "" {
		t.Fatalf("ReadClaims = %+v, %v, want the role's token with no actor's owner", read, err)
	}
	stored["owner"] = stored["legion_owner"]
	delete(stored, "legion_owner")
	var malformed *oauthwire.ClaimsError
	if _, err := oauthwire.ReadClaims(stored); !errors.As(err, &malformed) || !malformed.Names("binding_generation") {
		t.Errorf("ReadClaims of the same owner under an actor's key = %v, want it malformed: an actor's owner needs its generation", err)
	}
}

func TestEveryClaimFieldHasARoundTripRow(t *testing.T) {
	var tags []string
	fields := reflect.TypeFor[oauthwire.Claims]()
	for i := range fields.NumField() {
		tag, _, _ := strings.Cut(fields.Field(i).Tag.Get("json"), ",")
		if tag == "" || tag == "-" {
			t.Errorf("Claims.%s has no stored key in its json tag", fields.Field(i).Name)
			continue
		}
		tags = append(tags, tag)
	}
	if want := slices.Sorted(slices.Values(storedClaims)); !slices.Equal(slices.Sorted(slices.Values(tags)), want) {
		t.Fatalf("Claims' serialized fields are %v, want %v", slices.Sorted(slices.Values(tags)), want)
	}
	covered := map[string]bool{}
	for _, row := range claimRows() {
		for _, claim := range row.claims {
			covered[claim] = true
		}
		t.Run(row.name, func(t *testing.T) {
			written := row.typed.Extra()
			raw, err := json.Marshal(written)
			if err != nil {
				t.Fatalf("encode the written claims: %v", err)
			}
			stored := decodeObject(t, raw)
			if want := decodeObject(t, []byte(row.stored)); !reflect.DeepEqual(stored, want) {
				t.Fatalf("the writer stores %s, want %s", raw, row.stored)
			}
			for _, claim := range row.claims {
				if _, held := stored[claim]; !held {
					t.Errorf("the stored claims %s hold no %s, which this row is there to show", raw, claim)
				}
			}
			read, err := oauthwire.ReadClaims(stored)
			if err != nil || !reflect.DeepEqual(read, row.typed) {
				t.Errorf("the stored claims read back as %#v, %v; want %#v", read, err, row.typed)
			}
			if inMemory, err := oauthwire.ReadClaims(written); err != nil || !reflect.DeepEqual(inMemory, row.typed) {
				t.Errorf("the writer's own map reads back as %#v, %v; want %#v", inMemory, err, row.typed)
			}
			encoded, err := json.Marshal(row.typed)
			if err != nil || !reflect.DeepEqual(decodeObject(t, encoded), stored) {
				t.Errorf("Claims encodes as %s (%v), want its stored object %s", encoded, err, raw)
			}
			var decoded oauthwire.Claims
			if err := json.Unmarshal(encoded, &decoded); err != nil || !reflect.DeepEqual(decoded, row.typed) {
				t.Errorf("Claims decodes as %#v, %v; want %#v", decoded, err, row.typed)
			}
		})
	}
	for _, claim := range storedClaims {
		if !covered[claim] {
			t.Errorf("the claim %s has no round-trip row", claim)
		}
	}
	if read, err := oauthwire.ReadClaims(map[string]any{"projects": nil, "dispatch_scopes": nil, "session": nil}); err != nil ||
		read.Projects != nil || read.DispatchScopes != nil || read.Session != "" {
		t.Errorf("claims stored as JSON null read as %#v, %v; want each missing", read, err)
	}
	for _, bad := range malformedClaims() {
		t.Run("malformed "+bad.claim+": "+bad.why, func(t *testing.T) {
			stored := map[string]any{"session": "kept-session", bad.claim: bad.value}
			if bad.claim == "session" {
				stored = map[string]any{bad.claim: bad.value}
			}
			read, err := oauthwire.ReadClaims(stored)
			var malformed *oauthwire.ClaimsError
			if !errors.As(err, &malformed) || !malformed.Names(bad.claim) || !strings.Contains(err.Error(), bad.claim) {
				t.Fatalf("ReadClaims of %s stored as %#v = %v, want it refused by name", bad.claim, bad.value, err)
			}
			if bad.claim != "session" && read.Session != "kept-session" {
				t.Errorf("beside a malformed %s, the session read as %q, want the claims that read kept", bad.claim, read.Session)
			}
		})
	}
}

type malformedClaim struct {
	claim, why string
	value      any
}

func malformedClaims() []malformedClaim {
	return []malformedClaim{
		{"session", "a number", 7.0},
		{"person", "a Boolean", true},
		{"service", "a list", []any{}},
		{"machine", "a number", 1.0},
		{"project_scope", "an object", map[string]any{}},
		{"projects", "a list, the shape a list-valued writer would store", []any{"ACME"}},
		{"projects", "a string that is no list of projects", "bad/project"},
		{"project", "a number", 1.0},
		{"account_issuer", "a number", 1.0},
		{"account_subject", "a Boolean", false},
		{"credential_created_at", "a string", "1794900000"},
		{"credential_created_at", "a fraction", 1.5},
		{"as_of", "a number", 1.0},
		{"held_for", "a number", 1.0},
		{"ci", "a string", "not a run"},
		{"credential_id", "a number", 7.0},
		{"operator", "a number", 1.0},
		{"record_id", "a number", 1.0},
		{"host", "a number", 1.0},
		{"dispatch_scopes", "a string", "person"},
		{"dispatch_scopes", "a list holding a number", []any{1.0}},
		{"act", "a string", "not an actor"},
		{"act", "an object naming its sub as a number", map[string]any{"sub": 1.0}},
		{"act", "an object naming a key no act claim holds", map[string]any{"iss": "https://issuer.example"}},
		{"introspectors", "a list rather than joined names", []any{"kubernetes:system:serviceaccount:example:dispatch"}},
		{"introspectors", "a JSON null, which no writer stores and a bound row must not read past", nil},
		{"person_pod", "a string rather than a Boolean", "true"},
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
=======
		{"agent_enrolled", "a string rather than a Boolean", "true"},
		{"actor_uid", "a number", 1.0},
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
		{"owner", "a list", []any{"example-session"}},
		{"legion_owner", "a number", 1.0},
		{"binding_generation", "a fraction", 1.5},
		{"prior_registration", "a string rather than an object", `{"principal":"service:x","key_thumbprint":"k"}`},
		{"prior_registration", "an object with no key", map[string]any{"principal": "service:x"}},
		{"prior_registration", "an object with an empty principal", map[string]any{"principal": "", "key_thumbprint": "k"}},
		{"prior_registration", "an object with a member no prior registration holds", map[string]any{"principal": "service:x", "key_thumbprint": "k", "sandbox_uid": "forged"}},
		{"envoy_path", "a number", 1.0},
		{"envoy_path_problem", "a Boolean", true},
		{"envoy_paths", "a list rather than joined words", []any{"legacy"}},
		{"envoy_member", "a Boolean", true},
		{"person_signin_id", "a number", 1.0},
		{"session_registration", "a list", []any{"pod-uid-1"}},
	}
}

func decodeObject(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return object
}

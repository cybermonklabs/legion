package google_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
)

const (
	project         = "ACME"
	person          = "ada@example.com"
	machineSession  = "example-fleet-1"
	pinnedAccount   = "example-fleet@example-project.iam.gserviceaccount.com"
	poolAccount     = "example-pool@example-project.iam.gserviceaccount.com"
	fixedAccount    = "example-fixed@example-project.iam.gserviceaccount.com"
	strangerAccount = "example-stranger@example-project.iam.gserviceaccount.com"
	cloudProject    = "example-project"
	instanceID      = "1234567890"
	pinnedUniqueID  = "100000000000000000010"
	poolUniqueID    = "100000000000000000011"
	fixedUniqueID   = "100000000000000000012"
	instanceName    = "example-vm-7"
	pinnedService   = "example-fleet"
	poolService     = "example-pool"
	signInDomain    = "example.com"
	otherDomain     = "other.example"
	stranger        = "mallory@other.example"
)

const (
	personPrincipal = "person:" + person
	pinnedPrincipal = "google:" + pinnedAccount
	poolPrincipal   = "google:" + poolAccount
	fixedPrincipal  = "google:" + fixedAccount
)

var machines = []google.GoogleEntry{
	{Account: pinnedAccount, UniqueID: pinnedUniqueID, Service: pinnedService, CloudProject: cloudProject, InstanceID: instanceID, Project: project, Person: person},
	{Account: poolAccount, UniqueID: poolUniqueID, Service: poolService},
	{Account: fixedAccount, UniqueID: fixedUniqueID, Service: poolService, Session: machineSession},
}

func listed(t *testing.T) *google.Provider {
	t.Helper()
	p, err := google.New(google.Config{Machines: machines, SignInDomain: signInDomain})
	if err != nil {
		t.Fatalf("google.New: %v", err)
	}
	return p
}

func build(entries []google.GoogleEntry) (*identity.Registry, error) {
	p, err := google.New(google.Config{Machines: entries, SignInDomain: signInDomain})
	if err != nil {
		return nil, err
	}
	return identity.NewRegistry([]identity.Provider{p}, nil)
}

func machine(p *google.Provider, token map[string]any, session string, projects []string) (exchange.Claims, error) {
	return p.Decide(identity.Trade{TokenType: google.SubjectTokenType, Subject: token, Session: session, Projects: projects})
}

func signIn(p *google.Provider, token, actor map[string]any, session string, projects []string) (exchange.Claims, error) {
	return p.Decide(identity.Trade{TokenType: google.PersonTokenType, Subject: token, Actor: actor, Session: session, Projects: projects})
}

func googleToken(account string, verified any, cloud, instance string) map[string]any {
	token := map[string]any{"email": account, "email_verified": verified}
	switch account {
	case pinnedAccount:
		token["sub"] = pinnedUniqueID
	case poolAccount:
		token["sub"] = poolUniqueID
	case fixedAccount:
		token["sub"] = fixedUniqueID
	}
	if instance != "" {
		token["google"] = map[string]any{"compute_engine": map[string]any{
			"project_id":    cloud,
			"zone":          "example-zone-a",
			"instance_name": instance,
			"instance_id":   instanceID,
		}}
	}
	return token
}

func personToken(login string, verified any, domain string) map[string]any {
	token := map[string]any{"sub": "109" + login, "email": login, "email_verified": verified}
	if domain != "" {
		token["hd"] = domain
	}
	return token
}

func TestGoogleRefusesAnotherSubjectForAListedEmail(t *testing.T) {
	const expected, actual = "100000000000000000001", "100000000000000000002"
	cfg, err := google.LoadConfig(getenv(map[string]string{
		"BROKER_GOOGLE_OIDC_AUDIENCE": "https://broker.example.com",
		"BROKER_VM_SERVICES":          poolService + "=" + poolAccount,
		"BROKER_VM_UNIQUE_IDS":        poolAccount + "=" + expected,
	}))
	if err != nil {
		t.Fatal(err)
	}
	p, err := google.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	token := googleToken(poolAccount, true, "", "")
	token["sub"] = expected
	if _, err := machine(p, token, "example-pool-1", nil); err != nil {
		t.Fatalf("listed subject refused: %v", err)
	}
	token["sub"] = actual
	claims, err := machine(p, token, "example-pool-1", nil)
	if err == nil || !strings.Contains(err.Error(), actual) || !strings.Contains(err.Error(), expected) {
		t.Fatalf("changed subject: got %+v, %v; want refusal naming %s and %s", claims, err, actual, expected)
	}
}

func TestGoogleRefusesAnotherInstanceIDWithTheSameName(t *testing.T) {
	const expected, actual = "18446744073709551614", "18446744073709551615"
	const subject = "100000000000000000001"
	cfg, err := google.LoadConfig(getenv(map[string]string{
		"BROKER_GOOGLE_OIDC_AUDIENCE": "https://broker.example.com",
		"BROKER_VM_SERVICES":          pinnedService + "=" + pinnedAccount,
		"BROKER_VM_UNIQUE_IDS":        pinnedAccount + "=" + subject,
		"BROKER_VM_PROJECTS":          pinnedAccount + "=" + cloudProject,
		"BROKER_VM_INSTANCES":         pinnedAccount + "=" + expected,
	}))
	if err != nil {
		t.Fatal(err)
	}
	p, err := google.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Use the pin as the synthetic name, so comparing names cannot distinguish the two tokens.
	token := googleToken(pinnedAccount, true, cloudProject, expected)
	token["sub"] = subject
	compute := token["google"].(map[string]any)["compute_engine"].(map[string]any)
	compute["instance_id"] = expected
	if _, err := machine(p, token, "example-machine", nil); err != nil {
		t.Fatalf("listed instance refused: %v", err)
	}
	compute["instance_id"] = actual
	claims, err := machine(p, token, "example-machine", nil)
	if !errors.Is(err, exchange.ErrMachineNotAllowed) || !strings.Contains(err.Error(), actual) || !strings.Contains(err.Error(), expected) {
		t.Fatalf("changed instance ID: got %+v, %v; want refusal naming %s and %s", claims, err, actual, expected)
	}
}

func TestGoogleRefusesAListedMachineWithoutAConfiguredSubject(t *testing.T) {
	p, err := google.New(google.Config{Machines: []google.GoogleEntry{{Account: poolAccount, Service: poolService}}})
	if err != nil {
		t.Fatal(err)
	}
	token := googleToken(poolAccount, true, "", "")
	token["sub"] = "100000000000000000001"
	if claims, err := machine(p, token, "example-pool-1", nil); err == nil || !strings.Contains(err.Error(), poolAccount) {
		t.Fatalf("unbound account: got %+v, %v; want refusal naming %s", claims, err, poolAccount)
	}
}

func TestGoogleRefusesAnotherSubjectForTheDeviceSignInActor(t *testing.T) {
	const subject = "100000000000000000001"
	cfg, err := google.LoadConfig(getenv(map[string]string{
		"BROKER_GOOGLE_OIDC_AUDIENCE": "https://broker.example.com",
		"BROKER_VM_SERVICES":          poolService + "=" + poolAccount,
		"BROKER_VM_UNIQUE_IDS":        poolAccount + "=" + subject,
	}))
	if err != nil {
		t.Fatal(err)
	}
	cfg.SignInDomain = signInDomain
	p, err := google.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	actor := googleToken(poolAccount, true, "", "")
	actor["sub"] = subject
	token := personToken(person, true, signInDomain)
	if _, err := signIn(p, token, actor, "example-box", nil); err != nil {
		t.Fatalf("listed actor refused: %v", err)
	}
	actor["sub"] = "100000000000000000002"
	if claims, err := signIn(p, token, actor, "example-box", nil); err == nil {
		t.Fatalf("changed actor subject admitted: %+v", claims)
	}
}

func TestGoogleRefusesDeviceSignInWithoutAnActorID(t *testing.T) {
	const subject = "100000000000000000001"
	for _, tc := range []struct {
		name, ids, sub, refusal string
	}{
		{"matching ID", poolAccount + "=" + subject, subject, ""},
		{"no configured ID", "", subject, "has no Google service account unique ID"},
		{"no token subject", poolAccount + "=" + subject, "", `presented token sub ""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := google.LoadConfig(getenv(map[string]string{
				"BROKER_GOOGLE_OIDC_AUDIENCE":   "https://broker.example.com",
				"BROKER_SIGNIN_DEVICE_AUDIENCE": "example-device-client",
				"BROKER_VM_SERVICES":            poolService + "=" + poolAccount,
				"BROKER_VM_UNIQUE_IDS":          tc.ids,
			}))
			if err != nil {
				t.Fatal(err)
			}
			cfg.SignInDomain = signInDomain
			p, err := google.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			actor := map[string]any{"email": poolAccount, "email_verified": true}
			if tc.sub != "" {
				actor["sub"] = tc.sub
			}
			claims, err := signIn(p, personToken(person, true, signInDomain), actor, "example-box", nil)
			if tc.refusal == "" {
				if err != nil || claims.Person != person || claims.Actor != poolAccount {
					t.Fatalf("matching actor ID: got %+v, %v; want sign-in for %s on %s", claims, err, person, poolAccount)
				}
			} else if !errors.Is(err, exchange.ErrMachineNotAllowed) || !strings.Contains(err.Error(), tc.refusal) {
				t.Fatalf("got %+v, %v; want refusal naming %q", claims, err, tc.refusal)
			}
		})
	}
}

func TestNewSetRefusesAnEntryItCannotServe(t *testing.T) {
	entry := google.GoogleEntry{Account: pinnedAccount, Service: pinnedService}
	withMachine := func(change func(*google.GoogleEntry)) google.GoogleEntry {
		e := entry
		change(&e)
		return e
	}
	for _, c := range []struct {
		name     string
		machines []google.GoogleEntry
		names    string
	}{
		{name: "a Google account that is not an email address",
			machines: []google.GoogleEntry{withMachine(func(e *google.GoogleEntry) { e.Account = "example-fleet" })}, names: "example-fleet"},
		{name: "a Google account written with capitals, which no token carries",
			machines: []google.GoogleEntry{withMachine(func(e *google.GoogleEntry) { e.Account = "Example-Fleet@example-project.iam.gserviceaccount.com" })},
			names:    "google entry 1"},
		{name: "a Google account with no service",
			machines: []google.GoogleEntry{withMachine(func(e *google.GoogleEntry) { e.Service = " " })}, names: pinnedAccount},
		{name: "a machine pinned to a project and no instance ID",
			machines: []google.GoogleEntry{withMachine(func(e *google.GoogleEntry) { e.CloudProject = cloudProject })}, names: pinnedAccount},
		{name: "a machine pinned to an instance ID and no project",
			machines: []google.GoogleEntry{withMachine(func(e *google.GoogleEntry) { e.InstanceID = instanceID })}, names: pinnedAccount},
		{name: "a machine pinned by name instead of by ID",
			machines: []google.GoogleEntry{withMachine(func(e *google.GoogleEntry) { e.CloudProject, e.InstanceID = cloudProject, "example-vm-*" })},
			names:    "example-vm-*"},
		{name: "a machine named a person and no project",
			machines: []google.GoogleEntry{withMachine(func(e *google.GoogleEntry) { e.Person = person })}, names: pinnedAccount},
		{name: "a machine named a project and no person",
			machines: []google.GoogleEntry{withMachine(func(e *google.GoogleEntry) { e.Project = project })}, names: pinnedAccount},
		{name: "a machine whose fixed session carries whitespace",
			machines: []google.GoogleEntry{withMachine(func(e *google.GoogleEntry) { e.Session = "example fleet" })}, names: pinnedAccount},
		{name: "the same Google account twice",
			machines: []google.GoogleEntry{entry, withMachine(func(e *google.GoogleEntry) { e.Service = poolService })}, names: "google entry 2"},
		{name: "a session name two machines fix",
			machines: []google.GoogleEntry{
				withMachine(func(e *google.GoogleEntry) { e.Session = machineSession }),
				{Account: fixedAccount, Service: poolService, Session: machineSession},
			}, names: "google entry 1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, err := build(c.machines)
			if err == nil {
				t.Fatalf("NewSet(%s) = %v, want a refusal", c.name, set)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("NewSet(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

func TestGoogleAnswersTheListedMachine(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
		want    exchange.Claims
	}{
		{name: "a pinned machine of the project with the listed instance ID",
			token: googleToken(pinnedAccount, true, cloudProject, instanceName), session: "example-machine",
			want: exchange.Claims{Session: "example-machine", Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: pinnedPrincipal, Fleet: pinnedService}},
		{name: "the same instance ID does not depend on the token's instance name",
			token: googleToken(pinnedAccount, true, cloudProject, "example-vm-8"), session: "example-other",
			want: exchange.Claims{Session: "example-other", Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: pinnedPrincipal, Fleet: pinnedService}},
		{name: "email_verified as the string Google writes on some of its tokens",
			token: googleToken(pinnedAccount, "true", cloudProject, instanceName), session: "example-machine",
			want: exchange.Claims{Session: "example-machine", Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: pinnedPrincipal, Fleet: pinnedService}},
		{name: "an entry naming no person answers its service and no project",
			token: googleToken(poolAccount, true, "", ""), session: "example-pool-1",
			want: exchange.Claims{Session: "example-pool-1", Service: poolService, Scope: exchange.ProjectScopePerson, Principal: poolPrincipal, Fleet: poolService}},
		{name: "an entry pinning nothing takes a machine that does run on an instance",
			token: googleToken(poolAccount, true, "other-project", "anything"), session: "example-pool-2",
			want: exchange.Claims{Session: "example-pool-2", Service: poolService, Scope: exchange.ProjectScopePerson, Principal: poolPrincipal, Fleet: poolService}},
		{name: "the session the entry fixes, the request naming none",
			token: googleToken(fixedAccount, true, "", ""), session: "",
			want: exchange.Claims{Session: machineSession, Service: poolService, Scope: exchange.ProjectScopePerson, Principal: fixedPrincipal, Fleet: poolService}},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := machine(set, c.token, c.session, nil)
			if err != nil || !reflect.DeepEqual(claims, c.want) {
				t.Fatalf("machine(%s) = %+v, %v; want %+v", c.name, claims, err, c.want)
			}
		})
	}
}

func replacementInstance() map[string]any {
	token := googleToken(pinnedAccount, true, cloudProject, instanceName)
	token["google"].(map[string]any)["compute_engine"].(map[string]any)["instance_id"] = "1234567891"
	return token
}

func TestGoogleRefusesWhatItCannotDecide(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
		want    error
		names   string
	}{
		{name: "a token with no email", token: map[string]any{"email_verified": true}, session: "example-machine",
			want: exchange.ErrClaimMissing, names: "email"},
		{name: "an email that is not a string", token: map[string]any{"email": 7, "email_verified": true}, session: "example-machine",
			want: exchange.ErrClaimMissing, names: "email"},
		{name: "an account no entry lists", token: googleToken(strangerAccount, true, cloudProject, instanceName), session: "example-machine",
			want: exchange.ErrNoEntry, names: strangerAccount},
		{name: "an email Google has not verified", token: googleToken(pinnedAccount, false, cloudProject, instanceName), session: "example-machine",
			want: exchange.ErrEmailNotVerified, names: pinnedAccount},
		{name: "an email_verified of the string false", token: googleToken(pinnedAccount, "false", cloudProject, instanceName), session: "example-machine",
			want: exchange.ErrEmailNotVerified, names: pinnedAccount},
		{name: "a token with no Compute Engine claims against a pinned entry", token: googleToken(pinnedAccount, true, "", ""), session: "example-machine",
			want: exchange.ErrNoComputeEngine, names: pinnedAccount},
		{name: "a token with half a Compute Engine identity against a pinned entry",
			token:   map[string]any{"email": pinnedAccount, "sub": pinnedUniqueID, "email_verified": true, "google": map[string]any{"compute_engine": map[string]any{"project_id": cloudProject}}},
			session: "example-machine", want: exchange.ErrNoComputeEngine, names: pinnedAccount},
		{name: "a machine of another project", token: googleToken(pinnedAccount, true, "other-project", instanceName), session: "example-machine",
			want: exchange.ErrMachineNotAllowed, names: "other-project"},
		{name: "a replacement instance using the same name", token: replacementInstance(), session: "example-machine",
			want: exchange.ErrMachineNotAllowed, names: "1234567891"},
		{name: "no session where the entry fixes none", token: googleToken(pinnedAccount, true, cloudProject, instanceName), session: "",
			want: exchange.ErrSessionRequired, names: pinnedAccount},
		{name: "a session the entry does not fix", token: googleToken(fixedAccount, true, "", ""), session: "example-other",
			want: exchange.ErrSessionMismatch, names: machineSession},
		{name: "a session carrying whitespace", token: googleToken(pinnedAccount, true, cloudProject, instanceName), session: "example machine",
			want: exchange.ErrSessionInvalid, names: pinnedAccount},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := machine(set, c.token, c.session, nil)
			if !errors.Is(err, c.want) {
				t.Fatalf("machine(%s) = %+v, %v; want %v", c.name, claims, err, c.want)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("machine(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

func TestPersonAnswersTheSignedInPersonAndTheMachineActingForThem(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name         string
		token, actor map[string]any
		session      string
		want         exchange.Claims
	}{
		{name: "a person of the domain on a pinned machine",
			token: personToken(person, true, signInDomain), actor: googleToken(pinnedAccount, true, cloudProject, instanceName), session: "example-box-1",
			want: exchange.Claims{Session: "example-box-1", Person: person, Scope: exchange.ProjectScopePerson, Principal: personPrincipal, Actor: pinnedAccount, Fleet: pinnedService}},
		{name: "the same person on a second box of a fleet that names nobody",
			token: personToken(person, true, signInDomain), actor: googleToken(poolAccount, true, "", ""), session: "example-box-2",
			want: exchange.Claims{Session: "example-box-2", Person: person, Scope: exchange.ProjectScopePerson, Principal: personPrincipal, Actor: poolAccount, Fleet: poolService}},
		{name: "an address Google spells with capitals is the lowercase login",
			token: personToken("Ada@example.com", true, signInDomain), actor: googleToken(poolAccount, true, "", ""), session: "example-box-3",
			want: exchange.Claims{Session: "example-box-3", Person: person, Scope: exchange.ProjectScopePerson, Principal: personPrincipal, Actor: poolAccount, Fleet: poolService}},
		{name: "email_verified as the string Google writes on some of its tokens",
			token: personToken(person, "true", signInDomain), actor: googleToken(poolAccount, "true", "", ""), session: "example-box-4",
			want: exchange.Claims{Session: "example-box-4", Person: person, Scope: exchange.ProjectScopePerson, Principal: personPrincipal, Actor: poolAccount, Fleet: poolService}},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := signIn(set, c.token, c.actor, c.session, nil)
			if err != nil || !reflect.DeepEqual(claims, c.want) {
				t.Fatalf("signIn(%s) = %+v, %v; want %+v", c.name, claims, err, c.want)
			}
		})
	}
}

func TestPersonRefusesWhatItCannotDecide(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name         string
		token, actor map[string]any
		session      string
		want         error
		names        string
	}{
		{name: "no actor token at all", token: personToken(person, true, signInDomain), actor: nil, session: "example-box",
			want: exchange.ErrNoActorToken, names: "machine-google-identity"},
		{name: "an actor token naming no account", token: personToken(person, true, signInDomain), actor: map[string]any{"email_verified": true}, session: "example-box",
			want: exchange.ErrClaimMissing, names: "email"},
		{name: "an actor token of an account no entry lists", token: personToken(person, true, signInDomain), actor: googleToken(strangerAccount, true, "", ""), session: "example-box",
			want: exchange.ErrNoEntry, names: strangerAccount},
		{name: "a machine whose own address Google has not verified", token: personToken(person, true, signInDomain), actor: googleToken(pinnedAccount, false, cloudProject, instanceName), session: "example-box",
			want: exchange.ErrEmailNotVerified, names: pinnedAccount},
		{name: "a machine running where its entry does not allow", token: personToken(person, true, signInDomain), actor: googleToken(pinnedAccount, true, "other-project", instanceName), session: "example-box",
			want: exchange.ErrMachineNotAllowed, names: "other-project"},
		{name: "a person's token naming no subject", token: map[string]any{"email": person, "email_verified": true, "hd": signInDomain}, actor: googleToken(poolAccount, true, "", ""), session: "example-box",
			want: exchange.ErrClaimMissing, names: "sub"},
		{name: "a person's token naming no address", token: map[string]any{"sub": "109", "email_verified": true, "hd": signInDomain}, actor: googleToken(poolAccount, true, "", ""), session: "example-box",
			want: exchange.ErrClaimMissing, names: "email"},
		{name: "a person of another Workspace domain", token: personToken(stranger, true, otherDomain), actor: googleToken(poolAccount, true, "", ""), session: "example-box",
			want: exchange.ErrNotInDomain, names: stranger},
		{name: "a person's token carrying no hd at all", token: personToken(person, true, ""), actor: googleToken(poolAccount, true, "", ""), session: "example-box",
			want: exchange.ErrNotInDomain, names: person},
		{name: "a person whose address Google has not verified", token: personToken(person, false, signInDomain), actor: googleToken(poolAccount, true, "", ""), session: "example-box",
			want: exchange.ErrEmailNotVerified, names: person},
		{name: "no session, which no entry fixes for a person", token: personToken(person, true, signInDomain), actor: googleToken(poolAccount, true, "", ""), session: "",
			want: exchange.ErrSessionRequired, names: person},
		{name: "a session carrying whitespace", token: personToken(person, true, signInDomain), actor: googleToken(poolAccount, true, "", ""), session: "example box",
			want: exchange.ErrSessionInvalid, names: person},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := signIn(set, c.token, c.actor, c.session, nil)
			if !errors.Is(err, c.want) {
				t.Fatalf("signIn(%s) = %+v, %v; want %v", c.name, claims, err, c.want)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("signIn(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

func TestAnEmptySignInDomainAdmitsNobody(t *testing.T) {
	set, err := google.New(google.Config{Machines: []google.GoogleEntry{{Account: poolAccount, UniqueID: poolUniqueID, Service: poolService}}})
	if err != nil {
		t.Fatalf("NewSet: %v", err)
	}
	for _, token := range []map[string]any{
		personToken(person, true, signInDomain),
		personToken(person, true, ""),
	} {
		if _, err := signIn(set, token, googleToken(poolAccount, true, "", ""), "example-box", nil); !errors.Is(err, exchange.ErrNotInDomain) {
			t.Errorf("signIn(hd %v) = %v, want %v: an empty configured domain admits nobody", token["hd"], err, exchange.ErrNotInDomain)
		}
	}
}

func TestEachEntryListsItsService(t *testing.T) {
	registry, err := identity.NewRegistry([]identity.Provider{listed(t)}, nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	for _, c := range []struct {
		principal string
		want      exchange.Listing
	}{
		{pinnedPrincipal, exchange.Listing{Where: `google entry 1, "` + pinnedAccount + `"`, Principal: pinnedPrincipal, Person: person, Project: project, Service: pinnedService}},
		{poolPrincipal, exchange.Listing{Where: `google entry 2, "` + poolAccount + `"`, Principal: poolPrincipal, Service: poolService}},
		{fixedPrincipal, exchange.Listing{Where: `google entry 3, "` + fixedAccount + `"`, Principal: fixedPrincipal, Session: machineSession, Service: poolService}},
	} {
		if got, ok := registry.Policy().Listed(c.principal); !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("Listed(%s) = %+v, %t; want %+v", c.principal, got, ok, c.want)
		}
	}
}

package ciphertoken_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roundtrip"
)

const (
	dispatchOrigin = "https://dispatch.test"
	resourcePath   = "/api/v1/sessions"
	accountToken   = "dispatchs-own-projected-service-account-token"
	callerAddress  = "203.0.113.7:51789"
)

type clock struct {
	mu sync.Mutex
	at time.Time
}

func newClock() *clock { return &clock{at: time.Now()} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

type signer struct {
	t      *testing.T
	caller *ciphertokentest.Caller
	jkt    string
}

func newSigner(t *testing.T) *signer {
	t.Helper()
	caller := ciphertokentest.NewCaller(t)
	return &signer{t: t, caller: caller, jkt: caller.JKT()}
}

func (s *signer) request(url, token string) *http.Request {
	s.t.Helper()
	signed := s.caller.Signed(s.t, http.MethodGet, url, token)
	signed.RemoteAddr = callerAddress
	return signed
}

func (s *signer) at(path, token string) *http.Request {
	return s.request(dispatchOrigin+path, token)
}

type rig struct {
	broker   *ciphertokentest.StubBroker
	clock    *clock
	verifier *ciphertoken.Verifier
}

func newRig(t *testing.T, options ...func(*ciphertoken.Options)) *rig {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	tick := newClock()
	opts := ciphertoken.Options{
		BrokerURL: broker.Server.URL,
		Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountTokenFile(t, accountToken)),
		Origins:   []string{dispatchOrigin},
		Replay:    &memoryReplay{},
		Address:   sourceAddress,
		Now:       tick.now,
	}
	for _, option := range options {
		option(&opts)
	}
	verifier, err := ciphertoken.New(opts)
	if err != nil {
		t.Fatalf("ciphertoken.New: %v", err)
	}
	return &rig{broker: broker, clock: tick, verifier: verifier}
}

func liveUntilCaller(verifier *ciphertoken.Verifier) func(context.Context, *http.Request) (ciphertoken.Caller, error) {
	return func(ctx context.Context, r *http.Request) (ciphertoken.Caller, error) {
		caller, _, err := verifier.LiveUntil(ctx, r)
		return caller, err
	}
}

func sourceAddress(r *http.Request) string { return r.RemoteAddr }

func accountTokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the account token file: %v", err)
	}
	return path
}

func liveToken(jkt string, life time.Duration) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      "ses_a1b2c3",
		Person:       "sjawhar",
		ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects:     []string{"INFRA"},
		Scope:        "dispatch.write",
		ExpiresAt:    time.Now().Add(life).Unix(),
		ValidFor:     new(int64(8)),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func machineLoginToken(jkt string, life time.Duration) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:     true,
		Scope:      "machine",
		ExpiresAt:  time.Now().Add(life).Unix(),
		ValidFor:   new(int64(8)),
		ClientID:   "agent-secrets-helper",
		Thumbprint: jkt,
	}
}

func serviceToken(jkt string, life time.Duration) ciphertoken.Introspection {
	answer := liveToken(jkt, life)
	answer.Person, answer.Service = "", "example-fleet"
	answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
	return answer
}

const jobService = "system:serviceaccount:example-jobs:example-job"

func jobToken(jkt string, life time.Duration, scope string, projects ...string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      "ses_job",
		Service:      jobService,
		ProjectScope: scope,
		Projects:     projects,
		ExpiresAt:    time.Now().Add(life).Unix(),
		ValidFor:     new(int64(8)),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func readOnlyToken(jkt string, life time.Duration) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      "ses_reader",
		Service:      "example-reader",
		ProjectScope: ciphertoken.ProjectScopeNone,
		Scope:        ciphertoken.ScopeRead,
		ExpiresAt:    time.Now().Add(life).Unix(),
		ValidFor:     new(int64(8)),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func TestATokenThatIsNoSessionsCredentialIsRefused(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	noOwner := liveToken(caller.jkt, time.Hour)
	noOwner.Person = ""
	anotherClient := liveToken(caller.jkt, time.Hour)
	anotherClient.ClientID = "agent-secrets-helper"
	noScope := liveToken(caller.jkt, time.Hour)
	noScope.ProjectScope = ""
	unknownScope := liveToken(caller.jkt, time.Hour)
	unknownScope.ProjectScope = "organisation"
	personlessNamed := func(service string) ciphertoken.Introspection {
		answer := liveToken(caller.jkt, time.Hour)
		answer.Person, answer.Service, answer.Projects, answer.Scope = "", service, nil, ""
		return answer
	}
	namedFleet := personlessNamed("example-fleet")
	namedPrefixOnly := personlessNamed("system:serviceaccount:")
	namedNoName := personlessNamed("system:serviceaccount:ns")
	namedUpperCase := personlessNamed("system:serviceaccount:NS:Name")
	namedTrailing := personlessNamed("system:serviceaccount:example-ns:example-public===x")
	namedLeading := personlessNamed("xsystem:serviceaccount:example-ns:example-public")
	namedTwo := liveToken(caller.jkt, time.Hour)
	namedTwo.Projects = []string{"INFRA", "PRIV"}
	unsorted := liveToken(caller.jkt, time.Hour)
	unsorted.ProjectScope, unsorted.Projects = ciphertoken.ProjectScopePerson, []string{"PUB", "PRIV"}
	for name, answer := range map[string]ciphertoken.Introspection{
		"a machine login's own token":                  machineLoginToken(caller.jkt, time.Hour),
		"a token naming neither a person nor service":  noOwner,
		"a token of another client":                    anotherClient,
		"a token naming no project scope":              noScope,
		"a token of an unknown project scope":          unknownScope,
		"a named scope naming a fleet and no person":   namedFleet,
		"a named scope naming the bare account prefix": namedPrefixOnly,
		"a named scope naming an account with no name": namedNoName,
		"a named scope naming an upper-case account":   namedUpperCase,
		"a named scope naming an account and more":     namedTrailing,
		"a named scope naming text and an account":     namedLeading,
		"a named scope naming two projects":            namedTwo,
		"a list no exchange mints":                     unsorted,
	} {
		t.Run(name, func(t *testing.T) {
			token := "a-token-that-is-" + strings.ReplaceAll(name, " ", "-")
			rig.broker.Says(token, answer)

			decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
			if !errors.Is(err, ciphertoken.ErrNotASession) {
				t.Fatalf("Verify answered %v, want ErrNotASession", err)
			}
			if !reflect.DeepEqual(decided, ciphertoken.Caller{}) {
				t.Fatalf("Verify = %+v, want no caller at all", decided)
			}
			live, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token))
			if !errors.Is(err, ciphertoken.ErrNotASession) {
				t.Fatalf("LiveUntil answered %v, want ErrNotASession", err)
			}
			if !reflect.DeepEqual(live, ciphertoken.Caller{}) {
				t.Fatalf("LiveUntil = %+v, want no caller at all", live)
			}
		})
	}

	const sound = "a-token-the-exchange-issued"
	rig.broker.Says(sound, liveToken(caller.jkt, time.Hour))
	if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, sound)); err != nil {
		t.Fatalf("a session's own token was refused: %v", err)
	}
}

func TestAConsentedTokenCarriesOnlyReaderSupportedScopes(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	const signIn = "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d11"
	consented := liveToken(caller.jkt, time.Hour)
	consented.ProjectScope, consented.Projects, consented.Scope, consented.SignIn = ciphertoken.ProjectScopeConsented, nil, oauthwire.ScopePerson, signIn
	empty := consented
	empty.Scope = ""
	withP0 := consented
	withP0.Scope = oauthwire.ScopePerson + " " + oauthwire.ScopeP0
	p0Alone := consented
	p0Alone.Scope = oauthwire.ScopeP0
	issueCreate := consented
	issueCreate.Scope = oauthwire.ScopeIssueCreate
	issueCreatePerson := consented
	issueCreatePerson.Scope = oauthwire.ScopeIssueCreate + " " + oauthwire.ScopePerson
	issueCreateP0 := consented
	issueCreateP0.Scope = oauthwire.ScopeIssueCreate + " " + oauthwire.ScopeP0
	settings := consented
	settings.Scope = oauthwire.ScopeSettings
	settingsPerson := consented
	settingsPerson.Scope = oauthwire.ScopePerson + " " + oauthwire.ScopeSettings
	for name, tc := range map[string]struct {
		answer ciphertoken.Introspection
		want   ciphertoken.Caller
	}{
		"person": {consented, ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", ProjectScope: ciphertoken.ProjectScopePerson, Consented: []string{oauthwire.ScopePerson}, SignIn: signIn}},
		"empty":  {empty, ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", ProjectScope: ciphertoken.ProjectScopePerson, Consented: []string{}, SignIn: signIn}},
		"person and p0": {withP0, ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", ProjectScope: ciphertoken.ProjectScopePerson,
			Consented: []string{oauthwire.ScopePerson, oauthwire.ScopeP0}, SignIn: signIn}},
		"p0 alone": {p0Alone, ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", ProjectScope: ciphertoken.ProjectScopePerson, Consented: []string{oauthwire.ScopeP0}, SignIn: signIn}},
		"issue-create alone": {issueCreate, ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", ProjectScope: ciphertoken.ProjectScopePerson,
			Consented: []string{oauthwire.ScopeIssueCreate}, SignIn: signIn}},
		"issue-create and person": {issueCreatePerson, ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", ProjectScope: ciphertoken.ProjectScopePerson,
			Consented: []string{oauthwire.ScopeIssueCreate, oauthwire.ScopePerson}, SignIn: signIn}},
		"issue-create and p0": {issueCreateP0, ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", ProjectScope: ciphertoken.ProjectScopePerson,
			Consented: []string{oauthwire.ScopeIssueCreate, oauthwire.ScopeP0}, SignIn: signIn}},
		"settings alone": {settings, ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", ProjectScope: ciphertoken.ProjectScopePerson,
			Consented: []string{oauthwire.ScopeSettings}, SignIn: signIn}},
		"person and settings": {settingsPerson, ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", ProjectScope: ciphertoken.ProjectScopePerson,
			Consented: []string{oauthwire.ScopePerson, oauthwire.ScopeSettings}, SignIn: signIn}},
	} {
		t.Run(name, func(t *testing.T) {
			token := "consented-" + strings.ReplaceAll(name, " ", "-")
			rig.broker.Says(token, tc.answer)
			got, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
			want := verifiedCaller(tc.want, caller.jkt)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("Verify(%s) = %+v, %v; want %+v", name, got, err, want)
			}
		})
	}

	noPerson := consented
	noPerson.Person, noPerson.Service = "", "example-fleet"
	noSignIn := consented
	noSignIn.SignIn = ""
	read := consented
	read.Scope = oauthwire.ScopePerson + " " + ciphertoken.ScopeRead
	cut := consented
	cut.AsOf = "2026-11-26T08:00:00Z"
	nonConsentable := consented
	nonConsentable.Scope = oauthwire.ScopePerson + " " + oauthwire.ScopeLegionStatus
	twice := consented
	twice.Scope = oauthwire.ScopePerson + " " + oauthwire.ScopePerson
	withRun := consented
	withRun.CI = resultsRun()
	issueCreateTwice := consented
	issueCreateTwice.Scope = oauthwire.ScopeIssueCreate + " " + oauthwire.ScopeIssueCreate
	readIssueCreate := consented
	readIssueCreate.Scope = ciphertoken.ScopeRead + " " + oauthwire.ScopeIssueCreate
	for name, answer := range map[string]ciphertoken.Introspection{
		"without a person":                noPerson,
		"without a sign-in":               noSignIn,
		"with read":                       read,
		"with a cut":                      cut,
		"with a word no sign-in may hold": nonConsentable,
		"with a word named twice":         twice,
		"with a run":                      withRun,
		"with issue-create named twice":   issueCreateTwice,
		"with read and issue-create":      readIssueCreate,
	} {
		t.Run(name, func(t *testing.T) {
			token := "invalid-consented-" + strings.ReplaceAll(name, " ", "-")
			rig.broker.Says(token, answer)
			if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, ciphertoken.ErrNotASession) {
				t.Fatalf("Verify(%s) = %v, want ErrNotASession", name, err)
			}
		})
	}
}

func TestLiveUntilRefusesANamedAnswerItCannotRead(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	tooMany := make([]string, 17)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("P%02d", i)
	}
	for name, projects := range map[string][]string{"two": {"INFRA", "PRIV"}, "sixteen": tooMany[:16], "seventeen": tooMany} {
		answer := liveToken(caller.jkt, time.Hour)
		answer.Projects = projects
		token := "a-named-token-naming-" + name
		rig.broker.Says(token, answer)
		if _, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, ciphertoken.ErrNotASession) {
			t.Errorf("LiveUntil of a named answer naming %s projects = %v, want ErrNotASession", name, err)
		}
		if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, ciphertoken.ErrNotASession) {
			t.Errorf("Verify of a named answer naming %s projects = %v, want ErrNotASession", name, err)
		}
	}
}

func TestANamedAnswerNamingNoProjectIsAPublicSession(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	answer := liveToken(caller.jkt, time.Hour)
	answer.Projects = nil
	const token = "a-public-session-token"
	rig.broker.Says(token, answer)
	want := ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", ProjectScope: ciphertoken.ProjectScopeNamed}
	for name, decide := range map[string]func() (ciphertoken.Caller, error){
		"Verify": func() (ciphertoken.Caller, error) {
			return rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
		},
		"LiveUntil": func() (ciphertoken.Caller, error) {
			return liveUntilCaller(rig.verifier)(t.Context(), caller.at(resourcePath, token))
		},
	} {
		decided, err := decide()
		want := want
		if name == "Verify" {
			want = verifiedCaller(want, caller.jkt)
		}
		if err != nil || !reflect.DeepEqual(decided, want) {
			t.Errorf("%s = %+v, %v; want %+v", name, decided, err, want)
		}
	}
}

func TestANamedAnswerNamingNoPersonIsItsAccount(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-public"
	rig := newRig(t)
	caller := newSigner(t)
	answer := liveToken(caller.jkt, time.Hour)
	answer.Person, answer.Service, answer.Projects, answer.Scope = "", account, nil, ""
	const token = "a-personless-account-token"
	rig.broker.Says(token, answer)
	want := ciphertoken.Caller{Session: "ses_a1b2c3", Service: account, ProjectScope: ciphertoken.ProjectScopeNamed}
	for name, decide := range map[string]func() (ciphertoken.Caller, error){
		"Verify": func() (ciphertoken.Caller, error) {
			return rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
		},
		"LiveUntil": func() (ciphertoken.Caller, error) {
			return liveUntilCaller(rig.verifier)(t.Context(), caller.at(resourcePath, token))
		},
		"SessionCaller": func() (ciphertoken.Caller, error) { return ciphertoken.SessionCaller(answer) },
	} {
		decided, err := decide()
		want := want
		if name == "Verify" {
			want = verifiedCaller(want, caller.jkt)
		}
		if err != nil || !reflect.DeepEqual(decided, want) {
			t.Errorf("%s = %+v, %v; want %+v", name, decided, err, want)
		}
	}
	fixed := answer
	fixed.Session = "example-public-session"
	if decided, err := ciphertoken.SessionCaller(fixed); err != nil || !reflect.DeepEqual(decided, ciphertoken.Caller{Session: fixed.Session, Service: account, ProjectScope: ciphertoken.ProjectScopeNamed}) {
		t.Errorf("SessionCaller of the answer of an entry naming no person that fixes its session = %+v, %v; want that session acting for %s", decided, err, account)
	}
	noService := answer
	noService.Service = ""
	scoped := answer
	scoped.Scope = "person"
	for name, refused := range map[string]ciphertoken.Introspection{"naming no service": noService, "holding the scope person": scoped} {
		if _, err := ciphertoken.SessionCaller(refused); !errors.Is(err, ciphertoken.ErrNotASession) {
			t.Errorf("SessionCaller of a named answer naming no person and %s = %v, want ErrNotASession", name, err)
		}
	}
}

func TestLiveUntilRefusesAServiceAnswerWithProjects(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	answer := serviceToken(caller.jkt, time.Hour)
	answer.Projects = []string{"INFRA"}
	const token = "a-service-token-naming-a-project"
	rig.broker.Says(token, answer)
	if _, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, ciphertoken.ErrNotASession) {
		t.Fatalf("LiveUntil of a service answer naming a project = %v, want ErrNotASession", err)
	}
}

func TestCallerCarriesTheProjects(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	person := liveToken(caller.jkt, time.Hour)
	person.ProjectScope, person.Projects = ciphertoken.ProjectScopePerson, []string{"PRIV", "PUB"}
	for name, c := range map[string]struct {
		answer ciphertoken.Introspection
		want   ciphertoken.Caller
	}{
		"named":  {liveToken(caller.jkt, time.Hour), ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", Projects: []string{"INFRA"}, ProjectScope: ciphertoken.ProjectScopeNamed}},
		"person": {person, ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", Projects: []string{"PRIV", "PUB"}, ProjectScope: ciphertoken.ProjectScopePerson}},
		"job-named": {jobToken(caller.jkt, time.Hour, ciphertoken.ProjectScopeNamed, "ACME"),
			ciphertoken.Caller{Session: "ses_job", Service: jobService, Projects: []string{"ACME"}, ProjectScope: ciphertoken.ProjectScopeNamed}},
		"job-public": {jobToken(caller.jkt, time.Hour, ciphertoken.ProjectScopePublic, "ACME", "PRIV"),
			ciphertoken.Caller{Session: "ses_job", Service: jobService, Projects: []string{"ACME", "PRIV"}, ProjectScope: ciphertoken.ProjectScopePublic}},
	} {
		token := "a-" + name + "-token-with-projects"
		rig.broker.Says(token, c.answer)
		decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
		want := verifiedCaller(c.want, caller.jkt)
		if err != nil || !reflect.DeepEqual(decided, want) {
			t.Errorf("Verify(%s) = %+v, %v; want %+v", name, decided, err, want)
		}
	}
}

func TestATokenNamingAServiceAndNoPersonIsASessionsCredential(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	const token = "a-token-the-exchange-issued-a-machine"
	rig.broker.Says(token, serviceToken(caller.jkt, time.Hour))

	want := ciphertoken.Caller{Session: "ses_a1b2c3", Service: "example-fleet", ProjectScope: ciphertoken.ProjectScopePerson}
	decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
	if err != nil {
		t.Fatalf("Verify refused a token naming a service and no person: %v", err)
	}
	if verified := verifiedCaller(want, caller.jkt); !reflect.DeepEqual(decided, verified) {
		t.Fatalf("Verify = %+v, want %+v", decided, verified)
	}
	live, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token))
	if err != nil || !reflect.DeepEqual(live, want) {
		t.Fatalf("LiveUntil = %+v, %v; want %+v", live, err, want)
	}
}

func TestAReadOnlyTokenIsAcceptedOnlyByAVerifierThatServesOne(t *testing.T) {
	caller := newSigner(t)
	readOnly := readOnlyToken(caller.jkt, time.Hour)
	readOnlyCaller := ciphertoken.Caller{Session: "ses_reader", Service: "example-reader", ProjectScope: ciphertoken.ProjectScopeNone, ReadOnly: true}

	noScope := readOnlyToken(caller.jkt, time.Hour)
	noScope.Scope = ""
	readAndMachine := readOnlyToken(caller.jkt, time.Hour)
	readAndMachine.Scope = "read machine"
	withPerson := readOnlyToken(caller.jkt, time.Hour)
	withPerson.Person = "sjawhar"
	withProject := readOnlyToken(caller.jkt, time.Hour)
	withProject.Projects = []string{"INFRA"}
	noService := readOnlyToken(caller.jkt, time.Hour)
	noService.Service = ""
	namedRead := liveToken(caller.jkt, time.Hour)
	namedRead.Scope = ciphertoken.ScopeRead
	personRead := liveToken(caller.jkt, time.Hour)
	personRead.ProjectScope, personRead.Projects = ciphertoken.ProjectScopePerson, nil
	personRead.Scope = "dispatch.write read"
	named := liveToken(caller.jkt, time.Hour)
	namedCaller := ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", Projects: []string{"INFRA"}, ProjectScope: ciphertoken.ProjectScopeNamed}

	rows := []struct {
		name    string
		answer  ciphertoken.Introspection
		without ciphertoken.Caller
		with    ciphertoken.Caller
	}{
		{name: "the read-only token", answer: readOnly, with: readOnlyCaller},
		{name: "none with no scope", answer: noScope},
		{name: "none with a second scope beside read", answer: readAndMachine},
		{name: "none naming a person", answer: withPerson},
		{name: "none naming a project", answer: withProject},
		{name: "none naming no service", answer: noService},
		{name: "read beside the named scope", answer: namedRead},
		{name: "read among other scopes beside the person scope", answer: personRead},
		{name: "the named scope carrying another scope", answer: named, without: namedCaller, with: namedCaller},
	}
	for _, serves := range []bool{false, true} {
		rig := newRig(t, func(options *ciphertoken.Options) { options.ServesReadOnly = serves })
		verifier := "without the switch"
		if serves {
			verifier = "with the switch"
		}
		for _, row := range rows {
			t.Run(verifier+"/"+row.name, func(t *testing.T) {
				token := "a-token-of-" + strings.ReplaceAll(row.name, " ", "-")
				rig.broker.Says(token, row.answer)
				want := row.without
				if serves {
					want = row.with
				}
				var wantErr error
				if reflect.DeepEqual(want, ciphertoken.Caller{}) {
					wantErr = ciphertoken.ErrNotASession
				}

				decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
				if verified := verifiedCaller(want, caller.jkt); !errors.Is(err, wantErr) || !reflect.DeepEqual(decided, verified) {
					t.Fatalf("Verify = %+v, %v; want %+v, %v", decided, err, verified, wantErr)
				}
				live, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token))
				if !errors.Is(err, wantErr) || !reflect.DeepEqual(live, want) {
					t.Fatalf("LiveUntil = %+v, %v; want %+v, %v", live, err, want, wantErr)
				}
			})
		}
	}
	for _, row := range rows {
		t.Run("SessionCaller/"+row.name, func(t *testing.T) {
			var wantErr error
			if reflect.DeepEqual(row.without, ciphertoken.Caller{}) {
				wantErr = ciphertoken.ErrNotASession
			}
			got, err := ciphertoken.SessionCaller(row.answer)
			if !errors.Is(err, wantErr) || !reflect.DeepEqual(got, row.without) {
				t.Fatalf("SessionCaller = %+v, %v; want %+v, %v", got, err, row.without, wantErr)
			}
		})
	}
}

func TestANarrowedAnswerIsACallerOnlyToAVerifierThatServesReadOnly(t *testing.T) {
	caller := newSigner(t)
	const session = "ses_narrowed"
	answers := ciphertokentest.NarrowedAnswers(t, caller.jkt, session, time.Now().Add(time.Hour).Unix())
	bases := map[string]string{
		oauthwire.ProjectScopeReadNamed:  ciphertoken.ProjectScopeNamed,
		oauthwire.ProjectScopeReadPerson: ciphertoken.ProjectScopePerson,
		oauthwire.ProjectScopeReadNone:   ciphertoken.ProjectScopeNone,
	}
	const cutText = "2026-11-18T09:30:00.123456Z"
	cut := time.Date(2026, 11, 18, 9, 30, 0, 123456000, time.UTC)
	cuts := map[string]time.Time{"machine-login-with-a-cut": cut}

	type row struct {
		name    string
		answer  ciphertoken.Introspection
		without ciphertoken.Caller
		with    ciphertoken.Caller
	}
	var rows []row
	narrowedWords := map[string]bool{}
	for _, kind := range slices.Sorted(maps.Keys(answers)) {
		answer := answers[kind]
		base, narrowed := bases[answer.ProjectScope]
		if !narrowed {
			t.Fatalf("the golden answer %s carries the project scope %q, which is no narrowed word", kind, answer.ProjectScope)
		}
		narrowedWords[answer.ProjectScope] = true
		want := ciphertoken.Caller{
			Session: session, Person: answer.Person, Service: answer.Service, Projects: answer.Projects,
			ProjectScope: base, ReadOnly: true, Cut: cuts[kind],
		}
		if answer.Person != "" && !answer.PersonPod {
			want.BoxMachine = answer.Machine
		}
		rows = append(rows, row{name: "the golden answer " + kind, answer: answer, with: want})
	}
	if len(narrowedWords) != len(bases) {
		t.Fatalf("the golden answers carry the narrowed words %v, want each of %v", slices.Sorted(maps.Keys(narrowedWords)), slices.Sorted(maps.Keys(bases)))
	}

	changed := func(kind string, change func(*ciphertoken.Introspection)) ciphertoken.Introspection {
		answer, ok := answers[kind]
		if !ok {
			t.Fatalf("the golden file holds no answer for %s", kind)
		}
		answer.Projects = slices.Clone(answer.Projects)
		change(&answer)
		return answer
	}
	scoped := func(kind, scope string) ciphertoken.Introspection {
		return changed(kind, func(answer *ciphertoken.Introspection) { answer.Scope = scope })
	}
	named := liveToken(caller.jkt, time.Hour)
	namedCaller := ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", Projects: []string{"INFRA"}, ProjectScope: ciphertoken.ProjectScopeNamed}
	namedCut := liveToken(caller.jkt, time.Hour)
	namedCut.AsOf = cutText
	personCut := liveToken(caller.jkt, time.Hour)
	personCut.ProjectScope, personCut.Projects, personCut.AsOf = ciphertoken.ProjectScopePerson, nil, cutText
	readEntryCut := readOnlyToken(caller.jkt, time.Hour)
	readEntryCut.AsOf = cutText
	rows = append(rows,
		row{name: "read person on read-named", answer: scoped("pod-entry", "read person")},
		row{name: "read person on read-none", answer: scoped("read-entry", "read person")},
		row{name: "read person on read-person naming a service", answer: scoped("google-identity-no-person", "read person")},
		row{name: "approve beside read", answer: scoped("pod-entry", "read approve")},
		row{name: "approve beside read person", answer: scoped("machine-login", "read person approve")},
		row{name: "machine beside read", answer: scoped("machine-login", "read machine")},
		row{name: "person before read on read-named", answer: scoped("pod-entry", "person read")},
		row{name: "read named twice", answer: scoped("read-entry", "read read")},
		row{name: "a narrowed word with no scope", answer: scoped("pod-entry", "")},
		row{name: "read-none naming a person", answer: changed("read-entry", func(answer *ciphertoken.Introspection) {
			answer.Person = "ada@example.com"
		})},
		row{name: "read-none naming a project", answer: changed("read-entry", func(answer *ciphertoken.Introspection) {
			answer.Projects = []string{"ACME"}
		})},
		row{name: "read-named naming two projects", answer: changed("pod-entry", func(answer *ciphertoken.Introspection) {
			answer.Projects = []string{"ACME", "OTHER"}
		})},
		row{name: "read-named naming no person and a service that is no account", answer: changed("pod-entry", func(answer *ciphertoken.Introspection) {
			answer.Person, answer.Service, answer.Projects = "", "example-fleet", nil
		})},
		row{name: "read-named naming no person, an account and a project", answer: changed("pod-entry-no-person", func(answer *ciphertoken.Introspection) {
			answer.Projects = []string{"ACME"}
		})},
		row{name: "a cut on a named token", answer: namedCut},
		row{name: "a cut on a person token", answer: personCut},
		row{name: "a cut that does not parse", answer: changed("machine-login-with-a-cut", func(answer *ciphertoken.Introspection) {
			answer.AsOf = "yesterday"
		})},
		row{name: "a cut with a space for its T", answer: changed("machine-login-with-a-cut", func(answer *ciphertoken.Introspection) {
			answer.AsOf = "2026-11-18 09:30:00.123456Z"
		})},
		row{name: "a cut at the zero time", answer: changed("machine-login-with-a-cut", func(answer *ciphertoken.Introspection) {
			answer.AsOf = "0001-01-01T00:00:00Z"
		})},
		row{name: "a cut on the read entry's token", answer: readEntryCut},
		row{name: "the named token with no cut", answer: named, without: namedCaller, with: namedCaller},
	)

	for _, serves := range []bool{false, true} {
		rig := newRig(t, func(options *ciphertoken.Options) {
			options.ServesReadOnly = serves
			options.AddressLimit = ratelimit.Limit{Every: time.Nanosecond, Burst: 2 * len(rows)}
		})
		verifier := "without the switch"
		if serves {
			verifier = "with the switch"
		}
		for _, row := range rows {
			t.Run(verifier+"/"+row.name, func(t *testing.T) {
				token := "a-token-of-" + strings.ReplaceAll(row.name, " ", "-")
				rig.broker.Says(token, row.answer)
				want := row.without
				if serves {
					want = row.with
				}
				var wantErr error
				if reflect.DeepEqual(want, ciphertoken.Caller{}) {
					wantErr = ciphertoken.ErrNotASession
				}

				decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
				if verified := verifiedCaller(want, caller.jkt); !errors.Is(err, wantErr) || !reflect.DeepEqual(decided, verified) {
					t.Fatalf("Verify = %+v, %v; want %+v, %v", decided, err, verified, wantErr)
				}
				live, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token))
				if !errors.Is(err, wantErr) || !reflect.DeepEqual(live, want) {
					t.Fatalf("LiveUntil = %+v, %v; want %+v, %v", live, err, want, wantErr)
				}
			})
		}
	}
	for _, row := range rows {
		t.Run("SessionCaller/"+row.name, func(t *testing.T) {
			var wantErr error
			if reflect.DeepEqual(row.without, ciphertoken.Caller{}) {
				wantErr = ciphertoken.ErrNotASession
			}
			got, err := ciphertoken.SessionCaller(row.answer)
			if !errors.Is(err, wantErr) || !reflect.DeepEqual(got, row.without) {
				t.Fatalf("SessionCaller = %+v, %v; want %+v, %v", got, err, row.without, wantErr)
			}
		})
	}
}

func TestShapeOfReadsTheScopeAsASet(t *testing.T) {
	caller := newSigner(t)
	const session = "ses_scope_set"
	answers := ciphertokentest.NarrowedAnswers(t, caller.jkt, session, time.Now().Add(time.Hour).Unix())
	var kinds []string
	for _, kind := range slices.Sorted(maps.Keys(answers)) {
		if answers[kind].Scope == "read person" {
			kinds = append(kinds, kind)
		}
	}
	if len(kinds) == 0 {
		t.Fatal("no golden answer carries the scope read person")
	}
	reordered := func(kind string) ciphertoken.Introspection {
		answer := answers[kind]
		answer.Projects = slices.Clone(answer.Projects)
		answer.Scope = "person read"
		return answer
	}

	for _, serves := range []bool{false, true} {
		rig := newRig(t, func(options *ciphertoken.Options) {
			options.ServesReadOnly = serves
			options.AddressLimit = ratelimit.Limit{Every: time.Nanosecond, Burst: 4 * len(kinds)}
		})
		verifier := "without the switch"
		if serves {
			verifier = "with the switch"
		}
		for _, kind := range kinds {
			t.Run(verifier+"/"+kind, func(t *testing.T) {
				granted, written := "a-token-of-"+kind+"-granted", "a-token-of-"+kind+"-reordered"
				rig.broker.Says(granted, answers[kind])
				rig.broker.Says(written, reordered(kind))
				for _, read := range []struct {
					name string
					call func(context.Context, *http.Request) (ciphertoken.Caller, error)
				}{{"Verify", rig.verifier.Verify}, {"LiveUntil", liveUntilCaller(rig.verifier)}} {
					want, wantErr := read.call(t.Context(), caller.at(resourcePath, granted))
					if serves && (wantErr != nil || !want.ReadOnly) {
						t.Fatalf("%s of the scope read person = %+v, %v; want a read-only Caller", read.name, want, wantErr)
					}
					got, err := read.call(t.Context(), caller.at(resourcePath, written))
					if !reflect.DeepEqual(got, want) || (err == nil) != (wantErr == nil) || (wantErr != nil && !errors.Is(err, wantErr)) {
						t.Fatalf("%s of the scope person read = %+v, %v; want %+v, %v, as the scope read person reads", read.name, got, err, want, wantErr)
					}
				}
			})
		}
	}
	for _, kind := range kinds {
		t.Run("SessionCaller/"+kind, func(t *testing.T) {
			want, wantErr := ciphertoken.SessionCaller(answers[kind])
			got, err := ciphertoken.SessionCaller(reordered(kind))
			if !reflect.DeepEqual(got, want) || !errors.Is(err, wantErr) || (err == nil) != (wantErr == nil) {
				t.Fatalf("SessionCaller of the scope person read = %+v, %v; want %+v, %v, as the scope read person reads", got, err, want, wantErr)
			}
		})
	}
}

func verifiedCaller(want ciphertoken.Caller, thumbprint string) ciphertoken.Caller {
	if want.Session != "" {
		want.KeyThumbprint = thumbprint
	}
	return want
}

func TestALiveTokenWithASoundProofIsAccepted(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	const token = "a-token-the-broker-issued"
	rig.broker.Says(token, liveToken(caller.jkt, time.Hour))

	decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
	if err != nil {
		t.Fatalf("Verify refused a live token with a sound proof: %v", err)
	}
	wantCaller := ciphertoken.Caller{
		Session:       "ses_a1b2c3",
		Person:        "sjawhar",
		Projects:      []string{"INFRA"},
		ProjectScope:  ciphertoken.ProjectScopeNamed,
		KeyThumbprint: caller.jkt,
	}
	if !reflect.DeepEqual(decided, wantCaller) {
		t.Fatalf("Verify = %+v, want %+v", decided, wantCaller)
	}
	if rig.broker.Count() != 1 {
		t.Fatalf("the broker was asked %d times, want once", rig.broker.Count())
	}
	if want := "Bearer " + accountToken; rig.broker.Bearers()[0] != want {
		t.Fatalf("the broker was presented %q, want Dispatch's own %q", rig.broker.Bearers()[0], want)
	}
}

func TestAPersonScopedTokenNamesNoProject(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	const token = "a-dev-box-sessions-token"
	answer := liveToken(caller.jkt, time.Hour)
	answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
	rig.broker.Says(token, answer)

	decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
	if err != nil {
		t.Fatalf("Verify refused a person-scoped token: %v", err)
	}
	want := ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", ProjectScope: ciphertoken.ProjectScopePerson}
	want = verifiedCaller(want, caller.jkt)
	if !reflect.DeepEqual(decided, want) {
		t.Fatalf("Verify = %+v, want the session and the person with the person scope and no project", decided)
	}
}

func TestOneTokenCostsOneIntrospectionInsideTheCachesLife(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	const token = "a-token-presented-again-and-again"
	answer := answerFor(caller.jkt, 2)
	rig.broker.Says(token, answer)

	for request := range 8 {
		if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
			t.Fatalf("request %d: %v", request, err)
		}
	}
	if rig.broker.Count() != 1 {
		t.Fatalf("8 requests cost %d introspections, want 1", rig.broker.Count())
	}

	rig.clock.advance(2*time.Second - time.Nanosecond)
	if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil || rig.broker.Count() != 1 {
		t.Fatalf("the request a nanosecond before the answer's deadline = %v after %d introspections, want the kept answer and 1", err, rig.broker.Count())
	}
	rig.clock.advance(time.Nanosecond)
	if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
		t.Fatalf("the request at the answer's deadline: %v", err)
	}
	if rig.broker.Count() != 2 {
		t.Fatalf("the request at the answer's deadline cost %d introspections in all, want 2", rig.broker.Count())
	}
}

func TestATokenTheBrokerCallsNotLiveIsRefusedAndNeverRemembered(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	const token = "a-token-the-broker-does-not-know"

	for request := range 2 {
		_, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
		if !errors.Is(err, ciphertoken.ErrNotActive) {
			t.Fatalf("request %d answered %v, want ErrNotActive", request, err)
		}
	}
	if rig.broker.Count() != 2 {
		t.Fatalf("two presentations of a refused token cost %d introspections, want 2", rig.broker.Count())
	}

	rig.broker.Says(token, liveToken(caller.jkt, time.Hour))
	if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
		t.Fatalf("the token the broker now calls live: %v", err)
	}
}

func TestAProofSignedByAnotherKeyIsRefused(t *testing.T) {
	rig := newRig(t)
	owner, thief := newSigner(t), newSigner(t)
	const token = "a-token-bound-to-the-owners-key"
	rig.broker.Says(token, liveToken(owner.jkt, time.Hour))

	_, err := rig.verifier.Verify(t.Context(), thief.at(resourcePath, token))
	if !errors.Is(err, ciphertoken.ErrKeyMismatch) {
		t.Fatalf("a proof signed by another key answered %v, want ErrKeyMismatch", err)
	}
}

func TestTheProofIsCheckedAgainstDispatchsOwnOriginNotAForwardedHeader(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	const token = "a-token-presented-through-a-proxy"
	rig.broker.Says(token, liveToken(caller.jkt, time.Hour))

	sound := caller.at(resourcePath, token)
	sound.Host = "dispatch.internal:8080"
	sound.Header.Set("X-Forwarded-Proto", "http")
	sound.Header.Set("X-Forwarded-Host", "whatever.the.caller.says")
	if _, err := rig.verifier.Verify(t.Context(), sound); err != nil {
		t.Fatalf("a proof naming Dispatch's own origin was refused behind a proxy: %v", err)
	}

	chosen := caller.request("http://whatever.the.caller.says"+resourcePath, token)
	chosen.Host = "whatever.the.caller.says"
	chosen.Header.Set("X-Forwarded-Proto", "http")
	_, err := rig.verifier.Verify(t.Context(), chosen)
	if !errors.Is(err, ciphertoken.ErrProofInvalid) {
		t.Fatalf("a proof naming the caller's own origin answered %v, want ErrProofInvalid", err)
	}
}

func TestAProofForAnOriginDispatchNamesIsAccepted(t *testing.T) {
	const inClusterOrigin = "http://dispatch.internal.example:8766"
	rig := newRig(t, func(o *ciphertoken.Options) { o.Origins = []string{dispatchOrigin, inClusterOrigin} })
	caller := newSigner(t)
	const token = "a-token-presented-inside-the-cluster"
	rig.broker.Says(token, liveToken(caller.jkt, time.Hour))

	decided, err := rig.verifier.Verify(t.Context(), caller.request(inClusterOrigin+resourcePath, token))
	if err != nil {
		t.Fatalf("a proof naming the second origin Dispatch names was refused: %v", err)
	}
	if decided.Session != "ses_a1b2c3" || decided.Person != "sjawhar" {
		t.Fatalf("Verify = %+v, want the session and the person the token names", decided)
	}

	elsewhere := caller.request("https://dispatch.elsewhere.example"+resourcePath, token)
	if _, err := rig.verifier.Verify(t.Context(), elsewhere); !errors.Is(err, ciphertoken.ErrProofInvalid) || !strings.Contains(err.Error(), "'htu'") {
		t.Fatalf("a proof naming an origin no setting names answered %v, want ErrProofInvalid for its 'htu'", err)
	}
}

func TestABrokerThatCannotBeReachedIsTheUnreachableOutcome(t *testing.T) {
	url := "http://" + testport.Refused(t)
	rig := newRig(t, func(o *ciphertoken.Options) { o.BrokerURL = url })
	caller := newSigner(t)

	_, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, "a-token-nobody-can-be-asked-about"))
	if !errors.Is(err, ciphertoken.ErrBrokerUnreachable) {
		t.Fatalf("a broker that cannot be reached answered %v, want ErrBrokerUnreachable", err)
	}
	if errors.Is(err, ciphertoken.ErrNotActive) {
		t.Fatalf("a broker that cannot be reached refused the token: %v", err)
	}
}

type flightContext struct {
	context.Context
	joined chan struct{}
	once   sync.Once
}

func newFlightContext(t *testing.T) *flightContext {
	return &flightContext{Context: t.Context(), joined: make(chan struct{})}
}

func (c *flightContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.joined) })
	return c.Context.Done()
}

const brokerPanic = "the broker stand-in panicked"

const panicLogged = "ciphertoken: a broker token's introspection panicked"

type panickingBroker struct {
	entered chan struct{}
	release chan struct{}
}

func (b panickingBroker) RoundTrip(*http.Request) (*http.Response, error) {
	select {
	case b.entered <- struct{}{}:
	default:
	}
	<-b.release
	panic(brokerPanic)
}

func TestAnIntrospectionThatPanicsIsTheUnreachableOutcomeOfEveryCallerSharingIt(t *testing.T) {
	broker := panickingBroker{entered: make(chan struct{}, 1), release: make(chan struct{})}
	logged := &logtest.Buffer{}
	rig := newRig(t, func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: broker}
		o.Logger = slog.New(slog.NewJSONHandler(logged, nil))
	})
	release := sync.OnceFunc(func() { close(broker.release) })
	t.Cleanup(release)
	caller := newSigner(t)
	const token = "a-token-whose-introspection-panics"

	verified := make(chan error, 1)
	go func() {
		_, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
		verified <- err
	}()
	testwait.Receive(t, "the request's introspection to reach the broker stand-in", broker.entered)
	joined := newFlightContext(t)
	checked := make(chan error, 1)
	go func() {
		_, _, err := rig.verifier.LiveKeptUntil(joined, caller.at(resourcePath, token))
		checked <- err
	}()
	testwait.Receive(t, "the LiveKeptUntil caller to join the request's introspection", joined.joined)
	release()

	for _, waiter := range []struct {
		name     string
		answered chan error
	}{{"Verify", verified}, {"LiveKeptUntil", checked}} {
		err := testwait.Receive(t, waiter.name+" to be answered once the introspection panicked", waiter.answered)
		if !errors.Is(err, ciphertoken.ErrBrokerUnreachable) || !strings.Contains(err.Error(), brokerPanic) ||
			!strings.Contains(err.Error(), "panickingBroker.RoundTrip") {
			t.Fatalf("%s answered %v, want ErrBrokerUnreachable carrying the panic %q and its stack", waiter.name, err, brokerPanic)
		}
	}
	lines := logtest.JSONLines(t, logged.String())
	if len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["msg"] != panicLogged || lines[0]["panic"] != brokerPanic {
		t.Fatalf("the verifier logged:\n%s\nwant one ERROR record %q carrying the panic %q", logged.String(), panicLogged, brokerPanic)
	}
	if stack, _ := lines[0]["stack"].(string); !strings.Contains(stack, "panickingBroker.RoundTrip") {
		t.Fatalf("the panic's record carries the stack %q, want one naming panickingBroker.RoundTrip", stack)
	}
}

type memoryReplay struct{ spent sync.Map }

func (s *memoryReplay) CheckAndSetDPoPProofUsed(_ context.Context, jti, _, _, _, htu string, _ time.Time) (bool, error) {
	_, used := s.spent.LoadOrStore([2]string{jti, htu}, struct{}{})
	return used, nil
}

func newIntrospectionTimingVerifier(t *testing.T, client *http.Client, arm ciphertoken.WaitArm, transport http.RoundTripper) *ciphertoken.Verifier {
	t.Helper()
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: "https://broker.test",
		Account:   ciphertoken.NewAccountToken("TEST_ACCOUNT_TOKEN", accountTokenFile(t, accountToken)),
		Origins:   []string{dispatchOrigin},
		Address:   sourceAddress,
		Replay:    &memoryReplay{},
		HTTP:      client,
		WaitArm:   arm,
	})
	if err != nil {
		t.Fatal(err)
	}
	ciphertoken.SetIntrospectionTransportForTest(verifier, transport)
	return verifier
}

func lateIntrospection(t *testing.T, token string, answer ciphertoken.Introspection) (http.RoundTripper, *atomic.Int64) {
	t.Helper()
	body, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int64
	return roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		asked.Add(1)
		if err := r.ParseForm(); err != nil || r.Method != http.MethodPost || r.URL.Path != ciphertoken.IntrospectPath ||
			r.PostForm.Get("token") != token || r.Header.Get("Authorization") != "Bearer "+accountToken {
			t.Errorf("unexpected introspection request: %s %s, form %v (parse error: %v)", r.Method, r.URL.Path, r.PostForm, err)
		}
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-t.Context().Done():
			return nil, t.Context().Err()
		case <-time.After(5500 * time.Millisecond):
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
		}
	}), &asked
}

func TestAnUnarmedIntrospectionEndsAtFiveSecondsBeforeALateBrokerAnswers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		client *http.Client
	}{
		{"the default client", nil},
		{"a client with no Timeout of its own", &http.Client{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				caller := newSigner(t)
				const token = "late-token"
				transport, asked := lateIntrospection(t, token, liveToken(caller.jkt, time.Hour))
				verifier := newIntrospectionTimingVerifier(t, row.client, nil, transport)
				began := time.Now()
				_, err := verifier.Verify(t.Context(), caller.at(resourcePath, token))
				if !errors.Is(err, ciphertoken.ErrBrokerUnreachable) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ciphertoken.ErrNotActive) {
					t.Fatalf("Verify = %v; want an unreachable broker at the deadline, not a refusal", err)
				}
				if took := time.Since(began); took != 5*time.Second || asked.Load() != 1 {
					t.Fatalf("Verify ended after %v and %d requests; want 5s and one request", took, asked.Load())
				}
			})
		})
	}
}

func TestAWaitArmBoundsTheIntrospectionInTheTimeoutsPlace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		openerLeaves bool
		laterReader  bool
	}{
		{name: "waits past the default bound"},
		{name: "releases the arm after an opener leaves", openerLeaves: true},
		{name: "answers a reader who joins after the opener leaves", openerLeaves: true, laterReader: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var armed, released atomic.Int64
				arm := func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
					armed.Add(1)
					if bound != 5*time.Second {
						t.Errorf("WaitArm received the bound %s; want 5s", bound)
					}
					ctx, cancel := context.WithCancel(ctx)
					return ctx, func() {
						released.Add(1)
						cancel()
					}
				}
				caller := newSigner(t)
				const token = "late-token"
				transport, asked := lateIntrospection(t, token, liveToken(caller.jkt, time.Hour))
				verifier := newIntrospectionTimingVerifier(t, nil, arm, transport)
				began := time.Now()
				if row.openerLeaves {
					ctx, cancel := context.WithTimeout(t.Context(), time.Second)
					defer cancel()
					_, err := verifier.Verify(ctx, caller.at(resourcePath, token))
					if !errors.Is(err, ciphertoken.ErrBrokerUnreachable) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ciphertoken.ErrNotActive) {
						t.Fatalf("the opener = %v; want its own deadline, not a refusal", err)
					}
					synctest.Wait()
					if took := time.Since(began); took != time.Second || asked.Load() != 1 || released.Load() != 0 {
						t.Fatalf("the opener left at %s after %d requests and %d releases; want 1s, one request and no release", took, asked.Load(), released.Load())
					}
				}
				switch {
				case !row.openerLeaves:
					got, err := verifier.Verify(t.Context(), caller.at(resourcePath, token))
					if err != nil || got.Session != "ses_a1b2c3" {
						t.Fatalf("the armed reader = %+v, %v; want the broker's caller", got, err)
					}
				case row.laterReader:
					got, _, err := verifier.LiveKeptUntil(t.Context(), caller.at(resourcePath, token))
					if err != nil || got.Session != "ses_a1b2c3" {
						t.Fatalf("the joined reader = %+v, %v; want the original broker answer", got, err)
					}
				default:
					time.Sleep(4500 * time.Millisecond)
					synctest.Wait()
				}
				if took := time.Since(began); took != 5500*time.Millisecond || asked.Load() != 1 || armed.Load() != 1 || released.Load() != 1 {
					t.Fatalf("finished after %s with %d requests, %d arms and %d releases; want 5.5s and one of each", took, asked.Load(), armed.Load(), released.Load())
				}
			})
		})
	}
}

func TestAnIntrospectionTheBrokerAnswered503CarriesItsRetryAfter(t *testing.T) {
	outage := unreadablekeysettest.Read(t).JSONRoute
	for _, row := range []struct {
		name       string
		retryAfter string
		wait       time.Duration
		carried    bool
	}{
		{"a 503 asking 5 s", "5", 5 * time.Second, true},
		{"a 503 asking 90 s", "90", 90 * time.Second, true},
		{"a 503 naming no wait", "", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRig(t)
			const presented = "a-token-the-broker-could-not-check-its-caller-for"
			answer := outage.Asking(row.retryAfter)
			rig.broker.Answers(presented, answer.Write)

			_, err := rig.verifier.Verify(t.Context(), newSigner(t).at(resourcePath, presented))
			if !errors.Is(err, ciphertoken.ErrBrokerUnreachable) || errors.Is(err, ciphertoken.ErrNotActive) {
				t.Fatalf("a broker answering %d with Retry-After %q answered %v, want ErrBrokerUnreachable and no refusal", answer.Status, answer.RetryAfter, err)
			}
			if wait, carried := ciphertoken.RetryAfter(err); wait != row.wait || carried != row.carried {
				t.Fatalf("RetryAfter(%v) = %s, %t, want %s, %t", err, wait, carried, row.wait, row.carried)
			}
		})
	}
}

func TestARefusalOfTheVerifiersAccountIsTheUnreachableOutcomeOfEachRequest(t *testing.T) {
	for _, row := range []struct{ name, body string }{
		{"the account lacks a right", `{"code":"ACCOUNT_LACKS_POWER"}`},
		{"the account is not listed", `{"code":"ACCOUNT_NOT_LISTED"}`},
		{"a refusal that names no code", `forbidden`},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRig(t)
			caller := newSigner(t)
			const presented = "a-token-whose-question-the-broker-refuses"
			rig.broker.Answers(presented, func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, row.body)
			})

			for request := range int64(2) {
				_, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, presented))
				if !errors.Is(err, ciphertoken.ErrBrokerUnreachable) || errors.Is(err, ciphertoken.ErrNotActive) {
					t.Fatalf("request %d, refused 403 by the broker, answered %v, want ErrBrokerUnreachable and no refusal", request, err)
				}
				if asked := rig.broker.Count(); asked != request+1 {
					t.Fatalf("the broker was asked %d times by request %d, want one question for each request", asked, request)
				}
			}
		})
	}
}

func TestARedirectOfTheBrokersAddressIsNoAnswerAndTheQuestionGoesNoFurther(t *testing.T) {
	const presented = "a-token-whose-question-is-sent-on"
	for name, client := range map[string]*http.Client{"the verifier's own client": nil, "a client that the caller gives": {}} {
		for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
			t.Run(fmt.Sprintf("%s, %d", name, status), func(t *testing.T) {
				caller := newSigner(t)
				var arrived atomic.Int64
				elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					arrived.Add(1)
					_ = json.NewEncoder(w).Encode(liveToken(caller.jkt, time.Hour))
				}))
				testcleanup.Add(t, elsewhere.Close)
				rig := newRig(t, func(o *ciphertoken.Options) { o.HTTP = client })
				rig.broker.Answers(presented, func(w http.ResponseWriter) {
					w.Header().Set("Location", elsewhere.URL+ciphertoken.IntrospectPath)
					w.WriteHeader(status)
				})

				decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, presented))
				if !errors.Is(err, ciphertoken.ErrBrokerUnreachable) || errors.Is(err, ciphertoken.ErrNotActive) {
					t.Errorf("a broker's address that redirects answered %+v, %v, want ErrBrokerUnreachable and no refusal", decided, err)
				}
				if arrived.Load() != 0 {
					t.Errorf("%d requests arrived at the other address, want none", arrived.Load())
				}
			})
		}
	}
}

func TestABurstOfQuestionsReusesTheConnectionsOfTheOneBefore(t *testing.T) {
	const together = 32
	caller := newSigner(t)
	var opened, arrived atomic.Int64
	complete := []chan struct{}{make(chan struct{}), make(chan struct{})}
	broker := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		place := arrived.Add(1)
		burst := complete[(place-1)/together]
		if place%together == 0 {
			close(burst)
		}
		select {
		case <-burst:
		case <-t.Context().Done():
		}
		_ = json.NewEncoder(w).Encode(liveToken(caller.jkt, time.Hour))
	}))
	broker.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	broker.Start()
	testcleanup.Add(t, broker.Close)
	rig := newRig(t, func(o *ciphertoken.Options) {
		o.BrokerURL, o.WaitArm = broker.URL, testwait.BoundArm(t)
		o.AddressLimit = ratelimit.Limit{Every: time.Millisecond, Burst: together * len(complete)}
	})
	for burst := range complete {
		questions, ctx := errgroup.WithContext(t.Context())
		for question := range together {
			request := caller.at(resourcePath, fmt.Sprintf("token-%d-of-burst-%d", question, burst))
			questions.Go(func() error {
				_, err := rig.verifier.Verify(ctx, request)
				return err
			})
		}
		if err := questions.Wait(); err != nil {
			t.Fatalf("burst %d: %v", burst, err)
		}
		if got := opened.Load(); got != together {
			t.Fatalf("%d connections were opened by the end of burst %d, want the %d of the first burst", got, burst, together)
		}
	}
}

func TestAQuestionWhoseKeptConnectionTheBrokerClosesIsAskedAgain(t *testing.T) {
	caller := newSigner(t)
	var arrived atomic.Int64
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if arrived.Add(1) == 2 {
			panic(http.ErrAbortHandler)
		}
		_ = json.NewEncoder(w).Encode(liveToken(caller.jkt, time.Hour))
	}))
	testcleanup.Add(t, broker.Close)
	rig := newRig(t, func(o *ciphertoken.Options) { o.BrokerURL, o.WaitArm = broker.URL, testwait.BoundArm(t) })
	for _, token := range []string{"token-on-a-new-connection", "token-on-the-kept-connection"} {
		if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
			t.Fatalf("%s: %v", token, err)
		}
	}
	if got := arrived.Load(); got != 3 {
		t.Errorf("the broker was asked %d times, want once for the first token and twice for the second", got)
	}
}

func TestAnUnreachableBrokerURLWithACredentialPrintsNoneOfIt(t *testing.T) {
	const token = "madeUpBrokerToken0123"
	refused := testport.Refused(t)
	for name, brokerURL := range map[string]string{
		"a token as the user name": "http://" + token + "@" + refused,
		"a token in the query":     "http://" + refused + "?token=" + token,
	} {
		t.Run(name, func(t *testing.T) {
			rig := newRig(t, func(o *ciphertoken.Options) { o.BrokerURL = brokerURL })
			_, err := rig.verifier.Verify(t.Context(), newSigner(t).at(resourcePath, "a-token-nobody-can-be-asked-about"))
			if !errors.Is(err, ciphertoken.ErrBrokerUnreachable) {
				t.Fatalf("Verify = %v, want ErrBrokerUnreachable", err)
			}
			if strings.Contains(err.Error(), token[:10]) {
				t.Errorf("Verify = %v, which holds part of the broker URL's token", err)
			}
		})
	}
}

func TestAnAccountTokenDispatchCannotReadAsksTheBrokerNothing(t *testing.T) {
	const pasted = "madeUpAccountTokenPath0123456789"
	missing := filepath.Join(t.TempDir(), pasted)
	rig := newRig(t, func(o *ciphertoken.Options) {
		o.Account = ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", missing)
	})
	caller := newSigner(t)

	_, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, "a-token-never-asked-about"))
	if !errors.Is(err, ciphertoken.ErrBrokerUnreachable) ||
		!strings.Contains(err.Error(), "read the ServiceAccount token DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE names: its file cannot be read: it does not exist") ||
		strings.Contains(err.Error(), pasted[:10]) {
		t.Fatalf("an unreadable account token answered %v, want ErrBrokerUnreachable naming the setting and why, and not the path", err)
	}
	var unreadable *ciphertoken.AccountTokenError
	if !errors.As(err, &unreadable) {
		t.Fatalf("err = %v, want an *AccountTokenError in the chain", err)
	}
	if rig.broker.Count() != 0 {
		t.Fatalf("the broker was asked %d times, want not at all", rig.broker.Count())
	}
}

func TestARequestPresentingNoDPoPTokenIsNotThisCredential(t *testing.T) {
	rig := newRig(t)
	var body bytes.Buffer
	upload := multipart.NewWriter(&body)
	part, err := upload.CreateFormFile("file", "note.md")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("# a document the handler still needs\n")); err != nil {
		t.Fatal(err)
	}
	if err := upload.Close(); err != nil {
		t.Fatal(err)
	}
	sent := body.String()

	for name, authorization := range map[string]string{
		"a bearer token":          "Bea" + "rer a-token-of-another-kind",
		"a browser's own cookie":  "",
		"a scheme nothing mounts": "Negotiate something-else-entirely",
	} {
		t.Run(name, func(t *testing.T) {
			request, err := http.NewRequest(http.MethodPost, dispatchOrigin+resourcePath, strings.NewReader(sent))
			if err != nil {
				t.Fatal(err)
			}
			if authorization != "" {
				request.Header.Set("Authorization", authorization)
			}
			request.Header.Set("Content-Type", upload.FormDataContentType())
			if _, ok := ciphertoken.Presented(request); ok {
				t.Fatal("Presented read another credential as this one")
			}
			if _, err := rig.verifier.Verify(context.Background(), request); !errors.Is(err, ciphertoken.ErrNotPresented) {
				t.Fatalf("the request answered %v, want ErrNotPresented", err)
			}
			read, err := io.ReadAll(request.Body)
			if err != nil {
				t.Fatalf("read the body back: %v", err)
			}
			if string(read) != sent {
				t.Fatalf("the body reads back as %d of its %d bytes, want all of them: deciding the credential consumed it", len(read), len(sent))
			}
		})
	}
}

func TestNewRefusesAnOriginItCannotCheckAProofAgainst(t *testing.T) {
	for name, origins := range map[string][]string{
		"none":                 nil,
		"empty":                {""},
		"no scheme":            {"dispatch.test"},
		"not http":             {"ftp://dispatch.test"},
		"with a path":          {"https://dispatch.test/dispatch"},
		"a second with a path": {dispatchOrigin, "http://dispatch.internal.example:8766/dispatch"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ciphertoken.New(ciphertoken.Options{
				BrokerURL: "https://broker.test",
				Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountTokenFile(t, accountToken)),
				Origins:   origins,
				Replay:    &memoryReplay{},
				Address:   sourceAddress,
			})
			if err == nil {
				t.Fatalf("New accepted the origins %q", origins)
			}
		})
	}
}

func TestNewRefusesAVerifierWithNoSourceAddress(t *testing.T) {
	options := func() ciphertoken.Options {
		return ciphertoken.Options{
			BrokerURL: "https://broker.test",
			Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountTokenFile(t, accountToken)),
			Origins:   []string{dispatchOrigin},
			Replay:    &memoryReplay{},
		}
	}
	if _, err := ciphertoken.New(options()); err == nil {
		t.Fatal("New built a verifier with no source address function")
	}
	supplied := options()
	supplied.Address = sourceAddress
	if _, err := ciphertoken.New(supplied); err != nil {
		t.Fatalf("New refused the same options with the address function supplied: %v", err)
	}
}

func TestLiveUntilAnswersWhenTheTokenStopsBeingLive(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	const (
		dated   = "a-token-the-broker-dated"
		undated = "a-token-the-broker-named-no-expiry-for"
		unknown = "a-token-the-broker-never-issued"
	)
	answer := liveToken(caller.jkt, time.Hour)
	rig.broker.Says(dated, answer)
	decided, until, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, dated))
	if err != nil {
		t.Fatalf("LiveUntil of a live token: %v", err)
	}
	if want := time.Unix(answer.ExpiresAt, 0); !until.Equal(want) {
		t.Fatalf("LiveUntil answered the expiry %v, want the answer's exp %v", until, want)
	}
	if decided.Session != answer.Session || decided.Person != answer.Person {
		t.Fatalf("LiveUntil = %+v, want the caller Verify answers for the same token", decided)
	}

	noExpiry := liveToken(caller.jkt, time.Hour)
	noExpiry.ExpiresAt = 0
	rig.broker.Says(undated, noExpiry)
	if _, until, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, undated)); err != nil || !until.IsZero() {
		t.Fatalf("LiveUntil of a token with no exp = %v, %v; want the zero time and no error", until, err)
	}

	if decided, until, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, unknown)); !errors.Is(err, ciphertoken.ErrNotActive) || !until.IsZero() || !reflect.DeepEqual(decided, ciphertoken.Caller{}) {
		t.Fatalf("LiveUntil of a token the broker does not hold = %+v, %v, %v; want no caller, the zero time and ErrNotActive", decided, until, err)
	}
}

func TestLiveUntilSpendsNoAddressBucket(t *testing.T) {
	rig := newRig(t, func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Minute, Burst: 1}
	})
	caller := newSigner(t)
	if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, "the-token-that-spends-the-bucket")); !errors.Is(err, ciphertoken.ErrNotActive) {
		t.Fatalf("the request that spends the bucket = %v, want ErrNotActive", err)
	}
	rig.broker.Says("a-socket-token", liveToken(caller.jkt, time.Hour))
	if _, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, "a-socket-token")); err != nil {
		t.Fatalf("LiveUntil with the address's bucket spent = %v, want the broker's answer", err)
	}
	if rig.broker.Count() != 2 {
		t.Fatalf("LiveUntil cost %d introspections in all, want 2", rig.broker.Count())
	}
	rig.broker.Says("a-websocket-token", liveToken(caller.jkt, time.Hour))
	if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, "a-websocket-token")); !errors.Is(err, ciphertoken.ErrRateLimited) {
		t.Fatalf("Verify with the address's bucket spent = %v, want ErrRateLimited", err)
	}
	if rig.broker.Count() != 2 {
		t.Fatalf("Verify with the address's bucket spent reached the broker: %d introspections in all, want 2", rig.broker.Count())
	}
}

func TestLiveKeptUntilExposesTheRememberedEnd(t *testing.T) {
	rig := newRig(t, func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Minute, Burst: 1}
	})
	caller := newSigner(t)
	const (
		longToken  = "a-token-whose-old-answer-names-eight-seconds"
		shortToken = "a-token-whose-answer-holds-three-seconds"
	)
	start := rig.clock.now()
	longAnswer := liveToken(caller.jkt, time.Hour)
	rig.broker.Says(longToken, longAnswer)
	shortAnswer := liveToken(caller.jkt, time.Hour)
	shortAnswer.ValidFor = new(int64(3))
	rig.broker.Says(shortToken, shortAnswer)

	longReq := caller.at(resourcePath, longToken)
	if _, err := rig.verifier.Verify(t.Context(), longReq); err != nil {
		t.Fatalf("Verify long token: %v", err)
	}
	moved := time.Second
	rig.clock.advance(moved)
	longValidity := 6 * time.Second
	wantLong := start.Add(longValidity)
	if _, got, err := rig.verifier.LiveKeptUntil(t.Context(), longReq); err != nil || !got.Equal(wantLong) || rig.broker.Count() != 1 {
		t.Fatalf("LiveKeptUntil on cached long token = %v, %v after %d introspections; want %v and 1", got, err, rig.broker.Count(), wantLong)
	}

	if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, "unknown-spends-bucket")); !errors.Is(err, ciphertoken.ErrNotActive) {
		t.Fatalf("Verify unknown token = %v, want ErrNotActive", err)
	}
	shortReq := caller.at(resourcePath, shortToken)
	wantShort := start.Add(moved + time.Duration(*shortAnswer.ValidFor)*time.Second)
	if _, got, err := rig.verifier.LiveKeptUntil(t.Context(), shortReq); err != nil || !got.Equal(wantShort) {
		t.Fatalf("LiveKeptUntil on a token whose answer holds three seconds = %v, %v; want %v", got, err, wantShort)
	}

	rig.clock.advance(longValidity - moved)
	asked := rig.broker.Count()
	if _, got, err := rig.verifier.LiveKeptUntil(t.Context(), longReq); err != nil || !got.Equal(wantLong.Add(longValidity)) || rig.broker.Count() != asked+1 {
		t.Fatalf("LiveKeptUntil at the answer's deadline = %v, %v after %d introspections; want %v from a fresh introspection", got, err, rig.broker.Count()-asked, wantLong.Add(longValidity))
	}
}

func TestRecheckCurrentAsksPastTheKeptAnswerAndSpendsNoProof(t *testing.T) {
	rig := newRig(t)
	caller, thief := newSigner(t), newSigner(t)
	const token = "a-token-checked-again-after-its-request"
	rig.broker.Says(token, liveToken(caller.jkt, time.Hour))
	request := caller.at(resourcePath, token)
	if _, err := rig.verifier.Verify(t.Context(), request); err != nil {
		t.Fatalf("Verify: %v", err)
	}

	fresh := liveToken(caller.jkt, time.Hour)
	fresh.Session = "ses_fresh"
	rig.broker.Says(token, fresh)
	current, err := rig.verifier.RecheckCurrent(t.Context(), request, caller.jkt)
	if err != nil || current.Session != "ses_fresh" || current.KeyThumbprint != caller.jkt {
		t.Errorf("RecheckCurrent beside a kept answer = %+v, %v; want the caller of the broker's answer now, with its key", current, err)
	}
	if _, err := rig.verifier.RecheckCurrent(t.Context(), request, thief.jkt); !errors.Is(err, ciphertoken.ErrKeyMismatch) {
		t.Errorf("RecheckCurrent for another key = %v, want ErrKeyMismatch", err)
	}
	rig.broker.Says(token, ciphertoken.Introspection{})
	if _, err := rig.verifier.RecheckCurrent(t.Context(), request, caller.jkt); !errors.Is(err, ciphertoken.ErrNotActive) {
		t.Errorf("RecheckCurrent of a token revoked since its request = %v, want ErrNotActive", err)
	}
	if asked := rig.broker.Count(); asked != 4 {
		t.Errorf("one request and three checks cost %d introspections, want 4", asked)
	}
}

func TestNamedTokenIssueCreateScope(t *testing.T) {
	rig := newRig(t, func(o *ciphertoken.Options) {
		o.ServesReadOnly = true
		o.ServesResults = true
		o.ServesApproveOnly = true
	})
	caller := newSigner(t)

	withIssueCreate := liveToken(caller.jkt, time.Hour)
	withIssueCreate.Scope = ciphertoken.ScopeIssueCreate
	rig.broker.Says("named-issue-create", withIssueCreate)
	got, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, "named-issue-create"))
	if err != nil {
		t.Fatalf("Verify(named with issue-create) = %v, want acceptance", err)
	}
	if !got.IssueCreate || got.LegionStatus || got.ProjectScope != ciphertoken.ProjectScopeNamed || !slices.Equal(got.Projects, withIssueCreate.Projects) {
		t.Fatalf("Verify(named with issue-create) = %+v, want IssueCreate=true, LegionStatus=false, named %v", got, withIssueCreate.Projects)
	}

	withoutIssueCreate := liveToken(caller.jkt, time.Hour)
	withoutIssueCreate.Scope = ""
	rig.broker.Says("named-without-issue-create", withoutIssueCreate)
	got, err = rig.verifier.Verify(t.Context(), caller.at(resourcePath, "named-without-issue-create"))
	if err != nil {
		t.Fatalf("Verify(named without issue-create) = %v, want acceptance", err)
	}
	if got.IssueCreate {
		t.Fatalf("Verify(named without issue-create) = %+v, want IssueCreate=false", got)
	}

	bothScopes := liveToken(caller.jkt, time.Hour)
	bothScopes.Scope = ciphertoken.ScopeLegionStatus + " " + ciphertoken.ScopeIssueCreate
	rig.broker.Says("named-both-scopes", bothScopes)
	got, err = rig.verifier.Verify(t.Context(), caller.at(resourcePath, "named-both-scopes"))
	if err != nil {
		t.Fatalf("Verify(named with legion-status and issue-create) = %v, want acceptance", err)
	}
	if !got.LegionStatus || !got.IssueCreate {
		t.Fatalf("Verify(named with legion-status and issue-create) = %+v, want both flags read", got)
	}

	readNamed := liveToken(caller.jkt, time.Hour)
	readNamed.ProjectScope = oauthwire.ProjectScopeReadNamed
	readNamed.Scope = ciphertoken.ScopeRead + " " + ciphertoken.ScopeIssueCreate

	readPerson := liveToken(caller.jkt, time.Hour)
	readPerson.ProjectScope, readPerson.Projects = oauthwire.ProjectScopeReadPerson, nil
	readPerson.Scope = ciphertoken.ScopeRead + " " + oauthwire.ScopePerson + " " + ciphertoken.ScopeIssueCreate

	personlessNoProject := liveToken(caller.jkt, time.Hour)
	personlessNoProject.Person, personlessNoProject.Service, personlessNoProject.Projects = "", "system:serviceaccount:example-ns:example-public", nil
	personlessNoProject.Scope = ciphertoken.ScopeIssueCreate

	personlessJob := liveToken(caller.jkt, time.Hour)
	personlessJob.Person, personlessJob.Service = "", "system:serviceaccount:example-ns:example-job"
	personlessJob.Scope = ciphertoken.ScopeIssueCreate

	publicJob := liveToken(caller.jkt, time.Hour)
	publicJob.Person, publicJob.Service, publicJob.ProjectScope, publicJob.Projects = "", "system:serviceaccount:example-ns:example-job", ciphertoken.ProjectScopePublic, nil
	publicJob.Scope = ciphertoken.ScopeIssueCreate

	resultsWithIssueCreate := liveToken(caller.jkt, time.Hour)
	resultsWithIssueCreate.ProjectScope = ciphertoken.ProjectScopeResults
	resultsWithIssueCreate.CI = resultsRun()
	resultsWithIssueCreate.Scope = ciphertoken.ScopeResults + " " + ciphertoken.ScopeIssueCreate

	approveWithIssueCreate := liveToken(caller.jkt, time.Hour)
	approveWithIssueCreate.ProjectScope, approveWithIssueCreate.Projects = ciphertoken.ProjectScopePerson, nil
	approveWithIssueCreate.Scope = oauthwire.ScopePerson + " " + ciphertoken.ScopeApprove + " " + ciphertoken.ScopeIssueCreate

	for name, answer := range map[string]ciphertoken.Introspection{
		"read-narrowed named token holding issue-create":        readNamed,
		"read-narrowed person token holding issue-create":       readPerson,
		"personless named account token holding issue-create":   personlessNoProject,
		"personless named job token holding issue-create":       personlessJob,
		"public job token holding issue-create":                 publicJob,
		"results token holding issue-create":                    resultsWithIssueCreate,
		"confirmed box sign-in approve token with issue-create": approveWithIssueCreate,
	} {
		t.Run(name, func(t *testing.T) {
			token := "refused-issue-create-" + strings.ReplaceAll(name, " ", "-")
			rig.broker.Says(token, answer)
			if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, ciphertoken.ErrNotASession) {
				t.Errorf("Verify(%s) = %v, want ErrNotASession", name, err)
			}
			if _, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, ciphertoken.ErrNotASession) {
				t.Errorf("LiveUntil(%s) = %v, want ErrNotASession", name, err)
			}
			if _, err := ciphertoken.SessionCaller(answer); !errors.Is(err, ciphertoken.ErrNotASession) {
				t.Errorf("SessionCaller(%s) = %v, want ErrNotASession", name, err)
			}
		})
	}
}

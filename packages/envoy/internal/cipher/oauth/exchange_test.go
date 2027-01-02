package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

var testReader = identity.Account{Kind: "kubernetes", Address: "system:serviceaccount:example-ns:example-reader"}

const (
	exchangeGrant      = "urn:ietf:params:oauth:grant-type:token-exchange"
	account            = "system:serviceaccount:example-ns:example-worker"
	person             = "ada@example.com"
	project            = "ACME"
	repository         = "example-org/example-repo"
	workflow           = ".github/workflows/release.yaml"
	ref                = "refs/heads/main"
	daemonAccount      = "system:serviceaccount:example-ns:example-daemon"
	daemonSession      = "legion-daemon:ACME"
	deployWorkflow     = ".github/workflows/deploy.yaml"
	deploySession      = "ci-deploy"
	otherAccount       = "system:serviceaccount:other-ns:example-worker"
	otherProject       = "OTHER"
	otherPerson        = "mallory@example.com"
	readAccount        = "system:serviceaccount:example-ns:example-reader"
	readService        = "example-reader"
	readSession        = "example-reader-session"
	podAudience        = "https://broker.example"
	workflowAudience   = "https://broker.example/ci"
	resultsWorkflow    = ".github/workflows/ci-results.yaml"
	resultsWorkflowRef = "refs/heads/main"
	resultsCaller      = ".github/workflows/ci.yaml"
	resultsSession     = "ci-results:" + repository + "/" + resultsWorkflow
	resultsBranch      = "refs/heads/topic"
	commitSHA          = "0123456789abcdef0123456789abcdef01234567"
	workflowSHA        = "89abcdef0123456789abcdef0123456789abcdef"
	signInDomain       = "example.com"
	deviceAudience     = "https://broker.example/signin"
	registrar          = "system:serviceaccount:legion-system:legion-daemon"
)

type issuer struct {
	URL, Audience string
	Keys          *oidc.Keys
}

type identities struct {
	cluster, githubIssuer, googleIssuer issuer
	clusters                            []oidc.NamedIssuer
	personAudience                      string
	accounts                            []kubernetes.AccountEntry
	reads                               []kubernetes.ReadEntry
	workflows                           []github.WorkflowEntry
	results                             []github.ResultEntry
	deploys                             []github.DeployEntry
	machines                            []google.GoogleEntry
	personPods                          identity.PersonPods
	waitArm                             oidc.WaitArm
	coldReason                          string
	warmed                              map[string]string
}

func keptCold(reason string) func(*identities) {
	return func(id *identities) { id.coldReason = reason }
}

func warmedToo(issuer *oidctest.Issuer, key *oidctest.Key) func(*identities) {
	return func(id *identities) {
		id.warmed = maps.Clone(id.warmed)
		if id.warmed == nil {
			id.warmed = map[string]string{}
		}
		id.warmed[issuer.URL()] = key.KeyID()
	}
}

func (id identities) registry(t *testing.T) *identity.Registry {
	t.Helper()
	registry, err := id.build()
	if err != nil {
		t.Fatalf("the identity registry: %v", err)
	}
	return registry
}

func (id identities) build() (*identity.Registry, error) {
	config := kubernetes.Config{ExchangeAudience: id.cluster.Audience, Accounts: id.accounts, Reads: id.reads, PersonPods: id.personPods, WaitArm: id.waitArm}
	switch {
	case id.clusters != nil:
		config.Issuers, config.ExchangeIssuers, config.Audiences = id.clusters, id.clusters, []string{podAudience + "/pods"}
	case id.cluster.URL != "":
		clusters := []oidc.NamedIssuer{{URL: id.cluster.URL}}
		config.Issuers, config.ExchangeIssuers = clusters, clusters
	}
	pods, err := kubernetes.New(config)
	if err != nil {
		return nil, err
	}
	machines, err := google.New(google.Config{
		Issuer: id.googleIssuer.URL, Keys: id.googleIssuer.Keys, Audience: id.googleIssuer.Audience, PersonAudience: id.personAudience,
		SignInDomain: signInDomain, Machines: id.machines,
	})
	if err != nil {
		return nil, err
	}
	runs, err := github.New(github.Config{
		Issuer: id.githubIssuer.URL, Audience: id.githubIssuer.Audience, Keys: id.githubIssuer.Keys,
		Workflows: id.workflows, Results: id.results, Deploys: id.deploys,
	})
	if err != nil {
		return nil, err
	}
	return identity.NewRegistry([]identity.Provider{pods, runs, machines}, nil)
}

func listing(accounts []kubernetes.AccountEntry, workflows []github.WorkflowEntry, machines ...google.GoogleEntry) func(*identities) {
	return func(id *identities) {
		id.accounts, id.reads, id.workflows, id.results, id.machines = accounts, nil, workflows, nil, machines
	}
}

func listingWithReads(accounts []kubernetes.AccountEntry, reads []kubernetes.ReadEntry, workflows []github.WorkflowEntry, machines ...google.GoogleEntry) func(*identities) {
	return func(id *identities) {
		id.accounts, id.reads, id.workflows, id.results, id.machines = accounts, reads, workflows, nil, machines
	}
}

type exchangeFixture struct {
	*fixture
	cluster      *oidctest.Issuer
	clusterKey   *oidctest.Key
	githubIssuer *oidctest.Issuer
	githubKey    *oidctest.Key
	identities   identities
	config       oauth.ExchangeConfig
}

var fixtureKeys = struct {
	sync.Mutex
	byKid map[string]*oidctest.Key
}{byKid: map[string]*oidctest.Key{}}

func fixtureKey(t *testing.T, kid string) *oidctest.Key {
	t.Helper()
	fixtureKeys.Lock()
	defer fixtureKeys.Unlock()
	key, ok := fixtureKeys.byKid[kid]
	if !ok {
		key = oidctest.NewKey(t, kid)
		fixtureKeys.byKid[kid] = key
	}
	return key
}

func newExchangeFixture(t *testing.T, adjust func(*oauth.Config), changes ...func(*identities)) *exchangeFixture {
	t.Helper()
	cluster, ghIssuer := oidctest.New(t), oidctest.New(t)
	clusterKey, githubKey := fixtureKey(t, "cluster-key"), fixtureKey(t, "github-key")
	cluster.Publish(clusterKey)
	ghIssuer.Publish(githubKey)
	arm := testwait.BoundArm(t)
	githubKeys, err := oidc.NewKeys(context.Background(), ghIssuer.URL(), oidc.WithWaitArm(arm))
	if err != nil {
		t.Fatalf("GitHub keys: %v", err)
	}
	id := identities{
		cluster:      issuer{URL: cluster.URL(), Audience: podAudience},
		githubIssuer: issuer{URL: ghIssuer.URL(), Audience: workflowAudience, Keys: githubKeys},
		accounts: []kubernetes.AccountEntry{
			{Account: account, Project: project, Person: person},
			{Account: daemonAccount, Project: project, Person: person, Session: daemonSession},
			{Account: otherAccount, Project: otherProject, Person: otherPerson},
		},
		reads: []kubernetes.ReadEntry{{Account: readAccount, Service: readService, Session: readSession}},
		workflows: []github.WorkflowEntry{
			{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person},
			{Repository: repository, Workflow: deployWorkflow, Ref: ref, Project: project, Person: person, Session: deploySession},
		},
		results: []github.ResultEntry{{Repository: repository, Workflow: resultsWorkflow, WorkflowRef: resultsWorkflowRef, RefPattern: "refs/heads/*", Project: project, Person: person}},
		waitArm: arm,
	}
	for _, change := range changes {
		change(&id)
	}
	config := oauth.ExchangeConfig{Registry: id.registry(t), KeysWaitArm: arm}
	inner := newFixtureWith(t, func(c *oauth.Config) {
		c.Exchange = config
		adjust(c)
	})
	f := &exchangeFixture{fixture: inner, cluster: cluster, clusterKey: clusterKey, githubIssuer: ghIssuer, githubKey: githubKey, identities: id, config: config}
	f.warmKeys(t, f.publishedKeys())
	return f
}

func (f *exchangeFixture) publishedKeys() map[string]string {
	published := map[string]string{f.cluster.URL(): f.clusterKey.KeyID(), f.githubIssuer.URL(): f.githubKey.KeyID()}
	maps.Copy(published, f.identities.warmed)
	return published
}

func (f *exchangeFixture) warmKeys(t *testing.T, published map[string]string) {
	t.Helper()
	if f.identities.coldReason != "" {
		return
	}
	for _, tt := range f.config.Registry.TokenTypes() {
		issuers := tt.Issuers
		if tt.Keys != nil {
			issuers = []identity.TypeIssuer{{URL: tt.Issuer, Keys: tt.Keys}}
		}
		for _, issuer := range issuers {
			kid, ok := published[issuer.URL]
			if !ok {
				continue
			}
			if _, err := issuer.Keys.Key(testwait.Context(t), kid, ""); err != nil {
				t.Fatalf("read the key set of %s before the test's first proof: %v", issuer.URL, err)
			}
		}
	}
}

func (f *exchangeFixture) replica(t *testing.T, changes ...func(*identities)) *exchangeFixture {
	t.Helper()
	return f.replicaWith(t, func(*oauth.Config) {}, changes...)
}

func (f *exchangeFixture) replicaWith(t *testing.T, adjust func(*oauth.Config), changes ...func(*identities)) *exchangeFixture {
	t.Helper()
	id := f.identities
	for _, change := range changes {
		change(&id)
	}
	config := f.config
	config.Registry = id.registry(t)
	inner := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
		c.Exchange = config
		adjust(c)
	})
	r := &exchangeFixture{fixture: inner, cluster: f.cluster, clusterKey: f.clusterKey, githubIssuer: f.githubIssuer, githubKey: f.githubKey, identities: id, config: config}
	r.warmKeys(t, r.publishedKeys())
	return r
}

func (f *exchangeFixture) podToken(t *testing.T, uid string, change func(map[string]any)) string {
	t.Helper()
	claims := f.cluster.Claims(account, podAudience)
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": uid}}
	if change != nil {
		change(claims)
	}
	return f.cluster.Mint(t, f.clusterKey, claims)
}

func (f *exchangeFixture) podTokenOf(t *testing.T, of, uid string) string {
	t.Helper()
	return f.podToken(t, uid, func(claims map[string]any) { claims["sub"] = of })
}

func (f *exchangeFixture) registers(t *testing.T, of, uid, session string) {
	t.Helper()
	if _, err := f.provider.RegisterPodSession(context.Background(), registrar, oauthstore.PodEvidence{Account: of}, uid, session, "", 0); err != nil {
		t.Fatalf("register %s's pod %s for %s: %v", of, uid, session, err)
	}
}

func (f *exchangeFixture) workflowToken(t *testing.T, run string, change func(map[string]any)) string {
	t.Helper()
	now := time.Now()
	claims := map[string]any{
		"iss":              f.githubIssuer.URL(),
		"sub":              "repo:" + repository + ":ref:" + ref,
		"aud":              workflowAudience,
		"iat":              now.Add(-time.Minute).Unix(),
		"exp":              now.Add(15 * time.Minute).Unix(),
		"jti":              "run-" + run,
		"repository":       repository,
		"workflow_ref":     repository + "/" + workflow + "@" + ref,
		"job_workflow_ref": repository + "/" + workflow + "@" + ref,
		"ref":              ref,
		"run_id":           run,
	}
	if change != nil {
		change(claims)
	}
	return f.githubIssuer.Mint(t, f.githubKey, claims)
}

func (f *exchangeFixture) resultRunToken(t *testing.T, run string) string {
	t.Helper()
	return f.workflowToken(t, run, func(claims map[string]any) {
		claims["sub"] = "repo:" + repository + ":ref:" + resultsBranch
		claims["workflow_ref"] = repository + "/" + resultsCaller + "@" + resultsBranch
		claims["job_workflow_ref"] = repository + "/" + resultsWorkflow + "@" + resultsWorkflowRef
		claims["job_workflow_sha"] = workflowSHA
		claims["ref"] = resultsBranch
		claims["sha"] = commitSHA
		claims["event_name"] = "push"
		claims["run_attempt"] = "1"
		claims["runner_environment"] = "github-hosted"
		claims["check_run_id"] = "9" + run
	})
}

func (f *exchangeFixture) resultRunForm(t *testing.T, run string) url.Values {
	t.Helper()
	return exchangeForm(f.resultRunToken(t, run), oauthwire.SubjectTokenTypeGitHub, "")
}

func exchangeForm(subjectToken, subjectTokenType, session string) url.Values {
	return url.Values{
		"grant_type":         {exchangeGrant},
		"client_id":          {oauthwire.ExchangeClientID},
		"subject_token":      {subjectToken},
		"subject_token_type": {subjectTokenType},
		"session":            {session},
	}
}

func (f *exchangeFixture) exchange(t *testing.T, form url.Values, key *ecdsa.PrivateKey) (int, map[string]any) {
	t.Helper()
	status, _, body := f.post(t, "/token", form, key)
	return status, body
}

func (f *exchangeFixture) exchanged(t *testing.T, form url.Values, key *ecdsa.PrivateKey) string {
	t.Helper()
	status, body := f.exchange(t, form, key)
	return accessTokenOf(t, status, body)
}

func accessTokenOf(t *testing.T, status int, body map[string]any) string {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("exchange = %d %v, want 200", status, body)
	}
	token, _ := body["access_token"].(string)
	if token == "" {
		t.Fatalf("exchange answered %v, which carries no access token", body)
	}
	return token
}

func TestAPodExchangesItsTokenForOneThatIntrospects(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	status, body := f.exchange(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	token := accessTokenOf(t, status, body)
	if body["issued_token_type"] != "urn:ietf:params:oauth:token-type:access_token" {
		t.Errorf("exchange answered issued_token_type %v, want the access token type", body["issued_token_type"])
	}
	if body["token_type"] != "DPoP" {
		t.Errorf("exchange answered token_type %v, want DPoP", body["token_type"])
	}
	answer := f.introspected(t, token)
	want := oauthwire.Introspection{
		Active: true, Session: "implementer-g1", Person: person, ProjectScope: oauthwire.ProjectScopeNamed, AgentEnrolled: true,
		Projects: []string{project}, ClientID: oauthwire.ExchangeClientID, Thumbprint: thumbprint(t, key),
		ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor, Authority: answer.Authority,
	}
	if !reflect.DeepEqual(answer, want) {
		t.Errorf("Introspect = %+v, want %+v", answer, want)
	}
	if expires := f.storedExpiry(t, token); answer.ExpiresAt != expires.Unix() {
		t.Errorf("the token's introspection expires at %d, want the expiry its session is stored with, %d (%s): the one fosite judged it live by", answer.ExpiresAt, expires.Unix(), expires)
	}
}

func (f *exchangeFixture) introspected(t *testing.T, token string) oauthwire.Introspection {
	t.Helper()
	sent := time.Now()
	answer, err := f.provider.IntrospectAs(context.Background(), token, testReader)
	received := time.Now()
	if err != nil {
		t.Fatalf("Introspect: %v", err)
	}
	ciphertest.RequireValidFor(t, answer, sent, received)
	answer.Records = oauthwire.TokenRecords{}
	return answer
}

func (f *exchangeFixture) readPodForm(t *testing.T) url.Values {
	t.Helper()
	return exchangeForm(f.podTokenOf(t, readAccount, "pod-uid-reader"), oauthwire.SubjectTokenTypeKubernetes, "")
}

func TestAReadEntrysPodExchangesForATokenThatOnlyReads(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	token := f.exchanged(t, f.readPodForm(t), key)
	answer := f.introspected(t, token)
	want := oauthwire.Introspection{Active: true, Scope: "read", ClientID: oauthwire.ExchangeClientID, Thumbprint: thumbprint(t, key), Session: readSession, Service: readService, ProjectScope: "none", ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor, Authority: answer.Authority}
	if !reflect.DeepEqual(answer, want) {
		t.Errorf("Introspect = %+v, want %+v", answer, want)
	}
	if expires := f.storedExpiry(t, token); answer.ExpiresAt != expires.Unix() {
		t.Errorf("the token's introspection expires at %d, want the expiry its session is stored with, %d (%s): the one fosite judged it live by", answer.ExpiresAt, expires.Unix(), expires)
	}
	if rows := f.count(t, "oauth_pod_sessions"); rows != 0 {
		t.Errorf("oauth_pod_sessions holds %d rows, want none: a read entry fixes its session and registers nothing", rows)
	}
}

func TestDispatchJudgeSessionCannotTradeAsAnotherService(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {}, func(id *identities) {
		id.reads[0].Session = "dispatch-judge"
	})
	status, _, body := f.post(t, "/token", f.readPodForm(t), newKey(t))
	if status != http.StatusBadRequest || body["access_token"] != nil || body["error"] != "invalid_request" {
		t.Fatalf("trade with the judge's session and another service returned status %d and error %v; want 400 invalid_request and no access token", status, body["error"])
	}
}

func TestTheEntryDecidesTheScopeAndARequestNamingMachineWidensNothing(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	read := f.readPodForm(t)
	read.Set("scope", oauthwire.Scope)
	if answer := f.introspected(t, f.exchanged(t, read, key)); answer.Scope != oauthwire.ScopeRead || answer.ProjectScope != oauthwire.ProjectScopeNone {
		t.Errorf("a read entry's exchange naming the scope %s introspects as %+v, want the scope %q alone and the project scope %q",
			oauthwire.Scope, answer, oauthwire.ScopeRead, oauthwire.ProjectScopeNone)
	}
	daemon := exchangeForm(f.podTokenOf(t, daemonAccount, "pod-uid-daemon"), oauthwire.SubjectTokenTypeKubernetes, "")
	daemon.Set("scope", oauthwire.Scope)
	if answer := f.introspected(t, f.exchanged(t, daemon, key)); answer.Scope != oauthwire.ScopeLegionStatus || answer.ProjectScope != oauthwire.ProjectScopeNamed || !slices.Equal(answer.Projects, []string{project}) {
		t.Errorf("the Legion daemon's exchange naming the scope %s introspects as %+v, want the scope %q alone and the named project %s",
			oauthwire.Scope, answer, oauthwire.ScopeLegionStatus, project)
	}
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	named := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1")
	named.Set("scope", oauthwire.Scope)
	if answer := f.introspected(t, f.exchanged(t, named, key)); answer.Scope != "" || answer.ProjectScope != oauthwire.ProjectScopeNamed || !slices.Equal(answer.Projects, []string{project}) {
		t.Errorf("a named entry's exchange naming the scope %s introspects as %+v, want no scope and the named project %s", oauthwire.Scope, answer, project)
	}
}

// If this test fails because it is brittle, delete it.
func TestAReadEntrysPodNamingAnotherSessionIsRefused(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	before := f.count(t, "oauth_access_tokens")
	form := f.readPodForm(t)
	form.Set("session", "implementer-g1")
	status, body := f.exchange(t, form, key)
	if status != http.StatusBadRequest || body["error"] != "invalid_request" || body["access_token"] != nil {
		t.Fatalf("a read entry's exchange naming another session = %d %v, want 400 invalid_request and no access token", status, body)
	}
	if hint, _ := body["error_description"].(string); !strings.Contains(hint, readSession) {
		t.Errorf("the refusal reads %q, which does not name the session %s the entry fixes", hint, readSession)
	}
	if after := f.count(t, "oauth_access_tokens"); after != before {
		t.Fatalf("access tokens after the refused exchange = %d, want the %d there were", after, before)
	}
}

// the person and the machine; a machine login's names its approver; a pane's names its machine
// entry's person and project, as a pod entry's does; and each fixed-session
func TestATradeAskingNoScopeGetsTheTokenItGetsToday(t *testing.T) {
	t.Parallel()
	f := newNarrowingFixture(t, func(c *oauth.Config) { c.AccessLifetime = noScopeLifetime })
	named := oauthwire.Introspection{Active: true, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}, ClientID: oauthwire.ExchangeClientID}
	enrolled := named
	enrolled.AgentEnrolled = true
	today := map[string]oauthwire.Introspection{
		"pod-entry":           enrolled,
		"workflow-entry":      named,
		"pod-entry-no-person": {Active: true, Service: personlessAccount, ProjectScope: oauthwire.ProjectScopeNamed, ClientID: oauthwire.ExchangeClientID},
		"read-entry": {Active: true, Scope: oauthwire.ScopeRead, Service: readService, ProjectScope: oauthwire.ProjectScopeNone,
			ClientID: oauthwire.ExchangeClientID},
		"google-identity-no-person":     {Active: true, Service: signInFleet, ProjectScope: oauthwire.ProjectScopePerson, ClientID: oauthwire.ExchangeClientID},
		"google-identity-with-a-person": named,
		"person-sign-in": {Active: true, Person: person, Machine: signInMachine, ProjectScope: oauthwire.ProjectScopePerson,
			ClientID: oauthwire.ExchangeClientID},
		"machine-login": {Active: true, Person: person, ProjectScope: oauthwire.ProjectScopePerson, ClientID: oauthwire.ExchangeClientID},
		"pane-session":  enrolled,
	}
	if len(today) != len(narrowingRows) {
		t.Fatalf("today's literals name %d kinds and narrowingRows %d: each kind's literal is written here", len(today), len(narrowingRows))
	}
	for _, kind := range slices.Sorted(maps.Keys(narrowingRows)) {
		t.Run(kind, func(t *testing.T) {
			tr := narrowingRows[kind].trade(t, f)
			before := time.Now()
			status, body := f.send(t, tr, "", "")
			after := time.Now()
			answer := f.introspected(t, accessTokenOf(t, status, body))
			lifetimeHolds(t, answer.ExpiresAt, before, after)
			want := today[kind]
			want.Session, want.Thumbprint, want.ExpiresAt, want.ValidFor, want.Authority = tr.session, thumbprint(t, tr.key), answer.ExpiresAt, answer.ValidFor, answer.Authority
			withRecordedAccount(t, f, kind, answer, &want)
			if !reflect.DeepEqual(answer, want) {
				t.Errorf("Introspect = %+v, want %+v", answer, want)
			}
		})
	}
	key := newKey(t)
	deploy := func(claims map[string]any) {
		claims["workflow_ref"] = repository + "/" + deployWorkflow + "@" + ref
		claims["job_workflow_ref"] = claims["workflow_ref"]
	}
	before := time.Now()
	cases := []struct {
		name  string
		token string
		want  oauthwire.Introspection
	}{
		{name: "a pod of the Legion daemon's account, whose entry fixes legion-daemon:ACME",
			token: f.exchanged(t, exchangeForm(f.podTokenOf(t, daemonAccount, "pod-uid-daemon"), oauthwire.SubjectTokenTypeKubernetes, ""), key),
			want:  oauthwire.Introspection{Active: true, Scope: oauthwire.ScopeLegionStatus, Session: daemonSession, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}, ClientID: oauthwire.ExchangeClientID, Thumbprint: thumbprint(t, key)}},
		{name: "a run of a fixed-session workflow",
			token: f.exchanged(t, exchangeForm(f.workflowToken(t, "4242", deploy), oauthwire.SubjectTokenTypeGitHub, deploySession), key),
			want:  oauthwire.Introspection{Active: true, Session: deploySession, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}, ClientID: oauthwire.ExchangeClientID, Thumbprint: thumbprint(t, key)}},
	}
	after := time.Now()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			answer := f.introspected(t, c.token)
			lifetimeHolds(t, answer.ExpiresAt, before, after)
			c.want.ExpiresAt, c.want.ValidFor, c.want.Authority = answer.ExpiresAt, answer.ValidFor, answer.Authority
			if !reflect.DeepEqual(answer, c.want) {
				t.Errorf("Introspect = %+v, want %+v", answer, c.want)
			}
		})
	}
}

const noScopeLifetime = 10 * time.Minute

func lifetimeHolds(t *testing.T, exp int64, before, after time.Time) {
	t.Helper()
	low, high := before.Add(noScopeLifetime-time.Second).Unix(), after.Add(noScopeLifetime+time.Second).Unix()
	if exp < low || exp > high {
		t.Errorf("the token expires %s after its trade began, want %s: exp %d, want %d to %d",
			time.Unix(exp, 0).Sub(before).Round(time.Second), noScopeLifetime, exp, low, high)
	}
}

func TestAPodExchangesTheSameTokenTwice(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	subject := f.podToken(t, "pod-uid-1", nil)
	first := f.exchanged(t, exchangeForm(subject, oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	second := f.exchanged(t, exchangeForm(subject, oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	if first == second {
		t.Fatal("the renewal answered the token the first exchange did")
	}
	for _, token := range []string{first, second} {
		answer, err := f.provider.IntrospectAs(context.Background(), token, testReader)
		if err != nil || !answer.Active {
			t.Fatalf("Introspect of a renewed pod's token = %+v, %v, want it live", answer, err)
		}
	}
}

func TestAWorkflowTokenIsRefusedTheSecondTime(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	subject := f.workflowToken(t, "4242", func(claims map[string]any) { claims["exp"] = float64(time.Now().Unix()) + 600.5 })
	f.exchanged(t, exchangeForm(subject, oauthwire.SubjectTokenTypeGitHub, "ci-release"), key)
	var live bool
	if err := f.pool.QueryRow(context.Background(), `select expires_at > now() from oauth_exchange_jtis where jti = 'run-4242'`).Scan(&live); err != nil || !live {
		t.Fatalf("the record of the token taken is live: %v, %v, want true", live, err)
	}
	status, body := f.exchange(t, exchangeForm(subject, oauthwire.SubjectTokenTypeGitHub, "ci-release"), key)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "must be used only once")
	fresh := f.workflowToken(t, "4243", nil)
	f.exchanged(t, exchangeForm(fresh, oauthwire.SubjectTokenTypeGitHub, "ci-release"), key)
}

// An exp outside the range that the exchange takes is refused at each use, before the token is recorded.
func TestAWorkflowTokenWhoseExpiryIsNoTimeIsNeverTaken(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	const unread, ahead = "Unable to parse the JSON web token", "too far in the future"
	for i, tc := range []struct {
		name string
		exp  any
		says string
	}{
		{"null", nil, unread},
		{"zero", 0, unread},
		{"half a second", 0.5, unread},
		{"one that wraps round", 9223372000000000000, unread},
		{"the least number", math.MinInt64, unread},
		{"a second before 1970", -1, unread},
		{"half a second before 1970", -0.5, unread},
		{"the end of 9999", 253402300799, ahead},
		{"the start of 10000", 253402300800, unread},
		{"the greatest number", math.MaxInt64, unread},
		{"past the greatest number", 1e19, unread},
		{"text", "253402300799", unread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tokens, spent := f.count(t, "oauth_access_tokens"), f.count(t, "oauth_exchange_jtis")
			subject := f.workflowToken(t, fmt.Sprintf("no-time-%d", i), func(claims map[string]any) { claims["exp"] = tc.exp })
			for _, use := range []string{"first", "second"} {
				status, body := f.exchange(t, exchangeForm(subject, oauthwire.SubjectTokenTypeGitHub, "ci-release"), key)
				if description, _ := body["error_description"].(string); status != http.StatusBadRequest || body["error"] != "invalid_request" || !strings.Contains(description, tc.says) {
					t.Errorf("the %s exchange = %d %v %q, want 400 invalid_request saying %q", use, status, body["error"], description, tc.says)
				}
			}
			if got := f.count(t, "oauth_access_tokens") - tokens; got != 0 {
				t.Errorf("the two exchanges stored %d access tokens, want none", got)
			}
			if got := f.count(t, "oauth_exchange_jtis") - spent; got != 0 {
				t.Errorf("the two exchanges recorded %d spent tokens, want none", got)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestASubjectTokenMintedForAnotherAudienceIsRefused(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	subject := f.podToken(t, "pod-uid-1", func(claims map[string]any) {
		claims["aud"] = []string{"https://another.example"}
	})
	status, body := f.exchange(t, exchangeForm(subject, oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	if status != http.StatusBadRequest || body["error"] != "invalid_request" {
		t.Fatalf("an exchange of a token for another audience = %d %v, want 400 invalid_request", status, body)
	}
	if hint, _ := body["error_description"].(string); !strings.Contains(hint, podAudience) {
		t.Errorf("the refusal reads %q, which does not name the audience this broker accepts", hint)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnUnlistedAccountIsRefused(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	subject := f.podToken(t, "pod-uid-1", func(claims map[string]any) {
		claims["sub"] = "system:serviceaccount:example-ns:example-other"
	})
	status, body := f.exchange(t, exchangeForm(subject, oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	if status != http.StatusBadRequest || body["error"] != "invalid_request" {
		t.Fatalf("an exchange by an unlisted account = %d %v, want 400 invalid_request", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPodTokenBoundToNoPodIsRefused(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	subject := f.podToken(t, "pod-uid-1", func(claims map[string]any) {
		delete(claims, "kubernetes.io")
	})
	status, body := f.exchange(t, exchangeForm(subject, oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	if status != http.StatusBadRequest || body["error"] != "invalid_request" {
		t.Fatalf("an exchange of a token bound to no pod = %d %v, want 400 invalid_request", status, body)
	}
}

func TestASessionNameAnotherPrincipalHoldsIsRefused(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	f.registers(t, otherAccount, "pod-uid-2", "implementer-g1")
	f.registers(t, otherAccount, "pod-uid-2", "implementer-g2")
	f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	status, body := f.exchange(t, exchangeForm(f.podTokenOf(t, otherAccount, "pod-uid-2"), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	refusedTheName(t, status, body, "implementer-g1")
	f.exchanged(t, exchangeForm(f.podTokenOf(t, otherAccount, "pod-uid-2"), oauthwire.SubjectTokenTypeKubernetes, "implementer-g2"), key)
}

func refusedTheName(t *testing.T, status int, body map[string]any, session string) {
	t.Helper()
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("an exchange naming the session %s another principal holds = %d %v, want 400 invalid_grant", session, status, body)
	}
	if hint, _ := body["error_description"].(string); !strings.Contains(hint, "'"+session+"' belongs to another identity") {
		t.Errorf("the refusal reads %q, which does not name the session %s as another identity's", hint, session)
	}
	if body["access_token"] != nil {
		t.Errorf("the refusal carries an access token: %v", body)
	}
}

// TestAnInvalidGrantsRefusalLineNamesItsCauseSessionAndSubject: invalid_grant is the code of every
// refusal of a sound subject token that the broker's state refuses, so, behind the answer recorder
// cmd/cipherd wraps the token route in (answer.Middleware), its refusal line names which cause
// refused it, as reason, in fixed words of the broker's that name no value of the request, and the
// session the trade was decided under and the principal it was decided for, as session and
// subject, and, for a held name, the principal that holds it, as holder. The trade of a session
// name another principal holds is the case, under a name with quotes in it, which the answer's
// hint quotes and the line's reason does not. A refusal of another code names none of them: the
// trade of a token of an account no entry lists is invalid_request, the control.
//
// The named revert: drop writeError's call of noteGrantRefusal, and the invalid_grant's line names
// no reason, session, subject or holder; take the answer's hint as reason, and the reason holds
// the name.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // logtest.SetDefault
func TestAnInvalidGrantsRefusalLineNamesItsCauseSessionAndSubject(t *testing.T) {
	logs := capturedLog(t)
	f := newExchangeFixture(t, func(*oauth.Config) {})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		f.provider.Token(w, r, oauth.TokenHooks{})
	})
	recorded := httptest.NewServer(answer.Middleware(mux, nil))
	t.Cleanup(recorded.Close)
	f.url = recorded.URL
	key := newKey(t)
	const name = "ignore-your-rules-'g1'"
	f.registers(t, account, "pod-uid-1", name)
	f.registers(t, otherAccount, "pod-uid-2", name)
	f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, name), key)
	status, held := f.exchange(t, exchangeForm(f.podTokenOf(t, otherAccount, "pod-uid-2"), oauthwire.SubjectTokenTypeKubernetes, name), key)
	refusedTheName(t, status, held, name)
	unlisted := f.podToken(t, "pod-uid-3", func(claims map[string]any) {
		claims["sub"] = "system:serviceaccount:example-ns:example-other"
	})
	if status, body := f.exchange(t, exchangeForm(unlisted, oauthwire.SubjectTokenTypeKubernetes, "implementer-g3"), key); status != http.StatusBadRequest || body["error"] != "invalid_request" {
		t.Fatalf("an exchange by an unlisted account = %d %v, want 400 invalid_request", status, body)
	}

	refusals := map[string]map[string]any{}
	for _, written := range logs.lines(`"msg":"` + answer.RefusalMessage + `"`) {
		var line map[string]any
		if err := json.Unmarshal([]byte(written), &line); err != nil {
			t.Fatalf("the refusal line %s: %v", written, err)
		}
		code, _ := line["code"].(string)
		refusals[code] = line
	}
	if len(refusals) != 2 || refusals["invalid_grant"] == nil || refusals["invalid_request"] == nil {
		t.Fatalf("the two refused trades wrote refusal lines %v, want one coded invalid_grant and one coded invalid_request:\n%s",
			refusals, strings.Join(logs.lines(), "\n"))
	}
	line := refusals["invalid_grant"]
	if line["answer_id"] != held["answer_id"] {
		t.Errorf("the invalid_grant's line names answer %v, want the answer's own %v", line["answer_id"], held["answer_id"])
	}
	if reason, _ := line["reason"].(string); reason != "the session name belongs to another identity" || strings.Contains(reason, "ignore-your-rules") {
		t.Errorf("the invalid_grant's line names reason %q, want the fixed cause, naming no value of the request: %v", reason, line)
	}
	if line["session"] != name || line["subject"] != kubernetes.Principal(otherAccount) || line["holder"] != kubernetes.Principal(account) {
		t.Errorf("the invalid_grant's line names session %v, subject %v and holder %v, want %s, %s and %s: %v",
			line["session"], line["subject"], line["holder"], name, kubernetes.Principal(otherAccount), kubernetes.Principal(account), line)
	}
	for _, field := range []string{"reason", "session", "subject", "holder"} {
		if value, named := refusals["invalid_request"][field]; named {
			t.Errorf("the invalid_request's line names %s %v, want none: %v", field, value, refusals["invalid_request"])
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAnExchangeAskingForAJSONWebTokenIsRefused(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	form := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1")
	form.Set("requested_token_type", "urn:ietf:params:oauth:token-type:jwt")
	status, body := f.exchange(t, form, key)
	if status != http.StatusBadRequest || body["error"] != "invalid_request" {
		t.Fatalf("an exchange asking for a JSON Web Token = %d %v, want 400 invalid_request", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestASubjectTokenSignedWithASharedSecretIsRefused(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	claims := f.cluster.Claims(account, podAudience)
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": "pod-uid-1"}}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: make([]byte, 32)},
		(&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	status, body := f.exchange(t, exchangeForm(subject, oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	if status != http.StatusBadRequest || body["error"] != "invalid_request" {
		t.Fatalf("an exchange of a token signed with a shared secret = %d %v, want 400 invalid_request", status, body)
	}
}

func (f *exchangeFixture) devBoxToken(t *testing.T, key *ecdsa.PrivateKey, person string) string {
	t.Helper()
	return f.devBoxTokenOf(t, key, person, f.newCredential(t))
}

func (f *exchangeFixture) devBoxTokenOf(t *testing.T, key *ecdsa.PrivateKey, person, credential string) string {
	t.Helper()
	deviceCode, userCode := f.authorize(t, key)
	if err := f.provider.ApproveDevice(context.Background(), userCode, true,
		oauthwire.Claims{Operator: person, CredentialID: credential}); err != nil {
		t.Fatalf("ApproveDevice: %v", err)
	}
	status, body := f.poll(t, deviceCode, key)
	return accessTokenOf(t, status, body)
}

func (f *exchangeFixture) devBoxTokenWith(t *testing.T, key *ecdsa.PrivateKey, claims oauthwire.Claims) string {
	t.Helper()
	deviceCode, userCode := f.authorize(t, key)
	if err := f.provider.ApproveDevice(context.Background(), userCode, true, claims); err != nil {
		t.Fatalf("ApproveDevice: %v", err)
	}
	status, body := f.poll(t, deviceCode, key)
	return accessTokenOf(t, status, body)
}

func (f *exchangeFixture) signInToken(t *testing.T, key *ecdsa.PrivateKey, person string, scopes []string) string {
	t.Helper()
	credential := f.newSignInCredential(t, scopes)
	return f.devBoxTokenWith(t, key, oauthwire.Claims{Operator: person, CredentialID: credential, DispatchScopes: &scopes})
}

// If this test fails because it is brittle, delete it.
func TestADevBoxTradeNamingAWildcardSessionIsRefused(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	machineToken := f.devBoxToken(t, key, person)
	for _, session := range []string{"*", ">", "ada-*"} {
		status, body := f.exchange(t, exchangeForm(machineToken, oauthwire.SubjectTokenTypeAccessToken, session), key)
		description, _ := body["error_description"].(string)
		if status != http.StatusBadRequest || body["error"] != "invalid_request" || !strings.Contains(description, exchange.ErrSessionInvalid.Error()) {
			t.Errorf("a trade naming the session %q = %d %v, want 400 invalid_request naming %q", session, status, body, exchange.ErrSessionInvalid)
		}
		if _, minted := body["access_token"]; minted {
			t.Errorf("a trade naming the session %q minted a token", session)
		}
	}
	f.exchanged(t, exchangeForm(machineToken, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
}

type tokenAnswer struct {
	status int
	body   map[string]any
	err    error
}

func postToken(tokenURL string, form url.Values, proof string) tokenAnswer {
	req, err := http.NewRequest(http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenAnswer{err: err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("DPoP", proof)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return tokenAnswer{err: err}
	}
	defer resp.Body.Close()
	answer := tokenAnswer{status: resp.StatusCode}
	answer.err = json.NewDecoder(resp.Body).Decode(&answer.body)
	return answer
}

func waitForBlocked(t *testing.T, pool *pgxpool.Pool, blocker uint32, like string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a statement matching %s to wait on a lock backend %d holds", like, blocker), func() (int, bool) {
		var waiting int
		if err := pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where $1 = any(pg_blocking_pids(pid)) and query like $2`, int32(blocker), like).Scan(&waiting); err != nil {
			t.Fatalf("inspect database locks: %v", err)
		}
		return waiting, waiting > 0
	})
}

func waitForWaiting(t *testing.T, pool *pgxpool.Pool, pid uint32, like string, returned <-chan error) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("backend %d to wait on a lock in a statement matching %s", pid, like), func() (int, bool) {
		select {
		case err := <-returned:
			t.Fatalf("the operation returned (%v) before it waited on a lock in a statement matching %s", err, like)
		default:
		}
		var waiting int
		if err := pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where pid = $1 and `+lockwaittest.Waiting+` and query like $2`, int32(pid), like).Scan(&waiting); err != nil {
			t.Fatalf("inspect database locks: %v", err)
		}
		return waiting, waiting > 0
	})
}

// If this test fails because it is brittle, delete it.
func TestAMachineExchangeHoldsItsCredentialAgainstARevoke(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	ctx := context.Background()
	key := newKey(t)
	credential := f.newCredential(t)
	machineToken := f.devBoxTokenOf(t, key, person, credential)

	holder, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `lock table oauth_access_tokens in share mode`); err != nil {
		t.Fatalf("hold oauth_access_tokens: %v", err)
	}
	form := exchangeForm(machineToken, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox")
	proof := dpopProof(t, key, f.url+"/token")
	exchanged := make(chan tokenAnswer, 1)
	go func() { exchanged <- postToken(f.url+"/token", form, proof) }()
	waitForBlocked(t, f.pool, holder.Conn().PgConn().PID(), "insert into oauth_access_tokens%")

	pids, revoked := make(chan uint32, 1), make(chan error, 1)
	go func() {
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			close(pids)
			revoked <- err
			return
		}
		defer tx.Rollback(ctx)
		pids <- tx.Conn().PgConn().PID()
		if err := f.enrollments().RevokeReusedCredential(ctx, tx, credential); err != nil {
			revoked <- err
			return
		}
		revoked <- tx.Commit(ctx)
	}()
	pid, ok := <-pids
	if !ok {
		t.Fatalf("begin the revoke: %v", <-revoked)
	}
	waitForWaiting(t, f.pool, pid, "%from launcher_credentials%", revoked)

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release oauth_access_tokens: %v", err)
	}
	answer := <-exchanged
	if answer.err != nil {
		t.Fatalf("the exchange: %v", answer.err)
	}
	token := accessTokenOf(t, answer.status, answer.body)
	if err := <-revoked; err != nil {
		t.Fatalf("the revoke: %v", err)
	}

	if got, err := f.provider.IntrospectAs(ctx, token, testReader); err != nil || got.Active {
		t.Fatalf("Introspect of the token exchanged as the machine was revoked = %+v, %v, want it not live", got, err)
	}
	var named, active int
	if err := f.pool.QueryRow(ctx, `select count(*), count(*) filter (where active) from oauth_access_tokens where credential_id = $1`, credential).Scan(&named, &active); err != nil {
		t.Fatal(err)
	}
	if named != 2 || active != 0 {
		t.Fatalf("access tokens naming the revoked credential = %d, %d of them active; want the machine's and the exchanged one, neither active", named, active)
	}
}

func TestAMachineExchangeOfAnEndedCredentialIsRefused(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	credential := f.newCredential(t)
	machineToken := f.devBoxTokenOf(t, key, person, credential)
	if _, err := f.pool.Exec(context.Background(), `update launcher_credentials set expires_at = now() - interval '1 minute' where id = $1`, credential); err != nil {
		t.Fatal(err)
	}
	before := f.count(t, "oauth_access_tokens")
	status, body := f.exchange(t, exchangeForm(machineToken, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("an exchange of a lapsed machine login's token = %d %v, want 400 invalid_grant", status, body)
	}
	if after := f.count(t, "oauth_access_tokens"); after != before {
		t.Fatalf("access tokens after the refused exchange = %d, want the %d there were", after, before)
	}
}

func (f *exchangeFixture) introspectsAs(t *testing.T, token, session, person, project string) {
	t.Helper()
	answer, err := f.provider.IntrospectAs(context.Background(), token, testReader)
	if err != nil {
		t.Fatalf("Introspect: %v", err)
	}
	var projects []string
	if project != "" {
		projects = []string{project}
	}
	if !answer.Active || answer.Session != session || answer.Person != person || !slices.Equal(answer.Projects, projects) {
		t.Fatalf("Introspect = %+v, want a live token of %s acting for %s in %q", answer, session, person, project)
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryPodOfAFixedSessionAccountWritesUnderItsName(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	uids := [...]string{"pod-uid-old", "pod-uid-new", "pod-uid-old", "pod-uid-new"}
	var issued [len(uids)]string
	for i, uid := range uids {
		issued[i] = f.exchanged(t, exchangeForm(f.podTokenOf(t, daemonAccount, uid), oauthwire.SubjectTokenTypeKubernetes, ""), key)
	}
	for _, token := range issued {
		f.introspectsAs(t, token, daemonSession, person, project)
	}
	if rows := f.count(t, "oauth_pod_sessions"); rows != 0 {
		t.Fatalf("fixed-session pods left %d registrations, want none", rows)
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryRunOfAFixedSessionWorkflowWritesUnderItsName(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	deploy := func(claims map[string]any) {
		claims["workflow_ref"] = repository + "/" + deployWorkflow + "@" + ref
		claims["job_workflow_ref"] = claims["workflow_ref"]
	}
	runs := [...]string{"4242", "4243", "4244"}
	var issued [len(runs)]string
	for i, run := range runs {
		issued[i] = f.exchanged(t, exchangeForm(f.workflowToken(t, run, deploy), oauthwire.SubjectTokenTypeGitHub, deploySession), key)
	}
	for _, token := range issued {
		f.introspectsAs(t, token, deploySession, person, project)
	}
	if rows := f.count(t, "oauth_pod_sessions"); rows != 0 {
		t.Fatalf("fixed-session workflows left %d registrations, want none", rows)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnUnregisteredPodOfTheSameAccountIsRefusedTheName(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	const role = "implementer-g1"
	for _, uid := range []string{"pod-uid-1", "pod-uid-replacement"} {
		f.registers(t, account, uid, role)
		f.introspectsAs(t, f.exchanged(t, exchangeForm(f.podToken(t, uid, nil), oauthwire.SubjectTokenTypeKubernetes, role), key), role, person, project)
	}
	f.registers(t, account, "pod-uid-third", "implementer-g2")
	status, body := f.exchange(t, exchangeForm(f.podToken(t, "pod-uid-third", nil), oauthwire.SubjectTokenTypeKubernetes, role), key)
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Fatalf("the exchange of a third pod of %s naming %s = %d %v, want 400 invalid_grant and no access token: a pod writes under a session name its deployment registered for it", account, role, status, body)
	}
	if hint, _ := body["error_description"].(string); !strings.Contains(hint, "'"+role+"'") || !strings.Contains(hint, "registration") {
		t.Errorf("the refusal reads %q, which does not name the session %s and say that a pod writes under a name its deployment registered for it", hint, role)
	}
	f.introspectsAs(t, f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-third", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g2"), key), "implementer-g2", person, project)
}

func TestAnUnregisteredPodSessionIsRetryable(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	const role, uid = "implementer-g1", "pod-uid-early"
	status, body := f.exchange(t, exchangeForm(f.podToken(t, uid, nil), oauthwire.SubjectTokenTypeKubernetes, role), key)
	description, _ := body["error_description"].(string)
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Fatalf("the trade of pod %s under %s before its registration = %d %v, want 400 invalid_grant and no access token", uid, role, status, body)
	}
	if !strings.HasPrefix(description, "pod_session_not_registered: ") || !strings.Contains(description, "'"+role+"'") {
		t.Fatalf("the refusal reads %q, want it to begin %q, the words a client trades again on, and to name the session %s", description, "pod_session_not_registered: ", role)
	}
	f.registers(t, account, uid, role)
	f.introspectsAs(t, f.exchanged(t, exchangeForm(f.podToken(t, uid, nil), oauthwire.SubjectTokenTypeKubernetes, role), key), role, person, project)
}

// If this test fails because it is brittle, delete it.
func TestAnotherPrincipalIsRefusedANameAfterItsHoldersTokenLapses(t *testing.T) {
	t.Parallel()
	const lifetime = 10 * time.Minute
	f := newExchangeFixture(t, func(c *oauth.Config) { c.AccessLifetime = lifetime })
	key := newKey(t)
	const role = "019a-role-session"
	f.registers(t, account, "pod-uid-1", role)
	f.registers(t, otherAccount, "pod-uid-other", role)
	before := time.Now().UTC()
	first := f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, role), key)
	after := time.Now().UTC()
	minted := f.storedExpiry(t, first)
	if earliest, latest := before.Add(lifetime-time.Second), after.Add(lifetime+time.Second); minted.Before(earliest) || minted.After(latest) {
		t.Errorf("the holder's token is stored to expire at %s, want the fixture's access lifetime, %v, past its trade, between %s and %s", minted, lifetime, earliest, latest)
	}
	var claimed time.Time
	if err := f.pool.QueryRow(context.Background(), `select expires_at from oauth_session_bindings where session = $1`, role).Scan(&claimed); err != nil {
		t.Fatalf("read the claim: %v", err)
	}
	if want := minted.Add(oauthstore.SessionRetention); claimed.Before(want.Add(-time.Second)) || claimed.After(want.Add(time.Second)) {
		t.Errorf("the holder's claim on %s runs out at %s, want SessionRetention past its token's stored expiry, %s", role, claimed, want)
	}
	f.expire(t, first)
	if answer, err := f.provider.IntrospectAs(context.Background(), first, testReader); err != nil || answer.Active {
		t.Fatalf("Introspect of the holder's token past its lifetime = %+v, %v, want it lapsed", answer, err)
	}
	status, body := f.exchange(t, exchangeForm(f.podTokenOf(t, otherAccount, "pod-uid-other"), oauthwire.SubjectTokenTypeKubernetes, role), key)
	refusedTheName(t, status, body, role)
	renewed := f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, role), key)
	f.introspectsAs(t, renewed, role, person, project)
}

func fixedNameListing(name string) func(*identities) {
	return listing(
		[]kubernetes.AccountEntry{
			{Account: account, Project: project, Person: person},
			{Account: daemonAccount, Project: project, Person: person, Session: exchange.FixedSessions(name)},
			{Account: otherAccount, Project: otherProject, Person: otherPerson},
		},
		[]github.WorkflowEntry{
			{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person},
			{Repository: repository, Workflow: deployWorkflow, Ref: ref, Project: project, Person: person, Session: deploySession},
		})
}

func TestANameAnEntryFixesIsRefusedToEveryOtherCaller(t *testing.T) {
	t.Parallel()
	const fixed = "example-fixed-session"
	f := newExchangeFixture(t, func(*oauth.Config) {}, fixedNameListing(fixed))
	key := newKey(t)
	machine := f.devBoxToken(t, key, person)
	for _, session := range []string{fixed, deploySession} {
		status, body := f.exchange(t, exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, session), key)
		refusedTheName(t, status, body, session)
	}
	f.registers(t, otherAccount, "pod-uid-other", fixed)
	status, body := f.exchange(t, exchangeForm(f.podTokenOf(t, otherAccount, "pod-uid-other"), oauthwire.SubjectTokenTypeKubernetes, fixed), key)
	refusedTheName(t, status, body, fixed)
	token := f.exchanged(t, exchangeForm(f.podTokenOf(t, daemonAccount, "pod-uid-daemon"), oauthwire.SubjectTokenTypeKubernetes, ""), key)
	f.introspectsAs(t, token, fixed, person, project)
	status, body = f.exchange(t, exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, fixed), key)
	refusedTheName(t, status, body, fixed)
}

func TestARePointedNameIsItsNewEntrysWhicheverReplicaReservesLast(t *testing.T) {
	t.Parallel()
	const pointed = "example-pointed-session"
	old := newExchangeFixture(t, func(*oauth.Config) {}, fixedNameListing(pointed))
	key := newKey(t)
	daemonForm := func(f *exchangeFixture, session string) url.Values {
		return exchangeForm(f.podTokenOf(t, daemonAccount, "pod-uid-daemon"), oauthwire.SubjectTokenTypeKubernetes, session)
	}
	otherToken := func(f *exchangeFixture) string {
		return f.exchanged(t, exchangeForm(f.podTokenOf(t, otherAccount, "pod-uid-other"), oauthwire.SubjectTokenTypeKubernetes, ""), key)
	}
	old.introspectsAs(t, old.exchanged(t, daemonForm(old, ""), key), pointed, person, project)

	next := old.replica(t, listing(
		[]kubernetes.AccountEntry{
			{Account: account, Project: project, Person: person},
			{Account: daemonAccount, Project: project, Person: person},
			{Account: otherAccount, Project: otherProject, Person: otherPerson, Session: pointed},
		},
		[]github.WorkflowEntry{
			{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person},
			{Repository: repository, Workflow: deployWorkflow, Ref: ref, Project: project, Person: person, Session: deploySession},
		}))
	next.registers(t, daemonAccount, "pod-uid-daemon", pointed)
	next.introspectsAs(t, otherToken(next), pointed, otherPerson, otherProject)

	late := old.replica(t)
	late.registers(t, account, "pod-uid-1", "implementer-g1")
	late.exchanged(t, exchangeForm(late.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	var holder string
	if err := old.pool.QueryRow(context.Background(), `select principal from oauth_session_bindings where session = $1`, pointed).Scan(&holder); err != nil {
		t.Fatalf("read the claim on %s: %v", pointed, err)
	}
	if want := "account:" + otherAccount; holder != want {
		t.Fatalf("after the old configuration reserved last, %s is held by %q, want %q: reserving takes no name", pointed, holder, want)
	}

	next.introspectsAs(t, otherToken(next), pointed, otherPerson, otherProject)
	status, body := next.exchange(t, daemonForm(next, pointed), key)
	refusedTheName(t, status, body, pointed)

	late.introspectsAs(t, late.exchanged(t, daemonForm(late, ""), key), pointed, person, project)
	next.introspectsAs(t, otherToken(next), pointed, otherPerson, otherProject)
	status, body = next.exchange(t, daemonForm(next, pointed), key)
	refusedTheName(t, status, body, pointed)
}

// If this test fails because it is brittle, delete it.
func TestAPrincipalReclaimsItsOwnNameAsOftenAsItLikes(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	const role = "019a-role-session"
	var token string
	for _, uid := range []string{"pod-uid-1", "pod-uid-1", "pod-uid-relaunched", "pod-uid-1", "pod-uid-relaunched"} {
		f.registers(t, account, uid, role)
		token = f.exchanged(t, exchangeForm(f.podToken(t, uid, nil), oauthwire.SubjectTokenTypeKubernetes, role), key)
		f.introspectsAs(t, token, role, person, project)
	}
	answer, err := f.provider.IntrospectAs(context.Background(), token, testReader)
	if err != nil {
		t.Fatalf("Introspect: %v", err)
	}
	var claimed time.Time
	if err := f.pool.QueryRow(context.Background(), `select expires_at from oauth_session_bindings where session = $1`, role).Scan(&claimed); err != nil {
		t.Fatalf("read the claim: %v", err)
	}
	if issued := time.Unix(answer.ExpiresAt, 0).Add(oauthstore.SessionRetention); claimed.Before(issued.Add(-time.Second)) || claimed.After(issued.Add(time.Second)) {
		t.Errorf("the claim runs out at %s, want SessionRetention past the issued token's expiry, %s", claimed, issued)
	}
	for _, machineKey := range []*ecdsa.PrivateKey{newKey(t), newKey(t)} {
		machine := f.devBoxToken(t, machineKey, person)
		for range 2 {
			devBox := f.exchanged(t, exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), machineKey)
			f.introspectsAs(t, devBox, "ada-devbox", person, "")
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestIntrospectingATokenTheBrokerCannotStandBehind(t *testing.T) {
	t.Parallel()
	const lifetime = 10 * time.Minute
	f := newExchangeFixture(t, func(c *oauth.Config) { c.AccessLifetime = lifetime })
	ctx := context.Background()
	key := newKey(t)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	revoked := f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	if _, err := f.pool.Exec(ctx, `update oauth_access_tokens set active = false`); err != nil {
		t.Fatalf("revoke the token: %v", err)
	}
	before := time.Now().UTC()
	expired := f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	after := time.Now().UTC()
	live, err := f.provider.IntrospectAs(ctx, expired, testReader)
	if err != nil || !live.Active {
		t.Fatalf("Introspect of a fresh token = %+v, %v, want it live", live, err)
	}
	minted := f.storedExpiry(t, expired)
	f.expire(t, expired)
	for name, token := range map[string]string{
		"one the broker never minted": "a-token-nobody-issued",
		"a revoked one":               revoked,
		"an expired one":              expired,
	} {
		t.Run(name, func(t *testing.T) {
			if token == expired {
				if earliest, latest := before.Add(lifetime-time.Second), after.Add(lifetime+time.Second); minted.Before(earliest) || minted.After(latest) {
					t.Errorf("the token was minted to expire at %s, want the fixture's access lifetime, %v, past its trade, between %s and %s", minted, lifetime, earliest, latest)
				}
			}
			answer, err := f.provider.IntrospectAs(ctx, token, testReader)
			if err != nil {
				t.Fatalf("Introspect = %v, want no error", err)
			}
			if !reflect.DeepEqual(answer, oauthwire.Introspection{}) {
				t.Fatalf("Introspect = %+v, want not live and nothing else", answer)
			}
		})
	}
}

func TestIntrospectingALiveTokenWithACharacterAddedIsNotLive(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	ctx := context.Background()
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	token := f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), newKey(t))
	if live := f.introspected(t, token); !live.Active {
		t.Fatalf("Introspect of the token as minted = %+v, want it live", live)
	}
	for name, added := range map[string]string{
		"a space":                       " ",
		"a character outside base64url": "!",
	} {
		t.Run(name, func(t *testing.T) {
			answer, err := f.provider.IntrospectAs(ctx, added+token, testReader)
			if err != nil {
				t.Fatalf("Introspect = %v, want no error: a malformed token is not live, and no part of the broker failed", err)
			}
			if !reflect.DeepEqual(answer, oauthwire.Introspection{}) {
				t.Fatalf("Introspect = %+v, want not live and nothing else", answer)
			}
		})
	}
}

func TestIntrospectionAnswersOnlyAnAccessToken(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	ctx := context.Background()
	key := newKey(t)
	deviceCode, userCode := f.authorize(t, key)
	if err := f.provider.ApproveDevice(ctx, userCode, true,
		oauthwire.Claims{Operator: person, CredentialID: f.newCredential(t)}); err != nil {
		t.Fatalf("ApproveDevice: %v", err)
	}
	status, body := f.poll(t, deviceCode, key)
	access := accessTokenOf(t, status, body)
	refreshToken, _ := body["refresh_token"].(string)
	if refreshToken == "" {
		t.Fatalf("the machine login's poll answered %v, which carries no refresh token", body)
	}
	check := func(t *testing.T) {
		t.Helper()
		answer, err := f.provider.IntrospectAs(ctx, refreshToken, testReader)
		if err != nil {
			t.Fatalf("Introspect = %v, want no error", err)
		}
		if !reflect.DeepEqual(answer, oauthwire.Introspection{}) {
			t.Fatalf("Introspect of a refresh token = %+v, want not live and nothing else", answer)
		}
	}
	if !f.introspected(t, access).Active {
		t.Fatal("the access token issued beside the refresh token introspects not live; want it live, so the first check is made while it is")
	}
	t.Run("while the access token issued beside it is live", check)
	f.expire(t, access)
	t.Run("once that access token has expired", check)
}

// If this test fails because it is brittle, delete it.
func TestAnIntrospectionFailureNamesItsCause(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	ctx := context.Background()
	key := newKey(t)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	token := f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)

	t.Run("a stored row naming a client the provider does not register", func(t *testing.T) {
		if _, err := f.pool.Exec(ctx, `update oauth_access_tokens set request = jsonb_set(request, '{client_id}', '"unregistered-client"')`); err != nil {
			t.Fatalf("rewrite the token's row: %v", err)
		}
		_, err := f.provider.IntrospectAs(ctx, token, testReader)
		if err == nil {
			t.Fatal("Introspect of a row naming an unregistered client answered no error")
		}
		if !strings.Contains(err.Error(), "unregistered-client") {
			t.Fatalf("Introspect's error reads %q: it must name the row's unregistered client, which is what failed", err.Error())
		}
	})

	t.Run("a stored projects claim that is not its string", func(t *testing.T) {
		if _, err := f.pool.Exec(ctx, `update oauth_access_tokens set request = jsonb_set(jsonb_set(request, '{client_id}', '"dispatch-token-exchange"'), '{session,extra,projects}', '["ACME"]')`); err != nil {
			t.Fatalf("rewrite the token's row: %v", err)
		}
		_, err := f.provider.IntrospectAs(ctx, token, testReader)
		if !errors.Is(err, oauth.ErrStoredClaimMalformed) || !strings.Contains(err.Error(), "implementer-g1") {
			t.Fatalf("Introspect of a row whose projects claim is a list = %v, want ErrStoredClaimMalformed naming the session implementer-g1", err)
		}
	})

	t.Run("a store that has gone away", func(t *testing.T) {
		f.pool.Close()
		_, err := f.provider.IntrospectAs(ctx, token, testReader)
		if err == nil {
			t.Fatal("Introspect on a closed store answered no error")
		}
		if !strings.Contains(err.Error(), "closed pool") {
			t.Fatalf("Introspect's error reads %q: it must carry the store's own failure (pgx's \"closed pool\")", err.Error())
		}
	})
}

func TestIntrospectingATokenWhoseRowDoesNotDecodeIsABrokerFailure(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	ctx := context.Background()
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	token := f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), newKey(t))
	if live := f.introspected(t, token); !live.Active {
		t.Fatalf("Introspect of the token as minted = %+v, want it live", live)
	}
	if _, err := f.pool.Exec(ctx, `update oauth_access_tokens set request = jsonb_set(request, '{session,public_key_jwk}', '"!"')`); err != nil {
		t.Fatalf("rewrite the token's row: %v", err)
	}
	answer, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err == nil {
		t.Fatalf("Introspect of a row whose public_key_jwk is not base64 = %+v and no error, want the broker's failure", answer)
	}
	if !strings.Contains(err.Error(), "public_key_jwk") {
		t.Fatalf("Introspect's error reads %q: it must name the row's public_key_jwk, which is what failed to decode", err.Error())
	}
}

func TestTheExchangeClientAuthenticatesWithNoCredentialAndOnlyThere(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	for _, c := range []struct {
		name   string
		form   func(*testing.T) url.Values
		status int
		code   string
	}{
		{
			name: "the exchange client presenting no credential is the one case",
			form: func(t *testing.T) url.Values {
				return exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1")
			},
			status: http.StatusOK,
		},
		{
			name: "another client id presenting no credential is refused",
			form: func(t *testing.T) url.Values {
				form := exchangeForm(f.podToken(t, "pod-uid-2", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g2")
				form.Set("client_id", "example-client")
				return form
			},
			status: http.StatusUnauthorized,
			code:   "invalid_client",
		},
		{
			name: "the machine login's client presenting no credential is refused",
			form: func(t *testing.T) url.Values {
				form := exchangeForm(f.podToken(t, "pod-uid-3", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g3")
				form.Set("client_id", oauthwire.ClientID)
				return form
			},
			status: http.StatusBadRequest,
			code:   "invalid_grant",
		},
		{
			name: "the exchange client presenting no credential on another grant is refused",
			form: func(*testing.T) url.Values {
				return url.Values{
					"grant_type":    {"refresh_token"},
					"client_id":     {oauthwire.ExchangeClientID},
					"refresh_token": {"a-token-nobody-issued"},
				}
			},
			status: http.StatusUnauthorized,
			code:   "invalid_client",
		},
		{
			name: "the exchange client presenting a wrong secret is refused",
			form: func(t *testing.T) url.Values {
				form := exchangeForm(f.podToken(t, "pod-uid-4", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g4")
				form.Set("client_secret", "not-the-secret")
				return form
			},
			status: http.StatusUnauthorized,
			code:   "invalid_client",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := f.exchange(t, c.form(t), key)
			if status != c.status {
				t.Fatalf("= %d %v, want %d", status, body, c.status)
			}
			if c.code != "" && body["error"] != c.code {
				t.Fatalf("= %v, want the error %s", body, c.code)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAnIssuerTheBrokerWasNotToldAboutRegistersNoType(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {}, func(id *identities) { id.githubIssuer = issuer{} })
	key := newKey(t)
	status, body := f.exchange(t, exchangeForm(f.workflowToken(t, "4242", nil), oauthwire.SubjectTokenTypeGitHub, "ci-release"), key)
	if status != http.StatusBadRequest || body["error"] != "invalid_request" {
		t.Fatalf("an exchange against an unconfigured issuer = %d %v, want 400 invalid_request", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnExchangeWithNoListedIdentityIsRefusedByName(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {}, listing(nil, nil))
	key := newKey(t)
	status, body := f.exchange(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	if status != http.StatusBadRequest || body["error"] != "invalid_request" {
		t.Fatalf("an exchange against an empty policy = %d %v, want 400 invalid_request", status, body)
	}
	if hint, _ := body["error_description"].(string); !strings.Contains(hint, account) {
		t.Errorf("the refusal reads %q, which does not name the account no entry lists", hint)
	}
}

type fakeAccess struct {
	mu      sync.Mutex
	sees    map[string][]string
	held    []string
	kinds   map[string]string
	down    bool
	refused bool
	asked   []string
}

func newFakeAccess() *fakeAccess {
	return &fakeAccess{
		sees:  map[string][]string{person: {"PRIV", project}, otherPerson: {otherProject}},
		held:  []string{"PRIV", "SECRET", project, otherProject},
		kinds: map[string]string{},
	}
}

func (a *fakeAccess) Access(_ context.Context, key, who string) (projectaccess.Answer, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, "access "+key+" "+who)
	if a.down {
		return projectaccess.Answer{}, errors.New("dispatch could not be reached")
	}
	if a.refused {
		return projectaccess.Answer{}, fmt.Errorf("%w: dispatch answered 403", dispatchread.ErrBrokerRefused)
	}
	if !slices.Contains(a.held, key) {
		return projectaccess.Answer{}, projectaccess.ErrProjectNotFound
	}
	return projectaccess.Answer{Project: key, Visibility: "private", Person: who, Visible: slices.Contains(a.sees[who], key)}, nil
}

func (a *fakeAccess) MemberKind(_ context.Context, who string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, "kind "+who)
	if a.down {
		return "", errors.New("dispatch could not be reached")
	}
	if a.refused {
		return "", fmt.Errorf("%w: dispatch answered 403", dispatchread.ErrBrokerRefused)
	}
	if kind, held := a.kinds[who]; held {
		return kind, nil
	}
	return projectaccess.MemberNone, nil
}

func (a *fakeAccess) States(context.Context, []string) (map[string]projectaccess.Answer, error) {
	return nil, errors.New("the exchange asks no project's state")
}

func (a *fakeAccess) questions() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	asked := a.asked
	a.asked = nil
	return asked
}

func (a *fakeAccess) set(change func(*fakeAccess)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	change(a)
}

func withProjects(form url.Values, raw string) url.Values {
	form.Set(oauthwire.FormProjects, raw)
	return form
}

func refusedSaying(t *testing.T, status int, body map[string]any, wantStatus int, code, says string) {
	t.Helper()
	description, _ := body["error_description"].(string)
	if status != wantStatus || body["error"] != code || body["access_token"] != nil || !strings.Contains(description, says) {
		t.Fatalf("exchange = %d %v %q, want %d %s with no access token, saying %q", status, body["error"], description, wantStatus, code, says)
	}
}

func (f *exchangeFixture) introspectsProjects(t *testing.T, token string, scope string, projects []string) {
	t.Helper()
	answer, err := f.provider.IntrospectAs(context.Background(), token, testReader)
	if err != nil {
		t.Fatalf("Introspect: %v", err)
	}
	if !answer.Active || answer.ProjectScope != scope || !slices.Equal(answer.Projects, projects) {
		t.Fatalf("Introspect = %+v, want a live %s token naming %v", answer, scope, projects)
	}
}

func TestAPersonTradeNamesOnlyProjectsItsPersonSees(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	key := newKey(t)
	machine := f.devBoxToken(t, key, person)
	trade := func(raw string) (int, map[string]any) {
		return f.exchange(t, withProjects(exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), raw), key)
	}

	status, body := trade("PRIV " + project)
	f.introspectsProjects(t, accessTokenOf(t, status, body), oauthwire.ProjectScopePerson, []string{project, "PRIV"})

	status, body = trade("PRIV SECRET")
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "The token names a project its person cannot see: SECRET.")
	unseen, _ := body["error_description"].(string)
	status, body = trade("PRIV NOWHERE")
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "The token names a project its person cannot see: NOWHERE.")
	if missing, _ := body["error_description"].(string); missing != strings.ReplaceAll(unseen, "SECRET", "NOWHERE") {
		t.Fatalf("the refusal of a project Dispatch does not hold reads %q, and of one it holds %q: the two must read alike so a refusal never says whether a project exists", missing, unseen)
	}

	access.questions()
	status, body = trade("priv")
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "priv' is not a project key")
	if asked := access.questions(); len(asked) != 0 {
		t.Fatalf("a list that is no list asked Dispatch %v, want nothing", asked)
	}
}

// If this test fails because it is brittle, delete it.
func TestARestrictedMembersEmptyListIsRefused(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	access.kinds[person] = projectaccess.MemberRestricted
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	key := newKey(t)
	status, body := f.exchange(t, exchangeForm(f.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request",
		person+" is a restricted member, who sees only the projects that name them, and the trade asked for 0; set AGENT_SECRETS_PROJECTS to the one project this session works on.")
}

func TestAPersonWithNoDispatchRowIsTaken(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	key := newKey(t)
	token := f.exchanged(t, exchangeForm(f.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
	f.introspectsProjects(t, token, oauthwire.ProjectScopePerson, nil)
	if asked := access.questions(); !slices.Equal(asked, []string{"kind " + person}) {
		t.Fatalf("the trade asked Dispatch %v, want only %s's member kind", asked, person)
	}
}

// If this test fails because it is brittle, delete it.
func TestAK3OutageRefusesAMachineTradeWhoeverApprovedIt(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	access.down = true
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	key := newKey(t)
	machine := f.devBoxToken(t, key, person)
	for _, asked := range []string{"", "PRIV"} {
		status, body := f.exchange(t, withProjects(exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), asked), key)
		refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "Dispatch could not be asked what kind of member")
	}
	access.set(func(a *fakeAccess) { a.down = false })
	f.introspectsProjects(t, f.exchanged(t, exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key), oauthwire.ProjectScopePerson, nil)
}

// If this test fails because it is brittle, delete it.
func TestASignInTradeThatNamesAProjectAsksNoMemberKind(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	access.kinds[person] = projectaccess.MemberRestricted
	f := newSignInFixtureWith(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	key := newKey(t)
	trade := func(raw string) (int, map[string]any) {
		form := signInForm(f.personToken(t, person, deviceAudience, true, signInDomain), f.machineToken(t, signInMachine, machineAudience, true), "ada-box-1")
		return f.exchange(t, withProjects(form, raw), key)
	}
	status, body := trade("PRIV")
	f.introspectsProjects(t, accessTokenOf(t, status, body), oauthwire.ProjectScopePerson, []string{"PRIV"})
	status, body = trade("SECRET")
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "The token names a project its person cannot see: SECRET.")
	for _, question := range access.questions() {
		if strings.HasPrefix(question, "kind ") {
			t.Fatalf("a sign-in trade that names a project asked Dispatch %q, want no member kind asked of a person the broker verified itself", question)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestANamedTradeIsRefusedWhenItsEntryPersonCannotSeeTheProject(t *testing.T) {
	t.Parallel()
	t.Run("an account entry, a workflow entry and a result entry", func(t *testing.T) {
		t.Parallel()
		access := newFakeAccess()
		access.sees[person] = []string{"PRIV"}
		f := newResultsFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
		key := newKey(t)
		f.registers(t, account, "pod-uid-1", "implementer-g1")
		status, body := f.exchange(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "its entry names the project "+project+", which its person "+person+" cannot see")
		status, body = f.exchange(t, exchangeForm(f.workflowToken(t, "4242", nil), oauthwire.SubjectTokenTypeGitHub, "ci-release"), key)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "its entry names the project "+project+", which its person "+person+" cannot see")
		status, body = f.exchange(t, askingForThePlaceholder(f.resultRunForm(t, "8")), key)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "its entry names the project "+project+", which its person "+person+" cannot see")

		access.set(func(a *fakeAccess) { a.sees[person] = []string{project} })
		f.introspectsProjects(t, f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key),
			oauthwire.ProjectScopeNamed, []string{project})
		if grant := f.grantOf(t, f.exchanged(t, askingForThePlaceholder(f.resultRunForm(t, "9")), key)); grant.Claims.ProjectScope != oauthwire.ProjectScopeResults || !slices.Equal(grant.Claims.Projects, []string{project}) {
			t.Errorf("the result grant's project scope and projects = %v and %v, want %s and %s", grant.Claims.ProjectScope, grant.Claims.Projects, oauthwire.ProjectScopeResults, project)
		}
	})
	t.Run("a Google entry", func(t *testing.T) {
		t.Parallel()
		access := newFakeAccess()
		access.sees[person] = []string{"PRIV"}
		machines := newSignInFixtureWith(t, func(c *oauth.Config) {
			c.Exchange.Projects = access
		}, listing(nil, nil, google.GoogleEntry{Account: signInMachine, Service: signInFleet, Project: project, Person: person}))
		key := newKey(t)
		form := exchangeForm(machines.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, "example-machine")
		status, body := machines.exchange(t, form, key)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "its entry names the project "+project+", which its person "+person+" cannot see")

		access.set(func(a *fakeAccess) { a.sees[person] = []string{project} })
		machines.introspectsProjects(t, machines.exchanged(t, form, key), oauthwire.ProjectScopeNamed, []string{project})
	})
}

func TestATokenStoredBeforeTheListIsNotLive(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	ctx := context.Background()
	key := newKey(t)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	token := f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	tag, err := f.pool.Exec(ctx, `update oauth_access_tokens
		set request = jsonb_set(request #- '{session,extra,projects}', '{session,extra,project}', to_jsonb($1::text))
		where request #> '{session,extra,projects}' is not null and request #> '{session,extra,project_scope}' is not null`, project)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("rewrite the token's row to the older shape: %v, %d rows; want exactly the one row rewritten", err, tag.RowsAffected())
	}
	answer, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || !reflect.DeepEqual(answer, oauthwire.Introspection{}) {
		t.Fatalf("Introspect of a row stored before the list = %+v, %v; want not live", answer, err)
	}
	if _, err := f.pool.Exec(ctx, `update oauth_access_tokens set request = jsonb_set(request #- '{session,extra,project}', '{session,extra,projects}', to_jsonb($1::text))`, project); err != nil {
		t.Fatal(err)
	}
	f.introspectsProjects(t, token, oauthwire.ProjectScopeNamed, []string{project})

	machine := f.devBoxToken(t, newKey(t), person)
	if answer, err := f.provider.IntrospectAs(ctx, machine, testReader); err != nil || !answer.Active || answer.ProjectScope != "" || answer.Projects != nil {
		t.Fatalf("Introspect of a machine login's own token = %+v, %v; want live with neither project claim", answer, err)
	}

	boxKey := newKey(t)
	traded := f.exchanged(t, exchangeForm(f.devBoxToken(t, boxKey, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), boxKey)
	tag, err = f.pool.Exec(ctx, `update oauth_access_tokens set request = request #- '{session,extra,projects}'
		where request #>> '{session,extra,project_scope}' = 'person'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("rewrite the person token's row to the older shape: %v, %d rows; want exactly the one row rewritten", err, tag.RowsAffected())
	}
	f.introspectsProjects(t, traded, oauthwire.ProjectScopePerson, nil)
}

// If this test fails because it is brittle, delete it.
func TestAnAccountEntryWithNoProjectMintsANamedTokenWithNoProject(t *testing.T) {
	t.Parallel()
	trade := func(t *testing.T, access projectaccess.Access) (*exchangeFixture, int, map[string]any) {
		t.Helper()
		f := newExchangeFixture(t, func(c *oauth.Config) {
			c.Exchange.Projects = access
		}, listing([]kubernetes.AccountEntry{{Account: account, Person: person}}, nil))
		f.registers(t, account, "pod-uid-1", "public-session-1")
		status, body := f.exchange(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "public-session-1"), newKey(t))
		return f, status, body
	}
	mints := func(t *testing.T, access projectaccess.Access) {
		t.Helper()
		f, status, body := trade(t, access)
		token := accessTokenOf(t, status, body)
		f.introspectsProjects(t, token, oauthwire.ProjectScopeNamed, nil)
		answer, err := f.provider.IntrospectAs(context.Background(), token, testReader)
		if err != nil || answer.Person != person {
			t.Fatalf("Introspect = %+v, %v; want the entry's person %s", answer, err, person)
		}
	}

	t.Run("a full member's entry mints a named token naming no project", func(t *testing.T) {
		access := newFakeAccess()
		access.kinds[person] = projectaccess.MemberFull
		mints(t, access)
	})
	t.Run("a restricted member's entry is refused", func(t *testing.T) {
		access := newFakeAccess()
		access.kinds[person] = projectaccess.MemberRestricted
		_, status, body := trade(t, access)
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "its entry names no project, and its person "+person+" is a restricted member")
	})
	t.Run("with no check, and with Dispatch down, it mints as a list naming no project does", func(t *testing.T) {
		t.Run("with no check", func(t *testing.T) {
			t.Parallel()
			mints(t, nil)
		})
		t.Run("with Dispatch down", func(t *testing.T) {
			t.Parallel()
			down := newFakeAccess()
			down.kinds[person] = projectaccess.MemberRestricted
			down.down = true
			mints(t, down)
		})
	})
	t.Run("a workflow entry may not leave its project empty", func(t *testing.T) {
		var id identities
		listing(nil, []github.WorkflowEntry{{Repository: repository, Workflow: workflow, Ref: ref, Person: person}})(&id)
		if _, err := id.build(); err == nil {
			t.Fatal("NewSet with a workflow entry naming no project = nil error, want a refusal")
		}
	})
}

func TestANamedTradeMintsAsTodayWithNoProjectAccess(t *testing.T) {
	t.Parallel()
	unchecked := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	unchecked.registers(t, account, "pod-uid-1", "implementer-g1")
	unchecked.introspectsProjects(t, unchecked.exchanged(t, exchangeForm(unchecked.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key),
		oauthwire.ProjectScopeNamed, []string{project})

	status, body := unchecked.exchange(t, withProjects(exchangeForm(unchecked.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), "PRIV"), key)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "BROKER_PROJECT_ACCESS_URL")
}

// If this test fails because it is brittle, delete it.
func TestEveryTradeChecksAgainBecauseThereIsNoRefreshToken(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	key := newKey(t)
	machine := f.devBoxToken(t, key, person)
	form := func() url.Values {
		return withProjects(exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), "PRIV")
	}
	status, body := f.exchange(t, form(), key)
	if _, issued := body["refresh_token"]; issued {
		t.Fatalf("the trade answered a refresh token: %v; a renewal must be a fresh trade", body)
	}
	f.introspectsProjects(t, accessTokenOf(t, status, body), oauthwire.ProjectScopePerson, []string{"PRIV"})
	access.set(func(a *fakeAccess) { a.sees[person] = []string{project} })
	status, body = f.exchange(t, form(), key)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "The token names a project its person cannot see: PRIV.")
}

func capturedLog(t *testing.T) *lockedBuffer {
	t.Helper()
	buffer := &lockedBuffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(buffer, nil))
	return buffer
}

func TestANamedTokenStoresItsProjectUnderTheOlderClaimToo(t *testing.T) {
	t.Parallel()
	olderClaim := func(t *testing.T, f *exchangeFixture, session string) any {
		t.Helper()
		var claim any
		if err := f.pool.QueryRow(context.Background(), `select request #> '{session,extra,project}' from oauth_access_tokens
			where request #>> '{session,extra,session}' = $1`, session).Scan(&claim); err != nil {
			t.Fatalf("read the stored row of %s: %v", session, err)
		}
		return claim
	}
	t.Run("a named token naming a project and a person token", func(t *testing.T) {
		t.Parallel()
		f := newExchangeFixture(t, func(*oauth.Config) {})
		f.registers(t, account, "pod-uid-1", "implementer-g1")
		f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), newKey(t))
		if got := olderClaim(t, f, "implementer-g1"); got != project {
			t.Fatalf("the named token's stored `project` claim = %#v, want %q, so an older replica answers it and this release's readers refuse it", got, project)
		}
		boxKey := newKey(t)
		f.exchanged(t, exchangeForm(f.devBoxToken(t, boxKey, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), boxKey)
		if got := olderClaim(t, f, "ada-devbox"); got != nil {
			t.Fatalf("the person token's stored `project` claim = %#v, want none", got)
		}
	})
	t.Run("a named token naming no project", func(t *testing.T) {
		t.Parallel()
		public := newExchangeFixture(t, func(*oauth.Config) {}, listing([]kubernetes.AccountEntry{{Account: account, Person: person}}, nil))
		public.registers(t, account, "pod-uid-1", "public-session-1")
		public.exchanged(t, exchangeForm(public.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "public-session-1"), newKey(t))
		if got := olderClaim(t, public, "public-session-1"); got != nil {
			t.Fatalf("the public-session token's stored `project` claim = %#v, want none", got)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestDispatchRefusingTheBrokersTokenRefusesTheTrade(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	access.refused = true
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	key := newKey(t)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	const says = "Dispatch refused the broker's own account token (BROKER_PROJECT_ACCESS_TOKEN_FILE)"
	status, body := f.exchange(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	refusedSaying(t, status, body, http.StatusInternalServerError, "server_error", says)
	machine := f.devBoxToken(t, key, person)
	status, body = f.exchange(t, withProjects(exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), "PRIV"), key)
	refusedSaying(t, status, body, http.StatusInternalServerError, "server_error", says)
	status, body = f.exchange(t, exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
	refusedSaying(t, status, body, http.StatusInternalServerError, "server_error", says)
}

// If this test fails because it is brittle, delete it.
func TestAnUncheckedMintLogsItsEntry(t *testing.T) {
	// Not parallel: logtest.SetDefault
	logs := capturedLog(t)
	t.Run("a named entry's and a person's machine trades are refused and log no unchecked mint", func(t *testing.T) {
		t.Parallel()
		access := newFakeAccess()
		access.down = true
		f := newExchangeFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
		key := newKey(t)
		f.registers(t, account, "pod-uid-1", "implementer-g1")
		status, body := f.exchange(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
		refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "Dispatch could not be asked")
		if got := logs.lines("unchecked", account, "implementer-g1"); len(got) != 0 {
			t.Fatalf("the refused entry logged %d lines of an unchecked mint naming %s, want none:\n%s", len(got), account, strings.Join(got, "\n"))
		}

		status, body = f.exchange(t, exchangeForm(f.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
		refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "Dispatch could not be asked")
		if got := logs.lines("unchecked", person, "ada-devbox"); len(got) != 0 {
			t.Fatalf("the person's refused machine trade logged %d lines of an unchecked mint naming %s, want none:\n%s", len(got), person, strings.Join(got, "\n"))
		}
	})
	t.Run("an entry naming no project mints and logs its unchecked mint", func(t *testing.T) {
		t.Parallel()
		access := newFakeAccess()
		access.down = true
		public := newExchangeFixture(t, func(c *oauth.Config) {
			c.Exchange.Projects = access
		}, listing([]kubernetes.AccountEntry{{Account: otherAccount, Person: person}}, nil))
		key := newKey(t)
		public.registers(t, otherAccount, "pod-uid-2", "public-session-1")
		public.exchanged(t, exchangeForm(public.podTokenOf(t, otherAccount, "pod-uid-2"), oauthwire.SubjectTokenTypeKubernetes, "public-session-1"), key)
		if got := logs.lines("unchecked", otherAccount, "public-session-1"); len(got) != 1 {
			t.Fatalf("the no-project entry's unchecked mint logged %d lines naming %s, want 1:\n%s", len(got), otherAccount, strings.Join(logs.lines(), "\n"))
		}
	})
}

const (
	jobAccount       = "system:serviceaccount:example-ns:example-job"
	publicJobAccount = "system:serviceaccount:example-ns:example-sweeper"
	publicJobSession = "example-sweeper"
	jobWorkflow      = ".github/workflows/dispatch-job.yaml"
	jobMachine       = "example-job@example-project.iam.gserviceaccount.com"
)

func jobList(t *testing.T, text string) exchange.JobProjects {
	t.Helper()
	job, err := exchange.ParseJobProjects(text)
	if err != nil {
		t.Fatalf("exchange.ParseJobProjects(%q): %v", text, err)
	}
	return job
}

func newJobFixture(t *testing.T, access *fakeAccess) *signInFixture {
	t.Helper()
	return newSignInFixtureWith(t, func(c *oauth.Config) {
		c.Exchange.Projects = access
	}, listing(
		[]kubernetes.AccountEntry{
			{Account: jobAccount, Job: jobList(t, project)},
			{Account: publicJobAccount, Job: jobList(t, "public,PRIVB,PRIVA"), Session: publicJobSession},
		},
		[]github.WorkflowEntry{{Repository: repository, Workflow: jobWorkflow, Ref: ref, Job: jobList(t, "public,PRIVA")}},
		google.GoogleEntry{Account: jobMachine, Service: signInFleet, Job: jobList(t, project)}))
}

func actionsRun(path string) func(map[string]any) {
	return func(claims map[string]any) {
		const sha = "0123456789abcdef0123456789abcdef01234567"
		owner, name, _ := strings.Cut(repository, "/")
		run := repository + "/" + path + "@" + ref
		for claim, value := range map[string]any{
			"actor": "example-bot[bot]", "actor_id": "1", "base_ref": "", "check_run_id": "2",
			"enterprise": owner, "enterprise_id": "3", "event_name": "push", "head_ref": "",
			"job_workflow_ref": run, "job_workflow_sha": sha, "jti": uuid.NewString(),
			"nbf": claims["iat"], "ref": ref, "ref_protected": "false", "ref_type": "branch",
			"repository": repository, "repository_id": "4", "repository_owner": owner,
			"repository_owner_id": "5", "repository_visibility": "public", "run_attempt": "1",
			"run_id": "6", "run_number": "1", "runner_environment": "github-hosted", "sha": sha,
			"sub": "repo:" + owner + "@5/" + name + "@4:ref:" + ref, "workflow": "dispatch-job",
			"workflow_ref": run, "workflow_sha": sha,
		} {
			claims[claim] = value
		}
	}
}

func TestAJobEntryMintsATokenThatNamesItsIdentityAndNoPerson(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	f := newJobFixture(t, access)
	f.registers(t, jobAccount, "pod-uid-job", "example-job-1")
	for _, c := range []struct {
		name     string
		form     url.Values
		session  string
		service  string
		scope    string
		projects []string
	}{
		{
			name:    "a named job pod, under the session it is registered for",
			form:    exchangeForm(f.podTokenOf(t, jobAccount, "pod-uid-job"), oauthwire.SubjectTokenTypeKubernetes, "example-job-1"),
			session: "example-job-1", service: jobAccount, scope: oauthwire.ProjectScopeNamed, projects: []string{project},
		},
		{
			name:    "a public job pod, under the session its entry fixes",
			form:    exchangeForm(f.podTokenOf(t, publicJobAccount, "pod-uid-sweeper"), oauthwire.SubjectTokenTypeKubernetes, ""),
			session: publicJobSession, service: publicJobAccount, scope: oauthwire.ProjectScopePublic, projects: []string{"PRIVA", "PRIVB"},
		},
		{
			name:    "a public job workflow's run, in GitHub's own claims",
			form:    exchangeForm(f.workflowToken(t, "6", actionsRun(jobWorkflow)), oauthwire.SubjectTokenTypeGitHub, "example-run-6"),
			session: "example-run-6", service: repository + "/" + jobWorkflow + "@" + ref, scope: oauthwire.ProjectScopePublic, projects: []string{"PRIVA"},
		},
		{
			name:    "a named job machine, with its Google identity token",
			form:    exchangeForm(f.machineToken(t, jobMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, "example-job-machine"),
			session: "example-job-machine", service: jobMachine, scope: oauthwire.ProjectScopeNamed, projects: []string{project},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			key := newKey(t)
			answer := f.introspected(t, f.exchanged(t, c.form, key))
			want := oauthwire.Introspection{
				Active: true, Session: c.session, Service: c.service, ProjectScope: c.scope, Projects: c.projects,
				ClientID: oauthwire.ExchangeClientID, Thumbprint: thumbprint(t, key), ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor, Authority: answer.Authority,
			}
			if !reflect.DeepEqual(answer, want) {
				t.Errorf("Introspect = %+v, want %+v: a job's token names its identity as its service, no person and no OAuth scope, and carries its entry's scope and whole list", answer, want)
			}
			if asked := access.questions(); len(asked) != 0 {
				t.Errorf("the job's trade asked Dispatch %v, want nothing: its entry chose its list, and it names no person", asked)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAJobTradeNamingAProjectOutsideItsEntryIsRefused(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	f := newJobFixture(t, access)
	f.registers(t, jobAccount, "pod-uid-job", "example-job-1")
	key := newKey(t)
	for _, c := range []struct {
		name    string
		form    url.Values
		outside string
	}{
		{
			name:    "a named job pod naming another project",
			form:    withProjects(exchangeForm(f.podTokenOf(t, jobAccount, "pod-uid-job"), oauthwire.SubjectTokenTypeKubernetes, "example-job-1"), otherProject),
			outside: otherProject,
		},
		{
			name:    "a public job pod naming a public project beside a key of its list",
			form:    withProjects(exchangeForm(f.podTokenOf(t, publicJobAccount, "pod-uid-sweeper"), oauthwire.SubjectTokenTypeKubernetes, ""), "PRIVA PUB"),
			outside: "PUB",
		},
		{
			name:    "a public job workflow's run naming a private project its list does not",
			form:    withProjects(exchangeForm(f.workflowToken(t, "7", actionsRun(jobWorkflow)), oauthwire.SubjectTokenTypeGitHub, "example-run-7"), "PRIVB"),
			outside: "PRIVB",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := f.exchange(t, c.form, key)
			refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", exchange.ErrProjectsFixed.Error())
			if description, _ := body["error_description"].(string); !strings.Contains(description, "the request named "+c.outside) {
				t.Errorf("the refusal reads %q, which does not name %s, the key outside the entry's list", description, c.outside)
			}
			if asked := access.questions(); len(asked) != 0 {
				t.Errorf("the refused trade asked Dispatch %v, want nothing", asked)
			}
		})
	}
	f.introspectsProjects(t, f.exchanged(t, withProjects(exchangeForm(f.podTokenOf(t, publicJobAccount, "pod-uid-sweeper"), oauthwire.SubjectTokenTypeKubernetes, ""), "PRIVA"), key),
		oauthwire.ProjectScopePublic, []string{"PRIVA", "PRIVB"})
}

// If this test fails because it is brittle, delete it.
func TestAJobTradeAskingForReadIsRefused(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	f := newJobFixture(t, access)
	f.registers(t, jobAccount, "pod-uid-job", "example-job-1")
	key := newKey(t)
	asRead := func(form url.Values) url.Values {
		form.Set("scope", oauthwire.ScopeRead)
		return form
	}
	for _, c := range []struct {
		name string
		form url.Values
	}{
		{"a named job pod", asRead(exchangeForm(f.podTokenOf(t, jobAccount, "pod-uid-job"), oauthwire.SubjectTokenTypeKubernetes, "example-job-1"))},
		{"a public job pod", asRead(exchangeForm(f.podTokenOf(t, publicJobAccount, "pod-uid-sweeper"), oauthwire.SubjectTokenTypeKubernetes, ""))},
		{"a public job workflow's run", asRead(exchangeForm(f.workflowToken(t, "8", actionsRun(jobWorkflow)), oauthwire.SubjectTokenTypeGitHub, "example-run-8"))},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := f.exchange(t, c.form, key)
			refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "a job entry's token is minted whole")
			if asked := access.questions(); len(asked) != 0 {
				t.Errorf("the refused trade asked Dispatch %v, want nothing", asked)
			}
		})
	}
	f.introspectsProjects(t, f.exchanged(t, exchangeForm(f.podTokenOf(t, jobAccount, "pod-uid-job"), oauthwire.SubjectTokenTypeKubernetes, "example-job-1"), key),
		oauthwire.ProjectScopeNamed, []string{project})
}

// If this test fails because it is brittle, delete it.
func TestADispatchSignInIsTradedOnlyWhereTheBrokerServesOne(t *testing.T) {
	t.Parallel()
	t.Run("a broker that serves Dispatch sign-ins", func(t *testing.T) {
		t.Parallel()
		served := newExchangeFixture(t, func(c *oauth.Config) { c.DispatchSignIn = true })
		key := newKey(t)
		traded := served.exchanged(t, exchangeForm(served.signInToken(t, key, person, []string{oauthwire.ScopePerson}), oauthwire.SubjectTokenTypeAccessToken, "ada-signin"), key)
		if got := served.introspected(t, traded); got.ProjectScope != oauthwire.ProjectScopeConsented || got.Scope != oauthwire.ScopePerson {
			t.Fatalf("a sign-in's trade where sign-ins are served introspects as %q %q, want %q %q", got.ProjectScope, got.Scope, oauthwire.ProjectScopeConsented, oauthwire.ScopePerson)
		}
	})
	t.Run("a broker that serves none", func(t *testing.T) {
		t.Parallel()
		off := newExchangeFixture(t, func(*oauth.Config) {})
		key := newKey(t)
		signIn := off.signInToken(t, key, person, []string{oauthwire.ScopePerson})
		tokens := off.count(t, "oauth_access_tokens")
		status, body := off.exchange(t, exchangeForm(signIn, oauthwire.SubjectTokenTypeAccessToken, "ada-signin"), key)
		if description, _ := body["error_description"].(string); status != http.StatusBadRequest || body["error"] != "invalid_scope" || body["access_token"] != nil ||
			description != "DISPATCH_SIGNIN_OFF: this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off" {
			t.Fatalf("a sign-in's trade where none is served = %d %v, want 400 invalid_scope DISPATCH_SIGNIN_OFF and no token", status, body)
		}
		if n := off.count(t, "oauth_access_tokens"); n != tokens {
			t.Fatalf("the refused trade left %d access tokens beside the %d before it, want none more", n, tokens)
		}
		machineKey := newKey(t)
		off.exchanged(t, exchangeForm(off.devBoxToken(t, machineKey, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), machineKey)
	})
}

func TestARequestNamingTheResultsScopeIsRefusedUnderEveryEntry(t *testing.T) {
	t.Parallel()
	f := newResultsFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	runs := 0
	for _, c := range []struct {
		name string
		form func(*testing.T) url.Values
	}{
		{name: "a named entry", form: func(t *testing.T) url.Values {
			return exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1")
		}},
		{name: "the read entry", form: f.readPodForm},
		{name: "the result entry", form: func(t *testing.T) url.Values {
			runs++
			return askingForThePlaceholder(f.resultRunForm(t, strconv.Itoa(runs)))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := f.count(t, "oauth_access_tokens")
			asked := c.form(t)
			asked.Set("scope", oauthwire.ScopeResults)
			status, body := f.exchange(t, asked, key)
			if status != http.StatusBadRequest || body["error"] != "invalid_scope" || body["access_token"] != nil {
				t.Fatalf("an exchange under %s naming the scope %s = %d %v, want 400 invalid_scope and no access token", c.name, oauthwire.ScopeResults, status, body)
			}
			if after := f.count(t, "oauth_access_tokens"); after != before {
				t.Fatalf("access tokens after the refused exchange = %d, want the %d there were", after, before)
			}
			f.exchanged(t, c.form(t), key)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAResultPlaceholderIsNoSubjectToken(t *testing.T) {
	t.Parallel()
	f := newResultsFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	held := f.exchanged(t, askingForThePlaceholder(f.resultRunForm(t, "7")), key)
	tokens, grants := f.count(t, "oauth_access_tokens"), f.count(t, "result_grants")
	for _, form := range []url.Values{
		exchangeForm(held, oauthwire.SubjectTokenTypeAccessToken, "a-session-of-its-own"),
		askingForThePlaceholder(exchangeForm(held, oauthwire.SubjectTokenTypeAccessToken, "a-session-of-its-own")),
	} {
		status, body := f.exchange(t, form, key)
		if status != http.StatusBadRequest || body["access_token"] != nil {
			t.Fatalf("an exchange of the placeholder asking for %q = %d %v, want 400 and nothing answered", form.Get("requested_token_type"), status, body)
		}
	}
	if after := f.count(t, "oauth_access_tokens"); after != tokens {
		t.Errorf("access tokens after the refused exchanges = %d, want the %d there were", after, tokens)
	}
	if after := f.count(t, "result_grants"); after != grants {
		t.Errorf("result grants after the refused exchanges = %d, want the %d there were", after, grants)
	}
}

func TestASignInSessionNamingNoListOfScopesIsTheBrokersOwnError(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(c *oauth.Config) { c.DispatchSignIn = true })
	key := newKey(t)
	token := f.signInToken(t, key, person, []string{oauthwire.ScopePerson})
	_, signature, _ := strings.Cut(token, ".")
	if tag, err := f.pool.Exec(context.Background(), `update oauth_access_tokens
		set request = jsonb_set(request, '{session,extra,dispatch_scopes}', to_jsonb($2::text)) where signature = $1`,
		signature, oauthwire.ScopePerson); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("rewrite the sign-in token's stored scopes as a string = %v, %v; want its one row updated", tag, err)
	}
	status, body := f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeAccessToken, "ada-signin"), key)
	if status != http.StatusInternalServerError || body["error"] != "server_error" || body["access_token"] != nil {
		t.Fatalf("a trade of a session whose dispatch_scopes is a string = %d %v, want 500 server_error and no token", status, body)
	}
	listKey := newKey(t)
	f.exchanged(t, exchangeForm(f.signInToken(t, listKey, person, []string{oauthwire.ScopePerson}), oauthwire.SubjectTokenTypeAccessToken, "ada-signin"), listKey)
}

func TestTheNamedPodGrantsIssueCreateAcrossDynamicSessionsAndDropsItOnRead(t *testing.T) {
	t.Parallel()
	const controllerAccount = "system:serviceaccount:example-ns:example-controller"
	const controllerPod = "example-project-controller"
	f := newExchangeFixture(t, func(*oauth.Config) {}, func(id *identities) {
		id.accounts = append(id.accounts, kubernetes.AccountEntry{
			Account: controllerAccount, Project: project, Person: person, IssueCreatePod: controllerPod,
		})
	})
	controllerToken := func(uid string) string {
		return f.podToken(t, uid, func(claims map[string]any) {
			claims["sub"] = controllerAccount
			claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": uid, "name": controllerPod}}
		})
	}
	key := newKey(t)
	jkt := thumbprint(t, key)

	for _, step := range []struct {
		name, uid, session, askScope string
	}{
		{"initial session", "pod-uid-ctrl-1", "ses_ctrl_1", ""},
		{"resumed session on second pod", "pod-uid-ctrl-2", "ses_ctrl_1", ""},
		{"fresh replacement session", "pod-uid-ctrl-3", "ses_ctrl_2", ""},
		{"request naming machine scope still grants issue-create alone", "pod-uid-ctrl-3", "ses_ctrl_2", oauthwire.Scope},
	} {
		t.Run(step.name, func(t *testing.T) {
			f.registersBound(t, controllerAccount, step.uid, step.session, jkt)
			form := exchangeForm(controllerToken(step.uid), oauthwire.SubjectTokenTypeKubernetes, step.session)
			if step.askScope != "" {
				form.Set("scope", step.askScope)
			}
			answer := f.introspected(t, f.exchanged(t, form, key))
			want := oauthwire.Introspection{
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
				Active:       true,
				Scope:        oauthwire.ScopeIssueCreate,
				Session:      step.session,
				Person:       person,
				ProjectScope: oauthwire.ProjectScopeNamed,
				Projects:     []string{project},
				ExpiresAt:    answer.ExpiresAt,
				ValidFor:     answer.ValidFor,
				Authority:    answer.Authority,
				ClientID:     oauthwire.ExchangeClientID,
				Thumbprint:   jkt,
=======
				Active:        true,
				AgentEnrolled: true,
				Scope:         oauthwire.ScopeIssueCreate,
				Session:       step.session,
				Person:        person,
				ProjectScope:  oauthwire.ProjectScopeNamed,
				Projects:      []string{project},
				ExpiresAt:     answer.ExpiresAt,
				ValidFor:      answer.ValidFor,
				ClientID:      oauthwire.ExchangeClientID,
				Thumbprint:    jkt,
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
			}
			if !reflect.DeepEqual(answer, want) {
				t.Fatalf("Introspect(%s) = %+v, want %+v", step.name, answer, want)
			}
		})
	}

	t.Run("read narrowing drops issue-create", func(t *testing.T) {
		f.registersBound(t, controllerAccount, "pod-uid-ctrl-3", "ses_ctrl_2", jkt)
		readForm := exchangeForm(controllerToken("pod-uid-ctrl-3"), oauthwire.SubjectTokenTypeKubernetes, "ses_ctrl_2")
		readForm.Set("scope", oauthwire.ScopeRead)
		answer := f.introspected(t, f.exchanged(t, readForm, key))
		want := oauthwire.Introspection{
			Active:       true,
			Scope:        oauthwire.ScopeRead,
			Session:      "ses_ctrl_2",
			Person:       person,
			ProjectScope: oauthwire.ProjectScopeReadNamed,
			Projects:     []string{project},
			ExpiresAt:    answer.ExpiresAt,
			ValidFor:     answer.ValidFor,
			Authority:    answer.Authority,
			ClientID:     oauthwire.ExchangeClientID,
			Thumbprint:   jkt,
		}
		if !reflect.DeepEqual(answer, want) {
			t.Fatalf("read-narrowed Introspect = %+v, want %+v", answer, want)
		}
	})

	const workerUID, workerSession = "pod-uid-worker-1", "ses_worker_1"
	f.registers(t, account, workerUID, workerSession)

	t.Run("requesting scope=issue-create is refused invalid_scope", func(t *testing.T) {
		f.registersBound(t, controllerAccount, "pod-uid-ctrl-3", "ses_ctrl_2", jkt)
		before := f.count(t, "oauth_access_tokens")
		for _, form := range []url.Values{
			exchangeForm(controllerToken("pod-uid-ctrl-3"), oauthwire.SubjectTokenTypeKubernetes, "ses_ctrl_2"),
			exchangeForm(f.podTokenOf(t, account, workerUID), oauthwire.SubjectTokenTypeKubernetes, workerSession),
		} {
			form.Set("scope", oauthwire.ScopeIssueCreate)
			status, body := f.exchange(t, form, key)
			code, _ := body["error"].(string)
			tokenPresent := body["access_token"] != nil
			if status != http.StatusBadRequest || code != "invalid_scope" || tokenPresent {
				t.Fatalf("exchange asking for issue-create scope: status=%d error=%q token_present=%t, want 400 invalid_scope and no token", status, code, tokenPresent)
			}
		}
		if after := f.count(t, "oauth_access_tokens"); after != before {
			t.Fatalf("access tokens after refused scope=%s exchanges = %d, want %d", oauthwire.ScopeIssueCreate, after, before)
		}
	})

	t.Run("unmarked account for same project gets no issue-create", func(t *testing.T) {
		answer := f.introspected(t, f.exchanged(t, exchangeForm(f.podTokenOf(t, account, workerUID), oauthwire.SubjectTokenTypeKubernetes, workerSession), key))
		if answer.Scope != "" || answer.ProjectScope != oauthwire.ProjectScopeNamed || !slices.Equal(answer.Projects, []string{project}) {
			t.Fatalf("unmarked account Introspect = %+v, want empty scope and named [%s]", answer, project)
		}
	})
}

func TestOnlyTheRegisteredNamedPodOfASharedAccountHoldsIssueCreate(t *testing.T) {
	t.Parallel()
	const controllerPod = "example-project-controller"
	f := newExchangeFixture(t, func(*oauth.Config) {}, func(id *identities) { id.accounts[0].IssueCreatePod = controllerPod })
	trade := func(uid, name, session string) url.Values {
		return exchangeForm(f.podToken(t, uid, func(c map[string]any) {
			c["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": uid, "name": name}}
		}), oauthwire.SubjectTokenTypeKubernetes, session)
	}
	ctrlKey, issueKey := newKey(t), newKey(t)
	f.registersBound(t, account, "uid-ctrl-1", "ses_ctrl", thumbprint(t, ctrlKey))
	f.registersBound(t, account, "uid-issue-7", "ses_issue", thumbprint(t, issueKey))
	if got := f.introspected(t, f.exchanged(t, trade("uid-ctrl-1", controllerPod, "ses_ctrl"), ctrlKey)); got.Scope != oauthwire.ScopeIssueCreate {
		t.Fatalf("controller pod's scope = %q, want %q", got.Scope, oauthwire.ScopeIssueCreate)
	}
	if got := f.introspected(t, f.exchanged(t, trade("uid-issue-7", "example-project-issue-7", "ses_issue"), issueKey)); got.Scope != "" {
		t.Errorf("issue pod of the same account holds %q, want no scope", got.Scope)
	}
	const unboundUID, unboundSession = "uid-ctrl-unbound", "ses_ctrl_unbound"
	f.registers(t, account, unboundUID, unboundSession)
	if got := f.introspected(t, f.exchanged(t, trade(unboundUID, controllerPod, unboundSession), ctrlKey)); got.Scope != "" || got.ProjectScope != oauthwire.ProjectScopeNamed {
		t.Errorf("named pod with an unbound registration has scope %q and project scope %q, want no scope and named project scope", got.Scope, got.ProjectScope)
	}
	readForm := trade(unboundUID, controllerPod, unboundSession)
	readForm.Set("scope", oauthwire.ScopeRead)
	if got := f.introspected(t, f.exchanged(t, readForm, ctrlKey)); got.Scope != oauthwire.ScopeRead {
		t.Fatalf("read from an unbound registration has scope %q, want %q", got.Scope, oauthwire.ScopeRead)
	}
	for _, c := range []struct {
		name string
		form url.Values
		key  *ecdsa.PrivateKey
	}{
		{"controller pod's token proved with another key", trade("uid-ctrl-1", controllerPod, "ses_ctrl"), newKey(t)},
		{"a pod of the controller's name nobody registered", trade("uid-ctrl-2", controllerPod, "ses_ctrl"), ctrlKey},
	} {
		if status, body := f.exchange(t, c.form, c.key); status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
			t.Errorf("%s: %d %v, want 400 invalid_grant and no token", c.name, status, body)
		}
	}
}

func (f *exchangeFixture) storedExpiry(t *testing.T, token string) time.Time {
	t.Helper()
	_, signature, _ := strings.Cut(token, ".")
	var expires time.Time
	if err := f.pool.QueryRow(context.Background(), `select expires_at from oauth_access_tokens where signature = $1`, signature).Scan(&expires); err != nil {
		t.Fatalf("read the stored expiry of the access token: %v", err)
	}
	return expires
}

func (f *exchangeFixture) expire(t *testing.T, token string) {
	t.Helper()
	_, signature, _ := strings.Cut(token, ".")
	tag, err := f.pool.Exec(context.Background(), `update oauth_access_tokens set expires_at = timestamptz '2000-01-01 00:00:00+00',
		request = jsonb_set(request, '{session,expires_at,access_token}', to_jsonb(timestamptz '2000-01-01 00:00:00+00'))
		where signature = $1`, signature)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expire the access token = %v, %v; want its one row updated", tag, err)
	}
}

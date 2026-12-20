// packages/envoy/internal/cipher/requests/project_repositories_test.go
// A GitHub profile whose repositories are the project form (policy.RepositoriesProject): each
// request names the repositories it wants in its target, and each must be one the issues of a
// project the requesting credential names resolve to, as Dispatch answers it now. The answers are
// the Dispatch stand-in's repository route, read through projectrepos as cmd/cipherd reads it, and
// each token is minted by the real github-app minter against the GitHub stand-in, so the
// access_tokens body read here is the one GitHub would receive.
package requests

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// taskProfile is GITHUB_TASK, a profile of TASK_APP on acme in the project form.
const taskProfile = `{"name": "GITHUB_TASK", "source": "TASK_APP", "github": {"accounts": ["acme"], "repositories": "project", "permissions": {"contents": "write", "metadata": "read"}}}`

// The task's locations: the two repositories PRIV's issues resolve to, and one they do not.
const (
	widgetsLocation = "https://github.com/acme/widgets"
	gadgetsLocation = "https://github.com/acme/gadgets"
	otherLocation   = "https://github.com/acme/other"
)

// taskFixture is a broker serving GITHUB_TASK of a shared TASK_APP of one tier, whose installation
// on acme the GitHub stand-in serves, beside a Dispatch stand-in where PRIV's issues resolve to
// acme/gadgets and acme/widgets. Its session is the fixture operator's, naming the projects
// named.
type taskFixture struct {
	m        *Machine
	enr      string
	key      *ecdsa.PrivateKey
	dispatch *projectaccesstest.Server
	github   *proxyrulestest.Service
	stand    *proxyrulestest.GitHubStand
}

func newTaskFixture(t *testing.T, tier string, named ...string) *taskFixture {
	t.Helper()
	return newTaskFixtureServing(t, tier, policytest.ProfilesFile(taskProfile), named...)
}

// newTaskFixtureServing is newTaskFixture serving the profiles of file, which holds GITHUB_TASK
// beside any others.
func newTaskFixtureServing(t *testing.T, tier, file string, named ...string) *taskFixture {
	t.Helper()
	return newTaskFixtureOf(t, tier, file, false, named...)
}

// newTaskFixtureOf is newTaskFixtureServing with TASK_APP behind the github kind of the profiles
// file (policytest.Proxied) where proxied, as a routed profile's source is.
func newTaskFixtureOf(t *testing.T, tier, file string, proxied bool, named ...string) *taskFixture {
	t.Helper()
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": 1001}})
	service.AnswerWith(stand.Answer)
	_, pemText := githubtest.Key(t)
	appValue, err := json.Marshal(map[string]string{"app_id": "123456", "private_key": pemText})
	if err != nil {
		t.Fatalf("encode the github-app secret: %v", err)
	}
	app := policytest.TypeSecret("TASK_APP", policy.OwnerShared, tier, policy.TypeGitHubApp, string(appValue))
	if proxied {
		app = policytest.Proxied(app, "github")
	}
	local := memory.New(app)
	st := storetest.Open(t)
	enr, key := newEnrollment(t, st, "session", "box-task-"+t.Name(), new(fixtureOperator), nil)
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		privProject: {Visibility: "private", Owner: otherPerson, Listed: []string{fixtureOperator, insider}, Resolved: []string{"acme/gadgets", "acme/widgets"}},
	}, nil)
	m := &Machine{
		Store:               st,
		Policy:              policytest.ProfiledCurrent(t, local, file, fixtureService),
		Secrets:             local,
		PendingTTL:          12 * time.Hour,
		Audience:            testAudience,
		Skew:                time.Minute,
		Replay:              replayer(st),
		ServicesByAccount:   map[string]string{fixtureSubject: fixtureService},
		Subjects:            identities(t),
		Minters:             map[string]Minter{policy.TypeGitHubApp: secrets.GitHubApp{Base: service.URL()}.Mint},
		Projects:            projectaccess.New(dispatch.URL, dispatch.Account, nil),
		ProjectRepositories: projectrepos.New(dispatch.URL, dispatch.Account, nil),
	}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, m.Policy)
	if served, ok := m.Policy.Get().Secrets["GITHUB_TASK"]; !ok || !served.Profile.GitHub.ProjectRepositories() {
		t.Fatalf("the policy serves GITHUB_TASK as %+v (refused: %+v); want the project form", served, m.Policy.Get().Refused)
	}
	nameProjects(t, m, enr, named...)
	return &taskFixture{m: m, enr: enr, key: key, dispatch: dispatch, github: service, stand: stand}
}

// ask is Create of GITHUB_TASK by the fixture's session, narrowed to locations.
func (f *taskFixture) ask(t *testing.T, locations ...string) (Request, error) {
	t.Helper()
	return f.m.Create(t.Context(), f.enr, signTargetRequest(t, f.m, f.key, "GITHUB_TASK", locations...), "")
}

// tokenBodies is the repositories of each access_tokens body the GitHub stand-in was sent, in
// order.
func (f *taskFixture) tokenBodies(t *testing.T) [][]string {
	t.Helper()
	var bodies [][]string
	for _, seen := range f.github.Requests() {
		if seen.Method != http.MethodPost || !strings.HasSuffix(seen.Path, "/access_tokens") {
			continue
		}
		var body struct {
			Repositories []string `json:"repositories"`
		}
		if err := json.Unmarshal([]byte(seen.Body), &body); err != nil {
			t.Fatalf("decode the access_tokens body %q: %v", seen.Body, err)
		}
		bodies = append(bodies, body.Repositories)
	}
	return bodies
}

// rows counts the request rows, grant rows and credential-request records the broker holds,
// every one this test's, since each test has a database of its own.
func (f *taskFixture) rows(t *testing.T) (requests, grants, records int) {
	t.Helper()
	if err := f.m.Store.Pool.QueryRow(t.Context(), `select (select count(*) from requests),
		(select count(*) from grants), (select count(*) from credential_requests)`).Scan(&requests, &grants, &records); err != nil {
		t.Fatalf("count what the broker holds: %v", err)
	}
	return requests, grants, records
}

// requireNothingWritten fails t unless the broker holds no request, grant or record and GitHub was
// sent nothing at all.
func (f *taskFixture) requireNothingWritten(t *testing.T, what string) {
	t.Helper()
	if requests, grants, records := f.rows(t); requests+grants+records != 0 {
		t.Fatalf("%s left %d requests, %d grants and %d records; want none", what, requests, grants, records)
	}
	if seen := f.github.Requests(); len(seen) != 0 {
		t.Fatalf("%s sent GitHub %d requests (%+v); want none", what, len(seen), seen)
	}
}

// TestARoleGrantNamesTheTaskRepositories: a credential naming PRIV, whose issues resolve to
// acme/widgets and acme/gadgets, asks GITHUB_TASK for those two and gets one grant, resting on
// Dispatch's answer read at the request; its release asks GitHub for a token of exactly those two
// repositories. A session naming PRIV and a pod whose operator's entry maps it to PRIV are each
// served so.
func TestARoleGrantNamesTheTaskRepositories(t *testing.T) {
	t.Parallel()
	for _, credential := range []string{"session", "pod"} {
		t.Run(credential, func(t *testing.T) {
			t.Parallel()
			f := newTaskFixture(t, policy.TierAgent, privProject)
			if credential == "pod" {
				set, err := kubernetesPolicy([]kubernetes.AccountEntry{{Account: fixtureSubject, Project: privProject, Person: insider}})
				if err != nil {
					t.Fatalf("exchange.NewSet: %v", err)
				}
				f.m.Exchange = set
				f.enr, f.key = newServiceEnrollment(t, f.m.Store, fixtureService, fixtureSubject, "pod-task-"+t.Name())
			}
			request, err := f.ask(t, widgetsLocation, gadgetsLocation)
			if err != nil || request.GrantID == nil {
				t.Fatalf("Create(GITHUB_TASK --target acme/widgets --target acme/gadgets) = %+v, %v; want one grant", request, err)
			}
			if f.dispatch.ProjectCalls() == 0 {
				t.Fatal("the grant was made with Dispatch asked nothing about PRIV's repositories; want it to rest on Dispatch's answer")
			}
			release, err := f.m.Values(t.Context(), *request.GrantID, f.enr, ReleaseCall{})
			if err != nil || release.Values["GITHUB_TASK"] == "" {
				t.Fatalf("Values(GITHUB_TASK) = %+v, %v; want its token", release, err)
			}
			if bodies := f.tokenBodies(t); len(bodies) != 1 || !slices.Equal(bodies[0], []string{"gadgets", "widgets"}) {
				t.Fatalf("GitHub was asked for tokens of %v; want one, of gadgets and widgets", bodies)
			}
		})
	}
}

// TestATargetOutsideTheProjectIsRefused: a target naming acme/other, which no issue of PRIV
// resolves to, beside acme/widgets, is refused at Create with ErrTargetRefused naming acme/other,
// whether the policy would grant the request at once or put it to a person: nothing is asked of
// GitHub, no request, grant or record is written and nobody is asked. The control: acme/widgets
// alone is granted, or put to a person.
func TestATargetOutsideTheProjectIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		tier, want string
	}{
		{policy.TierAgent, "granted"},
		{policy.TierHuman, "pending"},
	} {
		t.Run(row.tier, func(t *testing.T) {
			t.Parallel()
			f := newTaskFixture(t, row.tier, privProject)
			_, err := f.ask(t, widgetsLocation, otherLocation)
			if !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "acme/other") {
				t.Fatalf("Create(GITHUB_TASK --target acme/widgets --target acme/other) = %v; want ErrTargetRefused naming acme/other", err)
			}
			t.Logf("the refusal: %v", err)
			f.requireNothingWritten(t, "the refused request")
			request, err := f.ask(t, widgetsLocation)
			if err != nil || request.State != row.want {
				t.Fatalf("Create(GITHUB_TASK --target acme/widgets) = %+v, %v; want it %s", request, err, row.want)
			}
		})
	}
}

// TestARoleRequestWithNoRepositoryIsRefused: a project-form profile takes only a target that names
// repositories, so a request with no target, and one naming the account alone, are each refused
// at Create with ErrTargetRefused, before GitHub or anybody is asked and with nothing written.
func TestARoleRequestWithNoRepositoryIsRefused(t *testing.T) {
	t.Parallel()
	for _, tier := range []string{policy.TierAgent, policy.TierHuman} {
		t.Run(tier, func(t *testing.T) {
			t.Parallel()
			f := newTaskFixture(t, tier, privProject)
			for name, locations := range map[string][]string{
				"no target":   nil,
				"the account": {"https://github.com/acme"},
			} {
				_, err := f.ask(t, locations...)
				if !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "--target") {
					t.Fatalf("Create(GITHUB_TASK) with %s = %v; want ErrTargetRefused telling the caller to name repositories with --target", name, err)
				}
				t.Logf("the refusal of %s: %v", name, err)
			}
			f.requireNothingWritten(t, "the refused requests")
		})
	}
}

// routedTaskFile is GITHUB_TASK routed: TASK_APP's installations on acme in the project form, which
// serves every repository of acme to the fixture's operator, behind the github kind.
var routedTaskFile = policytest.KindsFile(`{"name": "GITHUB_TASK", "source": "TASK_APP", "requesters": ["` + fixtureOperator + `"], ` +
	`"github": {"accounts": ["acme"], "repositories": "project", "permissions": {"contents": "write", "metadata": "read"}, "value": "installations"}, "serves": ["acme/*"]}`)

// TestTheProjectFormLoadsWithServes: a routed App profile in the project form (the shape of a
// profile that serves the repositories of the session's task) loads; a target outside the
// repositories PRIV's issues resolve to is refused at Create with ErrTargetRefused naming it, and
// nothing is written; and a target inside them is granted, and the value the proxy holds serves
// that one repository, which is all the chooser will send the grant's calls for.
func TestTheProjectFormLoadsWithServes(t *testing.T) {
	t.Parallel()
	f := newTaskFixtureOf(t, policy.TierAgent, routedTaskFile, true, privProject)
	if served := f.m.Policy.Get().Secrets["GITHUB_TASK"]; !slices.Equal(served.Profile.Serves, []string{"acme/*"}) {
		t.Fatalf("the policy serves GITHUB_TASK with serves %q; want acme/*", served.Profile.Serves)
	}
	if _, err := f.ask(t, otherLocation); !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "acme/other") {
		t.Fatalf("Create(GITHUB_TASK --target acme/other) = %v; want ErrTargetRefused naming acme/other", err)
	}
	f.requireNothingWritten(t, "the refused target")
	request, err := f.ask(t, widgetsLocation)
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(GITHUB_TASK --target acme/widgets) = %+v, %v; want one grant", request, err)
	}
	values, _, err := f.m.AirlockValues(t.Context(), *request.GrantID)
	if err != nil {
		t.Fatalf("AirlockValues(GITHUB_TASK): %v", err)
	}
	if got := values["GITHUB_TASK"].Serves; !slices.Equal(got, []string{"acme/widgets"}) {
		t.Errorf("the proxy's value of GITHUB_TASK serves %q; want acme/widgets, the target alone", got)
	}
}

// TestACredentialNamingNoProjectIsRefusedAProjectProfile: a session that names no project has no
// project whose repositories a target could be among, so its request for acme/widgets is refused
// ErrTargetRefused, saying so, before Dispatch's repository route, GitHub or anybody is asked.
func TestACredentialNamingNoProjectIsRefusedAProjectProfile(t *testing.T) {
	t.Parallel()
	f := newTaskFixture(t, policy.TierAgent)
	_, err := f.ask(t, widgetsLocation)
	if !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "names no project") {
		t.Fatalf("Create(GITHUB_TASK --target acme/widgets) by a session naming no project = %v; want ErrTargetRefused saying it names no project", err)
	}
	t.Logf("the refusal: %v", err)
	if calls := f.dispatch.ProjectCalls(); calls != 0 {
		t.Fatalf("Dispatch's project routes were asked %d times; want none for a credential naming no project", calls)
	}
	f.requireNothingWritten(t, "the refused request")
}

// TestAProjectProfileFailsClosedWhileDispatchCannotSayItsRepositories: while Dispatch's project
// routes do not answer, and on a broker that reads no project's repositories at all, a request of
// GITHUB_TASK is refused ErrProjectAccessUnavailable, a retryable refusal, with nothing written and
// GitHub asked nothing; and a release of a grant made before is refused the same way and mints
// nothing, the grant staying live, so it releases once Dispatch answers again.
func TestAProjectProfileFailsClosedWhileDispatchCannotSayItsRepositories(t *testing.T) {
	t.Parallel()
	f := newTaskFixture(t, policy.TierAgent, privProject)
	f.dispatch.SetProjectsDown(true)
	if _, err := f.ask(t, widgetsLocation); !errors.Is(err, ErrProjectAccessUnavailable) {
		t.Fatalf("Create(GITHUB_TASK) while Dispatch's project routes are down = %v; want ErrProjectAccessUnavailable", err)
	} else {
		t.Logf("the refusal while Dispatch is down: %v", err)
	}
	f.requireNothingWritten(t, "the request while Dispatch is down")
	reader := f.m.ProjectRepositories
	f.m.ProjectRepositories = nil
	if _, err := f.ask(t, widgetsLocation); !errors.Is(err, ErrProjectAccessUnavailable) {
		t.Fatalf("Create(GITHUB_TASK) on a broker that reads no repositories = %v; want ErrProjectAccessUnavailable", err)
	} else {
		t.Logf("the refusal with no reader: %v", err)
	}
	f.requireNothingWritten(t, "the request on a broker that reads no repositories")

	f.m.ProjectRepositories = reader
	f.dispatch.SetProjectsDown(false)
	request, err := f.ask(t, widgetsLocation)
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(GITHUB_TASK) once Dispatch answers = %+v, %v; want a grant", request, err)
	}
	f.dispatch.SetProjectsDown(true)
	if release, err := f.m.Values(t.Context(), *request.GrantID, f.enr, ReleaseCall{}); !errors.Is(err, ErrProjectAccessUnavailable) || release.Values != nil {
		t.Fatalf("Values(GITHUB_TASK) while Dispatch's project routes are down = %+v, %v; want ErrProjectAccessUnavailable and nothing released", release, err)
	}
	if bodies := f.tokenBodies(t); len(bodies) != 0 {
		t.Fatalf("GitHub was asked for tokens of %v while Dispatch could not say; want none", bodies)
	}
	f.dispatch.SetProjectsDown(false)
	if _, err := f.m.Values(t.Context(), *request.GrantID, f.enr, ReleaseCall{}); err != nil {
		t.Fatalf("Values(GITHUB_TASK) once Dispatch answers again = %v; want its token", err)
	}
}

// TestAWiderAnsweredRepositorySetIsRevoked: the release of a grant of acme/widgets and
// acme/gadgets asks GitHub for those two, and GitHub answers a token that reaches acme/other too.
// The release is refused, releasing nothing, and the token is revoked at GitHub, which no longer
// honours it.
func TestAWiderAnsweredRepositorySetIsRevoked(t *testing.T) {
	t.Parallel()
	f := newTaskFixture(t, policy.TierAgent, privProject)
	// The token the stand-in minted, written by the stand-in's goroutine and read once the release
	// that made it has returned.
	var mu sync.Mutex
	minted := ""
	f.github.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if seen.Method != http.MethodPost || !strings.HasSuffix(seen.Path, "/access_tokens") {
			return f.stand.Answer(w, r, seen)
		}
		recorded := httptest.NewRecorder()
		f.stand.Answer(recorded, r, seen)
		var answer map[string]any
		if err := json.Unmarshal(recorded.Body.Bytes(), &answer); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return true
		}
		named, _ := answer["repositories"].([]any)
		answer["repositories"] = append(named, map[string]string{"name": "other", "full_name": "acme/other"})
		mu.Lock()
		minted, _ = answer["token"].(string)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(recorded.Code)
		_ = json.NewEncoder(w).Encode(answer)
		return true
	})
	request, err := f.ask(t, widgetsLocation, gadgetsLocation)
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(GITHUB_TASK --target acme/widgets --target acme/gadgets) = %+v, %v; want a grant", request, err)
	}
	release, err := f.m.Values(t.Context(), *request.GrantID, f.enr, ReleaseCall{})
	if !errors.Is(err, ErrMintFailed) || release.Values != nil {
		t.Fatalf("Values(GITHUB_TASK) answered a token reaching acme/other = %+v, %v; want ErrMintFailed and nothing released", release, err)
	}
	if bodies := f.tokenBodies(t); len(bodies) != 1 || !slices.Equal(bodies[0], []string{"gadgets", "widgets"}) {
		t.Fatalf("GitHub was asked for tokens of %v; want one, of gadgets and widgets", bodies)
	}
	var revoked []string
	for _, seen := range f.github.Requests() {
		if seen.Method == http.MethodDelete && seen.Path == "/installation/token" {
			revoked = append(revoked, strings.TrimPrefix(seen.Header.Get("Authorization"), "Bearer "))
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if minted == "" || !slices.Equal(revoked, []string{minted}) {
		t.Fatalf("GitHub was given back %q; want the token it minted, %q", revoked, minted)
	}
	check, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.github.URL()+"/installation/repositories", nil)
	if err != nil {
		t.Fatal(err)
	}
	check.Header.Set("Authorization", "Bearer "+minted)
	answer, err := http.DefaultClient.Do(check)
	if err != nil {
		t.Fatalf("read with the revoked token: %v", err)
	}
	_ = answer.Body.Close()
	if answer.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GitHub answered a read with the wider token %d; want 401, the token revoked", answer.StatusCode)
	}
}

// TestAReleaseAfterDispatchStopsListingAGrantedRepositoryIsRefused: a grant of acme/widgets and
// acme/gadgets releases while PRIV's issues resolve to both. Once Dispatch answers acme/widgets
// alone, its release is refused ErrTargetRefused naming acme/gadgets, and GitHub is asked for no
// token; once Dispatch lists acme/gadgets again, the grant releases again.
func TestAReleaseAfterDispatchStopsListingAGrantedRepositoryIsRefused(t *testing.T) {
	t.Parallel()
	f := newTaskFixture(t, policy.TierAgent, privProject)
	request, err := f.ask(t, widgetsLocation, gadgetsLocation)
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(GITHUB_TASK --target acme/widgets --target acme/gadgets) = %+v, %v; want a grant", request, err)
	}
	if _, err := f.m.Values(t.Context(), *request.GrantID, f.enr, ReleaseCall{}); err != nil {
		t.Fatalf("Values(GITHUB_TASK) while PRIV resolves to both: %v", err)
	}
	f.dispatch.SetRepositories(privProject, []string{"acme/widgets"})
	release, err := f.m.Values(t.Context(), *request.GrantID, f.enr, ReleaseCall{})
	if !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "acme/gadgets") || release.Values != nil {
		t.Fatalf("Values(GITHUB_TASK) once Dispatch stopped listing acme/gadgets = %+v, %v; want ErrTargetRefused naming acme/gadgets", release, err)
	}
	t.Logf("the refusal: %v", err)
	if bodies := f.tokenBodies(t); len(bodies) != 1 {
		t.Fatalf("GitHub was asked for tokens of %v; want the one of the first release alone", bodies)
	}
	f.dispatch.SetRepositories(privProject, []string{"acme/gadgets", "acme/widgets"})
	if _, err := f.m.Values(t.Context(), *request.GrantID, f.enr, ReleaseCall{}); err != nil {
		t.Fatalf("Values(GITHUB_TASK) once Dispatch lists acme/gadgets again: %v", err)
	}
}

// TestAnApprovalReadsTheProjectsRepositoriesAgain: a request of acme/widgets put to a person while
// PRIV's issues resolve to it waits; once Dispatch no longer lists acme/widgets, an approval is
// refused ErrTargetRefused and grants nothing, the request still pending; once Dispatch lists it
// again, the same approval grants.
func TestAnApprovalReadsTheProjectsRepositoriesAgain(t *testing.T) {
	t.Parallel()
	f := newTaskFixture(t, policy.TierHuman, privProject)
	request, err := f.ask(t, widgetsLocation)
	if err != nil || request.State != "pending" || request.RecordID == nil {
		t.Fatalf("Create(GITHUB_TASK --target acme/widgets) = %+v, %v; want it pending", request, err)
	}
	f.dispatch.SetRepositories(privProject, []string{"acme/gadgets"})
	decision, err := f.m.ApplyDecision(t.Context(), *request.RecordID, true, fixtureOperator)
	if !errors.Is(err, ErrTargetRefused) || decision.GrantID != "" {
		t.Fatalf("an approval once Dispatch stopped listing acme/widgets = %+v, %v; want ErrTargetRefused and no grant", decision, err)
	}
	if got := readDecided(t, f.m, *request.RecordID); got.state != "pending" {
		t.Fatalf("after the refused approval the request is %+v; want it pending", got)
	}
	f.dispatch.SetRepositories(privProject, []string{"acme/gadgets", "acme/widgets"})
	if decision, err := f.m.ApplyDecision(t.Context(), *request.RecordID, true, fixtureOperator); err != nil || decision.GrantID == "" {
		t.Fatalf("an approval once Dispatch lists acme/widgets again = %+v, %v; want a grant", decision, err)
	}
}

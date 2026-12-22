// Request and release of account-wide and fixed-repository GitHub profiles.
// The GitHub stand-in records the token requests made by the real minter.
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
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// taskProfile is GITHUB_TASK, a profile of TASK_APP that reaches acme's installation.
const taskProfile = `{"name": "GITHUB_TASK", "source": "TASK_APP", "github": {"accounts": ["acme"], "permissions": {"contents": "write", "metadata": "read"}}}`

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
	local := memory.New(policytest.TypeSecret("TASK_APP", policy.OwnerShared, tier, policy.TypeGitHubApp, string(appValue)))
	st := storetest.Open(t)
	enr, key := newEnrollment(t, st, "session", "box-task-"+t.Name(), new(fixtureOperator), nil)
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		privProject: {Visibility: "private", Owner: otherPerson, Listed: []string{fixtureOperator, insider}, Resolved: []string{"acme/gadgets", "acme/widgets"}},
	}, nil)
	m := &Machine{
		Store:             st,
		Policy:            policytest.BoundProfiled(t, local, st, file, fixtureService),
		Secrets:           local,
		PendingTTL:        12 * time.Hour,
		Audience:          testAudience,
		Skew:              time.Minute,
		Replay:            replayer(st),
		ServicesByAccount: map[string]string{fixtureSubject: fixtureService},
		Subjects:          identities(t),
		Minters:           map[string]TypeMinter{policy.TypeGitHubApp: {Mint: secrets.GitHubApp{Base: service.URL()}.Mint}},
		Projects:          projectaccess.New(dispatch.URL, dispatch.Account, nil),
	}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, m.Policy)
	if served, ok := m.Policy.Get().Secrets["GITHUB_TASK"]; !ok || served.Profile.GitHub == nil {
		t.Fatalf("the policy serves GITHUB_TASK as %+v (refused: %+v); want a GitHub profile", served, m.Policy.Get().Refused)
	}
	nameProjects(t, m, enr, named...)
	return &taskFixture{m: m, enr: enr, key: key, dispatch: dispatch, github: service, stand: stand}
}

// ask is Create of GITHUB_TASK by the fixture's session, narrowed to locations.
func (f *taskFixture) ask(t *testing.T, locations ...string) (Request, error) {
	t.Helper()
	return f.m.Create(t.Context(), fixturePrincipal(t, f.m, f.enr), signTargetRequest(t, f.m, f.key, "GITHUB_TASK", locations...), "")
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

// Explicit targets narrow an account-wide profile for sessions and pods, without consulting a
// project's repository list.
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
			if calls := f.dispatch.ProjectCalls(); calls != 0 {
				t.Fatalf("Dispatch's project routes were called %d times; want none for an account-wide profile", calls)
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

// A fixed repository list refuses a target outside it before writing a request; a listed target
// is granted or put to a person, according to the secret's tier.
func TestATargetOutsideTheFixedProfileIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		tier, want string
	}{
		{policy.TierAgent, "granted"},
		{policy.TierHuman, "pending"},
	} {
		t.Run(row.tier, func(t *testing.T) {
			t.Parallel()
			fixed := `{"name": "GITHUB_TASK", "source": "TASK_APP", "github": {"accounts": ["acme"], "repositories": ["acme/gadgets", "acme/widgets"], "permissions": {"contents": "write", "metadata": "read"}}}`
			f := newTaskFixtureServing(t, row.tier, policytest.ProfilesFile(fixed), privProject)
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

// An account-wide profile accepts no target, an account target, and a repository target outside
// the named project's list. The first two mint for the whole installation.
func TestAccountWideProfileDoesNotRequireProjectRepositories(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		projects  []string
		locations []string
		want      []string
	}{
		{"no target and no project", nil, nil, nil},
		{"account target", []string{privProject}, []string{"https://github.com/acme"}, nil},
		{"repository outside project", []string{privProject}, []string{otherLocation}, []string{"other"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newTaskFixture(t, policy.TierAgent, row.projects...)
			f.dispatch.SetProjectsDown(true)
			request, err := f.ask(t, row.locations...)
			if err != nil || request.GrantID == nil {
				t.Fatalf("Create(GITHUB_TASK, %v) = %+v, %v; want a grant", row.locations, request, err)
			}
			release, err := f.m.Values(t.Context(), *request.GrantID, f.enr, ReleaseCall{})
			if err != nil || release.Values["GITHUB_TASK"] == "" {
				t.Fatalf("Values(GITHUB_TASK) = %+v, %v; want its token", release, err)
			}
			if bodies := f.tokenBodies(t); len(bodies) != 1 || !slices.Equal(bodies[0], row.want) {
				t.Fatalf("GitHub token request repositories = %v; want one request with %v", bodies, row.want)
			}
			if calls := f.dispatch.ProjectCalls(); calls != 0 {
				t.Fatalf("Dispatch's project routes were called %d times; want none", calls)
			}
		})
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

// A change to a project's repository list does not change an already granted profile's target.
func TestReleaseIgnoresChangesToProjectRepositories(t *testing.T) {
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
	if err != nil || release.Values["GITHUB_TASK"] == "" {
		t.Fatalf("Values(GITHUB_TASK) after Dispatch stopped listing acme/gadgets = %+v, %v; want a token", release, err)
	}
	if bodies := f.tokenBodies(t); len(bodies) != 2 || !slices.Equal(bodies[0], []string{"gadgets", "widgets"}) || !slices.Equal(bodies[1], []string{"gadgets", "widgets"}) {
		t.Fatalf("GitHub token request repositories = %v; want gadgets and widgets on both releases", bodies)
	}
}

// A pending account-wide request remains approvable when the project no longer lists its target.
func TestApprovalIgnoresChangesToProjectRepositories(t *testing.T) {
	t.Parallel()
	f := newTaskFixture(t, policy.TierHuman, privProject)
	request, err := f.ask(t, widgetsLocation)
	if err != nil || request.State != "pending" || request.RecordID == nil {
		t.Fatalf("Create(GITHUB_TASK --target acme/widgets) = %+v, %v; want it pending", request, err)
	}
	f.dispatch.SetRepositories(privProject, []string{"acme/gadgets"})
	decision, err := f.m.ApplyDecision(t.Context(), *request.RecordID, true, fixtureOperator)
	if err != nil || decision.GrantID == "" {
		t.Fatalf("approval after Dispatch stopped listing acme/widgets = %+v, %v; want a grant", decision, err)
	}
}

package requests

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	return newTaskFixtureWithGitHub(t, tier, file, proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme": 1001}}, named...)
}

// newTaskFixtureWithGitHub is newTaskFixtureServing whose GitHub stand-in serves the App and
// installations github describes.
func newTaskFixtureWithGitHub(t *testing.T, tier, file string, github proxyrulestest.GitHubOptions, named ...string) *taskFixture {
	t.Helper()
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	stand := proxyrulestest.NewGitHubStand(github)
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

// tokenRequest is one access_tokens request the GitHub stand-in was sent: the path, which names
// the installation, and the repositories and permissions its body names.
type tokenRequest struct {
	Path         string            `json:"-"`
	Repositories []string          `json:"repositories"`
	Permissions  map[string]string `json:"permissions"`
}

// tokenRequests is each access_tokens request the GitHub stand-in was sent, in order.
func (f *taskFixture) tokenRequests(t *testing.T) []tokenRequest {
	t.Helper()
	var asked []tokenRequest
	for _, seen := range f.github.Requests() {
		if seen.Method != http.MethodPost || !strings.HasSuffix(seen.Path, "/access_tokens") {
			continue
		}
		request := tokenRequest{Path: seen.Path}
		if err := json.Unmarshal([]byte(seen.Body), &request); err != nil {
			t.Fatalf("decode the access_tokens body %q: %v", seen.Body, err)
		}
		asked = append(asked, request)
	}
	return asked
}

// tokenBodies is the repositories of each access_tokens body the GitHub stand-in was sent, in
// order.
func (f *taskFixture) tokenBodies(t *testing.T) [][]string {
	t.Helper()
	var bodies [][]string
	for _, asked := range f.tokenRequests(t) {
		bodies = append(bodies, asked.Repositories)
	}
	return bodies
}

// revoked is the bearer of each DELETE /installation/token the GitHub stand-in was sent, in
// order: each token given back to GitHub.
func (f *taskFixture) revoked() []string {
	var tokens []string
	for _, seen := range f.github.Requests() {
		if seen.Method == http.MethodDelete && seen.Path == "/installation/token" {
			tokens = append(tokens, strings.TrimPrefix(seen.Header.Get("Authorization"), "Bearer "))
		}
	}
	return tokens
}

// readWith is the status the GitHub stand-in answers GET path with token as its bearer, sent on
// a transport of its own, which no other test server's Close reaches.
func (f *taskFixture) readWith(t *testing.T, token, path string) int {
	t.Helper()
	check, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, f.github.URL()+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	check.Header.Set("Authorization", "Bearer "+token)
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	answer, err := (&http.Client{Transport: transport}).Do(check)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	_ = answer.Body.Close()
	return answer.StatusCode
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
// If this test fails because it is brittle, delete it.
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
// If this test fails because it is brittle, delete it.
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
	minted := f.widenTokens(func(answer map[string]any) {
		named, _ := answer["repositories"].([]any)
		answer["repositories"] = append(named, map[string]string{"name": "other", "full_name": "acme/other"})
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
	if revoked := f.revoked(); minted() == "" || !slices.Equal(revoked, []string{minted()}) {
		t.Fatalf("GitHub was given back %q; want the token it minted, %q", revoked, minted())
	}
	if status := f.readWith(t, minted(), "/installation/repositories"); status != http.StatusUnauthorized {
		t.Fatalf("GitHub answered a read with the wider token %d; want 401, the token revoked", status)
	}
}

// widenTokens has the GitHub stand-in answer each token request it mints for as it would, changed
// by widen, and every other request as it would. It returns the token of the last answer widen
// changed, which the stand-in's goroutine writes: read it once the release that asked has
// returned.
func (f *taskFixture) widenTokens(widen func(answer map[string]any)) (minted func() string) {
	var mu sync.Mutex
	last := ""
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
		if recorded.Code == http.StatusCreated {
			widen(answer)
			mu.Lock()
			last, _ = answer["token"].(string)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(recorded.Code)
		_ = json.NewEncoder(w).Encode(answer)
		return true
	})
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return last
	}
}

// mergeBotPermissions are the permissions of mergeBotProfile: what a merge bot lands a pull
// request with.
const mergeBotPermissions = `{"contents": "write", "metadata": "read", "pull_requests": "write", "workflows": "write"}`

// mergeBotProfile is MERGE_BOT, a profile of TASK_APP fixed to the one repository acme/widgets
// and released as that account's bare token, as a merge bot's is.
const mergeBotProfile = `{"name": "MERGE_BOT", "source": "TASK_APP", "github": {"accounts": ["acme"], "repositories": ["acme/widgets"], "permissions": ` + mergeBotPermissions + `, "value": "token"}}`

// newMergeBotFixture is a taskFixture serving MERGE_BOT beside GITHUB_TASK, whose GitHub
// stand-in has the App installed on acme (installation 1001) with more than MERGE_BOT names: an
// uncut token reaches acme/other too, and the installation holds checks at write. So nothing but
// a token request's own body keeps the token to MERGE_BOT's repository and permissions.
func newMergeBotFixture(t *testing.T) *taskFixture {
	t.Helper()
	return newTaskFixtureWithGitHub(t, policy.TierAgent, policytest.ProfilesFile(taskProfile, mergeBotProfile), proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"acme": 1001},
		Repositories:  map[string][]string{"acme": {"other", "widgets"}},
		Permissions: map[string]map[string]string{"acme": {
			"checks": "write", "contents": "write", "metadata": "read", "pull_requests": "write", "workflows": "write",
		}},
	})
}

// releaseUntargeted is Create of name by the fixture's session with no target, which must grant
// it, and the release of that grant.
func (f *taskFixture) releaseUntargeted(t *testing.T, name string) (Release, error) {
	t.Helper()
	request, err := f.m.Create(testwait.Context(t), fixturePrincipal(t, f.m, f.enr), signTargetRequest(t, f.m, f.key, name), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(%s) with no target = %+v, %v; want a grant", name, request, err)
	}
	return f.m.Values(testwait.Context(t), *request.GrantID, f.enr, ReleaseCall{})
}

// TestAFixedProfileWithNoTargetAsksGitHubForItsOneRepositoryAndItsPermissionsAlone: the release
// of MERGE_BOT, fixed to acme/widgets and asked for with no target, asks GitHub for widgets alone
// and exactly MERGE_BOT's permissions, and hands over a token of acme/widgets alone.
func TestAFixedProfileWithNoTargetAsksGitHubForItsOneRepositoryAndItsPermissionsAlone(t *testing.T) {
	t.Parallel()
	f := newMergeBotFixture(t)
	release, err := f.releaseUntargeted(t, "MERGE_BOT")
	token := release.Values["MERGE_BOT"]
	if err != nil || token == "" {
		t.Fatalf("Values(MERGE_BOT) = %+v, %v; want its token", release, err)
	}
	asked := f.tokenRequests(t)
	if len(asked) != 1 || asked[0].Path != "/app/installations/1001/access_tokens" {
		t.Fatalf("token requests = %+v; want one, to acme's installation (1001)", asked)
	}
	if !slices.Equal(asked[0].Repositories, []string{"widgets"}) {
		t.Errorf("the token request names the repositories %q (none is the whole account); want widgets alone", asked[0].Repositories)
	}
	var want map[string]string
	if err := json.Unmarshal([]byte(mergeBotPermissions), &want); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(asked[0].Permissions, want) {
		t.Errorf("the token request asks for the permissions %v; want exactly MERGE_BOT's, %v", asked[0].Permissions, want)
	}
	for path, status := range map[string]int{
		"/repos/acme/widgets": http.StatusOK,
		"/repos/acme/other":   http.StatusNotFound,
	} {
		if got := f.readWith(t, token, path); got != status {
			t.Errorf("GitHub answered GET %s with the released token %d; want %d", path, got, status)
		}
	}
}

// TestAWiderAnswerToAFixedProfileWithNoTargetIsRevoked: GitHub answers the release of MERGE_BOT,
// fixed to acme/widgets and asked for with no target, a token wider than its request: one of every
// repository of acme, or one holding a permission the request did not name. Each release is
// refused, handing over nothing, and the token is given back at GitHub, which no longer honours
// it. Each row widens one part of the answer alone, since the minter checks each part on its own.
func TestAWiderAnswerToAFixedProfileWithNoTargetIsRevoked(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		widen func(answer map[string]any)
	}{
		{"every repository", func(answer map[string]any) {
			answer["repository_selection"] = "all"
			delete(answer, "repositories")
		}},
		{"a permission the request did not name", func(answer map[string]any) {
			answer["permissions"].(map[string]any)["administration"] = "write"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newMergeBotFixture(t)
			minted := f.widenTokens(row.widen)
			release, err := f.releaseUntargeted(t, "MERGE_BOT")
			if !errors.Is(err, ErrMintFailed) || release.Values != nil {
				t.Fatalf("Values(MERGE_BOT) answered a token of %s = %+v, %v; want ErrMintFailed and nothing released", row.name, release, err)
			}
			if bodies := f.tokenBodies(t); len(bodies) != 1 || !slices.Equal(bodies[0], []string{"widgets"}) {
				t.Fatalf("GitHub was asked for tokens of %q; want one, of widgets alone", bodies)
			}
			if revoked := f.revoked(); minted() == "" || !slices.Equal(revoked, []string{minted()}) {
				t.Fatalf("GitHub was given back %q; want the token it minted, %q", revoked, minted())
			}
			if status := f.readWith(t, minted(), "/installation/repositories"); status != http.StatusUnauthorized {
				t.Fatalf("GitHub answered a read with the wider token %d; want 401, the token revoked", status)
			}
		})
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
// If this test fails because it is brittle, delete it.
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

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// transferredLegion is the pair a deployment configures over sjawhar/legion's transfer to
// cybermonklabs: the records of a tree opened before it keep sjawhar/legion, while GitHub holds
// the repository under cybermonklabs/legion, on cybermonklabs' installation.
var transferredLegion = ghrepo.MustRenames(ghrepo.MustRename(renameFrom, renameTo))

// transferStates are the states a transferred repository's calls are driven in: the configured
// pair with both role Apps answered installed on the name GitHub holds the repository under, that
// same pair with one more repository of the owner the transfer moved it away from served beside
// it, and no pair at all. The second is the state of the production failure of 2026-11-06 —
// sjawhar/oh-my-pi served beside the pair made sjawhar an owner of the project, which switched the
// live pair off under the owner rule this replaced, and 47 trees could not push for 42 minutes —
// and it must address exactly what the first does. The third is the control: with no pair
// configured every call is addressed at the recorded repository, as it always was.
var transferStates = []struct {
	name    string
	renames ghrepo.Renames
	// served is the names both role Apps answered installed on, as GitHub names each.
	served []string
	// want is the repository every GitHub call for a tree recorded on sjawhar/legion addresses,
	// and whose owner its token is minted for.
	want string
}{
	{name: "state A: the pair configured", renames: transferredLegion,
		served: []string{"cybermonklabs/legion"}, want: "cybermonklabs/legion"},
	{name: "state B: the pair configured and the old owner's other repository served", renames: transferredLegion,
		served: []string{"cybermonklabs/legion", "sjawhar/oh-my-pi"}, want: "cybermonklabs/legion"},
	{name: "no pair configured", served: []string{"sjawhar/legion"}, want: "sjawhar/legion"},
}

// renamedRepositories is the repository state the refresher's preparation leaves (prepareLive):
// both role Apps answered installed on each of served (repositories.fill), under the configured
// pairs.
func renamedRepositories(served []string, renames ghrepo.Renames) *repositories {
	repos := newRepositories("LEGION", renames)
	for _, repo := range served {
		repos.fill(ghrepo.MustParse(repo))
	}
	return repos
}

// renameOutbox is the outbox a transfer's rows run on: the implement App (roleTokens, whose token
// names the owner it was minted for), GitHub at api, and the repository state — served, the names
// both role Apps answered installed on, and the configured pairs — as the refresher leaves it.
func renameOutbox(t *testing.T, pool *store.Pool, records record.Store, api string, served []string, renames ghrepo.Renames) *outbox {
	t.Helper()
	return &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, tokens: roleTokens{},
		project: "legion", githubAPI: api, repositories: renamedRepositories(served, renames), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
}

// renameGitHub is GitHub as a transferred repository's calls reach it: every REST path and every
// GraphQL variable pair naming a repository, with the bearer each request carried.
type renameGitHub struct {
	url     string
	mu      sync.Mutex
	calls   []renameCall
	answers func(r *http.Request, body string) string
}

// renameCall is one request: the method and path GitHub received, with the query where the call
// carries one, the repository it named — the `<owner>/<name>` of a REST path or of a GraphQL
// query's variables, empty for a call that names none — and its Authorization header.
type renameCall struct {
	method string
	path   string
	repo   string
	bearer string
}

func newRenameGitHub(t *testing.T, answers func(r *http.Request, body string) string) *renameGitHub {
	t.Helper()
	g := &renameGitHub{answers: answers}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		call := renameCall{method: r.Method, path: r.URL.RequestURI(), bearer: r.Header.Get("Authorization")}
		if parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/repos/"), "/", 3); r.URL.Path != "/graphql" && len(parts) >= 2 {
			call.repo = parts[0] + "/" + parts[1]
		}
		if r.URL.Path == "/graphql" {
			var query struct {
				Variables struct{ Owner, Name string } `json:"variables"`
			}
			if err := json.Unmarshal(body, &query); err != nil {
				t.Errorf("decode the GraphQL request %s: %v", body, err)
			}
			if query.Variables.Owner != "" {
				call.repo = query.Variables.Owner + "/" + query.Variables.Name
			}
		}
		g.mu.Lock()
		g.calls = append(g.calls, call)
		g.mu.Unlock()
		_, _ = io.WriteString(w, g.answers(r, string(body)))
	}})
	return g
}

// named is every repository GitHub was asked about, and every bearer it was asked with.
func (g *renameGitHub) named() (repos, bearers []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, call := range g.calls {
		if call.repo != "" {
			repos = append(repos, call.repo)
		}
		bearers = append(bearers, call.bearer)
	}
	return repos, bearers
}

// requests is every call GitHub received, as `<METHOD> <path> <bearer>`: the record of which
// repository each request addressed and which owner its token was minted for.
func (g *renameGitHub) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	made := make([]string, 0, len(g.calls))
	for _, call := range g.calls {
		made = append(made, call.method+" "+call.path+" "+call.bearer)
	}
	return made
}

// assertAddressed holds every call GitHub received to one repository and one bearer: app's token
// minted for that repository's owner, and no call naming any other repository.
func (g *renameGitHub) assertAddressed(t *testing.T, app appauth.AppRole, repo string) {
	t.Helper()
	repos, bearers := g.named()
	if len(repos) == 0 {
		t.Fatalf("GitHub was asked about no repository at all, want %s", repo)
	}
	owner := ghrepo.MustParse(repo).Owner()
	for _, named := range repos {
		if named != repo {
			t.Errorf("GitHub was asked about %s, want %s: a record's name is no address once the repository has moved", named, repo)
		}
	}
	for _, bearer := range bearers {
		if want := "Bearer " + string(app) + "-app-token-for-" + owner; bearer != want {
			t.Errorf("a GitHub call carried %q, want %q: the token is minted for the owner whose installation holds the repository", bearer, want)
		}
	}
}

// identityTokens is roleTokens with a bot identity of its own for each owner, so a lease shows
// the owner it was minted for.
type identityTokens struct{ roleTokens }

func (t identityTokens) Token(ctx context.Context, role appauth.AppRole, owner string, _ []string) (appauth.Lease, error) {
	lease, err := t.roleTokens.Token(ctx, role, owner, []string{"legion"})
	lease.Identity = runtime.GitIdentity{Name: "legion-" + string(role) + "[bot] of " + owner, Email: owner + "@users.noreply.github.com"}
	return lease, err
}

// The git identity a tree recorded before its repository's transfer commits as is minted on the
// installation that holds the repository now: the record keeps sjawhar/legion, and under the
// configured pair with cybermonklabs served the lease is cybermonklabs', which is the half the
// old owner cannot supply — the installation covering a transferred repository is the new
// owner's, so without this a launch and a working-copy adoption of such a tree both fail. Both
// of identity's callers, a launch's spec (specs.SpawnSpec) and a working copy's adoption
// (adoptIdentity), hand it the recorded repository and leave the owner to it. With no pair
// configured the same record is minted for sjawhar, as it always was.
func TestTheGitIdentityOfATreeRecordedBeforeAConfiguredRenameIsMintedForTheOwnerGitHubServes(t *testing.T) {
	t.Parallel()
	recorded := ghrepo.MustParse("sjawhar/legion")
	for _, tc := range transferStates {
		t.Run(tc.name, func(t *testing.T) {
			owner := ghrepo.MustParse(tc.want).Owner()
			w := &workflowRuntime{tokens: identityTokens{}, repositories: renamedRepositories(tc.served, tc.renames)}
			want := runtime.GitIdentity{Name: "legion-implement[bot] of " + owner, Email: owner + "@users.noreply.github.com"}

			launch, err := w.identity(context.Background(), "LEGION-208", claim.RoleImplementer, recorded)
			if err != nil || launch != want {
				t.Fatalf("the identity of a launch on %s = %+v, %v; want %+v", recorded, launch, err, want)
			}
			adopt := adoptIdentity(w.identity, func(context.Context, string) (ghrepo.Repository, string, error) {
				return recorded, "main", nil
			})
			adopted, err := adopt(context.Background(), claim.RoleImplementer, "LEGION-208")
			if err != nil || adopted != want {
				t.Fatalf("the identity of an adoption of %s = %+v, %v; want %+v", recorded, adopted, err, want)
			}
		})
	}
}

// A role the deployment defines, on an issue whose plan defines no role of its name, commits as the
// bot of the App its github_app setting names, and the map the workflow reads is built from the
// settings' roles (deploymentApps): the checker, set to implement, commits as the implement App's
// bot and the critic, which names review, as the review App's. A role nothing defines gets no
// identity: its identity is appauth.ErrRoleNotDefined.
func TestTheGitIdentityOfADeploymentRoleIsItsAppsBot(t *testing.T) {
	t.Parallel()
	recorded := ghrepo.MustParse("sjawhar/legion")
	tc := transferStates[0]
	owner := ghrepo.MustParse(tc.want).Owner()
	apps := deploymentApps([]config.Role{
		{Name: "checker", Type: "testing", GitHubApp: config.RoleAppImplement},
		{Name: "critic", Type: "review", GitHubApp: config.RoleAppReview},
	})
	if want := (appauth.DeploymentApps{"checker": appauth.Implement, "critic": appauth.Review}); !maps.Equal(apps, want) {
		t.Fatalf("deploymentApps = %v, want %v", apps, want)
	}
	w := &workflowRuntime{tokens: identityTokens{}, repositories: renamedRepositories(tc.served, tc.renames), roleApps: appauth.RoleApps{Deployed: apps}}
	for role, app := range map[claim.Role]string{"checker": "implement", "critic": "review"} {
		want := runtime.GitIdentity{Name: "legion-" + app + "[bot] of " + owner, Email: owner + "@users.noreply.github.com"}
		if got, err := w.identity(context.Background(), "LEGION-208", role, recorded); err != nil || got != want {
			t.Errorf("the identity of %s = %+v, %v; want %+v", role, got, err, want)
		}
	}
	if got, err := w.identity(context.Background(), "LEGION-208", "ghost", recorded); !errors.Is(err, appauth.ErrRoleNotDefined) {
		t.Errorf("the identity of ghost = %+v, %v; want an error that is appauth.ErrRoleNotDefined", got, err)
	}
}

// A role an issue's plan defines commits as the bot of the App of its type: coder, of the type
// implementation, as the implement App's, and prober, of the type testing, as the review App's.
// The plan is the issue's own, so the same role on an issue whose plan does not define it gets
// no identity, which would otherwise stop its launch at the git identity (specs.SpawnSpec).
func TestTheGitIdentityOfARoleOfAPlanIsTheBotOfItsType(t *testing.T) {
	t.Parallel()
	recorded := ghrepo.MustParse("sjawhar/legion")
	tc := transferStates[0]
	owner := ghrepo.MustParse(tc.want).Owner()
	planned := map[claim.Role]appauth.Planned{"coder": {Defines: true, Type: "implementation"}, "prober": {Defines: true, Type: "testing"}}
	fake := func(_ context.Context, issue string, role claim.Role) (appauth.Planned, error) {
		if issue != "LEGION-43" {
			return appauth.Planned{}, nil
		}
		return planned[role], nil
	}
	w := &workflowRuntime{tokens: identityTokens{}, repositories: renamedRepositories(tc.served, tc.renames), roleApps: appauth.RoleApps{Plan: fake}}
	for role, app := range map[claim.Role]string{"coder": "implement", "prober": "review"} {
		want := runtime.GitIdentity{Name: "legion-" + app + "[bot] of " + owner, Email: owner + "@users.noreply.github.com"}
		if got, err := w.identity(context.Background(), "LEGION-43", role, recorded); err != nil || got != want {
			t.Errorf("the identity of %s on LEGION-43 = %+v, %v; want %+v", role, got, err, want)
		}
	}
	if got, err := w.identity(context.Background(), "LEGION-44", "coder", recorded); !errors.Is(err, appauth.ErrRoleNotDefined) {
		t.Errorf("the identity of coder on LEGION-44 = %+v, %v; want an error that is appauth.ErrRoleNotDefined", got, err)
	}
}

// The branch of a tree recorded before its repository's transfer is created on the repository
// GitHub holds it under now: the record keeps sjawhar/legion, and both calls the create costs —
// the read of the base branch's ref and the create of the issue's own — are addressed at
// cybermonklabs/legion on the implement App's token minted for cybermonklabs. The token is the
// half the old name cannot supply, and the address matters here as it does nowhere else: a
// create is a write, and GitHub's redirect of a transferred repository carries no write, so a
// branch created under the name the repository moved away from is created nowhere and every
// role of the tree would push to a branch that does not exist.
func TestTheBranchOfATreeRecordedBeforeItsTransferIsCreatedOnTheRepositoryGitHubServes(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"}
	for _, tc := range transferStates {
		t.Run(tc.name, func(t *testing.T) {
			github := newRenameGitHub(t, func(r *http.Request, _ string) string {
				if r.Method == http.MethodGet {
					return `{"object":{"sha":"` + branchBaseCommit + `","type":"commit"}}`
				}
				return `{}`
			})
			// The create reads no record of its own: the issue it is given carries the
			// repository, so this outbox needs no database.
			runner := renameOutbox(t, nil, record.NewStore(), github.url, tc.served, tc.renames)

			if err := runner.createBranch(context.Background(), issue); err != nil {
				t.Fatalf("create the branch of %s: %v", issue.Key, err)
			}

			github.assertAddressed(t, appauth.Implement, tc.want)
			bearer := "Bearer implement-app-token-for-" + ghrepo.MustParse(tc.want).Owner()
			want := []string{
				"GET /repos/" + tc.want + "/git/ref/heads/main " + bearer,
				"POST /repos/" + tc.want + "/git/refs " + bearer,
			}
			if got := github.requests(); !slices.Equal(got, want) {
				t.Fatalf("GitHub calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

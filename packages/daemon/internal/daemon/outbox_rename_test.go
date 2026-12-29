package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

var transferredLegion = ghrepo.MustRenames(ghrepo.MustRename(renameFrom, renameTo))

var transferStates = []struct {
	name    string
	renames ghrepo.Renames
	served  []string
	want    string
}{
	{name: "state A: the pair configured", renames: transferredLegion,
		served: []string{"cybermonklabs/legion"}, want: "cybermonklabs/legion"},
	{name: "state B: the pair configured and the old owner's other repository served", renames: transferredLegion,
		served: []string{"cybermonklabs/legion", "sjawhar/oh-my-pi"}, want: "cybermonklabs/legion"},
	{name: "no pair configured", served: []string{"sjawhar/legion"}, want: "sjawhar/legion"},
}

func renamedRepositories(served []string, renames ghrepo.Renames) *repositories {
	repos := newRepositories("LEGION", renames)
	for _, repo := range served {
		repos.fill(ghrepo.MustParse(repo))
	}
	return repos
}

func renameOutbox(t *testing.T, pool *store.Pool, records record.Store, api string, served []string, renames ghrepo.Renames) *outbox {
	t.Helper()
	return &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, tokens: roleTokens{},
		project: "legion", githubAPI: api, repositories: renamedRepositories(served, renames), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
}

type renameGitHub struct {
	url     string
	mu      sync.Mutex
	calls   []renameCall
	answers func(r *http.Request, body string) string
}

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

func (g *renameGitHub) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	made := make([]string, 0, len(g.calls))
	for _, call := range g.calls {
		made = append(made, call.method+" "+call.path+" "+call.bearer)
	}
	return made
}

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

type identityTokens struct{ roleTokens }

func (t identityTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := t.roleTokens.Token(ctx, role, owner)
	lease.Identity = runtime.GitIdentity{Name: "legion-" + string(role) + "[bot] of " + owner, Email: owner + "@users.noreply.github.com"}
	return lease, err
}

func TestTheGitIdentityOfATreeRecordedBeforeAConfiguredRenameIsMintedForTheOwnerGitHubServes(t *testing.T) {
	t.Parallel()
	recorded := ghrepo.MustParse("sjawhar/legion")
	for _, tc := range transferStates {
		t.Run(tc.name, func(t *testing.T) {
			owner := ghrepo.MustParse(tc.want).Owner()
			w := &workflowRuntime{tokens: identityTokens{}, repositories: renamedRepositories(tc.served, tc.renames)}
			want := runtime.GitIdentity{Name: "legion-implement[bot] of " + owner, Email: owner + "@users.noreply.github.com"}

			launch, err := w.identityAs(context.Background(), appauth.Implement, claim.RoleImplementer, recorded)
			if err != nil || launch != want {
				t.Fatalf("the identity of a launch on %s = %+v, %v; want %+v", recorded, launch, err, want)
			}
		})
	}
}

// An ancestry comparison must use the serving repository's URL and its owner's token.
func TestTaskAncestryReadUsesTheRepositoryGitHubServesAfterTransfer(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"}
	for _, tc := range transferStates {
		t.Run(tc.name, func(t *testing.T) {
			github := newRenameGitHub(t, func(*http.Request, string) string {
				return `{"status":"ahead","ahead_by":1}`
			})
			runner := renameOutbox(t, nil, record.NewStore(), github.url, tc.served, tc.renames)

			client, err := runner.branchClient(t.Context(), issue)
			if err != nil {
				t.Fatal(err)
			}
			comparison, err := client.Compare(t.Context(), "input-head", "passed-head")
			if err != nil || comparison.Status != "ahead" {
				t.Fatalf("read task ancestry: %+v, %v", comparison, err)
			}

			github.assertAddressed(t, appauth.Implement, tc.want)
			bearer := "Bearer implement-app-token-for-" + ghrepo.MustParse(tc.want).Owner()
			want := []string{"GET /repos/" + tc.want + "/compare/input-head...passed-head?per_page=1 " + bearer}
			if got := github.requests(); !slices.Equal(got, want) {
				t.Fatalf("GitHub calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

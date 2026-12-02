package daemon

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A record keeps the repository's name until the one-time rename pass, and GitHub, after a transfer, holds
// the repository under the other name on the other owner's installation. Every GitHub call the
// daemon makes for a recorded tree therefore reads the name GitHub serves (repositories.serving),
// and the two reads of a pull request are no exception:
//
//   - readPullRequest, which the per-issue read and the merge-state read both go through, would
//     otherwise GET /repos/<recorded>/pulls/<n> with a token minted on the installation the
//     repository has left;
//   - openPullRequestOn would query the wrong repository with a token from the wrong installation.
//
// With no pair configured the same record is read under its own name, as a deployment that
// configures no rename always did.
func TestThePullRequestReadsOfATreeRecordedBeforeItsTransferAddressTheRepositoryGitHubServes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		renames ghrepo.Renames
		served  string
		want    string
	}{
		{name: "the pair configured", renames: transferredCapture, served: "cybermonklabs/widgets", want: "cybermonklabs/widgets"},
		{name: "no pair configured", served: "acme/widgets", want: "acme/widgets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, read := range []struct {
				name string
				run  func(t *testing.T, w *workflowRuntime, pr record.PullRequest)
			}{
				{name: "the read of a recorded pull request", run: func(t *testing.T, w *workflowRuntime, pr record.PullRequest) {
					if _, pull, err := w.readPullRequest(context.Background(), pr); err != nil || pull.Number != pr.Number {
						t.Fatalf("read the pull request = %+v, %v; want GitHub's answer for #%d", pull, err, pr.Number)
					}
				}},
				{name: "the query of an issue's branch", run: func(t *testing.T, w *workflowRuntime, pr record.PullRequest) {
					pull, found, err := w.openPullRequestOn(context.Background(), pr.Repo, pr.Branch)
					if err != nil || !found || pull.Number != pr.Number {
						t.Fatalf("read the open pull request = %+v, %v, %v; want #%d found on %s",
							pull, found, err, pr.Number, pr.Branch)
					}
				}},
			} {
				t.Run(read.name, func(t *testing.T) {
					github := newReadRenameGitHub(t, tc.want)
					pool := isolatedOutboxPool(t)
					pr := record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-1", Repo: "acme/widgets",
						Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: "code"}
					seedRenamedCapture(t, pool, pr)
					w := readRuntime(pool, github.url, quietLogger())
					repos := newRepositories("CAPTURE", tc.renames)
					repos.fill(ghrepo.MustParse(tc.served))
					w.repositories = repos
					// roleTokens names the owner each lease was minted for, which is half of what
					// this case checks. The other half is the repository each read addresses.
					w.tokens = roleTokens{}

					read.run(t, w, pr)

					github.assertAddressed(t, tc.want, pr.Branch)
				})
			}
		})
	}
}

// transferredCapture is the pair a deployment configures over the CAPTURE project's own transfer:
// its records keep acme/widgets, and GitHub holds the repository as cybermonklabs/widgets.
var transferredCapture = ghrepo.MustRenames(ghrepo.MustRename("acme/widgets", "cybermonklabs/widgets"))

// readRenameGitHub records the repository and bearer for both reads, and the head ref for
// the branch query.
type readRenameGitHub struct {
	url          string
	repo         string
	mu           sync.Mutex
	repositories []string
	heads        []string
	calls        []string
}

func newReadRenameGitHub(t *testing.T, repo string) *readRenameGitHub {
	t.Helper()
	g := &readRenameGitHub{repo: repo}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		query, byHead := githubtest.ReadOpenPullRequests(r)
		address := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/pulls/86")
		if byHead {
			address = query.Repository
		}
		g.mu.Lock()
		g.repositories = append(g.repositories, address)
		g.calls = append(g.calls, r.Header.Get("Authorization"))
		if byHead {
			g.heads = append(g.heads, query.Head)
		}
		g.mu.Unlock()
		pull := fmt.Sprintf(`{"number":86,"state":"open","merged":false,"mergeable_state":"clean",`+
			`"head":{"sha":"code","ref":"legion/CAPTURE-1","repo":{"full_name":%q}},`+
			`"base":{"ref":"main","sha":"base","repo":{"full_name":%q}}}`, g.repo, g.repo)
		switch {
		case byHead:
			githubtest.WriteOpenPullRequests(t, w, pull)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+g.repo+"/pulls/86":
			_, _ = io.WriteString(w, pull)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	return g
}

// assertAddressed checks the serving repository and its token. It also checks the head ref
// when a read queries by branch.
func (g *readRenameGitHub) assertAddressed(t *testing.T, repo, branch string) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.repositories) != 1 {
		t.Fatalf("GitHub was asked about %v, want one read of %s", g.repositories, repo)
	}
	owner := ghrepo.MustParse(repo).Owner()
	for _, named := range g.repositories {
		if named != repo {
			t.Errorf("GitHub was asked about %s, want %s: a record's name is no address once the repository has moved", named, repo)
		}
	}
	for _, bearer := range g.calls {
		if want := "Bearer implement-app-token-for-" + owner; bearer != want {
			t.Errorf("a read carried %q, want %q: the token is minted for the owner whose installation holds the repository", bearer, want)
		}
	}
	for _, head := range g.heads {
		if head != branch {
			t.Errorf("the query filtered on head ref %q, want %q", head, branch)
		}
	}
}

// seedRenamedCapture records the issue and its pull request under the name the record was written
// with, which is the name GitHub no longer serves.
func seedRenamedCapture(t *testing.T, pool *store.Pool, pr record.PullRequest) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, record.Issue{Key: pr.Issue, Repo: pr.Repo, DefaultBranch: "main",
			GitHubRepo: pr.Repo, Tree: pr.Issue, Project: "CAPTURE", Title: "root", Phase: phase.Implementing,
			Generation: 1, Status: "in_progress", Rank: "U"}); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, pr); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: pr.Issue, Role: claim.RoleImplementer, Claim: "implement-claim"})
	}); err != nil {
		t.Fatalf("seed the transferred tree: %v", err)
	}
}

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

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// twoOwnersGitHub is GitHub's REST and GraphQL API for every repository, as the outbox's
// repository-dependent rows call it: each default branch's ref, each create of a ref, and each
// pull request read and disarm. It records each call as "<METHOD> <path or owner/name> <bearer>".
type twoOwnersGitHub struct {
	url   string
	mu    sync.Mutex
	calls []string
}

func newTwoOwnersGitHub(t *testing.T) *twoOwnersGitHub {
	t.Helper()
	g := &twoOwnersGitHub{}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			var request struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode the GraphQL request: %v", err)
			}
			g.record("GRAPHQL", request.Variables["owner"].(string)+"/"+request.Variables["name"].(string), bearer)
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":{"id":"PR_42","headRefOid":"head","autoMergeRequest":null,"mergeQueueEntry":null}}}}`)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/git/ref/heads/"):
			g.record(r.Method, r.URL.Path, bearer)
			_, _ = io.WriteString(w, `{"object":{"sha":"`+branchBaseCommit+`","type":"commit"}}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git/refs"):
			g.record(r.Method, r.URL.Path, bearer)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{}`)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	return g
}

func (g *twoOwnersGitHub) record(method, target, bearer string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, method+" "+target+" "+bearer)
}

func (g *twoOwnersGitHub) called() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

// Workspace provisioning and removal use each issue's own repository.
func TestEachIssuesActionsActOnTheRepositoryItsRecordNames(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	github := newTwoOwnersGitHub(t)
	until := time.Now().Add(time.Hour)
	widgets := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Widgets",
		Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until}
	tools := record.Issue{Key: "LEGION-209", Repo: "zeta/tools", DefaultBranch: "release/v7.1", GitHubRepo: "zeta/tools", Project: "LEGION", Tree: "LEGION-209", Title: "Tools",
		Phase: phase.Done, Generation: 1, Status: "done", Rank: "V", LingerUntil: &until}
	putOutboxIssue(t, pool, records, widgets)
	putOutboxIssue(t, pool, records, tools)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	stateDir := t.TempDir()
	var provisioned []string
	var removed []string
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: roleTokens{}, project: "legion",
		stateDir: stateDir, githubAPI: github.url,
		acts: outboxActs{
			provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
				provisioned = append(provisioned, request.Issue+" "+request.Repo.String()+"@"+request.DefaultBranch)
				return workspace.Workspace{Dir: t.TempDir()}, nil
			},
			remove: func(_ context.Context, working workspace.Workspace, _ sync.Locker) error {
				removed = append(removed, working.Dir)
				return nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}

	for _, issue := range []record.Issue{widgets, tools} {
		if err := runner.provisionWorkspace(context.Background(), issue); err != nil {
			t.Fatalf("provision the workspace of %s: %v", issue.Key, err)
		}
		row := mustOutboxRow(t, issue.Key, record.WorkspaceRemove{Linger: 1}, time.Now())
		if err := runner.removeWorkspace(context.Background(), row, record.WorkspaceRemove{Linger: 1}); err != nil {
			t.Fatalf("remove the workspace of %s: %v", issue.Key, err)
		}
	}

	if got := github.called(); len(got) != 0 {
		t.Fatalf("workspace operations sent GitHub calls %v; want none", got)
	}
	if want := []string{"LEGION-208 acme/widgets@main", "LEGION-209 zeta/tools@release/v7.1"}; !slices.Equal(provisioned, want) {
		t.Fatalf("provisioned %v, want %v", provisioned, want)
	}
	var wantRemoved []string
	for _, issue := range []record.Issue{widgets, tools} {
		located, err := workspace.Location(stateDir, ghrepo.MustParse(issue.Repo), issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		wantRemoved = append(wantRemoved, located.Dir)
	}
	if !slices.Equal(removed, wantRemoved) {
		t.Fatalf("removed %v, want each issue's clone in its own repository, %v", removed, wantRemoved)
	}
}

// Pull-request preparation resolves the repository from the current issue record, including
// when the boot backfilled the repository's spelling and default branch.
func TestARowQueuedBeforeTheFillActsOnTheFilledRepository(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := projectRecords{Store: record.NewStore(), project: "LEGION"}
	if _, err := pool.Exec(context.Background(), `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-7', 'LEGION-7', 'LEGION', 'queued', 'admitted', 1, 'in_progress', 'A', 1)`); err != nil {
		t.Fatal(err)
	}

	named := newRepositoryGitHubFor(t, "Zeta/Tools", "release/v7.1")
	client := &listingDispatch{summaries: []dispatch.IssueSummary{{Key: "LEGION-7", ResolvedRepo: "zeta/tools"}}}
	if _, err := backfillRepositories(context.Background(), repositoryBackfill{
		pool: pool, records: records, client: client, project: "LEGION", stateDir: t.TempDir(), acts: ownActs{},
		named: newDefaultBranches(roleTokens{}, nil, named, defaultBranchTTL, time.Now), reads: productionRepositoryReads(), log: quietLogger(),
	}); err != nil {
		t.Fatalf("backfill: %v", err)
	}

	github := newTwoOwnersGitHub(t)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records.Store, tokens: roleTokens{}, project: "legion",
		githubAPI: github.url, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	issue, err := runner.issue(t.Context(), "LEGION-7")
	if err != nil {
		t.Fatal(err)
	}
	gitHub, _, err := runner.branchClient(t.Context(), issue)
	if err != nil {
		t.Fatal(err)
	}
	var read map[string]any
	if err := gitHub.Get(t.Context(), "/git/ref/heads/"+issue.DefaultBranch, &read); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /repos/Zeta/Tools/git/ref/heads/release/v7.1 implement-app-token-for-Zeta",
	}
	if got := github.called(); !slices.Equal(got, want) {
		t.Fatalf("GitHub calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// newRepositoryGitHubFor answers GET /repos/{owner}/{repo} for any repository as fullName at
// defaultBranch.
func newRepositoryGitHubFor(t *testing.T, fullName, defaultBranch string) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"full_name":"`+fullName+`","default_branch":"`+defaultBranch+`"}`)
	}})
}

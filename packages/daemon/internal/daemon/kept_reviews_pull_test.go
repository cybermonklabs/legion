package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A task whose branch an earlier release prepared, on a repository GitHub now holds under a new
// owner, is found on that repository: the lookup lists the serving repository's pull requests whose
// head belongs to the serving owner, and records the serving name. Listing them under the old owner
// finds nothing, because a branch of the transferred repository belongs to its new owner.
func TestAJoinedTasksOpenPullRequestIsFoundAfterItsRepositoryMoved(t *testing.T) {
	t.Parallel()
	const recorded, serving, branch = "oldacme/widgets", "acme/widgets", "legion/LEGION-9.d"
	for _, tc := range []struct {
		name    string
		moved   bool
		listed  string
		recorde string
	}{
		{name: "the repository moved to a new owner", moved: true, listed: "/repos/" + serving + "/pulls head=acme:" + branch, recorde: serving},
		{name: "control: no pair configured", listed: "/repos/" + recorded + "/pulls head=oldacme:" + branch, recorde: recorded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var asked []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				asked = append(asked, r.URL.Path+" head="+r.URL.Query().Get("head"))
				mu.Unlock()
				owner := "oldacme"
				if r.URL.Path == "/repos/"+serving+"/pulls" {
					owner = "acme"
				}
				if r.URL.Query().Get("head") != owner+":"+branch {
					fmt.Fprint(w, `[]`)
					return
				}
				listing := serving
				if owner == "oldacme" {
					listing = recorded
				}
				fmt.Fprintf(w, `[{"number":47,"state":"open","draft":false,"head":{"ref":%q,"sha":"d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0","repo":{"full_name":%q}},`+
					`"base":{"ref":"main","repo":{"full_name":%q}}}]`, branch, listing, listing)
			}))
			t.Cleanup(server.Close)
			renames := ghrepo.Renames{}
			if tc.moved {
				renames = ghrepo.MustRenames(ghrepo.MustRename(recorded, serving))
			}
			repos := newRepositories("LEGION", renames)
			installed := appInstallations{implement: appInstallation{answered: true, installed: true}, review: appInstallation{answered: true, installed: true}}
			if tc.moved {
				// GitHub answers the transfer: the Apps are installed on the new name and not on the old one.
				repos.keepRead(ghrepo.MustParse(recorded), appInstallations{implement: appInstallation{answered: true}, review: appInstallation{answered: true}}, "")
				repos.keepRead(ghrepo.MustParse(serving), installed, "")
			} else {
				repos.keepRead(ghrepo.MustParse(recorded), installed, "")
			}
			tokens := &forgettingTokens{}
			w := &workflowRuntime{tokens: tokens, forget: tokens, githubAPI: server.URL, log: quietLogger(), repositories: repos}
			found, err := w.openPullRequestOn(context.Background(), recorded, branch)
			if err != nil {
				t.Fatalf("look up the open pull request of %s on %s: %v", branch, recorded, err)
			}
			if found == nil || found.Number != 47 || found.Repo != tc.recorde || found.HeadSHA == "" {
				t.Fatalf("the lookup found %+v, want #47 recorded under %s; GitHub was asked %q", found, tc.recorde, asked)
			}
			if !slices.Equal(asked, []string{tc.listed}) {
				t.Fatalf("GitHub was asked %q, want the one listing %q", asked, tc.listed)
			}
		})
	}
}

func TestAJoinedTaskPullRequestReadPreservesRepositoryIdentity(t *testing.T) {
	t.Parallel()
	const key, repo, branch = "CAPTURE-1", "acme/widgets", "legion/CAPTURE-1.d"
	const number, repositoryID = 47, 710
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review")
	forgetCapturePullRequest(t, pool)
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: repo, Number: number, Branch: branch,
			State: record.PullRequestOpen, HeadSHA: closedPullHead, Failing: []string{}, RepositoryID: repositoryID})
	}); err != nil {
		t.Fatal(err)
	}
	var lists atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls" || r.URL.Query().Get("head") != "acme:"+branch {
			http.NotFound(w, r)
			return
		}
		lists.Add(1)
		fmt.Fprintf(w, `[{"number":47,"state":"open","head":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/widgets","id":973}},
			"base":{"ref":"main","repo":{"full_name":"acme/widgets","id":710}}}]`, branch, joinedPullHead)
	}))
	t.Cleanup(server.Close)
	before := linkedRow(t, pool, repo, number)
	if before == nil || before.HeadSHA != closedPullHead || before.RepositoryID != repositoryID {
		t.Fatalf("before the lookup: %v; want old head and repository ID %d", before, repositoryID)
	}
	found, err := keptFactsRuntime(pool, server.URL).openPullRequestOn(ctx, repo, branch)
	if err != nil || found == nil || found.Repo != repo || found.Number != number || found.HeadSHA != joinedPullHead || lists.Load() != 1 {
		t.Fatalf("the REST listing returned %+v, error %v, listings %d; want %s#47 at the new head from one listing", found, err, lists.Load(), repo)
	}
	// The task resolver sets these workflow fields before passing the listed row to the store.
	found.Issue, found.Task, found.Generation, found.State = key, "d", 1, record.PullRequestOpen
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, *found)
	}); err != nil {
		t.Fatal(err)
	}
	got := linkedRow(t, pool, repo, number)
	if got == nil || got.HeadSHA != joinedPullHead || got.Generation != 1 || lists.Load() != 1 {
		t.Fatalf("after %d branch listings: %+v; want one listing and the newly listed head at generation 1", lists.Load(), got)
	}
	if got.RepositoryID != repositoryID {
		t.Fatalf("joined pull request %s#%d changed repository ID from %d to %d; want %d",
			repo, number, before.RepositoryID, got.RepositoryID, repositoryID)
	}
	t.Logf("joined pull request %s#%d stored repository ID %d (before the write: %d)", repo, number, got.RepositoryID, before.RepositoryID)
}

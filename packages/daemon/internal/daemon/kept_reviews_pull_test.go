package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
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

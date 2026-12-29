package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestEachGitHubClientOfATreeRecordedBeforeItsTransferAddressesTheRepositoryGitHubServes(t *testing.T) {
	t.Parallel()
	recorded := ghrepo.MustParse("sjawhar/legion")
	for _, site := range []struct {
		name   string
		app    appauth.AppRole
		path   string
		answer func(addressed string) string
		call   func(t *testing.T, repos *repositories, api string)
	}{
		{
			name: "the required-checks pass's read of a recorded pull request",
			app:  appauth.Implement, path: "/pulls/42",
			answer: func(string) string { return `{"number":42,"state":"open","base":{"ref":"main"},"head":{"sha":"head"}}` },
			call: func(t *testing.T, repos *repositories, api string) {
				t.Helper()
				w := &workflowRuntime{tokens: roleTokens{}, repositories: repos, githubAPI: api, log: quietLogger()}
				_, pull, err := w.readPullRequest(context.Background(), record.PullRequest{State: record.PullRequestOpen,
					Issue: "LEGION-208", Repo: recorded.String(), Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
				if err != nil {
					t.Fatalf("read the recorded pull request: %v", err)
				}
				if pull.Number != 42 || pull.Base.Ref != "main" {
					t.Errorf("the pull request read = #%d on %q, want #42 on main", pull.Number, pull.Base.Ref)
				}
			},
		},
		{
			name: "the review App's read of a review author's permission",
			app:  appauth.Review, path: "/collaborators/a-writer/permission",
			answer: func(string) string { return `{"permission":"write","user":{"login":"a-writer"}}` },
			call: func(t *testing.T, repos *repositories, api string) {
				t.Helper()
				w := &workflowRuntime{tokens: roleTokens{}, repositories: repos, githubAPI: api, log: quietLogger(),
					reviewAppLogin: "legion-reviewer[bot]"}
				canWrite, err := w.readPermission(context.Background(), recorded, "a-writer")
				if err != nil {
					t.Fatalf("read a-writer's permission: %v", err)
				}
				if !canWrite {
					t.Error("a-writer can write = false, want true: GitHub gives write access on the repository it holds the record's under now")
				}
			},
		},
		{
			name: "the read a record's repository and default branch are filled from",
			app:  appauth.Implement,
			answer: func(addressed string) string {
				return `{"full_name":"` + addressed + `","default_branch":"main"}`
			},
			call: func(t *testing.T, repos *repositories, api string) {
				t.Helper()
				branches := newDefaultBranches(roleTokens{}, repos, api, defaultBranchTTL, time.Now)
				named, err := branches.Named(context.Background(), recorded)
				if err != nil {
					t.Fatalf("read the default branch of %s: %v", recorded, err)
				}
				if named.DefaultBranch != "main" {
					t.Errorf("the default branch = %q, want main", named.DefaultBranch)
				}
			},
		},
	} {
		t.Run(site.name, func(t *testing.T) {
			for _, tc := range transferStates {
				t.Run(tc.name, func(t *testing.T) {
					github := newRenameGitHub(t, func(r *http.Request, _ string) string {
						addressed := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), site.path)
						return site.answer(addressed)
					})

					site.call(t, renamedRepositories(tc.served, tc.renames), github.url)

					github.assertAddressed(t, site.app, tc.want)
					owner := ghrepo.MustParse(tc.want).Owner()
					want := []string{"GET /repos/" + tc.want + site.path + " Bearer " + string(site.app) + "-app-token-for-" + owner}
					if got := github.requests(); !slices.Equal(got, want) {
						t.Fatalf("GitHub calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
					}
					t.Logf("a record naming %s: the request addressed /repos/%s%s, it carries no head=, and its token was minted for %s",
						recorded, tc.want, site.path, owner)
				})
			}
		})
	}
}

package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

func TestTheDefaultBranchOfARecordUsesTheRepositoryAndAppInstallationGitHubServes(t *testing.T) {
	t.Parallel()
	for _, tc := range transferStates {
		t.Run(tc.name, func(t *testing.T) {
			var exchanges atomic.Int32
			tokens, _ := appTokensWith(t, func(w http.ResponseWriter, r *http.Request, app string, _ int) {
				if r.Method != http.MethodGet || app != "1" {
					t.Errorf("installation discovery used %s and App %q, want GET and the implement App 1", r.Method, app)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				var installations []string
				for _, served := range tc.served {
					switch ghrepo.MustParse(served).Owner() {
					case "sjawhar":
						installations = append(installations, `{"id":101,"account":{"login":"sjawhar"}}`)
					case "cybermonklabs":
						installations = append(installations, `{"id":202,"account":{"login":"cybermonklabs"}}`)
					}
				}
				fmt.Fprintf(w, "[%s]", strings.Join(installations, ","))
			}, func(w http.ResponseWriter, r *http.Request) bool {
				if !strings.HasSuffix(r.URL.Path, "/access_tokens") {
					return false
				}
				exchanges.Add(1)
				if app := jwtIssuer(t, r); r.Method != http.MethodPost || app != "1" {
					t.Errorf("installation token exchange used %s and App %q, want POST and the implement App 1", r.Method, app)
					w.WriteHeader(http.StatusUnauthorized)
					return true
				}
				switch r.URL.Path {
				case "/app/installations/101/access_tokens":
					mintedToken(w, "implement-installation-101", exchangeBody(t, r))
				case "/app/installations/202/access_tokens":
					mintedToken(w, "implement-installation-202", exchangeBody(t, r))
				default:
					githubtest.Unexpected(t, w, r)
				}
				return true
			})
			github := newRenameGitHub(t, func(r *http.Request, _ string) string {
				return fmt.Sprintf(`{"full_name":%q,"default_branch":"main"}`, strings.TrimPrefix(r.URL.Path, "/repos/"))
			})
			branches := newDefaultBranches(tokens, renamedRepositories(tc.served, tc.renames), github.url, defaultBranchTTL, time.Now)

			got, err := branches.Named(t.Context(), ghrepo.MustParse("sjawhar/legion"))

			if err != nil || got.Name.String() != tc.want || got.DefaultBranch != "main" {
				t.Errorf("the default branch of the recorded repository = %s@%s, %v; want %s@main", got.Name, got.DefaultBranch, err, tc.want)
			}
			bearer := map[string]string{"sjawhar/legion": "implement-installation-101", "cybermonklabs/legion": "implement-installation-202"}[tc.want]
			want := []string{"GET /repos/" + tc.want + " Bearer " + bearer}
			if got := github.requests(); !slices.Equal(got, want) {
				t.Errorf("GitHub repository requests = %q, want %q", got, want)
			}
			if got := exchanges.Load(); got != 1 {
				t.Errorf("installation token exchanges = %d, want one", got)
			}
		})
	}
}

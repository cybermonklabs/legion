package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

func TestTheDefaultBranchOfARecordUsesTheRepositoryAndAppInstallationGitHubServes(t *testing.T) {
	t.Parallel()
	const installationsPath = "/app/installations/"
	for _, tc := range transferStates {
		t.Run(tc.name, func(t *testing.T) {
			installation := map[string]string{"sjawhar/legion": "101", "cybermonklabs/legion": "202"}[tc.want]
			var requestsMu sync.Mutex
			var installationRequests []string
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
				endpoint, installationRequest := strings.CutPrefix(r.URL.Path, installationsPath)
				if !installationRequest && !strings.HasSuffix(r.URL.Path, "/access_tokens") {
					return false
				}
				app := ""
				if jwt, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && strings.Count(jwt, ".") == 2 {
					app = jwtIssuer(t, r)
				}
				requestsMu.Lock()
				installationRequests = append(installationRequests, r.Method+" "+r.URL.RequestURI()+" App "+app)
				requestsMu.Unlock()

				switch endpoint {
				case "101", "202":
					fmt.Fprintf(w, `{"id":%s,"permissions":{"actions":"write","checks":"write","contents":"write","metadata":"read","pull_requests":"write","statuses":"write","workflows":"write"}}`, endpoint)
				case "101/access_tokens", "202/access_tokens":
					if r.Method != http.MethodPost || app != "1" {
						t.Errorf("installation token exchange used %s and App %q, want POST and the implement App 1", r.Method, app)
						w.WriteHeader(http.StatusUnauthorized)
						return true
					}
					id := strings.TrimSuffix(endpoint, "/access_tokens")
					mintedToken(w, "implement-installation-"+id, exchangeBody(t, r))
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
			credential := "implement-installation-" + installation
			want := []string{"GET /repos/" + tc.want + " Bearer " + credential}
			if got := github.requests(); !slices.Equal(got, want) {
				t.Errorf("GitHub made %d repository requests, want exactly GET /repos/%s authenticated for installation %s", len(got), tc.want, installation)
			}

			wantInstallationRequests := []string{
				"GET " + installationsPath + installation + " App 1",
				"POST " + installationsPath + installation + "/access_tokens App 1",
			}
			requestsMu.Lock()
			gotInstallationRequests := slices.Clone(installationRequests)
			requestsMu.Unlock()
			if !slices.Equal(gotInstallationRequests, wantInstallationRequests) {
				t.Errorf("installation requests = %q, want one permissions read followed by one token exchange %q", gotInstallationRequests, wantInstallationRequests)
			}
		})
	}
}

package api

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var transferredLegion = ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion"))

func servesOneOf(repos ...ghrepo.Repository) func(ghrepo.Repository) bool {
	return func(repo ghrepo.Repository) bool {
		return slices.ContainsFunc(repos, func(served ghrepo.Repository) bool { return strings.EqualFold(served.String(), repo.String()) })
	}
}

var transferStates = []struct {
	name    string
	renames ghrepo.Renames
	served  []string
	serving string
}{
	{name: "state A: the pair configured", renames: transferredLegion,
		served: []string{"cybermonklabs/legion"}, serving: "cybermonklabs/legion"},
	{name: "state B: the pair configured and the old owner's other repository served", renames: transferredLegion,
		served: []string{"cybermonklabs/legion", "sjawhar/oh-my-pi"}, serving: "cybermonklabs/legion"},
	{name: "no pair configured", served: []string{"sjawhar/legion"}, serving: "sjawhar/legion"},
}

func newTransferHandoffHarness(t *testing.T, api string, renames ghrepo.Renames, served []string) (*harness, *factRecorder, ReportCompleter) {
	t.Helper()
	h := newHarness(t)
	facts := &factRecorder{}
	h.handoffs = &statusRecorder{}
	repositories := make([]ghrepo.Repository, 0, len(served))
	for _, repo := range served {
		repositories = append(repositories, ghrepo.MustParse(repo))
	}
	serves := servesOneOf(repositories...)
	serving := func(recorded ghrepo.Repository) ghrepo.Repository {
		return renames.Serving(recorded, serves)
	}
	opts := Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(),
		Handlers: []intake.Handler{facts}, Dispatch: h.handoffs, PluginRelaunchable: true,
		Tokens: handoffTokens{}, GitHubAPI: api,
		Served: serves, RepositoryRenames: renames,
		Serving: serving,
	}
	h.handler = NewServer("127.0.0.1", 8437, opts).Handler
	return h, facts, NewReportCompleter(opts)
}

type transferGitHub struct {
	url     string
	serving string
	mu      sync.Mutex
	made    []string
}

func newTransferGitHub(t *testing.T, serving string) *transferGitHub {
	t.Helper()
	g := &transferGitHub{serving: serving}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		head := r.URL.Query().Get("head")
		g.mu.Lock()
		g.made = append(g.made, r.Method+" "+r.URL.Path+" head="+head+" "+r.Header.Get("Authorization"))
		g.mu.Unlock()
		if head != g.serving+":legion/LEGION-208" {
			_, _ = io.WriteString(w, "[]")
			return
		}
		_, _ = fmt.Fprintf(w, `[{"number":42,"state":"open","html_url":"https://github.com/%s/legion/pull/42","body":"Dispatch: LEGION-208",`+
			`"head":{"ref":"legion/LEGION-208","sha":%q,"repo":{"full_name":"%s/legion"}},"base":{"ref":"main","repo":{"full_name":"%s/legion"}}}]`, g.serving, headSHA, g.serving, g.serving)
	}})
	return g
}

func (g *transferGitHub) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.made)
}

func TestHandoffCompleteOfAnImplementerOnATransferredRepositoryListsTheHeadOfTheOwnerGitHubServes(t *testing.T) {
	t.Parallel()
	for _, tc := range transferStates {
		t.Run(tc.name, func(t *testing.T) {
			owner := ghrepo.MustParse(tc.serving).Owner()
			github := newTransferGitHub(t, owner)
			h, facts, consume := newTransferHandoffHarness(t, github.url, tc.renames, tc.served)
			seedIssueOn(t, h, "LEGION-208", phase.Implementing, "sjawhar/legion")
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			written := implementer.report("implement", 2)
			launch := portALaunch(t, h, implementer)

			status, reason, err := consume(t.Context(), launch, portAReceipt(launch, "8f1b3d5e-6a7c-4e9d-b2f4-5a7c9e1b3d0b",
				HandoffCompleteRequest{Summary: "implemented", Commit: headSHA, Report: written}))

			if status != report.Applied || reason != "" || err != nil {
				t.Fatalf("the implementer's report of a tree recorded as sjawhar/legion = %q, %q, %v; want applied off %s",
					status, reason, err, tc.serving)
			}
			want := []string{"GET /repos/" + tc.serving + "/pulls head=" + owner + ":legion/LEGION-208 Bearer implement-token-for-" + owner}
			if got := github.requests(); !slices.Equal(got, want) {
				t.Fatalf("GitHub calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			opened := 0
			for _, fact := range facts.recorded() {
				read, ok := fact.(intake.PullRequestOpened)
				if !ok {
					continue
				}
				opened++
				if read.Repo != "sjawhar/legion" || read.Number != 42 {
					t.Errorf("the pull request read was recorded on %s#%d, want sjawhar/legion#42: a record keeps the name it was written under", read.Repo, read.Number)
				}
			}
			if opened != 1 {
				t.Fatalf("the completion recorded %d pull requests read from GitHub, want the one open on the branch", opened)
			}
			t.Logf("a record naming sjawhar/legion: the request addressed /repos/%s/pulls, it carried head=%s:legion/LEGION-208, its token was minted for %s, and the consumer answered %s",
				tc.serving, owner, owner, status)
		})
	}
}

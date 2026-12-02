package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// transferredLegion is the pair a deployment configures over sjawhar/legion's transfer to
// cybermonklabs: the records of a tree opened before it keep sjawhar/legion, while GitHub holds
// the repository under cybermonklabs/legion, on cybermonklabs' installation.
var transferredLegion = ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion"))

// servesOneOf is the `served` predicate of a daemon serving repos (Options.Served, internal/daemon's
// servesRepository): whether GitHub answered both role Apps installed on a repository, which here
// is whether it is one of repos, compared as GitHub compares names, regardless of case.
func servesOneOf(repos ...ghrepo.Repository) func(ghrepo.Repository) bool {
	return func(repo ghrepo.Repository) bool {
		return slices.ContainsFunc(repos, func(served ghrepo.Repository) bool { return strings.EqualFold(served.String(), repo.String()) })
	}
}

// transferStates are the states a tree recorded before its repository's transfer is driven in:
// the configured pair with the project serving the repository GitHub holds it under, that same
// pair with one more repository of the owner the transfer moved it away from served beside it,
// and no pair at all. The second is the state of the production failure of 2026-11-06, where
// serving sjawhar/oh-my-pi as well made sjawhar an owner of the project and the
// owner rule this replaced switched the live pair off; it must read exactly what the first does.
// The third is the control: with no pair configured the record's own repository is read.
var transferStates = []struct {
	name    string
	renames ghrepo.Renames
	served  []string
	// serving is the repository GitHub holds the record's under, which every call addresses and
	// whose owner every token is minted for.
	serving string
}{
	{name: "state A: the pair configured", renames: transferredLegion,
		served: []string{"cybermonklabs/legion"}, serving: "cybermonklabs/legion"},
	{name: "state B: the pair configured and the old owner's other repository served", renames: transferredLegion,
		served: []string{"cybermonklabs/legion", "sjawhar/oh-my-pi"}, serving: "cybermonklabs/legion"},
	{name: "no pair configured", served: []string{"sjawhar/legion"}, serving: "sjawhar/legion"},
}

// newTransferHandoffHarness is newHandoffHarness for a deployment that configures renames and
// serves repositories: the serving rule the daemon hands the server (Options.Serving), built
// here from what the daemon's own is built from — the repositories it serves and the configured
// pairs, read one repository at a time (servesOneOf, which stands for the answer internal/daemon's
// repositories.serving reads) — where the harnesses above hand none and a recorded repository
// is served under its own name. GitHub is read at api, and the harness's Dispatch holds the
// handoff records a completion names (writeHandoff).
func newTransferHandoffHarness(t *testing.T, api string, renames ghrepo.Renames, served []string) (*harness, *factRecorder) {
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
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(),
		Handlers: []intake.Handler{facts}, Dispatch: h.handoffs, PluginRelaunchable: true,
		Tokens: handoffTokens{}, GitHubAPI: api,
		Served: serves, RepositoryRenames: renames,
		Serving: serving,
	}).Handler
	return h, facts
}

// transferGitHub answers a branch query against the repository GitHub serves. It records the
// repository and branch the query names and the bearer the request carries.
type transferGitHub struct {
	url string
	// serving is the full name GitHub holds the repository under now.
	serving string
	mu      sync.Mutex
	made    []string
}

func newTransferGitHub(t *testing.T, serving string) *transferGitHub {
	t.Helper()
	g := &transferGitHub{serving: serving}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		query, ok := githubtest.ReadOpenPullRequests(r)
		if !ok {
			githubtest.Unexpected(t, w, r)
			return
		}
		g.mu.Lock()
		g.made = append(g.made, r.Method+" "+r.URL.Path+" "+query.Repository+" headRefName="+query.Head+" "+r.Header.Get("Authorization"))
		g.mu.Unlock()
		if query.Repository != g.serving || query.Head != "legion/LEGION-208" {
			githubtest.WriteOpenPullRequests(t, w)
			return
		}
		githubtest.WriteOpenPullRequests(t, w, fmt.Sprintf(`{"number":42,"state":"open","html_url":"https://github.com/%s/pull/42","body":"Dispatch: LEGION-208",`+
			`"head":{"ref":"legion/LEGION-208","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}`, g.serving, headSHA, g.serving, g.serving))
	}})
	return g
}

// requests is every call GitHub received so far.
func (g *transferGitHub) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.made)
}

// A tree recorded before a transfer keeps its stored name. Its handoff queries the repository
// GitHub serves and mints the implement App token on that repository's owner, even if the project
// also serves another repository of the former owner. The opened fact still uses the stored name.
func TestHandoffCompleteOfAnImplementerOnATransferredRepositoryQueriesTheRepositoryGitHubServes(t *testing.T) {
	for _, tc := range transferStates {
		t.Run(tc.name, func(t *testing.T) {
			owner := ghrepo.MustParse(tc.serving).Owner()
			github := newTransferGitHub(t, tc.serving)
			h, facts := newTransferHandoffHarness(t, github.url, tc.renames, tc.served)
			seedIssueOn(t, h, "LEGION-208", phase.Implementing, "sjawhar/legion")
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			written := implementer.writeHandoff("implement", 2)

			recorder := h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented",
				Commit: headSHA, HandoffID: written, HandoffVersion: 2})

			if recorder.Code != http.StatusOK {
				t.Fatalf("the implementer's completion of a tree recorded as sjawhar/legion = %d %s; want 200 off %s",
					recorder.Code, recorder.Body, tc.serving)
			}
			want := []string{"POST /graphql " + tc.serving + " headRefName=legion/LEGION-208 Bearer implement-token-for-" + owner}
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
		})
	}
}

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
// is served under its own name. GitHub is read at api, and the harness's Dispatch keeps the
// handoff records the daemon writes for a completion's report.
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

// transferGitHub serves #42 under the name GitHub now uses. Each request records the path,
// query and bearer, so the test also checks which installation the route used.
type transferGitHub struct {
	url  string
	mu   sync.Mutex
	made []string
}

func newTransferGitHub(t *testing.T, serving string) *transferGitHub {
	t.Helper()
	g := &transferGitHub{}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.made = append(g.made, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		g.mu.Unlock()
		if r.URL.Path != "/repos/"+serving+"/pulls/42" {
			githubtest.Unexpected(t, w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `{"number":42,"state":"open","head":{"sha":%q,"repo":{"full_name":%q}},`+
			`"base":{"ref":"main","repo":{"full_name":%q}}}`, headSHA, serving, serving)
	}})
	return g
}

// requests is every call GitHub received so far.
func (g *transferGitHub) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.made)
}

// The numbered read uses the installation that serves the repository now. The synchronize is
// applied under the identity the run recorded, including its original repository spelling.
func TestHandoffCompleteReadsTheNumberOnTheRepositoryGitHubServes(t *testing.T) {
	for _, tc := range transferStates {
		t.Run(tc.name, func(t *testing.T) {
			owner := ghrepo.MustParse(tc.serving).Owner()
			github := newTransferGitHub(t, tc.serving)
			h, facts := newTransferHandoffHarness(t, github.url, tc.renames, tc.served)
			seedIssueOn(t, h, "LEGION-208", phase.Implementing, "sjawhar/legion")
			seedNumberedHandoffPull(t, h, record.PullRequest{
				State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", HeadSHA: pushedSHA,
			})
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			written := implementer.report("implement", 2)

			recorder := h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented",
				Commit: headSHA, Report: written})

			if recorder.Code != http.StatusOK {
				t.Fatalf("the implementer's completion of a tree recorded as sjawhar/legion = %d %s; want 200 off %s",
					recorder.Code, recorder.Body, tc.serving)
			}
			want := []string{"GET /repos/" + tc.serving + "/pulls/42 Bearer implement-token-for-" + owner}
			if got := github.requests(); !slices.Equal(got, want) {
				t.Fatalf("GitHub calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			applied := facts.recorded()
			if len(applied) != 2 {
				t.Fatalf("the completion applied %+v, want a synchronize and the completion", applied)
			}
			read, ok := applied[0].(intake.PullRequestSynchronized)
			if !ok || read.Repo != "sjawhar/legion" || read.Number != 42 || read.HeadSHA != headSHA || read.ReadHeadSHA != pushedSHA {
				t.Errorf("the first fact is %#v, want a synchronize of sjawhar/legion#42 from %s to %s", applied[0], pushedSHA, headSHA)
			}
		})
	}
}

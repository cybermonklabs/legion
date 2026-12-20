package api

import (
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// heldRootGitHub is GitHub's REST API for acme/widgets as the close of a held root reads it: the
// compare of main with legion/LEGION-208, answered compare or, where compareStatus is set, that
// status; the branch's own ref, at headSHA or, where refStatus is set, answered that status; and
// the list of the open pull requests on that branch, which holds open, or, where listStatus is
// set, answers that status. Every path it is asked for is kept (served).
type heldRootGitHub struct {
	url                                  string
	mu                                   sync.Mutex
	compare                              string
	compareStatus, refStatus, listStatus int
	open                                 []int
	served                               []string
}

func newHeldRootGitHub(t *testing.T) *heldRootGitHub {
	t.Helper()
	g := &heldRootGitHub{compare: `{"status":"identical","ahead_by":0}`}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		path, _ := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/")
		g.served = append(g.served, path)
		switch path {
		case "compare/main...legion/LEGION-208":
			if g.compareStatus != 0 {
				w.WriteHeader(g.compareStatus)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				return
			}
			_, _ = io.WriteString(w, g.compare)
		case "git/ref/heads/legion/LEGION-208":
			if g.refStatus != 0 {
				w.WriteHeader(g.refStatus)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/legion/LEGION-208","object":{"sha":%q}}`, headSHA)
		case "pulls":
			if g.listStatus != 0 {
				w.WriteHeader(g.listStatus)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				return
			}
			listed := make([]string, len(g.open))
			for i, number := range g.open {
				listed[i] = fmt.Sprintf(`{"number":%d,"state":"open","html_url":"https://github.com/acme/widgets/pull/%d","body":"Dispatch: LEGION-208",`+
					`"head":{"ref":"legion/LEGION-208","sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":"main","repo":{"full_name":"acme/widgets"}}}`,
					number, number, headSHA)
			}
			_, _ = fmt.Fprintf(w, "[%s]", strings.Join(listed, ","))
		default:
			http.NotFound(w, r)
		}
	}})
	return g
}

// paths is each path the stand-in was asked for so far, relative to the repository.
func (g *heldRootGitHub) paths() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.served)
}

// heldRootHarness is the architect harness of LEGION-208 held from implementing for its stopped
// task, reading GitHub at github as the close of a held root does, with the root's architect live.
func heldRootHarness(t *testing.T, github *heldRootGitHub) (*harness, *factRecorder, *statusRecorder, liveClaim) {
	t.Helper()
	h, facts, statuses := newArchitectHarnessGating(t, nil, nil, nil, func(o *Options) {
		o.Tokens, o.GitHubAPI = handoffTokens{}, github.url
	})
	recordtest.Seed(t, h.store.Pool(), record.Issue{
		Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208",
		Generation: treeGeneration, Status: "in_progress", Hold: &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped},
	}, phase.Held)
	return h, facts, statuses, newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
}

// The close of a held root carries what GitHub shows of each branch of its plan
// (intake.CloseRoot.Held), which the workflow judges: whether a branch holds a commit main lacks,
// and the open pull requests on it. GitHub answers a compare 404 when either side is missing, so
// the branch's own ref decides: a branch GitHub does not hold holds no commit. The close of an
// admitted root reads nothing and carries no read (TestAnArchitectClosesItsAdmittedRoot, whose
// server holds no token source at all).
func TestTheCloseOfAHeldRootCarriesWhatGitHubShowsOfItsBranches(t *testing.T) {
	for _, tc := range []struct {
		name  string
		serve func(g *heldRootGitHub)
		want  intake.BranchRead
		paths []string
	}{
		{name: "a branch ahead of main with a pull request open on it", serve: func(g *heldRootGitHub) {
			g.compare, g.open = `{"status":"ahead","ahead_by":2}`, []int{7}
		}, want: intake.BranchRead{Branch: "legion/LEGION-208", Ahead: 2, OpenPullRequests: []int{7}},
			paths: []string{"compare/main...legion/LEGION-208", "pulls"}},
		{name: "a branch GitHub does not hold", serve: func(g *heldRootGitHub) {
			g.compareStatus, g.refStatus = http.StatusNotFound, http.StatusNotFound
		}, want: intake.BranchRead{Branch: "legion/LEGION-208"},
			paths: []string{"compare/main...legion/LEGION-208", "git/ref/heads/legion/LEGION-208", "pulls"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHeldRootGitHub(t)
			tc.serve(github)
			h, facts, statuses, architect := heldRootHarness(t, github)

			closed := h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
				"grantId": architect.grant(t), "issue": "LEGION-208", "reason": "The person answered: close it.",
			}, nil)
			if closed.Code != http.StatusOK {
				t.Fatalf("close = %d: %s", closed.Code, closed.Body)
			}
			want := intake.CloseRoot{Issue: "LEGION-208", Reason: "The person answered: close it.", By: architect.token, Generation: treeGeneration,
				Held: &intake.HeldRead{Branches: []intake.BranchRead{tc.want}}}
			if got := facts.recorded(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
				t.Fatalf("close facts = %#v, want %#v", got, want)
			}
			if paths := github.paths(); !slices.Equal(paths, tc.paths) {
				t.Fatalf("GitHub was asked for %q, want %q", paths, tc.paths)
			}
			if want := []string{"LEGION-208=done"}; !slices.Equal(statuses.acceptances, want) {
				t.Fatalf("acceptance writes = %q, want %q", statuses.acceptances, want)
			}
		})
	}
}

// A held root whose branches GitHub does not answer for is not closed: the close answers 502
// CLOSE_BRANCHES_UNREAD and writes and records nothing. That includes a list of open pull
// requests that answers 404, the answer of a repository the token cannot read, which also
// answers the compare and the ref 404: read alone, those two would show a clean branch. It
// includes a compare GitHub answers 404 for a branch it holds: its base is missing, a default
// branch renamed after the record took it, and the branch's commits are unread.
func TestTheCloseOfAHeldRootIsRefusedWhereGitHubDoesNotAnswer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		serve func(g *heldRootGitHub)
	}{
		{name: "the compare fails", serve: func(g *heldRootGitHub) { g.compareStatus = http.StatusInternalServerError }},
		{name: "the repository cannot be read", serve: func(g *heldRootGitHub) {
			g.compareStatus, g.refStatus, g.listStatus = http.StatusNotFound, http.StatusNotFound, http.StatusNotFound
		}},
		{name: "the branch is there and its base is not", serve: func(g *heldRootGitHub) {
			g.compareStatus = http.StatusNotFound
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHeldRootGitHub(t)
			tc.serve(github)
			h, facts, statuses, architect := heldRootHarness(t, github)

			refusal := refused(t, h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
				"grantId": architect.grant(t), "issue": "LEGION-208", "reason": "moot",
			}, nil), http.StatusBadGateway, "CLOSE_BRANCHES_UNREAD")
			if !strings.Contains(refusal, "nothing was written or recorded") {
				t.Fatalf("refusal = %q, want it saying nothing was written or recorded", refusal)
			}
			if got := facts.recorded(); len(got) != 0 || len(statuses.acceptances) != 0 {
				t.Fatalf("the refused close applied %#v and wrote %q, want nothing", got, statuses.acceptances)
			}
		})
	}
}

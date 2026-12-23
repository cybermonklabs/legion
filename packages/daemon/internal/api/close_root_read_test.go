package api

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// heldRootGitHub is GitHub's REST API for acme/widgets as the close of a held root reads it: the
// compare of main with legion/LEGION-208, answered compare or, where compareStatus is set, that
// status with the body compareRefusal (GitHub's 404 by default); the branch's own ref, at headSHA
// or, where refStatus is set, answered that status; and the list of the open pull requests on that
// branch, which holds open, or, where listStatus is set, answers that status. Every path it is
// asked for is kept (served).
type heldRootGitHub struct {
	url                                  string
	mu                                   sync.Mutex
	compare, compareRefusal              string
	compareStatus, refStatus, listStatus int
	open                                 []int
	served                               []string
}

func newHeldRootGitHub(t *testing.T) *heldRootGitHub {
	t.Helper()
	g := &heldRootGitHub{compare: `{"status":"identical","ahead_by":0}`, compareRefusal: `{"message":"Not Found"}`}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		path, _ := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/")
		g.served = append(g.served, path)
		switch path {
		case "compare/main...legion/LEGION-208":
			if g.compareStatus != 0 {
				w.WriteHeader(g.compareStatus)
				_, _ = io.WriteString(w, g.compareRefusal)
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
func heldRootHarness(t *testing.T, github *heldRootGitHub, options ...func(*Options)) (*harness, *factRecorder, *statusRecorder, liveClaim) {
	t.Helper()
	h, facts, statuses := newArchitectHarnessGating(t, nil, nil, nil, func(o *Options) {
		o.Tokens, o.GitHubAPI = handoffTokens{}, github.url
		for _, adjust := range options {
			adjust(o)
		}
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
//
//nolint:paralleltest // Replaces the process's GitHub REST transport.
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
			tokens := &kindNotingTokens{}
			h, facts, statuses, architect := heldRootHarness(t, github, func(o *Options) { o.Tokens = tokens })
			var reads []string
			counter := githubrate.NewCounter()
			counter.SetRecorder(func(call githubrate.Call) { reads = append(reads, call.Caller) })
			githubrest.SetTransport(counter.Transport("", nil))
			t.Cleanup(func() { githubrest.SetTransport(nil) })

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
			tokens.mu.Lock()
			mints := slices.Clone(tokens.kinds)
			tokens.mu.Unlock()
			if !slices.Equal(mints, []string{"close_root_read"}) {
				t.Fatalf("token mints ran under %q, want close_root_read once", mints)
			}
			if len(reads) != len(tc.paths) {
				t.Fatalf("GitHub calls recorded with kinds %q, want one per path %q", reads, tc.paths)
			}
			for _, kind := range reads {
				if kind != "close_root_read" {
					t.Fatalf("GitHub reads ran under %q, want each under close_root_read", reads)
				}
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
// answers the compare and the ref 404: read alone, those two would show a clean branch. A compare
// GitHub answers 404 for a branch it holds, which may hold work, is refused 409
// CLOSE_AFTER_PHASE_STARTED, since a retry reads the same: its base is missing (a default branch
// renamed after the record took it), or the two have no common ancestor, for which GitHub's 404
// says so. Each writes and records nothing.
func TestTheCloseOfAHeldRootIsRefusedWhereGitHubDoesNotAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		serve        func(g *heldRootGitHub)
		status       int
		code, writes string
	}{
		{name: "the compare fails", serve: func(g *heldRootGitHub) { g.compareStatus = http.StatusInternalServerError },
			status: http.StatusBadGateway, code: "CLOSE_BRANCHES_UNREAD", writes: "nothing was written or recorded"},
		{name: "the repository cannot be read", serve: func(g *heldRootGitHub) {
			g.compareStatus, g.refStatus, g.listStatus = http.StatusNotFound, http.StatusNotFound, http.StatusNotFound
		}, status: http.StatusBadGateway, code: "CLOSE_BRANCHES_UNREAD", writes: "nothing was written or recorded"},
		{name: "the branch is there and its base is not", serve: func(g *heldRootGitHub) {
			g.compareStatus = http.StatusNotFound
		}, status: http.StatusConflict, code: "CLOSE_AFTER_PHASE_STARTED", writes: "Nothing was written or recorded"},
		{name: "the branch is there with no common ancestor", serve: func(g *heldRootGitHub) {
			g.compareStatus, g.compareRefusal = http.StatusNotFound, `{"message":"No common ancestor between main and legion/LEGION-208."}`
		}, status: http.StatusConflict, code: "CLOSE_AFTER_PHASE_STARTED", writes: "Nothing was written or recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHeldRootGitHub(t)
			tc.serve(github)
			h, facts, statuses, architect := heldRootHarness(t, github)

			refusal := refused(t, h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
				"grantId": architect.grant(t), "issue": "LEGION-208", "reason": "moot",
			}, nil), tc.status, tc.code)
			if !strings.Contains(refusal, tc.writes) {
				t.Fatalf("refusal = %q, want it saying %q", refusal, tc.writes)
			}
			if got := facts.recorded(); len(got) != 0 || len(statuses.acceptances) != 0 {
				t.Fatalf("the refused close applied %#v and wrote %q, want nothing", got, statuses.acceptances)
			}
		})
	}
}

// heldRootWorkflowHarness is heldRootHarness with the workflow as the judgement of the close and
// the handler of each fact, as the daemon serves the route: LEGION-208 held from implementing for
// its stopped task, whose in_progress at sequence 7 the record has taken, reading GitHub at github.
func heldRootWorkflowHarness(t *testing.T, github *heldRootGitHub) (*harness, *statusRecorder, liveClaim) {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	statuses := &statusRecorder{issues: map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", Status: "in_progress", LastSeq: 7}}}
	recordtest.Seed(t, h.store.Pool(), record.Issue{
		Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208",
		Generation: treeGeneration, Status: "in_progress", Hold: &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped},
	}, phase.Held)
	recordSaw(t, h, "LEGION-208", "in_progress", "in_progress", 7)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Grants: credential.New(nil), Pool: h.store.Pool(), Record: records, Handlers: []intake.Handler{engine}, Dispatch: statuses,
		Acceptance: engine, AcceptanceRetryWait: time.Millisecond, Tokens: handoffTokens{}, GitHubAPI: github.url,
	}).Handler
	return h, statuses, newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
}

// The route answers what the record alone refuses before it reads GitHub (refusedBeforeRead): a
// held root whose implementer took a turn is refused 409 CLOSE_AFTER_PHASE_STARTED, naming that
// turn, while GitHub answers every compare 500, and GitHub is asked nothing. The control, the same
// root whose implementer took no turn, passes the record's judgement, reads GitHub, and is answered
// 502 CLOSE_BRANCHES_UNREAD. Neither writes anything in Dispatch.
func TestTheRecordsRefusalOfAHeldRootComesBeforeTheReadOfItsBranches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		turned bool
		status int
		code   string
	}{
		{name: "its implementer took a turn", turned: true, status: http.StatusConflict, code: "CLOSE_AFTER_PHASE_STARTED"},
		{name: "control: no worker of it took a turn", status: http.StatusBadGateway, code: intake.CloseBranchesUnread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHeldRootGitHub(t)
			github.compareStatus = http.StatusInternalServerError
			h, statuses, architect := heldRootWorkflowHarness(t, github)
			if tc.turned {
				// newLiveClaim starts the claim's turn (working), which the supervisor stamps.
				newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			}

			refusal := refused(t, h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
				"grantId": architect.grant(t), "issue": "LEGION-208", "reason": "moot",
			}, nil), tc.status, tc.code)
			if tc.turned && !strings.Contains(refusal, "implementer began a turn") {
				t.Fatalf("refusal = %q, want it naming the implementer's turn", refusal)
			}
			if asked := len(github.paths()) > 0; asked == tc.turned {
				t.Fatalf("GitHub was asked for %q, want it asked %t", github.paths(), !tc.turned)
			}
			if len(statuses.acceptances) != 0 {
				t.Fatalf("acceptance writes = %q, want none", statuses.acceptances)
			}
		})
	}
}

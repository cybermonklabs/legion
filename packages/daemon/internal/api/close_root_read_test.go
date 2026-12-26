package api

import (
	"context"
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

	"github.com/jackc/pgx/v5"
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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type heldRootGitHub struct {
	url                                  string
	mu                                   sync.Mutex
	compare, compareBack, compareRefusal string
	compareStatus, refStatus, listStatus int
	open                                 []int
	more                                 map[string]string
	served                               []string
}

func newHeldRootGitHub(t *testing.T) *heldRootGitHub {
	t.Helper()
	g := &heldRootGitHub{compare: `{"status":"identical","ahead_by":0}`, compareBack: `{"status":"identical","ahead_by":0}`, compareRefusal: `{"message":"Not Found"}`}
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
		case "compare/legion/LEGION-208...main":
			_, _ = io.WriteString(w, g.compareBack)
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
			if body, ok := g.more[path]; ok {
				_, _ = io.WriteString(w, body)
				return
			}
			http.NotFound(w, r)
		}
	}})
	return g
}

func (g *heldRootGitHub) paths() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.served)
}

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

//nolint:paralleltest // Replaces the process's GitHub REST transport.
func TestTheCloseOfAHeldRootCarriesWhatGitHubShowsOfItsBranches(t *testing.T) {
	for _, tc := range []struct {
		name  string
		serve func(g *heldRootGitHub)
		want  intake.BranchRead
		paths []string
	}{
		{name: "a branch ahead of main whose changes main holds, with a pull request open on it", serve: func(g *heldRootGitHub) {
			g.compare = `{"status":"ahead","ahead_by":2,"files":[{"filename":"Proof.lean","status":"modified","sha":"b1"}]}`
			g.compareBack, g.open = `{"status":"ahead","ahead_by":1,"files":[{"filename":"Proof.lean","status":"modified","sha":"b1"}]}`, []int{7}
		}, want: intake.BranchRead{Branch: "legion/LEGION-208", Ahead: 2, InBase: true, OpenPullRequests: []int{7}},
			paths: []string{"compare/main...legion/LEGION-208", "compare/legion/LEGION-208...main", "pulls"}},
		{name: "a branch ahead of main with a change main lacks", serve: func(g *heldRootGitHub) {
			g.compare = `{"status":"ahead","ahead_by":2,"files":[{"filename":"Proof.lean","status":"modified","sha":"b1"}]}`
			g.compareBack = `{"status":"ahead","ahead_by":1,"files":[{"filename":"Proof.lean","status":"modified","sha":"b0"}]}`
		}, want: intake.BranchRead{Branch: "legion/LEGION-208", Ahead: 2, Head: headSHA},
			paths: []string{"compare/main...legion/LEGION-208", "compare/legion/LEGION-208...main", "git/ref/heads/legion/LEGION-208", "pulls"}},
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
				Branches: &intake.BranchesRead{Branches: []intake.BranchRead{tc.want}}}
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

func heldRootWorkflowHarness(t *testing.T, github *heldRootGitHub) (*harness, *statusRecorder, liveClaim) {
	t.Helper()
	return rootWorkflowHarness(t, github, record.Issue{
		Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208",
		Generation: treeGeneration, Status: "in_progress", Hold: &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped},
	}, phase.Held)
}

func rootWorkflowHarness(t *testing.T, github *heldRootGitHub, root record.Issue, at phase.Phase) (*harness, *statusRecorder, liveClaim) {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	statuses := &statusRecorder{issues: map[string]dispatch.Issue{root.Key: {Key: root.Key, Status: root.Status, LastSeq: 7}}}
	recordtest.Seed(t, h.store.Pool(), root, at)
	recordSaw(t, h, root.Key, root.Status, root.Status, 7)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Grants: credential.New(nil), Pool: h.store.Pool(), Record: records, Handlers: []intake.Handler{engine}, Dispatch: statuses,
		Acceptance: engine, AcceptanceRetryWait: time.Millisecond, Tokens: handoffTokens{}, GitHubAPI: github.url,
	}).Handler
	return h, statuses, newLiveClaim(t, h, root.Key, claim.RoleArchitect)
}

func TestTheCloseOfAMergedRootTakesItsSquashMergedBranchByItsHead(t *testing.T) {
	t.Parallel()
	const needBranch, needHead = "legion/LEGION-208.need", "ad0e0000000000000000000000000000000000aa"
	github := newHeldRootGitHub(t)
	github.compare = `{"status":"ahead","ahead_by":2,"files":[{"filename":"Proof.lean","status":"modified","sha":"b1"}]}`
	github.compareBack = `{"status":"ahead","ahead_by":3,"files":[{"filename":"Proof.lean","status":"modified","sha":"b2"}]}`
	github.more = map[string]string{
		"compare/main..." + needBranch:          `{"status":"ahead","ahead_by":1,"files":[{"filename":"Proof.lean","status":"modified","sha":"b0"}]}`,
		"git/ref/heads/" + needBranch:           fmt.Sprintf(`{"ref":"refs/heads/%s","object":{"sha":%q}}`, needBranch, needHead),
		"compare/" + needHead + "..." + headSHA: `{"status":"ahead","ahead_by":1}`,
	}
	h, statuses, architect := rootWorkflowHarness(t, github, record.Issue{
		Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208",
		Generation: treeGeneration, Status: "testing",
	}, phase.Verifying)
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := records.PutMergeSnapshot(ctx, tx, "LEGION-208", record.Merge{Repo: "acme/widgets", Number: 7,
			SHA: "5afe000000000000000000000000000000000007", Head: headSHA, Base: "main", MergedAt: time.Date(2026, 9, 22, 10, 0, 0, 0, time.UTC)}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks t set branch = $2 from issues i
			where i.key = t.issue and t.generation = i.generation and t.issue = $1`, "LEGION-208", needBranch); err != nil {
			return err
		}
		return records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: "LEGION-208", Project: testDispatchProject, Seq: 7,
			Status: record.Carry("testing"), Labels: record.Carry([]string{"legion"})})
	}); err != nil {
		t.Fatalf("record the squash merge of LEGION-208, its task's branch and its Dispatch copy: %v", err)
	}

	closed := h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
		"grantId": architect.grant(t), "issue": "LEGION-208", "reason": "its proof is on main",
	}, nil)
	if closed.Code != http.StatusOK {
		t.Fatalf("the close of a root whose squash-merged branches main later changed = %d: %s", closed.Code, closed.Body)
	}
	want := []string{"compare/main...legion/LEGION-208", "git/ref/heads/legion/LEGION-208", "pulls",
		"compare/main..." + needBranch, "git/ref/heads/" + needBranch, "compare/" + needHead + "..." + headSHA, "pulls"}
	if paths := github.paths(); !slices.Equal(paths, want) {
		t.Fatalf("GitHub was asked for %q, want %q: the merged head settles each branch whose head it holds before any compare of its files", paths, want)
	}
	if want := []string{"LEGION-208=done"}; !slices.Equal(statuses.acceptances, want) {
		t.Fatalf("acceptance writes = %q, want %q", statuses.acceptances, want)
	}
}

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

func TestTheCloseOfAStartedRootIsRefusedForItsCarrierBeforeTheReadOfItsBranches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		carrier, dependent string
		status             int
		code, says         string
		readsGitHub        bool
	}{
		{name: "an open issue is blocked by the root", carrier: "in_progress", dependent: "todo", status: http.StatusConflict, code: "CLOSE_DEPENDENTS_OPEN",
			says: "LEGION-400 is blocked_by LEGION-208, and the done of LEGION-208 would start them before LEGION-300, the issue it folds into, is done"},
		{name: "the carrier is in icebox", carrier: "icebox", status: http.StatusConflict, code: "CLOSE_CARRIER_INVALID",
			says: "the carrier LEGION-300 is icebox in Dispatch, so it is not open"},
		{name: "control: the issue blocked by the root is done", carrier: "in_progress", dependent: "done", status: http.StatusBadGateway, code: intake.CloseBranchesUnread,
			says: "nothing was written or recorded", readsGitHub: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHeldRootGitHub(t)
			github.compareStatus = http.StatusInternalServerError
			h, statuses, architect := rootWorkflowHarness(t, github, record.Issue{
				Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testDispatchProject, Title: "LEGION-208",
				Generation: treeGeneration, Status: "in_progress",
			}, phase.Implementing)
			readings := []record.DispatchReading{
				{Key: "LEGION-208", Project: testDispatchProject, Seq: 7, Status: record.Carry("in_progress"), Labels: record.Carry([]string{"legion"})},
				{Key: "LEGION-300", Project: testDispatchProject, Seq: 1, Status: record.Carry(tc.carrier)},
			}
			if tc.dependent != "" {
				readings = append(readings, record.DispatchReading{Key: "LEGION-400", Project: testDispatchProject, Seq: 1,
					Status: record.Carry(tc.dependent), Blockers: record.Carry([]string{"LEGION-208"})})
			}
			if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				for _, reading := range readings {
					if err := record.NewStore().PutDispatchIssue(ctx, tx, reading); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("record the Dispatch copies of LEGION-208, its carrier and the issue blocked by it: %v", err)
			}

			refusal := refused(t, h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
				"grantId": architect.grant(t), "issue": "LEGION-208", "reason": "LEGION-300 carries it", "carrier": "LEGION-300",
			}, nil), tc.status, tc.code)
			if !strings.Contains(refusal, tc.says) {
				t.Fatalf("refusal = %q, want it saying %q", refusal, tc.says)
			}
			if asked := len(github.paths()) > 0; asked != tc.readsGitHub {
				t.Fatalf("GitHub was asked for %q, want it asked %t", github.paths(), tc.readsGitHub)
			}
			if len(statuses.acceptances) != 0 {
				t.Fatalf("acceptance writes = %q, want none", statuses.acceptances)
			}
		})
	}
}

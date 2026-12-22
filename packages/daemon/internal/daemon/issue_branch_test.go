package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const branchBaseCommit = "c0ffee0123456789abcdef0123456789abcdef01"

// branchCreated and branchExists are the stand-in's responses to a reference creation.
var (
	branchCreated = func() (int, string) {
		return http.StatusCreated, `{"ref":"refs/heads/legion/LEGION-208","object":{"sha":"` + branchBaseCommit + `"}}`
	}
	branchExists = func() (int, string) {
		return http.StatusUnprocessableEntity, `{"message":"Reference already exists","status":"422"}`
	}
)

// branchGitHub records reference creation separately from reads so tests can tell
// whether a daemon touched the remote branch.
type branchGitHub struct {
	url           string
	mu            sync.Mutex
	defaultBranch string
	answer        func() (int, string)
	refReads      int
	creates       []branchCreate
}

type branchCreate struct {
	ref, sha, authorization string
}

func newBranchGitHub(t *testing.T, rt *fake.Runtime, answer func() (int, string)) *branchGitHub {
	t.Helper()
	g := &branchGitHub{answer: answer, defaultBranch: "main"}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.handle(t, rt)})
	return g
}

func (g *branchGitHub) handle(t *testing.T, _ *fake.Runtime) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls" {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		g.mu.Lock()
		base := g.defaultBranch
		g.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets":
			_, _ = io.WriteString(w, `{"full_name":"acme/widgets","default_branch":"`+base+`"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/git/ref/heads/"+base:
			g.mu.Lock()
			g.refReads++
			g.mu.Unlock()
			_, _ = io.WriteString(w, `{"ref":"refs/heads/`+base+`","object":{"sha":"`+branchBaseCommit+`","type":"commit"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/git/refs":
			var body struct{ Ref, SHA string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode the create: %v", err)
			}
			g.mu.Lock()
			g.creates = append(g.creates, branchCreate{ref: body.Ref, sha: body.SHA, authorization: r.Header.Get("Authorization")})
			status, answer := g.answer()
			g.mu.Unlock()
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}
}

func (g *branchGitHub) created() []branchCreate {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]branchCreate(nil), g.creates...)
}

// roleTokens mints a token named for the App it is minted as, so a request shows which App made it.
type roleTokens struct{}

func (roleTokens) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return appauth.Lease{Token: string(role) + "-app-token-for-" + owner, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (t roleTokens) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return appauth.Lease{Token: string(role) + "-app-token-for-" + owner + "-read", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

// branchAdmission records release/v7.1 as the root's base so the test can detect
// provisioning that falls back to main.
type branchAdmission struct {
	runner *outbox
	rt     *fake.Runtime
	clock  *time.Time
}

func newBranchAdmission(t *testing.T) (*branchAdmission, *branchGitHub) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	github := newBranchGitHub(t, rt, branchExists)
	github.defaultBranch = "release/v7.1"
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: servedRepositories{"acme/widgets": "release/v7.1"}, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", quietLogger())
	clock := time.Now()
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, tokens: roleTokens{}, project: "legion", stateDir: t.TempDir(),
		githubAPI: github.url,
		dispatch:  &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "todo"}}, notices: &outboxPublisher{}, handlers: []intake.Handler{engine, admission},
		now: func() time.Time { return clock }, log: quietLogger(),
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			if request.DefaultBranch != "release/v7.1" {
				t.Errorf("the workspace of %s was provisioned at %q, want the recorded default branch release/v7.1", request.Issue, request.DefaultBranch)
			}
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	applyFact(t, pool, "dispatch", "todo", intake.DispatchIssue{
		Key: "LEGION-208", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created", Status: "todo", Title: "Workflow", Rank: "U", HandedOver: true,
	}, engine, admission)
	clock = time.Now().Add(time.Minute)
	return &branchAdmission{runner: runner, rt: rt, clock: &clock}, github
}

// run runs the outbox's due rows once, a minute of the runner's clock after its previous run.
func (b *branchAdmission) run(t *testing.T) {
	t.Helper()
	*b.clock = b.clock.Add(time.Minute)
	if err := b.runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
}

func (b *branchAdmission) launches() int {
	return len(b.rt.CallsOf("Spawn")) + len(b.rt.CallsOf("Resume"))
}

func TestAdmissionStartsTheRootArchitectWithoutCreatingItsBranch(t *testing.T) {
	t.Parallel()
	admitted, github := newBranchAdmission(t)
	admitted.run(t)
	admitted.run(t)

	if got := admitted.launches(); got != 1 {
		t.Fatalf("the runtime saw %d launches, want the architect's one", got)
	}
	if got := github.created(); len(got) != 0 {
		t.Fatalf("GitHub saw %+v, want no branch creation at admission", got)
	}
	github.mu.Lock()
	defer github.mu.Unlock()
	if github.refReads != 0 {
		t.Fatalf("GitHub saw %d reference reads, want none at admission", github.refReads)
	}
}

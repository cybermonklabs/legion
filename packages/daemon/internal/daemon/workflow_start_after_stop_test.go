package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const startedAgainRepo = "acme/widgets"

const startedAgainSeq = 5

const productionLookWait = 30 * time.Second

func startedAgainDispatch(t *testing.T, project string, events *liveDispatch) string {
	t.Helper()
	return startedAgainBoard(t, project, &shownApprovals{}, events)
}

func startedAgainBoard(t *testing.T, project string, shown *shownApprovals, events *liveDispatch) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := issueOfDispatchPath(r.URL.Path)
		switch {
		case shown.serve(w, r):
		case servedBootCall(t, w, r, project):
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues":
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(dispatchtest.Page(r.URL.Query(), []any{})); err != nil {
				t.Errorf("write Dispatch issues: %v", err)
			}
		case events != nil && r.Method == http.MethodGet && key != "" && r.URL.Path == "/api/v2/issues/"+key+"/events" && r.URL.Query().Has("ids"):
			w.Header().Set("Content-Type", "application/json")
			events.readEvent(key, r, w)
		default:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func startedAgainGitHub(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		parts := strings.Split(rest, "/")
		switch {
		case !isRepository || len(parts) < 2:
		case r.Method == http.MethodGet && len(parts) == 2:
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+parts[0]+"/"+parts[1]+"/git/ref/heads/main":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+branchBaseCommit+`","type":"commit"}}`)
			return
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+parts[0]+"/"+parts[1]+"/git/refs":
			status, answer := branchExists()
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+parts[0]+"/"+parts[1]+"/pulls":
			_, _ = io.WriteString(w, `[]`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}})
}

func startedAgainDaemon(t *testing.T) (*store.Pool, config.Config, overrides, *fake.Runtime) {
	t.Helper()
	pool, cfg, o, rt, _ := startedAgainDaemonWithEvents(t)
	return pool, cfg, o, rt
}

func startedAgainDaemonWithEvents(t *testing.T) (*store.Pool, config.Config, overrides, *fake.Runtime, *liveDispatch) {
	t.Helper()
	pool, cfg, o, rt := stoppedWorkerDaemon(t)
	events := &liveDispatch{t: t}
	cfg.DispatchURL = startedAgainDispatch(t, cfg.Project, events)
	cfg.Linger = time.Hour
	cfg.ProductionCheckBound = 336 * time.Hour
	o.githubAPI = startedAgainGitHub(t)
	o.catchUpRetry = time.Millisecond
	return pool, cfg, o, rt, events
}

func startedAgainEngine(cfg config.Config) *workflow.Engine {
	engineCfg := engineConfig(cfg, "", nil)
	engineCfg.Repositories = testRepositories
	return workflow.New(record.NewStore(), engineCfg, quietLogger(), workflowtest.Core)
}

func startedAgainIssue(cfg config.Config, key, tree string, stands phase.Phase) record.Issue {
	status := workflow.PhaseStatus(stands)
	if status == "" {
		status = "in_progress"
	}
	issue := record.Issue{Key: key, Repo: startedAgainRepo, DefaultBranch: "main", GitHubRepo: startedAgainRepo,
		Project: cfg.Project, Tree: tree, Title: key, Phase: stands, Generation: 1,
		Status: status, DispatchStatus: status,
		HandedOver: true, Rank: key, LastDispatchSeq: startedAgainSeq}
	if key != tree {
		parent := tree
		issue.Parent = &parent
	}
	return issue
}

func stoppableWorker(cfg config.Config, project string, token claim.Token, tree, issue string, role claim.Role, stands phase.Phase) supervise.Claim {
	now := time.Now().UTC()
	return supervise.Claim{Token: token, Project: project, Tree: tree, Issue: issue, Role: role, Generation: 1,
		State: supervise.StateWorking, Session: "ses_" + string(role), SessionFile: filepath.Join(cfg.StateDir, string(role)+".jsonl"),
		PluginContract: api.DaemonAPIVersion(), Locator: workingPane(token),
		Budgets: supervise.Budgets{LaunchFailures: 2, Deaths: 1, PromptFailures: 2, PromptRetires: 1},
		Pending: &supervise.Delivery{ID: "outbox:11", Task: "Carry on.", Generation: 1, Phase: stands,
			QueuedAt: now, DeliveredAt: now, ConfirmedAt: now}}
}

func seedSlottedMember(t *testing.T, dsn string, member record.Issue, worker supervise.Claim) {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	records := record.NewStore()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, member, member.Phase); err != nil {
			return err
		}
		taken, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		index := 0
		for _, slot := range taken {
			if slot.Index >= index {
				index = slot.Index + 1
			}
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: member.Key, Index: index, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("record %s and its slot: %v", member.Key, err)
	}
	if _, err := st.AdmitClaim(ctx, worker); err != nil {
		t.Fatalf("put %s: %v", worker.Token, err)
	}
	if worker.Pending != nil {
		if err := st.PutDelivery(ctx, worker.Token, *worker.Pending); err != nil {
			t.Fatalf("put the pending delivery of %s: %v", worker.Token, err)
		}
	}
}

func lingerTree(t *testing.T, pool *store.Pool, records record.Store, key string) {
	t.Helper()
	ctx := context.Background()
	until := time.Now().Add(time.Hour)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		issue.Status, issue.DispatchStatus, issue.LingerUntil = "done", "done", &until
		_, err = seedIssueAt(ctx, tx, records, *issue, phase.Done)
		return err
	}); err != nil {
		t.Fatalf("linger the tree of %s: %v", key, err)
	}
}

func startedAgain(t *testing.T, cfg config.Config, rt *fake.Runtime, kept supervise.Claim, before int, start string) {
	t.Helper()
	token := kept.Token
	testwait.Eventually(t, start+" to start "+string(token)+" again", func() bool {
		return len(launchesOf(rt, token)) > before
	})
	if launches := launchesOf(rt, token); len(launches) != before+1 {
		t.Fatalf("after %s the runtime was asked for %d launches of %s, want the %d before it and one more: a start brings the stopped worker back once",
			start, len(launches), token, before)
	}
	resumes := resumesOf(rt, token)
	if len(resumes) != before+1 {
		t.Fatalf("after %s %s was launched %d times of which %d were resumes, want its launch a resume: a stopped claim is relaunched on the session it kept",
			start, token, before+1, len(resumes))
	}
	resume := resumes[before]
	if resume.Spec.ResumeSessionFile != kept.SessionFile {
		t.Fatalf("after %s %s resumed %q, want the session file the claim recorded, %q", start, token, resume.Spec.ResumeSessionFile, kept.SessionFile)
	}
	if got := resume.Spec.Repository.String(); got != startedAgainRepo || resume.Spec.DefaultBranch != "main" {
		t.Fatalf("after %s %s was launched on %s at %q, want %s at main: the launch carries the repository its pod provisions the workspace from",
			start, token, got, resume.Spec.DefaultBranch, startedAgainRepo)
	}
	stored := storedClaim(t, cfg, token)
	if stored.Session != kept.Session || stored.SessionFile != kept.SessionFile {
		t.Fatalf("after %s %s holds session %q in %q, want the session it kept, %q in %q: the start relaunches that session rather than opening another",
			start, token, stored.Session, stored.SessionFile, kept.Session, kept.SessionFile)
	}
	if stored.Budgets != (supervise.Budgets{}) {
		t.Fatalf("after %s %s holds the budgets %+v, want them all back at zero: the retry gives the role a fresh run, and the budgets it had spent were %+v",
			start, token, stored.Budgets, kept.Budgets)
	}
}

func seedMergeablePullRequest(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue,
			Repo: startedAgainRepo, Number: 42, Branch: "legion/" + issue, HeadSHA: "head", Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the pull request of %s: %v", issue, err)
	}
}

func mergingPhase(t *testing.T, pool *store.Pool, key string) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		issue.Status, issue.DispatchStatus = "retro", "retro"
		_, err = seedIssueAt(ctx, tx, records, *issue, phase.Merging)
		return err
	}); err != nil {
		t.Fatalf("put %s in merging: %v", key, err)
	}
}

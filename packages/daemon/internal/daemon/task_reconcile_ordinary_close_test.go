package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	ordinaryReviewProject = "LEGION"
	ordinaryReviewTask    = "review"
	ordinaryReviewAgent   = "review-seat"
	ordinaryBefore        = 6
	ordinaryCloseSeq      = 7
	ordinaryReadinessSeq  = 8
	ordinaryCloseEvent    = 71
	ordinaryReadyEvent    = 81
)

const (
	ordinaryReviewPullRepo         = "acme/widgets"
	ordinaryReviewPullNumber       = 41
	ordinaryReviewPullRepositoryID = 102
	ordinaryReviewPullID           = 785
	ordinaryReviewPullHead         = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	ordinaryReviewPullBase         = "a3e5818e9fa4d820128340a09f6fee2ad93594d8"
)

func TestOrdinaryCloseStopsLaterReviewReadiness(t *testing.T) {
	for _, arm := range []struct {
		name       string
		closeFirst bool
	}{
		{name: "live"},
		{name: "closed", closeFirst: true},
	} {
		t.Run(arm.name, func(t *testing.T) {
			r := newOrdinaryReviewRig(t)
			ctx := t.Context()
			r.reconcile(intake.IssueHint{Issue: custodyTestIssue, Revision: ordinaryBefore, Reload: true})
			if got := r.runtime.started(""); len(got) != 1 || got[0] != r.older || len(r.conn.Prompts()) != 0 {
				t.Fatalf("before readiness, child pids = %v and review prompts = %d, want only the earlier worker", row439PIDs(got), len(r.conn.Prompts()))
			}
			if err := r.older.cmd.Process.Signal(syscall.Signal(0)); err != nil {
				t.Fatalf("the earlier worker's pid %d is not live before the close: %v", r.older.cmd.Process.Pid, err)
			}

			var closeRows int
			if arm.closeFirst {
				r.dispatch.mu.Lock()
				r.dispatch.closedAt = time.Now().UTC()
				r.dispatch.snapshot.Open, r.dispatch.snapshot.Status, r.dispatch.snapshot.Revision = false, "done", ordinaryCloseSeq
				r.dispatch.mu.Unlock()
				r.reconcile(intake.IssueHint{Issue: custodyTestIssue, Event: ordinaryCloseEvent, Revision: ordinaryCloseSeq, Kind: "issue.closed"})
				closeRows = r.runCloseEffects()
			}
			settleOwedPasses(t, r.store.Pool(), r.queue.lifecycleHandlers...)

			r.dispatch.mu.Lock()
			// Keep the follow-up read launchable in both arms so the daemon's local close decides.
			r.dispatch.snapshot.Open, r.dispatch.snapshot.Status, r.dispatch.snapshot.Revision = true, "in_progress", ordinaryReadinessSeq
			r.dispatch.snapshot.PullRequests[0].Head, r.dispatch.snapshot.PullRequests[0].BaseCommit = ordinaryReviewPullHead, ordinaryReviewPullBase
			r.dispatch.snapshot.Tasks[0].Ready, r.dispatch.snapshot.Tasks[0].ReadinessRevision = true, ordinaryReadinessSeq
			r.dispatch.mu.Unlock()
			wake := intake.IssueHint{Issue: custodyTestIssue, Event: ordinaryReadyEvent, Revision: ordinaryReadinessSeq,
				Kind: report.TaskGitHubReadinessChangedEvent, Reload: true}
			r.reconcile(wake)
			r.reconcile(wake)
			children := r.runtime.started(r.reviewer)
			if len(children) != 0 {
				r.registerAndDeliverReview(wake)
			}
			children, prompts := r.runtime.started("")[1:], r.conn.Prompts()
			r.dispatch.mu.Lock()
			closeReads, readinessReads, takes, requestID := r.dispatch.closeReads, r.dispatch.readinessReads, r.dispatch.takes, r.dispatch.takeRequest
			r.dispatch.mu.Unlock()
			t.Logf("close event %d read %d times, readiness event %d at revision %d read %d times, new review pids %v, first-prompt receipts %d",
				ordinaryCloseEvent, closeReads, ordinaryReadyEvent, ordinaryReadinessSeq, readinessReads, row439PIDs(children), len(prompts))
			if readinessReads < 2 {
				t.Fatalf("later readiness reread the workflow %d times, want at least two", readinessReads)
			}
			if arm.closeFirst {
				if len(children) != 0 || len(prompts) != 0 {
					t.Fatalf("ordinary close allowed later readiness to start review work: new child pids %v, first-prompt receipts %d", row439PIDs(children), len(prompts))
				}
				observed, err := intake.Applied(ctx, r.store.Pool(), "dispatch", []string{intake.DispatchEventID(ordinaryCloseEvent)})
				if err != nil || !observed[intake.DispatchEventID(ordinaryCloseEvent)] || closeReads != 1 || closeRows == 0 {
					t.Fatalf("ordinary close: read count %d, processed events %v, worker-stop rows %d, error %v", closeReads, observed, closeRows, err)
				}
				local, err := r.queue.readTaskIssue(ctx, "read the ordinary close", custodyTestIssue)
				if err != nil || local == nil || local.Status != "done" || local.ClosedOnChecksAt != nil || local.LastDispatchSeq != ordinaryCloseSeq {
					t.Fatalf("local ordinary close = %+v, error %v", local, err)
				}
				facts, err := r.queue.work.readLocalTaskIssueFacts(ctx, custodyTestIssue)
				if err != nil || facts.admitted {
					t.Fatalf("closed issue still holds admission: %+v, error %v", facts, err)
				}
				r.older.requireReaped(t)
				var takeCount int
				if err := r.store.Pool().QueryRow(ctx, `select count(*) from task_take_requests where issue = $1 and task_key = $2`,
					custodyTestIssue, ordinaryReviewTask).Scan(&takeCount); err != nil || takeCount != 0 {
					t.Fatalf("closed review has %d take reservations, error %v", takeCount, err)
				}
				launch, found, err := r.store.LatestTaskLaunch(ctx, custodyTestIssue, ordinaryReviewTask, custodyTestAttempt)
				if err != nil || takes != 0 || found {
					t.Fatalf("closed review took custody %d times and saved launch %+v (found %t, error %v)", takes, launch, found, err)
				}
				if saved, found, err := r.store.ReadClaim(ctx, r.reviewer); err != nil || found {
					t.Fatalf("closed review left a claim %+v (found %t, error %v)", saved, found, err)
				}
				return
			}

			launch, found, err := r.store.LatestTaskLaunch(ctx, custodyTestIssue, ordinaryReviewTask, custodyTestAttempt)
			if err != nil || !found || takes != 1 || len(children) != 1 || len(prompts) != 1 {
				t.Fatalf("live readiness: took custody %d times, launch %+v (found %t, error %v), child pids %v, first-prompt receipts %d",
					takes, launch, found, err, row439PIDs(children), len(prompts))
			}
			spec := children[0].spec
			if spec.Claim != r.reviewer || spec.ReviewHead != ordinaryReviewPullHead || spec.ReviewBase != ordinaryReviewPullBase ||
				spec.Repository.String() != ordinaryReviewPullRepo || launch.Claim != r.reviewer || launch.ProcessGeneration != spec.Generation ||
				launch.ProcessLocator == nil || launch.ProcessLocator.Incarnation != children[0].locator.Incarnation ||
				launch.Session != "ses-reviewer" || prompts[0].DeliveryID != launch.BindingID || !strings.Contains(prompts[0].Message, ordinaryReviewPullHead) {
				t.Fatalf("live review pid %d: saved launch %+v, repository %s, range %s..%s, delivered %s; want the exact bound review",
					children[0].cmd.Process.Pid, launch, spec.Repository, spec.ReviewBase, spec.ReviewHead, prompts[0].DeliveryID)
			}
			var readiness int64
			var savedRequest, attempt string
			err = r.store.Pool().QueryRow(ctx, `select readiness_revision, request_id::text, attempt::text
				from task_take_requests where issue = $1 and task_key = $2 and team_run = $3::uuid and not refused`,
				custodyTestIssue, ordinaryReviewTask, launch.TeamRun).Scan(&readiness, &savedRequest, &attempt)
			if err != nil || readiness != ordinaryReadinessSeq || savedRequest != requestID || attempt != custodyTestAttempt {
				t.Fatalf("persisted take = request %s, attempt %s, readiness revision %d, error %v", savedRequest, attempt, readiness, err)
			}
			held, err := store.TaskDeliveryHeld(ctx, r.store.Pool(), launch.TaskLaunch, launch.TaskLaunchProof, r.reviewer, spec.Generation, launch.Session)
			if err != nil || !held {
				t.Fatalf("the live review holds its exact task delivery = %t, error %v", held, err)
			}
			if err := children[0].cmd.Process.Signal(syscall.Signal(0)); err != nil {
				t.Fatalf("the reviewer pid %d did not stay live through its first prompt: %v", children[0].cmd.Process.Pid, err)
			}
		})
	}
}

type ordinaryReviewRig struct {
	t        *testing.T
	issue    *issueRig
	store    *store.Store
	queue    *taskIssueQueue
	runner   *outbox
	dispatch *ordinaryReviewDispatch
	runtime  *row439Runtime
	older    *row439Child
	reviewer claim.Token
	conn     *row439Conn
}

func newOrdinaryReviewRig(t *testing.T) *ordinaryReviewRig {
	t.Helper()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: custodyTestIssue, Tree: custodyTestIssue, Project: ordinaryReviewProject,
		Title: "Close a root before review readiness", Rank: "U", HandedOver: true, Repo: ordinaryReviewPullRepo,
		GitHubRepo: ordinaryReviewPullRepo, DefaultBranch: "main", Generation: 1, Phase: phase.Implementing,
		Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: ordinaryBefore}
	putOutboxIssue(t, pool, records, root)
	st := openOutboxStore(t, pool)
	if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, root.Key); err != nil {
		t.Fatal(err)
	}
	team, err := st.EnsureAdmittedTaskTeamRun(ctx, root.Project, root.Key)
	if err != nil || team == "" {
		t.Fatalf("seed the admitted task team: %q, %v", team, err)
	}
	issue := newIssueRig(t)
	onTheClaimsStore(issue.sup, st, true)
	issue.sup.deps.TaskClaim, issue.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	issue.sup.deps.Specs = outboxSpecs{}
	physical := &row439Runtime{Runtime: issue.rt}
	issue.sup.deps.Runtime = physical
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, child := range physical.started("") {
			if err := physical.Stop(ctx, child.locator); err != nil {
				t.Error(err)
			}
			child.requireReaped(t)
			_ = child.input.Close()
		}
	})
	life, err := st.OpenTreeLifecycle(ctx, issue.project, root.Key, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	older, err := claim.AgentToken(issue.project, root.Key, "earlier-seat")
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, issue.sup, ctx, supervise.Claim{Token: older, Project: issue.project,
		Issue: root.Key, Tree: root.Key, TreeEpoch: life.Epoch, Role: claim.RoleTester, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	issue.conns.Register(older, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: older}); err != nil {
		t.Fatal(err)
	}
	issue.sayReady(older, machine)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	issue.sup.deps.Specs = specs{project: issue.project, stateDir: t.TempDir(), prompts: composer}
	earlier := physical.started(older)
	if len(earlier) != 1 {
		t.Fatalf("earlier worker started %d children, want one", len(earlier))
	}
	t.Logf("earlier worker started as pid %d", earlier[0].cmd.Process.Pid)
	reviewer, err := claim.AgentToken(issue.project, root.Key, ordinaryReviewAgent)
	if err != nil {
		t.Fatal(err)
	}
	conn := &row439Conn{Conn: fake.NewConn(), runtime: physical, token: reviewer}
	issue.conns.Register(reviewer, conn)
	check := dispatch.WorkflowTask{ID: ordinaryReviewTask, Role: "reviewer", Type: "review", Agent: ordinaryReviewAgent}
	board := &ordinaryReviewDispatch{t: t, root: root, team: team,
		snapshot: dispatch.WorkflowSnapshot{
			Issue: root.Key, Project: root.Project, Status: root.Status, Open: true, Labeled: true, Revision: ordinaryBefore,
			Admission: dispatch.WorkflowAdmission{Eligible: true},
			Plan:      &dispatch.WorkflowPlan{ID: "selected", Source: "default", Tasks: []dispatch.WorkflowTask{check}},
			Tasks:     []dispatch.WorkflowTaskSlot{{ID: ordinaryReviewTask, Key: ordinaryReviewTask, Role: "reviewer", TeamRun: team}},
			OpeningPullRequest: &report.ResultPullRequest{Repository: ordinaryReviewPullRepo, Number: ordinaryReviewPullNumber,
				RepositoryID: ordinaryReviewPullRepositoryID, PullID: ordinaryReviewPullID},
			PullRequests: []dispatch.WorkflowPull{{Repository: ordinaryReviewPullRepo, Number: ordinaryReviewPullNumber, State: "open", Base: "main",
				RepositoryID: ordinaryReviewPullRepositoryID, PullID: ordinaryReviewPullID}},
		}}
	server := httptest.NewServer(http.HandlerFunc(board.serveHTTP))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	engine := workflow.New(records, workflow.Config{Project: root.Project, Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, root.Project, quietLogger())
	runner := &outbox{project: issue.project, dispatchProject: root.Project, pool: pool, records: records,
		trees: st, supervisor: issue.sup, log: quietLogger(), now: time.Now}
	work := &workflowRuntime{pool: pool, bootStore: st, records: records, dispatch: client, dispatchProject: root.Project,
		projectID: issue.project, outbox: runner, log: quietLogger()}
	queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		return work.applyTaskSnapshot(ctx, snapshot, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.lifecycleHandlers = admit.Handlers(records, root.Project, engine, admission)
	return &ordinaryReviewRig{t: t, issue: issue, store: st, queue: queue, runner: runner, dispatch: board,
		runtime: physical, older: earlier[0], reviewer: reviewer, conn: conn}
}

func (r *ordinaryReviewRig) reconcile(hint intake.IssueHint) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	settled := make(chan error, 1)
	if err := r.queue.enqueue(ctx, hint, func(err error) { settled <- err }); err != nil {
		r.t.Fatalf("queue %s at revision %d: %v", hint.Kind, hint.Revision, err)
	}
	select {
	case err := <-settled:
		if err != nil {
			r.t.Fatalf("reconcile %s at revision %d: %v", hint.Kind, hint.Revision, err)
		}
	case <-ctx.Done():
		r.t.Fatalf("reconcile %s at revision %d: %v", hint.Kind, hint.Revision, ctx.Err())
	}
}

func (r *ordinaryReviewRig) registerAndDeliverReview(wake intake.IssueHint) {
	r.t.Helper()
	m, unpin, found, err := r.issue.sup.MachineOf(r.t.Context(), r.reviewer)
	if err != nil || !found {
		r.t.Fatalf("read the started review machine: found %t, error %v", found, err)
	}
	defer unpin()
	r.issue.sayReady(r.reviewer, m)
	r.reconcile(wake)
	testwait.Returns(r.t, "the reviewer's first prompt to reach the child process", m.Wait)
}

func (r *ordinaryReviewRig) runCloseEffects() int {
	r.t.Helper()
	ctx := r.t.Context()
	rows, err := r.store.Pool().Query(ctx, `select id, payload from outbox where issue = $1
		and kind = 'supervise' and payload->>'op' in ('end_session', 'issue_close') order by id`, custodyTestIssue)
	if err != nil {
		r.t.Fatal(err)
	}
	stops, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		stop := record.OutboxRow{Issue: custodyTestIssue, Kind: record.OutboxKindSupervise}
		err := row.Scan(&stop.ID, &stop.Payload)
		return stop, err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, stop := range stops {
		if err := r.runner.execute(ctx, stop); err != nil {
			r.t.Fatalf("run the close's worker stop row %d: %v", stop.ID, err)
		}
	}
	return len(stops)
}

type ordinaryReviewDispatch struct {
	t                                 *testing.T
	root                              record.Issue
	team                              string
	closedAt                          time.Time
	mu                                sync.Mutex
	snapshot                          dispatch.WorkflowSnapshot
	takeRequest                       string
	closeReads, readinessReads, takes int
}

func (d *ordinaryReviewDispatch) serveHTTP(w http.ResponseWriter, req *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	write := func(value any) { _ = json.NewEncoder(w).Encode(value) }
	issuePath := "/api/v2/issues/" + d.root.Key
	eventsPath := "/api/v1/issues/" + d.root.Key + "/events"
	switch {
	case req.Method == http.MethodGet && req.URL.Path == issuePath+"/workflow":
		if d.snapshot.Revision == ordinaryReadinessSeq {
			d.readinessReads++
		}
		write(d.snapshot)
	case req.Method == http.MethodGet && req.URL.Path == eventsPath && req.URL.Query().Get("ids") == strconv.Itoa(ordinaryCloseEvent):
		d.closeReads++
		write([]map[string]any{d.closeEvent()})
	case req.Method == http.MethodGet && req.URL.Path == eventsPath && req.URL.Query().Has("after"):
		after, err := strconv.Atoi(req.URL.Query().Get("after"))
		if err != nil {
			http.Error(w, "invalid event cursor", http.StatusBadRequest)
			return
		}
		events := []map[string]any{}
		if !d.closedAt.IsZero() && after < ordinaryCloseSeq {
			events = append(events, d.closeEvent())
		}
		if d.closedAt.IsZero() && d.snapshot.Revision >= ordinaryReadinessSeq && after < ordinaryCloseSeq {
			events = append(events, map[string]any{"id": ordinaryCloseEvent, "seq": ordinaryCloseSeq,
				"type": "issue.pull_request_attribution_changed", "issue_key": d.root.Key, "project": d.root.Project,
				"payload": d.snapshot.OpeningPullRequest})
		}
		if d.snapshot.Revision >= ordinaryReadinessSeq && after < ordinaryReadinessSeq {
			events = append(events, map[string]any{"id": ordinaryReadyEvent, "seq": ordinaryReadinessSeq,
				"type": report.TaskGitHubReadinessChangedEvent, "issue_key": d.root.Key, "project": d.root.Project,
				"actor":   map[string]string{"kind": "system", "id": "github-readiness"},
				"payload": report.TaskGitHubReadinessWake{Repository: ordinaryReviewPullRepo, Number: ordinaryReviewPullNumber, Head: ordinaryReviewPullHead}})
		}
		write(events)
	case req.Method == http.MethodPost && req.URL.Path == issuePath+"/tasks/"+ordinaryReviewTask+"/take":
		var take dispatch.TaskTake
		if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take.TeamRun != d.team || take.RequestID == "" ||
			take.ReadinessRevision != ordinaryReadinessSeq || d.snapshot.Revision != ordinaryReadinessSeq || d.takes != 0 {
			d.t.Errorf("unexpected review take: %+v, error %v", take, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		d.takes++
		d.takeRequest = take.RequestID
		slot := &d.snapshot.Tasks[0]
		slot.Ready, slot.LaunchReady, slot.Attempt = false, true, custodyTestAttempt
		d.snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, Task: ordinaryReviewTask, TaskKey: ordinaryReviewTask,
			TeamRun: d.team, TeamProject: d.root.Project, TeamIssue: d.root.Key, Current: true,
			PlanID: d.snapshot.Plan.ID, Definition: d.snapshot.Plan.Tasks[0]}}
		write(dispatch.TaskGrant{Task: ordinaryReviewTask, Attempt: custodyTestAttempt, TeamRun: d.team})
	case req.Method == http.MethodGet && req.URL.Path == "/api/v2/openapi":
		write(json.RawMessage(`{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`))
	case req.Method == http.MethodPut && req.URL.Path == issuePath+"/runs/"+custodyTestAttempt+"/launches/1" &&
		req.URL.Query().Get("report_write_route") == report.DurableWriteRoute:
		var binding report.Binding
		if err := json.NewDecoder(req.Body).Decode(&binding); err != nil || d.takes != 1 || binding.TeamRun != d.team ||
			binding.BindingID == "" || binding.ReadinessRevision != ordinaryReadinessSeq || binding.AgentKey != ordinaryReviewAgent ||
			binding.Repository != ordinaryReviewPullRepo || binding.PullRequest != ordinaryReviewPullNumber || binding.Revision != ordinaryReviewPullHead {
			d.t.Errorf("wrong binding for the attributed review pull: %+v, error %v", binding, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		placement := &report.Placement{Workspace: "issue", PlaceKey: d.root.Key, Repository: ordinaryReviewPullRepo,
			PullRequest: ordinaryReviewPullNumber, Revision: ordinaryReviewPullHead, RepositoryID: ordinaryReviewPullRepositoryID, PullID: ordinaryReviewPullID}
		d.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Agent: ordinaryReviewAgent,
			Session: binding.Session, Placement: placement, ReportWriteRoute: report.DurableWriteRoute}}
		write(report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: placement, ReviewBase: ordinaryReviewPullBase})
	default:
		d.t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL)
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (d *ordinaryReviewDispatch) closeEvent() map[string]any {
	return map[string]any{"id": ordinaryCloseEvent, "seq": ordinaryCloseSeq, "type": "issue.closed",
		"issue_key": d.root.Key, "project": d.root.Project, "created_at": d.closedAt,
		"actor": map[string]string{"kind": "user", "id": "alice"},
		"payload": map[string]any{"key": d.root.Key, "status": "done", "title": d.root.Title, "rank": d.root.Rank,
			"labels": []string{"legion"}, "resolved_repo": ordinaryReviewPullRepo, "closed_at": d.closedAt,
			"close": map[string]string{"disposition": "ordinary"}}}
}

type row439Child struct {
	cmd      *exec.Cmd
	spec     runtime.SpawnSpec
	locator  runtime.Locator
	input    *os.File
	receipts chan fake.Prompt
	done     chan struct{}
}

func (p *row439Child) requireReaped(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
		if p.cmd.ProcessState == nil || !errors.Is(p.cmd.Process.Signal(syscall.Signal(0)), os.ErrProcessDone) {
			t.Errorf("the worker pid %d has no reaped process state: %v", p.cmd.Process.Pid, p.cmd.ProcessState)
		}
		t.Logf("reaped worker pid %d: %v", p.cmd.Process.Pid, p.cmd.ProcessState)
	default:
		t.Errorf("the worker pid %d is still running", p.cmd.Process.Pid)
	}
}

type row439Runtime struct {
	runtime.Runtime
	mu       sync.Mutex
	children []*row439Child
}

func (r *row439Runtime) started(token claim.Token) []*row439Child {
	r.mu.Lock()
	defer r.mu.Unlock()
	var children []*row439Child
	for _, child := range r.children {
		if token == "" || token == child.spec.Claim {
			children = append(children, child)
		}
	}
	return children
}

func row439PIDs(children []*row439Child) []int {
	pids := make([]int, 0, len(children))
	for _, child := range children {
		pids = append(pids, child.cmd.Process.Pid)
	}
	return pids
}

func (r *row439Runtime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := ctx.Err(); err != nil {
		return runtime.Locator{}, err
	}
	stdin, input, err := os.Pipe()
	if err != nil {
		return runtime.Locator{}, err
	}
	defer stdin.Close()
	output, stdout, err := os.Pipe()
	if err != nil {
		input.Close()
		return runtime.Locator{}, err
	}
	defer stdout.Close()
	cmd := exec.Command("/bin/cat")
	cmd.Stdin, cmd.Stdout = stdin, stdout
	if err := cmd.Start(); err != nil {
		input.Close()
		output.Close()
		return runtime.Locator{}, err
	}
	pid := strconv.Itoa(cmd.Process.Pid)
	loc := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: spec.Claim, Incarnation: "child-" + pid,
		Tmux: &runtime.TmuxLocator{Window: spec.Issue, Pane: "%" + pid}}
	child := &row439Child{cmd: cmd, spec: spec, locator: loc, input: input, receipts: make(chan fake.Prompt, 1), done: make(chan struct{})}
	r.mu.Lock()
	r.children = append(r.children, child)
	r.mu.Unlock()
	go func() {
		_ = cmd.Wait()
		close(child.done)
	}()
	go func() {
		defer output.Close()
		defer close(child.receipts)
		read := json.NewDecoder(output)
		for {
			var prompt fake.Prompt
			if read.Decode(&prompt) != nil {
				return
			}
			select {
			case child.receipts <- prompt:
			case <-child.done:
				return
			}
		}
	}()
	return loc, nil
}

func (r *row439Runtime) Resume(ctx context.Context, _ *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return r.Spawn(ctx, spec)
}

func (r *row439Runtime) Stop(ctx context.Context, loc runtime.Locator) error {
	for _, p := range r.started(loc.Claim) {
		if p.locator.Incarnation != loc.Incarnation {
			continue
		}
		if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		select {
		case <-p.done:
			return nil
		case <-ctx.Done():
			return fmt.Errorf("wait to reap worker pid %d: %w", p.cmd.Process.Pid, ctx.Err())
		}
	}
	return fmt.Errorf("no child began with locator %s", loc.Incarnation)
}

func (r *row439Runtime) Probe(_ context.Context, loc runtime.Locator) (runtime.Observation, error) {
	for _, p := range r.started(loc.Claim) {
		if p.locator.Incarnation != loc.Incarnation {
			continue
		}
		kind := runtime.Alive
		select {
		case <-p.done:
			kind = runtime.Gone
		default:
		}
		return runtime.Observation{Locator: loc, Kind: kind, At: time.Now()}, nil
	}
	return runtime.Observation{Locator: loc, Kind: runtime.NotRecordedProcess, At: time.Now()}, nil
}

func (r *row439Runtime) Release(ctx context.Context, k runtime.Known) error {
	if k.Locator == nil {
		return nil
	}
	return r.Stop(ctx, *k.Locator)
}

type row439Conn struct {
	*fake.Conn
	runtime *row439Runtime
	token   claim.Token
}

func (c *row439Conn) Sequence() uint64 { return 1 }

func (c *row439Conn) Prompt(ctx context.Context, send runtime.Send, message string) error {
	children := c.runtime.started(c.token)
	if len(children) != 1 {
		return fmt.Errorf("prompt for %s has %d child processes, want one", c.token, len(children))
	}
	child := children[0]
	if deadline, ok := ctx.Deadline(); ok {
		if err := child.input.SetWriteDeadline(deadline); err != nil {
			return err
		}
	}
	prompt := fake.Prompt{DeliveryID: send.Delivery, SendID: send.ID, Message: message}
	if err := json.NewEncoder(child.input).Encode(prompt); err != nil {
		return err
	}
	select {
	case got, open := <-child.receipts:
		if !open || got != prompt {
			return fmt.Errorf("pid %d did not echo delivery %s", child.cmd.Process.Pid, send.Delivery)
		}
		return c.Conn.Prompt(ctx, send, message)
	case <-ctx.Done():
		return ctx.Err()
	}
}

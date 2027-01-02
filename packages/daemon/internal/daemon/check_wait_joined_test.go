package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const cwCloseRefusedGap = "TestTheDaemonAsksOnceToCloseAMergedIssueWhoseCheckHasNoPass"

type cwRig struct {
	t          *testing.T
	ctx        context.Context
	board      *scratchDispatch
	github     *doneByChecksGitHub
	client     *dispatch.HTTPClient
	closes     *closeAsks
	pool       *store.Pool
	st         *store.Store
	records    record.Store
	sup        *supervisor
	rt         *fake.Runtime
	api        http.Handler
	work       *workflowRuntime
	runner     *outbox
	roles      *outboxPublisher
	controller string
	defaults   []taskgraph.Role
	told       []cwTold

	mu    sync.Mutex
	now   time.Time
	sent  []notify.Message
	asked []cwAsk
}

type cwAsk struct {
	issue, answer string
	at            time.Time
}

type cwTold struct {
	topic, message string
	at             time.Time
}

type cwArchitect struct {
	name, issue, check string
	pull               int
	head, merge        string
	pod                string
	token              claim.Token
	session, secret    string
	generation         uint64
	take               store.SavedTaskTake
	launch             store.SavedTaskLaunch
	waitingOn          string
	wait               report.TaskWait
	work               []cwWork
}

type cwWork struct {
	id, key, attempt, session string
}

func newCwRig(t *testing.T, start time.Time) *cwRig {
	t.Helper()
	cfg := config.Config{Project: "legion", Projects: map[string]config.Project{"legion": {}}}
	r := &cwRig{t: t, ctx: t.Context(), now: start, controller: "ses-cw-project-controller", roles: &outboxPublisher{}, records: record.NewStore(),
		defaults: cfg.Projects[cfg.Project].DefaultTaskRoles(cfg.Deployment())}
	r.github = newDoneByChecksGitHub(t)
	r.board = startScratchDispatchOn(t, scratchDispatchOptions{github: r.github.url})
	r.client = dispatch.New(r.board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	r.pool = isolatedOutboxPool(t)
	registerProjectControllerAs(t, r.pool.Config().ConnString(), "LEGION", r.controller)
	r.roles.holds(string(claim.ControllerToken("legion")), r.controller)
	return r
}

func (r *cwRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *cwRig) at(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = now
}

func (r *cwRig) messages() []notify.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent)
}

func (r *cwRig) openIssues(architects ...*cwArchitect) {
	t := r.t
	t.Helper()
	for i, a := range architects {
		if i == 0 {
			a.issue = createScratchDispatchIssue(t, r.board.base, "legion")
			dispatchCall(t, r.board.base, http.MethodPatch, "/api/v2/projects/LEGION", map[string]any{"default_repository": liveRepo}, nil)
			continue
		}
		var created scratchIssue
		dispatchCall(t, r.board.base, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "LEGION", "title": "The " + a.name + " change", "labels": []string{"legion"}}, &created)
		a.issue = created.Key
	}
	for _, a := range architects {
		setDispatchStatus(t, r.board.base, a.issue, "in_progress")
		a.head = fmt.Sprintf("%040x", a.pull)
		r.github.open(a.pull, claim.IssueBranch(a.issue), a.head)
	}
	fixture := &personHandoverRig{t: t, baseURL: r.board.base}
	for _, a := range architects {
		document := fixture.uploadDocument(a.issue, "verification.md",
			":::check{#"+a.check+" when=\"after_merge\"}\nRun the "+a.name+" smoke run against the build of the protected merge.\n:::\n")
		fixture.approve(document)
	}
}

func (r *cwRig) startDaemonSide(architects ...*cwArchitect) {
	t := r.t
	t.Helper()
	var keys []string
	for _, a := range architects {
		keys = append(keys, a.issue)
	}
	r.closes = scratchCloses(t, r.board.base)
	ask := r.closes.ask
	r.closes.ask = func(ctx context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
		answer, err := ask(ctx, issue, request)
		said, refusal := answer.Outcome, (*dispatch.Error)(nil)
		if errors.As(err, &refusal) {
			said = refusal.Code
		} else if err != nil {
			said = err.Error()
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.asked = append(r.asked, cwAsk{issue: issue, answer: said, at: r.now})
		return answer, err
	}
	r.st = outboxTreeStore(t, r.pool, keys...)
	r.st.PublishRoleHolders(nil)
	r.st.ReleaseLeftSessionClaims(func(string) {})
	for _, a := range architects {
		putOutboxIssue(t, r.pool, r.records, record.Issue{
			Key: a.issue, Project: "LEGION", Tree: a.issue, Title: "The " + a.name + " change", Repo: liveRepo, GitHubRepo: liveRepo,
			DefaultBranch: "main", Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Phase: phase.Implementing, Rank: "U",
		})
	}
	holdSlot(t, r.pool, keys...)
	r.sup, r.rt = newOutboxSupervisor(t, "legion", t.TempDir())
	r.sup.store = r.st
	r.sup.deps.Store = keptClaimStore{Store: r.st}
	r.sup.deps.Specs = &leftSpecs{claude: map[claim.Token]bool{}, rebuilt: map[claim.Token]bool{}}
	r.runner = &outbox{pool: r.pool, records: r.records, now: r.clock, project: "legion", dispatchProject: "LEGION",
		dispatch: r.client, supervisor: r.sup, notices: r.roles, log: quietLogger(), githubAPI: r.github.url,
		closeState: r.client.ReadCloseState, requestClose: r.closes.request,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock,
		reportSender: func(_ context.Context, msg notify.Message) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.sent = append(r.sent, msg)
			return nil
		}}
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Clock: r.clock}, quietLogger(), workflowtest.Core)
	admission := admit.New(r.records, engine, 4, "LEGION", quietLogger())
	r.work = &workflowRuntime{pool: r.pool, bootStore: r.st, records: r.records, dispatch: r.client, dispatchProject: "LEGION",
		projectID: "legion", log: quietLogger(), now: r.clock, githubAPI: r.github.url, requestClose: r.closes.request,
		closeState: r.client.ReadCloseState, engine: engine, admission: admission, outbox: r.runner}
	r.work.outboxWake.Store(r.runner)
	r.sup.deps.StepStands = r.work.stepStands
	r.sup.deps.RootHears = r.work.rootHears
	r.sup.deps.RootTask = r.work.rootTask
	r.sup.OnDurableState(r.work.claimDurableState)
	handlers := []intake.Handler{engine, admission}
	r.api = api.NewServer("127.0.0.1", 8437, api.Options{Handlers: handlers,
		Supervisor: r.sup, BootTokens: api.NewBootTokens(r.st), Project: "legion", DispatchProject: "LEGION", Controller: r.st,
		Trees: r.st, Releaser: r.rt, Pool: r.pool, Record: r.records, Dispatch: r.client, Log: quietLogger(), Now: r.clock,
	}).Handler
}

func (r *cwRig) call(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the body of %s %s: %v", method, target, err)
		}
		reader = bytes.NewReader(encoded)
	}
	recorder := httptest.NewRecorder()
	r.api.ServeHTTP(recorder, httptest.NewRequest(method, target, reader))
	return recorder
}

func (r *cwRig) machine(t *testing.T, token claim.Token) *supervise.Machine {
	t.Helper()
	machine, found := r.sup.Machine(token)
	if !found {
		t.Fatalf("the supervisor holds no claim %s", token)
	}
	return machine
}

func (r *cwRig) handle(t *testing.T, token claim.Token, ev supervise.Event) {
	t.Helper()
	machine := r.machine(t, token)
	if err := machine.Handle(r.ctx, ev); err != nil {
		t.Fatalf("handle %T for %s: %v", ev, token, err)
	}
	testwait.Returns(t, string(token)+"'s machine's decisions in flight to end", machine.Wait)
}

func (r *cwRig) startArchitect(t *testing.T, a *cwArchitect) {
	t.Helper()
	a.token = mustClaimToken(t, a.issue, claim.RoleArchitect)
	a.session = "ses-cw-architect-" + a.name
	a.pod = "pod-cw-" + a.name
	r.rt.ScriptIssuePod(a.issue, a.pod)
	r.sup.deps.Conns.(*fake.Conns).Register(a.token, fake.NewConn())
	if _, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: a.token, Project: "legion", Tree: a.issue, Issue: a.issue,
		Role: claim.RoleArchitect, State: supervise.StateQueued}); err != nil {
		t.Fatalf("create the architect claim of %s: %v", a.issue, err)
	}
	r.handle(t, a.token, supervise.RequestSpawn{Claim: a.token})
	a.generation = r.machine(t, a.token).Claim().Generation
	r.handle(t, a.token, supervise.StreamHello{Claim: a.token, Generation: a.generation})
	registered := r.call(t, http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: lastLaunch(t, r.rt, a.token).BootToken, SessionID: a.session, OmpSessionFile: leftSessionFile(a.session),
		AgentID: a.session, PluginContract: api.DaemonAPIVersion(),
	})
	var answer claim.RegisterResponse
	if registered.Code != http.StatusOK || json.Unmarshal(registered.Body.Bytes(), &answer) != nil || answer.Secret == "" {
		t.Fatalf("register the architect of %s on %s = %d %s, want 200 with a secret", a.issue, a.session, registered.Code, registered.Body)
	}
	a.secret = answer.Secret
	if ready := r.call(t, http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: a.token, SessionID: a.session, Secret: a.secret, Generation: a.generation,
	}); ready.Code != http.StatusNoContent {
		t.Fatalf("ready the architect of %s = %d %s, want 204", a.issue, ready.Code, ready.Body)
	}
	testwait.Returns(t, string(a.token)+"'s machine's decisions in flight to end", r.machine(t, a.token).Wait)
	if err := r.client.PutRoleHolders(r.ctx, a.issue, []dispatch.RoleHolder{{Role: string(claim.RoleArchitect), Session: a.session, Claim: string(a.token)}}); err != nil {
		t.Fatalf("publish the architect of %s to Dispatch: %v", a.issue, err)
	}
	plan := r.snapshot(t, a.issue).PlanTask
	if plan == nil || !plan.Ready || plan.ReadinessRevision == 0 {
		t.Fatalf("the @plan task of %s reads %+v, want it ready for its architect", a.issue, plan)
	}
	take, err := r.st.ReserveTaskTake(r.ctx, a.issue, "@plan", plan.ReadinessRevision)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := r.client.TakeTask(r.ctx, a.issue, "@plan", dispatch.TaskTake{TeamRun: take.TeamRun, RequestID: take.RequestID, ReadinessRevision: plan.ReadinessRevision})
	if err != nil || grant.Attempt == "" {
		t.Fatalf("take the @plan task of %s = %+v, %v", a.issue, grant, err)
	}
	if err := r.st.RecordTaskTake(r.ctx, take, grant.Attempt); err != nil {
		t.Fatal(err)
	}
	a.take = take
	launch := claim.TaskLaunch{Issue: a.issue, Task: "@plan", Attempt: grant.Attempt, Launch: 1}
	saved, err := r.st.ReserveTaskLaunch(r.ctx, launch, take.TeamRun, a.token)
	if err != nil {
		t.Fatal(err)
	}
	readiness := r.snapshot(t, a.issue).PlanTask.ReadinessRevision
	if _, err := r.client.ConfirmTaskLaunch(r.ctx, a.issue, grant.Attempt, 1, report.Binding{
		Session: a.session, BindingID: saved.BindingID, TeamRun: take.TeamRun, ReadinessRevision: readiness,
	}); err != nil {
		t.Fatalf("confirm launch 1 of the @plan task of %s on %s: %v", a.issue, a.session, err)
	}
	if err := r.st.RecordTaskSession(r.ctx, saved, a.session); err != nil {
		t.Fatal(err)
	}
	saved.Session = a.session
	if err := r.st.BindTaskProcess(r.ctx, saved, a.generation); err != nil {
		t.Fatal(err)
	}
	a.launch = saved
	r.handle(t, a.token, supervise.RequestDeliver{Claim: a.token, ID: saved.BindingID, Task: "Lead the " + a.name + " change.",
		PlanTask: "@plan", TaskLaunch: &launch, TaskLaunchProof: saved.TaskLaunchProof})
	r.handle(t, a.token, supervise.StreamTurnStart{Claim: a.token, DeliveryID: saved.BindingID, Generation: a.generation})
}

func (r *cwRig) snapshot(t *testing.T, issue string) dispatch.WorkflowSnapshot {
	t.Helper()
	snapshot, err := r.client.WorkflowSnapshot(r.ctx, issue)
	if err != nil {
		t.Fatalf("read the workflow of %s: %v", issue, err)
	}
	return snapshot
}

func (r *cwRig) slot(t *testing.T, a *cwArchitect, id string) dispatch.WorkflowTaskSlot {
	t.Helper()
	snapshot := r.snapshot(t, a.issue)
	for _, slot := range snapshot.Tasks {
		if slot.ID == id {
			return slot
		}
	}
	t.Fatalf("the workflow of %s holds no task %s: %+v", a.issue, id, snapshot.Tasks)
	return dispatch.WorkflowTaskSlot{}
}

func (r *cwRig) attemptOf(t *testing.T, a *cwArchitect, id string) dispatch.WorkflowAttempt {
	t.Helper()
	attempt := r.slot(t, a, id).Attempt
	for _, held := range r.snapshot(t, a.issue).Attempts {
		if held.ID == attempt && attempt != "" {
			return held
		}
	}
	t.Fatalf("the workflow of %s holds no attempt of task %s", a.issue, id)
	return dispatch.WorkflowAttempt{}
}

func (r *cwRig) selectPlan(t *testing.T, a *cwArchitect) {
	t.Helper()
	tasks := []dispatch.WorkflowTask{
		{ID: "implement", Role: "implementer", Type: "implementation", Needs: []string{}, Text: "Make the " + a.name + " change."},
		{ID: "review", Role: "reviewer", Type: "review", Needs: []string{"implement"}, Attests: []string{"implement"},
			Text: "Review the " + a.name + " change."},
	}
	plan, err := r.client.PutTaskPlan(r.ctx, a.issue, workflow.PlanID(a.issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: string(config.PlanGroupOwner), Tasks: tasks,
		PlanAttempt: a.launch.Attempt, ArchitectSession: a.session,
	})
	if err != nil || len(plan.Tasks) != len(tasks) {
		t.Fatalf("the architect of %s selects its plan: %+v, %v", a.issue, plan, err)
	}
}

func (r *cwRig) runTask(t *testing.T, a *cwArchitect, id string, place report.Binding, facts report.Facts) {
	t.Helper()
	slot := r.slot(t, a, id)
	if !slot.Ready || slot.Attempt != "" {
		t.Fatalf("the task %s of %s reads %+v, want it ready to take", id, a.issue, slot)
	}
	grant, err := r.client.TakeTask(r.ctx, a.issue, slot.Key, dispatch.TaskTake{TeamRun: a.take.TeamRun, RequestID: uuid.NewString(),
		ReadinessRevision: slot.ReadinessRevision})
	if err != nil || grant.Attempt == "" {
		t.Fatalf("take the task %s of %s = %+v, %v", id, a.issue, grant, err)
	}
	session := "ses-cw-" + slot.Role + "-" + a.name
	place.Session, place.BindingID, place.TeamRun = session, uuid.NewString(), a.take.TeamRun
	place.ReadinessRevision = r.slot(t, a, id).ReadinessRevision
	if _, err := r.client.ConfirmTaskLaunch(r.ctx, a.issue, grant.Attempt, 1, place); err != nil {
		t.Fatalf("confirm launch 1 of the task %s of %s on %s: %v", id, a.issue, session, err)
	}
	receipt, err := r.client.SubmitRunReport(r.ctx, a.issue, grant.Attempt, report.Submission{Launch: 1, BindingID: place.BindingID,
		Session: session, Facts: facts})
	if err != nil || receipt.Status != report.Accepted || receipt.Commit != facts.Commit {
		t.Fatalf("report the task %s of %s at %s = %+v, %v", id, a.issue, facts.Commit, receipt, err)
	}
	a.work = append(a.work, cwWork{id: id, key: slot.Key, attempt: grant.Attempt, session: session})
}

func (r *cwRig) deliverTheirWork(architects ...*cwArchitect) {
	t := r.t
	t.Helper()
	for _, a := range architects {
		r.startArchitect(t, a)
		r.selectPlan(t, a)
	}
	var merges []scratchProtectedMerge
	for _, a := range architects {
		r.github.merge(a.pull, a.merge)
		merges = append(merges, scratchProtectedMerge{issue: a.issue, taskKey: r.slot(t, a, "implement").Key, commit: a.merge})
	}
	recordScratchProtectedMerges(t, r.board.database, merges...)
	for i, a := range architects {
		pull := &report.ResultPullRequest{Repository: liveRepo, Number: a.pull, RepositoryID: 1, PullID: int64(1000 + i)}
		r.runTask(t, a, "implement", report.Binding{},
			report.Facts{Summary: "Made the " + a.name + " change.", Commit: a.head, Body: "{}", PullRequest: pull})
		r.runTask(t, a, "review", report.Binding{Repository: liveRepo, Revision: a.head},
			report.Facts{Summary: "The " + a.name + " change reads right.", Verdict: "pass", Commit: a.head, Body: "{}"})
		if delivered := r.attemptOf(t, a, "implement"); !delivered.Delivered {
			t.Fatalf("Dispatch reads the implement attempt of %s as %+v, want it delivered by the merge %s", a.issue, delivered, a.merge)
		}
		r.runTask(t, a, "generated/retro/1/"+r.slot(t, a, "implement").Key, report.Binding{Repository: liveRepo, Revision: a.head, PullRequest: a.pull},
			report.Facts{Summary: "Looked back on the " + a.name + " change.", Rating: new(4), RatingReason: new("The review read the merged head.")})
	}
	for _, a := range architects {
		r.fullRead(t, a, "after its work was delivered")
	}
}

func cwShow(snapshot dispatch.WorkflowSnapshot) string {
	var text strings.Builder
	if plan := snapshot.Plan; plan != nil {
		fmt.Fprintf(&text, "plan %s source %s group %s generation %d;", plan.ID, plan.Source, plan.Group, plan.Generation)
	}
	for _, slot := range snapshot.Tasks {
		fmt.Fprintf(&text, " slot %s role %s ready %t launch_ready %t attempt %s closed %t release %t delivery_ready %t;",
			slot.ID, slot.Role, slot.Ready, slot.LaunchReady, slot.Attempt, slot.ClosedAt != nil, slot.ReleaseRequired,
			slot.DeliveryReady != nil && *slot.DeliveryReady)
	}
	for _, attempt := range snapshot.Attempts {
		fmt.Fprintf(&text, " attempt %s task %s reported %t delivered %t pass %t current %t launches %d;",
			attempt.ID, attempt.TaskKey, attempt.Report != nil, attempt.Delivered, attempt.PassStands, attempt.Current, len(attempt.Launches))
	}
	for _, wait := range snapshot.TaskWaits() {
		fmt.Fprintf(&text, " wait %s current %t ended %t reason %s;", wait.ID, wait.Current, wait.EndedAt != nil, wait.EndReason)
	}
	return text.String()
}

func cwTasksOf(snapshot dispatch.WorkflowSnapshot) (slots, attempts []string) {
	for _, slot := range snapshot.Tasks {
		slots = append(slots, slot.ID+" "+slot.Role)
	}
	for _, attempt := range snapshot.Attempts {
		attempts = append(attempts, attempt.ID)
	}
	return slots, attempts
}

func (r *cwRig) asksOf(issue string) []cwAsk {
	r.mu.Lock()
	defer r.mu.Unlock()
	var asks []cwAsk
	for _, ask := range r.asked {
		if ask.issue == issue {
			asks = append(asks, ask)
		}
	}
	return asks
}

func (r *cwRig) fullRead(t *testing.T, a *cwArchitect, when string) {
	t.Helper()
	before := r.snapshot(t, a.issue)
	asked, spawned := len(r.asksOf(a.issue)), len(r.rt.CallsOf("Spawn"))
	err := r.work.applyTaskSnapshot(r.ctx, before, r.client, r.defaults)
	after := r.snapshot(t, a.issue)
	did := fmt.Sprintf("%s the full read of %s: error %v; close asks %v; spawns %d; outbox %v; after [%s]",
		when, a.issue, err, r.asksOf(a.issue)[asked:], len(r.rt.CallsOf("Spawn"))-spawned, r.otherRows(t, a.issue), cwShow(after))
	t.Log(did)
	if err != nil {
		t.Fatalf("%s the daemon's full read of %s failed: %v", when, a.issue, err)
	}
	slots, attempts := cwTasksOf(before)
	nowSlots, nowAttempts := cwTasksOf(after)
	if !slices.Equal(slots, nowSlots) || !slices.Equal(attempts, nowAttempts) || len(r.rt.CallsOf("Spawn")) != spawned {
		t.Fatalf("%s the daemon's full read of %s changed its tasks from %v with attempts %v to %v with attempts %v and started %d sessions, want no new task, attempt or session",
			when, a.issue, slots, attempts, nowSlots, nowAttempts, len(r.rt.CallsOf("Spawn"))-spawned)
	}
}

func (r *cwRig) sweep(t *testing.T) {
	t.Helper()
	published := len(r.roles.publishes())
	if err := r.runner.RunOnce(r.ctx); err != nil {
		t.Fatalf("sweep the due outbox rows: %v", err)
	}
	now := r.clock()
	var told []string
	for _, p := range r.roles.publishes()[published:] {
		r.told = append(r.told, cwTold{topic: p.topic, message: p.message, at: now})
		told = append(told, p.topic+": "+p.message)
	}
	did := fmt.Sprintf("the sweep at %s: publishes %q; outbox %q", now.Format(time.RFC3339), told, r.allRows(t))
	t.Log(did)
}

func (r *cwRig) closeRefusedTo(a *cwArchitect) []time.Time {
	var at []time.Time
	for _, told := range r.told {
		if strings.HasSuffix(told.topic, "-"+strings.ToLower(a.issue)+"-"+string(claim.RoleArchitect)) && strings.Contains(told.message, "close-refused") {
			at = append(at, told.at)
		}
	}
	return at
}

func (r *cwRig) noticeRows(t *testing.T, issue string) map[int64]string {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, coalesce(payload->>'kind', '') from outbox where issue = $1 and kind = $2`,
		issue, string(record.OutboxKindNotice))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	held := map[int64]string{}
	for rows.Next() {
		var id int64
		var kind string
		if err := rows.Scan(&id, &kind); err != nil {
			t.Fatal(err)
		}
		held[id] = kind
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return held
}

func (r *cwRig) allRows(t *testing.T) []string {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select issue || ' ' || kind from outbox order by id`)
	if err != nil {
		t.Fatal(err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return kinds
}

func (r *cwRig) fullReads(t *testing.T, when string, architects ...*cwArchitect) {
	t.Helper()
	for _, a := range architects {
		r.fullRead(t, a, when)
	}
}

func (r *cwRig) declare(t *testing.T, a *cwArchitect, deadline time.Time) {
	t.Helper()
	a.waitingOn = "the after-merge check " + a.check + " of " + a.issue + " on its protected merge " + a.merge
	answer := r.call(t, http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: a.token, SessionID: a.session, Secret: a.secret,
		WaitingOn: a.waitingOn, WakeAt: deadline.Format(time.RFC3339Nano)})
	var taken api.WaitResponse
	if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &taken) != nil || taken.Wait == nil {
		t.Fatalf("the architect of %s declared its wait = %d %s, want the wait taken", a.issue, answer.Code, answer.Body)
	}
	view := taken.Wait
	if view.Kind != "task" || view.Issue != a.issue || view.Claim != a.token || view.Task != "@plan" || view.TaskAttempt != a.launch.Attempt ||
		view.TaskLaunch != 1 || view.WaitingOn != a.waitingOn || !view.WakeAt.Equal(deadline) {
		t.Fatalf("the daemon took the wait of %s's architect as %+v, want a task wait of its @plan launch 1 until %s", a.issue, view, deadline)
	}
	a.wait = r.waitOf(t, a, view.ID)
}

func (r *cwRig) waitOf(t *testing.T, a *cwArchitect, id string) report.TaskWait {
	t.Helper()
	for _, wait := range r.snapshot(t, a.issue).TaskWaits() {
		if wait.ID == id {
			return wait
		}
	}
	t.Fatalf("the workflow of %s in Dispatch holds no wait %s", a.issue, id)
	return report.TaskWait{}
}

func (r *cwRig) deadlineRows(t *testing.T, a *cwArchitect) (int, *time.Time) {
	t.Helper()
	var rows int
	var due *time.Time
	if err := r.pool.QueryRow(r.ctx, `select count(*), max(next_at) from outbox
		where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, a.issue, a.wait.ID).Scan(&rows, &due); err != nil {
		t.Fatal(err)
	}
	return rows, due
}

func (r *cwRig) waitRows(t *testing.T, issue string) []string {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select issue || ' ' || kind || coalesce(' ' || (payload->>'kind'), '') from outbox
		where (issue = $1 and (kind = any($2) or kind = $3 and coalesce(payload->>'kind', '') <> 'close-refused')) or kind = $4 order by id`,
		issue, []string{string(record.OutboxKindWaitDue), string(record.OutboxKindCheckWake), string(record.OutboxKindRoleMessage),
			string(record.OutboxKindAgentMessage)}, string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice))
	if err != nil {
		t.Fatal(err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return kinds
}

func (r *cwRig) otherRows(t *testing.T, issue string) []string {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select kind from outbox where issue = $1 and kind <> 'wait_due' order by id`, issue)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return kinds
}

func (r *cwRig) deadlineMessages(a *cwArchitect) []notify.Message {
	var found []notify.Message
	for _, msg := range r.messages() {
		if msg.IdempotencyKey == "legion-task-wait/"+a.wait.ID || strings.Contains(msg.Text, a.wait.ID) {
			found = append(found, msg)
		}
	}
	return found
}

func (r *cwRig) wokenAtItsDeadline(t *testing.T, a *cwArchitect, when string) {
	t.Helper()
	got := r.deadlineMessages(a)
	if len(got) != 1 {
		t.Fatalf("%s the deadline of the wait of %s's architect made %d messages %+v, want exactly one", when, a.issue, len(got), got)
	}
	if got[0].Target != a.session {
		t.Fatalf("%s the deadline of %s's wait was addressed to %q, want only the architect session %q that declared it (the controller is %q, claim %s)",
			when, a.issue, got[0].Target, a.session, r.controller, claim.ControllerToken("legion"))
	}
	if got[0].SourceSession != dispatch.DaemonSession("LEGION") || !got[0].LiveOnly || got[0].IdempotencyKey != "legion-task-wait/"+a.wait.ID ||
		!strings.Contains(got[0].Text, "The time of your wait "+a.wait.ID+" came.") || !strings.Contains(got[0].Text, a.waitingOn) {
		t.Fatalf("%s the deadline message of %s is %+v, want the daemon's live message about wait %s and what it waited on", when, a.issue, got[0], a.wait.ID)
	}
	ended := r.waitOf(t, a, a.wait.ID)
	if ended.Current || ended.EndedAt == nil || ended.EndReason != report.WaitEndDeadline || ended.Session != a.session ||
		ended.Attempt != a.launch.Attempt || ended.Launch != 1 || ended.Task != "@plan" || !ended.WakeAt.Equal(a.wait.WakeAt) {
		t.Fatalf("%s Dispatch records the wait of %s as %+v, want it ended at its deadline for the session %s of @plan attempt %s launch 1",
			when, a.issue, ended, a.session, a.launch.Attempt)
	}
}

func (r *cwRig) controllerToldNothing(t *testing.T, when string) {
	t.Helper()
	token := claim.ControllerToken("legion")
	topic := notify.RoleTopicPrefix + string(token)
	var told []string
	for _, msg := range r.messages() {
		if msg.Target == r.controller || msg.Target == string(token) || msg.Target == topic {
			told = append(told, "message to "+msg.Target+": "+msg.Text)
		}
	}
	for _, published := range r.roles.publishes() {
		if published.topic == topic || !strings.HasSuffix(published.topic, "-"+string(claim.RoleArchitect)) {
			told = append(told, "publish on "+published.topic+": "+published.message)
		}
	}
	var notices int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where kind = $1`, string(record.OutboxKindControllerNotice)).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if len(told) != 0 || notices != 0 {
		t.Fatalf("%s the controller (session %s, claim %s) got %q and has %d controller notices queued, want no copy and no reminder of any wait",
			when, r.controller, token, told, notices)
	}
}

func (r *cwRig) podStaysUp(t *testing.T, a *cwArchitect, when string) {
	t.Helper()
	if pod, read := r.rt.IssuePod(a.issue); !read || pod != a.pod {
		t.Fatalf("%s the runtime reads the pod of %s as %q (read %t), want its pod %s still live", when, a.issue, pod, read, a.pod)
	}
	for _, call := range r.rt.Calls() {
		switch {
		case (call.Method == "Stop" || call.Method == "Resume") && call.Locator.Claim == a.token,
			call.Method == "Stop" && call.Spec.Claim == a.token,
			call.Method == "Release" && call.Released.Claim == a.token,
			(call.Method == "EndIssuePod" || call.Method == "ReplaceIssuePod" || call.Method == "ReplacePod") && (call.Issue == a.issue || call.Pod.Claim == a.token):
			t.Fatalf("%s the runtime was asked %s for %s's architect (%+v), want its pod and session left running", when, call.Method, a.issue, call)
		}
	}
	if spawns := r.spawnsOf(a.token); spawns != 1 {
		t.Fatalf("%s %s's architect was started %d times, want the one start of its session", when, a.issue, spawns)
	}
	if _, found, err := r.rt.FindTaskProcess(r.ctx, a.token, a.generation); err != nil || !found {
		t.Fatalf("%s the runtime finds no live process of %s's architect at generation %d (%v), want it running", when, a.issue, a.generation, err)
	}
	launch, found, err := r.st.LatestTaskLaunch(r.ctx, a.issue, "@plan", a.launch.Attempt)
	if err != nil {
		t.Fatal(err)
	}
	if !found || launch.EndedAt != nil || launch.Session != a.session || launch.ProcessGeneration != a.generation {
		t.Fatalf("%s the saved @plan launch of %s is %+v (found %t), want it held open by %s at generation %d", when, a.issue, launch, found, a.session, a.generation)
	}
	if held := r.machine(t, a.token).Claim(); held.Session != a.session || !supervise.SaidReady(held.State) {
		t.Fatalf("%s the architect claim of %s is %s on %q, want it live on %s", when, a.issue, held.State, held.Session, a.session)
	}
}

func (r *cwRig) spawnsOf(token claim.Token) int {
	var spawns int
	for _, call := range r.rt.CallsOf("Spawn") {
		if call.Spec.Claim == token {
			spawns++
		}
	}
	return spawns
}

func (r *cwRig) checkStands(t *testing.T, a *cwArchitect) doneByChecksAnswer {
	t.Helper()
	var read struct {
		Checks []json.RawMessage `json:"checks"`
	}
	dispatchCall(t, r.board.base, http.MethodGet, "/api/v1/issues/"+a.issue+"/results", nil, &read)
	for _, raw := range read.Checks {
		var block struct {
			BlockID string `json:"block_id"`
			When    string `json:"when"`
		}
		if err := json.Unmarshal(raw, &block); err != nil {
			t.Fatal(err)
		}
		if block.BlockID != a.check {
			continue
		}
		var answer doneByChecksAnswer
		if err := json.Unmarshal(raw, &answer); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &answer.raw); err != nil {
			t.Fatal(err)
		}
		return answer
	}
	t.Fatalf("the results of %s hold no check %s", a.issue, a.check)
	return doneByChecksAnswer{}
}

func (r *cwRig) issueStatus(t *testing.T, issue string) string {
	t.Helper()
	var read scratchIssue
	dispatchCall(t, r.board.base, http.MethodGet, "/api/v1/issues/"+issue, nil, &read)
	return read.Status
}

func (r *cwRig) stillOpenForItsCheck(t *testing.T, a *cwArchitect, when string) {
	t.Helper()
	if stands := r.checkStands(t, a); stands.PassStands.Answer != "no" || stands.PassStands.Reason != "no_result" {
		t.Fatalf("%s the after-merge check %s of %s stands %s, want no pass for want of a result", when, a.check, a.issue, stands)
	}
	state, err := r.client.ReadCloseState(r.ctx, a.issue)
	if err != nil {
		t.Fatal(err)
	}
	if state.State != "open" || r.issueStatus(t, a.issue) != "in_progress" {
		t.Fatalf("%s Dispatch shows %s as %+v with status %s, want it open and in progress while its after-merge check has no pass",
			when, a.issue, state, r.issueStatus(t, a.issue))
	}
	if !slices.ContainsFunc(state.Blockers, func(blocker dispatch.CloseBlocker) bool {
		return slices.ContainsFunc(blocker.Checks, func(check dispatch.CloseCheck) bool { return check.Check == a.check })
	}) {
		t.Fatalf("%s the close basis of %s is %+v, want it to name the missing result of %s", when, a.issue, state.Blockers, a.check)
	}
}

func (r *cwRig) architectCloses(t *testing.T, a *cwArchitect) (int, scratchIssue, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(a.session, "LEGION", false, keyThumbprint(t, key))
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	status, answer := dispatchAnswerWithClient(t, client, r.board.base, http.MethodPatch, "/api/v1/issues/"+a.issue,
		map[string]any{"status": "done", "expected_sequence": scratchIssueOf(t, r.board.base, a.issue).LastSeq}, func(request *http.Request) {
			request.Header.Set("Authorization", "DPoP "+token)
		})
	var closed scratchIssue
	_ = json.Unmarshal(answer, &closed)
	return status, closed, answer
}

func (r *cwRig) verifiedClose(t *testing.T, issue string) (dispatch.CloseRecord, error) {
	t.Helper()
	state, err := r.client.ReadCloseState(r.ctx, issue)
	if err != nil {
		t.Fatal(err)
	}
	return r.closes.request(r.ctx, issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: state.Revision})
}

func TestTwoMergedIssuesWaitForTheirAfterMergeChecksOnScratchDispatch(t *testing.T) {
	t.Parallel()
	declared := time.Now().UTC().Truncate(time.Microsecond)
	period := time.Hour
	deadline := declared.Add(period)
	r := newCwRig(t, declared)
	m := &cwArchitect{name: "ledger", check: "ledger-smoke", pull: 42, merge: fmt.Sprintf("%040x", 1000)}
	n := &cwArchitect{name: "invoice", check: "invoice-smoke", pull: 43, merge: fmt.Sprintf("%040x", 1001)}
	both := []*cwArchitect{m, n}
	r.openIssues(m, n)
	r.startDaemonSide(m, n)
	r.deliverTheirWork(m, n)

	step := func(name string, run func(t *testing.T)) {
		if !t.Run(name, run) {
			t.FailNow()
		}
	}

	step("dispatch reads each issue open with its own protected merge", func(t *testing.T) {
		for _, a := range both {
			snapshot := r.snapshot(t, a.issue)
			if !snapshot.Open || snapshot.Status != "in_progress" {
				t.Fatalf("Dispatch reads %s open=%t status %s, want the merged issue still open", a.issue, snapshot.Open, snapshot.Status)
			}
			if !slices.ContainsFunc(snapshot.PullRequests, func(p dispatch.WorkflowPull) bool {
				return p.Number == a.pull && p.State == "merged" && p.Merge == a.merge && p.Protected && strings.EqualFold(p.Repository, liveRepo)
			}) {
				t.Fatalf("Dispatch reads the pulls of %s as %+v, want #%d merged into the protected base at %s", a.issue, snapshot.PullRequests, a.pull, a.merge)
			}
		}
	})

	step("each after-merge check has no result before the waits", func(t *testing.T) {
		for _, a := range both {
			r.stillOpenForItsCheck(t, a, "before the waits")
		}
	})

	step("only an architect starts on each issue and no after-merge tester is planned", func(t *testing.T) {
		for _, call := range r.rt.CallsOf("Spawn") {
			if !slices.ContainsFunc(both, func(a *cwArchitect) bool { return a.token == call.Spec.Claim }) {
				t.Fatalf("the runtime started %s, want only the two architects", call.Spec.Claim)
			}
		}
		tester := taskgraph.Role{}
		for _, role := range r.defaults {
			if role.Name == string(claim.RoleTester) {
				tester = role
			}
		}
		if tester.Name == "" {
			t.Fatalf("the project's default roles are %+v, want a tester among them, so that the daemon's read could plan one", r.defaults)
		}
		for _, a := range both {
			if spawns := r.spawnsOf(a.token); spawns != 1 {
				t.Fatalf("%s's architect was started %d times, want once", a.issue, spawns)
			}
			snapshot := r.snapshot(t, a.issue)
			if snapshot.Plan == nil || len(snapshot.Plan.Tasks) == 0 {
				t.Fatalf("Dispatch reads the plan of %s as %+v, want the selected task plan that delivered its merge", a.issue, snapshot.Plan)
			}
			t.Logf("the plan of %s: %s", a.issue, cwShow(snapshot))
			isTester := func(role, kind string) bool { return role == tester.Name || kind != "" && kind == tester.Type }
			for _, task := range snapshot.Plan.Tasks {
				if isTester(task.Role, task.Type) {
					t.Fatalf("the plan of %s holds the task %+v, want no tester after the merge", a.issue, task)
				}
			}
			for _, slot := range snapshot.Tasks {
				if isTester(slot.Role, "") {
					t.Fatalf("Dispatch holds the task %+v for %s, want no tester after the merge", slot, a.issue)
				}
			}
			for _, attempt := range snapshot.Attempts {
				if isTester(attempt.Definition.Role, attempt.Definition.Type) {
					t.Fatalf("Dispatch holds the attempt %+v for %s, want no tester after the merge", attempt, a.issue)
				}
			}
			if snapshot.PlanTask == nil || snapshot.PlanTask.Attempt != a.launch.Attempt || snapshot.PlanTask.TeamRun != a.take.TeamRun {
				t.Fatalf("Dispatch reads the @plan task of %s as %+v, want the architect's attempt %s", a.issue, snapshot.PlanTask, a.launch.Attempt)
			}
			launches, err := r.st.ActiveTaskLaunches(r.ctx, a.issue)
			if err != nil {
				t.Fatal(err)
			}
			if len(launches) != 1 || launches[0].Task != "@plan" || launches[0].Claim != a.token || launches[0].Session != a.session {
				t.Fatalf("the daemon saved the launches %+v for %s, want the architect's one @plan launch", launches, a.issue)
			}
		}
	})

	step("each architect declares its wait through the daemon", func(t *testing.T) {
		for _, a := range both {
			r.declare(t, a, deadline)
			w := a.wait
			if !w.Current || w.EndedAt != nil || w.Session != a.session || w.Task != "@plan" || w.Attempt != a.launch.Attempt ||
				w.Launch != 1 || w.WaitingOn != a.waitingOn || !w.WakeAt.Equal(deadline) {
				t.Fatalf("Dispatch holds the wait of %s's architect as %+v, want the current wait of session %s, attempt %s launch 1, until %s",
					a.issue, w, a.session, a.launch.Attempt, deadline)
			}
			r.handle(t, a.token, supervise.StreamTurnEnd{Claim: a.token, Generation: a.generation})
			r.fullRead(t, a, "after the declaration")
			if rows, due := r.deadlineRows(t, a); rows != 1 || due == nil || !due.Equal(deadline) {
				t.Fatalf("the wait %s of %s has %d deadline rows due %v, want one due at its own deadline %s", a.wait.ID, a.issue, rows, due, deadline)
			}
		}
	})

	step("nothing is sent before the deadline", func(t *testing.T) {
		r.at(deadline.Add(-time.Minute))
		r.fullReads(t, "a minute before the deadline", both...)
		r.sweep(t)
		if sent := r.messages(); len(sent) != 0 {
			t.Fatalf("a minute before the deadline the daemon sent %+v, want nothing", sent)
		}
		for _, a := range both {
			if w := r.waitOf(t, a, a.wait.ID); !w.Current || w.EndedAt != nil {
				t.Fatalf("a minute before the deadline Dispatch shows the wait of %s as %+v, want it standing", a.issue, w)
			}
		}
	})

	step("at the deadline each architect alone is woken", func(t *testing.T) {
		r.at(deadline)
		r.fullReads(t, "at the deadline", both...)
		r.sweep(t)
		for _, a := range both {
			r.wokenAtItsDeadline(t, a, "at the deadline")
		}
		for _, msg := range r.messages() {
			if msg.Target != m.session && msg.Target != n.session {
				t.Fatalf("at the deadline the daemon sent %+v, want messages to the two waiting architects only", msg)
			}
		}
		r.controllerToldNothing(t, "at the deadline")
		r.podStaysUp(t, m, "at the deadline")
		r.stillOpenForItsCheck(t, m, "at the deadline")
	})

	step("a pass on the merge of the second issue is recorded after the deadline and its architect closes it", func(t *testing.T) {
		r.at(deadline.Add(10 * time.Minute))
		status, answer := dispatchAnswerWith(t, r.board.base, http.MethodPost, "/api/v1/issues/"+n.issue+"/results", map[string]any{
			"actor": map[string]string{"kind": "session", "id": n.session}, "check": n.check, "verdict": "pass", "commit": n.merge,
			"surface": "cli", "run": "go test ./internal/invoice/", "observed": "the invoice smoke run passed on the merged build",
			"negative_control": "an invoice build with the rounding change reverted fails the smoke run",
		}, bearing(r.board.token))
		if status != http.StatusCreated {
			t.Fatalf("record the pass of %s on %s at %s = %d %s, want 201", n.check, n.issue, n.merge, status, answer)
		}
		testwait.Eventually(t, "the pass of "+n.check+" to stand on "+n.merge, func() bool {
			return r.checkStands(t, n).PassStands.Answer == "yes"
		})
		r.fullReads(t, "after the pass", n, m)
		status, closed, answer := r.architectCloses(t, n)
		if status != http.StatusOK || closed.Status != "done" {
			t.Fatalf("the close that %s's architect session %s asked for = HTTP %d %s, want it done on its passing check", n.issue, n.session, status, answer)
		}
		if got := r.issueStatus(t, n.issue); got != "done" {
			t.Fatalf("after its architect's close Dispatch shows %s as %s, want done", n.issue, got)
		}
		r.stillOpenForItsCheck(t, m, "after the close of the other issue")
		held, err := r.client.ReadCloseState(r.ctx, n.issue)
		if err != nil {
			t.Fatal(err)
		}
		seq, queued, toldBefore, askedBefore := scratchIssueOf(t, r.board.base, n.issue).LastSeq, r.noticeRows(t, n.issue), len(r.closeRefusedTo(n)), len(r.asksOf(n.issue))
		before := len(r.messages())
		r.sweep(t)
		for _, msg := range r.messages()[before:] {
			t.Logf("after the pass the daemon sent %+v", msg)
		}
		state, err := r.client.ReadCloseState(r.ctx, n.issue)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("around the daemon's sweep %s's close state went from %+v to %+v, and the daemon asked %v", n.issue, held, state, r.asksOf(n.issue)[askedBefore:])
		if got := scratchIssueOf(t, r.board.base, n.issue); got.Status != "done" || got.LastSeq != seq || state.State != "closed" || state.State != held.State ||
			state.Disposition != held.Disposition || state.Revision != held.Revision {
			t.Fatalf("after the daemon's sweep Dispatch shows %s as %s at revision %d with the close state %+v, want it left done at revision %d as its architect closed it (%+v)",
				n.issue, got.Status, got.LastSeq, state, seq, held)
		}
		for _, ask := range r.asksOf(n.issue)[askedBefore:] {
			if strings.HasPrefix(ask.answer, "CLOSE_") {
				t.Fatalf("the daemon's queued close of %s after its architect closed it was answered %s, want no refusal", n.issue, ask.answer)
			}
		}
		for id, kind := range r.noticeRows(t, n.issue) {
			if _, held := queued[id]; !held {
				t.Fatalf("the daemon's sweep after the close of %s queued the notice %d (%s), want none", n.issue, id, kind)
			}
		}
		if told := r.closeRefusedTo(n)[toldBefore:]; len(told) > len(queued) {
			t.Fatalf("the daemon's sweep after the close of %s told its architect %d close-refusals, want none beyond the %d queued before the close",
				n.issue, len(told), len(queued))
		} else if len(told) != 0 {
			t.Logf("the sweep after the close of %s delivered %d close-refusals queued before it; %s holds this gap", n.issue, len(told), cwCloseRefusedGap)
		}
		r.stillOpenForItsCheck(t, m, "after the sweep that followed the close of the other issue")
	})

	for _, later := range []time.Duration{2 * period, 3 * period} {
		step(fmt.Sprintf("no reminder and no controller copy at %s", later), func(t *testing.T) {
			r.at(declared.Add(later))
			r.fullReads(t, fmt.Sprintf("at %s after the declaration", later), both...)
			r.sweep(t)
			r.wokenAtItsDeadline(t, m, fmt.Sprintf("at %s after the declaration", later))
			if got := len(r.deadlineMessages(n)); got != 1 {
				t.Fatalf("at %s after the declaration the deadline of %s has made %d messages, want its one", later, n.issue, got)
			}
			for _, msg := range r.messages() {
				if msg.Target == m.session && msg.IdempotencyKey != "legion-task-wait/"+m.wait.ID {
					t.Fatalf("at %s after the declaration %s's architect got %+v, want no reminder after its one deadline message", later, m.issue, msg)
				}
			}
			if rows := r.waitRows(t, m.issue); len(rows) != 0 {
				t.Fatalf("at %s after the declaration the outbox holds %v, want no wait, deadline or controller-message row for %s", later, rows, m.issue)
			}
			r.controllerToldNothing(t, fmt.Sprintf("at %s after the declaration", later))
			told := r.closeRefusedTo(m)
			t.Logf("at %s after the declaration %s's architect has had %d close-refusals, at %v; %s holds this gap", later, m.issue, len(told), told, cwCloseRefusedGap)
			r.podStaysUp(t, m, fmt.Sprintf("at %s after the declaration", later))
			r.stillOpenForItsCheck(t, m, fmt.Sprintf("at %s after the declaration", later))
		})
	}

	step("the unpassed issue is refused its close and the passed one stays done", func(t *testing.T) {
		r.fullReads(t, "before the closes", both...)
		r.sweep(t)
		if status := r.issueStatus(t, n.issue); status != "done" {
			t.Fatalf("after the daemon's reads and sweeps Dispatch shows %s as %s, want it still done", n.issue, status)
		}
		refused, err := r.verifiedClose(t, m.issue)
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) || refusal.Code != "CLOSE_CHECK_PENDING" || !strings.Contains(refusal.Error(), m.check) {
			t.Fatalf("the close asked for %s = %+v, %v, want CLOSE_CHECK_PENDING naming its check %s", m.issue, refused, err, m.check)
		}
		status, answer := dispatchAnswerWith(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+m.issue,
			map[string]any{"status": "done"}, signedInAsThePerson)
		if status == http.StatusOK || r.issueStatus(t, m.issue) == "done" {
			t.Fatalf("Dispatch took the close of %s (HTTP %d %s), want it to keep the issue open while its after-merge check has no pass", m.issue, status, answer)
		}
		if status != http.StatusConflict || !strings.Contains(string(answer), m.check+" (no, no_result)") {
			t.Fatalf("Dispatch refused the close of %s with HTTP %d %s, want 409 naming the missing result of %s", m.issue, status, answer, m.check)
		}
		r.stillOpenForItsCheck(t, m, "after both closes were asked for")
		r.podStaysUp(t, m, "after both closes were asked for")
		told := r.closeRefusedTo(m)
		t.Logf("in all %s's architect had %d close-refusals, at %v, and the daemon asked %d times to close it; %s holds this gap",
			m.issue, len(told), told, len(r.asksOf(m.issue)), cwCloseRefusedGap)
	})
}

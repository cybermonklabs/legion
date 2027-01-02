package daemon

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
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

type cpwRig struct {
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

	mu   sync.Mutex
	now  time.Time
	sent []notify.Message
}

type cpwArchitect struct {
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
}

func newCpwRig(t *testing.T, start time.Time) *cpwRig {
	t.Helper()
	r := &cpwRig{t: t, ctx: t.Context(), now: start, controller: "ses-cpw-project-controller", roles: &outboxPublisher{}, records: record.NewStore()}
	r.github = newDoneByChecksGitHub(t)
	r.board = startScratchDispatchOn(t, scratchDispatchOptions{github: r.github.url})
	r.client = dispatch.New(r.board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	r.pool = isolatedOutboxPool(t)
	registerProjectControllerAs(t, r.pool.Config().ConnString(), "LEGION", r.controller)
	r.roles.holds(string(claim.ControllerToken("legion")), r.controller)
	return r
}

func (r *cpwRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *cpwRig) at(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = now
}

func (r *cpwRig) messages() []notify.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent)
}

func (r *cpwRig) openIssues(architects ...*cpwArchitect) {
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
	var merges []scratchProtectedMerge
	for _, a := range architects {
		setDispatchStatus(t, r.board.base, a.issue, "in_progress")
		a.head = fmt.Sprintf("%040x", a.pull)
		r.github.open(a.pull, claim.IssueBranch(a.issue), a.head)
		r.github.merge(a.pull, a.merge)
		merges = append(merges, scratchProtectedMerge{issue: a.issue, commit: a.merge})
	}
	recordScratchProtectedMerges(t, r.board.database, merges...)
	fixture := &personHandoverRig{t: t, baseURL: r.board.base}
	for _, a := range architects {
		document := fixture.uploadDocument(a.issue, "verification.md",
			":::check{#"+a.check+" when=\"after_merge\"}\nRun the "+a.name+" smoke run against the build of the protected merge.\n:::\n")
		fixture.approve(document)
	}
}

func (r *cpwRig) startDaemonSide(architects ...*cpwArchitect) {
	t := r.t
	t.Helper()
	var keys []string
	for _, a := range architects {
		keys = append(keys, a.issue)
	}
	r.closes = scratchCloses(t, r.board.base)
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
	r.work = &workflowRuntime{pool: r.pool, bootStore: r.st, records: r.records, dispatch: r.client, dispatchProject: "LEGION",
		projectID: "legion", log: quietLogger(), now: r.clock, githubAPI: r.github.url, requestClose: r.closes.request,
		closeState: r.client.ReadCloseState}
	r.work.outboxWake.Store(r.runner)
	r.sup.deps.StepStands = r.work.stepStands
	r.sup.deps.RootHears = r.work.rootHears
	r.sup.deps.RootTask = r.work.rootTask
	r.sup.OnDurableState(r.work.claimDurableState)
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Clock: r.clock}, quietLogger(), workflowtest.Core)
	handlers := []intake.Handler{engine, admit.New(r.records, engine, 4, "LEGION", quietLogger())}
	r.api = api.NewServer("127.0.0.1", 8437, api.Options{Handlers: handlers,
		Supervisor: r.sup, BootTokens: api.NewBootTokens(r.st), Project: "legion", DispatchProject: "LEGION", Controller: r.st,
		Trees: r.st, Releaser: r.rt, Pool: r.pool, Record: r.records, Dispatch: r.client, Log: quietLogger(), Now: r.clock,
	}).Handler
}

func (r *cpwRig) call(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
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

func (r *cpwRig) machine(t *testing.T, token claim.Token) *supervise.Machine {
	t.Helper()
	machine, found := r.sup.Machine(token)
	if !found {
		t.Fatalf("the supervisor holds no claim %s", token)
	}
	return machine
}

func (r *cpwRig) handle(t *testing.T, token claim.Token, ev supervise.Event) {
	t.Helper()
	machine := r.machine(t, token)
	if err := machine.Handle(r.ctx, ev); err != nil {
		t.Fatalf("handle %T for %s: %v", ev, token, err)
	}
	testwait.Returns(t, string(token)+"'s machine's decisions in flight to end", machine.Wait)
}

func (r *cpwRig) startArchitect(t *testing.T, a *cpwArchitect) {
	t.Helper()
	a.token = mustClaimToken(t, a.issue, claim.RoleArchitect)
	a.session = "ses-cpw-architect-" + a.name
	a.pod = "pod-cpw-" + a.name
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

func (r *cpwRig) snapshot(t *testing.T, issue string) dispatch.WorkflowSnapshot {
	t.Helper()
	snapshot, err := r.client.WorkflowSnapshot(r.ctx, issue)
	if err != nil {
		t.Fatalf("read the workflow of %s: %v", issue, err)
	}
	return snapshot
}

func (r *cpwRig) reconcile(t *testing.T, a *cpwArchitect) {
	t.Helper()
	if err := r.work.scheduleTaskWaits(r.ctx, r.snapshot(t, a.issue), a.take.TeamRun); err != nil {
		t.Fatalf("read the waits of %s again: %v", a.issue, err)
	}
}

func (r *cpwRig) sweep(t *testing.T) {
	t.Helper()
	if err := r.runner.RunOnce(r.ctx); err != nil {
		t.Fatalf("sweep the due outbox rows: %v", err)
	}
}

func (r *cpwRig) declare(t *testing.T, a *cpwArchitect, deadline time.Time) {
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

func (r *cpwRig) waitOf(t *testing.T, a *cpwArchitect, id string) report.TaskWait {
	t.Helper()
	for _, wait := range r.snapshot(t, a.issue).TaskWaits() {
		if wait.ID == id {
			return wait
		}
	}
	t.Fatalf("the workflow of %s in Dispatch holds no wait %s", a.issue, id)
	return report.TaskWait{}
}

func (r *cpwRig) deadlineRows(t *testing.T, a *cpwArchitect) (int, *time.Time) {
	t.Helper()
	var rows int
	var due *time.Time
	if err := r.pool.QueryRow(r.ctx, `select count(*), max(next_at) from outbox
		where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, a.issue, a.wait.ID).Scan(&rows, &due); err != nil {
		t.Fatal(err)
	}
	return rows, due
}

func (r *cpwRig) waitRows(t *testing.T, issue string) int {
	t.Helper()
	var rows int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'wait_due'`, issue).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func (r *cpwRig) otherRows(t *testing.T, issue string) []string {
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

func (r *cpwRig) deadlineMessages(a *cpwArchitect) []notify.Message {
	var found []notify.Message
	for _, msg := range r.messages() {
		if msg.IdempotencyKey == "legion-task-wait/"+a.wait.ID || strings.Contains(msg.Text, a.wait.ID) {
			found = append(found, msg)
		}
	}
	return found
}

func (r *cpwRig) wokenAtItsDeadline(t *testing.T, a *cpwArchitect, when string) {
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

func (r *cpwRig) controllerToldNothing(t *testing.T, when string) {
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
		told = append(told, "publish on "+published.topic+": "+published.message)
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

func (r *cpwRig) podStaysUp(t *testing.T, a *cpwArchitect, when string) {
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

func (r *cpwRig) spawnsOf(token claim.Token) int {
	var spawns int
	for _, call := range r.rt.CallsOf("Spawn") {
		if call.Spec.Claim == token {
			spawns++
		}
	}
	return spawns
}

func (r *cpwRig) checkStands(t *testing.T, a *cpwArchitect) doneByChecksAnswer {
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

func (r *cpwRig) issueStatus(t *testing.T, issue string) string {
	t.Helper()
	var read scratchIssue
	dispatchCall(t, r.board.base, http.MethodGet, "/api/v1/issues/"+issue, nil, &read)
	return read.Status
}

func (r *cpwRig) stillOpenForItsCheck(t *testing.T, a *cpwArchitect, when string) {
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
}

func (r *cpwRig) verifiedClose(t *testing.T, issue string) (dispatch.CloseRecord, error) {
	t.Helper()
	state, err := r.client.ReadCloseState(r.ctx, issue)
	if err != nil {
		t.Fatal(err)
	}
	return r.closes.request(r.ctx, issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: state.Revision})
}

func TestAnAfterMergePassWakesTheArchitectThatWaitsForIt(t *testing.T) {
	t.Parallel()
	declared := time.Now().UTC().Truncate(time.Microsecond)
	period := time.Hour
	deadline := declared.Add(period)
	r := newCpwRig(t, declared)
	n := &cpwArchitect{name: "invoice", check: "invoice-smoke", pull: 42, merge: fmt.Sprintf("%040x", 1000)}
	r.openIssues(n)
	r.startDaemonSide(n)
	r.startArchitect(t, n)
	r.declare(t, n, deadline)
	r.handle(t, n.token, supervise.StreamTurnEnd{Claim: n.token, Generation: n.generation})
	r.reconcile(t, n)
	r.at(deadline)
	r.sweep(t)
	r.wokenAtItsDeadline(t, n, "at the first deadline")
	first := n.wait

	r.declare(t, n, declared.Add(2*period))
	second := n.wait
	if second.ID == first.ID || !second.Current {
		t.Fatalf("the second wait of %s's architect reads %+v, want a new current wait after the first %s ended", n.issue, second, first.ID)
	}
	r.reconcile(t, n)
	before := len(r.messages())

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
	r.reconcile(t, n)
	r.sweep(t)

	var woken []notify.Message
	for _, msg := range r.messages()[before:] {
		if msg.Target == n.session && msg.IdempotencyKey != "legion-task-wait/"+first.ID && msg.IdempotencyKey != "legion-task-wait/"+second.ID {
			woken = append(woken, msg)
		}
	}
	if len(woken) == 0 {
		t.Fatalf("after the pass of %s on %s the daemon sent the waiting architect %s nothing beyond its deadline messages (all sent: %+v), want a wake that its check passed",
			n.check, n.issue, n.session, r.messages())
	}
	if ended := r.waitOf(t, n, second.ID); ended.Current || ended.EndedAt == nil || ended.EndReason != report.WaitEndMatched {
		t.Fatalf("after the pass of %s Dispatch reads the wait %s of %s's architect as %+v, want it ended because what it waited for came", n.check, second.ID, n.issue, ended)
	}
}

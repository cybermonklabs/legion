package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const standingWaitReason = "the shared check result"

type standingWaitRig struct {
	t           *testing.T
	ctx         context.Context
	clock       *hourClock
	board       *scratchDispatch
	cfg         config.Config
	client      *dispatch.HTTPClient
	rt          *fake.Runtime
	built       *built
	o           overrides
	d           *daemon
	apply       func(context.Context, string, string, intake.Fact) (intake.Result, error)
	issue       string
	generation  uint64
	legion      string
	sent        chan listenerwire.SendRequest
	dispatchLog *syncBuffer
	earlierLogs strings.Builder
}

type standingWorker struct {
	task    string
	request api.WaitRequest
	launch  store.SavedTaskLaunch
	shim    *shim
	prompt  shimwire.Prompt
}

type standingRetained struct {
	id     string
	claim  claim.Token
	task   string
	run    record.Run
	wakeAt time.Time
	at     time.Time
}

func newStandingWaitRig(t *testing.T) *standingWaitRig {
	t.Helper()
	ctx := t.Context()
	r := &standingWaitRig{t: t, ctx: ctx, clock: new(hourClock), sent: make(chan listenerwire.SendRequest, 32), dispatchLog: &syncBuffer{}}
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	r.board = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github, log: r.dispatchLog})
	r.cfg = workflowConfigOn(t, natsURL, func(*testing.T, string) string { return r.board.base })
	r.cfg.AdmissionCap = 1
	r.cfg.Gates.Design = config.DesignGateOff.Steps()
	listener := newNoticeListener()
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/send" {
			var message listenerwire.SendRequest
			if err := json.NewDecoder(req.Body).Decode(&message); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			select {
			case r.sent <- message:
			default:
				t.Errorf("a message to %s found no room in the capture: %+v", message.TargetSession, message)
			}
			_, _ = io.WriteString(w, `{}`)
			return
		}
		listener.ServeHTTP(w, req)
	}))
	t.Cleanup(envoy.Close)
	r.cfg.EnvoyURL = envoy.URL
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, r.board.base, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": r.cfg.Project, "name": "Standing waits"}, nil)
	dispatchCall(t, r.board.base, http.MethodPatch, "/api/v2/projects/"+r.cfg.Project,
		map[string]string{"default_repository": "acme/widgets"}, nil)
	var issue scratchIssue
	dispatchCall(t, r.board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": r.cfg.Project, "title": "Run two independent checks", "labels": []string{"legion"}}, &issue)
	r.issue = issue.Key
	r.client = typedPlanDispatchClient(t, r.cfg)
	var tasks []dispatch.WorkflowTask
	for _, id := range []string{"a", "b"} {
		tasks = append(tasks, dispatch.WorkflowTask{ID: id, Role: "tester", Type: "testing", Agent: "tester-" + id,
			Needs: []string{}, Merges: new(false)})
	}
	if _, err := r.client.PutTaskPlan(ctx, r.issue, workflow.PlanID(r.issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil {
		t.Fatal(err)
	}
	r.rt = fake.NewRuntime()
	r.rt.InPod = true
	r.built = &built{}
	r.o = fakeRuntime(r.rt, r.built)
	r.o.githubAPI, r.o.workflowTokens = github, &workflowTokenRecorder{}
	r.o.outboxSweep = 100 * time.Millisecond
	r.o.outboxNow = r.clock.Now
	r.o.supervising = func(_ *supervisor, facts func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.apply = facts
	}
	r.d = startDaemon(t, r.cfg, r.o)
	setDispatchStatus(t, r.board.base, r.issue, "todo")
	testwait.Eventually(t, "the issue to receive its admission slot", func() bool {
		var generation uint64
		err := store.TransactWith(ctx, r.built.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select i.generation from issues i join slots s on s.issue = i.key where i.key = $1`,
				r.issue).Scan(&generation)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		r.generation = generation
		return true
	})
	return r
}

func (r *standingWaitRig) slotOf(id string) dispatch.WorkflowTaskSlot {
	r.t.Helper()
	snapshot, err := r.client.WorkflowSnapshot(r.ctx, r.issue)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, slot := range snapshot.Tasks {
		if slot.ID == id {
			return slot
		}
	}
	r.t.Fatalf("Dispatch workflow for %s has no task %s", r.issue, id)
	return dispatch.WorkflowTaskSlot{}
}

func (r *standingWaitRig) startWork(id string) standingWorker {
	r.t.Helper()
	var saved store.SavedTaskLaunch
	testwait.Eventually(r.t, "the daemon to start task "+id, func() bool {
		slot := r.slotOf(id)
		if slot.Attempt == "" {
			return false
		}
		launch, found, err := r.built.store.LatestTaskLaunch(r.ctx, r.issue, slot.Key, slot.Attempt)
		if err != nil {
			r.t.Fatal(err)
		}
		if !found || launch.ProcessGeneration == 0 {
			return false
		}
		saved = launch
		return slices.ContainsFunc(r.rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == saved.Claim })
	})
	return r.attach(id, saved)
}

// connect dials the worker stream for the process of the launch, registers its session and reports it
// ready.
func (r *standingWaitRig) connect(id string, saved store.SavedTaskLaunch) standingWorker {
	r.t.Helper()
	return r.connectAs(id, saved, "ses_"+string(saved.Claim))
}

// connectAs connects the process of the launch as connect does, in the named session.
func (r *standingWaitRig) connectAs(id string, saved store.SavedTaskLaunch, session string) standingWorker {
	r.t.Helper()
	token := saved.Claim
	launch := lastLaunch(r.t, r.rt, token)
	sh := dialShim(r.t, r.built.address, launch.BootToken)
	_, secret := registerLaunchAs(r.t, r.d, launch, session)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: secret, Generation: launch.Generation,
	}, false)
	if status != http.StatusNoContent {
		r.t.Fatalf("ready %s = %d %s", token, status, body)
	}
	saved.Session = session
	return standingWorker{task: id, launch: saved, shim: sh, request: api.WaitRequest{ClaimToken: token, SessionID: session, Secret: secret}}
}

// work takes the first prompt the daemon sends the worker's process and starts the turn it asks for.
func (r *standingWaitRig) work(w standingWorker) standingWorker {
	r.t.Helper()
	w.prompt = w.shim.prompt()
	w.shim.send(shimwire.Response{ID: w.prompt.ID, Command: shimwire.TypePrompt, Success: true})
	w.shim.send(shimwire.AgentStart{DeliveryID: w.prompt.DeliveryID})
	testwait.Eventually(r.t, "the working claim of tester "+w.task, func() bool {
		worker, found, err := r.built.store.ReadClaim(r.ctx, w.request.ClaimToken)
		if err != nil {
			r.t.Fatal(err)
		}
		return found && worker.State == supervise.StateWorking
	})
	return w
}

func (r *standingWaitRig) attach(id string, saved store.SavedTaskLaunch) standingWorker {
	r.t.Helper()
	return r.work(r.connect(id, saved))
}

func (r *standingWaitRig) endTurn(w standingWorker) {
	r.t.Helper()
	w.shim.send(shimwire.AgentEnd{})
	w.shim.send(shimwire.PromptResult{ID: w.prompt.ID, AgentInvoked: true})
	testwait.Eventually(r.t, "the idle claim of tester "+w.task, func() bool {
		claim, found, err := r.built.store.ReadClaim(r.ctx, w.launch.Claim)
		return err == nil && found && claim.State == supervise.StateIdle
	})
}

func (r *standingWaitRig) declareNative(w standingWorker, wakeAt time.Time) api.WaitView {
	r.t.Helper()
	due := wakeAt.UTC().Truncate(time.Second)
	request := w.request
	request.WaitingOn, request.WakeAt = standingWaitReason, due.Format(time.RFC3339)
	sent := time.Now().UTC().Truncate(time.Microsecond)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", request, false)
	answered := time.Now().UTC()
	var declared api.WaitResponse
	if err := json.Unmarshal(body, &declared); status != http.StatusOK || err != nil || declared.Wait == nil {
		r.t.Fatalf("declare the native wait of task %s = %d %s (%v), want 200 with the wait", w.task, status, body, err)
	}
	var stored report.TaskWait
	for _, wait := range r.taskWaits() {
		if wait.ID == declared.Wait.ID {
			stored = wait
		}
	}
	if stored.ID == "" || !stored.Current || stored.EndedAt != nil || stored.Task != w.launch.Task || stored.Attempt != w.launch.Attempt ||
		stored.Launch != w.launch.Launch || stored.Session != w.request.SessionID || stored.WaitingOn != standingWaitReason ||
		!stored.WakeAt.Equal(due) || stored.DeclaredAt.Before(sent) || stored.DeclaredAt.After(answered) {
		r.t.Fatalf("Dispatch stores the native wait %s of task %s as %+v, want it standing on launch %d of attempt %s of task %s by session %s "+
			"with reason %q, declared between %s and %s and due %s, the deadline the declaration asked for", declared.Wait.ID, w.task, stored,
			w.launch.Launch, w.launch.Attempt, w.launch.Task, w.request.SessionID, standingWaitReason, sent.Format(time.RFC3339Nano),
			answered.Format(time.RFC3339Nano), due.Format(time.RFC3339))
	}
	want := api.WaitView{ID: stored.ID, Issue: r.issue, Claim: w.request.ClaimToken, Kind: "task", Task: w.launch.Task,
		TaskAttempt: w.launch.Attempt, TaskLaunch: w.launch.Launch, WaitingOn: standingWaitReason, WakeAt: due, DeclaredAt: stored.DeclaredAt.UTC()}
	if got := declared.Wait; got.Issue != want.Issue || got.Claim != want.Claim || got.Kind != want.Kind || got.Task != want.Task ||
		got.TaskAttempt != want.TaskAttempt || got.TaskLaunch != want.TaskLaunch || got.WaitingOn != want.WaitingOn ||
		!got.WakeAt.Equal(want.WakeAt) || !got.DeclaredAt.Equal(want.DeclaredAt) {
		r.t.Fatalf("the declaration of the native wait of task %s answers %+v, want %+v", w.task, *got, want)
	}
	return want
}

func (r *standingWaitRig) seedLegacyRuns(workers ...standingWorker) map[string]record.Run {
	r.t.Helper()
	records := record.NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runs := make(map[string]record.Run, len(workers))
	err := store.TransactScoped(r.ctx, r.built.store.Pool(), "seed the retained positional runs", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: r.issue, Generation: r.generation, Version: 1, ArtifactID: "retained-plan",
			Source: record.PlanSourceDefault, GivenBy: workers[0].request.ClaimToken, GivenAt: now}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		entries := make(map[string]record.RunEntry, len(workers))
		tokens := make(map[string]claim.Token, len(workers))
		for i, w := range workers {
			text := "Retained tester " + w.task + "."
			tasks = append(tasks, record.PlanTask{Issue: r.issue, Generation: r.generation, Task: w.task, PlanVersion: 1,
				BlockText: text, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
			steps = append(steps, record.PlanStep{Issue: r.issue, Generation: r.generation, Task: w.task, Position: 1, Role: "tester", Type: "testing"})
			entries[w.task] = record.RunEntry{Entry: int64(i + 1), Task: text}
			tokens[w.task] = w.request.ClaimToken
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps, entries, tokens); err != nil {
			return err
		}
		for _, w := range workers {
			run, found, err := records.RunOfClaim(ctx, tx, r.issue, r.generation, w.request.ClaimToken)
			if err != nil {
				return err
			}
			if !found || run.Mark != record.RunOpen {
				return fmt.Errorf("retained tester %s has no open positional run", w.task)
			}
			runs[w.task] = run
		}
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return runs
}

func (r *standingWaitRig) declareRetained(w standingWorker, run record.Run, id string, wakeAt time.Time) standingRetained {
	r.t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond)
	due := wakeAt.UTC().Truncate(time.Microsecond)
	result, err := r.apply(r.ctx, "api", "wait-declared:"+id, intake.WaitDeclared{
		Run: run.Ref, Claim: w.request.ClaimToken, Session: w.request.SessionID, ID: id,
		WaitingOn: standingWaitReason, WakeAt: due, At: at, TakenEntry: run.Entry.Entry,
	})
	if err != nil || result.Refusal != nil || result.Wait == nil {
		r.t.Fatalf("declare the retained wait %s of task %s: result %+v, error %v", id, w.task, result, err)
	}
	if stored := r.storedDeclaration(id); stored.ID != id || stored.EndedAt != nil || stored.WaitingOn != standingWaitReason ||
		!stored.WakeAt.Equal(due) || !stored.DeclaredAt.Equal(at) {
		r.t.Fatalf("the run of task %s stores the declaration %+v, want %s standing with reason %q, declared %s and due %s, as the test declared it",
			w.task, stored, id, standingWaitReason, at.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano))
	}
	return standingRetained{id: id, claim: w.request.ClaimToken, task: w.task, run: run, wakeAt: due, at: at}
}

// stageReceipt records the import receipt the daemon keeps once Dispatch accepted the import of the
// retained runs: the kept payload beside the legacy copy, then imported_at with Dispatch's receipt, as
// KeepTaskWorkflowImport and CompleteTaskWorkflowImport write them. A receipt without its payload is a
// state the daemon never writes, and every task reconcile of the issue fails to read it.
func (r *standingWaitRig) stageReceipt() string {
	r.t.Helper()
	var importID string
	if err := store.TransactScoped(r.ctx, r.built.store.Pool(), "stage the retained runs' import receipt", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `with staged as (select gen_random_uuid() as id)
			insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
			select $1::text, $2::text, staged.id, $3::bigint, '[]'::jsonb,
			       jsonb_build_object('runs', (select jsonb_agg(to_jsonb(s) order by s.task) from step_starts s
			           where s.issue = $1::text and s.generation = $3::bigint and s.declared_wait is not null)),
			       jsonb_build_object('import_id', staged.id, 'attempts', '[]'::jsonb,
			           'plan', jsonb_build_object('id', $4::text, 'generation', $3::bigint, 'source', 'default', 'tasks', '[]'::jsonb)),
			       jsonb_build_object('import_id', staged.id, 'plan_id', $4::text), now()
			from staged
			returning import_id::text`, r.issue, r.cfg.Project, int64(r.generation), workflow.PlanID(r.issue, 1)).Scan(&importID)
	}); err != nil {
		r.t.Fatal(err)
	}
	return importID
}

func (r *standingWaitRig) receipt() string {
	r.t.Helper()
	body, err := store.ReadOnly(r.ctx, r.built.store.Pool(), "read the import receipt", func(ctx context.Context, tx pgx.Tx) (string, error) {
		var body string
		err := tx.QueryRow(ctx, `select jsonb_build_object('import_id', import_id, 'tasks', tasks, 'legacy', legacy,
			'imported_at', imported_at, 'payload', payload, 'receipt', receipt)::text
			from task_workflow_imports where issue = $1`, r.issue).Scan(&body)
		return body, err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return body
}

func (r *standingWaitRig) storedWait(id string) string {
	r.t.Helper()
	body, err := store.ReadOnly(r.ctx, r.built.store.Pool(), "read a stored declaration", func(ctx context.Context, tx pgx.Tx) (string, error) {
		var body string
		err := tx.QueryRow(ctx, `select coalesce(string_agg(format('%s/%s/%s %s', task, (attempt).place, (attempt).starts, declared_wait::text), '; '), 'none')
			from step_starts where issue = $1 and declared_wait->>'id' = $2`, r.issue, id).Scan(&body)
		return body, err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return body
}

func (r *standingWaitRig) waitNews(w standingWorker, id string) bool {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait-news", api.WaitNewsRequest{
		ClaimToken: w.request.ClaimToken, SessionID: w.request.SessionID, Secret: w.request.Secret, WaitID: id,
	}, false)
	var answer api.WaitNewsResponse
	if err := json.Unmarshal(body, &answer); err != nil || status != http.StatusOK {
		r.t.Fatalf("wait news for %s = %d %s, error %v", id, status, body, err)
	}
	return answer.Ended
}

type standingRead struct {
	name  string
	waits []*api.WaitView
	body  string
}

func (r *standingWaitRig) readRecord(query string) standingRead {
	r.t.Helper()
	path := "/legion/v1/issues/" + r.issue + "/record" + query
	status, body := r.d.request(http.MethodGet, path, nil, true)
	if status != http.StatusOK {
		r.t.Fatalf("GET %s = %d %s", path, status, body)
	}
	var issue api.Issue
	if err := json.Unmarshal(body, &issue); err != nil {
		r.t.Fatalf("decode GET %s: %v; body %s", path, err, body)
	}
	return standingRead{name: "GET " + path, waits: issue.Waits, body: string(body)}
}

func (r *standingWaitRig) readState() standingRead {
	r.t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		r.t.Fatalf("GET /legion/v1/state = %d %s", status, body)
	}
	var state api.State
	if err := json.Unmarshal(body, &state); err != nil {
		r.t.Fatalf("decode the state: %v", err)
	}
	return standingRead{name: "GET /legion/v1/state", waits: state.Issues[r.issue].Waits, body: string(body)}
}

func (r *standingWaitRig) legionState(args ...string) idleRigCommand {
	r.t.Helper()
	if r.legion == "" {
		r.legion = buildLegion(r.t)
	}
	ran := legionRun(r.legion, slices.Concat([]string{"state", "--operator-token-file", r.cfg.OperatorTokenFile,
		"--port", strconv.Itoa(r.cfg.Port)}, args)...)
	if ran.err != nil || ran.code != 0 {
		r.t.Fatalf("legion state %s exited %d (%v); stderr %q", strings.Join(args, " "), ran.code, ran.err, ran.stderr)
	}
	return ran
}

func (r *standingWaitRig) readLegionJSON() standingRead {
	r.t.Helper()
	ran := r.legionState("--json")
	var state api.State
	if err := json.Unmarshal([]byte(ran.stdout), &state); err != nil {
		r.t.Fatalf("decode legion state --json: %v; stdout %q", err, ran.stdout)
	}
	return standingRead{name: "legion state --json", waits: state.Issues[r.issue].Waits, body: ran.stdout}
}

func (r *standingWaitRig) readLegionPlain() string {
	r.t.Helper()
	return r.legionState().stdout
}

func (r *standingWaitRig) structuredReads() []standingRead {
	r.t.Helper()
	return []standingRead{r.readRecord(""), r.readRecord("?view=retained-waits"), r.readState(), r.readLegionJSON()}
}

func waitOf(waits []*api.WaitView, id string) *api.WaitView {
	for _, wait := range waits {
		if wait != nil && wait.ID == id {
			return wait
		}
	}
	return nil
}

func waitIDs(waits []*api.WaitView) []string {
	var ids []string
	for _, wait := range waits {
		if wait != nil {
			ids = append(ids, wait.ID)
		}
	}
	return ids
}

func plainWaitLine(plain, id string) string {
	for line := range strings.SplitSeq(plain, "\n") {
		if strings.HasPrefix(line, "wait "+id+": ") {
			return line
		}
	}
	return ""
}

func (r *standingWaitRig) wantRetained(read standingRead, want standingRetained) {
	r.t.Helper()
	got := waitOf(read.waits, want.id)
	if got == nil {
		r.t.Fatalf("%s shows the waits %v, want the retained wait %s of task %s; stored %s; body %s",
			read.name, waitIDs(read.waits), want.id, want.task, r.storedWait(want.id), read.body)
	}
	if got.Issue != r.issue || got.Claim != want.claim || got.Kind != record.PlaceStep || got.Task != want.task ||
		got.Position != 1 || got.Attempt != want.run.Ref.Starts() || got.Generation != want.run.Ref.Generation() ||
		got.WaitingOn != standingWaitReason || !got.WakeAt.Equal(want.wakeAt) || !got.DeclaredAt.Equal(want.at) ||
		got.TaskAttempt != "" || got.TaskLaunch != 0 {
		r.t.Fatalf("%s shows the retained wait %+v, want claim %s, step 1 attempt %d of task %s at generation %d, no task attempt or launch, "+
			"reason %q, declared %s and deadline %s", read.name, *got, want.claim, want.run.Ref.Starts(), want.task,
			want.run.Ref.Generation(), standingWaitReason, want.at.Format(time.RFC3339Nano), want.wakeAt.Format(time.RFC3339Nano))
	}
}

func (r *standingWaitRig) wantNative(read standingRead, want api.WaitView, w standingWorker) {
	r.t.Helper()
	got := waitOf(read.waits, want.ID)
	if got == nil {
		r.t.Fatalf("%s shows the waits %v, want the native wait %s of task %s; body %s", read.name, waitIDs(read.waits), want.ID, w.task, read.body)
	}
	if got.Issue != r.issue || got.Claim != w.request.ClaimToken || got.Kind != "task" || got.Task != w.launch.Task ||
		got.TaskAttempt != w.launch.Attempt || got.TaskLaunch != w.launch.Launch || got.WaitingOn != standingWaitReason ||
		!got.WakeAt.Equal(want.WakeAt) || !got.DeclaredAt.Equal(want.DeclaredAt) {
		r.t.Fatalf("%s shows the native wait %+v, want claim %s, task %s attempt %s launch %d, reason %q, declared %s and deadline %s",
			read.name, *got, w.request.ClaimToken, w.launch.Task, w.launch.Attempt, w.launch.Launch, standingWaitReason,
			want.DeclaredAt.Format(time.RFC3339Nano), want.WakeAt.Format(time.RFC3339Nano))
	}
}

func (r *standingWaitRig) wantAbsent(read standingRead, id, why string) {
	r.t.Helper()
	if got := waitOf(read.waits, id); got != nil {
		r.t.Fatalf("%s shows the wait %+v, which %s; stored %s; receipt %s", read.name, *got, why, r.storedWait(id), r.receiptOrNone())
	}
}

func (r *standingWaitRig) receiptOrNone() string {
	body, err := store.ReadOnly(r.ctx, r.built.store.Pool(), "read the import receipt", func(ctx context.Context, tx pgx.Tx) (string, error) {
		var body string
		err := tx.QueryRow(ctx, `select coalesce((select legacy::text from task_workflow_imports where issue = $1), 'none')`, r.issue).Scan(&body)
		return body, err
	})
	if err != nil {
		return err.Error()
	}
	return body
}

func (r *standingWaitRig) wantPlainRetained(plain string, want standingRetained) {
	r.t.Helper()
	line := fmt.Sprintf("wait %s: %s task %s %s 1 attempt %d, claim %s; declared %s; wake %s; %s", want.id, r.issue, want.task,
		record.PlaceStep, want.run.Ref.Starts(), want.claim, want.at.Format(time.RFC3339Nano), want.wakeAt.Format(time.RFC3339Nano), standingWaitReason)
	if got := plainWaitLine(plain, want.id); got != line {
		r.t.Fatalf("legion state prints %q for the retained wait %s, want %q; all:\n%s", got, want.id, line, plain)
	}
}

func (r *standingWaitRig) wantPlainNative(plain string, want api.WaitView, w standingWorker) {
	r.t.Helper()
	line := fmt.Sprintf("wait %s: %s task %s attempt %s launch %d, claim %s; declared %s; wake %s; %s", want.ID, r.issue, w.launch.Task,
		w.launch.Attempt, w.launch.Launch, w.request.ClaimToken, want.DeclaredAt.UTC().Format(time.RFC3339Nano),
		want.WakeAt.UTC().Format(time.RFC3339Nano), standingWaitReason)
	if got := plainWaitLine(plain, want.ID); got != line {
		r.t.Fatalf("legion state prints %q for the native wait %s, want %q; all:\n%s", got, want.ID, line, plain)
	}
}

func (r *standingWaitRig) wantPlainAbsent(plain, id, why string) {
	r.t.Helper()
	if line := plainWaitLine(plain, id); line != "" {
		r.t.Fatalf("legion state prints %q, a wait that %s; stored %s", line, why, r.storedWait(id))
	}
}

func TestAnEndedRetainedWaitStaysHiddenWhileItsImportReceiptStands(t *testing.T) {
	t.Parallel()
	r := newStandingWaitRig(t)
	a, b := r.startWork("a"), r.startWork("b")
	runs := r.seedLegacyRuns(a, b)
	now := time.Now().UTC()
	ended := r.declareRetained(a, runs["a"], "retained-ended-a", now.Add(40*time.Minute))
	kept := r.declareRetained(b, runs["b"], "retained-kept-b", now.Add(50*time.Minute))
	r.stageReceipt()
	before := r.receipt()
	for _, read := range r.structuredReads() {
		r.wantRetained(read, ended)
		r.wantRetained(read, kept)
	}
	if !r.waitNews(a, ended.id) {
		t.Fatalf("the news for %s did not end it; stored %s", ended.id, r.storedWait(ended.id))
	}
	if stored := r.storedWait(ended.id); !strings.Contains(stored, `"endedAt"`) {
		t.Fatalf("the original run of %s holds %s after its news, want its end recorded", ended.id, stored)
	}
	if after := r.receipt(); after != before {
		t.Fatalf("the news for %s changed the import receipt from %s to %s", ended.id, before, after)
	}
	if !strings.Contains(before, ended.id) || strings.Contains(before, `"endedAt"`) {
		t.Fatalf("the import receipt %s does not keep %s standing, so this check proves nothing", before, ended.id)
	}
	for _, read := range r.structuredReads() {
		r.wantAbsent(read, ended.id, "ended on its original run while the import receipt still holds it open")
		r.wantRetained(read, kept)
	}
	plain := r.readLegionPlain()
	r.wantPlainAbsent(plain, ended.id, "ended on its original run while the import receipt still holds it open")
	r.wantPlainRetained(plain, kept)
	if after := r.receipt(); after != before {
		t.Fatalf("the reads changed the import receipt from %s to %s", before, after)
	}
}

func TestEachStandingWaitKeepsItsOwnClaim(t *testing.T) {
	t.Parallel()
	r := newStandingWaitRig(t)
	a, b := r.startWork("a"), r.startWork("b")
	if a.request.ClaimToken == b.request.ClaimToken || a.launch.Attempt == b.launch.Attempt {
		t.Fatalf("tasks a and b share the claim %s or the attempt %s, so this check proves nothing", a.request.ClaimToken, a.launch.Attempt)
	}
	runs := r.seedLegacyRuns(a, b)
	now := time.Now().UTC().Truncate(time.Second)
	nativeA := r.declareNative(a, now.Add(20*time.Minute))
	nativeB := r.declareNative(b, now.Add(30*time.Minute))
	retainedA := r.declareRetained(a, runs["a"], "retained-claim-a", now.Add(40*time.Minute))
	retainedB := r.declareRetained(b, runs["b"], "retained-claim-b", now.Add(50*time.Minute))
	r.stageReceipt()
	for _, read := range []standingRead{r.readRecord(""), r.readState(), r.readLegionJSON()} {
		r.wantNative(read, nativeA, a)
		r.wantNative(read, nativeB, b)
		r.wantRetained(read, retainedA)
		r.wantRetained(read, retainedB)
		if len(read.waits) != 4 {
			t.Fatalf("%s shows the waits %v, want exactly the four standing waits", read.name, waitIDs(read.waits))
		}
	}
	retainedRead := r.readRecord("?view=retained-waits")
	r.wantRetained(retainedRead, retainedA)
	r.wantRetained(retainedRead, retainedB)
	plain := r.readLegionPlain()
	r.wantPlainNative(plain, nativeA, a)
	r.wantPlainNative(plain, nativeB, b)
	r.wantPlainRetained(plain, retainedA)
	r.wantPlainRetained(plain, retainedB)
}

type standingNative struct {
	wait   api.WaitView
	worker standingWorker
}

// retry relaunches the worker and connects the launch the retry starts in the worker's own session. A retry
// that keeps the worker's session resumes it, so the runtime sees a Resume and no Spawn. The daemon's first
// delivery to that process tells it what the relaunch ended; work takes it, and wantRelaunchHeld checks a
// step run wait holds it.
func (r *standingWaitRig) retry(w standingWorker) standingWorker {
	r.t.Helper()
	return r.connect(w.task, r.relaunch(w))
}

// relaunch retries the worker as askRetry does and returns the launch the retry starts.
func (r *standingWaitRig) relaunch(w standingWorker) store.SavedTaskLaunch {
	r.t.Helper()
	return r.nextLaunch(w, r.askRetry(w, nil, http.StatusAccepted))
}

// askRetry stops the worker through the operator route, closes the stopped process's stream as its exit
// would and asks the operator route to retry it with the body, which must answer one of the statuses. It
// answers how many processes the runtime had started for the worker's claim before the retry.
func (r *standingWaitRig) askRetry(w standingWorker, body any, statuses ...int) int {
	r.t.Helper()
	token := w.request.ClaimToken
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil, true); status/100 != 2 {
		r.t.Fatalf("the operator's stop of %s = %d; body %s", token, status, body)
	}
	testwait.Eventually(r.t, "the stop of "+string(token)+" to stand", func() bool {
		c, found, err := r.built.store.ReadClaim(r.ctx, token)
		if err != nil {
			r.t.Fatal(err)
		}
		return found && c.State == supervise.StateQueued && c.StopHolds()
	})
	_ = w.shim.conn.Close()
	launched := launchesOfToken(r.rt, token)
	if status, answer := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", body, true); !slices.Contains(statuses, status) {
		r.t.Fatalf("the operator's retry of %s = %d; body %s, want one of %v", token, status, answer, statuses)
	}
	return launched
}

// nextLaunch waits for the launch the retry of the worker starts once the runtime has started more than
// launched processes for its claim, and checks that it is the next launch of the worker's attempt.
func (r *standingWaitRig) nextLaunch(w standingWorker, launched int) store.SavedTaskLaunch {
	r.t.Helper()
	token := w.request.ClaimToken
	var successor store.SavedTaskLaunch
	testwait.Eventually(r.t, "the retry of "+string(token)+" to start the next launch of task "+w.task, func() bool {
		launch, found, err := r.built.store.LatestTaskLaunch(r.ctx, r.issue, w.launch.Task, w.launch.Attempt)
		if err != nil {
			r.t.Fatal(err)
		}
		successor = launch
		return found && launch.Launch > w.launch.Launch && launch.ProcessGeneration != 0 && launchesOfToken(r.rt, token) > launched
	})
	if successor.Claim != token || successor.Attempt != w.launch.Attempt || successor.Launch != w.launch.Launch+1 {
		r.t.Fatalf("the retry of task %s started %+v, want launch %d of attempt %s under %s", w.task, successor,
			w.launch.Launch+1, w.launch.Attempt, token)
	}
	return successor
}

// wantRelaunchHeld checks that the daemon's own delivery, which tells the worker what its relaunch ended,
// waits unsent while the worker's kept step run wait stands: the claim stays ready, and the wait stands
// with its own declaration.
func (r *standingWaitRig) wantRelaunchHeld(when string, w standingWorker, kept standingRetained) {
	r.t.Helper()
	token := w.request.ClaimToken
	var held supervise.Claim
	testwait.Eventually(r.t, "the ready claim "+string(token)+" to hold its relaunch delivery ("+when+")", func() bool {
		c, found, err := r.built.store.ReadClaim(r.ctx, token)
		if err != nil {
			r.t.Fatal(err)
		}
		held = c
		return found && c.State == supervise.StateReady && c.Pending != nil && c.Pending.Relaunch()
	})
	if p := held.Pending; p.Prompted || !p.ConfirmedAt.IsZero() || p.TaskLaunch != nil {
		r.t.Fatalf("%s: the claim %s holds the relaunch delivery %+v, want it unsent and unconfirmed while %s stands", when, token, *p, kept.id)
	}
	if stored := r.storedDeclaration(kept.id); stored.EndedAt != nil || stored.ID != kept.id || !stored.WakeAt.Equal(kept.wakeAt) ||
		!stored.DeclaredAt.Equal(kept.at) || stored.WaitingOn != standingWaitReason {
		r.t.Fatalf("%s: the run of task %s stores %+v, want %s standing with reason %q, declared %s and deadline %s", when, kept.task, stored,
			kept.id, standingWaitReason, kept.at.Format(time.RFC3339Nano), kept.wakeAt.Format(time.RFC3339Nano))
	}
}

// restart stops the daemon and starts it again on the same store, Dispatch and ports, and connects each
// worker's running process to it again.
func (r *standingWaitRig) restart(workers ...standingWorker) []standingWorker {
	r.t.Helper()
	r.d.stop()
	rebindHeldPorts(r.t, &r.cfg)
	r.d = startDaemon(r.t, r.cfg, r.o)
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	back := make([]standingWorker, 0, len(workers))
	for _, w := range workers {
		inTurn := w.shim.inTurn.Load()
		sh := dialShimUntilAcked(r.t, address, lastLaunch(r.t, r.rt, w.request.ClaimToken).BootToken)
		sh.inTurn.Store(inTurn)
		sh.serve(func() {
			for {
				line, err := sh.lines.ReadBytes('\n')
				if err != nil {
					return
				}
				frame, err := shimwire.Decode(line)
				if err != nil {
					continue
				}
				switch got := frame.(type) {
				case shimwire.NegotiateProtocol:
					_ = sh.writer.WriteFrame(shimwire.Response{ID: got.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
				case shimwire.GetState:
					streaming := sh.inTurn.Load()
					data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
					_ = sh.writer.WriteFrame(shimwire.Response{ID: got.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
				case shimwire.Prompt:
					_ = sh.writer.WriteFrame(shimwire.Response{ID: got.ID, Command: shimwire.TypePrompt, Success: true})
				}
			}
		})
		w.shim = sh
		back = append(back, w)
	}
	return back
}

func (r *standingWaitRig) taskWaits() []report.TaskWait {
	r.t.Helper()
	snapshot, err := r.client.WorkflowSnapshot(r.ctx, r.issue)
	if err != nil {
		r.t.Fatal(err)
	}
	return snapshot.TaskWaits()
}

func (r *standingWaitRig) nativeEndLines(id string) []map[string]any {
	var ends []map[string]any
	for line := range strings.SplitSeq(r.dispatchLog.String(), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["message"] == "a native task wait ended" && entry["wait"] == id {
			ends = append(ends, entry)
		}
	}
	return ends
}

// wantNativeEnded checks the wait Dispatch stores and the one line Dispatch logs for its end: the
// reason, the time and the launch that declared it.
func (r *standingWaitRig) wantNativeEnded(declared api.WaitView, w standingWorker, reason report.WaitEndReason) {
	r.t.Helper()
	var stored report.TaskWait
	testwait.Eventually(r.t, "Dispatch to end the native wait "+declared.ID+" and log its end", func() bool {
		stored = report.TaskWait{}
		for _, wait := range r.taskWaits() {
			if wait.ID == declared.ID {
				stored = wait
			}
		}
		return stored.EndedAt != nil && len(r.nativeEndLines(declared.ID)) != 0
	})
	if stored.Current || stored.EndReason != reason || stored.Task != w.launch.Task || stored.Attempt != w.launch.Attempt ||
		stored.Launch != w.launch.Launch || stored.Session != w.request.SessionID || stored.WaitingOn != standingWaitReason ||
		!stored.WakeAt.Equal(declared.WakeAt) || !stored.DeclaredAt.Equal(declared.DeclaredAt) {
		r.t.Fatalf("Dispatch stores the native wait %s as %+v, want it ended as %q on launch %d of attempt %s of task %s by session %s, "+
			"with reason %q, declared %s and deadline %s", declared.ID, stored, reason, w.launch.Launch, w.launch.Attempt, w.launch.Task,
			w.request.SessionID, standingWaitReason, declared.DeclaredAt.Format(time.RFC3339Nano), declared.WakeAt.Format(time.RFC3339Nano))
	}
	ends := r.nativeEndLines(declared.ID)
	if len(ends) != 1 {
		r.t.Fatalf("Dispatch logged %d ends of the native wait %s, want one: %v", len(ends), declared.ID, ends)
	}
	want := map[string]any{"issue": r.issue, "attempt": w.launch.Attempt, "launch": float64(w.launch.Launch), "wait": declared.ID,
		"owner": w.request.SessionID, "end_reason": string(reason), "actor_kind": "session", "actor": dispatch.DaemonSession(r.issue)}
	for key, value := range want {
		if ends[0][key] != value {
			r.t.Fatalf("Dispatch's end line of the native wait %s gives %s %v, want %v: %v", declared.ID, key, ends[0][key], value, ends[0])
		}
	}
	if at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(ends[0]["ended_at"])); err != nil || !at.Equal(*stored.EndedAt) {
		r.t.Fatalf("Dispatch's end line of the native wait %s gives ended_at %v (%v), want the stored end %s", declared.ID,
			ends[0]["ended_at"], err, stored.EndedAt.Format(time.RFC3339Nano))
	}
}

// wantStanding checks that every read shows exactly the waits that still stand, each with its own claim,
// attempt or step run, reason, declaration time and deadline, and that no read or Dispatch wait names the
// successor launch.
func (r *standingWaitRig) wantStanding(when string, successor store.SavedTaskLaunch, natives []standingNative, retained []standingRetained, ended ...string) {
	r.t.Helper()
	if successor.Launch != 0 {
		for _, wait := range r.taskWaits() {
			if wait.Attempt == successor.Attempt && wait.Launch == successor.Launch {
				r.t.Fatalf("%s: Dispatch holds the wait %+v on launch %d of attempt %s, the successor the retry started", when, wait,
					successor.Launch, successor.Attempt)
			}
		}
	}
	for _, read := range r.structuredReads() {
		for _, wait := range read.waits {
			if successor.Launch != 0 && wait.TaskAttempt == successor.Attempt && wait.TaskLaunch == successor.Launch {
				r.t.Fatalf("%s: %s shows the wait %+v on launch %d of attempt %s, the successor the retry started", when, read.name, *wait,
					successor.Launch, successor.Attempt)
			}
		}
		count := len(retained)
		for _, kept := range retained {
			r.wantRetained(read, kept)
		}
		if !strings.HasSuffix(read.name, "retained-waits") {
			count += len(natives)
			for _, native := range natives {
				r.wantNative(read, native.wait, native.worker)
			}
		}
		for _, id := range ended {
			r.wantAbsent(read, id, "has ended ("+when+")")
		}
		if len(read.waits) != count {
			r.t.Fatalf("%s: %s shows the waits %v, want exactly the %d that stand; body %s", when, read.name, waitIDs(read.waits), count, read.body)
		}
	}
	plain := r.readLegionPlain()
	for _, kept := range retained {
		r.wantPlainRetained(plain, kept)
	}
	for _, native := range natives {
		r.wantPlainNative(plain, native.wait, native.worker)
	}
	for _, id := range ended {
		r.wantPlainAbsent(plain, id, "has ended ("+when+")")
	}
	if named := fmt.Sprintf("attempt %s launch %d", successor.Attempt, successor.Launch); successor.Launch != 0 && strings.Contains(plain, named) {
		r.t.Fatalf("%s: legion state names %s, the successor the retry started:\n%s", when, named, plain)
	}
}

// TestAKeptWaitStaysOnItsAttemptAcrossARetryAndARestart stops a worker in the middle of its turn while its
// native wait and its retained step run wait stand, retries it and restarts the daemon. The retry ends the
// native wait as operator_retry; the step run wait stays on its own run, holds the daemon's relaunch
// delivery to the resumed process, and never names the successor launch.
func TestAKeptWaitStaysOnItsAttemptAcrossARetryAndARestart(t *testing.T) {
	t.Parallel()
	r := newStandingWaitRig(t)
	a, b := r.startWork("a"), r.startWork("b")
	runs := r.seedLegacyRuns(a, b)
	now := time.Now().UTC().Truncate(time.Second)
	retried := r.declareNative(a, now.Add(20*time.Minute))
	nativeB := r.declareNative(b, now.Add(30*time.Minute))
	kept := r.declareRetained(a, runs["a"], "retained-kept-a", now.Add(40*time.Minute))
	r.endTurn(b)
	r.stageReceipt()
	receipt := r.receipt()
	retained := []standingRetained{kept}
	r.wantStanding("before the retry", store.SavedTaskLaunch{},
		[]standingNative{{wait: retried, worker: a}, {wait: nativeB, worker: b}}, retained)
	successor := r.retry(a)
	r.wantRelaunchHeld("after the retry", successor, kept)
	r.wantNativeEnded(retried, a, report.WaitEndOperatorRetry)
	r.wantStanding("after the retry", successor.launch, []standingNative{{wait: nativeB, worker: b}}, retained, retried.ID)
	workers := r.restart(successor, b)
	successor, b = workers[0], workers[1]
	r.wantStanding("after the daemon restarted", successor.launch, []standingNative{{wait: nativeB, worker: b}}, retained, retried.ID)
	r.wantRelaunchHeld("after the daemon restarted", successor, kept)
	r.wantNativeEnded(retried, a, report.WaitEndOperatorRetry)
	if after := r.receipt(); after != receipt {
		t.Fatalf("the retry and the restart changed the import receipt from %s to %s", receipt, after)
	}
}

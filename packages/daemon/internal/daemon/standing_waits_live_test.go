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

func (r *standingWaitRig) attach(id string, saved store.SavedTaskLaunch) standingWorker {
	r.t.Helper()
	token := saved.Claim
	launch := lastLaunch(r.t, r.rt, token)
	sh := dialShim(r.t, r.built.address, launch.BootToken)
	session, secret := registerLaunch(r.t, r.d, launch)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: secret, Generation: launch.Generation,
	}, false)
	if status != http.StatusNoContent {
		r.t.Fatalf("ready %s = %d %s", token, status, body)
	}
	prompt := sh.prompt()
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	testwait.Eventually(r.t, "the working claim of tester "+id, func() bool {
		worker, found, err := r.built.store.ReadClaim(r.ctx, token)
		if err != nil {
			r.t.Fatal(err)
		}
		return found && worker.State == supervise.StateWorking
	})
	saved.Session = session
	return standingWorker{task: id, launch: saved, shim: sh, prompt: prompt,
		request: api.WaitRequest{ClaimToken: token, SessionID: session, Secret: secret}}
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
	request := w.request
	request.WaitingOn, request.WakeAt = standingWaitReason, wakeAt.UTC().Format(time.RFC3339)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", request, false)
	var declared api.WaitResponse
	if err := json.Unmarshal(body, &declared); status != http.StatusOK || err != nil || declared.Wait == nil {
		r.t.Fatalf("declare the native wait of task %s = %d %s (%v), want 200 with the wait", w.task, status, body, err)
	}
	if declared.Wait.TaskAttempt != w.launch.Attempt || declared.Wait.TaskLaunch != w.launch.Launch || declared.Wait.Claim != w.request.ClaimToken {
		r.t.Fatalf("the native wait of task %s names %+v, want attempt %s launch %d of %s", w.task, declared.Wait, w.launch.Attempt,
			w.launch.Launch, w.request.ClaimToken)
	}
	return *declared.Wait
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
	result, err := r.apply(r.ctx, "api", "wait-declared:"+id, intake.WaitDeclared{
		Run: run.Ref, Claim: w.request.ClaimToken, Session: w.request.SessionID, ID: id,
		WaitingOn: standingWaitReason, WakeAt: wakeAt.UTC().Truncate(time.Microsecond), At: at, TakenEntry: run.Entry.Entry,
	})
	if err != nil || result.Refusal != nil || result.Wait == nil {
		r.t.Fatalf("declare the retained wait %s of task %s: result %+v, error %v", id, w.task, result, err)
	}
	return standingRetained{id: id, claim: w.request.ClaimToken, task: w.task, run: run, wakeAt: wakeAt.UTC().Truncate(time.Microsecond), at: at}
}

func (r *standingWaitRig) stageReceipt() string {
	r.t.Helper()
	var importID string
	if err := store.TransactScoped(r.ctx, r.built.store.Pool(), "stage the retained runs' import receipt", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, imported_at)
			select $1, $2, gen_random_uuid(), $3, '[]'::jsonb,
			       jsonb_build_object('runs', jsonb_agg(to_jsonb(s) order by s.task)), now()
			from step_starts s where s.issue = $1 and s.generation = $3 and s.declared_wait is not null
			returning import_id::text`, r.issue, r.cfg.Project, int64(r.generation)).Scan(&importID)
	}); err != nil {
		r.t.Fatal(err)
	}
	return importID
}

func (r *standingWaitRig) unstageReceipt() {
	r.t.Helper()
	if err := store.TransactScoped(r.ctx, r.built.store.Pool(), "take down the retained runs' import receipt", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `delete from task_workflow_imports where issue = $1`, r.issue)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("took down %d import receipts of %s, want 1", tag.RowsAffected(), r.issue)
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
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

func TestAKeptWaitStaysOnItsAttemptAcrossARetryAndARestart(t *testing.T) {
	t.Parallel()
	r := newStandingWaitRig(t)
	a, b := r.startWork("a"), r.startWork("b")
	runs := r.seedLegacyRuns(a, b)
	now := time.Now().UTC().Truncate(time.Second)
	kept := r.declareRetained(a, runs["a"], "retained-kept-a", now.Add(40*time.Minute))
	nativeB := r.declareNative(b, now.Add(30*time.Minute))
	r.endTurn(b)
	r.stageReceipt()
	check := func(when string, successor store.SavedTaskLaunch) {
		t.Helper()
		for _, read := range []standingRead{r.readRecord(""), r.readRecord("?view=retained-waits"), r.readState(), r.readLegionJSON()} {
			r.wantRetained(read, kept)
			if !strings.HasSuffix(read.name, "retained-waits") {
				r.wantNative(read, nativeB, b)
			}
			for _, wait := range read.waits {
				if successor.Launch != 0 && wait.TaskAttempt == successor.Attempt && wait.TaskLaunch == successor.Launch {
					t.Fatalf("%s: %s shows the wait %+v on launch %d of attempt %s, the successor the retry started", when, read.name, *wait,
						successor.Launch, successor.Attempt)
				}
			}
		}
		plain := r.readLegionPlain()
		r.wantPlainRetained(plain, kept)
		r.wantPlainNative(plain, nativeB, b)
		if successor.Launch != 0 && strings.Contains(plain, fmt.Sprintf("attempt %s launch %d", successor.Attempt, successor.Launch)) {
			t.Fatalf("%s: legion state names launch %d of attempt %s, the successor the retry started:\n%s", when, successor.Launch,
				successor.Attempt, plain)
		}
	}
	check("before the retry", store.SavedTaskLaunch{})
	r.unstageReceipt()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(a.request.ClaimToken)+"/stop", nil, true); status/100 != 2 {
		t.Fatalf("the operator's stop of %s = %d; body %s", a.request.ClaimToken, status, body)
	}
	testwait.Eventually(t, "the stop of "+string(a.request.ClaimToken)+" to stand", func() bool {
		c, found, err := r.built.store.ReadClaim(r.ctx, a.request.ClaimToken)
		if err != nil {
			t.Fatal(err)
		}
		return found && c.State == supervise.StateQueued && c.StopHolds()
	})
	t.Logf("after the stop of %s the retained wait %s is stored as %s", a.request.ClaimToken, kept.id, r.storedWait(kept.id))
	spawned := len(r.rt.CallsOf("Spawn"))
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(a.request.ClaimToken)+"/retry", nil, true); status != http.StatusAccepted {
		t.Fatalf("the operator's retry of %s = %d; body %s, want 202", a.request.ClaimToken, status, body)
	}
	var successor store.SavedTaskLaunch
	testwait.Eventually(t, "the retry of "+string(a.request.ClaimToken)+" to start its next launch", func() bool {
		launch, found, err := r.built.store.LatestTaskLaunch(r.ctx, r.issue, a.launch.Task, a.launch.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		if !found || launch.Launch <= a.launch.Launch || launch.ProcessGeneration == 0 || len(r.rt.CallsOf("Spawn")) <= spawned {
			return false
		}
		successor = launch
		return true
	})
	t.Logf("the retry of %s started launch %d of attempt %s; the retained wait %s is stored as %s", a.request.ClaimToken,
		successor.Launch, successor.Attempt, kept.id, r.storedWait(kept.id))
	r.stageReceipt()
	check("after the retry", successor)
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	r.d = startDaemon(t, r.cfg, r.o)
	check("after the daemon restarted", successor)
}

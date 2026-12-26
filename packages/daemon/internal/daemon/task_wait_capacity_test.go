package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

func TestATaskWaitKeepsAdmissionForAnotherRunningOrReadyTask(t *testing.T) {
	t.Parallel()
	t.Run("retained-positional-wait", func(t *testing.T) { runTaskWaitCapacity(t, true) })
	t.Run("current-task-wait", func(t *testing.T) { runTaskWaitCapacity(t, false) })
}

func runTaskWaitCapacity(t *testing.T, retained bool) {
	t.Helper()
	ctx := t.Context()
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.AdmissionCap = 1
	cfg.Gates.Design = config.DesignGateOff.Steps()
	listener := newNoticeListener()
	type sentWait struct {
		request listenerwire.SendRequest
		at      time.Time
	}
	sent := make(chan sentWait, 8)
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			var message listenerwire.SendRequest
			if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			sent <- sentWait{request: message, at: time.Now()}
			_, _ = io.WriteString(w, `{}`)
			return
		}
		listener.ServeHTTP(w, r)
	}))
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL

	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": cfg.Project, "name": "Task wait capacity"}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository",
		map[string]string{"repo": "acme/widgets"}, nil)
	var issue scratchIssue
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": cfg.Project, "title": "Run independent checks", "labels": []string{"legion"}}, &issue)

	origin, err := url.Parse(board.base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(origin)
	toOrigin := proxy.Director
	proxy.Director = func(req *http.Request) {
		toOrigin(req)
		req.Header.Del("Accept-Encoding")
	}
	ready := make(chan dispatch.WorkflowTaskSlot, 1)
	resume := make(chan struct{})
	resumeRead := sync.OnceFunc(func() { close(resume) })
	var held atomic.Bool
	proxy.ModifyResponse = func(res *http.Response) error {
		if res.Request.Method != http.MethodGet || res.Request.URL.Path != "/api/v2/issues/"+issue.Key+"/workflow" ||
			res.StatusCode != http.StatusOK || held.Load() {
			return nil
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			return err
		}
		res.Body = io.NopCloser(bytes.NewReader(body))
		var snapshot dispatch.WorkflowSnapshot
		if err := json.Unmarshal(body, &snapshot); err != nil {
			return err
		}
		for _, slot := range snapshot.Tasks {
			if slot.ID == "c" && slot.Ready && slot.Attempt == "" && held.CompareAndSwap(false, true) {
				ready <- slot
				select {
				case <-resume:
				case <-res.Request.Context().Done():
					return res.Request.Context().Err()
				}
				break
			}
		}
		return nil
	}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)
	defer resumeRead()
	board.acceptProofsAt(front.URL)

	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	client := daemonDispatchClient(cfg, transport, "", quietLogger())
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.DispatchURL = front.URL
	var tasks []dispatch.WorkflowTask
	for _, id := range []string{"a", "b", "c", "prerequisite"} {
		task := dispatch.WorkflowTask{ID: id, Role: "tester", Type: "testing", Agent: "tester-" + id, Needs: []string{}, Merges: new(false)}
		if id == "c" {
			task.Needs = []string{"prerequisite"}
		}
		if id == "prerequisite" {
			task.Role, task.Type, task.Agent = "planner", "planning", "planner"
		}
		tasks = append(tasks, task)
	}
	if _, err := client.PutTaskPlan(ctx, issue.Key, workflow.PlanID(issue.Key, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil {
		t.Fatal(err)
	}

	rt := fake.NewRuntime()
	rt.InPod = true
	built := &built{}
	o := fakeRuntime(rt, built)
	o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
	o.outboxSweep = 100 * time.Millisecond
	var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
	o.supervising = func(_ *supervisor, facts func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		apply = facts
	}
	d := startDaemon(t, cfg, o)
	setDispatchStatus(t, board.base, issue.Key, "todo")
	var generation uint64
	var standing string
	testwait.Eventually(t, "the issue to receive its only admission slot", func() bool {
		err := store.TransactWith(ctx, built.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				select i.generation, i.phase from issues i join slots s on s.issue = i.key
				where i.key = $1 and not exists (
					select 1 from slots other join issues j on j.key = other.issue
					where j.project = i.project and other.issue <> i.key
				)`, issue.Key).Scan(&generation, &standing)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return true
	})
	t.Logf("initial admission = [%s], phase = %s", issue.Key, standing)
	type admissionSlot struct {
		index    int
		admitted time.Time
		writer   string
	}
	readSlot := func() (admissionSlot, error) {
		return store.ReadOnly(ctx, built.store.Pool(), "read the task-wait slot", func(ctx context.Context, tx pgx.Tx) (admissionSlot, error) {
			var slot admissionSlot
			err := tx.QueryRow(ctx, `select index, admitted_at, xmin::text from slots where issue = $1`,
				issue.Key).Scan(&slot.index, &slot.admitted, &slot.writer)
			return slot, err
		})
	}
	original, err := readSlot()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("initial slot row = index %d, admitted %s, transaction %s", original.index, original.admitted.Format(time.RFC3339Nano), original.writer)

	slotOf := func(id string) dispatch.WorkflowTaskSlot {
		t.Helper()
		snapshot, err := client.WorkflowSnapshot(ctx, issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		for _, slot := range snapshot.Tasks {
			if slot.ID == id {
				return slot
			}
		}
		t.Fatalf("Dispatch workflow for %s has no task %s", issue.Key, id)
		return dispatch.WorkflowTaskSlot{}
	}
	type worker struct {
		request api.WaitRequest
		launch  store.SavedTaskLaunch
		shim    *shim
		prompt  shimwire.Prompt
	}
	startWork := func(id string) worker {
		t.Helper()
		var saved store.SavedTaskLaunch
		testwait.Eventually(t, "the daemon to start task "+id, func() bool {
			slot := slotOf(id)
			if slot.Attempt == "" {
				return false
			}
			launch, found, err := built.store.LatestTaskLaunch(ctx, issue.Key, slot.Key, slot.Attempt)
			if err != nil {
				t.Fatal(err)
			}
			if !found || launch.ProcessGeneration == 0 {
				return false
			}
			saved = launch
			return slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == saved.Claim })
		})
		token := saved.Claim
		launch := lastLaunch(t, rt, token)
		sh := dialShim(t, built.address, launch.BootToken)
		session, secret := registerLaunch(t, d, launch)
		status, body := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: token, SessionID: session, Secret: secret, Generation: launch.Generation,
		}, false)
		if status != http.StatusNoContent {
			t.Fatalf("ready %s = %d %s", token, status, body)
		}
		prompt := sh.prompt()
		sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
		sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
		testwait.Eventually(t, "the working claim of tester "+id, func() bool {
			worker, found, err := built.store.ReadClaim(ctx, token)
			if err != nil {
				t.Fatal(err)
			}
			return found && worker.State == supervise.StateWorking
		})
		t.Logf("task %s has working claim %s, Dispatch attempt %s, delivery %s", id, token, slotOf(id).Attempt, prompt.DeliveryID)
		saved.Session = session
		return worker{launch: saved, shim: sh, prompt: prompt, request: api.WaitRequest{ClaimToken: token, SessionID: session, Secret: secret,
			WaitingOn: "the check result", WakeAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}}
	}
	a, b := startWork("a"), startWork("b")
	request := a.request
	if c := slotOf("c"); c.Ready || c.Attempt != "" {
		t.Fatalf("task c before its prerequisite report: ready %t, attempt %s", c.Ready, c.Attempt)
	}
	wrong := request
	wrong.SessionID += "-wrong"
	if status, body := d.request(http.MethodPost, "/legion/v1/claims/wait", wrong, false); status != claim.SameAgentRefusal.Status {
		t.Fatalf("another session can declare the wait: %d %s", status, body)
	}
	prerequisite := startWork("prerequisite")
	saved := prerequisite.launch
	receipt, err := client.SubmitRunReport(ctx, issue.Key, saved.Attempt, report.Submission{
		Launch: saved.Launch, BindingID: saved.BindingID, Session: saved.Session,
		Facts: report.Facts{Summary: "Recorded the prerequisite for tester C.", Body: `{"note":"The prerequisite is complete."}`},
	})
	if err != nil || !receipt.ForLaunch(issue.Key, saved.Attempt, saved.Launch, saved.Session) {
		t.Fatalf("report the prerequisite: receipt %+v, error %v", receipt, err)
	}
	prerequisite.shim.send(shimwire.AgentEnd{})
	prerequisite.shim.send(shimwire.PromptResult{ID: prerequisite.prompt.ID, AgentInvoked: true})
	c := testwait.ReceiveWithin(t, taskCutoverObservation, "the real workflow snapshot with C ready", "hold the response before the daemon can take C", ready)

	bClaim, found, err := built.store.ReadClaim(ctx, b.request.ClaimToken)
	if err != nil || !found || bClaim.State != supervise.StateWorking {
		t.Fatalf("while C is ready, B claim = %s, found %t, error %v", bClaim.State, found, err)
	}
	t.Logf("B remains working on attempt %s while C is ready at revision %d with no attempt", b.launch.Attempt, c.ReadinessRevision)
	var status int
	var body []byte
	var waitID string
	deadline := time.Now().UTC().Truncate(time.Second).Add(30 * time.Second)
	request.WakeAt = deadline.Format(time.RFC3339)
	if retained {
		declareRetainedWait(t, built.store.Pool(), apply, issue.Key, generation, request)
	} else {
		status, body = d.request(http.MethodPost, "/legion/v1/claims/wait", request, false)
		if status == http.StatusOK {
			var declared api.WaitResponse
			if err := json.Unmarshal(body, &declared); err != nil || declared.Wait == nil || declared.Wait.TaskAttempt != a.launch.Attempt ||
				declared.Wait.TaskLaunch != a.launch.Launch {
				t.Fatalf("wait response must name A's exact current launch: %s, error %v", body, err)
			}
			snapshot, err := client.WorkflowSnapshot(ctx, issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(snapshot.TaskWaits(), func(wait report.TaskWait) bool {
				return wait.ID == declared.Wait.ID && wait.Task == a.launch.Task && wait.Attempt == a.launch.Attempt &&
					wait.Launch == a.launch.Launch && wait.Session == a.launch.Session && wait.Current
			}) {
				t.Fatalf("Dispatch did not record A's exact task wait %s in the current workflow", declared.Wait.ID)
			}
			waitID = declared.Wait.ID
			if !declared.Wait.WakeAt.Equal(deadline) {
				t.Fatalf("the returned wait deadline %s differs from %s", declared.Wait.WakeAt, deadline)
			}
			a.shim.send(shimwire.AgentEnd{})
			a.shim.send(shimwire.PromptResult{ID: a.prompt.ID, AgentInvoked: true})
		}
	}
	if !retained && status == http.StatusOK && os.Getenv("LEGION_TEST_TASK_WAIT_SLOT_REPLACEMENT_CONTROL") == "1" {
		records := record.NewStore()
		if err := store.TransactScoped(ctx, built.store.Pool(), "plant a release and regrant of the identical slot", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			if err := records.ReleaseSlotForWait(ctx, tx, issue.Key, time.Now()); err != nil {
				return err
			}
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: original.index, AdmittedAt: original.admitted}); err != nil {
				return err
			}
			return records.ClearReleasedForWait(ctx, tx, issue.Key)
		}); err != nil {
			t.Fatal(err)
		}
	}
	after, readErr := readSlot()
	if errors.Is(readErr, pgx.ErrNoRows) {
		marked, err := store.ReadOnly(ctx, built.store.Pool(), "read the release for the retained wait", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var marked bool
			err := tx.QueryRow(ctx, `select released_for_wait_at is not null from issues where key = $1`, issue.Key).Scan(&marked)
			return marked, err
		})
		t.Fatalf("the real admission store released slot %d while B worked and C was ready; released_for_wait_at set = %t, read error = %v", original.index, marked, err)
	}
	if readErr != nil || after != original {
		t.Fatalf("slot changed during the wait request: before %+v, after %+v, read error %v", original, after, readErr)
	}
	resumeRead()
	third := startWork("c")
	after, readErr = readSlot()
	if readErr != nil || after != original {
		t.Fatalf("slot changed across C's start: before %+v, after %+v, read error %v", original, after, readErr)
	}
	t.Logf("C started under the original slot %d from transaction %s", after.index, after.writer)
	if retained {
		checkRetainedWaitNews(t, d, built.store.Pool(), issue.Key, cfg.Project, a.request)
		return
	}
	if status != http.StatusOK {
		t.Fatalf("declare the current task's actual wait: got %d %s, want 200", status, body)
	}
	finishWork := func(worker worker) {
		t.Helper()
		saved := worker.launch
		receipt, err := client.SubmitRunReport(ctx, issue.Key, saved.Attempt, report.Submission{
			Launch: saved.Launch, BindingID: saved.BindingID, Session: saved.Session,
			Facts: report.Facts{Summary: "The independent check's work is complete.", Verdict: "pass", Body: `{}`},
		})
		if err != nil || !receipt.ForLaunch(issue.Key, saved.Attempt, saved.Launch, saved.Session) {
			t.Fatalf("record the bound tester report: receipt %+v, error %v", receipt, err)
		}
		worker.shim.send(shimwire.AgentEnd{})
		worker.shim.send(shimwire.PromptResult{ID: worker.prompt.ID, AgentInvoked: true})
	}
	finishWork(b)
	if held, err := readSlot(); err != nil || held != original {
		t.Fatalf("ending B while C is working changed the slot from %+v to %+v (%v)", original, held, err)
	}
	finishWork(third)
	testwait.Eventually(t, "the in-progress issue to release its slot when only its wait remains", func() bool {
		released, err := store.ReadOnly(ctx, built.store.Pool(), "read the waiting issue's admission", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var released bool
			err := tx.QueryRow(ctx, `select status = 'in_progress' and not exists (select 1 from slots where issue = $1)
				from issues where key = $1`, issue.Key).Scan(&released)
			return released, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return released
	})
	for _, id := range []string{"b", "c"} {
		if slot := slotOf(id); slot.Ready || slot.LaunchReady {
			t.Fatalf("the idle issue still has due work for %s: %+v", id, slot)
		}
	}
	t.Logf("the admission pass released slot %d after B and C reported and ended their turns", original.index)

	type wakeRow struct {
		id int64
		at time.Time
	}
	readWake := func() wakeRow {
		t.Helper()
		row, err := store.ReadOnly(ctx, built.store.Pool(), "read the original task wait deadline", func(ctx context.Context, tx pgx.Tx) (wakeRow, error) {
			var row wakeRow
			err := tx.QueryRow(ctx, `select id, next_at from outbox where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`,
				issue.Key, waitID).Scan(&row.id, &row.at)
			return row, err
		})
		if err != nil || !row.at.Equal(deadline) {
			t.Fatalf("deadline outbox row %+v, error %v, want the original %s", row, err, deadline)
		}
		return row
	}
	beforeRestart := readWake()
	if !time.Now().Before(deadline) {
		t.Fatal("the deadline arrived before the daemon could be restarted")
	}
	d.stop()
	rebindHeldPorts(t, &cfg)
	d = startDaemon(t, cfg, o)
	if afterRestart := readWake(); afterRestart.id != beforeRestart.id {
		t.Fatalf("restart changed the original deadline row from %d to %d", beforeRestart.id, afterRestart.id)
	}
	select {
	case message := <-sent:
		t.Fatalf("a deadline message arrived before the retry window: %+v", message)
	default:
	}
	message := testwait.ReceiveWithin(t, time.Until(deadline)+taskCutoverObservation, "the original task deadline delivery", "the daemon restarted while the wait stood", sent)
	if message.at.Before(deadline) || message.request.TargetSession != a.launch.Session ||
		!strings.Contains(message.request.Message, waitID) || message.request.Handoff == nil || *message.request.Handoff || message.request.IdempotencyKey == "" {
		t.Fatalf("deadline message changed time, session, identity or delivery mode: %+v, want deadline %s and wait %s", message, deadline, waitID)
	}
	testwait.Eventually(t, "Dispatch to settle the same task wait", func() bool {
		snapshot, err := client.WorkflowSnapshot(ctx, issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(snapshot.TaskWaits(), func(wait report.TaskWait) bool {
			return wait.ID == waitID && wait.EndedAt != nil && !wait.Current
		})
	})
	testwait.Eventually(t, "the issue to regain its slot when the current task's wait ends", func() bool {
		returned, err := readSlot()
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return returned.writer != original.writer
	})
	select {
	case duplicate := <-sent:
		t.Fatalf("the deadline was delivered again: %+v", duplicate)
	default:
	}
	t.Logf("daemon restart kept deadline row %d for wait %s and delivered the original deadline to %s", beforeRestart.id, waitID, a.launch.Session)
}

func declareRetainedWait(t *testing.T, pool *store.Pool, apply func(context.Context, string, string, intake.Fact) (intake.Result, error),
	issue string, generation uint64, request api.WaitRequest,
) {
	t.Helper()
	ctx := t.Context()
	records := record.NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	const legacyTask = "a"
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	var run record.Run
	err := store.TransactScoped(ctx, pool, "seed the retained wait's positional run", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issue, Generation: generation, Version: 1, ArtifactID: "retained-plan", Source: record.PlanSourceDefault,
			GivenBy: request.ClaimToken, GivenAt: now}
		tasks := []record.PlanTask{{Issue: issue, Generation: generation, Task: legacyTask, PlanVersion: 1,
			BlockText: "Retained tester A.", State: record.TaskRunning, Place: place}}
		steps := []record.PlanStep{{Issue: issue, Generation: generation, Task: legacyTask, Position: 1, Role: "tester", Type: "testing"}}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps,
			map[string]record.RunEntry{legacyTask: {Entry: 1, Task: "Retained tester A."}},
			map[string]claim.Token{legacyTask: request.ClaimToken}); err != nil {
			return err
		}
		var found bool
		var err error
		run, found, err = records.RunOfClaim(ctx, tx, issue, generation, request.ClaimToken)
		if err != nil {
			return err
		}
		if !found || run.Mark != record.RunOpen {
			return errors.New("the retained tester has no open positional run")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := apply(ctx, "api", "wait-declared:retained-a", intake.WaitDeclared{
		Run: run.Ref, Claim: request.ClaimToken, Session: request.SessionID, ID: "retained-a",
		WaitingOn: request.WaitingOn, WakeAt: now.Add(time.Hour), At: now, TakenEntry: run.Entry.Entry,
	})
	if err != nil || result.Refusal != nil || result.Wait == nil {
		t.Fatalf("declare the retained positional wait: result %+v, error %v", result, err)
	}
	t.Logf("the legacy wait writer recorded %s on retained run %v while the current B/C workflow was unchanged", result.Wait.Wait.ID, run.Ref)
	if _, err := apply(ctx, "daemon", "task-wait-capacity:retained-pass", intake.ControllerTick{}); err != nil {
		t.Fatalf("run the admission pass with the retained wait standing: %v", err)
	}
}

func checkRetainedWaitNews(t *testing.T, d *daemon, pool *store.Pool, issue, project string, worker api.WaitRequest) {
	t.Helper()
	request := api.WaitNewsRequest{ClaimToken: worker.ClaimToken, SessionID: worker.SessionID, Secret: worker.Secret, WaitID: "retained-a"}
	ask := func() bool {
		t.Helper()
		status, body := d.request(http.MethodPost, "/legion/v1/claims/wait-news", request, false)
		var answer api.WaitNewsResponse
		if err := json.Unmarshal(body, &answer); err != nil || status != http.StatusOK {
			t.Fatalf("wait news for %s = %d %s, error %v", request.WaitID, status, body, err)
		}
		return answer.Ended
	}
	if ask() {
		t.Fatal("an exact native worker ended a positional wait with no matching Dispatch wait or import record")
	}
	if err := store.TransactScoped(t.Context(), pool, "stage the exact retained wait for import", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, imported_at)
			select s.issue, $2, gen_random_uuid(), s.generation, '[]'::jsonb,
			       jsonb_build_object('runs', jsonb_build_array(to_jsonb(s))), now()
			from step_starts s
			where s.issue = $1 and s.claim = $3 and s.declared_wait->>'id' = $4 and not (s.declared_wait ? 'endedAt')`,
			issue, project, worker.ClaimToken, request.WaitID)
		if err == nil && tag.RowsAffected() != 1 {
			return errors.New("the original wait was not still standing when its retained import was recorded")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !ask() {
		t.Fatal("the same worker could not end the exact positional wait backed by its retained import")
	}
	t.Log("wait news left the unproved positional wait open and ended it once its exact retained import stood")
}

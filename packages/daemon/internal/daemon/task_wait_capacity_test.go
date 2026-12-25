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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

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
	envoy := httptest.NewServer(newNoticeListener())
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
	var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
	o.supervising = func(_ *supervisor, facts func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		apply = facts
	}
	d := startDaemon(t, cfg, o)
	setDispatchStatus(t, board.base, issue.Key, "todo")
	initial, _ := settled(t, d, "grant the issue its one slot", func(state api.State) bool {
		return slices.Equal(state.Admission.Active, []string{issue.Key})
	})
	t.Logf("initial admission = %v, phase = %s", initial.Admission.Active, initial.Issues[issue.Key].Phase)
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
	if retained {
		declareRetainedWait(t, built.store.Pool(), apply, issue.Key, initial.Issues[issue.Key].Generation, request)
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
			a.shim.send(shimwire.AgentEnd{})
			a.shim.send(shimwire.PromptResult{ID: a.prompt.ID, AgentInvoked: true})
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
	startWork("c")
	after, readErr = readSlot()
	if readErr != nil || after != original {
		t.Fatalf("slot changed across C's start: before %+v, after %+v, read error %v", original, after, readErr)
	}
	t.Logf("C started under the original slot %d from transaction %s", after.index, after.writer)
	if !retained && status != http.StatusOK {
		t.Fatalf("declare the current task's actual wait: got %d %s, want 200", status, body)
	}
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

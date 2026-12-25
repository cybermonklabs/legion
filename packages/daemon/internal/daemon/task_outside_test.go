package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTaskDependencyWakeUsesReceivingIssueRevision(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	issue := r.key(1)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if cutoverSnapshot(req, issue) {
			writeCutoverSnapshot(t, w, r.cfg.Project, issue, 4)
			return true
		}
		return false
	})
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	seen := make(chan intake.IssueHint, 1)
	w := &workflowRuntime{pool: r.st.Pool(), dispatch: client, dispatchProject: r.cfg.Project, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(_ context.Context, _ dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		seen <- hint
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers := startTaskQueueReceiver(t, t.Context(), r, client, queue.offer, queue.configureIntake)
	defer consumers.Close()
	event := r.event(issue, "workflow.task.dependency_changed", 4, busPerson, map[string]any{"source_issue": "SOURCE-102", "source_revision": 103})
	through := r.publish(event)
	hint := testwait.ReceiveWithin(t, taskCutoverObservation, "dependency notification", "wake the issue that owns the waiting task", seen)
	if hint.Issue != issue || hint.Revision != 4 || !hint.Reload {
		t.Fatalf("dependency notification reached the wrong issue or revision: %+v", hint)
	}
	r.handled(through)
}

func TestOutsideTaskSourceEventsUseTheExistingIssueWorker(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	queue, applied := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, true)
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	consumers := startTaskQueueReceiver(t, t.Context(), r, client, queue.offer, queue.configureIntake)
	defer consumers.Close()
	if err := queue.readRoster(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertOutsideTaskQueueSnapshot(t, testwait.ReceiveWithin(t, taskCutoverObservation, "outside roster read", "seed only the held source", applied), run)
	unheld := r.event("SOURCE-103", "workflow.task.changed", 400, busPerson, map[string]any{"task": "other"})
	r.publishForeign(unheld)
	held := r.event("SOURCE-102", "workflow.task.changed", 8, busPerson, map[string]any{"task": "needed"})
	through := r.publishForeign(held)
	assertOutsideTaskQueueSnapshot(t, testwait.ReceiveWithin(t, taskCutoverObservation, "held outside source event", "the same Dispatch consumer must wake its issue worker", applied), run)
	r.handled(through)
	assertOutsideTaskQueueAdmission(t, r, team)
}

func TestOutsideTaskWakeSurvivesARestartBeforeDispatchCommitsTheTake(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	if _, err := r.st.ReserveOutsideTaskTake(t.Context(), team, run, "SOURCE-102", "needed", 7, `{}`); err != nil {
		t.Fatal(err)
	}
	queue, applied := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, true, func(w http.ResponseWriter, req *http.Request) bool {
		if !outsideTaskRosterRequest(req, r.cfg.Project) {
			return false
		}
		writeOutsideTaskTestJSON(t, w, map[string]any{"grants": []any{}})
		return true
	})
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	consumers := startTaskQueueReceiver(t, t.Context(), r, client, queue.offer, queue.configureIntake)
	defer consumers.Close()
	if err := queue.readRoster(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-applied:
		t.Fatal("a pending take alone reached the worker")
	default:
	}
	grant := r.event("SOURCE-102", "workflow.task.changed", 8, busPerson, map[string]any{"task": "needed"})
	through := r.publishForeign(grant)
	assertOutsideTaskQueueSnapshot(t, testwait.ReceiveWithin(t, taskCutoverObservation, "grant after restart", "the boot roster did not contain the late grant", applied), run)
	r.handled(through)
}

func TestOutsideTaskWakeSurvivesTheTakeRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		fresh     bool
		wantTakes int32
	}{
		{name: "new take", fresh: true, wantTakes: 1},
		{name: "current grant"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newBusRig(t)
			team, run := seedOutsideTaskQueueTeam(t, r)
			const sourceIssue = "SOURCE-102"
			const attempt = "6977ccca-4b0c-4ab2-9aca-4cbd47791156"
			var takes atomic.Int32
			queue, applied := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, true, func(w http.ResponseWriter, req *http.Request) bool {
				if req.Method != http.MethodPost || req.URL.Path != "/api/v2/issues/SOURCE-102/tasks/needed/take" {
					return false
				}
				takes.Add(1)
				writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: "needed", Attempt: attempt, TeamRun: run})
				return true
			})
			ctx := t.Context()
			source, err := queue.client.WorkflowSnapshot(ctx, sourceIssue)
			if err != nil {
				t.Fatal(err)
			}
			if row.fresh {
				source.Tasks[1].Ready = true
				source.Tasks[1].Attempt, source.Tasks[1].TeamRun = "", ""
				source.Attempts = nil
			}
			entered, release := make(chan struct{}), make(chan struct{})
			if accepted, err := queue.engine.Offer(ctx, engine.Task{
				Name: "hold the source issue worker", Keys: []engine.Key{engine.Issue(sourceIssue)}, Root: engine.NoTree(),
				Open: func(ctx context.Context) error {
					close(entered)
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				},
			}, nil); err != nil || !accepted {
				t.Fatalf("hold the source issue worker: accepted=%v, error=%v", accepted, err)
			}
			testwait.ReceiveWithin(t, taskCutoverObservation, "held source issue worker", "serialize reconciliation behind the HTTP reply", entered)
			request, cancel := context.WithCancel(ctx)
			defer cancel()
			check := func(context.Context, string, dispatch.WorkflowTask, ghrepo.Repository) error { return nil }
			granted, err := queue.takeOutsideTask(request, team, run, source, "needed", check, request.Err)
			if err != nil || granted.Attempt != attempt || takes.Load() != row.wantTakes {
				t.Fatalf("take returned %+v, %v after %d POSTs", granted, err, takes.Load())
			}
			cancel()
			close(release)
			snapshot := testwait.ReceiveWithin(t, taskCutoverObservation, "source reconciliation after the request ended", "the confirmed source grant must reach apply", applied)
			assertOutsideTaskQueueSnapshot(t, snapshot, run)
		})
	}
}

func TestOutsideTaskTakeChecksCapabilityBeforeDispatch(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	var takes atomic.Int32
	requests := make(chan dispatch.TaskTake, 2)
	queue, _ := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, false, func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodPost || req.URL.Path != "/api/v2/issues/SOURCE-102/tasks/other/take" {
			return false
		}
		var input dispatch.TaskTake
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
			t.Errorf("decode take: %v", err)
		}
		requests <- input
		if takes.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: "other", Attempt: "6977ccca-4b0c-4ab2-9aca-4cbd47791156", TeamRun: run})
		return true
	})
	ctx := t.Context()
	source, err := queue.client.WorkflowSnapshot(ctx, "SOURCE-102")
	if err != nil {
		t.Fatal(err)
	}
	authorize := func() error { return ctx.Err() }
	check := func(ctx context.Context, issue string, task dispatch.WorkflowTask, repo ghrepo.Repository) error {
		if issue != "SOURCE-102" || task.Role != "implementer" || repo.String() != liveRepo {
			return fmt.Errorf("capability check received %s %s %s", issue, task.Role, repo)
		}
		return ctx.Err()
	}
	disabled := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(disabled, []byte("git"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, unavailable := range []struct{ name, path string }{{"disabled", disabled}, {"missing", ""}} {
		s := supervision{cfg: r.cfg, plan: plan{tools: map[string]string{"git": unavailable.path}}}
		s.cfg.Runtime.Name = "tmux"
		_, err := queue.takeOutsideTask(ctx, team, run, source, "other", s.outsideTaskCapability(queue.work), authorize)
		if err == nil || !strings.Contains(err.Error(), "git is unavailable") || takes.Load() != 0 {
			t.Fatalf("%s tool submitted a take or returned the wrong refusal: got %d writes, %v", unavailable.name, takes.Load(), err)
		}
	}
	source.Tasks[0].DependencyInputs = []dispatch.WorkflowDependencyInput{{Issue: "INPUT-17", Evidence: "verified"}}
	if _, err := queue.takeOutsideTask(ctx, team, run, source, "other", check, authorize); err == nil {
		t.Fatal("the simulated lost take answer was accepted")
	}
	source.Tasks[0].ReadinessRevision++
	source.Tasks[0].DependencyInputs = []dispatch.WorkflowDependencyInput{{Issue: "INPUT-18", Evidence: "new"}}
	granted, err := queue.takeOutsideTask(ctx, team, run, source, "other", check, authorize)
	if err != nil {
		t.Fatal(err)
	}
	first, replay := <-requests, <-requests
	for _, req := range []dispatch.TaskTake{first, replay} {
		if req.TeamIssue != team || req.TeamRun != run || req.RequestID == "" || req.ReadinessRevision != 7 ||
			req.Capability == nil || req.Capability.Repository != liveRepo || req.Capability.Role != "implementer" ||
			len(req.DependencyInputs) != 1 || req.DependencyInputs[0].Issue != "INPUT-17" || req.DependencyInputs[0].Evidence != "verified" {
			t.Fatalf("outside take lost its source scope or saved readiness: %+v", req)
		}
	}
	if first.RequestID != replay.RequestID {
		t.Fatalf("lost take answer replaced request %s with %s", first.RequestID, replay.RequestID)
	}
	source.Tasks[0].Ready = false
	source.Tasks[0].Attempt, source.Tasks[0].TeamRun = granted.Attempt, run
	source.Attempts = []dispatch.WorkflowAttempt{{
		ID: granted.Attempt, Task: "other", TaskKey: "other", TeamRun: run, TeamProject: r.cfg.Project, TeamIssue: team, Current: true,
	}}
	repeated, err := queue.takeOutsideTask(ctx, team, run, source, "other", check, authorize)
	if err != nil || repeated != granted || takes.Load() != 2 {
		t.Fatalf("repeat of held grant = %+v, %v, total takes = %d", repeated, err, takes.Load())
	}
	revoked := errors.New("the architect grant was revoked")
	repeated, err = queue.takeOutsideTask(ctx, team, run, source, "other", check, func() error { return revoked })
	if !errors.Is(err, revoked) || repeated.Attempt != "" || takes.Load() != 2 {
		t.Fatalf("the former architect got a grant or submitted another take: %+v, %v, total takes = %d", repeated, err, takes.Load())
	}
	source.Attempts[0].TeamIssue = r.key(2)
	if _, err := queue.takeOutsideTask(ctx, team, run, source, "other", check, authorize); !errors.Is(err, store.ErrTaskCustodyChanged) || takes.Load() != 2 {
		t.Fatalf("another team's attempt was returned or submitted: %v, total takes = %d", err, takes.Load())
	}
}

func TestOutsideTaskTakeRechecksTheArchitectAfterReadsAndBeforeDispatch(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	var takes atomic.Int32
	queue, _ := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, false, func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodPost || req.URL.Path != "/api/v2/issues/SOURCE-102/tasks/other/take" {
			return false
		}
		takes.Add(1)
		w.WriteHeader(http.StatusForbidden)
		return true
	})
	ctx := t.Context()
	source, err := queue.client.WorkflowSnapshot(ctx, "SOURCE-102")
	if err != nil {
		t.Fatal(err)
	}
	revoked := errors.New("the architect grant was revoked")
	for _, after := range []int{1, 2} {
		checks := 0
		measured := false
		check := func(context.Context, string, dispatch.WorkflowTask, ghrepo.Repository) error {
			measured = true
			return nil
		}
		authorize := func() error {
			if !measured {
				t.Fatal("the runner checked authority before it finished reading capabilities")
			}
			checks++
			if checks == after {
				return revoked
			}
			return nil
		}
		if _, err := queue.takeOutsideTask(ctx, team, run, source, "other", check, authorize); !errors.Is(err, revoked) || takes.Load() != 0 {
			t.Fatalf("revocation at check %d returned %v and submitted %d takes", after, err, takes.Load())
		}
		var reserved int
		if err := r.st.Pool().QueryRow(ctx, `select count(*) from task_take_requests where issue = 'SOURCE-102'`).Scan(&reserved); err != nil || reserved != after-1 {
			t.Fatalf("revocation at check %d left %d reservations, error %v", after, reserved, err)
		}
	}
}

func TestOutsideTaskLaunchRequiresConfirmationForTheOriginalAttempt(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	var wrote atomic.Int32
	var bindings = make(chan report.Binding, 2)
	const attempt = "6977ccca-4b0c-4a92-9aca-4cbd47791156"
	queue, _ := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, true, func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodPut || req.URL.Path != "/api/v2/issues/SOURCE-102/runs/"+attempt+"/launches/1" {
			return false
		}
		var binding report.Binding
		if err := json.NewDecoder(req.Body).Decode(&binding); err != nil {
			t.Errorf("read the confirmation: %v", err)
		}
		bindings <- binding
		if wrote.Add(1) == 1 {
			w.WriteHeader(http.StatusConflict)
			return true
		}
		writeOutsideTaskTestJSON(t, w, report.Confirmation{
			Placement: &report.Placement{Workspace: "worktree", PlaceKey: "needed", Repository: liveRepo},
		})
		return true
	})
	ctx := t.Context()
	source, err := queue.client.WorkflowSnapshot(ctx, "SOURCE-102")
	if err != nil {
		t.Fatal(err)
	}
	source.Tasks[1].Attempt, source.Attempts[0].ID = attempt, attempt
	token, err := claim.NewToken(r.project, source.Issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	worker := supervise.Claim{Token: token, Issue: source.Issue, Tree: team, Project: r.project, Role: claim.RoleImplementer}
	launch := claim.TaskLaunch{Issue: source.Issue, Task: "needed", Attempt: attempt, Launch: 1}
	stale := launch
	stale.Attempt = "c04b9381-9d94-4d97-abac-9c0a0309e536"
	if _, err := queue.confirmOutsideTaskLaunch(ctx, source, stale, worker, report.Binding{}); !errors.Is(err, store.ErrTaskCustodyChanged) || wrote.Load() != 0 {
		t.Fatalf("stale attempt reached confirmation: %v, %d writes", err, wrote.Load())
	}
	if _, err := queue.confirmOutsideTaskLaunch(ctx, source, launch, worker, report.Binding{}); err == nil {
		t.Fatal("Dispatch refused confirmation and a launch was returned")
	}
	unconfirmed, err := r.st.ReadTaskLaunch(ctx, launch, run)
	if err != nil || unconfirmed.Placement != nil {
		t.Fatalf("refused confirmation was recorded: %+v, %v", unconfirmed, err)
	}
	confirmed, err := queue.confirmOutsideTaskLaunch(ctx, source, launch, worker, report.Binding{})
	if err != nil || confirmed.Placement == nil || confirmed.TaskLaunch != launch || confirmed.BindingID != unconfirmed.BindingID {
		t.Fatalf("the exact launch did not recover its saved binding: %+v, %v", confirmed, err)
	}
	first, replay := <-bindings, <-bindings
	if first != replay || replay.TeamRun != run || replay.ReadinessRevision != 8 || replay.Repository != liveRepo || replay.BindingID == "" {
		t.Fatalf("confirmation changed its source and executing proof: %+v, %+v", first, replay)
	}
}

func TestOutsideTaskReleaseWaitsForItsDetachedWriter(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	const sourceKey = "SOURCE-102"
	const task = "needed"
	const attempt = "6977ccca-4b0c-4a92-9aca-4cbd47791156"
	var closes, opens atomic.Int32
	queue, _ := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, true, func(w http.ResponseWriter, req *http.Request) bool {
		switch req.URL.Path {
		case "/api/v2/issues/SOURCE-102/tasks/needed/release/close":
			var input dispatch.TaskReleaseClose
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.TeamRun != run || input.Attempt != attempt {
				t.Errorf("close did not name the original attempt and executing run: %+v, %v", input, err)
			}
			closes.Add(1)
			stamp := time.Now()
			writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: task, ReleaseID: "release", ClosedAt: &stamp,
				Launches: []dispatch.TaskLaunchEnd{{Attempt: attempt, Number: 1}}})
			return true
		case "/api/v2/issues/SOURCE-102/tasks/needed/release/open":
			var input dispatch.TaskReleaseOpen
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.ReleaseID != "release" || input.TeamRun != run ||
				len(input.Ended) != 1 || input.Ended[0] != (dispatch.TaskLaunchEnd{Attempt: attempt, Number: 1}) {
				t.Errorf("open did not carry the original launch end: %+v, %v", input, err)
			}
			opens.Add(1)
			writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: task, ReleaseID: "release", Launches: []dispatch.TaskLaunchEnd{}})
			return true
		default:
			return false
		}
	})
	ctx := t.Context()
	source, err := queue.client.WorkflowSnapshot(ctx, sourceKey)
	if err != nil {
		t.Fatal(err)
	}
	source.Tasks[1].Attempt, source.Attempts[0].ID = attempt, attempt
	token, err := claim.NewToken(r.project, sourceKey, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	writer, helper := outsideTestWriter(t), outsideTestWriter(t)
	worker := supervise.Claim{Token: token, Issue: sourceKey, Tree: team, Project: r.project, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateIdle, Session: "worker-session", BootTokenHash: supervise.HashBootToken("boot"),
		Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: fmt.Sprint(writer.Process.Pid),
			Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}}
	if err := r.st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	identity := claim.TaskLaunch{Issue: sourceKey, Task: task, Attempt: attempt, Launch: 1}
	saved, err := r.st.ReserveTaskLaunch(ctx, identity, run, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskConfirmation(ctx, saved, report.Placement{Workspace: "worktree", Repository: liveRepo, PlaceKey: task}, worker.Session); err != nil {
		t.Fatal(err)
	}
	if err := r.st.BindTaskProcess(ctx, saved, worker.Generation); err != nil {
		t.Fatal(err)
	}
	end := func(_ context.Context, launch store.SavedTaskLaunch) (bool, error) {
		if launch.TaskLaunch != identity || launch.ProcessGeneration != worker.Generation || launch.Claim != token {
			return false, fmt.Errorf("release asked about another process: %+v", launch)
		}
		return writer.ProcessState != nil, nil
	}
	home, err := newTaskIssueQueue(&workflowRuntime{pool: r.st.Pool(), bootStore: r.st, dispatchProject: "SOURCE", log: quietLogger(), now: time.Now}, queue.client, queue.apply)
	if err != nil {
		t.Fatal(err)
	}
	if err := home.releaseOutsideTask(ctx, source, task, end); !errors.Is(err, store.ErrTaskCustodyChanged) || closes.Load() != 0 {
		t.Fatalf("parked source tried to release the executing team's work: %v, %d closes", err, closes.Load())
	}
	if _, err := r.st.Pool().Exec(ctx, `update issues set status = 'backlog' where key = $1`, team); err != nil {
		t.Fatal(err)
	}
	if err := writer.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("the detached task writer was never alive: %v", err)
	}
	if err := queue.releaseOutsideTask(ctx, source, task, end); err != nil || closes.Load() != 1 || opens.Load() != 0 {
		t.Fatalf("while writer ran: %d closes, %d opens, %v", closes.Load(), opens.Load(), err)
	}
	if err := writer.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := writer.Wait(); err == nil || writer.ProcessState == nil {
		t.Fatalf("writer did not report its termination: %v", err)
	}
	worker.ProcessEnded = supervise.EndedProcess{At: time.Now(), Generation: worker.Generation, Incarnation: worker.Locator.Incarnation}
	if err := r.st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	if err := helper.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("the unrelated helper ended before release: %v", err)
	}
	if err := queue.releaseOutsideTask(ctx, source, task, end); err != nil || opens.Load() != 1 {
		t.Fatalf("after only the task writer ended: %d opens, %v", opens.Load(), err)
	}
}

func outsideTestWriter(t *testing.T) *exec.Cmd {
	t.Helper()
	child := exec.CommandContext(t.Context(), "/bin/sleep", "300")
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	return child
}

func writeOutsideTaskTestJSON(t *testing.T, w http.ResponseWriter, body any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Errorf("write Dispatch response: %v", err)
	}
}

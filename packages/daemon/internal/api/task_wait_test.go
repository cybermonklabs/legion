package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	nativeWaitIssue        = "LEGION-208"
	nativeWaitTask         = "check"
	nativeWaitAttempt      = "209db86a-35ed-4f17-a283-25dc38cccd76"
	nativeWaitOtherAttempt = "6f0e3c52-8a4b-4d0e-9b8e-2c1d7a5f4e31"
)

// taskWaitAuthority is the Dispatch side of the native wait gate. It shows the attempts the test
// sets beside the rest of the issue's workflow, and keeps each declaration that reaches it.
type taskWaitAuthority struct {
	*taskDeliveryAuthority
	mu       sync.Mutex
	attempts []dispatch.WorkflowAttempt
	rest     dispatch.WorkflowSnapshot
	declared []report.TaskWaitDeclaration
}

func (a *taskWaitAuthority) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	snapshot := a.rest
	snapshot.Issue, snapshot.Attempts = issue, append(slices.Clone(a.attempts), a.rest.Attempts...)
	return snapshot, nil
}

func (a *taskWaitAuthority) DeclareTaskWait(_ context.Context, _, id string, in report.TaskWaitDeclaration) (report.TaskWait, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.declared = append(a.declared, in)
	return report.TaskWait{ID: id, Task: in.Task, Attempt: in.Attempt, Launch: in.Launch, Session: in.Session,
		WaitingOn: in.WaitingOn, WakeAt: in.WakeAt, DeclaredAt: time.Now().UTC().Truncate(time.Microsecond), Current: true}, nil
}

func (a *taskWaitAuthority) EndTaskWait(context.Context, string, string, report.TaskWaitEnd) (report.TaskWait, error) {
	return report.TaskWait{}, errors.New("no test in this file ends a task wait")
}

func (a *taskWaitAuthority) show(attempts ...dispatch.WorkflowAttempt) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.attempts = attempts
}

func (a *taskWaitAuthority) declarations() []report.TaskWaitDeclaration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.declared)
}

type nativeWaitWorker struct {
	h          *pauseHarness
	worker     liveClaim
	machine    *supervise.Machine
	launch     claim.TaskLaunch
	proof      report.TaskWaitProof
	generation uint64
	authority  *taskWaitAuthority
}

// newNativeWaitWorker starts a tester claim whose process holds launch 1 of one native attempt
// and has confirmed that launch's task, as TestClaimOwedFollowsNativeTaskLaunch sets it up.
func newNativeWaitWorker(t *testing.T) *nativeWaitWorker {
	t.Helper()
	return newNativeTaskWaitWorker(t, claim.RoleTester, nativeWaitTask)
}

func newNativeTaskWaitWorker(t *testing.T, role claim.Role, task string) *nativeWaitWorker {
	t.Helper()
	ctx := t.Context()
	h := newPauseHarness(t)
	seedIssueAt(t, h.harness, nativeWaitIssue, phase.Admitted)
	worker := newLiveClaim(t, h.harness, nativeWaitIssue, role)
	machine := machineOf(t, worker)
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
		t.Fatal(err)
	}
	take, err := h.store.ReserveTaskTake(ctx, nativeWaitIssue, task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTaskTake(ctx, take, nativeWaitAttempt); err != nil {
		t.Fatal(err)
	}
	launch := claim.TaskLaunch{Issue: nativeWaitIssue, Task: task, Attempt: nativeWaitAttempt, Launch: 1}
	saved, err := h.store.ReserveTaskLaunch(ctx, launch, take.TeamRun, worker.token)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordTaskSession(ctx, saved, worker.session); err != nil {
		t.Fatal(err)
	}
	generation := machine.Claim().Generation
	if err := h.store.BindTaskProcess(ctx, saved, generation); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: worker.token, ID: saved.BindingID, Task: "Inspect the test output.",
		PlanTask: task, TaskLaunch: &launch, TaskLaunchProof: saved.TaskLaunchProof}); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: worker.token, DeliveryID: saved.BindingID}); err != nil {
		t.Fatal(err)
	}
	authority := &taskWaitAuthority{taskDeliveryAuthority: &taskDeliveryAuthority{launch: launch, proof: saved.TaskLaunchProof, session: worker.session}}
	attempt := nativeWaitAttemptOf(nativeWaitAttempt, saved.TeamRun, true, dispatch.WorkflowLaunch{Number: 1, Session: worker.session})
	attempt.TaskKey = task
	authority.show(attempt)
	options := h.pauseOptions(h.svc)
	options.Dispatch = authority
	h.harness.serveWith(options)
	return &nativeWaitWorker{h: h, worker: worker, machine: machine, launch: launch, generation: generation, authority: authority,
		proof: report.TaskWaitProof{Task: task, Attempt: nativeWaitAttempt, Launch: 1, Session: worker.session,
			TeamRun: saved.TeamRun, BindingID: saved.BindingID}}
}

func nativeWaitAttemptOf(id, team string, current bool, launches ...dispatch.WorkflowLaunch) dispatch.WorkflowAttempt {
	return dispatch.WorkflowAttempt{ID: id, TaskKey: nativeWaitTask, TeamRun: team, Current: current, Launches: launches}
}

func (w *nativeWaitWorker) declare(secret string) *httptest.ResponseRecorder {
	w.h.t.Helper()
	return w.h.request(http.MethodPost, "/legion/v1/claims/wait", WaitRequest{
		ClaimToken: w.worker.token, SessionID: w.worker.session, Secret: secret, WaitingOn: "the external check",
		WakeAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}, nil)
}

// taken declares a wait and requires that the daemon took it for this exact launch and sent
// Dispatch this launch's exact proof as the declaration numbered want.
func (w *nativeWaitWorker) taken(t *testing.T, when string, want int) {
	t.Helper()
	response := w.declare(w.worker.secret)
	if response.Code != http.StatusOK {
		t.Fatalf("a wait declared %s = %d %s, want 200", when, response.Code, response.Body)
	}
	var answer WaitResponse
	decodeInto(t, response, &answer)
	view := answer.Wait
	if view == nil || view.ID == "" || view.Kind != "task" || view.Issue != nativeWaitIssue || view.Claim != w.worker.token ||
		view.Task != w.launch.Task || view.TaskAttempt != nativeWaitAttempt || view.TaskLaunch != w.launch.Launch {
		t.Fatalf("a wait declared %s = %+v, want a task wait of attempt %s launch %d", when, view, nativeWaitAttempt, w.launch.Launch)
	}
	declared := w.authority.declarations()
	if len(declared) != want || declared[want-1].TaskWaitProof != w.proof {
		t.Fatalf("a wait declared %s sent Dispatch %+v, want declaration %d with proof %+v", when, declared, want, w.proof)
	}
}

// refusedWait declares a wait with the claim's current secret and requires the daemon's 409
// WAIT_NOT_OPEN_PHASE with nothing sent to Dispatch.
func (w *nativeWaitWorker) refusedWait(t *testing.T, when string) {
	t.Helper()
	refused(t, w.declare(w.worker.secret), http.StatusConflict, "WAIT_NOT_OPEN_PHASE")
	if declared := w.authority.declarations(); len(declared) != 0 {
		t.Fatalf("a wait declared %s sent Dispatch %+v, want nothing", when, declared)
	}
}

func TestAnOutsideTaskWaitDoesNotReadAsEmpty(t *testing.T) {
	t.Parallel()
	w := newNativeWaitWorker(t)
	now := time.Now().UTC()
	outside := report.TaskWait{ID: "outside-wait", Task: nativeWaitTask, Attempt: nativeWaitOtherAttempt,
		Launch: 1, Session: "outside-session", WaitingOn: "the external check", DeclaredAt: now, WakeAt: now.Add(time.Hour), Current: true}
	local := outside
	local.ID, local.Attempt, local.Session = "local-wait", nativeWaitAttempt, w.worker.session
	s := server{pool: w.h.store.Pool(), supervisor: w.h.supervisor}
	const issueWithNoLocalLaunch = "LEGION-219"
	for _, tc := range []struct {
		key  string
		want []string
		rows []dispatch.WorkflowWait
	}{
		{issueWithNoLocalLaunch, nil, []dispatch.WorkflowWait{{ID: outside.ID, Current: true, TaskWait: &outside}}},
		{nativeWaitIssue, []string{local.ID}, []dispatch.WorkflowWait{
			{ID: outside.ID, Current: true, TaskWait: &outside}, {ID: local.ID, Current: true, TaskWait: &local},
		}},
	} {
		w.authority.rest.People = &dispatch.WorkflowPeople{Waits: tc.rows}
		issues := map[string]Issue{tc.key: {Key: tc.key}}
		_ = s.readStandingTaskWaits(t.Context(), w.authority, issues, []string{tc.key})
		got := issues[tc.key]
		var ids []string
		for _, wait := range got.Waits {
			ids = append(ids, wait.ID)
		}
		if !got.TaskWaitsUnavailable || !slices.Equal(ids, tc.want) {
			t.Errorf("%s: waits %v, incomplete %t; want %v with the outside wait marked unread", tc.key, ids, got.TaskWaitsUnavailable, tc.want)
		}
	}
}

type waitCandidateAuthority struct {
	*taskWaitAuthority
	candidates []string
	projects   []string
	reads      []string
}

func (a *waitCandidateAuthority) TaskWaitCandidates(_ context.Context, project string) ([]string, error) {
	a.projects = append(a.projects, project)
	return a.candidates, nil
}

func (a *waitCandidateAuthority) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	a.mu.Lock()
	a.reads = append(a.reads, key)
	a.mu.Unlock()
	return a.taskWaitAuthority.WorkflowSnapshot(ctx, key)
}

func TestProjectStateReadsOnlyTheProjectsTaskWaitCandidates(t *testing.T) {
	t.Parallel()
	w := newNativeWaitWorker(t)
	now := time.Now().UTC()
	const outsideIssue = "LEGION-219"
	outside := report.TaskWait{ID: "outside-wait", Task: nativeWaitTask, Attempt: nativeWaitOtherAttempt,
		Launch: 1, Session: "outside-session", WaitingOn: "the external check", DeclaredAt: now, WakeAt: now.Add(time.Hour), Current: true}
	w.authority.rest.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: outside.ID, Current: true, TaskWait: &outside}}}
	reader := &waitCandidateAuthority{taskWaitAuthority: w.authority}
	projection := map[string]Issue{outsideIssue: {Key: outsideIssue, Status: "in_progress"}}
	for i := range 1024 {
		key := fmt.Sprintf("LEGION-%d", 1000+i)
		projection[key] = Issue{Key: key, Status: "done"}
	}
	opts := w.h.pauseOptions(w.h.svc)
	opts.Dispatch, opts.State = reader, fakeSource{state: State{Issues: projection}}
	opts.StateTransactions = w.h.store.Pool()
	w.h.harness.serveWith(opts)
	projectState := func() State {
		t.Helper()
		response := w.h.operator(http.MethodGet, "/legion/v1/state", nil)
		if response.Code != http.StatusOK {
			t.Fatalf("read project state: %d %s", response.Code, response.Body)
		}
		var state State
		decodeInto(t, response, &state)
		return state
	}
	if got := projectState().Issues[outsideIssue]; got.TaskWaitsUnavailable || len(reader.reads) != 0 ||
		!slices.Equal(reader.projects, []string{testDispatchProject}) {
		t.Fatalf("empty candidacy did not read as empty: %+v; project reads %v, issue reads %d", got, reader.projects, len(reader.reads))
	}
	reader.candidates = []string{"OTHER-1", outsideIssue}
	if got := projectState().Issues[outsideIssue]; !got.TaskWaitsUnavailable ||
		!slices.Equal(reader.projects, []string{testDispatchProject, testDispatchProject}) || !slices.Equal(reader.reads, []string{outsideIssue}) {
		t.Fatalf("foreign launch does not read as incomplete or read beyond the project: %+v; project reads %v, issue reads %v",
			got, reader.projects, reader.reads)
	}
	response := w.h.operator(http.MethodGet, "/legion/v1/issues/"+outsideIssue+"/record", nil)
	var record Issue
	if response.Code != http.StatusOK {
		t.Fatalf("read exact issue: %d %s", response.Code, response.Body)
	}
	decodeInto(t, response, &record)
	if !record.TaskWaitsUnavailable || !slices.Equal(reader.projects, []string{testDispatchProject, testDispatchProject}) ||
		!slices.Equal(reader.reads, []string{outsideIssue, outsideIssue}) {
		t.Fatalf("exact read = %+v; project reads %v, issue reads %v", record, reader.projects, reader.reads)
	}
}

func TestANativeTaskWaitIsTakenWhileItsProviderRetryIsPending(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := newNativeWaitWorker(t)
	w.taken(t, "with the launch's task confirmed", 1)

	if err := w.machine.Handle(ctx, supervise.StreamTurnEnd{Claim: w.worker.token}); err != nil {
		t.Fatal(err)
	}
	if err := w.machine.Handle(ctx, supervise.StreamPromptResult{Claim: w.worker.token, DeliveryID: w.proof.BindingID,
		AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529}); err != nil {
		t.Fatal(err)
	}
	pending := w.machine.Claim().Pending
	if pending == nil || pending.ID != w.proof.BindingID || !pending.ConfirmedAt.IsZero() || pending.ProviderErrorRetries != 1 ||
		pending.TaskLaunch == nil || *pending.TaskLaunch != w.launch {
		t.Fatalf("after the provider error the claim holds %+v, want launch %+v kept unconfirmed with one retry counted", pending, w.launch)
	}
	w.taken(t, "while the launch's provider retry is pending", 2)
}

// v-check-wait: the issue's pull request merged into the
// protected base, the issue has no production check, and its after-merge check has no pass. The
// issue's architect, which still holds launch 1 of the issue's @plan attempt, declares its wait for
// that check. The daemon takes it as a task wait of that launch and sends Dispatch that launch's
// proof; it does not refuse the architect's wait as a wait outside an open phase.
func TestAnArchitectWaitsForTheAfterMergeCheckOnceItsPullRequestMerged(t *testing.T) {
	t.Parallel()
	w := newNativeTaskWaitWorker(t, claim.RoleArchitect, "@plan")
	head, merge := "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	w.authority.mu.Lock()
	w.authority.rest = dispatch.WorkflowSnapshot{Project: testDispatchProject, Open: true, Labeled: true, Status: "testing",
		PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Role: "architect", Attempt: nativeWaitAttempt, TeamRun: w.proof.TeamRun},
		Tasks:    []dispatch.WorkflowTaskSlot{{ID: "build", Key: "build", Role: "implementer", Attempt: nativeWaitOtherAttempt, TeamRun: w.proof.TeamRun}},
		Attempts: []dispatch.WorkflowAttempt{{ID: nativeWaitOtherAttempt, Task: "build", TaskKey: "build", TeamRun: w.proof.TeamRun,
			Current: true, Delivered: true, Report: &report.Receipt{}, Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "ses-implementer"}}}},
		PullRequests: []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: 42, Head: head, Merge: merge, State: "merged",
			Base: "main", Protected: true}},
		Checks: []dispatch.WorkflowCheckSet{{Repository: "acme/widgets", Head: merge, Serial: 3, Current: true,
			Checks: []dispatch.WorkflowCheck{{ID: "after-merge", State: "unknown"}}}},
	}
	w.authority.mu.Unlock()
	w.taken(t, "by the architect after the protected merge, with the after-merge check pending", 1)
}

func TestNewsEndsATaskWaitAsInterruptedUntilItsTimeIsOver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		left time.Duration
		want report.WaitEndReason
	}{
		{name: "news before the wake time", left: time.Microsecond, want: "interrupted"},
		{name: "news at the wake time", want: "deadline"},
		{name: "news after the wake time", left: -time.Second, want: "deadline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const waitID = "a-declared-wait"
			w := newNativeWaitWorker(t)
			now := time.Now().UTC().Truncate(time.Microsecond)
			authority := &retryWaitAuthority{taskWaitAuthority: w.authority, st: w.h.store,
				wait: report.TaskWait{ID: waitID, Task: w.launch.Task, Attempt: w.launch.Attempt, Launch: w.launch.Launch, Session: w.worker.session,
					WaitingOn: "the external check", WakeAt: now.Add(tc.left), Current: true}}
			options := w.h.pauseOptions(w.h.svc)
			options.Dispatch, options.Now = authority, func() time.Time { return now }
			w.h.harness.serveWith(options)
			response := w.h.request(http.MethodPost, "/legion/v1/claims/wait-news", WaitNewsRequest{
				ClaimToken: w.worker.token, SessionID: w.worker.session, Secret: w.worker.secret, WaitID: waitID,
			}, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("the news = %d %s, want 200", response.Code, response.Body)
			}
			want := report.TaskWaitEnd{TaskWaitProof: w.proof, EndReason: tc.want}
			if ends := authority.ends(); len(ends) != 1 || ends[0].id != waitID || ends[0].end != want {
				t.Fatalf("the news ended %+v in Dispatch, want the wait %s once with %+v", ends, waitID, want)
			}
		})
	}
}

func TestANativeTaskWaitIsRefusedForAnEarlierLaunchOrGenerationOrAnotherAttempt(t *testing.T) {
	t.Parallel()
	t.Run("an earlier launch of the same attempt", func(t *testing.T) {
		t.Parallel()
		w := newNativeWaitWorker(t)
		w.authority.show(nativeWaitAttemptOf(nativeWaitAttempt, w.proof.TeamRun, true,
			dispatch.WorkflowLaunch{Number: 1, Session: w.worker.session}, dispatch.WorkflowLaunch{Number: 2, Session: w.worker.session}))
		w.refusedWait(t, "after Dispatch started launch 2")
	})
	t.Run("another attempt of the task is current", func(t *testing.T) {
		t.Parallel()
		w := newNativeWaitWorker(t)
		w.authority.show(
			nativeWaitAttemptOf(nativeWaitAttempt, w.proof.TeamRun, false, dispatch.WorkflowLaunch{Number: 1, Session: w.worker.session}),
			nativeWaitAttemptOf(nativeWaitOtherAttempt, w.proof.TeamRun, true, dispatch.WorkflowLaunch{Number: 1, Session: w.worker.session}))
		w.refusedWait(t, "while another attempt is current")
	})
	t.Run("a launch bound to an earlier process generation", func(t *testing.T) {
		t.Parallel()
		w := newNativeWaitWorker(t)
		earlier := w.worker.secret
		w.worker.secret = w.h.registered(w.h.relaunch(w.worker.token), w.worker.session).Secret
		if stored := w.h.stored(w.worker.token); stored.Generation != w.generation+1 || stored.Session != w.worker.session {
			t.Fatalf("after the relaunch the claim is at generation %d with session %q, want %d with %q",
				stored.Generation, stored.Session, w.generation+1, w.worker.session)
		}
		var bound uint64
		if err := w.h.store.Pool().QueryRow(t.Context(), `select process_generation from task_agent_launches
			where issue = $1 and attempt = $2::uuid and launch = $3`, nativeWaitIssue, nativeWaitAttempt, int64(w.launch.Launch)).Scan(&bound); err != nil || bound != w.generation {
			t.Fatalf("launch 1 is bound to process generation %d (%v), want %d", bound, err, w.generation)
		}
		response := w.declare(earlier)
		if response.Code != claim.InvalidSecret.Status {
			t.Fatalf("a wait declared with the earlier process's secret = %d %s, want %d", response.Code, response.Body, claim.InvalidSecret.Status)
		}
		w.refusedWait(t, "by the next process while launch 1 is bound to the earlier one")
	})
}

func TestNewsOfARetainedWaitWhoseIDHoldsASlashEndsOnlyThatWaitOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := newNativeWaitWorker(t)
	const id = "news/for-the-check"
	pool := w.h.store.Pool()
	if _, err := pool.Exec(ctx, `insert into step_starts (issue,generation,task,kind,attempt,claim,started_at,run,entry,branch,role,declared_wait)
		values ($1,1,'default','step',row(1,1)::retained_attempt,$2,now(),'open',1,$3,'tester',
			jsonb_build_object('id', $4::text, 'session', $5::text, 'waitingOn', 'the check result',
				'wakeAt', now() + interval '1 hour', 'declaredAt', now(), 'takenEntry', 1))`,
		nativeWaitIssue, w.worker.token, claim.IssueBranch(nativeWaitIssue), id, w.worker.session); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, imported_at)
		values ($1, 'LEGION', 'f0c3a8de-2a51-4a37-9d43-6c1f5b2e7a90', 1, '[]',
			jsonb_build_object('runs', jsonb_build_array(jsonb_build_object('claim', $2::text, 'run', 'open',
				'declared_wait', jsonb_build_object('id', $3::text, 'session', $4::text)))), now())`,
		nativeWaitIssue, w.worker.token, id, w.worker.session); err != nil {
		t.Fatal(err)
	}
	options := w.h.pauseOptions(w.h.svc)
	options.Dispatch = w.authority
	options.Handlers = []intake.Handler{workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)}
	w.h.harness.serveWith(options)
	type stored struct {
		endedAt   *time.Time
		cause, by string
	}
	read := func() stored {
		t.Helper()
		var s stored
		if err := pool.QueryRow(ctx, `select (declared_wait->>'endedAt')::timestamptz, coalesce(declared_wait->>'endCause', ''),
			coalesce(declared_wait->>'endedBy', '') from retained_runs where issue = $1 and claim = $2 and declared_wait->>'id' = $3`,
			nativeWaitIssue, string(w.worker.token), id).Scan(&s.endedAt, &s.cause, &s.by); err != nil {
			t.Fatalf("read the retained wait %q: %v", id, err)
		}
		return s
	}
	news := func(waitID string) WaitNewsResponse {
		t.Helper()
		response := w.h.request(http.MethodPost, "/legion/v1/claims/wait-news", WaitNewsRequest{
			ClaimToken: w.worker.token, SessionID: w.worker.session, Secret: w.worker.secret, WaitID: waitID,
		}, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("news of %q = %d: %s, want 200", waitID, response.Code, response.Body)
		}
		var answer WaitNewsResponse
		decodeInto(t, response, &answer)
		return answer
	}
	for _, other := range []string{"news", "news/for-another-check", id + "/more"} {
		if answer := news(other); answer.Ended {
			t.Fatalf("news of %q = %+v, want no wait ended: the retained wait's whole id is %q", other, answer, id)
		}
		if s := read(); s.endedAt != nil {
			t.Fatalf("news of %q ended the retained wait %q: %+v", other, id, s)
		}
	}
	if answer := news(id); !answer.Ended {
		t.Fatalf("news of the whole retained id %q = %+v, want its wait ended", id, answer)
	}
	ended := read()
	if ended.endedAt == nil || ended.cause != "news reached the session" || ended.by != "news:"+id {
		t.Fatalf("the retained wait after its news is %+v, want %q ended by that news", ended, id)
	}
	for range 2 {
		if answer := news(id); answer.Ended {
			t.Fatalf("a retry of the news of %q = %+v, want no second end", id, answer)
		}
		if again := read(); again.endedAt == nil || !again.endedAt.Equal(*ended.endedAt) || again.by != ended.by {
			t.Fatalf("a retry of the news of %q changed its end from %+v to %+v", id, ended, again)
		}
	}
	if declared := w.authority.declarations(); len(declared) != 0 {
		t.Fatalf("news of a retained wait declared %+v in Dispatch, want nothing", declared)
	}
}

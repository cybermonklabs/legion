package daemon

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// sessionMachineClock holds every timer until the test fires it, and records each wait the
// supervisor takes before a new launch.
type sessionMachineClock struct {
	*heldClock
	mu    sync.Mutex
	slept []time.Duration
}

func (c *sessionMachineClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.slept = append(c.slept, d)
	c.mu.Unlock()
	return ctx.Err()
}

func (c *sessionMachineClock) liveKinds() map[supervise.TimerKind]int {
	c.heldClock.mu.Lock()
	defer c.heldClock.mu.Unlock()
	live := map[supervise.TimerKind]int{}
	for _, timer := range c.timers {
		if !timer.done {
			live[timer.kind]++
		}
	}
	return live
}

func (c *sessionMachineClock) forget() {
	c.heldClock.mu.Lock()
	defer c.heldClock.mu.Unlock()
	for _, timer := range c.timers {
		timer.done = true
	}
}

func (c *sessionMachineClock) sleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.slept)
}

type sessionMachineState struct {
	State          string
	LaunchFailures int
	EndCause       supervise.EndCause
}

// TestEachTaskSessionRunsFromItsIntentToItsRecordedEndOnRealDispatch selects three tasks of one issue
// (kept, dropped and silent) in a scratch Dispatch and runs them under the real daemon with a runtime
// the test controls. One trigger on the daemon's claims table records every state that each session
// stores. Each connected session reports starting until its one ready makes it running. The process of
// task silent never connects: it fails its starts up to the launch limit, with longer waits, and ends
// exhausted with a worker-died notice for the issue's architect, which never connects either and is
// never exhausted. Task kept declares a wait, the daemon restarts, and the same session in the same
// slot is woken once. Task dropped leaves the selected plan: its assignment ends, the runtime stops its
// process alone and its recorded end names that request; task kept's session exits by itself. Last, an
// hour after its failed launches the architect launches past the limit, and the worker-died notice of
// task silent reaches the architect's role topic once.
func TestEachTaskSessionRunsFromItsIntentToItsRecordedEndOnRealDispatch(t *testing.T) {
	ctx := t.Context()
	const kept, dropped, silent = "kept", "dropped", "silent"
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.AdmissionCap = 2
	cfg.Gates.Design = config.DesignGateOff.Steps()
	listener := newNoticeListener()
	sent := make(chan listenerwire.SendRequest, 8)
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			listener.ServeHTTP(w, r)
			return
		}
		var message listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.HasPrefix(message.Message, "The time of your wait ") {
			select {
			case sent <- message:
			default:
				t.Errorf("excess wait delivery to %s: %s", message.TargetSession, message.Message)
			}
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	scratchProject(t, board.base, cfg.Project, "acme/widgets")
	client := typedPlanDispatchClient(t, cfg)
	var created scratchIssue
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": cfg.Project, "title": "Three task sessions"}, &created)
	issue := created.Key
	task := func(id string) dispatch.WorkflowTask {
		return dispatch.WorkflowTask{ID: id, Role: "tester", Type: "testing", Agent: "tester-" + id, Needs: []string{}, Merges: new(false)}
	}
	if _, err := client.PutTaskPlan(ctx, issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{task(kept), task(dropped), task(silent)},
	}); err != nil {
		t.Fatalf("select the plan of three tasks for %s: %v", issue, err)
	}
	var held outboxHold
	held.hold(issue, record.OutboxKindWaitDue)

	clock := &sessionMachineClock{heldClock: &heldClock{}}
	boot := func() (*daemon, *fake.Runtime, *built) {
		rt, mounted := fake.NewRuntime(), &built{}
		rt.InPod = true
		o := fakeRuntime(rt, mounted)
		o.clock = clock
		o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
		o.holdOutbox, o.outboxSweep = held.holds, 100*time.Millisecond
		return startDaemon(t, cfg, o), rt, mounted
	}
	d, rt, mounted := boot()
	pool := observerPool(t, mounted.store.Pool())
	recordOutboxWrites(t, pool)
	if _, err := pool.Exec(ctx, `
		create table session_machine_states (id bigserial primary key, token text not null, state text not null,
			launch_failures integer not null, end_cause jsonb);
		create function record_session_machine_state() returns trigger language plpgsql as $$
		begin
			insert into session_machine_states (token, state, launch_failures, end_cause)
				values (new.token, case when new.state = 'failed' and new.exhausted_at is not null and new.exhausted_at = new.failed_at
					then 'exhausted' else new.state end, new.launch_failures, new.end_cause);
			return null;
		end $$;
		create trigger record_session_machine_state after insert or update on claims
			for each row execute function record_session_machine_state()`); err != nil {
		t.Fatalf("observe every stored state of the claims: %v", err)
	}
	statesOf := func(token claim.Token) []sessionMachineState {
		t.Helper()
		rows, err := pool.Query(ctx, `select state, launch_failures, coalesce(end_cause, 'null'::jsonb) from session_machine_states
			where token = $1 order by id`, string(token))
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var states []sessionMachineState
		for rows.Next() {
			var s sessionMachineState
			var cause []byte
			if err := rows.Scan(&s.State, &s.LaunchFailures, &cause); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(cause, &s.EndCause); err != nil {
				t.Fatalf("decode the stored end %s: %v", cause, err)
			}
			if len(states) == 0 || !sameSessionState(states[len(states)-1], s) {
				states = append(states, s)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return states
	}
	readSlot := func() (int, time.Time) {
		t.Helper()
		var index int
		var admitted time.Time
		if err := pool.QueryRow(ctx, `select index, admitted_at from slots where issue = $1`, issue).Scan(&index, &admitted); err != nil {
			t.Fatalf("read the admission slot of %s: %v", issue, err)
		}
		return index, admitted.UTC()
	}

	dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "todo", "labels": []string{"legion"}}, nil)
	launches := map[string]store.SavedTaskLaunch{}
	testwait.Eventually(t, "a real launch for each of the three tasks of "+issue, func() bool {
		view := readTypedPlan(t, client, issue)
		for _, id := range []string{kept, dropped, silent} {
			slot := typedPlanSlot(t, view, id)
			if slot.Attempt == "" {
				return false
			}
			launch, found, err := mounted.store.LatestTaskLaunch(ctx, issue, slot.Key, slot.Attempt)
			if err != nil {
				t.Fatal(err)
			}
			if !found || launch.ProcessGeneration == 0 ||
				!slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == launch.Claim }) {
				return false
			}
			launches[id] = launch
		}
		return true
	})
	for _, call := range rt.Calls() {
		t.Logf("runtime call %s of %s (%s of %s) at generation %d", call.Method, call.Spec.Claim, call.Spec.Role, call.Spec.Issue, call.Spec.Generation)
	}
	served := func(d *daemon, token claim.Token) string {
		t.Helper()
		return d.claim(token).State
	}
	var architect claim.Token
	for _, call := range rt.CallsOf("Spawn") {
		if call.Spec.Issue == issue && call.Spec.Role == claim.RoleArchitect {
			architect = call.Spec.Claim
		}
	}
	if architect == "" {
		t.Fatalf("the daemon launched no architect for %s; the runtime saw %v", issue, rt.Methods())
	}
	if got := served(d, architect); got != string(api.ClaimStarting) {
		t.Fatalf("before the process of the architect connected, the reader got state %q, want %q for %s", got, api.ClaimStarting, architect)
	}
	for _, id := range []string{kept, dropped, silent} {
		launch := launches[id]
		if got := served(d, launch.Claim); got != string(api.ClaimStarting) {
			t.Fatalf("before the process of task %s connected, the reader got state %q, want %q for %s",
				id, got, api.ClaimStarting, launch.Claim)
		}
		if launch.Session != "" || launch.EndedAt != nil {
			t.Fatalf("before the process of task %s connected, its saved launch is %+v, want no session and no end", id, launch)
		}
	}

	type connected struct {
		launch store.SavedTaskLaunch
		spec   runtime.SpawnSpec
		shim   *shim
		worker waitWorker
	}
	connect := func(id string) connected {
		t.Helper()
		saved := launches[id]
		spec := lastLaunch(t, rt, saved.Claim)
		sh := dialShim(t, mounted.address, spec.BootToken)
		session, secret := registerLaunch(t, d, spec)
		if got := served(d, saved.Claim); got != string(api.ClaimStarting) {
			t.Fatalf("after the registration of task %s and before its ready, the reader got state %q, want %q", id, got, api.ClaimStarting)
		}
		status, body := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: saved.Claim, SessionID: session, Secret: secret, Generation: spec.Generation,
		}, false)
		if status != http.StatusNoContent {
			t.Fatalf("ready %s = %d %s", saved.Claim, status, body)
		}
		if got := served(d, saved.Claim); got != string(api.ClaimRunning) {
			t.Fatalf("after the one ready of task %s, the reader got state %q, want %q", id, got, api.ClaimRunning)
		}
		prompt := sh.prompt()
		sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
		sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
		testwait.Eventually(t, "the launch of task "+id+" to bind "+session, func() bool {
			bound, found, err := mounted.store.LatestTaskLaunch(ctx, issue, saved.Task, saved.Attempt)
			if err != nil {
				t.Fatal(err)
			}
			if !found || bound.Session != session || bound.BindingID != saved.BindingID || bound.Launch != saved.Launch || bound.EndedAt != nil {
				return false
			}
			saved = bound
			return true
		})
		sh.send(shimwire.AgentEnd{})
		sh.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
		return connected{launch: saved, spec: spec, shim: sh,
			worker: waitWorker{launch: saved, request: api.WaitRequest{ClaimToken: saved.Claim, SessionID: session, Secret: secret}}}
	}
	first := connect(kept)
	states := statesOf(first.launch.Claim)
	running := slices.IndexFunc(states, func(s sessionMachineState) bool { return s.State == string(supervise.StateReady) })
	if running < 1 || slices.ContainsFunc(states[:running], func(s sessionMachineState) bool {
		word := api.ClaimWordOf(supervise.ClaimState(s.State))
		return word != api.ClaimQueued && word != api.ClaimStarting
	}) || api.ClaimWordOf(supervise.ClaimState(states[running-1].State)) != api.ClaimStarting {
		t.Fatalf("task %s stored the states %v, want it wanted, then starting until its one ready", kept, states)
	}
	third := connect(dropped)
	t.Logf("task %s runs in %s and task %s in %s; task %s never connects", kept, first.worker.request.SessionID, dropped, third.worker.request.SessionID, silent)

	silentClaim := launches[silent].Claim
	startsOf := func(rt *fake.Runtime, token claim.Token) int {
		n := 0
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
				n++
			}
		}
		return n
	}
	limit := cfg.LaunchFailureLimit
	var silentServed, architectServed []string
	deadlineReached := func(deadline int, done func() bool) {
		t.Helper()
		for until := time.Now().Add(taskCutoverObservation); !done(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(until) {
				t.Fatalf("deadline %d: task %s is %q after %d launches and the architect %q after %d launches; the runtime saw %v",
					deadline, silent, served(d, silentClaim), startsOf(rt, silentClaim), served(d, architect), startsOf(rt, architect), rt.Methods())
			}
		}
	}
	for deadline := 1; deadline <= limit; deadline++ {
		silentStarts, architectStarts := startsOf(rt, silentClaim), startsOf(rt, architect)
		if fired := clock.fireKind(supervise.TimerRegistration); fired != 2 {
			t.Fatalf("%d registration deadlines were armed at deadline %d, want those of task %s and the architect", fired, deadline, silent)
		}
		deadlineReached(deadline, func() bool {
			silentDone := startsOf(rt, silentClaim) > silentStarts || d.claim(silentClaim).State == string(api.ClaimExhausted)
			architectDone := startsOf(rt, architect) > architectStarts || d.claim(architect).Budgets.LaunchFailures == deadline
			return silentDone && architectDone
		})
		silentServed = append(silentServed, served(d, silentClaim))
		architectServed = append(architectServed, served(d, architect))
	}
	t.Logf("task %s was served %v, the architect %v, the waits before new launches were %v", silent, silentServed, architectServed, clock.sleeps())
	if got := startsOf(rt, silentClaim); got != limit {
		t.Fatalf("task %s was launched %d times over %d registration deadlines, want the launch limit %d", silent, got, limit, limit)
	}
	silentStates := statesOf(silentClaim)
	for i, s := range silentStates {
		word := api.ClaimWordOf(supervise.ClaimState(s.State))
		last := i == len(silentStates)-1
		if word == api.ClaimRunning || (word == api.ClaimExhausted && !last) || (s.EndCause.Kind != "" && s.EndCause.Kind != supervise.EndFailedStart) {
			t.Fatalf("task %s, whose process never connected, stored the states %v: %s says that the session runs or ended another way", silent, silentStates, s.State)
		}
		if i > 0 && s.LaunchFailures < silentStates[i-1].LaunchFailures {
			t.Fatalf("task %s stored the states %v: its count of failed starts went down", silent, silentStates)
		}
	}
	end := silentStates[len(silentStates)-1]
	if end.State != string(supervise.StateExhausted) || end.LaunchFailures != limit || end.EndCause.Kind != supervise.EndFailedStart {
		t.Fatalf("task %s ended as %+v, want exhausted after %d failed starts with a failed start as its end", silent, end, limit)
	}
	for failed := 1; failed <= limit; failed++ {
		if !slices.ContainsFunc(silentStates, func(s sessionMachineState) bool {
			return s.LaunchFailures == failed && s.EndCause.Kind == supervise.EndFailedStart && s.EndCause.Generation == uint64(failed)
		}) {
			t.Fatalf("task %s stored the states %v, want failed start %d recorded as a failed start of launch %d", silent, silentStates, failed, failed)
		}
	}
	for i, word := range silentServed {
		if word == string(api.ClaimRunning) {
			t.Fatalf("task %s was served %v: the missing connection reported running at deadline %d", silent, silentServed, i+1)
		}
	}
	waits := clock.sleeps()
	if len(waits) < 2*(limit-1) {
		t.Fatalf("the supervisor waited %v before its new launches, want a wait before each new launch", waits)
	}
	var notices []string
	for until := time.Now().Add(taskCutoverObservation); ; time.Sleep(50 * time.Millisecond) {
		notices = textRows(t, pool, `select payload::text from outbox_written where issue = $1 and kind = 'notice'
			and payload->>'kind' = 'worker-died' and payload->>'role' <> 'architect' order by id`, issue)
		if len(notices) > 0 || time.Now().After(until) {
			break
		}
	}
	var died struct {
		Role    string `json:"role"`
		Failure struct {
			Cause string `json:"cause"`
		} `json:"failure"`
	}
	if len(notices) == 1 {
		if err := json.Unmarshal([]byte(notices[0]), &died); err != nil {
			t.Fatal(err)
		}
	}
	if len(notices) != 1 || died.Failure.Cause != string(supervise.CauseNeverRegistered) {
		t.Fatalf("the exhausted task left the notice rows %v, want one worker-died notice for the architect of %s", notices, issue)
	}
	t.Logf("the exhausted task left the notice %s", notices[0])

	if slices.Contains(architectServed, string(api.ClaimExhausted)) || statesOf(architect)[len(statesOf(architect))-1].State == string(supervise.StateExhausted) {
		t.Fatalf("the architect was served %v at the launch limit %d, want it never exhausted", architectServed, limit)
	}
	if got := startsOf(rt, architect); got != limit {
		t.Fatalf("the architect was launched %d times before it waited out its failed launches, want %d", got, limit)
	}
	fixture := &acceptedTaskWaits{t: t, d: d, client: client, pool: pool, issue: issue,
		workers: map[string]waitWorker{kept: first.worker}}
	slotIndex, slotAdmitted := readSlot()
	wait := fixture.declare(kept, "the checks of the first task", time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute))
	testwait.Eventually(t, "the session of task "+kept+" to wait between turns", func() bool {
		c, found, err := mounted.store.ReadClaim(ctx, first.launch.Claim)
		if err != nil {
			t.Fatal(err)
		}
		return found && c.Session == first.launch.Session && c.State == supervise.StateIdle
	})
	fixture.standing(wait)

	d.stop()
	clock.forget()
	rebindHeldPorts(t, &cfg)
	d, rt, mounted = boot()
	fixture.d = d
	for _, c := range []connected{first, third} {
		sh := dialShim(t, mounted.address, c.spec.BootToken)
		if c.launch.Claim == first.launch.Claim {
			first.shim = sh
		} else {
			third.shim = sh
		}
	}
	fixture.standing(wait)
	if index, admitted := readSlot(); index != slotIndex || !admitted.Equal(slotAdmitted) {
		t.Fatalf("the restart moved the slot of %s from %d at %s to %d at %s", issue, slotIndex, slotAdmitted, index, admitted)
	}
	held.releaseKind(issue, record.OutboxKindWaitDue)
	var message listenerwire.SendRequest
	for until, woken := time.Now().Add(taskCutoverObservation), false; !woken; {
		clock.fireKind(supervise.TimerWake)
		select {
		case message = <-sent:
			woken = true
		case <-time.After(100 * time.Millisecond):
		}
		if !woken && time.Now().After(until) {
			t.Fatalf("the wake of wait %s did not come within %s after the restart; its outbox row is %v, the held timers %v",
				wait.ID, taskCutoverObservation, textRows(t, pool, `select attempts || ' next ' || next_at::text || ' error ' || left(last_error, 250)
					from outbox where issue = $1 and kind = 'wait_due'`, issue), clock.liveKinds())
		}
	}
	if message.TargetSession != first.launch.Session || !strings.Contains(message.Message, "The time of your wait "+wait.ID+" came.") {
		t.Fatalf("the wake after the restart was %+v, want wait %s delivered to %s", message, wait.ID, first.launch.Session)
	}
	fixture.ended(wait, "deadline")
	view := readTypedPlan(t, client, issue)
	for _, attempt := range view.Attempts {
		if attempt.TaskKey == first.launch.Task && attempt.Current &&
			(attempt.ID != first.launch.Attempt || len(attempt.Launches) != 1 || attempt.Launches[0].Session != first.launch.Session) {
			t.Fatalf("the wake after the restart changed the attempt of task %s: %+v, want attempt %s launch %d in %s",
				kept, attempt, first.launch.Attempt, first.launch.Launch, first.launch.Session)
		}
	}
	if index, admitted := readSlot(); index != slotIndex || !admitted.Equal(slotAdmitted) {
		t.Fatalf("the wake moved the slot of %s from %d at %s to %d at %s", issue, slotIndex, slotAdmitted, index, admitted)
	}
	first.shim.send(shimwire.AgentStart{})
	testwait.Eventually(t, "the same session of task "+kept+" to take its next turn", func() bool {
		c, found, err := mounted.store.ReadClaim(ctx, first.launch.Claim)
		if err != nil {
			t.Fatal(err)
		}
		return found && c.Session == first.launch.Session && c.Generation == first.launch.ProcessGeneration && c.State == supervise.StateWorking
	})
	first.shim.send(shimwire.AgentEnd{})
	select {
	case again := <-sent:
		t.Fatalf("the wait woke the session a second time: %+v", again)
	default:
	}

	stopsBefore := len(rt.CallsOf("Stop"))
	if _, err := client.PutTaskPlan(ctx, issue, workflow.PlanID(issue, 2), dispatch.TaskPlanWrite{
		Generation: 2, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{task(kept), task(silent)},
	}); err != nil {
		t.Fatalf("remove task %s from the selected plan of %s: %v", dropped, issue, err)
	}
	testwait.Eventually(t, "the assignment of task "+dropped+" to end", func() bool {
		slot := typedPlanSlot(t, readTypedPlan(t, client, issue), dropped)
		return slot.Cancelled
	})
	var requested supervise.Claim
	testwait.Eventually(t, "the runtime to stop the process of task "+dropped, func() bool {
		c, found, err := mounted.store.ReadClaim(ctx, third.launch.Claim)
		if err != nil {
			t.Fatal(err)
		}
		requested = c
		return found && len(rt.CallsOf("Stop")) > stopsBefore && c.EndCause.Kind != ""
	})
	stops := rt.CallsOf("Stop")[stopsBefore:]
	if len(stops) != 1 || stops[0].Locator.Claim != third.launch.Claim {
		t.Fatalf("the runtime stopped %+v after task %s left the plan, want the process of %s alone", stops, dropped, third.launch.Claim)
	}
	if requested.EndCause.Kind != supervise.EndRequested || requested.EndCause.Request == "" {
		t.Fatalf("the recorded end of task %s is %+v, want the request that ended it", dropped, requested.EndCause)
	}

	status, body := d.request(http.MethodPost, "/legion/v1/claims/exit", claim.ExitRequest{
		ClaimToken: first.launch.Claim, SessionID: first.launch.Session, Secret: first.worker.request.Secret,
		Generation: first.launch.ProcessGeneration, Reason: "the first task is done",
	}, false)
	if status != http.StatusNoContent {
		t.Fatalf("the exit of task %s = %d %s", kept, status, body)
	}
	var voluntary supervise.Claim
	testwait.Eventually(t, "the exit of task "+kept+" to be recorded", func() bool {
		c, found, err := mounted.store.ReadClaim(ctx, first.launch.Claim)
		if err != nil {
			t.Fatal(err)
		}
		voluntary = c
		return found && c.EndCause.Kind != ""
	})
	causes := map[string]supervise.EndCause{kept: voluntary.EndCause, dropped: requested.EndCause, silent: end.EndCause}
	if voluntary.EndCause.Kind != supervise.EndVoluntaryExit || voluntary.EndCause.Reason != "the first task is done" ||
		voluntary.EndCause.Kind == requested.EndCause.Kind || voluntary.EndCause.Kind == supervise.EndFailedStart ||
		requested.EndCause.Kind == supervise.EndFailedStart {
		t.Fatalf("the recorded ends are %+v, want a voluntary exit, a requested end and a failed start, each its own", causes)
	}
	t.Logf("recorded ends: %v", slices.Collect(maps.Values(causes)))

	architectStarts := startsOf(rt, architect)
	clock.advance(time.Hour + time.Minute)
	if fired := clock.fireKind(supervise.TimerRelaunch); fired != 1 {
		t.Fatalf("%d relaunch timers were armed for the architect past the launch limit, want one; the held timers are %v", fired, clock.liveKinds())
	}
	deadlineReached(limit+1, func() bool { return startsOf(rt, architect) > architectStarts })
	if fired := clock.fireKind(supervise.TimerRegistration); fired != 1 {
		t.Fatalf("%d registration deadlines were armed after the architect's launch past the limit, want its own", fired)
	}
	deadlineReached(limit+2, func() bool { return startsOf(rt, architect) > architectStarts+1 })
	architectServed = append(architectServed, served(d, architect))
	if got := d.claim(architect); got.State != string(api.ClaimStarting) || got.Budgets.LaunchFailures != limit+1 ||
		slices.ContainsFunc(statesOf(architect), func(s sessionMachineState) bool { return s.State == string(supervise.StateExhausted) }) {
		t.Fatalf("the architect was served %v and is %q with %d failed launches after %d launches, want it starting again past the limit %d and never exhausted",
			architectServed, got.State, got.Budgets.LaunchFailures, startsOf(rt, architect), limit)
	}
	var told []listenerPublish
	for until := time.Now().Add(taskCutoverObservation); len(told) == 0 && time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		told = slices.DeleteFunc(listener.acceptedOn(notify.RoleTopicPrefix+string(architect)), func(p listenerPublish) bool {
			var notice record.Notice
			return json.Unmarshal([]byte(p.Payload), &notice) != nil || notice.Kind != "worker-died" || notice.Role != claim.RoleTester ||
				notice.Failure == nil || notice.Failure.Cause != string(supervise.CauseNeverRegistered)
		})
	}
	if len(told) != 1 {
		t.Fatalf("the role topic of the architect of %s took the worker-died notices %+v of task %s, want one once the architect launched again", issue, told, silent)
	}
}

func sameSessionState(a, b sessionMachineState) bool {
	return a.State == b.State && a.LaunchFailures == b.LaunchFailures && a.EndCause.Kind == b.EndCause.Kind &&
		a.EndCause.Request == b.EndCause.Request && a.EndCause.Generation == b.EndCause.Generation
}

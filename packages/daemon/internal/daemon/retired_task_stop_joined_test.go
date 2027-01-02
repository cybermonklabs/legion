package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	retireJoinedRoute = "/legion/v1/tasks/stop"
	retireJoinedTask  = "document"
	retireJoinedWait  = 25 * time.Second
)

// TestRetireJoinedFormerTaskStopLeavesLiveTasksAndBacklogStillEndsAndReplacesTheLaunch sends the
// request of a client built before the task-stop route was retired to a daemon on the real Dispatch
// and the controlled runtime, once with its reply lost and once again, while a native task and a task
// of a positional plan each have a live launch. Neither request changes the task, its result, its
// release, its custody or its worker. On the native task, a person's Backlog move then closes the
// task's release before it stops the exact original process, and the daemon opens the same release
// only after that launch's recorded end; a Todo move then gives the task one replacement launch with
// a new binding.
func TestRetireJoinedFormerTaskStopLeavesLiveTasksAndBacklogStillEndsAndReplacesTheLaunch(t *testing.T) {
	t.Parallel()
	t.Run("native task", func(t *testing.T) {
		t.Parallel()
		retireJoinedNative(t)
	})
	t.Run("fallback task", func(t *testing.T) {
		t.Parallel()
		retireJoinedFallback(t)
	})
}

func retireJoinedNative(t *testing.T) {
	var confirmed func(path, binding, session string) bool
	var writes *retireJoinedWrites
	r, client := newTypedPlanRig(t, func(r *tasksRig) {
		confirmed = observeBacklogLaunchConfirmations(t, r)
		writes = retireJoinedWatchDispatch(t, r)
	})
	ctx := t.Context()
	artifact := r.document("plan.md", ":::plan_task{#document role=\"implementer\" merges=\"false\"}\nDocument the widget.\n:::\n")
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the typed plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	worker, start := takeTypedPlanTask(r, retireJoinedTask)
	architect := r.worker(claim.RoleArchitect)
	before := readTypedPlan(t, client, r.key)
	slot := typedPlanSlot(t, before, retireJoinedTask)
	attempt, found := taskAttemptOf(before, start.Run)
	_, agent, named := worker.token.Cut()
	if slot.Attempt != start.Run || slot.ClosedAt != nil || !found || !named || !slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return launch.Number == start.Launch && launch.Session == worker.session && launch.Agent == string(agent)
	}) {
		t.Fatalf("Dispatch does not hold the delivered attempt %s and its launch %d in session %s: task %+v, attempt %+v", start.Run, start.Launch, worker.session, slot, attempt)
	}
	path := fmt.Sprintf("/api/v2/issues/%s/runs/%s/launches/%d", r.key, start.Run, start.Launch)
	if !confirmed(path, start.BindingID, worker.session) {
		t.Fatalf("Dispatch did not confirm launch %s with brief binding %s and session %s", path, start.BindingID, worker.session)
	}
	saved, found, err := r.st.LatestTaskLaunch(ctx, r.key, slot.Key, start.Run)
	if err != nil || !found || saved.Launch != start.Launch || saved.BindingID != start.BindingID || saved.Session != worker.session ||
		saved.Claim != worker.token || saved.TeamRun != slot.TeamRun || saved.EndedAt != nil || saved.ProcessLocator == nil {
		t.Fatalf("the daemon's custody of the original launch = %+v, found %t, error %v", saved, found, err)
	}
	held, found, err := r.st.ReadClaim(ctx, worker.token)
	if err != nil || !found || held.Locator == nil || held.Session != worker.session || held.Generation != saved.ProcessGeneration ||
		!reflect.DeepEqual(held.Locator, saved.ProcessLocator) {
		t.Fatalf("the original worker claim = %+v, found %t, error %v; want the launch's process %+v", held, found, err, saved.ProcessLocator)
	}
	original := *saved.ProcessLocator
	probe := func() runtime.ObservationKind {
		t.Helper()
		observed, err := r.rt.Probe(ctx, original)
		if err != nil {
			t.Fatalf("probe the original process %+v: %v", original, err)
		}
		return observed.Kind
	}
	if got := probe(); got != runtime.Alive {
		t.Fatalf("the original process before the former request = %v, want Alive", got)
	}

	story := &retireJoinedStory{t: t, d: r.d, pool: r.st.Pool(), writes: writes}
	story.subjects = append([]retireJoinedSubject{
		{"Dispatch task and release state", func() any { return typedPlanSlot(t, readTypedPlan(t, client, r.key), retireJoinedTask) }},
		{"Dispatch issue log", func() any { return readTypedPlan(t, client, r.key).Revision }},
		{"Dispatch task attempts and results", func() any { return retireJoinedAttemptsOf(readTypedPlan(t, client, r.key), slot.Key) }},
		{"local task launch custody", func() any { return retireJoinedCustody(t, r.st, r.key, slot.Key) }},
	}, retireJoinedLiveSubjects(t, r, worker.token, architect.token, original)...)
	story.formerRequests(architect.grant(), r.key, retireJoinedTask)

	stops := func() []fake.Call { return retireJoinedStopsOf(r.rt, worker.token, original) }
	closing := "/tasks/" + slot.Key + "/release/close"
	opening := "/tasks/" + slot.Key + "/release/open"
	writes.noteWith(func(path string) string {
		switch {
		case strings.HasSuffix(path, closing):
			return "stops " + strconv.Itoa(len(stops()))
		case strings.HasSuffix(path, opening):
			launch, err := r.st.ReadTaskLaunch(ctx, saved.TaskLaunch, saved.TeamRun)
			return fmt.Sprintf("ended %t, %v", err == nil && launch.EndedAt != nil, err)
		}
		return ""
	})
	launches := retireJoinedImplementerLaunches(r)
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"status": "backlog"}, http.StatusOK, nil)

	if !testwait.Holds(retireJoinedWait, testwait.Poll, func() bool { return len(stops()) != 0 && probe() == runtime.Gone }) {
		t.Fatalf("after the Backlog move the original launch %d of attempt %s is still alive at %+v: probe %v, runtime stops %+v",
			start.Launch, start.Run, original, probe(), stops())
	}
	var ended store.SavedTaskLaunch
	if !testwait.Holds(retireJoinedWait, testwait.Poll, func() bool {
		ended, err = r.st.ReadTaskLaunch(ctx, saved.TaskLaunch, saved.TeamRun)
		return err == nil && ended.EndedAt != nil
	}) {
		t.Fatalf("the daemon recorded no end of the stopped original launch: %+v, %v", ended, err)
	}
	if ended.BindingID != saved.BindingID || ended.Session != saved.Session || ended.Claim != saved.Claim ||
		ended.ProcessGeneration != saved.ProcessGeneration || !reflect.DeepEqual(ended.ProcessLocator, saved.ProcessLocator) {
		t.Fatalf("the recorded end names launch %+v, want the original launch %+v", ended, saved)
	}
	for _, stop := range stops() {
		if stop.Method == "Stop" && !reflect.DeepEqual(stop.Locator, original) ||
			stop.Method == "Release" && (stop.Released.Claim != worker.token || !reflect.DeepEqual(stop.Released.Locator, &original)) {
			t.Fatalf("the runtime stop %s does not name the original process %s of %s", retireJoinedNamed(stop), retireJoinedNamed(fake.Call{Method: "Stop", Locator: original}), worker.token)
		}
	}
	release := stopTaskReleaseID(r.key, slot)
	var closed, opened []retireJoinedWrite
	if !testwait.Holds(retireJoinedWait, testwait.Poll, func() bool {
		closed, opened = writes.to(closing), writes.to(opening)
		return slices.ContainsFunc(opened, func(w retireJoinedWrite) bool { return w.status == http.StatusOK })
	}) {
		t.Fatalf("the daemon did not open the stopped task's release again after the original launch ended: closes %+v, opens %+v", closed, opened)
	}
	if len(closed) == 0 || closed[0].status != http.StatusOK || closed[0].release != release {
		t.Fatalf("the first release close of task %s is %+v, want Dispatch to close release %s", slot.Key, closed, release)
	}
	for _, open := range opened {
		if open.release != release || !strings.HasPrefix(open.note, "ended true") {
			t.Fatalf("the release open %+v does not open release %s after the original launch's recorded end", open, release)
		}
	}
	var reopened dispatch.WorkflowTaskSlot
	if !testwait.Holds(retireJoinedWait, testwait.Poll, func() bool {
		reopened = typedPlanSlot(t, readTypedPlan(t, client, r.key), retireJoinedTask)
		return reopened.ClosedAt == nil && reopened.ReleaseID == release
	}) {
		t.Fatalf("Dispatch shows task %s as %+v after the daemon opened its release, want release %s open", slot.Key, reopened, release)
	}
	if issue := readIssue(t, r.st.Pool(), r.key); issue == nil || issue.StoppedBy != r.key || issue.DispatchStatus != "backlog" {
		t.Fatalf("the daemon's issue after the Backlog move = %+v, want it stopped by the move", issue)
	}
	if got := retireJoinedImplementerLaunches(r); len(got) != len(launches) {
		t.Fatalf("while Backlog held the issue, the task launched again: %+v, want only %+v", got, launches)
	}

	testwait.Eventually(t, "the Backlog move to stop the original architect", func() bool {
		return r.d.claim(architect.token).Locator == nil
	})
	worker.closeConn()
	architect.closeConn()
	r.ended[worker.token], r.ended[architect.token] = true, true
	retireJoinedMove(t, r, client, "todo", readTypedPlan(t, client, r.key).Revision)
	replacement, next := retireJoinedTake(r)
	after := readTypedPlan(t, client, r.key)
	current := typedPlanSlot(t, after, retireJoinedTask)
	replaced, found := taskAttemptOf(after, next.Run)
	_, agent, named = replacement.token.Cut()
	if next.BindingID == start.BindingID || next.Run == start.Run && next.Launch == start.Launch || current.Attempt != next.Run ||
		current.ClosedAt != nil || !found || replaced.TaskKey != slot.Key || !named || !slices.ContainsFunc(replaced.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return launch.Number == next.Launch && launch.Session == replacement.session && launch.Agent == string(agent)
	}) {
		t.Fatalf("after the Todo move, Dispatch names task %+v and attempt %+v for the brief %+v, want one replacement launch of task %s with a new binding after %+v",
			current, replaced, next, slot.Key, start)
	}
	path = fmt.Sprintf("/api/v2/issues/%s/runs/%s/launches/%d", r.key, next.Run, next.Launch)
	if !confirmed(path, next.BindingID, replacement.session) {
		t.Fatalf("Dispatch did not confirm the replacement launch %s with binding %s and session %s", path, next.BindingID, replacement.session)
	}
	custody := retireJoinedCustody(t, r.st, r.key, slot.Key)
	bindings := map[string]bool{}
	for _, launch := range custody {
		bindings[launch.BindingID] = true
	}
	if len(custody) != 2 || len(bindings) != 2 || !bindings[saved.BindingID] || !bindings[next.BindingID] {
		t.Fatalf("the daemon's custody of task %s = %+v, want the ended original launch and one replacement with binding %s", slot.Key, custody, next.BindingID)
	}
	calls := r.rt.Calls()
	stopAt := slices.IndexFunc(calls, func(call fake.Call) bool { return retireJoinedStops(call, worker.token, original) })
	starts := retireJoinedImplementerLaunches(r)
	if len(starts) != len(launches)+1 {
		t.Fatalf("after the Todo move the task has the launches %+v, want one more than %+v", starts, launches)
	}
	startAt := slices.IndexFunc(calls, func(call fake.Call) bool {
		return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.BootToken == starts[len(starts)-1].Spec.BootToken
	})
	if stopAt < 0 || startAt < stopAt {
		t.Fatalf("the replacement process started at runtime call %d, before the original process's stop at call %d", startAt, stopAt)
	}
}

func retireJoinedFallback(t *testing.T) {
	left := leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "reviewer"}, place: 1}
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), left)
	writes := retireJoinedWatchDispatch(t, r.tasksRig)
	r.boot()
	ctx := t.Context()
	architect := r.meet(claim.RoleArchitect)
	r.resumedInItsSession(claim.RoleArchitect)
	r.meet(claim.RoleImplementer)
	r.resumedInItsSession(claim.RoleImplementer)
	worker, step := r.nextStep("the resumed step of " + r.key)
	client := typedPlanDispatchClient(t, r.cfg)
	run := releaseBeforeStepID(r.key, 1, left.task, "step", left.place, 0)
	view := readTypedPlan(t, client, r.key)
	at := slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Attempt == run })
	if at < 0 || step.task != left.task || worker.token != r.token(claim.RoleImplementer) {
		t.Fatalf("the resumed step %+v of %s by %s has no Dispatch task with the positional run %s: %+v", step, r.key, worker.token, run, view.Tasks)
	}
	slot := view.Tasks[at]
	custody := retireJoinedCustody(t, r.st, r.key, slot.Key)
	held, found, err := r.st.ReadClaim(ctx, worker.token)
	if err != nil || !found || held.Locator == nil || held.Session != r.sessions[claim.RoleImplementer] ||
		len(custody) != 1 || custody[0].Attempt != run || custody[0].EndedAt != nil || custody[0].Claim != worker.token {
		t.Fatalf("the positional run %s has custody %+v and worker %+v (found %t, %v), want one live launch in the run's kept session", run, custody, held, found, err)
	}
	original := *held.Locator
	if observed, err := r.rt.Probe(ctx, original); err != nil || observed.Kind != runtime.Alive {
		t.Fatalf("the positional run's process before the former request = %+v, %v, want Alive", observed, err)
	}
	if states := r.taskStates(); states[left.task] != record.TaskRunning {
		t.Fatalf("the positional plan of %s holds the task states %v, want task %s running", r.key, states, left.task)
	}

	story := &retireJoinedStory{t: t, d: r.d, pool: r.st.Pool(), writes: writes}
	story.subjects = append([]retireJoinedSubject{
		{"Dispatch task and release state", func() any { return typedPlanSlot(t, readTypedPlan(t, client, r.key), slot.ID) }},
		{"Dispatch issue log", func() any { return readTypedPlan(t, client, r.key).Revision }},
		{"Dispatch task attempts and results", func() any { return retireJoinedAttemptsOf(readTypedPlan(t, client, r.key), slot.Key) }},
		{"local task launch custody", func() any { return retireJoinedCustody(t, r.st, r.key, slot.Key) }},
		{"positional plan task", func() any { return [...]any{r.taskStates(), r.taskRows()} }},
		{"task run log", func() any {
			return retireJoinedRows(t, r.st.Pool(), `select * from step_starts where issue = $1`, r.key)
		}},
		{"worker phase custody", func() any { return retireJoinedRows(t, r.st.Pool(), `select * from phases where issue = $1`, r.key) }},
		{"report launch", func() any {
			return retireJoinedRows(t, r.st.Pool(), `select * from workflow_report_launches where issue = $1`, r.key)
		}},
	}, retireJoinedLiveSubjects(t, r.tasksRig, worker.token, architect.token, original)...)
	story.formerRequests(architect.grant(), r.key, left.task)
}

type retireJoinedSubject struct {
	name string
	read func() any
}

type retireJoinedStory struct {
	t        *testing.T
	d        *daemon
	pool     *store.Pool
	writes   *retireJoinedWrites
	subjects []retireJoinedSubject
}

func (s *retireJoinedStory) formerRequests(grant, issue, task string) {
	t := s.t
	t.Helper()
	before := make([]any, len(s.subjects))
	for i, subject := range s.subjects {
		before[i] = subject.read()
	}
	mark := s.writes.count()
	if status, _, err := retireJoinedFormerStop(t, s.d, grant, issue, task, true); err == nil {
		t.Fatalf("the first former request was answered %d, want its reply lost", status)
	}
	s.unchanged(before, mark, "after the first request, whose reply was lost")
	status, refusal, err := retireJoinedFormerStop(t, s.d, grant, issue, task, false)
	if err != nil || status != http.StatusGone || refusal.Code != "ROUTE_REMOVED" || !strings.Contains(refusal.Error, "Backlog") {
		t.Errorf("the replayed former request = %d %+v, %v, want 410 ROUTE_REMOVED that names the Backlog move", status, refusal, err)
	}
	s.unchanged(before, mark, "after the replayed request")
	if t.Failed() {
		t.FailNow()
	}
}

func (s *retireJoinedStory) unchanged(before []any, mark int, when string) {
	t := s.t
	t.Helper()
	var spent int
	if err := s.pool.QueryRow(t.Context(), `select count(*) from processed_events
		where source = 'api' and event_id like 'api:tasks/stop:%'`).Scan(&spent); err != nil {
		t.Fatal(err)
	}
	if spent != 0 {
		t.Errorf("task stop committed %d intake events, want 0 (%s)", spent, when)
	}
	for i, subject := range s.subjects {
		if after := subject.read(); !reflect.DeepEqual(before[i], after) {
			t.Errorf("task stop changed %s from %+v to %+v (%s)", subject.name, before[i], after, when)
		}
	}
	if written := s.writes.releaseWritesSince(mark); len(written) != 0 {
		t.Errorf("task stop changed Dispatch writes from [] to %v (%s)", written, when)
	}
}

func retireJoinedLiveSubjects(t *testing.T, r *tasksRig, worker, architect claim.Token, original runtime.Locator) []retireJoinedSubject {
	return []retireJoinedSubject{
		{"worker claim", func() any { return retireJoinedClaimOf(t, r.st, worker) }},
		{"architect claim", func() any { return retireJoinedClaimOf(t, r.st, architect) }},
		{"local issue", func() any {
			issue := readIssue(t, r.st.Pool(), r.key)
			if issue == nil {
				return nil
			}
			return [...]any{issue.Generation, issue.StoppedBy, issue.StopSeq, issue.DispatchStatus, issue.Phase}
		}},
		{"worker process", func() any {
			observed, err := r.rt.Probe(t.Context(), original)
			if err != nil {
				t.Fatalf("probe the original process %+v: %v", original, err)
			}
			return [...]any{observed.Kind, retireJoinedStopsOf(r.rt, worker, original), len(launchesOf(r.rt, worker))}
		}},
	}
}

func retireJoinedClaimOf(t *testing.T, st *store.Store, token claim.Token) any {
	t.Helper()
	c, found, err := st.ReadClaim(t.Context(), token)
	if err != nil {
		t.Fatalf("read the claim %s: %v", token, err)
	}
	return [...]any{found, c.State, c.Session, c.Generation, c.Locator, c.StoppedStartRow, c.EndCause, c.ProcessEndedAt()}
}

func retireJoinedAttemptsOf(view dispatch.WorkflowSnapshot, task string) []dispatch.WorkflowAttempt {
	return slices.DeleteFunc(slices.Clone(view.Attempts), func(attempt dispatch.WorkflowAttempt) bool { return attempt.TaskKey != task })
}

func retireJoinedCustody(t *testing.T, st *store.Store, issue, task string) []store.SavedTaskLaunch {
	t.Helper()
	launches, err := st.TaskLaunches(t.Context(), issue, task)
	if err != nil {
		t.Fatalf("read the custody of task %s of %s: %v", task, issue, err)
	}
	return launches
}

func retireJoinedRows(t *testing.T, pool *store.Pool, query, issue string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), query, issue)
	if err != nil {
		t.Fatalf("read %q for %s: %v", query, issue, err)
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		fields := make([]string, len(values))
		for i, value := range values {
			fields[i] = fmt.Sprint(value)
		}
		read = append(read, strings.Join(fields, " "))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(read)
	return read
}

func retireJoinedStops(call fake.Call, worker claim.Token, original runtime.Locator) bool {
	switch call.Method {
	case "Stop":
		return call.Locator.Claim == worker
	case "Release":
		return call.Released.Claim == worker || reflect.DeepEqual(call.Released.Locator, &original)
	}
	return false
}

func retireJoinedStopsOf(rt *fake.Runtime, worker claim.Token, original runtime.Locator) []fake.Call {
	return slices.DeleteFunc(rt.Calls(), func(call fake.Call) bool { return !retireJoinedStops(call, worker, original) })
}

func retireJoinedNamed(call fake.Call) string {
	named, err := json.Marshal([...]any{call.Method, call.Locator, call.Released.Claim, call.Released.Locator})
	if err != nil {
		return err.Error()
	}
	return string(named)
}

func retireJoinedTake(r *tasksRig) (*stepClaimant, reportTaskIdentity) {
	r.t.Helper()
	var agent *stepClaimant
	var brief string
	testwait.Eventually(r.t, "the replacement brief of task "+retireJoinedTask, func() bool {
		r.attach()
		for _, worker := range r.claims {
			if worker.issue != r.key || worker.role != claim.RoleImplementer {
				continue
			}
			for {
				select {
				case prompt := <-worker.prompts:
					if at := strings.Index(prompt.Message, "Work on task "); at >= 0 {
						agent, brief = worker, prompt.Message[at:]
						return true
					}
					worker.answer()
					worker.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
					worker.endTurn()
					continue
				default:
				}
				break
			}
		}
		return false
	})
	start, body, ok := strings.Cut(brief, "\n\nTask report identity: ")
	var identity reportTaskIdentity
	if !ok || !strings.Contains(start, " of "+r.key+" as implementer.") {
		r.t.Fatalf("the replacement brief of task %s is %q", retireJoinedTask, brief)
	}
	if err := json.Unmarshal([]byte(body), &identity); err != nil || identity.Run == "" || identity.Launch == 0 || identity.BindingID == "" {
		r.t.Fatalf("the replacement brief of task %s names the identity %+v: %v", retireJoinedTask, identity, err)
	}
	return agent, identity
}

func retireJoinedImplementerLaunches(r *tasksRig) []fake.Call {
	return slices.DeleteFunc(r.rt.Calls(), func(call fake.Call) bool {
		return (call.Method != "Spawn" && call.Method != "Resume") || call.Spec.Issue != r.key || call.Spec.Role != claim.RoleImplementer
	})
}

func retireJoinedMove(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, status string, after int64) int64 {
	t.Helper()
	var move createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"status": status}, http.StatusOK, &move)
	if move.Key != r.key || move.LastSeq <= after {
		t.Fatalf("the Dispatch move to %s = %+v, want a new revision of %s after %d", status, move, r.key, after)
	}
	events, err := client.EventsAfter(t.Context(), r.key, after)
	if err != nil {
		t.Fatalf("read the Dispatch events of %s after revision %d: %v", r.key, after, err)
	}
	change, err := intake.NewestStatusChangeUpTo(events, move.LastSeq)
	if err != nil || change == nil || change.Status != status || change.Person() == "" {
		t.Fatalf("the Dispatch status event through revision %d = %+v, %v, want a person's move to %s", move.LastSeq, change, err, status)
	}
	return change.Seq
}

func retireJoinedFormerContract(t *testing.T) int {
	t.Helper()
	removed, former := api.RemovedRoutes()["POST "+retireJoinedRoute], 0
	for _, contract := range api.SupportedContracts() {
		if contract < removed && contract > former {
			former = contract
		}
	}
	if removed == 0 || former == 0 {
		t.Fatalf("this build names no contract before the retirement of %s (removed at %d)", retireJoinedRoute, removed)
	}
	return former
}

func retireJoinedFormerStop(t *testing.T, d *daemon, grant, issue, task string, lose bool) (int, api.Failure, error) {
	t.Helper()
	body, err := json.Marshal(api.TaskStopRequest{GrantID: grant, Issue: issue, Task: task})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := replyContext(t)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base+retireJoinedRoute, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Legion-Plugin-Contract", strconv.Itoa(retireJoinedFormerContract(t)))
	transport := http.DefaultTransport
	if lose {
		transport = roundtrip.Func(func(req *http.Request) (*http.Response, error) {
			res, err := http.DefaultTransport.RoundTrip(req)
			if err != nil {
				return nil, err
			}
			_, _ = io.Copy(io.Discard, res.Body)
			res.Body.Close()
			return nil, errors.New("the daemon's reply was lost on its way to the former client")
		})
	}
	res, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return 0, api.Failure{}, err
	}
	defer res.Body.Close()
	var refusal api.Failure
	err = json.NewDecoder(res.Body).Decode(&refusal)
	return res.StatusCode, refusal, err
}

type retireJoinedWrite struct {
	method, path, release, note string
	status                      int
}

type retireJoinedWrites struct {
	mu      sync.Mutex
	prefix  string
	written []retireJoinedWrite
	note    func(path string) string
}

func retireJoinedWatchDispatch(t *testing.T, r *tasksRig) *retireJoinedWrites {
	t.Helper()
	target, err := url.Parse(r.cfg.DispatchURL)
	if err != nil {
		t.Fatal(err)
	}
	w := &retireJoinedWrites{prefix: "/api/v2/issues/" + r.key + "/"}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet || !strings.HasPrefix(req.URL.Path, w.prefix) {
			return http.DefaultTransport.RoundTrip(req)
		}
		write := retireJoinedWrite{method: req.Method, path: req.URL.Path}
		if req.Body != nil {
			body, err := io.ReadAll(req.Body)
			req.Body.Close()
			if err != nil {
				return nil, err
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			var release struct {
				ReleaseID string `json:"release_id"`
			}
			if json.Unmarshal(body, &release) == nil {
				write.release = release.ReleaseID
			}
		}
		w.mu.Lock()
		note := w.note
		w.mu.Unlock()
		if note != nil {
			write.note = note(req.URL.Path)
		}
		res, err := http.DefaultTransport.RoundTrip(req)
		if err == nil {
			write.status = res.StatusCode
		}
		w.mu.Lock()
		w.written = append(w.written, write)
		w.mu.Unlock()
		return res, err
	})
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)
	r.dispatch.acceptProofsAt(front.URL)
	r.cfg.DispatchURL = front.URL
	return w
}

func (w *retireJoinedWrites) noteWith(note func(path string) string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.note = note
}

func (w *retireJoinedWrites) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.written)
}

func (w *retireJoinedWrites) releaseWritesSince(mark int) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var named []string
	for _, write := range w.written[mark:] {
		if write.method == http.MethodDelete || strings.Contains(write.path, "/tasks/") || strings.Contains(write.path, "/release") {
			named = append(named, write.method+" "+write.path)
		}
	}
	return named
}

func (w *retireJoinedWrites) to(suffix string) []retireJoinedWrite {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(w.written), func(write retireJoinedWrite) bool { return !strings.HasSuffix(write.path, suffix) })
}

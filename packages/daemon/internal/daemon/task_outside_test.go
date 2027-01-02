package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The daemon reads no event of another project, so the wake of the team's own issue has to bring each
// change of a source that the team holds a task of.
func TestTheTeamsWakeBringsEachChangeOfAHeldOutsideSource(t *testing.T) {
	t.Parallel()
	closedAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name   string
		change func(source *dispatch.WorkflowSnapshot, held *dispatch.WorkflowTaskSlot)
		shown  func(source dispatch.WorkflowSnapshot) bool
	}{
		{"the held task is cancelled", func(_ *dispatch.WorkflowSnapshot, held *dispatch.WorkflowTaskSlot) { held.Cancelled = true },
			func(source dispatch.WorkflowSnapshot) bool { return source.Tasks[0].Cancelled }},
		{"the grant is closed", func(_ *dispatch.WorkflowSnapshot, held *dispatch.WorkflowTaskSlot) { held.ClosedAt = &closedAt },
			func(source dispatch.WorkflowSnapshot) bool { return source.Tasks[0].ClosedAt != nil }},
		{"the source closes", func(source *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowTaskSlot) { source.Open = false },
			func(source dispatch.WorkflowSnapshot) bool { return !source.Open }},
		{"the source is stopped", func(source *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowTaskSlot) { source.Status = "backlog" },
			func(source dispatch.WorkflowSnapshot) bool { return source.Status == "backlog" }},
		{"the source has another plan", func(source *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowTaskSlot) { source.Plan.Generation = 2 },
			func(source dispatch.WorkflowSnapshot) bool { return source.Plan.Generation == 2 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBusRig(t)
			team, run := seedOutsideTaskQueueTeam(t, r)
			var changed atomic.Pointer[dispatch.WorkflowSnapshot]
			queue, applied := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, true, func(w http.ResponseWriter, req *http.Request) bool {
				source := changed.Load()
				switch {
				case source != nil && cutoverSnapshot(req, source.Issue):
					writeOutsideTaskTestJSON(t, w, source)
				case source != nil && outsideTaskRosterRequest(req, r.cfg.Project):
					writeOutsideTaskTestJSON(t, w, map[string]any{"grants": []any{}})
				default:
					return false
				}
				return true
			})
			client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
			consumers := startTaskQueueReceiver(t, t.Context(), r, client, queue.offer, queue.configureIntake)
			defer consumers.Close()
			if err := queue.readRoster(t.Context()); err != nil {
				t.Fatal(err)
			}
			assertOutsideTaskQueueSnapshot(t, testwait.ReceiveWithin(t, taskCutoverObservation, "outside roster read", "seed the held source", applied), run)
			source, err := queue.client.WorkflowSnapshot(t.Context(), "SOURCE-102")
			if err != nil {
				t.Fatal(err)
			}
			source.Revision = 9
			row.change(&source, &source.Tasks[1])
			changed.Store(&source)

			r.publish(r.event("SOURCE-102", "workflow.task.changed", 9, busPerson, map[string]any{"task": "needed"}))
			through := publishTeamWake(t, r, team)
			shown := receiveOutsideSource(t, applied, team)
			if shown.Issue != "SOURCE-102" || shown.Revision != 9 || len(shown.Tasks) != 1 || shown.Tasks[0].Key != "needed" || !row.shown(shown) {
				t.Errorf("the wake brought the source as %+v, want revision 9 with the change", shown)
			}
			r.handled(through)
			reader, err := r.js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+r.cfg.Project+"-dispatch")
			if err != nil {
				t.Fatal(err)
			}
			if delivered := reader.CachedInfo().Delivered.Consumer; delivered != 1 {
				t.Errorf("the daemon was handed %d messages, want its own team's wake alone and not the other project's event", delivered)
			}
		})
	}
}

func publishTeamWake(t *testing.T, r *busRig, team string) uint64 {
	t.Helper()
	wake := report.NewTaskDependencyWake(r.freshID(), team, r.cfg.Project)
	raw, err := json.Marshal(wake)
	if err != nil {
		t.Fatal(err)
	}
	subject := dispatchSubject(team, wake.Type)
	return r.publishEnvelope(subject, dispatchEnvelope(subject, wake.ID, raw))
}

// receiveOutsideSource reads what a wake of team applies: the team's own workflow, and the source's.
func receiveOutsideSource(t *testing.T, applied <-chan dispatch.WorkflowSnapshot, team string) dispatch.WorkflowSnapshot {
	t.Helper()
	for range 2 {
		snapshot := testwait.ReceiveWithin(t, taskCutoverObservation, "the outside source that the team's wake concerns",
			"the daemon must read the held source again at its own team's wake", applied)
		if snapshot.Issue != team {
			return snapshot
		}
	}
	t.Fatal("only the executing team's own workflow reached the worker")
	return dispatch.WorkflowSnapshot{}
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
	through := publishTeamWake(t, r, team)
	assertOutsideTaskQueueSnapshot(t, receiveOutsideSource(t, applied, team), run)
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
		{name: "current grant", wantTakes: 1},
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
				var take map[string]any
				if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take["architect_session"] != "session-authenticated-architect" {
					t.Errorf("the HTTP take did not carry the authenticated architect: %+v, %v", take, err)
					w.WriteHeader(http.StatusForbidden)
					return true
				}
				if !row.fresh && take["held_attempt"] != attempt {
					t.Errorf("the checked replay did not identify its exact held attempt: %+v", take)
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
			granted, err := queue.takeOutsideTask(request, team, run, "session-authenticated-architect", source, "needed", check, request.Err)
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
		if _, err := queue.takeOutsideTask(ctx, team, run, "session-authenticated-architect", source, "other", check, authorize); !errors.Is(err, revoked) || takes.Load() != 0 {
			t.Fatalf("revocation at check %d returned %v and submitted %d takes", after, err, takes.Load())
		}
		var reserved int
		if err := r.st.Pool().QueryRow(ctx, `select count(*) from task_take_requests where issue = 'SOURCE-102'`).Scan(&reserved); err != nil || reserved != after-1 {
			t.Fatalf("revocation at check %d left %d reservations, error %v", after, reserved, err)
		}
	}
}

func writeOutsideTaskTestJSON(t *testing.T, w http.ResponseWriter, body any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Errorf("write Dispatch response: %v", err)
	}
}

func seedOutsideTaskQueueTeam(t *testing.T, r *busRig) (team, run string) {
	t.Helper()
	ctx := t.Context()
	team = r.key(1)
	if _, err := r.st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $2, $1, 'Executing team', 'implementing', 1, 'in_progress', 'A', 1)`, team, r.cfg.Project); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, team); err != nil {
		t.Fatal(err)
	}
	take, err := r.st.ReserveTaskTake(ctx, team, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskTake(ctx, take, outsideQueuePlanAttempt); err != nil {
		t.Fatal(err)
	}
	return team, take.TeamRun
}

func outsideTaskQueueFixture(t *testing.T, r *busRig, team, run, project string, held bool, extra ...func(http.ResponseWriter, *http.Request) bool) (*taskIssueQueue, <-chan dispatch.WorkflowSnapshot) {
	t.Helper()
	const source = "SOURCE-102"
	const attempt = "6977ccca-4b0c-4ab2-9aca-4cbd47791156"
	grants := []map[string]any{}
	tasks := []map[string]any{{"id": "other", "key": "other", "ready": true, "readiness_revision": 7}}
	definitions := []map[string]any{
		{"id": "other", "role": "implementer", "needs": []string{}},
		{"id": "needed", "role": "implementer", "needs": []string{}},
	}
	attempts := []map[string]any{}
	if held {
		if project == r.cfg.Project {
			grants = append(grants, map[string]any{"issue": source, "revision": 8, "task": "needed", "attempt": attempt, "team_run": run, "team_issue": team})
		}
		tasks = append(tasks, map[string]any{"id": "needed", "key": "needed", "ready": false, "attempt": attempt, "team_run": run, "readiness_revision": 8})
		attempts = append(attempts, map[string]any{
			"id": attempt, "task": "needed", "task_key": "needed", "current": true, "team_run": run, "team_project": project, "team_issue": team,
			"definition": definitions[1], "inputs": []any{}, "launches": []any{},
		})
	}
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		for _, serve := range extra {
			if serve(w, req) {
				return true
			}
		}
		var body any
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues":
			if req.URL.Query().Get("project") != r.cfg.Project {
				t.Errorf("issue listing was not scoped to %s: %s", r.cfg.Project, req.URL)
			}
			body = dispatchtest.Page(req.URL.Query(), []any{})
		case outsideTaskRosterRequest(req, r.cfg.Project):
			body = map[string]any{"grants": grants}
		case cutoverSnapshot(req, source):
			body = map[string]any{
				"issue": source, "project": "SOURCE", "revision": 8, "repository": liveRepo, "open": true,
				"plan":   map[string]any{"id": "selected", "generation": 1, "source": "plan", "tasks": definitions},
				"people": map[string]any{"status": map[string]any{"value": "backlog", "issue_revision": 8}},
				"tasks":  tasks, "attempts": attempts, "checks": []any{}, "failure_rounds": []any{},
				"pull_requests": []any{}, "defects": []any{}, "ci_failures": []any{},
			}
		case cutoverSnapshot(req, team):
			body = map[string]any{
				"issue": team, "project": r.cfg.Project, "revision": 1, "repository": liveRepo, "open": true,
				"plan_task": map[string]any{"id": "@plan", "key": "@plan", "attempt": outsideQueuePlanAttempt, "team_run": run, "readiness_revision": 1},
				"labeled":   true, "status": "in_progress",
				"people": map[string]any{"status": map[string]any{"value": "in_progress", "issue_revision": 1}},
				"tasks":  []any{}, "attempts": []map[string]any{
					{"id": outsideQueuePlanAttempt, "task": "@plan", "task_key": "@plan", "team_run": run, "team_project": r.cfg.Project, "team_issue": team, "current": true},
				},
			}
		default:
			t.Errorf("unexpected Dispatch request: %s %s", req.Method, req.URL)
			w.WriteHeader(http.StatusNotFound)
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("write Dispatch fixture: %v", err)
		}
		return true
	})
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	applied := make(chan dispatch.WorkflowSnapshot, 4)
	records, log := record.NewStore(), quietLogger()
	w := &workflowRuntime{pool: r.st.Pool(), bootStore: r.st, dispatch: client, dispatchProject: r.cfg.Project,
		projectID: r.project, log: log, now: time.Now, life: t.Context(),
		engine: workflow.New(records, engineConfig(r.cfg, "", nil), log, workflowtest.Core)}
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		select {
		case applied <- snapshot:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.life = w.life
	return queue, applied
}

func outsideTaskRosterRequest(req *http.Request, project string) bool {
	return req.Method == http.MethodGet && req.URL.Path == "/api/v2/projects/"+project+"/outside-task-grants"
}

const outsideQueuePlanAttempt = "c55609d2-96f0-4c51-8803-cbf2eaec74ea"

func assertOutsideTaskQueueSnapshot(t *testing.T, snapshot dispatch.WorkflowSnapshot, run string) {
	t.Helper()
	if snapshot.Issue != "SOURCE-102" || snapshot.Project != "SOURCE" || snapshot.People == nil || snapshot.People.Status.Value != "backlog" {
		t.Fatalf("source changed attribution or status: %+v", snapshot)
	}
	if len(snapshot.Tasks) != 1 || snapshot.Tasks[0].Key != "needed" || snapshot.Tasks[0].Ready ||
		len(snapshot.Attempts) != 1 || snapshot.Attempts[0].ID != "6977ccca-4b0c-4ab2-9aca-4cbd47791156" ||
		!snapshot.Attempts[0].Current || snapshot.Attempts[0].TeamRun != run {
		t.Fatalf("apply did not receive exactly the ready held task and its original attempt: %+v", snapshot)
	}
}

func assertOutsideTaskQueueAdmission(t *testing.T, r *busRig, team string) {
	t.Helper()
	var slots, sourceIssues, sourceClaims int
	err := r.st.Pool().QueryRow(t.Context(), `select (select count(*) from slots where issue = $1),
		(select count(*) from issues where key like 'SOURCE-%'), (select count(*) from claims where issue like 'SOURCE-%')`, team).
		Scan(&slots, &sourceIssues, &sourceClaims)
	if err != nil {
		t.Fatal(err)
	}
	if slots != 1 || sourceIssues != 0 || sourceClaims != 0 {
		t.Fatalf("executing team slots=%d, source admission records=%d, source claims=%d", slots, sourceIssues, sourceClaims)
	}
}

func TestScopedTeamWakeDiscoversACommittedOutsideGrant(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	queue, applied := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, true)
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	consumers := startTaskQueueReceiver(t, t.Context(), r, client, queue.offer, queue.configureIntake)
	defer consumers.Close()
	if queue.tracksOutsideIssue("SOURCE-102") {
		t.Fatal("the source was already tracked without the scoped team notification")
	}
	through := publishTeamWake(t, r, team)
	assertOutsideTaskQueueSnapshot(t, receiveOutsideSource(t, applied, team), run)
	r.handled(through)
}

func TestRefusedOutsideTakeLeavesTheTeamsOwnPlanUnclaimed(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	var planAttempts, outsideAttempts atomic.Int32
	queue, _ := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, false, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case cutoverSnapshot(req, team) && planAttempts.Load() == 0:
			writeOutsideTaskTestJSON(t, w, dispatch.WorkflowSnapshot{Issue: team, Project: r.cfg.Project, Open: true, Labeled: true, Status: "in_progress",
				PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Ready: true, ReadinessRevision: 1}})
		case req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+team+"/tasks/@plan/take":
			planAttempts.Add(1)
			writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: "@plan", Attempt: outsideQueuePlanAttempt, TeamRun: run})
		case req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/SOURCE-102/tasks/other/take":
			outsideAttempts.Add(1)
			w.WriteHeader(http.StatusConflict)
		default:
			return false
		}
		return true
	})
	ctx := t.Context()
	source, err := queue.client.WorkflowSnapshot(ctx, "SOURCE-102")
	if err != nil {
		t.Fatal(err)
	}
	check := func(context.Context, string, dispatch.WorkflowTask, ghrepo.Repository) error { return nil }
	_, err = queue.takeOutsideTask(ctx, team, run, "session-authenticated-architect", source, "other", check, ctx.Err)
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || outsideAttempts.Load() != 1 || planAttempts.Load() != 0 {
		t.Fatalf("outside take returned %v after %d outside writes and %d native plan writes", err, outsideAttempts.Load(), planAttempts.Load())
	}
}

func TestOutsideTaskTakesReadyReplacementInsteadOfObservingTheOldGrant(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	const currentInput = "PRODUCER-17"
	const nextAttempt = "d2a331cc-1038-4946-a59b-72288c859817"
	queue, _ := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, true, func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodPost || req.URL.Path != "/api/v2/issues/SOURCE-102/tasks/needed/take" {
			return false
		}
		var take dispatch.TaskTake
		if err := json.NewDecoder(req.Body).Decode(&take); err != nil {
			t.Errorf("decode the outside take: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		if take.HeldAttempt != "" || len(take.DependencyInputs) != 1 || take.DependencyInputs[0].Issue != currentInput {
			t.Errorf("the Ready slot requested its old grant or lost its input: %+v", take)
			w.WriteHeader(http.StatusConflict)
			return true
		}
		writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: "needed", Attempt: nextAttempt, TeamRun: run})
		return true
	})
	ctx := t.Context()
	source, err := queue.client.WorkflowSnapshot(ctx, "SOURCE-102")
	if err != nil {
		t.Fatal(err)
	}
	slot := &source.Tasks[1]
	if slot.Attempt == "" || slot.Ready {
		t.Fatalf("fixture needs an occupied source slot: %+v", slot)
	}
	slot.Ready = true
	slot.DependencyInputs = []dispatch.WorkflowDependencyInput{{Issue: currentInput}}
	check := func(context.Context, string, dispatch.WorkflowTask, ghrepo.Repository) error { return nil }
	got, err := queue.takeOutsideTask(ctx, team, run, "session-authenticated-architect", source, slot.Key, check, ctx.Err)
	if err != nil || got.Attempt != nextAttempt || got.TeamRun != run {
		t.Fatalf("ready replacement returned %+v, %v", got, err)
	}
}

func TestATaskOfAnotherIssueStartsAtItsPacedTurn(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{{firstReservationSource, custodyTestIssue}, {custodyTestIssue, firstReservationSource}} {
		t.Run(order[0]+" first", func(t *testing.T) {
			t.Parallel()
			const ownAttempt = "5e0c2a4b-7d1f-4c55-9a1e-6b0d3f8a2c71"
			st, take := newOutsideBeforeReservation(t)
			source := outsideBeforeReservationSnapshot(take, true)
			source.Repository = new(pacedLaunchRepo)
			held, err := st.ReserveTaskTake(t.Context(), custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(t.Context(), held, ownAttempt); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Pool().Exec(t.Context(), "update issues set last_dispatch_seq = $2 where key = $1", custodyTestIssue, pacedLaunchRevision); err != nil {
				t.Fatal(err)
			}
			build := dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: pacedLaunchRepo}
			p := runPacedLaunchRig(t, st, &source, take.Task, func(ctx context.Context, p *pacedLaunchRig, read dispatch.WorkflowSnapshot) error {
				return p.w.runSelectedTask(ctx, p.dispatch, read, read.Tasks[0], read.Attempts[0])
			})
			p.dispatch.own = &dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true, Revision: pacedLaunchRevision,
				Attempts: []dispatch.WorkflowAttempt{{ID: ownAttempt, TaskKey: build.ID, TeamRun: held.TeamRun, Definition: build, Current: true}},
				Tasks: []dispatch.WorkflowTaskSlot{{ID: build.ID, Key: build.ID, Role: build.Role, TeamRun: held.TeamRun, Attempt: ownAttempt,
					LaunchReady: true, ReadinessRevision: pacedLaunchRevision}}}
			clock := &heldClock{at: time.Now().UTC()}
			p.sup.deps.Clock, p.sup.deps.WakePace, p.sup.deps.TaskStartDue = clock, parkedFor(clock, time.Minute), p.w.taskStartDue
			p.w.life = t.Context()

			machines := make(map[string]*supervise.Machine)
			for _, issue := range order {
				p.issue = issue
				p.deliverSettled()
				task, attempt := take.Task, custodyTestAttempt
				if issue == custodyTestIssue {
					task, attempt = build.ID, ownAttempt
				}
				launch, found, err := st.LatestTaskLaunch(t.Context(), issue, task, attempt)
				if err != nil || !found {
					t.Fatalf("read the launch of %s: found %t, %v", issue, found, err)
				}
				machine, unpin, found, err := p.sup.MachineOf(t.Context(), launch.Claim)
				if err != nil || !found {
					t.Fatalf("the claim of %s: found %t, %v", issue, found, err)
				}
				t.Cleanup(unpin)
				machines[issue] = machine
			}
			if spawned := len(p.rt.CallsOf("Spawn")); spawned != 0 {
				t.Fatalf("%d processes started before their turn, want none", spawned)
			}
			for turn, issue := range order {
				waiting := machines[issue].View().WakeWaiting
				if waiting == nil {
					t.Fatalf("before turn %d the task of %s waits for no turn", turn+1, issue)
				}
				clock.advance(waiting.At.Sub(clock.Now()))
				if fired := clock.fireAt(waiting.At); fired != 1 {
					t.Fatalf("turn %d fired %d timers, want one", turn+1, fired)
				}
				testwait.Eventually(t, fmt.Sprintf("the task of %s to start at turn %d", issue, turn+1), func() bool {
					return len(p.rt.CallsOf("Spawn")) > turn
				})
				testwait.Receive(t, "the turn to read the team's own issue", p.applied)
				if issue != custodyTestIssue {
					testwait.Receive(t, "the turn to read the issue of the waiting task", p.applied)
				}
				calls := p.rt.CallsOf("Spawn")
				if len(calls) != turn+1 || calls[turn].Spec.Claim != machines[issue].Claim().Token {
					t.Fatalf("after turn %d of %v the runtime started %+v, want one process for each turn, the last for the task of %s", turn+1, order, calls, issue)
				}
			}
		})
	}
}

// A Dispatch that does not send take_repository names no repository for a generated duty. The daemon then
// checks no repository, reserves no Take and asks Dispatch for none, as before the field existed. Where Dispatch
// names the repository, the daemon checks that repository and sends it as the Take's capability.
func TestOutsideGeneratedDutyTakesOnlyTheRepositoryDispatchNames(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	const source, duty, granted = "SOURCE-102", "generated/merger/1/needed", "0c6f1b7e-3d2a-4f6b-9e51-2b7a8c4d9f10"
	var named atomic.Value
	named.Store("")
	takes := make(chan dispatch.TaskTake, 2)
	queue, _ := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, false, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case cutoverSnapshot(req, source):
			slot := map[string]any{"id": duty, "key": duty, "role": "merger", "ready": true, "readiness_revision": 9, "cancelled": false}
			if repository := named.Load().(string); repository != "" {
				slot["take_repository"] = repository
			}
			writeOutsideTaskTestJSON(t, w, map[string]any{
				"issue": source, "project": "SOURCE", "revision": 9, "repository": liveRepo, "open": true,
				"plan": map[string]any{"id": "selected", "generation": 1, "source": "plan", "tasks": []map[string]any{
					{"id": "needed", "role": "implementer", "needs": []string{}, "merges": true},
				}},
				"tasks": []any{slot}, "attempts": []any{}, "checks": []any{}, "failure_rounds": []any{},
				"pull_requests": []any{}, "defects": []any{}, "ci_failures": []any{},
			})
			return true
		case req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+source+"/tasks/"+duty+"/take":
			var take dispatch.TaskTake
			if err := json.NewDecoder(req.Body).Decode(&take); err != nil {
				t.Errorf("decode the Take: %v", err)
			}
			takes <- take
			writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: duty, Attempt: granted, TeamRun: take.TeamRun})
			return true
		}
		return false
	})
	ctx := t.Context()
	var checked []string
	check := func(_ context.Context, _ string, task dispatch.WorkflowTask, repo ghrepo.Repository) error {
		checked = append(checked, task.Role+" "+repo.String())
		return nil
	}
	reserved := func() int {
		t.Helper()
		var n int
		if err := r.st.Pool().QueryRow(ctx, `select count(*) from task_take_requests where issue = $1 and task_key = $2`, source, duty).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	older, err := queue.client.WorkflowSnapshot(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if len(older.Tasks) != 1 || older.Tasks[0].TakeRepository != "" {
		t.Fatalf("the older Dispatch's answer = %+v, want one generated slot and no take repository", older.Tasks)
	}
	if _, err := queue.takeOutsideTask(ctx, team, run, "session-authenticated-architect", older, duty, check, ctx.Err); !errors.Is(err, store.ErrTaskCustodyChanged) {
		t.Fatalf("the Take of a generated duty without take_repository = %v, want the custody refusal of a task the daemon cannot find", err)
	}
	if len(checked) != 0 || len(takes) != 0 || reserved() != 0 {
		t.Fatalf("without take_repository the daemon checked %q, sent %d Takes and reserved %d, want none", checked, len(takes), reserved())
	}

	named.Store("acme/generated")
	newer, err := queue.client.WorkflowSnapshot(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := queue.takeOutsideTask(ctx, team, run, "session-authenticated-architect", newer, duty, check, ctx.Err)
	if err != nil || grant.Attempt != granted {
		t.Fatalf("the Take of a generated duty with take_repository = %+v, %v, want attempt %s", grant, err, granted)
	}
	if len(checked) != 1 || checked[0] != "merger acme/generated" {
		t.Fatalf("the daemon checked %q, want the merger role on acme/generated", checked)
	}
	take := <-takes
	if take.Capability == nil || take.Capability.Repository != "acme/generated" || take.Capability.Role != "merger" {
		t.Fatalf("the Take's capability = %+v, want the merger role on acme/generated", take.Capability)
	}
}

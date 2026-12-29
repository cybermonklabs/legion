package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const shownWorkerIssue = "LEGION-404"

type taskAgent struct {
	task  string
	name  claim.Agent
	role  claim.Role
	token claim.Token
}

func (a taskAgent) session() string { return "ses-" + string(a.name) }

var (
	taskImplementer  = taskAgent{"a", "implementer", claim.RoleImplementer, "legion-legion-legion-404-implementer"}
	taskImplementer2 = taskAgent{"b", "implementer-2", claim.RoleImplementer, "legion-legion-legion-404-implementer-2"}
	taskTester       = taskAgent{"b", "tester", claim.RoleTester, "legion-legion-legion-404-tester"}

	taskAgentPlace = record.TaskPlace{Kind: record.PlaceStep, Position: 1}
)

var errWorkerUpdateRolledBack = errors.New("roll the worker's update back")

type workerUpdate func(context.Context) error

type workerField struct {
	name stateevent.Field
	role claim.Role
}

type workerFieldMove struct {
	field     workerField
	held      string
	old, next string
}

type shownWorkerRig struct {
	*stateRig
	claims   *store.Store
	workflow *workflowRuntime
	clock    *heldClock
	read     int
	reader   map[workerField]string
}

func newShownWorkerRig(t *testing.T, agents ...taskAgent) *shownWorkerRig {
	t.Helper()
	clock := &heldClock{}
	r := &shownWorkerRig{stateRig: newStateRig(t), clock: clock, reader: map[workerField]string{}}
	r.runner.now = clock.Now
	r.claims = r.serveState(t, source{runtime: "tmux", admissionCap: 1, startedAt: observedAt, now: clock.Now, stateRun: stateTestRun})
	r.workflow = &workflowRuntime{pool: r.claims.Pool(), records: projectRecords{Store: r.records, project: "LEGION"},
		recordStore: r.records, projectID: "legion", dispatchProject: "LEGION", now: clock.Now, log: quietLogger()}
	version := record.PlanVersion{Issue: shownWorkerIssue, Generation: 1, Version: 1, ArtifactID: "plan-shown-workers",
		Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: observedAt}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, agent := range agents {
		tasks = append(tasks, record.PlanTask{Issue: shownWorkerIssue, Generation: 1, Task: agent.task, PlanVersion: 1,
			BlockText: "Build " + agent.task + ".", State: record.TaskRunning, Place: taskAgentPlace})
		steps = append(steps, record.PlanStep{Issue: shownWorkerIssue, Generation: 1, Task: agent.task, Position: taskAgentPlace.Position,
			Role: string(agent.role), Type: record.BuiltinDeployment.Roles[string(agent.role)].Type, Agent: agent.name})
	}
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		issue := observedIssue(shownWorkerIssue, shownWorkerIssue, "", "in_progress", phase.Implementing)
		_, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Implementing)
		return err
	})
	if _, err := r.claims.OpenTreeLifecycle(t.Context(), "legion", shownWorkerIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", shownWorkerIssue, err)
	}
	return r
}

func (r *shownWorkerRig) publish(t *testing.T) {
	t.Helper()
	publishRecordStates(r.workflow, stateTestRun)
	if err := publishClaimStates(t.Context(), r.claims, r.workflow, stateTestRun); err != nil {
		t.Fatalf("start the publication of the claims' states: %v", err)
	}
}

func (r *shownWorkerRig) launchTasks(t *testing.T, agents ...taskAgent) {
	t.Helper()
	ctx := t.Context()
	for _, agent := range agents {
		take, err := r.claims.ReserveTaskTake(ctx, shownWorkerIssue, agent.task, 1)
		if err != nil {
			t.Fatalf("take the task of %s: %v", agent.name, err)
		}
		attempt := uuid.NewString()
		if err := r.claims.RecordTaskTake(ctx, take, attempt); err != nil {
			t.Fatalf("record the take of the task of %s: %v", agent.name, err)
		}
		launch := claim.TaskLaunch{Issue: shownWorkerIssue, Task: agent.task, Attempt: attempt, Launch: 1}
		if _, err := r.claims.ReserveTaskLaunch(ctx, launch, take.TeamRun, agent.token); err != nil {
			t.Fatalf("reserve the launch of %s: %v", agent.name, err)
		}
	}
}

func (r *shownWorkerRig) put(agent taskAgent, state supervise.ClaimState) workerUpdate {
	return func(ctx context.Context) error {
		_, err := r.claims.PutClaim(ctx, supervise.Claim{Token: agent.token, Project: "legion", Tree: shownWorkerIssue, Issue: shownWorkerIssue,
			Role: agent.role, Generation: 1, Session: agent.session(), State: state})
		return err
	}
}

func (r *shownWorkerRig) writeRecords(write func(context.Context, pgx.Tx, record.Store) error) workerUpdate {
	return func(ctx context.Context) error {
		return store.Transact(pg.InClass(ctx, pg.ClassFacts), r.workflow.pool, func(ctx context.Context, tx pgx.Tx) error {
			return write(ctx, tx, r.workflow.records)
		})
	}
}

func (r *shownWorkerRig) startRun(agent taskAgent, entry int64) workerUpdate {
	return r.writeRecords(func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		task, err := recordtest.TaskOf(ctx, tx, records, shownWorkerIssue, 1, agent.task)
		if err != nil {
			return err
		}
		latest, ran, err := records.LatestRun(ctx, tx, shownWorkerIssue, taskAgentPlace.StepPlace(agent.task))
		if err != nil {
			return err
		}
		if ran && latest.Mark == record.RunOpen {
			if _, _, err := records.EndRun(ctx, tx, latest.Ref, ""); err != nil {
				return err
			}
		}
		started := observedAt.Add(time.Duration(entry) * time.Minute)
		_, err = records.StartRun(ctx, tx, task, taskAgentPlace, record.RunStart{Claim: agent.token, StartedAt: started,
			Entry: record.RunEntry{Entry: entry},
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: agent.task, Step: taskAgentPlace.Position, Kind: taskAgentPlace.Kind, Role: string(agent.role),
					Agent: string(agent.token), Generation: 1, StartedAt: &started}
			}})
		return err
	})
}

func (r *shownWorkerRig) putPhaseRow(agent taskAgent) workerUpdate {
	return r.writeRecords(func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: shownWorkerIssue, Role: agent.role, Claim: agent.token,
			StepTask: agent.task, StepPlace: taskAgentPlace.Position})
	})
}

func (r *shownWorkerRig) enter(agent taskAgent, entry int64) workerUpdate {
	return r.together(r.startRun(agent, entry), r.putPhaseRow(agent))
}

func lingerEnd(fromNow time.Duration) *time.Time {
	at := time.Now().UTC().Add(fromNow).Truncate(time.Microsecond)
	return &at
}

func standIssue(ctx context.Context, tx pgx.Tx, records record.Store, at phase.Phase, status string, lingerUntil *time.Time) error {
	issue, err := records.Issue(ctx, tx, shownWorkerIssue)
	if err != nil {
		return err
	}
	issue.Status, issue.LingerUntil = status, lingerUntil
	_, err = recordtest.SeedAt(ctx, tx, records, *issue, at)
	return err
}

func (r *shownWorkerRig) move(at phase.Phase, status string, lingerUntil *time.Time) workerUpdate {
	return r.writeRecords(func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return standIssue(ctx, tx, records, at, status, lingerUntil)
	})
}

func (r *shownWorkerRig) letTheLingerPass() workerUpdate {
	return func(ctx context.Context) error {
		r.clock.advance(2 * time.Hour)
		return r.workflow.refreshSelectedClaimStates(ctx, shownWorkerIssue, r.clock.Now().UTC())
	}
}

func (r *shownWorkerRig) together(updates ...workerUpdate) workerUpdate {
	return func(ctx context.Context) error {
		return store.Transact(ctx, r.workflow.pool, func(ctx context.Context, _ pgx.Tx) error {
			for _, update := range updates {
				if err := update(ctx); err != nil {
					return err
				}
			}
			return nil
		})
	}
}

func (r *shownWorkerRig) rolledBack(update workerUpdate) workerUpdate {
	return func(ctx context.Context) error {
		err := r.together(update, func(context.Context) error { return errWorkerUpdateRolledBack })(ctx)
		if errors.Is(err, errWorkerUpdateRolledBack) {
			return nil
		}
		return fmt.Errorf("the update was not rolled back: %w", err)
	}
}

func (r *shownWorkerRig) receive(t *testing.T) []workerFieldMove {
	t.Helper()
	r.drain(t)
	return r.hear(t)
}

func (r *shownWorkerRig) hear(t *testing.T) []workerFieldMove {
	t.Helper()
	const absent = "null"
	published := statesPublished(t, r.publisher, r.read)
	r.read += len(published)
	var moves []workerFieldMove
	for _, state := range published {
		for _, event := range state.events {
			if event.Issue != shownWorkerIssue {
				continue
			}
			for _, change := range event.Changes {
				if change.Field != stateevent.FieldClaim && change.Field != stateevent.FieldInTurn {
					continue
				}
				field := workerField{change.Field, change.Role}
				held, known := r.reader[field]
				if !known {
					held = absent
				}
				moves = append(moves, workerFieldMove{field: field, held: held, old: string(change.Old), next: string(change.New)})
				if string(change.New) == absent {
					delete(r.reader, field)
				} else {
					r.reader[field] = string(change.New)
				}
			}
		}
	}
	return moves
}

func (r *shownWorkerRig) observed(t *testing.T) map[workerField]string {
	t.Helper()
	ctx, cancel := replyContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.stateURL+"/legion/v1/state?view=observed", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	response, err := r.stateClient.Do(request)
	if err != nil {
		t.Fatalf("GET the observed state: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET the observed state = %d %s (%v), want the state", response.StatusCode, body, err)
	}
	var state struct {
		Issues map[string]api.ObservedIssue `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the observed state %s: %v", body, err)
	}
	fields := map[workerField]string{}
	for role, worker := range state.Issues[shownWorkerIssue].Workers {
		if worker.Claim.InTurn == nil {
			t.Fatalf("the observed state shows the %s %+v, want it to say whether it is in a turn", role, worker.Claim)
		}
		fields[workerField{stateevent.FieldClaim, role}] = strconv.Quote(worker.Claim.State)
		fields[workerField{stateevent.FieldInTurn, role}] = strconv.FormatBool(*worker.Claim.InTurn)
	}
	return fields
}

func (r *shownWorkerRig) startFromTheObservedState(t *testing.T) {
	t.Helper()
	r.receive(t)
	r.reader = r.observed(t)
}

func (r *shownWorkerRig) shows(t *testing.T, after string, agents ...taskAgent) {
	t.Helper()
	var state api.State
	if err := json.Unmarshal(r.getState(t), &state); err != nil {
		t.Fatalf("decode the state: %v", err)
	}
	sessions, want := map[claim.Role]string{}, map[claim.Role]string{}
	for role, worker := range state.Issues[shownWorkerIssue].Workers {
		sessions[role] = worker.Claim.Session
	}
	for _, agent := range agents {
		want[agent.role] = agent.session()
	}
	if !maps.Equal(sessions, want) {
		t.Fatalf("after %s the state shows the sessions %v, want %v: this case compares other workers than it names", after, sessions, want)
	}
}

func (r *shownWorkerRig) agree(t *testing.T, after string, shown ...taskAgent) {
	t.Helper()
	r.shows(t, after, shown...)
	if observed := r.observed(t); !maps.Equal(r.reader, observed) {
		t.Errorf("after %s a reader of the messages holds %v and the observed state is %v, want the same", after, r.reader, observed)
	}
}

func toldFromHeld(t *testing.T, after string, moves []workerFieldMove) {
	t.Helper()
	for _, move := range moves {
		if move.old != move.held {
			t.Errorf("%s told %v as %s -> %s, want it told from %s, which the reader held", after, move.field, move.old, move.next, move.held)
		}
	}
}

func (r *shownWorkerRig) follow(t *testing.T, after string) {
	t.Helper()
	toldFromHeld(t, after, r.receive(t))
}

func (r *shownWorkerRig) awaitAgreement(t *testing.T, after string, shown ...taskAgent) {
	t.Helper()
	r.shows(t, after, shown...)
	observed := r.observed(t)
	testwait.Eventually(t, fmt.Sprintf("a reader of the messages to hold %v after %s", observed, after), func() bool {
		toldFromHeld(t, after, r.hear(t))
		return maps.Equal(r.reader, observed)
	})
}

func (r *shownWorkerRig) write(t *testing.T, name string, update workerUpdate) {
	t.Helper()
	if err := update(t.Context()); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func (r *shownWorkerRig) step(t *testing.T, name string, update workerUpdate, shown ...taskAgent) {
	t.Helper()
	r.write(t, name, update)
	r.follow(t, name)
	r.agree(t, name, shown...)
	r.write(t, name+", written again", update)
	if again := r.receive(t); len(again) != 0 {
		t.Errorf("%s, written again, told %+v, want nothing", name, again)
	}
}

func startWorkerUpdate(ctx context.Context, update workerUpdate) <-chan error {
	ends := make(chan error, 1)
	go func() { ends <- update(ctx) }()
	return ends
}

func (r *shownWorkerRig) hold(t *testing.T, update workerUpdate) (ends <-chan error, commit func()) {
	t.Helper()
	written, released := make(chan struct{}, 1), make(chan struct{})
	commit = sync.OnceFunc(func() { close(released) })
	t.Cleanup(commit)
	ends = startWorkerUpdate(t.Context(), r.together(update, func(context.Context) error {
		written <- struct{}{}
		<-released
		return nil
	}))
	testwait.Eventually(t, "the held update to be written", func() bool { return len(written)+len(ends) > 0 })
	return ends, commit
}

func (r *shownWorkerRig) awaitEndsOrLockWaits(t *testing.T, want int, updates ...<-chan error) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d overlapping updates to end or to wait on a lock", want), func() bool {
		settled := 0
		for _, ends := range updates {
			settled += len(ends)
		}
		var waiting int
		if err := r.pool.QueryRow(t.Context(),
			"select count(*) from pg_stat_activity where datname = current_database() and "+lockwaittest.Waiting).Scan(&waiting); err != nil {
			t.Fatalf("count the updates that wait on a lock: %v", err)
		}
		return settled+waiting >= want
	})
}

func finishWorkerUpdates(t *testing.T, updates ...<-chan error) {
	t.Helper()
	for i, ends := range updates {
		if err := testwait.Receive(t, fmt.Sprintf("overlapping update %d", i+1), ends); err != nil {
			t.Fatalf("overlapping update %d: %v", i+1, err)
		}
	}
}

func (r *shownWorkerRig) secondWhileFirstIsUncommitted(t *testing.T, first, second workerUpdate) {
	t.Helper()
	firstEnds, commit := r.hold(t, first)
	secondEnds := startWorkerUpdate(t.Context(), second)
	r.awaitEndsOrLockWaits(t, 1, secondEnds)
	commit()
	finishWorkerUpdates(t, firstEnds, secondEnds)
}

func (r *shownWorkerRig) secondWhileFirstIsInItsCommit(t *testing.T, first, second workerUpdate) {
	t.Helper()
	sequencedEarly := func(ctx context.Context) error {
		return store.Transact(ctx, r.workflow.pool, func(ctx context.Context, tx pgx.Tx) error {
			other := stateIssue()
			if err := recordtest.WriteIssue(ctx, tx, r.workflow.records, other); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "set constraints all immediate")
			return err
		})
	}
	otherEnds, commit := r.hold(t, sequencedEarly)
	firstEnds := startWorkerUpdate(t.Context(), first)
	r.awaitEndsOrLockWaits(t, 1, firstEnds)
	secondEnds := startWorkerUpdate(t.Context(), second)
	r.awaitEndsOrLockWaits(t, 2, firstEnds, secondEnds)
	commit()
	finishWorkerUpdates(t, otherEnds, firstEnds, secondEnds)
}

func TestTheStateLaneKeepsTheWorkersOfTwoTaskAgentsThatTheStateShows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		launched     bool
		entered      []taskAgent
		shown, other taskAgent
	}{
		{"one role with no phase entry shows the first token", true, nil, taskImplementer, taskImplementer2},
		{"one role shows the agent of its newest phase entry", true, []taskAgent{taskImplementer, taskImplementer2}, taskImplementer2, taskImplementer},
		{"one role of two claims that no task launch holds shows the first token", false, nil, taskImplementer, taskImplementer2},
		{"two roles each show their own agent", true, []taskAgent{taskImplementer, taskTester}, taskImplementer, taskTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newShownWorkerRig(t, tc.shown, tc.other)
			r.publish(t)
			if tc.launched {
				r.launchTasks(t, tc.shown, tc.other)
			}
			for i, agent := range tc.entered {
				r.write(t, "the phase entry of "+string(agent.name), r.enter(agent, int64(i+1)))
			}
			visible := []taskAgent{tc.shown}
			if tc.other.role != tc.shown.role {
				visible = append(visible, tc.other)
			}
			r.step(t, "the other agent's admission", r.put(tc.other, supervise.StateQueued), tc.other)
			r.step(t, "the other agent's turn before the shown agent's admission", r.put(tc.other, supervise.StateWorking), tc.other)
			r.step(t, "the shown agent's admission", r.put(tc.shown, supervise.StateQueued), visible...)
			for _, step := range []struct {
				name  string
				agent taskAgent
				state supervise.ClaimState
			}{
				{"the other agent's ready while the shown agent is queued", tc.other, supervise.StateReady},
				{"the shown agent's turn", tc.shown, supervise.StateWorking},
				{"the other agent's failure while the shown agent works", tc.other, supervise.StateFailed},
				{"the shown agent's ready after the other agent's failure", tc.shown, supervise.StateReady},
				{"the other agent's queue for a relaunch", tc.other, supervise.StateQueued},
				{"the other agent's relaunch", tc.other, supervise.StateLaunching},
				{"the other agent's turn while the shown agent is ready", tc.other, supervise.StateWorking},
				{"the shown agent's failure while the other agent works", tc.shown, supervise.StateFailed},
				{"the other agent's ready after the shown agent's failure", tc.other, supervise.StateReady},
				{"the other agent's end before the shown agent's", tc.other, supervise.StateQueued},
				{"the shown agent's turn after the other agent's end", tc.shown, supervise.StateWorking},
				{"the shown agent's end after the other agent's", tc.shown, supervise.StateQueued},
				{"the other agent's turn after the shown agent's end", tc.other, supervise.StateWorking},
				{"the other agent's end after the shown agent's", tc.other, supervise.StateQueued},
			} {
				r.step(t, step.name, r.put(step.agent, step.state), visible...)
			}
		})
	}
}

func TestTheStateLaneTellsAShownWorkerThatChangesWithNoClaimWrite(t *testing.T) {
	t.Parallel()
	published := func(t *testing.T) *shownWorkerRig {
		t.Helper()
		r := newShownWorkerRig(t, taskImplementer, taskImplementer2)
		r.publish(t)
		r.launchTasks(t, taskImplementer, taskImplementer2)
		return r
	}

	t.Run("a phase entry replaces the shown worker", func(t *testing.T) {
		r := published(t)
		r.step(t, "implementer-2's ready", r.put(taskImplementer2, supervise.StateReady), taskImplementer2)
		r.step(t, "implementer's turn", r.put(taskImplementer, supervise.StateWorking), taskImplementer)
		r.step(t, "implementer-2's phase entry", r.enter(taskImplementer2, 1), taskImplementer2)
		r.step(t, "implementer's last update, written again once it is hidden", r.put(taskImplementer, supervise.StateWorking), taskImplementer2)
		r.step(t, "implementer's delayed failure once it is hidden", r.put(taskImplementer, supervise.StateFailed), taskImplementer2)
		r.step(t, "implementer's newer phase entry", r.enter(taskImplementer, 2), taskImplementer)
		r.step(t, "implementer-2's turn and newer phase entry in one transaction",
			r.together(r.put(taskImplementer2, supervise.StateWorking), r.enter(taskImplementer2, 3)), taskImplementer2)
	})

	t.Run("a run and its phase row written apart each choose the shown worker", func(t *testing.T) {
		r := published(t)
		r.step(t, "implementer's ready", r.put(taskImplementer, supervise.StateReady), taskImplementer)
		r.step(t, "implementer-2's turn", r.put(taskImplementer2, supervise.StateWorking), taskImplementer)
		r.step(t, "implementer-2's run with no phase row", r.startRun(taskImplementer2, 1), taskImplementer)
		r.step(t, "the phase row of implementer-2's run", r.putPhaseRow(taskImplementer2), taskImplementer2)
		r.step(t, "implementer's newer phase entry", r.enter(taskImplementer, 2), taskImplementer)
		r.step(t, "implementer-2's newest run over its stored phase row", r.startRun(taskImplementer2, 3), taskImplementer2)
	})

	t.Run("a rolled-back update tells nothing and keeps the next one's change", func(t *testing.T) {
		r := published(t)
		r.step(t, "implementer-2's turn", r.put(taskImplementer2, supervise.StateWorking), taskImplementer2)
		r.step(t, "implementer's ready", r.put(taskImplementer, supervise.StateReady), taskImplementer)
		r.step(t, "implementer's rolled-back failure", r.rolledBack(r.put(taskImplementer, supervise.StateFailed)), taskImplementer)
		r.step(t, "implementer-2's rolled-back phase entry", r.rolledBack(r.enter(taskImplementer2, 1)), taskImplementer)
		r.step(t, "implementer's failure", r.put(taskImplementer, supervise.StateFailed), taskImplementer)
		r.step(t, "implementer-2's phase entry", r.enter(taskImplementer2, 1), taskImplementer2)
	})

	queuedAgentShown := func(t *testing.T, hidden supervise.ClaimState) *shownWorkerRig {
		t.Helper()
		r := published(t)
		r.step(t, "implementer-2's queue", r.put(taskImplementer2, supervise.StateQueued), taskImplementer2)
		r.step(t, "implementer-2's phase entry", r.enter(taskImplementer2, 1), taskImplementer2)
		r.step(t, "implementer's update while it is hidden", r.put(taskImplementer, hidden), taskImplementer2)
		return r
	}

	t.Run("the issue's end with no linger shows the running agent in the same write", func(t *testing.T) {
		r := queuedAgentShown(t, supervise.StateWorking)
		r.step(t, "the issue's end with no linger", r.move(phase.Done, "done", lingerEnd(0)), taskImplementer)
		r.step(t, "implementer-2's delayed queue after the issue's end", r.put(taskImplementer2, supervise.StateQueued), taskImplementer)
		r.step(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer2)
	})

	t.Run("the write that ends the issue's linger shows the running agent", func(t *testing.T) {
		r := queuedAgentShown(t, supervise.StateWorking)
		r.step(t, "the issue's end with a linger", r.move(phase.Done, "done", lingerEnd(time.Hour)), taskImplementer2)
		r.step(t, "the write that ends the linger", r.move(phase.Done, "done", nil), taskImplementer)
		r.step(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer2)
	})

	t.Run("the passing of the issue's linger shows the running agent", func(t *testing.T) {
		r := queuedAgentShown(t, supervise.StateWorking)
		r.step(t, "the issue's end with a linger", r.move(phase.Done, "done", lingerEnd(time.Hour)), taskImplementer2)
		r.step(t, "the passing of the linger", r.letTheLingerPass(), taskImplementer)
		r.step(t, "implementer-2's delayed queue after the linger", r.put(taskImplementer2, supervise.StateQueued), taskImplementer)
		r.step(t, "implementer's ready after the linger", r.put(taskImplementer, supervise.StateReady), taskImplementer)
		r.step(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer2)
	})

	t.Run("the passing of the issue's linger removes the last worker of the role", func(t *testing.T) {
		r := queuedAgentShown(t, supervise.StateQueued)
		r.step(t, "the issue's end with a linger", r.move(phase.Done, "done", lingerEnd(time.Hour)), taskImplementer2)
		r.step(t, "the passing of the linger", r.letTheLingerPass())
		r.step(t, "implementer-2's delayed queue after the linger", r.put(taskImplementer2, supervise.StateQueued))
		r.step(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer2)
	})

	t.Run("the issue's end removes the last worker of the role", func(t *testing.T) {
		r := published(t)
		r.step(t, "implementer's queue", r.put(taskImplementer, supervise.StateQueued), taskImplementer)
		r.step(t, "implementer-2's queue", r.put(taskImplementer2, supervise.StateQueued), taskImplementer)
		r.step(t, "the issue's end", r.move(phase.Done, "done", nil))
		r.step(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer)
	})
}

func TestTheRunningOutboxTellsTheShownWorkerWhenTheIssuesLingerEnds(t *testing.T) {
	t.Parallel()
	r := newShownWorkerRig(t, taskImplementer, taskImplementer2)
	r.clock.advance(time.Minute)
	runner := r.workflow.newOutbox(r.publisher, nil, nil, nil, false)
	runner.runs = func(lane record.OutboxLane) bool { return lane == record.LaneLifecycle || lane == record.LaneState }
	r.workflow.outboxWake.Store(runner)
	r.publish(t)
	r.launchTasks(t, taskImplementer, taskImplementer2)
	runLanes(t, runner, r.clock)
	refreshRows := func() int {
		t.Helper()
		var rows int
		if err := r.pool.QueryRow(t.Context(), "select count(*) from outbox where kind = $1 and issue = $2",
			string(record.OutboxKindSelectedClaimRefresh), shownWorkerIssue).Scan(&rows); err != nil {
			t.Fatalf("count the refresh rows of %s: %v", shownWorkerIssue, err)
		}
		return rows
	}

	lingerUntil := r.clock.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	untilLingerEnds := lingerUntil.Sub(r.clock.Now())
	r.write(t, "implementer-2's queue", r.put(taskImplementer2, supervise.StateQueued))
	r.write(t, "implementer-2's phase entry", r.enter(taskImplementer2, 1))
	r.write(t, "implementer's turn while it is hidden", r.put(taskImplementer, supervise.StateWorking))
	r.write(t, "the issue's end with a linger", r.move(phase.Done, "done", &lingerUntil))
	r.awaitAgreement(t, "the issue's end with a linger", taskImplementer2)
	testwait.Eventually(t, "the outbox to wait for the refresh due at the linger's end", func() bool {
		live, _ := r.clock.armed(untilLingerEnds)
		return live == 1
	})

	r.clock.advance(untilLingerEnds - time.Microsecond)
	testwait.Eventually(t, "the outbox to look a microsecond before the linger's end and wait again", func() bool {
		r.clock.fire(untilLingerEnds)
		live, _ := r.clock.armed(time.Microsecond)
		return live == 1
	})
	if rows := refreshRows(); rows != 1 {
		t.Fatalf("%d refresh rows are queued a microsecond before the linger's end, want the 1 that is due at its end", rows)
	}
	r.awaitAgreement(t, "the last microsecond of the linger", taskImplementer2)

	r.clock.advance(time.Microsecond)
	testwait.Eventually(t, "the outbox to run and finish the refresh due at the linger's end", func() bool {
		r.clock.fire(time.Microsecond)
		return refreshRows() == 0
	})
	r.awaitAgreement(t, "the linger's end", taskImplementer)
}

func TestTheStateLaneStartedOverStoredClaimsKeepsTheWorkersThatTheStateShows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                          string
		implementer, otherImplementer supervise.ClaimState
		first                         func(*shownWorkerRig) workerUpdate
		shown                         []taskAgent
	}{
		{"the first update is the hidden agent's", supervise.StateWorking, supervise.StateReady,
			func(r *shownWorkerRig) workerUpdate { return r.put(taskImplementer2, supervise.StateFailed) }, []taskAgent{taskImplementer}},
		{"the first update is the hidden agent's phase entry", supervise.StateWorking, supervise.StateReady,
			func(r *shownWorkerRig) workerUpdate { return r.enter(taskImplementer2, 1) }, []taskAgent{taskImplementer2}},
		{"the first update is the issue's end", supervise.StateQueued, supervise.StateQueued,
			func(r *shownWorkerRig) workerUpdate { return r.move(phase.Done, "done", nil) }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newShownWorkerRig(t, taskImplementer, taskImplementer2)
			r.launchTasks(t, taskImplementer, taskImplementer2)
			r.write(t, "implementer's stored state", r.put(taskImplementer, tc.implementer))
			r.write(t, "implementer-2's stored state", r.put(taskImplementer2, tc.otherImplementer))
			r.publish(t)
			r.startFromTheObservedState(t)
			r.write(t, tc.name, tc.first(r))
			r.follow(t, tc.name)
			r.agree(t, tc.name, tc.shown...)
		})
	}
}

func TestTheStateLaneKeepsTheShownWorkerWhenUpdatesOverlap(t *testing.T) {
	t.Parallel()
	for _, overlap := range []struct {
		name string
		run  func(*shownWorkerRig, *testing.T, workerUpdate, workerUpdate)
	}{
		{"the first is uncommitted", (*shownWorkerRig).secondWhileFirstIsUncommitted},
		{"the first is in its commit", (*shownWorkerRig).secondWhileFirstIsInItsCommit},
	} {
		for _, pair := range []struct {
			name          string
			implementer   supervise.ClaimState
			first, second func(*shownWorkerRig) workerUpdate
			shown         taskAgent
		}{
			{"the hidden agent's failure, then the shown agent's turn", supervise.StateReady,
				func(r *shownWorkerRig) workerUpdate { return r.put(taskImplementer2, supervise.StateFailed) },
				func(r *shownWorkerRig) workerUpdate { return r.put(taskImplementer, supervise.StateWorking) }, taskImplementer},
			{"the shown agent's turn, then the phase entry that hides it", supervise.StateReady,
				func(r *shownWorkerRig) workerUpdate { return r.put(taskImplementer, supervise.StateWorking) },
				func(r *shownWorkerRig) workerUpdate { return r.enter(taskImplementer2, 1) }, taskImplementer2},
			{"a phase entry, then the turn of the agent it hides", supervise.StateReady,
				func(r *shownWorkerRig) workerUpdate { return r.enter(taskImplementer2, 1) },
				func(r *shownWorkerRig) workerUpdate { return r.put(taskImplementer, supervise.StateWorking) }, taskImplementer2},
			{"the issue's end, then the turn of the agent it uncovers", supervise.StateQueued,
				func(r *shownWorkerRig) workerUpdate { return r.move(phase.Done, "done", nil) },
				func(r *shownWorkerRig) workerUpdate { return r.put(taskImplementer2, supervise.StateWorking) }, taskImplementer2},
		} {
			t.Run(pair.name+", while "+overlap.name, func(t *testing.T) {
				r := newShownWorkerRig(t, taskImplementer, taskImplementer2)
				r.publish(t)
				r.launchTasks(t, taskImplementer, taskImplementer2)
				r.write(t, "implementer's stored state", r.put(taskImplementer, pair.implementer))
				r.write(t, "implementer-2's stored state", r.put(taskImplementer2, supervise.StateReady))
				r.startFromTheObservedState(t)
				overlap.run(r, t, pair.first(r), pair.second(r))
				r.follow(t, pair.name)
				r.agree(t, pair.name, pair.shown)
			})
		}
	}
}

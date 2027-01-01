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

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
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
	issue    string
}

func newShownWorkerRig(t *testing.T, agents ...taskAgent) *shownWorkerRig {
	t.Helper()
	clock := &heldClock{}
	r := &shownWorkerRig{stateRig: newStateRig(t), clock: clock, reader: map[workerField]string{}, issue: shownWorkerIssue}
	r.runner.now = clock.Now
	r.runWorkflow(r.serveState(t, source{runtime: "tmux", admissionCap: 1, startedAt: observedAt, now: clock.Now, stateRun: stateTestRun}))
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

func (r *shownWorkerRig) runWorkflow(claims *store.Store) {
	r.claims = claims
	r.pool, r.runner.pool = claims.Pool(), claims.Pool()
	r.workflow = &workflowRuntime{pool: claims.Pool(), records: projectRecords{Store: r.records, project: "LEGION"},
		recordStore: r.records, projectID: "legion", dispatchProject: "LEGION", now: r.clock.Now, log: quietLogger()}
	r.workflow.selectedClaims = installSelectedClaimPublication(claims, r.workflow.dispatchProject, r.workflow.projectID, r.workflow.clockNow, r.workflow)
}

func (r *shownWorkerRig) restart(t *testing.T) {
	t.Helper()
	claims, err := testpg.OpenStore(context.Background(), r.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the restarted daemon's store: %v", err)
	}
	t.Cleanup(claims.Close)
	r.runWorkflow(claims)
	r.publish(t)
}

func (r *shownWorkerRig) forgetThePublishedClaims(t *testing.T) {
	t.Helper()
	for _, forget := range []string{`delete from selected_claim_states`, `update state_publication set claims_visible_at = null`} {
		if _, err := r.pool.Exec(t.Context(), forget); err != nil {
			t.Fatalf("forget the published claims (%s): %v", forget, err)
		}
	}
}

func (r *shownWorkerRig) publish(t *testing.T) {
	t.Helper()
	if err := store.Transact(t.Context(), r.claims.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		schema, err := r.claims.SchemaVersionTx(ctx, tx)
		if err != nil {
			return err
		}
		return r.workflow.queueStateBoot(ctx, tx, stateTestRun, api.Settings{}, int64(schema), nil)
	}); err != nil {
		t.Fatalf("boot the state publication: %v", err)
	}
	publishRecordStates(r.workflow, stateTestRun)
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
		_, err := r.claims.PutClaim(ctx, supervise.Claim{Token: agent.token, Project: "legion", Tree: r.issue, Issue: r.issue,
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

func (r *shownWorkerRig) refresh() workerUpdate {
	return func(ctx context.Context) error {
		return r.workflow.refreshSelectedClaimStates(ctx, r.issue, r.clock.Now().UTC())
	}
}

func (r *shownWorkerRig) letTheLingerPass() workerUpdate {
	return func(ctx context.Context) error {
		r.clock.advance(2 * time.Hour)
		return r.refresh()(ctx)
	}
}

type refreshRowCounts struct{ queued, leased, waiting int }

func (r *shownWorkerRig) refreshRows(t *testing.T) refreshRowCounts {
	t.Helper()
	var rows refreshRowCounts
	if err := r.pool.QueryRow(t.Context(), `select count(*), count(*) filter (where lease_token <> ''),
			count(*) filter (where lease_token = '' and attempts = 1 and next_at = (payload->>'dueAt')::timestamptz)
		from outbox where kind = $1 and issue = $2`,
		string(record.OutboxKindSelectedClaimRefresh), shownWorkerIssue).Scan(&rows.queued, &rows.leased, &rows.waiting); err != nil {
		t.Fatalf("read the refresh rows of %s: %v", shownWorkerIssue, err)
	}
	return rows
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
			if event.Issue != r.issue {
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
	for role, worker := range state.Issues[r.issue].Workers {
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
	for role, worker := range state.Issues[r.issue].Workers {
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
	holdCounter := func(ctx context.Context) error {
		return store.Transact(ctx, r.workflow.pool, func(ctx context.Context, tx pgx.Tx) error {
			var sequence int64
			return tx.QueryRow(ctx, `select last_seq from state_publication where project = 'LEGION' for update`).Scan(&sequence)
		})
	}
	otherEnds, commit := r.hold(t, holdCounter)
	firstEnds := startWorkerUpdate(t.Context(), first)
	r.awaitEndsOrLockWaits(t, 1, firstEnds)
	secondEnds := startWorkerUpdate(t.Context(), second)
	r.awaitEndsOrLockWaits(t, 2, firstEnds, secondEnds)
	commit()
	finishWorkerUpdates(t, otherEnds, firstEnds, secondEnds)
}

func newLingeringWorkerRig(t *testing.T) *shownWorkerRig {
	t.Helper()
	r := newShownWorkerRig(t, taskImplementer)
	r.publish(t)
	r.launchTasks(t, taskImplementer)
	r.write(t, "implementer's queue", r.put(taskImplementer, supervise.StateQueued))
	r.write(t, "the issue's end with a linger", r.move(phase.Done, "done", lingerEnd(time.Hour)))
	return r
}

func (r *shownWorkerRig) tellsNothing(t *testing.T, name string, update workerUpdate) {
	t.Helper()
	r.write(t, name, update)
	if moves := r.receive(t); len(moves) != 0 {
		t.Errorf("%s told %+v, want nothing", name, moves)
	}
}

func (r *shownWorkerRig) tells(t *testing.T, name string, update workerUpdate, shown ...taskAgent) {
	t.Helper()
	r.write(t, name, update)
	r.follow(t, name)
	r.agree(t, name, shown...)
}

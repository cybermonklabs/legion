package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *server) projectState(w http.ResponseWriter, r *http.Request) (State, bool) {
	reading, cancel := context.WithTimeout(r.Context(), s.stateBound)
	defer cancel()
	var state State
	var claims []supervise.Claim
	read := func(ctx context.Context, tx pgx.Tx) (err error) {
		state, claims, err = s.state.State(ctx, tx)
		return err
	}
	if !s.readSnapshot(w, r, reading, "api: state source failed", s.flowSnapshotVersion(), read) {
		return State{}, false
	}
	if s.consumerLag != nil {
		state.Consumers = ConsumerLagViewsOf(s.consumerLag(reading))
	}
	state.LowestPluginContract = lowestPluginContract(claims)
	return state, true
}

func (s *server) observedState(w http.ResponseWriter, r *http.Request) (State, bool) {
	return s.boundedSnapshot(w, r, "api: observed state source failed", s.flowSnapshotVersion(), s.state.ObservedState)
}

func (s *server) recordState(w http.ResponseWriter, r *http.Request, key string, named claim.Token) (Issue, bool, bool) {
	ctx, cancel := context.WithTimeout(r.Context(), s.stateBound)
	defer cancel()
	r = r.WithContext(ctx)
	var issue Issue
	var recorded bool
	ok := s.readSnapshot(w, r, ctx, "api: record source failed", nil, func(ctx context.Context, tx pgx.Tx) error {
		state, err := s.state.Record(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue, recorded = state.Issues[key]; recorded && named != "" {
			err = s.describeCompletion(ctx, tx, &issue, key, named)
		}
		return err
	})
	if ok && recorded && r.URL.Query().Get("view") == goalView {
		issues := map[string]Issue{key: issue}
		if err := s.readNativeGoalPlans(ctx, issues); err != nil {
			s.logRequestFailure(r, err, "api: record task source failed")
			s.refuse(w, r, http.StatusBadGateway, "record task state unavailable")
			return Issue{}, false, false
		}
		issue = issues[key]
	}
	return issue, recorded, ok
}

func (s *server) flowSnapshotVersion() func() [2]uint64 {
	if versioned, ok := s.state.(interface{ StateSnapshotVersion() [2]uint64 }); ok {
		return versioned.StateSnapshotVersion
	}
	return nil
}

func (s *server) boundedSnapshot(w http.ResponseWriter, r *http.Request, failed string, version func() [2]uint64, read func(ctx context.Context, tx pgx.Tx) (State, error)) (State, bool) {
	reading, cancel := context.WithTimeout(r.Context(), s.stateBound)
	defer cancel()
	var state State
	if !s.readSnapshot(w, r, reading, failed, version, func(ctx context.Context, tx pgx.Tx) (err error) {
		state, err = read(ctx, tx)
		return err
	}) {
		return State{}, false
	}
	return state, true
}

func (s *server) readSnapshot(w http.ResponseWriter, r *http.Request, reading context.Context, failed string, currentVersion func() [2]uint64, read func(ctx context.Context, tx pgx.Tx) error) bool {
	if s.stateTransactions == nil {
		s.log.Error("api: state transaction source is unset")
		s.refuse(w, r, http.StatusInternalServerError, "state unavailable")
		return false
	}
	failure := "api: begin state transaction failed"
	for range 3 {
		var version [2]uint64
		if currentVersion != nil {
			version = currentVersion()
		}
		err := store.TransactWith(reading, s.stateTransactions, pgx.TxOptions{
			IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
		}, func(ctx context.Context, tx pgx.Tx) error {
			failure = "api: commit state transaction failed"
			if _, err := tx.Exec(ctx, "set local statement_timeout = "+strconv.FormatInt(statementBound(s.stateBound), 10)); err != nil {
				failure = "api: bound the state transaction's statements failed"
				return err
			}
			err := read(ctx, tx)
			if err != nil {
				failure = failed
			}
			return err
		})
		if err != nil {
			s.logRequestFailure(r, err, failure)
			s.refuse(w, r, http.StatusInternalServerError, "state unavailable")
			return false
		}
		if currentVersion == nil || version == currentVersion() {
			return true
		}
	}
	s.refuse(w, r, http.StatusServiceUnavailable, "state changed while reading")
	return false
}

func (s *server) stateRoute(w http.ResponseWriter, r *http.Request) {
	if views := r.URL.Query()["view"]; len(views) == 1 && views[0] == goalView {
		s.goalStateRoute(w, r)
		return
	}
	observed, others := stateViewOf(r)
	if others != nil {
		if skipped, logged := s.otherViews.admit(s.now()); logged {
			s.log.Warn("api: the request's state view is unrecognized, so it gets the whole state; a later version may refuse such a request",
				"views", others, "onlyView", observedView, "goalView", goalView, "caller", r.RemoteAddr, "skipped", skipped)
		}
	}
	if observed {
		view, ok := s.observedState(w, r)
		if !ok {
			return
		}
		s.writeAnswer(w, r, AnswerObservedState, http.StatusOK, view)
		return
	}
	state, ok := s.projectState(w, r)
	if !ok {
		return
	}
	s.writeAnswer(w, r, AnswerState, http.StatusOK, state)
}

func (s *server) goalStateRoute(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.stateBound)
	defer cancel()
	r = r.WithContext(ctx)
	root, _ := claim.Token(r.Header.Get(stateClaimHeader)).Issue()
	state, ok := s.boundedSnapshot(w, r, "api: goal state source failed", s.flowSnapshotVersion(), func(ctx context.Context, tx pgx.Tx) (State, error) {
		state, _, err := s.state.State(ctx, tx)
		return state, err
	})
	if !ok {
		return
	}
	issues := make(map[string]Issue)
	if issue := state.Issues[root]; issue.Goal != nil && claim.IsTreeRoot(root, issue.Tree) {
		for key, member := range state.Issues {
			if member.Tree == root {
				issues[key] = member
			}
		}
	}
	if err := s.readNativeGoalPlans(ctx, issues); err != nil {
		s.logRequestFailure(r, err, "api: goal task source failed")
		s.writeAnswer(w, r, AnswerRefusal, http.StatusBadGateway, GoalTasksRefusal{
			Error: goalTasksUnavailable, Reason: redact.URLCredentials(err.Error())})
		return
	}
	state.Issues = issues
	s.writeAnswer(w, r, AnswerState, http.StatusOK, state)
}

const goalTasksUnavailable = "goal task state unavailable"

// GoalTasksRefusal is the goal state's 502 where it cannot take the plans and tasks of the root's
// tree from Dispatch. `error` is always goalTasksUnavailable, the one sentence the Oh My Pi goal
// reader matches on (readGoalState in packages/pi-shared/src/goal-context.ts); `reason` names the
// issue and the cause, so the architect's goal context can say what stands in the way. A caller
// below the plan-moves entry is served the bare refusal (shapeAnswer).
type GoalTasksRefusal struct {
	Error  string `json:"error"`
	Reason string `json:"reason,omitempty"`
}

type goalTaskLaunch struct {
	issue, task, attempt, team, session string
	number                              uint64
}

type goalTaskWorker struct {
	token claim.Token
	state supervise.ClaimState
}

func (s *server) readNativeGoalPlans(ctx context.Context, issues map[string]Issue) error {
	client, ok := s.dispatch.(dispatch.WorkflowSnapshotReader)
	if !ok || len(issues) == 0 {
		// With no Dispatch workflow reader the goal view answers the daemon's own rows. Those rows of
		// an issue imported into Dispatch's task workflow are the copy the import read, so where the
		// issues hold one the goal view refuses instead.
		for _, key := range slices.Sorted(maps.Keys(issues)) {
			if !ok && issues[key].taskWorkflowImported {
				return fmt.Errorf("no Dispatch workflow reader is configured for %s, an issue imported into Dispatch's task workflow", key)
			}
		}
		return nil
	}
	snapshots := make([]dispatch.WorkflowSnapshot, 0, len(issues))
	keys := make([]string, 0, len(issues))
	// The members are read in key order, so where several cannot be read the refusal names the same
	// one on every read.
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		imported := issues[key].taskWorkflowImported
		snapshot, err := client.WorkflowSnapshot(ctx, key)
		// Dispatch holds no workflow for this issue, or no route to one. An issue the daemon never
		// imported into Dispatch's task workflow keeps the plan and tasks the daemon recorded itself,
		// and the other issues keep their goal view. An imported issue has its plan and tasks in
		// Dispatch alone: the daemon's rows of it are the copy the import read, so the goal view
		// refuses rather than answer that copy.
		if dispatch.Missing(err) {
			if imported {
				return fmt.Errorf("Dispatch holds no workflow for %s, an issue imported into Dispatch's task workflow: %w", key, err)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("read the selected goal plan of %s: %w", key, err)
		}
		if snapshot.Issue != key || snapshot.Project != s.dispatchProject {
			return fmt.Errorf("Dispatch returned another issue's goal plan for %s", key)
		}
		// An issue imported into Dispatch's task workflow has its plan and tasks in Dispatch alone: the
		// daemon's own rows of them are the copy the import read, and the record shows none of the
		// plan's moves for it. So where Dispatch selects no plan for it, as after an import that carried
		// a person's wait and no plan, the issue has no plan and no tasks, and the goal view says so,
		// since no default task runs for it either.
		if member := issues[key]; imported && snapshot.Plan == nil {
			member.Plan, member.Tasks, member.NoPlanSelected = nil, nil, true
			issues[key] = member
			continue
		}
		// Dispatch selects a plan whose task state it does not give: a plan in the earlier step-based
		// form, or a plan none of whose tasks has a state yet. An issue never imported keeps the plan
		// and tasks the daemon recorded itself. An imported issue has no other copy of its tasks than
		// the stale one the import read, so the goal view refuses and names what Dispatch left out.
		plan := snapshot.NativePlan()
		if plan == nil || len(plan.Tasks) != 0 && !slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.State != ""
		}) {
			switch {
			case !imported:
				continue
			case plan == nil:
				return fmt.Errorf("Dispatch selected a step-based plan for %s, an issue imported into Dispatch's task workflow", key)
			default:
				return fmt.Errorf("Dispatch omitted %d selected goal tasks for %s, an issue imported into Dispatch's task workflow", len(plan.Tasks), key)
			}
		}
		snapshots = append(snapshots, snapshot)
		keys = append(keys, key)
	}
	if len(snapshots) == 0 {
		return nil
	}
	workers, err := store.ReadOnly(ctx, s.stateTransactions, "read current goal task claims", func(ctx context.Context, tx pgx.Tx) (map[goalTaskLaunch]goalTaskWorker, error) {
		return readGoalTaskWorkers(ctx, tx, keys)
	})
	if err != nil {
		return err
	}
	for _, snapshot := range snapshots {
		member := issues[snapshot.Issue]
		if err := applyNativeGoalPlan(&member, snapshot, workers); err != nil {
			return err
		}
		issues[snapshot.Issue] = member
	}
	return nil
}

func readGoalTaskWorkers(ctx context.Context, tx pgx.Tx, issues []string) (map[goalTaskLaunch]goalTaskWorker, error) {
	rows, err := tx.Query(ctx, `
		select l.issue, l.task_key, l.attempt::text, l.team_run::text, l.session, l.launch, c.token, c.state
		from task_agent_launches l
		join task_issue_custody team on team.team_run = l.team_run
		join claims c on c.token = l.claim_token and c.issue = team.issue
		where l.issue = any($1::text[]) and l.ended_at is null and l.execution_ended_at is null
		  and l.process_generation > 0 and c.generation = l.process_generation
		  and c.session = l.session and l.session <> '' and not c.over
		  and c.locator is not distinct from l.process_locator
		  and c.process_ended_generation is distinct from c.generation`, issues)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	workers := make(map[goalTaskLaunch]goalTaskWorker)
	for rows.Next() {
		var launch goalTaskLaunch
		var worker goalTaskWorker
		if err := rows.Scan(&launch.issue, &launch.task, &launch.attempt, &launch.team, &launch.session, &launch.number,
			&worker.token, &worker.state); err != nil {
			return nil, err
		}
		workers[launch] = worker
	}
	return workers, rows.Err()
}

func applyNativeGoalPlan(issue *Issue, snapshot dispatch.WorkflowSnapshot, workers map[goalTaskLaunch]goalTaskWorker) error {
	plan := snapshot.NativePlan()
	view := &PlanView{Source: plan.Source}
	if plan.ArtifactID != nil && plan.Version != nil {
		view.Document, view.Version = *plan.ArtifactID, *plan.Version
	} else if plan.Source != "default" || plan.ArtifactID != nil || plan.Version != nil {
		return fmt.Errorf("Dispatch did not identify the selected document version for %s", snapshot.Issue)
	}
	issue.Plan, issue.Tasks = view, nil
	selected := make(map[string]dispatch.WorkflowTask, len(plan.Tasks))
	for _, task := range plan.Tasks {
		selected[task.ID] = task
	}
	attempts := make(map[string]*dispatch.WorkflowAttempt, len(snapshot.Attempts))
	for i := range snapshot.Attempts {
		attempt := &snapshot.Attempts[i]
		attempts[attempt.ID] = attempt
	}
	for _, slot := range snapshot.Tasks {
		if slot.State == "" {
			continue
		}
		definition, found := selected[slot.ID]
		if !found {
			return fmt.Errorf("Dispatch returned an unexpected selected goal task %s/%s", snapshot.Issue, slot.ID)
		}
		delete(selected, slot.ID)
		needs := definition.Needs
		if needs == nil {
			needs = []string{}
		}
		task := TaskView{ID: slot.ID, State: slot.State, Role: slot.Role, Needs: needs, LastMovedAt: slot.LastMovedAt}
		if attempt := attempts[slot.Attempt]; slot.State == "running" && attempt != nil && attempt.Current &&
			attempt.TaskKey == slot.Key && attempt.TeamRun == slot.TeamRun && len(attempt.Launches) != 0 {
			launch := attempt.Launches[len(attempt.Launches)-1]
			if !launch.Retired && launch.EndedAt == nil && launch.ScopeEndedAt == nil && launch.Session != "" {
				key := goalTaskLaunch{snapshot.Issue, slot.Key, attempt.ID, slot.TeamRun, launch.Session, launch.Number}
				if worker, found := workers[key]; found {
					task.Claim, task.WorkerState, task.WorkerInTurn = worker.token, string(ClaimWordOf(worker.state)), new(InTurn(worker.state))
				}
			}
		}
		issue.Tasks = append(issue.Tasks, task)
	}
	if len(selected) != 0 {
		return fmt.Errorf("Dispatch omitted %d selected goal tasks for %s", len(selected), snapshot.Issue)
	}
	return nil
}

const observedView = "observed"
const goalView = "goal"

func stateViewOf(r *http.Request) (observed bool, others []string) {
	views, asked := r.URL.Query()["view"]
	if !asked {
		return false, nil
	}
	if len(views) == 1 && views[0] == observedView {
		return true, nil
	}
	return false, views
}

const otherViewWarnEvery = time.Minute

type otherViewWarnings struct {
	mu      sync.Mutex
	last    time.Time
	skipped int
}

func (o *otherViewWarnings) admit(now time.Time) (skipped int, logged bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.last.IsZero() && now.Sub(o.last) < otherViewWarnEvery {
		o.skipped++
		return 0, false
	}
	skipped, o.skipped, o.last = o.skipped, 0, now
	return skipped, true
}

func statementBound(bound time.Duration) int64 {
	milliseconds := bound.Milliseconds()
	if milliseconds == 0 && bound != 0 {
		return 1
	}
	return milliseconds
}

package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// goalTasksFailure is why the goal view cannot take the plans and tasks of its issues from Dispatch.
// logCause is the whole cause, which the daemon logs; it can hold bytes of Dispatch's answer, such
// as a gateway's plain-text error page. clientReason is what the goal state's refusal tells its
// caller. The daemon writes it itself and puts no bytes of Dispatch's answer in it. It names the
// issue where the read of one issue failed. Where one read covers every issue, it says what failed
// and names none.
type goalTasksFailure struct {
	clientReason string
	logCause     error
}

func goalTasksRefused(format string, args ...any) *goalTasksFailure {
	reason := fmt.Sprintf(format, args...)
	return &goalTasksFailure{clientReason: reason, logCause: errors.New(reason)}
}

type goalTaskLaunch struct {
	issue, task, attempt, team, session string
	number                              uint64
}

type goalTaskWorker struct {
	token claim.Token
	state supervise.ClaimState
}

// goalPlanReads bounds how many members of a goal's tree the goal view reads from Dispatch at once.
const goalPlanReads = 8

// readNativeGoalPlans takes the plan and tasks of each issue from Dispatch (dispatch.ReadGoalPlan).
// It starts the reads in key order, up to goalPlanReads at once, so a tree of many members answers
// within the goal view's client limit where one read after another would not. The refusal names the
// first member in key order that cannot be read. Once a member cannot be read, the reads of the
// members after it are cancelled and no later read starts, and the view answers once the reads
// before it end, as one of them may be the first: a Dispatch that does not answer costs the view one
// read's time, not one for each member.
func (s *server) readNativeGoalPlans(ctx context.Context, r *http.Request, issues map[string]Issue) *goalTasksFailure {
	client, _ := s.dispatch.(dispatch.WorkflowSnapshotReader)
	members := slices.Sorted(maps.Keys(issues))
	reads := make([]dispatch.GoalPlan, len(members))
	readCtxs := make([]context.Context, len(members))
	cancels := make([]context.CancelFunc, len(members))
	for i := range members {
		readCtxs[i], cancels[i] = context.WithCancel(ctx)
	}
	defer func() {
		for _, cancel := range cancels {
			cancel()
		}
	}()
	var mu sync.Mutex
	unread := len(members) // the first member in key order that cannot be read, len(members) while none
	var wg sync.WaitGroup
	limit := make(chan struct{}, goalPlanReads)
	for i, key := range members {
		limit <- struct{}{}
		mu.Lock()
		after := i > unread
		mu.Unlock()
		if after {
			<-limit
			break
		}
		imported := issues[key].taskWorkflowImported
		wg.Go(func() {
			defer func() { <-limit }()
			read := dispatch.ReadGoalPlan(readCtxs[i], client, key, s.dispatchProject, imported)
			reads[i] = read
			if read.Source != dispatch.GoalPlanUnread {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if i < unread {
				unread = i
				for _, cancel := range cancels[i+1:] {
					cancel()
				}
			}
		})
	}
	wg.Wait()
	snapshots := make([]dispatch.WorkflowSnapshot, 0, len(issues))
	keys := make([]string, 0, len(issues))
	withWaits := s.readsNativeTaskWaits(r)
	// The reads are taken in key order, so where several members cannot be read the refusal names
	// the same one on every read. Every member before the first that cannot be read was read to the
	// end, and no member after it is reached.
	for i, key := range members {
		member := issues[key]
		read := reads[i]
		if withWaits && read.Snapshot.Issue != "" {
			if err := s.addNativeTaskWaits(ctx, &member, read.Snapshot); err != nil {
				s.logRequestFailure(r, err, "api: read goal task waits failed")
				member.TaskWaitsUnavailable = true
			}
			issues[key] = member
		}
		switch read.Source {
		case dispatch.GoalPlanUnread:
			return &goalTasksFailure{clientReason: read.Reason, logCause: read.Cause}
		case dispatch.GoalPlanNone:
			member.Plan, member.Tasks, member.NoPlanSelected = nil, nil, true
			issues[key] = member
		case dispatch.GoalPlanSelected:
			snapshots = append(snapshots, read.Snapshot)
			keys = append(keys, key)
		}
	}
	if len(snapshots) == 0 {
		return nil
	}
	workers, err := store.ReadOnly(ctx, s.stateTransactions, "read current goal task claims", func(ctx context.Context, tx pgx.Tx) (map[goalTaskLaunch]goalTaskWorker, error) {
		return readGoalTaskWorkers(ctx, tx, keys)
	})
	if err != nil {
		return &goalTasksFailure{clientReason: "the daemon could not read the claims of the goal tasks' workers from its database", logCause: err}
	}
	for _, snapshot := range snapshots {
		member := issues[snapshot.Issue]
		if failure := applyNativeGoalPlan(&member, snapshot, workers); failure != nil {
			return failure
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

func applyNativeGoalPlan(issue *Issue, snapshot dispatch.WorkflowSnapshot, workers map[goalTaskLaunch]goalTaskWorker) *goalTasksFailure {
	plan := snapshot.NativePlan()
	view := &PlanView{Source: plan.Source}
	if plan.ArtifactID != nil && plan.Version != nil {
		view.Document, view.Version = *plan.ArtifactID, *plan.Version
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
			return &goalTasksFailure{
				clientReason: fmt.Sprintf("Dispatch returned the state of a task that is not in the selected plan of %s", snapshot.Issue),
				logCause:     fmt.Errorf("Dispatch returned an unexpected selected goal task %s/%s", snapshot.Issue, slot.ID),
			}
		}
		delete(selected, slot.ID)
		needs := definition.Needs
		if needs == nil {
			needs = []string{}
		}
		task := TaskView{ID: slot.ID, State: slot.State, Role: slot.Role, Needs: needs, LastMovedAt: slot.LastMovedAt}
		if worker, found := runningTaskWorker(snapshot.Issue, slot, attempts, workers); found {
			task.Claim, task.WorkerState, task.WorkerInTurn = worker.token, string(ClaimWordOf(worker.state)), new(InTurn(worker.state))
		}
		issue.Tasks = append(issue.Tasks, task)
	}
	if len(selected) != 0 {
		return goalTasksRefused("Dispatch omitted %d selected goal tasks for %s", len(selected), snapshot.Issue)
	}
	return nil
}

// runningTaskWorker finds the worker of slot, a task of issue: for a running slot, the claim of the
// last launch of the slot's current attempt, where that launch is live and has a session.
func runningTaskWorker(issue string, slot dispatch.WorkflowTaskSlot, attempts map[string]*dispatch.WorkflowAttempt,
	workers map[goalTaskLaunch]goalTaskWorker) (goalTaskWorker, bool) {
	attempt := attempts[slot.Attempt]
	if slot.State != "running" || attempt == nil || !attempt.Current ||
		attempt.TaskKey != slot.Key || attempt.TeamRun != slot.TeamRun || len(attempt.Launches) == 0 {
		return goalTaskWorker{}, false
	}
	launch := attempt.Launches[len(attempt.Launches)-1]
	if launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil || launch.Session == "" {
		return goalTaskWorker{}, false
	}
	worker, found := workers[goalTaskLaunch{issue, slot.Key, attempt.ID, slot.TeamRun, launch.Session, launch.Number}]
	return worker, found
}

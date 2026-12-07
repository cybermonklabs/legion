package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// workerToken is the claim that works role's step of issue, read in a standalone read-only
// transaction. On a plan of several tasks, task selects the request's planTask; without one,
// exactly one running step of role selects its task. Several matches are refused with the task
// names (tasksOfRole), and an explicit task must belong to the plan and have a step of role
// (planTaskOfRole). A running step reads its own worker (record.StepWorkerOfRunning). Otherwise
// the task's role row and place select the worker through record.RoleRowAt and StepWorkerAt,
// including a plan of one task. A run with no plan rows, or no selected task, reads the role's
// current worker (record.WorkerClaim). A sibling task's row never selects a planned step's worker.
// The operator's spawn and the controller's agent door use this lookup and recheck it before
// acting (worksStep). Missing record dependencies and read errors return no token.
func (s *server) workerToken(ctx context.Context, issue string, role claim.Role, task string) (claim.Token, error) {
	if s.pool == nil || s.records == nil {
		return "", errors.New("record dependencies are unavailable")
	}
	return store.ReadOnly(ctx, s.pool, "read the claim that works the "+string(role)+"'s step of "+issue,
		func(ctx context.Context, tx pgx.Tx) (claim.Token, error) {
			recorded, err := s.records.Issue(ctx, tx, issue)
			if err != nil {
				return "", err
			}
			var stored *record.StoredPlan
			if recorded != nil {
				stored, err = s.records.Plan(ctx, tx, issue, recorded.Generation)
				if err != nil {
					return "", err
				}
			}
			byTask := record.ClaimsByTask(stored)
			if byTask {
				if task == "" {
					matches := 0
					for _, step := range recorded.Running {
						if step.Role == role {
							task = step.Task
							matches++
						}
					}
					if matches > 1 {
						tasks := make([]string, 0, matches)
						for _, step := range recorded.Running {
							if step.Role == role {
								tasks = append(tasks, step.Task)
							}
						}
						return "", &tasksOfRole{issue: issue, role: role, tasks: tasks}
					}
				} else if err := planTaskOfRole(issue, role, task, stored, recorded.Running); err != nil {
					return "", err
				}
			} else if stored != nil && len(stored.Tasks) == 1 {
				task = stored.Tasks[0].Task
			}
			rows, err := s.records.Phases(ctx, tx, issue)
			if err != nil {
				return "", err
			}
			if stored != nil && task != "" {
				for _, step := range recorded.Running {
					if step.Task == task && step.Role == role {
						return record.StepWorkerOfRunning(s.project, issue, step, rows)
					}
				}
				if planned, ok := stored.TaskOf(task); ok {
					merging, merges := stored.MergingTask()
					steps := stored.Steps[task]
					row, at, found := record.RoleRowAt(rows, role, task, planned.Place, steps, merges && task == merging, record.StandsAt(*recorded))
					return record.StepWorkerAt(s.project, issue, role, row, found, at, steps, byTask, planned.PartOf)
				}
			}
			return record.WorkerClaim(s.project, issue, role, rows)
		})
}

// tasksOfRole is workerToken's refusal of a request that names no plan task while two or more
// running steps of issue's plan of several tasks are role's: each is another task's agent, and the
// request reaches one of them only by naming its task (planTask) or its claim.
type tasksOfRole struct {
	issue string
	role  claim.Role
	tasks []string
}

func (e *tasksOfRole) Error() string {
	return fmt.Sprintf("the %s works a step of each of tasks %s of %s, each its own agent's: name the task with planTask, or the agent's claim",
		e.role, strings.Join(e.tasks, ", "), e.issue)
}

// planTaskOfRole is nil where task, the plan task a request names for role's step of issue, is a
// task of stored, the plan of several tasks of issue's run, that has a step of role: the plan names
// one for it, or the issue runs one of role's on it now (running), as the merge and the retro of a
// task run a role no plan step of the task names. Otherwise it is the planTaskNotOfRole refusal.
func planTaskOfRole(issue string, role claim.Role, task string, stored *record.StoredPlan, running []record.RunningStep) error {
	if _, ok := stored.TaskOf(task); !ok {
		planned := make([]string, 0, len(stored.Tasks))
		for _, of := range stored.Tasks {
			planned = append(planned, of.Task)
		}
		return &planTaskNotOfRole{issue: issue, role: role, task: task, tasks: planned}
	}
	var having []string
	for _, of := range stored.Tasks {
		if slices.ContainsFunc(stored.Steps[of.Task], func(step record.PlanStep) bool { return claim.Role(step.Role) == role }) ||
			slices.ContainsFunc(running, func(step record.RunningStep) bool { return step.Task == of.Task && step.Role == role }) {
			having = append(having, of.Task)
		}
	}
	if slices.Contains(having, task) {
		return nil
	}
	return &planTaskNotOfRole{issue: issue, role: role, task: task, inPlan: true, tasks: having}
}

// planTaskNotOfRole is workerToken's refusal of a request that names a plan task of issue's plan of
// several tasks that does not stand for role's step: the plan holds no such task (inPlan false, and
// tasks are the plan's), or the task has no step of role (tasks are those that have one, none for a
// role no task's step names). The request reaches no agent: the role's phases row would name
// whichever task's agent completed last.
type planTaskNotOfRole struct {
	issue  string
	role   claim.Role
	task   string
	inPlan bool
	tasks  []string
}

func (e *planTaskNotOfRole) Error() string {
	switch {
	case !e.inPlan:
		return fmt.Sprintf("planTask %s is no task of the plan of %s, whose tasks are %s: name one of them with planTask",
			e.task, e.issue, strings.Join(e.tasks, ", "))
	case len(e.tasks) == 0:
		return fmt.Sprintf("planTask %s of %s has no step of the %s, and no task of its plan has one: send no planTask",
			e.task, e.issue, e.role)
	}
	return fmt.Sprintf("planTask %s of %s has no step of the %s; the tasks with one are %s: name one of them with planTask",
		e.task, e.issue, e.role, strings.Join(e.tasks, ", "))
}

// worksStep is the standing of a request on token, the claim the route read as the worker on
// role's step of task of issue (workerToken): it holds while the record names that claim there
// still, read again where the request's act on the claim is decided (supervise.Standing).
func (s *server) worksStep(issue string, role claim.Role, task string, token claim.Token) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		now, err := s.workerToken(ctx, issue, role, task)
		return now == token, err
	}
}

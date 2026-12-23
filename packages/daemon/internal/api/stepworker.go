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

func (s *server) workerToken(ctx context.Context, issue string, role claim.Role, task string) (claim.Token, error) {
	if s.pool == nil || s.records == nil {
		return "", errors.New("record dependencies are unavailable")
	}
	return store.ReadOnly(ctx, s.pool, "read the claim that works the "+string(role)+"'s step of "+issue,
		func(ctx context.Context, tx pgx.Tx) (claim.Token, error) {
			if task == "" {
				runs, err := s.records.OpenRuns(ctx, tx, []string{issue})
				if err != nil {
					return "", err
				}
				var selected record.Run
				found := false
				var matches []string
				for _, run := range runs {
					if run.Role != role {
						continue
					}
					if !found {
						selected, found = run, true
					} else {
						if len(matches) == 0 {
							matches = append(matches, selected.Ref.Task().String())
						}
						matches = append(matches, run.Ref.Task().String())
					}
				}
				if len(matches) > 0 {
					return "", &tasksOfRole{issue: issue, role: role, tasks: matches}
				}
				return record.RunWorker(s.project, issue, role, selected, found)
			}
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
			var running []record.RunningStep
			if recorded != nil {
				running = recorded.Running
			}
			if err := planTaskOfRole(issue, role, task, stored, running); err != nil {
				return "", err
			}
			planned, _ := stored.TaskOf(task)
			if planned.ID == (record.TaskID{}) {
				return "", fmt.Errorf("read the worker of task %s of %s: its stored identity is missing", task, issue)
			}
			steps := stored.Steps[task]
			merging, merges := stored.MergingTask()
			merges = merges && task == merging
			at, _ := record.StandingOfTask(*recorded, planned, record.Line(steps, merges))
			place, placed := record.RunPlaceAt(role, task, planned.Place, steps, merges, at)
			if !placed {
				run, ran, err := s.records.LastRunOfRole(ctx, tx, issue, recorded.Generation, task, role)
				if err != nil {
					return "", err
				}
				return record.RunWorker(s.project, issue, role, run, ran)
			}
			run, ran, err := s.records.LatestRun(ctx, tx, issue, place)
			if err != nil {
				return "", err
			}
			if !ran || run.Role != role {
				run = record.Run{}
			}
			if place.Kind == record.PlaceRetro && record.OwnersRetro(steps) {
				if token, ours := run.ClaimOf(s.project); ours && run.Ref.Generation() == recorded.Generation {
					return token, nil
				}
				return record.OwnerClaim(*recorded)
			}
			return record.EntryWorker(s.project, issue, recorded.Generation, role, run, func() (record.PlanStep, bool) {
				return record.StepOfPlace(steps, place.TaskPlace())
			})
		})
}

type tasksOfRole struct {
	issue string
	role  claim.Role
	tasks []string
}

func (e *tasksOfRole) Error() string {
	return fmt.Sprintf("the %s works a step of each of tasks %s of %s, each its own agent's: name the task with planTask, or the agent's claim",
		e.role, strings.Join(e.tasks, ", "), e.issue)
}

func planTaskOfRole(issue string, role claim.Role, task string, stored *record.StoredPlan, running []record.RunningStep) error {
	if stored == nil {
		return &planTaskNotOfRole{issue: issue, role: role, task: task}
	}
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

type planTaskNotOfRole struct {
	issue  string
	role   claim.Role
	task   string
	inPlan bool
	tasks  []string
}

func (e *planTaskNotOfRole) Error() string {
	switch {
	case !e.inPlan && len(e.tasks) == 0:
		return fmt.Sprintf("planTask %s names no task of %s, which has no registered plan: send no planTask",
			e.task, e.issue)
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

func (s *server) worksStep(issue string, role claim.Role, task string, token claim.Token) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		now, err := s.workerToken(ctx, issue, role, task)
		return now == token, err
	}
}

// claimStepStanding looks for the named worker, not a unique run of the role.
func (s *server) claimStepStanding(issue string, role claim.Role, token claim.Token) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		if s.pool == nil || s.records == nil {
			return false, errors.New("record dependencies are unavailable")
		}
		return store.ReadOnly(ctx, s.pool, "read the step of claim "+string(token),
			func(ctx context.Context, tx pgx.Tx) (bool, error) {
				runs, err := s.records.OpenRuns(ctx, tx, []string{issue})
				if err != nil {
					return false, err
				}
				return record.ClaimWorksStep(runs, issue, s.project, role, token), nil
			})
	}
}

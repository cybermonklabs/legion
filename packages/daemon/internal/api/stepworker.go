package api

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// workerToken is the claim of the agent that works role's step of issue now, read in a standalone
// read-only transaction, as a completion reads its position (handoffPosition). On an issue whose
// plan holds several tasks (record.ClaimsByTask) it is the agent the plan names for role's step of
// task (record.PlanAgentClaim), task being the plan task the request names (planTask), else the
// task of the one running step of role; a request that names none while two or more running steps
// of the issue are role's cannot say which agent it means, and is refused (tasksOfRole), naming
// those tasks. Elsewhere, and where the plan names no agent for the step, it is the claim the role's
// phases row names while that row runs a step of the plan, and the role's own token otherwise
// (record.ReadWorkerClaim, the read the outbox makes for the claim a row acts on, its workerToken).
// The operator's spawn and the controller's agent door name a claim by its issue and role, and so
// reach the claim that works that role's step rather than a claim of the role's name that runs
// none. A daemon built with no record cannot say which claim that is, so it refuses, as every route
// that reads the record does. On any error the token is "".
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
			if recorded != nil {
				stored, err := s.records.Plan(ctx, tx, issue, recorded.Generation)
				if err != nil {
					return "", err
				}
				if record.ClaimsByTask(stored) {
					if task == "" {
						var tasks []string
						for _, step := range recorded.Running {
							if step.Role == role {
								tasks = append(tasks, step.Task)
							}
						}
						if len(tasks) > 1 {
							return "", &tasksOfRole{issue: issue, role: role, tasks: tasks}
						}
						if len(tasks) == 1 {
							task = tasks[0]
						}
					}
					if token, ok, err := record.PlanAgentClaim(s.project, issue, stored, task, role); err != nil || ok {
						return token, err
					}
				}
			}
			return record.ReadWorkerClaim(ctx, s.records, tx, s.project, issue, role)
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

// worksStep is the standing of a request on token, the claim the route read as the worker on
// role's step of task of issue (workerToken): it holds while the record names that claim there
// still, read again where the request's act on the claim is decided (supervise.Standing).
func (s *server) worksStep(issue string, role claim.Role, task string, token claim.Token) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		now, err := s.workerToken(ctx, issue, role, task)
		return now == token, err
	}
}

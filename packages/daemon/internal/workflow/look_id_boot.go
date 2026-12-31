package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (e *Engine) RepairOpenChecks(ctx context.Context, tx pgx.Tx) (looks, generations int, err error) {
	open, err := e.store.OpenProductionChecks(ctx, tx)
	if err != nil {
		return 0, 0, err
	}
	now := e.now()
	for _, check := range open {
		if check.Project != e.cfg.Project {
			continue
		}
		issue, err := e.store.Issue(ctx, tx, check.Issue)
		if err != nil {
			return 0, 0, err
		}
		if issue == nil {
			e.logOnCommit(ctx, "workflow: the boot left an open production check whose issue is not recorded", "issue", check.Issue,
				"mergeCommit", check.MergeSHA, "look", check.Looks)
			continue
		}
		generation := false
		if check.OpenedGeneration == 0 {
			if opened := bootGeneration(*issue, check); opened != 0 {
				check.OpenedGeneration, generation = opened, true
				generations++
				e.logOnCommit(ctx, "workflow: the boot gave an open production check the generation it opened at", "issue", issue.Key,
					"mergeCommit", check.MergeSHA, "openedGeneration", opened, "generation", issue.Generation, "runsAgain", record.RunsAgain(*issue))
			}
		}
		if !check.LookOpen && (check.Last || !now.Before(check.BoundAt)) &&
			issue.StoppedBy != "" && record.CheckerStartsIn(*issue) && check.CanRunIn(*issue) {
			if check.Last {
				err = e.startLook(ctx, tx, *issue, &check, check.LastWakeKind, check.LastWakeDetail, true)
			} else {
				err = e.startBoundLook(ctx, tx, *issue, &check)
			}
			if err != nil {
				return 0, 0, err
			}
			continue
		}
		reissue, why := false, ""
		switch {
		case !check.LookOpen || check.Looks <= 0:
		case check.CurrentLookID() == "":
			reissue, why = true, "the look has no look id of its own"
		case check.CanRunIn(*issue):
			if why, err = e.lookTaskRepairReason(ctx, tx, issue, &check); err != nil {
				return 0, 0, err
			}
			reissue = why != ""
		}
		if !reissue {
			if generation {
				if err := e.store.PutProductionCheck(ctx, tx, check); err != nil {
					return 0, 0, err
				}
			}
			continue
		}
		looks++
		start, unread, err := e.reissuedLookStart(ctx, tx, *issue, &check)
		if err != nil {
			return 0, 0, err
		}
		if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
			return 0, 0, err
		}
		e.logOnCommit(ctx, "workflow: the boot gave an open production check look an id of its own and a new task", "issue", issue.Key,
			"mergeCommit", check.MergeSHA, "look", check.Looks, "role", check.Role, "last", check.Last, "why", why, "unread", unread)
	}
	return looks, generations, nil
}

func (e *Engine) reissuedLookStart(ctx context.Context, tx pgx.Tx, issue record.Issue, check *record.ProductionCheck) (record.SuperviseRequest, string, error) {
	giveLookID(check)
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return record.SuperviseRequest{}, "", err
	}
	checks, unread, target, err := e.lookChecks(ctx, tx, issue, *check)
	if err != nil {
		return record.SuperviseRequest{}, "", err
	}
	start, err := e.lookStart(ctx, tx, issue, *check, checks, unread, target)
	start.LookReissue = true
	return start, unread, err
}

func (e *Engine) lookTaskRepairReason(ctx context.Context, tx pgx.Tx, issue *record.Issue, check *record.ProductionCheck) (string, error) {
	const staleTask = "no task with the current id can reach the role that reports the look"
	starts, err := e.store.QueuedLookStarts(ctx, tx, issue.Key, check.Role)
	if err != nil {
		return "", err
	}
	var why string
	for _, start := range starts {
		look := supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}
		if record.LookHolds(issue, check, start.Role, look, start.LookID) {
			return "", nil
		}
		if record.LookNeedsNewTask(issue, check, start.Role, look, start.LookID) {
			why = staleTask
		}
	}
	if !claim.IsRole(check.Role) || !claim.IsIssueKey(issue.Key) {
		return why, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
	if err != nil {
		return "", err
	}
	tokens := make([]claim.Token, len(claims))
	for i, c := range claims {
		tokens[i] = c.Token
	}
	held, err := e.store.RoleClaims(ctx, tx, tokens)
	if err != nil {
		return "", err
	}
	for _, c := range held {
		if task := c.Pending; task != nil {
			if record.LookHolds(issue, check, c.Role, task.CheckLook, task.LookID) {
				return "", nil
			}
			if record.LookNeedsNewTask(issue, check, c.Role, task.CheckLook, task.LookID) {
				why = staleTask
			}
		}
	}
	return why, nil
}

func bootGeneration(issue record.Issue, check record.ProductionCheck) uint64 {
	if check.Generation != 0 {
		return check.Generation
	}
	if record.RunsAgain(issue) && issue.Generation > 0 {
		return issue.Generation - 1
	}
	return issue.Generation
}

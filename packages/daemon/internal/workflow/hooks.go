package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) fireWorkBackHooks(ctx context.Context, tx pgx.Tx, s TaskScope, from, to phase.Phase, counts map[string]int, pr *record.PullRequest) error {
	pair := phase.Pair(from, to)
	for _, hook := range e.cfg.Hooks {
		if hook.On != HookEventWorkBack || hook.Every <= 0 || !hookSelects(hook, pair) {
			continue
		}
		count := hookCount(hook, counts)
		if count <= 0 || count%hook.Every != 0 {
			continue
		}
		if err := e.fireHook(ctx, tx, s, hook, from, to, count, counts, pr); err != nil {
			return err
		}
	}
	return nil
}

func hookSelects(hook Hook, pair string) bool {
	return len(hook.Moves) == 0 || slices.Contains(hook.Moves, pair)
}

func hookCount(hook Hook, counts map[string]int) int {
	if len(hook.Moves) == 0 {
		count := 0
		for _, pair := range counts {
			count += pair
		}
		return count
	}
	count, read := 0, make([]string, 0, len(hook.Moves))
	for _, pair := range hook.Moves {
		if slices.Contains(read, pair) {
			continue
		}
		read = append(read, pair)
		count += counts[pair]
	}
	return count
}

func (e *Engine) fireHook(ctx context.Context, tx pgx.Tx, s TaskScope, hook Hook, from, to phase.Phase, count int, counts map[string]int, pr *record.PullRequest) error {
	pull := ""
	if pr != nil {
		pull = fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
	}
	prompted := make([]string, 0, len(hook.Roles))
	var runs []record.Run
	runsRead := false
	for _, role := range hook.Roles {
		if slices.Contains(prompted, string(role)) {
			continue
		}
		if !taskWorks(s.walk, role) || plan.Overrides(string(role), s.walk.planRole(string(role)) != nil) {
			continue
		}
		prompted = append(prompted, string(role))
		if recordsSteps(s.issue) && !runsRead {
			var err error
			if runs, err = e.store.Runs(ctx, tx, []string{s.issue.Key}); err != nil {
				return err
			}
			runsRead = true
		}
		var worker claim.Token
		if recordsSteps(s.issue) {
			var run record.Run
			if place, placed := s.walk.runPlace(role); placed {
				run, _ = record.RunOfStep(runs, s.issue.Key, record.RunningStep{Task: place.Task, Place: place.TaskPlace()})
			}
			var err error
			worker, err = entryWorker(s, role, run)
			if err != nil {
				return err
			}
			project, err := claim.ProjectToken(s.issue.Project)
			if err != nil {
				return err
			}
			worker, err = record.SuperviseClaimNamed(project, s.issue.Key, role, worker)
			if err != nil {
				return err
			}
		}
		if err := e.enqueue(ctx, tx, s.issue.Key, record.HookPrompt{Hook: hook.Name, Role: role, Claim: worker, From: from, To: to,
			Count: count, Counts: counts, PullRequest: pull, Prompt: taskLabel(s.walk) + hook.Prompt}); err != nil {
			return err
		}
	}
	if len(prompted) == 0 {
		return nil
	}
	return e.enqueue(ctx, tx, s.issue.Key, record.MessagePost{Body: fmt.Sprintf(
		"Legion hook %s fired at %d moves back: %s to %s. Prompted: %s.",
		hook.Name, count, from, to, strings.Join(prompted, ", ")) + taskSentence(s.walk)})
}

func taskWorks(w Walk, role claim.Role) bool {
	if slices.ContainsFunc(w.Steps, func(step record.PlanStep) bool { return record.PlaceRole(record.PlaceStep, step) == role }) {
		return true
	}
	return w.Merges && (role == record.PlaceRole(record.PlaceRetro, record.PlanStep{}) || role == record.PlaceRole(record.PlaceMerge, record.PlanStep{}))
}

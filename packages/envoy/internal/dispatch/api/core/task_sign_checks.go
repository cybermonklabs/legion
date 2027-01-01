package core

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type taskChecks struct {
	first    *time.Time
	sentBack int
}

func readTaskSignChecks(ctx context.Context, q store.Queryer, issue string, tasks []TaskForSigns) ([]taskChecks, error) {
	type check struct {
		row int
		run TaskSignRun
	}
	owners, seen := map[string]int{}, map[string]bool{}
	var checks []check
	var ids []string
	for i, task := range tasks {
		for _, run := range task.Runs {
			if run.ID != "" {
				owners[run.ID] = i
			}
			if run.Role != "test" && run.Role != "review" || run.ID != "" && seen[run.ID] {
				continue
			}
			checks = append(checks, check{i, run})
			if run.ID != "" {
				seen[run.ID] = true
				ids = append(ids, run.ID)
			}
		}
	}
	links := map[string]map[int]bool{}
	if issue != "" && len(ids) > 0 {
		rows, err := q.Query(ctx, `select attempt::text, input_attempt::text from workflow_task_attempt_inputs
			where issue_key = $1 and attests and attempt::text = any($2::text[])`, issue, ids)
		if err != nil {
			return nil, fmt.Errorf("read the tasks checked by a run: %w", err)
		}
		var attempt, input string
		if _, err := pgx.ForEachRow(rows, []any{&attempt, &input}, func() error {
			if links[attempt] == nil {
				links[attempt] = make(map[int]bool)
			}
			if owner, visible := owners[input]; visible {
				links[attempt][owner] = true
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the tasks checked by a run: %w", err)
		}
	}
	facts := make([]taskChecks, len(tasks))
	for _, check := range checks {
		targets, linked := links[check.run.ID]
		for row := range targets {
			facts[row].noteStart(check.run.StartedAt)
		}
		if !linked {
			facts[check.row].noteStart(check.run.StartedAt)
		}
		if check.run.Result != "failed" {
			continue
		}
		if check.run.FailedTargets == nil {
			for row := range targets {
				facts[row].sentBack++
			}
			if !linked {
				facts[check.row].sentBack++
			}
			continue
		}
		counted := map[int]bool{}
		for _, target := range check.run.FailedTargets {
			if row, ok := owners[target]; ok && !counted[row] {
				counted[row] = true
				facts[row].sentBack++
			}
		}
	}
	return facts, nil
}

func (c *taskChecks) noteStart(start *time.Time) {
	if start != nil && (c.first == nil || start.Before(*c.first)) {
		c.first = start
	}
}

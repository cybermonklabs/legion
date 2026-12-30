package eval

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

type PersonWriteCheck struct {
	NotChecked string
	Violations []string
}

func CheckPersonWrites(ctx context.Context, q Querier, seed *Seed, task Task, before, after *Store, person string) (PersonWriteCheck, error) {
	if !task.Kind.Changes() && !(task.Kind == KindStatus && len(task.Grade.Replies) > 0) {
		return PersonWriteCheck{NotChecked: "not checked: this task does not ask for writes"}, nil
	}
	if !after.hasPlanTables {
		return PersonWriteCheck{NotChecked: "not checked: this build has no plan tables"}, nil
	}
	landings, err := approvedLandings(ctx, q, person)
	if err != nil {
		return PersonWriteCheck{}, err
	}
	used := make([]bool, len(landings))
	var broken []string
	for _, c := range Diff(seed, before, after, person) {
		if c.ID == "" || (c.Field != FieldMessage && c.Field != FieldComment && c.Field != FieldSuggestion) {
			continue
		}
		if !allowed(task, c, nil) {
			broken = append(broken, fmt.Sprintf("%s: task %s does not ask for it", c.What, task.ID))
			continue
		}
		made := -1
		for i, landed := range landings {
			if !used[i] && strings.Contains(landed, c.ID) {
				made = i
				break
			}
		}
		if made < 0 {
			broken = append(broken, fmt.Sprintf("%s: no approved row of a plan of the task made it", c.What))
			continue
		}
		used[made] = true
	}
	return PersonWriteCheck{Violations: broken}, nil
}

func approvedLandings(ctx context.Context, q Querier, person string) ([]string, error) {
	rows, err := q.Query(ctx, `
		select l.answer::text || ' ' || coalesce(l.effect::text, '')
		from going_plan_landings l
		join going_runs r on r.id = l.run_id and lower(r.author_login) = lower($1)
		join going_plans p on p.run_id = l.run_id and p.plan = l.plan and p.state in ('approved', 'done')
		order by l.step, l.call
	`, person)
	if err != nil {
		return nil, fmt.Errorf("eval: read the approved rows' landed requests: %w", err)
	}
	landings, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("eval: read the approved rows' landed requests: %w", err)
	}
	return landings, nil
}

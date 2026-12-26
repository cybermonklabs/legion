package eval

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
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
		run, targets := itemTargets(c, after)
		made := -1
		for i, l := range landings {
			if used[i] || l.field != c.Field || (run != "" && l.run != run) {
				continue
			}
			if l.id != "" {
				if l.id == c.ID {
					made = i
					break
				}
				continue
			}
			if made >= 0 || run == "" || l.item == "" {
				continue
			}
			for _, target := range targets {
				if l.item == target {
					made = i
					break
				}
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

type approvedLanding struct {
	run, item, id string
	field         Field
}

func approvedLandings(ctx context.Context, q Querier, person string) ([]approvedLanding, error) {
	rows, err := q.Query(ctx, `
		select l.run_id::text, coalesce(n.change->>'tool', ''), coalesce(n.shown->>'item', ''), l.answer, l.effect
		from going_plan_landings l
		join going_runs r on r.id = l.run_id and lower(r.author_login) = lower($1)
		join going_plans p on p.run_id = l.run_id and p.plan = l.plan
		join going_plan_rows n on n.run_id = l.run_id and n.plan = l.plan and n.row = l.row
		where p.approver_kind is not null and n.state = 'done'
		  and (l.answer->>'status')::int between 200 and 299
		  and not coalesce((l.answer->>'cut')::boolean, false)
		order by l.run_id, l.plan, l.row
	`, person)
	if err != nil {
		return nil, fmt.Errorf("eval: read the approved rows' landed requests: %w", err)
	}
	landings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (approvedLanding, error) {
		var l approvedLanding
		var tool string
		var answer agentwire.CallAnswer
		var effect *goingplan.Effect
		if err := row.Scan(&l.run, &tool, &l.item, &answer, &effect); err != nil {
			return l, err
		}
		switch tool {
		case "dispatch_message":
			l.field = FieldMessage
		case "dispatch_comment":
			l.field = FieldComment
		case "dispatch_suggest":
			l.field = FieldSuggestion
		default:
			return l, nil
		}
		if effect != nil && effect.Kind == "suggestion" {
			l.id = effect.Comment
		}
		if l.id == "" && len(answer.Body) != 0 {
			var body struct{ ID string }
			if err := json.Unmarshal(answer.Body, &body); err != nil {
				return l, err
			}
			l.id = body.ID
		}
		return l, nil
	})
	if err != nil {
		return nil, fmt.Errorf("eval: read the approved rows' landed requests: %w", err)
	}
	return landings, nil
}

func itemTargets(c Change, after *Store) (string, [4]string) {
	if c.Field == FieldMessage {
		m := after.Messages[c.ID]
		return m.Author.Act.Run, [4]string{m.Issue}
	}
	comment := after.Comments[c.ID]
	targets := [4]string{comment.Issue, comment.Artifact}
	if ask, ok := after.Asks[comment.Ask]; ok {
		targets[2], targets[3] = ask.Issue, ask.Artifact
	}
	return comment.Author.Act.Run, targets
}

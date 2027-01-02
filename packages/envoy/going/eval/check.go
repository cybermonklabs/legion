package eval

import (
	"context"
	"fmt"
	"slices"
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
		run, routes := itemRoutes(c, after)
		made := -1
		for i, l := range landings {
			if !used[i] && strings.Contains(l.answer, c.ID) {
				made = i
				break
			}
		}
		for i, l := range landings {
			if made >= 0 || run == "" {
				break
			}
			if !used[i] && l.run == run && l.method == "POST" && routes(l.path) {
				made = i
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
	run, method, path, answer string
}

func approvedLandings(ctx context.Context, q Querier, person string) ([]approvedLanding, error) {
	rows, err := q.Query(ctx, `
		select l.run_id::text, l.method, l.path, coalesce(l.answer::text, '')
		from going_landings l
		join going_runs r on r.id = l.run_id and lower(r.author_login) = lower($1)
		join going_plan_rows p on p.run_id = l.run_id
		  and (p.result->>'step')::int = l.step and (p.result->>'call')::int = l.call
		where l.phase = 'do' and p.approval is not null
		order by l.landed_at, l.step, l.call, l.request
	`, person)
	if err != nil {
		return nil, fmt.Errorf("eval: read the approved rows' landed requests: %w", err)
	}
	landings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (approvedLanding, error) {
		var l approvedLanding
		err := row.Scan(&l.run, &l.method, &l.path, &l.answer)
		return l, err
	})
	if err != nil {
		return nil, fmt.Errorf("eval: read the approved rows' landed requests: %w", err)
	}
	return landings, nil
}

func itemRoutes(c Change, after *Store) (string, func(path string) bool) {
	var run string
	var owners []string
	routes := []string{"/comments"}
	if c.Field == FieldMessage {
		m := after.Messages[c.ID]
		run = m.Author.Act.Run
		routes = append(routes, "/messages")
		if m.Issue != "" {
			owners = append(owners, "/issues/"+m.Issue+"/")
		}
	} else {
		comment := after.Comments[c.ID]
		run = comment.Author.Act.Run
		if comment.Issue != "" {
			owners = append(owners, "/issues/"+comment.Issue+"/")
		}
		if comment.Artifact != "" {
			owners = append(owners, "/artifacts/"+comment.Artifact+"/")
		}
		if ask, ok := after.Asks[comment.Ask]; ok {
			if ask.Issue != "" {
				owners = append(owners, "/issues/"+ask.Issue+"/")
			}
			if ask.Artifact != "" {
				owners = append(owners, "/artifacts/"+ask.Artifact+"/")
			}
		}
	}
	return run, func(path string) bool {
		if !slices.ContainsFunc(routes, func(route string) bool { return strings.HasSuffix(path, route) }) {
			return false
		}
		for _, owner := range owners {
			if strings.Contains(path+"/", owner) {
				return true
			}
		}
		return false
	}
}

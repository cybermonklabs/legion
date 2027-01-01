package going

import (
	"context"
	"encoding/json"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const goingRowRefusedWords = "Dispatch refused this change."

func (b *PlanBackend) TellForAPI(ctx context.Context, plan *goingplan.Plan) error {
	landings, err := goingplan.Landings(ctx, b.Q, plan.Run)
	if err != nil {
		return err
	}
	var keys []string
	name := func(key string) {
		if text.IsIssueKey(key) {
			keys = append(keys, key)
		}
	}
	for _, row := range plan.Rows {
		name(row.Issue)
		for _, written := range []json.RawMessage{row.Arguments, row.Before, row.After} {
			var fields goingtools.Arguments
			if json.Unmarshal(written, &fields) != nil {
				continue
			}
			for _, field := range []string{"parent", "before", "after", "blocked_by"} {
				name(goingtools.ArgumentText(fields[field]))
				several, _ := goingtools.ArgumentList[json.RawMessage](fields[field])
				for _, one := range several {
					name(goingtools.ArgumentText(one))
				}
			}
		}
	}
	reasons := make(map[int]string)
	for _, landing := range landings {
		if landing.Plan != plan.Number {
			continue
		}
		if landing.Effect != nil {
			name(landing.Effect.Item)
			continue
		}
		var told struct{ Message string }
		if json.Unmarshal(landing.Answer.Body, &told) != nil || told.Message == "" {
			told.Message = goingRowRefusedWords
		}
		reasons[landing.Row] = told.Message
		for _, key := range core.IssueKeyInText.FindAllString(told.Message, -1) {
			name(key)
		}
	}
	plan.Titles, err = b.visibleTitles(ctx, keys)
	if err != nil {
		return err
	}
	for i := range plan.Rows {
		if reason, refused := reasons[plan.Rows[i].Number]; refused && plan.Rows[i].State != "done" {
			plan.Rows[i].Reason = reason
			for _, key := range core.IssueKeyInText.FindAllString(reason, -1) {
				if _, visible := plan.Titles[key]; !visible {
					plan.Rows[i].Reason = goingRowRefusedWords
				}
			}
		}
	}
	for _, landing := range landings {
		if landing.Plan != plan.Number || landing.Effect == nil || landing.Effect.Kind != "create" || landing.Row >= len(plan.Rows) {
			continue
		}
		if _, visible := plan.Titles[landing.Effect.Item]; visible {
			plan.Rows[landing.Row].Created = landing.Effect.Item
		}
	}
	return nil
}

func (b *PlanBackend) visibleTitles(ctx context.Context, keys []string) (map[string]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := b.Q.Query(ctx, `select i.key, i.title from issues i where i.key = any($1::text[]) and `+
		access.IssueProjectClause("i.key", "$2"), keys, b.visibility)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	titles := make(map[string]string, len(keys))
	for rows.Next() {
		var key, title string
		if err := rows.Scan(&key, &title); err != nil {
			return nil, err
		}
		titles[key] = title
	}
	return titles, rows.Err()
}

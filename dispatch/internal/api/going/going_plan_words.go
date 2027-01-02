package going

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
	"github.com/cybermonklabs/legion/dispatch/internal/goingplan"
	"github.com/cybermonklabs/legion/dispatch/internal/goingtools"
	"github.com/cybermonklabs/legion/dispatch/internal/text"
	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
)

const goingRowRefusedWords = "Dispatch refused this change."

func (b *PlanBackend) landedAnswer(answer agentwire.CallAnswer) agentwire.CallAnswer {
	var refused struct{ Code string }
	if b.viewer.Open || json.Unmarshal(answer.Body, &refused) != nil {
		return answer
	}
	for _, code := range core.PriorityRefusals {
		if refused.Code == code.Name() {
			answer.Body = apirefusal.AgentBody(code, goingRowRefusedWords)
		}
	}
	return answer
}

func (b *PlanBackend) landedReasons(landings []goingplan.Landing, plan int) map[int]string {
	reasons := make(map[int]string)
	for _, landing := range landings {
		if landing.Plan != plan || landing.Effect != nil {
			continue
		}
		var told struct{ Message string }
		if json.Unmarshal(b.landedAnswer(landing.Answer).Body, &told) != nil || told.Message == "" {
			told.Message = goingRowRefusedWords
		}
		reasons[landing.Row] = told.Message
	}
	return reasons
}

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
			for field, value := range fields {
				switch goingplan.IssueField(field) {
				case "parent", "before", "after", "blocked_by":
					name(goingtools.ArgumentText(value))
					several, _ := goingtools.ArgumentList[json.RawMessage](value)
					for _, one := range several {
						name(goingtools.ArgumentText(one))
					}
				}
			}
		}
	}
	for _, landing := range landings {
		if landing.Plan == plan.Number && landing.Effect != nil {
			name(landing.Effect.Item)
		}
	}
	reasons := b.landedReasons(landings, plan.Number)
	for _, reason := range reasons {
		for _, key := range core.IssueKeyInText.FindAllString(reason, -1) {
			name(key)
		}
	}
	plan.Titles, err = b.visibleTitles(ctx, keys)
	if err != nil {
		return err
	}
	for i := range plan.Rows {
		if reason, refused := reasons[plan.Rows[i].Number]; refused && plan.Rows[i].State != "done" {
			plan.Rows[i].Reason = toldReason(reason, plan.Titles)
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

// TellKeptForAPI takes out of a plan that a kept answer holds what TellForAPI leaves out of a fresh read for the
// backend's person now: the title of each issue that they no longer see, the words of a reason that names one, and, for a
// limited member, the words of each reason that the row's landing does not give them. It says whether it took anything out.
func (b *PlanBackend) TellKeptForAPI(ctx context.Context, plan *goingplan.Plan) (bool, error) {
	keys := slices.Collect(maps.Keys(plan.Titles))
	for _, row := range plan.Rows {
		keys = append(keys, core.IssueKeyInText.FindAllString(row.Reason, -1)...)
	}
	visible, err := b.visibleTitles(ctx, keys)
	if err != nil {
		return false, err
	}
	told, err := b.withholdUnlandedReasons(ctx, plan)
	if err != nil {
		return false, err
	}
	for key := range plan.Titles {
		if _, seen := visible[key]; !seen {
			delete(plan.Titles, key)
			told = true
		}
	}
	for i := range plan.Rows {
		if reason := toldReason(plan.Rows[i].Reason, visible); reason != plan.Rows[i].Reason {
			plan.Rows[i].Reason, told = reason, true
		}
	}
	return told, nil
}

func (b *PlanBackend) withholdUnlandedReasons(ctx context.Context, plan *goingplan.Plan) (bool, error) {
	if b.viewer.Open || !slices.ContainsFunc(plan.Rows, func(row goingplan.Row) bool { return row.Reason != "" }) {
		return false, nil
	}
	landings, err := goingplan.Landings(ctx, b.Q, plan.Run)
	if err != nil {
		return false, err
	}
	reasons, told := b.landedReasons(landings, plan.Number), false
	for i := range plan.Rows {
		row := &plan.Rows[i]
		if row.Reason != "" && row.Reason != goingRowRefusedWords && row.Reason != reasons[row.Number] {
			row.Reason, told = goingRowRefusedWords, true
		}
	}
	return told, nil
}

func toldReason(reason string, titles map[string]string) string {
	for _, key := range core.IssueKeyInText.FindAllString(reason, -1) {
		if _, visible := titles[key]; !visible {
			return goingRowRefusedWords
		}
	}
	return reason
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

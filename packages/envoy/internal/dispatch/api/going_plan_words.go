package api

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const goingRowRefusedWords = "Dispatch refused this change."

var goingWordsKey = regexp.MustCompile(text.IssueKeyShape)

func (b *planBackend) tell(ctx context.Context, plan *goingplan.Plan) error {
	landings, err := goingplan.Landings(ctx, b.q, plan.Run)
	if err != nil {
		return err
	}
	var keys []string
	name := func(value any) {
		if key, ok := value.(string); ok && text.IsIssueKey(key) {
			keys = append(keys, key)
		}
	}
	for _, row := range plan.Rows {
		name(row.Issue)
		for _, written := range []json.RawMessage{row.Arguments, row.Before, row.After} {
			var fields map[string]any
			if json.Unmarshal(written, &fields) != nil {
				continue
			}
			for _, field := range []string{"parent", "before", "after", "blocked_by"} {
				name(fields[field])
				if several, ok := fields[field].([]any); ok {
					for _, one := range several {
						name(one)
					}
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
		for _, key := range goingWordsKey.FindAllString(told.Message, -1) {
			name(key)
		}
	}
	plan.Titles, err = b.visibleTitles(ctx, keys)
	if err != nil {
		return err
	}
	for i := range plan.Rows {
		plan.Rows[i].Kept = goingPost(plan.Rows[i].Class) && goingWriteUndo[plan.Rows[i].Tool] == goingtools.NotUndone
		if reason, refused := reasons[plan.Rows[i].Number]; refused && plan.Rows[i].State != "done" {
			plan.Rows[i].Reason = reason
			for _, key := range goingWordsKey.FindAllString(reason, -1) {
				if _, visible := plan.Titles[key]; !visible {
					plan.Rows[i].Reason = goingRowRefusedWords
				}
			}
		}
	}
	for _, landing := range landings {
		if landing.Plan != plan.Number || landing.Row >= len(plan.Rows) {
			continue
		}
		plan.Rows[landing.Row].Result = goingRowResult(plan.Rows[landing.Row], landing.Reversal)
		if landing.Effect == nil || landing.Effect.Kind != "create" {
			continue
		}
		if _, visible := plan.Titles[landing.Effect.Item]; visible {
			plan.Rows[landing.Row].Created = landing.Effect.Item
		}
	}
	return nil
}

func (b *planBackend) visibleTitles(ctx context.Context, keys []string) (map[string]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := b.q.Query(ctx, `select i.key, i.title from issues i where i.key = any($1::text[]) and `+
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

var goingWriteUndo = func() map[string]goingtools.UndoKind {
	kinds := map[string]goingtools.UndoKind{}
	for _, tool := range goingtools.Writes() {
		kinds[tool.Spec.Name] = tool.Undo
	}
	return kinds
}()

func goingRowResult(row goingplan.Row, reversal *goingplan.UndoLine) string {
	switch {
	case row.State != "done":
		return ""
	case row.Class == goingtools.Send:
		return "sent_not_undone"
	case row.Class == goingtools.Text && goingWriteUndo[row.Tool] == goingtools.NotUndone:
		return "not_undone"
	case reversal != nil && slices.ContainsFunc(reversal.Fields, func(field goingplan.UndoField) bool { return field.OK }):
		return "undone"
	default:
		return ""
	}
}

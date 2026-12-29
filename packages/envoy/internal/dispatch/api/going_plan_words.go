package api

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
		plan.Rows[landing.Row].Result = goingRowResult(plan.Rows[landing.Row], landing.Effect, landing.Reversal)
		if landing.Effect == nil || landing.Effect.Kind != "create" {
			continue
		}
		if _, visible := plan.Titles[landing.Effect.Item]; visible {
			plan.Rows[landing.Row].Created = landing.Effect.Item
		}
	}
	return b.tellSent(ctx, plan, landings)
}

// tellSent says on each done message row what became of its message, from the message's delivery
// attempts: sent once an attempt reached the running session, queued once the listener keeps it
// for a session that is not running, refused with the listener's words when the latest attempt
// failed, and waiting before any of these. Only a sent or queued message stays sent after Undo.
func (b *planBackend) tellSent(ctx context.Context, plan *goingplan.Plan, landings []goingplan.Landing) error {
	rowOf := map[string]int{}
	for _, landing := range landings {
		if landing.Plan != plan.Number || landing.Row >= len(plan.Rows) {
			continue
		}
		if row := plan.Rows[landing.Row]; row.State != "done" || row.Class != goingtools.Send {
			continue
		}
		var kept struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(landing.Answer.Body, &kept) == nil && kept.ID != "" {
			rowOf[kept.ID] = landing.Row
		}
	}
	if len(rowOf) == 0 {
		return nil
	}
	rows, err := b.q.Query(ctx, `select message_id::text, state, coalesce(error, '') from message_deliveries
		where message_id = any($1::uuid[]) order by message_id, attempt`, slices.Collect(maps.Keys(rowOf)))
	if err != nil {
		return err
	}
	defer rows.Close()
	type attempt struct{ state, error string }
	of := map[string][]attempt{}
	for rows.Next() {
		var id string
		var one attempt
		if err := rows.Scan(&id, &one.state, &one.error); err != nil {
			return err
		}
		of[id] = append(of[id], one)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, index := range rowOf {
		row := &plan.Rows[index]
		row.Delivered = "waiting"
		tried := of[id]
		switch {
		case slices.ContainsFunc(tried, func(one attempt) bool { return one.state == model.DeliveryStateSent }):
			row.Delivered = "sent"
		case slices.ContainsFunc(tried, func(one attempt) bool { return one.state == model.DeliveryStateQueued }):
			row.Delivered = "queued"
		case len(tried) != 0 && tried[len(tried)-1].state == model.DeliveryStateFailed:
			row.Delivered = "refused"
			row.Reason = cmp.Or(tried[len(tried)-1].error, "the listener refused the message")
			if deliveryMayHaveArrived(row.Reason) {
				row.Delivered = "unknown"
			}
		}
		if row.Delivered != "sent" && row.Delivered != "queued" {
			row.Result = ""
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

func goingRowResult(row goingplan.Row, effect *goingplan.Effect, reversal *goingplan.UndoLine) string {
	switch {
	case row.State != "done":
		return ""
	case row.Class == goingtools.Send:
		return "sent_not_undone"
	case reversal == nil || !slices.ContainsFunc(reversal.Fields, func(field goingplan.UndoField) bool { return field.OK }):
		return ""
	case slices.ContainsFunc(reversal.Fields, func(field goingplan.UndoField) bool { return len(field.Reached) != 0 }):
		return "undone_delivered"
	default:
		return "undone"
	}
}

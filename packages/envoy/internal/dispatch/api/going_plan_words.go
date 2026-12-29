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
	// A row that sent the same words to several agents at once kept the broadcast's id, and the
	// attempts belong to the message each agent got, so the broadcast's id stands for all of them.
	rows, err := b.q.Query(ctx, `select coalesce(m.broadcast_id::text, d.message_id::text), d.message_id::text, d.state, coalesce(d.error, '')
		from message_deliveries d join messages m on m.id = d.message_id
		where d.message_id = any($1::uuid[]) or m.broadcast_id = any($1::uuid[])
		order by 1, 2, d.attempt`, slices.Collect(maps.Keys(rowOf)))
	if err != nil {
		return err
	}
	defer rows.Close()
	of := map[string]map[string][]sendAttempt{}
	for rows.Next() {
		var id, message string
		var one sendAttempt
		if err := rows.Scan(&id, &message, &one.state, &one.error); err != nil {
			return err
		}
		if of[id] == nil {
			of[id] = map[string][]sendAttempt{}
		}
		of[id][message] = append(of[id][message], one)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, index := range rowOf {
		row := &plan.Rows[index]
		row.Delivered, row.Reason = "waiting", ""
		// A broadcast row says the least of what became of its messages: refused or unknown when
		// any of them was, waiting while any is still on its way, queued while any is kept for a
		// session that is not running, and sent once every one of them reached its agent.
		worst := -1
		for _, message := range slices.Sorted(maps.Keys(of[id])) {
			state, reason := deliveredState(of[id][message])
			if rank := deliveredRank[state]; rank > worst {
				worst, row.Delivered, row.Reason = rank, state, reason
			}
		}
		if expected := deliveryCount(plan.Rows[index]); len(of[id]) < expected && deliveredRank["waiting"] > worst {
			row.Delivered, row.Reason = "waiting", ""
		}
		if row.Delivered != "sent" && row.Delivered != "queued" {
			row.Result = ""
		}
	}
	return nil
}

// deliveredRank orders the states a message row can say, from the best to the worst.
var deliveredRank = map[string]int{"sent": 0, "queued": 1, "waiting": 2, "unknown": 3, "refused": 4}

// deliveredState says what became of one message from its delivery attempts: sent once an attempt
// reached the running session, queued once the listener keeps it for a session that is not
// running, refused with the listener's words when the latest attempt failed, and waiting before
// any of these.
func deliveredState(tried []sendAttempt) (string, string) {
	switch {
	case slices.ContainsFunc(tried, func(a sendAttempt) bool { return a.state == model.DeliveryStateSent }):
		return "sent", ""
	case slices.ContainsFunc(tried, func(a sendAttempt) bool { return a.state == model.DeliveryStateQueued }):
		return "queued", ""
	case len(tried) != 0 && tried[len(tried)-1].state == model.DeliveryStateFailed:
		reason := cmp.Or(tried[len(tried)-1].error, "the listener refused the message")
		if deliveryMayHaveArrived(reason) {
			return "unknown", reason
		}
		return "refused", reason
	}
	return "waiting", ""
}

// sendAttempt is one delivery attempt of one message: its state and, when it failed, its words.
type sendAttempt struct{ state, error string }

// deliveryCount is how many messages a done message row sent: one for each agent of a broadcast,
// and one otherwise.
func deliveryCount(row goingplan.Row) int {
	var to struct{ Sessions []string }
	if json.Unmarshal(row.Arguments, &to) == nil && len(to.Sessions) != 0 {
		return len(to.Sessions)
	}
	return 1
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

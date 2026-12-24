//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

type r4NativeAttemptSet struct {
	obs        r4Observation
	plans      map[string][]identifierWToBPlannedAttempt
	predicted  map[string]identifierWToBPrediction
	roleRoutes map[string]identifierWToBRoleRoute
	nested     map[string][]string
}

func r4NativePlannedFor(target, holder string, plans ...identifierWToBPlannedAttempt) []identifierWToBPlannedAttempt {
	role, isRole := strings.CutPrefix(target, "role:")
	if !isRole {
		return plans
	}
	out := slices.Clone(plans)
	for i := range out {
		out[i].Role, out[i].Holder = role, holder
	}
	return out
}

func r4NativeMessagePlanFor(messageID, target, holder string, plans ...identifierWToBPlannedAttempt) ([]identifierWToBPlannedAttempt, identifierWToBPrediction) {
	planned := r4NativePlannedFor(target, holder, plans...)
	return planned, r4NativeMessageWritePrediction(messageID, true, target, holder, planned...)
}

func (s *r4NativeAttemptSet) planMessage(answer, messageID, target, holder string, plans ...identifierWToBPlannedAttempt) {
	planned, predicted := r4NativeMessagePlanFor(messageID, target, holder, plans...)
	s.plans = map[string][]identifierWToBPlannedAttempt{answer: planned}
	s.predicted = map[string]identifierWToBPrediction{answer: predicted}
}

func r4NativeListenerAttempt(attempt int64, delivery string, capabilities []string) identifierWToBPlannedAttempt {
	if slices.Contains(capabilities, delivery) {
		return identifierWToBPlannedAttempt{Attempt: attempt, Delivery: delivery, State: "queued", Kept: true}
	}
	return identifierWToBPlannedAttempt{Attempt: attempt, Delivery: delivery, State: "failed"}
}

func r4NativeCommentAttempt(attempt int64, delivery string, capabilities []string) identifierWToBPlannedAttempt {
	if slices.Contains(capabilities, delivery) {
		return r4NativeListenerAttempt(attempt, delivery, capabilities)
	}
	return identifierWToBPlannedAttempt{Attempt: attempt, Delivery: delivery, State: "failed"}
}

func r4NativeSupersededAttempt(attempt int64, delivery string) identifierWToBPlannedAttempt {
	return identifierWToBPlannedAttempt{Attempt: attempt, Delivery: delivery, State: "failed"}
}

func r4NativeAnsweredAttempt(attempt int64, delivery string) identifierWToBPlannedAttempt {
	return identifierWToBPlannedAttempt{Attempt: attempt, Delivery: delivery, State: "pending"}
}

func r4NativeAttemptOf(itemID, target, session string, plan identifierWToBPlannedAttempt) expectedRecipientAttempt {
	attempt := expectedRecipientAttempt{ItemID: itemID, Target: target, State: plan.State, Delivery: plan.Delivery, Kept: plan.Kept, Attempt: plan.Attempt}
	if session != "" {
		attempt.SessionID = &session
	}
	return attempt
}

func r4NativeAttemptedItem(p identifierWToBPrediction, target, session string, attempts []expectedRecipientAttempt) identifierWToBPrediction {
	role, isRole := strings.CutPrefix(target, "role:")
	switch {
	case !isRole:
		return p.Attempted(strings.TrimPrefix(target, "session:"), attempts...)
	case session != "":
		return p.RoleAttempt(role, session, attempts...)
	}
	p = p.with(expectedRecipientItem{Kind: "role", ID: role, State: "attempted", Attempts: attempts})
	if slices.ContainsFunc(attempts, func(a expectedRecipientAttempt) bool { return !a.Kept }) {
		p = p.Unknown()
	}
	return p
}

func r4NativeMessageWritePrediction(messageID string, created bool, target, session string, plans ...identifierWToBPlannedAttempt) identifierWToBPrediction {
	var events []identifierWToBPredictedEvent
	if created {
		events = append(events, wtobPredictedEventOf("message.created", "id", messageID))
	}
	attempts := make([]expectedRecipientAttempt, len(plans))
	for i, plan := range plans {
		if plan.State != "pending" {
			events = append(events, wtobPredictedEventOf("message.delivery", "message_id", messageID, "attempt", strconv.FormatInt(plan.Attempt, 10)))
		}
		attempts[i] = r4NativeAttemptOf(messageID, target, session, plan)
	}
	return r4NativeAttemptedItem(wtobPredictEvents(events...), target, session, attempts)
}

func r4NativeCommentWritePrediction(commentID string, routed []string, target, session string, plans ...identifierWToBPlannedAttempt) identifierWToBPrediction {
	attempts := make([]expectedRecipientAttempt, len(plans))
	for i, plan := range plans {
		attempts[i] = r4NativeAttemptOf(commentID, target, session, plan)
	}
	p := wtobPredictEvents(wtobPredictedEventOf("comment.created", "id", commentID)).Routed(routed...)
	return r4NativeAttemptedItem(p, target, session, attempts)
}

func r4NativeCaptureAttemptSet(t *testing.T, s *identifierRoleStack, commentID, messageID string, start time.Time, sendsBefore int64) r4NativeAttemptSet {
	t.Helper()
	return r4NativeCaptureAttemptSetPast(t, s, commentID, messageID, start, sendsBefore, 0)
}

func r4NativeCaptureAttemptSetPast(t *testing.T, s *identifierRoleStack, commentID, messageID string, start time.Time, sendsBefore, after int64) r4NativeAttemptSet {
	t.Helper()
	out := r4NativeAttemptSet{obs: r4Observation{
		Role: s.Role, Tables: map[string][]r4TableRow{},
		Probes: map[string]int64{"listener_sends": s.Probes.ListenerProxy.sendRequests.Load() - sendsBefore},
		Window: identifierTimeWindow{Start: start},
	}}
	for _, entry := range []struct {
		table, idColumn, id, receiptType string
	}{
		{"comment_deliveries", "comment_id", commentID, "comment.delivery"},
		{"message_deliveries", "message_id", messageID, "message.delivery"},
	} {
		if entry.id == "" {
			continue
		}
		columnsOf := func(table string) []string {
			var columns []string
			if err := s.Pool.QueryRow(context.Background(), `
				SELECT array_agg(column_name::text ORDER BY ordinal_position)
				FROM information_schema.columns WHERE table_schema = 'public' AND table_name = $1
			`, table).Scan(&columns); err != nil {
				t.Fatalf("%s capture %s columns: %v", s.Role, table, err)
			}
			return columns
		}
		rows := captureR4TableRows(t, s.Pool, entry.table, []string{"attempt"}, columnsOf(entry.table), entry.idColumn+" = $1", entry.id)
		if len(rows) == 0 {
			t.Fatalf("%s %s has no attempt row", s.Role, entry.table)
		}
		out.obs.Tables[entry.table] = rows
		eventColumns := columnsOf("events")
		publication := r4SettleRules["events"][slices.IndexFunc(r4SettleRules["events"], func(rule r4SettleRule) bool { return rule.held == r4HeldPublication })]
		var receipts []r4TableRow
		r4NativeWaitUntil(t, r4WindowSettleBound, s.Role+" "+entry.receiptType+" receipts published", func() bool {
			receipts = captureR4TableRows(t, s.Pool, "events", []string{"id"}, eventColumns,
				"type = $1 AND payload->>$2 = $3 AND id > $4", entry.receiptType, entry.idColumn, entry.id, after)
			return r4HeldOf(s.Pool)&publication.held != 0 || !slices.ContainsFunc(receipts, func(row r4TableRow) bool {
				return publication.unsettled(row.Columns, identifierEffectSnapshot{})
			})
		})
		for i := range receipts {
			receipts[i].Key = fmt.Sprintf("receipt=%d", i+1)
		}
		out.obs.Tables[entry.receiptType] = receipts
		out.obs.Probes[entry.receiptType+"_count"] = int64(len(receipts))
		for _, row := range rows {
			state, ok := row.Columns["state"].(string)
			if !ok || state == "" {
				t.Fatalf("%s %s missing attempt state", s.Role, entry.table)
			}
			owed := state != "pending"
			attempt := row.Columns["attempt"]
			found := 0
			for _, receipt := range receipts {
				payload, ok := receipt.Columns["payload"].(map[string]any)
				if !ok {
					t.Fatalf("%s %s receipt payload is not an object", s.Role, entry.table)
				}
				if fmt.Sprint(payload["attempt"]) == fmt.Sprint(attempt) {
					found++
				}
			}
			if (owed && found != 1) || (!owed && found != 0) {
				t.Errorf("%s %s %s receipt-owed=%v receipts=%d", s.Role, entry.table, row.Key, owed, found)
			}
		}
	}
	out.obs.Window.End = time.Now().UTC()
	return out
}

func r4NativeAttemptComparison(t *testing.T, left, right r4NativeAttemptSet, ruleID, slot string, kind r4TransformKind) r4ComparisonConfig {
	t.Helper()
	cfg := r4ComparisonConfig{
		IDBinder: newIdentifierIDBinder(), TableIDPaths: map[string]string{},
		TableTimestamps: map[string]identifierTimestampBinding{},
	}
	permit := func(location r4Location, v any) {
		value, ok := v.(string)
		if !ok {
			return
		}
		quoted := !strings.Contains(value, slot) && strings.Contains(value, fmt.Sprintf("%q", slot))
		if strings.Contains(value, slot) || quoted {
			cfg.Permitted = append(cfg.Permitted, r4PermittedTransform{
				RuleID: ruleID, Location: location, Kind: kind, Slot: slot, Quoted: quoted,
			})
		}
	}
	for table, rows := range left.obs.Tables {
		rightRows, _ := indexR4TableRows(right.obs.Tables[table])
		for _, row := range rows {
			other, ok := rightRows[row.Key]
			if !ok {
				continue
			}
			root := fmt.Sprintf("table:%s[%s].", table, row.Key)
			for _, field := range []string{"comment_id", "message_id", "envelope_id", "reply_id", "id", "payload.comment_id", "payload.message_id", "payload.reply_id"} {
				lv, rv := row.Columns, other.Columns
				name := field
				if suffix, nested := strings.CutPrefix(field, "payload."); nested {
					lv, _ = row.Columns["payload"].(map[string]any)
					rv, _ = other.Columns["payload"].(map[string]any)
					name = suffix
				}
				l, r := lv[name], rv[name]
				if l == nil || r == nil || fmt.Sprint(l) == "" || fmt.Sprint(r) == "" {
					continue
				}
				source := table + "." + field
				if field == "comment_id" || field == "payload.comment_id" {
					source = "comments.id"
				}
				if field == "message_id" || field == "payload.message_id" {
					source = "messages.id"
				}
				if err := cfg.IDBinder.BindPair(fmt.Sprint(l), fmt.Sprint(r), source); err != nil {
					t.Fatalf("bind %s: %v", source, err)
				}
				cfg.TableIDPaths[root+field] = source
			}
			for _, field := range []string{"created_at", "claimed_at", "accepted_at", "withdrawn_at", "published_at", "next_attempt_at"} {
				l, lok := row.Columns[field].(string)
				r, rok := other.Columns[field].(string)
				if !lok || !rok {
					continue
				}
				lt, le := time.Parse(time.RFC3339Nano, l)
				rt, re := time.Parse(time.RFC3339Nano, r)
				if le != nil || re != nil {
					t.Fatalf("parse %s%s source timestamps", root, field)
				}
				cfg.TableTimestamps[root+field] = identifierTimestampBinding{
					SourceColumn: table + "." + field, LeftExpected: lt, RightExpected: rt,
					Preexisting: lt.Before(left.obs.Window.Start) || rt.Before(right.obs.Window.Start),
				}
			}
			if !r4NativeHoldsLoneCR(slot) {
				continue
			}
			for _, field := range []string{"error", "resolve_error", "last_error", "payload.error", "payload.title"} {
				values := row.Columns
				name := field
				if suffix, nested := strings.CutPrefix(field, "payload."); nested {
					values, _ = row.Columns["payload"].(map[string]any)
					name = suffix
				}
				permit(r4TableLocation(table, row.Key, field), values[name])
			}
		}
	}
	r4NativeBindAnswerValues(&cfg, left.obs, right.obs)
	r4BindWindows(&cfg, left.obs, right.obs)
	if r4NativeHoldsLoneCR(slot) {
		for _, c := range r4WindowCopies(left.obs, right.obs, []string{"comment_deliveries", "message_deliveries", "delivery_intents", "events"}, "error", "resolve_error", "last_error", "payload.error", "payload.title") {
			permit(c.location(), c.value)
		}
		for _, name := range sortedMapKeys(left.obs.Answers, nil) {
			if body, err := decodeStrictJSON(left.obs.Answers[name].Body); err == nil {
				r4NativeEachText("$", body, func(path, text string) { permit(r4JSONLocation(name, path), text) })
			}
		}
		r4AddEffectCopies(t, &cfg, left.obs, right.obs, r4PermitSources(cfg.Permitted), r4EventPayloadError, r4EventPayloadTitle)
	}
	return cfg
}

func r4NativeBindAnswerValues(cfg *r4ComparisonConfig, left, right r4Observation) {
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	cfg.AnswerConfigs = maps.Clone(cfg.AnswerConfigs)
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	var stored []identifierTimestampBinding
	for _, path := range slices.Sorted(maps.Keys(cfg.TableTimestamps)) {
		if bind := cfg.TableTimestamps[path]; bind.SourceColumn != "" && !bind.LeftExpected.IsZero() && !bind.RightExpected.IsZero() {
			stored = append(stored, bind)
		}
	}
	var paired func(path string, lNode, rNode any, found func(path, l, r string))
	paired = func(path string, lNode, rNode any, found func(path, l, r string)) {
		switch lv := lNode.(type) {
		case map[string]any:
			rv, _ := rNode.(map[string]any)
			for key, member := range lv {
				if other, ok := rv[key]; ok {
					paired(path+"."+key, member, other, found)
				}
			}
		case []any:
			rv, _ := rNode.([]any)
			for index := range min(len(lv), len(rv)) {
				paired(fmt.Sprintf("%s[%d]", path, index), lv[index], rv[index], found)
			}
		case string:
			if rv, ok := rNode.(string); ok {
				found(path, lv, rv)
			}
		}
	}
	for _, name := range sortedMapKeys(left.Answers, nil) {
		l, r := left.Answers[name], right.Answers[name]
		lBody, lErr := decodeStrictJSON(l.Body)
		rBody, rErr := decodeStrictJSON(r.Body)
		if len(l.Body) == 0 || len(r.Body) == 0 || lErr != nil || rErr != nil {
			continue
		}
		paired("$", lBody, rBody, func(path, lv, rv string) {
			lAt, lErr := time.Parse(time.RFC3339Nano, lv)
			rAt, rErr := time.Parse(time.RFC3339Nano, rv)
			if lErr == nil && rErr == nil && l.Window.contains(lAt) && r.Window.contains(rAt) {
				stored = append(stored, identifierTimestampBinding{SourceColumn: "answer " + name + " " + path, LeftExpected: lAt, RightExpected: rAt})
			}
		})
	}
	for _, name := range sortedMapKeys(left.Answers, nil) {
		l, r := left.Answers[name], right.Answers[name]
		lBody, lErr := decodeStrictJSON(l.Body)
		rBody, rErr := decodeStrictJSON(r.Body)
		if len(l.Body) == 0 || len(r.Body) == 0 || lErr != nil || rErr != nil {
			continue
		}
		answer := cfg.AnswerConfigs[name]
		answer.IDPaths = maps.Clone(answer.IDPaths)
		if answer.IDPaths == nil {
			answer.IDPaths = map[string]string{}
		}
		answer.TimestampPaths = maps.Clone(answer.TimestampPaths)
		if answer.TimestampPaths == nil {
			answer.TimestampPaths = map[string]identifierTimestampBinding{}
		}
		var walk func(path string, lNode, rNode any)
		walk = func(path string, lNode, rNode any) {
			switch lv := lNode.(type) {
			case map[string]any:
				rv, _ := rNode.(map[string]any)
				for key, member := range lv {
					if other, ok := rv[key]; ok {
						walk(path+"."+key, member, other)
					}
				}
			case []any:
				rv, _ := rNode.([]any)
				for index := range min(len(lv), len(rv)) {
					walk(fmt.Sprintf("%s[%d]", path, index), lv[index], rv[index])
				}
			case json.Number:
				if rv, ok := rNode.(json.Number); ok {
					r4NativeBindNumberID(cfg.IDBinder, &answer, path, l, r, lv, rv)
				}
			case string:
				rv, ok := rNode.(string)
				_, id := answer.IDPaths[path]
				_, at := answer.TimestampPaths[path]
				if !ok || lv == rv || id || at {
					return
				}
				if source, paired := cfg.IDBinder.match(lv, rv); paired {
					answer.IDPaths[path] = source
					return
				}
				for _, source := range r4NativeWindowValueSources(l.RequestEffects, lv) {
					if slices.Contains(r4NativeWindowValueSources(r.RequestEffects, rv), source) && cfg.IDBinder.BindPair(lv, rv, source) == nil {
						answer.IDPaths[path] = source
						return
					}
				}
				lAt, lErr := time.Parse(time.RFC3339Nano, lv)
				rAt, rErr := time.Parse(time.RFC3339Nano, rv)
				if lErr != nil || rErr != nil {
					return
				}
				if l.Window.contains(lAt) && r.Window.contains(rAt) {
					answer.TimestampPaths[path] = identifierTimestampBinding{}
					return
				}
				for _, bind := range stored {
					if lAt.Equal(bind.LeftExpected) && rAt.Equal(bind.RightExpected) {
						answer.TimestampPaths[path] = identifierTimestampBinding{SourceColumn: bind.SourceColumn, LeftExpected: lAt, RightExpected: rAt, Preexisting: true}
						return
					}
				}
			}
		}
		walk("$", lBody, rBody)
		cfg.AnswerConfigs[name] = answer
	}
}

func r4NativeBindNumberID(binder *identifierIDBinder, answer *identifierComparisonConfig, path string, l, r identifierObservedAnswer, lv, rv json.Number) {
	if _, bound := answer.IDPaths[path]; bound || lv == rv {
		return
	}
	if source, paired := binder.match(string(lv), string(rv)); paired {
		answer.IDPaths[path] = source
		return
	}
	right := r4NativeWindowValueSources(r.RequestEffects, string(rv))
	for _, source := range r4NativeWindowValueSources(l.RequestEffects, string(lv)) {
		if strings.HasSuffix(source, ".id") && slices.Contains(right, source) && binder.BindPair(string(lv), string(rv), source) == nil {
			answer.IDPaths[path] = source
			return
		}
	}
}

func r4NativeWindowValueSources(delta *identifierRequestEffectDelta, value string) []string {
	if delta == nil {
		return nil
	}
	var sources []string
	for table, rows := range delta.Tables {
		for _, row := range rows {
			after, _ := row.Columns["after"].(map[string]any)
			for column, held := range after {
				if (column == "id" || column == "key" || strings.HasSuffix(column, "_id") || strings.HasSuffix(column, "_key")) && fmt.Sprint(held) == value {
					sources = append(sources, table+"."+column)
				}
			}
		}
	}
	own := func(source string) bool { return strings.HasSuffix(source, ".id") || strings.HasSuffix(source, ".key") }
	slices.SortFunc(sources, func(a, b string) int {
		if aOwn, bOwn := own(a), own(b); aOwn != bOwn {
			if aOwn {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	return slices.Compact(sources)
}

func r4NativeEachText(path string, node any, found func(path, text string)) {
	switch v := node.(type) {
	case string:
		found(path, v)
	case map[string]any:
		for key, member := range v {
			r4NativeEachText(path+"."+key, member, found)
		}
	case []any:
		for index, element := range v {
			r4NativeEachText(fmt.Sprintf("%s[%d]", path, index), element, found)
		}
	}
}

func r4NativeCompareAttemptSets(t *testing.T, raw bool, caseID string, w, b *r4NativeAttemptSet, head r4NativeAttemptSet, ruleID, slot string, kind r4TransformKind) {
	t.Helper()
	if b == nil {
		r4NativeAssertHead(t, raw, caseID, r4NativeAttemptObs(w), nil, head.obs, r4ComparisonConfig{}, r4NativeAttemptPair(t, w, head, ruleID, slot, kind))
		return
	}
	var wo *r4Observation
	var wb r4ComparisonConfig
	if w != nil {
		wo = &w.obs
		wb = r4NativeAttemptWToB(t, *w, *b)
	}
	r4NativeAssertHead(t, raw, caseID, wo, &b.obs, head.obs, wb, r4NativeAttemptComparison(t, *b, head, ruleID, slot, kind))
}

func r4NativeAttemptWToB(t *testing.T, w, b r4NativeAttemptSet) r4ComparisonConfig {
	t.Helper()
	cfg := r4NativeAttemptComparison(t, w, b, "", "", "")
	if b.plans == nil && b.predicted == nil {
		return cfg
	}
	return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
		c.Fixture.AttemptPlans, c.Fixture.Predicted, c.Fixture.RoleRoutes, c.Fixture.Nested = b.plans, b.predicted, b.roleRoutes, b.nested
	})
}

func r4NativeAttemptObs(s *r4NativeAttemptSet) *r4Observation {
	if s == nil {
		return nil
	}
	return &s.obs
}

func r4NativeAttemptPair(t *testing.T, left *r4NativeAttemptSet, right r4NativeAttemptSet, ruleID, slot string, kind r4TransformKind) r4ComparisonConfig {
	t.Helper()
	if left == nil {
		return r4ComparisonConfig{}
	}
	return r4NativeAttemptComparison(t, *left, right, ruleID, slot, kind)
}

// TestIdentifierR4AttemptComparisonPermitsTheReceiptTitleInEachNotification holds a D28 attempt
// comparison to both notifications the outbox publishes of one delivery receipt, on its owner's
// topic and on that topic's project-keyed form: each may carry H's title only as the rule makes it
// of B's stored title, and only at the receipt's title.
func TestIdentifierR4AttemptComparisonPermitsTheReceiptTitleInEachNotification(t *testing.T) {
	const slot, message = "RCPTAA\rRCPTBB", "0195d1a0-3242-7000-8000-0000000000d1"
	start := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	side := func(win identifierTimeWindow, title string, extra map[string]any) r4NativeAttemptSet {
		stored := map[string]any{"message_id": message, "state": "sent", "title": title}
		sent := maps.Clone(stored)
		maps.Copy(sent, extra)
		text, err := json.Marshal(map[string]any{"id": 4, "type": "message.delivery", "payload": sent})
		if err != nil {
			t.Fatal(err)
		}
		var calls []map[string]any
		for i, subject := range []string{"notifications.dispatch.issue.RCP-1.message.delivery", "notifications.dispatch.issue.RCP.RCP-1.message.delivery"} {
			data, err := json.Marshal(map[string]any{"event_id": "dispatch-4", "topic": subject, "payload": string(text)})
			if err != nil {
				t.Fatal(err)
			}
			calls = append(calls, map[string]any{
				"stream": "S", "sequence": json.Number(strconv.Itoa(i + 1)), "subject": subject,
				"headers": map[string]any{}, "data": identifierEffectPayload(data),
			})
		}
		var set r4NativeAttemptSet
		r4ObserveWindow(&set.obs, "create", &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"events": {{Key: "id=4", Columns: map[string]any{
				"operation": "added", "after": map[string]any{"id": json.Number("4"), "type": "message.delivery", "payload": stored},
			}}}},
			Probes: map[string]int64{}, Calls: map[string][]map[string]any{"nats": calls}, Window: win,
		})
		return set
	}
	compare := func(bExtra, hExtra map[string]any) (r4ComparisonConfig, identifierComparisonResult) {
		b, h := side(lWin, slot, bExtra), side(rWin, r4NativeLoneCRLineFeeds(slot), hExtra)
		cfg := r4NativeAttemptComparison(t, b, h, "D28", slot, r4TransformLoneCRToLF)
		return cfg, compareR4BToH(b.obs, h.obs, cfg)
	}
	cfg, res := compare(nil, nil)
	if !res.Equal {
		t.Fatalf("both notifications of the receipt, each carrying H's title as the rule makes it of B's stored title, must pass: %v", res.Differences)
	}
	var notified []int
	for _, copied := range cfg.EffectCopies {
		if copied.Location.Member == r4EventPayloadTitle {
			notified = append(notified, copied.Location.CallIndex)
		}
	}
	slices.Sort(notified)
	if !slices.Equal(notified, []int{0, 1}) {
		t.Fatalf("the rule must permit the title in each of the receipt's two notifications, not in calls %v", notified)
	}
	_, res = compare(map[string]any{"session_title": slot}, map[string]any{"session_title": r4NativeLoneCRLineFeeds(slot)})
	if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "nested JSON text differs") }) {
		t.Fatalf("the same title at another member of the notifications must fail: %v", res.Differences)
	}
}

// TestIdentifierR4BindDrawsBindsTheEnvelopeOfAnAnsweredSend holds the listener's envelope of a direct
// send whose event_id no delivery row holds, as an attempt answered before its send settled holds
// none, to the rule of each side's own draws: its event_id, source_event_id and trace_id bind with
// the other side's send in their order on one subject, and only there, and its dedupe_key, which
// names the message the send delivers, binds no further.
func TestIdentifierR4BindDrawsBindsTheEnvelopeOfAnAnsweredSend(t *testing.T) {
	const session, message = "r4-ans", "0195d1a0-3242-7000-8000-0000000000d2"
	subject, key := "notifications.agent."+session, "agent."+session+"."+message+":aside"
	start := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	type send struct{ draw, key string }
	window := func(win identifierTimeWindow, sends ...send) r4Observation {
		calls := make([]map[string]any, 0, len(sends))
		for i, s := range sends {
			data, err := json.Marshal(map[string]string{
				"event_id": strings.Repeat(s.draw, 32), "source_event_id": strings.Repeat(s.draw, 31) + "0",
				"trace_id": strings.Repeat(s.draw, 30) + "00", "dedupe_key": s.key, "topic": subject,
			})
			if err != nil {
				t.Fatal(err)
			}
			calls = append(calls, map[string]any{
				"stream": "S", "sequence": json.Number(strconv.Itoa(i + 1)), "subject": subject,
				"headers": map[string]any{"Nats-Msg-Id": []any{s.key + ":" + subject}}, "data": identifierEffectPayload(data),
			})
		}
		var obs r4Observation
		r4ObserveWindow(&obs, "create", &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"message_deliveries": {{Key: "message_id=" + message + ",attempt=1", Columns: map[string]any{
				"operation": "added", "after": map[string]any{"message_id": message, "attempt": json.Number("1"), "state": "sent", "envelope_id": nil},
			}}}},
			Probes: map[string]int64{}, Calls: map[string][]map[string]any{"nats": calls}, Window: win,
		})
		return obs
	}
	compare := func(b, h r4Observation) identifierComparisonResult {
		var cfg r4ComparisonConfig
		r4BindWindows(&cfg, b, h)
		return compareR4BToH(b, h, cfg)
	}
	fails := func(res identifierComparisonResult, at string) bool {
		return !res.Equal && slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, at) })
	}
	b := window(lWin, send{"a", key})
	if res := compare(b, window(rWin, send{"b", key})); !res.Equal {
		t.Fatalf("the draws of each side's envelope of one send must bind: %v", res.Differences)
	}
	other := "agent." + session + ".0195d1a0-3242-7000-8000-0000000000d9:aside"
	if res := compare(b, window(rWin, send{"b", other})); !fails(res, "data.json.dedupe_key") {
		t.Fatalf("a send's dedupe_key, which names its message, must not bind as a draw: %v", res.Differences)
	}
	if res := compare(window(lWin, send{"a", "dispatch-9"}), window(rWin, send{"b", "dispatch-9"})); !fails(res, "data.json.event_id") {
		t.Fatalf("an envelope whose dedupe key is no send's must not bind as a send's draws: %v", res.Differences)
	}
	if res := compare(b, window(rWin, send{"b", key}, send{"c", key})); !fails(res, "nats-calls[0].data.json.event_id") {
		t.Fatalf("sends on one subject in counts that differ must not bind: %v", res.Differences)
	}
}

// TestIdentifierR4ComposedCopiesHoldEachWindowCopyAndNotification holds a D28 attempt comparison
// whose change composes two rules, as resolve-error/lone-cr-session-id's does (the session id whole
// as the placeholder words, the title's lone CRs as LF), to each copy of a value its retry window
// wrote (r4NativeComposedCopies): each window row and each notification of the receipt must carry
// exactly that change of B's value.
func TestIdentifierR4ComposedCopiesHoldEachWindowCopyAndNotification(t *testing.T) {
	const badID, title, message = "SIDAA\rSIDBB", "TITAA\rTITBB", "0195d1a0-3242-7000-8000-0000000000d3"
	composed := func(v string) string {
		return strings.ReplaceAll(strings.ReplaceAll(v, badID, r4NativeLoneCRWords), title, r4NativeLoneCRLineFeeds(title))
	}
	start := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	type receipt struct{ err, title string }
	side := func(win identifierTimeWindow, stored receipt, sent ...receipt) r4NativeAttemptSet {
		var calls []map[string]any
		for i, subject := range []string{"notifications.dispatch.issue.RCP-1.message.delivery", "notifications.dispatch.issue.RCP.RCP-1.message.delivery"} {
			text, err := json.Marshal(map[string]any{"id": 5, "type": "message.delivery", "payload": map[string]any{
				"message_id": message, "attempt": 2, "error": sent[i].err, "title": sent[i].title,
			}})
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(map[string]any{"event_id": "dispatch-5", "topic": subject, "payload": string(text)})
			if err != nil {
				t.Fatal(err)
			}
			calls = append(calls, map[string]any{
				"stream": "S", "sequence": json.Number(strconv.Itoa(i + 1)), "subject": subject,
				"headers": map[string]any{}, "data": identifierEffectPayload(data),
			})
		}
		var set r4NativeAttemptSet
		r4ObserveWindow(&set.obs, "retry", &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{
				"events": {{Key: "id=5", Columns: map[string]any{"operation": "added", "after": map[string]any{
					"id": json.Number("5"), "type": "message.delivery",
					"payload": map[string]any{"message_id": message, "attempt": json.Number("2"), "error": stored.err, "title": stored.title},
				}}}},
				"message_deliveries": {{Key: "message_id=" + message + ",attempt=2", Columns: map[string]any{"operation": "added", "after": map[string]any{
					"message_id": message, "attempt": json.Number("2"), "error": stored.err,
				}}}},
			},
			Probes: map[string]int64{}, Calls: map[string][]map[string]any{"nats": calls}, Window: win,
		})
		return set
	}
	bStored := receipt{"session " + badID + " (" + title + ") does not advertise steer", title}
	hStored := receipt{composed(bStored.err), composed(bStored.title)}
	b := side(lWin, bStored, bStored, bStored)
	compare := func(h r4NativeAttemptSet) (r4ComparisonConfig, identifierComparisonResult, error) {
		cfg := r4NativeAttemptComparison(t, b, h, "", "", "")
		err := r4NativeComposedCopies(&cfg, b, h, "D28", composed)
		return cfg, compareR4BToH(b.obs, h.obs, cfg), err
	}
	cfg, res, err := compare(side(rWin, hStored, hStored, hStored))
	if err != nil || !res.Equal {
		t.Fatalf("each copy of the window's receipt carrying the composed change of B's value must pass: %v %v", err, res.Differences)
	}
	copied := map[string]int{}
	for _, c := range cfg.EffectCopies {
		copied[c.Location.Member]++
	}
	if copied[r4EventPayloadError] != 2 || copied[r4EventPayloadTitle] != 2 {
		t.Fatalf("each of the receipt's two notifications must take the change at its error and its title: %v", copied)
	}
	shownLF := receipt{"session " + r4NativeLoneCRLineFeeds(badID) + " (" + r4NativeLoneCRLineFeeds(title) + ") does not advertise steer", hStored.title}
	oneByte := receipt{strings.Replace(hStored.err, "advertise", "advertisE", 1), hStored.title}
	offTitle := receipt{hStored.err, hStored.title[:len(hStored.title)-1] + "X"}
	for name, h := range map[string]r4NativeAttemptSet{
		"the-session-id-shown-with-lf":        side(rWin, shownLF, hStored, hStored),
		"one-other-byte":                      side(rWin, oneByte, hStored, hStored),
		"h-equal-to-b":                        side(rWin, bStored, hStored, hStored),
		"a-notification's-title-one-byte-off": side(rWin, hStored, offTitle, hStored),
	} {
		if _, res, err := compare(h); err == nil && res.Equal {
			t.Errorf("%s: compared equal", name)
		}
	}
}

type r4NativeIdentifierForm struct {
	name, value, left, right string
}

func r4NativeIdentifierForms(prefix string) []r4NativeIdentifierForm {
	var forms []r4NativeIdentifierForm
	for _, ending := range []struct{ name, marker, bytes string }{
		{"lone-cr", "CR", "\r"}, {"ordinary", "ORD", "-"},
		{"lf", "LF", "\n"}, {"crlf", "CL", "\r\n"},
		{"mixed-cr-crlf", "MX", "\rMID\r\n"}, {"literal-backslash-r", "BS", `\r`},
	} {
		left, right := prefix+ending.marker+"AA", prefix+ending.marker+"BB"
		forms = append(forms, r4NativeIdentifierForm{ending.name, left + ending.bytes + right, left, right})
	}
	return forms
}

func (f r4NativeIdentifierForm) shown() string {
	if r4NativeHoldsLoneCR(f.value) {
		return r4NativeLoneCRWords
	}
	return f.value
}

func (f r4NativeIdentifierForm) protect(h *identifierRefusalsHarness, fieldID string) {
	if r4NativeHoldsLoneCR(f.value) {
		h.Rig.protectTokens(identifierSideTokenPair{FieldID: fieldID, Left: f.left, Right: f.right})
	}
}

// TestIdentifierSlotDHoldersReachTheStopScan holds the tokens the slot-d cases protect to the stop
// scan with no stack: H's stop fails on a late line holding a lone-CR holder's token and passes the
// ordinary, LF, CRLF and literal-backslash holders' tokens.
func TestIdentifierSlotDHoldersReachTheStopScan(t *testing.T) {
	h := &identifierRefusalsHarness{Rig: &identifierSharedRig{}}
	forms := r4NativeIdentifierForms("SLDRD")
	for _, form := range forms {
		form.protect(h, "holder")
	}
	for _, form := range forms {
		late := `time=2026-12-15T10:00:01.000Z level=WARN msg="dispatch: role read" holder="` + form.left + `"`
		want := r4NativeHoldsLoneCR(form.value)
		if failed := identifierStopFailures(t, "H", h.Rig, identifierExitedProcess(late)) > 0; failed != want {
			t.Errorf("%s holder %s: H's stop failed=%t, want %t", form.name, form.left, failed, want)
		}
	}
}

// TestIdentifierNativeLogSessionLinesNameEachSpelling holds the listener lines a target-read case
// observes about its session (r4NativeLogSessionLines): named by the session's id as it stands and
// as the head shows it, they select a store line and a send line under either spelling and no line
// of another session; named by the id alone, they leave out the head's spelling, so a head that
// logged the session in its words would go uncompared.
func TestIdentifierNativeLogSessionLinesNameEachSpelling(t *testing.T) {
	t.Parallel()
	form := r4NativeIdentifierForms("TRREG")[0]
	lines := []r4LogEntry{
		{Attrs: map[string]any{"msg": r4NativeLogUndecodedRead, "session_id": form.value}},
		{Attrs: map[string]any{"msg": r4NativeLogUndecodedRead, "session_id": form.shown()}},
		{Attrs: map[string]any{"msg": r4NativeLogSend, "target_session": form.shown()}},
		{Attrs: map[string]any{"msg": r4NativeLogSend, "target_session": "r4-another-session"}},
	}
	selected := func(selects []r4NativeLogSelect) int {
		n := 0
		for _, sel := range selects {
			n += len(sel.of(lines))
		}
		return n
	}
	if got := selected(r4NativeLogSessionLines(form.value, form.shown())); got != 3 {
		t.Errorf("both spellings selected %d lines, want the 3 that name the session", got)
	}
	if got := selected(r4NativeLogSessionLines(form.value)); got != 1 {
		t.Errorf("the id alone selected %d lines, want only the one that names it as it stands", got)
	}
}

func r4NativeFormTriple(t *testing.T, raw bool, form r4NativeIdentifierForm, caseID string, w, b *r4Observation, head r4Observation, wb, bh r4ComparisonConfig) {
	t.Helper()
	if !r4NativeHoldsLoneCR(form.value) {
		bh.Permitted = nil
		for name, cfg := range bh.AnswerConfigs {
			cfg.R4Permissions = nil
			bh.AnswerConfigs[name] = cfg
		}
	}
	left := w
	if b != nil {
		if w != nil {
			r4BindWindows(&wb, *w, *b)
		}
		left = b
	}
	if left != nil {
		r4BindWindows(&bh, *left, head)
	}
	r4NativeAssertHead(t, raw, caseID+"/"+form.name, w, b, head, wb, bh)
}

func r4NativeAssertHead(t *testing.T, raw bool, caseID string, w, b *r4Observation, h r4Observation, wToB, bToH r4ComparisonConfig) {
	t.Helper()
	if !raw {
		r4NativeAssertCompareTriple(t, caseID, w, b, h, wToB, bToH)
		return
	}
	if b == nil {
		t.Fatalf("%s: the rehearsal holds the head to B, which the case did not observe", caseID)
	}
	r4AssertRaw(t, caseID, *b, h, bToH)
}

func r4NativeAssertHeadWitnessed(t *testing.T, raw bool, caseID string, w, b *r4Observation, h r4Observation, wToB, bToH r4ComparisonConfig) {
	t.Helper()
	if !raw {
		r4NativeAssertCompareTripleWitnessed(t, caseID, w, b, h, wToB, bToH)
		return
	}
	if b == nil {
		t.Fatalf("%s: the rehearsal holds the head to B, which the case did not observe", caseID)
	}
	r4AssertRawWitnessed(t, caseID, *b, h, bToH)
}

func r4NativeRequireRawText(t *testing.T, what, rule, b, head string, words ...string) {
	t.Helper()
	for _, word := range append([]string{"\r"}, words...) {
		if bN, hN := strings.Count(b, word), strings.Count(head, word); bN != hN {
			t.Errorf("%s: kept protection (R4 rule %s): B's text holds %q %d times and the rehearsal head's %d (B %s; head %s)",
				what, rule, word, bN, hN, r4PreparedShape(b), r4PreparedShape(head))
		}
	}
}

func r4NativeRequireRawError(t *testing.T, what, rule string, b, head []byte) {
	t.Helper()
	_, bErr := r4NativeJSONErrorField(t, b)
	_, hErr := r4NativeJSONErrorField(t, head)
	r4RequireRaw(t, what, rule, bErr, hErr)
}

type r4NativeShown struct {
	body   []byte
	header http.Header
	lines  []string
}

func r4NativeAssertShown(t *testing.T, raw bool, caseID, rule string, b, head r4NativeShown, tokens []identifierSideTokenPair, exceptions []identifierStructuredException) {
	t.Helper()
	if !raw {
		r4NativeAssertNoLeakOnH(t, caseID, head.body, head.header, head.lines, tokens, exceptions)
		return
	}
	bFound := r4NativeShownTokens(caseID, b, tokens, exceptions)
	hFound := r4NativeShownTokens(caseID, head, tokens, exceptions)
	t.Logf("%s: rehearsal leak scan: B's output shows a token at %d places, the head's at %d", caseID, len(bFound), len(hFound))
	for _, place := range sortedMapKeys(bFound, hFound) {
		switch {
		case !hFound[place]:
			t.Errorf("%s: kept protection (R4 rule %s): B's output shows %s and the rehearsal head's does not", caseID, rule, place)
		case !bFound[place]:
			t.Errorf("%s: the rehearsal head's output shows %s where B's does not", caseID, place)
		}
	}
}

func r4NativeShownTokens(caseID string, shown r4NativeShown, tokens []identifierSideTokenPair, exceptions []identifierStructuredException) map[string]bool {
	out := map[string]bool{}
	for _, f := range scanIdentifierLeaks(shown.body, shown.header, shown.lines, identifierLeakScanConfig{CaseID: caseID, Tokens: tokens, StructuredExceptions: exceptions}) {
		location := f.Location
		if rest, ok := strings.CutPrefix(location, "line["); ok {
			if _, attr, found := strings.Cut(rest, "]"); found {
				location = "line[*]" + attr
			}
		}
		out[strings.Join([]string{f.Surface, f.FieldID, location, f.Layer, f.TokenSide}, " ")] = true
	}
	return out
}

type r4NativeLogSelect struct {
	process, msg, attr string
	values             []string
}

func r4NativeListenerLog(msg, attr string, values ...string) r4NativeLogSelect {
	return r4NativeLogSelect{process: "listener", msg: msg, attr: attr, values: values}
}

func r4NativeDispatchLog(msg, attr string, values ...string) r4NativeLogSelect {
	return r4NativeLogSelect{process: "dispatch", msg: msg, attr: attr, values: values}
}

func (sel r4NativeLogSelect) stream() string { return sel.process + "|" + sel.msg }

func (sel r4NativeLogSelect) of(lines []r4LogEntry) []r4LogEntry {
	var out []r4LogEntry
	for _, line := range lines {
		msg, _ := line.Attrs["msg"].(string)
		value, _ := line.Attrs[sel.attr].(string)
		if msg == sel.msg && slices.Contains(sel.values, value) {
			out = append(out, line)
		}
	}
	return out
}

const (
	r4NativeLogUnboundRead   = "registry read an interest record that is no row of its key"
	r4NativeLogUndecodedRead = "registry read an interest record it cannot decode"
	r4NativeLogWatcherEvict  = "registry watcher evicted malformed value"
)

const (
	r4NativeLogSend    = "listener send"
	r4NativeLogPublish = "listener publish"
)

const r4NativeLogHolderWait = "dispatch outbox: event waits for its role's holder"

func r4NativeLogInterestLines(keys ...string) []r4NativeLogSelect {
	return []r4NativeLogSelect{
		r4NativeListenerLog(r4NativeLogWatcherEvict, "key", keys...),
		r4NativeListenerLog(r4NativeLogUnboundRead, "session_id", keys...),
		r4NativeListenerLog(r4NativeLogUndecodedRead, "session_id", keys...),
	}
}

func r4NativeLogSessionLines(sids ...string) []r4NativeLogSelect {
	return append(r4NativeLogInterestLines(sids...), r4NativeListenerLog(r4NativeLogSend, "target_session", sids...))
}

func r4NativeLogRoleLines(role string) []r4NativeLogSelect {
	return []r4NativeLogSelect{
		r4NativeListenerLog(r4NativeLogSend, "role", role),
		r4NativeListenerLog(r4NativeLogPublish, "topic", "notifications.role."+role),
	}
}

type r4NativeLogMark struct {
	stack              *identifierRoleStack
	listener, dispatch int
	start              time.Time
}

func r4NativeLogMarkOf(s *identifierRoleStack) r4NativeLogMark {
	return r4NativeLogMark{
		stack: s, listener: s.Listener.Output.Len(), dispatch: s.Process.Output.Len(),
		start: time.Now().UTC().Add(-identifierWindowMargin),
	}
}

func (m r4NativeLogMark) since(process string) []r4LogEntry {
	out, from := m.stack.Process.Output.String(), m.dispatch
	if process == "listener" {
		out, from = m.stack.Listener.Output.String(), m.listener
	}
	return parseR4LogEntries(strings.Split(out[from:], "\n"), identifierTimeWindow{})
}

func (m r4NativeLogMark) dispatchLines() []string {
	return strings.Split(m.stack.Process.Output.String()[m.dispatch:], "\n")
}

var r4NativeLogSentinels atomic.Int64

type r4NativeLogs struct {
	role, machine string
	streams       map[string][]r4LogEntry
	window        identifierTimeWindow
	revisions     map[string]string
	events        map[string]string
}

func (m r4NativeLogMark) collect(t *testing.T, awaits []r4NativeLogSelect, selects ...r4NativeLogSelect) r4NativeLogs {
	t.Helper()
	s := m.stack
	deadline := time.Now().Add(10 * time.Second)
	for _, await := range awaits {
		testwait.Until(t, fmt.Sprintf("%s %s line %q, or ten seconds in all to pass", s.Role, await.process, await.msg), func() (int, bool) {
			lines := len(await.of(m.since(await.process)))
			return lines, lines > 0 || !time.Now().Before(deadline)
		})
	}
	sentinel := fmt.Sprintf("r4-log-sentinel-%d", r4NativeLogSentinels.Add(1))
	if ans := r4NativeListenerCall(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/send"), idRefListenerAPIToken,
		map[string]any{"target_session": sentinel}); ans.status != http.StatusBadRequest {
		t.Fatalf("%s listener sentinel send status=%d, want 400", s.Role, ans.status)
	}
	r4NativeWaitUntil(t, 10*time.Second, s.Role+" listener logs its sentinel send", func() bool {
		return len(r4NativeListenerLog(r4NativeLogSend, "target_session", sentinel).of(m.since("listener"))) > 0
	})
	logs := r4NativeLogs{
		role: s.Role, machine: "idref-" + strings.ToLower(s.Role), streams: map[string][]r4LogEntry{},
		window:    identifierTimeWindow{Start: m.start, End: time.Now().UTC().Add(identifierWindowMargin)},
		revisions: map[string]string{}, events: map[string]string{},
	}
	read := map[string][]r4LogEntry{}
	for _, sel := range selects {
		if _, ok := read[sel.process]; !ok {
			read[sel.process] = m.since(sel.process)
		}
		for _, line := range sel.of(read[sel.process]) {
			line.Window = logs.window
			logs.streams[sel.stream()] = append(logs.streams[sel.stream()], line)
		}
	}
	return logs
}

func (l r4NativeLogs) readRevisions(t *testing.T, s *identifierRoleStack, keys ...string) {
	t.Helper()
	kv := r4NativeOpenKV(t, s.Probes.NATSJetStream, "envoy_interests")
	for _, key := range keys {
		entry, err := kv.Get(key)
		if err != nil {
			t.Fatalf("%s read interest record %s revision: %v", s.Role, key, err)
		}
		l.revisions[key] = strconv.FormatUint(entry.Revision(), 10)
	}
}

func r4NativeLogPermits(b r4NativeLogs, ruleID, slot string, kind r4TransformKind) []r4PermittedTransform {
	return r4NativeLogAttrPermits(b, ruleID, slot, kind, "error")
}

func r4NativeLogsLeft(w, b *r4NativeLogs) r4NativeLogs {
	if b != nil {
		return *b
	}
	if w != nil {
		return *w
	}
	return r4NativeLogs{}
}

func r4NativeLogAttrPermits(b r4NativeLogs, ruleID, slot string, kind r4TransformKind, attr string) []r4PermittedTransform {
	var out []r4PermittedTransform
	for _, stream := range slices.Sorted(maps.Keys(b.streams)) {
		for index, line := range b.streams[stream] {
			value, _ := line.Attrs[attr].(string)
			quoted := !strings.Contains(value, slot) && strings.Contains(value, strconv.Quote(slot))
			if strings.Contains(value, slot) || quoted {
				out = append(out, r4PermittedTransform{
					RuleID: ruleID, Location: r4LogLocation(stream, index, attr), Kind: kind, Slot: slot, Quoted: quoted,
				})
			}
		}
	}
	return out
}

func r4NativeLogConfig(t *testing.T, left, right r4NativeLogs) r4ComparisonConfig {
	t.Helper()
	binder := newIdentifierIDBinder()
	cfg := r4ComparisonConfig{
		IDBinder: binder, LogIDAttrs: map[string]string{},
		LogTimestampAttrs: map[string]identifierTimestampBinding{},
		LogRunScopedAttrs: map[string]func(string, string) error{},
	}
	for _, source := range []struct {
		name        string
		left, right map[string]string
	}{{"envoy_interests revision", left.revisions, right.revisions}, {"events.id", left.events, right.events}} {
		for _, key := range slices.Sorted(maps.Keys(source.left)) {
			if r, ok := source.right[key]; ok {
				if err := binder.BindPair(source.left[key], r, source.name+" of "+key); err != nil {
					t.Errorf("bind %s of %s: %v", source.name, key, err)
				}
			}
		}
	}
	machine := func(l, r string) error {
		if l != left.machine || r != right.machine {
			return fmt.Errorf("machine_id left=%q right=%q, want each side's own listener's %q and %q", l, r, left.machine, right.machine)
		}
		return nil
	}
	generated := func(attr string) func(string, string) error {
		return func(l, r string) error {
			if l == "" && r == "" && attr == "event_id" {
				return nil
			}
			if !r4NativeLogNewID(l) || !r4NativeLogNewID(r) {
				return fmt.Errorf("%s left=%q right=%q is not an id.New on both sides", attr, l, r)
			}
			return binder.BindPair(l, r, "listener request "+attr)
		}
	}
	for _, stream := range sortedMapKeys(left.streams, right.streams) {
		cfg.LogTimestampAttrs[stream+".time"] = identifierTimestampBinding{}
		if !strings.HasPrefix(stream, "listener|") {
			cfg.LogIDAttrs[stream+".event_id"] = "events.id"
			continue
		}
		cfg.LogTimestampAttrs[stream+".ts"] = identifierTimestampBinding{}
		cfg.LogRunScopedAttrs[stream+".machine_id"] = machine
		cfg.LogRunScopedAttrs[stream+".peer"] = r4APIHostLoopbackPeerAttr
		cfg.LogRunScopedAttrs[stream+".request_id"] = generated("request_id")
		cfg.LogRunScopedAttrs[stream+".event_id"] = generated("event_id")
		cfg.LogIDAttrs[stream+".revision"] = "envoy_interests revision"
	}
	return cfg
}

func r4NativeLogNewID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for _, c := range []byte(value) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func r4NativeLogCompare(t *testing.T, raw bool, caseID string, w, b *r4NativeLogs, h r4NativeLogs, bToH []r4PermittedTransform) {
	t.Helper()
	left := r4NativeLogsLeft(w, b)
	headCfg := r4NativeLogConfig(t, left, h)
	headCfg.Permitted = bToH
	if b == nil {
		var wObs *r4Observation
		if w != nil {
			o := w.observation()
			wObs = &o
		}
		r4NativeAssertHead(t, raw, caseID+"/logs", wObs, nil, h.observation(), r4ComparisonConfig{}, headCfg)
		if w != nil {
			r4NativeLogControls(t, caseID+"/logs", compareWToH, *w, h, bToH)
		}
		r4NativeLogNoteListenerLoneCR(t, caseID+"/logs", h)
		return
	}
	var wObs *r4Observation
	var wToB r4ComparisonConfig
	if w != nil {
		o := w.observation()
		wObs, wToB = &o, r4NativeLogConfig(t, *w, *b)
	}
	bObs := b.observation()
	r4NativeAssertHead(t, raw, caseID+"/logs", wObs, &bObs, h.observation(), wToB, headCfg)
	controls := bToH
	if raw {
		controls = nil
	}
	r4NativeLogControls(t, caseID+"/logs", compareBToH, *b, h, controls)
	r4NativeLogNoteListenerLoneCR(t, caseID+"/logs", h)
}

func r4NativeLogNoteListenerLoneCR(t *testing.T, caseID string, h r4NativeLogs) {
	t.Helper()
	for _, stream := range slices.Sorted(maps.Keys(h.streams)) {
		if !strings.HasPrefix(stream, "listener|") {
			continue
		}
		for index, line := range h.streams[stream] {
			for _, attr := range slices.Sorted(maps.Keys(line.Attrs)) {
				if value, ok := line.Attrs[attr].(string); ok && r4NativeHoldsLoneCR(value) {
					t.Logf("r4-log-note case=%s observed: H %s[%d].%s holds a lone carriage return (sha256=%s len=%d); the listener's own line is outside the H checks and is compared with B exactly",
						caseID, stream, index, attr, sha256HexString(value)[:16], len(value))
				}
			}
		}
	}
}

func (l r4NativeLogs) observation() r4Observation {
	return r4Observation{Role: l.role, Logs: l.streams, Window: l.window}
}

func (l r4NativeLogs) clone() r4NativeLogs {
	c := l
	c.streams = make(map[string][]r4LogEntry, len(l.streams))
	for stream, lines := range l.streams {
		copied := make([]r4LogEntry, len(lines))
		for index, line := range lines {
			copied[index] = r4LogEntry{Attrs: maps.Clone(line.Attrs), Window: line.Window}
		}
		c.streams[stream] = copied
	}
	c.revisions, c.events = maps.Clone(l.revisions), maps.Clone(l.events)
	return c
}

func r4NativeLogControls(t *testing.T, caseID string, mode identifierComparisonMode, b, h r4NativeLogs, bToH []r4PermittedTransform) {
	t.Helper()
	rejects := func(what string, mb, mh r4NativeLogs) {
		t.Helper()
		cfg := r4NativeLogConfig(t, mb, mh)
		cfg.Permitted = bToH
		cfg.Mode, cfg.Control = mode, true
		if compareR4Observations(mb.observation(), mh.observation(), cfg).Equal {
			t.Errorf("%s log comparator control failed: %s was not rejected", caseID, what)
		}
	}
	streams := slices.Sorted(maps.Keys(h.streams))
	carries := func(attr string) bool {
		for _, lines := range h.streams {
			for _, line := range lines {
				if _, ok := line.Attrs[attr]; ok {
					return true
				}
			}
		}
		return false
	}
	controls := 0
	for _, stream := range streams {
		lines := h.streams[stream]
		if len(lines) == 0 {
			continue
		}
		mh := h.clone()
		msg, _ := mh.streams[stream][0].Attrs["msg"].(string)
		mh.streams[stream][0].Attrs["msg"] = msg + "x"
		rejects("one byte appended to "+stream+"[0].msg", b, mh)
		mh = h.clone()
		mh.streams[stream] = mh.streams[stream][:len(lines)-1]
		rejects("the last line of "+stream+" dropped", b, mh)
		controls += 2
	}
	if controls == 0 {
		t.Logf("r4-log-controls case=%s none: H logged no line the case selects", caseID)
		return
	}
	other := func(own, theirs string) string {
		if own != theirs {
			return theirs
		}
		return theirs + "0"
	}
	swapped := func(own, theirs map[string]string) map[string]string {
		out := map[string]string{}
		for key, value := range own {
			out[key] = other(value, theirs[key])
		}
		return out
	}
	if carries("machine_id") {
		mb, mh := b.clone(), h.clone()
		mb.machine, mh.machine = other(b.machine, h.machine), other(h.machine, b.machine)
		rejects("each side's machine_id bound to the other side's listener", mb, mh)
		controls++
	}
	if carries("revision") && len(h.revisions) > 0 {
		mb, mh := b.clone(), h.clone()
		mb.revisions, mh.revisions = swapped(b.revisions, h.revisions), swapped(h.revisions, b.revisions)
		rejects("each side's revision bound to the other side's bucket record", mb, mh)
		controls++
	}
	if carries("event_id") && len(h.events) > 0 {
		mb, mh := b.clone(), h.clone()
		mb.events, mh.events = swapped(b.events, h.events), swapped(h.events, b.events)
		rejects("each side's event_id bound to the other side's events row", mb, mh)
		controls++
	}
	permitted := map[string]bool{}
	for _, perm := range bToH {
		if perm.Location.Kind != r4LocLogAttribute {
			continue
		}
		loc := perm.Location
		permitted[loc.canonicalPath()] = true
		bLines, hLines := b.streams[loc.LogStream], h.streams[loc.LogStream]
		if loc.LogIndex >= len(bLines) || loc.LogIndex >= len(hLines) {
			continue
		}
		bValue, ok := bLines[loc.LogIndex].Attrs[loc.Attribute]
		if !ok {
			continue
		}
		mh := h.clone()
		mh.streams[loc.LogStream][loc.LogIndex].Attrs[loc.Attribute] = bValue
		rejects("H's "+loc.canonicalPath()+" set to B's under "+perm.RuleID, b, mh)
		controls++
	}
	for _, stream := range streams {
		for index, line := range h.streams[stream] {
			for _, attr := range slices.Sorted(maps.Keys(line.Attrs)) {
				value, ok := line.Attrs[attr].(string)
				if !ok || !r4NativeHoldsLoneCR(value) || permitted[r4LogLocation(stream, index, attr).canonicalPath()] {
					continue
				}
				mh := h.clone()
				mh.streams[stream][index].Attrs[attr] = r4NativeLoneCRLineFeeds(value)
				rejects(fmt.Sprintf("the lone CR of unpermitted %s[%d].%s converted to LF", stream, index, attr), b, mh)
				controls++
			}
		}
	}
	t.Logf("r4-log-controls case=%s controls=%d", caseID, controls)
}

func r4NativeResetRoleFixtures(t *testing.T, js natsgo.JetStreamContext, role string) {
	t.Helper()
	if err := r4NativeOpenKV(t, js, "envoy_roles").Purge(role); err != nil && !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("purge role claim %s: %v", role, err)
	}
	for _, subject := range []string{bus.KeptRoleSubject(role), bus.KeptRoleCursorSubject(role), bus.LegionWakeTopic} {
		if err := js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
			t.Fatalf("purge role fixture subject %s: %v", subject, err)
		}
		if _, err := js.GetLastMsg(bus.Stream, subject); !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatalf("role fixture subject %s still holds a message after reset: %v", subject, err)
		}
	}
}

func r4NativeRoleClaimRevision(t *testing.T, js natsgo.JetStreamContext, role string) string {
	t.Helper()
	entry, err := r4NativeOpenKV(t, js, "envoy_roles").Get(role)
	if err != nil {
		t.Fatalf("read role claim %s revision: %v", role, err)
	}
	return strconv.FormatUint(entry.Revision(), 10)
}

func r4NativeBindClaimRevision(t *testing.T, cfg *r4ComparisonConfig, left, right string, answers ...string) {
	t.Helper()
	r4NativeBindClaimMember(t, cfg, "$.claim_revision", "envoy_roles revision", left, right, answers...)
}

func r4NativeRoleClaimRecord(t *testing.T, js natsgo.JetStreamContext, role string) identifierWToBRoleClaim {
	t.Helper()
	entry, err := r4NativeOpenKV(t, js, "envoy_roles").Get(role)
	if err != nil {
		t.Fatalf("read role claim %s: %v", role, err)
	}
	claim, err := identifierRoleClaimOf(entry.Value())
	if err != nil {
		t.Fatalf("decode role claim %s: %v", role, err)
	}
	return claim
}

func r4NativeBindClaimedAt(t *testing.T, cfg *r4ComparisonConfig, left, right identifierWToBRoleClaim, answers ...string) {
	t.Helper()
	r4NativeBindClaimMember(t, cfg, "$.claimed_at", "envoy_roles claimed_at", strconv.FormatInt(left.ClaimedAt, 10), strconv.FormatInt(right.ClaimedAt, 10), answers...)
}

func r4NativeBindClaimMember(t *testing.T, cfg *r4ComparisonConfig, path, kind, left, right string, answers ...string) {
	t.Helper()
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	if err := cfg.IDBinder.BindPair(left, right, kind); err != nil {
		t.Fatalf("bind %s: %v", kind, err)
	}
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	for _, name := range answers {
		answer := cfg.AnswerConfigs[name]
		if answer.IDPaths == nil {
			answer.IDPaths = map[string]string{}
		}
		answer.IDPaths[path] = kind
		cfg.AnswerConfigs[name] = answer
	}
}

func r4NativeWithRoleClaims(cfg r4ComparisonConfig, right identifierWToBRoleClaim, answers ...string) r4ComparisonConfig {
	return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
		c.Fixture.RoleClaims = maps.Clone(c.Fixture.RoleClaims)
		if c.Fixture.RoleClaims == nil {
			c.Fixture.RoleClaims = map[string]identifierWToBRoleClaim{}
		}
		for _, name := range answers {
			c.Fixture.RoleClaims[name] = right
		}
	})
}

// TestR4NativeClaimMembersBindEachSidesRecord holds the B-to-H bindings of a role answer's claim
// members to each side's own record: a lapsed holder's 404 whose claimed_at is each side's record's
// (r4NativeBindClaimedAt) and a granted claim whose holder_epoch is each side's
// (r4NativeBindClaimMember) compare equal; the same answers unbound, or bound to a record holding
// other values, differ at each member.
func TestR4NativeClaimMembersBindEachSidesRecord(t *testing.T) {
	t.Parallel()
	answer := func(status int, body string) identifierObservedAnswer {
		return identifierObservedAnswer{Method: http.MethodGet, Status: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(body + "\n")}
	}
	observe := func(role string, claim identifierWToBRoleClaim) r4Observation {
		return r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{
			"role_get":   answer(http.StatusNotFound, `{"error":"lapsed","holder":"ses-h","claim_revision":7,"claimed_at":`+strconv.FormatInt(claim.ClaimedAt, 10)+`}`),
			"role:clean": answer(http.StatusOK, `{"session_id":"ses-a","holder_epoch":`+strconv.FormatUint(claim.HolderEpoch, 10)+`}`),
		}}
	}
	bClaim := identifierWToBRoleClaim{ClaimedAt: 1766491200123, HolderEpoch: 1766491200123456}
	hClaim := identifierWToBRoleClaim{ClaimedAt: 1766491260456, HolderEpoch: 1766491260456789}
	b, h := observe("B", bClaim), observe("H", hClaim)
	bound := func(left, right identifierWToBRoleClaim) r4ComparisonConfig {
		cfg := r4ComparisonConfig{Mode: compareBToH}
		r4NativeBindClaimedAt(t, &cfg, left, right, "role_get")
		r4NativeBindClaimMember(t, &cfg, "$.holder_epoch", "envoy_roles holder_epoch",
			strconv.FormatUint(left.HolderEpoch, 10), strconv.FormatUint(right.HolderEpoch, 10), "role:clean")
		return cfg
	}
	if res := compareR4ObservationsUnrecorded(b, h, bound(bClaim, hClaim)); !res.Equal {
		t.Fatalf("each side's own record must bind its members: %v", res.Differences)
	}
	other := identifierWToBRoleClaim{ClaimedAt: hClaim.ClaimedAt + 1, HolderEpoch: hClaim.HolderEpoch + 1}
	for name, cfg := range map[string]r4ComparisonConfig{"unbound": {Mode: compareBToH}, "another record": bound(bClaim, other)} {
		res := compareR4ObservationsUnrecorded(b, h, cfg)
		for _, member := range []string{"claimed_at", "holder_epoch"} {
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, member) }) {
				t.Errorf("%s: the comparison must fail at %s: equal=%t %v", name, member, res.Equal, res.Differences)
			}
		}
	}
}

func r4NativeCutListenerNATS(t *testing.T, s *identifierRoleStack, proxy *testnats.Proxy) {
	t.Helper()
	r4PreparedPoll(t, s.Role+" listener deciding every message before its bus is cut", r4WindowSettleBound, func() (string, bool) {
		pending, err := r4NativeCopiesUndecided(context.Background(), s)
		if err != nil {
			t.Fatalf("%s: read what its listener owes before the cut: %v", s.Role, err)
		}
		return pending, pending == ""
	})
	const line = "envoy nats disconnected"
	before := strings.Count(s.Listener.Output.String(), line)
	proxy.Cut()
	r4NativeWaitUntil(t, 10*time.Second, "listener logs its bus disconnect after the cut", func() bool {
		return strings.Count(s.Listener.Output.String(), line) > before
	})
}

const r4NativeListenerReconnectBound = time.Second + 100*time.Millisecond + 5*time.Second

type r4NativeListenerBusLines struct {
	disconnects int
	down, back  []string
}

func r4NativeListenerReconnects(lines []string) r4NativeListenerBusLines {
	const disconnected, reconnected = "envoy nats disconnected", "envoy nats reconnected"
	disconnects, reconnects := map[string]int{}, map[string]int{}
	var out r4NativeListenerBusLines
	for _, line := range lines {
		for _, msg := range []string{disconnected, reconnected} {
			_, attrs, found := strings.Cut(line, " INFO "+msg+" ")
			if !found {
				continue
			}
			name := parseSlogTextLine(attrs)["name"]
			if msg == disconnected {
				disconnects[name]++
				out.disconnects++
			} else {
				reconnects[name]++
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(disconnects)) {
		counted := fmt.Sprintf("%s(disconnected=%d reconnected=%d)", name, disconnects[name], reconnects[name])
		if reconnects[name] < disconnects[name] {
			out.down = append(out.down, counted)
		} else {
			out.back = append(out.back, counted)
		}
	}
	return out
}

func r4NativeRestoreListenerBus(t *testing.T, s *identifierRoleStack, proxy *identifierNATSProxy, client *http.Client, mark int, role string, mask func(string) string) int {
	t.Helper()
	closed := proxy.Restore()
	if closed == 0 {
		t.Logf("r4-listener-reconnect: stack=%s closed=0, so no client reconnects", s.Role)
		return s.Listener.Output.Len()
	}
	start := time.Now()
	var seen r4NativeListenerBusLines
	if !testwait.UntilPolling(t, 50*time.Millisecond, s.Role+" listener's bus clients reconnect", func() (bool, bool) {
		seen = r4NativeListenerReconnects(strings.Split(s.Listener.Output.String()[mark:], "\n"))
		back := seen.disconnects >= closed && len(seen.down) == 0
		return back, back || time.Since(start) >= r4NativeListenerReconnectBound
	}) {
		t.Fatalf("%s: within %s of the restore of its bus, which a cut had closed %d of its listener's connections at, the listener logged %d disconnects and no reconnect of [%s] (back: [%s])",
			s.Role, r4NativeListenerReconnectBound, closed, seen.disconnects, strings.Join(seen.down, " "), strings.Join(seen.back, " "))
	}
	took := time.Since(start).Round(time.Millisecond)
	ans := r4NativeListenerCall(t, client, http.MethodGet, s.Listener.url("/v1/roles/"+role), idRefListenerAPIToken, nil)
	_, errText := r4NativeJSONErrorField(t, ans.body)
	t.Logf("r4-listener-reconnect: stack=%s closed=%d disconnects=%d back=[%s] took=%s role_read=%d", s.Role, closed, seen.disconnects, strings.Join(seen.back, " "), took, ans.status)
	if ans.status != http.StatusNotFound && ans.status != http.StatusOK {
		t.Fatalf("%s: with each bus client reconnected, the listener's read of role %s answered status=%d error_sha=%s text=%s, not from its bus",
			s.Role, role, ans.status, sha256HexString(errText)[:12], mask(errText))
	}
	return s.Listener.Output.Len()
}

// TestR4NativeListenerReconnectsNamesEachClientStillDown holds the read of a listener's bus lines
// after a cut, in the form the bus writes them, to its clients by name: a client that logged a
// disconnect and no reconnect is down, named with its counts, while one that logged both is back;
// a failed reconnect attempt, a client that only connected, and a listener line of its own are
// neither; and two disconnects of one name need two reconnects. B's listener in
// reply-role-holder/lf of run 20261221T134838Z-5aa6d6b2ba06-7a3d logged its three clients'
// disconnects and one failed attempt each, and no reconnect.
func TestR4NativeListenerReconnectsNamesEachClientStillDown(t *testing.T) {
	t.Parallel()
	const lane, consumers, listener = "envoy-role-lane legion@B", "envoy-session-consumers legion@B", "envoy-listener pod legion@B"
	down := func(name string) string {
		return `2026/12/21 15:46:19 INFO envoy nats disconnected name="` + name + `" error=EOF`
	}
	failed := func(name string) string {
		return `2026/12/21 15:46:20 WARN envoy nats reconnect attempt failed name="` + name + `" servers=1 error=EOF`
	}
	back := func(name string) string {
		return `2026/12/21 15:46:21 INFO envoy nats reconnected name="` + name + `" server="1 of 1"`
	}
	connected := `2026/12/21 15:46:00 INFO envoy nats connected name="` + lane + `" server="1 of 1"`
	own := `{"time":"2026-12-21T15:46:19.1Z","level":"INFO","msg":"envoy nats disconnected","name":"` + lane + `"}`
	counted := func(name string, d, r int) string {
		return fmt.Sprintf("%s(disconnected=%d reconnected=%d)", name, d, r)
	}
	for _, c := range []struct {
		name        string
		lines       []string
		disconnects int
		down, back  []string
	}{
		{"nothing logged", nil, 0, nil, nil},
		{"a client that only connected, and the listener's own line", []string{connected, own}, 0, nil, nil},
		{"the run's three clients, each down after a failed attempt", []string{down(lane), down(consumers), down(listener), failed(listener), failed(consumers), failed(lane)}, 3,
			[]string{counted(listener, 1, 0), counted(lane, 1, 0), counted(consumers, 1, 0)}, nil},
		{"one client down beside two back", []string{down(lane), down(consumers), down(listener), failed(lane), back(lane), back(listener)}, 3,
			[]string{counted(consumers, 1, 0)}, []string{counted(listener, 1, 1), counted(lane, 1, 1)}},
		{"two disconnects of one name and one reconnect", []string{down(lane), back(lane), down(lane)}, 2, []string{counted(lane, 2, 1)}, nil},
	} {
		got := r4NativeListenerReconnects(c.lines)
		if got.disconnects != c.disconnects || !slices.Equal(got.down, c.down) || !slices.Equal(got.back, c.back) {
			t.Errorf("%s: disconnects=%d down=%q back=%q, want %d, %q and %q", c.name, got.disconnects, got.down, got.back, c.disconnects, c.down, c.back)
		}
	}
}

func r4NativeEventsHighWater(t *testing.T, s *identifierRoleStack) int64 {
	t.Helper()
	var id int64
	if err := s.Pool.QueryRow(context.Background(), `SELECT coalesce(max(id), 0) FROM events`).Scan(&id); err != nil {
		t.Fatalf("%s read events high water: %v", s.Role, err)
	}
	return id
}

func r4NativeEventSubjects(t *testing.T, s *identifierRoleStack, after, through int64) ([]int64, map[int64][]string) {
	t.Helper()
	var ids []int64
	subjects := map[int64][]string{}
	r4NativeWaitUntil(t, 10*time.Second, s.Role+" outbox publishes the write's events", func() bool {
		rows, err := s.Pool.Query(context.Background(), `SELECT id, published_destinations FROM events WHERE id > $1 AND id <= $2 ORDER BY id`, after, through)
		if err != nil {
			t.Fatalf("%s read the write's events: %v", s.Role, err)
		}
		defer rows.Close()
		ids, subjects = nil, map[int64][]string{}
		published := true
		for rows.Next() {
			var id int64
			var destinations []string
			if err := rows.Scan(&id, &destinations); err != nil {
				t.Fatalf("%s scan the write's event: %v", s.Role, err)
			}
			ids = append(ids, id)
			published = published && len(destinations) > 0
			for _, subject := range destinations {
				if strings.HasPrefix(subject, "notifications.dispatch.") {
					subjects[id] = append(subjects[id], subject)
				}
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s read the write's events: %v", s.Role, err)
		}
		return published
	})
	return ids, subjects
}

func r4NativeSendRouted(t *testing.T, s *identifierRoleStack, req identifierBuiltRequest, pattern string) (httpAnswer, identifierObservedAnswer, []string) {
	t.Helper()
	ans, observed, lines := r4NativeSendObserved(t, s, req)
	observed.Sent = s.sentRequest(req, pattern)
	return ans, observed, lines
}

func r4NativeObservedSend(t *testing.T, s *identifierRoleStack, req identifierBuiltRequest) (httpAnswer, identifierObservedAnswer, []string) {
	t.Helper()
	ans, te, win, logs, clocks := s.sendBuiltWitnessed(t, req)
	observed, err := r4NativeObservedOf(s, req, ans, te, win, clocks)
	if err != nil {
		t.Fatal(err)
	}
	return ans, observed, logs
}

func r4NativeObservedOf(s *identifierRoleStack, req identifierBuiltRequest, ans httpAnswer, te []string, win identifierTimeWindow, clocks map[string]identifierClockValue) (identifierObservedAnswer, error) {
	observed := r4NativeObservedFromAnswer(req.Method, ans, te, win, s.Health.Commit)
	observed.Clocks, observed.BuiltCommit = clocks, s.Input.DispatchCommit
	observed.Sent = s.sentRequest(req, famReplayPattern(req.Method, req.Path, actorRowLoadInventory()))
	if observed.Sent == nil {
		return observed, fmt.Errorf("the observed answer to %s %s holds no request, so the compatibility list cannot choose its entries", req.Method, req.Path)
	}
	return observed, nil
}

// TestIdentifierR4NativeObservedAnswerHoldsItsRequest holds an observed native answer to the
// request it answered, on its route's pattern: an answer whose request is missing fails, naming
// the request.
func TestIdentifierR4NativeObservedAnswerHoldsItsRequest(t *testing.T) {
	t.Parallel()
	s := &identifierRoleStack{Process: &dispatchProcess{port: 1}}
	req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues/IDRF-1/messages", Body: `{"body":"x"}`}
	observed, err := r4NativeObservedOf(s, req, httpAnswer{status: http.StatusCreated, body: []byte(`{}`)}, nil, identifierTimeWindow{}, nil)
	if err != nil {
		t.Fatalf("an observed answer must hold its request: %v", err)
	}
	want := identifierSentRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/messages", Path: req.Path, ContentType: "application/json", Body: []byte(req.Body)}
	if got := *observed.Sent; got.Method != want.Method || got.Pattern != want.Pattern || got.Path != want.Path || got.ContentType != want.ContentType || !bytes.Equal(got.Body, want.Body) {
		t.Errorf("the observed answer holds %+v, want %+v", got, want)
	}
	if _, err := r4NativeObservedOf(s, identifierBuiltRequest{Method: http.MethodGet, Path: "/%zz"}, httpAnswer{status: http.StatusOK}, nil, identifierTimeWindow{}, nil); err == nil || !strings.Contains(err.Error(), "GET /%zz") {
		t.Errorf("an observed answer whose request cannot be recorded must fail naming it: %v", err)
	}
}

func r4NativeObserveWindowAnswer(obs *r4Observation, name string, observed identifierObservedAnswer, delta *identifierRequestEffectDelta) {
	if obs.Answers == nil {
		obs.Answers = map[string]identifierObservedAnswer{}
	}
	obs.Answers["window:"+name] = observed
	r4ObserveWindow(obs, "window:"+name, delta)
}

func r4NativeSetupSend(t *testing.T, s *identifierRoleStack, name string, want int, req identifierBuiltRequest) (httpAnswer, identifierObservedAnswer) {
	t.Helper()
	ans, observed, _ := r4NativeSendRouted(t, s, req, famReplayPattern(req.Method, req.Path, actorRowLoadInventory()))
	if err := r4NativeSetupStatus(s.Role, name, ans.status, want); err != nil {
		t.Fatal(err)
	}
	return ans, observed
}

func r4NativeSetupStatus(role, name string, got, want int) error {
	if got != want {
		return fmt.Errorf("%s setup %s answered status %d, want %d", role, name, got, want)
	}
	return nil
}

// TestIdentifierR4NativeSetupOfAnotherStatusFailsByName holds a case's setup step to the status
// the case expects of it: a step that answers another status fails, naming the step.
func TestIdentifierR4NativeSetupOfAnotherStatusFailsByName(t *testing.T) {
	t.Parallel()
	if err := r4NativeSetupStatus("H", "seed send-target message", http.StatusCreated, http.StatusCreated); err != nil {
		t.Fatalf("a setup step of the expected status failed: %v", err)
	}
	err := r4NativeSetupStatus("H", "seed send-target message", http.StatusServiceUnavailable, http.StatusCreated)
	if err == nil || !strings.Contains(err.Error(), "seed send-target message") || !strings.Contains(err.Error(), "503") {
		t.Errorf("a setup step of another status did not fail by its name and status: %v", err)
	}
}

func r4NativeRetryWriteRecipients(t *testing.T, s *identifierRoleStack, msgID, roleName string, eventsAfter int64) expectedWriteRecipients {
	t.Helper()
	want := expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{}}
	rows, err := s.Pool.Query(context.Background(),
		`SELECT id, type, coalesce((payload->>'attempt')::int, 0) FROM events WHERE id > $1 AND (payload->>'message_id' = $2 OR payload->>'id' = $2) ORDER BY id`,
		eventsAfter, msgID)
	if err != nil {
		t.Fatalf("%s read Retry events: %v", s.Role, err)
	}
	var attempts []int
	for rows.Next() {
		var id int64
		var eventType string
		var attempt int
		if err := rows.Scan(&id, &eventType, &attempt); err != nil {
			rows.Close()
			t.Fatalf("%s scan Retry event: %v", s.Role, err)
		}
		want.EventIDs = append(want.EventIDs, id)
		if eventType != "message.delivery" {
			t.Errorf("%s Retry appended event type %q, which this WB-1 derivation does not cover; the W-to-B comparison cannot pass", s.Role, eventType)
			continue
		}
		attempts = append(attempts, attempt)
	}
	rows.Close()
	if len(attempts) == 0 {
		return want
	}
	item := expectedRecipientItem{Kind: "role", ID: roleName, State: "attempted"}
	for _, attempt := range attempts {
		var state, delivery, session string
		if err := s.Pool.QueryRow(context.Background(),
			`SELECT state, delivery, coalesce(session_id, '') FROM message_deliveries WHERE message_id = $1 AND attempt = $2`,
			msgID, attempt).Scan(&state, &delivery, &session); err != nil {
			t.Fatalf("%s read Retry attempt %d: %v", s.Role, attempt, err)
		}
		got := expectedRecipientAttempt{ItemID: msgID, Target: "role:" + roleName, State: state, Delivery: delivery, Kept: state == "queued", Attempt: int64(attempt)}
		if session != "" {
			got.SessionID = &session
		} else if !got.Kept {
			want.Known = false
		}
		if len(item.Attempts) == 0 {
			item.SessionID = got.SessionID
		}
		item.Attempts = append(item.Attempts, got)
	}
	want.Items = append(want.Items, item)
	return want
}

func init() {
	registerR4Case(r4Case{
		Name:  "scalars/native-and-stored-controls",
		PRow:  "P01",
		DRows: []string{"D38"},
		Run:   r4NativeCaseScalarsControls,
	})
	registerR4Case(r4Case{
		Name:  "native/decoded-interest",
		PRow:  "P02",
		DRows: []string{"D01", "D34", "D38"},
		Run:   r4NativeCaseDecodedInterest,
	})
	registerR4Case(r4Case{
		Name:  "native/layout-generation",
		PRow:  "P02",
		DRows: []string{"D02", "D34", "D38"},
		Run:   r4NativeCaseLayoutGeneration,
	})
	registerR4Case(r4Case{
		Name:  "native/layout-checksum",
		PRow:  "P02",
		DRows: []string{"D03", "D34", "D38"},
		Run:   r4NativeCaseLayoutChecksum,
	})
	registerR4Case(r4Case{
		Name:  "native/delivery-mode-title",
		PRow:  "P02",
		DRows: []string{"D34", "D38"},
		Run:   r4NativeCaseDeliveryModeTitle,
	})
	registerR4Case(r4Case{
		Name:  "native/slot-d/read",
		PRow:  "P03",
		DRows: []string{"D33", "D34", "D38"},
		Run:   r4NativeCaseSlotDRead,
	})
	registerR4Case(r4Case{
		Name:  "native/slot-d/publish",
		PRow:  "P03",
		DRows: []string{"D33"},
		Run:   r4NativeCaseSlotDPublish,
	})
	registerR4Case(r4Case{
		Name:  "native/slot-d/send",
		PRow:  "P03",
		DRows: []string{"D33", "D34"},
		Run:   r4NativeCaseSlotDSend,
	})
	registerR4Case(r4Case{
		Name:  "target-read/registry",
		PRow:  "P03",
		DRows: []string{"D05"},
		Run:   r4NativeCaseTargetReadRegistry,
	})
	registerR4Case(r4Case{
		Name:  "target-read/moved-role-send",
		PRow:  "P03",
		DRows: []string{"D06"},
		Run:   r4NativeCaseTargetReadMovedRoleSend,
	})
	registerR4Case(r4Case{
		Name:  "target-read/nonleader-interest",
		PRow:  "P03",
		DRows: []string{"D07"},
		Run:   r4NativeCaseTargetReadNonleaderInterest,
	})
	registerR4Case(r4Case{
		Name:  "target-read/holder-bucket-open",
		PRow:  "P03",
		DRows: []string{"D09"},
		Run:   r4NativeCaseTargetReadHolderBucketOpen,
	})
}

const r4NativeInterestsHoldBound = dispatchenvoy.CallWindow - time.Second

const r4NativeMentionReceiptSQL = `SELECT payload->>'comment_id' FROM events
	WHERE id > $1 AND type = 'comment.delivery' AND issue_key = $2 AND payload->>'target' = $3 AND payload->>'attempt' = '1'
	ORDER BY id LIMIT 1`

func r4NativeHoldMentionAnswer(t *testing.T, h *identifierRefusalsHarness, s *identifierRoleStack, issueKey, target, tag string) func(commentID string) {
	t.Helper()
	if identifierRunsWarning(h) && s.Input.DispatchCommit == h.Inputs.Warning.DispatchCommit {
		return func(string) {}
	}
	var mark int64
	if err := s.Pool.QueryRow(context.Background(), `SELECT coalesce(max(id), 0) FROM events`).Scan(&mark); err != nil {
		t.Fatalf("%s %s read the newest event before the comment: %v", s.Role, tag, err)
	}
	subject := contracts.LegacyDispatchIssueSubject(issueKey, "comment.created")
	result := s.Probes.ListenerProxy.HoldInterestsUntil(subject, r4NativeInterestsHoldBound, func(ctx context.Context) (bool, error) {
		var comment string
		err := s.Pool.QueryRow(ctx, r4NativeMentionReceiptSQL, mark, issueKey, target).Scan(&comment)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	})
	t.Cleanup(func() { result() })
	return func(commentID string) {
		t.Helper()
		held, err := result()
		switch {
		case err != nil:
			t.Fatalf("%s %s: the comment's interests read of %s waited for the mention's settled receipt and %v", s.Role, tag, subject, err)
		case !held:
			t.Fatalf("%s %s: the comment's answer made no interests read of %s through the listener proxy, so nothing ordered its write_recipients after the relay's settle", s.Role, tag, subject)
		}
		var comment string
		if err := s.Pool.QueryRow(context.Background(), r4NativeMentionReceiptSQL, mark, issueKey, target).Scan(&comment); err != nil || comment != commentID {
			t.Fatalf("%s %s: the receipt the hold waited for names comment %q, want the answer's %q (err=%v)", s.Role, tag, comment, commentID, err)
		}
	}
}

func r4NativeRelays(t *testing.T, pool r4FactReader) bool {
	t.Helper()
	var intents bool
	if err := pool.QueryRow(context.Background(), `SELECT to_regclass('public.delivery_intents') IS NOT NULL`).Scan(&intents); err != nil {
		t.Fatalf("read whether the database has delivery_intents: %v", err)
	}
	return intents
}

const r4NativeRelayAnswerWait = time.Second

const r4NativeRelayPoll = 20 * time.Millisecond

const r4NativeResendTries = 2

func r4NativeRelayTriesBound(tries int64) time.Duration {
	bound := time.Duration(tries) * 2 * dispatchenvoy.CallWindow
	for k := int64(1); k < tries; k++ {
		bound += retry.Delay(int(k))
	}
	return bound
}

func r4NativeRelaySettleBound(tries int64) time.Duration {
	return retry.Delay(int(tries)+1) + 2*dispatchenvoy.CallWindow
}

type r4NativeGiveUp struct {
	messageID          string
	attempt            int64
	minTries, maxTries int64
}

const r4NativeIntentAgeSQL = `WITH aged AS (
	UPDATE delivery_intents SET created_at = created_at - make_interval(secs => $5)
	WHERE post_kind = 'message' AND post_id = $1 AND attempt = $2 AND state = 'pending'
	  AND attempt_count >= $3 AND ($4 = 0 OR attempt_count <= $4)
	  AND last_error IS NOT NULL AND next_attempt_at > now()
	RETURNING id::text AS id, attempt_count)
SELECT count(*), coalesce(max(id), ''), coalesce(max(attempt_count), 0) FROM aged`

const r4NativeIntentRestoreSQL = `UPDATE delivery_intents SET created_at = created_at + make_interval(secs => $2)
	WHERE id = $1 AND state <> 'pending' RETURNING state`

const r4NativeIntentOfSQL = `SELECT id::text, state, attempt_count FROM delivery_intents
	WHERE post_kind = 'message' AND post_id = $1 AND attempt = $2`

const r4NativeIntentByIDSQL = `SELECT state, attempt_count FROM delivery_intents WHERE id = $1`

func (g r4NativeGiveUp) drive(ctx context.Context, db r4FactReader, triesBound time.Duration) error {
	bound := model.IntentMaxRetryAge.Seconds()
	var id string
	var tries int64
	for deadline := time.Now().Add(triesBound); ; time.Sleep(r4NativeRelayPoll) {
		var aged int64
		if err := db.QueryRow(ctx, r4NativeIntentAgeSQL, g.messageID, g.attempt, g.minTries, g.maxTries, bound).Scan(&aged, &id, &tries); err != nil {
			return fmt.Errorf("age message %s attempt %d's delivery intent: %w", g.messageID, g.attempt, err)
		}
		if aged > 1 {
			return fmt.Errorf("aging message %s attempt %d's delivery intent moved %d intents, where it moves that attempt's alone", g.messageID, g.attempt, aged)
		}
		if aged == 1 {
			break
		}
		var state string
		var count int64
		if err := db.QueryRow(ctx, r4NativeIntentOfSQL, g.messageID, g.attempt).Scan(&id, &state, &count); err != nil {
			return fmt.Errorf("read message %s attempt %d's delivery intent: %w", g.messageID, g.attempt, err)
		}
		switch {
		case state != "pending":
			return fmt.Errorf("B's relay settled message %s attempt %d %s after %d failed tries, where the case's inputs make it try again", g.messageID, g.attempt, state, count)
		case g.maxTries > 0 && count > g.maxTries:
			return fmt.Errorf("B's relay tried message %s attempt %d %d times before the case aged it, where the case observes its first %d", g.messageID, g.attempt, count, g.maxTries)
		case !time.Now().Before(deadline):
			return fmt.Errorf("message %s attempt %d's delivery intent recorded %d failed tries in %s, where the case waits for %d and a dated next try", g.messageID, g.attempt, count, triesBound, g.minTries)
		}
	}
	settle := r4NativeRelaySettleBound(tries)
	for deadline := time.Now().Add(settle); ; time.Sleep(r4NativeRelayPoll) {
		var state string
		var count int64
		if err := db.QueryRow(ctx, r4NativeIntentByIDSQL, id).Scan(&state, &count); err != nil {
			return fmt.Errorf("read message %s attempt %d's delivery intent: %w", g.messageID, g.attempt, err)
		}
		switch {
		case state == "failed" && g.maxTries > 0 && count != tries:
			return fmt.Errorf("B's relay tried message %s attempt %d again as the case aged it (%d failed tries, %d at the aging), so its settled error is not the observed try's", g.messageID, g.attempt, count, tries)
		case state == "failed":
			var restored string
			if err := db.QueryRow(ctx, r4NativeIntentRestoreSQL, id, bound).Scan(&restored); err != nil {
				return fmt.Errorf("give message %s attempt %d's delivery intent back its commit time: %w", g.messageID, g.attempt, err)
			}
			return nil
		case state != "pending":
			return fmt.Errorf("B's relay settled message %s attempt %d %s past its bound, where it gives it up failed", g.messageID, g.attempt, state)
		case !time.Now().Before(deadline):
			return fmt.Errorf("B's relay did not give up message %s attempt %d within %s of its aging past the bound", g.messageID, g.attempt, settle)
		}
	}
}

func (g r4NativeGiveUp) awaitFailed(ctx context.Context, db r4FactReader) error {
	var id, state string
	var tries int64
	if err := db.QueryRow(ctx, r4NativeIntentOfSQL, g.messageID, g.attempt).Scan(&id, &state, &tries); err != nil {
		return fmt.Errorf("read message %s attempt %d's delivery intent: %w", g.messageID, g.attempt, err)
	}
	settle := r4NativeRelaySettleBound(tries)
	for deadline := time.Now().Add(settle); state == "pending"; {
		if !time.Now().Before(deadline) {
			return fmt.Errorf("B's relay did not settle message %s attempt %d within %s", g.messageID, g.attempt, settle)
		}
		time.Sleep(r4NativeRelayPoll)
		if err := db.QueryRow(ctx, r4NativeIntentByIDSQL, id).Scan(&state, &tries); err != nil {
			return fmt.Errorf("read message %s attempt %d's delivery intent: %w", g.messageID, g.attempt, err)
		}
	}
	if state != "failed" {
		return fmt.Errorf("B's relay settled message %s attempt %d %s, where the case's inputs fail it", g.messageID, g.attempt, state)
	}
	return nil
}

func r4NativeDriveRelayGiveUp(t *testing.T, s *identifierRoleStack, label string, g r4NativeGiveUp) {
	t.Helper()
	if !r4NativeRelays(t, s.Pool) {
		return
	}
	if err := g.drive(context.Background(), s.Pool, r4NativeRelayTriesBound(g.minTries)); err != nil {
		t.Fatalf("%s %s: %v", s.Role, label, err)
	}
}

func r4NativeAwaitRelayFailure(t *testing.T, s *identifierRoleStack, label string, g r4NativeGiveUp) {
	t.Helper()
	if !r4NativeRelays(t, s.Pool) {
		return
	}
	if err := g.awaitFailed(context.Background(), s.Pool); err != nil {
		t.Fatalf("%s %s: %v", s.Role, label, err)
	}
}

func r4NativePostMentionAndMessage(t *testing.T, h *identifierRefusalsHarness, s *identifierRoleStack, issueKey, target, delivery, tag string) (resolveErr, msgErr, receiptErr, readCopyErr string, attempts r4NativeAttemptSet) {
	t.Helper()
	start := time.Now().UTC()
	sendsBefore := s.Probes.ListenerProxy.sendRequests.Load()
	cmtBody, _ := json.Marshal(map[string]any{
		"body":     "mention " + tag,
		"delivery": delivery,
		"mentions": []map[string]any{{"target": target}},
	})
	commentWindow := beginR4Window(t, s.Pool, s.Role+" "+tag+" comment")
	commentReq := identifierBuiltRequest{
		Method:     http.MethodPost,
		Path:       "/api/v1/issues/" + issueKey + "/comments",
		Body:       string(cmtBody),
		Credential: credPersonCookie,
		UserAgent:  h.nextUserAgent("cmt-" + tag + "-" + s.Role),
	}
	settled := r4NativeHoldMentionAnswer(t, h, s, issueKey, target, tag)
	cAns, cObs, _ := r4NativeObservedSend(t, s, commentReq)
	if cAns.status != http.StatusCreated {
		t.Fatalf("%s %s create comment status=%d", s.Role, tag, cAns.status)
	}
	var cOut struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(cAns.body, &cOut); err != nil || cOut.ID == "" {
		t.Fatalf("%s %s decode comment id: err=%v", s.Role, tag, err)
	}
	settled(cOut.ID)
	var resPtr *string
	if err := s.Pool.QueryRow(context.Background(),
		`SELECT resolve_error FROM comment_deliveries WHERE comment_id = $1 ORDER BY attempt ASC LIMIT 1`,
		cOut.ID).Scan(&resPtr); err != nil {
		t.Fatalf("%s %s query comment_deliveries.resolve_error: %v", s.Role, tag, err)
	}
	if resPtr == nil || *resPtr == "" {
		t.Fatalf("%s %s comment_deliveries.resolve_error is empty", s.Role, tag)
	}
	resolveErr = *resPtr
	commentEffects := r4WindowRoute(commentWindow.end(t), commentReq.Method, commentReq.Path)

	msgBody, _ := json.Marshal(map[string]any{
		"body":     "message " + tag,
		"target":   target,
		"delivery": delivery,
	})
	messageWindow := beginR4Window(t, s.Pool, s.Role+" "+tag+" message")
	mAns, mObs, _ := r4NativeObservedSend(t, s, identifierBuiltRequest{
		Method:     http.MethodPost,
		Path:       "/api/v1/issues/" + issueKey + "/messages",
		Body:       string(msgBody),
		Credential: credPersonCookie,
		UserAgent:  h.nextUserAgent("msg-" + tag + "-" + s.Role),
	})
	if mAns.status != http.StatusCreated {
		t.Fatalf("%s %s create message status=%d", s.Role, tag, mAns.status)
	}
	var mOut struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(mAns.body, &mOut); err != nil || mOut.ID == "" {
		t.Fatalf("%s %s decode message id: err=%v", s.Role, tag, err)
	}
	var mPtr *string
	r4NativeWaitUntil(t, 10*time.Second, s.Role+" "+tag+" message_deliveries.error", func() bool {
		err := s.Pool.QueryRow(context.Background(),
			`SELECT error FROM message_deliveries WHERE message_id = $1 ORDER BY attempt ASC LIMIT 1`,
			mOut.ID).Scan(&mPtr)
		return err == nil && mPtr != nil && *mPtr != ""
	})
	msgErr = *mPtr

	var rPtr *string
	r4NativeWaitUntil(t, 10*time.Second, s.Role+" "+tag+" receipt payload.error", func() bool {
		err := s.Pool.QueryRow(context.Background(),
			`SELECT payload->>'error' FROM events WHERE type = 'message.delivery' AND payload->>'message_id' = $1 ORDER BY id ASC LIMIT 1`,
			mOut.ID).Scan(&rPtr)
		return err == nil && rPtr != nil && *rPtr != ""
	})
	receiptErr = *rPtr
	messageEffects := messageWindow.end(t)

	readWindow := beginR4Window(t, s.Pool, s.Role+" "+tag+" message read")
	readAns, readObs, _ := r4NativeObservedSend(t, s, identifierBuiltRequest{
		Method:     http.MethodGet,
		Path:       "/api/v1/messages/" + mOut.ID,
		Credential: credPersonCookie,
		UserAgent:  h.nextUserAgent("msgread-" + tag + "-" + s.Role),
	})
	if readAns.status != http.StatusOK {
		t.Fatalf("%s %s GET /api/v1/messages/%s status=%d", s.Role, tag, mOut.ID, readAns.status)
	}
	var msgRead struct {
		Message struct {
			Deliveries []struct {
				Error *string `json:"error"`
			} `json:"deliveries"`
		} `json:"message"`
	}
	if err := json.Unmarshal(readAns.body, &msgRead); err != nil || len(msgRead.Message.Deliveries) == 0 || msgRead.Message.Deliveries[0].Error == nil || *msgRead.Message.Deliveries[0].Error == "" {
		t.Fatalf("%s %s GET message missing delivery error copy", s.Role, tag)
	}
	readCopyErr = *msgRead.Message.Deliveries[0].Error
	readEffects := readWindow.end(t)
	attempts = r4NativeCaptureAttemptSet(t, s, cOut.ID, mOut.ID, start, sendsBefore)
	attempts.obs.Answers = map[string]identifierObservedAnswer{"comment": cObs, "message": mObs, "message_read": readObs}
	attempts.plans = r4NativeMentionAndMessagePlans(target, delivery)
	attempts.predicted = r4NativeMentionAndMessagePredictions(cOut.ID, mOut.ID, target, attempts.plans)
	r4ObserveWindow(&attempts.obs, "comment", commentEffects)
	r4ObserveWindow(&attempts.obs, "message", messageEffects)
	r4ObserveWindow(&attempts.obs, "message_read", readEffects)
	return resolveErr, msgErr, receiptErr, readCopyErr, attempts
}

func r4NativeMentionAndMessagePlans(target, delivery string) map[string][]identifierWToBPlannedAttempt {
	return map[string][]identifierWToBPlannedAttempt{
		"comment": r4NativePlannedFor(target, "", identifierWToBPlannedAttempt{Attempt: 1, Delivery: delivery, State: "failed"}),
		"message": r4NativePlannedFor(target, "", identifierWToBPlannedAttempt{Attempt: 1, Delivery: delivery, State: "failed"}),
	}
}

func r4NativeUnrecordedHolderRoutes(role, holder string) map[string]identifierWToBRoleRoute {
	route := identifierWToBRoleRoute{Role: role, Claim: wtobRoleHolderUnrecorded, Holder: holder}
	return map[string]identifierWToBRoleRoute{"comment": route, "message": route}
}

func r4NativeMentionAndMessagePredictions(commentID, messageID, target string, plans map[string][]identifierWToBPlannedAttempt) map[string]identifierWToBPrediction {
	return map[string]identifierWToBPrediction{
		"comment": r4NativeCommentWritePrediction(commentID, []string{idRefSharedAgentSess}, target, "", plans["comment"]...),
		"message": r4NativeMessageWritePrediction(messageID, true, target, "", plans["message"]...),
	}
}

// TestIdentifierR4NativeMentionPlanIsTheSettledAttempt holds r4NativePostMentionAndMessage's comment
// prediction to the value B's answer names once the hold ordered its read after the mention
// sender's settle (r4NativeHoldMentionAnswer), as census 22 recorded it on B for
// layout-checksum/interior-cr: the attempt failed, and comment.created the one event. A prediction
// naming the attempt pending, which an answer read before the settle names, fails on that attempt.
func TestIdentifierR4NativeMentionPlanIsTheSettledAttempt(t *testing.T) {
	t.Parallel()
	const comment, session = "defe0c85-56db-4c16-ae56-aa632a2aa1e6", "r4-p02-sha-interior-cr"
	target := "session:" + session
	got, err := decodeStrictJSON([]byte(`{"known":true,"items":[{"kind":"session","id":"` + idRefSharedAgentSess + `","state":"routed"},` +
		`{"kind":"session","id":"` + session + `","state":"attempted","attempts":[{"item_id":"` + comment + `","target":"` + target + `","state":"failed","kept":false,"attempt":1,"delivery":"aside"}]}],"event_ids":[16]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := func(plans map[string][]identifierWToBPlannedAttempt) expectedWriteRecipients {
		p := r4NativeMentionAndMessagePredictions(comment, "m-1", target, plans)["comment"]
		return expectedWriteRecipients{Known: p.Known, Items: p.Items, EventIDs: []int64{16}}
	}
	if err := validateWriteRecipients(got, want(r4NativeMentionAndMessagePlans(target, "aside")), newIdentifierIDBinder()); err != nil {
		t.Fatalf("B's answer after the settle must be the prediction: %v", err)
	}
	pending := r4NativeMentionAndMessagePlans(target, "aside")
	pending["comment"][0].State = "pending"
	if err := validateWriteRecipients(got, want(pending), newIdentifierIDBinder()); err == nil || err.Error() != "items[1].attempts[0] mismatch" {
		t.Errorf("a prediction naming the attempt pending must fail on it, got %v", err)
	}
}

func r4NativeCaseScalarsControls(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	warn := r4NativeEnsureWarningStack(t, h)
	var base *identifierRoleStack
	if identifierRunsBase(h) {
		base = h.ensureBaseStack(t)
	}
	raw := r4ExpectsRaw(h)

	type scalarControl struct {
		name      string
		val       string
		hasLoneCR bool
		leftTok   string
		rightTok  string
	}
	controls := []scalarControl{
		{name: "ordinary", val: "SCLRORDAA-clean-SCLRORDBB", hasLoneCR: false, leftTok: "SCLRORDAA", rightTok: "SCLRORDBB"},
		{name: "lf", val: "SCLRLFAA\nSCLRLFBB", hasLoneCR: false, leftTok: "SCLRLFAA", rightTok: "SCLRLFBB"},
		{name: "crlf", val: "SCLRCLAA\r\nSCLRCLBB", hasLoneCR: false, leftTok: "SCLRCLAA", rightTok: "SCLRCLBB"},
		{name: "literal-backslash-r", val: `SCLRBSAA\rSCLRBSBB`, hasLoneCR: false, leftTok: "SCLRBSAA", rightTok: "SCLRBSBB"},
		{name: "leading-cr", val: "\rSCLRLDAA", hasLoneCR: true, leftTok: "SCLRLDAA"},
		{name: "interior-cr", val: "SCLRINAA\rSCLRINBB", hasLoneCR: true, leftTok: "SCLRINAA", rightTok: "SCLRINBB"},
		{name: "trailing-cr", val: "SCLRTRAA\r", hasLoneCR: true, leftTok: "SCLRTRAA"},
		{name: "mixed-cr-crlf", val: "SCLRMXAA\rSCLRMXMID\r\nSCLRMXBB", hasLoneCR: true, leftTok: "SCLRMXAA", rightTok: "SCLRMXBB"},
	}

	probe := func(t *testing.T, s *identifierRoleStack, tc scalarControl) (httpAnswer, r4Observation, r4NativeLogs) {
		t.Helper()
		key := "r4-p01-" + tc.name
		mark := r4NativeLogMarkOf(s)
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", key, map[string]any{
			"session_id": tc.val,
			"machine_id": "r4-seed-machine",
			"dir":        "/work",
			"topics":     []string{"notifications.agent." + key},
			"updated_at": time.Now().UnixMilli(),
		})
		ans, obsAns := r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/interests/"+key), idRefListenerAPIToken, nil)
		lines := r4NativeLogInterestLines(key)
		logs := mark.collect(t, lines[:1], lines...)
		logs.readRevisions(t, s, key)
		return ans, r4Observation{
			Role:    s.Role,
			Answers: map[string]identifierObservedAnswer{"interests": obsAns},
			Window:  obsAns.Window,
		}, logs
	}

	for _, tc := range controls {
		t.Run(tc.name, func(t *testing.T) {
			var wObs *r4Observation
			var wLogs *r4NativeLogs
			var bObs *r4Observation
			var bLogs *r4NativeLogs
			var bAns httpAnswer
			if warn != nil {
				wAns, wo, wl := probe(t, warn, tc)
				if wAns.status != http.StatusInternalServerError {
					t.Fatalf("W p01 %s status=%d, want 500", tc.name, wAns.status)
				}
				wObs, wLogs = &wo, &wl
			}
			if base != nil {
				var bo r4Observation
				var bl r4NativeLogs
				bAns, bo, bl = probe(t, base, tc)
				if bAns.status != http.StatusInternalServerError {
					t.Fatalf("B p01 %s status=%d, want 500", tc.name, bAns.status)
				}
				bObs, bLogs = &bo, &bl
			}
			hAns, hObs, hLogs := probe(t, head, tc)
			if hAns.status != http.StatusInternalServerError {
				t.Fatalf("H p01 %s status=%d, want 500", tc.name, hAns.status)
			}
			var permits []r4PermittedTransform
			if tc.hasLoneCR {
				permits = r4NativeLogPermits(r4NativeLogsLeft(wLogs, bLogs), "D38", tc.val, r4TransformWholeIdentifier)
			}
			r4NativeLogCompare(t, raw, "r4/scalars/"+tc.name, wLogs, bLogs, hLogs, permits)
			_, hErr := r4NativeJSONErrorField(t, hAns.body)
			if tc.hasLoneCR {
				if raw {
					r4NativeRequireRawError(t, "r4/scalars/"+tc.name+" native diagnostic", "D38", bAns.body, hAns.body)
				} else if !strings.Contains(hErr, r4NativeLoneCRWords) {
					t.Errorf("H p01 %s: native diagnostic did not replace lone-CR identifier with LoneCRWords", tc.name)
				}
				r4NativeAssertShown(t, raw, "r4/scalars/"+tc.name, "D38", r4NativeShown{body: bAns.body, header: bAns.header}, r4NativeShown{body: hAns.body, header: hAns.header},
					[]identifierSideTokenPair{{FieldID: "session_id", Left: tc.leftTok, Right: tc.rightTok}}, nil)
				r4NativeAssertHead(t, raw, "r4/scalars/"+tc.name, wObs, bObs, hObs,
					r4ComparisonConfig{},
					r4ComparisonConfig{
						AnswerConfigs: map[string]identifierComparisonConfig{
							"interests": {R4Permissions: []identifierR4Permission{
								r4NativeExactStringPerm("D38", "$.error", func(bVal string) (string, error) {
									quoted := fmt.Sprintf("%q", tc.val)
									if strings.Contains(bVal, quoted) {
										return strings.ReplaceAll(bVal, quoted, fmt.Sprintf("%q", r4NativeLoneCRWords)), nil
									}
									if strings.Contains(bVal, tc.val) {
										return strings.ReplaceAll(bVal, tc.val, r4NativeLoneCRWords), nil
									}
									return "", fmt.Errorf("B error missing raw or quoted slot")
								}),
							}},
						},
					})
			} else {
				r4NativeAssertHead(t, raw, "r4/scalars/"+tc.name, wObs, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{})
			}
		})
	}
}

func r4NativeCaseDecodedInterest(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	warn := r4NativeEnsureWarningStack(t, h)
	var base *identifierRoleStack
	if identifierRunsBase(h) {
		base = h.ensureBaseStack(t)
	}
	raw := r4ExpectsRaw(h)

	type interestCase struct {
		name      string
		slot      string
		val       string
		hasLoneCR bool
		leftTok   string
		rightTok  string
	}
	cases := []interestCase{
		{name: "session-id-lone-cr", slot: "session_id", val: "DECSIDAA\rDECSIDBB", hasLoneCR: true, leftTok: "DECSIDAA", rightTok: "DECSIDBB"},
		{name: "session-id-leading", slot: "session_id", val: "\rDECSIDLDAA", hasLoneCR: true, leftTok: "DECSIDLDAA"},
		{name: "session-id-trailing", slot: "session_id", val: "DECSIDTRAA\r", hasLoneCR: true, leftTok: "DECSIDTRAA"},
		{name: "session-id-mixed", slot: "session_id", val: "DECSIDMXAA\rMID\r\nDECSIDMXBB", hasLoneCR: true, leftTok: "DECSIDMXAA", rightTok: "DECSIDMXBB"},
		{name: "session-id-ordinary", slot: "session_id", val: "DECSIDORDAA-other-DECSIDORDBB", hasLoneCR: false, leftTok: "DECSIDORDAA", rightTok: "DECSIDORDBB"},
		{name: "session-id-lf", slot: "session_id", val: "DECSIDLFAA\nDECSIDLFBB", hasLoneCR: false, leftTok: "DECSIDLFAA", rightTok: "DECSIDLFBB"},
		{name: "session-id-crlf", slot: "session_id", val: "DECSIDCLAA\r\nDECSIDCLBB", hasLoneCR: false, leftTok: "DECSIDCLAA", rightTok: "DECSIDCLBB"},
		{name: "session-id-literal", slot: "session_id", val: `DECSIDBSAA\rDECSIDBSBB`, hasLoneCR: false, leftTok: "DECSIDBSAA", rightTok: "DECSIDBSBB"},
		{name: "machine-id-lone-cr", slot: "machine_id", val: "DECMIDAA\rDECMIDBB", hasLoneCR: true, leftTok: "DECMIDAA", rightTok: "DECMIDBB"},
		{name: "machine-id-leading", slot: "machine_id", val: "\rDECMIDLDAA", hasLoneCR: true, leftTok: "DECMIDLDAA"},
		{name: "machine-id-trailing", slot: "machine_id", val: "DECMIDTRAA\r", hasLoneCR: true, leftTok: "DECMIDTRAA"},
		{name: "machine-id-mixed", slot: "machine_id", val: "DECMIDMXAA\rMID\r\nDECMIDMXBB", hasLoneCR: true, leftTok: "DECMIDMXAA", rightTok: "DECMIDMXBB"},
		{name: "machine-id-ordinary", slot: "machine_id", val: "DECMIDORDAA-other-DECMIDORDBB", hasLoneCR: false, leftTok: "DECMIDORDAA", rightTok: "DECMIDORDBB"},
		{name: "machine-id-lf", slot: "machine_id", val: "DECMIDLFAA\nDECMIDLFBB", hasLoneCR: false, leftTok: "DECMIDLFAA", rightTok: "DECMIDLFBB"},
		{name: "machine-id-crlf", slot: "machine_id", val: "DECMIDCLAA\r\nDECMIDCLBB", hasLoneCR: false, leftTok: "DECMIDCLAA", rightTok: "DECMIDCLBB"},
		{name: "machine-id-literal", slot: "machine_id", val: `DECMIDBSAA\rDECMIDBSBB`, hasLoneCR: false, leftTok: "DECMIDBSAA", rightTok: "DECMIDBSBB"},
	}

	type decObs struct {
		intAns, regAns, unsubAns httpAnswer
		obs                      r4Observation
		unsubLogs                []string
		resolveErr, msgErr       string
		receiptErr, readCopyErr  string
		attempts                 r4NativeAttemptSet
		logs                     r4NativeLogs
	}

	replaceSlot := func(bText, raw string) string {
		quoted := fmt.Sprintf("%q", raw)
		if strings.Contains(bText, quoted) {
			return strings.ReplaceAll(bText, quoted, fmt.Sprintf("%q", r4NativeLoneCRWords))
		}
		return strings.ReplaceAll(bText, raw, r4NativeLoneCRWords)
	}

	seedAndObserve := func(t *testing.T, s *identifierRoleStack, issueKey string, tc interestCase, withAttempts bool) decObs {
		t.Helper()
		sid := "r4-p02-dec-" + tc.name
		mark := r4NativeLogMarkOf(s)
		r4NativeSeedLiveSessionKV(t, s.Probes.NATSJetStream, sid, "decoded interest target", []string{"aside"})
		nowMs := time.Now().UnixMilli()
		if tc.slot == "session_id" {
			r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
				"session_id": tc.val,
				"machine_id": "r4-seed-machine",
				"dir":        "/work",
				"topics":     []string{"notifications.agent." + sid},
				"updated_at": nowMs,
			})
		} else {
			r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
				"session_id": sid,
				"machine_id": tc.val,
				"dir":        "/work",
				"topics":     []string{},
				"updated_at": nowMs,
				"stopped":    true,
			})
		}
		start := time.Now().UTC()
		var out decObs
		var intObs, regObs, unsubObs identifierObservedAnswer
		out.intAns, intObs = r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/interests/"+sid), idRefListenerAPIToken, nil)
		out.regAns, regObs = r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/registry/"+sid), idRefListenerAPIToken, nil)
		out.unsubAns, unsubObs, out.unsubLogs = r4NativeSendRouted(t, s, identifierBuiltRequest{
			Method:     http.MethodDelete,
			Path:       "/api/v1/issues/" + issueKey + "/subscribers/" + sid,
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("p02-dec-" + s.Role + "-" + tc.name),
		}, "/api/v1/issues/{key}/subscribers/{session_id}")
		out.obs = r4Observation{
			Role: s.Role,
			Answers: map[string]identifierObservedAnswer{
				"native_interests": intObs,
				"native_registry":  regObs,
				"dispatch_unsub":   unsubObs,
			},
			Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
		}
		if withAttempts {
			out.resolveErr, out.msgErr, out.receiptErr, out.readCopyErr, out.attempts = r4NativePostMentionAndMessage(
				t, h, s, issueKey, "session:"+sid, "aside", "d01-"+tc.name)
		}
		lines := r4NativeLogSessionLines(sid)
		out.logs = mark.collect(t, lines[:1], lines...)
		out.logs.readRevisions(t, s, sid)
		return out
	}

	hIssue := r4NativeCreateIssue(t, head, "P02 decoded interest")
	var bIssue, wIssue string
	if base != nil {
		bIssue = r4NativeCreateIssue(t, base, "P02 decoded interest")
	}
	if warn != nil {
		wIssue = r4NativeCreateIssue(t, warn, "P02 decoded interest")
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			driveAttempts := tc.name == "session-id-lone-cr" || tc.name == "machine-id-lone-cr" || tc.name == "session-id-ordinary"
			var wObs *r4Observation
			var wLogs *r4NativeLogs
			var wAttempts *r4NativeAttemptSet
			var bObs, left *decObs
			if warn != nil {
				wo := seedAndObserve(t, warn, wIssue, tc, driveAttempts)
				if wo.intAns.status != http.StatusInternalServerError {
					t.Fatalf("W %s native interests status=%d, want 500", tc.name, wo.intAns.status)
				}
				wObs = &wo.obs
				wLogs = &wo.logs
				wAttempts = &wo.attempts
				left = &wo
			}
			if base != nil {
				bo := seedAndObserve(t, base, bIssue, tc, driveAttempts)
				if bo.intAns.status != http.StatusInternalServerError || bo.regAns.status != http.StatusInternalServerError {
					t.Fatalf("B %s native statuses int=%d reg=%d, want 500/500", tc.name, bo.intAns.status, bo.regAns.status)
				}
				bObs, left = &bo, &bo
			}
			hObs := seedAndObserve(t, head, hIssue, tc, driveAttempts)
			if hObs.intAns.status != http.StatusInternalServerError || hObs.regAns.status != http.StatusInternalServerError {
				t.Fatalf("H %s native statuses int=%d reg=%d, want 500/500", tc.name, hObs.intAns.status, hObs.regAns.status)
			}

			var bLogs *r4NativeLogs
			var bAttempts *r4NativeAttemptSet
			var bCmp *r4Observation
			if bObs != nil {
				bLogs, bAttempts, bCmp = &bObs.logs, &bObs.attempts, &bObs.obs
			}
			var permits []r4PermittedTransform
			if tc.hasLoneCR {
				permits = r4NativeLogPermits(r4NativeLogsLeft(wLogs, bLogs), "D01", tc.val, r4TransformWholeIdentifier)
			}
			r4NativeLogCompare(t, raw, "r4/native/decoded-interest/"+tc.name, wLogs, bLogs, hObs.logs, permits)
			if driveAttempts {
				r4NativeCompareAttemptSets(t, raw, "r4/native/decoded-interest/"+tc.name+"/attempts", wAttempts, bAttempts, hObs.attempts, "D01", tc.val, r4TransformWholeIdentifier)
			}
			_, hIntErr := r4NativeJSONErrorField(t, hObs.intAns.body)
			_, hRegErr := r4NativeJSONErrorField(t, hObs.regAns.body)
			_, hUnsubErr := r4NativeJSONErrorField(t, hObs.unsubAns.body)
			if tc.hasLoneCR {
				switch {
				case raw:
					r4NativeRequireRawError(t, "H "+tc.name+" native GET /v1/interests error", "D01", bObs.intAns.body, hObs.intAns.body)
					r4NativeRequireRawError(t, "H "+tc.name+" native GET /v1/registry error", "D01", bObs.regAns.body, hObs.regAns.body)
					r4NativeRequireRawError(t, "H "+tc.name+" Dispatch subscriber refusal", "D01", bObs.unsubAns.body, hObs.unsubAns.body)
				default:
					if !strings.Contains(hIntErr, r4NativeLoneCRWords) {
						t.Errorf("H %s: native GET /v1/interests error must replace %s with LoneCRWords", tc.name, tc.slot)
					}
					if !strings.Contains(hRegErr, r4NativeLoneCRWords) {
						t.Errorf("H %s: native GET /v1/registry error must replace %s with LoneCRWords", tc.name, tc.slot)
					}
					if !strings.Contains(hUnsubErr, r4NativeLoneCRWords) {
						t.Errorf("H %s: Dispatch subscriber refusal did not carry LoneCRWords from native %s", tc.name, tc.slot)
					}
				}
				slotPerm := r4NativeExactStringPerm("D01", "$.error", func(bVal string) (string, error) {
					want := replaceSlot(bVal, tc.val)
					if want == bVal {
						return "", fmt.Errorf("left error missing raw or quoted %s slot", tc.slot)
					}
					return want, nil
				})
				r4NativeAssertHead(t, raw, "r4/native/decoded-interest/"+tc.name, wObs, bCmp, hObs.obs,
					r4ComparisonConfig{},
					r4ComparisonConfig{
						AnswerConfigs: map[string]identifierComparisonConfig{
							"native_interests": {R4Permissions: []identifierR4Permission{slotPerm}},
							"native_registry":  {R4Permissions: []identifierR4Permission{slotPerm}},
							"dispatch_unsub":   {R4Permissions: []identifierR4Permission{slotPerm}},
						},
					})
				if driveAttempts {
					for label, pair := range map[string][2]string{
						"comment_deliveries.resolve_error": {left.resolveErr, hObs.resolveErr},
						"message_deliveries.error":         {left.msgErr, hObs.msgErr},
						"receipt.payload.error":            {left.receiptErr, hObs.receiptErr},
						"message-read.delivery.error":      {left.readCopyErr, hObs.readCopyErr},
					} {
						if raw {
							r4RequireRaw(t, "H "+tc.name+" "+label, "D01", pair[0], pair[1])
							continue
						}
						if !strings.Contains(pair[1], r4NativeLoneCRWords) || strings.Contains(pair[1], tc.leftTok) || (tc.rightTok != "" && strings.Contains(pair[1], tc.rightTok)) {
							t.Errorf("H %s %s did not protect decoded %s with LoneCRWords", tc.name, label, tc.slot)
						}
						if pair[1] != replaceSlot(pair[0], tc.val) {
							t.Errorf("H %s %s differs from %s with only %s replaced", tc.name, label, left.obs.Role, tc.slot)
						}
					}
				}
				tokens := []identifierSideTokenPair{{FieldID: tc.slot, Left: tc.leftTok, Right: tc.rightTok}}
				var bShown decObs
				if bObs != nil {
					bShown = *bObs
				}
				r4NativeAssertShown(t, raw, "r4/native/decoded-interest/"+tc.name+"/native-interests", "D01",
					r4NativeShown{body: bShown.intAns.body, header: bShown.intAns.header}, r4NativeShown{body: hObs.intAns.body, header: hObs.intAns.header}, tokens, nil)
				r4NativeAssertShown(t, raw, "r4/native/decoded-interest/"+tc.name+"/native-registry", "D01",
					r4NativeShown{body: bShown.regAns.body, header: bShown.regAns.header}, r4NativeShown{body: hObs.regAns.body, header: hObs.regAns.header}, tokens, nil)
				r4NativeAssertShown(t, raw, "r4/native/decoded-interest/"+tc.name+"/dispatch-unsub", "D01",
					r4NativeShown{body: bShown.unsubAns.body, header: bShown.unsubAns.header, lines: bShown.unsubLogs},
					r4NativeShown{body: hObs.unsubAns.body, header: hObs.unsubAns.header, lines: hObs.unsubLogs}, tokens, nil)
			} else {
				r4NativeAssertHead(t, raw, "r4/native/decoded-interest/"+tc.name, wObs, bCmp, hObs.obs, r4ComparisonConfig{}, r4ComparisonConfig{})
				if driveAttempts && left != nil && (hObs.resolveErr != left.resolveErr || hObs.msgErr != left.msgErr || hObs.receiptErr != left.receiptErr || hObs.readCopyErr != left.readCopyErr) {
					t.Errorf("H %s control attempt fields diverged from the %s baseline", tc.name, left.obs.Role)
				}
			}
		})
	}
}

func r4NativeCaseLayoutGeneration(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	warn := r4NativeEnsureWarningStack(t, h)
	var base *identifierRoleStack
	if identifierRunsBase(h) {
		base = h.ensureBaseStack(t)
	}
	raw := r4ExpectsRaw(h)

	type genCase struct {
		name      string
		gen       string
		hasLoneCR bool
		leftTok   string
		rightTok  string
	}
	cases := []genCase{
		{name: "lone-cr", gen: "GENAA\rGENBB", hasLoneCR: true, leftTok: "GENAA", rightTok: "GENBB"},
		{name: "leading", gen: "\rGENLDAA", hasLoneCR: true, leftTok: "GENLDAA"},
		{name: "trailing", gen: "GENTRAA\r", hasLoneCR: true, leftTok: "GENTRAA"},
		{name: "mixed-cr-crlf", gen: "GENMXAA\rMID\r\nGENMXBB", hasLoneCR: true, leftTok: "GENMXAA", rightTok: "GENMXBB"},
		{name: "ordinary-bad", gen: "GENORDAA-bad-GENORDBB", hasLoneCR: false, leftTok: "GENORDAA", rightTok: "GENORDBB"},
		{name: "lf-bad", gen: "GENLFAA\nGENLFBB", hasLoneCR: false, leftTok: "GENLFAA", rightTok: "GENLFBB"},
		{name: "crlf-bad", gen: "GENCLAA\r\nGENCLBB", hasLoneCR: false, leftTok: "GENCLAA", rightTok: "GENCLBB"},
		{name: "literal-bad", gen: `GENBSAA\rGENBSBB`, hasLoneCR: false, leftTok: "GENBSAA", rightTok: "GENBSBB"},
	}

	type genObs struct {
		intAns, regAns, unsubAns    httpAnswer
		obs                         r4Observation
		logs                        []string
		manifestBefore, manifestEnd []byte
		resolveErr, msgErr          string
		receiptErr, readCopyErr     string
		attempts                    r4NativeAttemptSet
		nativeLogs                  r4NativeLogs
	}

	seedAndRead := func(t *testing.T, s *identifierRoleStack, issueKey string, tc genCase, withAttempts bool) genObs {
		t.Helper()
		sid := "r4-p02-gen-" + tc.name
		mark := r4NativeLogMarkOf(s)
		r4NativeSeedLiveSessionKV(t, s.Probes.NATSJetStream, sid, "layout gen target", []string{"aside"})
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
			"chunked": map[string]any{
				"generation": tc.gen,
				"chunks":     1,
				"bytes":      10,
				"sha256":     strings.Repeat("0", 64),
			},
		})
		start := time.Now().UTC()
		var out genObs
		var intObs, regObs, unsubObs identifierObservedAnswer
		out.manifestBefore = r4NativeGetKVBytes(t, s.Probes.NATSJetStream, "envoy_interests", sid)
		out.intAns, intObs = r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/interests/"+sid), idRefListenerAPIToken, nil)
		out.regAns, regObs = r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/registry/"+sid), idRefListenerAPIToken, nil)
		out.unsubAns, unsubObs, out.logs = r4NativeSendRouted(t, s, identifierBuiltRequest{
			Method:     http.MethodDelete,
			Path:       "/api/v1/issues/" + issueKey + "/subscribers/" + sid,
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("p02-gen-" + s.Role + "-" + tc.name),
		}, "/api/v1/issues/{key}/subscribers/{session_id}")
		out.obs = r4Observation{
			Role: s.Role,
			Answers: map[string]identifierObservedAnswer{
				"native_interests": intObs,
				"native_registry":  regObs,
				"dispatch_unsub":   unsubObs,
			},
			Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
		}
		if withAttempts {
			out.resolveErr, out.msgErr, out.receiptErr, out.readCopyErr, out.attempts = r4NativePostMentionAndMessage(
				t, h, s, issueKey, "session:"+sid, "aside", "d02-"+tc.name)
		}
		out.manifestEnd = r4NativeGetKVBytes(t, s.Probes.NATSJetStream, "envoy_interests", sid)
		lines := r4NativeLogSessionLines(sid)
		out.nativeLogs = mark.collect(t, lines[:1], lines...)
		out.nativeLogs.readRevisions(t, s, sid)
		return out
	}

	hIssue := r4NativeCreateIssue(t, head, "P02 layout generation")
	var bIssue, wIssue string
	if base != nil {
		bIssue = r4NativeCreateIssue(t, base, "P02 layout generation")
	}
	if warn != nil {
		wIssue = r4NativeCreateIssue(t, warn, "P02 layout generation")
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			driveAttempts := tc.name == "lone-cr" || tc.name == "ordinary-bad"
			var wObs *r4Observation
			var wLogs *r4NativeLogs
			var wAttempts *r4NativeAttemptSet
			var bObs, left *genObs
			if warn != nil {
				wo := seedAndRead(t, warn, wIssue, tc, driveAttempts)
				if wo.intAns.status != http.StatusInternalServerError {
					t.Fatalf("W %s status=%d, want 500", tc.name, wo.intAns.status)
				}
				if !bytes.Equal(wo.manifestBefore, wo.manifestEnd) {
					t.Errorf("W %s: stored KV manifest mutated during read", tc.name)
				}
				wObs = &wo.obs
				wLogs = &wo.nativeLogs
				wAttempts = &wo.attempts
				left = &wo
			}
			if base != nil {
				bo := seedAndRead(t, base, bIssue, tc, driveAttempts)
				if bo.intAns.status != http.StatusInternalServerError {
					t.Fatalf("B %s status=%d, want 500", tc.name, bo.intAns.status)
				}
				if !bytes.Equal(bo.manifestBefore, bo.manifestEnd) {
					t.Errorf("B %s: stored KV manifest mutated during read", tc.name)
				}
				bObs, left = &bo, &bo
			}
			hObs := seedAndRead(t, head, hIssue, tc, driveAttempts)
			if hObs.intAns.status != http.StatusInternalServerError {
				t.Fatalf("H %s status=%d, want 500", tc.name, hObs.intAns.status)
			}
			if !bytes.Equal(hObs.manifestBefore, hObs.manifestEnd) {
				t.Errorf("H %s: stored KV manifest mutated during read", tc.name)
			}
			var bLogs *r4NativeLogs
			var bAttempts *r4NativeAttemptSet
			var bCmp *r4Observation
			if bObs != nil {
				bLogs, bAttempts, bCmp = &bObs.nativeLogs, &bObs.attempts, &bObs.obs
			}
			var permits []r4PermittedTransform
			if tc.hasLoneCR {
				permits = r4NativeLogPermits(r4NativeLogsLeft(wLogs, bLogs), "D02", tc.gen, r4TransformWholeIdentifier)
			}
			r4NativeLogCompare(t, raw, "r4/native/layout-generation/"+tc.name, wLogs, bLogs, hObs.nativeLogs, permits)
			if driveAttempts {
				r4NativeCompareAttemptSets(t, raw, "r4/native/layout-generation/"+tc.name+"/attempts", wAttempts, bAttempts, hObs.attempts, "D02", tc.gen, r4TransformWholeIdentifier)
			}
			_, hIntErr := r4NativeJSONErrorField(t, hObs.intAns.body)
			_, hRegErr := r4NativeJSONErrorField(t, hObs.regAns.body)
			if tc.hasLoneCR {
				if raw {
					r4NativeRequireRawError(t, "H "+tc.name+" native kvchunk.ReadLayout error", "D02", bObs.intAns.body, hObs.intAns.body)
					r4NativeRequireRawError(t, "H "+tc.name+" native registry error", "D02", bObs.regAns.body, hObs.regAns.body)
				} else {
					if !strings.Contains(hIntErr, r4NativeLoneCRWords) {
						t.Errorf("H %s: native kvchunk.ReadLayout did not protect Generation with LoneCRWords", tc.name)
					}
					if !strings.Contains(hRegErr, r4NativeLoneCRWords) {
						t.Errorf("H %s: native registry did not protect Generation with LoneCRWords", tc.name)
					}
				}
				r4NativeAssertHead(t, raw, "r4/native/layout-generation/"+tc.name, wObs, bCmp, hObs.obs,
					r4ComparisonConfig{},
					r4ComparisonConfig{
						Permitted: []r4PermittedTransform{
							{RuleID: "D02", Location: r4JSONLocation("native_interests", "$.error"), Kind: r4TransformWholeIdentifier, Slot: tc.gen},
							{RuleID: "D02", Location: r4JSONLocation("native_registry", "$.error"), Kind: r4TransformWholeIdentifier, Slot: tc.gen},
							{RuleID: "D02", Location: r4JSONLocation("dispatch_unsub", "$.error"), Kind: r4TransformWholeIdentifier, Slot: tc.gen},
						},
					})
				if driveAttempts {
					for label, pair := range map[string][2]string{
						"comment_deliveries.resolve_error": {left.resolveErr, hObs.resolveErr},
						"message_deliveries.error":         {left.msgErr, hObs.msgErr},
						"receipt.payload.error":            {left.receiptErr, hObs.receiptErr},
						"message-read.delivery.error":      {left.readCopyErr, hObs.readCopyErr},
					} {
						if raw {
							r4RequireRaw(t, "H "+tc.name+" "+label, "D02", pair[0], pair[1])
							continue
						}
						if !strings.Contains(pair[1], r4NativeLoneCRWords) || strings.Contains(pair[1], tc.leftTok) || (tc.rightTok != "" && strings.Contains(pair[1], tc.rightTok)) {
							t.Errorf("H %s %s did not protect Generation with LoneCRWords", tc.name, label)
						}
						if pair[1] != strings.ReplaceAll(pair[0], tc.gen, r4NativeLoneCRWords) {
							t.Errorf("H %s %s differs from %s with only Generation replaced", tc.name, label, left.obs.Role)
						}
					}
				}
				tokens := []identifierSideTokenPair{{FieldID: "chunked.generation", Left: tc.leftTok, Right: tc.rightTok}}
				var bShown genObs
				if bObs != nil {
					bShown = *bObs
				}
				r4NativeAssertShown(t, raw, "r4/native/layout-generation/"+tc.name+"/native", "D02",
					r4NativeShown{body: bShown.intAns.body, header: bShown.intAns.header}, r4NativeShown{body: hObs.intAns.body, header: hObs.intAns.header}, tokens, nil)
				r4NativeAssertShown(t, raw, "r4/native/layout-generation/"+tc.name+"/registry", "D02",
					r4NativeShown{body: bShown.regAns.body, header: bShown.regAns.header}, r4NativeShown{body: hObs.regAns.body, header: hObs.regAns.header}, tokens, nil)
				r4NativeAssertShown(t, raw, "r4/native/layout-generation/"+tc.name+"/dispatch", "D02",
					r4NativeShown{body: bShown.unsubAns.body, header: bShown.unsubAns.header, lines: bShown.logs},
					r4NativeShown{body: hObs.unsubAns.body, header: hObs.unsubAns.header, lines: hObs.logs}, tokens, nil)
			} else {
				r4NativeAssertHead(t, raw, "r4/native/layout-generation/"+tc.name, wObs, bCmp, hObs.obs, r4ComparisonConfig{}, r4ComparisonConfig{})
				if driveAttempts && (hObs.resolveErr != left.resolveErr || hObs.msgErr != left.msgErr || hObs.receiptErr != left.receiptErr || hObs.readCopyErr != left.readCopyErr) {
					t.Errorf("H %s control attempt fields diverged from the %s baseline", tc.name, left.obs.Role)
				}
			}
		})
	}
}

func r4NativeCaseLayoutChecksum(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	warn := r4NativeEnsureWarningStack(t, h)
	var base *identifierRoleStack
	if identifierRunsBase(h) {
		base = h.ensureBaseStack(t)
	}
	raw := r4ExpectsRaw(h)

	t.Run("valid-ordinary-control", func(t *testing.T) {
		const validSid = "r4-p02-sha-valid-ctrl"
		checkValid := func(s *identifierRoleStack) {
			if reg := r4NativeRegisterSession(t, s, validSid, map[string]any{"capabilities": []string{"aside"}}); reg.status != http.StatusOK {
				t.Fatalf("%s register valid control session status=%d", s.Role, reg.status)
			}
			ans := r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/interests/"+validSid), idRefListenerAPIToken, nil)
			if ans.status != http.StatusOK {
				t.Fatalf("%s valid interest read status=%d, want 200", s.Role, ans.status)
			}
		}
		if warn != nil {
			checkValid(warn)
		}
		if base != nil {
			checkValid(base)
		}
		checkValid(head)
	})

	type shaCase struct {
		name      string
		sha       string
		hasLoneCR bool
	}
	cases := []shaCase{
		{name: "interior-cr", sha: "SHAAA\rSHABB", hasLoneCR: true},
		{name: "mixed-cr-crlf", sha: "SHAMXAA\r\r\nSHAMXBB", hasLoneCR: true},
		{name: "ordinary-bad", sha: "SHAORDAA-bad-SHAORDBB", hasLoneCR: false},
		{name: "lf-bad", sha: "SHALFAA\nSHALFBB", hasLoneCR: false},
		{name: "crlf-bad", sha: "SHACLAA\r\nSHACLBB", hasLoneCR: false},
		{name: "literal-bad", sha: `SHABSAA\rSHABSBB`, hasLoneCR: false},
	}

	type shaObs struct {
		intAns         httpAnswer
		regAns         httpAnswer
		unsubAns       httpAnswer
		obs            r4Observation
		resolveError   string
		msgError       string
		receiptError   string
		readCopyError  string
		attempts       r4NativeAttemptSet
		manifestBefore []byte
		manifestAfter  []byte
		unsubLogLines  []string
		proxyPaths     []string
		nativeLogs     r4NativeLogs
	}

	observe := func(t *testing.T, s *identifierRoleStack, issueKey string, tc shaCase) shaObs {
		t.Helper()
		sid := "r4-p02-sha-" + tc.name
		mark := r4NativeLogMarkOf(s)
		r4NativeSeedLiveSessionKV(t, s.Probes.NATSJetStream, sid, "layout checksum session", []string{"aside"})
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", sid, map[string]any{
			"chunked": map[string]any{
				"generation": "ABCDEFGHIJKLMNOPQRSTUVWXYZ",
				"chunks":     1,
				"bytes":      10,
				"sha256":     tc.sha,
			},
		})
		start := time.Now().UTC()
		beforeRaw := r4NativeGetKVBytes(t, s.Probes.NATSJetStream, "envoy_interests", sid)
		s.Probes.ListenerProxy.mu.Lock()
		beforeProxyCalls := len(s.Probes.ListenerProxy.calls)
		s.Probes.ListenerProxy.mu.Unlock()

		intAns, intObs := r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/interests/"+sid), idRefListenerAPIToken, nil)
		regAns, regObs := r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/registry/"+sid), idRefListenerAPIToken, nil)
		unsubAns, unsubObs, unsubLogs := r4NativeSendRouted(t, s, identifierBuiltRequest{
			Method:     http.MethodDelete,
			Path:       "/api/v1/issues/" + issueKey + "/subscribers/" + sid,
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("p02-sha-unsub-" + s.Role + "-" + tc.name),
		}, "/api/v1/issues/{key}/subscribers/{session_id}")
		s.Probes.ListenerProxy.mu.Lock()
		afterCalls := slices.Clone(s.Probes.ListenerProxy.calls[beforeProxyCalls:])
		s.Probes.ListenerProxy.mu.Unlock()
		proxyPaths := make([]string, 0, len(afterCalls))
		for _, c := range afterCalls {
			proxyPaths = append(proxyPaths, c.Method+" "+c.Path)
		}
		resolveErr, msgErr, receiptErr, readCopyErr, attempts := r4NativePostMentionAndMessage(
			t, h, s, issueKey, "session:"+sid, "aside", "d03-"+tc.name)
		afterRaw := r4NativeGetKVBytes(t, s.Probes.NATSJetStream, "envoy_interests", sid)
		lines := r4NativeLogSessionLines(sid)
		nativeLogs := mark.collect(t, lines[:1], lines...)
		nativeLogs.readRevisions(t, s, sid)
		return shaObs{
			intAns:   intAns,
			regAns:   regAns,
			unsubAns: unsubAns,
			obs: r4Observation{
				Role: s.Role,
				Answers: map[string]identifierObservedAnswer{
					"native_interests": intObs,
					"native_registry":  regObs,
					"dispatch_unsub":   unsubObs,
				},
				Probes: map[string]int64{
					"listener_requests": int64(len(proxyPaths)),
				},
				Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
			},
			resolveError:   resolveErr,
			msgError:       msgErr,
			receiptError:   receiptErr,
			readCopyError:  readCopyErr,
			attempts:       attempts,
			manifestBefore: beforeRaw,
			manifestAfter:  afterRaw,
			unsubLogLines:  unsubLogs,
			proxyPaths:     proxyPaths,
			nativeLogs:     nativeLogs,
		}
	}

	hIssue := r4NativeCreateIssue(t, head, "P02 layout checksum")
	var bIssue, wIssue string
	if base != nil {
		bIssue = r4NativeCreateIssue(t, base, "P02 layout checksum")
	}
	if warn != nil {
		wIssue = r4NativeCreateIssue(t, warn, "P02 layout checksum")
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var wObs *r4Observation
			var wLogs *r4NativeLogs
			var bObs, left *shaObs
			var wAttempts *r4NativeAttemptSet
			var wPaths []string
			if warn != nil {
				wo := observe(t, warn, wIssue, tc)
				if wo.intAns.status != http.StatusInternalServerError {
					t.Fatalf("W %s native interests status=%d, want 500", tc.name, wo.intAns.status)
				}
				if !bytes.Equal(wo.manifestBefore, wo.manifestAfter) {
					t.Errorf("W %s: stored KV manifest bytes mutated during read", tc.name)
				}
				wObs = &wo.obs
				wLogs = &wo.nativeLogs
				wAttempts = &wo.attempts
				wPaths = wo.proxyPaths
				left = &wo
			}
			if base != nil {
				bo := observe(t, base, bIssue, tc)
				if bo.intAns.status != http.StatusInternalServerError || bo.regAns.status != http.StatusInternalServerError {
					t.Fatalf("B %s native statuses int=%d reg=%d, want 500/500", tc.name, bo.intAns.status, bo.regAns.status)
				}
				if !bytes.Equal(bo.manifestBefore, bo.manifestAfter) {
					t.Errorf("B %s: stored KV manifest bytes mutated during read", tc.name)
				}
				bObs, left = &bo, &bo
			}
			hObs := observe(t, head, hIssue, tc)
			if hObs.intAns.status != http.StatusInternalServerError || hObs.regAns.status != http.StatusInternalServerError {
				t.Fatalf("H %s native statuses int=%d reg=%d, want 500/500", tc.name, hObs.intAns.status, hObs.regAns.status)
			}
			if !bytes.Equal(hObs.manifestBefore, hObs.manifestAfter) {
				t.Errorf("H %s: stored KV manifest bytes mutated during read", tc.name)
			}
			var bLogs *r4NativeLogs
			var bAttempts *r4NativeAttemptSet
			var bCmp *r4Observation
			if bObs != nil {
				bLogs, bAttempts, bCmp = &bObs.nativeLogs, &bObs.attempts, &bObs.obs
			}
			var permits []r4PermittedTransform
			if tc.hasLoneCR {
				permits = r4NativeLogPermits(r4NativeLogsLeft(wLogs, bLogs), "D03", tc.sha, r4TransformLoneCRToLF)
			}
			r4NativeLogCompare(t, raw, "r4/native/layout-checksum/"+tc.name, wLogs, bLogs, hObs.nativeLogs, permits)
			r4NativeCompareAttemptSets(t, raw, "r4/native/layout-checksum/"+tc.name+"/attempts", wAttempts, bAttempts, hObs.attempts, "D03", tc.sha, r4TransformLoneCRToLF)
			if bObs != nil {
				if !slices.Equal(bObs.proxyPaths, hObs.proxyPaths) {
					t.Errorf("H %s: D03 outbound lookup inputs/counts %v differ from B %v", tc.name, hObs.proxyPaths, bObs.proxyPaths)
				}
				if !slices.Equal(wPaths, bObs.proxyPaths) {
					t.Logf("W/B %s: D03 outbound listener requests differ: W=%v B=%v", tc.name, wPaths, bObs.proxyPaths)
				}
			} else if !slices.Equal(wPaths, hObs.proxyPaths) {
				t.Logf("W/%s %s: D03 outbound listener requests differ: W=%v %s=%v", hObs.obs.Role, tc.name, wPaths, hObs.obs.Role, hObs.proxyPaths)
			}

			_, hIntErr := r4NativeJSONErrorField(t, hObs.intAns.body)
			_, hRegErr := r4NativeJSONErrorField(t, hObs.regAns.body)
			_, hUnsubErr := r4NativeJSONErrorField(t, hObs.unsubAns.body)
			if tc.hasLoneCR && raw {
				r4NativeRequireRawError(t, "H "+tc.name+" native-interests", "D03", bObs.intAns.body, hObs.intAns.body)
				r4NativeRequireRawError(t, "H "+tc.name+" native-registry", "D03", bObs.regAns.body, hObs.regAns.body)
				r4NativeRequireRawError(t, "H "+tc.name+" dispatch-unsub", "D03", bObs.unsubAns.body, hObs.unsubAns.body)
				checksumCopies := func(lines []string) string {
					var copies []string
					for _, line := range lines {
						fields := parseSlogTextLine(line)
						for _, key := range slices.Sorted(maps.Keys(fields)) {
							if strings.Contains(fields[key], "invalid SHA256") {
								copies = append(copies, key+"="+fields[key])
							}
						}
					}
					return strings.Join(copies, "\n")
				}
				r4RequireRaw(t, "H "+tc.name+" dispatch log checksum copies", "D03", checksumCopies(bObs.unsubLogLines), checksumCopies(hObs.unsubLogLines))
				r4NativeAssertHead(t, raw, "r4/native/layout-checksum/"+tc.name, wObs, bCmp, hObs.obs,
					r4ComparisonConfig{},
					r4ComparisonConfig{
						Permitted: []r4PermittedTransform{
							{RuleID: "D03", Location: r4JSONLocation("native_interests", "$.error"), Kind: r4TransformLoneCRToLF, Slot: tc.sha},
							{RuleID: "D03", Location: r4JSONLocation("native_registry", "$.error"), Kind: r4TransformLoneCRToLF, Slot: tc.sha},
							{RuleID: "D03", Location: r4JSONLocation("dispatch_unsub", "$.error"), Kind: r4TransformLoneCRToLF, Slot: tc.sha},
						},
					})
				for label, pair := range map[string][2]string{
					"comment_deliveries.resolve_error": {left.resolveError, hObs.resolveError},
					"message_deliveries.error":         {left.msgError, hObs.msgError},
					"receipt.payload.error":            {left.receiptError, hObs.receiptError},
					"message-read.delivery.error":      {left.readCopyError, hObs.readCopyError},
				} {
					r4RequireRaw(t, "H "+tc.name+" "+label, "D03", pair[0], pair[1])
				}
			} else if tc.hasLoneCR {
				wantSHA := r4NativeLoneCRLineFeeds(tc.sha)
				for label, got := range map[string]string{
					"native-interests":                 hIntErr,
					"native-registry":                  hRegErr,
					"dispatch-unsub":                   hUnsubErr,
					"comment_deliveries.resolve_error": hObs.resolveError,
					"message_deliveries.error":         hObs.msgError,
					"receipt.payload.error":            hObs.receiptError,
					"message-read.delivery.error":      hObs.readCopyError,
				} {
					if strings.Contains(got, r4NativeLoneCRWords) {
						t.Errorf("H %s %s: checksum must stay metadata (LF-converted), not LoneCRWords placeholder", tc.name, label)
					}
					if r4NativeHoldsLoneCR(got) {
						t.Errorf("H %s %s: still holds raw lone CR in checksum diagnostic", tc.name, label)
					}
					if !strings.Contains(got, wantSHA) {
						t.Errorf("H %s %s: does not hold exact lone-CR-to-LF checksum form", tc.name, label)
					}
				}
				for _, line := range hObs.unsubLogLines {
					fields := parseSlogTextLine(line)
					for _, value := range fields {
						if strings.Contains(value, "invalid SHA256") && (!strings.Contains(value, wantSHA) || r4NativeHoldsLoneCR(value)) {
							t.Errorf("H %s dispatch log checksum copy did not retain exact LF form", tc.name)
						}
					}
				}
				r4NativeAssertCompareTriple(t, "r4/native/layout-checksum/"+tc.name, wObs, bCmp, hObs.obs,
					r4ComparisonConfig{},
					r4ComparisonConfig{
						Permitted: []r4PermittedTransform{
							{RuleID: "D03", Location: r4JSONLocation("native_interests", "$.error"), Kind: r4TransformLoneCRToLF, Slot: tc.sha},
							{RuleID: "D03", Location: r4JSONLocation("native_registry", "$.error"), Kind: r4TransformLoneCRToLF, Slot: tc.sha},
							{RuleID: "D03", Location: r4JSONLocation("dispatch_unsub", "$.error"), Kind: r4TransformLoneCRToLF, Slot: tc.sha},
						},
					})
				for label, pair := range map[string][2]string{
					"comment_deliveries.resolve_error": {left.resolveError, hObs.resolveError},
					"message_deliveries.error":         {left.msgError, hObs.msgError},
					"receipt.payload.error":            {left.receiptError, hObs.receiptError},
					"message-read.delivery.error":      {left.readCopyError, hObs.readCopyError},
				} {
					if r4NativeLoneCRLineFeeds(pair[0]) != pair[1] {
						t.Errorf("H %s %s differs from exact lone-CR-to-LF transform of %s", tc.name, label, left.obs.Role)
					}
				}
			} else {
				r4NativeAssertHead(t, raw, "r4/native/layout-checksum/"+tc.name, wObs, bCmp, hObs.obs, r4ComparisonConfig{}, r4ComparisonConfig{})
				if hObs.resolveError != left.resolveError || hObs.msgError != left.msgError ||
					hObs.receiptError != left.receiptError || hObs.readCopyError != left.readCopyError {
					t.Errorf("H %s control changed non-lone-CR checksum attempt diagnostic relative to %s", tc.name, left.obs.Role)
				}
			}
		})
	}
}

func r4NativeCaseDeliveryModeTitle(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	warn := r4NativeEnsureWarningStack(t, h)
	var base *identifierRoleStack
	if identifierRunsBase(h) {
		base = h.ensureBaseStack(t)
	}
	raw := r4ExpectsRaw(h)
	dispatchBearer := r4NativeDispatchBearer(t, h.Rig)

	type dmCase struct {
		name      string
		title     string
		hasLoneCR bool
	}
	cases := []dmCase{
		{name: "lone-cr", title: "DMTITAA\rDMTITBB", hasLoneCR: true},
		{name: "mixed-cr-crlf", title: "DMMXAA\rDMMXMID\r\nDMMXBB", hasLoneCR: true},
		{name: "ordinary", title: "DMORDAA-clean-DMORDBB", hasLoneCR: false},
		{name: "lf", title: "DMLFAA\nDMLFBB", hasLoneCR: false},
		{name: "crlf", title: "DMCLAA\r\nDMCLBB", hasLoneCR: false},
		{name: "literal", title: `DMBSAA\rDMBSBB`, hasLoneCR: false},
	}

	probe := func(t *testing.T, s *identifierRoleStack, tc dmCase) (unadv, unread httpAnswer, obs r4Observation, storedTitle string, logs r4NativeLogs) {
		t.Helper()
		sid := "r4-p02-dm-" + tc.name
		reg := r4NativeRegisterSession(t, s, sid, map[string]any{
			"title":        tc.title,
			"capabilities": []string{"aside"},
		})
		if reg.status != http.StatusOK {
			t.Fatalf("%s register %s: status=%d body=%s", s.Role, sid, reg.status, string(reg.body))
		}
		mark := r4NativeLogMarkOf(s)
		start := time.Now().UTC()
		var unadvObs, unreadObs identifierObservedAnswer
		unadv, unadvObs = r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/send"), dispatchBearer, map[string]any{
			"source":         "dispatch",
			"target_session": sid,
			"message":        "unadvertised delivery mode probe",
			"payload":        `{"delivery":{"mode":"steer"}}`,
		})
		unread, unreadObs = r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/send"), dispatchBearer, map[string]any{
			"source":         "dispatch",
			"target_session": sid,
			"message":        "unreadable delivery mode probe",
			"payload":        `{"delivery":{"mode":"bogus"}}`,
		})
		regGet := r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/registry/"+sid), idRefListenerAPIToken, nil)
		var info struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(regGet.body, &info)
		obs = r4Observation{
			Role: s.Role,
			Answers: map[string]identifierObservedAnswer{
				"unadvertised": unadvObs,
				"unreadable":   unreadObs,
			},
			Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
		}
		return unadv, unread, obs, info.Title, mark.collect(t, nil, r4NativeListenerLog(r4NativeLogSend, "target_session", sid))
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var wObs *r4Observation
			var wLogs *r4NativeLogs
			var bObs *r4Observation
			var bLogs *r4NativeLogs
			var bUnadv, bUnread httpAnswer
			if warn != nil {
				wU, wR, wo, _, wl := probe(t, warn, tc)
				if wU.status < 400 || wR.status < 400 {
					t.Fatalf("W %s expected 4xx refusals, got unadv=%d unread=%d", tc.name, wU.status, wR.status)
				}
				wObs, wLogs = &wo, &wl
			}
			if base != nil {
				var bo r4Observation
				var bl r4NativeLogs
				bUnadv, bUnread, bo, _, bl = probe(t, base, tc)
				if bUnadv.status < 400 || bUnread.status < 400 {
					t.Fatalf("B %s expected 4xx refusals, got unadv=%d unread=%d", tc.name, bUnadv.status, bUnread.status)
				}
				bObs, bLogs = &bo, &bl
			}
			hUnadv, hUnread, hObs, hStoredTitle, hLogs := probe(t, head, tc)
			r4NativeLogCompare(t, raw, "r4/native/delivery-mode-title/"+tc.name, wLogs, bLogs, hLogs, nil)
			if hUnadv.status < 400 || hUnread.status < 400 {
				t.Fatalf("H %s expected 4xx refusals, got unadv=%d unread=%d", tc.name, hUnadv.status, hUnread.status)
			}
			if hStoredTitle != tc.title {
				t.Errorf("H %s: stored listener title mutated (want exact source bytes)", tc.name)
			}
			_, hUnadvErr := r4NativeJSONErrorField(t, hUnadv.body)
			_, hUnreadErr := r4NativeJSONErrorField(t, hUnread.body)

			if tc.hasLoneCR {
				if raw {
					r4NativeRequireRawError(t, "H "+tc.name+" native deliveryModeVerdictFor unadvertised refusal", "D34", bUnadv.body, hUnadv.body)
					r4NativeRequireRawError(t, "H "+tc.name+" native deliveryModeVerdictFor unreadable refusal", "D34", bUnread.body, hUnread.body)
				} else {
					wantTitle := r4NativeLoneCRLineFeeds(tc.title)
					if r4NativeHoldsLoneCR(hUnadvErr) || !strings.Contains(hUnadvErr, wantTitle) {
						t.Errorf("H %s: native deliveryModeVerdictFor unadvertised refusal did not convert title lone CR to LF", tc.name)
					}
					if r4NativeHoldsLoneCR(hUnreadErr) || !strings.Contains(hUnreadErr, wantTitle) {
						t.Errorf("H %s: native deliveryModeVerdictFor unreadable refusal did not convert title lone CR to LF", tc.name)
					}
				}
				r4NativeAssertHead(t, raw, "r4/native/delivery-mode-title/"+tc.name, wObs, bObs, hObs,
					r4ComparisonConfig{},
					r4ComparisonConfig{
						Permitted: []r4PermittedTransform{
							{RuleID: "D34", Location: r4JSONLocation("unadvertised", "$.error"), Kind: r4TransformLoneCRToLF, Slot: tc.title},
							{RuleID: "D34", Location: r4JSONLocation("unreadable", "$.error"), Kind: r4TransformLoneCRToLF, Slot: tc.title},
						},
					})
			} else {
				r4NativeAssertHead(t, raw, "r4/native/delivery-mode-title/"+tc.name, wObs, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{})
			}
		})
	}

	t.Run("post-preflight-capability-drop", func(t *testing.T) {
		const (
			sid   = "r4-d34-cap-drop"
			title = "DMDROPAA\rDMDROPBB"
		)
		driveDrop := func(t *testing.T, role string, input identifierRoleInput) (msgErr, receiptErr string, attempts r4NativeAttemptSet, logs r4NativeLogs) {
			t.Helper()
			eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:  role + "-d34-capdrop",
				Input: input,
				Rig:   h.Rig,
			})
			defer eph.stop(t)
			issueKey := r4NativeCreateIssue(t, eph.Stack, "D34 cap drop")
			if reg := r4NativeRegisterSession(t, eph.Stack, sid, map[string]any{
				"title":        title,
				"capabilities": []string{"aside", "steer"},
			}); reg.status != http.StatusOK {
				t.Fatalf("%s register initial capabilities status=%d", role, reg.status)
			}
			var swapped atomic.Bool
			eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" && swapped.CompareAndSwap(false, true) {
					_ = r4NativeRegisterSession(t, eph.Stack, sid, map[string]any{
						"title":        title,
						"capabilities": []string{"aside"},
					})
				}
				return false
			})
			defer eph.ListenerProxy.SetIntercept(nil)
			mark := r4NativeLogMarkOf(eph.Stack)
			start := time.Now().UTC()
			sendsBefore := eph.Stack.Probes.ListenerProxy.sendRequests.Load()
			msgBody, _ := json.Marshal(map[string]any{
				"body":     "D34 post-preflight steer drop",
				"target":   "session:" + sid,
				"delivery": "steer",
			})
			window := beginR4Window(t, eph.Stack.Pool, role+" cap-drop message")
			mAns, mObs, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
				Method:     http.MethodPost,
				Path:       "/api/v1/issues/" + issueKey + "/messages",
				Body:       string(msgBody),
				Credential: credPersonCookie,
				UserAgent:  h.nextUserAgent("d34-capdrop-" + role),
			})
			if mAns.status != http.StatusCreated {
				t.Fatalf("%s create cap-drop message status=%d", role, mAns.status)
			}
			var mOut struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(mAns.body, &mOut)
			var mPtr, rPtr *string
			r4NativeWaitUntil(t, 10*time.Second, role+" cap-drop message_deliveries.error", func() bool {
				err := eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT error FROM message_deliveries WHERE message_id = $1 ORDER BY attempt ASC LIMIT 1`, mOut.ID).Scan(&mPtr)
				return err == nil && mPtr != nil && *mPtr != ""
			})
			r4NativeWaitUntil(t, 10*time.Second, role+" cap-drop receipt payload.error", func() bool {
				err := eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT payload->>'error' FROM events WHERE type = 'message.delivery' AND payload->>'message_id' = $1 ORDER BY id ASC LIMIT 1`,
					mOut.ID).Scan(&rPtr)
				return err == nil && rPtr != nil && *rPtr != ""
			})
			attempts = r4NativeCaptureAttemptSet(t, eph.Stack, "", mOut.ID, start, sendsBefore)
			attempts.obs.Answers = map[string]identifierObservedAnswer{"message": mObs}
			attempts.planMessage("message", mOut.ID, "session:"+sid, sid, identifierWToBPlannedAttempt{Attempt: 1, Delivery: "steer", State: "failed"})
			r4ObserveWindow(&attempts.obs, "message", window.end(t))
			return *mPtr, *rPtr, attempts, mark.collect(t, nil, r4NativeListenerLog(r4NativeLogSend, "target_session", sid))
		}

		var wAttempts, bAttempts *r4NativeAttemptSet
		var wLogs, bLogs *r4NativeLogs
		var leftRole, leftMsgErr, leftRecErr string
		if identifierRunsWarning(h) {
			wMsgErr, wRecErr, wa, wl := driveDrop(t, "W", h.Inputs.Warning)
			wAttempts, wLogs = &wa, &wl
			leftRole, leftMsgErr, leftRecErr = "W", wMsgErr, wRecErr
		}
		if identifierRunsBase(h) {
			bMsgErr, bRecErr, ba, bl := driveDrop(t, "B", h.Inputs.Base)
			bAttempts, bLogs = &ba, &bl
			leftRole, leftMsgErr, leftRecErr = "B", bMsgErr, bRecErr
		}
		hMsgErr, hRecErr, hAttempts, hLogs := driveDrop(t, "H", h.Inputs.Head)
		r4NativeLogCompare(t, raw, "r4/native/delivery-mode-title/post-preflight-capability-drop", wLogs, bLogs, hLogs, nil)
		r4NativeCompareAttemptSets(t, raw, "r4/native/delivery-mode-title/post-preflight-capability-drop", wAttempts, bAttempts, hAttempts, "D34", title, r4TransformLoneCRToLF)
		if raw {
			r4RequireRaw(t, "H cap-drop message_deliveries.error", "D34", leftMsgErr, hMsgErr)
			r4RequireRaw(t, "H cap-drop receipt payload.error", "D34", leftRecErr, hRecErr)
			return
		}
		wantTitle := r4NativeLoneCRLineFeeds(title)
		if r4NativeHoldsLoneCR(hMsgErr) || !strings.Contains(hMsgErr, wantTitle) {
			t.Errorf("H cap-drop message_deliveries.error did not carry native LF-converted title")
		}
		if r4NativeHoldsLoneCR(hRecErr) || !strings.Contains(hRecErr, wantTitle) {
			t.Errorf("H cap-drop receipt payload.error did not carry native LF-converted title")
		}
		if leftMsgErr != "" && r4NativeLoneCRLineFeeds(leftMsgErr) != hMsgErr {
			t.Errorf("H cap-drop message_deliveries.error differs from exact lone-CR-to-LF transform of %s", leftRole)
		}
		if leftRecErr != "" && r4NativeLoneCRLineFeeds(leftRecErr) != hRecErr {
			t.Errorf("H cap-drop receipt payload.error differs from exact lone-CR-to-LF transform of %s", leftRole)
		}
	})
}

func r4NativeCaseSlotDRead(t *testing.T, h *identifierRefusalsHarness) {
	issues := map[string]string{"H": r4NativeCreateIssue(t, h.ensureHeadStack(t), "P03 slot D read")}
	if identifierRunsBase(h) {
		issues["B"] = r4NativeCreateIssue(t, h.ensureBaseStack(t), "P03 slot D read")
	}
	if identifierRunsWarning(h) {
		issues["W"] = r4NativeCreateIssue(t, r4NativeEnsureWarningStack(t, h), "P03 slot D read")
	}
	for _, form := range r4NativeIdentifierForms("SLDRD") {
		t.Run(form.name, func(t *testing.T) { r4NativeSlotDReadForm(t, h, form, issues) })
	}
}

func r4NativeSlotDReadForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm, issues map[string]string) {
	form.protect(h, "holder")
	head := h.ensureHeadStack(t)
	warn := r4NativeEnsureWarningStack(t, h)
	var base *identifierRoleStack
	if identifierRunsBase(h) {
		base = h.ensureBaseStack(t)
	}
	raw := r4ExpectsRaw(h)

	leftTok, rightTok, holderID := form.left, form.right, form.value
	const roleName = "r4-slotd-read-role"

	type slotDObs struct {
		roleAns     httpAnswer
		obs         r4Observation
		resolveErr  string
		msgErr      string
		receiptErr  string
		readCopyErr string
		attempts    r4NativeAttemptSet
		logs        r4NativeLogs
		claimRev    string
		claim       identifierWToBRoleClaim
	}

	probe := func(t *testing.T, s *identifierRoleStack, issueKey string) slotDObs {
		t.Helper()
		mark := r4NativeLogMarkOf(s)
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})
		roleAns, roleObs := r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/roles/"+roleName+"?include=unresponsive"), idRefListenerAPIToken, nil)
		claimRev := r4NativeRoleClaimRevision(t, s.Probes.NATSJetStream, roleName)
		claim := r4NativeRoleClaimRecord(t, s.Probes.NATSJetStream, roleName)
		resolveErr, msgErr, receiptErr, readCopyErr, attempts := r4NativePostMentionAndMessage(
			t, h, s, issueKey, "role:"+roleName, "aside", "slotd-read")
		attempts.roleRoutes = r4NativeUnrecordedHolderRoutes(roleName, holderID)
		return slotDObs{
			roleAns: roleAns,
			obs: r4Observation{
				Role:    s.Role,
				Answers: map[string]identifierObservedAnswer{"role_get": roleObs},
				Window:  roleObs.Window,
			},
			resolveErr:  resolveErr,
			msgErr:      msgErr,
			receiptErr:  receiptErr,
			readCopyErr: readCopyErr,
			attempts:    attempts,
			logs:        mark.collect(t, nil, r4NativeLogRoleLines(roleName)...),
			claimRev:    claimRev,
			claim:       claim,
		}
	}

	hIssue := issues["H"]
	var wObs *r4Observation
	var wClaimRev string
	var wLogs *r4NativeLogs
	var wAttempts *r4NativeAttemptSet
	var bObs, left *slotDObs
	if warn != nil {
		wo := probe(t, warn, issues["W"])
		if wo.roleAns.status != http.StatusNotFound {
			t.Fatalf("W slot-d/read GET /v1/roles status=%d, want 404", wo.roleAns.status)
		}
		wObs, wClaimRev = &wo.obs, wo.claimRev
		wLogs = &wo.logs
		wAttempts = &wo.attempts
		left = &wo
	}
	if base != nil {
		bo := probe(t, base, issues["B"])
		if bo.roleAns.status != http.StatusNotFound {
			t.Fatalf("B slot-d/read GET /v1/roles status=%d, want 404", bo.roleAns.status)
		}
		bObs, left = &bo, &bo
	}

	hObs := probe(t, head, hIssue)
	var bLogs *r4NativeLogs
	var bAttempts *r4NativeAttemptSet
	var bCmp *r4Observation
	if bObs != nil {
		bLogs, bAttempts, bCmp = &bObs.logs, &bObs.attempts, &bObs.obs
	}
	r4NativeLogCompare(t, raw, "r4/native/slot-d/read/"+form.name, wLogs, bLogs, hObs.logs, nil)
	r4NativeCompareAttemptSets(t, raw, "r4/native/slot-d/read/attempts", wAttempts, bAttempts, hObs.attempts, "D33", holderID, r4TransformWholeIdentifier)
	if hObs.roleAns.status != http.StatusNotFound {
		t.Fatalf("H slot-d/read GET /v1/roles status=%d, want 404", hObs.roleAns.status)
	}
	var parsed struct {
		Error  string `json:"error"`
		Holder string `json:"holder"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(hObs.roleAns.body, &parsed); err != nil {
		t.Fatalf("decode H slot-d/read body: %v", err)
	}
	if parsed.Holder != holderID {
		t.Errorf("H slot-d/read: typed RoleRefusal.Holder must stay as stored")
	}
	if raw {
		r4NativeRequireRawError(t, "H slot-d/read native RoleRefusal.Error", "D33", bObs.roleAns.body, hObs.roleAns.body)
	} else {
		if r4NativeHoldsLoneCR(holderID) && (!strings.Contains(parsed.Error, r4NativeLoneCRWords) || strings.Contains(parsed.Error, leftTok) || strings.Contains(parsed.Error, rightTok)) {
			t.Errorf("H slot-d/read: native RoleRefusal.Error did not protect lone-CR holder with LoneCRWords")
		}
		for label, got := range map[string]string{
			"comment_deliveries.resolve_error": hObs.resolveErr,
			"message_deliveries.error":         hObs.msgErr,
			"receipt.payload.error":            hObs.receiptErr,
			"message-read.delivery.error":      hObs.readCopyErr,
		} {
			if r4NativeHoldsLoneCR(holderID) && (!strings.Contains(got, r4NativeLoneCRWords) || strings.Contains(got, leftTok) || strings.Contains(got, rightTok)) {
				t.Errorf("H slot-d/read %s did not carry protected holder text", label)
			}
		}
	}
	var wb r4ComparisonConfig
	if wObs != nil && bObs != nil {
		r4NativeBindClaimRevision(t, &wb, wClaimRev, bObs.claimRev, "role_get")
	}
	right := hObs.claim
	if bObs != nil {
		right = bObs.claim
	}
	wb = r4NativeWithRoleClaims(wb, right, "role_get")
	bh := r4ComparisonConfig{
		Permitted: []r4PermittedTransform{
			{RuleID: "D33", Location: r4JSONLocation("role_get", "$.error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
		},
	}
	r4NativeBindClaimRevision(t, &bh, left.claimRev, hObs.claimRev, "role_get")
	r4NativeBindClaimedAt(t, &bh, left.claim, hObs.claim, "role_get")
	r4NativeFormTriple(t, raw, form, "r4/native/slot-d/read", wObs, bCmp, hObs.obs, wb, bh)
	for label, pair := range map[string][2]string{
		"comment_deliveries.resolve_error": {left.resolveErr, hObs.resolveErr},
		"message_deliveries.error":         {left.msgErr, hObs.msgErr},
		"receipt.payload.error":            {left.receiptErr, hObs.receiptErr},
		"message-read.delivery.error":      {left.readCopyErr, hObs.readCopyErr},
	} {
		if raw {
			r4RequireRaw(t, "H slot-d/read "+label, "D33", pair[0], pair[1])
		} else if pair[1] != strings.ReplaceAll(pair[0], holderID, form.shown()) {
			t.Errorf("H slot-d/read %s differs from %s with only holder replaced by LoneCRWords", label, left.obs.Role)
		}
	}
}

func r4NativeCaseSlotDPublish(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeIdentifierForms("SLDPB") {
		t.Run(form.name, func(t *testing.T) { r4NativeSlotDPublishForm(t, h, form) })
	}
}

func r4NativeSlotDPublishForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm) {
	form.protect(h, "holder")
	head := h.ensureHeadStack(t)
	warn := r4NativeEnsureWarningStack(t, h)
	var base *identifierRoleStack
	if identifierRunsBase(h) {
		base = h.ensureBaseStack(t)
	}
	raw := r4ExpectsRaw(h)
	dispatchBearer := r4NativeDispatchBearer(t, h.Rig)

	leftTok, rightTok, holderID := form.left, form.right, form.value
	const roleName = "r4-slotd-pub-role"

	claimRevs := map[string]string{}
	claims := map[string]identifierWToBRoleClaim{}
	probe := func(s *identifierRoleStack) (keepFalseDispatch, keepFalseEnvoy httpAnswer, obs r4Observation, logs r4NativeLogs) {
		mark := r4NativeLogMarkOf(s)
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})
		start := time.Now().UTC()
		keepFalse := false
		var dispObs, envObs identifierObservedAnswer
		keepFalseDispatch, dispObs = r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/publish"), dispatchBearer, map[string]any{
			"source":  "dispatch",
			"topic":   "notifications.role." + roleName,
			"message": "slot D publish keep:false dispatch",
			"keep":    &keepFalse,
		})
		keepFalseEnvoy, envObs = r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/publish"), idRefListenerAPIToken, map[string]any{
			"source":  "envoy",
			"topic":   "notifications.role." + roleName,
			"message": "slot D publish keep:false envoy",
			"keep":    &keepFalse,
		})
		claimRevs[s.Role] = r4NativeRoleClaimRevision(t, s.Probes.NATSJetStream, roleName)
		claims[s.Role] = r4NativeRoleClaimRecord(t, s.Probes.NATSJetStream, roleName)
		obs = r4Observation{
			Role: s.Role,
			Answers: map[string]identifierObservedAnswer{
				"dispatch_400": dispObs,
				"envoy_404":    envObs,
			},
			Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
		}
		return keepFalseDispatch, keepFalseEnvoy, obs, mark.collect(t, nil, r4NativeLogRoleLines(roleName)...)
	}

	var wObs *r4Observation
	var wLogs *r4NativeLogs
	var wEnvoy, bEnvoy httpAnswer
	var bObs *r4Observation
	var bLogs *r4NativeLogs
	if warn != nil {
		var wDisp httpAnswer
		var wo r4Observation
		var wl r4NativeLogs
		wDisp, wEnvoy, wo, wl = probe(warn)
		if wDisp.status != http.StatusBadRequest || wEnvoy.status != http.StatusNotFound {
			t.Fatalf("W slot-d/publish unexpected statuses dispatch=%d envoy=%d, want 400/404", wDisp.status, wEnvoy.status)
		}
		wObs, wLogs = &wo, &wl
	}
	left := warn
	if base != nil {
		var bDisp httpAnswer
		var bo r4Observation
		var bl r4NativeLogs
		bDisp, bEnvoy, bo, bl = probe(base)
		if bDisp.status != http.StatusBadRequest || bEnvoy.status != http.StatusNotFound {
			t.Fatalf("B slot-d/publish unexpected statuses dispatch=%d envoy=%d, want 400/404", bDisp.status, bEnvoy.status)
		}
		bObs, bLogs = &bo, &bl
		left = base
	}

	hDisp, hEnvoy, hObs, hLogs := probe(head)
	r4NativeLogCompare(t, raw, "r4/native/slot-d/publish/"+form.name, wLogs, bLogs, hLogs, nil)
	if hDisp.status != http.StatusBadRequest {
		t.Errorf("H slot-d/publish: expected source:dispatch keep:false to refuse 400 first (cmd/listener/api.go:1033), got %d", hDisp.status)
	}
	if hEnvoy.status != http.StatusNotFound {
		t.Fatalf("H slot-d/publish source:envoy status=%d, want 404", hEnvoy.status)
	}
	var parsed struct {
		Error  string `json:"error"`
		Holder string `json:"holder"`
	}
	if err := json.Unmarshal(hEnvoy.body, &parsed); err != nil {
		t.Fatalf("decode H slot-d/publish body: %v", err)
	}
	if parsed.Holder != holderID {
		t.Errorf("H slot-d/publish: typed RoleRefusal.Holder must stay as stored")
	}
	if raw {
		r4NativeRequireRawError(t, "H slot-d/publish native RoleRefusal.Error", "D33", bEnvoy.body, hEnvoy.body)
	} else if r4NativeHoldsLoneCR(holderID) && (!strings.Contains(parsed.Error, r4NativeLoneCRWords) || strings.Contains(parsed.Error, leftTok) || strings.Contains(parsed.Error, rightTok)) {
		t.Errorf("H slot-d/publish: native RoleRefusal.Error did not protect lone-CR holder with LoneCRWords")
	}
	var wb r4ComparisonConfig
	if base != nil && warn != nil {
		r4NativeBindClaimRevision(t, &wb, claimRevs[warn.Role], claimRevs[base.Role], "envoy_404")
	}
	bh := r4ComparisonConfig{
		Permitted: []r4PermittedTransform{
			{RuleID: "D33", Location: r4JSONLocation("envoy_404", "$.error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
		},
	}
	r4NativeBindClaimRevision(t, &bh, claimRevs[left.Role], claimRevs[head.Role], "envoy_404")
	r4NativeBindClaimedAt(t, &bh, claims[left.Role], claims[head.Role], "envoy_404")
	right := head.Role
	if base != nil {
		right = base.Role
	}
	wb = r4NativeWithRoleClaims(wb, claims[right], "envoy_404")
	r4NativeFormTriple(t, raw, form, "r4/native/slot-d/publish", wObs, bObs, hObs, wb, bh)

	t.Run("dispatch-unheld-role-publish", func(t *testing.T) {
		const dispRole = "r4-slotd-disp-pub-role"
		driveDispPublish := func(t *testing.T, role string, input identifierRoleInput, native404Body []byte) (keptState, refusedMsgErr, refusedReceiptErr string, sawPublish int, attempts r4NativeAttemptSet, logs r4NativeLogs) {
			t.Helper()
			eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:  role + "-slotd-pub",
				Input: input,
				Rig:   h.Rig,
			})
			defer eph.stop(t)
			r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", dispRole, map[string]any{
				"holder_session_id":   holderID,
				"claimed_at":          time.Now().UnixMilli(),
				"previous_session_id": "",
			})
			issueKey := r4NativeCreateIssue(t, eph.Stack, "Slot D Dispatch publish")

			var publishCalls atomic.Int64
			var returnNative404 atomic.Bool
			eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"+dispRole) {
					realAns := r4NativeListenerCall(t, eph.Stack.DirectHTTP, http.MethodGet, eph.Stack.Listener.url(r.URL.RequestURI()), idRefListenerAPIToken, nil)
					var bodyMap map[string]any
					if realAns.status == http.StatusNotFound && json.Unmarshal(realAns.body, &bodyMap) == nil {
						bodyMap["answering"] = true
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusNotFound)
						_ = json.NewEncoder(w).Encode(bodyMap)
						return true
					}
				}
				if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish" {
					publishCalls.Add(1)
					if returnNative404.Load() {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write(native404Body)
						return true
					}
				}
				return false
			})
			defer eph.ListenerProxy.SetIntercept(nil)

			mark := r4NativeLogMarkOf(eph.Stack)
			msgBody, _ := json.Marshal(map[string]any{"body": "unheldRoleTarget queued", "target": "role:" + dispRole, "delivery": "aside"})
			queuedWindow := beginR4Window(t, eph.Stack.Pool, role+" unheld role queued message")
			m1, m1Obs, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(msgBody),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("slotd-pub-q-" + role),
			})
			if m1.status != http.StatusCreated {
				t.Fatalf("%s unheldRoleTarget queued create status=%d", role, m1.status)
			}
			var m1Out struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(m1.body, &m1Out)
			r4NativeWaitUntil(t, 10*time.Second, role+" unheldRoleTarget queued attempt", func() bool {
				return eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT state FROM message_deliveries WHERE message_id = $1 ORDER BY attempt ASC LIMIT 1`, m1Out.ID).Scan(&keptState) == nil && keptState != ""
			})
			queuedEffects := queuedWindow.end(t)

			returnNative404.Store(true)
			start := time.Now().UTC()
			sendsBefore := eph.Stack.Probes.ListenerProxy.sendRequests.Load()
			msgBody2, _ := json.Marshal(map[string]any{"body": "unheldRoleTarget refused", "target": "role:" + dispRole, "delivery": "aside"})
			refusedWindow := beginR4Window(t, eph.Stack.Pool, role+" unheld role refused message")
			m2, m2Obs, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(msgBody2),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("slotd-pub-r-" + role),
			})
			if m2.status != http.StatusCreated {
				t.Fatalf("%s unheldRoleTarget refused create status=%d", role, m2.status)
			}
			var m2Out struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(m2.body, &m2Out)
			var errPtr, recPtr *string
			r4NativeWaitUntil(t, 10*time.Second, role+" PublishToRole 404 attempt error", func() bool {
				return eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT error FROM message_deliveries WHERE message_id = $1 ORDER BY attempt ASC LIMIT 1`, m2Out.ID).Scan(&errPtr) == nil && errPtr != nil && *errPtr != ""
			})
			r4NativeWaitUntil(t, 10*time.Second, role+" PublishToRole 404 receipt error", func() bool {
				return eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT payload->>'error' FROM events WHERE type = 'message.delivery' AND payload->>'message_id' = $1 ORDER BY id ASC LIMIT 1`, m2Out.ID).Scan(&recPtr) == nil && recPtr != nil && *recPtr != ""
			})
			attempts = r4NativeCaptureAttemptSet(t, eph.Stack, "", m2Out.ID, start, sendsBefore)
			attempts.obs.Answers = map[string]identifierObservedAnswer{"queued": m1Obs, "refused": m2Obs}
			r4ObserveWindow(&attempts.obs, "queued", queuedEffects)
			r4ObserveWindow(&attempts.obs, "refused", refusedWindow.end(t))
			return keptState, *errPtr, *recPtr, int(publishCalls.Load()), attempts, mark.collect(t, nil, r4NativeLogRoleLines(dispRole)...)
		}

		var wAttempts *r4NativeAttemptSet
		var wLogs *r4NativeLogs
		var leftRole, leftKept, leftMsgErr, leftRecErr string
		if identifierRunsWarning(h) {
			wKept, wMsgErr, wRecErr, wPub, wa, wl := driveDispPublish(t, "W", h.Inputs.Warning, wEnvoy.body)
			if wPub == 0 {
				t.Logf("w-absent: r4/native/slot-d/publish/dispatch-unheld-role-publish/%s W made no POST /v1/messages/publish (kept_state=%q refused_error_sha=%s)",
					form.name, wKept, sha256HexString(wMsgErr)[:12])
			} else {
				wAttempts, wLogs = &wa, &wl
				leftRole, leftKept, leftMsgErr, leftRecErr = "W", wKept, wMsgErr, wRecErr
			}
		}
		var bAttempts *r4NativeAttemptSet
		var bLogs *r4NativeLogs
		if identifierRunsBase(h) {
			bKept, bMsgErr, bRecErr, bPub, ba, bl := driveDispPublish(t, "B", h.Inputs.Base, bEnvoy.body)
			if bPub < 2 {
				t.Fatalf("B expected >=2 POST /v1/messages/publish calls via unheldRoleTarget, got %d", bPub)
			}
			bAttempts, bLogs = &ba, &bl
			leftRole, leftKept, leftMsgErr, leftRecErr = "B", bKept, bMsgErr, bRecErr
		}
		hKept, hMsgErr, hRecErr, hPub, hAttempts, hLogs := driveDispPublish(t, "H", h.Inputs.Head, hEnvoy.body)
		if hPub < 2 {
			t.Fatalf("H expected >=2 POST /v1/messages/publish calls via unheldRoleTarget, got %d", hPub)
		}
		const caseID = "r4/native/slot-d/publish/dispatch-unheld-role-publish"
		if wLogs == nil && bLogs == nil {
			r4NativeHeadUncompared(t, caseID+"/"+form.name, "W predates unheldRoleTarget and production mode runs no B")
		} else {
			r4NativeLogCompare(t, raw, caseID+"/"+form.name, wLogs, bLogs, hLogs, nil)
			r4NativeCompareAttemptSets(t, raw, caseID, wAttempts, bAttempts, hAttempts, "D33", holderID, r4TransformWholeIdentifier)
		}
		if leftKept != "" && hKept != leftKept {
			t.Errorf("H unheldRoleTarget kept state=%q differs from %s=%q", hKept, leftRole, leftKept)
		}
		if raw {
			r4RequireRaw(t, "H Dispatch PublishToRole message_deliveries.error", "D33", leftMsgErr, hMsgErr)
			r4RequireRaw(t, "H Dispatch PublishToRole receipt payload.error", "D33", leftRecErr, hRecErr)
			return
		}
		if r4NativeHoldsLoneCR(holderID) && (!strings.Contains(hMsgErr, r4NativeLoneCRWords) || strings.Contains(hMsgErr, leftTok) || strings.Contains(hMsgErr, rightTok)) {
			t.Errorf("H Dispatch PublishToRole message_deliveries.error did not protect lone-CR holder")
		}
		if r4NativeHoldsLoneCR(holderID) && (!strings.Contains(hRecErr, r4NativeLoneCRWords) || strings.Contains(hRecErr, leftTok) || strings.Contains(hRecErr, rightTok)) {
			t.Errorf("H Dispatch PublishToRole receipt payload.error did not protect lone-CR holder")
		}
		if leftMsgErr != "" && hMsgErr != strings.ReplaceAll(leftMsgErr, holderID, form.shown()) {
			t.Errorf("H Dispatch PublishToRole message_deliveries.error differs from %s with only holder replaced", leftRole)
		}
		if leftRecErr != "" && hRecErr != strings.ReplaceAll(leftRecErr, holderID, form.shown()) {
			t.Errorf("H Dispatch PublishToRole receipt payload.error differs from %s with only holder replaced", leftRole)
		}
	})
}

func r4NativeCaseSlotDSend(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeIdentifierForms("SLDSD") {
		t.Run(form.name, func(t *testing.T) { r4NativeSlotDSendForm(t, h, form) })
	}
}

func r4NativeSlotDSendForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm) {
	form.protect(h, "holder")
	head := h.ensureHeadStack(t)
	warn := r4NativeEnsureWarningStack(t, h)
	var base *identifierRoleStack
	if identifierRunsBase(h) {
		base = h.ensureBaseStack(t)
	}
	raw := r4ExpectsRaw(h)
	dispatchBearer := r4NativeDispatchBearer(t, h.Rig)

	leftTok, rightTok, holderID := form.left, form.right, form.value
	const roleName = "r4-slotd-send-role"

	claimRevs := map[string]string{}
	claims := map[string]identifierWToBRoleClaim{}
	probe := func(s *identifierRoleStack) (httpAnswer, r4Observation, r4NativeLogs) {
		mark := r4NativeLogMarkOf(s)
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})
		ans, obsAns := r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/send"), dispatchBearer, map[string]any{
			"source":         "dispatch",
			"target_session": "r4-slotd-gone-target",
			"role":           roleName,
			"message":        "slot D role-marked send",
		})
		claimRevs[s.Role] = r4NativeRoleClaimRevision(t, s.Probes.NATSJetStream, roleName)
		claims[s.Role] = r4NativeRoleClaimRecord(t, s.Probes.NATSJetStream, roleName)
		return ans, r4Observation{
			Role:    s.Role,
			Answers: map[string]identifierObservedAnswer{"send_404": obsAns},
			Window:  obsAns.Window,
		}, mark.collect(t, nil, r4NativeLogRoleLines(roleName)...)
	}

	var wObs *r4Observation
	var wLogs *r4NativeLogs
	var bObs *r4Observation
	var bLogs *r4NativeLogs
	if warn != nil {
		wAns, wo, wl := probe(warn)
		if wAns.status != http.StatusNotFound {
			t.Fatalf("W slot-d/send status=%d, want 404", wAns.status)
		}
		wObs, wLogs = &wo, &wl
	}
	left := warn
	var bAns httpAnswer
	if base != nil {
		var bo r4Observation
		var bl r4NativeLogs
		bAns, bo, bl = probe(base)
		if bAns.status != http.StatusNotFound {
			t.Fatalf("B slot-d/send status=%d, want 404", bAns.status)
		}
		bObs, bLogs = &bo, &bl
		left = base
	}
	hAns, hObs, hLogs := probe(head)
	r4NativeLogCompare(t, raw, "r4/native/slot-d/send/"+form.name, wLogs, bLogs, hLogs, nil)
	if hAns.status != http.StatusNotFound {
		t.Fatalf("H slot-d/send status=%d, want 404", hAns.status)
	}
	var parsed struct {
		Code   string `json:"code"`
		Error  string `json:"error"`
		Holder string `json:"holder"`
	}
	if err := json.Unmarshal(hAns.body, &parsed); err != nil {
		t.Fatalf("decode H slot-d/send body: %v", err)
	}
	if parsed.Holder != holderID {
		t.Errorf("H slot-d/send: typed RoleRefusal.Holder must stay as stored")
	}
	if raw {
		r4NativeRequireRawError(t, "H slot-d/send native role-marked send refusal", "D33", bAns.body, hAns.body)
	} else if r4NativeHoldsLoneCR(holderID) && (!strings.Contains(parsed.Error, r4NativeLoneCRWords) || strings.Contains(parsed.Error, leftTok) || strings.Contains(parsed.Error, rightTok)) {
		t.Errorf("H slot-d/send: native role-marked send refusal did not protect lone-CR holder with LoneCRWords")
	}
	var wb r4ComparisonConfig
	if base != nil && warn != nil {
		r4NativeBindClaimRevision(t, &wb, claimRevs[warn.Role], claimRevs[base.Role], "send_404")
	}
	bh := r4ComparisonConfig{
		Permitted: []r4PermittedTransform{
			{RuleID: "D33", Location: r4JSONLocation("send_404", "$.error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
		},
	}
	r4NativeBindClaimRevision(t, &bh, claimRevs[left.Role], claimRevs[head.Role], "send_404")
	r4NativeBindClaimedAt(t, &bh, claims[left.Role], claims[head.Role], "send_404")
	right := head.Role
	if base != nil {
		right = base.Role
	}
	wb = r4NativeWithRoleClaims(wb, claims[right], "send_404")
	r4NativeFormTriple(t, raw, form, "r4/native/slot-d/send", wObs, bObs, hObs, wb, bh)

	t.Run("dispatch-role-marked-send", func(t *testing.T) {
		const (
			cleanSid = "r4-slotd-disp-clean"
			dispRole = "r4-slotd-disp-send-role"
		)
		type dispSendObs struct {
			msgID         string
			agedAt        time.Time
			msgErr        string
			recErr        string
			readErr       string
			retryObs      identifierObservedAnswer
			row           r4TableRow
			window        identifierTimeWindow
			nativeRefusal identifierObservedAnswer
			attempts      r4NativeAttemptSet
			recipients    expectedWriteRecipients
			logs          r4NativeLogs
			claimRev      string
			claim         identifierWToBRoleClaim
		}
		driveDispSend := func(t *testing.T, role string, input identifierRoleInput) dispSendObs {
			t.Helper()
			eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:     role + "-slotd-send",
				Input:    input,
				Rig:      h.Rig,
				ExtraEnv: map[string]string{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "1h"},
			})
			defer eph.stop(t)
			r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", dispRole, map[string]any{
				"holder_session_id":   holderID,
				"claimed_at":          time.Now().UnixMilli(),
				"previous_session_id": cleanSid,
			})
			issueKey := r4NativeCreateIssue(t, eph.Stack, "Slot D Dispatch send")
			mark := r4NativeLogMarkOf(eph.Stack)
			start := time.Now().UTC()
			sendsBefore := eph.Stack.Probes.ListenerProxy.sendRequests.Load()
			var nativeRefusal identifierObservedAnswer

			eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"+dispRole) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"role":         dispRole,
						"holder":       cleanSid,
						"holder_state": "live",
						"capabilities": []string{"aside"},
					})
					return true
				}
				if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" && nativeRefusal.Body == nil {
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("%s decode role-marked send request: %v", role, err)
						return false
					}
					callStart := time.Now().UTC()
					answer := r4NativeListenerCall(t, eph.Stack.DirectHTTP, r.Method, eph.Stack.Listener.url(r.URL.RequestURI()), dispatchBearer, body)
					nativeRefusal = r4NativeObservedFromAnswer(r.Method, answer, nil, identifierTimeWindow{Start: callStart, End: time.Now().UTC()}, "")
					for name, values := range answer.header {
						w.Header()[name] = values
					}
					w.WriteHeader(answer.status)
					_, _ = w.Write(answer.body)
					return true
				}
				return false
			})
			defer eph.ListenerProxy.SetIntercept(nil)

			msgBody, _ := json.Marshal(map[string]any{"body": "slot D dispatch direct send", "target": "role:" + dispRole, "delivery": "aside"})
			createWindow := beginR4Window(t, eph.Stack.Pool, role+" role-marked send create")
			mAns, mObs, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(msgBody),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("slotd-dispsend-" + role),
			})
			if mAns.status != http.StatusCreated {
				t.Fatalf("%s create message status=%d", role, mAns.status)
			}
			var mOut struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(mAns.body, &mOut)
			idle := r4NativeAttemptIdleSQL(t, eph.Stack.Pool)
			r4NativeWaitUntil(t, 10*time.Second, role+" role-marked send awaiting role holder", func() bool {
				var st string
				var waits bool
				return eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT d.state, `+idle+` FROM message_deliveries d WHERE d.message_id = $1 AND d.attempt = 1`, mOut.ID).Scan(&st, &waits) == nil && st == "pending" && waits
			})
			createEffects := createWindow.end(t)
			var agedCreatedAt time.Time
			if err := eph.Stack.Pool.QueryRow(context.Background(),
				`UPDATE message_deliveries SET created_at = now() - interval '2 hours' WHERE message_id = $1 AND attempt = 1 RETURNING created_at`, mOut.ID).Scan(&agedCreatedAt); err != nil {
				t.Fatalf("%s age role-marked send attempt: %v", role, err)
			}
			retryStart := time.Now().UTC()
			eventsBefore := r4NativeEventsHighWater(t, eph.Stack)
			retryBody, _ := json.Marshal(map[string]any{"delivery": "aside"})
			retryReq := identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v2/messages/" + mOut.ID + "/deliveries", Body: string(retryBody),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("slotd-dispsend-retry-" + role),
			}
			retryAns, retryObs, _ := r4NativeSendRouted(t, eph.Stack, retryReq, "/api/v2/messages/{id}/deliveries")
			if retryAns.status != http.StatusCreated {
				t.Fatalf("%s retry aged role-marked send status=%d", role, retryAns.status)
			}
			var mPtr, rPtr *string
			var settledState string
			var settledCreatedAt time.Time
			r4NativeWaitUntil(t, 10*time.Second, role+" role-marked send message_deliveries.error", func() bool {
				return eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT state, error, created_at FROM message_deliveries WHERE message_id = $1 AND attempt = 1`, mOut.ID).Scan(&settledState, &mPtr, &settledCreatedAt) == nil && mPtr != nil && *mPtr != ""
			})
			if !settledCreatedAt.Equal(agedCreatedAt) {
				t.Errorf("%s role-marked send settled created_at=%s, want aged %s", role, settledCreatedAt.UTC().Format(time.RFC3339Nano), agedCreatedAt.UTC().Format(time.RFC3339Nano))
			}
			r4NativeWaitUntil(t, 10*time.Second, role+" role-marked send receipt payload.error", func() bool {
				return eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT payload->>'error' FROM events WHERE type = 'message.delivery' AND payload->>'message_id' = $1 ORDER BY id ASC LIMIT 1`, mOut.ID).Scan(&rPtr) == nil && rPtr != nil && *rPtr != ""
			})
			readWindow := beginR4Window(t, eph.Stack.Pool, role+" role-marked send read")
			readAns, readObs, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodGet, Path: "/api/v1/messages/" + mOut.ID,
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("slotd-dispsend-rd-" + role),
			})
			readEffects := readWindow.end(t)
			var msgRead struct {
				Message struct {
					Deliveries []struct {
						Error *string `json:"error"`
					} `json:"deliveries"`
				} `json:"message"`
			}
			if json.Unmarshal(readAns.body, &msgRead) != nil || len(msgRead.Message.Deliveries) == 0 || msgRead.Message.Deliveries[0].Error == nil {
				t.Fatalf("%s GET message missing delivery error", role)
			}
			attempts := r4NativeCaptureAttemptSet(t, eph.Stack, "", mOut.ID, start, sendsBefore)
			attempts.obs.Answers = map[string]identifierObservedAnswer{"create": mObs, "read": readObs}
			attempts.planMessage("create", mOut.ID, "role:"+dispRole, cleanSid, identifierWToBPlannedAttempt{Attempt: 1, Delivery: "aside", State: "pending"})
			r4ObserveWindow(&attempts.obs, "create", createEffects)
			r4ObserveWindow(&attempts.obs, "read", readEffects)
			return dispSendObs{
				msgID:    mOut.ID,
				agedAt:   agedCreatedAt,
				msgErr:   *mPtr,
				recErr:   *rPtr,
				readErr:  *msgRead.Message.Deliveries[0].Error,
				retryObs: retryObs,
				row: r4TableRow{
					Key: "attempt=1",
					Columns: map[string]any{
						"message_id": mOut.ID,
						"state":      settledState,
						"error":      *mPtr,
						"created_at": settledCreatedAt.UTC().Format(time.RFC3339Nano),
					},
				},
				window:        identifierTimeWindow{Start: retryStart, End: time.Now().UTC()},
				nativeRefusal: nativeRefusal,
				attempts:      attempts,
				recipients:    r4NativeRetryWriteRecipients(t, eph.Stack, mOut.ID, dispRole, eventsBefore),
				logs:          mark.collect(t, nil, r4NativeLogRoleLines(dispRole)...),
				claimRev:      r4NativeRoleClaimRevision(t, eph.Stack.Probes.NATSJetStream, dispRole),
				claim:         r4NativeRoleClaimRecord(t, eph.Stack.Probes.NATSJetStream, dispRole),
			}
		}

		agedBind := func(l, r dispSendObs) identifierTimestampBinding {
			return identifierTimestampBinding{
				SourceColumn:  "message_deliveries.created_at",
				LeftExpected:  l.agedAt,
				RightExpected: r.agedAt,
				Preexisting:   true,
			}
		}
		messageBinder := func(t *testing.T, l, r dispSendObs) *identifierIDBinder {
			t.Helper()
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(l.msgID, r.msgID, "messages.id"); err != nil {
				t.Fatalf("bind slot-d/send message id: %v", err)
			}
			return binder
		}
		wbRetry := func(t *testing.T, w, r dispSendObs) r4ComparisonConfig {
			t.Helper()
			cfg := r4ComparisonConfig{
				IDBinder: messageBinder(t, w, r),
				AnswerConfigs: map[string]identifierComparisonConfig{
					"aged_retry": {
						IDPaths:        map[string]string{"$.message_id": "messages.id"},
						TimestampPaths: map[string]identifierTimestampBinding{"$.created_at": agedBind(w, r)},
					},
				},
				TableIDPaths:    map[string]string{"message_deliveries.message_id": "messages.id"},
				TableTimestamps: map[string]identifierTimestampBinding{"message_deliveries.created_at": agedBind(w, r)},
			}
			return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
				c.Fixture.AnswerRecipients = map[string]expectedWriteRecipients{"aged_retry": r.recipients}
			})
		}
		bhRetry := func(t *testing.T, b, r dispSendObs) r4ComparisonConfig {
			t.Helper()
			return r4ComparisonConfig{
				IDBinder: messageBinder(t, b, r),
				AnswerConfigs: map[string]identifierComparisonConfig{
					"aged_retry": {
						IDPaths: map[string]string{
							"$.message_id": "messages.id",
							"$.write_recipients.items[0].attempts[0].item_id": "messages.id",
						},
						TimestampPaths: map[string]identifierTimestampBinding{"$.created_at": agedBind(b, r)},
					},
				},
				TableIDPaths:    map[string]string{"message_deliveries.message_id": "messages.id"},
				TableTimestamps: map[string]identifierTimestampBinding{"message_deliveries.created_at": agedBind(b, r)},
			}
		}
		native := func(role string, d dispSendObs) *r4Observation {
			return &r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{"native": d.nativeRefusal}}
		}
		retry := func(role string, d dispSendObs) *r4Observation {
			return &r4Observation{
				Role:    role,
				Answers: map[string]identifierObservedAnswer{"aged_retry": d.retryObs},
				Tables:  map[string][]r4TableRow{"message_deliveries": {d.row}},
				Window:  d.window,
			}
		}

		var wDisp, bDisp *dispSendObs
		var left dispSendObs
		var leftRole string
		if identifierRunsWarning(h) {
			w := driveDispSend(t, "W", h.Inputs.Warning)
			wDisp, left, leftRole = &w, w, "W"
		}
		if identifierRunsBase(h) {
			b := driveDispSend(t, "B", h.Inputs.Base)
			bDisp, left, leftRole = &b, b, "B"
		}
		headRole := h.Inputs.Head.Role
		hDisp := driveDispSend(t, headRole, h.Inputs.Head)
		for label, pair := range map[string][2]string{
			"message_deliveries.error":    {left.msgErr, hDisp.msgErr},
			"receipt.payload.error":       {left.recErr, hDisp.recErr},
			"message-read.delivery.error": {left.readErr, hDisp.readErr},
		} {
			if pair[1] != pair[0] {
				t.Errorf("H dispatch role-marked send %s changed the pinned-session retry diagnostic relative to %s", label, leftRole)
			}
		}
		if raw {
			r4NativeRequireRawError(t, "H Dispatch role-marked native refusal", "D33", left.nativeRefusal.Body, hDisp.nativeRefusal.Body)
		} else if _, nativeError := r4NativeJSONErrorField(t, hDisp.nativeRefusal.Body); !strings.Contains(nativeError, form.shown()) {
			t.Errorf("H Dispatch role-marked native refusal did not retain the holder display policy")
		}
		wb, bh := r4ComparisonConfig{}, r4ComparisonConfig{Permitted: []r4PermittedTransform{
			{RuleID: "D33", Location: r4JSONLocation("native", "$.error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
		}}
		r4NativeBindClaimRevision(t, &bh, left.claimRev, hDisp.claimRev, "native")
		r4NativeBindClaimedAt(t, &bh, left.claim, hDisp.claim, "native")
		rightClaim := hDisp.claim
		if bDisp != nil {
			rightClaim = bDisp.claim
		}
		wb = r4NativeWithRoleClaims(wb, rightClaim, "native")
		var wNative, wRetry, bNative, bRetry *r4Observation
		var wLogs, bLogs *r4NativeLogs
		var wAttempts, bAttempts *r4NativeAttemptSet
		var retryWB, retryBH r4ComparisonConfig
		if wDisp != nil {
			wNative, wRetry = native("W", *wDisp), retry("W", *wDisp)
			wLogs, wAttempts = &wDisp.logs, &wDisp.attempts
			retryWB = wbRetry(t, *wDisp, hDisp)
		}
		if bDisp != nil {
			if wDisp != nil {
				r4NativeBindClaimRevision(t, &wb, wDisp.claimRev, bDisp.claimRev, "native")
				retryWB = wbRetry(t, *wDisp, *bDisp)
			}
			bNative, bRetry = native("B", *bDisp), retry("B", *bDisp)
			bLogs, bAttempts = &bDisp.logs, &bDisp.attempts
			retryBH = bhRetry(t, *bDisp, hDisp)
		}
		r4NativeFormTriple(t, raw, form, "r4/native/slot-d/send/dispatch-role-marked-send/native", wNative, bNative, *native(headRole, hDisp), wb, bh)
		r4NativeLogCompare(t, raw, "r4/native/slot-d/send/dispatch-role-marked-send/"+form.name, wLogs, bLogs, hDisp.logs, nil)
		r4NativeCompareAttemptSets(t, raw, "r4/native/slot-d/send/dispatch-role-marked-send/pinned-retry", wAttempts, bAttempts, hDisp.attempts, "", "", "")
		r4NativeFormTriple(t, raw, form, "r4/native/slot-d/send/dispatch-role-marked-send", wRetry, bRetry, *retry(headRole, hDisp), retryWB, retryBH)
	})
}

func r4NativeCaseTargetReadRegistry(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeIdentifierForms("TRREG") {
		t.Run(form.name, func(t *testing.T) { r4NativeTargetReadRegistryForm(t, h, form) })
	}
}

func r4NativeTargetReadRegistryForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm) {
	leftTok, rightTk, badID := form.left, form.right, form.value

	type regReadObs struct {
		nativeAns    httpAnswer
		dispatchAns  httpAnswer
		dispatchLogs []string
		obs          r4Observation
		proxyCalls   int
		logs         r4NativeLogs
	}

	probe := func(t *testing.T, role string, input identifierRoleInput) regReadObs {
		t.Helper()
		_, directNATS := testnats.Start(t)
		bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
		bustest.ProvisionURL(t, directNATS, 1)
		proxy := testnats.StartProxy(t, directNATS)

		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d05",
			Input:           input,
			Rig:             h.Rig,
			NATSURL:         directNATS,
			ListenerNATSURL: proxy.URL(),
			DispatchNATSURL: directNATS,
		})
		defer eph.stop(t)
		issueKey := r4NativeCreateIssue(t, eph.Stack, "D05 registry Refresh")
		claimActor, _ := json.Marshal(map[string]string{"kind": "session", "id": badID})
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`UPDATE issues SET claimed_by = $1::jsonb, claimed_at = now() WHERE key = $2`,
			string(claimActor), issueKey); err != nil {
			t.Fatalf("%s D05 seed stored lone-CR claim: %v", role, err)
		}

		r4NativeCutListenerNATS(t, eph.Stack, proxy)
		defer proxy.Restore()
		defer r4HoldEffects(eph.Stack.Pool, r4HeldDeliveries)()

		mark := r4NativeLogMarkOf(eph.Stack)
		start := time.Now().UTC()
		client := &http.Client{Timeout: 15 * time.Second}
		var nativeAns httpAnswer
		var nativeObs identifierObservedAnswer
		r4NativeWaitUntil(t, 30*time.Second, role+" native registry read on a reconnecting listener", func() bool {
			nativeAns, nativeObs = r4NativeListenerCallObserved(t, eph.Stack.Pool, client, http.MethodGet, eph.Stack.Listener.url("/v1/registry/"+url.PathEscape(badID)+"?include=unresponsive"), idRefListenerAPIToken, nil)
			return nativeAns.status == http.StatusServiceUnavailable
		})

		beforeCalls := len(eph.ListenerProxy.Calls())
		claimBody, _ := json.Marshal(map[string]any{"actor": map[string]string{"kind": "session", "id": "r4-d05-contender"}})
		dispAns, dispObs, dispLogs := r4NativeSendRouted(t, eph.Stack, identifierBuiltRequest{
			Method:     http.MethodPost,
			Path:       "/api/v1/issues/" + issueKey + "/claim",
			Body:       string(claimBody),
			Credential: credSharedAgent,
			UserAgent:  h.nextUserAgent("d05-disp-" + role),
		}, "/api/v1/issues/{key}/claim")
		afterCalls := len(eph.ListenerProxy.Calls())
		return regReadObs{
			nativeAns:    nativeAns,
			dispatchAns:  dispAns,
			dispatchLogs: dispLogs,
			obs: r4Observation{
				Role: role,
				Answers: map[string]identifierObservedAnswer{
					"native_reg":     nativeObs,
					"dispatch_claim": dispObs,
				},
				Probes: map[string]int64{"dispatch_proxy_calls": int64(afterCalls - beforeCalls)},
				Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
			},
			proxyCalls: afterCalls - beforeCalls,
			logs:       mark.collect(t, nil, r4NativeLogSessionLines(badID, form.shown())...),
		}
	}

	raw := r4ExpectsRaw(h)
	var wObs *r4Observation
	var wLogs *r4NativeLogs
	if identifierRunsWarning(h) {
		wo := probe(t, "W", h.Inputs.Warning)
		if wo.nativeAns.status != http.StatusServiceUnavailable {
			t.Fatalf("W target-read/registry native status=%d, want 503", wo.nativeAns.status)
		}
		wObs, wLogs = &wo.obs, &wo.logs
	}
	var bObs *regReadObs
	if identifierRunsBase(h) {
		bo := probe(t, "B", h.Inputs.Base)
		if bo.nativeAns.status != http.StatusServiceUnavailable {
			t.Fatalf("B target-read/registry native status=%d, want 503", bo.nativeAns.status)
		}
		if bo.proxyCalls < 1 {
			t.Fatalf("B target-read/registry Dispatch made %d proxy calls, want >=1", bo.proxyCalls)
		}
		bObs = &bo
	}

	hObs := probe(t, "H", h.Inputs.Head)
	if hObs.nativeAns.status != http.StatusServiceUnavailable {
		t.Fatalf("H target-read/registry status=%d, want 503", hObs.nativeAns.status)
	}
	if hObs.proxyCalls < 1 {
		t.Fatalf("H target-read/registry Dispatch made %d proxy calls, want >=1", hObs.proxyCalls)
	}
	_, hErr := r4NativeJSONErrorField(t, hObs.nativeAns.body)
	if !strings.Contains(hErr, "read session ") || !strings.Contains(hErr, "from the bucket") {
		t.Errorf("H target-read/registry: error did not identify SessionRegistry.Refresh read")
	}
	if raw {
		r4NativeRequireRawError(t, "H target-read/registry Refresh timeout diagnostic", "D05", bObs.nativeAns.body, hObs.nativeAns.body)
	} else if !strings.Contains(hErr, form.shown()) {
		t.Errorf("H target-read/registry: Refresh timeout diagnostic did not replace lone-CR session ID with LoneCRWords")
	}
	var bCmp *r4Observation
	var bLogs *r4NativeLogs
	if bObs != nil {
		_, bErr := r4NativeJSONErrorField(t, bObs.nativeAns.body)
		if !strings.Contains(bErr, "read session "+badID+" from the bucket") {
			t.Errorf("B target-read/registry: baseline error did not name raw Refresh read")
		}
		bCmp, bLogs = &bObs.obs, &bObs.logs
	}
	r4NativeFormTriple(t, raw, form, "r4/target-read/registry", wObs, bCmp, hObs.obs,
		r4ComparisonConfig{},
		r4ComparisonConfig{
			Permitted: []r4PermittedTransform{
				{RuleID: "D05", Location: r4JSONLocation("native_reg", "$.error"), Kind: r4TransformWholeIdentifier, Slot: badID},
			},
			AnswerConfigs: map[string]identifierComparisonConfig{
				"dispatch_claim": {R4Permissions: []identifierR4Permission{
					r4NativePathEscapedSlotPerm("D05", "$.error", badID, r4NativeLoneCRWords),
				}},
			},
		})
	var permits []r4PermittedTransform
	if r4NativeHoldsLoneCR(badID) {
		permits = r4NativeLogPermits(r4NativeLogsLeft(wLogs, bLogs), "D05", badID, r4TransformWholeIdentifier)
	}
	r4NativeLogCompare(t, raw, "r4/target-read/registry/"+form.name, wLogs, bLogs, hObs.logs, permits)
	tokens := []identifierSideTokenPair{{FieldID: "session_id", Left: leftTok, Right: rightTk}}
	if r4NativeHoldsLoneCR(badID) {
		var bShown regReadObs
		if bObs != nil {
			bShown = *bObs
		}
		r4NativeAssertShown(t, raw, "r4/target-read/registry/native", "D05",
			r4NativeShown{body: bShown.nativeAns.body, header: bShown.nativeAns.header}, r4NativeShown{body: hObs.nativeAns.body, header: hObs.nativeAns.header}, tokens, nil)
		r4NativeAssertShown(t, raw, "r4/target-read/registry/dispatch", "D05",
			r4NativeShown{body: bShown.dispatchAns.body, header: bShown.dispatchAns.header, lines: bShown.dispatchLogs},
			r4NativeShown{body: hObs.dispatchAns.body, header: hObs.dispatchAns.header, lines: hObs.dispatchLogs}, tokens, nil)
	}
}

const (
	r4NativeMovedRoleCutTries      = 59
	r4NativeMovedRoleDispatchTries = 39
)

const (
	r4NativeMissHolderLapsed    = "holder-lapsed"
	r4NativeMissClaimReadLost   = "claim-read-lost"
	r4NativeMissTargetOvertook  = "target-read-overtaken"
	r4NativeMissTargetLost      = "target-read-lost"
	r4NativeMissTargetRefused   = "target-read-refused"
	r4NativeTargetRefusedBadKey = "target-read-refused-on-a-refused-key"
)

var r4NativeMovedRoleOffPathReads = []struct{ subject, lastBySubj string }{
	{subject: "$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers", lastBySubj: "$KV.envoy_session_consumers.envoy.bucket"},
}

func r4NativeMovedRoleOffPath(seen r4NativeNATSSeen) bool {
	for _, read := range r4NativeMovedRoleOffPathReads {
		if seen.Subject != read.subject {
			continue
		}
		var req struct {
			LastBySubj string `json:"last_by_subj"`
		}
		if json.Unmarshal(seen.Body, &req) == nil && req.LastBySubj == read.lastBySubj {
			return true
		}
	}
	return false
}

func r4NativeMovedRoleCutMisplaced(landing r4NativeNATSCutLanding, isClaim func(subject string, payload []byte) bool, durable string) string {
	if !landing.Fired {
		return "the cut did not fire"
	}
	for _, seen := range landing.InFlight {
		if !r4NativeMovedRoleOffPath(seen) {
			return r4NativeNATSSeenLabel(seen) + " was in flight at the cut"
		}
	}
	claims := 0
	for _, seen := range landing.Answered {
		switch {
		case r4NativeMovedRoleOffPath(seen), r4NativeMovedRoleBackgroundRead(seen, durable):
		case isClaim(seen.Subject, seen.Body):
			claims++
		case claims > 0:
			return r4NativeNATSSeenLabel(seen) + " was answered after the first claim read"
		}
	}
	if claims != 2 {
		return fmt.Sprintf("%d claim reads were answered, not two", claims)
	}
	return ""
}

var r4NativeMovedRoleBackgroundStreamInfos = []string{
	"$JS.API.STREAM.INFO.KV_envoy_roles",
	"$JS.API.STREAM.INFO.KV_envoy_sessions",
	"$JS.API.STREAM.INFO.KV_envoy_interests",
	"$JS.API.STREAM.INFO.KV_envoy_known_sessions",
	"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
}

const r4NativeMissBackgroundStreamInfo = "background-stream-info"

func r4NativeMovedRoleBackgroundRead(seen r4NativeNATSSeen, durable string) bool {
	if len(seen.Body) != 0 {
		return false
	}
	return slices.Contains(r4NativeMovedRoleBackgroundStreamInfos, seen.Subject) || durable != "" && seen.Subject == r4NativeRetentionDurableRead(durable)
}

func r4NativeRetentionDurableRead(durable string) string {
	return "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS." + durable
}

func r4NativeRetentionDurable(t *testing.T, s *identifierRoleStack) string {
	t.Helper()
	var names []string
	for name := range s.Probes.NATSJetStream.ConsumerNames("ENVOY_NOTIFICATIONS") {
		if strings.HasPrefix(name, "keep-to-max-age-g") {
			names = append(names, name)
		}
	}
	if len(names) > 1 {
		t.Fatalf("%s's NATS holds %d retention durables on ENVOY_NOTIFICATIONS: %v", s.Role, len(names), names)
	}
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

func r4NativeLogRetentionDurableReads(t *testing.T, role, durable string, landing r4NativeNATSCutLanding) {
	t.Helper()
	count := func(seen []r4NativeNATSSeen) int {
		n := 0
		for _, s := range seen {
			if durable != "" && len(s.Body) == 0 && s.Subject == r4NativeRetentionDurableRead(durable) {
				n++
			}
		}
		return n
	}
	t.Logf("retention-durable: role=%s durable=%q answered=%d in_flight=%d", role, durable, count(landing.Answered), count(landing.InFlight))
}

func r4NativeMovedRoleBackgroundStreamInfo(landing r4NativeNATSCutLanding, isClaim func(subject string, payload []byte) bool, durable string) bool {
	if len(landing.InFlight) != 1 || !r4NativeMovedRoleBackgroundRead(landing.InFlight[0], durable) {
		return false
	}
	landing.InFlight = nil
	return r4NativeMovedRoleCutMisplaced(landing, isClaim, durable) == ""
}

func r4NativeMovedRoleMiss(role, holder, shown string, status int, errText string) (string, bool) {
	const lost = "bus: a JetStream call: bus: the request was lost with its NATS connection"
	unanswered := contracts.BusUnansweredPrefix + ": "
	target := unanswered + "read role holder session: read session " + shown + " from the bucket: "
	switch {
	case status == http.StatusNotFound && errText == "role "+role+" holder "+shown+" lapsed; claim retained (last seen unavailable)"+
		"; nothing was kept, because the send names no source_session: a kept copy that no session took within its hour would expire with no notice to its sender":
		return r4NativeMissHolderLapsed, true
	case status != http.StatusServiceUnavailable:
		return "", false
	case errText == unanswered+"read role "+role+"'s claim: "+lost,
		errText == unanswered+"read role "+role+"'s claim: "+fmt.Sprintf("read key %s of KV bucket %s from its stream's leader: %s", role, "envoy_roles", lost):
		return r4NativeMissClaimReadLost, true
	case errText == target+"context deadline exceeded":
		return r4NativeMissTargetOvertook, true
	case errText == target+lost,
		errText == target+fmt.Sprintf("read key %s of KV bucket %s from its stream's leader: %s", holder, "envoy_sessions", lost):
		return r4NativeMissTargetLost, true
	case errText == unanswered+"read role holder session: "+fmt.Sprintf("read key %s of KV bucket %s from its stream's leader: %s", holder, "envoy_sessions", "bus: NATS is reconnecting"):
		if r4NativeNATSKeyValid(holder) {
			return r4NativeMissTargetRefused, true
		}
		return r4NativeTargetRefusedBadKey, false
	}
	return "", false
}

func r4NativeMovedRoleHit(holder, shown string, status int, errText string) bool {
	if status != http.StatusServiceUnavailable {
		return false
	}
	for _, named := range []string{shown, holder} {
		if errText == contracts.BusUnansweredPrefix+": read role holder session: read session "+named+
			" from the bucket: bus: NATS is reconnecting: context deadline exceeded" {
			return true
		}
	}
	return false
}

func r4NativeNATSKeyValid(key string) bool {
	if key == "" || key[0] == '.' || key[len(key)-1] == '.' {
		return false
	}
	for i := range len(key) {
		switch c := key[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '/', c == '_', c == '=', c == '.':
		default:
			return false
		}
	}
	return true
}

func r4NativeNATSSeenLabel(seen r4NativeNATSSeen) string {
	var bucket, kind, key string
	switch {
	case strings.HasPrefix(seen.Subject, "$JS.API.DIRECT.GET.KV_"):
		kind = "direct"
		bucket, key, _ = strings.Cut(strings.TrimPrefix(seen.Subject, "$JS.API.DIRECT.GET.KV_"), ".")
	case strings.HasPrefix(seen.Subject, "$JS.API.STREAM.MSG.GET.KV_"):
		kind = "leader"
		bucket = strings.TrimPrefix(seen.Subject, "$JS.API.STREAM.MSG.GET.KV_")
	case strings.HasPrefix(seen.Subject, "$JS.API.STREAM.INFO."):
		parts := strings.SplitN(seen.Subject, ".", 6)
		return strings.Join(parts[:5], ".")
	default:
		parts := strings.SplitN(seen.Subject, ".", 5)
		return strings.Join(parts[:min(4, len(parts))], ".")
	}
	if key == "" {
		var req struct {
			LastBySubj string `json:"last_by_subj"`
		}
		_ = json.Unmarshal(seen.Body, &req)
		key = req.LastBySubj
	}
	return bucket + ":" + kind + ":" + sha256HexString(key)[:8]
}

func r4NativeCutLandingLine(landing r4NativeNATSCutLanding) string {
	label := func(seen []r4NativeNATSSeen) string {
		out := make([]string, 0, len(seen))
		for _, s := range seen {
			out = append(out, r4NativeNATSSeenLabel(s))
		}
		return "[" + strings.Join(out, " ") + "]"
	}
	return fmt.Sprintf("fired=%t answered=%s in_flight=%s", landing.Fired, label(landing.Answered), label(landing.InFlight))
}

func r4NativeLogCutMiss(t *testing.T, side, probe string, s *identifierRoleStack, try int, class, errText string, landing r4NativeNATSCutLanding) {
	t.Helper()
	t.Logf("r4-cut-miss: case=%s side=%s probe=%s stack=%s database=%s try=%d class=%s error_sha=%s record=%s",
		t.Name(), side, probe, s.Role, identifierDatabaseKey(s.DatabaseURL), try, class, sha256HexString(errText)[:12], r4NativeCutLandingLine(landing))
}

const r4NativeMovedRoleHitClass = "reconnect-wait"

var r4NativeMovedRoleClasses = []string{
	r4NativeMovedRoleHitClass,
	r4NativeMissHolderLapsed,
	r4NativeMissClaimReadLost,
	r4NativeMissTargetOvertook,
	r4NativeMissTargetLost,
	r4NativeMissTargetRefused,
	r4NativeMissBackgroundStreamInfo,
}

type r4NativeMovedRoleTry struct {
	status  int
	errText string
	landing r4NativeNATSCutLanding
	class   string
}

func r4NativeMovedRoleTryClass(role, holder, shown string, landing r4NativeNATSCutLanding, isClaim func(subject string, payload []byte) bool, durable string, status int, errText string) (string, string) {
	if r4NativeMovedRoleBackgroundStreamInfo(landing, isClaim, durable) {
		return r4NativeMissBackgroundStreamInfo, ""
	}
	if misplaced := r4NativeMovedRoleCutMisplaced(landing, isClaim, durable); misplaced != "" {
		return "", "the cut fell elsewhere than just after the role's two claim reads: " + misplaced
	}
	if r4NativeMovedRoleHit(holder, shown, status, errText) {
		return r4NativeMovedRoleHitClass, ""
	}
	const neither = "the answer is neither the target read's reconnect wait nor a named miss"
	switch class, missed := r4NativeMovedRoleMiss(role, holder, shown, status, errText); {
	case missed:
		return class, ""
	case class != "":
		return "", neither + ": " + class
	}
	return "", neither
}

type r4NativeMovedRoleMeasure struct {
	side, form, probe, stack string
	tries                    int
	classes                  map[string]int
}

func (m *r4NativeMovedRoleMeasure) add(t *testing.T, try r4NativeMovedRoleTry) {
	t.Helper()
	m.tries++
	m.classes[try.class]++
	t.Logf("r4-capture-measure-try: case=%s side=%s form=%s probe=%s stack=%s try=%d class=%s status=%d error_sha=%s record=%s",
		t.Name(), m.side, m.form, m.probe, m.stack, m.tries, try.class, try.status, sha256HexString(try.errText)[:12], r4NativeCutLandingLine(try.landing))
}

func (m *r4NativeMovedRoleMeasure) counts() string {
	parts := make([]string, 0, 1+len(r4NativeMovedRoleClasses))
	parts = append(parts, fmt.Sprintf("tries=%d", m.tries))
	for _, class := range r4NativeMovedRoleClasses {
		parts = append(parts, fmt.Sprintf("%s=%d", class, m.classes[class]))
	}
	return strings.Join(parts, " ")
}

func (m *r4NativeMovedRoleMeasure) log(t *testing.T) {
	t.Helper()
	t.Logf("r4-capture-measure: case=%s side=%s form=%s probe=%s stack=%s %s", t.Name(), m.side, m.form, m.probe, m.stack, m.counts())
}

func r4NativeSendAnswer(t *testing.T, proxy *r4NativeFaultProxy) (int, string, bool) {
	t.Helper()
	for _, call := range proxy.Calls() {
		if call.Method == http.MethodPost && call.Path == "/v1/messages/send" {
			_, errText := r4NativeJSONErrorField(t, call.Answer)
			return call.Status, errText, true
		}
	}
	return 0, "", false
}

// TestR4NativeMovedRoleCutLandsJustAfterTheTwoClaimReads holds a moved-role try's stand-in check
// to a record whose cut fired just after the role's two claim reads with nothing of the send's in
// flight: a read answered before the claims, the selection bucket's cutover marker read in flight
// or answered between the claims, and a listener timer's stream reads answered between them, as
// run 20261221T150139Z-b96fb564a2b3-3817 recorded, leave it landed. It fails, naming why, a record
// whose cut did not fire, fired before the claim reads or after one, holds a third claim read, a
// read answered between or after the claim reads (a stream read with a body, one of a stream no
// timer reads, another bucket's key), the holder's session read in flight, or in flight a read of
// a bucket no off-path entry names or of another key of the selection bucket.
func TestR4NativeMovedRoleCutLandsJustAfterTheTwoClaimReads(t *testing.T) {
	t.Parallel()
	read := func(bucket, key string) r4NativeNATSSeen {
		return r4NativeNATSSeen{Subject: "$JS.API.STREAM.MSG.GET.KV_" + bucket, Body: []byte(`{"last_by_subj":"$KV.` + bucket + `.` + key + `"}`)}
	}
	claim := read("envoy_roles", "role")
	other := r4NativeNATSSeen{Subject: "$JS.API.STREAM.INFO.KV_envoy_sessions"}
	interestsState := r4NativeNATSSeen{Subject: "$JS.API.STREAM.INFO.KV_envoy_interests"}
	rolesState := r4NativeNATSSeen{Subject: "$JS.API.STREAM.INFO.KV_envoy_roles"}
	bodied := r4NativeNATSSeen{Subject: "$JS.API.STREAM.INFO.KV_envoy_sessions", Body: []byte(`{"subjects_filter":">"}`)}
	unlisted := r4NativeNATSSeen{Subject: "$JS.API.STREAM.INFO.KV_envoy_session_consumers"}
	session := read("envoy_sessions", "holder")
	marker := read("envoy_session_consumers", "envoy.bucket")
	selection := read("envoy_session_consumers", "ses_other")
	interests := read("envoy_interests", "ses_other")
	isClaim := func(subject string, payload []byte) bool {
		return subject == claim.Subject && string(payload) == string(claim.Body)
	}
	for _, c := range []struct {
		name    string
		landing r4NativeNATSCutLanding
		why     string
	}{
		{"just after the two claim reads", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{other, claim, claim}}, ""},
		{"the cutover marker's read in flight", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{other, claim, claim}, InFlight: []r4NativeNATSSeen{marker}}, ""},
		{"the cutover marker's read answered between the claim reads", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, marker, claim}}, ""},
		{"the timers' stream reads answered between the claim reads", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, interestsState, rolesState, claim}}, ""},
		{"no cut", r4NativeNATSCutLanding{Answered: []r4NativeNATSSeen{other, claim, claim}}, "the cut did not fire"},
		{"the cut before the claim reads", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{other}}, "0 claim reads"},
		{"one claim read", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{other, claim}}, "1 claim reads"},
		{"a third claim read", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, claim, claim}}, "3 claim reads"},
		{"a stream read with a body answered between the claim reads", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, bodied, claim}}, r4NativeNATSSeenLabel(bodied) + " was answered after"},
		{"a stream no timer reads answered between the claim reads", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, unlisted, claim}}, r4NativeNATSSeenLabel(unlisted) + " was answered after"},
		{"another bucket's key answered between the claim reads", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, interests, claim}}, r4NativeNATSSeenLabel(interests) + " was answered after"},
		{"the holder's session read answered after the claim reads", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, claim, session}}, r4NativeNATSSeenLabel(session) + " was answered after"},
		{"the holder's session read in flight", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, claim}, InFlight: []r4NativeNATSSeen{session}}, r4NativeNATSSeenLabel(session) + " was in flight"},
		{"another bucket's read in flight", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, claim}, InFlight: []r4NativeNATSSeen{interests}}, r4NativeNATSSeenLabel(interests) + " was in flight"},
		{"another key of the selection bucket in flight", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, claim}, InFlight: []r4NativeNATSSeen{selection}}, r4NativeNATSSeenLabel(selection) + " was in flight"},
	} {
		why := r4NativeMovedRoleCutMisplaced(c.landing, isClaim, "")
		if (why == "") != (c.why == "") || !strings.Contains(why, c.why) {
			t.Errorf("%s: why=%q, want %q", c.name, why, c.why)
		}
	}
}

// TestR4NativeMovedRoleBackgroundStreamInfoIsAMissAloneAfterTheClaimReads holds the background
// stream read's class to a record whose cut fired just after the role's two claim reads with one
// request in flight, a body-less read of the state of the role, session, interest or known-session
// bucket's stream or of the notification stream: such a try is that miss even where the listener
// answered the reconnect wait, and so is the retention durable's body-less read on a stack holding
// that durable, which is set aside too where it was answered between the claim reads. It fails,
// naming why, the same record with a read of another stream's state in flight, one asked with a
// body, one beside the holder's session read or the cutover marker's read, and one whose cut did
// not fire or holds a third claim read; and with another consumer's read, the durable's read on a
// stack without it, in flight or answered, and the durable's read asked with a body.
func TestR4NativeMovedRoleBackgroundStreamInfoIsAMissAloneAfterTheClaimReads(t *testing.T) {
	t.Parallel()
	const role, holder = "r4-d06-moved-role", "TRMVDORDAA-TRMVDORDBB"
	wait := contracts.BusUnansweredPrefix + ": read role holder session: read session " + holder + " from the bucket: bus: NATS is reconnecting: context deadline exceeded"
	read := func(bucket, key string) r4NativeNATSSeen {
		return r4NativeNATSSeen{Subject: "$JS.API.STREAM.MSG.GET.KV_" + bucket, Body: []byte(`{"last_by_subj":"$KV.` + bucket + `.` + key + `"}`)}
	}
	streamInfo := func(stream string) r4NativeNATSSeen {
		return r4NativeNATSSeen{Subject: "$JS.API.STREAM.INFO." + stream}
	}
	claim := read("envoy_roles", role)
	isClaim := func(subject string, payload []byte) bool {
		return subject == claim.Subject && string(payload) == string(claim.Body)
	}
	after := func(inFlight ...r4NativeNATSSeen) r4NativeNATSCutLanding {
		return r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, claim}, InFlight: inFlight}
	}
	for _, stream := range []string{"KV_envoy_roles", "KV_envoy_sessions", "KV_envoy_interests", "KV_envoy_known_sessions", "ENVOY_NOTIFICATIONS"} {
		if class, why := r4NativeMovedRoleTryClass(role, holder, holder, after(streamInfo(stream)), isClaim, "", http.StatusServiceUnavailable, wait); class != r4NativeMissBackgroundStreamInfo || why != "" {
			t.Errorf("%s's stream info alone in flight: class=%q why=%q, want %q", stream, class, why, r4NativeMissBackgroundStreamInfo)
		}
	}
	const durable = "keep-to-max-age-g6"
	held := r4NativeNATSSeen{Subject: r4NativeRetentionDurableRead(durable)}
	if class, why := r4NativeMovedRoleTryClass(role, holder, holder, after(held), isClaim, durable, http.StatusServiceUnavailable, wait); class != r4NativeMissBackgroundStreamInfo || why != "" {
		t.Errorf("the retention durable's read alone in flight on a stack holding it: class=%q why=%q, want %q", class, why, r4NativeMissBackgroundStreamInfo)
	}
	between := r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, held, claim}}
	if class, why := r4NativeMovedRoleTryClass(role, holder, holder, between, isClaim, durable, http.StatusServiceUnavailable, wait); class != r4NativeMovedRoleHitClass || why != "" {
		t.Errorf("the retention durable's read answered between the claim reads on a stack holding it: class=%q why=%q, want %q", class, why, r4NativeMovedRoleHitClass)
	}
	const misplaced = "the cut fell elsewhere than just after the role's two claim reads: "
	roles, other := streamInfo("KV_envoy_roles"), streamInfo("KV_envoy_other")
	filtered := r4NativeNATSSeen{Subject: roles.Subject, Body: []byte(`{"subjects_filter":"$KV.envoy_roles.>"}`)}
	for _, c := range []struct {
		name    string
		landing r4NativeNATSCutLanding
		why     string
	}{
		{"an unnamed stream's info in flight", after(other), misplaced + r4NativeNATSSeenLabel(other) + " was in flight"},
		{"a named stream's info asked with a body", after(filtered), misplaced + r4NativeNATSSeenLabel(filtered) + " was in flight"},
		{"a named stream's info beside the holder's session read", after(roles, read("envoy_sessions", holder)), misplaced + r4NativeNATSSeenLabel(roles) + " was in flight"},
		{"a named stream's info beside the cutover marker's read", after(read("envoy_session_consumers", "envoy.bucket"), roles), misplaced + r4NativeNATSSeenLabel(roles) + " was in flight"},
		{"a named stream's info with no cut", r4NativeNATSCutLanding{Answered: []r4NativeNATSSeen{claim, claim}, InFlight: []r4NativeNATSSeen{roles}}, misplaced + "the cut did not fire"},
		{"a named stream's info after a third claim read", r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, claim, claim}, InFlight: []r4NativeNATSSeen{roles}}, misplaced + r4NativeNATSSeenLabel(roles) + " was in flight"},
	} {
		class, why := r4NativeMovedRoleTryClass(role, holder, holder, c.landing, isClaim, "", http.StatusServiceUnavailable, wait)
		if class != "" || !strings.HasPrefix(why, c.why) {
			t.Errorf("%s: class=%q why=%q, want no class and %q", c.name, class, why, c.why)
		}
	}
	another := r4NativeNATSSeen{Subject: "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.envoy-listener"}
	bodied := r4NativeNATSSeen{Subject: held.Subject, Body: []byte(`{}`)}
	for _, c := range []struct {
		name, durable string
		landing       r4NativeNATSCutLanding
		why           string
	}{
		{"another consumer's read in flight", durable, after(another), misplaced + r4NativeNATSSeenLabel(another) + " was in flight"},
		{"the retention durable's read in flight on a stack without it", "", after(held), misplaced + r4NativeNATSSeenLabel(held) + " was in flight"},
		{"the retention durable's read answered between the claim reads on a stack without it", "", between,
			misplaced + r4NativeNATSSeenLabel(held) + " was answered after the first claim read"},
		{"the retention durable's read asked with a body", durable, after(bodied), misplaced + r4NativeNATSSeenLabel(bodied) + " was in flight"},
	} {
		class, why := r4NativeMovedRoleTryClass(role, holder, holder, c.landing, isClaim, c.durable, http.StatusServiceUnavailable, wait)
		if class != "" || !strings.HasPrefix(why, c.why) {
			t.Errorf("%s: class=%q why=%q, want no class and %q", c.name, class, why, c.why)
		}
	}
}

// TestR4NativeMovedRoleMissNamesEachMissByItsText holds the miss classes to each build's whole
// text: each of the five misses is named, the lost claim and target reads by their leader read's
// text and by BoundedOn's alike, with the holder whole as W and B show it or by its words as H
// shows a lone-CR one, and the target read's reconnect wait, another role, another bucket, another
// status, a lapsed holder with a last-seen time, another holder and a cut text name none. A target
// read refused on the reconnecting connection is a miss only on a holder nats.go's key alphabet
// takes, and is named as no miss on any other.
func TestR4NativeMovedRoleMissNamesEachMissByItsText(t *testing.T) {
	t.Parallel()
	const role, holder = "r4-d06-moved-role", "TRMVDCRAA\rTRMVDCRBB"
	const lost = "bus: a JetStream call: bus: the request was lost with its NATS connection"
	unanswered := contracts.BusUnansweredPrefix + ": "
	lapsed := func(shown, seen string) string {
		return "role " + role + " holder " + shown + " lapsed; claim retained " + seen +
			"; nothing was kept, because the send names no source_session: a kept copy that no session took within its hour would expire with no notice to its sender"
	}
	for _, c := range []struct {
		name, shown string
		status      int
		text, class string
	}{
		{"W's lapsed holder", holder, http.StatusNotFound, lapsed(holder, "(last seen unavailable)"), r4NativeMissHolderLapsed},
		{"H's lapsed holder", r4NativeLoneCRWords, http.StatusNotFound, lapsed(r4NativeLoneCRWords, "(last seen unavailable)"), r4NativeMissHolderLapsed},
		{"a lost claim read", holder, http.StatusServiceUnavailable, unanswered + "read role " + role + "'s claim: " + lost, r4NativeMissClaimReadLost},
		{"an overtaken target read", holder, http.StatusServiceUnavailable, unanswered + "read role holder session: read session " + holder + " from the bucket: context deadline exceeded", r4NativeMissTargetOvertook},
		{"a lost target read", holder, http.StatusServiceUnavailable, unanswered + "read role holder session: read session " + holder + " from the bucket: read key " + holder + " of KV bucket envoy_sessions from its stream's leader: " + lost, r4NativeMissTargetLost},
		{"a lost leader read of the claim", holder, http.StatusServiceUnavailable, unanswered + "read role " + role + "'s claim: read key " + role + " of KV bucket envoy_roles from its stream's leader: " + lost, r4NativeMissClaimReadLost},
		{"a target read BoundedOn lost", r4NativeLoneCRWords, http.StatusServiceUnavailable, unanswered + "read role holder session: read session " + r4NativeLoneCRWords + " from the bucket: " + lost, r4NativeMissTargetLost},
		{"another role's leader claim read", holder, http.StatusServiceUnavailable, unanswered + "read role " + role + "'s claim: read key other of KV bucket envoy_roles from its stream's leader: " + lost, ""},
		{"a leader claim read of another bucket", holder, http.StatusServiceUnavailable, unanswered + "read role " + role + "'s claim: read key " + role + " of KV bucket envoy_sessions from its stream's leader: " + lost, ""},
		{"H's lost target read of W's shown holder", r4NativeLoneCRWords, http.StatusServiceUnavailable, unanswered + "read role holder session: read session " + holder + " from the bucket: " + lost, ""},
		{"the reconnect wait", holder, http.StatusServiceUnavailable, unanswered + "read role holder session: read session " + holder + " from the bucket: bus: NATS is reconnecting: context deadline exceeded", ""},
		{"another role's claim", holder, http.StatusServiceUnavailable, unanswered + "read role other's claim: " + lost, ""},
		{"a lost claim read in a 404", holder, http.StatusNotFound, unanswered + "read role " + role + "'s claim: " + lost, ""},
		{"a lapsed holder in a 503", holder, http.StatusServiceUnavailable, lapsed(holder, "(last seen unavailable)"), ""},
		{"a lapsed holder last seen", holder, http.StatusNotFound, lapsed(holder, "(last seen 1765900000)"), ""},
		{"H's text of W's shown holder", r4NativeLoneCRWords, http.StatusNotFound, lapsed(holder, "(last seen unavailable)"), ""},
		{"a cut text", holder, http.StatusServiceUnavailable, unanswered + "read role holder session: read session " + holder + " from the bucket: context deadline", ""},
	} {
		class, missed := r4NativeMovedRoleMiss(role, holder, c.shown, c.status, c.text)
		if missed != (c.class != "") || class != c.class {
			t.Errorf("%s: class=%q missed=%t, want %q", c.name, class, missed, c.class)
		}
	}
	const ordinary = "TRMVDORDAA-TRMVDORDBB"
	refused := func(key string) string {
		return unanswered + "read role holder session: read key " + key + " of KV bucket envoy_sessions from its stream's leader: bus: NATS is reconnecting"
	}
	if class, missed := r4NativeMovedRoleMiss(role, ordinary, ordinary, http.StatusServiceUnavailable, refused(ordinary)); !missed || class != r4NativeMissTargetRefused {
		t.Errorf("a refused target read of a key nats.go takes: class=%q missed=%t, want %q", class, missed, r4NativeMissTargetRefused)
	}
	if class, missed := r4NativeMovedRoleMiss(role, holder, r4NativeLoneCRWords, http.StatusServiceUnavailable, refused(holder)); missed || class != r4NativeTargetRefusedBadKey {
		t.Errorf("a refused target read of a lone-CR holder: class=%q missed=%t, want %q and no miss", class, missed, r4NativeTargetRefusedBadKey)
	}
	if class, missed := r4NativeMovedRoleMiss(role, ordinary, ordinary, http.StatusServiceUnavailable, refused("TRMVDORDAA-other")); missed || class != "" {
		t.Errorf("a refused target read of another key: class=%q missed=%t, want none", class, missed)
	}
}

// TestR4NativeMovedRoleHitIsTheReconnectWaitByItsText holds the hit to the reconnect wait's whole
// text: the holder as H shows a lone-CR one, as W and B show it, and as a leaking build would,
// with its raw CR, is each a hit, so a leak reaches the case's scans rather than a miss's fatal;
// another holder, another status, another tail and each miss's text are not.
func TestR4NativeMovedRoleHitIsTheReconnectWaitByItsText(t *testing.T) {
	t.Parallel()
	const role, holder = "r4-d06-moved-role", "TRMVDCRAA\rTRMVDCRBB"
	wait := func(named, tail string) string {
		return contracts.BusUnansweredPrefix + ": read role holder session: read session " + named + " from the bucket: " + tail
	}
	const reconnecting = "bus: NATS is reconnecting: context deadline exceeded"
	for _, c := range []struct {
		name, shown string
		status      int
		text        string
		hit         bool
	}{
		{"H's wait of its shown holder", r4NativeLoneCRWords, http.StatusServiceUnavailable, wait(r4NativeLoneCRWords, reconnecting), true},
		{"W's wait of its raw holder", holder, http.StatusServiceUnavailable, wait(holder, reconnecting), true},
		{"a leaking H's wait of the raw holder", r4NativeLoneCRWords, http.StatusServiceUnavailable, wait(holder, reconnecting), true},
		{"the wait of another holder", r4NativeLoneCRWords, http.StatusServiceUnavailable, wait("r4-d06-disp-clean", reconnecting), false},
		{"the wait in a 500", r4NativeLoneCRWords, http.StatusInternalServerError, wait(r4NativeLoneCRWords, reconnecting), false},
		{"the wait cut short", r4NativeLoneCRWords, http.StatusServiceUnavailable, wait(r4NativeLoneCRWords, "bus: NATS is reconnecting"), false},
		{"an overtaken target read", r4NativeLoneCRWords, http.StatusServiceUnavailable, wait(r4NativeLoneCRWords, "context deadline exceeded"), false},
		{"a lost target read", holder, http.StatusServiceUnavailable, wait(holder, "bus: a JetStream call: bus: the request was lost with its NATS connection"), false},
	} {
		if hit := r4NativeMovedRoleHit(holder, c.shown, c.status, c.text); hit != c.hit {
			t.Errorf("%s: hit=%t, want %t", c.name, hit, c.hit)
		}
		if c.hit {
			if class, missed := r4NativeMovedRoleMiss(role, holder, c.shown, c.status, c.text); missed || class != "" {
				t.Errorf("%s: a hit is also the miss %q", c.name, class)
			}
		}
	}
}

// TestR4NativeMovedRoleMeasureCountsEachTryByItsClass holds a moved-role measurement's accounting:
// a try whose cut fell just after the role's two claim reads is classed the hit where its answer is
// the target read's reconnect wait and the miss its text names otherwise, one with a background
// stream read alone in flight is that miss whatever its answer, and the measurement's line counts
// each try once under its class beside the tries it made. It fails, naming why, a try whose
// cut did not fire or fell after one claim read, whether its answer is the hit's or a miss's, and a
// try whose answer names neither: an unnamed text, the wait in a 500, another holder's wait, and the
// refused target read of a holder outside nats.go's key alphabet.
func TestR4NativeMovedRoleMeasureCountsEachTryByItsClass(t *testing.T) {
	t.Parallel()
	const role, holder, loneCR = "r4-d06-moved-role", "TRMVDORDAA-TRMVDORDBB", "TRMVDCRAA\rTRMVDCRBB"
	const lost = "bus: a JetStream call: bus: the request was lost with its NATS connection"
	unanswered := contracts.BusUnansweredPrefix + ": "
	target := func(named string) string {
		return unanswered + "read role holder session: read session " + named + " from the bucket: "
	}
	refused := func(key string) string {
		return unanswered + "read role holder session: read key " + key + " of KV bucket envoy_sessions from its stream's leader: bus: NATS is reconnecting"
	}
	wait := target(holder) + "bus: NATS is reconnecting: context deadline exceeded"
	lapsed := "role " + role + " holder " + holder + " lapsed; claim retained (last seen unavailable)" +
		"; nothing was kept, because the send names no source_session: a kept copy that no session took within its hour would expire with no notice to its sender"
	claim := r4NativeNATSSeen{Subject: "$JS.API.STREAM.MSG.GET.KV_envoy_roles", Body: []byte(`{"last_by_subj":"$KV.envoy_roles.` + role + `"}`)}
	isClaim := func(subject string, payload []byte) bool {
		return subject == claim.Subject && string(payload) == string(claim.Body)
	}
	landed := r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, claim}}

	m := &r4NativeMovedRoleMeasure{side: "H", form: "ordinary", probe: "native", stack: "H-d06", classes: map[string]int{}}
	for _, c := range []struct {
		name   string
		status int
		text   string
		class  string
	}{
		{"the reconnect wait", http.StatusServiceUnavailable, wait, r4NativeMovedRoleHitClass},
		{"the reconnect wait again", http.StatusServiceUnavailable, wait, r4NativeMovedRoleHitClass},
		{"a lapsed holder", http.StatusNotFound, lapsed, r4NativeMissHolderLapsed},
		{"a lost claim read", http.StatusServiceUnavailable, unanswered + "read role " + role + "'s claim: " + lost, r4NativeMissClaimReadLost},
		{"an overtaken target read", http.StatusServiceUnavailable, target(holder) + "context deadline exceeded", r4NativeMissTargetOvertook},
		{"a lost target read", http.StatusServiceUnavailable, target(holder) + lost, r4NativeMissTargetLost},
		{"a refused target read", http.StatusServiceUnavailable, refused(holder), r4NativeMissTargetRefused},
	} {
		class, why := r4NativeMovedRoleTryClass(role, holder, holder, landed, isClaim, "", c.status, c.text)
		if class != c.class || why != "" {
			t.Errorf("%s: class=%q why=%q, want %q", c.name, class, why, c.class)
			continue
		}
		m.add(t, r4NativeMovedRoleTry{status: c.status, errText: c.text, landing: landed, class: class})
	}
	background := r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim, claim}, InFlight: []r4NativeNATSSeen{{Subject: "$JS.API.STREAM.INFO.KV_envoy_sessions"}}}
	if class, why := r4NativeMovedRoleTryClass(role, holder, holder, background, isClaim, "", http.StatusServiceUnavailable, wait); class != r4NativeMissBackgroundStreamInfo || why != "" {
		t.Errorf("the reconnect wait beside a background stream read: class=%q why=%q, want %q", class, why, r4NativeMissBackgroundStreamInfo)
	} else {
		m.add(t, r4NativeMovedRoleTry{status: http.StatusServiceUnavailable, errText: wait, landing: background, class: class})
	}
	const counts = "tries=8 reconnect-wait=2 holder-lapsed=1 claim-read-lost=1 target-read-overtaken=1 target-read-lost=1 target-read-refused=1 background-stream-info=1"
	if got := m.counts(); got != counts {
		t.Errorf("counts=%q, want %q", got, counts)
	}

	const misplaced, neither = "the cut fell elsewhere than just after the role's two claim reads: ", "the answer is neither the target read's reconnect wait nor a named miss"
	for _, c := range []struct {
		name, holder, shown string
		landing             r4NativeNATSCutLanding
		status              int
		text, why           string
	}{
		{"the reconnect wait with no cut", holder, holder, r4NativeNATSCutLanding{Answered: []r4NativeNATSSeen{claim, claim}}, http.StatusServiceUnavailable, wait, misplaced + "the cut did not fire"},
		{"the reconnect wait cut after one claim read", holder, holder, r4NativeNATSCutLanding{Fired: true, Answered: []r4NativeNATSSeen{claim}}, http.StatusServiceUnavailable, wait, misplaced + "1 claim reads"},
		{"a lost target read with no cut", holder, holder, r4NativeNATSCutLanding{Answered: []r4NativeNATSSeen{claim, claim}}, http.StatusServiceUnavailable, target(holder) + lost, misplaced + "the cut did not fire"},
		{"an unnamed answer", holder, holder, landed, http.StatusServiceUnavailable, unanswered + "read role holder session: an answer no order explains", neither},
		{"the reconnect wait in a 500", holder, holder, landed, http.StatusInternalServerError, wait, neither},
		{"another holder's reconnect wait", holder, holder, landed, http.StatusServiceUnavailable, target("r4-d06-disp-clean") + "bus: NATS is reconnecting: context deadline exceeded", neither},
		{"a refused target read of a lone-CR holder", loneCR, r4NativeLoneCRWords, landed, http.StatusServiceUnavailable, refused(loneCR), neither + ": " + r4NativeTargetRefusedBadKey},
	} {
		class, why := r4NativeMovedRoleTryClass(role, c.holder, c.shown, c.landing, isClaim, "", c.status, c.text)
		if class != "" || !strings.HasPrefix(why, c.why) {
			t.Errorf("%s: class=%q why=%q, want no class and %q", c.name, class, why, c.why)
		}
	}
}

func r4NativeCaseTargetReadMovedRoleSend(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeIdentifierForms("TRMVD") {
		t.Run(form.name, func(t *testing.T) { r4NativeTargetReadMovedRoleSendForm(t, h, form) })
	}
}

func r4NativeTargetReadMovedRoleSendForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm) {
	leftTok, rightTok, holderID := form.left, form.right, form.value
	dispatchBearer := r4NativeDispatchBearer(t, h.Rig)
	measure, err := r4NativeCaptureMeasureOf(strings.TrimSpace(os.Getenv(idRefCaptureMeasureEnv)), h.Inputs.DevSelector)
	if err != nil {
		t.Fatal(err)
	}
	raw := r4ExpectsRaw(h)

	makeClaimMatcher := func(roleName string) func(string, []byte) bool {
		wantKey := "$KV.envoy_roles." + roleName
		return func(subject string, payload []byte) bool {
			if subject == "$JS.API.DIRECT.GET.KV_envoy_roles."+wantKey {
				return true
			}
			if subject == "$JS.API.STREAM.MSG.GET.KV_envoy_roles" {
				var req struct {
					LastBySubj string `json:"last_by_subj"`
				}
				return json.Unmarshal(payload, &req) == nil && req.LastBySubj == wantKey
			}
			return false
		}
	}
	shownBy := func(role string) string {
		if role == "H" && !raw {
			return form.shown()
		}
		return holderID
	}
	convertedBy := func(role, roleName string, landing r4NativeNATSCutLanding, isClaim func(string, []byte) bool, durable string, status int, errText string) bool {
		if !raw || role != "H" || !r4NativeHoldsLoneCR(holderID) {
			return false
		}
		_, why := r4NativeMovedRoleTryClass(roleName, holderID, form.shown(), landing, isClaim, durable, status, errText)
		return why == ""
	}
	unnamed := func(text string) string {
		return strconv.Quote(strings.NewReplacer(leftTok, "<L>", rightTok, "<R>").Replace(text))
	}

	probe := func(t *testing.T, role string, input identifierRoleInput) (httpAnswer, r4Observation, r4NativeLogs) {
		t.Helper()
		_, directNATS := testnats.Start(t)
		bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
		bustest.ProvisionURL(t, directNATS, 1)

		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d06",
			Input:           input,
			Rig:             h.Rig,
			NATSURL:         directNATS,
			SkipSeedProject: true,
		})
		defer eph.stop(t)

		natsProxy := eph.Stack.Probes.ListenerNATS
		if natsProxy == nil {
			t.Fatalf("%s ephemeral stack missing Probes.ListenerNATS", role)
		}
		lst := eph.Stack.Listener
		client := &http.Client{Timeout: 15 * time.Second}

		const roleName = "r4-d06-moved-role"
		isClaim := makeClaimMatcher(roleName)
		type nativeTry struct {
			r4NativeMovedRoleTry
			ans  httpAnswer
			obs  identifierObservedAnswer
			mark r4NativeLogMark
		}
		busMark := eph.Stack.Listener.Output.Len()
		sendTry := func(kind string, try int) nativeTry {
			busMark = r4NativeRestoreListenerBus(t, eph.Stack, natsProxy, client, busMark, roleName, unnamed)
			r4NativeResetRoleFixtures(t, eph.Stack.Probes.NATSJetStream, roleName)
			r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
				"holder_session_id":   holderID,
				"claimed_at":          time.Now().UnixMilli(),
				"previous_session_id": "",
			})

			mark := r4NativeLogMarkOf(eph.Stack)
			natsProxy.ArmCutAfter(isClaim, 2)
			ans, obs := r4NativeListenerCallObserved(t, eph.Stack.Pool, client, http.MethodPost, lst.url("/v1/messages/send"), dispatchBearer, map[string]any{
				"source":         "dispatch",
				"target_session": "r4-d06-old-target",
				"role":           roleName,
				"message":        "moved role send",
			})
			landing := natsProxy.CutLanding()
			_, errText := r4NativeJSONErrorField(t, ans.body)
			durable := r4NativeRetentionDurable(t, eph.Stack)
			r4NativeLogRetentionDurableReads(t, role, durable, landing)
			class, why := r4NativeMovedRoleTryClass(roleName, holderID, shownBy(role), landing, isClaim, durable, ans.status, errText)
			if why != "" && convertedBy(role, roleName, landing, isClaim, durable, ans.status, errText) {
				t.Fatalf("%s target-read/moved-role-send %s %d: kept protection (R4 rule D06): the rehearsal head shows the lone-CR holder by its words (status=%d error_sha=%s text=%s)",
					role, kind, try, ans.status, sha256HexString(errText)[:12], unnamed(errText))
			}
			if why != "" {
				t.Fatalf("%s target-read/moved-role-send %s %d: %s (status=%d error_sha=%s text=%s record=%s)",
					role, kind, try, why, ans.status, sha256HexString(errText)[:12], unnamed(errText), r4NativeCutLandingLine(landing))
			}
			return nativeTry{
				r4NativeMovedRoleTry: r4NativeMovedRoleTry{status: ans.status, errText: errText, landing: landing, class: class},
				ans:                  ans,
				obs:                  obs,
				mark:                 mark,
			}
		}
		if measure > 0 {
			m := &r4NativeMovedRoleMeasure{side: role, form: form.name, probe: "native", stack: eph.Stack.Role, classes: map[string]int{}}
			for try := 1; try <= measure; try++ {
				m.add(t, sendTry("measuring try", try).r4NativeMovedRoleTry)
			}
			m.log(t)
		}
		for try := 1; try <= r4NativeMovedRoleCutTries; try++ {
			got := sendTry("try", try)
			if got.class == r4NativeMovedRoleHitClass {
				t.Logf("r4-cut-tries: case=%s side=%s probe=native tries=%d", t.Name(), role, try)
				return got.ans, r4Observation{
					Role:    role,
					Answers: map[string]identifierObservedAnswer{"send_503": got.obs},
					Window:  got.obs.Window,
				}, got.mark.collect(t, nil, r4NativeLogRoleLines(roleName)...)
			}
			r4NativeLogCutMiss(t, role, "native", eph.Stack, try, got.class, got.errText, got.landing)
		}
		t.Fatalf("%s target-read/moved-role-send: each of its %d tries missed the target read", role, r4NativeMovedRoleCutTries)
		return httpAnswer{}, r4Observation{}, r4NativeLogs{}
	}

	var wObs *r4Observation
	var wLogs *r4NativeLogs
	if identifierRunsWarning(h) {
		wAns, wo, wl := probe(t, "W", h.Inputs.Warning)
		if wAns.status != http.StatusServiceUnavailable {
			t.Fatalf("W target-read/moved-role-send status=%d, want 503", wAns.status)
		}
		wObs, wLogs = &wo, &wl
	}
	var bObs *r4Observation
	var bLogs *r4NativeLogs
	var bAns httpAnswer
	if identifierRunsBase(h) {
		var bo r4Observation
		var bl r4NativeLogs
		bAns, bo, bl = probe(t, "B", h.Inputs.Base)
		_, bErr := r4NativeJSONErrorField(t, bAns.body)
		if !strings.Contains(bErr, "read session "+holderID+" from the bucket") {
			t.Errorf("B target-read/moved-role-send: error did not identify RefreshFromLeader read")
		}
		t.Logf("B target-read/moved-role-send status=%d", bAns.status)
		bObs, bLogs = &bo, &bl
	}

	hAns, hObs, hNative := probe(t, "H", h.Inputs.Head)
	r4NativeLogCompare(t, raw, "r4/target-read/moved-role-send/"+form.name, wLogs, bLogs, hNative, nil)
	if hAns.status != http.StatusServiceUnavailable {
		t.Fatalf("H target-read/moved-role-send status=%d, want 503", hAns.status)
	}
	_, hErr := r4NativeJSONErrorField(t, hAns.body)
	if !strings.Contains(hErr, "read session ") || !strings.Contains(hErr, "from the bucket") {
		t.Errorf("H target-read/moved-role-send: error did not identify RefreshFromLeader read")
	}
	if raw {
		r4NativeRequireRawError(t, "H target-read/moved-role-send RefreshFromLeader diagnostic", "D06", bAns.body, hAns.body)
	} else if !strings.Contains(hErr, form.shown()) {
		t.Errorf("H target-read/moved-role-send: RefreshFromLeader diagnostic did not replace lone-CR holder with LoneCRWords")
	}
	r4NativeFormTriple(t, raw, form, "r4/target-read/moved-role-send", wObs, bObs, hObs,
		r4ComparisonConfig{},
		r4ComparisonConfig{
			Permitted: []r4PermittedTransform{
				{RuleID: "D06", Location: r4JSONLocation("send_503", "$.error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
			},
		})
	if r4NativeHoldsLoneCR(holderID) {
		r4NativeAssertShown(t, raw, "r4/target-read/moved-role-send", "D06", r4NativeShown{body: bAns.body, header: bAns.header}, r4NativeShown{body: hAns.body, header: hAns.header},
			[]identifierSideTokenPair{{FieldID: "holder_session_id", Left: leftTok, Right: rightTok}}, nil)
	}

	t.Run("dispatch-message-attempt", func(t *testing.T) {
		const cleanSid = "r4-d06-disp-clean"
		type d06DispObs struct {
			msgErr        string
			attempts      r4NativeAttemptSet
			logs          r4NativeLogs
			dispatchLines []string
		}
		const roleName = "r4-d06-disp-role"
		isClaim := makeClaimMatcher(roleName)
		type d06DispTry struct {
			r4NativeMovedRoleTry
			eph     *r4NativeEphemeralStack
			observe func(t *testing.T) d06DispObs
		}
		dispTry := func(t *testing.T, role string, input identifierRoleInput, kind string, attempt int) d06DispTry {
			t.Helper()
			try := attempt + 1
			_, directNATS := testnats.Start(t)
			bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
			bustest.ProvisionURL(t, directNATS, 1)
			eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:     role + "-d06-disp",
				Input:    input,
				Rig:      h.Rig,
				NATSURL:  directNATS,
				ExtraEnv: map[string]string{"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": "200ms", "DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "1h"},
			})
			issueKey := r4NativeCreateIssue(t, eph.Stack, "D06 Dispatch attempt")
			natsProxy := eph.Stack.Probes.ListenerNATS
			r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
				"holder_session_id":   holderID,
				"claimed_at":          time.Now().UnixMilli(),
				"previous_session_id": cleanSid,
			})
			var armed atomic.Bool
			eph.ListenerProxy.SetIntercept(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"+roleName) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"role":         roleName,
						"holder":       cleanSid,
						"holder_state": "live",
						"capabilities": []string{"aside"},
					})
					return true
				}
				if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" && armed.CompareAndSwap(false, true) {
					natsProxy.ArmCutAfter(isClaim, 2)
				}
				return false
			})
			mark := r4NativeLogMarkOf(eph.Stack)
			start := time.Now().UTC()
			sendsBefore := eph.Stack.Probes.ListenerProxy.sendRequests.Load()
			msgBody, _ := json.Marshal(map[string]any{"body": "D06 dispatch moved role", "target": "role:" + roleName, "delivery": "aside"})
			window := beginR4Window(t, eph.Stack.Pool, role+" D06 dispatch message")
			mAns, mObs, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v1/issues/" + issueKey + "/messages", Body: string(msgBody),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent(fmt.Sprintf("d06-disp-%s-%d", role, attempt)),
			})
			eph.ListenerProxy.SetIntercept(nil)
			if mAns.status != http.StatusCreated {
				t.Fatalf("%s create D06 message status=%d", role, mAns.status)
			}
			var mOut struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(mAns.body, &mOut)
			var mPtr *string
			var settledState string
			var waits bool
			idle := r4NativeAttemptIdleSQL(t, eph.Stack.Pool)
			r4NativeWaitUntil(t, 12*time.Second, role+" D06 message_deliveries outcome", func() bool {
				return eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT d.state, d.error, `+idle+` FROM message_deliveries d WHERE d.message_id = $1 ORDER BY d.attempt ASC LIMIT 1`, mOut.ID).Scan(&settledState, &mPtr, &waits) == nil &&
					((mPtr != nil && *mPtr != "") || (settledState == "pending" && waits && eph.Stack.Probes.ListenerProxy.sendRequests.Load() > sendsBefore))
			})
			landing := natsProxy.CutLanding()
			status, answer, sent := r4NativeSendAnswer(t, eph.ListenerProxy)
			durable := r4NativeRetentionDurable(t, eph.Stack)
			r4NativeLogRetentionDurableReads(t, role, durable, landing)
			class, why := r4NativeMovedRoleTryClass(roleName, holderID, shownBy(role), landing, isClaim, durable, status, answer)
			if why != "" && convertedBy(role, roleName, landing, isClaim, durable, status, answer) {
				t.Fatalf("%s D06 dispatch message %s %d: kept protection (R4 rule D06): the rehearsal head's listener shows the lone-CR holder by its words (sent=%t status=%d error_sha=%s text=%s)",
					role, kind, try, sent, status, sha256HexString(answer)[:12], unnamed(answer))
			}
			if why != "" {
				t.Fatalf("%s D06 dispatch message %s %d: %s (sent=%t status=%d error_sha=%s text=%s record=%s)",
					role, kind, try, why, sent, status, sha256HexString(answer)[:12], unnamed(answer), r4NativeCutLandingLine(landing))
			}
			if class == r4NativeMovedRoleHitClass && settledState == "pending" {
				r4NativeDriveRelayGiveUp(t, eph.Stack, fmt.Sprintf("D06 dispatch message %s %d", kind, try),
					r4NativeGiveUp{messageID: mOut.ID, attempt: 1, minTries: 1, maxTries: 1})
				if err := eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT state, error FROM message_deliveries WHERE message_id = $1 AND attempt = 1`, mOut.ID).Scan(&settledState, &mPtr); err != nil {
					t.Fatalf("%s D06 dispatch message %s %d: read the attempt the relay gave up: %v", role, kind, try, err)
				}
			}
			if class == r4NativeMovedRoleHitClass && (mPtr == nil || *mPtr == "") {
				t.Fatalf("%s D06 dispatch message %s %d: the listener answered the target read's reconnect wait, and Dispatch stored no error on the attempt (state=%s)", role, kind, try, settledState)
			}
			return d06DispTry{
				r4NativeMovedRoleTry: r4NativeMovedRoleTry{status: status, errText: answer, landing: landing, class: class},
				eph:                  eph,
				observe: func(t *testing.T) d06DispObs {
					t.Helper()
					var recPtr *string
					r4NativeWaitUntil(t, 10*time.Second, role+" D06 receipt payload.error", func() bool {
						return eph.Stack.Pool.QueryRow(context.Background(),
							`SELECT payload->>'error' FROM events WHERE type = 'message.delivery' AND payload->>'message_id' = $1 ORDER BY id ASC LIMIT 1`,
							mOut.ID).Scan(&recPtr) == nil && recPtr != nil && *recPtr != ""
					})
					attempts := r4NativeCaptureAttemptSet(t, eph.Stack, "", mOut.ID, start, sendsBefore)
					attempts.obs.Answers = map[string]identifierObservedAnswer{"message": mObs}
					attempts.planMessage("message", mOut.ID, "role:"+roleName, cleanSid, identifierWToBPlannedAttempt{Attempt: 1, Delivery: "aside", State: "pending"})
					r4ObserveWindow(&attempts.obs, "message", window.end(t))
					return d06DispObs{
						msgErr:        *mPtr,
						attempts:      attempts,
						logs:          mark.collect(t, nil, r4NativeLogRoleLines(roleName)...),
						dispatchLines: mark.dispatchLines(),
					}
				},
			}
		}
		driveDisp := func(t *testing.T, role string, input identifierRoleInput) d06DispObs {
			t.Helper()
			if measure > 0 {
				m := &r4NativeMovedRoleMeasure{side: role, form: form.name, probe: "dispatch", stack: role + "-d06-disp", classes: map[string]int{}}
				for attempt := range measure {
					got := dispTry(t, role, input, "measuring try", attempt)
					m.add(t, got.r4NativeMovedRoleTry)
					got.eph.stop(t)
				}
				m.log(t)
			}
			for attempt := range r4NativeMovedRoleDispatchTries {
				got := dispTry(t, role, input, "try", attempt)
				if got.class == r4NativeMovedRoleHitClass {
					t.Logf("r4-cut-tries: case=%s side=%s probe=dispatch tries=%d", t.Name(), role, attempt+1)
					out := got.observe(t)
					got.eph.stop(t)
					return out
				}
				r4NativeLogCutMiss(t, role, "dispatch", got.eph.Stack, attempt+1, got.class, got.errText, got.landing)
				got.eph.stop(t)
			}
			t.Fatalf("%s D06 dispatch message attempt: each of its %d tries missed the target read", role, r4NativeMovedRoleDispatchTries)
			return d06DispObs{}
		}

		var left d06DispObs
		var leftRole string
		var wLogs, bLogs *r4NativeLogs
		var wAttempts, bAttempts *r4NativeAttemptSet
		if identifierRunsWarning(h) {
			wd := driveDisp(t, "W", h.Inputs.Warning)
			wLogs, wAttempts = &wd.logs, &wd.attempts
			left, leftRole = wd, "W"
		}
		if identifierRunsBase(h) {
			bd := driveDisp(t, "B", h.Inputs.Base)
			bLogs, bAttempts = &bd.logs, &bd.attempts
			left, leftRole = bd, "B"
		}
		hDisp := driveDisp(t, "H", h.Inputs.Head)
		if raw {
			r4RequireRaw(t, "H D06 dispatch message_deliveries.error", "D06", left.msgErr, hDisp.msgErr)
		} else {
			if r4NativeHoldsLoneCR(holderID) && (!strings.Contains(hDisp.msgErr, r4NativeLoneCRWords) || strings.Contains(hDisp.msgErr, leftTok) || strings.Contains(hDisp.msgErr, rightTok)) {
				t.Errorf("H D06 dispatch message_deliveries.error did not protect lone-CR holder")
			}
			if left.msgErr != "" && hDisp.msgErr != strings.ReplaceAll(left.msgErr, holderID, form.shown()) {
				t.Errorf("H D06 dispatch message_deliveries.error differs from %s with only holder replaced", leftRole)
			}
		}
		if r4NativeHoldsLoneCR(holderID) {
			r4NativeAssertShown(t, raw, "r4/target-read/moved-role-send/dispatch-message-attempt/"+form.name, "D06",
				r4NativeShown{lines: left.dispatchLines}, r4NativeShown{lines: hDisp.dispatchLines},
				[]identifierSideTokenPair{{FieldID: "holder_session_id", Left: leftTok, Right: rightTok}}, nil)
		}
		r4NativeLogCompare(t, raw, "r4/target-read/moved-role-send/dispatch-message-attempt/"+form.name, wLogs, bLogs, hDisp.logs, nil)
		r4NativeCompareAttemptSets(t, raw, "r4/target-read/moved-role-send/dispatch-message-attempt/"+form.name, wAttempts, bAttempts, hDisp.attempts, "D06", holderID, r4TransformWholeIdentifier)
	})
}

func r4NativeCaseTargetReadNonleaderInterest(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeIdentifierForms("TRNLI") {
		t.Run(form.name, func(t *testing.T) { r4NativeTargetReadNonleaderInterestForm(t, h, form) })
	}
}

func r4NativeTargetReadNonleaderInterestForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm) {
	leftTok, rightTk, badID := form.left, form.right, form.value

	type routeObs struct {
		req        identifierBuiltRequest
		ans        httpAnswer
		obsAns     identifierObservedAnswer
		logLines   []string
		docID      string
		proxyPaths []string
	}

	probe := func(t *testing.T, role string, input identifierRoleInput) (map[string]routeObs, r4Observation, r4NativeLogs) {
		t.Helper()
		_, directNATS := testnats.Start(t)
		bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
		bustest.ProvisionURL(t, directNATS, 1)
		lstProxy := testnats.StartProxy(t, directNATS)

		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d07",
			Input:           input,
			Rig:             h.Rig,
			NATSURL:         directNATS,
			ListenerNATSURL: lstProxy.URL(),
			DispatchNATSURL: directNATS,
		})
		defer eph.stop(t)

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D07 nonleader interest")
		docID := r4NativeCreateProjectDoc(t, eph.Stack, "d07-doc.md", "# D07\n\nBody.\n")

		r4NativeCutListenerNATS(t, eph.Stack, lstProxy)
		defer lstProxy.Restore()
		defer r4HoldEffects(eph.Stack.Pool, r4HeldDeliveries)()

		escID := url.PathEscape(badID)
		routes := []struct {
			name, path, pattern string
		}{
			{"v1-issue", "/api/v1/issues/" + issueKey + "/subscribers/" + escID, "/api/v1/issues/{key}/subscribers/{session_id}"},
			{"v2-issue", "/api/v2/issues/" + issueKey + "/subscribers/" + escID, "/api/v2/issues/{key}/subscribers/{session_id}"},
			{"v1-doc", "/api/v1/artifacts/" + docID + "/subscribers/" + escID, "/api/v1/artifacts/{id}/subscribers/{session_id}"},
			{"v2-doc", "/api/v2/artifacts/" + docID + "/subscribers/" + escID, "/api/v2/artifacts/{id}/subscribers/{session_id}"},
		}

		mark := r4NativeLogMarkOf(eph.Stack)
		start := time.Now().UTC()
		out := make(map[string]routeObs, len(routes))
		answers := make(map[string]identifierObservedAnswer, len(routes))
		for _, rt := range routes {
			before := len(eph.ListenerProxy.Calls())
			req := identifierBuiltRequest{
				Method:     http.MethodDelete,
				Path:       rt.path,
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("d07-" + role + "-" + rt.name),
			}
			ans, obsAns, logLines := r4NativeSendRouted(t, eph.Stack, req, rt.pattern)
			if ans.status != http.StatusServiceUnavailable {
				t.Fatalf("%s %s: status=%d, want 503 ENVOY_UNAVAILABLE", role, rt.name, ans.status)
			}
			calls := eph.ListenerProxy.Calls()[before:]
			paths := make([]string, 0, len(calls))
			for _, c := range calls {
				paths = append(paths, c.Method+" "+c.Path)
			}
			out[rt.name] = routeObs{req: req, ans: ans, obsAns: obsAns, logLines: logLines, proxyPaths: paths, docID: docID}
			answers[rt.name] = obsAns
		}
		obs := r4Observation{
			Role:    role,
			Answers: answers,
			Window:  identifierTimeWindow{Start: start, End: time.Now().UTC()},
		}
		return out, obs, mark.collect(t, nil, r4NativeLogSessionLines(badID, form.shown())...)
	}

	raw := r4ExpectsRaw(h)
	var wOut map[string]routeObs
	var wObs *r4Observation
	var wLogs *r4NativeLogs
	var bOut map[string]routeObs
	var bObs *r4Observation
	var bLogs *r4NativeLogs
	var leftOut map[string]routeObs
	var leftLogs r4NativeLogs
	if identifierRunsWarning(h) {
		var wo r4Observation
		var wl r4NativeLogs
		wOut, wo, wl = probe(t, "W", h.Inputs.Warning)
		wObs, wLogs, leftOut, leftLogs = &wo, &wl, wOut, wl
	}
	if identifierRunsBase(h) {
		var bo r4Observation
		var bl r4NativeLogs
		bOut, bo, bl = probe(t, "B", h.Inputs.Base)
		bObs, bLogs, leftOut, leftLogs = &bo, &bl, bOut, bl
	}
	hOut, hObs, hLogs := probe(t, "H", h.Inputs.Head)

	wantUnfilled := map[string]string{
		"v1-issue": `</api/v2>; rel="successor-version"; title="DELETE /api/v2/issues/{key}/subscribers/{session_id}"`,
		"v1-doc":   `</api/v2>; rel="successor-version"; title="DELETE /api/v2/artifacts/{id}/subscribers/{session_id}"`,
	}
	for _, name := range []string{"v1-issue", "v2-issue", "v1-doc", "v2-doc"} {
		hRes := hOut[name]
		code, hErr := r4NativeJSONErrorField(t, hRes.ans.body)
		if code != "ENVOY_UNAVAILABLE" {
			t.Errorf("H %s: code=%q, want ENVOY_UNAVAILABLE", name, code)
		}
		if strings.Contains(hErr, "from the stream's leader") {
			t.Errorf("H %s: error came from leader read, not non-leader readInterest", name)
		}
		if raw {
			r4NativeRequireRawError(t, "H "+name+" non-leader readInterest refusal", "D07", bOut[name].ans.body, hRes.ans.body)
		} else if !strings.Contains(hErr, "read "+form.shown()+"'s interest record:") {
			t.Errorf("H %s: refusal error did not replace lone-CR session ID in non-leader readInterest", name)
		}
		if wantLink, ok := wantUnfilled[name]; ok && r4NativeHoldsLoneCR(badID) {
			switch gotLink := hRes.ans.header.Get("Link"); {
			case raw && gotLink == wantLink:
				t.Errorf("H %s: kept protection (R4 rule D08): the rehearsal head answers the unfilled successor Link %q", name, gotLink)
			case !raw && gotLink != wantLink:
				t.Errorf("H %s: v1 successor Link=%q, want exact unfilled %q", name, gotLink, wantLink)
			}
		}
		if bOut != nil {
			bRes := bOut[name]
			if !slices.Equal(bRes.proxyPaths, hRes.proxyPaths) {
				t.Errorf("H %s: outbound listener requests %v differ from B %v", name, hRes.proxyPaths, bRes.proxyPaths)
			}
			_, bErr := r4NativeJSONErrorField(t, bRes.ans.body)
			if !strings.Contains(bErr, "read "+badID+"'s interest record:") || strings.Contains(bErr, "from the stream's leader") {
				t.Errorf("B %s: baseline error did not identify non-leader readInterest", name)
			}
		}
		if r4NativeHoldsLoneCR(badID) {
			bRes := bOut[name]
			r4NativeAssertShown(t, raw, "r4/target-read/nonleader-interest/"+name, "D07",
				r4NativeShown{body: bRes.ans.body, header: bRes.ans.header, lines: bRes.logLines},
				r4NativeShown{body: hRes.ans.body, header: hRes.ans.header, lines: hRes.logLines},
				[]identifierSideTokenPair{{FieldID: "session_id", Left: leftTok, Right: rightTk}}, nil)
		}
	}
	wbIDs, bhIDs := newIdentifierIDBinder(), newIdentifierIDBinder()
	if bOut != nil && wOut != nil {
		if err := wbIDs.BindPair(wOut["v1-doc"].docID, bOut["v1-doc"].docID, "artifacts.id"); err != nil {
			t.Fatalf("bind W/B D07 document: %v", err)
		}
	}
	if err := bhIDs.BindPair(leftOut["v1-doc"].docID, hOut["v1-doc"].docID, "artifacts.id"); err != nil {
		t.Fatalf("bind D07 document with the head's: %v", err)
	}
	var hReqs []identifierBuiltRequest
	for _, name := range slices.Sorted(maps.Keys(hOut)) {
		hReqs = append(hReqs, hOut[name].req)
	}
	r4NativeFormTriple(t, raw, form, "r4/target-read/nonleader-interest", wObs, bObs, hObs,
		r4WToBLoneCR(r4ComparisonConfig{IDBinder: wbIDs}, hReqs...),
		r4ComparisonConfig{
			IDBinder: bhIDs,
			Permitted: []r4PermittedTransform{
				{RuleID: "D08", Location: r4HeaderLocation("v1-issue", "Link"), Kind: r4TransformUnfilledSuccessorLink, Expected: wantUnfilled["v1-issue"]},
				{RuleID: "D08", Location: r4HeaderLocation("v1-doc", "Link"), Kind: r4TransformUnfilledSuccessorLink, Expected: wantUnfilled["v1-doc"]},
			},
			AnswerConfigs: map[string]identifierComparisonConfig{
				"v1-issue": {R4Permissions: []identifierR4Permission{r4NativePathEscapedSlotPerm("D07", "$.error", badID, r4NativeLoneCRWords)}},
				"v2-issue": {R4Permissions: []identifierR4Permission{r4NativePathEscapedSlotPerm("D07", "$.error", badID, r4NativeLoneCRWords)}},
				"v1-doc":   {R4Permissions: []identifierR4Permission{r4NativePathEscapedSlotPerm("D07", "$.error", badID, r4NativeLoneCRWords)}},
				"v2-doc":   {R4Permissions: []identifierR4Permission{r4NativePathEscapedSlotPerm("D07", "$.error", badID, r4NativeLoneCRWords)}},
			},
		})
	var permits []r4PermittedTransform
	if r4NativeHoldsLoneCR(badID) {
		permits = r4NativeLogPermits(leftLogs, "D07", badID, r4TransformWholeIdentifier)
	}
	r4NativeLogCompare(t, raw, "r4/target-read/nonleader-interest/"+form.name, wLogs, bLogs, hLogs, permits)
}

func r4NativeCaseTargetReadHolderBucketOpen(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeIdentifierForms("TRBKT") {
		t.Run(form.name, func(t *testing.T) { r4NativeTargetReadHolderBucketOpenForm(t, h, form) })
	}
}

func r4NativeTargetReadHolderBucketOpenForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm) {
	leftTok, rightTok, holderID := form.left, form.right, form.value
	const roleName = "r4-d09-bucket-open-role"
	raw := r4ExpectsRaw(h)
	headShown := form.shown()
	if raw {
		headShown = holderID
	}

	type bucketOpenObs struct {
		issueKey     string
		publishErr   string
		otherSent    bool
		openWasHeld  bool
		logLines     []string
		outboxHasLog bool
		obs          r4Observation
		logs         r4NativeLogs
	}

	probe := func(t *testing.T, role string, input identifierRoleInput) bucketOpenObs {
		t.Helper()
		_, directNATS := testnats.Start(t)
		bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
		bustest.ProvisionURL(t, directNATS, 1)
		dispNATSProxy := testnats.StartProxy(t, directNATS)

		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d09",
			Input:           input,
			Rig:             h.Rig,
			NATSURL:         directNATS,
			ListenerNATSURL: directNATS,
			DispatchNATSURL: dispNATSProxy.URL(),
		})
		defer eph.stop(t)

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D09 holder bucket open")
		routeBody, _ := json.Marshal(map[string]any{"route": "role:" + roleName})
		routeAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodPatch,
			Path:       "/api/v1/issues/" + issueKey,
			Body:       string(routeBody),
			Credential: credPersonCookie,
			UserAgent:  h.nextUserAgent("d09-route-" + role),
		})
		if routeAns.status != http.StatusOK {
			t.Fatalf("%s D09 set issue route status=%d", role, routeAns.status)
		}
		r4NativeWaitUntil(t, 10*time.Second, role+" D09 issue.updated published before seeding role claim", func() bool {
			var pub bool
			return eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT published_at IS NOT NULL FROM events WHERE issue_key = $1 AND type = 'issue.updated' ORDER BY id DESC LIMIT 1`,
				issueKey).Scan(&pub) == nil && pub
		})
		r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})
		held := dispNATSProxy.Withhold("$JS.API.STREAM.INFO.KV_envoy_sessions", "")
		defer held.Release()
		defer r4HoldEffects(eph.Stack.Pool, r4HeldPublication)()

		mark := r4NativeLogMarkOf(eph.Stack)
		start := time.Now().UTC()
		beforeLen := len(eph.Stack.Process.Output.String())
		cmtBody, _ := json.Marshal(map[string]any{"body": "D09 role route comment"})
		window := beginR4Window(t, eph.Stack.Pool, role+" D09 comment")
		cmtAns, cmtObs, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
			Method:     http.MethodPost,
			Path:       "/api/v1/issues/" + issueKey + "/comments",
			Body:       string(cmtBody),
			Credential: credPersonCookie,
			UserAgent:  h.nextUserAgent("d09-cmt-" + role),
		})
		if cmtAns.status != http.StatusCreated {
			t.Fatalf("%s D09 create comment status=%d", role, cmtAns.status)
		}

		var publishErr string
		var publishedDests []string
		var attemptCount int
		var stillUnpublished, hasNextAttempt bool
		r4NativeWaitUntil(t, 15*time.Second, role+" comment.created events.publish_error recorded after Buckets.Holder timeout", func() bool {
			var pe *string
			var dests []string
			var attempts int
			var unpub, hasNext bool
			err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT publish_error, published_destinations, attempt_count, published_at IS NULL, next_attempt_at IS NOT NULL FROM events WHERE issue_key = $1 AND type = 'comment.created' AND publish_error IS NOT NULL ORDER BY id DESC LIMIT 1`,
				issueKey).Scan(&pe, &dests, &attempts, &unpub, &hasNext)
			if err == nil && pe != nil && *pe != "" {
				publishErr = *pe
				publishedDests = dests
				attemptCount = attempts
				stillUnpublished = unpub
				hasNextAttempt = hasNext
				return true
			}
			return false
		})
		effects := window.end(t)
		if attemptCount < 1 || !stillUnpublished || !hasNextAttempt {
			t.Errorf("%s target-read/holder-bucket-open: backed-off event retry state invalid (attempt_count=%d unpublished=%v next_attempt=%v)",
				role, attemptCount, stillUnpublished, hasNextAttempt)
		}

		var openWasHeld bool
		select {
		case <-held.Held():
			openWasHeld = true
		default:
		}
		wantIssueTopic := "notifications.dispatch.issue." + issueKey + ".comment.created"
		otherSent := slices.Contains(publishedDests, wantIssueTopic)
		if ans, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/v1/issues/" + issueKey, Credential: credPersonCookie,
			UserAgent: h.nextUserAgent("d09-log-" + role),
		}); ans.status != http.StatusOK {
			t.Fatalf("%s D09 read issue after its outbox line status=%d", role, ans.status)
		}
		var eventID int64
		if err := eph.Stack.Pool.QueryRow(context.Background(),
			`SELECT id FROM events WHERE issue_key = $1 AND type = 'comment.created' ORDER BY id DESC LIMIT 1`, issueKey).Scan(&eventID); err != nil {
			t.Fatalf("%s D09 read comment.created event id: %v", role, err)
		}
		eventKey := strconv.FormatInt(eventID, 10)
		logs := mark.collect(t, nil, r4NativeDispatchLog(r4NativeLogHolderWait, "event_id", eventKey))
		logs.events["comment.created"] = eventKey
		for stream, lines := range logs.streams {
			logs.streams[stream] = lines[:1]
		}

		var logLines []string
		out := eph.Stack.Process.Output.String()
		if beforeLen <= len(out) {
			logLines = strings.Split(out[beforeLen:], "\n")
		}
		var hasWords bool
		for _, line := range logLines {
			if strings.Contains(line, "dispatch outbox:") && strings.Contains(parseSlogTextLine(line)["error"], headShown) {
				hasWords = true
				break
			}
		}
		destsAny := make([]any, len(publishedDests))
		for i, d := range publishedDests {
			destsAny[i] = d
		}
		rows := []r4TableRow{{
			Key: "event=comment.created",
			Columns: map[string]any{
				"publish_error":          publishErr,
				"published_destinations": destsAny,
			},
		}}
		obs := r4Observation{
			Role:    role,
			Tables:  map[string][]r4TableRow{"events": rows},
			Answers: map[string]identifierObservedAnswer{"comment": cmtObs},
			Probes: map[string]int64{
				"published_dest_count": int64(len(publishedDests)),
				"backed_off":           1,
			},
			Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
		}
		r4ObserveWindow(&obs, "comment", effects)
		return bucketOpenObs{
			publishErr:   publishErr,
			otherSent:    otherSent,
			openWasHeld:  openWasHeld,
			logLines:     logLines,
			outboxHasLog: hasWords,
			logs:         logs,
			obs:          obs,
			issueKey:     issueKey,
		}
	}

	var wObs *r4Observation
	var wLogs *r4NativeLogs
	if identifierRunsWarning(h) {
		wo := probe(t, "W", h.Inputs.Warning)
		if !wo.openWasHeld || !wo.otherSent {
			t.Fatalf("W target-read/holder-bucket-open: openWasHeld=%v otherSent=%v, want true/true", wo.openWasHeld, wo.otherSent)
		}
		wObs, wLogs = &wo.obs, &wo.logs
	}
	var bo bucketOpenObs
	var bObs *r4Observation
	var bLogs *r4NativeLogs
	if identifierRunsBase(h) {
		bo = probe(t, "B", h.Inputs.Base)
		if !bo.openWasHeld || !bo.otherSent {
			t.Fatalf("B target-read/holder-bucket-open: openWasHeld=%v otherSent=%v, want true/true", bo.openWasHeld, bo.otherSent)
		}
		bObs, bLogs = &bo.obs, &bo.logs
	}
	hObs := probe(t, "H", h.Inputs.Head)
	var permits []r4PermittedTransform
	if r4NativeHoldsLoneCR(holderID) {
		for _, attr := range []string{"holder", "error"} {
			permits = append(permits, r4NativeLogAttrPermits(r4NativeLogsLeft(wLogs, bLogs), "D09", holderID, r4TransformWholeIdentifier, attr)...)
		}
	}
	r4NativeLogCompare(t, raw, "r4/target-read/holder-bucket-open/"+form.name, wLogs, bLogs, hObs.logs, permits)
	if !hObs.openWasHeld {
		t.Errorf("H target-read/holder-bucket-open: $JS.API.STREAM.INFO.KV_envoy_sessions was not the held request")
	}
	if !hObs.otherSent {
		t.Errorf("H target-read/holder-bucket-open: event's non-role destination did not complete while Buckets.Holder stalled")
	}
	if raw {
		r4RequireRaw(t, "H target-read/holder-bucket-open events.publish_error", "D09", bo.publishErr, hObs.publishErr)
		if !bo.outboxHasLog || !hObs.outboxHasLog {
			t.Errorf("H target-read/holder-bucket-open: kept protection (R4 rule D09): the outbox lines do not carry the holder whole as B's do (B %t, rehearsal head %t)", bo.outboxHasLog, hObs.outboxHasLog)
		}
	} else {
		if !strings.Contains(hObs.publishErr, form.shown()) {
			t.Errorf("H target-read/holder-bucket-open: events.publish_error did not replace holder ID with LoneCRWords")
		}
		if r4NativeHoldsLoneCR(holderID) && (strings.Contains(hObs.publishErr, leftTok) || strings.Contains(hObs.publishErr, rightTok)) {
			t.Errorf("H target-read/holder-bucket-open: events.publish_error leaked holder side token")
		}
		if !hObs.outboxHasLog {
			t.Errorf("H target-read/holder-bucket-open: outbox log lines did not carry LoneCRWords replacement")
		}
	}
	var wb r4ComparisonConfig
	lObs := wObs
	if bObs != nil {
		lObs = bObs
	}
	bh := r4ComparisonConfig{
		Permitted: []r4PermittedTransform{
			{RuleID: "D09", Location: r4TableLocation("events", "event=comment.created", "publish_error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
		},
	}
	for _, c := range r4WindowCopies(*lObs, hObs.obs, []string{"events"}, "publish_error") {
		if value, _ := c.value.(string); strings.Contains(value, holderID) {
			bh.Permitted = append(bh.Permitted, r4PermittedTransform{RuleID: "D09", Location: c.location(), Kind: r4TransformWholeIdentifier, Slot: holderID})
		}
	}
	if wObs != nil && bObs != nil {
		r4NativeBindAnswerValues(&wb, *wObs, *bObs)
		wb = r4NativeBucketOpenWToB(wb, bo.issueKey, roleName, holderID)
	}
	r4NativeBindAnswerValues(&bh, *lObs, hObs.obs)
	r4NativeFormTriple(t, raw, form, "r4/target-read/holder-bucket-open", wObs, bObs, hObs.obs, wb, bh)
	if r4NativeHoldsLoneCR(holderID) {
		r4NativeAssertShown(t, raw, "r4/target-read/holder-bucket-open", "D09", r4NativeShown{lines: bo.logLines}, r4NativeShown{lines: hObs.logLines},
			[]identifierSideTokenPair{{FieldID: "holder_session_id", Left: leftTok, Right: rightTok}}, nil)
	}
}

func r4NativeBucketOpenWToB(cfg r4ComparisonConfig, issue, role, holder string) r4ComparisonConfig {
	return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
		c.Fixture.RoleRoutes = map[string]identifierWToBRoleRoute{"comment": {Issue: issue, Role: role, Claim: wtobRoleUnresolved, Holder: holder}}
		c.Fixture.Predicted = map[string]identifierWToBPrediction{"comment": wtobPredictEvents(wtobPredictedEventOf("comment.created")).
			with(expectedRecipientItem{Kind: "role", ID: role, State: "unknown", SessionID: &holder}).Unknown()}
	})
}

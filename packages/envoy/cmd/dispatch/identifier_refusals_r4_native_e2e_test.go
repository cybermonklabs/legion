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

// r4NativeAttemptSet is what a case observed of one write's attempts; plans, by answer name, the
// attempts the case's own inputs make B record for that answer's write (WB-1's
// identifierWToBFixture.AttemptPlans); predicted, by answer name, the write_recipients those
// inputs predict for it (identifierWToBFixture.Predicted); roleRoutes, by answer name, the role
// the case claimed before that answer's write (identifierWToBFixture.RoleRoutes); and nested, by
// answer name, the answers whose requests the case sends inside that answer's window
// (identifierWToBFixture.Nested).
type r4NativeAttemptSet struct {
	obs        r4Observation
	plans      map[string][]identifierWToBPlannedAttempt
	predicted  map[string]identifierWToBPrediction
	roleRoutes map[string]identifierWToBRoleRoute
	nested     map[string][]string
}

// r4NativePlannedFor is plans as attempts to target: to a role, each names the role and holder,
// the session the case makes the role resolve to ("" for none); to a session, plans as they are.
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

// r4NativeMessagePlanFor is the planned attempts of a message the case's write created, messageID,
// to target resolving to holder (r4NativePlannedFor), and the write_recipients B's answer to that
// write names for them (r4NativeMessageWritePrediction).
func r4NativeMessagePlanFor(messageID, target, holder string, plans ...identifierWToBPlannedAttempt) ([]identifierWToBPlannedAttempt, identifierWToBPrediction) {
	planned := r4NativePlannedFor(target, holder, plans...)
	return planned, r4NativeMessageWritePrediction(messageID, true, target, holder, planned...)
}

// planMessage sets s's plans and prediction to answer's alone: the attempts of message messageID,
// which answer's write created, to target resolving to holder (r4NativeMessagePlanFor).
func (s *r4NativeAttemptSet) planMessage(answer, messageID, target, holder string, plans ...identifierWToBPlannedAttempt) {
	planned, predicted := r4NativeMessagePlanFor(messageID, target, holder, plans...)
	s.plans = map[string][]identifierWToBPlannedAttempt{answer: planned}
	s.predicted = map[string]identifierWToBPrediction{answer: predicted}
}

// r4NativeListenerAttempt is attempt number attempt of a send in mode delivery to a session the
// case registered with capabilities and started no consumer for: the listener keeps the copy,
// queued, where the session advertises the mode, and B refuses the send, failed, where it does not
// (api.resolveDeliveryTarget's does-not-advertise branch).
func r4NativeListenerAttempt(attempt int64, delivery string, capabilities []string) identifierWToBPlannedAttempt {
	if slices.Contains(capabilities, delivery) {
		return identifierWToBPlannedAttempt{Attempt: attempt, Delivery: delivery, State: "queued", Kept: true}
	}
	return identifierWToBPlannedAttempt{Attempt: attempt, Delivery: delivery, State: "failed"}
}

// r4NativeCommentAttempt is attempt number attempt of a comment's mention delivered in mode
// delivery to a session the case registered with capabilities, as an answer read after the relay's
// settle names it (r4NativeHoldMentionAnswer): a mode the session does not advertise is a
// resolution refusal, which B's relay settles failed in its first pass (resolveDeliveryTarget,
// internal/dispatch/api/envoy_resolve.go:68-70; sendResolvedDelivery, api/comment_delivery.go:106-110;
// retryableDeliveryFailure, api/envoy_resolve.go:144-156 at B d00d0711), and one it advertises is
// the listener's (r4NativeListenerAttempt).
func r4NativeCommentAttempt(attempt int64, delivery string, capabilities []string) identifierWToBPlannedAttempt {
	if slices.Contains(capabilities, delivery) {
		return r4NativeListenerAttempt(attempt, delivery, capabilities)
	}
	return identifierWToBPlannedAttempt{Attempt: attempt, Delivery: delivery, State: "failed"}
}

// r4NativeSupersededAttempt is a pending attempt the case staged in mode delivery, which a retry
// in another mode supersedes as failed (recordPendingMessageDelivery).
func r4NativeSupersededAttempt(attempt int64, delivery string) identifierWToBPlannedAttempt {
	return identifierWToBPlannedAttempt{Attempt: attempt, Delivery: delivery, State: "failed"}
}

// r4NativeAnsweredAttempt is a send in mode delivery that the case holds at the listener until the
// session has replied, as the create's answer names it: B's relay sends after the commit, and the
// create waits one second for its outcome before it answers the attempt as it stands
// (awaitRelayOutcome, internal/dispatch/api/delivery_intent_wait.go:14,70-107 at B d00d0711), so the
// held send leaves it pending, and no failed try of it counted; the reply later settles it sent.
func r4NativeAnsweredAttempt(attempt int64, delivery string) identifierWToBPlannedAttempt {
	return identifierWToBPlannedAttempt{Attempt: attempt, Delivery: delivery, State: "pending", Held: true}
}

// r4NativeAttemptOf is plan as B's answer names it: an attempt of the comment or message itemID to
// target, for session where B resolved the target to one and naming none where it resolved none
// ("").
func r4NativeAttemptOf(itemID, target, session string, plan identifierWToBPlannedAttempt) expectedRecipientAttempt {
	attempt := expectedRecipientAttempt{ItemID: itemID, Target: target, State: plan.State, Delivery: plan.Delivery, Kept: plan.Kept, Attempt: plan.Attempt}
	if session != "" {
		attempt.SessionID = &session
	}
	return attempt
}

// r4NativeAttemptedItem is p with the item B's answer names for attempts to target: an attempted
// session, or the role attempted for session where B resolved its holder. A role attempt that
// names no holder and was not kept leaves the audience unknown (writeRecipients' add).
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

// r4NativeMessageWritePrediction is the write_recipients B's answer to a write of message messageID
// names: the message.created event where the write stores the message (created), and the
// message.delivery receipt of each planned attempt the request settles, every one not left pending
// (completeMessageDelivery, and a superseded attempt's, recordPendingMessageDelivery); then, as one
// item to target for session (r4NativeAttemptedItem), the planned attempts those events name. The
// answer names each event's attempts as its rows hold them, every attempt of the message for its
// message.created and the receipt's own attempt for a receipt (addRecordedWriteRecipients,
// internal/dispatch/api/write_recipients.go:244-270,351-382 at B d00d0711), so a Retry whose
// attempts are all pending, which appends no event (commitMessageRetryIntent and
// awaitRelayOutcome, api/message_delivery.go:92-133 and api/delivery_intent_wait.go:92-94), names
// nobody.
func r4NativeMessageWritePrediction(messageID string, created bool, target, session string, plans ...identifierWToBPlannedAttempt) identifierWToBPrediction {
	var events []identifierWToBPredictedEvent
	if created {
		events = append(events, wtobPredictedEventOf("message.created", "id", messageID))
	}
	var attempts []expectedRecipientAttempt
	for _, plan := range plans {
		if plan.State != "pending" {
			events = append(events, wtobPredictedEventOf("message.delivery", "message_id", messageID, "attempt", strconv.FormatInt(plan.Attempt, 10)))
		} else if !created {
			continue
		}
		attempts = append(attempts, r4NativeAttemptOf(messageID, target, session, plan))
	}
	if len(attempts) == 0 {
		return wtobPredictEvents(events...)
	}
	return r4NativeAttemptedItem(wtobPredictEvents(events...), target, session, attempts)
}

// r4NativeCommentWritePrediction is the write_recipients B's answer to a person's comment commentID
// names: its comment.created event; the sessions its event's routes reach (routed), first; then
// the planned attempts of its one mention, to target for session (r4NativeAttemptedItem). The
// answer names the request's own events alone (nameWriteRecipients, api/write_recipients.go:110-123
// at B ccd91893 and H): a receipt the mention sender appends, detached from the request, is not one.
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

// r4NativeCaptureAttemptSetPast is r4NativeCaptureAttemptSet with only the receipts past event
// after, where a case staged its attempt on a receipt the staged write left behind.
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
		// The outbox writes a receipt's publish columns after the attempt settles, so the receipts
		// are read once a window's end would find them settled (r4SettleRules), or the two sides'
		// copies can differ only by when each was read.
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
	// The window closes once the receipts are read: their published_at is a time the outbox wrote
	// while the capture waited for it.
	out.obs.Window.End = time.Now().UTC()
	return out
}

// r4NativeAttemptComparison is how right's attempt set compares with left's: each id an attempt row
// names bound to the other side's at the same key, each source time to the other side's, ruleID's
// kind permitted at slot in each attempt row and receipt, and in each copy of one in the rows a
// window both sides observed changed (r4WindowCopies), and what those windows need bound from each
// side's own capture (r4BindWindows).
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

// r4NativeBindAnswerValues adds to cfg, which compares left with right, a binding at each path of
// each answer both sides hold under one name where the two values differ: the pair's own source
// where cfg's binder already pairs the two values, an id each side's own row holds, or where each
// is an id of one column of a row its own answer's window wrote (r4NativeWindowValueSources), a
// number only a table's own id (r4NativeBindNumberID); the window binding where both are times
// inside their own answers' windows, so written by the requests that answered them; and the source
// binding where both are the two sides' times of one column cfg's table bindings hold
// (TableTimestamps), or of one path of another answer that holds them so. Any other pair stays a
// difference.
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

// r4NativeBindNumberID binds, in answer, the numbers lv and rv the answers l and r hold at path: by
// the pair's own source where binder already pairs them, or where each is the id of a row of one
// table its own answer's window wrote (r4NativeWindowValueSources), an id the window's request drew,
// as an event's is. A number that is only another column's value stays a difference: on a fresh
// stack a count or a version is often the value of some row's foreign key too.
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

// r4NativeWindowValueSources is each id column, table.column, of a row delta's window wrote whose
// image after the window holds value there, a table's own id or key column first: an id the
// window's request drew, as an issue's key is.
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

// r4NativeEachText calls found with the path and value of each text under node, a decoded JSON
// value at path.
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

// r4NativeCompareAttemptSets compares head's attempt set with b's, permitting ruleID's kind at
// slot, and w's with b's where W was observed, under the compatibility list; b is nil in production
// mode, which runs no B, and there head's is compared with w's under the same permission and the
// list. Under raw, the rehearsal's expectation, head's is held to b's with no conversion permitted
// (r4NativeAssertHead). An attempt set's requests carry its slot in no identifier field: the slot
// is a value the case seeds or a message target.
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

// r4NativeAttemptWToB is the W-to-B comparison of w's attempt set with b's: no conversion
// permitted, and WB-1's planned attempts and predicted recipients those b's case inputs give.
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

// r4NativeAttemptPair is r4NativeAttemptComparison of left with right, or no configuration where
// left was not observed.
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
	// side is a retry window whose receipt rows store stored and whose receipt's i-th notification
	// carries sent[i].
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

// protect records a lone-CR form's side tokens, so each enforcement build's stop scans its whole
// stderr for the identifier the form seeds (identifierSharedRig.protectTokens).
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

// r4NativeFormTriple compares a form's observations (r4NativeAssertHead), with no R4 permission
// where the form holds no lone CR, each comparison with what the windows both its sides' answers
// hold need bound from each side's own capture (r4BindWindows); b is nil in production mode.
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

// r4NativeAssertHead compares the head's observation h as the run expects it. Under raw, the
// rehearsal's expectation, the head keeps B's raw values, so h is compared with B's alone under
// bToH's bindings and none of its R4 conversions (r4AssertRaw); otherwise as
// r4NativeAssertCompareTriple compares it.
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

// r4NativeAssertHeadWitnessed is r4NativeAssertHead for observations whose texts carry what each
// side's passes derived from their own clocks: the enforcement build's comparison binds them as
// r4NativeAssertCompareTripleWitnessed does, and the rehearsal's as r4AssertRawWitnessed does.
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

// r4NativeRequireRawText holds a stored text of the rehearsal head to B's where the two also differ
// by what each side's own run put in them (its GitHub front, its windows' times): the head keeps
// B's raw values, so it holds as many carriage returns as B's text and names each of words as many
// times. A lone CR written as LF, or a raw value named by placeholder words, is a kept protection
// of rule.
func r4NativeRequireRawText(t *testing.T, what, rule, b, head string, words ...string) {
	t.Helper()
	for _, word := range append([]string{"\r"}, words...) {
		if bN, hN := strings.Count(b, word), strings.Count(head, word); bN != hN {
			t.Errorf("%s: kept protection (R4 rule %s): B's text holds %q %d times and the rehearsal head's %d (B %s; head %s)",
				what, rule, word, bN, hN, r4PreparedShape(b), r4PreparedShape(head))
		}
	}
}

// r4NativeRequireRawError holds the error of the rehearsal head's answer to the error of B's
// (r4RequireRaw): a converted error is a kept protection of rule.
func r4NativeRequireRawError(t *testing.T, what, rule string, b, head []byte) {
	t.Helper()
	_, bErr := r4NativeJSONErrorField(t, b)
	_, hErr := r4NativeJSONErrorField(t, head)
	r4RequireRaw(t, what, rule, bErr, hErr)
}

// r4NativeShown is what one side's process showed a caller and wrote while it did: an answer's
// body and header, and the Dispatch lines it logged.
type r4NativeShown struct {
	body   []byte
	header http.Header
	lines  []string
}

// r4NativeAssertShown holds what the head showed where tokens are the side tokens of a lone-CR
// identifier. The enforcement build shows none of them (r4NativeAssertNoLeakOnH). Under raw, the
// rehearsal's expectation, the head keeps B's raw values, so the leak scan finds a token in the
// head's output at each surface, place, layer and side it finds one in B's, and nowhere else: a
// place where the head hides B's token is a value it converted, which fails as a kept protection
// of rule.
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

// r4NativeShownTokens is each place the leak scan finds one of tokens in shown, by surface, field,
// location, layer and side. A log line's place leaves out its index: which attributes of the lines
// carry a token is compared, and how many lines a process wrote beside them is not.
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

// r4NativeLogSelect names one stream of a case's native log lines: the lines process ("listener"
// or "dispatch") logged under msg whose attribute attr holds one of values, the case's own subject.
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

// The listener store's lines about an interest record it cannot decode: each read of it
// (internal/store/interest_chunks.go malformedRecord) and the watcher's eviction of it, which the
// watcher logs off the write that stored it (internal/store/interest_cache.go Apply).
const (
	r4NativeLogUnboundRead   = "registry read an interest record that is no row of its key"
	r4NativeLogUndecodedRead = "registry read an interest record it cannot decode"
	r4NativeLogWatcherEvict  = "registry watcher evicted malformed value"
)

// The listener's one line for each request to its send and publish routes
// (cmd/listener/request_record.go requestRecord.write).
const (
	r4NativeLogSend    = "listener send"
	r4NativeLogPublish = "listener publish"
)

// The outbox's line for an event every failed send of which waits on its role's holder, naming
// the holders and their failures (internal/dispatch/outbox/publisher.go waitForHolders).
const r4NativeLogHolderWait = "dispatch outbox: event waits for its role's holder"

// r4NativeLogInterestLines is every line the listener's store logs about the interest record
// stored under one of keys.
func r4NativeLogInterestLines(keys ...string) []r4NativeLogSelect {
	return []r4NativeLogSelect{
		r4NativeListenerLog(r4NativeLogWatcherEvict, "key", keys...),
		r4NativeListenerLog(r4NativeLogUnboundRead, "session_id", keys...),
		r4NativeListenerLog(r4NativeLogUndecodedRead, "session_id", keys...),
	}
}

// r4NativeLogSessionLines is every line the listener logs about a session one of sids names: its
// store's lines about the session's interest record and the send route's line of each send to the
// session. A case whose session id holds a lone CR names it as it stands and as the head shows it.
func r4NativeLogSessionLines(sids ...string) []r4NativeLogSelect {
	return append(r4NativeLogInterestLines(sids...), r4NativeListenerLog(r4NativeLogSend, "target_session", sids...))
}

// r4NativeLogRoleLines is the send route's line of each send marked with role and the publish
// route's line of each publish to role's topic.
func r4NativeLogRoleLines(role string) []r4NativeLogSelect {
	return []r4NativeLogSelect{
		r4NativeListenerLog(r4NativeLogSend, "role", role),
		r4NativeListenerLog(r4NativeLogPublish, "topic", "notifications.role."+role),
	}
}

// r4NativeLogMark is where a stack's listener and Dispatch outputs stood before a case's first
// operation, and the start of the window every line after it binds its times to.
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

// since is every line process wrote after m, parsed.
func (m r4NativeLogMark) since(process string) []r4LogEntry {
	out, from := m.stack.Process.Output.String(), m.dispatch
	if process == "listener" {
		out, from = m.stack.Listener.Output.String(), m.listener
	}
	return parseR4LogEntries(strings.Split(out[from:], "\n"), identifierTimeWindow{})
}

// dispatchLines is every line the stack's Dispatch process wrote after m, as written.
func (m r4NativeLogMark) dispatchLines() []string {
	return strings.Split(m.stack.Process.Output.String()[m.dispatch:], "\n")
}

// r4NativeLogSentinels numbers the sentinel sends collect has a listener refuse.
var r4NativeLogSentinels atomic.Int64

// r4NativeLogs is what one side's native processes logged for a case: a stream for each
// r4NativeLogSelect, every line bound to the window from the mark to its collection, with what
// binds the lines' run-scoped values on this side: the listener's ENVOY_MACHINE_ID, the bucket
// revision of each interest record the case stored (readRevisions), and the events row of each
// event a Dispatch line names.
type r4NativeLogs struct {
	role, machine string
	streams       map[string][]r4LogEntry
	window        identifierTimeWindow
	revisions     map[string]string
	events        map[string]string
}

// collect is the stream of each of selects since m. It first waits, ten seconds at most in all,
// for a line of each of awaits, a line a process logs off the operation that caused it; one still
// missing is compared as missing. It then has the listener refuse a send that names only a
// sentinel target_session, which the send route answers 400 before any bus work
// (cmd/listener/api.go sendHandler, "message is required"), and waits for that line: the listener
// writes every line on one pipe in order, so each line it logged before is read. A Dispatch line is
// read once an await or the access line its request waits for (sendBuiltWitnessed) is.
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

// readRevisions records the bucket revision of each interest record keys names, which every store
// line about that record carries as revision.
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

// r4NativeLogPermits permits, from the left side to H, ruleID's kind at the error of every left
// line that holds slot, as it stands or as %q writes it. The left side is B, or W in production
// mode (r4NativeLogsLeft).
func r4NativeLogPermits(b r4NativeLogs, ruleID, slot string, kind r4TransformKind) []r4PermittedTransform {
	return r4NativeLogAttrPermits(b, ruleID, slot, kind, "error")
}

// r4NativeLogsLeft is the log streams H's are compared with: B's, or W's in production mode, which
// runs no B (b nil).
func r4NativeLogsLeft(w, b *r4NativeLogs) r4NativeLogs {
	if b != nil {
		return *b
	}
	if w != nil {
		return *w
	}
	return r4NativeLogs{}
}

// r4NativeLogAttrPermits is r4NativeLogPermits at attribute attr.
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

// r4NativeLogConfig binds what the native log streams of left and right hold beyond exact bytes.
// Each line's time (and the listener's ts) binds to its side's window. machine_id is each side's
// own listener's. A listener request line's peer is a loopback address, and its request_id and
// event_id, each a new id.New of the request it records, are 32 lower-case hex digits (event_id is
// empty on both sides for a request refused before its envelope is built) bound one to one through
// the ID binder, line by line. A store line's revision binds to its side's bucket revision of the
// record, and a Dispatch line's event_id to its side's events row. Every other attribute is exact.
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

// r4NativeLogCompare compares the native log streams of B and H, with bToH permitted, and of W and
// B where W was observed, then proves the comparison rejects each corruption of H's streams
// (r4NativeLogControls). b is nil in production mode, which runs no B: there W's streams are
// compared with H's, under the same permissions (r4WToHeadConfig), and the controls run on them.
// Under raw, the rehearsal's expectation, H's streams are B's with no conversion (r4NativeAssertHead).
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
		// The rehearsal head keeps B's lines, so no location takes B's value back, and each lone CR
		// it shows written as LF is a converted value the comparison must refuse.
		controls = nil
	}
	r4NativeLogControls(t, caseID+"/logs", compareBToH, *b, h, controls)
	r4NativeLogNoteListenerLoneCR(t, caseID+"/logs", h)
}

// r4NativeLogNoteListenerLoneCR notes each attribute of H's listener lines that holds a lone CR,
// the raw holder of a send or publish line (cmd/listener/request_record.go requestRecord.write)
// among them, by its digest and length alone. The listener's own lines are no Dispatch process log
// line, so no H assertion or scan covers them: they are compared with B exactly, as observations,
// and this note records what was observed, never a pass.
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

// clone is l with streams, lines and binding maps of its own, for a control to corrupt.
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

// r4NativeLogControls proves, on the observed b and h, that the log comparison of mode (B-to-H, or
// W-to-H in production mode, where b is W's streams) under r4NativeLogConfig with bToH rejects each
// corruption of H: a byte appended to an exact attribute (msg), the last line of a stream dropped,
// the revisions, events rows and machine ids the lines bind to swapped between the sides (a
// binding to the other side's row), H's value set to the left side's at each permitted location,
// and each lone CR H shows at a location no permission names converted to LF. A corruption the
// comparison takes as equal fails the test. A case whose H streams hold no line has nothing to
// corrupt, which is logged.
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
	// other is the value a side's binding takes in place of its own: the other side's, or, where
	// both sides hold the same, one that names neither side's row.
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

// r4NativeRoleClaimRevision is the role bucket revision of role's claim record, which a role
// answer names as claim_revision (listenerwire.RoleRefusal): a generated value of each side's own
// bucket, whose writes before the case differ between stacks.
func r4NativeRoleClaimRevision(t *testing.T, js natsgo.JetStreamContext, role string) string {
	t.Helper()
	entry, err := r4NativeOpenKV(t, js, "envoy_roles").Get(role)
	if err != nil {
		t.Fatalf("read role claim %s revision: %v", role, err)
	}
	return strconv.FormatUint(entry.Revision(), 10)
}

// r4NativeBindClaimRevision binds $.claim_revision of each of answers to the claim record each
// side's revision names (r4NativeRoleClaimRevision), left and right.
func r4NativeBindClaimRevision(t *testing.T, cfg *r4ComparisonConfig, left, right string, answers ...string) {
	t.Helper()
	r4NativeBindClaimMember(t, cfg, "$.claim_revision", "envoy_roles revision", left, right, answers...)
}

// r4NativeRoleClaimRecord is s's envoy_roles record of role as WB-73 reads it
// (identifierRoleClaimOf): its claimed_at and its holder epoch.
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

// r4NativeBindClaimedAt binds $.claimed_at of each of answers to the claim record each side holds,
// left and right: B” and the head after it both answer a lapsed holder's 404 with their own
// record's claimed_at (roleHolderRefusal, cmd/listener/role_holder.go:147-150 at 298a7f84), each the
// moment the case wrote that side's record.
func r4NativeBindClaimedAt(t *testing.T, cfg *r4ComparisonConfig, left, right identifierWToBRoleClaim, answers ...string) {
	t.Helper()
	r4NativeBindClaimMember(t, cfg, "$.claimed_at", "envoy_roles claimed_at", strconv.FormatInt(left.ClaimedAt, 10), strconv.FormatInt(right.ClaimedAt, 10), answers...)
}

// r4NativeBindClaimMember binds path of each of answers to the pair left, right, of kind.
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

// r4NativeWithRoleClaims is cfg whose W-to-B case names right's record of the role each of
// answers names (identifierWToBFixture.RoleClaims), which WB-73 holds the right side's members to.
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

// r4NativeCutListenerNATS cuts s's listener off its bus at proxy once that listener has decided
// every message its outbox gave it, and returns once the listener logs a disconnect (bus/connect.go
// DisconnectedErrCB), so the reads that follow start on a client that is already reconnecting
// rather than racing the cut. A cut listener acknowledges nothing until the case restores proxy
// after its windows, so a message its durable took and had not yet acknowledged would stay owed
// through each of them (r4ListenerCopiesPending); the wait for that decision
// (r4NativeCopiesUndecided) fails the case, named, at r4WindowSettleBound.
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

// r4NativeListenerReconnectBound bounds the wait for a listener's bus clients to connect again once
// the proxy a cut closed them at is restored. Each client sleeps its connection's ReconnectWait,
// 1 s, and up to nats.go's ReconnectJitter, 100 ms by default, before each round of dials
// (doReconnect, nats.go:3671 and :3708-3710 of the nats.go H's go.mod names, the default at :57;
// ReconnectWait at internal/bus/connect.go:410 at W, :422 at B and H), so a dial the cut refused
// just before the restore is followed within that sleep by one that reaches NATS, and a dial and its
// handshake take at most the connection's Timeout, connectTimeout, 5 s (connect.go:404 and :533 at
// W, :416 and :575 at B and H).
const r4NativeListenerReconnectBound = time.Second + 100*time.Millisecond + 5*time.Second

// r4NativeListenerBusLines is what a listener's lines since a mark say of its bus clients: the
// disconnects they log (bus options' DisconnectedErrCB, internal/bus/connect.go:426-428 at W,
// :438-440 at B and H) and, by client name, each client with more disconnects than reconnects
// (ReconnectedCB, :469 at W, :483 at B and H), down, and each other client that disconnected, back,
// each with both counts.
type r4NativeListenerBusLines struct {
	disconnects int
	down, back  []string
}

// r4NativeListenerReconnects reads lines, a listener's lines since a mark taken while each of its
// bus clients was connected (r4NativeListenerBusLines). The bus writes them through Go's default
// logger, as "<date> <time> INFO <message> name=<client> ..." (callbackLines,
// internal/bus/callback_lines.go, under the process's default slog handler), not as the
// listener's own JSON lines.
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

// r4NativeRestoreListenerBus restores s's listener's bus at proxy. Where a cut closed any of the
// listener's connections since the last restore, it waits until the listener has logged as many
// disconnects since mark, an offset of its output taken while each client was connected, and a
// reconnect for each, failing t at r4NativeListenerReconnectBound with each client still down; then
// it reads role once on the listener, which must answer from its bus again, the lapsed or absent
// holder's 404 or a live holder's 200, and fails t at once with any other answer's status and
// error, the text masked by mask. It logs what it saw, and returns the mark the next restore reads
// from.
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

// r4NativeEventsHighWater is the newest event id in s's database, read before a write so that
// r4NativeRetryWriteRecipients can name the events the write appended.
func r4NativeEventsHighWater(t *testing.T, s *identifierRoleStack) int64 {
	t.Helper()
	var id int64
	if err := s.Pool.QueryRow(context.Background(), `SELECT coalesce(max(id), 0) FROM events`).Scan(&id); err != nil {
		t.Fatalf("%s read events high water: %v", s.Role, err)
	}
	return id
}

// r4NativeEventSubjects is each event s's database appended after after and up to through, in id
// order, and by event id the dispatch subjects (notifications.dispatch.) the outbox published it
// on, read once the outbox has published every one of them: the stored audience a later replay
// of the write reads the interests of (identifierWToBFixture.EventSubjects).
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

// r4NativeSendRouted sends req as r4NativeSendObserved does and records req on the answer as sent on
// the route pattern names: the compatibility list chooses an answer's entries by its request.
func r4NativeSendRouted(t *testing.T, s *identifierRoleStack, req identifierBuiltRequest, pattern string) (httpAnswer, identifierObservedAnswer, []string) {
	t.Helper()
	ans, observed, lines := r4NativeSendObserved(t, s, req)
	observed.Sent = s.sentRequest(req, pattern)
	return ans, observed, lines
}

// r4NativeObservedSend sends req on s and answers what came back as r4NativeObservedOf observes
// it, with no window of its own: for a request inside a window its case opened and ends only once
// the work the request started has landed, which then puts the answer beside that window
// (r4ObserveWindow).
func r4NativeObservedSend(t *testing.T, s *identifierRoleStack, req identifierBuiltRequest) (httpAnswer, identifierObservedAnswer, []string) {
	t.Helper()
	ans, te, win, logs, clocks := s.sendBuiltWitnessed(t, req)
	observed, err := r4NativeObservedOf(s, req, ans, te, win, clocks)
	if err != nil {
		t.Fatal(err)
	}
	return ans, observed, logs
}

// r4NativeObservedOf is ans, the answer to req on s, as r4NativeObservedFromAnswer observes it,
// with clocks, the build s serves and req as sent on its route in the identifier inventory, as
// r4NativeSendRouted records it. It fails where the answer holds no request: the compatibility list
// chooses an answer's entries by its request (identifierWToBClassify), so an answer without one
// stands outside every entry that names a route or a write.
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

// r4NativeObserveWindowAnswer is r4ObserveWindow of delta on obs as window:<name>, with observed,
// the answer of the request that window holds, as that window's answer: the answer compares whole
// beside the rows its request changed, under the window's own name.
func r4NativeObserveWindowAnswer(obs *r4Observation, name string, observed identifierObservedAnswer, delta *identifierRequestEffectDelta) {
	if obs.Answers == nil {
		obs.Answers = map[string]identifierObservedAnswer{}
	}
	obs.Answers["window:"+name] = observed
	r4ObserveWindow(obs, "window:"+name, delta)
}

// r4NativeSetupSend sends req, a step a case takes before what it compares, inside an R4 window of
// its own on its route in the identifier inventory (r4NativeSendRouted, famReplayPattern), and
// fails t, naming the step, where the answer's status is not want: the case goes on only from the
// state it set up. The case compares the answer whole beside its others, its window binds the ids
// the step drew, and the compatibility list chooses its entries by its request as for the case's
// own answers.
func r4NativeSetupSend(t *testing.T, s *identifierRoleStack, name string, want int, req identifierBuiltRequest) (httpAnswer, identifierObservedAnswer) {
	t.Helper()
	ans, observed, _ := r4NativeSendRouted(t, s, req, famReplayPattern(req.Method, req.Path, actorRowLoadInventory()))
	if err := r4NativeSetupStatus(s.Role, name, ans.status, want); err != nil {
		t.Fatal(err)
	}
	return ans, observed
}

// r4NativeSetupStatus is the failure of role's setup step name, whose answer's status got is not
// want, nil where it is.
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

// r4NativeRetryWriteRecipients is the write_recipients value the compatibility list's WB-1 holds
// B's answer to a fresh Retry (POST /api/v2/messages/{id}/deliveries) of message msgID to role
// roleName to (identifierWToBFixture.AnswerRecipients), derived from the fixture rather than from
// B's answer: the fixture gives the issue no route, claimant or follower and subscribes no session
// to its topic, so the only recipient is the role whose attempts the Retry's message.delivery
// receipts settled, each read from its row.
// A role attempt with no session that was not kept leaves the audience unknown, as on B.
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

// r4NativeInterestsHoldBound is how long a case holds a write answer's interests read for the
// mention sender's settle (r4NativeHoldMentionAnswer): inside the window Dispatch gives every
// listener call (envoy.CallWindow, internal/dispatch/envoy/client.go:380 at B ccd91893, :382 at H),
// past which Dispatch's read ends with ErrCallWindow and the answer goes on to read the attempt
// row in no fixed order. No identifier stack sets DISPATCH_TEST_ENVOY_CALL_DEADLINE, the only
// other end of that window (boot_config_testing.go:83).
const r4NativeInterestsHoldBound = dispatchenvoy.CallWindow - time.Second

// r4NativeMentionReceiptSQL reads whether the comment.delivery receipt of attempt 1 of a mention
// to $3 on issue $2, past event $1, is stored, and the comment it names.
const r4NativeMentionReceiptSQL = `SELECT payload->>'comment_id' FROM events
	WHERE id > $1 AND type = 'comment.delivery' AND issue_key = $2 AND payload->>'target' = $3 AND payload->>'attempt' = '1'
	ORDER BY id LIMIT 1`

// r4NativeHoldMentionAnswer arms, before a person's comment on issueKey mentioning target, the hold
// that makes s's answer name the mention's attempt as B's relay settled it, and returns the check to
// run once the answer named the comment. B and H name a write's recipients from the attempt row as
// it stands when the answer is written (addRecordedWriteRecipients,
// internal/dispatch/api/write_recipients.go:313-345 at B d00d0711 and H), and a comment create
// answers once it commits (api/comment_create.go:849-860), while the relay resolves the mention
// after the commit and, where the resolution or the send fails with a failure it does not try again
// (retryableDeliveryFailure, api/envoy_resolve.go:144-156), settles the attempt failed in its first
// pass under its comment.delivery receipt (commentRelay.prepare, api/relay_comment_intent.go:126-170;
// sendResolvedDelivery, api/comment_delivery.go:106-130; relayIntent, api/relay_intent.go:91-127).
// The answer reads the interests of its event's owner subjects, the issue's legacy subject first,
// before it reads that row (writeRecipients, api/write_recipients.go:244-270). Holding that read
// until the receipt is stored makes every answer read the settled row. W names no recipients, so
// nothing is held on it. The check fails the case by name where no interests read came, where its
// wait ended without the receipt, or where the receipt is another comment's.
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
			t.Fatalf("%s %s: the comment's answer made no interests read of %s through the listener proxy, so nothing ordered its write_recipients after the mention sender's settle", s.Role, tag, subject)
		}
		var comment string
		if err := s.Pool.QueryRow(context.Background(), r4NativeMentionReceiptSQL, mark, issueKey, target).Scan(&comment); err != nil || comment != commentID {
			t.Fatalf("%s %s: the receipt the hold waited for names comment %q, want the answer's %q (err=%v)", s.Role, tag, comment, commentID, err)
		}
	}
}

// r4NativeRelays reports whether the database at pool has delivery_intents: B's and H's, whose
// outbox relay sends each delivery after its write commits. W's schema has none: W sends inside
// the request.
func r4NativeRelays(t *testing.T, pool r4FactReader) bool {
	t.Helper()
	var intents bool
	if err := pool.QueryRow(context.Background(), `SELECT to_regclass('public.delivery_intents') IS NOT NULL`).Scan(&intents); err != nil {
		t.Fatalf("read whether the database has delivery_intents: %v", err)
	}
	return intents
}

// r4NativeRelayAnswerWait is how long a message create or a Retry on B and H waits for the relay
// before it answers the attempt as it stands (relayOutcomeBound,
// internal/dispatch/api/delivery_intent_wait.go:14 at B d00d0711 and H).
const r4NativeRelayAnswerWait = time.Second

// r4NativeRelayPoll is how often a relay drive reads the intent it waits on.
const r4NativeRelayPoll = 20 * time.Millisecond

// r4NativeResendTries is the failed tries a drive waits for where the case counts a resend: the
// relay's first try and the one its back-off dates a second later (retry.Delay(1),
// internal/dispatch/retry/retry.go:34-36 at B d00d0711 and H).
const r4NativeResendTries = 2

// r4NativeRelayTriesBound is how long a drive waits for an intent's tries-th failed try: each try
// after the first waits out the back-off its previous failure dated (recordIntentRetry,
// internal/dispatch/api/relay_intent.go:420-434 at B d00d0711 and H; for a first attempt whose
// event is unpublished, its batch's back-off, outbox/publisher.go:925-935), and each makes at most
// two listener calls, the target's resolution and the send, each inside the listener call window.
func r4NativeRelayTriesBound(tries int64) time.Duration {
	bound := time.Duration(tries) * 2 * dispatchenvoy.CallWindow
	for k := int64(1); k < tries; k++ {
		bound += retry.Delay(int(k))
	}
	return bound
}

// r4NativeRelaySettleBound is how long a drive waits for the relay's next try of an intent the
// relay has tried and failed tries times: the back-off of that try, with one more doubling for a
// try under way as the wait starts, and its two listener calls (r4NativeRelayTriesBound).
func r4NativeRelaySettleBound(tries int64) time.Duration {
	return retry.Delay(int(tries)+1) + 2*dispatchenvoy.CallWindow
}

// r4NativeGiveUp names the delivery intent of a case's own message attempt, attempt of message
// messageID, and the failed tries of it the case observes before it drives B's relay to give it
// up: at least minTries, and at most maxTries where that is above 0.
type r4NativeGiveUp struct {
	messageID          string
	attempt            int64
	minTries, maxTries int64
}

// r4NativeIntentAgeSQL moves the commit of the pending delivery intent of message $1's attempt $2
// back by $5 seconds where the relay has recorded at least $3 failed tries of it, at most $4 where
// $4 is above 0, and dated its next try after now (recordIntentRetry writes attempt_count,
// last_error and next_attempt_at, internal/dispatch/api/relay_intent.go:420-445 at B d00d0711 and
// H), and answers how many intents it moved, the moved one's id and its tries.
const r4NativeIntentAgeSQL = `WITH aged AS (
	UPDATE delivery_intents SET created_at = created_at - make_interval(secs => $5)
	WHERE post_kind = 'message' AND post_id = $1 AND attempt = $2 AND state = 'pending'
	  AND attempt_count >= $3 AND ($4 = 0 OR attempt_count <= $4)
	  AND last_error IS NOT NULL AND next_attempt_at > now()
	RETURNING id::text AS id, attempt_count)
SELECT count(*), coalesce(max(id), ''), coalesce(max(attempt_count), 0) FROM aged`

// r4NativeIntentRestoreSQL gives the settled intent $1 back the commit time r4NativeIntentAgeSQL
// moved by $2 seconds.
const r4NativeIntentRestoreSQL = `UPDATE delivery_intents SET created_at = created_at + make_interval(secs => $2)
	WHERE id = $1 AND state <> 'pending' RETURNING state`

// r4NativeIntentOfSQL reads the delivery intent of message $1's attempt $2: its id, state and
// failed tries.
const r4NativeIntentOfSQL = `SELECT id::text, state, attempt_count FROM delivery_intents
	WHERE post_kind = 'message' AND post_id = $1 AND attempt = $2`

// r4NativeIntentByIDSQL reads intent $1's state and failed tries.
const r4NativeIntentByIDSQL = `SELECT state, attempt_count FROM delivery_intents WHERE id = $1`

// drive gives g's intent up through B's relay. The relay tries an outage, an unreachable listener
// or a store the listener could not confirm again until model.IntentMaxRetryAge after the intent's
// commit, and only then settles it failed, with its last try's error and its receipt
// (intentShouldRetry and settlePastBoundIntent, internal/dispatch/api/relay_intent.go:336-355,385-418
// at B d00d0711 and H). So once the relay has recorded the tries the case observes and dated its
// next one, drive moves the intent's commit back by that bound (r4NativeIntentAgeSQL), within
// triesBound; the relay's next read takes the intent as past its bound whatever its back-off
// (loadEventIntents and loadDuePassIntents, outbox/intents.go:190-211,543-566) and settles it
// with no send, which drive waits for within r4NativeRelaySettleBound; then it gives the row back
// the commit time B wrote. It fails naming the intent where the relay settled it first, tried it
// more than maxTries times, or where the aging moved another intent.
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

// awaitFailed waits for B's relay to settle g's intent failed on its own, within its next try's
// back-off and listener calls from the tries it has failed as the wait starts
// (r4NativeRelaySettleBound).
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

// r4NativeDriveRelayGiveUp drives B's relay to give g's intent up on s (r4NativeGiveUp.drive) where
// s's database relays (r4NativeRelays), and does nothing on W's.
func r4NativeDriveRelayGiveUp(t *testing.T, s *identifierRoleStack, label string, g r4NativeGiveUp) {
	t.Helper()
	if !r4NativeRelays(t, s.Pool) {
		return
	}
	if err := g.drive(context.Background(), s.Pool, r4NativeRelayTriesBound(g.minTries)); err != nil {
		t.Fatalf("%s %s: %v", s.Role, label, err)
	}
}

// r4NativeAwaitRelayFailure waits for B's relay to settle g's intent failed on s
// (r4NativeGiveUp.awaitFailed) where s's database relays, and does nothing on W's.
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

// r4NativeMentionAndMessagePlans is, by answer, the attempts r4NativePostMentionAndMessage's comment
// and message, to target in mode delivery, make B record. Every caller gives a target B resolves to
// no session, which the helper requires of the mention's resolve error and the message's delivery
// error, so the mention's attempt 1 is settled failed by the mention sender before the answer reads
// it (r4NativeHoldMentionAnswer), the message's attempt 1 fails, and a role target's attempts name
// no holder.
func r4NativeMentionAndMessagePlans(target, delivery string) map[string][]identifierWToBPlannedAttempt {
	return map[string][]identifierWToBPlannedAttempt{
		"comment": r4NativePlannedFor(target, "", identifierWToBPlannedAttempt{Attempt: 1, Delivery: delivery, State: "failed"}),
		"message": r4NativePlannedFor(target, "", identifierWToBPlannedAttempt{Attempt: 1, Delivery: delivery, State: "failed"}),
	}
}

// r4NativeUnrecordedHolderRoutes is, for slot-d/read's comment and message, the role the case
// claimed for holder, a session no session registration names (wtobRoleHolderUnrecorded).
func r4NativeUnrecordedHolderRoutes(role, holder string) map[string]identifierWToBRoleRoute {
	route := identifierWToBRoleRoute{Role: role, Claim: wtobRoleHolderUnrecorded, Holder: holder}
	return map[string]identifierWToBRoleRoute{"comment": route, "message": route}
}

// r4NativeMentionAndMessagePredictions is the write_recipients B's answers to
// r4NativePostMentionAndMessage's comment commentID and message messageID, to target, name for
// plans (r4NativeMentionAndMessagePlans), on an issue r4NativeCreateIssue made, which has no route
// and no claim: the person's comment reaches the issue's creator, whom its primary document
// credits, as a routed session, and no attempt names a session, since B resolved none.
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
					// Inspect native responses before Dispatch client fallback so a client fallback cannot hide a missing store.boundInterest fix.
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
		// The count spans the three direct reads alone: the post and message windows that follow
		// compare their own listener calls (r4NativeCompareAttemptSets).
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
				// The subscriber refusal's lines copy the checksum as B's do, its lone CR kept.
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

	// Drop steer after preflight registry read so the refusal comes from native deliveryModeVerdictFor rather than Dispatch preflight.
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
			// B's preflight resolves the session, which advertises steer, and the listener refuses
			// the send its re-registration left without steer: attempt 1 fails for that session.
			attempts.planMessage("message", mOut.ID, "session:"+sid, sid, identifierWToBPlannedAttempt{Attempt: 1, Delivery: "steer", State: "failed"})
			r4ObserveWindow(&attempts.obs, "message", window.end(t))
			return *mPtr, *rPtr, attempts, mark.collect(t, nil, r4NativeListenerLog(r4NativeLogSend, "target_session", sid))
		}

		// The head's errors are held to B's, or in production mode, which runs no B, to W's.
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
	// One issue per stack serves every form: the near-copy gate refuses a second create whose title differs only by the form name (409 POSSIBLE_DUPLICATE).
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
		// Record the empirical native-capture finding: source:"dispatch" with keep:false
		// (and no dispatch_post / keep_for) is refused 400 first at cmd/listener/api.go:1894 at B, :1895 at H.
		var dispObs, envObs identifierObservedAnswer
		keepFalseDispatch, dispObs = r4NativeListenerCallObserved(t, s.Pool, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/publish"), dispatchBearer, map[string]any{
			"source":  "dispatch",
			"topic":   "notifications.role." + roleName,
			"message": "slot D publish keep:false dispatch",
			"keep":    &keepFalse,
		})
		// source:"envoy" with keep:false passes source validation and reaches refuseRoleHolder -> roleHolderRefusal.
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
	// The head is compared with B, or in production mode, which runs no B, with W.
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
		t.Errorf("H slot-d/publish: expected source:dispatch keep:false to refuse 400 first (cmd/listener/api.go:1895), got %d", hDisp.status)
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
		// The head is held to B, or in production mode, which runs no B, to W where W publishes.
		var leftRole, leftKept, leftMsgErr, leftRecErr string
		if identifierRunsWarning(h) {
			wKept, wMsgErr, wRecErr, wPub, wa, wl := driveDispPublish(t, "W", h.Inputs.Warning, wEnvoy.body)
			// W predates unheldRoleTarget (internal/dispatch/api/envoy_resolve.go at 6cece6d2 has no PublishToRole route), so its answer is recorded as an absence and left out of the comparison.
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
	// The head is compared with B, or in production mode, which runs no B, with W.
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

			// An unregistered preflight holder reaches the native role-marked refusal without cache timing.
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
					// Dispatch makes this listener call itself, mid-delivery, on a handler goroutine
					// that can take no snapshot; the compared request's window is the retry's below.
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
			// The sweep is held off (DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL) because the aging below makes the attempt owed, and a sweep send claiming it first would move the compared Retry onto a second attempt.
			// Age created_at past roleHolderWait = roleholder.KeptRoleWindow (message_delivery.go:1126 at B, :1127 at H, by Postgres's clock, no test hook) identically on B and H before the compared retry.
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
			// The stub names cleanSid the role's live holder, and the listener keeps nothing for the
			// role-marked send, so attempt 1 waits for a holder, pending for cleanSid, and owes no
			// receipt until the Retry settles it.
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
		// The Retry carries no Idempotency-Key, so the right side (B, or the head in production mode,
		// which runs no B) executes it afresh and WB-1's appended write_recipients applies, at the
		// value the fixture determines.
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

		// The head is compared with B, or in production mode, which runs no B, with W.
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
		// Seed a stored lone-CR claim holder so Dispatch's POST /claim calls GET /v1/registry/<badID>
		// without tripping request-input lone-CR validation.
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
		// A read made while the listener's client still reads as connected answers at once (a 404, or the in-memory refusal of a key the bucket cannot hold) instead of waiting on the reconnect; the listener runs several bus clients, so one disconnect line does not prove the registry's client saw the cut, and such an answer is a lost race to read again.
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
			// The listener's registry route answers its refusal with no line of its own
			// (cmd/listener/api.go sessionEntryHandler), so the read's log text is its store's lines
			// and a send's about the session. The claim's access line carries none of the read's
			// text, so it is scanned on H and not compared.
			logs: mark.collect(t, nil, r4NativeLogSessionLines(badID, form.shown())...),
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

// Which answer a moved-role try gets is decided inside the listener, so each moved-role probe takes
// another try after a miss it names (r4NativeMovedRoleMiss), within these budgets: the native probe
// on its own stack, the Dispatch drive on a stack of its own for each try. Each budget is the
// smallest count n for which the worst miss rate measured for its probe over every side and holder
// form (r4NativeMovedRoleMeasure), to the power n, is below 1e-6, the chance that every try misses
// (dispatch://LINUX-3242/comment/88980452-b0fc-429c-a603-bef46a173aa5).
const (
	r4NativeMovedRoleCutTries      = 59
	r4NativeMovedRoleDispatchTries = 39
)

// The miss classes of a moved-role try (r4NativeMovedRoleMiss).
const (
	r4NativeMissHolderLapsed   = "holder-lapsed"
	r4NativeMissClaimReadLost  = "claim-read-lost"
	r4NativeMissTargetOvertook = "target-read-overtaken"
	r4NativeMissTargetLost     = "target-read-lost"
	r4NativeMissTargetRefused  = "target-read-refused"
	// r4NativeTargetRefusedBadKey names, as no miss, the target-read-refused text on a holder
	// nats.go's key alphabet refuses, which the read refuses before any request.
	r4NativeTargetRefusedBadKey = "target-read-refused-on-a-refused-key"
)

// r4NativeMovedRoleOffPathReads are the reads a listener makes beside a moved-role send, off the
// send's path, which a cut may find answered or in flight without moving where it falls. The send's
// own reads, at W 6cece6d2 and B ccd91893 alike, are the role's claim from the role bucket stream's
// leader, read by the send route (readRoleClaimHolder: cmd/listener/api.go:1100 and
// role_keep.go:1503-1506 at W, api.go:1233 and role_keep.go:1980-1983 at B), the same claim again by
// the resolution from the leaders (send_role.go:67 at W and :68 at B, role_holder.go:126-127 and
// internal/roles/roles.go:266 at both; leaderRoleClaims, role_keep.go:1524-1525 at W and
// :2001-2002 at B; internal/store/roles.go:1198-1200 at W and :1231-1233 at B), and then the
// holder's session record from the session bucket stream's leader, the target read
// (internal/roles/roles.go:274 at both; role_holder.go:110-111 and :271-274 at W, :110-111 and
// :281-284 at B; internal/session/registry.go:1512-1514 at W and :1887-1889 at B). Nothing the
// route does before the first claim read sends a request: B's size check of a role send sends
// nothing (bus.Client.TooLargeToStore, internal/bus/payload_size.go:122-129 at B ccd91893, called at
// cmd/listener/api.go:1203 there; it reads only the connection's max payload, payload_size.go:42-51),
// and the sender limit is the process's own count. Each entry names its bucket's stream and the key
// it reads, and the worker that reads it.
var r4NativeMovedRoleOffPathReads = []struct{ subject, lastBySubj string }{
	// The selection bucket's cutover marker, which the marker gate's reconnect hook reads on each new
	// connection (internal/bus/marker_gate.go:103-104 and :138 at W, :157-158 and :192 at B; guardFixedNaming installs
	// the hook on each gated connection, cmd/listener/consumer_naming.go:82 at both) through the
	// selection store's leader read of its sentinel (consumernames/kv.go:168 and :284 at W, :164 and
	// :280 at B). A try's cut follows the previous try's, whose reconnect runs that hook.
	{subject: "$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers", lastBySubj: "$KV.envoy_session_consumers.envoy.bucket"},
}

// r4NativeMovedRoleOffPath reports whether seen is one of r4NativeMovedRoleOffPathReads: its
// subject, and the key its body asks for.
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

// r4NativeMovedRoleCutMisplaced is why landing, the NATS proxy's record of a moved-role try's cut
// (r4NativeNATSCutLanding), does not show the cut where the case arms it, and "" where it does: fired
// just after the proxy relayed the answers to the role's two claim reads (isClaim), with no other
// claim read answered since the arm, no read answered after the first claim read and none in flight,
// each judged without the reads off the send's path (r4NativeMovedRoleOffPathReads). A read
// answered before the first claim read is none of the send's, which reads nothing before it, and
// neither is a listener timer's read (r4NativeMovedRoleBackgroundRead, durable the retention durable
// the try's stack holds) answered anywhere: the cut follows the claim reads' answers whatever else
// the connection carried. The target read starts only once the second answer reaches the listener,
// so the record is the same whether the try won or missed. The reason names a read by
// r4NativeNATSSeenLabel, which holds no key.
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

// r4NativeMovedRoleBackgroundStreamInfos are the reads of a stream's state a listener sends on its
// own timers beside a moved-role send, each by its whole subject, with the worker that sends it at
// W 6cece6d2 and B ccd91893; none sends a body. Each KV watcher reads its bucket's stream every 2 s
// (streamProbeInterval, armProbe and probe: internal/kvwatch/stream.go:20, :206-212 and :221-235
// at B, :18, :202-208 and :217-231 at W; confirmStream, :119-132 at B, :115-128 at W; armed at
// each watch's install, kvwatch.go:627 at W and :666 at B) through bus.KeyValue.ReadStreamState
// (internal/bus/kv.go:1246-1247 at W, :2025-2026 at B), whose jetstream Stream sends none
// (jetstream/jetstream.go:823-827 and jetstream/api.go:127-132 of nats.go@v1.55.0 at W and of
// nats.go@v1.56.1-0.20261214110948-3817e088bf1f at B). The listener's watchers are the role claims'
// (internal/store/kv.go:416 at W, :420 at B), the session registry's
// (internal/session/registry.go:623 at W, :756 at B), the interest registry's (store/kv.go:399
// at W, :403 at B) and the known session store's (session/known.go:584 at W, :568 at B). The
// notification stream is read by the stream keeper every 30 s (internal/bus/keeper.go:19, :170 and
// :254 at W, :19, :156 and :372 at B), which a listener that is no edge runs, since it owns the
// stream (cmd/listener/edge_nats.go:62 at W, :72 at B), and by the read of its subjects every 60 s
// (followDeployedSubjects and readDeployedSubjectsAs, internal/bus/nats.go:1377, :1586 and
// :1518-1522 at W, :1536, :1770 and :1702-1706 at B; readStreamSubjects, stream.go:819-820 at W,
// :947-948 at B), both through a legacy StreamInfo with no request options, which sends none
// (jsm.go:987-1006 of W's nats.go, :988-1007 of B's).
var r4NativeMovedRoleBackgroundStreamInfos = []string{
	"$JS.API.STREAM.INFO.KV_envoy_roles",
	"$JS.API.STREAM.INFO.KV_envoy_sessions",
	"$JS.API.STREAM.INFO.KV_envoy_interests",
	"$JS.API.STREAM.INFO.KV_envoy_known_sessions",
	"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
}

// r4NativeMissBackgroundStreamInfo names a moved-role try whose cut fell just after the role's two
// claim reads with one of r4NativeMovedRoleBackgroundStreamInfos alone in flight
// (r4NativeMovedRoleBackgroundStreamInfo). Whether one is in flight at the cut is the timers'
// chance and no fault of the case, but the cut check cannot place a cut with a request in flight,
// so the try is a miss whatever the listener answered: no judgment rests on it, and it takes
// another try within its probe's budget.
const r4NativeMissBackgroundStreamInfo = "background-stream-info"

// r4NativeMovedRoleBackgroundRead reports whether seen is a read a listener sends on its own timers
// beside a moved-role send, with no body: one of r4NativeMovedRoleBackgroundStreamInfos, or, where
// the try's stack holds the notification stream's retention durable (durable, "" where it holds
// none), that durable's read (r4NativeRetentionDurableRead).
func r4NativeMovedRoleBackgroundRead(seen r4NativeNATSSeen, durable string) bool {
	if len(seen.Body) != 0 {
		return false
	}
	return slices.Contains(r4NativeMovedRoleBackgroundStreamInfos, seen.Subject) || durable != "" && seen.Subject == r4NativeRetentionDurableRead(durable)
}

// r4NativeRetentionDurableRead is the subject of the read of the notification stream's retention
// durable that B's and H's listener sends with no body. Its start holds the stream's retention
// (client.HoldRetention, cmd/listener/main.go:2442-2446 at ccd91893), so each keeper pass every
// 30 s (internal/bus/keeper.go:149-154) and each start's or reconnect's ensure (:168-174,
// internal/bus/nats.go:1650-1652) first ensures the durable (createRetentionDurableFirst,
// internal/bus/retention_durable.go:260-276), which reads it.
func r4NativeRetentionDurableRead(durable string) string {
	return "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS." + durable
}

// r4NativeRetentionDurable is the notification stream's retention durable as s's own NATS holds it,
// by its name there, and "" where it holds none, as a stack whose listener makes no retention steps
// does. B's and H's listener names it keep-to-max-age-g and the stream's generation
// (retentionDurableName, internal/bus/retention_durable.go:22-29 at ccd91893); NATS holding more
// than one names none the case can give the listener, and fails the case.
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

// r4NativeLogRetentionDurableReads logs, on a line prefixed "retention-durable:", the retention
// durable role's stack holds (durable, "" for none) and how many of its reads landing records
// answered and in flight, so a run shows each read the cut judgment set aside.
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

// r4NativeMovedRoleBackgroundStreamInfo reports whether landing shows the cut just after the role's
// two claim reads, its answered reads judged as r4NativeMovedRoleCutMisplaced judges them, with
// exactly one request in flight: a background read (r4NativeMovedRoleBackgroundRead) of a stack
// holding durable.
func r4NativeMovedRoleBackgroundStreamInfo(landing r4NativeNATSCutLanding, isClaim func(subject string, payload []byte) bool, durable string) bool {
	if len(landing.InFlight) != 1 || !r4NativeMovedRoleBackgroundRead(landing.InFlight[0], durable) {
		return false
	}
	landing.InFlight = nil
	return r4NativeMovedRoleCutMisplaced(landing, isClaim, durable) == ""
}

// r4NativeMovedRoleMiss names the miss a moved-role try's answer shows, the listener's answer to
// the send (its status and its body's error) for role, whose holder holder the listener's build
// shows as shown: each miss is the text its source writes, the same at W 6cece6d2, B ccd91893 and
// H, but for the holder's shown form.
//
//   - r4NativeMissHolderLapsed, a 404: the target read answered before the listener's client read
//     its connection as down, and the resolution found no live holder, so the send's refusal of a
//     role with no live holder (roleHolderRefusal, cmd/listener/role_holder.go:151-162 at W and B,
//     :152-163 at H) with noSourceSessionSendNotKept (confirmed.go:376-378).
//   - r4NativeMissClaimReadLost: the listener read the role's claim again after the cut, and the
//     drop took that read: a claim read's "read role %s's claim: %w" (internal/store/roles.go:1139,
//     :1161 and :1203 at W, :1155, :1177, :1194 and :1236 at B and H) of the lost request, or, on
//     B's and H's claim read from the stream's leader (roles.go:1177, which W lacks), of
//     kv_leader_read.go:449's "read key %s of KV bucket %s from its stream's leader: %w" of it.
//   - r4NativeMissTargetOvertook: the cut overtook a target read already started, which BoundedOn
//     waits for until its context ends (internal/bus/kv.go:795-797 at H): the holder's read
//     (internal/roles/roles.go:167) of RefreshFromLeader's "read session %s from the bucket: %w"
//     (internal/session/registry.go:1516 and :1519 at W, :1891 and :1894 at B, :1892 and :1895 at H)
//     with the context's deadline.
//   - r4NativeMissTargetLost: the drop took a target read already sent: the same read of the lost
//     request, as BoundedOn answers it where the connection's loss ended the call it bounds, or of
//     kv_leader_read.go:449's "read key %s of KV bucket %s from its stream's leader: %w" of it.
//   - r4NativeMissTargetRefused: the target read started on the reconnecting connection, and the
//     leader read's JetStream context refused it at once (kv_leader_read.go:449 of bus's
//     ErrReconnecting, reconnecting.go:26 at W, B and H), so BoundedOn answered and RefreshFromLeader
//     handed the error on as applyRead returns it, with no "read session" of its own
//     (registry.go:1521 at W, :1896 at B, :1897 at H). Only a holder nats.go's key alphabet accepts
//     reaches that read (RefusesRead, r4NativeNATSKeyValid); the same text with any other holder is
//     r4NativeTargetRefusedBadKey, a path the case does not expect, and names no miss.
//
// The last four are 503s of writeBusUnavailable, the bus-unanswered prefix
// (contracts.BusUnansweredPrefix, generated.go:903 at W, :1010 at B and H) and the error
// (cmd/listener/api.go:413 at W, :425 at B, :426 at H). The lost request is a JetStream call's
// (internal/bus/kv.go:759 at W, :1132 at B and H) ErrRequestLostWithConnection (request_lost.go:36
// at W, :69 at B and H). Any other answer names no miss.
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

// r4NativeMovedRoleHit reports whether a moved-role try's answer is the target read's reconnect
// wait, the outcome the case stages: the 503 of RefreshFromLeader's "read session %s from the
// bucket: %w" (r4NativeMovedRoleMiss's sources) of bus's ErrReconnecting with the context's
// deadline, exactly, with the holder as the listener's build shows it or as it is. The holder's
// spelling is judged by the case's leak scans and comparisons, which a hit reaches, never by this
// match, so a hit whose holder leaked still reaches them.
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

// r4NativeNATSKeyValid is bus's natsKeyValid (internal/bus/kv.go:926 at W 6cece6d2, :1283 at B
// ccd91893 and H), nats.go's key alphabet, which RefusesRead runs on a key before any read of it:
// a key that is not empty, neither starts nor ends in a dot, and holds only "-", "/", "_", "=",
// ".", letters and digits.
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

// r4NativeNATSSeenLabel names a request the NATS proxy relayed without its key: a KV read's bucket,
// its kind (direct or leader) and a digest of the key subject it read, a read of a stream's state
// (STREAM.INFO) by its first five tokens, the fifth its stream's name, which holds no key, and any
// other request's subject cut to its first four tokens.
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

// r4NativeCutLandingLine is landing (r4NativeNATSCutLanding) as a log line names it, each request
// by r4NativeNATSSeenLabel.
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

// r4NativeLogCutMiss logs one moved-role try whose cut missed the target read: its side, its
// probe, the stack it ran on, its try, the miss's class, the digest of the answer's text, which
// tells which of a class's texts the try met, and the stand-in's record of the cut.
func r4NativeLogCutMiss(t *testing.T, side, probe string, s *identifierRoleStack, try int, class, errText string, landing r4NativeNATSCutLanding) {
	t.Helper()
	t.Logf("r4-cut-miss: case=%s side=%s probe=%s stack=%s database=%s try=%d class=%s error_sha=%s record=%s",
		t.Name(), side, probe, s.Role, identifierDatabaseKey(s.DatabaseURL), try, class, sha256HexString(errText)[:12], r4NativeCutLandingLine(landing))
}

// r4NativeMovedRoleHitClass names a moved-role try whose answer is the target read's reconnect wait
// (r4NativeMovedRoleHit) by the name a capture's read of that wait takes (r4NativeCaptureHit), so
// the measurements of both cases read alike.
const r4NativeMovedRoleHitClass = "reconnect-wait"

// r4NativeMovedRoleClasses are the classes of a moved-role try (r4NativeMovedRoleTryClass), in the
// order a measurement's line counts them.
var r4NativeMovedRoleClasses = []string{
	r4NativeMovedRoleHitClass,
	r4NativeMissHolderLapsed,
	r4NativeMissClaimReadLost,
	r4NativeMissTargetOvertook,
	r4NativeMissTargetLost,
	r4NativeMissTargetRefused,
	r4NativeMissBackgroundStreamInfo,
}

// r4NativeMovedRoleTry is one moved-role try as the case judges it: the listener's answer to the
// send, its status and its body's error, the stand-in's record of the cut, and the try's class
// (r4NativeMovedRoleTryClass).
type r4NativeMovedRoleTry struct {
	status  int
	errText string
	landing r4NativeNATSCutLanding
	class   string
}

// r4NativeMovedRoleTryClass is the class of a moved-role try of role, whose holder holder the
// listener's build shows as shown, by landing, the stand-in's record of the try's cut, and the
// listener's answer to the send, its status and its body's error: r4NativeMovedRoleHitClass where
// the answer is the target read's reconnect wait (r4NativeMovedRoleHit), and the miss
// r4NativeMovedRoleMiss names otherwise. The record is judged first, since a cut elsewhere stages no
// race whatever the answer: r4NativeMissBackgroundStreamInfo where it shows a background read
// alone in flight just after the claim reads (r4NativeMovedRoleBackgroundStreamInfo, durable the
// retention durable the try's stack holds), and "" with why the try fails the case where the cut
// fell elsewhere than just after the role's two claim reads (r4NativeMovedRoleCutMisplaced). It is
// "" with why too where the answer names neither.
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

// r4NativeMovedRoleMeasure is the count of each class among the measuring tries of one moved-role
// probe, made for idRefCaptureMeasureEnv: the probe ("native" or "dispatch") of side's build for
// holder form, on stacks named stack. Each side's and form's miss rate is read from its counts.
type r4NativeMovedRoleMeasure struct {
	side, form, probe, stack string
	tries                    int
	classes                  map[string]int
}

// add counts try under its class and logs it, with the digest of its answer's text, which tells
// which of a class's texts the try met, and the stand-in's record of the cut.
func (m *r4NativeMovedRoleMeasure) add(t *testing.T, try r4NativeMovedRoleTry) {
	t.Helper()
	m.tries++
	m.classes[try.class]++
	t.Logf("r4-capture-measure-try: case=%s side=%s form=%s probe=%s stack=%s try=%d class=%s status=%d error_sha=%s record=%s",
		t.Name(), m.side, m.form, m.probe, m.stack, m.tries, try.class, try.status, sha256HexString(try.errText)[:12], r4NativeCutLandingLine(try.landing))
}

// counts is the tries m made and the count of each class in r4NativeMovedRoleClasses' order, as its
// line names them.
func (m *r4NativeMovedRoleMeasure) counts() string {
	parts := make([]string, 0, 1+len(r4NativeMovedRoleClasses))
	parts = append(parts, fmt.Sprintf("tries=%d", m.tries))
	for _, class := range r4NativeMovedRoleClasses {
		parts = append(parts, fmt.Sprintf("%s=%d", class, m.classes[class]))
	}
	return strings.Join(parts, " ")
}

// log logs m's line: its probe's side, form and stack, and its counts.
func (m *r4NativeMovedRoleMeasure) log(t *testing.T) {
	t.Helper()
	t.Logf("r4-capture-measure: case=%s side=%s form=%s probe=%s stack=%s %s", t.Name(), m.side, m.form, m.probe, m.stack, m.counts())
}

// r4NativeSendAnswer is the status and error of the listener's answer to the first send proxy
// forwarded (listenerProxyCall.Answer), and whether it forwarded one.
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
	// shownBy is the holder as role's build shows it in a refusal: H shows a lone-CR holder by its
	// words (lonecr.Diagnostic, cmd/listener/role_holder.go:162 and
	// internal/session/registry.go:1892 at H), W and B whole (role_holder.go:161, registry.go:1516
	// at W and :1891 at B), and so does the rehearsal head, which keeps B's raw values.
	shownBy := func(role string) string {
		if role == "H" && !raw {
			return form.shown()
		}
		return holderID
	}
	// convertedBy reports whether role's answer for roleName, which no class explains with the
	// holder whole as the rehearsal head shows it, is one the enforcement build's words explain: the
	// head converted it.
	convertedBy := func(role, roleName string, landing r4NativeNATSCutLanding, isClaim func(string, []byte) bool, durable string, status int, errText string) bool {
		if !raw || role != "H" || !r4NativeHoldsLoneCR(holderID) {
			return false
		}
		_, why := r4NativeMovedRoleTryClass(roleName, holderID, form.shown(), landing, isClaim, durable, status, errText)
		return why == ""
	}
	// unnamed is the text of an answer no miss names, with the form's side tokens written as <L> and
	// <R> and quoted, so the line names the text in full but holds neither token nor a raw CR.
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

		// One role and one target on every try, as the Dispatch subcase below keeps them, so the send's
		// line names the same request whichever try W, B and H win the race on.
		const roleName = "r4-d06-moved-role"
		isClaim := makeClaimMatcher(roleName)
		type nativeTry struct {
			r4NativeMovedRoleTry
			ans  httpAnswer
			obs  identifierObservedAnswer
			mark r4NativeLogMark
		}
		busMark := eph.Stack.Listener.Output.Len()
		// sendTry makes one try on the stack, kind and try naming it, its listener's bus first restored
		// from the previous try's cut (r4NativeRestoreListenerBus), and fails the case at once where
		// its cut fell elsewhere or its answer names neither the hit nor a miss
		// (r4NativeMovedRoleTryClass).
		sendTry := func(kind string, try int) nativeTry {
			busMark = r4NativeRestoreListenerBus(t, eph.Stack, natsProxy, client, busMark, roleName, unnamed)
			r4NativeResetRoleFixtures(t, eph.Stack.Probes.NATSJetStream, roleName)
			r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
				"holder_session_id":   holderID,
				"claimed_at":          time.Now().UnixMilli(),
				"previous_session_id": "",
			})

			mark := r4NativeLogMarkOf(eph.Stack)
			// Cut after the two role-claim reads complete so RefreshFromLeader starts on a reconnecting connection.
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
			msgErr   string
			attempts r4NativeAttemptSet
			logs     r4NativeLogs
			// dispatchLines is every line the side's Dispatch process wrote from the message's
			// request until its delivery attempt and receipt were stored.
			dispatchLines []string
		}
		const roleName = "r4-d06-disp-role"
		isClaim := makeClaimMatcher(roleName)
		// d06DispTry is one try of the Dispatch drive, on a stack its caller stops, with observe,
		// which reads what the case compares of a hit.
		type d06DispTry struct {
			r4NativeMovedRoleTry
			eph     *r4NativeEphemeralStack
			observe func(t *testing.T) d06DispObs
		}
		// dispTry makes one try of role's build, kind and attempt naming it: a message to the role,
		// with the listener's bus cut just after the role's two claim reads, judged by the listener's
		// own answer to the send. Each try runs on a stack of its own: a try that misses the target
		// read leaves its message, its pending attempt and their events behind, and W, B and H can win
		// the race on different tries, so a try kept on a used stack starts where the other sides' does
		// not. A cut that fell elsewhere, or an answer that names neither the hit nor a miss
		// (r4NativeMovedRoleTryClass), fails the case at once.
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
			// A cut that misses the target read can leave the listener's role_not_kept answer, which awaitRoleHolder keeps pending with no error for an hour.
			r4NativeWaitUntil(t, 12*time.Second, role+" D06 message_deliveries outcome", func() bool {
				return eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT d.state, d.error, `+idle+` FROM message_deliveries d WHERE d.message_id = $1 ORDER BY d.attempt ASC LIMIT 1`, mOut.ID).Scan(&settledState, &mPtr, &waits) == nil &&
					((mPtr != nil && *mPtr != "") || (settledState == "pending" && waits && eph.Stack.Probes.ListenerProxy.sendRequests.Load() > sendsBefore))
			})
			landing := natsProxy.CutLanding()
			// Whether the try hit the target read is the listener's own answer to the send:
			// Dispatch records that answer in its own words, which the case then judges.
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
				// The hit's 503 is an outage, which B's relay tries again until the intent's bound
				// (attempts.planMessage below), and a later try resolves the role without the
				// stub: the case drives the relay to give up the try it observed, whose error the
				// attempt then stores.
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
					// The stub names cleanSid the role's live holder, and the try the case observes is the
					// one the cut hit, whose send the listener answered 503: an outage, which B's relay tries
					// again until the intent's bound (retryableDeliveryFailure,
					// internal/dispatch/api/envoy_resolve.go:144-156; intentShouldRetry,
					// api/relay_intent.go:336-355 at B d00d0711), so the answer names attempt 1 pending for
					// cleanSid.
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

		// The head is held to B, or in production mode, which runs no B, to W.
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
		// The listener's answer to the send reaches Dispatch as the attempt's error, so H's
		// Dispatch lines over the drive must hold neither the holder nor an escaped spelling of it.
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
		// The read's log text is the listener's lines about the session. The removals' access lines
		// carry none of it, and the access log's path field is compared in outputs/accesslog, so
		// these are scanned on H and not compared.
		return out, obs, mark.collect(t, nil, r4NativeLogSessionLines(badID, form.shown())...)
	}

	raw := r4ExpectsRaw(h)
	var wOut map[string]routeObs
	var wObs *r4Observation
	var wLogs *r4NativeLogs
	var bOut map[string]routeObs
	var bObs *r4Observation
	var bLogs *r4NativeLogs
	// The head is compared with B, or in production mode, which runs no B, with W.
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
		// Non-leader readInterest formats "read <id>'s interest record:" without "from the stream's leader" (internal/store/interest_reads.go:230 at B, :231 at H).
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
	// headShown is the holder as the head is to show it in its outbox lines: by its words in the
	// enforcement build, whole in the rehearsal, as B shows it.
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
		// Wait for issue.updated to publish while roleName is unclaimed so KV_envoy_sessions has not been opened yet.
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
		// Withhold the session bucket's STREAM.INFO open past Buckets.within's 2-second bound while other publishes still complete.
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
		// The outbox logs the event's line before its batch records publish_error, and a read's access
		// line, which sendBuilt waits for, follows it on the process's one output pipe.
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
		// The event's first try is the one its recorded publish_error is from; the Holder open stays
		// withheld, so how many tries follow before the read above depends on timing alone.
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

// r4NativeBucketOpenWToB is cfg, holder-bucket-open's W-to-B comparison, with the role route its
// setup gives issue before the comment, a role whose claim it seeded for holder and whose
// resolution it withheld (wtobRoleUnresolved), and the comment's write_recipients: its
// comment.created event, and the role's forward, which B cannot resolve while the case withholds
// the session bucket's open, so B names the seeded holder in state unknown and the audience
// unknown.
func r4NativeBucketOpenWToB(cfg r4ComparisonConfig, issue, role, holder string) r4ComparisonConfig {
	return r4WithWToB(cfg, func(c *identifierWToBObservationCase) {
		c.Fixture.RoleRoutes = map[string]identifierWToBRoleRoute{"comment": {Issue: issue, Role: role, Claim: wtobRoleUnresolved, Holder: holder}}
		c.Fixture.Predicted = map[string]identifierWToBPrediction{"comment": wtobPredictEvents(wtobPredictedEventOf("comment.created")).
			with(expectedRecipientItem{Kind: "role", ID: role, State: "unknown", SessionID: &holder}).Unknown()}
	})
}

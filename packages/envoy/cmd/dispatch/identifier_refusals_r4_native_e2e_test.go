//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

type r4NativeAttemptSet struct {
	obs r4Observation
}

func r4NativeCaptureAttemptSet(t *testing.T, s *identifierRoleStack, commentID, messageID string, start time.Time, sendsBefore int64) r4NativeAttemptSet {
	t.Helper()
	out := r4NativeAttemptSet{obs: r4Observation{
		Role: s.Role, Tables: map[string][]r4TableRow{},
		Probes: map[string]int64{"listener_sends": s.Probes.ListenerProxy.sendRequests.Load() - sendsBefore},
		Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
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
		var columns []string
		if err := s.Pool.QueryRow(context.Background(), `
			SELECT array_agg(column_name::text ORDER BY ordinal_position)
			FROM information_schema.columns WHERE table_schema = 'public' AND table_name = $1
		`, entry.table).Scan(&columns); err != nil {
			t.Fatalf("%s capture %s columns: %v", s.Role, entry.table, err)
		}
		rows := captureR4TableRows(t, s.Pool, entry.table, []string{"attempt"}, columns, entry.idColumn+" = $1", entry.id)
		if len(rows) == 0 {
			t.Fatalf("%s %s has no attempt row", s.Role, entry.table)
		}
		out.obs.Tables[entry.table] = rows
		receipts := captureR4TableRows(t, s.Pool, "events", []string{"id"}, []string{"id", "type", "created_at", "payload"},
			"type = $1 AND payload->>$2 = $3", entry.receiptType, entry.idColumn, entry.id)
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
	return out
}

func r4NativeAttemptComparison(t *testing.T, left, right r4NativeAttemptSet, ruleID, slot string, kind r4TransformKind) r4ComparisonConfig {
	t.Helper()
	cfg := r4ComparisonConfig{
		IDBinder: newIdentifierIDBinder(), TableIDPaths: map[string]string{},
		TableTimestamps: map[string]identifierTimestampBinding{},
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
			for _, field := range []string{"created_at", "claimed_at", "accepted_at", "withdrawn_at"} {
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
			for _, field := range []string{"error", "resolve_error", "payload.error", "payload.title"} {
				values := row.Columns
				name := field
				if suffix, nested := strings.CutPrefix(field, "payload."); nested {
					values, _ = row.Columns["payload"].(map[string]any)
					name = suffix
				}
				value, ok := values[name].(string)
				if !ok {
					continue
				}
				quoted := !strings.Contains(value, slot) && strings.Contains(value, fmt.Sprintf("%q", slot))
				if strings.Contains(value, slot) || quoted {
					cfg.Permitted = append(cfg.Permitted, r4PermittedTransform{
						RuleID: ruleID, Location: r4TableLocation(table, row.Key, field), Kind: kind, Slot: slot, Quoted: quoted,
					})
				}
			}
		}
	}
	return cfg
}

func r4NativeCompareAttemptSets(t *testing.T, caseID string, w *r4NativeAttemptSet, b, head r4NativeAttemptSet, ruleID, slot string, kind r4TransformKind) {
	t.Helper()
	var wo *r4Observation
	var wb r4ComparisonConfig
	if w != nil {
		wo = &w.obs
		wb = r4NativeAttemptComparison(t, *w, b, "", "", "")
	}
	r4NativeAssertCompareTriple(t, caseID, wo, b.obs, head.obs, wb, r4NativeAttemptComparison(t, b, head, ruleID, slot, kind))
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

func r4NativeFormTriple(t *testing.T, form r4NativeIdentifierForm, caseID string, w *r4Observation, b, head r4Observation, wb, bh r4ComparisonConfig) {
	t.Helper()
	if !r4NativeHoldsLoneCR(form.value) {
		bh.Permitted = nil
		for name, cfg := range bh.AnswerConfigs {
			cfg.R4Permissions = nil
			bh.AnswerConfigs[name] = cfg
		}
	}
	r4NativeAssertCompareTriple(t, caseID+"/"+form.name, w, b, head, wb, bh)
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

// r4NativeCutListenerNATS cuts the listener's bus proxy and returns once the listener logs a
// disconnect (bus/connect.go DisconnectedErrCB), so the reads that follow start on a client that
// is already reconnecting rather than racing the cut.
func r4NativeCutListenerNATS(t *testing.T, proxy *testnats.Proxy, listenerOutput func() string) {
	t.Helper()
	const line = "envoy nats disconnected"
	before := strings.Count(listenerOutput(), line)
	proxy.Cut()
	r4NativeWaitUntil(t, 10*time.Second, "listener logs its bus disconnect after the cut", func() bool {
		return strings.Count(listenerOutput(), line) > before
	})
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

// r4NativeRetryWriteRecipients is the write_recipients value compatibility list v1 WB-1 expects
// on B's answer to a fresh Retry (POST /api/v2/messages/{id}/deliveries) of message msgID to role
// roleName, derived from the fixture rather than from B's answer: the fixture gives the issue no
// route, claimant or follower and subscribes no session to its topic, so the only recipient is
// the role whose attempts the Retry's message.delivery receipts settled, each read from its row.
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

func r4NativePostMentionAndMessage(t *testing.T, h *identifierRefusalsHarness, s *identifierRoleStack, issueKey, target, delivery, tag string) (resolveErr, msgErr, receiptErr, readCopyErr string, attempts r4NativeAttemptSet) {
	t.Helper()
	start := time.Now().UTC()
	sendsBefore := s.Probes.ListenerProxy.sendRequests.Load()
	cmtBody, _ := json.Marshal(map[string]any{
		"body":     "mention " + tag,
		"delivery": delivery,
		"mentions": []map[string]any{{"target": target}},
	})
	cAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
		Method:     http.MethodPost,
		Path:       "/api/v1/issues/" + issueKey + "/comments",
		Body:       string(cmtBody),
		Credential: credPersonCookie,
		UserAgent:  h.nextUserAgent("cmt-" + tag + "-" + s.Role),
	})
	if cAns.status != http.StatusCreated {
		t.Fatalf("%s %s create comment status=%d", s.Role, tag, cAns.status)
	}
	var cOut struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(cAns.body, &cOut); err != nil || cOut.ID == "" {
		t.Fatalf("%s %s decode comment id: err=%v", s.Role, tag, err)
	}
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

	msgBody, _ := json.Marshal(map[string]any{
		"body":     "message " + tag,
		"target":   target,
		"delivery": delivery,
	})
	mAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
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

	readAns, _, _ := s.sendBuilt(t, identifierBuiltRequest{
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
	attempts = r4NativeCaptureAttemptSet(t, s, cOut.ID, mOut.ID, start, sendsBefore)
	return resolveErr, msgErr, receiptErr, readCopyErr, attempts
}

func r4NativeCaseScalarsControls(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}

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

	probe := func(t *testing.T, s *identifierRoleStack, tc scalarControl) (httpAnswer, r4Observation) {
		t.Helper()
		key := "r4-p01-" + tc.name
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_interests", key, map[string]any{
			"session_id": tc.val,
			"machine_id": "r4-seed-machine",
			"dir":        "/work",
			"topics":     []string{"notifications.agent." + key},
			"updated_at": time.Now().UnixMilli(),
		})
		ans, obsAns := r4NativeListenerCallObserved(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/interests/"+key), idRefListenerAPIToken, nil)
		return ans, r4Observation{
			Role:    s.Role,
			Answers: map[string]identifierObservedAnswer{"interests": obsAns},
			Window:  obsAns.Window,
		}
	}

	for _, tc := range controls {
		t.Run(tc.name, func(t *testing.T) {
			var wObs *r4Observation
			var bObs r4Observation
			if warn != nil {
				wAns, wo := probe(t, warn, tc)
				if wAns.status != http.StatusInternalServerError {
					t.Fatalf("W p01 %s status=%d, want 500", tc.name, wAns.status)
				}
				wObs = &wo
			}
			if base != nil {
				bAns, bo := probe(t, base, tc)
				if bAns.status != http.StatusInternalServerError {
					t.Fatalf("B p01 %s status=%d, want 500", tc.name, bAns.status)
				}
				bObs = bo
			}
			hAns, hObs := probe(t, head, tc)
			if hAns.status != http.StatusInternalServerError {
				t.Fatalf("H p01 %s status=%d, want 500", tc.name, hAns.status)
			}
			_, hErr := r4NativeJSONErrorField(t, hAns.body)
			if tc.hasLoneCR {
				if !strings.Contains(hErr, r4NativeLoneCRWords) {
					t.Errorf("H p01 %s: native diagnostic did not replace lone-CR identifier with LoneCRWords", tc.name)
				}
				r4NativeAssertNoLeakOnH(t, "r4/scalars/"+tc.name, hAns.body, hAns.header, nil,
					[]identifierSideTokenPair{{FieldID: "session_id", Left: tc.leftTok, Right: tc.rightTok}}, nil)
				if base != nil {
					r4NativeAssertCompareTriple(t, "r4/scalars/"+tc.name, wObs, bObs, hObs,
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
				}
			} else if base != nil {
				r4NativeAssertCompareTriple(t, "r4/scalars/"+tc.name, wObs, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{})
			}
		})
	}
}

func r4NativeCaseDecodedInterest(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}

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
		out.intAns, intObs = r4NativeListenerCallObserved(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/interests/"+sid), idRefListenerAPIToken, nil)
		out.regAns, regObs = r4NativeListenerCallObserved(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/registry/"+sid), idRefListenerAPIToken, nil)
		out.unsubAns, unsubObs, out.unsubLogs = r4NativeSendObserved(t, s, identifierBuiltRequest{
			Method:     http.MethodDelete,
			Path:       "/api/v1/issues/" + issueKey + "/subscribers/" + sid,
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("p02-dec-" + s.Role + "-" + tc.name),
		})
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
		return out
	}

	hIssue := r4NativeCreateIssue(t, head, "P02 decoded interest H")
	var bIssue, wIssue string
	if base != nil {
		bIssue = r4NativeCreateIssue(t, base, "P02 decoded interest B")
	}
	if warn != nil {
		wIssue = r4NativeCreateIssue(t, warn, "P02 decoded interest W")
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			driveAttempts := tc.name == "session-id-lone-cr" || tc.name == "machine-id-lone-cr" || tc.name == "session-id-ordinary"
			var wObs *r4Observation
			var wAttempts *r4NativeAttemptSet
			var bObs decObs
			if warn != nil {
				wo := seedAndObserve(t, warn, wIssue, tc, driveAttempts)
				if wo.intAns.status != http.StatusInternalServerError {
					t.Fatalf("W %s native interests status=%d, want 500", tc.name, wo.intAns.status)
				}
				wObs = &wo.obs
				wAttempts = &wo.attempts
			}
			if base != nil {
				bObs = seedAndObserve(t, base, bIssue, tc, driveAttempts)
				if bObs.intAns.status != http.StatusInternalServerError || bObs.regAns.status != http.StatusInternalServerError {
					t.Fatalf("B %s native statuses int=%d reg=%d, want 500/500", tc.name, bObs.intAns.status, bObs.regAns.status)
				}
			}
			hObs := seedAndObserve(t, head, hIssue, tc, driveAttempts)
			if hObs.intAns.status != http.StatusInternalServerError || hObs.regAns.status != http.StatusInternalServerError {
				t.Fatalf("H %s native statuses int=%d reg=%d, want 500/500", tc.name, hObs.intAns.status, hObs.regAns.status)
			}

			if base != nil && driveAttempts {
				r4NativeCompareAttemptSets(t, "r4/native/decoded-interest/"+tc.name+"/attempts", wAttempts, bObs.attempts, hObs.attempts, "D01", tc.val, r4TransformWholeIdentifier)
			}
			_, hIntErr := r4NativeJSONErrorField(t, hObs.intAns.body)
			_, hRegErr := r4NativeJSONErrorField(t, hObs.regAns.body)
			_, hUnsubErr := r4NativeJSONErrorField(t, hObs.unsubAns.body)
			if tc.hasLoneCR {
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
				if base != nil {
					slotPerm := r4NativeExactStringPerm("D01", "$.error", func(bVal string) (string, error) {
						want := replaceSlot(bVal, tc.val)
						if want == bVal {
							return "", fmt.Errorf("B error missing raw or quoted %s slot", tc.slot)
						}
						return want, nil
					})
					r4NativeAssertCompareTriple(t, "r4/native/decoded-interest/"+tc.name, wObs, bObs.obs, hObs.obs,
						r4ComparisonConfig{},
						r4ComparisonConfig{
							AnswerConfigs: map[string]identifierComparisonConfig{
								"native_interests": {R4Permissions: []identifierR4Permission{slotPerm}},
								"native_registry":  {R4Permissions: []identifierR4Permission{slotPerm}},
								"dispatch_unsub":   {R4Permissions: []identifierR4Permission{slotPerm}},
							},
						})
				}
				if driveAttempts {
					for label, pair := range map[string][2]string{
						"comment_deliveries.resolve_error": {bObs.resolveErr, hObs.resolveErr},
						"message_deliveries.error":         {bObs.msgErr, hObs.msgErr},
						"receipt.payload.error":            {bObs.receiptErr, hObs.receiptErr},
						"message-read.delivery.error":      {bObs.readCopyErr, hObs.readCopyErr},
					} {
						if !strings.Contains(pair[1], r4NativeLoneCRWords) || strings.Contains(pair[1], tc.leftTok) || (tc.rightTok != "" && strings.Contains(pair[1], tc.rightTok)) {
							t.Errorf("H %s %s did not protect decoded %s with LoneCRWords", tc.name, label, tc.slot)
						}
						if base != nil && pair[1] != replaceSlot(pair[0], tc.val) {
							t.Errorf("H %s %s differs from B with only %s replaced", tc.name, label, tc.slot)
						}
					}
				}
				tokens := []identifierSideTokenPair{{FieldID: tc.slot, Left: tc.leftTok, Right: tc.rightTok}}
				r4NativeAssertNoLeakOnH(t, "r4/native/decoded-interest/"+tc.name+"/native-interests", hObs.intAns.body, hObs.intAns.header, nil, tokens, nil)
				r4NativeAssertNoLeakOnH(t, "r4/native/decoded-interest/"+tc.name+"/native-registry", hObs.regAns.body, hObs.regAns.header, nil, tokens, nil)
				r4NativeAssertNoLeakOnH(t, "r4/native/decoded-interest/"+tc.name+"/dispatch-unsub", hObs.unsubAns.body, hObs.unsubAns.header, hObs.unsubLogs, tokens, nil)
			} else if base != nil {
				r4NativeAssertCompareTriple(t, "r4/native/decoded-interest/"+tc.name, wObs, bObs.obs, hObs.obs, r4ComparisonConfig{}, r4ComparisonConfig{})
				if driveAttempts && (hObs.resolveErr != bObs.resolveErr || hObs.msgErr != bObs.msgErr || hObs.receiptErr != bObs.receiptErr || hObs.readCopyErr != bObs.readCopyErr) {
					t.Errorf("H %s control attempt fields diverged from B baseline", tc.name)
				}
			}
		})
	}
}

func r4NativeCaseLayoutGeneration(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}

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
	}

	seedAndRead := func(t *testing.T, s *identifierRoleStack, issueKey string, tc genCase, withAttempts bool) genObs {
		t.Helper()
		sid := "r4-p02-gen-" + tc.name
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
		out.intAns, intObs = r4NativeListenerCallObserved(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/interests/"+sid), idRefListenerAPIToken, nil)
		out.regAns, regObs = r4NativeListenerCallObserved(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/registry/"+sid), idRefListenerAPIToken, nil)
		out.unsubAns, unsubObs, out.logs = r4NativeSendObserved(t, s, identifierBuiltRequest{
			Method:     http.MethodDelete,
			Path:       "/api/v1/issues/" + issueKey + "/subscribers/" + sid,
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("p02-gen-" + s.Role + "-" + tc.name),
		})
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
		return out
	}

	hIssue := r4NativeCreateIssue(t, head, "P02 layout generation H")
	var bIssue, wIssue string
	if base != nil {
		bIssue = r4NativeCreateIssue(t, base, "P02 layout generation B")
	}
	if warn != nil {
		wIssue = r4NativeCreateIssue(t, warn, "P02 layout generation W")
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			driveAttempts := tc.name == "lone-cr" || tc.name == "ordinary-bad"
			var wObs *r4Observation
			var wAttempts *r4NativeAttemptSet
			var bObs genObs
			if warn != nil {
				wo := seedAndRead(t, warn, wIssue, tc, driveAttempts)
				if wo.intAns.status != http.StatusInternalServerError {
					t.Fatalf("W %s status=%d, want 500", tc.name, wo.intAns.status)
				}
				if !bytes.Equal(wo.manifestBefore, wo.manifestEnd) {
					t.Errorf("W %s: stored KV manifest mutated during read", tc.name)
				}
				wObs = &wo.obs
				wAttempts = &wo.attempts
			}
			if base != nil {
				bObs = seedAndRead(t, base, bIssue, tc, driveAttempts)
				if bObs.intAns.status != http.StatusInternalServerError {
					t.Fatalf("B %s status=%d, want 500", tc.name, bObs.intAns.status)
				}
				if !bytes.Equal(bObs.manifestBefore, bObs.manifestEnd) {
					t.Errorf("B %s: stored KV manifest mutated during read", tc.name)
				}
			}
			hObs := seedAndRead(t, head, hIssue, tc, driveAttempts)
			if hObs.intAns.status != http.StatusInternalServerError {
				t.Fatalf("H %s status=%d, want 500", tc.name, hObs.intAns.status)
			}
			if !bytes.Equal(hObs.manifestBefore, hObs.manifestEnd) {
				t.Errorf("H %s: stored KV manifest mutated during read", tc.name)
			}
			if base != nil && driveAttempts {
				r4NativeCompareAttemptSets(t, "r4/native/layout-generation/"+tc.name+"/attempts", wAttempts, bObs.attempts, hObs.attempts, "D02", tc.gen, r4TransformWholeIdentifier)
			}
			_, hIntErr := r4NativeJSONErrorField(t, hObs.intAns.body)
			_, hRegErr := r4NativeJSONErrorField(t, hObs.regAns.body)
			if tc.hasLoneCR {
				if !strings.Contains(hIntErr, r4NativeLoneCRWords) {
					t.Errorf("H %s: native kvchunk.ReadLayout did not protect Generation with LoneCRWords", tc.name)
				}
				if !strings.Contains(hRegErr, r4NativeLoneCRWords) {
					t.Errorf("H %s: native registry did not protect Generation with LoneCRWords", tc.name)
				}
				if base != nil {
					r4NativeAssertCompareTriple(t, "r4/native/layout-generation/"+tc.name, wObs, bObs.obs, hObs.obs,
						r4ComparisonConfig{},
						r4ComparisonConfig{
							Permitted: []r4PermittedTransform{
								{RuleID: "D02", Location: r4JSONLocation("native_interests", "$.error"), Kind: r4TransformWholeIdentifier, Slot: tc.gen},
								{RuleID: "D02", Location: r4JSONLocation("native_registry", "$.error"), Kind: r4TransformWholeIdentifier, Slot: tc.gen},
								{RuleID: "D02", Location: r4JSONLocation("dispatch_unsub", "$.error"), Kind: r4TransformWholeIdentifier, Slot: tc.gen},
							},
						})
				}
				if driveAttempts {
					for label, pair := range map[string][2]string{
						"comment_deliveries.resolve_error": {bObs.resolveErr, hObs.resolveErr},
						"message_deliveries.error":         {bObs.msgErr, hObs.msgErr},
						"receipt.payload.error":            {bObs.receiptErr, hObs.receiptErr},
						"message-read.delivery.error":      {bObs.readCopyErr, hObs.readCopyErr},
					} {
						if !strings.Contains(pair[1], r4NativeLoneCRWords) || strings.Contains(pair[1], tc.leftTok) || (tc.rightTok != "" && strings.Contains(pair[1], tc.rightTok)) {
							t.Errorf("H %s %s did not protect Generation with LoneCRWords", tc.name, label)
						}
						if base != nil && pair[1] != strings.ReplaceAll(pair[0], tc.gen, r4NativeLoneCRWords) {
							t.Errorf("H %s %s differs from B with only Generation replaced", tc.name, label)
						}
					}
				}
				tokens := []identifierSideTokenPair{{FieldID: "chunked.generation", Left: tc.leftTok, Right: tc.rightTok}}
				r4NativeAssertNoLeakOnH(t, "r4/native/layout-generation/"+tc.name+"/native", hObs.intAns.body, hObs.intAns.header, nil, tokens, nil)
				r4NativeAssertNoLeakOnH(t, "r4/native/layout-generation/"+tc.name+"/registry", hObs.regAns.body, hObs.regAns.header, nil, tokens, nil)
				r4NativeAssertNoLeakOnH(t, "r4/native/layout-generation/"+tc.name+"/dispatch", hObs.unsubAns.body, hObs.unsubAns.header, hObs.logs, tokens, nil)
			} else if base != nil {
				r4NativeAssertCompareTriple(t, "r4/native/layout-generation/"+tc.name, wObs, bObs.obs, hObs.obs, r4ComparisonConfig{}, r4ComparisonConfig{})
				if driveAttempts && (hObs.resolveErr != bObs.resolveErr || hObs.msgErr != bObs.msgErr || hObs.receiptErr != bObs.receiptErr || hObs.readCopyErr != bObs.readCopyErr) {
					t.Errorf("H %s control attempt fields diverged from B baseline", tc.name)
				}
			}
		})
	}
}

func r4NativeCaseLayoutChecksum(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}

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
	}

	observe := func(t *testing.T, s *identifierRoleStack, issueKey string, tc shaCase) shaObs {
		t.Helper()
		sid := "r4-p02-sha-" + tc.name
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

		intAns, intObs := r4NativeListenerCallObserved(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/interests/"+sid), idRefListenerAPIToken, nil)
		regAns, regObs := r4NativeListenerCallObserved(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/registry/"+sid), idRefListenerAPIToken, nil)
		unsubAns, unsubObs, unsubLogs := r4NativeSendObserved(t, s, identifierBuiltRequest{
			Method:     http.MethodDelete,
			Path:       "/api/v1/issues/" + issueKey + "/subscribers/" + sid,
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("p02-sha-unsub-" + s.Role + "-" + tc.name),
		})
		resolveErr, msgErr, receiptErr, readCopyErr, attempts := r4NativePostMentionAndMessage(
			t, h, s, issueKey, "session:"+sid, "aside", "d03-"+tc.name)

		s.Probes.ListenerProxy.mu.Lock()
		afterCalls := slices.Clone(s.Probes.ListenerProxy.calls[beforeProxyCalls:])
		s.Probes.ListenerProxy.mu.Unlock()
		proxyPaths := make([]string, 0, len(afterCalls))
		for _, c := range afterCalls {
			proxyPaths = append(proxyPaths, c.Method+" "+c.Path)
		}
		afterRaw := r4NativeGetKVBytes(t, s.Probes.NATSJetStream, "envoy_interests", sid)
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
		}
	}

	hIssue := r4NativeCreateIssue(t, head, "P02 layout checksum H")
	var bIssue, wIssue string
	if base != nil {
		bIssue = r4NativeCreateIssue(t, base, "P02 layout checksum B")
	}
	if warn != nil {
		wIssue = r4NativeCreateIssue(t, warn, "P02 layout checksum W")
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var wObs *r4Observation
			var bObs shaObs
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
				wAttempts = &wo.attempts
				wPaths = wo.proxyPaths
			}
			if base != nil {
				bObs = observe(t, base, bIssue, tc)
				if bObs.intAns.status != http.StatusInternalServerError || bObs.regAns.status != http.StatusInternalServerError {
					t.Fatalf("B %s native statuses int=%d reg=%d, want 500/500", tc.name, bObs.intAns.status, bObs.regAns.status)
				}
				if !bytes.Equal(bObs.manifestBefore, bObs.manifestAfter) {
					t.Errorf("B %s: stored KV manifest bytes mutated during read", tc.name)
				}
			}
			hObs := observe(t, head, hIssue, tc)
			if hObs.intAns.status != http.StatusInternalServerError || hObs.regAns.status != http.StatusInternalServerError {
				t.Fatalf("H %s native statuses int=%d reg=%d, want 500/500", tc.name, hObs.intAns.status, hObs.regAns.status)
			}
			if !bytes.Equal(hObs.manifestBefore, hObs.manifestAfter) {
				t.Errorf("H %s: stored KV manifest bytes mutated during read", tc.name)
			}
			if base != nil {
				r4NativeCompareAttemptSets(t, "r4/native/layout-checksum/"+tc.name+"/attempts", wAttempts, bObs.attempts, hObs.attempts, "D03", tc.sha, r4TransformLoneCRToLF)
				if !slices.Equal(bObs.proxyPaths, hObs.proxyPaths) {
					t.Errorf("H %s: D03 outbound lookup inputs/counts %v differ from B %v", tc.name, hObs.proxyPaths, bObs.proxyPaths)
				}
				if warn != nil && !slices.Equal(wPaths, bObs.proxyPaths) {
					t.Logf("W/B %s: D03 outbound listener requests differ: W=%v B=%v", tc.name, wPaths, bObs.proxyPaths)
				}
			}

			_, hIntErr := r4NativeJSONErrorField(t, hObs.intAns.body)
			_, hRegErr := r4NativeJSONErrorField(t, hObs.regAns.body)
			_, hUnsubErr := r4NativeJSONErrorField(t, hObs.unsubAns.body)
			if tc.hasLoneCR {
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
				if base != nil {
					r4NativeAssertCompareTriple(t, "r4/native/layout-checksum/"+tc.name, wObs, bObs.obs, hObs.obs,
						r4ComparisonConfig{},
						r4ComparisonConfig{
							Permitted: []r4PermittedTransform{
								{RuleID: "D03", Location: r4JSONLocation("native_interests", "$.error"), Kind: r4TransformLoneCRToLF, Slot: tc.sha},
								{RuleID: "D03", Location: r4JSONLocation("native_registry", "$.error"), Kind: r4TransformLoneCRToLF, Slot: tc.sha},
								{RuleID: "D03", Location: r4JSONLocation("dispatch_unsub", "$.error"), Kind: r4TransformLoneCRToLF, Slot: tc.sha},
							},
						})
					for label, pair := range map[string][2]string{
						"comment_deliveries.resolve_error": {bObs.resolveError, hObs.resolveError},
						"message_deliveries.error":         {bObs.msgError, hObs.msgError},
						"receipt.payload.error":            {bObs.receiptError, hObs.receiptError},
						"message-read.delivery.error":      {bObs.readCopyError, hObs.readCopyError},
					} {
						if r4NativeLoneCRLineFeeds(pair[0]) != pair[1] {
							t.Errorf("H %s %s differs from exact lone-CR-to-LF transform of B", tc.name, label)
						}
					}
				}
			} else if base != nil {
				r4NativeAssertCompareTriple(t, "r4/native/layout-checksum/"+tc.name, wObs, bObs.obs, hObs.obs, r4ComparisonConfig{}, r4ComparisonConfig{})
				if hObs.resolveError != bObs.resolveError || hObs.msgError != bObs.msgError ||
					hObs.receiptError != bObs.receiptError || hObs.readCopyError != bObs.readCopyError {
					t.Errorf("H %s control changed non-lone-CR checksum attempt diagnostic relative to B", tc.name)
				}
			}
		})
	}
}

func r4NativeCaseDeliveryModeTitle(t *testing.T, h *identifierRefusalsHarness) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}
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

	probe := func(t *testing.T, s *identifierRoleStack, tc dmCase) (unadv, unread httpAnswer, obs r4Observation, storedTitle string) {
		t.Helper()
		sid := "r4-p02-dm-" + tc.name
		reg := r4NativeRegisterSession(t, s, sid, map[string]any{
			"title":        tc.title,
			"capabilities": []string{"aside"},
		})
		if reg.status != http.StatusOK {
			t.Fatalf("%s register %s: status=%d body=%s", s.Role, sid, reg.status, string(reg.body))
		}
		start := time.Now().UTC()
		var unadvObs, unreadObs identifierObservedAnswer
		unadv, unadvObs = r4NativeListenerCallObserved(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/send"), dispatchBearer, map[string]any{
			"source":         "dispatch",
			"target_session": sid,
			"message":        "unadvertised delivery mode probe",
			"payload":        `{"delivery":{"mode":"steer"}}`,
		})
		unread, unreadObs = r4NativeListenerCallObserved(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/send"), dispatchBearer, map[string]any{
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
		return unadv, unread, obs, info.Title
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var wObs *r4Observation
			var bObs r4Observation
			if warn != nil {
				wU, wR, wo, _ := probe(t, warn, tc)
				if wU.status < 400 || wR.status < 400 {
					t.Fatalf("W %s expected 4xx refusals, got unadv=%d unread=%d", tc.name, wU.status, wR.status)
				}
				wObs = &wo
			}
			if base != nil {
				bU, bR, bo, _ := probe(t, base, tc)
				if bU.status < 400 || bR.status < 400 {
					t.Fatalf("B %s expected 4xx refusals, got unadv=%d unread=%d", tc.name, bU.status, bR.status)
				}
				bObs = bo
			}
			hUnadv, hUnread, hObs, hStoredTitle := probe(t, head, tc)
			if hUnadv.status < 400 || hUnread.status < 400 {
				t.Fatalf("H %s expected 4xx refusals, got unadv=%d unread=%d", tc.name, hUnadv.status, hUnread.status)
			}
			if hStoredTitle != tc.title {
				t.Errorf("H %s: stored listener title mutated (want exact source bytes)", tc.name)
			}
			_, hUnadvErr := r4NativeJSONErrorField(t, hUnadv.body)
			_, hUnreadErr := r4NativeJSONErrorField(t, hUnread.body)

			if tc.hasLoneCR {
				wantTitle := r4NativeLoneCRLineFeeds(tc.title)
				if r4NativeHoldsLoneCR(hUnadvErr) || !strings.Contains(hUnadvErr, wantTitle) {
					t.Errorf("H %s: native deliveryModeVerdictFor unadvertised refusal did not convert title lone CR to LF", tc.name)
				}
				if r4NativeHoldsLoneCR(hUnreadErr) || !strings.Contains(hUnreadErr, wantTitle) {
					t.Errorf("H %s: native deliveryModeVerdictFor unreadable refusal did not convert title lone CR to LF", tc.name)
				}
				if base != nil {
					r4NativeAssertCompareTriple(t, "r4/native/delivery-mode-title/"+tc.name, wObs, bObs, hObs,
						r4ComparisonConfig{},
						r4ComparisonConfig{
							Permitted: []r4PermittedTransform{
								{RuleID: "D34", Location: r4JSONLocation("unadvertised", "$.error"), Kind: r4TransformLoneCRToLF, Slot: tc.title},
								{RuleID: "D34", Location: r4JSONLocation("unreadable", "$.error"), Kind: r4TransformLoneCRToLF, Slot: tc.title},
							},
						})
				}
			} else if base != nil {
				r4NativeAssertCompareTriple(t, "r4/native/delivery-mode-title/"+tc.name, wObs, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{})
			}
		})
	}

	// Drop steer after preflight registry read so the refusal comes from native deliveryModeVerdictFor rather than Dispatch preflight.
	t.Run("post-preflight-capability-drop", func(t *testing.T) {
		const (
			sid   = "r4-d34-cap-drop"
			title = "DMDROPAA\rDMDROPBB"
		)
		driveDrop := func(t *testing.T, role string, input identifierRoleInput) (msgErr, receiptErr string, attempts r4NativeAttemptSet) {
			t.Helper()
			eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
				Role:  role + "-d34-capdrop",
				Input: input,
				Rig:   h.Rig,
			})
			defer eph.stop(t)
			issueKey := r4NativeCreateIssue(t, eph.Stack, "D34 cap drop "+role)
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
			start := time.Now().UTC()
			sendsBefore := eph.Stack.Probes.ListenerProxy.sendRequests.Load()
			msgBody, _ := json.Marshal(map[string]any{
				"body":     "D34 post-preflight steer drop",
				"target":   "session:" + sid,
				"delivery": "steer",
			})
			mAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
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
			return *mPtr, *rPtr, r4NativeCaptureAttemptSet(t, eph.Stack, "", mOut.ID, start, sendsBefore)
		}

		var wAttempts *r4NativeAttemptSet
		var bMsgErr, bRecErr string
		var bAttempts r4NativeAttemptSet
		if h.Inputs.Mode == idRefModeComplete {
			_, _, wa := driveDrop(t, "W", h.Inputs.Warning)
			wAttempts = &wa
			bMsgErr, bRecErr, bAttempts = driveDrop(t, "B", h.Inputs.Base)
		}
		hMsgErr, hRecErr, hAttempts := driveDrop(t, "H", h.Inputs.Head)
		if h.Inputs.Mode == idRefModeComplete {
			r4NativeCompareAttemptSets(t, "r4/native/delivery-mode-title/post-preflight-capability-drop", wAttempts, bAttempts, hAttempts, "D34", title, r4TransformLoneCRToLF)
		}
		wantTitle := r4NativeLoneCRLineFeeds(title)
		if r4NativeHoldsLoneCR(hMsgErr) || !strings.Contains(hMsgErr, wantTitle) {
			t.Errorf("H cap-drop message_deliveries.error did not carry native LF-converted title")
		}
		if r4NativeHoldsLoneCR(hRecErr) || !strings.Contains(hRecErr, wantTitle) {
			t.Errorf("H cap-drop receipt payload.error did not carry native LF-converted title")
		}
		if bMsgErr != "" && r4NativeLoneCRLineFeeds(bMsgErr) != hMsgErr {
			t.Errorf("H cap-drop message_deliveries.error differs from exact lone-CR-to-LF transform of B")
		}
		if bRecErr != "" && r4NativeLoneCRLineFeeds(bRecErr) != hRecErr {
			t.Errorf("H cap-drop receipt payload.error differs from exact lone-CR-to-LF transform of B")
		}
	})
}

func r4NativeCaseSlotDRead(t *testing.T, h *identifierRefusalsHarness) {
	// One issue per stack serves every form: the near-copy gate refuses a second create whose title differs only by the form name (409 POSSIBLE_DUPLICATE).
	issues := map[string]string{"H": r4NativeCreateIssue(t, h.ensureHeadStack(t), "P03 slot D read H")}
	if h.Inputs.Mode == idRefModeComplete {
		issues["B"] = r4NativeCreateIssue(t, h.ensureBaseStack(t), "P03 slot D read B")
		issues["W"] = r4NativeCreateIssue(t, r4NativeEnsureWarningStack(t, h), "P03 slot D read W")
	}
	for _, form := range r4NativeIdentifierForms("SLDRD") {
		t.Run(form.name, func(t *testing.T) { r4NativeSlotDReadForm(t, h, form, issues) })
	}
}

func r4NativeSlotDReadForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm, issues map[string]string) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}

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
	}

	probe := func(t *testing.T, s *identifierRoleStack, issueKey string) slotDObs {
		t.Helper()
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})
		roleAns, roleObs := r4NativeListenerCallObserved(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/roles/"+roleName+"?include=unresponsive"), idRefListenerAPIToken, nil)
		resolveErr, msgErr, receiptErr, readCopyErr, attempts := r4NativePostMentionAndMessage(
			t, h, s, issueKey, "role:"+roleName, "aside", "slotd-read")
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
		}
	}

	hIssue := issues["H"]
	var wObs *r4Observation
	var wAttempts *r4NativeAttemptSet
	var bObs slotDObs
	if warn != nil {
		wo := probe(t, warn, issues["W"])
		if wo.roleAns.status != http.StatusNotFound {
			t.Fatalf("W slot-d/read GET /v1/roles status=%d, want 404", wo.roleAns.status)
		}
		wObs = &wo.obs
		wAttempts = &wo.attempts
	}
	if base != nil {
		bObs = probe(t, base, issues["B"])
		if bObs.roleAns.status != http.StatusNotFound {
			t.Fatalf("B slot-d/read GET /v1/roles status=%d, want 404", bObs.roleAns.status)
		}
	}

	hObs := probe(t, head, hIssue)
	if base != nil {
		r4NativeCompareAttemptSets(t, "r4/native/slot-d/read/attempts", wAttempts, bObs.attempts, hObs.attempts, "D33", holderID, r4TransformWholeIdentifier)
	}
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
	if base != nil {
		r4NativeFormTriple(t, form, "r4/native/slot-d/read", wObs, bObs.obs, hObs.obs,
			r4ComparisonConfig{},
			r4ComparisonConfig{
				Permitted: []r4PermittedTransform{
					{RuleID: "D33", Location: r4JSONLocation("role_get", "$.error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
				},
			})
		for label, pair := range map[string][2]string{
			"comment_deliveries.resolve_error": {bObs.resolveErr, hObs.resolveErr},
			"message_deliveries.error":         {bObs.msgErr, hObs.msgErr},
			"receipt.payload.error":            {bObs.receiptErr, hObs.receiptErr},
			"message-read.delivery.error":      {bObs.readCopyErr, hObs.readCopyErr},
		} {
			if pair[1] != strings.ReplaceAll(pair[0], holderID, form.shown()) {
				t.Errorf("H slot-d/read %s differs from B with only holder replaced by LoneCRWords", label)
			}
		}
	}
}

func r4NativeCaseSlotDPublish(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeIdentifierForms("SLDPB") {
		t.Run(form.name, func(t *testing.T) { r4NativeSlotDPublishForm(t, h, form) })
	}
}

func r4NativeSlotDPublishForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}
	dispatchBearer := r4NativeDispatchBearer(t, h.Rig)

	leftTok, rightTok, holderID := form.left, form.right, form.value
	const roleName = "r4-slotd-pub-role"

	probe := func(s *identifierRoleStack) (keepFalseDispatch, keepFalseEnvoy httpAnswer, obs r4Observation) {
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})
		start := time.Now().UTC()
		keepFalse := false
		// Record the empirical native-capture finding: source:"dispatch" with keep:false
		// (and no dispatch_post / keep_for) is refused 400 first at cmd/listener/api.go:1769.
		var dispObs, envObs identifierObservedAnswer
		keepFalseDispatch, dispObs = r4NativeListenerCallObserved(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/publish"), dispatchBearer, map[string]any{
			"source":  "dispatch",
			"topic":   "notifications.role." + roleName,
			"message": "slot D publish keep:false dispatch",
			"keep":    &keepFalse,
		})
		// source:"envoy" with keep:false passes source validation and reaches refuseRoleHolder -> roleHolderRefusal.
		keepFalseEnvoy, envObs = r4NativeListenerCallObserved(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/publish"), idRefListenerAPIToken, map[string]any{
			"source":  "envoy",
			"topic":   "notifications.role." + roleName,
			"message": "slot D publish keep:false envoy",
			"keep":    &keepFalse,
		})
		obs = r4Observation{
			Role: s.Role,
			Answers: map[string]identifierObservedAnswer{
				"dispatch_400": dispObs,
				"envoy_404":    envObs,
			},
			Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
		}
		return keepFalseDispatch, keepFalseEnvoy, obs
	}

	var wObs *r4Observation
	var wEnvoy, bEnvoy httpAnswer
	var bObs r4Observation
	if warn != nil {
		var wDisp httpAnswer
		var wo r4Observation
		wDisp, wEnvoy, wo = probe(warn)
		if wDisp.status != http.StatusBadRequest || wEnvoy.status != http.StatusNotFound {
			t.Fatalf("W slot-d/publish unexpected statuses dispatch=%d envoy=%d, want 400/404", wDisp.status, wEnvoy.status)
		}
		wObs = &wo
	}
	if base != nil {
		var bDisp httpAnswer
		bDisp, bEnvoy, bObs = probe(base)
		if bDisp.status != http.StatusBadRequest || bEnvoy.status != http.StatusNotFound {
			t.Fatalf("B slot-d/publish unexpected statuses dispatch=%d envoy=%d, want 400/404", bDisp.status, bEnvoy.status)
		}
	}

	hDisp, hEnvoy, hObs := probe(head)
	if hDisp.status != http.StatusBadRequest {
		t.Errorf("H slot-d/publish: expected source:dispatch keep:false to refuse 400 first (cmd/listener/api.go:1769), got %d", hDisp.status)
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
	if r4NativeHoldsLoneCR(holderID) && (!strings.Contains(parsed.Error, r4NativeLoneCRWords) || strings.Contains(parsed.Error, leftTok) || strings.Contains(parsed.Error, rightTok)) {
		t.Errorf("H slot-d/publish: native RoleRefusal.Error did not protect lone-CR holder with LoneCRWords")
	}
	if base != nil {
		r4NativeFormTriple(t, form, "r4/native/slot-d/publish", wObs, bObs, hObs,
			r4ComparisonConfig{},
			r4ComparisonConfig{
				Permitted: []r4PermittedTransform{
					{RuleID: "D33", Location: r4JSONLocation("envoy_404", "$.error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
				},
			})
	}

	t.Run("dispatch-unheld-role-publish", func(t *testing.T) {
		const dispRole = "r4-slotd-disp-pub-role"
		driveDispPublish := func(t *testing.T, role string, input identifierRoleInput, native404Body []byte) (keptState, refusedMsgErr, refusedReceiptErr string, sawPublish int, attempts r4NativeAttemptSet) {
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
			issueKey := r4NativeCreateIssue(t, eph.Stack, "Slot D Dispatch publish "+role)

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

			msgBody, _ := json.Marshal(map[string]any{"body": "unheldRoleTarget queued", "target": "role:" + dispRole, "delivery": "aside"})
			m1, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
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

			returnNative404.Store(true)
			start := time.Now().UTC()
			sendsBefore := eph.Stack.Probes.ListenerProxy.sendRequests.Load()
			msgBody2, _ := json.Marshal(map[string]any{"body": "unheldRoleTarget refused", "target": "role:" + dispRole, "delivery": "aside"})
			m2, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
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
			return keptState, *errPtr, *recPtr, int(publishCalls.Load()), r4NativeCaptureAttemptSet(t, eph.Stack, "", m2Out.ID, start, sendsBefore)
		}

		var wAttempts *r4NativeAttemptSet
		var bKept, bMsgErr, bRecErr string
		var bAttempts r4NativeAttemptSet
		if h.Inputs.Mode == idRefModeComplete {
			wKept, wMsgErr, _, wPub, wa := driveDispPublish(t, "W", h.Inputs.Warning, wEnvoy.body)
			// W predates unheldRoleTarget (internal/dispatch/api/envoy_resolve.go at 6cece6d2 has no PublishToRole route), so its answer is recorded as an absence and left out of the comparison.
			if wPub == 0 {
				t.Logf("w-absent: r4/native/slot-d/publish/dispatch-unheld-role-publish/%s W made no POST /v1/messages/publish (kept_state=%q refused_error_sha=%s)",
					form.name, wKept, sha256HexString(wMsgErr)[:12])
			} else {
				wAttempts = &wa
			}
			var bPub int
			bKept, bMsgErr, bRecErr, bPub, bAttempts = driveDispPublish(t, "B", h.Inputs.Base, bEnvoy.body)
			if bPub < 2 {
				t.Fatalf("B expected >=2 POST /v1/messages/publish calls via unheldRoleTarget, got %d", bPub)
			}
		}
		hKept, hMsgErr, hRecErr, hPub, hAttempts := driveDispPublish(t, "H", h.Inputs.Head, hEnvoy.body)
		if hPub < 2 {
			t.Fatalf("H expected >=2 POST /v1/messages/publish calls via unheldRoleTarget, got %d", hPub)
		}
		if h.Inputs.Mode == idRefModeComplete {
			r4NativeCompareAttemptSets(t, "r4/native/slot-d/publish/dispatch-unheld-role-publish", wAttempts, bAttempts, hAttempts, "D33", holderID, r4TransformWholeIdentifier)
		}
		if bKept != "" && hKept != bKept {
			t.Errorf("H unheldRoleTarget kept state=%q differs from B=%q", hKept, bKept)
		}
		if r4NativeHoldsLoneCR(holderID) && (!strings.Contains(hMsgErr, r4NativeLoneCRWords) || strings.Contains(hMsgErr, leftTok) || strings.Contains(hMsgErr, rightTok)) {
			t.Errorf("H Dispatch PublishToRole message_deliveries.error did not protect lone-CR holder")
		}
		if r4NativeHoldsLoneCR(holderID) && (!strings.Contains(hRecErr, r4NativeLoneCRWords) || strings.Contains(hRecErr, leftTok) || strings.Contains(hRecErr, rightTok)) {
			t.Errorf("H Dispatch PublishToRole receipt payload.error did not protect lone-CR holder")
		}
		if bMsgErr != "" && hMsgErr != strings.ReplaceAll(bMsgErr, holderID, form.shown()) {
			t.Errorf("H Dispatch PublishToRole message_deliveries.error differs from B with only holder replaced")
		}
		if bRecErr != "" && hRecErr != strings.ReplaceAll(bRecErr, holderID, form.shown()) {
			t.Errorf("H Dispatch PublishToRole receipt payload.error differs from B with only holder replaced")
		}
	})
}

func r4NativeCaseSlotDSend(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeIdentifierForms("SLDSD") {
		t.Run(form.name, func(t *testing.T) { r4NativeSlotDSendForm(t, h, form) })
	}
}

func r4NativeSlotDSendForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm) {
	head := h.ensureHeadStack(t)
	var base, warn *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		base = h.ensureBaseStack(t)
		warn = r4NativeEnsureWarningStack(t, h)
	}
	dispatchBearer := r4NativeDispatchBearer(t, h.Rig)

	leftTok, rightTok, holderID := form.left, form.right, form.value
	const roleName = "r4-slotd-send-role"

	probe := func(s *identifierRoleStack) (httpAnswer, r4Observation) {
		r4NativePutKVJSON(t, s.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
			"holder_session_id":   holderID,
			"claimed_at":          time.Now().UnixMilli(),
			"previous_session_id": "",
		})
		ans, obsAns := r4NativeListenerCallObserved(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/send"), dispatchBearer, map[string]any{
			"source":         "dispatch",
			"target_session": "r4-slotd-gone-target",
			"role":           roleName,
			"message":        "slot D role-marked send",
		})
		return ans, r4Observation{
			Role:    s.Role,
			Answers: map[string]identifierObservedAnswer{"send_404": obsAns},
			Window:  obsAns.Window,
		}
	}

	var wObs *r4Observation
	var bObs r4Observation
	if warn != nil {
		wAns, wo := probe(warn)
		if wAns.status != http.StatusNotFound {
			t.Fatalf("W slot-d/send status=%d, want 404", wAns.status)
		}
		wObs = &wo
	}
	if base != nil {
		bAns, bo := probe(base)
		if bAns.status != http.StatusNotFound {
			t.Fatalf("B slot-d/send status=%d, want 404", bAns.status)
		}
		bObs = bo
	}
	hAns, hObs := probe(head)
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
	if r4NativeHoldsLoneCR(holderID) && (!strings.Contains(parsed.Error, r4NativeLoneCRWords) || strings.Contains(parsed.Error, leftTok) || strings.Contains(parsed.Error, rightTok)) {
		t.Errorf("H slot-d/send: native role-marked send refusal did not protect lone-CR holder with LoneCRWords")
	}
	if base != nil {
		r4NativeFormTriple(t, form, "r4/native/slot-d/send", wObs, bObs, hObs,
			r4ComparisonConfig{},
			r4ComparisonConfig{
				Permitted: []r4PermittedTransform{
					{RuleID: "D33", Location: r4JSONLocation("send_404", "$.error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
				},
			})
	}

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
			issueKey := r4NativeCreateIssue(t, eph.Stack, "Slot D Dispatch send "+role)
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
					answer, observed := r4NativeListenerCallObserved(t, eph.Stack.DirectHTTP, r.Method, eph.Stack.Listener.url(r.URL.RequestURI()), dispatchBearer, body)
					nativeRefusal = observed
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
			mAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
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
			r4NativeWaitUntil(t, 10*time.Second, role+" role-marked send awaiting role holder", func() bool {
				var st string
				var claimedNil bool
				return eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT state, claimed_at IS NULL FROM message_deliveries WHERE message_id = $1 AND attempt = 1`, mOut.ID).Scan(&st, &claimedNil) == nil && st == "pending" && claimedNil
			})
			// The sweep is held off (DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL) because the aging below makes the attempt owed, and a sweep send claiming it first would move the compared Retry onto a second attempt.
			// Age created_at past roleHolderWait = roleholder.KeptRoleWindow (message_delivery.go:1126, by Postgres's clock, no test hook) identically on B and H before the compared retry.
			var agedCreatedAt time.Time
			if err := eph.Stack.Pool.QueryRow(context.Background(),
				`UPDATE message_deliveries SET created_at = now() - interval '2 hours' WHERE message_id = $1 AND attempt = 1 RETURNING created_at`, mOut.ID).Scan(&agedCreatedAt); err != nil {
				t.Fatalf("%s age role-marked send attempt: %v", role, err)
			}
			retryStart := time.Now().UTC()
			eventsBefore := r4NativeEventsHighWater(t, eph.Stack)
			retryBody, _ := json.Marshal(map[string]any{"delivery": "aside"})
			retryAns, retryObs, _ := r4NativeSendObserved(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodPost, Path: "/api/v2/messages/" + mOut.ID + "/deliveries", Body: string(retryBody),
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("slotd-dispsend-retry-" + role),
			})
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
			readAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
				Method: http.MethodGet, Path: "/api/v1/messages/" + mOut.ID,
				Credential: credPersonCookie, UserAgent: h.nextUserAgent("slotd-dispsend-rd-" + role),
			})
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
				attempts:      r4NativeCaptureAttemptSet(t, eph.Stack, "", mOut.ID, start, sendsBefore),
				recipients:    r4NativeRetryWriteRecipients(t, eph.Stack, mOut.ID, dispRole, eventsBefore),
			}
		}

		var wDisp, bDisp dispSendObs
		if h.Inputs.Mode == idRefModeComplete {
			wDisp = driveDispSend(t, "W", h.Inputs.Warning)
			bDisp = driveDispSend(t, "B", h.Inputs.Base)
		}
		hDisp := driveDispSend(t, "H", h.Inputs.Head)
		for label, pair := range map[string][2]string{
			"message_deliveries.error":    {bDisp.msgErr, hDisp.msgErr},
			"receipt.payload.error":       {bDisp.recErr, hDisp.recErr},
			"message-read.delivery.error": {bDisp.readErr, hDisp.readErr},
		} {
			if h.Inputs.Mode == idRefModeComplete && pair[1] != pair[0] {
				t.Errorf("H dispatch role-marked send %s changed the pinned-session retry diagnostic relative to B", label)
			}
		}
		if h.Inputs.Mode == idRefModeComplete {
			_, nativeError := r4NativeJSONErrorField(t, hDisp.nativeRefusal.Body)
			if !strings.Contains(nativeError, form.shown()) {
				t.Errorf("H Dispatch role-marked native refusal did not retain the holder display policy")
			}
			r4NativeFormTriple(t, form, "r4/native/slot-d/send/dispatch-role-marked-send/native",
				&r4Observation{Role: "W", Answers: map[string]identifierObservedAnswer{"native": wDisp.nativeRefusal}},
				r4Observation{Role: "B", Answers: map[string]identifierObservedAnswer{"native": bDisp.nativeRefusal}},
				r4Observation{Role: "H", Answers: map[string]identifierObservedAnswer{"native": hDisp.nativeRefusal}},
				r4ComparisonConfig{}, r4ComparisonConfig{Permitted: []r4PermittedTransform{
					{RuleID: "D33", Location: r4JSONLocation("native", "$.error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
				}})
			r4NativeCompareAttemptSets(t, "r4/native/slot-d/send/dispatch-role-marked-send/pinned-retry", &wDisp.attempts, bDisp.attempts, hDisp.attempts, "", "", "")
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(bDisp.msgID, hDisp.msgID, "messages.id"); err != nil {
				t.Fatalf("bind slot-d/send message id: %v", err)
			}
			agedBind := identifierTimestampBinding{
				SourceColumn:  "message_deliveries.created_at",
				LeftExpected:  bDisp.agedAt,
				RightExpected: hDisp.agedAt,
				Preexisting:   true,
			}
			wbBinder := newIdentifierIDBinder()
			if err := wbBinder.BindPair(wDisp.msgID, bDisp.msgID, "messages.id"); err != nil {
				t.Fatalf("bind W/B slot-d/send message id: %v", err)
			}
			wbAgedBind := identifierTimestampBinding{
				SourceColumn:  "message_deliveries.created_at",
				LeftExpected:  wDisp.agedAt,
				RightExpected: bDisp.agedAt,
				Preexisting:   true,
			}
			// The Retry carries no Idempotency-Key, so B executes it afresh and WB-1's appended write_recipients applies, at the value the fixture determines.
			r4NativeFormTriple(t, form, "r4/native/slot-d/send/dispatch-role-marked-send",
				&r4Observation{
					Role:    "W",
					Answers: map[string]identifierObservedAnswer{"aged_retry": wDisp.retryObs},
					Tables:  map[string][]r4TableRow{"message_deliveries": {wDisp.row}},
					Window:  wDisp.window,
				},
				r4Observation{
					Role:    "B",
					Answers: map[string]identifierObservedAnswer{"aged_retry": bDisp.retryObs},
					Tables:  map[string][]r4TableRow{"message_deliveries": {bDisp.row}},
					Window:  bDisp.window,
				},
				r4Observation{
					Role:    "H",
					Answers: map[string]identifierObservedAnswer{"aged_retry": hDisp.retryObs},
					Tables:  map[string][]r4TableRow{"message_deliveries": {hDisp.row}},
					Window:  hDisp.window,
				},
				r4ComparisonConfig{
					IDBinder: wbBinder,
					AnswerConfigs: map[string]identifierComparisonConfig{
						"aged_retry": {
							IDPaths:        map[string]string{"$.message_id": "messages.id"},
							TimestampPaths: map[string]identifierTimestampBinding{"$.created_at": wbAgedBind},
							CompatRules: []identifierCompatibilityRule{{
								ID: "WB-1", Version: wToBCompatibilityListV1Version, ExpectWriteRecipients: &bDisp.recipients,
							}},
						},
					},
					TableIDPaths:    map[string]string{"message_deliveries.message_id": "messages.id"},
					TableTimestamps: map[string]identifierTimestampBinding{"message_deliveries.created_at": wbAgedBind},
				},
				r4ComparisonConfig{
					IDBinder: binder,
					AnswerConfigs: map[string]identifierComparisonConfig{
						"aged_retry": {
							IDPaths: map[string]string{
								"$.message_id": "messages.id",
								"$.write_recipients.items[0].attempts[0].item_id": "messages.id",
							},
							TimestampPaths: map[string]identifierTimestampBinding{"$.created_at": agedBind},
						},
					},
					TableIDPaths:    map[string]string{"message_deliveries.message_id": "messages.id"},
					TableTimestamps: map[string]identifierTimestampBinding{"message_deliveries.created_at": agedBind},
				})
		}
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
		nativeLogs   string
		dispatchAns  httpAnswer
		dispatchLogs []string
		obs          r4Observation
		proxyCalls   int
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
		issueKey := r4NativeCreateIssue(t, eph.Stack, "D05 registry Refresh "+role)
		// Seed a stored lone-CR claim holder so Dispatch's POST /claim calls GET /v1/registry/<badID>
		// without tripping request-input lone-CR validation.
		claimActor, _ := json.Marshal(map[string]string{"kind": "session", "id": badID})
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`UPDATE issues SET claimed_by = $1::jsonb, claimed_at = now() WHERE key = $2`,
			string(claimActor), issueKey); err != nil {
			t.Fatalf("%s D05 seed stored lone-CR claim: %v", role, err)
		}

		r4NativeCutListenerNATS(t, proxy, eph.Stack.Listener.Output.String)
		defer proxy.Restore()

		start := time.Now().UTC()
		client := &http.Client{Timeout: 15 * time.Second}
		var nativeAns httpAnswer
		var nativeObs identifierObservedAnswer
		// A read made while the listener's client still reads as connected answers at once (a 404, or the in-memory refusal of a key the bucket cannot hold) instead of waiting on the reconnect; the listener runs several bus clients, so one disconnect line does not prove the registry's client saw the cut, and such an answer is a lost race to read again.
		r4NativeWaitUntil(t, 30*time.Second, role+" native registry read on a reconnecting listener", func() bool {
			nativeAns, nativeObs = r4NativeListenerCallObserved(t, client, http.MethodGet, eph.Stack.Listener.url("/v1/registry/"+url.PathEscape(badID)+"?include=unresponsive"), idRefListenerAPIToken, nil)
			return nativeAns.status == http.StatusServiceUnavailable
		})

		beforeCalls := len(eph.ListenerProxy.Calls())
		claimBody, _ := json.Marshal(map[string]any{"actor": map[string]string{"kind": "session", "id": "r4-d05-contender"}})
		dispAns, dispObs, dispLogs := r4NativeSendObserved(t, eph.Stack, identifierBuiltRequest{
			Method:     http.MethodPost,
			Path:       "/api/v1/issues/" + issueKey + "/claim",
			Body:       string(claimBody),
			Credential: credSharedAgent,
			UserAgent:  h.nextUserAgent("d05-disp-" + role),
		})
		afterCalls := len(eph.ListenerProxy.Calls())
		return regReadObs{
			nativeAns:    nativeAns,
			nativeLogs:   eph.Stack.Listener.Output.String(),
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
		}
	}

	var wObs *r4Observation
	var bObs regReadObs
	if h.Inputs.Mode == idRefModeComplete {
		wo := probe(t, "W", h.Inputs.Warning)
		if wo.nativeAns.status != http.StatusServiceUnavailable {
			t.Fatalf("W target-read/registry native status=%d, want 503", wo.nativeAns.status)
		}
		wObs = &wo.obs
		bObs = probe(t, "B", h.Inputs.Base)
		if bObs.nativeAns.status != http.StatusServiceUnavailable {
			t.Fatalf("B target-read/registry native status=%d, want 503", bObs.nativeAns.status)
		}
		if bObs.proxyCalls < 1 {
			t.Fatalf("B target-read/registry Dispatch made %d proxy calls, want >=1", bObs.proxyCalls)
		}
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
	if !strings.Contains(hErr, form.shown()) {
		t.Errorf("H target-read/registry: Refresh timeout diagnostic did not replace lone-CR session ID with LoneCRWords")
	}
	if h.Inputs.Mode == idRefModeComplete {
		_, bErr := r4NativeJSONErrorField(t, bObs.nativeAns.body)
		if !strings.Contains(bErr, "read session "+badID+" from the bucket") {
			t.Errorf("B target-read/registry: baseline error did not name raw Refresh read")
		}
		r4NativeFormTriple(t, form, "r4/target-read/registry", wObs, bObs.obs, hObs.obs,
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
	}
	tokens := []identifierSideTokenPair{{FieldID: "session_id", Left: leftTok, Right: rightTk}}
	if r4NativeHoldsLoneCR(badID) {
		r4NativeAssertNoLeakOnH(t, "r4/target-read/registry/native", hObs.nativeAns.body, hObs.nativeAns.header, strings.Split(hObs.nativeLogs, "\n"), tokens, nil)
		r4NativeAssertNoLeakOnH(t, "r4/target-read/registry/dispatch", hObs.dispatchAns.body, hObs.dispatchAns.header, hObs.dispatchLogs, tokens, nil)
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

	probe := func(t *testing.T, role string, input identifierRoleInput) (httpAnswer, r4Observation, string) {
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

		var lastAns httpAnswer
		var lastObs identifierObservedAnswer
		var lastFired bool
		for attempt := range 10 {
			roleName := fmt.Sprintf("r4-d06-moved-role-%d", attempt)
			natsProxy.Restore()
			if attempt > 0 {
				r4NativeWaitUntil(t, 10*time.Second, role+" listener NATS reconnected before retry", func() bool {
					ans := r4NativeListenerCall(t, client, http.MethodGet, lst.url("/v1/roles/"+roleName), idRefListenerAPIToken, nil)
					return ans.status == http.StatusNotFound || ans.status == http.StatusOK
				})
			}
			r4NativeResetRoleFixtures(t, eph.Stack.Probes.NATSJetStream, roleName)
			r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
				"holder_session_id":   holderID,
				"claimed_at":          time.Now().UnixMilli(),
				"previous_session_id": "",
			})

			// Cut after the two role-claim reads complete so RefreshFromLeader starts on a reconnecting connection.
			fired := natsProxy.ArmCutAfter(makeClaimMatcher(roleName), 2)
			lastAns, lastObs = r4NativeListenerCallObserved(t, client, http.MethodPost, lst.url("/v1/messages/send"), dispatchBearer, map[string]any{
				"source":         "dispatch",
				"target_session": fmt.Sprintf("r4-d06-old-target-%d", attempt),
				"role":           roleName,
				"message":        fmt.Sprintf("moved role send attempt %d", attempt),
			})
			select {
			case <-fired:
				lastFired = true
				_, lastErr := r4NativeJSONErrorField(t, lastAns.body)
				// BoundedOn returns a bare deadline when the cut overtakes an already-started
				// call. Only the reconnect-wait outcome satisfies this case's staging.
				if lastAns.status == http.StatusServiceUnavailable &&
					strings.Contains(lastErr, "read role holder session: read session ") &&
					strings.Contains(lastErr, "from the bucket: bus: NATS is reconnecting:") {
					return lastAns, r4Observation{
						Role:    role,
						Answers: map[string]identifierObservedAnswer{"send_503": lastObs},
						Window:  lastObs.Window,
					}, lst.Output.String()
				}
			default:
				lastFired = false
			}
		}
		t.Fatalf("%s target-read/moved-role-send did not hit 503 after armed two-claim cut (fired=%v last status=%d replied=%d body_sha=%s)",
			role, lastFired, lastAns.status, len(natsProxy.RepliedSubjects()), sha256HexString(string(lastAns.body))[:12])
		return lastAns, r4Observation{}, lst.Output.String()
	}

	var wObs *r4Observation
	var bObs r4Observation
	var bErr string
	if h.Inputs.Mode == idRefModeComplete {
		wAns, wo, _ := probe(t, "W", h.Inputs.Warning)
		if wAns.status != http.StatusServiceUnavailable {
			t.Fatalf("W target-read/moved-role-send status=%d, want 503", wAns.status)
		}
		wObs = &wo
		bAns, bo, _ := probe(t, "B", h.Inputs.Base)
		bObs = bo
		_, bErr = r4NativeJSONErrorField(t, bAns.body)
		if !strings.Contains(bErr, "read session "+holderID+" from the bucket") {
			t.Errorf("B target-read/moved-role-send: error did not identify RefreshFromLeader read")
		}
		t.Logf("B target-read/moved-role-send status=%d", bAns.status)
	}

	hAns, hObs, hLogs := probe(t, "H", h.Inputs.Head)
	if hAns.status != http.StatusServiceUnavailable {
		t.Fatalf("H target-read/moved-role-send status=%d, want 503", hAns.status)
	}
	_, hErr := r4NativeJSONErrorField(t, hAns.body)
	if !strings.Contains(hErr, "read session ") || !strings.Contains(hErr, "from the bucket") {
		t.Errorf("H target-read/moved-role-send: error did not identify RefreshFromLeader read")
	}
	if !strings.Contains(hErr, form.shown()) {
		t.Errorf("H target-read/moved-role-send: RefreshFromLeader diagnostic did not replace lone-CR holder with LoneCRWords")
	}
	if h.Inputs.Mode == idRefModeComplete {
		r4NativeFormTriple(t, form, "r4/target-read/moved-role-send", wObs, bObs, hObs,
			r4ComparisonConfig{},
			r4ComparisonConfig{
				Permitted: []r4PermittedTransform{
					{RuleID: "D06", Location: r4JSONLocation("send_503", "$.error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
				},
			})
	}
	if r4NativeHoldsLoneCR(holderID) {
		r4NativeAssertNoLeakOnH(t, "r4/target-read/moved-role-send", hAns.body, hAns.header, strings.Split(hLogs, "\n"),
			[]identifierSideTokenPair{{FieldID: "holder_session_id", Left: leftTok, Right: rightTok}}, nil)
	}

	t.Run("dispatch-message-attempt", func(t *testing.T) {
		const cleanSid = "r4-d06-disp-clean"
		type d06DispObs struct {
			msgErr   string
			attempts r4NativeAttemptSet
		}
		driveDisp := func(t *testing.T, role string, input identifierRoleInput) d06DispObs {
			t.Helper()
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
			defer eph.stop(t)
			issueKey := r4NativeCreateIssue(t, eph.Stack, "D06 Dispatch attempt "+role)
			natsProxy := eph.Stack.Probes.ListenerNATS
			for attempt := range 5 {
				// One name on every try: W, B and H can win the race on different tries, and the attempt row and receipt carry the target, so a per-try name breaks their comparison. r4NativeResetRoleFixtures clears the role's claim, lane and wake state before each try.
				const roleName = "r4-d06-disp-role"
				natsProxy.Restore()
				if attempt > 0 {
					r4NativeWaitUntil(t, 10*time.Second, role+" listener NATS reconnected", func() bool {
						ans := r4NativeListenerCall(t, eph.Stack.DirectHTTP, http.MethodGet, eph.Stack.Listener.url("/v1/roles/"+roleName), idRefListenerAPIToken, nil)
						return ans.status == http.StatusNotFound || ans.status == http.StatusOK
					})
				}
				r4NativeResetRoleFixtures(t, eph.Stack.Probes.NATSJetStream, roleName)
				r4NativePutKVJSON(t, eph.Stack.Probes.NATSJetStream, "envoy_roles", roleName, map[string]any{
					"holder_session_id":   holderID,
					"claimed_at":          time.Now().UnixMilli(),
					"previous_session_id": cleanSid,
				})
				var armed atomic.Bool
				var firedCh <-chan struct{}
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
						firedCh = natsProxy.ArmCutAfter(makeClaimMatcher(roleName), 2)
					}
					return false
				})
				start := time.Now().UTC()
				sendsBefore := eph.Stack.Probes.ListenerProxy.sendRequests.Load()
				msgBody, _ := json.Marshal(map[string]any{"body": "D06 dispatch moved role", "target": "role:" + roleName, "delivery": "aside"})
				mAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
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
				var claimedNil bool
				// A cut that misses the target read leaves the listener's role_not_kept answer, which awaitRoleHolder keeps pending with no error for an hour: that race is lost and retried.
				r4NativeWaitUntil(t, 12*time.Second, role+" D06 message_deliveries outcome", func() bool {
					return eph.Stack.Pool.QueryRow(context.Background(),
						`SELECT state, error, claimed_at IS NULL FROM message_deliveries WHERE message_id = $1 ORDER BY attempt ASC LIMIT 1`, mOut.ID).Scan(&settledState, &mPtr, &claimedNil) == nil &&
						((mPtr != nil && *mPtr != "") || (settledState == "pending" && claimedNil && eph.Stack.Probes.ListenerProxy.sendRequests.Load() > sendsBefore))
				})
				if mPtr == nil || *mPtr == "" {
					continue
				}
				if firedCh != nil {
					select {
					case <-firedCh:
						// A bare deadline means the cut overtook a started read; retry that
						// race rather than compare it with the required reconnect-wait outcome.
						if strings.Contains(*mPtr, "read role holder session: read session ") &&
							!strings.Contains(*mPtr, cleanSid) &&
							strings.Contains(*mPtr, "from the bucket: bus: NATS is reconnecting:") {
							var recPtr *string
							r4NativeWaitUntil(t, 10*time.Second, role+" D06 receipt payload.error", func() bool {
								return eph.Stack.Pool.QueryRow(context.Background(),
									`SELECT payload->>'error' FROM events WHERE type = 'message.delivery' AND payload->>'message_id' = $1 ORDER BY id ASC LIMIT 1`,
									mOut.ID).Scan(&recPtr) == nil && recPtr != nil && *recPtr != ""
							})
							return d06DispObs{
								msgErr:   *mPtr,
								attempts: r4NativeCaptureAttemptSet(t, eph.Stack, "", mOut.ID, start, sendsBefore),
							}
						}
					default:
					}
				}
			}
			t.Fatalf("%s D06 dispatch message attempt did not record RefreshFromLeader 503", role)
			return d06DispObs{}
		}

		var wDisp *r4NativeAttemptSet
		var bDisp d06DispObs
		if h.Inputs.Mode == idRefModeComplete {
			wd := driveDisp(t, "W", h.Inputs.Warning)
			wDisp = &wd.attempts
			bDisp = driveDisp(t, "B", h.Inputs.Base)
		}
		hDisp := driveDisp(t, "H", h.Inputs.Head)
		if r4NativeHoldsLoneCR(holderID) && (!strings.Contains(hDisp.msgErr, r4NativeLoneCRWords) || strings.Contains(hDisp.msgErr, leftTok) || strings.Contains(hDisp.msgErr, rightTok)) {
			t.Errorf("H D06 dispatch message_deliveries.error did not protect lone-CR holder")
		}
		if bDisp.msgErr != "" && hDisp.msgErr != strings.ReplaceAll(bDisp.msgErr, holderID, form.shown()) {
			t.Errorf("H D06 dispatch message_deliveries.error differs from B with only holder replaced")
		}
		if h.Inputs.Mode == idRefModeComplete {
			r4NativeCompareAttemptSets(t, "r4/target-read/moved-role-send/dispatch-message-attempt/"+form.name, wDisp, bDisp.attempts, hDisp.attempts, "D06", holderID, r4TransformWholeIdentifier)
		}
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
		ans        httpAnswer
		obsAns     identifierObservedAnswer
		logLines   []string
		docID      string
		proxyPaths []string
	}

	probe := func(t *testing.T, role string, input identifierRoleInput) (map[string]routeObs, r4Observation) {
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

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D07 nonleader interest "+role)
		docID := r4NativeCreateProjectDoc(t, eph.Stack, "d07-doc.md", "# D07\n\nBody.\n")

		r4NativeCutListenerNATS(t, lstProxy, eph.Stack.Listener.Output.String)
		defer lstProxy.Restore()

		escID := url.PathEscape(badID)
		routes := []struct {
			name string
			path string
		}{
			{"v1-issue", "/api/v1/issues/" + issueKey + "/subscribers/" + escID},
			{"v2-issue", "/api/v2/issues/" + issueKey + "/subscribers/" + escID},
			{"v1-doc", "/api/v1/artifacts/" + docID + "/subscribers/" + escID},
			{"v2-doc", "/api/v2/artifacts/" + docID + "/subscribers/" + escID},
		}

		start := time.Now().UTC()
		out := make(map[string]routeObs, len(routes))
		answers := make(map[string]identifierObservedAnswer, len(routes))
		for _, rt := range routes {
			before := len(eph.ListenerProxy.Calls())
			ans, obsAns, logLines := r4NativeSendObserved(t, eph.Stack, identifierBuiltRequest{
				Method:     http.MethodDelete,
				Path:       rt.path,
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("d07-" + role + "-" + rt.name),
			})
			if ans.status != http.StatusServiceUnavailable {
				t.Fatalf("%s %s: status=%d, want 503 ENVOY_UNAVAILABLE", role, rt.name, ans.status)
			}
			calls := eph.ListenerProxy.Calls()[before:]
			paths := make([]string, 0, len(calls))
			for _, c := range calls {
				paths = append(paths, c.Method+" "+c.Path)
			}
			out[rt.name] = routeObs{ans: ans, obsAns: obsAns, logLines: logLines, proxyPaths: paths, docID: docID}
			answers[rt.name] = obsAns
		}
		return out, r4Observation{
			Role:    role,
			Answers: answers,
			Window:  identifierTimeWindow{Start: start, End: time.Now().UTC()},
		}
	}

	var wObs *r4Observation
	var wOut map[string]routeObs
	var bOut map[string]routeObs
	var bObs r4Observation
	if h.Inputs.Mode == idRefModeComplete {
		var wo r4Observation
		wOut, wo = probe(t, "W", h.Inputs.Warning)
		wObs = &wo
		bOut, bObs = probe(t, "B", h.Inputs.Base)
	}
	hOut, hObs := probe(t, "H", h.Inputs.Head)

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
		// Non-leader readInterest formats "read <id>'s interest record:" without "from the stream's leader" (internal/store/interest_reads.go:224).
		if strings.Contains(hErr, "from the stream's leader") {
			t.Errorf("H %s: error came from leader read, not non-leader readInterest", name)
		}
		if !strings.Contains(hErr, "read "+form.shown()+"'s interest record:") {
			t.Errorf("H %s: refusal error did not replace lone-CR session ID in non-leader readInterest", name)
		}
		if wantLink, ok := wantUnfilled[name]; ok && r4NativeHoldsLoneCR(badID) {
			if gotLink := hRes.ans.header.Get("Link"); gotLink != wantLink {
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
			r4NativeAssertNoLeakOnH(t, "r4/target-read/nonleader-interest/"+name, hRes.ans.body, hRes.ans.header, hRes.logLines,
				[]identifierSideTokenPair{{FieldID: "session_id", Left: leftTok, Right: rightTk}}, nil)
		}
	}
	if h.Inputs.Mode == idRefModeComplete {
		wbIDs, bhIDs := newIdentifierIDBinder(), newIdentifierIDBinder()
		if err := wbIDs.BindPair(wOut["v1-doc"].docID, bOut["v1-doc"].docID, "artifacts.id"); err != nil {
			t.Fatalf("bind W/B D07 document: %v", err)
		}
		if err := bhIDs.BindPair(bOut["v1-doc"].docID, hOut["v1-doc"].docID, "artifacts.id"); err != nil {
			t.Fatalf("bind B/H D07 document: %v", err)
		}
		r4NativeFormTriple(t, form, "r4/target-read/nonleader-interest", wObs, bObs, hObs,
			r4ComparisonConfig{IDBinder: wbIDs},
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
	}
}

func r4NativeCaseTargetReadHolderBucketOpen(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeIdentifierForms("TRBKT") {
		t.Run(form.name, func(t *testing.T) { r4NativeTargetReadHolderBucketOpenForm(t, h, form) })
	}
}

func r4NativeTargetReadHolderBucketOpenForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm) {
	leftTok, rightTok, holderID := form.left, form.right, form.value
	const roleName = "r4-d09-bucket-open-role"

	type bucketOpenObs struct {
		publishErr   string
		otherSent    bool
		openWasHeld  bool
		logLines     []string
		outboxHasLog bool
		obs          r4Observation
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

		issueKey := r4NativeCreateIssue(t, eph.Stack, "D09 holder bucket open "+role)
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

		start := time.Now().UTC()
		beforeLen := len(eph.Stack.Process.Output.String())
		cmtBody, _ := json.Marshal(map[string]any{"body": "D09 role route comment"})
		cmtAns, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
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

		var logLines []string
		out := eph.Stack.Process.Output.String()
		if beforeLen <= len(out) {
			logLines = strings.Split(out[beforeLen:], "\n")
		}
		var hasWords bool
		for _, line := range logLines {
			if strings.Contains(line, "dispatch outbox:") && strings.Contains(parseSlogTextLine(line)["error"], form.shown()) {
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
		return bucketOpenObs{
			publishErr:   publishErr,
			otherSent:    otherSent,
			openWasHeld:  openWasHeld,
			logLines:     logLines,
			outboxHasLog: hasWords,
			obs: r4Observation{
				Role:   role,
				Tables: map[string][]r4TableRow{"events": rows},
				Probes: map[string]int64{
					"published_dest_count": int64(len(publishedDests)),
					"backed_off":           1,
				},
				Window: identifierTimeWindow{Start: start, End: time.Now().UTC()},
			},
		}
	}

	var wObs *r4Observation
	var bObs bucketOpenObs
	if h.Inputs.Mode == idRefModeComplete {
		wo := probe(t, "W", h.Inputs.Warning)
		if !wo.openWasHeld || !wo.otherSent {
			t.Fatalf("W target-read/holder-bucket-open: openWasHeld=%v otherSent=%v, want true/true", wo.openWasHeld, wo.otherSent)
		}
		wObs = &wo.obs
		bObs = probe(t, "B", h.Inputs.Base)
		if !bObs.openWasHeld || !bObs.otherSent {
			t.Fatalf("B target-read/holder-bucket-open: openWasHeld=%v otherSent=%v, want true/true", bObs.openWasHeld, bObs.otherSent)
		}
	}
	hObs := probe(t, "H", h.Inputs.Head)
	if !hObs.openWasHeld {
		t.Errorf("H target-read/holder-bucket-open: $JS.API.STREAM.INFO.KV_envoy_sessions was not the held request")
	}
	if !hObs.otherSent {
		t.Errorf("H target-read/holder-bucket-open: event's non-role destination did not complete while Buckets.Holder stalled")
	}
	if !strings.Contains(hObs.publishErr, form.shown()) {
		t.Errorf("H target-read/holder-bucket-open: events.publish_error did not replace holder ID with LoneCRWords")
	}
	if r4NativeHoldsLoneCR(holderID) && (strings.Contains(hObs.publishErr, leftTok) || strings.Contains(hObs.publishErr, rightTok)) {
		t.Errorf("H target-read/holder-bucket-open: events.publish_error leaked holder side token")
	}
	if !hObs.outboxHasLog {
		t.Errorf("H target-read/holder-bucket-open: outbox log lines did not carry LoneCRWords replacement")
	}
	if h.Inputs.Mode == idRefModeComplete {
		r4NativeFormTriple(t, form, "r4/target-read/holder-bucket-open", wObs, bObs.obs, hObs.obs,
			r4ComparisonConfig{},
			r4ComparisonConfig{
				Permitted: []r4PermittedTransform{
					{RuleID: "D09", Location: r4TableLocation("events", "event=comment.created", "publish_error"), Kind: r4TransformWholeIdentifier, Slot: holderID},
				},
			})
	}
	if r4NativeHoldsLoneCR(holderID) {
		r4NativeAssertNoLeakOnH(t, "r4/target-read/holder-bucket-open", nil, nil, hObs.logLines,
			[]identifierSideTokenPair{{FieldID: "holder_session_id", Left: leftTok, Right: rightTok}}, nil)
	}
}

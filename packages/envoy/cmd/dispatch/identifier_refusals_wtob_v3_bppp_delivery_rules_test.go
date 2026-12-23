package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"
)

// The rule tests of WB-80, WB-82 and WB-83, the delivery intents 8c455a1c7d (#10316) adds at B'''
// d00d0711. No census has recorded them yet: each case is built from the values d00d0711 writes, as
// the entry states them.

// wtobV3At is a timestamptz as a row image holds it, d into the window that starts at start.
func wtobV3At(start time.Time, d time.Duration) string {
	return start.Add(d).Format("2006-01-02T15:04:05.999999-07:00")
}

// wtobV3With is image with each member of members, name then value, set.
func wtobV3With(image map[string]any, members ...any) map[string]any {
	out := maps.Clone(image)
	for i := 0; i+1 < len(members); i += 2 {
		out[members[i].(string)] = members[i+1]
	}
	return out
}

// wtobV3TestWB80 holds the delivery_intents rows B's window adds, and the intent: destinations of
// its events, to the attempts and the write of the window: a comment's mention settled by the
// relay, a direct message's attempt still pending, and a Retry's attempt; each near miss fails by
// name.
func wtobV3TestWB80(t *testing.T) {
	const comment, target, intentID = "0195d1a0-3242-7000-8000-0000000000c1", "session:sess-b", "0195d1a0-3242-7000-8000-0000000000e1"
	const message, roleTarget = "0195d1a0-3242-7000-8000-0000000000d1", "role:reviewer"
	subject := "notifications.dispatch.issue.K-1"
	commentRow := map[string]any{"id": comment, "issue_key": "K-1", "artifact_id": nil, "body": "@sess-b look"}
	mention := map[string]any{"comment_id": comment, "target": target, "delivery": "aside"}
	attempt := func(win identifierTimeWindow, n int64, state string) map[string]any {
		return map[string]any{"comment_id": comment, "target": target, "attempt": wtobFxNum(n), "delivery": "aside", "session_id": "sess-b", "state": state, "claimed_at": wtobV3At(win.Start, time.Second)}
	}
	event := func(id, seq int64, kind string, payload map[string]any, dests ...any) map[string]any {
		return map[string]any{"id": wtobFxNum(id), "seq": wtobFxNum(seq), "type": kind, "payload": payload, "published_destinations": dests}
	}
	created := func(dests ...any) map[string]any {
		return event(11, 5, "comment.created", map[string]any{"id": comment}, dests...)
	}
	receipt := func(dests ...any) map[string]any {
		return event(12, 6, "comment.delivery", map[string]any{"comment_id": comment, "target": target}, dests...)
	}
	intent := map[string]any{"id": intentID, "post_kind": "comment", "post_id": comment, "target": target, "attempt": wtobFxNum(1),
		"event_id": wtobFxNum(11), "event_owner": "issue:K-1", "event_seq": wtobFxNum(5), "addressee": "sess-b", "reason": "mention",
		"delivery": "aside", "connected_only": false, "dedupe_id": comment + ":" + target + ":aside", "state": "sent",
		"attempt_count": wtobFxNum(1), "next_attempt_at": nil, "claimed_at": nil, "first_tried_at": wtobV3At(wtobFxRWin.Start, 1500*time.Millisecond),
		"last_error": nil, "created_at": wtobV3At(wtobFxRWin.Start, time.Second), "settled_at": wtobV3At(wtobFxRWin.Start, 1800*time.Millisecond), "receipt_event_id": wtobFxNum(12)}
	intentKey := "id=" + intentID
	attemptKey := func(n int64) string {
		return "comment_id=" + comment + ",target=" + target + ",attempt=" + wtobFxText(wtobFxNum(n))
	}
	build := func(req identifierWToBRequest, w, b map[string][]r4TableRow) identifierWToBCase {
		return identifierWToBCase{Mode: compareWToB, Answer: "answer", Request: req,
			W: wtobFxAnswer(req.Method, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxLWin, w, nil, nil), nil),
			B: wtobFxAnswer(req.Method, http.StatusCreated, "{}", nil, wtobFxDelta(wtobFxRWin, b, nil, nil), nil)}
	}
	createReq := identifierWToBRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments", Path: "/api/v1/issues/K-1/comments",
		Body: []byte(`{"body":"@sess-b look","actor":{"kind":"session","id":"sess-a"}}`), Credential: credSharedAgent}
	commentTables := func(win identifierTimeWindow, created, receipt map[string]any, intents ...r4TableRow) map[string][]r4TableRow {
		out := map[string][]r4TableRow{
			"comments":           {wtobFxRow("id="+comment, "added", nil, commentRow)},
			"comment_mentions":   {wtobFxRow("comment_id="+comment+",target="+target, "added", nil, mention)},
			"comment_deliveries": {wtobFxRow(attemptKey(1), "added", nil, attempt(win, 1, "sent"))},
			"events":             {wtobFxRow("id=11", "added", nil, created), wtobFxRow("id=12", "added", nil, receipt)},
		}
		if intents != nil {
			out["delivery_intents"] = intents
		}
		return out
	}
	create := func(bIntent map[string]any, bCreated, bReceipt map[string]any) identifierWToBCase {
		return build(createReq, commentTables(wtobFxLWin, created(subject), receipt(subject)),
			commentTables(wtobFxRWin, bCreated, bReceipt, wtobFxRow(intentKey, "added", nil, bIntent)))
	}
	settled := create(intent, created(subject, "intent:"+intentID), receipt(subject))
	wtobFxExpect(t, "a comment's mention the relay settled", true, wtobFxEffects(compareWToB, settled, wtobWB80Answer))

	msgReq := identifierWToBRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/messages", Path: "/api/v1/issues/K-1/messages",
		Body: []byte(`{"body":"look","target":"role:reviewer","delivery":"steer","actor":{"kind":"session","id":"sess-a"}}`), Credential: credSharedAgent}
	messageRow := map[string]any{"id": message, "issue_key": "K-1", "target": roleTarget, "broadcast_id": nil}
	messageAttempt := func(win identifierTimeWindow) map[string]any {
		return map[string]any{"message_id": message, "attempt": wtobFxNum(1), "delivery": "steer", "connected_only": true, "state": "pending", "claimed_at": wtobV3At(win.Start, time.Second)}
	}
	messageIntent := wtobV3With(intent, "post_kind", "message", "post_id", message, "target", roleTarget, "event_id", wtobFxNum(21), "event_seq", wtobFxNum(7),
		"addressee", "reviewer", "reason", "direct", "delivery", "steer", "connected_only", true, "dedupe_id", message+":steer", "state", "pending",
		"attempt_count", wtobFxNum(0), "claimed_at", wtobV3At(wtobFxRWin.Start, time.Second), "first_tried_at", nil, "settled_at", nil, "receipt_event_id", nil)
	messageTables := func(win identifierTimeWindow, row map[string]any, dests []any, intents ...r4TableRow) map[string][]r4TableRow {
		out := map[string][]r4TableRow{
			"messages":           {wtobFxRow("id="+message, "added", nil, row)},
			"message_deliveries": {wtobFxRow("message_id="+message+",attempt=1", "added", nil, messageAttempt(win))},
			"events":             {wtobFxRow("id=21", "added", nil, event(21, 7, "message.created", map[string]any{"id": message}, dests...))},
		}
		if intents != nil {
			out["delivery_intents"] = intents
		}
		return out
	}
	direct := func(row, bIntent map[string]any) identifierWToBCase {
		return build(msgReq, messageTables(wtobFxLWin, row, []any{subject}),
			messageTables(wtobFxRWin, row, []any{subject, "intent:" + intentID}, wtobFxRow(intentKey, "added", nil, bIntent)))
	}
	wtobFxExpect(t, "a direct message's attempt still pending", true, wtobFxEffects(compareWToB, direct(messageRow, messageIntent), wtobWB80Answer))

	retryReq := identifierWToBRequest{Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/deliveries", Path: "/api/v1/comments/" + comment + "/deliveries",
		Body: []byte(`{"actor":{"kind":"session","id":"sess-r"},"delivery":"aside"}`), Credential: credSharedAgent}
	retryIntent := wtobV3With(intent, "attempt", wtobFxNum(2), "event_id", wtobFxNum(3), "event_seq", wtobFxNum(1))
	retry := func(bIntent map[string]any) identifierWToBCase {
		tables := func(win identifierTimeWindow, intents ...r4TableRow) map[string][]r4TableRow {
			out := map[string][]r4TableRow{
				"comment_deliveries": {wtobFxRow(attemptKey(2), "added", nil, attempt(win, 2, "sent"))},
				"events":             {wtobFxRow("id=12", "added", nil, receipt(subject))},
			}
			if intents != nil {
				out["delivery_intents"] = intents
			}
			return out
		}
		c := build(retryReq, tables(wtobFxLWin), tables(wtobFxRWin, wtobFxRow(intentKey, "added", nil, bIntent)))
		c.RightAfter = map[string]identifierSnapshotTable{
			"comments":         wtobV3Snapshot(map[string]string{"id": `"` + comment + `"`, "issue_key": `"K-1"`, "artifact_id": "null"}),
			"comment_mentions": wtobV3Snapshot(),
		}
		return c
	}
	wtobFxExpect(t, "a Retry's attempt, naming its post's first event", true, wtobFxEffects(compareWToB, retry(retryIntent), wtobWB80Answer))

	relayed := build(createReq, map[string][]r4TableRow{}, map[string][]r4TableRow{"delivery_intents": {wtobFxRow(intentKey, "changed",
		wtobV3With(intent, "state", "pending", "settled_at", nil, "receipt_event_id", nil), intent)}})
	wtobFxExpect(t, "the relay's settle of an earlier window's row", true, wtobFxEffects(compareWToB, relayed, wtobWB80Answer))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxEffects(compareBToH, settled, wtobWB80Answer))
	wtobFxExpect(t, "no rule", false, wtobFxEffects(compareWToB, settled))

	second := wtobV3With(intent, "id", "0195d1a0-3242-7000-8000-0000000000e2")
	twice := build(createReq, commentTables(wtobFxLWin, created(subject), receipt(subject)),
		commentTables(wtobFxRWin, created(subject, "intent:"+intentID), receipt(subject), wtobFxRow(intentKey, "added", nil, intent),
			wtobFxRow("id=0195d1a0-3242-7000-8000-0000000000e2", "added", nil, second)))
	broadcastRow := wtobV3With(messageRow, "broadcast_id", "0195d1a0-3242-7000-8000-0000000000f1")
	onW := commentTables(wtobFxLWin, created(subject), receipt(subject), wtobFxRow(intentKey, "added", nil, intent))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"a row with no attempt row of the window": {create(wtobV3With(intent, "attempt", wtobFxNum(2)), created(subject), receipt(subject)), "has no attempt row of the window"},
		"a second row for one attempt":            {twice, "a second delivery_intents row"},
		"another post_kind":                       {create(wtobV3With(intent, "post_kind", "message"), created(subject), receipt(subject)), `holds post_kind "message", where WB-80 predicts "comment"`},
		"a broadcast copy's post_kind":            {direct(broadcastRow, messageIntent), `holds post_kind "message", where WB-80 predicts "broadcast"`},
		"another reason":                          {create(wtobV3With(intent, "reason", "direct"), created(subject), receipt(subject)), `holds reason "direct"`},
		"another addressee":                       {create(wtobV3With(intent, "addressee", target), created(subject), receipt(subject)), `holds addressee "session:sess-b"`},
		"another delivery":                        {create(wtobV3With(intent, "delivery", "steer"), created(subject), receipt(subject)), `holds delivery "steer"`},
		"another connected_only":                  {direct(messageRow, wtobV3With(messageIntent, "connected_only", false)), "holds connected_only false, where WB-80 predicts true"},
		"another dedupe_id":                       {create(wtobV3With(intent, "dedupe_id", comment+":"+target+":steer"), created(subject), receipt(subject)), "holds dedupe_id"},
		"another event_owner":                     {direct(messageRow, wtobV3With(messageIntent, "event_owner", "agent:reviewer")), `holds event_owner "agent:reviewer", where WB-80 predicts "issue:K-1"`},
		"an event_id other than the write's":      {create(wtobV3With(intent, "event_id", wtobFxNum(12)), created(subject), receipt(subject)), "holds event_id 12, where WB-80 predicts 11"},
		"a Retry naming an event of the window":   {retry(wtobV3With(retryIntent, "event_id", wtobFxNum(12))), "where a Retry names its post's first event"},
		"a pending row whose claimed_at is not its attempt's": {direct(messageRow, wtobV3With(messageIntent, "claimed_at", wtobV3At(wtobFxRWin.Start, 1500*time.Millisecond))),
			"pending delivery_intents row " + intentKey + " holds claimed_at"},
		"a settled state other than the attempt's":           {create(wtobV3With(intent, "state", "failed"), created(subject), receipt(subject)), `holds state "failed", where its attempt's "sent" settles it "sent"`},
		"a receipt id of another event":                      {create(wtobV3With(intent, "receipt_event_id", wtobFxNum(11)), created(subject), receipt(subject)), "holds receipt_event_id 11, which is no comment.delivery event"},
		"a change of an earlier row outside the relay's":     {build(createReq, map[string][]r4TableRow{}, map[string][]r4TableRow{"delivery_intents": {wtobFxRow(intentKey, "changed", wtobV3With(intent, "state", "pending", "dedupe_id", "x"), intent)}}), "in dedupe_id, outside the relay's columns"},
		"an intent: subject that names no row of that event": {create(intent, created(subject), receipt(subject, "intent:"+intentID)), "B's events row 12 names intent:" + intentID + ", which names no delivery_intents row of that event"},
		"a row on W":               {build(createReq, onW, commentTables(wtobFxRWin, created(subject), receipt(subject), wtobFxRow(intentKey, "added", nil, intent))), "W's window holds delivery_intents row " + intentKey},
		"an intent: subject on W":  {build(createReq, commentTables(wtobFxLWin, created(subject, "intent:"+intentID), receipt(subject)), commentTables(wtobFxRWin, created(subject, "intent:"+intentID), receipt(subject), wtobFxRow(intentKey, "added", nil, intent))), "W's events row 11 names intent:" + intentID},
		"a row outside B's window": {create(wtobV3With(intent, "created_at", wtobV3At(wtobFxRWin.End, time.Second)), created(subject), receipt(subject)), "holds created_at"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxEffects(compareWToB, tc.c, wtobWB80Answer))
	}
}

// wtobV3TestWB83 holds a direct message whose inputs make B retry its send, and one whose send B
// holds past the relay's bound, to B's pending answer, pending and claimed attempt, intent counts,
// sends under the intent's key and backed-off event; each near miss fails by name. The intent of
// the retried send counts each of its three failed sends, and the held one none of its one send.
func wtobV3TestWB83(t *testing.T) {
	const message, intentID = "0195d1a0-3242-7000-8000-0000000000d1", "0195d1a0-3242-7000-8000-0000000000e1"
	const target, key = "session:sess-b", message + ":aside"
	subject := "notifications.dispatch.issue.K-1"
	bClaimed := wtobV3At(wtobFxRWin.Start, time.Second)
	messageRow := map[string]any{"id": message, "issue_key": "K-1", "target": target, "broadcast_id": nil}
	attemptRow := func(state string, claimed, failure any) map[string]any {
		return map[string]any{"message_id": message, "attempt": wtobFxNum(1), "delivery": "aside", "connected_only": nil, "state": state, "claimed_at": claimed, "error": failure}
	}
	event := func(id int64, kind string, published, failure, attempts, next any) map[string]any {
		return map[string]any{"id": wtobFxNum(id), "seq": wtobFxNum(id - 14), "type": kind, "payload": map[string]any{"id": message},
			"published_destinations": []any{subject}, "published_at": published, "publish_error": failure, "attempt_count": attempts, "next_attempt_at": next}
	}
	wEvent := event(21, "message.created", wtobV3At(wtobFxLWin.Start, 1500*time.Millisecond), nil, wtobFxNum(0), nil)
	backedOff := event(21, "message.created", nil, "intent "+intentID+": listener unreachable", wtobFxNum(1), wtobV3At(wtobFxRWin.Start, 1900*time.Millisecond))
	intent := map[string]any{"id": intentID, "post_kind": "message", "post_id": message, "target": target, "attempt": wtobFxNum(1),
		"event_id": wtobFxNum(21), "event_owner": "issue:K-1", "event_seq": wtobFxNum(7), "addressee": "sess-b", "reason": "direct",
		"delivery": "aside", "connected_only": false, "dedupe_id": key, "state": "pending", "attempt_count": wtobFxNum(3),
		"next_attempt_at": wtobV3At(wtobFxRWin.Start, 1900*time.Millisecond), "claimed_at": bClaimed, "first_tried_at": wtobV3At(wtobFxRWin.Start, 1100*time.Millisecond),
		"last_error": "listener unreachable", "created_at": bClaimed, "settled_at": nil, "receipt_event_id": nil}
	send := func(key, to string) map[string]any {
		raw, err := json.Marshal(map[string]any{"source": "dispatch", "message": "look", "idempotency_key": key, "target_session": to})
		if err != nil {
			t.Fatal(err)
		}
		return map[string]any{"method": http.MethodPost, "escaped_path": "/v1/messages/send", "path": "/v1/messages/send", "payload": identifierEffectPayload(raw)}
	}
	sends := func(n int) []map[string]any {
		out := make([]map[string]any, n)
		for i := range out {
			out[i] = send(key, "sess-b")
		}
		return out
	}
	answer := func(state string, failure any, eventIDs ...any) string {
		body := map[string]any{"id": message, "deliveries": []any{map[string]any{"message_id": message, "attempt": 1, "delivery": "aside", "state": state, "error": failure}}}
		if eventIDs != nil {
			body["write_recipients"] = map[string]any{"event_ids": eventIDs}
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	req := identifierWToBRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/messages", Path: "/api/v1/issues/K-1/messages",
		Body: []byte(`{"body":"look","target":"session:sess-b","delivery":"aside","actor":{"kind":"session","id":"sess-a"}}`), Credential: credSharedAgent}
	type side struct {
		body             string
		attempt, event   map[string]any
		calls            []map[string]any
		intent, receipts map[string]any
	}
	window := func(win identifierTimeWindow, s side) *identifierRequestEffectDelta {
		tables := map[string][]r4TableRow{
			"messages":           {wtobFxRow("id="+message, "added", nil, messageRow)},
			"message_deliveries": {wtobFxRow("message_id="+message+",attempt=1", "added", nil, s.attempt)},
			"events":             {wtobFxRow("id=21", "added", nil, s.event)},
		}
		if s.receipts != nil {
			tables["events"] = append(tables["events"], wtobFxRow("id=22", "added", nil, s.receipts))
		}
		if s.intent != nil {
			tables["delivery_intents"] = []r4TableRow{wtobFxRow("id="+intentID, "added", nil, s.intent)}
		}
		return wtobFxDelta(win, tables, map[string][]map[string]any{"listener": s.calls}, map[string]int64{"listener_requests": int64(len(s.calls))})
	}
	build := func(plan identifierWToBPlannedAttempt, w, b side) identifierWToBCase {
		return identifierWToBCase{Mode: compareWToB, Answer: "answer", Request: req,
			Fixture: identifierWToBFixture{AttemptPlans: map[string][]identifierWToBPlannedAttempt{"answer": {plan}}},
			W:       wtobFxAnswer(req.Method, http.StatusCreated, w.body, wtobV3JSONHeader(), window(wtobFxLWin, w), nil),
			B:       wtobFxAnswer(req.Method, http.StatusCreated, b.body, wtobV3JSONHeader(), window(wtobFxRWin, b), nil)}
	}
	retrying := identifierWToBPlannedAttempt{Attempt: 1, Delivery: "aside", State: "pending"}
	holding := identifierWToBPlannedAttempt{Attempt: 1, Delivery: "aside", State: "pending", Held: true}
	settling := identifierWToBPlannedAttempt{Attempt: 1, Delivery: "aside", State: "sent"}
	wFailed := side{body: answer("failed", "listener unreachable"), attempt: attemptRow("failed", nil, "listener unreachable"), event: wEvent, calls: sends(2)}
	bRetried := side{body: answer("pending", nil), attempt: attemptRow("pending", bClaimed, nil), event: backedOff, calls: sends(3), intent: intent}
	retried := build(retrying, wFailed, bRetried)
	both := []wtobFxBuilder{wtobWB80Answer, wtobWB83Answer}
	wtobFxExpect(t, "a send B retries: pending, claimed, counted and backed off", true, wtobFxAnswers(compareWToB, retried, both...))
	wSent := side{body: answer("sent", nil), attempt: attemptRow("sent", nil, nil), event: wEvent, calls: sends(1)}
	held := side{body: answer("pending", nil), attempt: attemptRow("pending", bClaimed, nil), event: event(21, "message.created", nil, nil, wtobFxNum(0), nil), calls: sends(1),
		intent: wtobV3With(intent, "attempt_count", wtobFxNum(0), "last_error", nil, "next_attempt_at", nil)}
	wtobFxExpect(t, "a send B holds past the relay's bound", true, wtobFxAnswers(compareWToB, build(holding, wSent, held), both...))
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, retried, both...))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, retried, wtobWB80Answer))
	with := func(s side, change func(*side)) side {
		change(&s)
		return s
	}
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"pending where the inputs settle the send at once": {build(settling, wFailed, bRetried), "is pending after the window, where the case's inputs settle it at once"},
		"a settled attempt where they make B retry it": {build(retrying, wFailed, with(bRetried, func(s *side) { s.body = answer("failed", "listener unreachable") })),
			`B answers attempt 1 "failed" with error "listener unreachable", where the case's inputs make B retry it`},
		"a resend under another key": {build(retrying, wFailed, with(bRetried, func(s *side) { s.calls = append(sends(2), send(message+":steer", "sess-b")) })),
			`resends post ` + message + ` under key "` + message + `:steer"`},
		"a resend of another delivery": {build(retrying, wFailed, with(bRetried, func(s *side) { s.calls = append(sends(2), send(key, "sess-c")) })),
			`sends ` + key + ` to "sess-c", another delivery`},
		"an event published while its intent retries": {build(retrying, wFailed, with(bRetried, func(s *side) {
			s.event = wtobV3With(backedOff, "published_at", wtobV3At(wtobFxRWin.Start, 1500*time.Millisecond))
		})), "B's event 21 is published while its intent of " + key + " retries"},
		"a receipt in event_ids for a pending answer": {build(retrying, wFailed, with(bRetried, func(s *side) {
			s.body = answer("pending", nil, 21, 22)
			s.receipts = event(22, "message.delivery", nil, nil, wtobFxNum(0), nil)
		})), "B's pending answer names receipt event 22 in write_recipients.event_ids"},
		"the sends less one where every send failed": {build(retrying, wFailed, with(bRetried, func(s *side) { s.intent = wtobV3With(intent, "attempt_count", wtobFxNum(2)) })),
			"holds attempt_count 2, where the case's inputs predict 3 failed tries of B's 3 sends of it"},
		"every send counted where the case holds the last": {build(holding, wSent, with(held, func(s *side) {
			s.intent = wtobV3With(s.intent, "attempt_count", wtobFxNum(1), "last_error", "listener unreachable")
		})), "holds attempt_count 1, where the case's inputs predict 0 failed tries of B's 1 sends of it"},
		"no last_error after a failed try": {build(retrying, wFailed, with(bRetried, func(s *side) { s.intent = wtobV3With(intent, "last_error", nil) })),
			"holds last_error null after 3 failed tries"},
		"an attempt left unclaimed": {build(retrying, wFailed, with(bRetried, func(s *side) {
			s.attempt = attemptRow("pending", nil, nil)
			s.intent = wtobV3With(intent, "claimed_at", nil)
		})), "where the entry holds it pending and claimed"},
		"an event with no back-off after a failed try": {build(retrying, wFailed, with(bRetried, func(s *side) { s.event = wtobV3With(backedOff, "publish_error", nil) })),
			"where its intent's retry backs it off"},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, both...))
	}
}

// wtobV3TestWB82 holds a comment create that mentions a session and a role to what B commits
// before its relay resolves them: the answer's attempts pending with no session, the role mention
// with no session, the payload's route suppression, the comment_mentions rows, and the relay's
// lookups paired with W's; each near miss fails by name.
func wtobV3TestWB82(t *testing.T) {
	const comment, session, role = "0195d1a0-3242-7000-8000-0000000000c1", "session:sess-b", "role:reviewer"
	mention := func(target string, sid any) map[string]any {
		return map[string]any{"target": target, "delivery": "aside", "session_id": sid}
	}
	attempt := func(target string, sid, failure any) map[string]any {
		return map[string]any{"comment_id": comment, "target": target, "attempt": 1, "delivery": "aside", "state": "pending", "session_id": sid, "resolve_error": failure}
	}
	mentionRow := func(target string, sid any) map[string]any {
		return map[string]any{"comment_id": comment, "target": target, "delivery": "aside", "resolved_session_id": sid}
	}
	settled := func(target, sid string) map[string]any {
		return map[string]any{"comment_id": comment, "target": target, "attempt": wtobFxNum(1), "delivery": "aside", "state": "sent", "session_id": sid, "resolve_error": nil}
	}
	lookup := func(path string) map[string]any {
		return map[string]any{"method": http.MethodGet, "escaped_path": path, "path": path}
	}
	type side struct {
		mentions, attempts []any
		rows               [2]map[string]any
		after              [2]map[string]any
		suppression        map[string]any
		lookups            []map[string]any
		// keyed gives the window a stored answer and a notification copy of comment.created,
		// whose mentions are stored and copied where set, else the answer's.
		keyed          bool
		stored, copied []any
	}
	or := func(mentions, fallback []any) []any {
		if mentions != nil {
			return mentions
		}
		return fallback
	}
	payload := func(s side, mentions []any) map[string]any {
		out := map[string]any{"id": comment, "mentions": mentions}
		maps.Copy(out, s.suppression)
		return out
	}
	text := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	body := func(s side, mentions []any) string {
		return text(map[string]any{"id": comment, "mentions": mentions, "deliveries": s.attempts})
	}
	window := func(win identifierTimeWindow, s side) *identifierRequestEffectDelta {
		tables := map[string][]r4TableRow{
			"comments":           {wtobFxRow("id="+comment, "added", nil, map[string]any{"id": comment, "issue_key": "K-1"})},
			"comment_mentions":   {wtobFxRow("comment_id="+comment+",target="+session, "added", nil, s.rows[0]), wtobFxRow("comment_id="+comment+",target="+role, "added", nil, s.rows[1])},
			"comment_deliveries": {wtobFxRow("comment_id="+comment+",target="+session+",attempt=1", "added", nil, s.after[0]), wtobFxRow("comment_id="+comment+",target="+role+",attempt=1", "added", nil, s.after[1])},
			"events":             {wtobFxRow("id=11", "added", nil, map[string]any{"id": wtobFxNum(11), "type": "comment.created", "payload": payload(s, s.mentions)})},
		}
		calls := map[string][]map[string]any{"listener": s.lookups}
		probes := map[string]int64{"listener_requests": int64(len(s.lookups))}
		if s.keyed {
			tables["request_keys"] = []r4TableRow{wtobFxRow("idempotency_key=k-82", "added", nil, map[string]any{"idempotency_key": "k-82", "status": wtobFxNum(201),
				"response": identifierEffectPayload([]byte(body(s, or(s.stored, s.mentions))))})}
			subject := "notifications.dispatch.issue.K-1"
			event := text(map[string]any{"id": 11, "type": "comment.created", "payload": payload(s, or(s.copied, s.mentions))})
			calls["nats"], probes["nats_stream_head"] = []map[string]any{wtobFxOutboxNote(5, 11, subject, subject, event)}, 5
		}
		return wtobFxDelta(win, tables, calls, probes)
	}
	req := identifierWToBRequest{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments", Path: "/api/v1/issues/K-1/comments",
		Body: []byte(`{"body":"@sess-b @reviewer look","actor":{"kind":"session","id":"sess-a"}}`), Credential: credSharedAgent}
	build := func(w, b side) identifierWToBCase {
		return identifierWToBCase{Mode: compareWToB, Answer: "answer", Request: req,
			Fixture: identifierWToBFixture{AttemptPlans: map[string][]identifierWToBPlannedAttempt{"answer": {{Attempt: 1, Delivery: "aside", State: "sent", Role: "reviewer", Holder: "sess-h"}}}},
			W:       wtobFxAnswer(req.Method, http.StatusCreated, body(w, w.mentions), wtobV3JSONHeader(), window(wtobFxLWin, w), nil),
			B:       wtobFxAnswer(req.Method, http.StatusCreated, body(b, b.mentions), wtobV3JSONHeader(), window(wtobFxRWin, b), nil)}
	}
	after := [2]map[string]any{settled(session, "sess-b"), settled(role, "sess-h")}
	w := side{mentions: []any{mention(session, "sess-b"), mention(role, "sess-h")}, attempts: []any{attempt(session, "sess-b", nil), attempt(role, "sess-h", nil)},
		rows: [2]map[string]any{mentionRow(session, "sess-b"), mentionRow(role, "sess-h")}, after: after, suppression: map[string]any{"suppress_route": false},
		lookups: []map[string]any{lookup("/v1/registry/sess-b"), lookup("/v1/roles/reviewer"), lookup("/v1/registry/sess-r")}}
	b := side{mentions: []any{mention(session, "sess-b"), mention(role, nil)}, attempts: []any{attempt(session, nil, nil), attempt(role, nil, nil)},
		rows: [2]map[string]any{mentionRow(session, "sess-b"), mentionRow(role, nil)}, after: after, suppression: map[string]any{"suppress_route": false},
		lookups: []map[string]any{lookup("/v1/roles/reviewer"), lookup("/v1/registry/sess-b")}}
	recorded := build(w, b)
	wtobFxExpect(t, "a create B commits unresolved, its relay's lookups paired with W's", true, wtobFxAnswers(compareWToB, recorded, wtobWB82Answer))
	with := func(s side, change func(*side)) side {
		s.mentions, s.attempts, s.lookups = slices.Clone(s.mentions), slices.Clone(s.attempts), slices.Clone(s.lookups)
		change(&s)
		return s
	}
	pinned := with(b, func(s *side) { s.attempts[1] = attempt(role, "sess-h", nil) })
	wtobFxExpect(t, "an attempt the relay pinned to the seeded holder before the answer", true, wtobFxAnswers(compareWToB, build(w, pinned), wtobWB82Answer))
	twice := with(w, func(s *side) { s.lookups = append([]map[string]any{lookup("/v1/registry/sess-b")}, s.lookups...) })
	wtobFxExpect(t, "W's two lookups of one mention beside B's one", true, wtobFxAnswers(compareWToB, build(twice, b), wtobWB82Answer))
	routed := func(s side, sid any) side {
		return with(s, func(s *side) {
			s.suppression = map[string]any{"suppress_route": true, "suppressed_route": role}
			if sid != nil {
				s.suppression["suppressed_route_session_id"] = sid
			}
			s.lookups = s.lookups[:2]
		})
	}
	wtobFxExpect(t, "a route the role mention suppresses, with no session at B", true, wtobFxAnswers(compareWToB, build(routed(w, "sess-h"), routed(b, nil)), wtobWB82Answer))
	keyed := func(s side) side { return with(s, func(s *side) { s.keyed = true }) }
	wtobFxExpect(t, "a keyed create's stored answer and comment.created copy", true, wtobFxAnswers(compareWToB, build(keyed(w), keyed(b)), wtobWB82Answer))
	roleSession := []any{mention(session, "sess-b"), mention(role, "sess-h")}
	wtobFxExpect(t, "the same rule in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB82Answer))
	wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
	for name, tc := range map[string]struct {
		c    identifierWToBCase
		want string
	}{
		"a session on a role mention's comment_mentions row": {build(w, with(b, func(s *side) { s.rows[1] = mentionRow(role, "sess-h") })),
			`holds resolved_session_id "sess-h", where WB-82 predicts null`},
		"a session on a role mention in the answer": {build(w, with(b, func(s *side) { s.mentions[1] = mention(role, "sess-h") })),
			`B's mention of role:reviewer carries session_id "sess-h", where WB-82 predicts null`},
		"a session on a role mention in the stored answer": {build(keyed(w), with(keyed(b), func(s *side) { s.stored = roleSession })),
			`the stored answer: B's mention of role:reviewer carries session_id "sess-h", where WB-82 predicts null`},
		"a session on a role mention in the comment.created copy": {build(keyed(w), with(keyed(b), func(s *side) { s.copied = roleSession })),
			`the comment.created copy: B's mention of role:reviewer carries session_id "sess-h", where WB-82 predicts null`},
		"a session_id the relay did not pin": {build(w, with(b, func(s *side) { s.attempts[0] = attempt(session, "sess-x", nil) })),
			`carries session_id "sess-x" and resolve_error null, which the relay did not pin`},
		"a resolve_error the relay did not pin": {build(w, with(b, func(s *side) { s.attempts[1] = attempt(role, nil, "no holder") })),
			`resolve_error "no holder", which the relay did not pin`},
		"a pinned session other than the holder or the mentioned session": {build(w, with(b, func(s *side) {
			s.attempts[1] = attempt(role, "sess-z", nil)
			s.after = [2]map[string]any{after[0], settled(role, "sess-z")}
		})), `carries the pinned session "sess-z", neither the mentioned session nor the seeded holder`},
		"another listener call": {build(w, with(b, func(s *side) {
			s.lookups = []map[string]any{lookup("/v1/roles/reviewer"), lookup("/v1/roles/reviewer")}
		})),
			"W's lookups of the mentions [role:reviewer session:sess-b] and B's relay's [role:reviewer] are not one set"},
		"a route lookup on B": {build(w, with(b, func(s *side) { s.lookups = append(s.lookups, lookup("/v1/registry/sess-r")) })),
			"B's listener call 2 looks up session:sess-r, which no mention names"},
		"a mention W looks up twice that B does not look up": {build(twice, with(b, func(s *side) { s.lookups = s.lookups[:1] })),
			"W's lookups of the mentions [role:reviewer session:sess-b] and B's relay's [role:reviewer] are not one set"},
		"a suppression of no mention's target": {build(w, with(b, func(s *side) {
			s.suppression = map[string]any{"suppress_route": true, "suppressed_route": "session:sess-r"}
		})),
			`B's payload suppresses route "session:sess-r"`},
	} {
		wtobV3ExpectNamed(t, name, tc.want, wtobFxAnswers(compareWToB, tc.c, wtobWB82Answer))
	}
}

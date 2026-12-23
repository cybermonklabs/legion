package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// The entries of the W-to-B list for the delivery intents 8c455a1c7d (#10316) adds at B'''
// d00d0711. Each cite "at B" is a line of d00d0711, each "at W" one of 6cece6d2.

// ---- WB-80: B commits a delivery intent for each delivery attempt ----

// wtobWB80RelayColumns are the delivery_intents columns B's relay writes after the commit: its
// claim (intentClaimMirrorSQL, api/relay_intent.go:447-463 at B), its retry (recordIntentRetry,
// :420-445) and its settle (settleIntentSQL, :303-310).
var wtobWB80RelayColumns = []string{"claimed_at", "first_tried_at", "attempt_count", "last_error", "next_attempt_at", "state", "settled_at", "receipt_event_id"}

// wtobWB80Receipts is, by post kind, the receipt event the relay's settle appends for an attempt
// (settleRelayIntent, api/relay_intent.go:196-282 at B).
var wtobWB80Receipts = map[string]string{"comment": "comment.delivery", "message": "message.delivery", "broadcast": "message.delivery"}

// wtobWB80Retries are the Retry routes, whose intent names the post's first event
// (api/comment_delivery.go:684-694 and loadMessageFirstEvent, api/delivery_intents.go:177-194 at B).
var wtobWB80Retries = []identifierWToBRouteKey{
	{http.MethodPost, "/api/v1/comments/{id}/deliveries"}, {http.MethodPost, "/api/v2/comments/{id}/deliveries"},
	{http.MethodPost, "/api/v1/messages/{id}/deliveries"}, {http.MethodPost, "/api/v2/messages/{id}/deliveries"},
}

// wtobWB80IntentPrefix begins the outbox destination of a pending attempt-1 intent
// (intentSubjectPrefix, outbox/intents.go:26-29 at B).
const wtobWB80IntentPrefix = "intent:"

// wtobWB80Settled is the state the relay settles an intent to from its attempt's state
// (attemptStateToIntentState and intentStateForOutcome, api/relay_intent.go:312-334 at B): the
// attempt's own where the relay names it, failed otherwise.
func wtobWB80Settled(attempt string) string {
	switch attempt {
	case "sent", "queued", "kept", "refused":
		return attempt
	}
	return "failed"
}

// wtobWB80Addressee is a target without its session: or role: prefix (intentAddressee,
// api/delivery_intents.go:30-35 at B).
func wtobWB80Addressee(target string) string {
	if role, ok := strings.CutPrefix(target, "role:"); ok {
		return role
	}
	return strings.TrimPrefix(target, "session:")
}

// wtobWB80Same reports whether two column values are one value, null apart from every other.
func wtobWB80Same(a, b any) bool {
	return (a == nil) == (b == nil) && wtobFxText(a) == wtobFxText(b)
}

// wtobWB80Holds reports whether image holds each column of match.
func wtobWB80Holds(image, match map[string]any) bool {
	for column, value := range match {
		if !wtobWB80Same(image[column], value) {
			return false
		}
	}
	return true
}

// wtobWB80Find is the after image of the first row of table B's window wrote, then of B's after
// snapshot, that holds match; nil where neither holds one.
func wtobWB80Find(c *identifierWToBCase, b *identifierRequestEffectDelta, table string, match map[string]any) map[string]any {
	for _, row := range b.Tables[table] {
		if image := wtobFxImage(row, "after"); image != nil && wtobWB80Holds(image, match) {
			return image
		}
	}
	rows, _ := wtobAfterRows(c, table)
	for _, row := range rows {
		if wtobWB80Holds(row, match) {
			return row
		}
	}
	return nil
}

// wtobWB80Names reports whether v holds the text id anywhere.
func wtobWB80Names(v any, id string) bool {
	switch x := v.(type) {
	case string:
		return x == id
	case map[string]any:
		return slices.ContainsFunc(slices.Collect(maps.Values(x)), func(m any) bool { return wtobWB80Names(m, id) })
	case []any:
		return slices.ContainsFunc(x, func(m any) bool { return wtobWB80Names(m, id) })
	}
	return false
}

// wtobWB80Owner is the event owner key of a post (commentEventOwnerKey and messageEventOwnerKey,
// api/delivery_intents.go:45-58 at B; Owner.LockKey, store/ownerlock.go:81 at B): its issue, else
// its document, else, for a message, the addressee's agent and, for a comment, none.
func wtobWB80Owner(post map[string]any, kind, addressee string) string {
	switch {
	case wtobFxText(post["issue_key"]) != "":
		return "issue:" + wtobFxText(post["issue_key"])
	case kind == "comment" && wtobFxText(post["artifact_id"]) != "":
		return "artifact:" + wtobFxText(post["artifact_id"])
	case kind == "comment":
		return ""
	}
	return "agent:" + addressee
}

// wtobWB80Predict is what B writes in the columns of an intent row its window added that the relay
// does not, predicted from its attempt row, its post's row and the window's events, and the
// attempt row: a comment's mention (queueMentionIntents, api/delivery_intents.go:78-97 at B), a
// message's or a broadcast copy's send (api/messages.go:487-498, api/broadcasts.go:370-381 at B),
// or a Retry's (api/comment_delivery.go:684-694, api/message_delivery.go:96-128 at B).
func wtobWB80Predict(c *identifierWToBCase, b *identifierRequestEffectDelta, intent map[string]any, retry bool) (map[string]any, map[string]any, error) {
	postID, attempt := wtobFxText(intent["post_id"]), intent["attempt"]
	var att map[string]any
	for _, row := range wtobFxAdded(b, "comment_deliveries") {
		if image := wtobFxImage(row, "after"); wtobWB80Holds(image, map[string]any{"comment_id": postID, "target": intent["target"], "attempt": attempt}) {
			att = image
		}
	}
	kind := "comment"
	if att == nil {
		for _, row := range wtobFxAdded(b, "message_deliveries") {
			if image := wtobFxImage(row, "after"); wtobWB80Holds(image, map[string]any{"message_id": postID, "attempt": attempt}) {
				att, kind = image, "message"
			}
		}
	}
	if att == nil {
		return nil, nil, fmt.Errorf("B's delivery_intents row for %s attempt %s has no attempt row of the window", postID, wtobFxText(attempt))
	}
	want := map[string]any{"attempt": att["attempt"], "delivery": att["delivery"]}
	var post map[string]any
	if kind == "comment" {
		post = wtobWB80Find(c, b, "comments", map[string]any{"id": postID})
		if post == nil {
			return nil, nil, fmt.Errorf("B holds no comments row %s for its delivery_intents row", postID)
		}
		target := wtobFxText(att["target"])
		mode := att["delivery"]
		if mention := wtobWB80Find(c, b, "comment_mentions", map[string]any{"comment_id": postID, "target": target}); mention != nil {
			mode = mention["delivery"]
		}
		want["post_kind"], want["reason"], want["target"], want["connected_only"] = "comment", "mention", target, false
		want["dedupe_id"] = postID + ":" + target + ":" + wtobFxText(mode)
	} else {
		post = wtobWB80Find(c, b, "messages", map[string]any{"id": postID})
		if post == nil {
			return nil, nil, fmt.Errorf("B holds no messages row %s for its delivery_intents row", postID)
		}
		want["post_kind"], want["reason"] = "message", "direct"
		if post["broadcast_id"] != nil {
			want["post_kind"], want["reason"] = "broadcast", "broadcast"
		}
		want["target"], want["connected_only"] = wtobFxText(post["target"]), att["connected_only"] == true
		want["dedupe_id"] = postID + ":" + wtobFxText(att["delivery"])
	}
	want["post_id"] = postID
	want["addressee"] = wtobWB80Addressee(wtobFxText(want["target"]))
	want["event_owner"] = wtobWB80Owner(post, kind, wtobFxText(want["addressee"]))
	var latest map[string]any
	var earliest int64 = math.MaxInt64
	for _, row := range wtobFxAdded(b, "events") {
		event := wtobFxImage(row, "after")
		id, _ := wtobFxInt(event["id"])
		earliest = min(earliest, id)
		if wtobWB80Names(event["payload"], postID) && !slices.Contains(slices.Collect(maps.Values(wtobWB80Receipts)), wtobFxText(event["type"])) {
			if latestID, _ := wtobFxInt(latest["id"]); latest == nil || id > latestID {
				latest = event
			}
		}
	}
	if retry {
		if id, ok := wtobFxInt(intent["event_id"]); !ok || id >= earliest {
			return nil, nil, fmt.Errorf("B's delivery_intents row for %s attempt %s names event_id %s, where a Retry names its post's first event, before the window", postID, wtobFxText(attempt), wtobFxText(intent["event_id"]))
		}
		return want, att, nil
	}
	if latest == nil {
		return nil, nil, fmt.Errorf("B's window holds no event of post %s for its delivery_intents row", postID)
	}
	want["event_id"], want["event_seq"] = latest["id"], latest["seq"]
	return want, att, nil
}

// wtobWB80Added holds an intent row B's window added to the attempt it settles and the window's
// write: each column predicted, never copied from the row; its claim the attempt's while pending;
// its settled state the attempt's as the relay maps it; its receipt the window's receipt event of
// that post.
func wtobWB80Added(c *identifierWToBCase, b *identifierRequestEffectDelta, row r4TableRow, retry bool) (string, error) {
	intent := wtobFxImage(row, "after")
	want, att, err := wtobWB80Predict(c, b, intent, retry)
	if err != nil {
		return "", err
	}
	for _, column := range slices.Sorted(maps.Keys(want)) {
		if !wtobWB80Same(intent[column], want[column]) {
			return "", fmt.Errorf("B's delivery_intents row %s holds %s %s, where WB-80 predicts %s", row.Key, column, wtobFxShownJSON(intent[column]), wtobFxShownJSON(want[column]))
		}
	}
	if !identifierUUIDPattern.MatchString(wtobFxText(intent["id"])) {
		return "", fmt.Errorf("B's delivery_intents row %s holds id %s, where WB-80 predicts a uuid", row.Key, wtobFxShownJSON(intent["id"]))
	}
	inWindow := func(column string, null bool) error {
		if v := intent[column]; null && v == nil {
			return nil
		} else if at, ok := wtobFxTime(v); !ok || !b.Window.contains(at) {
			return fmt.Errorf("B's delivery_intents row %s holds %s %s, outside B's window", row.Key, column, wtobFxShownJSON(v))
		}
		return nil
	}
	if err := errors.Join(inWindow("created_at", false), inWindow("first_tried_at", true)); err != nil {
		return "", err
	}
	if n, ok := wtobFxInt(intent["attempt_count"]); !ok || n < 0 {
		return "", fmt.Errorf("B's delivery_intents row %s holds attempt_count %s, where WB-80 permits a whole number of 0 or more", row.Key, wtobFxShownJSON(intent["attempt_count"]))
	}
	state := wtobFxText(intent["state"])
	if state == "pending" {
		if !wtobWB80Same(intent["claimed_at"], att["claimed_at"]) || intent["settled_at"] != nil {
			return "", fmt.Errorf("B's pending delivery_intents row %s holds claimed_at %s, where its attempt holds %s", row.Key, wtobFxShownJSON(intent["claimed_at"]), wtobFxShownJSON(att["claimed_at"]))
		}
		return wtobFxText(intent["id"]), nil
	}
	if settled := wtobWB80Settled(wtobFxText(att["state"])); state != settled {
		return "", fmt.Errorf("B's delivery_intents row %s holds state %q, where its attempt's %q settles it %q", row.Key, state, wtobFxText(att["state"]), settled)
	}
	if err := inWindow("settled_at", false); err != nil || intent["next_attempt_at"] != nil {
		return "", fmt.Errorf("B's settled delivery_intents row %s holds settled_at %s and next_attempt_at %s", row.Key, wtobFxShownJSON(intent["settled_at"]), wtobFxShownJSON(intent["next_attempt_at"]))
	}
	if receipt := intent["receipt_event_id"]; receipt != nil {
		kind := wtobFxText(want["post_kind"])
		if !slices.ContainsFunc(wtobFxAdded(b, "events"), func(event r4TableRow) bool {
			after := wtobFxImage(event, "after")
			return wtobWB80Same(after["id"], receipt) && wtobFxText(after["type"]) == wtobWB80Receipts[kind] && wtobWB80Names(after["payload"], wtobFxText(want["post_id"]))
		}) {
			return "", fmt.Errorf("B's delivery_intents row %s holds receipt_event_id %s, which is no %s event of the window for its post", row.Key, wtobFxText(receipt), wtobWB80Receipts[kind])
		}
	}
	return wtobFxText(intent["id"]), nil
}

// wtobWB80Answer permits, where the window writes a delivery, the delivery_intents rows B's window
// adds, one for each attempt row it adds, and the relay's changes of the case's earlier rows, and
// takes them out of B's side once held to the window's write; it takes each intent:<id>
// destination of an event that names a row of that event out of B's events row, before WB-10a's
// rule reads the member. W has no such table (store/migrations/20261222210717_delivery_intents.up.sql
// at B).
func wtobWB80Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	if rows := w.Tables["delivery_intents"]; len(rows) > 0 {
		return fmt.Errorf("WB-80: W's window holds delivery_intents row %s", rows[0].Key)
	}
	retry := wtobOnRoutes(c, wtobWB80Retries)
	intents := map[string]string{}
	attempts := map[string]string{}
	rows := b.Tables["delivery_intents"]
	for _, row := range rows {
		switch op := wtobFxOperation(row); op {
		case "added":
			id, err := wtobWB80Added(c, b, row, retry)
			if err != nil {
				return fmt.Errorf("WB-80: %w", err)
			}
			after := wtobFxImage(row, "after")
			attempt := strings.Join([]string{wtobFxText(after["post_kind"]), wtobFxText(after["post_id"]), wtobFxText(after["target"]), wtobFxText(after["attempt"])}, " ")
			if other, twice := attempts[attempt]; twice {
				return fmt.Errorf("WB-80: B's window adds a second delivery_intents row %s for the attempt of row %s", row.Key, other)
			}
			attempts[attempt] = row.Key
			intents[id] = wtobFxText(after["event_id"])
		case "changed":
			before, after := wtobFxImage(row, "before"), wtobFxImage(row, "after")
			for _, column := range slices.Sorted(maps.Keys(after)) {
				if !slices.Contains(wtobWB80RelayColumns, column) && !jsonEqualExact(before[column], after[column]) {
					return fmt.Errorf("WB-80: B's window changes delivery_intents row %s in %s, outside the relay's columns", row.Key, column)
				}
			}
			intents[wtobFxText(after["id"])] = wtobFxText(after["event_id"])
		default:
			return fmt.Errorf("WB-80: B's window %s delivery_intents row %s", op, row.Key)
		}
	}
	named := func(d *identifierRequestEffectDelta) bool {
		return slices.ContainsFunc(d.Tables["events"], func(row r4TableRow) bool {
			dests, _ := wtobFxDestinations(wtobFxImage(row, "after")["published_destinations"])
			return slices.ContainsFunc(dests, func(s string) bool { return strings.HasPrefix(s, wtobWB80IntentPrefix) })
		})
	}
	if _, has := b.Tables["delivery_intents"]; has {
		take := wtobFxTakeRows("WB-80", "B's delivery intents of the window's attempts", "delivery_intents", rows)
		if _, wHas := w.Tables["delivery_intents"]; !wHas {
			take.Rows, take.WholeTable = nil, true
		}
		if take.WholeTable || len(rows) > 0 {
			out.TakeOuts = append(out.TakeOuts, take)
		}
	}
	if named(w) || named(b) {
		out.Paths = append(out.Paths, wtobFxPath("WB-80", "table:events[*].after", wtobWB80Destinations(intents)))
	}
	return nil
}

// wtobWB80Destinations is the path rule of an events row's image that takes out of B's
// published_destinations each intent:<id> subject whose row names that event (intents, by row id),
// as the outbox appends a pending attempt-1 intent its batch reached (outbox/publisher.go:1515-1529,
// 1146-1151 at B). Any other intent: subject, and one on W, fails.
func wtobWB80Destinations(intents map[string]string) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		l, _ := left.(map[string]any)
		r, _ := right.(map[string]any)
		lDests, _ := wtobFxDestinations(l["published_destinations"])
		if i := slices.IndexFunc(lDests, func(s string) bool { return strings.HasPrefix(s, wtobWB80IntentPrefix) }); i >= 0 {
			return nil, nil, false, fmt.Errorf("W's events row %s names %s", wtobFxEventID(l), lDests[i])
		}
		dests, text := wtobFxDestinations(r["published_destinations"])
		kept := make([]string, 0, len(dests))
		for _, dest := range dests {
			id, ok := strings.CutPrefix(dest, wtobWB80IntentPrefix)
			if !ok {
				kept = append(kept, dest)
				continue
			}
			if event, has := intents[id]; !has || event != wtobFxEventID(r) {
				return nil, nil, false, fmt.Errorf("B's events row %s names %s, which names no delivery_intents row of that event", wtobFxEventID(r), dest)
			}
		}
		if len(kept) == len(dests) {
			return left, right, false, nil
		}
		rOut := maps.Clone(r)
		if text {
			raw, err := json.Marshal(kept)
			if err != nil {
				return nil, nil, false, err
			}
			rOut["published_destinations"] = string(raw)
		} else {
			rOut["published_destinations"] = wtobFxAnys(kept)
		}
		return left, rOut, false, nil
	}
}

// wtobFxAnys is texts as a JSON array value.
func wtobFxAnys(texts []string) []any {
	out := make([]any, len(texts))
	for i, s := range texts {
		out[i] = s
	}
	return out
}

func wtobWB80Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-82: B commits a comment's mentions unresolved, and its relay resolves them after the answer ----

// wtobWB82Path is a member path in a JSON value: member names and array indexes.
type wtobWB82Path []any

func (p wtobWB82Path) String() string {
	var b strings.Builder
	b.WriteString("$")
	for _, s := range p {
		switch x := s.(type) {
		case string:
			b.WriteString("." + x)
		case int:
			fmt.Fprintf(&b, "[%d]", x)
		}
	}
	return b.String()
}

// at is the value at p in v, and whether v holds one there.
func (p wtobWB82Path) at(v any) (any, bool) {
	for _, s := range p {
		switch x := s.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				return nil, false
			}
			if v, ok = m[x]; !ok {
				return nil, false
			}
		case int:
			a, ok := v.([]any)
			if !ok || x >= len(a) {
				return nil, false
			}
			v = a[x]
		}
	}
	return v, true
}

// put sets the member at p in v, whose parent v holds, to value, or deletes it.
func (p wtobWB82Path) put(v, value any, del bool) {
	parent, _ := p[:len(p)-1].at(v)
	m, _ := parent.(map[string]any)
	if name, ok := p[len(p)-1].(string); ok && m != nil {
		if del {
			delete(m, name)
		} else {
			m[name] = value
		}
	}
}

// span is where the value at p lies in raw, a JSON text.
func (p wtobWB82Path) span(raw []byte) (int, int, error) {
	start, end := identifierJSONSkipSpace(raw, 0), len(bytes.TrimRight(raw, " \t\r\n"))
	for _, s := range p {
		switch x := s.(type) {
		case string:
			span, err := identifierJSONFindMember(raw[:end], start, x)
			if err != nil {
				return 0, 0, err
			}
			start, end = span.valueStart, span.valueEnd
		case int:
			dec := json.NewDecoder(bytes.NewReader(raw[start:end]))
			if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
				return 0, 0, fmt.Errorf("no array at %s", p)
			}
			found := false
			for i := 0; dec.More() && !found; i++ {
				var element json.RawMessage
				if err := dec.Decode(&element); err != nil {
					return 0, 0, err
				}
				if i == x {
					after := start + int(dec.InputOffset())
					start, end, found = after-len(element), after, true
				}
			}
			if !found {
				return 0, 0, fmt.Errorf("no element at %s", p)
			}
		}
	}
	return start, end, nil
}

// wtobWB82Align is l and r, decoded JSON values, with each member of paths B's copy holds set to
// W's where both hold it, and taken out of the one copy that holds it otherwise.
func wtobWB82Align(l, r any, paths []wtobWB82Path) (any, any) {
	lOut, rOut := wtobFxClone(l), wtobFxClone(r)
	for _, p := range paths {
		lv, lHas := p.at(lOut)
		_, rHas := p.at(rOut)
		switch {
		case lHas && rHas:
			p.put(rOut, lv, false)
		case lHas:
			p.put(lOut, nil, true)
		case rHas:
			p.put(rOut, nil, true)
		}
	}
	return lOut, rOut
}

// wtobWB82AlignText is wtobWB82Align on two JSON texts, every other byte as it was.
func wtobWB82AlignText(lRaw, rRaw []byte, paths []wtobWB82Path) ([]byte, []byte, error) {
	l, lErr := decodeStrictJSON(lRaw)
	r, rErr := decodeStrictJSON(rRaw)
	if err := errors.Join(lErr, rErr); err != nil {
		return nil, nil, err
	}
	lRaw, rRaw = slices.Clone(lRaw), slices.Clone(rRaw)
	var err error
	for _, p := range paths {
		_, lHas := p.at(l)
		_, rHas := p.at(r)
		switch {
		case lHas && rHas:
			ls, le, lErr := p.span(lRaw)
			rs, re, rErr := p.span(rRaw)
			if err := errors.Join(lErr, rErr); err != nil {
				return nil, nil, err
			}
			rRaw = slices.Concat(rRaw[:rs], lRaw[ls:le], rRaw[re:])
		case lHas:
			lRaw, _, err = identifierCutMember(lRaw, p.String())
		case rHas:
			rRaw, _, err = identifierCutMember(rRaw, p.String())
		}
		if err != nil {
			return nil, nil, err
		}
	}
	return lRaw, rRaw, nil
}

// wtobWB82Session is the session a mention of target carries at B: a session: target's id, none
// for a role: target (mentionForTarget, api/delivery_intents.go:37-43; model.MentionSession,
// model/model.go:3923-3931 at B).
func wtobWB82Session(target string) any {
	if id, ok := strings.CutPrefix(target, "session:"); ok && id != "" {
		return id
	}
	return nil
}

// wtobWB82Comment is what WB-82 reads of a comment write's case: its mention targets, as B's window
// added their comment_mentions rows, the after image of each attempt B's window holds, by target
// and attempt, and the sessions the relay may pin: each mention's own session and the holder the
// case seeded for a role.
type wtobWB82Comment struct {
	targets  []string
	attempts map[string]map[string]any
	pins     map[string]bool
}

// wtobWB82Paths are the members WB-82 lets differ in a comment object, an answer or a stored
// answer: each mention's session and each attempt's state, session and resolve error; or in an
// event's payload: each mention's session and the route suppression.
func wtobWB82Paths(v any, prefix wtobWB82Path, payload bool) []wtobWB82Path {
	var out []wtobWB82Path
	at := func(rest ...any) wtobWB82Path { return slices.Concat(prefix, wtobWB82Path(rest)) }
	obj, _ := wtobWB82Path(prefix).at(v)
	m, _ := obj.(map[string]any)
	mentions, _ := m["mentions"].([]any)
	for i := range mentions {
		out = append(out, at("mentions", i, "session_id"))
	}
	if payload {
		return append(out, at("suppress_route"), at("suppressed_route"), at("suppressed_route_session_id"))
	}
	deliveries, _ := m["deliveries"].([]any)
	for i := range deliveries {
		out = append(out, at("deliveries", i, "state"), at("deliveries", i, "session_id"), at("deliveries", i, "resolve_error"))
	}
	return out
}

// check holds B's comment object, an answer, a stored answer or an event's payload, to what B
// commits: each mention's session predicted from its target; each answered attempt pending with
// no session or resolve error, or those the relay pinned, as B's window's after image holds them,
// a pinned session being the mention's own or the seeded holder; the route suppression only of a
// mention's target, with that mention's session (routeSuppression, api/comment_create.go:415-426 at
// B).
func (cm wtobWB82Comment) check(obj map[string]any, payload bool) error {
	mentions, _ := obj["mentions"].([]any)
	sessions := map[string]any{}
	for _, m := range mentions {
		mention, _ := m.(map[string]any)
		target := wtobFxText(mention["target"])
		sessions[target] = wtobWB82Session(target)
		if !wtobWB80Same(mention["session_id"], sessions[target]) {
			return fmt.Errorf("B's mention of %s carries session_id %s, where WB-82 predicts %s", target, wtobFxShownJSON(mention["session_id"]), wtobFxShownJSON(sessions[target]))
		}
	}
	if payload {
		route, suppressed := wtobFxText(obj["suppressed_route"]), obj["suppress_route"] == true
		session, named := sessions[route]
		switch {
		case suppressed && (!named || !wtobWB80Same(obj["suppressed_route_session_id"], session)):
			return fmt.Errorf("B's payload suppresses route %q with session %s, where WB-82 predicts the suppression of a mention's target with its session", route, wtobFxShownJSON(obj["suppressed_route_session_id"]))
		case !suppressed && (route != "" || obj["suppressed_route_session_id"] != nil):
			return fmt.Errorf("B's payload names suppressed route %q without suppress_route", route)
		}
		return nil
	}
	deliveries, _ := obj["deliveries"].([]any)
	for _, d := range deliveries {
		attempt, _ := d.(map[string]any)
		target, n := wtobFxText(attempt["target"]), wtobFxText(attempt["attempt"])
		after := cm.attempts[target+" "+n]
		pinned := func(column string) bool {
			return attempt[column] == nil || after != nil && wtobWB80Same(attempt[column], after[column])
		}
		switch {
		case wtobFxText(attempt["state"]) != "pending":
			return fmt.Errorf("B's answered attempt %s of %s is %s, where B commits it pending", n, target, wtobFxShownJSON(attempt["state"]))
		case !pinned("session_id") || !pinned("resolve_error"):
			return fmt.Errorf("B's answered attempt %s of %s carries session_id %s and resolve_error %s, which the relay did not pin", n, target,
				wtobFxShownJSON(attempt["session_id"]), wtobFxShownJSON(attempt["resolve_error"]))
		case attempt["session_id"] != nil && !cm.pins[wtobFxText(attempt["session_id"])]:
			return fmt.Errorf("B's answered attempt %s of %s carries the pinned session %s, neither the mentioned session nor the seeded holder", n, target, wtobFxShownJSON(attempt["session_id"]))
		}
	}
	return nil
}

// wtobWB82Lookups is each listener lookup of d's window, by the target it reads: GET
// /v1/roles/<role> and GET /v1/registry/<session> (envoy/client.go:903,1065 at B).
func wtobWB82Lookups(d *identifierRequestEffectDelta) map[int]string {
	out := map[int]string{}
	for i, call := range d.Calls["listener"] {
		path := wtobFxText(call["escaped_path"])
		if call["method"] != http.MethodGet {
			continue
		}
		if role, ok := strings.CutPrefix(path, "/v1/roles/"); ok {
			out[i] = "role:" + role
		} else if session, ok := strings.CutPrefix(path, "/v1/registry/"); ok {
			out[i] = "session:" + session
		}
	}
	return out
}

// wtobWB82Answer holds a comment create or edit that names a mention to what B commits before its
// relay resolves the mention (resolveCommentDeliveries and queueMentionAttempt,
// api/comment_create.go:434-454,779-786 and api/delivery_intents.go:60-76 at B): its answer, its key
// row's stored answer, its comment.created or comment.edited payload and its comment_mentions rows
// carry each mention's session as its target names it and each attempt as committed, or as the
// relay pinned it, and those members are then W's. W's listener lookups of the mention targets and
// B's relay's pair as one set, and W's lookup of the owner's route, which B does not make, is taken
// out of W's side.
func wtobWB82Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	var comment wtobWB82Comment
	for _, row := range wtobFxAdded(b, "comment_mentions") {
		after := wtobFxImage(row, "after")
		target := wtobFxText(after["target"])
		comment.targets = append(comment.targets, target)
		if want := wtobWB82Session(target); !wtobWB80Same(after["resolved_session_id"], want) {
			return fmt.Errorf("WB-82: B's comment_mentions row %s holds resolved_session_id %s, where WB-82 predicts %s", row.Key, wtobFxShownJSON(after["resolved_session_id"]), wtobFxShownJSON(want))
		}
	}
	written := slices.ContainsFunc(wtobFxAdded(b, "events"), func(row r4TableRow) bool {
		kind := wtobFxText(wtobFxImage(row, "after")["type"])
		return kind == "comment.created" || kind == "comment.edited"
	})
	if len(comment.targets) == 0 || !written {
		return nil
	}
	comment.attempts, comment.pins = map[string]map[string]any{}, map[string]bool{}
	for _, row := range b.Tables["comment_deliveries"] {
		if after := wtobFxImage(row, "after"); after != nil {
			comment.attempts[wtobFxText(after["target"])+" "+wtobFxText(after["attempt"])] = after
		}
	}
	for _, target := range comment.targets {
		if session := wtobWB82Session(target); session != nil {
			comment.pins[wtobFxText(session)] = true
		}
	}
	for _, planned := range c.Fixture.AttemptPlans[c.Answer] {
		if planned.Holder != "" {
			comment.pins[planned.Holder] = true
		}
	}
	if route, ok := c.Fixture.RoleRoutes[c.Answer]; ok && route.Holder != "" {
		comment.pins[route.Holder] = true
	}
	if err := wtobWB82PairLookups(w, b, comment.targets, out); err != nil {
		return fmt.Errorf("WB-82: %w", err)
	}
	if body, ok := identifierDecodedBody(c.B).(map[string]any); ok {
		if _, has := body["mentions"]; has {
			if err := comment.check(body, false); err != nil {
				return fmt.Errorf("WB-82: the answer: %w", err)
			}
			out.Paths = append(out.Paths, wtobFxPath("WB-82", "$", func(left, right any) (any, any, bool, error) {
				lOut, rOut := wtobWB82Align(left, right, wtobWB82Paths(right, nil, false))
				return lOut, rOut, false, nil
			}))
		}
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-82", "table:comment_mentions[*].after", func(left, right any) (any, any, bool, error) {
		lOut, rOut := wtobWB82Align(left, right, []wtobWB82Path{{"resolved_session_id"}})
		return lOut, rOut, false, nil
	}))
	if len(b.Tables["request_keys"]) > 0 {
		out.Paths = append(out.Paths, wtobFxPath("WB-82", "table:request_keys[*].after.response", func(left, right any) (any, any, bool, error) {
			l, _ := left.(map[string]any)
			r, _ := right.(map[string]any)
			lRaw, lok := identifierEffectBytes(l["raw"])
			rRaw, rok := identifierEffectBytes(r["raw"])
			stored, _ := r["json"].(map[string]any)
			if !lok || !rok || stored == nil || stored["mentions"] == nil {
				return left, right, false, nil
			}
			if err := comment.check(stored, false); err != nil {
				return nil, nil, false, fmt.Errorf("WB-82: the stored answer: %w", err)
			}
			lRaw, rRaw, err := wtobWB82AlignText(lRaw, rRaw, wtobWB82Paths(stored, nil, false))
			if err != nil {
				return nil, nil, false, err
			}
			return wtobWB82Stored(l, lRaw), wtobWB82Stored(r, rRaw), false, nil
		}))
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-82", "table:events[*].after", func(left, right any) (any, any, bool, error) {
		r, _ := right.(map[string]any)
		kind := wtobFxText(r["type"])
		if kind != "comment.created" && kind != "comment.edited" {
			return left, right, false, nil
		}
		payload, _ := r["payload"].(map[string]any)
		if err := comment.check(payload, true); err != nil {
			return nil, nil, false, fmt.Errorf("WB-82: event %s: %w", wtobFxEventID(r), err)
		}
		lOut, rOut := wtobWB82Align(left, right, wtobWB82Paths(right, wtobWB82Path{"payload"}, true))
		return lOut, rOut, false, nil
	}))
	copies := func(d *identifierRequestEffectDelta) bool {
		return slices.ContainsFunc(d.Calls["nats"], func(call map[string]any) bool {
			kind := wtobFxText(wtobFxEnvelopeEventOf(call)["type"])
			return kind == "comment.created" || kind == "comment.edited"
		})
	}
	if !copies(w) || !copies(b) {
		return nil
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-82", "effect:nats-calls[*].data", func(left, right any) (any, any, bool, error) {
		lData, lok := wtobFxOpenData(left)
		rData, rok := wtobFxOpenData(right)
		if !lok || !rok {
			return left, right, false, nil
		}
		_, lText, lok := lData.event()
		rEvent, rText, rok := rData.event()
		kind := wtobFxText(rEvent["type"])
		if !lok || !rok || kind != "comment.created" && kind != "comment.edited" {
			return left, right, false, nil
		}
		payload, _ := rEvent["payload"].(map[string]any)
		if err := comment.check(payload, true); err != nil {
			return nil, nil, false, fmt.Errorf("WB-82: the %s copy: %w", kind, err)
		}
		lText, rText, err := wtobWB82AlignText(lText, rText, wtobWB82Paths(rEvent, wtobWB82Path{"payload"}, true))
		if err == nil {
			err = errors.Join(lData.set("payload", string(lText)), rData.set("payload", string(rText)))
		}
		if err != nil {
			return nil, nil, false, err
		}
		return lData.value(), rData.value(), false, nil
	}))
	return nil
}

// wtobWB82Stored is a stored answer, {raw, json}, holding raw.
func wtobWB82Stored(stored map[string]any, raw []byte) map[string]any {
	out := maps.Clone(stored)
	out["raw"] = identifierRawJSONBytes(raw)
	out["json"], _ = decodeStrictJSON(raw)
	return out
}

// wtobWB82PairLookups pairs W's listener lookups of the mention targets with B's relay's, as one set of
// the same kinds and targets in any order and any number of each, since B's relay makes them after
// the commit, among the answer's interest reads (commentRelay.prepare,
// api/relay_comment_intent.go:126-138 at B), and sets the paired lookups aside from the log's
// comparison by place; W's one lookup of another target, the owner's route
// (api/comment_create.go:736-738 at W), which B makes none of, goes with them. Any other lookup on
// B is an error.
func wtobWB82PairLookups(w, b *identifierRequestEffectDelta, targets []string, out *identifierWToBRules) error {
	wLookups, bLookups := wtobWB82Lookups(w), wtobWB82Lookups(b)
	var wTargets, bTargets, route []string
	for _, i := range slices.Sorted(maps.Keys(wLookups)) {
		if target := wLookups[i]; slices.Contains(targets, target) {
			wTargets = append(wTargets, target)
		} else {
			route = append(route, target)
		}
	}
	for _, i := range slices.Sorted(maps.Keys(bLookups)) {
		if target := bLookups[i]; !slices.Contains(targets, target) {
			return fmt.Errorf("B's listener call %d looks up %s, which no mention names", i, target)
		}
		bTargets = append(bTargets, bLookups[i])
	}
	slices.Sort(wTargets)
	slices.Sort(bTargets)
	wTargets, bTargets = slices.Compact(wTargets), slices.Compact(bTargets)
	switch {
	case len(route) > 1:
		return fmt.Errorf("W's listener looks up %v, which no mention names, where W looks up the owner's route once", route)
	case !slices.Equal(wTargets, bTargets):
		return fmt.Errorf("W's lookups of the mentions %v and B's relay's %v are not one set", wTargets, bTargets)
	}
	if len(wLookups) > 0 {
		out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-82", "W's lookups of the mentions and the owner's route", 0, "listener", slices.Sorted(maps.Keys(wLookups)), w, "listener_requests"))
	}
	if len(bLookups) > 0 {
		out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-82", "B's relay's lookups of the mentions", 1, "listener", slices.Sorted(maps.Keys(bLookups)), b, "listener_requests"))
	}
	return nil
}

func wtobWB82Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-83: B relays each delivery from its outbox after the write commits ----

// wtobWB83Answered are the routes whose answer carries the attempt as the relay left it after one
// second's wait (awaitRelayOutcome, api/delivery_intent_wait.go:14,70-107 at B): a message create
// (api/messages.go:523-535 at B) and a Retry (api/message_delivery.go:81-88 and
// api/comment_delivery.go:655-662 at B).
var wtobWB83Answered = append([]identifierWToBRouteKey{
	{http.MethodPost, "/api/v1/issues/{key}/messages"}, {http.MethodPost, "/api/v2/issues/{key}/messages"},
	{http.MethodPost, "/api/v1/agents/{session_id}/messages"}, {http.MethodPost, "/api/v2/agents/{session_id}/messages"},
}, wtobWB80Retries...)

// wtobWB83SendPaths are the listener routes a delivery is posted to (sendRoute and publishRoute,
// envoy/client.go:1141-1146 at B).
var wtobWB83SendPaths = []string{"/v1/messages/send", "/v1/messages/publish"}

// wtobWB83Publish are the events columns the outbox's batch writes as it publishes the event or
// backs it off (outbox/publisher.go:1146-1169 at B).
var wtobWB83Publish = []string{"published_at", "publish_error", "attempt_count", "next_attempt_at"}

// wtobWB83Attempt is attempt n of an answer's body, a message's deliveries or a Retry's attempt
// itself; nil where the body carries none.
func wtobWB83Attempt(body any, n int64) map[string]any {
	obj, _ := body.(map[string]any)
	attempts := []any{obj}
	if list, ok := obj["deliveries"].([]any); ok {
		attempts = list
	}
	for _, a := range attempts {
		if attempt, _ := a.(map[string]any); attempt != nil && wtobFxText(attempt["attempt"]) == strconv.FormatInt(n, 10) {
			return attempt
		}
	}
	return nil
}

// wtobWB83Sends is the index of each listener send d's window made of post's delivery to addressee
// under key (the intent's dedupe_id, api/relay_message_intent.go:137 and
// api/relay_comment_intent.go:167 at B). A send of the post under another key, or under key to
// another addressee, is an error.
func wtobWB83Sends(d *identifierRequestEffectDelta, post, key, addressee string) ([]int, error) {
	var sends []int
	for i, call := range d.Calls["listener"] {
		if call["method"] != http.MethodPost || !slices.Contains(wtobWB83SendPaths, wtobFxText(call["escaped_path"])) {
			continue
		}
		data, ok := wtobFxOpenData(call["payload"])
		if !ok {
			continue
		}
		sent, to := wtobFxText(data.env["idempotency_key"]), wtobFxText(data.env["target_session"])
		if to == "" {
			to = wtobFxText(data.env["role"])
		}
		switch {
		case sent == key && to == addressee:
			sends = append(sends, i)
		case sent == key:
			return nil, fmt.Errorf("listener call %d sends %s to %q, another delivery than %q's", i, key, to, addressee)
		case strings.HasPrefix(sent, post+":"):
			return nil, fmt.Errorf("listener call %d resends post %s under key %q, not %q", i, post, sent, key)
		}
	}
	return sends, nil
}

// wtobWB83Answer holds a delivery the case's inputs make B retry, or hold past the relay's bound
// (the planned attempt's state pending, identifierWToBFixture.AttemptPlans), to B's relay: B
// answers the attempt pending with no error and no receipt among write_recipients.event_ids; after
// the window the attempt is pending and claimed, its intent's attempt_count is the failed tries the
// inputs predict, each of B's sends of it but a last one the case holds at the listener
// (identifierWToBPlannedAttempt.Held), with last_error set once one failed, and its event
// unpublished, with the batch's back-off once one failed. Each of B's sends of it carries the
// intent's dedupe_id, and the sends one side made beyond the other's are taken out. The answer's
// state and error, the attempt row's state, claimed_at and error, and the event's publish columns
// are then W's. A delivery the inputs settle at once must not be pending on B.
func wtobWB83Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	plan := c.Fixture.AttemptPlans[c.Answer]
	w, b, ok := wtobFxObserved(c)
	if len(plan) == 0 || !ok {
		return nil
	}
	n := plan[len(plan)-1].Attempt
	var pending []map[string]any
	for _, row := range b.Tables["delivery_intents"] {
		after := wtobFxImage(row, "after")
		if attempt, _ := wtobFxInt(after["attempt"]); after != nil && attempt == n && wtobFxText(after["state"]) == "pending" {
			pending = append(pending, after)
		}
	}
	answered := wtobOnRoutes(c, wtobWB83Answered)
	attempt := wtobWB83Attempt(identifierDecodedBody(c.B), n)
	if plan[len(plan)-1].State != "pending" {
		switch {
		case len(pending) > 0:
			return fmt.Errorf("WB-83: B's delivery intent of attempt %d is pending after the window, where the case's inputs settle it at once", n)
		case answered && wtobFxText(attempt["state"]) == "pending":
			return fmt.Errorf("WB-83: B answers attempt %d pending, where the case's inputs settle it at once", n)
		}
		return nil
	}
	if answered {
		if err := wtobWB83PendingAnswer(c, b, n, attempt, out); err != nil {
			return fmt.Errorf("WB-83: %w", err)
		}
	}
	for _, intent := range pending {
		if err := wtobWB83Relayed(w, b, intent, plan[len(plan)-1].Held, out); err != nil {
			return fmt.Errorf("WB-83: %w", err)
		}
	}
	return nil
}

// wtobWB83PendingAnswer holds B's answer to attempt n pending with no error and no receipt event of
// the window among its write_recipients.event_ids, and gives W's answer B's state and error there.
func wtobWB83PendingAnswer(c *identifierWToBCase, b *identifierRequestEffectDelta, n int64, attempt map[string]any, out *identifierWToBRules) error {
	switch {
	case attempt == nil:
		return fmt.Errorf("B's answer carries no attempt %d", n)
	case wtobFxText(attempt["state"]) != "pending" || attempt["error"] != nil:
		return fmt.Errorf("B answers attempt %d %s with error %s, where the case's inputs make B retry it and B answers it pending", n, wtobFxShownJSON(attempt["state"]), wtobFxShownJSON(attempt["error"]))
	}
	body, _ := identifierDecodedBody(c.B).(map[string]any)
	recipients, _ := body["write_recipients"].(map[string]any)
	ids, _ := recipients["event_ids"].([]any)
	for _, row := range wtobFxAdded(b, "events") {
		after := wtobFxImage(row, "after")
		if slices.Contains(slices.Collect(maps.Values(wtobWB80Receipts)), wtobFxText(after["type"])) &&
			slices.ContainsFunc(ids, func(id any) bool { return wtobWB80Same(id, after["id"]) }) {
			return fmt.Errorf("B's pending answer names receipt event %s in write_recipients.event_ids", wtobFxText(after["id"]))
		}
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-83", "$", func(left, right any) (any, any, bool, error) {
		r := wtobWB83Attempt(right, n)
		if r == nil || wtobWB83Attempt(left, n) == nil {
			return left, right, false, nil
		}
		lOut := wtobFxClone(left)
		l := wtobWB83Attempt(lOut, n)
		l["state"], l["error"] = r["state"], r["error"]
		return lOut, right, false, nil
	}))
	return nil
}

// wtobWB83Relayed holds the pending intent's attempt row, its sends and its event after B's window
// to the relay's retry, which counts each failed try (recordIntentRetry, api/relay_intent.go:420-445
// at B; model/delivery_intent.go:52), so a send the case holds at the listener (held) is not one;
// and to the batch's back-off (outbox/intents_relay.go:25-71 and outbox/publisher.go:1146-1169 at B).
func wtobWB83Relayed(w, b *identifierRequestEffectDelta, intent map[string]any, held bool, out *identifierWToBRules) error {
	post, n := wtobFxText(intent["post_id"]), wtobFxText(intent["attempt"])
	table, match := "message_deliveries", map[string]any{"message_id": post, "attempt": intent["attempt"]}
	if wtobFxText(intent["post_kind"]) == "comment" {
		table, match = "comment_deliveries", map[string]any{"comment_id": post, "target": intent["target"], "attempt": intent["attempt"]}
	}
	var attempt map[string]any
	for _, row := range b.Tables[table] {
		if after := wtobFxImage(row, "after"); after != nil && wtobWB80Holds(after, match) {
			attempt = after
		}
	}
	if attempt == nil || wtobFxText(attempt["state"]) != "pending" || attempt["claimed_at"] == nil {
		return fmt.Errorf("after B's window its %s attempt %s of %s is %s with claimed_at %s, where the entry holds it pending and claimed",
			table, n, post, wtobFxShownJSON(attempt["state"]), wtobFxShownJSON(attempt["claimed_at"]))
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-83", "table:"+table+"[*].after", func(left, right any) (any, any, bool, error) {
		l, _ := left.(map[string]any)
		r, _ := right.(map[string]any)
		if l == nil || r == nil || !wtobWB80Holds(r, match) {
			return left, right, false, nil
		}
		rOut := maps.Clone(r)
		for _, column := range []string{"state", "claimed_at", "error"} {
			rOut[column] = l[column]
		}
		return left, rOut, false, nil
	}))
	key, addressee := wtobFxText(intent["dedupe_id"]), wtobFxText(intent["addressee"])
	bSends, err := wtobWB83Sends(b, post, key, addressee)
	if err != nil {
		return fmt.Errorf("B's %w", err)
	}
	wSends, err := wtobWB83Sends(w, post, key, addressee)
	if err != nil {
		return fmt.Errorf("W's %w", err)
	}
	tries, _ := wtobFxInt(intent["attempt_count"])
	failed := int64(len(bSends))
	if held {
		failed--
	}
	switch {
	case len(bSends) == 0:
		return fmt.Errorf("B's window made no send of %s", key)
	case tries != failed:
		return fmt.Errorf("B's delivery intent of %s holds attempt_count %d, where the case's inputs predict %d failed tries of B's %d sends of it", key, tries, failed, len(bSends))
	case (tries == 0) != (intent["last_error"] == nil):
		return fmt.Errorf("B's delivery intent of %s holds last_error %s after %d failed tries", key, wtobFxShownJSON(intent["last_error"]), tries)
	}
	if len(bSends) > len(wSends) {
		out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-83", "B's resends of the delivery", 1, "listener", bSends[len(wSends):], b, "listener_requests"))
	} else if len(wSends) > len(bSends) {
		out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-83", "W's sends beyond B's", 0, "listener", wSends[len(bSends):], w, "listener_requests"))
	}
	event := wtobFxText(intent["event_id"])
	for _, row := range b.Tables["events"] {
		after := wtobFxImage(row, "after")
		if wtobFxEventID(after) != event {
			continue
		}
		attempts, _ := wtobFxInt(after["attempt_count"])
		switch {
		case after["published_at"] != nil:
			return fmt.Errorf("B's event %s is published while its intent of %s retries", event, key)
		case tries > 0 && (wtobFxText(after["publish_error"]) == "" || after["next_attempt_at"] == nil || attempts < 1):
			return fmt.Errorf("B's event %s holds publish_error %s, attempt_count %s and next_attempt_at %s, where its intent's retry backs it off", event,
				wtobFxShownJSON(after["publish_error"]), wtobFxShownJSON(after["attempt_count"]), wtobFxShownJSON(after["next_attempt_at"]))
		}
		out.Paths = append(out.Paths, wtobFxPath("WB-83", "table:events[*].after", func(left, right any) (any, any, bool, error) {
			l, _ := left.(map[string]any)
			r, _ := right.(map[string]any)
			if l == nil || r == nil || wtobFxEventID(r) != event {
				return left, right, false, nil
			}
			rOut := maps.Clone(r)
			for _, column := range wtobWB83Publish {
				rOut[column] = l[column]
			}
			return left, rOut, false, nil
		}))
	}
	return nil
}

func wtobWB83Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// ---- WB-90: B writes no API held-delivery warning and serves no held-send gauges ----

// wtobWB90HeldWarning is the WARN W's API mention sender logs for a send it holds behind an earlier
// event of the comment's owner (warnHeld, api/comment_mention_held.go:20-25 at W); B has no site of
// it.
const wtobWB90HeldWarning = "dispatch: a comment mention's send waits behind an earlier event of its owner"

// wtobWB90Gauges are W's two gauges of those held sends, each with no label (registerHeldGauges,
// api/comment_mention_held.go:76-90 at W), which B does not register.
var wtobWB90Gauges = []string{"envoy_dispatch_mention_sends_held", "envoy_dispatch_mention_send_held_oldest_seconds"}

func wtobWB90Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

// wtobWB90Comments is the id of each record W's answers of the observation created, the case's own
// comment among them.
func wtobWB90Comments(c *identifierWToBObservationCase) map[string]bool {
	out := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(c.W.Answers)) {
		if obj, ok := identifierDecodedBody(c.W.Answers[name]).(map[string]any); ok {
			if id := wtobFxText(obj["id"]); id != "" {
				out[id] = true
			}
		}
	}
	return out
}

// wtobWB90Observation takes out of W's copy each line of W's API held-delivery warning, which must
// name the case's own comment, where B's stream holds none, and W's samples of the two held-send
// gauges, each once with no label at a whole number of 0 or more, where B's scrape holds neither.
// The outbox's own line and gauges stay compared.
func wtobWB90Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	comments := wtobWB90Comments(c)
	for _, stream := range sortedMapKeys(c.W.Logs, c.B.Logs) {
		if stream == wtobFxMetricsStream {
			continue
		}
		for i, line := range c.B.Logs[stream] {
			if wtobFxLine(line, "WARN", wtobWB90HeldWarning) {
				return fmt.Errorf("WB-90: log:%s line %d: B wrote the API held-delivery warning, which B has no site of", stream, i)
			}
		}
		var lines []int
		for i, line := range c.W.Logs[stream] {
			if !wtobFxLine(line, "WARN", wtobWB90HeldWarning) {
				continue
			}
			if comment := wtobFxText(line.Attrs["comment"]); !comments[comment] {
				return fmt.Errorf("WB-90: log:%s line %d: W's API held-delivery warning names comment %q, no comment of the case's", stream, i, comment)
			}
			lines = append(lines, i)
		}
		if len(lines) > 0 {
			out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-90", Source: "W's API held-delivery warning", Side: 0, Stream: stream, Lines: lines})
		}
	}
	w, b := c.W.Logs[wtobFxMetricsStream], c.B.Logs[wtobFxMetricsStream]
	if len(w) != 1 || len(b) != 1 {
		return nil
	}
	gauge := func(series string) (string, bool) {
		name := wtobFxMetricSampleOf(series, nil).name
		return name, slices.Contains(wtobWB90Gauges, name)
	}
	for _, series := range slices.Sorted(maps.Keys(b[0].Attrs)) {
		if name, held := gauge(series); held {
			return fmt.Errorf("WB-90: log:%s: B's scrape holds %s, a series of %s, which B does not register", wtobFxMetricsStream, series, name)
		}
	}
	var taken []string
	for _, series := range slices.Sorted(maps.Keys(w[0].Attrs)) {
		name, held := gauge(series)
		if !held {
			continue
		}
		if series != name {
			return fmt.Errorf("WB-90: log:%s: W's %s carries a label, where %s has none", wtobFxMetricsStream, series, name)
		}
		value, err := strconv.ParseFloat(wtobFxText(w[0].Attrs[series]), 64)
		if err != nil || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) || value != math.Trunc(value) {
			return fmt.Errorf("WB-90: log:%s: W's %s is %s, no whole number of 0 or more", wtobFxMetricsStream, series, wtobFxShownJSON(w[0].Attrs[series]))
		}
		taken = append(taken, series)
	}
	if len(taken) == 0 {
		return nil
	}
	if len(taken) != len(wtobWB90Gauges) {
		return fmt.Errorf("WB-90: log:%s: W's scrape holds %v, where W registers both of %v", wtobFxMetricsStream, taken, wtobWB90Gauges)
	}
	out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-90", Source: "W's held-send gauges", Side: 0, Stream: wtobFxMetricsStream, Lines: []int{0}, Attrs: taken})
	return nil
}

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

var wtobWB80RelayColumns = []string{"claimed_at", "first_tried_at", "attempt_count", "last_error", "next_attempt_at", "state", "settled_at", "receipt_event_id"}

var wtobWB80Receipts = map[string]string{"comment": "comment.delivery", "message": "message.delivery", "broadcast": "message.delivery"}

var wtobWB80Retries = []identifierWToBRouteKey{
	{http.MethodPost, "/api/v1/comments/{id}/deliveries"}, {http.MethodPost, "/api/v2/comments/{id}/deliveries"},
	{http.MethodPost, "/api/v1/messages/{id}/deliveries"}, {http.MethodPost, "/api/v2/messages/{id}/deliveries"},
}

const wtobWB80IntentPrefix = "intent:"

func wtobWB80Settled(attempt string) string {
	switch attempt {
	case "sent", "queued", "kept", "refused":
		return attempt
	}
	return "failed"
}

func wtobWB80Addressee(target string) string {
	if role, ok := strings.CutPrefix(target, "role:"); ok {
		return role
	}
	return strings.TrimPrefix(target, "session:")
}

func wtobWB80Same(a, b any) bool {
	return (a == nil) == (b == nil) && wtobFxText(a) == wtobFxText(b)
}

func wtobWB80Holds(image, match map[string]any) bool {
	for column, value := range match {
		if !wtobWB80Same(image[column], value) {
			return false
		}
	}
	return true
}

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

func wtobFxAnys(texts []string) []any {
	out := make([]any, len(texts))
	for i, s := range texts {
		out[i] = s
	}
	return out
}

func wtobWB80Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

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

func wtobWB82Session(target string) any {
	if id, ok := strings.CutPrefix(target, "session:"); ok && id != "" {
		return id
	}
	return nil
}

type wtobWB82Comment struct {
	targets  []string
	attempts map[string]map[string]any
	pins     map[string]bool
}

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

func wtobWB82Stored(stored map[string]any, raw []byte) map[string]any {
	out := maps.Clone(stored)
	out["raw"] = identifierRawJSONBytes(raw)
	out["json"], _ = decodeStrictJSON(raw)
	return out
}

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

var wtobWB83Answered = append([]identifierWToBRouteKey{
	{http.MethodPost, "/api/v1/issues/{key}/messages"}, {http.MethodPost, "/api/v2/issues/{key}/messages"},
	{http.MethodPost, "/api/v1/agents/{session_id}/messages"}, {http.MethodPost, "/api/v2/agents/{session_id}/messages"},
}, wtobWB80Retries...)

var wtobWB83SendPaths = []string{"/v1/messages/send", "/v1/messages/publish"}

var wtobWB83Publish = []string{"published_at", "publish_error", "attempt_count", "next_attempt_at"}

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
		if err := wtobWB83Relayed(w, b, intent, out); err != nil {
			return fmt.Errorf("WB-83: %w", err)
		}
	}
	return nil
}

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

func wtobWB83Relayed(w, b *identifierRequestEffectDelta, intent map[string]any, out *identifierWToBRules) error {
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
	retries, _ := wtobFxInt(intent["attempt_count"])
	switch {
	case len(bSends) == 0:
		return fmt.Errorf("B's window made no send of %s", key)
	case retries != int64(len(bSends))-1:
		return fmt.Errorf("B's delivery intent of %s holds attempt_count %d, where B's window made %d sends of it", key, retries, len(bSends))
	case (retries == 0) != (intent["last_error"] == nil):
		return fmt.Errorf("B's delivery intent of %s holds last_error %s after %d retries", key, wtobFxShownJSON(intent["last_error"]), retries)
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
		case retries > 0 && (wtobFxText(after["publish_error"]) == "" || after["next_attempt_at"] == nil || attempts < 1):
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

const wtobWB90HeldWarning = "dispatch: a comment mention's send waits behind an earlier event of its owner"

var wtobWB90Gauges = []string{"envoy_dispatch_mention_sends_held", "envoy_dispatch_mention_send_held_oldest_seconds"}

func wtobWB90Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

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

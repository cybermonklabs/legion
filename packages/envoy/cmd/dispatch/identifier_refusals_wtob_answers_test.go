package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The answer-level entries of the W-to-B compatibility list: one Answer and one Observation
// builder per entry, in the list's order, each holding every clause of its entry. The positive
// value contract and the shared rule pieces come first.

var (
	wtobVaryLines        = []string{"Accept-Encoding", "Dispatch-Trees"}
	wtobVaryMerged       = []string{"Accept-Encoding, Dispatch-Trees"}
	wtobVaryMergedPrefer = []string{"Accept-Encoding, Dispatch-Trees, Prefer"}
	wtobReplayedLine     = []string{"?1"}
	wtobJSONLine         = []string{"application/json"}
)

const (
	wtobPrivateRecipients = "successor value write recipients"
	wtobScopeText         = "this request's credential does not hold the person scope, which this route requires"
	wtobScopeChallenge    = `Bearer error="insufficient_scope", scope="person"`
	wtobLinkV1Index       = `</api/v2>; rel="successor-version"`
	wtobLinkV2ServiceDesc = `</api/v2/openapi>; rel="service-desc"`
	wtobDeprecation       = "@1795824000"
	wtobUnknownMember     = `,"write_recipients":{"known":false,"items":[],"event_ids":[]}`
)

func wtobRule(id string) identifierCompatibilityRule {
	return identifierCompatibilityRule{ID: id, Version: wToBCompatibilityListVersion, HeaderChecks: map[string]identifierCompatHeaderCheck{}}
}

func wtobUnknownAudience() expectedWriteRecipients {
	return expectedWriteRecipients{Known: false, Items: []expectedRecipientItem{}, EventIDs: []int64{}}
}

// wtobHeader holds header to exact field lines on each side, W first; a nil side must lack it.
func wtobHeader(id, header string, w, b []string) identifierCompatHeaderCheck {
	return func(lVals []string, lPresent bool, rVals []string, rPresent bool, res *identifierComparisonResult) bool {
		if !wtobLinesHold(lVals, lPresent, w) || !wtobLinesHold(rVals, rPresent, b) {
			res.Differences = append(res.Differences, fmt.Sprintf("compat rule %s header:%s must be %s on W and %s on B: left=%q(%t) right=%q(%t)",
				id, header, wtobLinesText(w), wtobLinesText(b), lVals, lPresent, rVals, rPresent))
			return true
		}
		if lPresent != rPresent || !slices.Equal(lVals, rVals) {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "header:" + header, Kind: "compat", Source: id})
		}
		return true
	}
}

func wtobLinesHold(vals []string, present bool, want []string) bool {
	if want == nil {
		return !present
	}
	return present && slices.Equal(vals, want)
}

func wtobLinesText(want []string) string {
	if want == nil {
		return "absent"
	}
	return fmt.Sprintf("%q", want)
}

// wtobLengthAdded is a Content-Length B sends where W sends none; each side's value is held to its
// own body by verifyContentLength.
func wtobLengthAdded(id string) identifierCompatHeaderCheck {
	return func(lVals []string, lPresent bool, rVals []string, rPresent bool, res *identifierComparisonResult) bool {
		if lPresent || !rPresent || len(rVals) != 1 {
			res.Differences = append(res.Differences, fmt.Sprintf("compat rule %s header:Content-Length must be absent on W and one value on B: left=%q(%t) right=%q(%t)", id, lVals, lPresent, rVals, rPresent))
			return true
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "header:Content-Length", Kind: "compat", Source: id})
		return true
	}
}

func wtobObject(body []byte) (map[string]any, bool) {
	v, err := decodeStrictJSON(body)
	obj, ok := v.(map[string]any)
	return obj, err == nil && ok
}

func wtobWithout(m map[string]any, drop ...string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if !slices.Contains(drop, k) {
			out[k] = v
		}
	}
	return out
}

// wtobMember is one top-level member of a JSON object's bytes: raw[from:end] is the member with
// the comma before it, so cutting that range keeps every other byte.
type wtobMember struct {
	name      string
	from, end int
	value     json.RawMessage
}

func wtobMembers(raw []byte) ([]wtobMember, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("not a JSON object")
	}
	var out []wtobMember
	for dec.More() {
		from := int(dec.InputOffset())
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, fmt.Errorf("object key %v is no string", keyTok)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		out = append(out, wtobMember{name: key, from: from, end: int(dec.InputOffset()), value: value})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return out, nil
}

func wtobHasLF(body []byte) bool { return bytes.HasSuffix(body, []byte{'\n'}) }

// wtobFinalRecipientsWire holds both object answers to a trailing LF and B's write_recipients to its
// final top-level member.
func wtobFinalRecipientsWire(id string) func(left, right identifierObservedAnswer, res *identifierComparisonResult) error {
	return func(left, right identifierObservedAnswer, _ *identifierComparisonResult) error {
		if !wtobHasLF(left.Body) || !wtobHasLF(right.Body) {
			return fmt.Errorf("%s: both object answers must end with LF", id)
		}
		members, err := wtobMembers(right.Body)
		if err != nil {
			return fmt.Errorf("%s: read B's members: %w", id, err)
		}
		if len(members) == 0 || members[len(members)-1].name != "write_recipients" {
			return fmt.Errorf("%s: write_recipients must be B's final top-level member", id)
		}
		return nil
	}
}

// wtobUnwrapRecipients checks that W's object lacks write_recipients and B's carries want there,
// and hands both objects on without it.
func wtobUnwrapRecipients(id string, want expectedWriteRecipients, statusChange bool) func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
	return func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if left == nil && right == nil {
			return nil, nil, true, nil
		}
		lObj, lOK := left.(map[string]any)
		rObj, rOK := right.(map[string]any)
		if !lOK || !rOK {
			return nil, nil, false, fmt.Errorf("%s requires JSON objects on W and B, got left=%T right=%T", id, left, right)
		}
		if _, has := lObj["write_recipients"]; has {
			return nil, nil, false, fmt.Errorf("%s requires W's object to omit write_recipients", id)
		}
		got, has := rObj["write_recipients"]
		if !has {
			return nil, nil, false, fmt.Errorf("%s requires B's object to carry write_recipients", id)
		}
		if statusChange {
			_, issue := lObj["issue"]
			_, changed := lObj["changed"]
			if !issue || !changed {
				return nil, nil, false, fmt.Errorf("%s requires W's status-change object {issue, changed}", id)
			}
		}
		if err := validateWriteRecipients(got, want, cfg.IDBinder); err != nil {
			return nil, nil, false, fmt.Errorf("%s positive contract at $.write_recipients: %w", id, err)
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$.write_recipients", Kind: "compat", Source: id})
		return lObj, wtobWithout(rObj, "write_recipients"), false, nil
	}
}

// wtobUnwrapEnvelope checks B's {"value", "write_recipients"} envelope against W's 204 (left nil)
// or bare array, and hands on W's array and B's value.
func wtobUnwrapEnvelope(id string, want expectedWriteRecipients) func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
	return func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		rObj, ok := right.(map[string]any)
		if !ok {
			return nil, nil, false, fmt.Errorf("%s requires B's envelope object, got %T", id, right)
		}
		value, hasValue := rObj["value"]
		got, hasRecipients := rObj["write_recipients"]
		if len(rObj) != 2 || !hasValue || !hasRecipients {
			return nil, nil, false, fmt.Errorf("%s requires B's envelope to be exactly value and write_recipients", id)
		}
		if err := validateWriteRecipients(got, want, cfg.IDBinder); err != nil {
			return nil, nil, false, fmt.Errorf("%s positive contract at $.write_recipients: %w", id, err)
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$.write_recipients", Kind: "compat", Source: id})
		if left == nil {
			if value != nil {
				return nil, nil, false, fmt.Errorf("%s requires value null for W's 204, got %T", id, value)
			}
			return nil, nil, true, nil
		}
		if _, ok := left.([]any); !ok {
			return nil, nil, false, fmt.Errorf("%s requires W's bare array, got %T", id, left)
		}
		if _, ok := value.([]any); !ok {
			return nil, nil, false, fmt.Errorf("%s requires B's value to be the array, got %T", id, value)
		}
		return left, value, false, nil
	}
}

// wtobBareWire holds W's and B's 204 or bare array answer to the same status and shape: no body
// on a 204, an array with its trailing LF otherwise.
func wtobBareWire(id string) func(left, right identifierObservedAnswer, res *identifierComparisonResult) error {
	return func(left, right identifierObservedAnswer, _ *identifierComparisonResult) error {
		if left.Status != right.Status {
			return fmt.Errorf("%s requires W's status, got left=%d right=%d", id, left.Status, right.Status)
		}
		if left.Status == http.StatusNoContent {
			if len(left.Body) != 0 || len(right.Body) != 0 {
				return fmt.Errorf("%s requires both 204 answers to be empty", id)
			}
			return nil
		}
		if !wtobHasLF(left.Body) || !wtobHasLF(right.Body) {
			return fmt.Errorf("%s requires both arrays to end with LF", id)
		}
		if v, err := decodeStrictJSON(left.Body); err != nil {
			return err
		} else if _, ok := v.([]any); !ok {
			return fmt.Errorf("%s requires W's bare JSON array, got %T", id, v)
		}
		return nil
	}
}

// wtobEnvelopeWire holds B's preferred answer to 200 and a trailing LF against W's 204 or array.
func wtobEnvelopeWire(id string) func(left, right identifierObservedAnswer, res *identifierComparisonResult) error {
	return func(left, right identifierObservedAnswer, _ *identifierComparisonResult) error {
		if right.Status != http.StatusOK || left.Status != http.StatusNoContent && left.Status != http.StatusOK {
			return fmt.Errorf("%s requires W 204 or 200 and B 200, got left=%d right=%d", id, left.Status, right.Status)
		}
		if !wtobHasLF(right.Body) {
			return fmt.Errorf("%s requires B's envelope to end with LF", id)
		}
		if left.Status == http.StatusNoContent && len(left.Body) != 0 {
			return fmt.Errorf("%s requires W's 204 to be empty", id)
		}
		if left.Status == http.StatusOK && !wtobHasLF(left.Body) {
			return fmt.Errorf("%s requires W's array to end with LF", id)
		}
		return nil
	}
}

// wtobEnvelopeRule is B's preferred 204 or array answer, the envelope of WB-3, WB-4c and WB-4d.
func wtobEnvelopeRule(id string, noContent bool, want expectedWriteRecipients) identifierCompatibilityRule {
	rule := wtobRule(id)
	rule.AllowCanonicalEnvelope = true
	rule.WireCheck = wtobEnvelopeWire(id)
	rule.UnwrapBody = wtobUnwrapEnvelope(id, want)
	rule.HeaderChecks["Vary"] = wtobHeader(id, "Vary", wtobVaryLines, wtobVaryMergedPrefer)
	rule.HeaderChecks["Preference-Applied"] = wtobHeader(id, "Preference-Applied", nil, []string{wbRecipientPreference})
	rule.HeaderChecks[wbCanonicalWriteHeader] = wtobHeader(id, wbCanonicalWriteHeader, nil, nil)
	rule.HeaderChecks[wtobPrivateRecipients] = wtobHeader(id, wtobPrivateRecipients, nil, nil)
	if noContent {
		rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: http.StatusNoContent, RightStatus: http.StatusOK}
		rule.HeaderChecks["Content-Type"] = wtobHeader(id, "Content-Type", nil, wtobJSONLine)
		rule.HeaderChecks["Content-Length"] = wtobLengthAdded(id)
	} else {
		rule.HeaderChecks["Content-Type"] = wtobHeader(id, "Content-Type", wtobJSONLine, wtobJSONLine)
	}
	return rule
}

// wtobPlainBareRule is B's unpreferred 204 or array answer: W's status, body and Content-Type, and
// Vary as one merged line with Prefer.
func wtobPlainBareRule(id string, noContent bool) identifierCompatibilityRule {
	rule := wtobRule(id)
	rule.WireCheck = wtobBareWire(id)
	rule.HeaderChecks["Vary"] = wtobHeader(id, "Vary", wtobVaryLines, wtobVaryMergedPrefer)
	rule.HeaderChecks["Preference-Applied"] = wtobHeader(id, "Preference-Applied", nil, nil)
	rule.HeaderChecks[wbCanonicalWriteHeader] = wtobHeader(id, wbCanonicalWriteHeader, nil, nil)
	rule.HeaderChecks[wtobPrivateRecipients] = wtobHeader(id, wtobPrivateRecipients, nil, nil)
	if noContent {
		rule.HeaderChecks["Content-Type"] = wtobHeader(id, "Content-Type", nil, nil)
	} else {
		rule.HeaderChecks["Content-Type"] = wtobHeader(id, "Content-Type", wtobJSONLine, wtobJSONLine)
	}
	return rule
}

func wtobFixtureRecipients(c *identifierWToBCase) (expectedWriteRecipients, bool) {
	if want, ok := c.Fixture.AnswerRecipients[c.Answer]; ok && c.Answer != "" {
		return want, true
	}
	if c.Fixture.Recipients != nil {
		return *c.Fixture.Recipients, true
	}
	return expectedWriteRecipients{}, false
}

// wtobPathSegment is the decoded segment of the request's path fromEnd segments before its last.
func wtobPathSegment(c *identifierWToBCase, fromEnd int) string {
	segments := strings.Split(c.Request.Path, "/")
	at := len(segments) - 1 - fromEnd
	if at < 0 {
		return ""
	}
	decoded, err := url.PathUnescape(segments[at])
	if err != nil {
		return segments[at]
	}
	return decoded
}

func wtobV1(c *identifierWToBCase) bool { return strings.HasPrefix(c.Request.Path, "/api/v1/") }

// wtobBodyActor is the request body's actor, where the body names one.
func wtobBodyActor(c *identifierWToBCase) (kind, id string, ok bool) {
	body, isObj := wtobObject(c.Request.Body)
	if !isObj {
		return "", "", false
	}
	actor, isActor := body["actor"].(map[string]any)
	if !isActor {
		return "", "", false
	}
	kind, _ = actor["kind"].(string)
	id, ok = actor["id"].(string)
	return kind, id, ok
}

// wtobActorEmpty reports whether the body's actor id is empty after trimming, which is the one
// actor id B refuses as ACTOR_KIND (api/server.go:1987-1989).
func wtobActorEmpty(c *identifierWToBCase) bool {
	_, id, ok := wtobBodyActor(c)
	return ok && strings.TrimSpace(id) == ""
}

// wtobV1Successor is the /api/v1 Link a new route's answer names: its own /api/v2 successor.
func wtobV1Successor(c *identifierWToBCase) string {
	return "</api/v2" + strings.TrimPrefix(c.Request.Path, "/api/v1") + `>; rel="successor-version"`
}

// wtobKeyRow is the request_keys row a side's window wrote for the case's key, by its row key.
func wtobKeyRow(d *identifierRequestEffectDelta, key string) (string, map[string]any, bool) {
	if d == nil || key == "" {
		return "", nil, false
	}
	for _, row := range d.Tables["request_keys"] {
		after, _ := row.Columns["after"].(map[string]any)
		if after == nil {
			continue
		}
		if stored, _ := after["idempotency_key"].(string); stored == key || slices.Contains(strings.Split(row.Key, ","), "idempotency_key="+key) {
			return row.Key, after, true
		}
	}
	return "", nil, false
}

// wtobKeyRows is the request_keys row each side wrote for the case's key, named by W's row key as
// the comparison names a pair; ok only where both sides wrote one.
func wtobKeyRows(c *identifierWToBCase) (key string, w, b map[string]any, ok bool) {
	wKey, w, wOK := wtobKeyRow(c.W.RequestEffects, c.Request.IdempotencyKey)
	_, b, bOK := wtobKeyRow(c.B.RequestEffects, c.Request.IdempotencyKey)
	return wKey, w, b, wOK && bOK
}

func wtobKeyPath(key, column string) string {
	return r4TableLocation("request_keys", key, "after."+column).canonicalPath()
}

// wtobStoredRecipientsRule is a stored object answer that carries want as its final
// write_recipients member where W's does not: as decoded JSON, and as bytes with that member cut.
func wtobStoredRecipientsRule(id, at string, want expectedWriteRecipients, statusChange bool) identifierWToBPathRule {
	unwrap := wtobUnwrapRecipients(id, want, statusChange)
	rule := wtobRule(id)
	rule.UnwrapBody = func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		lStored, lOK := left.(map[string]any)
		rStored, rOK := right.(map[string]any)
		if !lOK || !rOK {
			return nil, nil, false, fmt.Errorf("%s stored answers must be decoded on both sides, got left=%T right=%T", id, left, right)
		}
		lJSON, rJSON, _, err := unwrap(lStored["json"], rStored["json"], cfg, res)
		if err != nil {
			return nil, nil, false, err
		}
		raw, isRaw := rStored["raw"].(identifierRawJSONBytes)
		if !isRaw {
			return nil, nil, false, fmt.Errorf("%s requires B's stored answer as JSON bytes", id)
		}
		cut, err := identifierCutFinalMember(raw, "write_recipients")
		if err != nil {
			return nil, nil, false, fmt.Errorf("%s stored answer: %w", id, err)
		}
		newLeft, newRight := maps.Clone(lStored), maps.Clone(rStored)
		newLeft["json"] = lJSON
		newRight["json"], newRight["raw"] = rJSON, identifierRawJSONBytes(cut)
		return newLeft, newRight, false, nil
	}
	return identifierWToBPathRule{At: at, Rule: rule}
}

// wtobLines is a stored header's field lines.
func wtobLines(v any) ([]string, bool) {
	values, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		s, ok := value.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// wtobStoredHeaders checks that W's stored headers lack each named header and B's hold exactly its
// lines, and hands on B's without them.
func wtobStoredHeaders(id string, left, right any, want map[string][]string, res *identifierComparisonResult, at string) (any, any, error) {
	wHeaders, wOK := left.(map[string]any)
	bHeaders, bOK := right.(map[string]any)
	if left != nil && !wOK || !bOK {
		return nil, nil, fmt.Errorf("%s requires stored header objects, got left=%T right=%T", id, left, right)
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if _, has := wHeaders[name]; has {
			return nil, nil, fmt.Errorf("%s: W's stored headers must lack %s", id, name)
		}
		got, ok := wtobLines(bHeaders[name])
		if want[name] == nil {
			if _, has := bHeaders[name]; has {
				return nil, nil, fmt.Errorf("%s: B's stored headers must lack %s", id, name)
			}
			continue
		}
		if !ok || !slices.Equal(got, want[name]) {
			return nil, nil, fmt.Errorf("%s: B's stored %s is %q, want %q", id, name, got, want[name])
		}
	}
	res.Bindings = append(res.Bindings, identifierBindingRecord{Path: at, Kind: "compat", Source: id})
	return left, wtobWithout(bHeaders, slices.Collect(maps.Keys(want))...), nil
}

type wtobEvent struct {
	id           int64
	kind         string
	payload      map[string]any
	destinations []string
}

// wtobAppendedEvents is each events row a window appended, in id order.
func wtobAppendedEvents(d *identifierRequestEffectDelta) ([]wtobEvent, error) {
	var events []wtobEvent
	for _, row := range d.Tables["events"] {
		after, _ := row.Columns["after"].(map[string]any)
		if row.Columns["operation"] != "added" || after == nil {
			continue
		}
		number, ok := after["id"].(json.Number)
		if !ok {
			return nil, fmt.Errorf("events row %s has no numeric id", row.Key)
		}
		id, err := number.Int64()
		if err != nil {
			return nil, err
		}
		ev := wtobEvent{id: id}
		ev.kind, _ = after["type"].(string)
		ev.payload, _ = after["payload"].(map[string]any)
		ev.destinations, _ = wtobLines(after["published_destinations"])
		events = append(events, ev)
	}
	slices.SortFunc(events, func(a, b wtobEvent) int { return cmp.Compare(a.id, b.id) })
	return events, nil
}

func wtobAddedRows(d *identifierRequestEffectDelta, table string) []map[string]any {
	var rows []map[string]any
	for _, row := range d.Tables[table] {
		if after, ok := row.Columns["after"].(map[string]any); ok {
			rows = append(rows, after)
		}
	}
	return rows
}

// wtobInboxEvent reports whether one of B's three person-inbox reads covers ev: a thread's
// replier (api/write_recipients.go:600-635), a session's direct thread author for a message
// created or answered (:642-657), or an ask's asked-of person (:408-427).
func wtobInboxEvent(ev wtobEvent) bool {
	switch ev.kind {
	case "comment.created", "comment.answered", "ask.answered", "message.created", "message.answered":
		return true
	}
	if strings.HasPrefix(ev.kind, "ask.") {
		return true
	}
	askID, _ := ev.payload["ask_id"].(string)
	return askID != ""
}

// wtobUnknownAudienceRoute reports whether the case's route marks a fresh write's audience unknown
// (partialWriteRecipients): an agent interrupt (api/agent_interrupts.go:157-160) or an ask rewrite
// (api/ask_rewrite.go:192-203).
func wtobUnknownAudienceRoute(c *identifierWToBCase) bool {
	return identifierWToBRoute(c, http.MethodPost, "/api/v2/agents/{session_id}/interrupts", "/api/v2/asks/{id}/rewrites")
}

// wtobOnRoutes reports whether the case's request is on one of routes, by method and pattern.
func wtobOnRoutes(c *identifierWToBCase, routes []identifierWToBRouteKey) bool {
	return slices.Contains(routes, identifierWToBRouteKey{Method: c.Request.Method, Pattern: c.Request.Pattern})
}

// wtobContractWant is the write_recipients value of the positive value contract for B's write
// answer, never read from that answer: the case's fixture recipients where the fixture fixes them,
// otherwise the rows B stored for the write, in the order writeRecipients adds items
// (api/write_recipients.go:265-293): per event, its routed sessions (the agent subjects of its
// published_destinations, outbox/write_recipients.go:102), its recorded attempts, then its person
// inbox. It names the captured pattern the value is. extended admits the routed-session,
// person-inbox, attempted-session and fresh unknown-audience patterns, which extend only WB-1,
// WB-6f and the private recipients header of a kept 204 that W refused.
func wtobContractWant(c *identifierWToBCase, extended bool) (expectedWriteRecipients, string, error) {
	if want, ok := wtobFixtureRecipients(c); ok {
		pattern, err := wtobContractPattern(c, want, extended)
		return want, pattern, err
	}
	want := expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{}}
	d := c.B.RequestEffects
	if !identifierRequestEffectsObserved(d) {
		return want, "", errors.New("B's request effects were not observed")
	}
	events, err := wtobAppendedEvents(d)
	if err != nil {
		return want, "", err
	}
	messageTargets := map[string]string{}
	for _, m := range wtobAddedRows(d, "messages") {
		id, _ := m["id"].(string)
		target, _ := m["target"].(string)
		messageTargets[id] = target
	}
	add := func(item expectedRecipientItem) {
		for _, attempt := range item.Attempts {
			if item.Kind == "role" && attempt.SessionID == nil && !attempt.Kept {
				want.Known = false
			}
		}
		for i := range want.Items {
			if want.Items[i].Kind != item.Kind || want.Items[i].ID != item.ID {
				continue
			}
			for _, attempt := range item.Attempts {
				if !slices.ContainsFunc(want.Items[i].Attempts, func(a expectedRecipientAttempt) bool {
					return a.ItemID == attempt.ItemID && a.Target == attempt.Target && a.Attempt == attempt.Attempt
				}) {
					want.Items[i].Attempts = append(want.Items[i].Attempts, attempt)
				}
			}
			return
		}
		want.Items = append(want.Items, item)
	}
	attemptOf := func(row map[string]any, itemID, target string) (expectedRecipientItem, bool) {
		number, ok := row["attempt"].(json.Number)
		if !ok {
			return expectedRecipientItem{}, false
		}
		n, err := number.Int64()
		if err != nil {
			return expectedRecipientItem{}, false
		}
		attempt := expectedRecipientAttempt{ItemID: itemID, Target: target, Attempt: n}
		attempt.State, _ = row["state"].(string)
		attempt.Delivery, _ = row["delivery"].(string)
		attempt.Kept = attempt.State == "queued"
		if session, _ := row["session_id"].(string); session != "" {
			attempt.SessionID = &session
		}
		item := expectedRecipientItem{Kind: "session", ID: strings.TrimPrefix(target, "session:"), State: "attempted", Attempts: []expectedRecipientAttempt{attempt}}
		if role, isRole := strings.CutPrefix(target, "role:"); isRole {
			item.Kind, item.ID, item.SessionID = "role", role, attempt.SessionID
		}
		return item, true
	}
	for _, ev := range events {
		want.EventIDs = append(want.EventIDs, ev.id)
		for _, subject := range ev.destinations {
			if session, ok := strings.CutPrefix(subject, contracts.AgentTopicPrefix); ok {
				add(expectedRecipientItem{Kind: "session", ID: session, State: "routed"})
			}
		}
		id, _ := ev.payload["id"].(string)
		switch {
		case ev.kind == "comment.created" && id != "" || ev.kind == "comment.delivery":
			commentID := id
			if ev.kind == "comment.delivery" {
				commentID, _ = ev.payload["comment_id"].(string)
			}
			found := false
			for _, row := range wtobAddedRows(d, "comment_deliveries") {
				if row["comment_id"] != commentID {
					continue
				}
				target, _ := row["target"].(string)
				if item, ok := attemptOf(row, commentID, target); ok {
					found = true
					add(item)
				}
			}
			if !found && ev.kind == "comment.delivery" {
				return want, "", fmt.Errorf("event %d names a comment delivery no stored row holds", ev.id)
			}
		case ev.kind == "message.created" && id != "" || ev.kind == "message.delivery":
			messageID, attemptFilter := id, int64(0)
			if ev.kind == "message.delivery" {
				messageID, _ = ev.payload["message_id"].(string)
				if n, ok := ev.payload["attempt"].(json.Number); ok {
					attemptFilter, _ = n.Int64()
				}
			}
			target, known := messageTargets[messageID]
			found := false
			for _, row := range wtobAddedRows(d, "message_deliveries") {
				if row["message_id"] != messageID {
					continue
				}
				item, ok := attemptOf(row, messageID, target)
				if !ok || attemptFilter != 0 && item.Attempts[0].Attempt != attemptFilter {
					continue
				}
				found = true
				add(item)
			}
			if !known || !found && ev.kind == "message.delivery" {
				return want, "", fmt.Errorf("event %d names a message delivery no stored row holds", ev.id)
			}
		}
		if login, ok := c.Fixture.InboxPerson[ev.id]; ok {
			if !wtobInboxEvent(ev) {
				return want, "", fmt.Errorf("the fixture names a person inbox for event %d of type %s, which none of B's three inbox reads covers", ev.id, ev.kind)
			}
			add(expectedRecipientItem{Kind: "person", ID: login, State: "inbox"})
		}
	}
	if wtobUnknownAudienceRoute(c) {
		want.Known = false
	}
	pattern, err := wtobContractPattern(c, want, extended)
	return want, pattern, err
}

func wtobRoutedItem(item expectedRecipientItem) bool {
	return item.Kind == "session" && item.State == "routed" && item.SessionID == nil && len(item.Attempts) == 0
}

func wtobPersonItem(item expectedRecipientItem) bool {
	return item.Kind == "person" && item.State == "inbox" && item.SessionID == nil && len(item.Attempts) == 0
}

// wtobAttemptedItem is the attempted-session pattern: one attempt read from the delivery row, kept
// exactly when queued, as captured on agent messages (queued, steer) and broadcasts (pending,
// steer, aside or btw), attempt 1 or 2.
func wtobAttemptedItem(item expectedRecipientItem) bool {
	if item.Kind != "session" || item.State != "attempted" || item.SessionID != nil || len(item.Attempts) != 1 {
		return false
	}
	a := item.Attempts[0]
	if a.ItemID == "" || a.Target != "session:"+item.ID || a.SessionID != nil && *a.SessionID != item.ID || a.Attempt < 1 || a.Attempt > 2 {
		return false
	}
	switch {
	case a.State == "queued" && a.Kept && a.Delivery == "steer":
		return true
	case a.State == "pending" && !a.Kept && slices.Contains([]string{"steer", "aside", "btw"}, a.Delivery):
		return true
	}
	return false
}

func wtobDirectMessage(want expectedWriteRecipients) bool {
	if len(want.Items) != 1 || len(want.EventIDs) != 2 {
		return false
	}
	item := want.Items[0]
	if item.Kind != "session" || item.State != "attempted" || item.SessionID != nil || len(item.Attempts) != 1 {
		return false
	}
	a := item.Attempts[0]
	return a.ItemID != "" && a.Target == "session:"+item.ID && a.SessionID != nil && *a.SessionID == item.ID &&
		a.State == "sent" && !a.Kept && a.Attempt == 1 && a.Delivery == "steer"
}

// wtobContractPattern is the captured pattern of the positive value contract that want is, or an
// error: a value outside them does not pass because it fits the schema. Without extended only the
// empty audience, the known event, the subscriber and the direct message count.
func wtobContractPattern(c *identifierWToBCase, want expectedWriteRecipients, extended bool) (string, error) {
	items := want.Items
	if !want.Known {
		switch {
		case !extended || !wtobUnknownAudienceRoute(c):
			return "", errors.New("an unknown audience here is no pattern of the positive value contract")
		case identifierWToBRoute(c, http.MethodPost, "/api/v2/asks/{id}/rewrites") && len(want.EventIDs) != 1:
			return "", fmt.Errorf("an ask rewrite's unknown audience names its one ask.rewriting event, got %d events", len(want.EventIDs))
		case len(items) == 0 || len(items) == 1 && wtobPersonItem(items[0]):
			return "unknown audience on a fresh write", nil
		}
		return "", errors.New("an unknown audience on a fresh write holds no item or one person inbox")
	}
	switch {
	case len(items) == 0 && len(want.EventIDs) == 0:
		return "empty known audience", nil
	case len(items) == 0:
		return "known event, no recipient", nil
	case wtobDirectMessage(want):
		return "direct message", nil
	case len(items) == 1 && items[0].Kind == "session" && items[0].State == "subscribed" && items[0].SessionID == nil && len(items[0].Attempts) == 0 && len(want.EventIDs) > 0:
		return "subscriber", nil
	case !extended:
	case len(items) == 1 && wtobRoutedItem(items[0]):
		return "routed session", nil
	case len(items) == 1 && wtobPersonItem(items[0]):
		return "person inbox", nil
	case len(items) == 1 && wtobAttemptedItem(items[0]):
		return "attempted session", nil
	case len(items) == 2 && wtobRoutedItem(items[0]) && wtobPersonItem(items[1]):
		return "routed session and person inbox", nil
	}
	return "", errors.New("recipients match no captured pattern of the positive value contract")
}

// wtobContractRule is the object rule of an entry whose B answer carries want: B's final
// write_recipients member, with the captured pattern recorded beside the binding.
func wtobContractRule(id string, want expectedWriteRecipients, pattern string, statusChange bool) identifierCompatibilityRule {
	rule := wtobRule(id)
	rule.WireCheck = wtobFinalRecipientsWire(id)
	unwrap := wtobUnwrapRecipients(id, want, statusChange)
	rule.UnwrapBody = func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		newLeft, newRight, done, err := unwrap(left, right, cfg, res)
		if err == nil && pattern != "" && !done {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$.write_recipients", Kind: "compat-pattern", Source: id + " " + pattern})
		}
		return newLeft, newRight, done, err
	}
	return rule
}

const wtobOwnerTopicPrefix = "notifications.dispatch."

// wtobOwnerSubjects is each owner topic subject of the events ids name: an event the window
// appended gives those of its published_destinations, an earlier one those the case's fixture
// recorded for it; missing names each event neither holds.
func wtobOwnerSubjects(c *identifierWToBCase, ids []int64) (subjects []string, missing []int64) {
	appended := map[int64][]string{}
	if identifierRequestEffectsObserved(c.B.RequestEffects) {
		events, _ := wtobAppendedEvents(c.B.RequestEffects)
		for _, ev := range events {
			appended[ev.id] = ev.destinations
		}
	}
	for _, id := range ids {
		destinations, ok := appended[id]
		if !ok {
			destinations, ok = c.Fixture.EventSubjects[id]
		}
		if !ok {
			missing = append(missing, id)
			continue
		}
		for _, subject := range destinations {
			if strings.HasPrefix(subject, wtobOwnerTopicPrefix) {
				subjects = append(subjects, subject)
			}
		}
	}
	return subjects, missing
}

// wtobInterestReads takes out of B's listener log each GET /v1/interests/ of exactly one subject
// of subjects, one read per subject, and lowers listener_requests by the reads taken. A read of
// another subject, or a second read of one, stays a difference.
func wtobInterestReads(entry, source string, d *identifierRequestEffectDelta, subjects []string) (identifierWToBTakeOut, bool) {
	if d == nil {
		return identifierWToBTakeOut{}, false
	}
	taken := map[string]bool{}
	var calls []int
	for i, call := range d.Calls["listener"] {
		query, _ := call["query"].(map[string]any)
		values, _ := query["subject"].([]any)
		if call["method"] != http.MethodGet || call["escaped_path"] != "/v1/interests/" || len(query) != 1 || len(values) != 1 {
			continue
		}
		subject, _ := values[0].(string)
		if !slices.Contains(subjects, subject) || taken[subject] {
			continue
		}
		taken[subject] = true
		calls = append(calls, i)
	}
	if len(calls) == 0 {
		return identifierWToBTakeOut{}, false
	}
	return identifierWToBTakeOut{
		Entry: entry, Source: entry + ":" + source, Side: 1, Log: "listener", Calls: calls,
		Probes: map[string]int64{"listener_requests": int64(len(calls))},
	}, true
}

// wtobWriteReads adds the take-out of the interests reads B makes for the events its write
// appended: one per owner topic subject of each (api/write_recipients.go:269-278).
func wtobWriteReads(entry string, c *identifierWToBCase, want expectedWriteRecipients, out *identifierWToBRules) {
	subjects, _ := wtobOwnerSubjects(c, want.EventIDs)
	if takeOut, ok := wtobInterestReads(entry, "interests-read", c.B.RequestEffects, subjects); ok {
		out.TakeOuts = append(out.TakeOuts, takeOut)
	}
}

// wtobReplayReads adds the take-out of the interests reads a replay makes when it reads its
// stored audience again: one per owner topic subject of each event that audience names. Those
// events were appended in an earlier window, so their subjects come from the case's fixture.
func wtobReplayReads(entry string, c *identifierWToBCase, ids []int64, out *identifierWToBRules) error {
	subjects, missing := wtobOwnerSubjects(c, ids)
	takeOut, ok := wtobInterestReads(entry, "replay-interests-read", c.B.RequestEffects, subjects)
	if ok {
		out.TakeOuts = append(out.TakeOuts, takeOut)
	}
	if len(missing) > 0 && wtobMakesInterestReads(c.B.RequestEffects) {
		return fmt.Errorf("the replay's interests reads need the owner subjects of events %v (Fixture.EventSubjects)", missing)
	}
	return nil
}

func wtobMakesInterestReads(d *identifierRequestEffectDelta) bool {
	if d == nil {
		return false
	}
	return slices.ContainsFunc(d.Calls["listener"], func(call map[string]any) bool {
		return call["method"] == http.MethodGet && call["escaped_path"] == "/v1/interests/"
	})
}

// ---- WB-1: fresh successful object writes append write_recipients ----

func wtobWB1Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeObject || c.Origin != wtobReplayNone && c.Origin != wtobReplayFresh {
		return nil
	}
	wObj, wOK := wtobObject(c.W.Body)
	bObj, bOK := wtobObject(c.B.Body)
	if !wOK || !bOK {
		return nil
	}
	_, wHas := wObj["write_recipients"]
	_, bHas := bObj["write_recipients"]
	if wHas || !bHas {
		return nil
	}
	want, pattern, err := wtobContractWant(c, true)
	if err != nil {
		return fmt.Errorf("WB-1 positive contract: %w", err)
	}
	rule := wtobContractRule("WB-1", want, pattern, false)
	rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader("WB-1", "Idempotency-Replayed", nil, nil)
	rule.HeaderChecks["Preference-Applied"] = wtobHeader("WB-1", "Preference-Applied", nil, nil)
	out.Answer = append(out.Answer, rule)
	if key, _, b, ok := wtobKeyRows(c); ok && c.Origin == wtobReplayFresh && b["response"] != nil {
		out.Paths = append(out.Paths, wtobStoredRecipientsRule("WB-1", wtobKeyPath(key, "response"), want, false))
	}
	wtobWriteReads("WB-1", c, want, out)
	return nil
}

// wtobWB1Observation holds a stored answer an R4 case snapshots to the answer B sent for it: the
// stored write_recipients is the object settleRequestKey kept, the answer's own member, which the
// answer's WB-1 rule held to the positive value contract.
func wtobWB1Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	for _, table := range sortedMapKeys(c.W.Tables, c.B.Tables) {
		if table != "request_keys" && !strings.HasSuffix(table, "|request_keys") {
			continue
		}
		wRows, _ := indexR4TableRows(c.W.Tables[table])
		for _, bRow := range c.B.Tables[table] {
			wRow, ok := wRows[bRow.Key]
			if !ok {
				continue
			}
			wResponse, _ := wRow.Columns["response"].(map[string]any)
			bResponse, _ := bRow.Columns["response"].(map[string]any)
			if wResponse == nil || bResponse == nil {
				continue
			}
			_, wHas := wResponse["write_recipients"]
			_, bHas := bResponse["write_recipients"]
			if wHas || !bHas {
				continue
			}
			key := wtobRowIdempotencyKey(bRow.Key)
			answered, ok := wtobFreshAnswerRecipients(c, key)
			if !ok {
				return fmt.Errorf("WB-1: no fresh B answer under key row %s carries the write_recipients its stored answer holds", bRow.Key)
			}
			rule := wtobRule("WB-1")
			rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
				lObj, lOK := left.(map[string]any)
				rObj, rOK := right.(map[string]any)
				if !lOK || !rOK {
					return nil, nil, false, fmt.Errorf("WB-1 requires stored objects, got left=%T right=%T", left, right)
				}
				if _, has := lObj["write_recipients"]; has {
					return nil, nil, false, errors.New("WB-1 requires W's stored answer to omit write_recipients")
				}
				if !jsonEqualExact(rObj["write_recipients"], answered) {
					return nil, nil, false, errors.New("WB-1 requires B's stored write_recipients to be the member B answered")
				}
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "write_recipients", Kind: "compat", Source: "WB-1:stored"})
				return lObj, wtobWithout(rObj, "write_recipients"), false, nil
			}
			out.Paths = append(out.Paths, identifierWToBPathRule{At: r4TableLocation(table, bRow.Key, "response").canonicalPath(), Rule: rule})
		}
	}
	return nil
}

// wtobRowIdempotencyKey is the idempotency key an R4 request_keys row key names.
func wtobRowIdempotencyKey(rowKey string) string {
	for _, part := range strings.Split(rowKey, ",") {
		if key, ok := strings.CutPrefix(part, "idempotency_key="); ok {
			return key
		}
	}
	return ""
}

// wtobFreshAnswer is B's first answer an R4 case recorded under key: no replay header.
func wtobFreshAnswer(c *identifierWToBObservationCase, key string) (string, identifierObservedAnswer, bool) {
	for _, name := range slices.Sorted(maps.Keys(c.B.Answers)) {
		answer := c.B.Answers[name]
		if key != "" && answer.Sent != nil && answer.Sent.IdempotencyKey == key && answer.Header.Get("Idempotency-Replayed") == "" {
			return name, answer, true
		}
	}
	return "", identifierObservedAnswer{}, false
}

func wtobFreshAnswerRecipients(c *identifierWToBObservationCase, key string) (any, bool) {
	_, answer, ok := wtobFreshAnswer(c, key)
	if !ok {
		return nil, false
	}
	body, isObj := wtobObject(answer.Body)
	value, has := body["write_recipients"]
	return value, isObj && has
}

// ---- WB-2: unkeyed 204/array without preference merges Prefer into one Vary line ----

func wtobWB2Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeEmptyOrArray || c.Origin != wtobReplayNone || c.Preference {
		return nil
	}
	out.Answer = append(out.Answer, wtobPlainBareRule("WB-2", c.W.Status == http.StatusNoContent))
	return nil
}

func wtobWB2Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-3: unkeyed 204/array with preference returns an envelope ----

func wtobWB3Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeEmptyOrArray || c.Origin != wtobReplayNone || !c.Preference {
		return nil
	}
	want, _, err := wtobContractWant(c, false)
	if err != nil {
		return fmt.Errorf("WB-3 positive contract: %w", err)
	}
	out.Answer = append(out.Answer, wtobEnvelopeRule("WB-3", c.W.Status == http.StatusNoContent, want))
	wtobWriteReads("WB-3", c, want, out)
	return nil
}

func wtobWB3Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-4a: every kept keyed answer stores the outer writer's headers ----

// wtobCopiedHeaders is the outer writer's headers B's kept answer stores beyond W's
// (api/request_keys.go:2029-2034): the request's key, the version's Link, Vary and nosniff, and on
// /api/v1 the Deprecation date. A kept 204 or array stores WB-4c's Vary instead, so bare leaves
// Vary to that entry.
func wtobCopiedHeaders(key string, v1, bare bool) map[string][]string {
	want := map[string][]string{
		"Idempotency-Key":        {key},
		"Link":                   {wtobLinkV2ServiceDesc},
		"X-Content-Type-Options": {"nosniff"},
		"Deprecation":            nil,
	}
	if v1 {
		want["Link"] = []string{wtobLinkV1Index}
		want["Deprecation"] = []string{wtobDeprecation}
	}
	if !bare {
		want["Vary"] = wtobVaryLines
	}
	return want
}

func wtobCopiedHeadersRule(at, key string, v1, bare bool) identifierWToBPathRule {
	rule := wtobRule("WB-4a")
	want := wtobCopiedHeaders(key, v1, bare)
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		newLeft, newRight, err := wtobStoredHeaders("WB-4a", left, right, want, res, at)
		return newLeft, newRight, false, err
	}
	return identifierWToBPathRule{At: at, Rule: rule}
}

func wtobWB4aAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Origin != wtobReplayFresh {
		return nil
	}
	switch c.Shape {
	case wtobShapeObject, wtobShapeEmptyOrArray, wtobShapeRefusal:
	default:
		return nil
	}
	key, _, b, ok := wtobKeyRows(c)
	if !ok || b["headers"] == nil {
		return nil
	}
	out.Paths = append(out.Paths, wtobCopiedHeadersRule(wtobKeyPath(key, "headers"), c.Request.IdempotencyKey, wtobV1(c), c.Shape == wtobShapeEmptyOrArray))
	return nil
}

// wtobR4KeyRows walks each request_keys row an R4 case snapshotted on both sides that keeps an
// answer on B.
func wtobR4KeyRows(c *identifierWToBObservationCase, each func(table string, wRow, bRow r4TableRow) error) error {
	for _, table := range sortedMapKeys(c.W.Tables, c.B.Tables) {
		if table != "request_keys" && !strings.HasSuffix(table, "|request_keys") {
			continue
		}
		wRows, _ := indexR4TableRows(c.W.Tables[table])
		for _, bRow := range c.B.Tables[table] {
			wRow, ok := wRows[bRow.Key]
			if !ok || bRow.Columns["headers"] == nil {
				continue
			}
			if err := each(table, wRow, bRow); err != nil {
				return err
			}
		}
	}
	return nil
}

// wtobR4Bare reports whether an R4 row's stored answer is a 204 or a bare array.
func wtobR4Bare(row r4TableRow) bool {
	if status, _ := row.Columns["status"].(json.Number); status.String() == "204" {
		return true
	}
	_, isArray := row.Columns["response"].([]any)
	return isArray
}

func wtobWB4aObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobR4KeyRows(c, func(table string, _, bRow r4TableRow) error {
		key := wtobRowIdempotencyKey(bRow.Key)
		path, _ := bRow.Columns["path"].(string)
		if key == "" || path == "" {
			return fmt.Errorf("WB-4a: R4 row %s names no idempotency key or path", bRow.Key)
		}
		at := r4TableLocation(table, bRow.Key, "headers").canonicalPath()
		out.Paths = append(out.Paths, wtobCopiedHeadersRule(at, key, strings.HasPrefix(path, "/api/v1/"), wtobR4Bare(bRow)))
		return nil
	})
}

// ---- WB-4b: keyed answers send Vary as one merged line ----

func wtobWB4bAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Origin != wtobReplayFresh && c.Origin != wtobReplayBCreated {
		return nil
	}
	if c.Shape != wtobShapeObject && c.Shape != wtobShapeRefusal {
		return nil
	}
	rule := wtobRule("WB-4b")
	rule.HeaderChecks["Vary"] = wtobHeader("WB-4b", "Vary", wtobVaryLines, wtobVaryMerged)
	if c.Origin == wtobReplayBCreated {
		rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader("WB-4b", "Idempotency-Replayed", wtobReplayedLine, wtobReplayedLine)
	}
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB4bObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-4c: keyed 204/array answers keep W's status and body ----

// wtobPrivateHeadersRule is the stored headers of a kept 204 or array beyond WB-4a's: Vary as one
// merged line with Prefer, and the private recipients header, one line of JSON under the positive
// value contract (api/request_keys.go:1764-1771); never the canonical header.
func wtobPrivateHeadersRule(id, at string, want expectedWriteRecipients) identifierWToBPathRule {
	rule := wtobRule(id)
	rule.UnwrapBody = func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		bHeaders, _ := right.(map[string]any)
		lines, ok := wtobLines(bHeaders[wtobPrivateRecipients])
		if !ok || len(lines) != 1 {
			return nil, nil, false, fmt.Errorf("%s requires B's stored %q as one line", id, wtobPrivateRecipients)
		}
		snapshot, err := decodeStrictJSON([]byte(lines[0]))
		if err != nil {
			return nil, nil, false, fmt.Errorf("%s stored recipients: %w", id, err)
		}
		if err := validateWriteRecipients(snapshot, want, cfg.IDBinder); err != nil {
			return nil, nil, false, fmt.Errorf("%s positive contract at %s: %w", id, wtobPrivateRecipients, err)
		}
		newLeft, newRight, err := wtobStoredHeaders(id, left, right, map[string][]string{
			"Vary":                 wtobVaryMergedPrefer,
			wtobPrivateRecipients:  lines,
			wbCanonicalWriteHeader: nil,
		}, res, at)
		return newLeft, newRight, false, err
	}
	return identifierWToBPathRule{At: at, Rule: rule}
}

func wtobWB4cAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeEmptyOrArray || c.Origin != wtobReplayFresh && c.Origin != wtobReplayBCreated {
		return nil
	}
	noContent := c.W.Status == http.StatusNoContent
	replayed := []string(nil)
	if c.Origin == wtobReplayBCreated {
		replayed = wtobReplayedLine
	}
	var want expectedWriteRecipients
	if c.Origin == wtobReplayFresh {
		w, _, err := wtobContractWant(c, false)
		if err != nil {
			return fmt.Errorf("WB-4c positive contract: %w", err)
		}
		want = w
		wtobWriteReads("WB-4c", c, want, out)
		if key, _, b, ok := wtobKeyRows(c); ok && b["headers"] != nil {
			out.Paths = append(out.Paths, wtobPrivateHeadersRule("WB-4c", wtobKeyPath(key, "headers"), want))
		}
	} else if c.Preference {
		stored, ok := wtobFixtureRecipients(c)
		if !ok {
			return errors.New("WB-4c: a preferred repeat answers its stored audience read again, which needs the case's fixture recipients")
		}
		if _, err := wtobContractPattern(c, stored, false); err != nil {
			return fmt.Errorf("WB-4c: %w", err)
		}
		want = stored
		if err := wtobReplayReads("WB-4c", c, want.EventIDs, out); err != nil {
			return fmt.Errorf("WB-4c: %w", err)
		}
	}
	rule := wtobPlainBareRule("WB-4c", noContent)
	if c.Preference {
		rule = wtobEnvelopeRule("WB-4c", noContent, want)
	}
	rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader("WB-4c", "Idempotency-Replayed", replayed, replayed)
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB4cObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobR4KeyRows(c, func(table string, _, bRow r4TableRow) error {
		if !wtobR4Bare(bRow) {
			return nil
		}
		key := wtobRowIdempotencyKey(bRow.Key)
		want, ok := expectedWriteRecipients{}, false
		if name, _, found := wtobFreshAnswer(c, key); found {
			want, ok = c.Fixture.AnswerRecipients[name]
		}
		if !ok && c.Fixture.Recipients != nil {
			want, ok = *c.Fixture.Recipients, true
		}
		if !ok {
			return fmt.Errorf("WB-4c: the stored recipients of key row %s need the fixture recipients of the answer that stored them", bRow.Key)
		}
		out.Paths = append(out.Paths, wtobPrivateHeadersRule("WB-4c", r4TableLocation(table, bRow.Key, "headers").canonicalPath(), want))
		return nil
	})
}

// ---- WB-4d: B replays W-created 204/array rows with the merged Vary ----

func wtobWB4dAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeEmptyOrArray || c.Origin != wtobReplayWCreated {
		return nil
	}
	noContent := c.W.Status == http.StatusNoContent
	rule := wtobPlainBareRule("WB-4d", noContent)
	if c.Preference {
		// B finds no private recipients header on W's row, so deliverWriteAnswer fills in the empty
		// unknown audience (api/write_recipients.go:477-479).
		rule = wtobEnvelopeRule("WB-4d", noContent, wtobUnknownAudience())
	}
	rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader("WB-4d", "Idempotency-Replayed", wtobReplayedLine, wtobReplayedLine)
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB4dObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-5: kept B-created object keys refresh recipients only ----

func wtobWB5Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeObject || c.Origin != wtobReplayBCreated {
		return nil
	}
	wObj, _ := wtobObject(c.W.Body)
	bObj, _ := wtobObject(c.B.Body)
	_, wHas := wObj["write_recipients"]
	_, bHas := bObj["write_recipients"]
	if wHas || !bHas {
		return nil
	}
	want, ok := wtobFixtureRecipients(c)
	if !ok {
		return errors.New("WB-5: the refreshed audience follows the case's current routing, which needs the case's fixture recipients")
	}
	pattern, err := wtobContractPattern(c, want, false)
	if err != nil {
		return fmt.Errorf("WB-5: %w", err)
	}
	rule := wtobContractRule("WB-5", want, pattern, false)
	rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader("WB-5", "Idempotency-Replayed", wtobReplayedLine, wtobReplayedLine)
	out.Answer = append(out.Answer, rule)
	if err := wtobReplayReads("WB-5", c, want.EventIDs, out); err != nil {
		return fmt.Errorf("WB-5: %w", err)
	}
	return nil
}

func wtobWB5Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-6a to WB-6d, WB-6f: recovery and re-read keys ----

var (
	wtobPostRecoveryPatterns = []string{"/api/v1/issues/{key}/comments", "/api/v1/issues/{key}/messages"}
	wtobCommentEditPattern   = "/api/v1/comments/{id}"
	wtobStatusChangePattern  = "/api/v1/issues/{key}/status-change"
	wtobBroadcastPatterns    = []string{"/api/v1/broadcasts", "/api/v2/broadcasts"}
)

// wtobKnownReplayRule is a recovered or re-read object whose B form carries the stored audience,
// known and naming its events, with the replay header on both.
func wtobKnownReplayRule(id string, c *identifierWToBCase, statusChange bool, out *identifierWToBRules) error {
	want, ok := wtobFixtureRecipients(c)
	if !ok {
		return fmt.Errorf("%s: the recovered audience needs the case's fixture recipients", id)
	}
	if !want.Known || len(want.EventIDs) == 0 {
		return fmt.Errorf("%s requires a known audience naming its events", id)
	}
	pattern, err := wtobContractPattern(c, want, false)
	if err != nil {
		return fmt.Errorf("%s: %w", id, err)
	}
	rule := wtobContractRule(id, want, pattern, statusChange)
	rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader(id, "Idempotency-Replayed", wtobReplayedLine, wtobReplayedLine)
	out.Answer = append(out.Answer, rule)
	if err := wtobReplayReads(id, c, want.EventIDs, out); err != nil {
		return fmt.Errorf("%s: %w", id, err)
	}
	return nil
}

func wtobWB6aAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRecovered || c.Origin != wtobReplayBCreated {
		return nil
	}
	switch {
	case identifierWToBRoute(c, http.MethodPost, wtobPostRecoveryPatterns...), identifierWToBRoute(c, http.MethodPatch, wtobCommentEditPattern):
		return wtobKnownReplayRule("WB-6a", c, false, out)
	case identifierWToBRoute(c, http.MethodPost, wtobStatusChangePattern):
		return wtobKnownReplayRule("WB-6a", c, true, out)
	}
	return nil
}

func wtobWB6aObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

func wtobWB6bAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeLostOrResumed || c.Origin != wtobReplayBCreated || !identifierWToBRoute(c, http.MethodPost, wtobStatusChangePattern) {
		return nil
	}
	replayed := wtobReplayedLine
	if c.Request.Replay == wtobReplayResumed {
		replayed = nil
	}
	rule := wtobContractRule("WB-6b", wtobUnknownAudience(), "", true)
	rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader("WB-6b", "Idempotency-Replayed", replayed, replayed)
	out.Answer = append(out.Answer, rule)
	if key, w, b, ok := wtobKeyRows(c); ok && w["response"] != nil && b["response"] != nil {
		out.Paths = append(out.Paths, wtobStoredRecipientsRule("WB-6b", wtobKeyPath(key, "response"), wtobUnknownAudience(), true))
	}
	return nil
}

func wtobWB6bObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

func wtobWB6cAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRecovered || c.Origin != wtobReplayWCreated {
		return nil
	}
	if !identifierWToBRoute(c, http.MethodPost, wtobPostRecoveryPatterns...) && !identifierWToBRoute(c, http.MethodPatch, wtobCommentEditPattern) {
		return nil
	}
	return wtobKnownReplayRule("WB-6c", c, false, out)
}

func wtobWB6cObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

func wtobWB6dAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRecovered || c.Origin != wtobReplayWCreated || !identifierWToBRoute(c, http.MethodPost, wtobStatusChangePattern) {
		return nil
	}
	rule := wtobContractRule("WB-6d", wtobUnknownAudience(), "", true)
	rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader("WB-6d", "Idempotency-Replayed", wtobReplayedLine, wtobReplayedLine)
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB6dObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

func wtobWB6fAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRecovered || c.Origin != wtobReplayBCreated || !identifierWToBRoute(c, http.MethodPost, wtobBroadcastPatterns...) {
		return nil
	}
	rule := wtobContractRule("WB-6f", wtobUnknownAudience(), "", false)
	finalMember := rule.WireCheck
	rule.WireCheck = func(left, right identifierObservedAnswer, res *identifierComparisonResult) error {
		if err := finalMember(left, right, res); err != nil {
			return err
		}
		members, err := wtobMembers(right.Body)
		if err != nil {
			return err
		}
		last := members[len(members)-1]
		if got := string(right.Body[last.from:last.end]); got != wtobUnknownMember {
			return fmt.Errorf("WB-6f requires B's one added final member to be the %d bytes %s, got %d bytes", len(wtobUnknownMember), wtobUnknownMember, len(got))
		}
		return nil
	}
	rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader("WB-6f", "Idempotency-Replayed", wtobReplayedLine, wtobReplayedLine)
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB6fObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-7: step records gain nullable profile and validate supplied values ----

var (
	wtobStepWriteRoute = regexp.MustCompile(`^/api/v[12]/issues/[^/]+/steps/[^/]+(/(commit-set|rating|experiment))?$`)
	wtobStepReadRoute  = regexp.MustCompile(`^/api/v[12]/issues/[^/]+/steps$|^/api/v2/issues/[^/]+/step-tasks$`)
)

// wtobStepProfilePaths is each step record in b that carries a profile where the record at the same
// path in w carries none; a record is an object holding answers and generation.
func wtobStepProfilePaths(w, b any) []string {
	var paths []string
	var walk func(path string, w, b any)
	walk = func(path string, w, b any) {
		switch bv := b.(type) {
		case map[string]any:
			wv, ok := w.(map[string]any)
			if !ok {
				return
			}
			_, hasProfile := bv["profile"]
			_, hasAnswers := bv["answers"]
			_, hasGeneration := bv["generation"]
			if _, wHas := wv["profile"]; hasProfile && hasAnswers && hasGeneration && !wHas {
				paths = append(paths, path)
			}
			for _, k := range slices.Sorted(maps.Keys(bv)) {
				walk(path+"."+k, wv[k], bv[k])
			}
		case []any:
			wv, ok := w.([]any)
			if !ok || len(wv) != len(bv) {
				return
			}
			for i := range bv {
				walk(fmt.Sprintf("%s[%d]", path, i), wv[i], bv[i])
			}
		}
	}
	walk("$", w, b)
	return paths
}

// wtobStepProfileRule takes B's profile out of each step record at paths: null where the step input
// omitted it, want where the input supplied a valid one.
func wtobStepProfileRule(want *string, paths []string) identifierCompatibilityRule {
	rule := wtobRule("WB-7")
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if left == nil && right == nil {
			return nil, nil, true, nil
		}
		newRight := wtobCloneJSON(right)
		for _, p := range paths {
			lv, lOK := identifierJSONAt(left, p)
			rv, rOK := identifierJSONAt(newRight, p)
			lObj, lIsObj := lv.(map[string]any)
			rObj, rIsObj := rv.(map[string]any)
			if !lOK || !rOK || !lIsObj || !rIsObj {
				return nil, nil, false, fmt.Errorf("WB-7 requires a step record at %s on both sides", p)
			}
			if _, has := lObj["profile"]; has {
				return nil, nil, false, fmt.Errorf("WB-7 requires W's step at %s to omit profile", p)
			}
			got, has := rObj["profile"]
			switch {
			case !has:
				return nil, nil, false, fmt.Errorf("WB-7 requires B's step at %s to carry profile", p)
			case want == nil && got != nil:
				return nil, nil, false, fmt.Errorf("WB-7 requires an omitted profile at %s to be null on B", p)
			case want != nil && got != *want:
				return nil, nil, false, fmt.Errorf("WB-7 requires the supplied profile at %s on B", p)
			}
			delete(rObj, "profile")
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: p + ".profile", Kind: "compat", Source: "WB-7"})
		}
		return left, newRight, false, nil
	}
	return rule
}

func wtobCloneJSON(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = wtobCloneJSON(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = wtobCloneJSON(val)
		}
		return out
	}
	return v
}

// wtobCutProfile is a step record's bytes without the profile member B emits between answers and
// generation, and that member's value.
func wtobCutProfile(raw []byte) ([]byte, json.RawMessage, error) {
	members, err := wtobMembers(raw)
	if err != nil {
		return nil, nil, err
	}
	at := slices.IndexFunc(members, func(m wtobMember) bool { return m.name == "profile" })
	if at < 1 || at+1 >= len(members) || members[at-1].name != "answers" || members[at+1].name != "generation" {
		return nil, nil, errors.New("profile is not the member between answers and generation")
	}
	m := members[at]
	return slices.Concat(raw[:m.from], raw[m.end:]), m.value, nil
}

func wtobStepProfileWire(want *string) func(left, right identifierObservedAnswer, res *identifierComparisonResult) error {
	return func(_, right identifierObservedAnswer, _ *identifierComparisonResult) error {
		_, value, err := wtobCutProfile(right.Body)
		if err != nil {
			return fmt.Errorf("WB-7: %w", err)
		}
		return wtobProfileValue(value, want)
	}
}

func wtobProfileValue(value json.RawMessage, want *string) error {
	if want == nil {
		if string(value) != "null" {
			return errors.New("WB-7 requires an omitted profile to be null")
		}
		return nil
	}
	var got string
	if json.Unmarshal(value, &got) != nil || got != *want {
		return errors.New("WB-7 requires the supplied profile")
	}
	return nil
}

func wtobStoredProfileRule(at string, want *string) identifierWToBPathRule {
	rule := wtobRule("WB-7")
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		lStored, lOK := left.(map[string]any)
		rStored, rOK := right.(map[string]any)
		raw, isRaw := rStored["raw"].(identifierRawJSONBytes)
		rJSON, jsonOK := rStored["json"].(map[string]any)
		lJSON, _ := lStored["json"].(map[string]any)
		if !lOK || !rOK || !isRaw || !jsonOK {
			return nil, nil, false, errors.New("WB-7 requires stored step answers as JSON on both sides")
		}
		if _, has := lJSON["profile"]; has {
			return nil, nil, false, errors.New("WB-7 requires W's stored step to omit profile")
		}
		cut, value, err := wtobCutProfile(raw)
		if err != nil {
			return nil, nil, false, fmt.Errorf("WB-7 stored step: %w", err)
		}
		if err := wtobProfileValue(value, want); err != nil {
			return nil, nil, false, err
		}
		newRight := maps.Clone(rStored)
		newRight["raw"], newRight["json"] = identifierRawJSONBytes(cut), wtobWithout(rJSON, "profile")
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: at, Kind: "compat", Source: "WB-7"})
		return left, newRight, false, nil
	}
	return identifierWToBPathRule{At: at, Rule: rule}
}

func wtobWB7Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead {
		if !wtobStepReadRoute.MatchString(c.Request.Path) {
			return nil
		}
		w, b := c.W, c.B
		if c.Request.Method == http.MethodHead && w.PairedGET != nil && b.PairedGET != nil {
			w, b = *w.PairedGET, *b.PairedGET
		}
		if paths := wtobStepProfilePaths(identifierDecodedBody(w), identifierDecodedBody(b)); len(paths) > 0 {
			out.Answer = append(out.Answer, wtobStepProfileRule(nil, paths))
		}
		return nil
	}
	if c.Request.Method != http.MethodPut || !wtobStepWriteRoute.MatchString(c.Request.Path) {
		return nil
	}
	var supplied *string
	if input, ok := wtobObject(c.Request.Body); ok {
		if profile, has := input["profile"].(string); has {
			supplied = &profile
		}
	}
	wObj, wOK := wtobObject(c.W.Body)
	bObj, bOK := wtobObject(c.B.Body)
	if supplied != nil && c.B.Status == http.StatusBadRequest && wOK && bOK && c.W.Status >= 200 && c.W.Status < 300 {
		out.Answer = append(out.Answer, wtobInvalidProfileRule(*supplied))
		return nil
	}
	if !wOK || !bOK || c.W.Status != c.B.Status || c.W.Status < 200 || c.W.Status >= 300 {
		return nil
	}
	if !slices.Equal(wtobStepProfilePaths(wObj, wtobWithout(bObj, "write_recipients")), []string{"$"}) {
		return nil
	}
	rule := wtobStepProfileRule(supplied, []string{"$"})
	rule.WireCheck = wtobStepProfileWire(supplied)
	out.Answer = append(out.Answer, rule)
	if key, _, b, ok := wtobKeyRows(c); ok && c.Origin == wtobReplayFresh && b["response"] != nil {
		out.Paths = append(out.Paths, wtobStoredProfileRule(wtobKeyPath(key, "response"), supplied))
	}
	return nil
}

func wtobInvalidProfileRule(profile string) identifierCompatibilityRule {
	wantErr := fmt.Sprintf("step input: profile %q is not an agent's text: printable ASCII with no space, from 1 to 128 characters", profile)
	rule := wtobRule("WB-7")
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: http.StatusOK, RightStatus: http.StatusBadRequest}
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		lObj, lOK := left.(map[string]any)
		rObj, rOK := right.(map[string]any)
		if !lOK || !rOK {
			return nil, nil, false, errors.New("WB-7 invalid profile requires JSON objects")
		}
		if _, refused := lObj["code"]; refused {
			return nil, nil, false, errors.New("WB-7 invalid profile requires W's step object")
		}
		if len(rObj) != 2 || rObj["code"] != contracts.StepInputCode || rObj["error"] != wantErr {
			return nil, nil, false, errors.New("WB-7 invalid profile requires B's exact STEP_INPUT refusal")
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-7"})
		return nil, nil, true, nil
	}
	return rule
}

func wtobWB7Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-8: direct-message reads check successor sessions ----

func wtobWB8W403(left any, caller string) error {
	lObj, ok := left.(map[string]any)
	wantW := fmt.Sprintf("session %s is not in this direct conversation: its root targets another session and it has not replied in it", caller)
	if !ok || len(lObj) != 2 || lObj["code"] != "THREAD_FORBIDDEN" || lObj["error"] != wantW {
		return errors.New("WB-8 requires W's exact THREAD_FORBIDDEN refusal")
	}
	return nil
}

// wtobSuccessorRead is the original recipient B asked the listener about: the session its
// recorded GET /v1/sessions/<original>/successors names.
func wtobSuccessorRead(d *identifierRequestEffectDelta) (string, bool) {
	if d == nil {
		return "", false
	}
	found := ""
	for _, call := range d.Calls["listener"] {
		path, _ := call["path"].(string)
		rest, ok := strings.CutPrefix(path, "/v1/sessions/")
		original, isSuccessors := strings.CutSuffix(rest, "/successors")
		if call["method"] != http.MethodGet || !ok || !isSuccessors || original == "" {
			continue
		}
		if found != "" && found != original {
			return "", false
		}
		found = original
	}
	return found, found != ""
}

func wtobWB8Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !identifierWToBRoute(c, http.MethodGet, "/api/v1/messages/{id}", "/api/v2/messages/{id}") && !identifierWToBRoute(c, http.MethodHead, "/api/v1/messages/{id}", "/api/v2/messages/{id}") {
		return nil
	}
	query, _ := url.ParseQuery(c.Request.RawQuery)
	caller := query.Get("session")
	w, b := c.W, c.B
	if c.Request.Method == http.MethodHead && w.PairedGET != nil && b.PairedGET != nil {
		w, b = *w.PairedGET, *b.PairedGET
	}
	if caller == "" || w.Status != http.StatusForbidden || wtobWB8W403(identifierDecodedBody(w), caller) != nil {
		return nil
	}
	rule := wtobRule("WB-8")
	if b.Status == http.StatusForbidden {
		wantB := fmt.Sprintf("session %s is not in this direct conversation and did not replace its original recipient", caller)
		rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			if left == nil && right == nil {
				return nil, nil, true, nil
			}
			rObj, ok := right.(map[string]any)
			if err := wtobWB8W403(left, caller); err != nil {
				return nil, nil, false, err
			}
			if !ok || rObj["code"] != "THREAD_FORBIDDEN" || rObj["error"] != wantB {
				return nil, nil, false, errors.New("WB-8 requires B's exact no-replacement refusal")
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$.error", Kind: "compat", Source: "WB-8"})
			return wtobWithout(left.(map[string]any), "error"), wtobWithout(rObj, "error"), false, nil
		}
		out.Answer = append(out.Answer, rule)
		return nil
	}
	original, ok := wtobSuccessorRead(b.RequestEffects)
	if !ok {
		original, ok = wtobSuccessorRead(c.B.RequestEffects)
	}
	if !ok || original == caller {
		return errors.New("WB-8: B's answer binds to the original recipient its successor read names, and B recorded no such read of a session other than the caller")
	}
	var check func(rObj map[string]any) error
	switch b.Status {
	case http.StatusOK:
		check = func(rObj map[string]any) error {
			_, isMessage := rObj["message"].(map[string]any)
			_, isReplies := rObj["replies"].([]any)
			if len(rObj) != 3 || !isMessage || !isReplies || rObj["replaced_session"] != original {
				return errors.New("WB-8 confirmed replacement requires exactly message, replies and replaced_session, the original recipient")
			}
			return nil
		}
	case http.StatusServiceUnavailable:
		pending := fmt.Sprintf("the Envoy listener cannot yet read which sessions replaced %s, so Dispatch cannot tell whether this session may answer this delivery", original)
		failed := fmt.Sprintf("the Envoy listener did not say which sessions replaced %s, so Dispatch cannot tell whether this session may answer this delivery: envoy listener unavailable: GET /v1/sessions/%s/successors returned 503: envoy: the message bus did not answer", original, original)
		check = func(rObj map[string]any) error {
			if len(rObj) != 2 || rObj["code"] != "ENVOY_UNAVAILABLE" || rObj["error"] != pending && rObj["error"] != failed {
				return errors.New("WB-8 requires B's exact ENVOY_UNAVAILABLE refusal")
			}
			return nil
		}
		rule.HeaderChecks["Content-Type"] = wtobHeader("WB-8", "Content-Type", wtobJSONLine, wtobJSONLine)
	default:
		return nil
	}
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: http.StatusForbidden, RightStatus: b.Status}
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if left == nil && right == nil {
			return nil, nil, true, nil
		}
		if err := wtobWB8W403(left, caller); err != nil {
			return nil, nil, false, err
		}
		rObj, ok := right.(map[string]any)
		if !ok {
			return nil, nil, false, errors.New("WB-8 requires B's JSON object")
		}
		if err := check(rObj); err != nil {
			return nil, nil, false, err
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-8"})
		return nil, nil, true, nil
	}
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB8Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-9a: new read routes answer where W had no route ----

var (
	wtobAgentStatesPatterns = []string{"/api/v1/agents/states", "/api/v2/agents/states"}
	wtobBySessionPatterns   = []string{"/api/v1/me/asks/by-session", "/api/v2/me/asks/by-session"}
	wtobWaitingPatterns     = []string{"/api/v1/me/asks/waiting-count", "/api/v2/me/asks/waiting-count", "/api/v1/projects/{key}/asks/waiting-count", "/api/v2/projects/{key}/asks/waiting-count"}
	wtobNewReadPatterns     = slices.Concat(wtobAgentStatesPatterns, wtobBySessionPatterns, wtobWaitingPatterns)
)

// wtobNewReadAnswers is the case's W and B answers of a new read route that W answered with its
// router's 404: a HEAD's paired GETs, which carry the bodies.
func wtobNewReadAnswers(c *identifierWToBCase) (w, b identifierObservedAnswer, ok bool) {
	if !identifierWToBRoute(c, http.MethodGet, wtobNewReadPatterns...) && !identifierWToBRoute(c, http.MethodHead, wtobNewReadPatterns...) {
		return w, b, false
	}
	w, b = c.W, c.B
	if c.Request.Method == http.MethodHead {
		if w.PairedGET == nil || b.PairedGET == nil {
			return w, b, false
		}
		w, b = *w.PairedGET, *b.PairedGET
	}
	return w, b, identifierWToBRouterNotFound(w)
}

// wtobNormalJSON is v as a decoded JSON value, so a fixture value compares with a decoded answer.
func wtobNormalJSON(v any) (any, error) {
	encoded, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return decodeStrictJSON(encoded)
}

// wtobAgentStatesPage is the page agents/states answers from the listener roster: a row per roster
// session the query names by id or that holds a role it names, sorted by session_id, each exactly
// the members listAgentStates writes (api/agents.go:215-283).
func wtobAgentStatesPage(c *identifierWToBCase) (any, error) {
	if c.Fixture.Roster == nil {
		return nil, errors.New("agents/states binds to the listener roster, which the case's fixture does not hold")
	}
	query, err := url.ParseQuery(c.Request.RawQuery)
	if err != nil {
		return nil, err
	}
	limit, offset := 100, 0
	if text := query.Get("limit"); text != "" {
		if limit, err = strconv.Atoi(text); err != nil {
			return nil, err
		}
	}
	if text := query.Get("offset"); text != "" {
		if offset, err = strconv.Atoi(text); err != nil {
			return nil, err
		}
	}
	rows := []map[string]any{}
	for _, session := range c.Fixture.Roster {
		id, _ := session["session_id"].(string)
		roles, _ := wtobNormalJSON(session["roles"])
		roleList, _ := roles.([]any)
		if !slices.Contains(query["id"], id) && !slices.ContainsFunc(roleList, func(role any) bool {
			name, _ := role.(string)
			return slices.Contains(query["role"], name)
		}) {
			continue
		}
		host, _ := session["host"].(string)
		if host == "" {
			host, _ = session["machine_id"].(string)
		}
		state, _ := session["state"].(string)
		if state == "" {
			state = "live"
		}
		if state != "live" && state != "unresponsive" {
			return nil, fmt.Errorf("roster session state %q is neither live nor unresponsive", state)
		}
		var lastSeen any
		if state != "live" {
			lastSeen = session["last_seen"]
		}
		rows = append(rows, map[string]any{
			"session_id": id, "title": session["title"], "dir": session["dir"], "machine_id": session["machine_id"], "host": host,
			"roles": session["roles"], "capabilities": session["capabilities"], "state": state, "last_seen": lastSeen,
		})
	}
	slices.SortFunc(rows, func(a, b map[string]any) int {
		return strings.Compare(a["session_id"].(string), b["session_id"].(string))
	})
	page := rows[min(offset, len(rows)):min(offset+limit, len(rows))]
	return wtobNormalJSON(map[string]any{"items": page, "total": len(rows), "limit": limit, "offset": offset})
}

// wtobNewReadBody is the exact object B's answer of a new read route is, by B's status.
func wtobNewReadBody(c *identifierWToBCase, b identifierObservedAnswer) (func(right map[string]any) error, error) {
	exact := func(want any) func(map[string]any) error {
		return func(right map[string]any) error {
			if !jsonEqualExact(right, want) {
				return errors.New("WB-9a requires B's answer to be the one its route gives from the case's roster, asks and snoozes")
			}
			return nil
		}
	}
	switch b.Status {
	case http.StatusOK:
		var want any
		var err error
		switch {
		case identifierWToBRoute(c, "", wtobAgentStatesPatterns...):
			want, err = wtobAgentStatesPage(c)
		case identifierWToBRoute(c, "", wtobBySessionPatterns...):
			if c.Fixture.AsksBySession == nil {
				return nil, errors.New("me/asks/by-session binds to the case's asks and snoozes, which the fixture does not hold")
			}
			want, err = wtobNormalJSON(map[string]any{"sessions": c.Fixture.AsksBySession})
		default:
			if c.Fixture.WaitingCount == nil {
				return nil, errors.New("a waiting count binds to the case's asks and snoozes, which the fixture does not hold")
			}
			want, err = wtobNormalJSON(map[string]any{"count": *c.Fixture.WaitingCount})
		}
		if err != nil {
			return nil, err
		}
		return exact(want), nil
	case http.StatusForbidden:
		return exact(map[string]any{"code": "ACTOR_SESSION_MISMATCH", "error": wtobSessionParamText}), nil
	case http.StatusServiceUnavailable:
		observed := identifierRequestEffectsObserved(c.B.RequestEffects)
		freshRead := observed && slices.ContainsFunc(c.B.RequestEffects.Calls["listener"], func(call map[string]any) bool {
			return call["method"] == http.MethodGet && call["escaped_path"] == "/v1/sessions"
		})
		return func(right map[string]any) error {
			code, _ := right["code"].(string)
			text, _ := right["error"].(string)
			switch {
			case len(right) == 2 && code == "ENVOY_REFILLING" && text == wtobRefillingText:
			case len(right) == 2 && code == "ENVOY_UNAVAILABLE" && text == wtobListenerSilenceText && observed && !freshRead:
			case len(right) == 2 && code == "ENVOY_UNAVAILABLE" && freshRead && strings.HasPrefix(text, "envoy listener unavailable: ") && strings.Contains(text, "/v1/sessions"):
			default:
				return errors.New("WB-9a requires B's exact ENVOY_REFILLING or ENVOY_UNAVAILABLE refusal")
			}
			return nil
		}, nil
	}
	return nil, nil
}

func wtobWB9aAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobNewReadAnswers(c)
	if !ok {
		return nil
	}
	check, err := wtobNewReadBody(c, b)
	if err != nil {
		return fmt.Errorf("WB-9a: %w", err)
	}
	if check == nil {
		return nil
	}
	rule := wtobRule("WB-9a")
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: w.Status, RightStatus: b.Status}
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if left == nil && right == nil {
			return nil, nil, true, nil
		}
		rObj, ok := right.(map[string]any)
		if !ok {
			return nil, nil, false, fmt.Errorf("WB-9a requires B's JSON object, got %T", right)
		}
		if err := check(rObj); err != nil {
			return nil, nil, false, err
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-9a"})
		return nil, nil, true, nil
	}
	rule.HeaderChecks["Vary"] = wtobHeader("WB-9a", "Vary", nil, wtobVaryLines)
	if wtobV1(c) {
		rule.HeaderChecks["Link"] = wtobHeader("WB-9a", "Link", []string{wtobLinkV1Index}, []string{wtobV1Successor(c)})
	}
	if refusal, _ := identifierDecodedBody(b).(map[string]any); refusal["code"] == "ENVOY_REFILLING" {
		retryAfter := cmp.Or(c.Fixture.RetryAfter, "5")
		rule.HeaderChecks["Retry-After"] = wtobHeader("WB-9a", "Retry-After", nil, []string{retryAfter})
	}
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB9aObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-9b: tagged reads gain a strong ETag and Cache-Control ----

func wtobWB9bAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	b := c.B
	if c.Request.Method == http.MethodHead {
		if b.PairedGET == nil {
			return nil
		}
		b = *b.PairedGET
	}
	if b.Status != http.StatusOK {
		return nil
	}
	tagged := identifierWToBRoute(c, http.MethodGet, "/api/v1/credential-requests", "/api/v1/inbox") ||
		identifierWToBRoute(c, http.MethodHead, "/api/v1/credential-requests", "/api/v1/inbox")
	if _, _, newRead := wtobNewReadAnswers(c); !tagged && !newRead {
		return nil
	}
	rule := wtobRule("WB-9b")
	rule.HeaderChecks["Etag"] = wtobHeader("WB-9b", "Etag", nil, []string{computeBodyETag(b.Body)})
	rule.HeaderChecks["Cache-Control"] = wtobHeader("WB-9b", "Cache-Control", nil, []string{"private, no-cache"})
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB9bObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-11a: agents rename documents and decide comments without the person scope ----

// wtobScopeRefusalBody checks W's scope-gate refusal object exactly.
func wtobScopeRefusalBody(id string, left any) error {
	lObj, ok := left.(map[string]any)
	if !ok || len(lObj) != 2 || lObj["code"] != "OAUTH_SCOPE_REQUIRED" || lObj["error"] != wtobScopeText {
		return fmt.Errorf("%s requires W's exact OAUTH_SCOPE_REQUIRED refusal", id)
	}
	return nil
}

// wtobActorKindRule is the one refusal B gives a session-scoped write: 400 ACTOR_KIND for an actor
// id that is empty after trimming, W's refusal being from.
func wtobActorKindRule(id string, from int, wBody func(any) error) identifierCompatibilityRule {
	rule := wtobRule(id)
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: from, RightStatus: http.StatusBadRequest}
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if err := wBody(left); err != nil {
			return nil, nil, false, err
		}
		rObj, ok := right.(map[string]any)
		if !ok || len(rObj) != 2 || rObj["code"] != "ACTOR_KIND" || rObj["error"] != wtobActorKindText {
			return nil, nil, false, fmt.Errorf("%s requires B's exact ACTOR_KIND refusal", id)
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: id})
		return nil, nil, true, nil
	}
	return rule
}

// wtobSameValue reports whether an answer's member equals the stored column it binds to: exactly,
// or as the same instant where both are times.
func wtobSameValue(member, column any) bool {
	if jsonEqualExact(member, column) {
		return true
	}
	m, mOK := member.(string)
	s, sOK := column.(string)
	if !mOK || !sOK {
		return false
	}
	mt, mErr := time.Parse(time.RFC3339Nano, m)
	st, sErr := time.Parse(time.RFC3339Nano, s)
	return mErr == nil && sErr == nil && mt.Equal(st)
}

// wtobAfterImage is the after image of the row of table B's window changed whose id column is id.
func wtobAfterImage(d *identifierRequestEffectDelta, table, id string) (map[string]any, bool) {
	if d == nil {
		return nil, false
	}
	for _, row := range d.Tables[table] {
		after, _ := row.Columns["after"].(map[string]any)
		if after != nil && after["id"] == id {
			return after, true
		}
	}
	return nil, false
}

// wtobBindMembers holds each member of obj to the column of the same name in after, or the column
// aliases names where the stored column is named apart from the member.
func wtobBindMembers(id string, obj, after map[string]any, members []string, aliases map[string]string) error {
	for _, member := range members {
		column := cmp.Or(aliases[member], member)
		stored, has := after[column]
		if !has {
			return fmt.Errorf("%s: member %s binds to the stored column %s, which B's row does not hold", id, member, column)
		}
		if !wtobSameValue(obj[member], stored) {
			return fmt.Errorf("%s: member %s is not B's stored %s", id, member, column)
		}
	}
	return nil
}

// wtobExactMembers holds obj to exactly the required members and any of the optional ones.
func wtobExactMembers(id string, obj map[string]any, required, optional []string) error {
	for _, member := range required {
		if _, has := obj[member]; !has {
			return fmt.Errorf("%s requires B's object to carry %s", id, member)
		}
	}
	for member := range obj {
		if !slices.Contains(required, member) && !slices.Contains(optional, member) {
			return fmt.Errorf("%s permits no member %s on B's object", id, member)
		}
	}
	return nil
}

var (
	wtobCommentMembers = []string{"id", "issue_key", "artifact_id", "author", "body", "anchor", "reply_to", "answers", "ask_id", "turn",
		"resolved", "resolved_by", "resolved_at", "edited_at", "deleted_at", "deleted_by", "suggestion", "created_at", "mentions",
		"deliveries", "reply_block", "write_recipients"}
	wtobArtifactMembers = []string{"id", "issue_key", "project", "session_id", "ref_key", "slug", "name", "kind", "primary",
		"created_by", "created_at", "versions", "write_recipients"}
	wtobDocumentExtras  = []string{"latest_version", "latest_version_at", "latest_version_size", "unsettled", "version_count"}
	wtobArtifactAliases = map[string]string{"primary": "is_primary", "project": "project_key"}
)

// wtobCommentDecision is the decision the case's comment route makes: accept, reject or reopen.
func wtobCommentDecision(c *identifierWToBCase) string {
	if identifierWToBRoute(c, http.MethodPut, "/api/v2/comments/{id}/state") {
		input, _ := wtobObject(c.Request.Body)
		switch input["state"] {
		case "accepted":
			return "accept"
		case "rejected":
			return "reject"
		case "open":
			return "reopen"
		}
		return ""
	}
	for _, decision := range []string{"accept", "reject", "reopen"} {
		if identifierWToBRoute(c, http.MethodPost, "/api/v1/comments/{id}/"+decision) {
			return decision
		}
	}
	return ""
}

// wtobCommentObject holds B's decided comment to B's after image of it: each column member to the
// column, its mentions and deliveries to the rows the window wrote for it, and the decision's own
// members.
func wtobCommentObject(c *identifierWToBCase, decision string) (func(map[string]any) error, error) {
	commentID := wtobPathSegment(c, 1)
	after, ok := wtobAfterImage(c.B.RequestEffects, "comments", commentID)
	if !ok {
		return nil, errors.New("WB-11a: B's window holds no after image of the decided comment")
	}
	return func(obj map[string]any) error {
		optional := []string(nil)
		if decision == "accept" {
			optional = []string{"lost"}
		}
		if err := wtobExactMembers("WB-11a", obj, wtobCommentMembers, optional); err != nil {
			return err
		}
		if _, isBool := obj["lost"].(bool); decision == "accept" && !isBool {
			return errors.New("WB-11a requires lost on an accepted comment to be a boolean")
		}
		for _, member := range []string{"mentions", "deliveries"} {
			table := map[string]string{"mentions": "comment_mentions", "deliveries": "comment_deliveries"}[member]
			rows := slices.DeleteFunc(wtobAddedRows(c.B.RequestEffects, table), func(row map[string]any) bool { return row["comment_id"] != commentID })
			if list, isList := obj[member].([]any); !isList || len(list) != 0 || len(rows) != 0 {
				return fmt.Errorf("WB-11a requires %s to list the comment's %s rows, none of which the window wrote or read", member, table)
			}
		}
		if obj["reply_block"] != nil || after["replies_to_block"] != nil {
			return errors.New("WB-11a requires reply_block null where B's row replies to no block")
		}
		columns := slices.DeleteFunc(slices.Clone(wtobCommentMembers), func(m string) bool {
			return slices.Contains([]string{"mentions", "deliveries", "reply_block", "write_recipients"}, m)
		})
		if err := wtobBindMembers("WB-11a", obj, after, columns, nil); err != nil {
			return err
		}
		set := decision != "reopen"
		for _, member := range []string{"anchor", "resolved_at", "resolved_by"} {
			if (obj[member] != nil) != set {
				return fmt.Errorf("WB-11a requires %s set by accept and reject and null after reopen", member)
			}
		}
		return nil
	}, nil
}

// wtobRenamedObject holds B's renamed document to B's after image of its artifacts row, and on
// /api/v2 the document object's version members to its versions.
func wtobRenamedObject(c *identifierWToBCase) (func(map[string]any) error, error) {
	after, ok := wtobAfterImage(c.B.RequestEffects, "artifacts", wtobPathSegment(c, 0))
	if !ok {
		return nil, errors.New("WB-11a: B's window holds no after image of the renamed document")
	}
	v2 := !wtobV1(c)
	return func(obj map[string]any) error {
		required := wtobArtifactMembers
		if v2 {
			required = slices.Concat(wtobArtifactMembers, wtobDocumentExtras)
		}
		if err := wtobExactMembers("WB-11a", obj, required, []string{"role", "approval", "deleted_at", "deleted_by"}); err != nil {
			return err
		}
		columns := slices.DeleteFunc(slices.Clone(wtobArtifactMembers), func(m string) bool { return m == "versions" || m == "write_recipients" })
		if err := wtobBindMembers("WB-11a", obj, after, columns, wtobArtifactAliases); err != nil {
			return err
		}
		return wtobDocumentVersions("WB-11a", obj, v2)
	}, nil
}

// wtobDocumentVersions holds a document object's version members to its versions list.
func wtobDocumentVersions(id string, obj map[string]any, v2 bool) error {
	versions, ok := obj["versions"].([]any)
	if !ok {
		return fmt.Errorf("%s requires versions to be a list", id)
	}
	if !v2 {
		return nil
	}
	if obj["unsettled"] != nil {
		return fmt.Errorf("%s requires unsettled null", id)
	}
	if count, _ := obj["version_count"].(json.Number); count.String() != strconv.Itoa(len(versions)) {
		return fmt.Errorf("%s requires version_count to count the versions", id)
	}
	return nil
}

// wtobRefusedWriteRule is the answer of a write W's gate refused and B handled: W's refusal checked
// by wBody, B's 200 object by bObject with WB-1's write_recipients, no challenge on B, and on a
// keyed write WB-4b's merged Vary.
func wtobRefusedWriteRule(id string, c *identifierWToBCase, wBody func(any) error, bObject func(map[string]any) error, want expectedWriteRecipients) identifierCompatibilityRule {
	rule := wtobRule(id)
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: c.W.Status, RightStatus: c.B.Status}
	rule.WireCheck = wtobFinalRecipientsWire(id)
	rule.UnwrapBody = func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if err := wBody(left); err != nil {
			return nil, nil, false, err
		}
		rObj, ok := right.(map[string]any)
		if !ok {
			return nil, nil, false, fmt.Errorf("%s requires B's object, got %T", id, right)
		}
		if err := validateWriteRecipients(rObj["write_recipients"], want, cfg.IDBinder); err != nil {
			return nil, nil, false, fmt.Errorf("%s positive contract at $.write_recipients: %w", id, err)
		}
		if err := bObject(rObj); err != nil {
			return nil, nil, false, err
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: id})
		return nil, nil, true, nil
	}
	if c.Origin == wtobReplayFresh {
		rule.HeaderChecks["Vary"] = wtobHeader(id, "Vary", wtobVaryLines, wtobVaryMerged)
	}
	return rule
}

func wtobWB11aAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRefusedWrite || !identifierWToBScopeRefusal(c.W) {
		return nil
	}
	rename := identifierWToBRoute(c, http.MethodPatch, "/api/v1/artifacts/{id}", "/api/v2/artifacts/{id}")
	if !wtobOnRoutes(c, identifierWB11aRoutes) {
		return nil
	}
	decision := wtobCommentDecision(c)
	if !rename && decision == "" {
		return nil
	}
	wBody := func(left any) error { return wtobScopeRefusalBody("WB-11a", left) }
	var rule identifierCompatibilityRule
	switch {
	case c.B.Status == http.StatusBadRequest && wtobActorEmpty(c):
		rule = wtobActorKindRule("WB-11a", c.W.Status, wBody)
	case c.B.Status == http.StatusOK && !wtobActorEmpty(c):
		want, _, err := wtobContractWant(c, true)
		if err != nil {
			return fmt.Errorf("WB-11a positive contract: %w", err)
		}
		if !want.Known || len(want.Items) != 0 || len(want.EventIDs) == 0 {
			return errors.New("WB-11a requires B's audience to be known, with no item and the write's event")
		}
		var object func(map[string]any) error
		if rename {
			object, err = wtobRenamedObject(c)
		} else {
			object, err = wtobCommentObject(c, decision)
		}
		if err != nil {
			return err
		}
		rule = wtobRefusedWriteRule("WB-11a", c, wBody, object, want)
	default:
		return nil
	}
	rule.HeaderChecks["Www-Authenticate"] = wtobHeader("WB-11a", "Www-Authenticate", []string{wtobScopeChallenge}, nil)
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB11aObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-12a: subscriber removal refuses a body actor that names another session ----

const wtobActorMismatchBody = `{"code":"ACTOR_SESSION_MISMATCH","error":"this request acts for a session of its own, and its actor names another session; GET /api/v1/whoami names the session its credential proved, and otherwise its session parameter names it"}` + "\n"

// wtobRemovalTakeOuts takes out of W's window the removal B refused: its subscription events, every
// publish of them, the interests read and unsubscribe of the path's session, and the issues and
// artifacts rows the removal advanced, which B's window does not hold.
func wtobRemovalTakeOuts(c *identifierWToBCase) ([]identifierWToBTakeOut, error) {
	w, b := c.W.RequestEffects, c.B.RequestEffects
	if !identifierRequestEffectsObserved(w) || !identifierRequestEffectsObserved(b) {
		return nil, nil
	}
	const entry = "WB-12a"
	var takeOuts []identifierWToBTakeOut
	removed := map[string]bool{}
	var eventRows []string
	for _, row := range w.Tables["events"] {
		after, _ := row.Columns["after"].(map[string]any)
		kind, _ := after["type"].(string)
		if row.Columns["operation"] != "added" {
			continue
		}
		if !strings.HasPrefix(kind, "subscription.") {
			return nil, fmt.Errorf("W's removal appended an event of type %s, no subscription event", kind)
		}
		number, _ := after["id"].(json.Number)
		removed["dispatch-"+number.String()] = true
		eventRows = append(eventRows, row.Key)
	}
	if len(eventRows) == 0 {
		return nil, errors.New("W's window holds no event of the removal B refused")
	}
	takeOuts = append(takeOuts, identifierWToBTakeOut{Entry: entry, Source: entry + ":removal-events", Side: 0, Table: "events", Rows: eventRows})
	var publishes []int
	for i, call := range w.Calls["nats"] {
		data, _ := call["data"].(map[string]any)
		envelope, _ := data["json"].(map[string]any)
		eventID, _ := envelope["event_id"].(string)
		if removed[eventID] {
			publishes = append(publishes, i)
		}
	}
	if len(publishes) > 0 {
		takeOuts = append(takeOuts, identifierWToBTakeOut{Entry: entry, Source: entry + ":removal-publishes", Side: 0, Log: "nats", Calls: publishes,
			Probes: map[string]int64{"nats_stream_head": int64(len(publishes))}})
	}
	session := wtobPathSegment(c, 0)
	read, unsubscribe := -1, -1
	for i, call := range w.Calls["listener"] {
		path, _ := call["path"].(string)
		switch {
		case call["method"] == http.MethodGet && path == "/v1/interests/"+session && read < 0:
			read = i
		case call["method"] == http.MethodPost && path == "/v1/interests/unsubscribe" && unsubscribe < 0:
			unsubscribe = i
		}
	}
	if read < 0 || unsubscribe < 0 {
		return nil, errors.New("W's removal made no interests read and unsubscribe of the path's session")
	}
	takeOuts = append(takeOuts, identifierWToBTakeOut{Entry: entry, Source: entry + ":removal-listener-calls", Side: 0, Log: "listener", Calls: []int{read, unsubscribe},
		Probes: map[string]int64{"listener_requests": 2}})
	for _, table := range []string{"issues", "artifacts"} {
		bRows, _ := indexR4TableRows(b.Tables[table])
		var rows []string
		for _, row := range w.Tables[table] {
			if _, onB := bRows[row.Key]; !onB && row.Columns["operation"] == "changed" {
				rows = append(rows, row.Key)
			}
		}
		if len(rows) > 0 {
			takeOuts = append(takeOuts, identifierWToBTakeOut{Entry: entry, Source: entry + ":removal-" + table, Side: 0, Table: table, Rows: rows})
		}
	}
	return takeOuts, nil
}

// wtobRefusedRemovalRow is the /api/v2 key row of the refused removal: W's 204 committed, B's 403
// refusal kept with its Content-Type and no private recipients header, not committed. WB-4a's rule
// on the row's headers takes the copied headers.
func wtobRefusedRemovalRow(at string, bBody []byte) identifierWToBPathRule {
	rule := wtobRule("WB-12a")
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		w, wOK := left.(map[string]any)
		b, bOK := right.(map[string]any)
		if !wOK || !bOK {
			return nil, nil, false, errors.New("WB-12a requires both key rows")
		}
		wStatus, _ := w["status"].(json.Number)
		bStatus, _ := b["status"].(json.Number)
		wResponse, _ := w["response"].(map[string]any)
		bResponse, _ := b["response"].(map[string]any)
		wRaw, _ := identifierEffectBytes(wResponse["raw"])
		bRaw, _ := identifierEffectBytes(bResponse["raw"])
		bHeaders, _ := b["headers"].(map[string]any)
		wHeaders, _ := w["headers"].(map[string]any)
		contentType, _ := wtobLines(bHeaders["Content-Type"])
		_, wContentType := wHeaders["Content-Type"]
		_, private := bHeaders[wtobPrivateRecipients]
		switch {
		case wStatus.String() != "204" || len(wRaw) != 0 || w["committed_at"] == nil:
			return nil, nil, false, errors.New("WB-12a requires W's row to keep its empty 204, committed")
		case bStatus.String() != "403" || !bytes.Equal(bRaw, bBody) || b["committed_at"] != nil:
			return nil, nil, false, errors.New("WB-12a requires B's row to keep its 403 refusal, not committed")
		case !jsonEqualExact(bResponse["json"], identifierDecodedBody(identifierObservedAnswer{Body: bBody})):
			return nil, nil, false, errors.New("WB-12a requires B's stored response JSON to hold its refusal's code and error")
		case !slices.Equal(contentType, wtobJSONLine) || wContentType || private:
			return nil, nil, false, errors.New("WB-12a requires B's stored headers to carry the refusal's Content-Type and no private recipients header")
		}
		normal := maps.Clone(b)
		normal["status"], normal["response"], normal["committed_at"] = w["status"], w["response"], w["committed_at"]
		normal["headers"] = wtobWithout(bHeaders, "Content-Type")
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: at, Kind: "compat", Source: "WB-12a"})
		return w, normal, false, nil
	}
	return identifierWToBPathRule{At: at, Rule: rule}
}

func wtobWB12aAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRefusal || c.Origin != wtobReplayNone && c.Origin != wtobReplayFresh || !wtobOnRoutes(c, identifierWB12bRoutes) {
		return nil
	}
	_, actor, hasActor := wtobBodyActor(c)
	if c.Request.Credential != credBrokerPerson || c.Request.ProvedSession == "" || !hasActor || actor == c.Request.ProvedSession {
		return nil
	}
	if c.W.Status != http.StatusNoContent || len(c.W.Body) != 0 || c.B.Status != http.StatusForbidden {
		return nil
	}
	rule := wtobRule("WB-12a")
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: http.StatusNoContent, RightStatus: http.StatusForbidden}
	rule.AllowCanonicalEnvelope = true
	rule.WireCheck = func(_, right identifierObservedAnswer, _ *identifierComparisonResult) error {
		if string(right.Body) != wtobActorMismatchBody {
			return fmt.Errorf("WB-12a requires B's exact %d-byte ACTOR_SESSION_MISMATCH refusal", len(wtobActorMismatchBody))
		}
		return nil
	}
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if left != nil {
			return nil, nil, false, errors.New("WB-12a requires W's empty 204")
		}
		if !jsonEqualExact(right, identifierDecodedBody(identifierObservedAnswer{Body: []byte(wtobActorMismatchBody)})) {
			return nil, nil, false, errors.New("WB-12a requires B's exact ACTOR_SESSION_MISMATCH refusal")
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-12a"})
		return nil, nil, true, nil
	}
	rule.HeaderChecks["Content-Type"] = wtobHeader("WB-12a", "Content-Type", nil, wtobJSONLine)
	rule.HeaderChecks["Content-Length"] = wtobHeader("WB-12a", "Content-Length", nil, []string{strconv.Itoa(len(wtobActorMismatchBody))})
	out.Answer = append(out.Answer, rule)
	takeOuts, err := wtobRemovalTakeOuts(c)
	if err != nil {
		return fmt.Errorf("WB-12a take-out: %w", err)
	}
	out.TakeOuts = append(out.TakeOuts, takeOuts...)
	if key, _, _, ok := wtobKeyRows(c); ok {
		out.Paths = append(out.Paths, wtobRefusedRemovalRow(r4TableLocation("request_keys", key, "after").canonicalPath(), c.B.Body))
	}
	return nil
}

func wtobWB12aObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-12b: an agent removes its own subscription without the person scope ----

const wtobScopeRefusalBytes = `{"code":"OAUTH_SCOPE_REQUIRED","error":"` + wtobScopeText + `"}` + "\n"

func wtobWB12bAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRefusedWrite || !wtobOnRoutes(c, identifierWB12bRoutes) || !identifierWToBScopeRefusal(c.W) || c.Request.Credential != credSharedAgent {
		return nil
	}
	wBody := func(left any) error { return wtobScopeRefusalBody("WB-12b", left) }
	keyed := c.Origin == wtobReplayFresh
	var rule identifierCompatibilityRule
	switch c.B.Status {
	case http.StatusNoContent:
		if c.Request.ProvedSession == "" || wtobPathSegment(c, 0) != c.Request.ProvedSession {
			return nil
		}
		rule = wtobEmptyAnswerRule("WB-12b", c, wBody)
	case http.StatusNotFound:
		rule = wtobRule("WB-12b")
		rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: c.W.Status, RightStatus: http.StatusNotFound}
		rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			if err := wBody(left); err != nil {
				return nil, nil, false, err
			}
			rObj, ok := right.(map[string]any)
			if !ok || len(rObj) != 2 || rObj["code"] != "SUBSCRIBER_NOT_FOUND" || rObj["error"] != wtobNotSubscribedText {
				return nil, nil, false, errors.New("WB-12b requires B's exact SUBSCRIBER_NOT_FOUND refusal")
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-12b"})
			return nil, nil, true, nil
		}
	case http.StatusBadRequest:
		if kind, id, ok := wtobBodyActor(c); ok && kind == "session" && strings.TrimSpace(id) != "" {
			return nil
		}
		rule = wtobActorKindRule("WB-12b", c.W.Status, wBody)
	default:
		return nil
	}
	if c.B.Status != http.StatusNoContent && keyed {
		rule.HeaderChecks["Vary"] = wtobHeader("WB-12b", "Vary", wtobVaryLines, wtobVaryMerged)
	}
	rule.HeaderChecks["Www-Authenticate"] = wtobHeader("WB-12b", "Www-Authenticate", []string{wtobScopeChallenge}, nil)
	out.Answer = append(out.Answer, rule)
	return nil
}

// wtobEmptyAnswerRule is B's empty 204 to a write W's gate refused with its JSON refusal: no body,
// Content-Type, Content-Length, trailing LF or challenge on B, and Vary as one merged line with
// Prefer, which an unkeyed 204 (WB-2) and a keyed one (WB-4c) send alike.
func wtobEmptyAnswerRule(id string, c *identifierWToBCase, wBody func(any) error) identifierCompatibilityRule {
	rule := wtobRule(id)
	rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: c.W.Status, RightStatus: http.StatusNoContent}
	rule.AllowCanonicalEnvelope = true
	rule.WireCheck = func(left, right identifierObservedAnswer, _ *identifierComparisonResult) error {
		if string(left.Body) != wtobScopeRefusalBytes {
			return fmt.Errorf("%s requires W's exact %d-byte OAUTH_SCOPE_REQUIRED refusal", id, len(wtobScopeRefusalBytes))
		}
		if len(right.Body) != 0 {
			return fmt.Errorf("%s requires B's 204 to be empty", id)
		}
		return nil
	}
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if err := wBody(left); err != nil {
			return nil, nil, false, err
		}
		if right != nil {
			return nil, nil, false, fmt.Errorf("%s requires B's empty 204", id)
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: id})
		return nil, nil, true, nil
	}
	rule.HeaderChecks["Content-Type"] = wtobHeader(id, "Content-Type", wtobJSONLine, nil)
	rule.HeaderChecks["Content-Length"] = wtobHeader(id, "Content-Length", []string{strconv.Itoa(len(wtobScopeRefusalBytes))}, nil)
	rule.HeaderChecks["Vary"] = wtobHeader(id, "Vary", wtobVaryLines, wtobVaryMergedPrefer)
	return rule
}

func wtobWB12bObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-12c: subscriber and new-route refusals carry B's own texts ----

const (
	wtobNotSubscribedText = "session is not subscribed"
	wtobActorKindText     = "bearer callers require actor.kind session"
	wtobSessionParamText  = "this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session"
	wtobRefillingText     = "The agent list is refilling. Try again in a moment."
	// errListenerSilence, api/issue_route_status.go:104: a stored silence the process did not fetch.
	wtobListenerSilenceText = "envoy listener unavailable: the listener did not answer Dispatch's last read of its sessions"
)

// The 404, ACTOR_KIND and new-route texts are checked inside the rules of WB-12b, WB-11a, WB-14a,
// WB-14b and WB-9a, which own those answers whole; this builder owns the one refusal no route entry
// answers: another session's subscription removed without the person scope.
func wtobWB12cAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRefusal && c.Shape != wtobShapeRefusedWrite || c.Origin != wtobReplayNone && c.Origin != wtobReplayFresh {
		return nil
	}
	if !wtobOnRoutes(c, identifierWB12bRoutes) || !identifierWToBScopeRefusal(c.W) || c.B.Status != http.StatusForbidden {
		return nil
	}
	session := wtobPathSegment(c, 0)
	if c.Request.ProvedSession == "" || session == c.Request.ProvedSession {
		return nil
	}
	wantB := fmt.Sprintf("a session may remove only its own subscription; removing session %s's needs the person scope", session)
	rule := wtobRule("WB-12c")
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		lObj, lOK := left.(map[string]any)
		rObj, rOK := right.(map[string]any)
		if !lOK || !rOK || lObj["error"] != wtobScopeText || rObj["error"] != wantB {
			return nil, nil, false, errors.New("WB-12c requires W's scope text and B's own-subscription text naming the path's session")
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$.error", Kind: "compat", Source: "WB-12c"})
		return wtobWithout(lObj, "error"), wtobWithout(rObj, "error"), false, nil
	}
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB12cObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-14a: documents gain a restore route ----

var wtobRestoreMembers = []string{"approval", "kind", "name", "primary", "project", "ref_key", "session_id", "slug", "versions",
	"created_by", "created_at", "id", "issue_key", "write_recipients"}

// wtobRestoredObject holds B's restored document to its artifacts row where B's window holds it,
// and otherwise to the path's document and the fixture's project.
func wtobRestoredObject(c *identifierWToBCase) func(map[string]any) error {
	documentID := wtobPathSegment(c, 1)
	after, haveRow := wtobAfterImage(c.B.RequestEffects, "artifacts", documentID)
	return func(obj map[string]any) error {
		if err := wtobExactMembers("WB-14a", obj, wtobRestoreMembers, nil); err != nil {
			return err
		}
		if haveRow {
			columns := slices.DeleteFunc(slices.Clone(wtobRestoreMembers), func(m string) bool {
				return m == "approval" || m == "versions" || m == "write_recipients"
			})
			if err := wtobBindMembers("WB-14a", obj, after, columns, wtobArtifactAliases); err != nil {
				return err
			}
		} else if obj["id"] != documentID || c.Fixture.Project != "" && obj["project"] != c.Fixture.Project {
			return errors.New("WB-14a requires the restored document to be the path's, in the fixture's project")
		}
		if _, isApproval := obj["approval"].(map[string]any); !isApproval {
			return errors.New("WB-14a requires an approval object")
		}
		return wtobDocumentVersions("WB-14a", obj, false)
	}
}

func wtobWB14aAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRefusedWrite || !wtobOnRoutes(c, identifierWB14aRoutes) || !identifierWToBRouterNotFound(c.W) {
		return nil
	}
	wBody := func(left any) error {
		if !identifierWToBRouterNotFound(c.W) || left == nil {
			return errors.New("WB-14a requires W's router 404")
		}
		return nil
	}
	var rule identifierCompatibilityRule
	switch {
	case c.B.Status == http.StatusBadRequest && wtobActorEmpty(c):
		rule = wtobActorKindRule("WB-14a", c.W.Status, wBody)
	case c.B.Status == http.StatusOK && !wtobActorEmpty(c):
		want, _, err := wtobContractWant(c, true)
		if err != nil {
			return fmt.Errorf("WB-14a positive contract: %w", err)
		}
		rule = wtobRefusedWriteRule("WB-14a", c, wBody, wtobRestoredObject(c), want)
	default:
		return nil
	}
	vary := wtobVaryLines
	if c.Origin == wtobReplayFresh {
		vary = wtobVaryMerged
	}
	rule.HeaderChecks["Vary"] = wtobHeader("WB-14a", "Vary", nil, vary)
	if wtobV1(c) {
		rule.HeaderChecks["Link"] = wtobHeader("WB-14a", "Link", []string{wtobLinkV1Index}, []string{wtobV1Successor(c)})
	}
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB14aObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-14b: agents and people delete documents without the person scope ----

func wtobWB14bAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRefusedWrite || !wtobOnRoutes(c, identifierWB14bRoutes) || !identifierWToBScopeRefusal(c.W) {
		return nil
	}
	wBody := func(left any) error { return wtobScopeRefusalBody("WB-14b", left) }
	var rule identifierCompatibilityRule
	switch {
	case c.B.Status == http.StatusNoContent && !wtobActorEmpty(c):
		rule = wtobEmptyAnswerRule("WB-14b", c, wBody)
	case c.B.Status == http.StatusBadRequest && wtobActorEmpty(c):
		rule = wtobActorKindRule("WB-14b", c.W.Status, wBody)
	default:
		return nil
	}
	rule.HeaderChecks["Www-Authenticate"] = wtobHeader("WB-14b", "Www-Authenticate", []string{wtobScopeChallenge}, nil)
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB14bObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

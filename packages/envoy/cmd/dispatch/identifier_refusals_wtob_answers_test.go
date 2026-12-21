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
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/fold"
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
// actor id B refuses as ACTOR_KIND (api/server.go:2096-2098).
func wtobActorEmpty(c *identifierWToBCase) bool {
	_, id, ok := wtobBodyActor(c)
	return ok && strings.TrimSpace(id) == ""
}

// wtobV1Successor is the /api/v1 Link a route served at both versions gives: "</api/v2", the
// route's pattern with each path value written as url.PathEscape of the value the router decoded
// (r.PathValue), then the rel (fill and writeParts, api/v1_successor.go:255-295). A value the
// request spells another way, such as a lowercase %0d, comes out in url.PathEscape's spelling.
func wtobV1Successor(c *identifierWToBCase) string {
	pattern := strings.Split(strings.TrimPrefix(c.Request.Pattern, "/api/v1"), "/")
	path := strings.Split(strings.TrimPrefix(c.Request.Path, "/api/v1"), "/")
	var text strings.Builder
	text.WriteString("</api/v2")
	for i, segment := range pattern {
		if i > 0 {
			text.WriteByte('/')
		}
		name, isValue := strings.CutPrefix(segment, "{")
		if !isValue || i >= len(path) {
			text.WriteString(segment)
			continue
		}
		raw := path[i]
		if strings.HasSuffix(name, "...}") {
			raw = strings.Join(path[i:], "/")
		}
		value, err := url.PathUnescape(raw)
		if err != nil {
			value = raw
		}
		text.WriteString(url.PathEscape(value))
	}
	text.WriteString(`>; rel="successor-version"`)
	return text.String()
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
	issueKey     string
	actor        map[string]any
	notify       bool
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
		ev.issueKey, _ = after["issue_key"].(string)
		ev.actor, _ = after["actor"].(map[string]any)
		ev.notify, _ = after["notify"].(bool)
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

// errWtobGap marks a value the list leaves a gap: a builder that meets it gives no rule, so the
// strict comparison fails it.
var errWtobGap = errors.New("a recipient the list leaves a gap")

// wtobFollowerAsk is the ask whose followers ev's follower routes reach (addFollowerRoutes,
// outbox/publisher.go:1496-1524), "" where it takes none.
func wtobFollowerAsk(ev wtobEvent) string {
	id, _ := ev.payload["id"].(string)
	switch ev.kind {
	case "ask.edited", "ask.resolved":
		if quiet, _ := ev.payload["quiet"].(bool); !quiet {
			return id
		}
	case "ask.answered", "ask.handed_back":
		return id
	case "comment.created", "comment.resolved", "comment.reopened", "comment.edited", "comment.deleted":
		askID, _ := ev.payload["ask_id"].(string)
		return askID
	}
	return ""
}

// wtobGapRoute reports whether session's copy of ev may come from a route WB-11b leaves a gap on a
// write W refused and B handles (the classifier's refused-write shape): a Notify copy of a
// person's event (its route, claimant, primary-document author and author routes,
// outbox/publisher.go:1356-1369), a follower route (:1496-1524) or an answer party (:1540-1556).
// The outbox adds a subject once per event, so a copy a permitted route could also have carried is
// still a gap. In any other state the copy is a routed session, which the contract's patterns
// judge.
func wtobGapRoute(c *identifierWToBCase, ev wtobEvent, session string) (bool, error) {
	if c.Shape != wtobShapeRefusedWrite {
		return false, nil
	}
	target, _ := ev.payload["target"].(string)
	targeted := (ev.kind == "message.created" || ev.kind == "message.answered") && target != ""
	if ev.notify && !targeted && ev.actor["kind"] == "user" {
		return true, nil
	}
	if ev.kind == "ask.answered" {
		targets, _ := ev.payload["named_targets"].([]any)
		for _, named := range targets {
			text, _ := named.(string)
			if route, err := model.ParseRoute(text); err == nil && route.Kind == "session" && route.ID == session {
				return true, nil
			}
		}
	}
	askID := wtobFollowerAsk(ev)
	if askID == "" || ev.actor["kind"] == "session" && ev.actor["id"] == session {
		return false, nil
	}
	followers, err := wtobAfterWhere(c, "ask_followers", "ask_id", askID)
	if err != nil {
		return false, fmt.Errorf("event %d takes follower routes: %w", ev.id, err)
	}
	return slices.ContainsFunc(followers, func(row map[string]any) bool { return row["session_id"] == session }), nil
}

// wtobRoutedSessions is the session of each agent subject the outbox selects for ev
// (outbox/write_recipients.go:95-103): those its published_destinations record, in their order,
// then each whose subject the publisher refused before sending (wtobRefusedSubject) and so never
// recorded, where WB-1 binds that session to a value of its own. For a subscription.removed or
// follower event, that is the payload's session_id: B takes that route from payload.session_id
// (outbox/publisher.go:1884-1890 at B) inside addAuthorRoutes, which selectEventDestinations calls
// only for an event with Notify true and whose recipient filter drops the actor's own session; it
// is the last route these event types take, as they take no follower route, answer party or
// previous claimant. For an ask.answered, list v3's amendment, pending its approval, binds each
// refused follower to its row (wtobRefusedFollowers). A refused subject of any other event's route
// stays unbound, so its routed item fails.
func wtobRoutedSessions(c *identifierWToBCase, ev wtobEvent) ([]string, error) {
	var sessions []string
	for _, subject := range ev.destinations {
		if session, ok := strings.CutPrefix(subject, contracts.AgentTopicPrefix); ok {
			sessions = append(sessions, session)
		}
	}
	switch ev.kind {
	case "subscription.removed", "ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed":
		session, _ := ev.payload["session_id"].(string)
		if ev.notify && session != "" && (ev.actor["kind"] != "session" || ev.actor["id"] != session) && wtobRefusedSubject(contracts.LegacyAgentSubject(session)) {
			sessions = append(sessions, session)
		}
	case "ask.answered":
		refused, err := wtobRefusedFollowers(c, ev)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, refused...)
	}
	return sessions, nil
}

// wtobRefusedFollowers is each follower of the ask an ask.answered answers whose agent subject the
// publisher refused, in the order B reads them (loadFollowers, outbox/lookups.go:435-439 at B: by
// since, then session_id): the ask_followers rows of payload.id in B's snapshot before the window,
// less the actor's own session, which addFollowerRoutes leaves out (outbox/publisher.go:1498-1517
// at B). Each row gives one session, so a row binds one item at most, and a row the window added
// binds none. A snapshot that read no ask_followers holds no row to bind one to, so B's item of a
// refused follower stays unbound there and fails.
func wtobRefusedFollowers(c *identifierWToBCase, ev wtobEvent) ([]string, error) {
	if _, read := c.RightAfter["ask_followers"]; !read {
		return nil, nil
	}
	rows, err := wtobBeforeRows(c, "ask_followers")
	if err != nil {
		return nil, fmt.Errorf("event %d takes follower routes: %w", ev.id, err)
	}
	type follower struct {
		since   time.Time
		session string
	}
	var followers []follower
	askID, _ := ev.payload["id"].(string)
	for _, row := range rows {
		session, _ := row["session_id"].(string)
		if askID == "" || row["ask_id"] != askID || session == "" || ev.actor["kind"] == "session" && ev.actor["id"] == session ||
			!wtobRefusedSubject(contracts.LegacyAgentSubject(session)) {
			continue
		}
		text, _ := row["since"].(string)
		since, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			return nil, fmt.Errorf("event %d takes follower routes: ask_followers row of ask %s holds since %q: %w", ev.id, askID, text, err)
		}
		followers = append(followers, follower{since: since, session: session})
	}
	slices.SortFunc(followers, func(a, b follower) int {
		return cmp.Or(a.since.Compare(b.since), cmp.Compare(a.session, b.session))
	})
	sessions := make([]string, len(followers))
	for i, f := range followers {
		sessions[i] = f.session
	}
	return sessions, nil
}

// wtobBeforeRows is each row of table as B's snapshot before the window read it: the after
// snapshot's rows with the window's own changes to table undone. The table guard holds a table
// outside the window's compared set unchanged across it, so its delta names no change.
func wtobBeforeRows(c *identifierWToBCase, table string) ([]map[string]any, error) {
	rows, err := wtobAfterRows(c, table)
	if err != nil {
		return nil, err
	}
	for _, change := range c.B.RequestEffects.Tables[table] {
		if after, ok := change.Columns["after"].(map[string]any); ok {
			at := slices.IndexFunc(rows, func(row map[string]any) bool { return jsonEqualExact(row, after) })
			if at < 0 {
				return nil, fmt.Errorf("B's after snapshot holds no %s row %s as its window left it", table, change.Key)
			}
			rows = slices.Delete(rows, at, at+1)
		}
		if before, ok := change.Columns["before"].(map[string]any); ok {
			rows = append(rows, before)
		}
	}
	return rows, nil
}

// wtobMaxSubjectBytes bounds a subject the bus publishes on (maxSubjectBytes,
// internal/bus/nats.go:3699 at B).
const wtobMaxSubjectBytes = 4<<10 - 64

// wtobRefusedSubject reports whether the bus refuses subject before sending it (checkSubject,
// internal/bus/nats.go:3703-3711 at B): one past wtobMaxSubjectBytes (ErrTooLarge, :3608-3613),
// and one NATS does not accept, empty or holding whitespace or an empty token (validSubject,
// :3715-3718).
func wtobRefusedSubject(subject string) bool {
	return len(subject) > wtobMaxSubjectBytes || subject == "" || subject[0] == '.' || subject[len(subject)-1] == '.' ||
		strings.Contains(subject, "..") || strings.ContainsAny(subject, " \t\r\n")
}

// wtobThreadEvent reports whether person-inbox read (1) covers ev: the repliers of its thread
// (api/write_recipients.go:600-635).
func wtobThreadEvent(ev wtobEvent) bool {
	id, _ := ev.payload["id"].(string)
	switch ev.kind {
	case "comment.created", "comment.answered", "ask.answered", "message.created", "message.answered":
		return id != ""
	}
	return false
}

// wtobDirectThreadEvent reports whether person-inbox read (2) covers ev: a session's message
// created or answered on no issue, whose direct thread's root author it names
// (api/write_recipients.go:640-645 at 58d974a3).
func wtobDirectThreadEvent(ev wtobEvent) bool {
	return (ev.kind == "message.created" || ev.kind == "message.answered") && ev.issueKey == "" && ev.actor["kind"] == "session"
}

// wtobDirectRootPerson is read (2) of ev from the direct message the case sent
// (identifierWToBFixture.DirectRoot), "" where it names none.
func wtobDirectRootPerson(c *identifierWToBCase, ev wtobEvent) string {
	if !wtobDirectThreadEvent(ev) {
		return ""
	}
	return wtobRootAuthor(c.Fixture.DirectRoot)
}

// wtobRootAuthor is the login read (2) names for a session's reply in root's thread, "" where it
// names none. Since 03c2c5a9f2 (#11330), B names the root's author for a reply by any session,
// where the root targets a session, unless the root's body starts with '/' or '!' and a delivery
// of it was accepted as a user turn (myAgentRootFilter, api/replies_agent.go:118-131 at 58d974a3).
func wtobRootAuthor(root *identifierWToBDirectRoot) string {
	if root == nil || !strings.HasPrefix(root.Target, "session:") {
		return ""
	}
	if root.TakenAsTurn && (strings.HasPrefix(root.Body, "/") || strings.HasPrefix(root.Body, "!")) {
		return ""
	}
	return strings.ToLower(root.Author)
}

// wtobAskedOfAsk is the ask whose asked-of person read (3) names for ev, "" where it names none:
// an ask event's own id, never the ask_id a follower event's payload holds, and any other event's
// ask_id (api/write_recipients.go:408-416).
func wtobAskedOfAsk(ev wtobEvent) string {
	key := "ask_id"
	if strings.HasPrefix(ev.kind, "ask.") {
		key = "id"
	}
	id, _ := ev.payload[key].(string)
	return id
}

// wtobEventThread is the thread whose user_threads rows read (1) reads: a comment's ask, the
// comment it replies to, or itself (commentThread, api/thread_logins.go:36-44), and a message's
// thread root up in_reply_to (messageThreadCTE, api/messages.go:986-991).
func wtobEventThread(c *identifierWToBCase, ev wtobEvent) (string, error) {
	id, _ := ev.payload["id"].(string)
	if ev.kind != "message.created" && ev.kind != "message.answered" {
		askID, _ := ev.payload["ask_id"].(string)
		replyTo, _ := ev.payload["reply_to"].(string)
		return cmp.Or(askID, replyTo, id), nil
	}
	messages, err := wtobAfterRows(c, "messages")
	if err != nil {
		return "", fmt.Errorf("read (1) of message event %d walks its thread: %w", ev.id, err)
	}
	parents := map[string]any{}
	for _, row := range messages {
		if key, ok := row["id"].(string); ok {
			parents[key] = row["in_reply_to"]
		}
	}
	for range len(parents) + 1 {
		parent, ok := parents[id]
		if !ok {
			return "", fmt.Errorf("read (1) of message event %d: B's after snapshot holds no messages row %s", ev.id, id)
		}
		next, isReply := parent.(string)
		if !isReply {
			return id, nil
		}
		id = next
	}
	return "", fmt.Errorf("read (1) of message event %d: its thread does not end", ev.id)
}

// wtobEventWriter is the login read (1) leaves out: a person writer's canonical login, or an
// answered ask's answering user (api/write_recipients.go:602-612).
func wtobEventWriter(ev wtobEvent) string {
	writer := ""
	if id, _ := ev.actor["id"].(string); ev.actor["kind"] == "user" {
		writer = fold.Login(id)
	}
	if answer, _ := ev.payload["answer"].(map[string]any); ev.kind == "ask.answered" {
		if user, _ := answer["user"].(string); user != "" {
			writer = fold.Login(user)
		}
	}
	return writer
}

// wtobPersonInbox is the logins whose Inbox ev reaches, in B's order: read (1), read (2), then read
// (3). Read (1) comes from B's after snapshot of user_threads (wtobThreadRepliers) and read (3) from
// its after snapshot of asks (wtobAskedOfPerson), each where the snapshot read that table. Read (2)
// comes from the case's direct root (wtobDirectRootPerson). The fixture's entry for the event names
// read (2) of a case that gives no direct root, and each read whose table the snapshot did not
// read; an event such a read covers that the fixture leaves out is an error naming the table.
func wtobPersonInbox(c *identifierWToBCase, ev wtobEvent) ([]string, error) {
	fixed, named := c.Fixture.InboxPerson[ev.id]
	thread, ask := wtobThreadEvent(ev), wtobAskedOfAsk(ev)
	_, threadsRead := c.RightAfter["user_threads"]
	_, asksRead := c.RightAfter["asks"]
	switch {
	case len(fixed) > 0 && !wtobDirectThreadEvent(ev) && (!thread || threadsRead) && (ask == "" || asksRead):
		return nil, fmt.Errorf("the fixture names a person inbox for event %d of type %s, which read (2) does not cover and whose other inbox reads come from B's after snapshot", ev.id, ev.kind)
	case thread && !threadsRead && !named:
		return nil, fmt.Errorf("person-inbox read (1) of event %d needs B's after snapshot of user_threads, or the fixture's logins for the event", ev.id)
	case ask != "" && !asksRead && !named:
		return nil, fmt.Errorf("person-inbox read (3) of event %d needs B's after snapshot of asks, or the fixture's logins for the event", ev.id)
	}
	var logins []string
	if thread && threadsRead {
		repliers, err := wtobThreadRepliers(c, ev)
		if err != nil {
			return nil, err
		}
		logins = repliers
	}
	logins = append(logins, fixed...)
	if person := wtobDirectRootPerson(c, ev); person != "" {
		logins = append(logins, person)
	}
	if ask != "" && asksRead {
		person, err := wtobAskedOfPerson(c, ev, ask)
		if err != nil {
			return nil, err
		}
		if person != "" {
			logins = append(logins, person)
		}
	}
	return logins, nil
}

// wtobThreadRepliers is read (1) of ev from B's after snapshot of user_threads: each replier of the
// event's thread whose row is not dismissed, other than the writer, in login order.
func wtobThreadRepliers(c *identifierWToBCase, ev wtobEvent) ([]string, error) {
	thread, err := wtobEventThread(c, ev)
	if err != nil {
		return nil, err
	}
	threads, err := wtobAfterRows(c, "user_threads")
	if err != nil {
		return nil, err
	}
	writer := wtobEventWriter(ev)
	var logins []string
	for _, row := range threads {
		login, _ := row["login"].(string)
		dismissed, hasDismissed := row["dismissed_at"]
		if !hasDismissed {
			return nil, errors.New("B's after snapshot of user_threads holds no dismissed_at, which read (1) filters on")
		}
		if row["thread_id"] == thread && row["replied_at"] != nil && dismissed == nil && login != writer {
			logins = append(logins, login)
		}
	}
	slices.Sort(logins)
	return logins, nil
}

// wtobAskedOfPerson is the login read (3) of ev names for ask id, "" where it names none
// (api/write_recipients.go:417-427): the ask's asked-of person, its own asked_of, else its issue's
// assignee, else the default assignee of the project of its issue or of its own document
// (askedOfPersonExpression, api/ask_rows.go:101), where the Inbox lists the ask (inboxListedAsks,
// api/inbox.go:109-111, with no project): an open ask, on an open issue where it has one. The ask,
// its document and its project are rows of B's after snapshot. Its issue is the row B's window
// wrote: appending an event on an issue changes the issue's row in the same statement
// (events/broker.go:275-277), and the event names its ask's issue.
func wtobAskedOfPerson(c *identifierWToBCase, ev wtobEvent, id string) (string, error) {
	failed := func(err error) (string, error) {
		return "", fmt.Errorf("person-inbox read (3) of event %d: %w", ev.id, err)
	}
	row, err := wtobAfterRow(c, "asks", "id", id)
	if err != nil {
		return failed(err)
	}
	ask, err := wtobColumns("asks", row, wtobSameNames("state", "asked_of", "issue_key", "artifact_id"))
	if err != nil {
		return failed(err)
	}
	// The Inbox holds the ask's node open as well as its row (askOpenOf). B writes an answer state on
	// the node only in the transaction that writes it on the row (asks.Settle), so an ask whose row
	// is not open is not listed, and one whose row is open has an open node.
	if ask["state"] != "open" {
		return "", nil
	}
	person, project := ask["asked_of"], any(nil)
	if key := ask["issue_key"]; key != nil {
		row, err := wtobWindowRow(c, "issues", "key", key)
		if err != nil {
			return failed(err)
		}
		issue, err := wtobColumns("issues", row, wtobSameNames("closed_at", "assignee", "project_key"))
		if err != nil {
			return failed(err)
		}
		if issue["closed_at"] != nil {
			return "", nil
		}
		if person == nil {
			person = issue["assignee"]
		}
		project = issue["project_key"]
	} else if person == nil {
		row, err := wtobAfterRow(c, "artifacts", "id", ask["artifact_id"])
		if err != nil {
			return failed(err)
		}
		document, err := wtobColumns("artifacts", row, wtobSameNames("project_key"))
		if err != nil {
			return failed(err)
		}
		project = document["project_key"]
	}
	if person == nil && project != nil {
		row, err := wtobAfterRow(c, "projects", "key", project)
		if err != nil {
			return failed(err)
		}
		owner, err := wtobColumns("projects", row, wtobSameNames("default_assignee"))
		if err != nil {
			return failed(err)
		}
		person = owner["default_assignee"]
	}
	login, isLogin := person.(string)
	if person != nil && !isLogin {
		return failed(fmt.Errorf("ask %s reaches %v, which is no login", id, person))
	}
	return login, nil
}

// wtobWindowRow is the after image of the one row of table whose column holds value among the rows
// B's window wrote: a compared table the list's builders do not keep whole
// (identifierWToBAfterTables) reaches them only so.
func wtobWindowRow(c *identifierWToBCase, table, column string, value any) (map[string]any, error) {
	rows := slices.DeleteFunc(wtobAddedRows(c.B.RequestEffects, table), func(row map[string]any) bool { return !jsonEqualExact(row[column], value) })
	if len(rows) != 1 {
		return nil, fmt.Errorf("B's window wrote %d %s rows whose %s is %v, want 1", len(rows), table, column, value)
	}
	return rows[0], nil
}

// wtobAfterRows is each row of table as B's after snapshot read it, every column decoded; a table
// the snapshot did not read is an error naming it, since nothing else holds the rows.
func wtobAfterRows(c *identifierWToBCase, table string) ([]map[string]any, error) {
	snapshot, read := c.RightAfter[table]
	if !read {
		return nil, fmt.Errorf("B's after snapshot holds no %s rows", table)
	}
	rows := make([]map[string]any, 0, len(snapshot.Rows))
	for _, key := range slices.Sorted(maps.Keys(snapshot.Rows)) {
		row := make(map[string]any, len(snapshot.Rows[key]))
		for column, raw := range snapshot.Rows[key] {
			value, err := decodeStrictJSON(raw)
			if err != nil {
				return nil, fmt.Errorf("decode %s.%s of B's after snapshot: %w", table, column, err)
			}
			row[column] = value
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// wtobAfterWhere is each row of table B's after snapshot read whose column holds value.
func wtobAfterWhere(c *identifierWToBCase, table, column string, value any) ([]map[string]any, error) {
	rows, err := wtobAfterRows(c, table)
	return slices.DeleteFunc(rows, func(row map[string]any) bool { return !jsonEqualExact(row[column], value) }), err
}

// wtobUnknownAudienceRoute reports whether B's handler marks the case's fresh write's audience
// unknown (partialWriteRecipients), at either version's path: an agent interrupt the session
// answered (api/agent_interrupts.go:157-160 at B); an ask rewrite that started its run
// (wtobRewriteStarted); or a new deploy, which B answers 201 (recordDeploy,
// api/results_deploys.go:131-136,193-199), since a build named again records nothing. The
// interrupt and rewrite rows are mounted at /api/v1 too (mountRow, api/routes_versions.go:679-695).
// The v2 deploy row is served at /api/v2 alone, and POST /api/v1/deploys is a declaration of its
// own (api/route_api_v1_deploys+post.go:10-12) whose createDeploy calls the same recordDeploy
// (api/results_deploys.go:92-111). A Define that sends a side question marks its audience unknown
// too (api/definitions.go:326-331), but the positive value contract gives that answer no value, so
// it stays outside.
func wtobUnknownAudienceRoute(c *identifierWToBCase) bool {
	switch {
	case identifierWToBRoute(c, http.MethodPost, "/api/v1/agents/{session_id}/interrupts", "/api/v2/agents/{session_id}/interrupts"):
		return true
	case identifierWToBRoute(c, http.MethodPost, wtobRewriteRoutes...):
		return wtobRewriteStarted(c)
	case identifierWToBRoute(c, http.MethodPost, "/api/v1/deploys", "/api/v2/deploys"):
		return c.B.Status == http.StatusCreated
	}
	return false
}

var wtobRewriteRoutes = []string{"/api/v1/asks/{id}/rewrites", "/api/v2/asks/{id}/rewrites"}

// wtobRewriteStarted reports whether B's answer to an ask rewrite says the request started its run
// (api/ask_rewrite.go:197-205 at B). A rewrite the ask's running run answers (:184-186) leaves its
// audience known, and the positive value contract gives that answer no value, so it is a gap.
func wtobRewriteStarted(c *identifierWToBCase) bool {
	answer, _ := wtobObject(c.B.Body)
	return answer["started"] == true
}

// wtobRewriteCaptured is the events of a started ask rewrite's window that B's answer captures:
// the one ask.rewriting event the handler appends and publishes
// (api/ask_rewrite.go:192-200 at B). The run the handler then starts detached from the request
// (:204) appends, on the server's own context (postContext), which holds no capture of the
// request, the rewrite's ask.edited on success (runAskRewrite, :320; applyAskRewrite, :541-543;
// writeAskEdit, api/asks.go:800) or its ask.rewrite_failed (failAskRewrite, :708-716), so such an
// event of the same ask after the rewriting one is left out. A window holding any other event, or
// not exactly one ask.rewriting event, keeps every event.
func wtobRewriteCaptured(events []wtobEvent) []wtobEvent {
	rewriting := slices.IndexFunc(events, func(ev wtobEvent) bool { return ev.kind == "ask.rewriting" })
	if rewriting < 0 {
		return events
	}
	ask, _ := events[rewriting].payload["id"].(string)
	for i, ev := range events {
		id, _ := ev.payload["id"].(string)
		run := i > rewriting && ask != "" && id == ask && (ev.kind == "ask.edited" || ev.kind == "ask.rewrite_failed")
		if i != rewriting && !run {
			return events
		}
	}
	return events[rewriting : rewriting+1]
}

// wtobOnRoutes reports whether the case's request is on one of routes, by method and pattern.
func wtobOnRoutes(c *identifierWToBCase, routes []identifierWToBRouteKey) bool {
	return slices.Contains(routes, identifierWToBRouteKey{Method: c.Request.Method, Pattern: c.Request.Pattern})
}

// wtobPatterns is a set of the patterns census 10 added to the positive value contract. Every
// surface admits the v1 patterns (empty known audience, known event with no recipient,
// subscriber, direct message); the list extends each census-10 pattern to named surfaces only.
type wtobPatterns uint

const (
	wtobRoutedPattern wtobPatterns = 1 << iota
	wtobPersonPattern
	wtobRoutedPersonPattern
	wtobAttemptedPattern
	wtobRolePattern
	wtobFreshUnknownPattern
	wtobOwnRemovalPattern
	wtobKeptRolePattern
	wtobPendingRolePattern
	wtobRoutedAttemptedPattern
	wtobInterestReadsFailedPattern
	wtobPlannedAttemptsPattern
	wtobUnresolvedRolePattern

	wtobV1Patterns wtobPatterns = 0
	// wtobCensus10Patterns is every census-10 pattern, which the list extends to WB-1 and to the
	// private recipients header of WB-11b's and WB-12b's kept 204 rows; WB-11a's and WB-14a's
	// answers check their value under the same set.
	wtobCensus10Patterns = wtobRoutedPattern | wtobPersonPattern | wtobRoutedPersonPattern | wtobAttemptedPattern | wtobRolePattern | wtobFreshUnknownPattern | wtobOwnRemovalPattern
	// wtobWB4cHeaderPatterns is the routed session alone, which the list extends to WB-4c's private
	// header on a fresh keyed 204 without the preference.
	wtobWB4cHeaderPatterns = wtobRoutedPattern
	// wtobWB1Patterns are the census-10 patterns and list v3's, which only WB-1 admits: the kept
	// role and the pending role (wtobKeptRole, wtobPendingRole), a routed session then an
	// attempted one or the held role's attempt, the unknown audience of a stack whose interest reads
	// fail (wtobInterestReadsFailedAudience), the attempts a case's inputs plan, to a session or a
	// role (wtobPlannedAttempts), and the role whose resolution the case withheld (wtobUnresolvedRole).
	wtobWB1Patterns = wtobCensus10Patterns | wtobKeptRolePattern | wtobPendingRolePattern | wtobRoutedAttemptedPattern | wtobInterestReadsFailedPattern |
		wtobPlannedAttemptsPattern | wtobUnresolvedRolePattern
)

func (p wtobPatterns) has(pattern wtobPatterns) bool { return p&pattern != 0 }

// wtobContractWant is the write_recipients value of the positive value contract for B's write
// answer, never read from that answer: the case's fixture recipients or its prediction from its
// inputs (wtobPredictedWant); a case that gives neither still takes the rows B stored for the write,
// in the order writeRecipients adds items (api/write_recipients.go:265-293): per event, its routed
// sessions (wtobRoutedSessions, outbox/write_recipients.go:102), its recorded attempts, then its
// person inbox. It names the captured pattern the value is, among the v1 patterns and those admits
// holds.
func wtobContractWant(c *identifierWToBCase, admits wtobPatterns) (expectedWriteRecipients, string, error) {
	_, fixed := wtobFixtureRecipients(c)
	if _, predicted := c.Fixture.Predicted[c.Answer]; fixed || predicted {
		want, err := wtobPredictedWant(c)
		if err != nil {
			return want, "", err
		}
		pattern, err := wtobContractPattern(c, want, admits)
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
	if identifierWToBRoute(c, http.MethodPost, wtobRewriteRoutes...) && wtobRewriteStarted(c) {
		events = wtobRewriteCaptured(events)
	}
	messageTargets := map[string]string{}
	// A broadcast's write opens each recipient's attempt 1 as pending (api/broadcasts.go:564-566)
	// and answers before its delivery runs, detached from the request (:267-268). So B's answer
	// reads that attempt as the write opened it, and the delivery's later attempts, states and
	// message.delivery receipts in the window are no part of the write's audience.
	broadcastMessages := map[string]bool{}
	for _, m := range wtobAddedRows(d, "messages") {
		id, _ := m["id"].(string)
		target, _ := m["target"].(string)
		messageTargets[id] = target
		if m["broadcast_id"] != nil {
			broadcastMessages[id] = true
		}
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
		if messageID, _ := ev.payload["message_id"].(string); ev.kind == "message.delivery" && broadcastMessages[messageID] {
			continue
		}
		// B's capture holds only the events a handler publishes (publish, api/server.go:3092-3098 at
		// B), and unsubscribeSession commits a removal's request event without publishing it
		// (api/subscribers.go:695-706), so no snapshot names it.
		if ev.kind == "subscription.remove_requested" {
			continue
		}
		want.EventIDs = append(want.EventIDs, ev.id)
		if r, ok := c.Fixture.RoleRoutes[c.Answer]; ok && ev.notify && ev.issueKey == r.Issue {
			switch r.Claim {
			case wtobRoleUnclaimed:
				add(expectedRecipientItem{Kind: "role", ID: r.Role, State: "will_keep"})
			case wtobRoleClaimed:
				if !wtobRoleAttempted(d, r.Role) {
					add(expectedRecipientItem{Kind: "role", ID: r.Role, State: "pending", SessionID: &r.Holder})
				}
			default:
				return want, "", fmt.Errorf("the case's claim of role %s is %q, a state the contract does not cover", r.Role, r.Claim)
			}
		}
		sessions, err := wtobRoutedSessions(c, ev)
		if err != nil {
			return want, "", err
		}
		for _, session := range sessions {
			gap, err := wtobGapRoute(c, ev, session)
			if err != nil {
				return want, "", err
			}
			if gap {
				return want, "", fmt.Errorf("%w: session %s's copy of event %d", errWtobGap, session, ev.id)
			}
			add(expectedRecipientItem{Kind: "session", ID: session, State: "routed"})
		}
		id, _ := ev.payload["id"].(string)
		switch {
		case ev.kind == "comment.created" && id != "" || ev.kind == "comment.delivery":
			commentID, onlyTarget, onlyAttempt := id, "", int64(0)
			if ev.kind == "comment.delivery" {
				commentID, _ = ev.payload["comment_id"].(string)
				onlyTarget, _ = ev.payload["target"].(string)
				if n, ok := ev.payload["attempt"].(json.Number); ok {
					onlyAttempt, _ = n.Int64()
				}
			}
			found := false
			for _, row := range wtobAddedRows(d, "comment_deliveries") {
				target, _ := row["target"].(string)
				attempt, _ := wtobRowInt(row, "attempt")
				if row["comment_id"] != commentID || onlyTarget != "" && (target != onlyTarget || attempt != onlyAttempt) {
					continue
				}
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
			if receiptTarget, _ := ev.payload["target"].(string); !known && ev.kind == "message.delivery" && receiptTarget != "" {
				// A Retry of an earlier message writes no row of that message, so its target comes
				// from the receipt, which carries the message's own (messageDeliveryReceipt,
				// api/message_delivery.go:794-802 at B), the target writeRecipients joins in
				// (api/write_recipients.go:378).
				target, known = receiptTarget, true
			}
			found := false
			for _, row := range wtobAddedRows(d, "message_deliveries") {
				if row["message_id"] != messageID {
					continue
				}
				item, ok := attemptOf(row, messageID, target)
				if !ok || attemptFilter != 0 && item.Attempts[0].Attempt != attemptFilter {
					continue
				}
				if broadcastMessages[messageID] {
					if item.Attempts[0].Attempt != 1 {
						continue
					}
					item.Attempts[0].State, item.Attempts[0].Kept = "pending", false
				}
				found = true
				add(item)
			}
			if !known || !found && ev.kind == "message.delivery" {
				return want, "", fmt.Errorf("event %d names a message delivery no stored row holds", ev.id)
			}
		}
		logins, err := wtobPersonInbox(c, ev)
		if err != nil {
			return want, "", err
		}
		for _, login := range logins {
			add(expectedRecipientItem{Kind: "person", ID: login, State: "inbox"})
		}
	}
	if wtobInterestReadsFailed(c) {
		want.Known = false
	}
	if wtobUnknownAudienceRoute(c) {
		want.Known = false
	}
	pattern, err := wtobContractPattern(c, want, admits)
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

// wtobRoleRetryAnswers are the R4 answers that recorded the attempted-role pattern, each a fresh
// Retry (POST /api/v2/messages/{id}/deliveries) of a role message whose aged attempt it settled.
var wtobRoleRetryAnswers = []string{"aged_retry", "rnk_bare_retry", "rnk_pref_retry"}

// wtobAttemptedRole is the attempted-role pattern, which only the answers wtobRoleRetryAnswers
// names carry; every other role item is outside the contract. B builds a message's item from its
// delivery row (messages m join message_deliveries d, api/write_recipients.go:367-405 at B): the
// role from the attempt's role: target and the item's session from the attempt (:393-396), item_id
// the message, which is the one the Retry's path names, and kept exactly when the attempt is
// queued. The recorded shape is one failed aside attempt 1 held by the role's session, beside the
// Retry's one event.
func wtobAttemptedRole(c *identifierWToBCase, want expectedWriteRecipients) bool {
	if !slices.Contains(wtobRoleRetryAnswers, c.Answer) || !identifierWToBRoute(c, http.MethodPost, "/api/v2/messages/{id}/deliveries") ||
		!want.Known || len(want.Items) != 1 || len(want.EventIDs) != 1 {
		return false
	}
	item := want.Items[0]
	if item.Kind != "role" || item.State != "attempted" || item.SessionID == nil || len(item.Attempts) != 1 {
		return false
	}
	a := item.Attempts[0]
	role, isRole := strings.CutPrefix(a.Target, "role:")
	return isRole && role == item.ID && a.ItemID != "" && a.ItemID == wtobPathSegment(c, 1) &&
		a.SessionID != nil && *a.SessionID == *item.SessionID &&
		a.State == "failed" && !a.Kept && a.Attempt == 1 && a.Delivery == "aside"
}

// The claim states of identifierWToBRoleRoute.
const (
	wtobRoleUnclaimed        = "unclaimed"
	wtobRoleClaimed          = "claimed"
	wtobRoleUnresolved       = "unresolved"
	wtobRoleHolderUnrecorded = "holder-unrecorded"
)

// wtobKeptRole is the kept-role pattern: the window's events take the route role:<name> that the
// case's setup gave their issue, a role the case held no claim of when it sent the request, so B's
// outbox will keep each copy for the role's next holder (forwardOf's keptFor,
// outbox/write_recipients.go:121-122 at B). It is one role item, state will_keep, with no session
// and no attempt.
func wtobKeptRole(c *identifierWToBCase, want expectedWriteRecipients) bool {
	r, ok := c.Fixture.RoleRoutes[c.Answer]
	if !ok || r.Claim != wtobRoleUnclaimed || !want.Known || len(want.Items) != 1 || len(want.EventIDs) == 0 {
		return false
	}
	item := want.Items[0]
	return item.Kind == "role" && item.ID == r.Role && item.State == "will_keep" && item.SessionID == nil && len(item.Attempts) == 0
}

// wtobPendingRole is the pending-role pattern: the window's events take the route role:<name> that
// the case's setup gave their issue, a role whose claim the case seeded, and the window wrote no
// attempt of the role, so B's outbox holds each copy for the holder it names (forwardOf's err,
// outbox/write_recipients.go:117-126 at B). It is one role item, state pending, naming the seeded
// holder, with no attempt.
func wtobPendingRole(c *identifierWToBCase, want expectedWriteRecipients) bool {
	r, ok := c.Fixture.RoleRoutes[c.Answer]
	if !ok || r.Claim != wtobRoleClaimed || r.Holder == "" || !want.Known || len(want.Items) != 1 || len(want.EventIDs) == 0 {
		return false
	}
	item := want.Items[0]
	return item.Kind == "role" && item.ID == r.Role && item.State == "pending" && item.SessionID != nil && *item.SessionID == r.Holder && len(item.Attempts) == 0
}

// wtobRoleAttempted reports whether d's window wrote a delivery attempt of role.
func wtobRoleAttempted(d *identifierRequestEffectDelta, role string) bool {
	for _, table := range []string{"comment_deliveries", "message_deliveries"} {
		if slices.ContainsFunc(wtobAddedRows(d, table), func(row map[string]any) bool { return row["target"] == "role:"+role }) {
			return true
		}
	}
	return false
}

// wtobOwnRemoval reports whether want is the own-removal pattern: on WB-12b's kept 204, no item and
// the one subscription.removed event the removal published, which B's window appended.
func wtobOwnRemoval(c *identifierWToBCase, want expectedWriteRecipients) bool {
	if c.Shape != wtobShapeRefusedWrite || c.B.Status != http.StatusNoContent || !wtobOnRoutes(c, identifierWB12bRoutes) ||
		!want.Known || len(want.Items) != 0 || len(want.EventIDs) != 1 || !identifierRequestEffectsObserved(c.B.RequestEffects) {
		return false
	}
	events, err := wtobAppendedEvents(c.B.RequestEffects)
	return err == nil && slices.ContainsFunc(events, func(ev wtobEvent) bool { return ev.id == want.EventIDs[0] && ev.kind == "subscription.removed" })
}

// wtobContractPattern is the captured pattern of the positive value contract that want is, among
// the v1 patterns and those admits holds, or an error: a value outside them does not pass because
// it fits the schema. The census-10 patterns are one routed session, one person inbox, one
// attempted session, or a routed session then one person inbox; one attempted role on the Retry
// answers that recorded it (wtobAttemptedRole); a fresh write's unknown audience without events,
// or a started ask rewrite's with its one event and one person inbox; and an own removal's
// published event (wtobOwnRemoval). Where admits holds a pattern, values B's source gives beyond
// it, several person inboxes or attempted sessions and other unknown audiences, are gaps
// (errWtobGap), and so is any value of a rewrite that started no run (wtobRewriteStarted).
func wtobContractPattern(c *identifierWToBCase, want expectedWriteRecipients, admits wtobPatterns) (string, error) {
	if identifierWToBRoute(c, http.MethodPost, wtobRewriteRoutes...) && !wtobRewriteStarted(c) {
		return "", fmt.Errorf("%w: a rewrite answered by a run already in progress", errWtobGap)
	}
	items := want.Items
	_, planned := c.Fixture.AttemptPlans[c.Answer]
	claim := c.Fixture.RoleRoutes[c.Answer].Claim
	if !want.Known {
		switch {
		case admits.has(wtobInterestReadsFailedPattern) && wtobInterestReadsFailedAudience(c, want):
			return "unknown audience where the interest reads failed", nil
		case admits.has(wtobUnresolvedRolePattern) && claim == wtobRoleUnresolved:
			if err := wtobUnresolvedRole(c, want); err != nil {
				return "", fmt.Errorf("the unknown audience is not the one the case's withheld role resolution gives: %w", err)
			}
			return "unknown role whose resolution the case withheld", nil
		case admits.has(wtobPlannedAttemptsPattern) && planned && claim == wtobRoleHolderUnrecorded:
			if err := wtobPlannedAttempts(c, want); err != nil {
				return "", fmt.Errorf("the attempts are not the ones the case's inputs plan: %w", err)
			}
			return "planned role attempts to a holder no session record names", nil
		case !admits.has(wtobFreshUnknownPattern) || !wtobUnknownAudienceRoute(c):
			return "", errors.New("an unknown audience here is no pattern of the positive value contract")
		case len(items) == 0 && len(want.EventIDs) == 0:
			return "unknown audience on a fresh write", nil
		case identifierWToBRoute(c, http.MethodPost, wtobRewriteRoutes...) && len(want.EventIDs) == 1 && len(items) == 1 && wtobPersonItem(items[0]):
			return "unknown audience on a fresh write", nil
		}
		return "", fmt.Errorf("%w: a fresh write's unknown audience holds events or items outside the recorded forms", errWtobGap)
	}
	if planned && admits.has(wtobPlannedAttemptsPattern) {
		if err := wtobPlannedAttempts(c, want); err != nil {
			return "", fmt.Errorf("the attempts are not the ones the case's inputs plan: %w", err)
		}
		return "planned attempts", nil
	}
	every := func(items []expectedRecipientItem, is func(expectedRecipientItem) bool) bool {
		return len(items) > 0 && !slices.ContainsFunc(items, func(item expectedRecipientItem) bool { return !is(item) })
	}
	switch {
	case len(items) == 0 && len(want.EventIDs) == 0:
		return "empty known audience", nil
	case admits.has(wtobOwnRemovalPattern) && wtobOwnRemoval(c, want):
		return "own removal", nil
	case len(items) == 0:
		return "known event, no recipient", nil
	case wtobDirectMessage(want):
		return "direct message", nil
	case len(items) == 1 && items[0].Kind == "session" && items[0].State == "subscribed" && items[0].SessionID == nil && len(items[0].Attempts) == 0 && len(want.EventIDs) > 0:
		return "subscriber", nil
	case admits.has(wtobRoutedPattern) && len(items) == 1 && wtobRoutedItem(items[0]):
		return "routed session", nil
	case admits.has(wtobPersonPattern) && len(items) == 1 && wtobPersonItem(items[0]):
		return "person inbox", nil
	case admits.has(wtobAttemptedPattern) && len(items) == 1 && wtobAttemptedItem(items[0]):
		return "attempted session", nil
	case admits.has(wtobRolePattern) && wtobAttemptedRole(c, want):
		return "attempted role", nil
	case admits.has(wtobKeptRolePattern) && wtobKeptRole(c, want):
		return "kept role", nil
	case admits.has(wtobPendingRolePattern) && wtobPendingRole(c, want):
		return "pending role", nil
	case admits.has(wtobRoutedAttemptedPattern) && len(items) == 2 && wtobRoutedItem(items[0]) && wtobAttemptedItem(items[1]):
		return "routed session then attempted session", nil
	case admits.has(wtobRoutedAttemptedPattern) && len(items) == 2 && wtobRoutedItem(items[0]) && wtobHeldRoleAttempt(c, items[1]):
		return "routed session then the held role's attempt", nil
	case admits.has(wtobRoutedPersonPattern) && len(items) == 2 && wtobRoutedItem(items[0]) && wtobPersonItem(items[1]):
		return "routed session and person inbox", nil
	case admits.has(wtobPersonPattern) && every(items, wtobPersonItem),
		admits.has(wtobAttemptedPattern) && every(items, wtobAttemptedItem),
		admits.has(wtobRoutedPersonPattern) && wtobRoutedItem(items[0]) && every(items[1:], wtobPersonItem):
		return "", fmt.Errorf("%w: %d recipients where the recorded patterns hold one, or a routed session and one person inbox", errWtobGap, len(items))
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
// of subjects, as many reads of a subject as subjects names it, and lowers listener_requests by the
// reads taken. A read of another subject, or one more read of a subject, stays a difference.
func wtobInterestReads(entry, source string, d *identifierRequestEffectDelta, subjects []string) (identifierWToBTakeOut, bool) {
	if d == nil {
		return identifierWToBTakeOut{}, false
	}
	owed := map[string]int{}
	for _, subject := range subjects {
		owed[subject]++
	}
	var calls []int
	for i, call := range d.Calls["listener"] {
		query, _ := call["query"].(map[string]any)
		values, _ := query["subject"].([]any)
		if call["method"] != http.MethodGet || call["escaped_path"] != "/v1/interests/" || len(query) != 1 || len(values) != 1 {
			continue
		}
		subject, _ := values[0].(string)
		if owed[subject] == 0 {
			continue
		}
		owed[subject]--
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
// appended: one per owner topic subject of each (api/write_recipients.go:269-278), owed once by
// each answer whose effects the answer's window holds (identifierWToBRequest.WindowAnswers), since
// every write that shares a flight reads the subjects of the events it names. A request the case
// sends inside the answer's window (identifierWToBFixture.Nested) reads the subjects of its own
// events there too: one read per owner topic subject of each event the nested answer's prediction
// names, bound to B's window rows (wtobPredictedEventIDs), and of no other event. A nested answer
// with no prediction, or a predicted kind B's window did not append as often, is an error.
func wtobWriteReads(entry string, c *identifierWToBCase, want expectedWriteRecipients, out *identifierWToBRules) error {
	subjects, _ := wtobOwnerSubjects(c, want.EventIDs)
	if n := c.Request.WindowAnswers; n > 1 {
		subjects = slices.Repeat(subjects, n)
	}
	for _, nested := range c.Fixture.Nested[c.Answer] {
		p, ok := c.Fixture.Predicted[nested]
		if !ok {
			return fmt.Errorf("%s: nested answer %s: %w", entry, nested, errWtobUnpredicted)
		}
		ids, err := wtobPredictedEventIDs(c, p.Events)
		if err != nil {
			return fmt.Errorf("%s: nested answer %s: %w", entry, nested, err)
		}
		read, _ := wtobOwnerSubjects(c, ids)
		subjects = append(subjects, read...)
	}
	if takeOut, ok := wtobInterestReads(entry, "interests-read", c.B.RequestEffects, subjects); ok {
		out.TakeOuts = append(out.TakeOuts, takeOut)
	}
	return nil
}

// wtobWindowReads adds the take-out of the interests reads B makes in an R4 window answer, which
// records a window's effects and no answer of its own (r4ObserveWindow): one per owner topic
// subject of each event the window appended, as each write in the window reads them for its events
// (api/write_recipients.go:269-278).
func wtobWindowReads(c *identifierWToBCase, out *identifierWToBRules) error {
	d := c.B.RequestEffects
	if !identifierRequestEffectsObserved(d) {
		return nil
	}
	events, err := wtobAppendedEvents(d)
	if err != nil {
		return fmt.Errorf("WB-1 window reads: %w", err)
	}
	ids := make([]int64, len(events))
	for i, ev := range events {
		ids[i] = ev.id
	}
	subjects, _ := wtobOwnerSubjects(c, ids)
	if takeOut, ok := wtobInterestReads("WB-1", "interests-read", d, subjects); ok {
		out.TakeOuts = append(out.TakeOuts, takeOut)
	}
	return nil
}

// ---- WB-1: fresh successful object writes append write_recipients ----

// wtobWB1Answer permits a fresh object write's write_recipients and its interests reads, and an R4
// window's interests reads. The reads are a clause of their own, so a value the list leaves a gap,
// or one the builder refuses, still has its write's reads taken.
func wtobWB1Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if strings.HasPrefix(c.Answer, "window:") && c.W.Status == 0 && c.B.Status == 0 {
		return wtobWindowReads(c, out)
	}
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
	want, pattern, err := wtobContractWant(c, wtobWB1Patterns)
	if readsErr := wtobWriteReads("WB-1", c, want, out); readsErr != nil {
		return readsErr
	}
	if errors.Is(err, errWtobGap) {
		return nil
	}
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
			key := wtobR4RowIdempotencyKey(bRow)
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

// wtobR4RowIdempotencyKey is the idempotency key an R4 request_keys row holds: its
// idempotency_key column where the snapshot read that column, since a case may name the row by a
// label of its own (key=fresh), otherwise the idempotency_key= part of its row key.
func wtobR4RowIdempotencyKey(row r4TableRow) string {
	if key, _ := row.Columns["idempotency_key"].(string); key != "" {
		return key
	}
	for _, part := range strings.Split(row.Key, ",") {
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

// wtobWB3Answer permits the envelope of an unkeyed array answer with the preference: its body,
// Preference-Applied and reads, with its Vary under key B031. List v2 marks the 204-to-200 envelope
// under the preference a gap.
func wtobWB3Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeEmptyOrArray || c.Origin != wtobReplayNone || !c.Preference || c.W.Status == http.StatusNoContent {
		return nil
	}
	want, _, err := wtobContractWant(c, wtobV1Patterns)
	if errors.Is(err, errWtobGap) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("WB-3 positive contract: %w", err)
	}
	out.Answer = append(out.Answer, wtobEnvelopeRule("WB-3", false, want))
	return wtobWriteReads("WB-3", c, want, out)
}

func wtobWB3Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-4a: every kept keyed answer stores the outer writer's headers ----

// wtobCopiedHeaders is the outer writer's headers B's kept answer stores beyond W's
// (api/request_keys.go:2031-2036): the request's key, the version's Link, Vary and nosniff, and on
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
		key := wtobR4RowIdempotencyKey(bRow)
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

// The keyed layer's own refusals, KEY_REUSED, KEY_COMMITTED and KEY_IN_FLIGHT (writeKeyInFlight,
// api/request_keys.go:1448-1456 at B), are written by refuseKeyed, which skips keyedAnswer's Vary
// merge (:246-252,2069-2078), so they are in no state of this entry. A B-created replay of a
// route whose replay re-reads its post copies the headers the key's row stored onto the answer
// unmerged (replayAnswer, api/request_keys.go:1495-1502 at 58d974a3; writeRefreshed, :318-353), so
// its Vary is the stored handler's lines as stored (wtobWB4bReplayVary).
func wtobWB4bAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Origin != wtobReplayFresh && c.Origin != wtobReplayBCreated {
		return nil
	}
	if c.Shape != wtobShapeObject && c.Shape != wtobShapeRefusal {
		return nil
	}
	if code := identifierWToBAnswerCode(c.B); code == "KEY_REUSED" || code == "KEY_COMMITTED" || code == "KEY_IN_FLIGHT" {
		return nil
	}
	rule := wtobRule("WB-4b")
	bVary, err := wtobWB4bReplayVary(c)
	if err != nil {
		return err
	}
	rule.HeaderChecks["Vary"] = wtobHeader("WB-4b", "Vary", wtobVaryLines, bVary)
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
// value contract (api/request_keys.go:1766-1773); never the canonical header.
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

// wtobWB4cAnswer permits a fresh keyed write W answers 204 without the preference: W's status and
// empty body, the Vary and stored keys of B009 to B011, and the reads. List v2 marks the array, the
// preference envelope and a repeat of such a key gaps.
func wtobWB4cAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeEmptyOrArray || c.Origin != wtobReplayFresh || c.Preference || c.W.Status != http.StatusNoContent {
		return nil
	}
	want, _, err := wtobContractWant(c, wtobWB4cHeaderPatterns)
	if errors.Is(err, errWtobGap) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("WB-4c positive contract: %w", err)
	}
	if err := wtobWriteReads("WB-4c", c, want, out); err != nil {
		return err
	}
	if key, _, b, ok := wtobKeyRows(c); ok && b["headers"] != nil {
		out.Paths = append(out.Paths, wtobPrivateHeadersRule("WB-4c", wtobKeyPath(key, "headers"), want))
	}
	rule := wtobPlainBareRule("WB-4c", c.W.Status == http.StatusNoContent)
	rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader("WB-4c", "Idempotency-Replayed", nil, nil)
	out.Answer = append(out.Answer, rule)
	return nil
}

// wtobWB4cObservation binds the private header of a fresh keyed 204's stored row only: the list
// leaves a keyed bare array's stored answer a gap, as it does every keyed write of the plural
// architecture-source sync.
func wtobWB4cObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobR4KeyRows(c, func(table string, _, bRow r4TableRow) error {
		if status, _ := bRow.Columns["status"].(json.Number); status.String() != "204" {
			return nil
		}
		key := wtobR4RowIdempotencyKey(bRow)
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

// wtobUnchangedRouting reports whether every audience the fixture fixes for the case's answers
// names the same recipients: a repeat under the routing its key was written under.
func wtobUnchangedRouting(f identifierWToBFixture) bool {
	var audiences []expectedWriteRecipients
	if f.Recipients != nil {
		audiences = append(audiences, *f.Recipients)
	}
	for _, name := range slices.Sorted(maps.Keys(f.AnswerRecipients)) {
		audiences = append(audiences, f.AnswerRecipients[name])
	}
	return !slices.ContainsFunc(audiences, func(a expectedWriteRecipients) bool { return !reflect.DeepEqual(a.Items, audiences[0].Items) })
}

// wtobWB5Answer permits the refreshed write_recipients and the replay header of a repeat of a
// B-created kept object key under unchanged routing, the clauses list v2 keeps. A repeat after
// a routing change is a gap, and the repeat's Vary and interests read are left to the entries that
// word them (WB-4b, WB-6e), except on the replay of a session's reply in an issue thread, whose
// two interest reads list v3 words here (wtobIssueReplyReads).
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
	if !wtobUnchangedRouting(c.Fixture) {
		return nil
	}
	admits := wtobV1Patterns
	issueReply := wtobIssueReplyReplay(c, want)
	if issueReply || wtobDirectReplyReplay(c, want) {
		admits |= wtobPersonPattern
	}
	pattern, err := wtobContractPattern(c, want, admits)
	if err != nil {
		return fmt.Errorf("WB-5: %w", err)
	}
	rule := wtobContractRule("WB-5", want, pattern, false)
	rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader("WB-5", "Idempotency-Replayed", wtobReplayedLine, wtobReplayedLine)
	out.Answer = append(out.Answer, rule)
	if issueReply {
		return wtobIssueReplyReads(c, out)
	}
	return nil
}

func wtobWB5Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-6a to WB-6d, WB-6f: recovery and re-read keys ----

var wtobBroadcastPatterns = []string{"/api/v1/broadcasts", "/api/v2/broadcasts"}

// wtobWB6aAnswer permits WB-6a only where list v3 records it: the replay window of
// r4/refusal/structured-exceptions' repeat of its keyed status change under the same key. The
// status-change route resumes (api/request_keys.go:238-240 at B), so a repeat beside a stored
// success and its recovery point is answered from the point by replayRecovered (:1974-1991), which
// names the stored answer's recipients again (nameWriteRecipients) and reads the interests of each
// owner subject of the stored event (api/write_recipients.go:267-287): the key-only issue subject
// and the project-keyed one (outbox/publisher.go:1937-1942). B's write_recipients must be exactly
// what the case's setup recorded for the replay (identifierWToBFixture.AnswerRecipients), one known
// event and no recipient, and B must read exactly those two subjects of that event. A window the
// case observed without its answer holds no member to judge, so only its reads are.
func wtobWB6aAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !strings.HasPrefix(c.CaseID, "r4/refusal/structured-exceptions") || c.Answer != "window:replay" ||
		c.Shape != wtobShapeRecovered || c.Origin != wtobReplayBCreated || c.Request.IdempotencyKey == "" ||
		!identifierWToBRoute(c, http.MethodPost, "/api/v1/issues/{key}/status-change") {
		return nil
	}
	want, ok := c.Fixture.AnswerRecipients[c.Answer]
	if !ok || !want.Known || len(want.Items) != 0 || len(want.EventIDs) != 1 {
		return errors.New("WB-6a: the case's setup must record the replay's recipients as one known event and no recipient")
	}
	subjects, missing := wtobOwnerSubjects(c, want.EventIDs)
	if len(missing) != 0 {
		return fmt.Errorf("WB-6a: the case's fixture records no topic subjects for stored event %d", missing[0])
	}
	if err := wtobWB6aSubjects(wtobPathSegment(c, 1), subjects); err != nil {
		return err
	}
	takeOut, _ := wtobInterestReads("WB-6a", "interests-read", c.B.RequestEffects, subjects)
	if len(takeOut.Calls) != len(subjects) {
		return fmt.Errorf("WB-6a: B read the interests of %d of stored event %d's %d owner subjects", len(takeOut.Calls), want.EventIDs[0], len(subjects))
	}
	out.TakeOuts = append(out.TakeOuts, takeOut)
	if c.W.Status == 0 && c.B.Status == 0 {
		return nil
	}
	out.Answer = append(out.Answer, wtobContractRule("WB-6a", want, "known event, no recipient", true))
	return nil
}

// wtobWB6aSubjects holds a stored status event's owner subjects to its two: the key-only subject of
// the request's issue and its project-keyed form.
func wtobWB6aSubjects(issueKey string, subjects []string) error {
	if len(subjects) == 2 {
		for i, keyOnly := range subjects {
			if strings.HasPrefix(keyOnly, wtobFxIssueSubjectPrefix+issueKey+".") && wtobFxStructuralProject(keyOnly)(subjects[1-i]) {
				return nil
			}
		}
	}
	return fmt.Errorf("WB-6a: the stored event's owner subjects are %q, where the entry reads %s's key-only subject and its project-keyed one", subjects, issueKey)
}

func wtobWB6aObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// wtobWB6bAnswer gives no rule: list v2 permits no difference for WB-6b at this B.
func wtobWB6bAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	return nil
}

func wtobWB6bObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// wtobWB6cAnswer gives no rule: list v2 permits no difference for WB-6c at this B.
func wtobWB6cAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	return nil
}

func wtobWB6cObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// wtobWB6dAnswer gives no rule: list v2 permits no difference for WB-6d at this B.
func wtobWB6dAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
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

// wtobStepWriteRoute is the step write routes whose omitted profile list v2 permits: the step PUT
// and its commit-set, rating and experiment forms. List v2 marks profile on the GET of /steps or
// /step-tasks a gap.
var wtobStepWriteRoute = regexp.MustCompile(`^/api/v[12]/issues/[^/]+/steps/[^/]+(/(commit-set|rating|experiment))?$`)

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

// wtobStepProfileRule takes B's null profile out of each step record at paths.
func wtobStepProfileRule(paths []string) identifierCompatibilityRule {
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
			case got != nil:
				return nil, nil, false, fmt.Errorf("WB-7 requires B's profile at %s to be null", p)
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

func wtobStepProfileWire(_, right identifierObservedAnswer, _ *identifierComparisonResult) error {
	_, value, err := wtobCutProfile(right.Body)
	if err != nil {
		return fmt.Errorf("WB-7: %w", err)
	}
	if string(value) != "null" {
		return errors.New("WB-7 requires B's profile to be null")
	}
	return nil
}

func wtobStoredProfileRule(at string) identifierWToBPathRule {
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
		if string(value) != "null" {
			return nil, nil, false, errors.New("WB-7 requires B's stored profile to be null")
		}
		newRight := maps.Clone(rStored)
		newRight["raw"], newRight["json"] = identifierRawJSONBytes(cut), wtobWithout(rJSON, "profile")
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: at, Kind: "compat", Source: "WB-7"})
		return left, newRight, false, nil
	}
	return identifierWToBPathRule{At: at, Rule: rule}
}

// wtobWB7Answer permits B's null profile on a step write whose input omitted one. Every case whose
// input supplies a profile meets one of the entry's gaps (the valid profile's extra tuple, W's
// stored invalid-profile step, the follow-up read's step count), so B's supplied value and its
// STEP_INPUT refusal of an invalid one get no rule.
func wtobWB7Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Request.Method != http.MethodPut || !wtobStepWriteRoute.MatchString(c.Request.Path) {
		return nil
	}
	if input, ok := wtobObject(c.Request.Body); ok && input["profile"] != nil {
		return nil
	}
	wObj, wOK := wtobObject(c.W.Body)
	bObj, bOK := wtobObject(c.B.Body)
	if !wOK || !bOK || c.W.Status != c.B.Status || c.W.Status < 200 || c.W.Status >= 300 {
		return nil
	}
	if !slices.Equal(wtobStepProfilePaths(wObj, wtobWithout(bObj, "write_recipients")), []string{"$"}) {
		return nil
	}
	rule := wtobStepProfileRule([]string{"$"})
	rule.WireCheck = wtobStepProfileWire
	out.Answer = append(out.Answer, rule)
	if key, _, b, ok := wtobKeyRows(c); ok && c.Origin == wtobReplayFresh && b["response"] != nil {
		out.Paths = append(out.Paths, wtobStoredProfileRule(wtobKeyPath(key, "response")))
	}
	return nil
}

func wtobWB7Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-8: direct-message reads check successor sessions ----

// wtobWB8Answer gives no rule: list v2 marks WB-8 a gap at this B.
func wtobWB8Answer(c *identifierWToBCase, out *identifierWToBRules) error {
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

// wtobNewReadAnswers is the case's W and B answers of a new read route of WB-9a that W answered
// with its router's 404 (wtobReadAnswersOf).
func wtobNewReadAnswers(c *identifierWToBCase) (w, b identifierObservedAnswer, ok bool) {
	return wtobReadAnswersOf(c, wtobNewReadPatterns...)
}

// wtobReadAnswersOf is the case's W and B answers of a read route of patterns that W answered with
// its router's 404. A HEAD is the same route state as its GET, so its answers are its paired GETs,
// which carry the bodies; a paired GET records no request of its own, so each is judged as the
// case's request sent as a GET.
func wtobReadAnswersOf(c *identifierWToBCase, patterns ...string) (w, b identifierObservedAnswer, ok bool) {
	if !identifierWToBRoute(c, http.MethodGet, patterns...) && !identifierWToBRoute(c, http.MethodHead, patterns...) {
		return w, b, false
	}
	w, b = c.W, c.B
	if strings.EqualFold(c.Request.Method, http.MethodHead) {
		if w.PairedGET == nil || b.PairedGET == nil {
			return w, b, false
		}
		sent := &identifierSentRequest{Method: http.MethodGet, Pattern: c.Request.Pattern, Path: c.Request.Path, RawQuery: c.Request.RawQuery}
		w, b = *w.PairedGET, *b.PairedGET
		w.Method, b.Method = http.MethodGet, http.MethodGet
		w.Sent, b.Sent = sent, sent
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
// the members listAgentStates writes (api/agents.go:215-284).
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
		refusal, _ := identifierDecodedBody(b).(map[string]any)
		switch refusal["code"] {
		case "ENVOY_REFILLING":
			return exact(map[string]any{"code": "ENVOY_REFILLING", "error": wtobRefillingText}), nil
		case "ENVOY_UNAVAILABLE":
			// Only the text without a listener reason binds: the fetching process's failure on the
			// stand-in's bodiless refusal (listFailure, internal/dispatch/envoy/client.go at B), which
			// every read of the silence window serves. The stored-roster, reason and context-error
			// texts are gaps.
			if !identifierWToBRoute(c, "", wtobAgentStatesPatterns...) || c.Fixture.SessionListStatus == 0 {
				return nil, nil
			}
			return exact(map[string]any{"code": "ENVOY_UNAVAILABLE",
				"error": fmt.Sprintf("envoy listener unavailable: GET /v1/sessions returned %d", c.Fixture.SessionListStatus)}), nil
		}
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
	tagged := identifierWToBRoute(c, http.MethodGet, "/api/v1/credential-requests", "/api/v1/inbox", "/api/v1/agents") ||
		identifierWToBRoute(c, http.MethodHead, "/api/v1/credential-requests", "/api/v1/inbox", "/api/v1/agents")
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
	return wtobScopeRefusalWith(id, wtobScopeText, left)
}

// wtobScopeRefusalWith checks W's OAUTH_SCOPE_REQUIRED refusal object exactly, its error text.
func wtobScopeRefusalWith(id, text string, left any) error {
	lObj, ok := left.(map[string]any)
	if !ok || len(lObj) != 2 || lObj["code"] != "OAUTH_SCOPE_REQUIRED" || lObj["error"] != text {
		return fmt.Errorf("%s requires W's exact OAUTH_SCOPE_REQUIRED refusal", id)
	}
	return nil
}

// wtobWB11aStates are the states of PUT /api/v2/comments/{id}/state whose refusal by W's v2
// authorities gate list v2 names.
var wtobWB11aStates = []string{"accepted", "open", "rejected"}

// wtobWB11aRefusalText is the error of W's refusal of c's request, false where list v2 leaves it a
// gap: on PUT /api/v2/comments/{id}/state W's v2 authorities gate names the request's state
// (refuseMissingScope, api/authorities_v2.go:129-130, rule text :192-193 at W), and list v2 names
// that text for wtobWB11aStates alone; every other route takes the route-wide gate's text.
func wtobWB11aRefusalText(c *identifierWToBCase) (string, bool) {
	if !identifierWToBRoute(c, http.MethodPut, "/api/v2/comments/{id}/state") {
		return wtobScopeText, true
	}
	input, _ := wtobObject(c.Request.Body)
	state, _ := input["state"].(string)
	return identifierWToBStateScopeText(state), slices.Contains(wtobWB11aStates, state)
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

// wtobBoundEqual reports whether an answer's value equals the stored value it binds to: exactly,
// as the same instant where both are times (row_to_json writes an offset where B's JSON writes
// Z), and member by member inside objects and lists.
func wtobBoundEqual(member, stored any) bool {
	switch m := member.(type) {
	case map[string]any:
		s, ok := stored.(map[string]any)
		if !ok || len(m) != len(s) {
			return false
		}
		for key, value := range m {
			other, has := s[key]
			if !has || !wtobBoundEqual(value, other) {
				return false
			}
		}
		return true
	case []any:
		s, ok := stored.([]any)
		if !ok || len(m) != len(s) {
			return false
		}
		for index := range m {
			if !wtobBoundEqual(m[index], s[index]) {
				return false
			}
		}
		return true
	case string:
		s, ok := stored.(string)
		if !ok {
			return false
		}
		if m == s {
			return true
		}
		mt, mErr := time.Parse(time.RFC3339Nano, m)
		st, sErr := time.Parse(time.RFC3339Nano, s)
		return mErr == nil && sErr == nil && mt.Equal(st)
	}
	return jsonEqualExact(member, stored)
}

// wtobMatchObject holds obj to exactly want's members, each equal to want's value, and the members
// unbound names, each present and passing its check.
func wtobMatchObject(id string, obj, want map[string]any, unbound map[string]func(any) error) error {
	for _, member := range slices.Sorted(maps.Keys(want)) {
		got, has := obj[member]
		if !has {
			return fmt.Errorf("%s requires B's object to carry %s", id, member)
		}
		if !wtobBoundEqual(got, want[member]) {
			return fmt.Errorf("%s: member %s is not the value B's rows give, %v", id, member, want[member])
		}
	}
	for _, member := range slices.Sorted(maps.Keys(unbound)) {
		value, has := obj[member]
		if !has {
			return fmt.Errorf("%s requires B's object to carry %s", id, member)
		}
		if err := unbound[member](value); err != nil {
			return err
		}
	}
	for member := range obj {
		_, bound := want[member]
		if _, checked := unbound[member]; !bound && !checked {
			return fmt.Errorf("%s permits no member %s on B's object", id, member)
		}
	}
	return nil
}

// wtobContractChecked marks a member the positive value contract checks apart from the binding.
func wtobContractChecked(any) error { return nil }

// wtobAfterRow is the one row of table in B's after snapshot whose column holds value.
func wtobAfterRow(c *identifierWToBCase, table, column string, value any) (map[string]any, error) {
	rows, err := wtobAfterWhere(c, table, column, value)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, fmt.Errorf("B's after snapshot holds %d %s rows whose %s is %v, want 1", len(rows), table, column, value)
	}
	return rows[0], nil
}

// wtobColumns is the named columns of row, each under its member name; a column the row lacks is
// an error.
func wtobColumns(table string, row map[string]any, members map[string]string) (map[string]any, error) {
	out := make(map[string]any, len(members))
	for member, column := range members {
		value, has := row[column]
		if !has {
			return nil, fmt.Errorf("B's %s row holds no column %s", table, column)
		}
		out[member] = value
	}
	return out, nil
}

func wtobSameNames(names ...string) map[string]string {
	out := make(map[string]string, len(names))
	for _, name := range names {
		out[name] = name
	}
	return out
}

func wtobRowInt(row map[string]any, column string) (int64, bool) {
	number, ok := row[column].(json.Number)
	if !ok {
		return 0, false
	}
	value, err := number.Int64()
	return value, err == nil
}

var (
	// wtobCommentColumns are the members of model.Comment that are comments columns of the same
	// name (commentColumns, api/comment_queries.go:653).
	wtobCommentColumns = wtobSameNames("id", "issue_key", "artifact_id", "author", "body", "anchor", "reply_to", "answers", "ask_id",
		"turn", "resolved", "resolved_by", "resolved_at", "edited_at", "deleted_at", "deleted_by", "suggestion", "created_at")
	// wtobCommentNullColumns are the comment members list v2 permits only as null: a decided
	// comment whose row holds another value there is a gap.
	wtobCommentNullColumns = []string{"answers", "artifact_id", "ask_id", "deleted_at", "deleted_by", "edited_at", "reply_to", "turn"}
	// wtobArtifactColumns is model.Artifact's column members by artifacts column (ArtifactColumns,
	// docs/new_document.go:31).
	wtobArtifactColumns = map[string]string{"id": "id", "issue_key": "issue_key", "project": "project_key", "session_id": "session_id",
		"ref_key": "ref_key", "slug": "slug", "name": "name", "kind": "kind", "primary": "is_primary", "created_by": "created_by",
		"created_at": "created_at"}
)

// wtobExpectedComment is B's comment object of commentID as B's after snapshot holds it, without
// the members no row holds: each comments column of a member's name. List v2 permits the comment a
// decision decides only as a suggestion, or on a reopen also as a comment with no suggestion,
// whose suggestion member is then null, and only with no mention, delivery, block reply or thread
// member, so a row outside that is a gap (errWtobGap).
func wtobExpectedComment(c *identifierWToBCase, commentID, decision string) (map[string]any, error) {
	row, err := wtobAfterRow(c, "comments", "id", commentID)
	if err != nil {
		return nil, fmt.Errorf("WB-11a binds the decided comment: %w", err)
	}
	want, err := wtobColumns("comments", row, wtobCommentColumns)
	if err != nil {
		return nil, fmt.Errorf("WB-11a: %w", err)
	}
	if want["suggestion"], err = wtobDecodedSuggestion(want["suggestion"]); err != nil {
		return nil, fmt.Errorf("WB-11a: %w", err)
	}
	if want["suggestion"] == nil && decision != "reopen" || row["replies_to_block"] != nil {
		return nil, fmt.Errorf("%w: WB-11a's decided comment is no suggestion, or replies to a block", errWtobGap)
	}
	for _, member := range wtobCommentNullColumns {
		if want[member] != nil {
			return nil, fmt.Errorf("%w: WB-11a's decided comment holds %s", errWtobGap, member)
		}
	}
	for member, table := range map[string]string{"mentions": "comment_mentions", "deliveries": "comment_deliveries"} {
		rows, err := wtobAfterWhere(c, table, "comment_id", commentID)
		if err != nil {
			return nil, fmt.Errorf("WB-11a binds %s: %w", member, err)
		}
		if len(rows) > 0 {
			return nil, fmt.Errorf("%w: WB-11a's decided comment has %d %s rows", errWtobGap, len(rows), table)
		}
		want[member] = []any{}
	}
	want["reply_block"] = nil
	return want, nil
}

// wtobDecodedSuggestion is a comments.suggestion column as B answers it: decoded into
// model.Suggestion (api/comment_queries.go:698-704), so a member the stored value holds beside
// replace_with and accepted, such as its kind, is not in the answer.
func wtobDecodedSuggestion(stored any) (any, error) {
	if stored == nil {
		return nil, nil
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return nil, err
	}
	var suggestion model.Suggestion
	if err := json.Unmarshal(raw, &suggestion); err != nil {
		return nil, fmt.Errorf("decode comments.suggestion as model.Suggestion: %w", err)
	}
	if raw, err = json.Marshal(suggestion); err != nil {
		return nil, err
	}
	return decodeStrictJSON(raw)
}

// wtobAcceptLost checks that the rows give B's lost on an accept, comment (acceptedComment,
// api/comment_actions.go:840-846), the value false. B reads it from Ledger.LostOps
// (docs/ledger.go:1719), which recordPublishedLoss sets after the publish
// (docs/stored_head.go:144-169): an empty verdict without a read where the write inserted no
// text, otherwise a walk of the Yjs document at its stored head for the runs the write's own
// client inserted, which no row holds. So the rows give false where the suggestion replaces with
// nothing, or where the version the accept named (artifact_versions.accepted_from,
// api/comment_actions.go:784-797) is the document's newest; a later version is an error, and a
// true or a null (no verdict) from B fails.
func wtobAcceptLost(c *identifierWToBCase, comment map[string]any) error {
	suggestion, _ := comment["suggestion"].(map[string]any)
	if replaceWith, _ := suggestion["replace_with"].(string); replaceWith == "" {
		return nil
	}
	anchor, _ := comment["anchor"].(map[string]any)
	versions, err := wtobAfterWhere(c, "artifact_versions", "artifact_id", anchor["artifact_id"])
	if err != nil {
		return fmt.Errorf("WB-11a binds lost: %w", err)
	}
	accepted, newest := int64(-1), int64(-1)
	for _, version := range versions {
		number, _ := wtobRowInt(version, "number")
		newest = max(newest, number)
		if version["accepted_from"] == comment["id"] {
			accepted = number
		}
	}
	switch {
	case accepted < 0:
		return errors.New("WB-11a binds lost: B's after snapshot holds no version the accept named (accepted_from)")
	case accepted < newest:
		return fmt.Errorf("WB-11a binds lost: version %d follows the accept's version %d, and whether it kept the accepted text needs the document's Yjs state, which no row holds", newest, accepted)
	}
	return nil
}

// wtobVersionObject is model.Version of an artifact_versions row (versionColumns,
// api/artifacts.go): its size is the stored size, else the bytes of its markdown
// (model.VersionSize), and size, mime and sha256 are absent where null.
func wtobVersionObject(row map[string]any) (map[string]any, error) {
	version, err := wtobColumns("artifact_versions", row, wtobSameNames("number", "named", "summary", "authors", "created_at"))
	if err != nil {
		return nil, err
	}
	size := row["size"]
	if markdown, isText := row["markdown"].(string); size == nil && isText {
		size = json.Number(strconv.Itoa(len(markdown)))
	}
	if size != nil {
		version["size"] = size
	}
	for _, column := range []string{"mime", "sha256"} {
		if row[column] != nil {
			version[column] = row[column]
		}
	}
	return version, nil
}

// wtobDocumentApproval is the approval B derives for document id (applyApprovals,
// api/reviews.go): draft at its newest version where the document has no review and no open
// approval request. List v2 permits only that draft, so a review or an open request is a gap.
func wtobDocumentApproval(c *identifierWToBCase, id string, latest int64) (map[string]any, error) {
	asks, err := wtobAfterRows(c, "asks")
	if err != nil {
		return nil, err
	}
	for _, ask := range asks {
		approval, _ := ask["approval"].(map[string]any)
		documents, _ := approval["documents"].([]any)
		names := slices.ContainsFunc(documents, func(document any) bool {
			entry, _ := document.(map[string]any)
			return entry["artifact_id"] == id
		})
		if ask["kind"] == "approval" && ask["state"] == "open" && names {
			return nil, fmt.Errorf("%w: document %s has an open approval request", errWtobGap, id)
		}
	}
	reviews, err := wtobAfterWhere(c, "artifact_reviews", "artifact_id", id)
	if err != nil {
		return nil, err
	}
	if len(reviews) > 0 {
		return nil, fmt.Errorf("%w: document %s has %d reviews", errWtobGap, id, len(reviews))
	}
	return map[string]any{"state": "draft", "latest_version": json.Number(strconv.FormatInt(latest, 10)), "carries_version": nil}, nil
}

// wtobExpectedArtifact is B's object of artifact id as B's after snapshot holds it, without
// write_recipients: model.Artifact, or on /api/v2 artifactV2, which carries the newest version's
// facts and the count in place of the versions (api/v2_documents.go:214-298). List v2 permits only
// live, non-primary, unowned docs with no role, so another document is a gap (errWtobGap).
func wtobExpectedArtifact(c *identifierWToBCase, id string, v2 bool) (map[string]any, error) {
	row, err := wtobAfterRow(c, "artifacts", "id", id)
	if err != nil {
		return nil, err
	}
	want, err := wtobColumns("artifacts", row, wtobArtifactColumns)
	if err != nil {
		return nil, err
	}
	role, _ := row["role"].(string)
	if role != "" || want["kind"] != "doc" || want["primary"] != false || want["session_id"] != nil {
		return nil, fmt.Errorf("%w: document %s is no live, non-primary, unowned doc without a role", errWtobGap, id)
	}
	deletions, err := wtobAfterWhere(c, "artifact_deletions", "artifact_id", id)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(deletions, func(mark map[string]any) bool { return mark["deleted_at"] != nil }) {
		return nil, fmt.Errorf("%w: document %s is marked deleted", errWtobGap, id)
	}
	rows, err := wtobAfterWhere(c, "artifact_versions", "artifact_id", id)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(rows, func(a, b map[string]any) int {
		na, _ := wtobRowInt(a, "number")
		nb, _ := wtobRowInt(b, "number")
		return cmp.Compare(na, nb)
	})
	versions := make([]any, 0, len(rows))
	latest := int64(0)
	for _, row := range rows {
		version, err := wtobVersionObject(row)
		if err != nil {
			return nil, err
		}
		versions = append(versions, version)
		latest, _ = wtobRowInt(row, "number")
	}
	if v2 {
		want["latest_version"], want["latest_version_at"], want["latest_version_size"] = nil, nil, nil
		if len(versions) > 0 {
			newest := versions[len(versions)-1].(map[string]any)
			want["latest_version"], want["latest_version_at"], want["latest_version_size"] = newest["number"], newest["created_at"], newest["size"]
		}
		want["version_count"] = json.Number(strconv.Itoa(len(versions)))
		want["unsettled"] = nil
	} else {
		want["versions"] = versions
	}
	approval, err := wtobDocumentApproval(c, id, latest)
	if err != nil {
		return nil, err
	}
	want["approval"] = approval
	return want, nil
}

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

// wtobCommentObject holds B's decided comment to B's rows of it, with lost on accept
// (wtobAcceptLost), and the decision's resolution members.
func wtobCommentObject(c *identifierWToBCase, decision string) (func(map[string]any) error, error) {
	want, err := wtobExpectedComment(c, wtobPathSegment(c, 1), decision)
	if err != nil {
		return nil, err
	}
	if decision == "accept" {
		if err := wtobAcceptLost(c, want); err != nil {
			return nil, err
		}
		want["lost"] = false
	}
	unbound := map[string]func(any) error{"write_recipients": wtobContractChecked}
	return func(obj map[string]any) error {
		if err := wtobMatchObject("WB-11a", obj, want, unbound); err != nil {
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

// wtobRenamedObject holds B's renamed document to B's rows of it.
func wtobRenamedObject(c *identifierWToBCase) (func(map[string]any) error, error) {
	want, err := wtobExpectedArtifact(c, wtobPathSegment(c, 0), !wtobV1(c))
	if err != nil {
		return nil, fmt.Errorf("WB-11a binds the renamed document: %w", err)
	}
	return func(obj map[string]any) error {
		return wtobMatchObject("WB-11a", obj, want, map[string]func(any) error{"write_recipients": wtobContractChecked})
	}, nil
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

// wtobAnchoredBefore reports whether B's window changed commentID from a row holding an anchor. A
// reopen answers the comment as read before its write commits (api/comment_actions.go:247,252), so
// a reopened anchored comment's anchor can differ from the column, and the entry leaves it a gap.
func wtobAnchoredBefore(c *identifierWToBCase, commentID string) (bool, error) {
	if c.B.RequestEffects != nil {
		for _, row := range c.B.RequestEffects.Tables["comments"] {
			before, _ := row.Columns["before"].(map[string]any)
			after, _ := row.Columns["after"].(map[string]any)
			if before["id"] == commentID || after["id"] == commentID {
				return before["anchor"] != nil, nil
			}
		}
	}
	return false, fmt.Errorf("WB-11a: B's window holds no change of the reopened comment %s, whose anchor before the write decides the case", commentID)
}

// wtobDecisionCaller reports whether the case's caller is one list v2 permits on WB-11a's writes: a
// shared-agent or personal-read credential whose body actor is a session. Any other credential
// kind, a broker token or a person cookie among them, is a gap; a request that records no
// credential is an error.
func wtobDecisionCaller(c *identifierWToBCase) (bool, error) {
	kind, _, named := wtobBodyActor(c)
	switch c.Request.Credential {
	case "":
		return false, fmt.Errorf("WB-11a: case %s %s records no credential", c.CaseID, c.Answer)
	case credSharedAgent, credPersonalRead:
		return named && kind == "session", nil
	}
	return false, nil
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
	if caller, err := wtobDecisionCaller(c); err != nil || !caller {
		return err
	}
	wText, named := wtobWB11aRefusalText(c)
	if !named {
		return nil
	}
	wBody := func(left any) error { return wtobScopeRefusalWith("WB-11a", wText, left) }
	var rule identifierCompatibilityRule
	switch {
	case c.B.Status == http.StatusBadRequest && wtobActorEmpty(c):
		rule = wtobActorKindRule("WB-11a", c.W.Status, wBody)
	case c.B.Status == http.StatusOK && !wtobActorEmpty(c):
		want, _, err := wtobContractWant(c, wtobCensus10Patterns)
		if errors.Is(err, errWtobGap) {
			return nil
		}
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
			if decision == "reopen" {
				anchored, err := wtobAnchoredBefore(c, wtobPathSegment(c, 1))
				if err != nil || anchored {
					return err
				}
			}
			object, err = wtobCommentObject(c, decision)
		}
		if errors.Is(err, errWtobGap) {
			return nil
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
		if acting := identifierWToBActingSession(c.Request); acting == "" || wtobPathSegment(c, 0) != acting {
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
	if acting := identifierWToBActingSession(c.Request); acting == "" || session == acting {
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

// wtobRestoredObject holds B's restored document to B's rows of it: model.Artifact read with its
// versions and approval after the restore cleared the deletion mark (api/artifact_removal.go:302-303,
// 326-328); a mark the rows still hold is a gap, as wtobExpectedArtifact gives it.
func wtobRestoredObject(c *identifierWToBCase) (func(map[string]any) error, error) {
	want, err := wtobExpectedArtifact(c, wtobPathSegment(c, 1), false)
	if err != nil {
		return nil, fmt.Errorf("WB-14a binds the restored document: %w", err)
	}
	return func(obj map[string]any) error {
		return wtobMatchObject("WB-14a", obj, want, map[string]func(any) error{"write_recipients": wtobContractChecked})
	}, nil
}

// wtobRestoreCaller reports whether the case's caller is one of WB-14a's two, from its recorded
// credential kind: a shared-agent or personal-read credential whose body actor is a session, or a
// personal-person credential whose body names no writer, which alone B gives the person actor
// (api/comment_actions.go:92-95). Any other caller is a gap; a request that records no credential
// is an error.
func wtobRestoreCaller(c *identifierWToBCase) (bool, error) {
	kind, _, named := wtobBodyActor(c)
	switch c.Request.Credential {
	case "":
		return false, fmt.Errorf("WB-14a: case %s %s records no credential", c.CaseID, c.Answer)
	case credSharedAgent, credPersonalRead:
		return named && kind == "session", nil
	case credPersonalPerson:
		return !named, nil
	}
	return false, nil
}

func wtobWB14aAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRefusedWrite || !wtobOnRoutes(c, identifierWB14aRoutes) || !identifierWToBRouterNotFound(c.W) {
		return nil
	}
	if caller, err := wtobRestoreCaller(c); err != nil || !caller {
		return err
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
		want, _, err := wtobContractWant(c, wtobCensus10Patterns)
		if errors.Is(err, errWtobGap) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("WB-14a positive contract: %w", err)
		}
		object, err := wtobRestoredObject(c)
		if errors.Is(err, errWtobGap) {
			return nil
		}
		if err != nil {
			return err
		}
		rule = wtobRefusedWriteRule("WB-14a", c, wBody, object, want)
	case c.B.Status == http.StatusConflict && !wtobActorEmpty(c):
		want, err := wtobWB14aRefusal(c)
		if err != nil {
			return err
		}
		rule = wtobRule("WB-14a")
		rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: c.W.Status, RightStatus: http.StatusConflict}
		rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			if err := wBody(left); err != nil {
				return nil, nil, false, err
			}
			if !jsonEqualExact(right, want) {
				return nil, nil, false, fmt.Errorf("WB-14a requires B's refusal to be %s", wtobFxShownJSON(want))
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-14a"})
			return nil, nil, true, nil
		}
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

// wtobWB14bAnswer permits an unkeyed delete. List v2 marks a keyed delete's answer, Vary and stored
// row a gap.
func wtobWB14bAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRefusedWrite || !wtobOnRoutes(c, identifierWB14bRoutes) || !identifierWToBScopeRefusal(c.W) || c.Origin != wtobReplayNone {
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

// ---- WB-30: the issue's assignee writes an acceptance on the step and commit-set routes ----

// wtobWB30WMismatchText is W's refusal of a body actor that names a session other than the one the
// credential proved (bearerSessionActor at W).
const wtobWB30WMismatchText = "this request's credential acts for a session of its own, and its actor names another writer; GET /api/v1/whoami names the credential's session"

// wtobWB30BSessionMismatchText is B's refusal of a session parameter that names a session other
// than the one the credential proved (actingPerson at B).
const wtobWB30BSessionMismatchText = "this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session"

// wtobWB30AcceptanceFacts are the facts an acceptance may state (stepAssigneeText at B), beside
// the issue and project its node holds of its path.
var wtobWB30AcceptanceFacts = []string{"task", "step", "kind", "role", "generation", "started_at", "ended_at", "result", "repo", "pull_request", "start_commit", "end_commit"}

// wtobDaemonOnlyText is the 403 STEP_WRITER W gives every writer of a record but the issue's
// daemon (requireIssueDaemon), and B gives the attestation routes: record is "a step record" or "an
// attestation record", and the daemon's session is of the project of key.
func wtobDaemonOnlyText(record, key string) string {
	return "only a Legion daemon writes " + record + " of " + key + ": the session legion-daemon:" + wtobProjectOf(key) +
		", on a credential that acts for no person or on the daemon's own broker token, which holds legion-status and proves that" +
		" session, or the session legion-daemon:<P> of another project's daemon whose broker token holds legion-status, names P" +
		" and proves that session"
}

// wtobProjectOf is the project of the issue key.
func wtobProjectOf(key string) string {
	if at := strings.LastIndex(key, "-"); at > 0 {
		return key[:at]
	}
	return key
}

// wtobWB30Caller reports whether the case's credential holds the person scope, which B's step
// writer admits as the issue's assignee (requireStepWriter): a personal token or the broker's
// person token.
func wtobWB30Caller(c *identifierWToBCase) bool {
	return c.Request.Credential == credPersonalPerson || c.Request.Credential == credBrokerPerson
}

// wtobWB30WRefusal reports whether obj is a refusal W gives a person's step or commits write of the
// issue key: 403 STEP_WRITER naming the issue's daemon, 400 ACTOR_KIND where W finds no session
// actor in the body, or 403 ACTOR_SESSION_MISMATCH where the body's actor names a session the
// broker token did not prove.
func wtobWB30WRefusal(status int, obj any, key string) bool {
	refusal, _ := obj.(map[string]any)
	if len(refusal) != 2 {
		return false
	}
	switch {
	case status == http.StatusForbidden && refusal["code"] == "STEP_WRITER":
		return refusal["error"] == wtobDaemonOnlyText("a step record", key)
	case status == http.StatusBadRequest && refusal["code"] == "ACTOR_KIND":
		return refusal["error"] == wtobActorKindText
	case status == http.StatusForbidden && refusal["code"] == "ACTOR_SESSION_MISMATCH":
		return refusal["error"] == wtobWB30WMismatchText
	}
	return false
}

// wtobWB30Refuses reports whether the case is in WB-30's state: a person's write on its routes,
// with no key or a fresh one, that W refuses as wtobWB30WRefusal names.
func wtobWB30Refuses(c *identifierWToBCase) bool {
	if !wtobOnRoutes(c, identifierWB30Routes) || !wtobWB30Caller(c) {
		return false
	}
	key, _ := wtobFxParam(c.Request, "key")
	return wtobWB30WRefusal(c.W.Status, identifierDecodedBody(c.W), key)
}

func wtobWB30Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !wtobWB30Refuses(c) || c.Origin != wtobReplayNone && c.Origin != wtobReplayFresh {
		return nil
	}
	key, _ := wtobFxParam(c.Request, "key")
	wBody := func(left any) error {
		if !wtobWB30WRefusal(c.W.Status, left, key) {
			return errors.New("WB-30 requires W's refusal of the person's write")
		}
		return nil
	}
	switch {
	case c.Shape == wtobShapeRefusedWrite && c.B.Status == http.StatusOK:
		want, _, err := wtobContractWant(c, wtobCensus10Patterns)
		if errors.Is(err, errWtobGap) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("WB-30 positive contract: %w", err)
		}
		record, takeOuts, err := wtobWB30Run(c, key)
		if err != nil {
			return err
		}
		object := func(obj map[string]any) error {
			if err := wtobWB38PlanDocumentCheck(nil, obj); err != nil {
				return err
			}
			return wtobMatchObject("WB-30", obj, record, map[string]func(any) error{"write_recipients": wtobContractChecked})
		}
		out.Answer = append(out.Answer, wtobRefusedWriteRule("WB-30", c, wBody, object, want))
		out.TakeOuts = append(out.TakeOuts, takeOuts...)
	case c.Shape == wtobShapeRefusal && c.Request.Credential == credBrokerPerson && c.B.Status == http.StatusForbidden:
		want := identifierDecodedBody(identifierObservedAnswer{Body: []byte(wtobActorMismatchBody)})
		if c.Request.RawQuery != "" {
			if _, named := wtobFxQuery(c.Request, "session"); named {
				want = map[string]any{"code": "ACTOR_SESSION_MISMATCH", "error": wtobWB30BSessionMismatchText}
			}
		}
		rule := wtobRule("WB-30")
		rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			if err := wBody(left); err != nil {
				return nil, nil, false, err
			}
			if !jsonEqualExact(right, want) {
				return nil, nil, false, errors.New("WB-30 requires B's ACTOR_SESSION_MISMATCH refusal of the session the request names")
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-30"})
			return nil, nil, true, nil
		}
		out.Answer = append(out.Answer, rule)
	default:
		return nil
	}
	if path, ok := wtobKeptAnswerRow("WB-30", c); ok {
		out.Paths = append(out.Paths, path)
	}
	return nil
}

func wtobWB30Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// wtobFxQuery is the value of the request's query parameter name, where the query names it.
func wtobFxQuery(req identifierWToBRequest, name string) (string, bool) {
	values, err := url.ParseQuery(req.RawQuery)
	if err != nil || !values.Has(name) {
		return "", false
	}
	return values.Get(name), true
}

// wtobWB30Run binds B's acceptance to the rows its write's one transaction wrote, which W's window
// does not hold: the run's node, added by the step write and changed by the commits write in its
// end_commit alone, and one value tuple of each fact the write states, the step write's part_of
// tuple into the issue beside them. It answers the record B's node gives (StepRead.Record at B),
// the run's attempt 1 since the case's issue holds no other run, and the take-outs of those rows.
func wtobWB30Run(c *identifierWToBCase, key string) (map[string]any, []identifierWToBTakeOut, error) {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil, nil, errors.New("WB-30 requires both sides' request effects")
	}
	for _, table := range []string{"workflow_nodes", "workflow_tuples"} {
		if len(w.Tables[table]) != 0 {
			return nil, nil, fmt.Errorf("W's window holds %s rows of a write W refused", table)
		}
	}
	id, _ := wtobFxParam(c.Request, "id")
	commits := strings.HasSuffix(c.Request.Pattern, "/commit-set")
	nodes := b.Tables["workflow_nodes"]
	if len(nodes) != 1 || nodes[0].Key != "kind=step,id="+id {
		return nil, nil, fmt.Errorf("B's window holds %d workflow_nodes rows, want the run %s alone", len(nodes), id)
	}
	node := nodes[0]
	after, before := wtobFxImage(node, "after"), wtobFxImage(node, "before")
	if after == nil || after["id"] != id || after["kind"] != "step" || after["supertag"] != "step" || after["state"] != "live" ||
		after["visibility"] != "project" || wtobFxText(after["source_event"]) != "0" {
		return nil, nil, errors.New("B's node of the run is no live step of the project")
	}
	maker, _ := after["made_by"].(map[string]any)
	if maker["kind"] != "user" || maker["proven"] != true || wtobFxText(maker["id"]) == "" {
		return nil, nil, errors.New("B's node of the run names no proven person as its maker")
	}
	attrs, _ := after["attributes"].(map[string]any)
	input, _ := wtobObject(c.Request.Body)
	written := map[string]any{}
	if commits {
		if wtobFxOperation(node) != "changed" || before == nil {
			return nil, nil, errors.New("WB-30 requires the commits write to change the run its person made")
		}
		for _, column := range sortedMapKeys(before, after) {
			if column != "attributes" && !jsonEqualExact(before[column], after[column]) {
				return nil, nil, fmt.Errorf("B's commits write changes the run's %s", column)
			}
		}
		if !jsonEqualExact(wtobWithout(attrs, "end_commit"), before["attributes"]) || attrs["end_commit"] == nil || attrs["end_commit"] != input["end_commit"] {
			return nil, nil, errors.New("WB-30 requires the commits write to add the run's end_commit alone")
		}
		written["end_commit"] = attrs["end_commit"]
	} else {
		if wtobFxOperation(node) != "added" {
			return nil, nil, errors.New("WB-30 requires the step write to make the run")
		}
		want := map[string]any{"issue": key, "project": wtobProjectOf(key)}
		for _, fact := range wtobWB30AcceptanceFacts {
			if value, stated := input[fact]; stated {
				want[fact] = value
			}
		}
		if !wtobBoundEqual(attrs, want) {
			return nil, nil, errors.New("B's node of the run holds other facts than the write states")
		}
		written = maps.Clone(attrs)
		if made, ok := wtobFxTime(after["made_at"]); !ok || made.Before(b.Window.Start) || made.After(b.Window.End) {
			return nil, nil, errors.New("B's node of the run was not made in B's window")
		}
	}
	xid := b.XMins["workflow_nodes"][node.Key]["after"]
	if xid == "" {
		return nil, nil, errors.New("B's window holds no transaction id of the run's node")
	}
	stated := map[string]string{}
	partOf := false
	var tuples []string
	for _, row := range b.Tables["workflow_tuples"] {
		tuple := wtobFxImage(row, "after")
		if wtobFxOperation(row) != "added" || tuple["from_kind"] != "step" || tuple["from_id"] != id || tuple["asserted"] != true ||
			wtobFxText(tuple["source_event"]) != "0" || b.XMins["workflow_tuples"][row.Key]["after"] != xid {
			return nil, nil, fmt.Errorf("B's tuple %s is no tuple of the run the write's transaction added", row.Key)
		}
		who, _ := tuple["who"].(map[string]any)
		if commits && (who["kind"] != "user" || who["id"] != maker["id"]) || !commits && (!jsonEqualExact(who, maker) || !wtobBoundEqual(tuple["at"], after["made_at"])) {
			return nil, nil, fmt.Errorf("B's tuple %s is not the run's maker's", row.Key)
		}
		kind := wtobFxText(tuple["kind"])
		switch {
		case !commits && kind == "part_of" && tuple["to_kind"] == "issue" && tuple["to_id"] == key && !partOf:
			partOf = true
		case tuple["to_kind"] == "value":
			if _, twice := stated[kind]; twice {
				return nil, nil, fmt.Errorf("B states the run's %s twice", kind)
			}
			stated[kind] = wtobFxText(tuple["to_id"])
		default:
			return nil, nil, fmt.Errorf("B's tuple %s is no fact of the write", row.Key)
		}
		tuples = append(tuples, row.Key)
	}
	if len(stated) != len(written) || !commits && !partOf {
		return nil, nil, errors.New("B's tuples of the run are not one of each fact the write states")
	}
	for fact, value := range written {
		if stated[fact] != wtobFxText(value) {
			return nil, nil, fmt.Errorf("B's tuple of the run's %s does not hold its value", fact)
		}
	}
	record, err := wtobWB30Record(id, attrs)
	if err != nil {
		return nil, nil, err
	}
	return record, []identifierWToBTakeOut{
		{Entry: "WB-30", Source: "the run's node", Side: 1, Table: "workflow_nodes", Rows: []string{node.Key}},
		{Entry: "WB-30", Source: "the tuples of the write", Side: 1, Table: "workflow_tuples", Rows: tuples},
	}, nil
}

// wtobWB30Record is the record B's node of an acceptance gives (StepRead.Record at B): the facts it
// holds, null or empty for each it does not, attempt 1, and plan_document null, as a write answers
// it (WB-38).
func wtobWB30Record(id string, attrs map[string]any) (map[string]any, error) {
	for _, name := range slices.Sorted(maps.Keys(attrs)) {
		if name != "issue" && name != "project" && !slices.Contains(wtobWB30AcceptanceFacts, name) {
			return nil, fmt.Errorf("B's node of the acceptance holds %s, which no acceptance states", name)
		}
	}
	orNull := func(name string) any {
		if value, has := attrs[name]; has && value != "" {
			return value
		}
		return nil
	}
	result, _ := attrs["result"].(string)
	return map[string]any{
		"plan_document": nil, "id": id, "issue": attrs["issue"], "task": attrs["task"], "step": attrs["step"], "kind": attrs["kind"], "role": attrs["role"],
		"type": "", "agent": "", "session": "", "model": "", "set_model": "", "answers": nil, "profile": nil,
		"generation": attrs["generation"], "attempt": json.Number("1"), "started_at": orNull("started_at"), "ended_at": orNull("ended_at"),
		"result": result, "returned_to": nil, "report": nil, "rating": nil, "rating_reason": nil, "experiment": nil, "variant": nil,
		"start_commit": orNull("start_commit"), "end_commit": orNull("end_commit"), "fix_check": nil,
		"repo": orNull("repo"), "pull_request": orNull("pull_request"),
	}, nil
}

// wtobKeptAnswerRow is the request_keys row each side kept for the case's key, each holding its own
// side's answer: its status, its bytes and their JSON, committed exactly where the answer is 2xx.
// B's row, held to B's answer, then compares as W's. Where B writes what W refused, the rule also
// holds the rows' headers, W's refusal keeping its Content-Type alone and B's 2xx WB-4a's headers;
// where both refuse, WB-4a's own rule judges them.
func wtobKeptAnswerRow(id string, c *identifierWToBCase) (identifierWToBPathRule, bool) {
	key, _, _, ok := wtobKeyRows(c)
	if !ok {
		return identifierWToBPathRule{}, false
	}
	headers := c.Shape == wtobShapeRefusedWrite
	at := r4TableLocation("request_keys", key, "after").canonicalPath()
	rule := wtobRule(id)
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		w, wOK := left.(map[string]any)
		b, bOK := right.(map[string]any)
		if !wOK || !bOK {
			return nil, nil, false, fmt.Errorf("%s requires both key rows", id)
		}
		if err := wtobKeptAnswer(id, "W", w, c.W, c, headers); err != nil {
			return nil, nil, false, err
		}
		if err := wtobKeptAnswer(id, "B", b, c.B, c, headers); err != nil {
			return nil, nil, false, err
		}
		normal := maps.Clone(b)
		normal["status"], normal["response"], normal["committed_at"] = w["status"], w["response"], w["committed_at"]
		if headers {
			normal["headers"] = w["headers"]
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: at, Kind: "compat", Source: id})
		return w, normal, false, nil
	}
	return identifierWToBPathRule{At: at, Rule: rule}, true
}

// wtobKeptAnswer holds a side's key row to the answer a it kept, and its headers where headers is
// set.
func wtobKeptAnswer(id, side string, row map[string]any, a identifierObservedAnswer, c *identifierWToBCase, headers bool) error {
	status, _ := wtobFxInt(row["status"])
	response, _ := row["response"].(map[string]any)
	raw, _ := identifierEffectBytes(response["raw"])
	committed := wtobFxSucceeded(a)
	switch {
	case int(status) != a.Status || !bytes.Equal(raw, a.Body):
		return fmt.Errorf("%s requires %s's key row to keep its %d answer", id, side, a.Status)
	case !jsonEqualExact(response["json"], identifierDecodedBody(a)):
		return fmt.Errorf("%s requires %s's stored response JSON to be its answer's", id, side)
	case (row["committed_at"] != nil) != committed:
		return fmt.Errorf("%s requires %s's key row committed exactly where its answer is 2xx", id, side)
	case !headers:
		return nil
	}
	stored, _ := row["headers"].(map[string]any)
	if committed {
		return wtobFxStoredHeaders(stored, c)
	}
	if contentType, _ := wtobLines(stored["Content-Type"]); len(stored) != 1 || !slices.Equal(contentType, wtobJSONLine) {
		return fmt.Errorf("%s requires %s's kept refusal to store its Content-Type alone", id, side)
	}
	return nil
}

// ---- WB-31: the attestation routes W does not mount ----

func wtobWB31Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRefusedWrite || !wtobOnRoutes(c, identifierWB31Routes) || !identifierWToBRouterNotFound(c.W) ||
		c.Origin != wtobReplayNone && c.Origin != wtobReplayFresh {
		return nil
	}
	key, _ := wtobFxParam(c.Request, "key")
	wBody := func(left any) error {
		if left == nil || !identifierWToBRouterNotFound(c.W) {
			return errors.New("WB-31 requires W's router 404")
		}
		return nil
	}
	var rule identifierCompatibilityRule
	switch {
	case c.B.Status == http.StatusOK:
		want, _, err := wtobContractWant(c, wtobCensus10Patterns)
		if errors.Is(err, errWtobGap) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("WB-31 positive contract: %w", err)
		}
		record, takeOuts, err := wtobWB31Attestation(c, key)
		if err != nil {
			return err
		}
		object := func(obj map[string]any) error {
			return wtobMatchObject("WB-31", obj, record, map[string]func(any) error{"write_recipients": wtobContractChecked})
		}
		rule = wtobRefusedWriteRule("WB-31", c, wBody, object, want)
		out.TakeOuts = append(out.TakeOuts, takeOuts...)
	case c.B.Status == http.StatusBadRequest && wtobActorEmpty(c):
		rule = wtobActorKindRule("WB-31", c.W.Status, wBody)
	case c.B.Status == http.StatusForbidden:
		want := map[string]any{"code": "STEP_WRITER", "error": wtobDaemonOnlyText("an attestation record", key)}
		rule = wtobRule("WB-31")
		rule.AllowStatusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: c.W.Status, RightStatus: http.StatusForbidden}
		rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			if err := wBody(left); err != nil {
				return nil, nil, false, err
			}
			if !jsonEqualExact(right, want) {
				return nil, nil, false, errors.New("WB-31 requires B's STEP_WRITER refusal naming the issue's daemon")
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-31"})
			return nil, nil, true, nil
		}
	default:
		return nil
	}
	vary := wtobVaryLines
	if c.Origin == wtobReplayFresh {
		vary = wtobVaryMerged
	}
	rule.HeaderChecks["Vary"] = wtobHeader("WB-31", "Vary", nil, vary)
	if wtobV1(c) {
		rule.HeaderChecks["Link"] = wtobHeader("WB-31", "Link", []string{wtobLinkV1Index}, []string{wtobV1Successor(c)})
	}
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB31Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// wtobWB31Attestation binds B's attestation to the rows its write's one transaction added, which W's
// window does not hold: the attestation's node, keyed by the path's issue, generation, task,
// attester and place, with the body's actor as its maker and the body's fact as its attributes
// (the step as run, a report of none as ""), and one value tuple of each attribute with the
// part_of tuple into the issue, each the maker's at the node's moment. It answers the record the
// node gives (Attestation.Record at B) and the take-outs of those rows.
func wtobWB31Attestation(c *identifierWToBCase, key string) (map[string]any, []identifierWToBTakeOut, error) {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil, nil, errors.New("WB-31 requires both sides' request effects")
	}
	for _, table := range []string{"workflow_nodes", "workflow_tuples"} {
		if len(w.Tables[table]) != 0 {
			return nil, nil, fmt.Errorf("W's window holds %s rows of a route W does not mount", table)
		}
	}
	params := map[string]string{}
	for _, name := range []string{"generation", "task", "attester", "place"} {
		value, named := wtobFxParam(c.Request, name)
		if !named {
			return nil, nil, fmt.Errorf("the request's path names no %s", name)
		}
		params[name] = value
	}
	id := strings.Join([]string{key, params["generation"], params["task"], params["attester"], params["place"]}, "/")
	nodes := b.Tables["workflow_nodes"]
	if len(nodes) != 1 || nodes[0].Key != "kind=attestation,id="+id || wtobFxOperation(nodes[0]) != "added" {
		return nil, nil, fmt.Errorf("B's window holds %d workflow_nodes rows, want the attestation %s added alone", len(nodes), id)
	}
	node := nodes[0]
	after := wtobFxImage(node, "after")
	if after["id"] != id || after["kind"] != "attestation" || after["supertag"] != "attestation" || after["state"] != "live" ||
		after["visibility"] != "project" || wtobFxText(after["source_event"]) != "0" {
		return nil, nil, errors.New("B's node of the attestation is no live attestation of the project")
	}
	input, _ := wtobObject(c.Request.Body)
	maker, _ := after["made_by"].(map[string]any)
	if !jsonEqualExact(maker, input["actor"]) {
		return nil, nil, errors.New("B's node of the attestation is not made by the body's actor")
	}
	if made, ok := wtobFxTime(after["made_at"]); !ok || made.Before(b.Window.Start) || made.After(b.Window.End) {
		return nil, nil, errors.New("B's node of the attestation was not made in B's window")
	}
	report := input["report"]
	if report == nil {
		report = ""
	}
	want := map[string]any{
		"issue": key, "project": wtobProjectOf(key), "generation": json.Number(params["generation"]), "task": params["task"],
		"attester": params["attester"], "place": json.Number(params["place"]), "run": input["step"], "entry": input["entry"],
		"attempt": input["attempt"], "source_head": input["source_head"], "read_head": input["read_head"], "verdict": input["verdict"],
		"report": report,
	}
	attrs, _ := after["attributes"].(map[string]any)
	if !wtobBoundEqual(attrs, want) {
		return nil, nil, errors.New("B's node of the attestation holds other facts than the write states")
	}
	xid := b.XMins["workflow_nodes"][node.Key]["after"]
	if xid == "" {
		return nil, nil, errors.New("B's window holds no transaction id of the attestation's node")
	}
	stated := map[string]string{}
	partOf := false
	var tuples []string
	for _, row := range b.Tables["workflow_tuples"] {
		tuple := wtobFxImage(row, "after")
		if wtobFxOperation(row) != "added" || tuple["from_kind"] != "attestation" || tuple["from_id"] != id || tuple["asserted"] != true ||
			wtobFxText(tuple["source_event"]) != "0" || b.XMins["workflow_tuples"][row.Key]["after"] != xid ||
			!jsonEqualExact(tuple["who"], maker) || !wtobBoundEqual(tuple["at"], after["made_at"]) {
			return nil, nil, fmt.Errorf("B's tuple %s is no tuple of the attestation its write's transaction added", row.Key)
		}
		kind := wtobFxText(tuple["kind"])
		switch {
		case kind == "part_of" && tuple["to_kind"] == "issue" && tuple["to_id"] == key && !partOf:
			partOf = true
		case tuple["to_kind"] == "value":
			if _, twice := stated[kind]; twice {
				return nil, nil, fmt.Errorf("B states the attestation's %s twice", kind)
			}
			stated[kind] = wtobFxText(tuple["to_id"])
		default:
			return nil, nil, fmt.Errorf("B's tuple %s is no fact of the attestation", row.Key)
		}
		tuples = append(tuples, row.Key)
	}
	if len(stated) != len(attrs) || !partOf {
		return nil, nil, errors.New("B's tuples of the attestation are not one of each attribute and its part_of")
	}
	for name, value := range attrs {
		if stated[name] != wtobFxText(value) {
			return nil, nil, fmt.Errorf("B's tuple of the attestation's %s does not hold its value", name)
		}
	}
	var recordReport any
	if attrs["report"] != "" {
		recordReport = attrs["report"]
	}
	record := map[string]any{
		"issue": key, "generation": attrs["generation"], "task": attrs["task"], "attester": attrs["attester"], "place": attrs["place"],
		"step": attrs["run"], "entry": attrs["entry"], "attempt": attrs["attempt"], "source_head": attrs["source_head"],
		"read_head": attrs["read_head"], "verdict": attrs["verdict"], "report": recordReport, "writer": maker, "written_at": after["made_at"],
	}
	return record, []identifierWToBTakeOut{
		{Entry: "WB-31", Source: "the attestation's node", Side: 1, Table: "workflow_nodes", Rows: []string{node.Key}},
		{Entry: "WB-31", Source: "the tuples of the attestation", Side: 1, Table: "workflow_tuples", Rows: tuples},
	}, nil
}

// ---- WB-32: B's step writer names the issue's assignee in its STEP_WRITER ----

// wtobWB32AssigneeText is what B's step and commits writes add to the daemon-only refusal of a
// writer they admit neither as the issue's daemon nor as its assignee (requireStepWriter at B).
const wtobWB32AssigneeText = "; or, for a run of role acceptance alone, the issue's assignee, on a credential that holds the person scope"

// wtobWB32Answer permits B's 403 STEP_WRITER on the step and commits routes to be W's, the issue's
// daemon named alike, with the assignee's sentence after it; and each side's key row to keep its
// own refusal.
func wtobWB32Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeRefusal || !wtobOnRoutes(c, identifierWB30Routes) || c.Origin != wtobReplayNone && c.Origin != wtobReplayFresh {
		return nil
	}
	key, _ := wtobFxParam(c.Request, "key")
	daemonOnly := map[string]any{"code": "STEP_WRITER", "error": wtobDaemonOnlyText("a step record", key)}
	if !identifierWToBSameRefusal(c.W, c.B) || c.W.Status != http.StatusForbidden || !jsonEqualExact(identifierDecodedBody(c.W), daemonOnly) {
		return nil
	}
	want := map[string]any{"code": "STEP_WRITER", "error": wtobDaemonOnlyText("a step record", key) + wtobWB32AssigneeText}
	rule := wtobRule("WB-32")
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		if !jsonEqualExact(left, daemonOnly) {
			return nil, nil, false, errors.New("WB-32 requires W's STEP_WRITER naming the issue's daemon")
		}
		if !jsonEqualExact(right, want) {
			return nil, nil, false, errors.New("WB-32 requires B's STEP_WRITER naming the issue's daemon and then its assignee")
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-32"})
		return nil, nil, true, nil
	}
	out.Answer = append(out.Answer, rule)
	if path, ok := wtobKeptAnswerRow("WB-32", c); ok {
		out.Paths = append(out.Paths, path)
	}
	return nil
}

func wtobWB32Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

// ---- WB-38: a step record names the pull request its run worked on and the plan it worked from ----

// identifierWB38Routes are the writes that answer a step record (model.StepRecord at B).
var identifierWB38Routes = []identifierWToBRouteKey{
	{http.MethodPut, "/api/v1/issues/{key}/steps/{id}"}, {http.MethodPut, "/api/v2/issues/{key}/steps/{id}"},
	{http.MethodPut, "/api/v1/issues/{key}/steps/{id}/rating"}, {http.MethodPut, "/api/v2/issues/{key}/steps/{id}/rating"},
	{http.MethodPut, "/api/v1/issues/{key}/steps/{id}/experiment"}, {http.MethodPut, "/api/v2/issues/{key}/steps/{id}/experiment"},
	{http.MethodPut, "/api/v1/issues/{key}/steps/{id}/commit-set"}, {http.MethodPut, "/api/v2/issues/{key}/steps/{id}/commit-set"},
}

// wtobWB38Members are the members B's step record carries and W's does not, both null where the
// run names no pull request (StepRead.Record at B, 9c706020e9). A run that names one is outside
// the entry.
var wtobWB38Members = []string{"repo", "pull_request"}

// wtobWB38PlanDocument is the plan document B's step record names (model.StepRecord.PlanDocument,
// ddfa756cb7), which a write answers null since it reads no plan. A named plan document is outside
// the entry until a case and an approval cover it.
const wtobWB38PlanDocument = "plan_document"

// wtobWB38PlanDocumentCheck is nil where B's step record carries plan_document null and W's, where
// the case has one, lacks it.
func wtobWB38PlanDocumentCheck(w, b map[string]any) error {
	if _, has := w[wtobWB38PlanDocument]; has {
		return fmt.Errorf("WB-38 requires W's step record to lack %s", wtobWB38PlanDocument)
	}
	value, has := b[wtobWB38PlanDocument]
	if !has {
		return fmt.Errorf("WB-38 requires B's step record to carry %s", wtobWB38PlanDocument)
	}
	if value != nil {
		return fmt.Errorf("WB-38 permits B's step record %s null alone, as a write answers it, not %v", wtobWB38PlanDocument, value)
	}
	return nil
}

// wtobWB38Cut is both step records with repo, pull_request and plan_document taken out of B's,
// where W's lacks all three and B's holds each null.
func wtobWB38Cut(left, right any) (map[string]any, map[string]any, error) {
	w, wOK := left.(map[string]any)
	b, bOK := right.(map[string]any)
	if !wOK || !bOK {
		return nil, nil, fmt.Errorf("WB-38 requires both step records, got left=%T right=%T", left, right)
	}
	if err := wtobWB38PlanDocumentCheck(w, b); err != nil {
		return nil, nil, err
	}
	for _, member := range wtobWB38Members {
		if _, has := w[member]; has {
			return nil, nil, fmt.Errorf("WB-38 requires W's step record to lack %s", member)
		}
		if value, has := b[member]; !has || value != nil {
			return nil, nil, fmt.Errorf("WB-38 requires B's step record to carry %s null: a run that names a pull request is outside the entry", member)
		}
	}
	return w, wtobWithout(b, append(slices.Clone(wtobWB38Members), wtobWB38PlanDocument)...), nil
}

// wtobWB38Answer permits B's step record answer, and the answer a fresh key keeps of it, to carry
// repo, pull_request and plan_document null where W's carries none of them; every other member
// compares as it is.
func wtobWB38Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeObject || !wtobOnRoutes(c, identifierWB38Routes) {
		return nil
	}
	rule := wtobRule("WB-38")
	rule.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		w, b, err := wtobWB38Cut(left, right)
		if err != nil {
			return nil, nil, false, err
		}
		for _, member := range append(slices.Clone(wtobWB38Members), wtobWB38PlanDocument) {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$." + member, Kind: "compat", Source: "WB-38"})
		}
		return w, b, false, nil
	}
	out.Answer = append(out.Answer, rule)
	key, _, b, ok := wtobKeyRows(c)
	if !ok || c.Origin != wtobReplayFresh || b["response"] == nil {
		return nil
	}
	at := wtobKeyPath(key, "response")
	stored := wtobRule("WB-38")
	stored.UnwrapBody = func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		lStored, lOK := left.(map[string]any)
		rStored, rOK := right.(map[string]any)
		if !lOK || !rOK {
			return nil, nil, false, fmt.Errorf("WB-38 stored answers must be decoded on both sides, got left=%T right=%T", left, right)
		}
		_, rJSON, err := wtobWB38Cut(lStored["json"], rStored["json"])
		if err != nil {
			return nil, nil, false, fmt.Errorf("stored answer: %w", err)
		}
		raw, isRaw := rStored["raw"].(identifierRawJSONBytes)
		if !isRaw {
			return nil, nil, false, errors.New("WB-38 requires B's stored answer as JSON bytes")
		}
		cut := []byte(raw)
		for _, member := range append(slices.Clone(wtobWB38Members), wtobWB38PlanDocument) {
			if cut, _, err = identifierCutMember(cut, "$."+member); err != nil {
				return nil, nil, false, fmt.Errorf("WB-38 stored answer: %w", err)
			}
		}
		newRight := maps.Clone(rStored)
		newRight["json"], newRight["raw"] = rJSON, identifierRawJSONBytes(cut)
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: at, Kind: "compat", Source: "WB-38"})
		return lStored, newRight, false, nil
	}
	out.Paths = append(out.Paths, identifierWToBPathRule{At: at, Rule: stored})
	return nil
}

func wtobWB38Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

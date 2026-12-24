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

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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

func wtobActorEmpty(c *identifierWToBCase) bool {
	_, id, ok := wtobBodyActor(c)
	return ok && strings.TrimSpace(id) == ""
}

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

func wtobKeyRows(c *identifierWToBCase) (key string, w, b map[string]any, ok bool) {
	wKey, w, wOK := wtobKeyRow(c.W.RequestEffects, c.Request.IdempotencyKey)
	_, b, bOK := wtobKeyRow(c.B.RequestEffects, c.Request.IdempotencyKey)
	return wKey, w, b, wOK && bOK
}

func wtobKeyPath(key, column string) string {
	return r4TableLocation("request_keys", key, "after."+column).canonicalPath()
}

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

var errWtobGap = errors.New("a recipient the list leaves a gap")

func wtobRootAuthor(root *identifierWToBDirectRoot) string {
	if root == nil || !strings.HasPrefix(root.Target, "session:") {
		return ""
	}
	if root.TakenAsTurn && (strings.HasPrefix(root.Body, "/") || strings.HasPrefix(root.Body, "!")) {
		return ""
	}
	return strings.ToLower(root.Author)
}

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

func wtobAfterWhere(c *identifierWToBCase, table, column string, value any) ([]map[string]any, error) {
	rows, err := wtobAfterRows(c, table)
	return slices.DeleteFunc(rows, func(row map[string]any) bool { return !jsonEqualExact(row[column], value) }), err
}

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

func wtobRewriteStarted(c *identifierWToBCase) bool {
	answer, _ := wtobObject(c.B.Body)
	return answer["started"] == true
}

func wtobOnRoutes(c *identifierWToBCase, routes []identifierWToBRouteKey) bool {
	return slices.Contains(routes, identifierWToBRouteKey{Method: c.Request.Method, Pattern: c.Request.Pattern})
}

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

	wtobV1Patterns         wtobPatterns = 0
	wtobCensus10Patterns                = wtobRoutedPattern | wtobPersonPattern | wtobRoutedPersonPattern | wtobAttemptedPattern | wtobRolePattern | wtobFreshUnknownPattern | wtobOwnRemovalPattern
	wtobWB4cHeaderPatterns              = wtobRoutedPattern
	wtobWB1Patterns                     = wtobCensus10Patterns | wtobKeptRolePattern | wtobPendingRolePattern | wtobRoutedAttemptedPattern | wtobInterestReadsFailedPattern |
		wtobPlannedAttemptsPattern | wtobUnresolvedRolePattern
)

func (p wtobPatterns) has(pattern wtobPatterns) bool { return p&pattern != 0 }

func wtobContractWant(c *identifierWToBCase, admits wtobPatterns) (expectedWriteRecipients, string, error) {
	want, err := wtobPredictedWant(c)
	if err != nil {
		return want, "", err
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

var wtobRoleRetryAnswers = []string{"aged_retry", "rnk_bare_retry", "rnk_pref_retry"}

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

const (
	wtobRoleUnclaimed        = "unclaimed"
	wtobRoleClaimed          = "claimed"
	wtobRoleUnresolved       = "unresolved"
	wtobRoleHolderUnrecorded = "holder-unrecorded"
)

func wtobKeptRole(c *identifierWToBCase, want expectedWriteRecipients) bool {
	r, ok := c.Fixture.RoleRoutes[c.Answer]
	if !ok || r.Claim != wtobRoleUnclaimed || !want.Known || len(want.Items) != 1 || len(want.EventIDs) == 0 {
		return false
	}
	item := want.Items[0]
	return item.Kind == "role" && item.ID == r.Role && item.State == "will_keep" && item.SessionID == nil && len(item.Attempts) == 0
}

func wtobPendingRole(c *identifierWToBCase, want expectedWriteRecipients) bool {
	r, ok := c.Fixture.RoleRoutes[c.Answer]
	if !ok || r.Claim != wtobRoleClaimed || r.Holder == "" || !want.Known || len(want.Items) != 1 || len(want.EventIDs) == 0 {
		return false
	}
	item := want.Items[0]
	return item.Kind == "role" && item.ID == r.Role && item.State == "pending" && item.SessionID != nil && *item.SessionID == r.Holder && len(item.Attempts) == 0
}

func wtobOwnRemoval(c *identifierWToBCase, want expectedWriteRecipients) bool {
	if c.Shape != wtobShapeRefusedWrite || c.B.Status != http.StatusNoContent || !wtobOnRoutes(c, identifierWB12bRoutes) ||
		!want.Known || len(want.Items) != 0 || len(want.EventIDs) != 1 || !identifierRequestEffectsObserved(c.B.RequestEffects) {
		return false
	}
	events, err := wtobAppendedEvents(c.B.RequestEffects)
	return err == nil && slices.ContainsFunc(events, func(ev wtobEvent) bool { return ev.id == want.EventIDs[0] && ev.kind == "subscription.removed" })
}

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
	if c.Origin == wtobReplayBCreated {
		return wtobWB4cReplay(c, out)
	}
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

func wtobWB4cReplay(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeEmptyOrArray || c.Preference || c.W.Status != http.StatusNoContent || c.B.Status != http.StatusNoContent {
		return nil
	}
	rule := wtobPlainBareRule("WB-4c", true)
	rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader("WB-4c", "Idempotency-Replayed", wtobReplayedLine, wtobReplayedLine)
	out.Answer = append(out.Answer, rule)
	return nil
}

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

func wtobWB4dAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape != wtobShapeEmptyOrArray || c.Origin != wtobReplayWCreated {
		return nil
	}
	noContent := c.W.Status == http.StatusNoContent
	rule := wtobPlainBareRule("WB-4d", noContent)
	if c.Preference {
		rule = wtobEnvelopeRule("WB-4d", noContent, wtobUnknownAudience())
	}
	rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader("WB-4d", "Idempotency-Replayed", wtobReplayedLine, wtobReplayedLine)
	out.Answer = append(out.Answer, rule)
	return nil
}

func wtobWB4dObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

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

var wtobBroadcastPatterns = []string{"/api/v1/broadcasts", "/api/v2/broadcasts"}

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

func wtobWB6bAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	return nil
}

func wtobWB6bObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

func wtobWB6cAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	return nil
}

func wtobWB6cObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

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

var wtobStepWriteRoute = regexp.MustCompile(`^/api/v[12]/issues/[^/]+/steps/[^/]+(/(commit-set|rating|experiment))?$`)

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

func wtobWB8Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	return nil
}

func wtobWB8Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return nil
}

var (
	wtobAgentStatesPatterns = []string{"/api/v1/agents/states", "/api/v2/agents/states"}
	wtobBySessionPatterns   = []string{"/api/v1/me/asks/by-session", "/api/v2/me/asks/by-session"}
	wtobWaitingPatterns     = []string{"/api/v1/me/asks/waiting-count", "/api/v2/me/asks/waiting-count", "/api/v1/projects/{key}/asks/waiting-count", "/api/v2/projects/{key}/asks/waiting-count"}
	wtobNewReadPatterns     = slices.Concat(wtobAgentStatesPatterns, wtobBySessionPatterns, wtobWaitingPatterns)
)

func wtobNewReadAnswers(c *identifierWToBCase) (w, b identifierObservedAnswer, ok bool) {
	return wtobReadAnswersOf(c, wtobNewReadPatterns...)
}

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

func wtobNormalJSON(v any) (any, error) {
	encoded, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return decodeStrictJSON(encoded)
}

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

func wtobScopeRefusalBody(id string, left any) error {
	return wtobScopeRefusalWith(id, wtobScopeText, left)
}

func wtobScopeRefusalWith(id, text string, left any) error {
	lObj, ok := left.(map[string]any)
	if !ok || len(lObj) != 2 || lObj["code"] != "OAUTH_SCOPE_REQUIRED" || lObj["error"] != text {
		return fmt.Errorf("%s requires W's exact OAUTH_SCOPE_REQUIRED refusal", id)
	}
	return nil
}

var wtobWB11aStates = []string{"accepted", "open", "rejected"}

func wtobWB11aRefusalText(c *identifierWToBCase) (string, bool) {
	if !identifierWToBRoute(c, http.MethodPut, "/api/v2/comments/{id}/state") {
		return wtobScopeText, true
	}
	input, _ := wtobObject(c.Request.Body)
	state, _ := input["state"].(string)
	return identifierWToBStateScopeText(state), slices.Contains(wtobWB11aStates, state)
}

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

func wtobContractChecked(any) error { return nil }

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
	wtobCommentColumns = wtobSameNames("id", "issue_key", "artifact_id", "author", "body", "anchor", "reply_to", "answers", "ask_id",
		"turn", "resolved", "resolved_by", "resolved_at", "edited_at", "deleted_at", "deleted_by", "suggestion", "created_at")
	wtobCommentNullColumns = []string{"answers", "artifact_id", "ask_id", "deleted_at", "deleted_by", "edited_at", "reply_to", "turn"}
	wtobArtifactColumns    = map[string]string{"id": "id", "issue_key": "issue_key", "project": "project_key", "session_id": "session_id",
		"ref_key": "ref_key", "slug": "slug", "name": "name", "kind": "kind", "primary": "is_primary", "created_by": "created_by",
		"created_at": "created_at"}
)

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

func wtobRenamedObject(c *identifierWToBCase) (func(map[string]any) error, error) {
	want, err := wtobExpectedArtifact(c, wtobPathSegment(c, 0), !wtobV1(c))
	if err != nil {
		return nil, fmt.Errorf("WB-11a binds the renamed document: %w", err)
	}
	return func(obj map[string]any) error {
		return wtobMatchObject("WB-11a", obj, want, map[string]func(any) error{"write_recipients": wtobContractChecked})
	}, nil
}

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

const wtobActorMismatchBody = `{"code":"ACTOR_SESSION_MISMATCH","error":"this request acts for a session of its own, and its actor names another session; GET /api/v1/whoami names the session its credential proved, and otherwise its session parameter names it"}` + "\n"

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

const wtobScopeRefusalBytes = `{"code":"OAUTH_SCOPE_REQUIRED","error":"` + wtobScopeText + `"}` + "\n"

func wtobWB12bAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if c.Shape == wtobShapeRefusedWriteRepeat {
		return wtobWB12bRepeat(c, out)
	}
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

func wtobWB12bRepeat(c *identifierWToBCase, out *identifierWToBRules) error {
	if !wtobOnRoutes(c, identifierWB12bRoutes) || !identifierWToBScopeRefusal(c.W) || c.Request.Credential != credSharedAgent || c.Request.IdempotencyKey == "" {
		return nil
	}
	if acting := identifierWToBActingSession(c.Request); acting == "" || wtobPathSegment(c, 0) != acting {
		return nil
	}
	rule := wtobEmptyAnswerRule("WB-12b", c, func(left any) error { return wtobScopeRefusalBody("WB-12b", left) })
	rule.HeaderChecks["Www-Authenticate"] = wtobHeader("WB-12b", "Www-Authenticate", []string{wtobScopeChallenge}, nil)
	rule.HeaderChecks["Idempotency-Key"] = wtobHeader("WB-12b", "Idempotency-Key", nil, []string{c.Request.IdempotencyKey})
	rule.HeaderChecks["Idempotency-Replayed"] = wtobHeader("WB-12b", "Idempotency-Replayed", nil, wtobReplayedLine)
	out.Answer = append(out.Answer, rule)
	return nil
}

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

const (
	wtobNotSubscribedText = "session is not subscribed"
	wtobActorKindText     = "bearer callers require actor.kind session"
	wtobSessionParamText  = "this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session"
	wtobRefillingText     = "The agent list is refilling. Try again in a moment."
)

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
	if wtobOnRoutes(c, identifierWB14aRoutes) && wtobFxSucceeded(c.B) {
		return fmt.Errorf("WB-14a: B answers the restore %d, which WB-14a does not predict: B refuses every restore 409 RESTORE_NOT_AVAILABLE", c.B.Status)
	}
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

const wtobWB30WMismatchText = "this request's credential acts for a session of its own, and its actor names another writer; GET /api/v1/whoami names the credential's session"

const wtobWB30BSessionMismatchText = "this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session"

var wtobWB30AcceptanceFacts = []string{"task", "step", "kind", "role", "generation", "started_at", "ended_at", "result", "repo", "pull_request", "start_commit", "end_commit"}

func wtobDaemonOnlyText(record, key string) string {
	return "only a Legion daemon writes " + record + " of " + key + ": the session legion-daemon:" + wtobProjectOf(key) +
		", on a credential that acts for no person or on the daemon's own broker token, which holds legion-status and proves that" +
		" session, or the session legion-daemon:<P> of another project's daemon whose broker token holds legion-status, names P" +
		" and proves that session"
}

func wtobProjectOf(key string) string {
	if at := strings.LastIndex(key, "-"); at > 0 {
		return key[:at]
	}
	return key
}

func wtobWB30Caller(c *identifierWToBCase) bool {
	return c.Request.Credential == credPersonalPerson || c.Request.Credential == credBrokerPerson
}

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

func wtobFxQuery(req identifierWToBRequest, name string) (string, bool) {
	values, err := url.ParseQuery(req.RawQuery)
	if err != nil || !values.Has(name) {
		return "", false
	}
	return values.Get(name), true
}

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

const wtobWB32AssigneeText = "; or, for a run of role acceptance alone, the issue's assignee, on a credential that holds the person scope"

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

var identifierWB38Routes = []identifierWToBRouteKey{
	{http.MethodPut, "/api/v1/issues/{key}/steps/{id}"}, {http.MethodPut, "/api/v2/issues/{key}/steps/{id}"},
	{http.MethodPut, "/api/v1/issues/{key}/steps/{id}/rating"}, {http.MethodPut, "/api/v2/issues/{key}/steps/{id}/rating"},
	{http.MethodPut, "/api/v1/issues/{key}/steps/{id}/experiment"}, {http.MethodPut, "/api/v2/issues/{key}/steps/{id}/experiment"},
	{http.MethodPut, "/api/v1/issues/{key}/steps/{id}/commit-set"}, {http.MethodPut, "/api/v2/issues/{key}/steps/{id}/commit-set"},
}

var wtobWB38Members = []string{"repo", "pull_request"}

const wtobWB38PlanDocument = "plan_document"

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

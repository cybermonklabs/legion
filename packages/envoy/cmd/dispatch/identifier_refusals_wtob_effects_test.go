package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// identifierWToBListedMembers is each stored-row member an entry of the W-to-B compatibility list
// names, by entry. In a W-to-B comparison row pairing sets these members aside (rowSignature), so a
// row B writes as W does but for them pairs with W's and binds its id; each such member that
// differs is still a difference, which only its entry's path rule may judge. text_trees.version is
// a key column of its table, so the pairing also resolves the row's key across it.
var identifierWToBListedMembers = []identifierWToBListedMember{
	{Entry: "WB-10a", Table: "events", Member: "published_destinations"},
	{Entry: "WB-12d", Table: "events", Member: "actor.act.session"},
	// subscriptionRemovedPayload carries the removal's actor as by (api/subscribers.go:452-458 at
	// B), so the session B records in the actor's act is in the payload's copy too.
	{Entry: "WB-12d", Table: "events", Member: "payload.by.act.session"},
	{Entry: "WB-16", Table: "events", Member: "payload.needs"},
	{Entry: "WB-17", Table: "events", Member: "payload.rank_revision"},
	{Entry: "WB-19", Table: "artifact_versions", Member: "renderer_version"},
	{Entry: "WB-19", Table: "text_trees", Member: "version"},
	{Entry: "WB-34", Table: "events", Member: "payload.rank_order"},
	{Entry: "WB-35", Table: "events", Member: "payload.visibility"},
}

const (
	wtobFxIssueSubjectPrefix = "notifications.dispatch.issue."
	wtobFxNotificationStream = "ENVOY_NOTIFICATIONS"
	wtobFxRosterStoreText    = "dispatch: store the listener's answer; this process alone reads it"
	wtobFxSweepText          = "webhook redelivery sweep got an answer that names no App budget; it cannot hold to the budget's floor until an answer does"
	wtobFxSweepFailedText    = "webhook redelivery sweep failed"
	wtobFxExpiryTextW        = "dispatch outbox: an expiry notice names no copy this outbox kept for a role; it is passed over"
	wtobFxExpiryTextB        = "dispatch outbox: an expiry notice names no copy this outbox answers for on a role; it is passed over"
	wtobFxCIWatchRelease     = "duty_holds dispatch-ci-record-watch: released by the stopped process"
	wtobFxTaskProgressRule   = "paragraph-task-markers-v1"
	wtobFxStoredRecipients   = "successor value write recipients"
	wtobFxVaryTwoLines       = "Accept-Encoding\x00Dispatch-Trees"
	wtobFxVaryMerged         = "Accept-Encoding, Dispatch-Trees, Prefer"
)

// wtobFxParam is the decoded path segment the request's route pattern names {name}.
func wtobFxParam(req identifierWToBRequest, name string) (string, bool) {
	pattern, path := strings.Split(req.Pattern, "/"), strings.Split(req.Path, "/")
	if len(pattern) != len(path) {
		return "", false
	}
	for i, segment := range pattern {
		if segment == "{"+name+"}" {
			value, err := url.PathUnescape(path[i])
			return value, err == nil
		}
	}
	return "", false
}

func wtobFxRead(req identifierWToBRequest) bool {
	return strings.EqualFold(req.Method, http.MethodGet) || strings.EqualFold(req.Method, http.MethodHead)
}

func wtobFxSucceeded(a identifierObservedAnswer) bool { return a.Status >= 200 && a.Status < 300 }

func wtobFxObserved(c *identifierWToBCase) (w, b *identifierRequestEffectDelta, ok bool) {
	w, b = c.W.RequestEffects, c.B.RequestEffects
	return w, b, identifierRequestEffectsObserved(w) && identifierRequestEffectsObserved(b)
}

// wtobFxBodySession is the session the request body's actor names, "" where it names none.
func wtobFxBodySession(body []byte) string {
	var in struct {
		Actor *struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"actor"`
	}
	if json.Unmarshal(body, &in) != nil || in.Actor == nil || in.Actor.Kind != "session" {
		return ""
	}
	return in.Actor.ID
}

// wtobFxBodyNamesWriter reports whether the request body names any actor at all, which takes a
// person-scoped caller off correctionActor's person arm (api/comment_actions.go:92-95 at B).
func wtobFxBodyNamesWriter(body []byte) bool {
	var in struct {
		Actor *struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"actor"`
	}
	return json.Unmarshal(body, &in) == nil && in.Actor != nil && (in.Actor.Kind != "" || in.Actor.ID != "")
}

func wtobFxImage(row r4TableRow, name string) map[string]any {
	image, _ := row.Columns[name].(map[string]any)
	return image
}

func wtobFxOperation(row r4TableRow) string {
	op, _ := row.Columns["operation"].(string)
	return op
}

// wtobFxRowImage is a row as its side left it: a request-effect row's after image (its before image
// where it was deleted), or an R4 snapshot row's own columns.
func wtobFxRowImage(row r4TableRow) map[string]any {
	op, delta := row.Columns["operation"].(string)
	switch {
	case !delta:
		return row.Columns
	case op == "deleted":
		return wtobFxImage(row, "before")
	}
	return wtobFxImage(row, "after")
}

// wtobFxAdded is each row of table that d's window added.
func wtobFxAdded(d *identifierRequestEffectDelta, table string) []r4TableRow {
	var out []r4TableRow
	for _, row := range d.Tables[table] {
		if wtobFxOperation(row) == "added" && wtobFxImage(row, "after") != nil {
			out = append(out, row)
		}
	}
	return out
}

func wtobFxText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	}
	return fmt.Sprint(v)
}

func wtobFxInt(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	case float64:
		return int64(x), x == float64(int64(x))
	case int64:
		return x, true
	case int:
		return int64(x), true
	}
	return 0, false
}

func wtobFxTime(v any) (time.Time, bool) {
	s, ok := v.(string)
	if !ok {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, s)
	return at, err == nil
}

func wtobFxStrings(v any) ([]string, bool) {
	switch x := v.(type) {
	case []string:
		return x, true
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			s, ok := e.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}

// wtobFxHeader is a call's header name as its capture holds it, one string per line.
func wtobFxHeader(call map[string]any, name string) ([]string, bool) {
	headers, _ := call["headers"].(map[string]any)
	v, ok := headers[name]
	if !ok {
		return nil, false
	}
	values, _ := wtobFxStrings(v)
	return values, true
}

// wtobFxInterestRead is the one subject of an interests read, GET /v1/interests/?subject=S.
func wtobFxInterestRead(call map[string]any) (string, bool) {
	if call["method"] != http.MethodGet || call["escaped_path"] != "/v1/interests/" {
		return "", false
	}
	query, _ := call["query"].(map[string]any)
	subjects, ok := wtobFxStrings(query["subject"])
	if !ok || len(subjects) != 1 || len(query) != 1 {
		return "", false
	}
	return subjects[0], true
}

func wtobFxEventID(after map[string]any) string { return wtobFxText(after["id"]) }

// wtobFxCallEvent is the events row id an outbox notification names, "" for a call of another
// source.
func wtobFxCallEvent(call map[string]any) string {
	event, _ := identifierPublishEnvelope(call)["event_id"].(string)
	if id, ok := strings.CutPrefix(event, "dispatch-"); ok && id != "" && strings.Trim(id, "0123456789") == "" {
		return id
	}
	return ""
}

// wtobFxTakeCalls takes calls of one log off side, lowering by the number taken each of probes the
// side's delta counts.
func wtobFxTakeCalls(entry, source string, side int, log string, calls []int, d *identifierRequestEffectDelta, probes ...string) identifierWToBTakeOut {
	out := identifierWToBTakeOut{Entry: entry, Source: source, Side: side, Log: log, Calls: calls}
	for _, probe := range probes {
		if _, counted := d.Probes[probe]; counted {
			if out.Probes == nil {
				out.Probes = map[string]int64{}
			}
			out.Probes[probe] += int64(len(calls))
		}
	}
	return out
}

func wtobFxPath(entry, at string, unwrap func(left, right any) (any, any, bool, error)) identifierWToBPathRule {
	return identifierWToBPathRule{At: at, Rule: identifierCompatibilityRule{ID: entry,
		UnwrapBody: func(left, right any, _ identifierComparisonConfig, _ *identifierComparisonResult) (any, any, bool, error) {
			return unwrap(left, right)
		}}}
}

func wtobFxClone(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = wtobFxClone(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = wtobFxClone(e)
		}
		return out
	case []byte:
		return slices.Clone(x)
	case identifierRawJSONBytes:
		return identifierRawJSONBytes(slices.Clone(x))
	}
	return v
}

// wtobFxObjectsAt is each object of root at pattern, a comparator path whose "[*]" takes every
// element of an array, by its own path.
func wtobFxObjectsAt(root any, pattern string) map[string]map[string]any {
	out := map[string]map[string]any{}
	var walk func(v any, path, rest string)
	walk = func(v any, path, rest string) {
		if rest == "" {
			if obj, ok := v.(map[string]any); ok {
				out[path] = obj
			}
			return
		}
		if after, ok := strings.CutPrefix(rest, "[*]"); ok {
			arr, _ := v.([]any)
			for i, e := range arr {
				walk(e, fmt.Sprintf("%s[%d]", path, i), after)
			}
			return
		}
		rest = strings.TrimPrefix(rest, ".")
		end := strings.IndexAny(rest, ".[")
		if end < 0 {
			end = len(rest)
		}
		obj, _ := v.(map[string]any)
		if child, ok := obj[rest[:end]]; ok {
			walk(child, path+"."+rest[:end], rest[end:])
		}
	}
	walk(root, "$", strings.TrimPrefix(pattern, "$"))
	return out
}

// wtobFxSetMember is raw, a JSON object's text, with its top-level member name's value replaced by
// value's encoding, every other byte as it was. Every writer whose bytes this edits encodes with
// encoding/json, so the value's escapes are the writer's own.
func wtobFxSetMember(raw []byte, name string, value any) ([]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return wtobFxSetMemberBytes(raw, name, encoded)
}

func wtobFxSetMemberBytes(raw []byte, name string, value []byte) ([]byte, error) {
	start := identifierJSONSkipSpace(raw, 0)
	if start >= len(raw) {
		return nil, fmt.Errorf("member %q of an empty text", name)
	}
	span, err := identifierJSONFindMember(raw, start, name)
	if err != nil {
		return nil, err
	}
	return slices.Concat(raw[:span.valueStart], value, raw[span.valueEnd:]), nil
}

// wtobFxMemberBytes is the raw value of raw's top-level member name.
func wtobFxMemberBytes(raw []byte, name string) ([]byte, error) {
	start := identifierJSONSkipSpace(raw, 0)
	if start >= len(raw) {
		return nil, fmt.Errorf("member %q of an empty text", name)
	}
	span, err := identifierJSONFindMember(raw, start, name)
	if err != nil {
		return nil, err
	}
	return raw[span.valueStart:span.valueEnd], nil
}

// wtobFxData is a notification's data, {raw, json}, opened for editing: a copy of it, its envelope
// and the envelope's raw bytes.
type wtobFxData struct {
	out map[string]any
	env map[string]any
	raw []byte
}

func wtobFxOpenData(v any) (wtobFxData, bool) {
	data, ok := v.(map[string]any)
	if !ok {
		return wtobFxData{}, false
	}
	out, _ := wtobFxClone(data).(map[string]any)
	env, _ := out["json"].(map[string]any)
	raw, isRaw := identifierEffectBytes(out["raw"])
	if env == nil || !isRaw || len(raw) == 0 {
		return wtobFxData{}, false
	}
	return wtobFxData{out: out, env: env, raw: raw}, true
}

func (d *wtobFxData) set(name string, value any) error {
	raw, err := wtobFxSetMember(d.raw, name, value)
	if err != nil {
		return err
	}
	d.raw, d.env[name] = raw, value
	return nil
}

func (d *wtobFxData) cut(name string) error {
	raw, _, err := identifierCutMember(d.raw, "$."+name)
	if err != nil {
		return err
	}
	d.raw = raw
	delete(d.env, name)
	return nil
}

func (d *wtobFxData) value() map[string]any {
	d.out["raw"] = identifierRawJSONBytes(d.raw)
	return d.out
}

// event is the event an outbox envelope carries as its payload text (envelope,
// outbox/publisher.go:1955-1985 at B), decoded, with the text.
func (d *wtobFxData) event() (map[string]any, []byte, bool) {
	text, ok := d.env["payload"].(string)
	if !ok {
		return nil, nil, false
	}
	event, err := decodeStrictJSON([]byte(text))
	obj, isObject := event.(map[string]any)
	return obj, []byte(text), err == nil && isObject
}

// wtobFxEnvelopeEventOf is the event the envelope of call carries, nil where it carries none.
func wtobFxEnvelopeEventOf(call map[string]any) map[string]any {
	data, ok := wtobFxOpenData(call["data"])
	if !ok {
		return nil
	}
	event, _, _ := data.event()
	return event
}

// wtobFxSameLine reports whether two log lines are one line but for their time, which each process
// stamps on its own clock.
func wtobFxSameLine(l, r r4LogEntry) bool {
	for _, attr := range sortedMapKeys(l.Attrs, r.Attrs) {
		if attr == "time" {
			continue
		}
		if !jsonEqualExact(l.Attrs[attr], r.Attrs[attr]) {
			return false
		}
	}
	return true
}

// wtobFxExtraLines is each line of b, in order, that the entry adds: the lines left once every line
// of w is met, in order, by the next line of b equal to it but for its time. Every added line must
// be one extra takes.
func wtobFxExtraLines(w, b []r4LogEntry, extra func(r4LogEntry) bool) ([]int, error) {
	var taken []int
	i := 0
	for j, line := range b {
		if i < len(w) && wtobFxSameLine(w[i], line) {
			i++
			continue
		}
		if !extra(line) {
			return nil, fmt.Errorf("line %d of the right side is neither the left side's next line nor one the entry names", j)
		}
		taken = append(taken, j)
	}
	if i != len(w) {
		return nil, fmt.Errorf("the right side lacks line %d of the left side", i)
	}
	return taken, nil
}

func wtobFxLine(entry r4LogEntry, level, msg string) bool {
	return entry.Attrs["level"] == level && entry.Attrs["msg"] == msg
}

// wtobFxStreams is each stream name of w or b whose base name, after any "<part>|" prefix, is base.
func wtobFxStreams(w, b map[string][]r4LogEntry, base string) []string {
	var out []string
	for _, stream := range sortedMapKeys(w, b) {
		if stream == base || strings.HasSuffix(stream, "|"+base) || strings.HasSuffix(stream, base) && base == "loop-log" {
			out = append(out, stream)
		}
	}
	return out
}

// wtobWB6eAnswer takes out the one interests read each B-created replay of a failed keyed
// POST /api/v2/projects/{key}/architecture-syncs makes for its stored architecture.sync_failed
// event (refreshWriteRecipients, api/write_recipients.go:505-534 at B), under replayStoredAnswer's
// own conditions: a stored object's recipients are read on every repeat, a stored 204 or array's
// only where the repeat carries the preference (api/request_keys.go:1534-1538 at B).
func wtobWB6eAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !strings.HasPrefix(c.CaseID, "r4/architecture-failure/keyed") ||
		!identifierWToBRoute(c, http.MethodPost, "/api/v2/projects/{key}/architecture-syncs") || c.Origin != wtobReplayBCreated {
		return nil
	}
	switch {
	case c.Shape == wtobShapeObject:
	case c.Shape == wtobShapeEmptyOrArray && c.Preference:
	default:
		return nil
	}
	project, ok := wtobFxParam(c.Request, "key")
	_, b, observed := wtobFxObserved(c)
	if !ok || !observed {
		return nil
	}
	subject := "notifications.dispatch.project." + project + ".architecture.sync_failed"
	var reads []int
	for i, call := range b.Calls["listener"] {
		if s, ok := wtobFxInterestRead(call); ok && s == subject {
			reads = append(reads, i)
		}
	}
	switch len(reads) {
	case 0:
		return nil
	case 1:
		out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-6e", "the stored event's interests read", 1, "listener", reads, b, "listener_requests"))
		return nil
	}
	return fmt.Errorf("B's replay made %d interests reads of the stored event's subject, where the entry permits one", len(reads))
}

func wtobWB6eObservation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

var wtobFxNewReadRoutes = []string{
	"/api/v1/agents/states", "/api/v2/agents/states",
	"/api/v1/me/asks/by-session", "/api/v2/me/asks/by-session",
	"/api/v1/me/asks/waiting-count", "/api/v2/me/asks/waiting-count",
	"/api/v1/projects/{key}/asks/waiting-count", "/api/v2/projects/{key}/asks/waiting-count",
}

func wtobFxAgentStates(pattern string) bool {
	return pattern == "/api/v1/agents/states" || pattern == "/api/v2/agents/states"
}

// wtobWB9cAnswer takes out what B's new read routes add to a request W's router answered: the
// broker's DPoP proof row and token introspection on the three asks routes (store/dpop_proofs.go:44
// at B), and zero or one listener session read on agents/states, made where rosterSessions finds
// no usable stored roster (api/agents.go:186-213,252 at B). A HEAD is its GET's route state.
func wtobWB9cAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !wtobFxRead(c.Request) || !slices.Contains(wtobFxNewReadRoutes, c.Request.Pattern) || !wtobFxRouterNotFound(c.W) {
		return nil
	}
	_, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	if !wtobFxAgentStates(c.Request.Pattern) && c.Request.Credential == credBrokerPerson {
		if err := wtobFxBrokerProof("WB-9c", c, b, out); err != nil {
			return err
		}
	}
	if wtobFxAgentStates(c.Request.Pattern) {
		var reads []int
		for i, call := range b.Calls["listener"] {
			if call["method"] == http.MethodGet && call["escaped_path"] == "/v1/sessions" {
				reads = append(reads, i)
			}
		}
		switch len(reads) {
		case 0:
		case 1:
			out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-9c", "agents/states listener session read", 1, "listener", reads, b, "listener_requests", "listener_session_reads"))
		default:
			return fmt.Errorf("B's agents/states answer made %d listener session reads, where the entry permits zero or one", len(reads))
		}
	}
	return nil
}

// wtobFxBrokerProof takes out what a broker token's request to a route W's router refused spends on
// B once the route authenticates it: its one DPoP proof row, for the request's own path
// (store/dpop_proofs.go:44 at B), and its one token introspection.
func wtobFxBrokerProof(entry string, c *identifierWToBCase, b *identifierRequestEffectDelta, out *identifierWToBRules) error {
	proofs := wtobFxAdded(b, "dpop_proofs")
	if len(proofs) != 1 {
		return fmt.Errorf("B's window added %d dpop_proofs rows, where the entry permits the request's own one", len(proofs))
	}
	htu, err := url.Parse(wtobFxText(wtobFxImage(proofs[0], "after")["htu"]))
	if err != nil || htu.EscapedPath() != c.Request.Path {
		return fmt.Errorf("B's dpop_proofs row is no proof of the request's own path")
	}
	out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: entry, Source: "the request's own DPoP proof", Side: 1, Table: "dpop_proofs", Rows: []string{proofs[0].Key}})
	var introspections []int
	for i, call := range b.Calls["broker-introspection"] {
		if call["escaped_path"] == "/v1/oauth/introspect" {
			introspections = append(introspections, i)
		}
	}
	if len(introspections) != 1 {
		return fmt.Errorf("B made %d broker token introspections, where the entry permits one", len(introspections))
	}
	out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls(entry, "the broker token's introspection", 1, "broker-introspection", introspections, b))
	return nil
}

// wtobFxRouterNotFound reports whether W's router answered the request 404 for a route it lacks
// (identifierWToBRouterNotFound). A HEAD's answer has no body to show it, so its paired GET, the
// same route state, does, under the GET's method.
func wtobFxRouterNotFound(a identifierObservedAnswer) bool {
	if identifierWToBRouterNotFound(a) {
		return true
	}
	if a.Status != http.StatusNotFound || a.Sent == nil || !strings.EqualFold(a.Sent.Method, http.MethodHead) || a.PairedGET == nil {
		return false
	}
	get, sent := *a.PairedGET, *a.Sent
	sent.Method = http.MethodGet
	get.Method, get.Sent = http.MethodGet, &sent
	return identifierWToBRouterNotFound(get)
}

// wtobFxObservationPattern is the route pattern of an R4 observation's answer name. An answer that
// names no request still shows its route where W's router refused it, since the refusal names the
// path it found no route for (identifierWToBRouterNotFound), and each route WB-9c names whose
// pattern holds no path value is its own path.
func wtobFxObservationPattern(c *identifierWToBObservationCase, name string) string {
	if pattern := c.Requests[name].Pattern; pattern != "" {
		return pattern
	}
	for _, obs := range []r4Observation{c.B, c.W} {
		if a, ok := obs.Answers[name]; ok && a.Sent != nil {
			return a.Sent.Pattern
		}
	}
	refusal, _ := identifierDecodedBody(c.W.Answers[name]).(map[string]any)
	route, refused := strings.CutPrefix(wtobFxText(refusal["error"]), "no route for GET ")
	if c.W.Answers[name].Status == http.StatusNotFound && refused && (refusal["code"] == "NOT_FOUND" || refusal["code"] == "NO_ROUTE") && slices.Contains(wtobFxNewReadRoutes, route) {
		return route
	}
	return ""
}

// wtobWB9cObservation takes out each agents/states step's one listener session read from its
// step's probe, and the WARN line an agents/states read logs where the roster store fails
// (api/issue_route_status.go:432-434 at B), one per such read.
func wtobWB9cObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	var states []string
	for _, name := range sortedMapKeys(c.W.Answers, c.B.Answers) {
		if _, ok := c.B.Answers[name]; ok && wtobFxAgentStates(wtobFxObservationPattern(c, name)) {
			states = append(states, name)
		}
	}
	for _, name := range states {
		probe := name + "|listener_session_reads"
		reads := c.B.Probes[probe]
		switch {
		case reads == 0 || c.W.Probes[probe] == reads:
			continue
		case reads > 1:
			return fmt.Errorf("agents/states step %s made %d listener session reads, where the entry permits zero or one", name, reads)
		}
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-9c", Source: "agents/states listener session read", Side: 1, Probes: map[string]int64{probe: 1}})
	}
	budget := len(states)
	for _, stream := range wtobFxStreams(c.W.Logs, c.B.Logs, "roster-store") {
		w, b := c.W.Logs[stream], c.B.Logs[stream]
		if len(b) <= len(w) {
			continue
		}
		lines, err := wtobFxExtraLines(w, b, func(e r4LogEntry) bool { return wtobFxLine(e, "WARN", wtobFxRosterStoreText) })
		if err != nil {
			return fmt.Errorf("log:%s: %w", stream, err)
		}
		if budget -= len(lines); budget < 0 {
			return fmt.Errorf("log:%s holds more roster-store lines than the observation's agents/states reads", stream)
		}
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-9c", Source: "agents/states roster store line", Side: 1, Stream: stream, Lines: lines})
	}
	return nil
}

// wtobFxPairedEvents is each events row b added that pairs with a row w added: a row of one event
// type pairs with the other side's row of that type with the same owner and seq
// (identifierEventOwner). An event only B writes, because B accepts a write W refused, has no such
// row on W and pairs with none.
func wtobFxPairedEvents(w, b *identifierRequestEffectDelta) []r4TableRow {
	key := func(row r4TableRow) string {
		after := wtobFxImage(row, "after")
		owner, _, _, _, _ := identifierEventOwner(after)
		return wtobFxText(after["type"]) + "\x00" + owner + "\x00" + wtobFxText(after["seq"])
	}
	left := map[string]int{}
	for _, row := range wtobFxAdded(w, "events") {
		left[key(row)]++
	}
	var out []r4TableRow
	for _, row := range wtobFxAdded(b, "events") {
		if k := key(row); left[k] > 0 {
			left[k]--
			out = append(out, row)
		}
	}
	return out
}

// wtobFxProjectSubject is the key-only subject and the project-keyed subject B's outbox publishes
// an issue event on: an event of an issue alone whose project is the row's own or the issue's
// stored one (selectEventDestinations and OwnerSubjects, outbox/publisher.go:1343-1347,1937-1942
// at B, and the batch's coalesce(e.project_key, i.project_key), outbox/batch_read.go:147 at B).
func wtobFxProjectSubject(after map[string]any, projects map[string]string) (keyOnly, project string, ok bool) {
	key, kind := wtobFxText(after["issue_key"]), wtobFxText(after["type"])
	if key == "" || after["artifact_id"] != nil || kind == "" {
		return "", "", false
	}
	p := wtobFxText(after["project_key"])
	if p == "" {
		p = projects[key]
	}
	if p == "" {
		return "", "", false
	}
	return contracts.LegacyDispatchIssueSubject(key, kind), contracts.DispatchIssueSubject(p, key, kind), true
}

// wtobFxIssueProjects is, by issue key, each issue's project as the outbox reads it once the
// window's transaction committed: the snapshot before the window's (Projects), over which an
// issues row the window wrote gives its after image's project, as for an issue the window created.
func wtobFxIssueProjects(d *identifierRequestEffectDelta) map[string]string {
	projects := maps.Clone(d.Projects)
	if projects == nil {
		projects = map[string]string{}
	}
	for _, row := range d.Tables["issues"] {
		after := wtobFxImage(row, "after")
		if key, project := wtobFxText(after["key"]), wtobFxText(after["project_key"]); key != "" && project != "" {
			projects[key] = project
		}
	}
	return projects
}

// wtobFxCutProjectSubject is right, an events row's published_destinations on B, without the one
// project-keyed subject that stands right after its key-only subject, where expect names it; false
// where right holds none.
func wtobFxCutProjectSubject(right []string, expect func(keyOnly string) (string, bool)) ([]string, bool) {
	for i := 1; i < len(right); i++ {
		if want, ok := expect(right[i-1]); ok && right[i] == want {
			return slices.Delete(slices.Clone(right), i, i+1), true
		}
	}
	return nil, false
}

// wtobFxStructuralProject names the project-keyed form of a key-only subject: the same subject with
// one project token, holding no dot, after the issue prefix.
func wtobFxStructuralProject(keyOnly string) func(string) bool {
	rest, ok := strings.CutPrefix(keyOnly, wtobFxIssueSubjectPrefix)
	return func(candidate string) bool {
		inner, has := strings.CutPrefix(candidate, wtobFxIssueSubjectPrefix)
		project, tail, cut := strings.Cut(inner, ".")
		return ok && has && cut && project != "" && tail == rest
	}
}

// wtobFxDestinationsRule permits B's published_destinations as W's with the project-keyed subject
// after the key-only one: from expect, or, where expect is nil, of the subject's own form. Values
// held as JSON texts, as an R4 observation reads them, are judged whole.
func wtobFxDestinationsRule(expect map[string]string) func(left, right any) (any, any, bool, error) {
	project := func(keyOnly string) (string, bool) {
		if expect != nil {
			p, ok := expect[keyOnly]
			return p, ok
		}
		return "", false
	}
	return func(left, right any) (any, any, bool, error) {
		l, lText := wtobFxDestinations(left)
		r, rText := wtobFxDestinations(right)
		if l == nil || r == nil || len(r) != len(l)+1 {
			return left, right, false, nil
		}
		var cut []string
		var found bool
		if expect != nil {
			cut, found = wtobFxCutProjectSubject(r, project)
		} else {
			for i := 1; i < len(r) && !found; i++ {
				if wtobFxStructuralProject(r[i-1])(r[i]) {
					cut, found = slices.Delete(slices.Clone(r), i, i+1), true
				}
			}
		}
		if !found {
			return left, right, false, nil
		}
		if lText || rText {
			if !slices.Equal(cut, l) {
				return nil, nil, false, fmt.Errorf("published_destinations differ beyond the project-keyed subject")
			}
			return nil, nil, true, nil
		}
		out := make([]any, len(cut))
		for i, s := range cut {
			out[i] = s
		}
		return left, out, false, nil
	}
}

// wtobFxDestinations is a published_destinations value as its subjects, and whether it was held as
// a JSON text.
func wtobFxDestinations(v any) ([]string, bool) {
	if text, ok := v.(string); ok {
		var out []string
		if json.Unmarshal([]byte(text), &out) != nil {
			return nil, true
		}
		return out, true
	}
	out, _ := wtobFxStrings(v)
	return out, false
}

// wtobWB10aAnswer permits each paired issue event's project-keyed destination in B's events row and
// takes out the one NATS copy B publishes on it, which must be B's key-only publish of the same
// event but for the members a copy on another subject has of its own (wtobFxSameCopy), and carry
// WB-13's header. The copy is marked, not deleted, so the stream's order still counts it.
func wtobWB10aAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	calls := b.Calls["nats"]
	expect := map[string]string{}
	projects := wtobFxIssueProjects(b)
	var copies []int
	for _, row := range wtobFxPairedEvents(w, b) {
		after := wtobFxImage(row, "after")
		keyOnly, project, ok := wtobFxProjectSubject(after, projects)
		if !ok {
			continue
		}
		id := wtobFxEventID(after)
		owner, copied := -1, -1
		for i, call := range calls {
			if wtobFxCallEvent(call) != id {
				continue
			}
			switch call["subject"] {
			case keyOnly:
				owner = i
			case project:
				if copied >= 0 {
					return fmt.Errorf("B published event %s twice on its project-keyed subject", id)
				}
				copied = i
			}
		}
		if copied < 0 {
			continue
		}
		if owner < 0 {
			return fmt.Errorf("B published event %s on its project-keyed subject but not on its key-only subject", id)
		}
		if err := wtobFxSameCopy(calls[owner], calls[copied], "dispatch-"+id, project); err != nil {
			return fmt.Errorf("event %s: %w", id, err)
		}
		expect[keyOnly] = project
		copies = append(copies, copied)
	}
	if len(copies) == 0 {
		return nil
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-10a", "table:events[*].after.published_destinations", wtobFxDestinationsRule(expect)))
	slices.Sort(copies)
	out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-10a", "project-keyed copy", 1, "nats", copies, b, "nats_stream_head"))
	return nil
}

// wtobFxSameCopy holds a project-keyed copy to the key-only publish of its event. The two differ in
// their subject, their stream sequence and storage time, their Nats-Msg-Id
// (dispatch-<id>:<subject>, bus.ForwardMsgID) and the envelope's topic, which the outbox sets to
// each copy's own subject (outbox/batch.go:524 at B): the copy's envelope bytes are the key-only
// publish's with that member's value alone written as the copy's subject, and its stored_at follows
// the key-only publish's as its sequence does. Every other member is equal.
func wtobFxSameCopy(owner, copied map[string]any, event, subject string) error {
	if id, _ := wtobFxHeader(copied, "Nats-Msg-Id"); !slices.Equal(id, []string{bus.ForwardMsgID(event, subject)}) {
		return fmt.Errorf("the project-keyed copy's Nats-Msg-Id is not its event's on its subject")
	}
	if stream, _ := wtobFxHeader(copied, "Nats-Expected-Stream"); !slices.Equal(stream, []string{wtobFxNotificationStream}) {
		return fmt.Errorf("the project-keyed copy does not require the notification stream")
	}
	raw := func(call map[string]any) []byte {
		data, _ := call["data"].(map[string]any)
		envelope, _ := identifierEffectBytes(data["raw"])
		return envelope
	}
	want, err := wtobFxWithTopic(raw(owner), subject)
	if err != nil {
		return fmt.Errorf("the key-only publish's envelope: %w", err)
	}
	if !bytes.Equal(raw(copied), want) {
		return fmt.Errorf("the project-keyed copy's envelope is not the key-only publish's with its own subject as topic")
	}
	if err := wtobFxStoredInOrder(owner, copied); err != nil {
		return err
	}
	strip := func(call map[string]any) map[string]any {
		out := maps.Clone(call)
		for _, member := range []string{"subject", "sequence", "stored_at", "data"} {
			delete(out, member)
		}
		headers, _ := out["headers"].(map[string]any)
		headers = maps.Clone(headers)
		delete(headers, "Nats-Msg-Id")
		out["headers"] = headers
		return out
	}
	if !jsonEqualExact(strip(owner), strip(copied)) {
		return fmt.Errorf("the project-keyed copy differs from the key-only publish beyond its subject, sequence, stored_at, Nats-Msg-Id and envelope topic")
	}
	return nil
}

// wtobFxWithTopic is raw, an envelope's bytes, with its topic member's value alone written as topic.
func wtobFxWithTopic(raw []byte, topic string) ([]byte, error) {
	start := identifierJSONSkipSpace(raw, 0)
	if start >= len(raw) {
		return nil, fmt.Errorf("no envelope bytes")
	}
	span, err := identifierJSONFindMember(raw, start, "topic")
	if err != nil {
		return nil, err
	}
	value, err := json.Marshal(topic)
	if err != nil {
		return nil, err
	}
	return slices.Concat(raw[:span.valueStart], value, raw[span.valueEnd:]), nil
}

// wtobFxStoredInOrder holds two messages of one stream to the order JetStream stores them in: the
// one of the later sequence was stored no earlier. A message that names no stored_at is held to
// nothing.
func wtobFxStoredInOrder(a, b map[string]any) error {
	aAt, aHas := a["stored_at"]
	bAt, bHas := b["stored_at"]
	if !aHas && !bHas {
		return nil
	}
	aTime, aOK := wtobFxTime(aAt)
	bTime, bOK := wtobFxTime(bAt)
	aSeq, _ := wtobFxInt(a["sequence"])
	bSeq, _ := wtobFxInt(b["sequence"])
	if !aOK || !bOK || aSeq < bSeq && bTime.Before(aTime) || bSeq < aSeq && aTime.Before(bTime) {
		return fmt.Errorf("the project-keyed copy's stored_at does not follow the key-only publish's in their stream's order")
	}
	return nil
}

// wtobFxReceiptTables are the tables of an R4 observation that hold an attempt set's receipts,
// events rows of one type each, whole (r4NativeCaptureAttemptSetPast), by their name after a
// case's prefix.
var wtobFxReceiptTables = []string{"message.delivery", "comment.delivery"}

// wtobFxProjectCopies is the number of rows that name a project-keyed destination after their
// key-only one.
func wtobFxProjectCopies(rows []r4TableRow) int64 {
	copies := int64(0)
	for _, row := range rows {
		dests, _ := wtobFxDestinations(row.Columns["published_destinations"])
		for i := 1; i < len(dests); i++ {
			if wtobFxStructuralProject(dests[i-1])(dests[i]) {
				copies++
				break
			}
		}
	}
	return copies
}

// wtobWB10aObservation permits the project-keyed destination in an R4 observation's own events rows
// and in its attempt sets' receipts (wtobFxReceiptTables), and lowers its counts of destinations
// and stored copies by one for each of its events rows, and takes out the project-keyed envelope
// B's stream stored of each such event (wtobFxStoredCopies).
func wtobWB10aObservation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	for _, name := range sortedMapKeys(c.W.Tables, c.B.Tables) {
		receipts := slices.Contains(wtobFxReceiptTables, name[strings.LastIndex(name, "|")+1:])
		if receipts && len(c.W.Tables[name]) > 0 && wtobFxProjectCopies(c.B.Tables[name]) > 0 {
			out.Paths = append(out.Paths, wtobFxPath("WB-10a", "table:"+name+"[*].published_destinations", wtobFxDestinationsRule(nil)))
		}
	}
	copies := wtobFxProjectCopies(c.B.Tables["events"])
	if copies == 0 || len(c.W.Tables["events"]) == 0 {
		return nil
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-10a", "table:events[*].published_destinations", wtobFxDestinationsRule(nil)))
	for _, probe := range []string{"published_dest_count", "stored_event_copies"} {
		bv, bok := c.B.Probes[probe]
		wv, wok := c.W.Probes[probe]
		if !bok || !wok || bv == wv {
			continue
		}
		if bv-wv != copies {
			return fmt.Errorf("%s rises by %d, where the observation's events hold %d project-keyed copies", probe, bv-wv, copies)
		}
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-10a", Source: "project-keyed copy", Side: 1, Probes: map[string]int64{probe: copies}})
	}
	return wtobFxStoredCopies(c, out)
}

// wtobFxStoredEnvelopes is the table of an R4 observation that holds the Dispatch envelopes of the
// case's event that its stack's notification stream stored, keyed by their place among them.
const wtobFxStoredEnvelopes = "stored_envelopes"

// wtobFxStoredCopies takes out of B's stored envelopes the project-keyed copy of each event of B's
// observation whose published_destinations name one (outbox/publisher.go:1343-1347,1937-1942 and
// outbox/batch.go:522,528 at B). There is exactly one envelope of the event on that subject, and
// it is B's own key-only envelope of the event but for its subject, its topic, which is its own
// subject, and its Nats-Msg-Id, which names the event on its own subject (bus.ForwardMsgID). The
// rows B keeps must then line up with W's, place by place.
func wtobFxStoredCopies(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	bRows, wRows := c.B.Tables[wtobFxStoredEnvelopes], c.W.Tables[wtobFxStoredEnvelopes]
	if len(bRows) == 0 || wRows == nil {
		return nil
	}
	of := func(subject, event string) []r4TableRow {
		var found []r4TableRow
		for _, row := range bRows {
			data, _ := row.Columns["data"].(map[string]any)
			if row.Columns["subject"] == subject && wtobFxText(data["source_event_id"]) == event {
				found = append(found, row)
			}
		}
		return found
	}
	var taken []string
	for _, ev := range c.B.Tables["events"] {
		id := wtobFxText(ev.Columns["id"])
		keyOnly := contracts.LegacyDispatchIssueSubject(wtobFxText(ev.Columns["issue_key"]), wtobFxText(ev.Columns["type"]))
		dests, _ := wtobFxDestinations(ev.Columns["published_destinations"])
		i := slices.IndexFunc(dests, wtobFxStructuralProject(keyOnly))
		if i < 0 {
			continue
		}
		project := dests[i]
		copies, legacy := of(project, id), of(keyOnly, id)
		switch {
		case len(copies) == 0:
			continue
		case len(copies) > 1:
			return fmt.Errorf("%s: B stored %d envelopes of event %s on its project-keyed subject, where WB-10a permits one", wtobFxStoredEnvelopes, len(copies), id)
		case len(legacy) != 1:
			return fmt.Errorf("%s: B stored %d key-only envelopes of event %s beside its project-keyed copy, where WB-10a pairs the copy with one", wtobFxStoredEnvelopes, len(legacy), id)
		}
		if err := wtobFxSameStoredCopy(legacy[0], copies[0], "dispatch-"+id, project); err != nil {
			return fmt.Errorf("%s: event %s: %w", wtobFxStoredEnvelopes, id, err)
		}
		taken = append(taken, copies[0].Key)
	}
	if len(taken) == 0 {
		return nil
	}
	keys := func(rows []r4TableRow, drop []string) []string {
		var out []string
		for _, row := range rows {
			if !slices.Contains(drop, row.Key) {
				out = append(out, row.Key)
			}
		}
		slices.Sort(out)
		return out
	}
	if kept, w := keys(bRows, taken), keys(wRows, nil); !slices.Equal(kept, w) {
		return fmt.Errorf("%s: B's envelopes once its project-keyed copies are taken out are %v, where W's are %v", wtobFxStoredEnvelopes, kept, w)
	}
	out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-10a", Source: "project-keyed copy", Side: 1, Table: wtobFxStoredEnvelopes, Rows: taken})
	return nil
}

// wtobFxSameStoredCopy holds a stored project-keyed copy to the key-only envelope of its event: its
// topic is its own subject, its Nats-Msg-Id names event on that subject, and every other header and
// envelope member is the key-only envelope's.
func wtobFxSameStoredCopy(legacy, copied r4TableRow, event, subject string) error {
	if id, _ := wtobFxHeader(copied.Columns, "Nats-Msg-Id"); !slices.Equal(id, []string{bus.ForwardMsgID(event, subject)}) {
		return fmt.Errorf("the project-keyed copy's Nats-Msg-Id is not its event's on its subject")
	}
	headers := func(row r4TableRow) map[string]any {
		h, _ := row.Columns["headers"].(map[string]any)
		h = maps.Clone(h)
		delete(h, "Nats-Msg-Id")
		return h
	}
	if !jsonEqualExact(headers(legacy), headers(copied)) {
		return fmt.Errorf("the project-keyed copy's headers differ from the key-only envelope's beyond its Nats-Msg-Id")
	}
	data, _ := copied.Columns["data"].(map[string]any)
	want, _ := legacy.Columns["data"].(map[string]any)
	want = maps.Clone(want)
	want["topic"] = subject
	if !jsonEqualExact(want, data) {
		return fmt.Errorf("the project-keyed copy's envelope is not the key-only one's with its own subject as topic")
	}
	return nil
}

// wtobWB10bAnswer gives no rule: the event-id columns bind through the events rows WB-10a's listed
// member pairs (identifierBindRowIdentity), and the entry permits no raw id difference.
func wtobWB10bAnswer(*identifierWToBCase, *identifierWToBRules) error { return nil }

func wtobWB10bObservation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// wtobWB10cAnswer takes out B's one added listener call of an issue subscriber listing, its read of
// the project-keyed interests (issueSubscriberBases, api/subscribers.go:245-265 at B). With that one
// call taken out the rest pair by position as W's do, so a shifted or changed call still fails.
func wtobWB10cAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !wtobFxRead(c.Request) || !identifierWToBRoute(c, "", "/api/v1/issues/{key}/subscribers", "/api/v2/issues/{key}/subscribers") {
		return nil
	}
	key, ok := wtobFxParam(c.Request, "key")
	_, b, observed := wtobFxObserved(c)
	if !ok || !observed {
		return nil
	}
	project := b.Projects[key]
	if project == "" {
		project = c.Fixture.Project
	}
	if project == "" {
		return nil
	}
	keyOnly, projectSubject := contracts.LegacyDispatchIssueSubject(key, "marker"), contracts.DispatchIssueSubject(project, key, "marker")
	var reads []int
	keyOnlyAt := -1
	for i, call := range b.Calls["listener"] {
		switch s, _ := wtobFxInterestRead(call); s {
		case projectSubject:
			reads = append(reads, i)
		case keyOnly:
			keyOnlyAt = i
		}
	}
	switch {
	case len(reads) == 0:
		return nil
	case len(reads) > 1:
		return fmt.Errorf("B's listing read the project-keyed interests %d times, where the entry adds one read", len(reads))
	case keyOnlyAt < 0 || keyOnlyAt > reads[0]:
		return fmt.Errorf("B's project-keyed interests read does not follow its key-only one")
	}
	out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-10c", "project-keyed interests read", 1, "listener", reads, b, "listener_requests"))
	return nil
}

func wtobWB10cObservation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

var wtobFxRefusedWriteRoutes = map[string][]string{
	http.MethodPatch: {"/api/v1/artifacts/{id}", "/api/v2/artifacts/{id}"},
	http.MethodPost:  {"/api/v1/comments/{id}/accept", "/api/v1/comments/{id}/reject", "/api/v1/comments/{id}/reopen", "/api/v1/artifacts/{id}/restores", "/api/v2/artifacts/{id}/restores"},
	http.MethodPut:   {"/api/v2/comments/{id}/state"},
	http.MethodDelete: {"/api/v1/artifacts/{id}", "/api/v2/artifacts/{id}",
		"/api/v1/artifacts/{id}/subscribers/{session_id}", "/api/v2/artifacts/{id}/subscribers/{session_id}",
		"/api/v1/issues/{key}/subscribers/{session_id}", "/api/v2/issues/{key}/subscribers/{session_id}"},
}

type wtobFxWriteKind int

const (
	wtobFxRename wtobFxWriteKind = iota
	wtobFxDecision
	wtobFxRemoval
	wtobFxRestore
	wtobFxDelete
)

func wtobFxWriteKindOf(method, pattern string) wtobFxWriteKind {
	switch {
	case strings.Contains(pattern, "/subscribers/"):
		return wtobFxRemoval
	case strings.Contains(pattern, "/comments/"):
		return wtobFxDecision
	case strings.HasSuffix(pattern, "/restores"):
		return wtobFxRestore
	case strings.EqualFold(method, http.MethodDelete):
		return wtobFxDelete
	}
	return wtobFxRename
}

// wtobFxSuggestionTables are the tables an accepted suggestion's document version 2 writes beside
// its doc_updates row.
var wtobFxSuggestionTables = []string{
	"search_items", "search_text_versions", "document_block_texts", "document_block_versions", "document_blocks",
	"document_indexed_versions", "document_search", "embeddings", "question_version_revisions",
	"reference_excerpt_freshness", "refs_grammar_owed", "search_coverage_counts", "search_coverage_issues",
	"search_term_queue", "search_text_versions_spec", "artifact_versions", "text_trees", "question_document_revisions",
}

// wtobFxEventIDColumns are the columns that name an events row's id.
var wtobFxEventIDColumns = map[string]string{
	"graph_tuples": "source_event", "graph_nodes": "source_event", "search_text_versions": "event_id", "event_write_ids": "event_id",
}

// wtobFxRefusedWrite is WB-11b's walk of one write W refused and B handled.
type wtobFxRefusedWrite struct {
	c       *identifierWToBCase
	b       *identifierRequestEffectDelta
	kind    wtobFxWriteKind
	doc     string
	issue   string
	actor   func(map[string]any) bool
	session string
	// readsInterest is whether B's answer follows its read of the path session's interest.
	readsInterest bool
	events        []map[string]any
	keys          []string
	xids          map[string]bool
	out           *identifierWToBRules
}

// wtobWB11bAnswer takes out every effect of a write W refused and B handled, each bound to that
// write: its events are the rows B added that name the write's issue or document and its actor as
// correctionActor or subscriptionRemover resolve it, member for member; every other row change
// carries the transaction id of the write's own transactions, read as the xmin of the owner row its
// events advanced and of each event row, or of the outbox statement that recorded the publish of
// one of its events, which is that row's xmin once published (recordBatch,
// outbox/publisher.go:1035-1091 at B), but for the rows a background worker writes for it, each
// bound instead to what the closing snapshot holds of it (bound); every other later writer's row
// stays a difference. Its NATS copies name its events; its listener calls name its subjects or its
// removed session; and the listener request count rises by exactly those calls. A deleted row has
// no after image and so no readable transaction: it is taken out only as the old image of a keyless
// comment_watermarks row whose new image the write's transaction wrote, within the fold of the
// written document's question-map revisions (fold), or as a restore's settled pending row
// (settledRestore), and any other deletion stays a difference. The
// request_keys row is bound by the request's key instead, since settleRequestKey stores the answer
// in a statement of its own after the write commits (api/request_keys.go:1779-1782 at B). The entry
// holds for the object writes and the refusals under either preference, and for the 204 removals
// and deletes without it: with it, B answers those with an envelope
// (api/write_recipients.go:208-214,474-490 at B), a cell no entry covers. It holds only for the
// credential kinds list v2 names for these writes: shared-agent and personal-read with a session
// body actor, and personal-person. List v2 marks a broker token, a person cookie, an origin a member
// of which holds a carriage return, a person's notifying copy, an ask follower's copy and an answer
// party's as gaps (errWtobGap): the entry then gives no rule.
func wtobWB11bAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	walk, err := wtobFxRefusedWriteOf(c)
	if walk == nil || err != nil {
		return err
	}
	var rules identifierWToBRules
	walk.out = &rules
	for _, step := range []func() error{walk.gaps, walk.ownTransactions, walk.rows, walk.deletionMarks, walk.requestKey, walk.copies, walk.listener} {
		err := step()
		if errors.Is(err, errWtobGap) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	out.Answer = append(out.Answer, rules.Answer...)
	out.Paths = append(out.Paths, rules.Paths...)
	out.TakeOuts = append(out.TakeOuts, rules.TakeOuts...)
	return nil
}

// wtobFxRefusedWriteOf is WB-11b's walk of c with its item, its actor and its events read, nil
// where c is no write WB-11b holds: another shape, route or credential, a gap list v2 marks, or
// neither B's refusal nor its success.
func wtobFxRefusedWriteOf(c *identifierWToBCase) (*wtobFxRefusedWrite, error) {
	method := strings.ToUpper(c.Request.Method)
	if c.Shape != wtobShapeRefusedWrite || !slices.Contains(wtobFxRefusedWriteRoutes[method], c.Request.Pattern) {
		return nil, nil
	}
	switch c.Request.Credential {
	case credSharedAgent, credPersonalRead:
		if identifierWToBBodyActorKind(c.Request.Body) != "session" {
			return nil, nil
		}
	case credPersonalPerson:
	default:
		return nil, nil
	}
	kind := wtobFxWriteKindOf(method, c.Request.Pattern)
	if c.Request.Prefer && wtobFxSucceeded(c.B) && (kind == wtobFxRemoval || kind == wtobFxDelete) {
		return nil, nil
	}
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil, nil
	}
	walk := &wtobFxRefusedWrite{c: c, b: b, kind: kind, xids: map[string]bool{}}
	refused := c.B.Status >= http.StatusBadRequest
	if !refused && !wtobFxSucceeded(c.B) {
		return nil, nil
	}
	if n := len(wtobFxAdded(w, "events")); n > 0 {
		return nil, fmt.Errorf("W's window holds %d events rows of a write W refused", n)
	}
	if err := walk.item(); err != nil {
		return nil, err
	}
	// unsubscribeSession reads the path session's interest before it can answer 404
	// SUBSCRIBER_NOT_FOUND (api/subscribers.go:621-632 at B); every other refusal comes before any
	// listener call.
	walk.readsInterest = kind == wtobFxRemoval && (!refused || c.B.Status == http.StatusNotFound && identifierWToBAnswerCode(c.B) == "SUBSCRIBER_NOT_FOUND")
	if refused {
		walk.session, _ = wtobFxParam(c.Request, "session_id")
		for _, row := range wtobFxAdded(b, "events") {
			if walk.names(wtobFxImage(row, "after")) {
				return nil, fmt.Errorf("B appended an event for a write it refused")
			}
		}
		return walk, nil
	}
	err := walk.resolveActor()
	if errors.Is(err, errWtobGap) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	walk.collectEvents()
	if len(walk.events) == 0 {
		return nil, fmt.Errorf("B appended no event that names the write's item and its actor")
	}
	return walk, nil
}

func (r *wtobFxRefusedWrite) item() error {
	switch r.kind {
	case wtobFxDecision:
		id, _ := wtobFxParam(r.c.Request, "id")
		for _, row := range r.b.Tables["comments"] {
			for _, image := range []map[string]any{wtobFxImage(row, "after"), wtobFxImage(row, "before")} {
				if image != nil && wtobFxText(image["id"]) == id {
					r.doc, r.issue = wtobFxText(image["artifact_id"]), wtobFxText(image["issue_key"])
					return nil
				}
			}
		}
		if r.c.B.Status >= http.StatusBadRequest {
			return nil
		}
		return fmt.Errorf("B's window holds no row of the decided comment")
	case wtobFxRemoval:
		if key, ok := wtobFxParam(r.c.Request, "key"); ok {
			r.issue = key
			return nil
		}
	}
	r.doc, _ = wtobFxParam(r.c.Request, "id")
	return nil
}

// resolveActor is the actor B records for the write, every member of it: for a removal the
// removing session (subscriptionRemover, api/subscribers.go:403-435 at B); for the other writes
// correctionActor's, the person behind a personal token that holds the person scope, proves no
// session and whose body names no writer (actingPerson, api/server.go:2626-2671), acting for the
// session its session parameter names with the white space at either end trimmed, and for none
// where nothing is left (:2646-2659), else the session the body names, its id as sent: no
// credential the entry holds for proves a session, so bearerSessionActor trims the id only to
// refuse one that is empty (:2103-2110). A session actor carries the body actor's origin, the
// credential's owner and no service, since no credential the entry holds for names one.
func (r *wtobFxRefusedWrite) resolveActor() error {
	req := r.c.Request
	if r.kind != wtobFxRemoval && req.ProvedSession == "" && !wtobFxBodyNamesWriter(req.Body) && req.Credential == credPersonalPerson {
		token, err := r.presentedToken()
		if err != nil {
			return err
		}
		query, _ := url.ParseQuery(req.RawQuery)
		r.session = strings.TrimSpace(query.Get("session"))
		act := map[string]any{"token_id": token.ID, "token_name": token.Name}
		if r.session != "" {
			act["session"] = r.session
		}
		if len(token.Scopes) > 0 && !slices.Contains(token.Scopes, model.ScopeLegionStatus) {
			scopes := make([]any, len(token.Scopes))
			for i, scope := range token.Scopes {
				scopes[i] = scope
			}
			act["scopes"] = scopes
		}
		r.setActor(map[string]any{"kind": "user", "id": model.CanonicalLogin(token.Owner), "proven": true, "act": act})
		return nil
	}
	session := identifierWToBActingSession(req)
	switch {
	case r.kind == wtobFxRemoval:
		path, _ := wtobFxParam(req, "session_id")
		if session != "" && strings.TrimSpace(path) != session {
			return fmt.Errorf("the removal names a session other than the one B acts as")
		}
	case session != "":
		session = wtobFxBodySession(req.Body)
	}
	if session == "" {
		return fmt.Errorf("the write names no acting session")
	}
	want := map[string]any{"kind": "session", "id": session}
	origin, err := wtobFxBodyOrigin(req.Body)
	if err != nil {
		return err
	}
	if origin != nil {
		want["origin"] = origin
	}
	switch req.Credential {
	case credSharedAgent:
	case credPersonalPerson, credPersonalRead:
		token, err := r.presentedToken()
		if err != nil {
			return err
		}
		want["owner"] = token.Owner
	default:
		return fmt.Errorf("the actor of a %q credential is in no row of B's window", req.Credential)
	}
	r.session = session
	r.setActor(want)
	return nil
}

func (r *wtobFxRefusedWrite) setActor(want map[string]any) {
	r.actor = func(actor map[string]any) bool { return jsonEqualExact(want, actor) }
}

// wtobFxBodyOrigin is the origin of the body's actor as B stores it, nil where the body's actor
// names none. List v2 marks an origin a member of which holds a carriage return, which B rewrites
// with line feeds alone (actorWithOriginLineFeeds, api/server.go:2125-2140 at B), as a gap.
func wtobFxBodyOrigin(body []byte) (map[string]any, error) {
	var in struct {
		Actor *struct {
			Origin *model.ActorOrigin `json:"origin"`
		} `json:"actor"`
	}
	if json.Unmarshal(body, &in) != nil || in.Actor == nil || in.Actor.Origin == nil {
		return nil, nil
	}
	o := *in.Actor.Origin
	for _, member := range []string{o.Host, o.Machine, o.Cwd, o.Tmux, o.Pane, o.SessionTitle} {
		if strings.Contains(member, "\r") {
			return nil, fmt.Errorf("%w: an actor origin holding a carriage return", errWtobGap)
		}
	}
	raw, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	decoded, err := decodeStrictJSON(raw)
	if err != nil {
		return nil, err
	}
	origin, _ := decoded.(map[string]any)
	return origin, nil
}

// presentedToken is the window's row of the personal token the request presented: the one the
// stack minted for its credential, under the name its scope gives.
func (r *wtobFxRefusedWrite) presentedToken() (identifierWindowToken, error) {
	name, readOnly := "idref-person", false
	if r.c.Request.Credential == credPersonalRead {
		name, readOnly = "idref-read", true
	}
	i := slices.IndexFunc(r.b.Tokens, func(t identifierWindowToken) bool { return t.Name == name && t.ReadOnly == readOnly })
	if i < 0 {
		return identifierWindowToken{}, fmt.Errorf("B's window holds no row of the personal token the request presented")
	}
	return r.b.Tokens[i], nil
}

// names reports whether events row after is one the write appended on its item: a decision's on
// its comment's owner, a removal's on its subscription's, and a document's write's on its
// document's owner (wtobFxDocumentEvent).
func (r *wtobFxRefusedWrite) names(after map[string]any) bool {
	switch r.kind {
	case wtobFxRename, wtobFxRestore, wtobFxDelete:
		return wtobFxDocumentEvent(after, r.doc, r.documentIssue())
	}
	if r.doc != "" {
		return wtobFxText(after["artifact_id"]) == r.doc
	}
	return r.issue != "" && wtobFxText(after["issue_key"]) == r.issue && after["artifact_id"] == nil
}

// wtobFxDocumentEvent reports whether events row after is one a write on document doc appended to
// the owner ownerForArtifact names (api/owner.go:47-52 at B): a project document's events name the
// document, and the events of a document of issue issue name that issue alone and carry the
// document in payload.artifact (api/artifact_rename.go:133, api/artifact_removal.go:367 at B).
func wtobFxDocumentEvent(after map[string]any, doc, issue string) bool {
	if doc == "" {
		return false
	}
	if wtobFxText(after["artifact_id"]) == doc {
		return true
	}
	payload, _ := after["payload"].(map[string]any)
	artifact, _ := payload["artifact"].(map[string]any)
	return after["artifact_id"] == nil && issue != "" && wtobFxText(after["issue_key"]) == issue && wtobFxText(artifact["id"]) == doc
}

func (r *wtobFxRefusedWrite) collectEvents() {
	if r.actor == nil {
		return
	}
	for _, row := range wtobFxAdded(r.b, "events") {
		after := wtobFxImage(row, "after")
		actor, _ := after["actor"].(map[string]any)
		if r.names(after) && r.actor(actor) {
			r.events = append(r.events, after)
			r.keys = append(r.keys, row.Key)
		}
	}
}

func (r *wtobFxRefusedWrite) xmin(table, key string) string { return r.b.XMins[table][key]["after"] }

func (r *wtobFxRefusedWrite) hasType(kind string) bool {
	return slices.ContainsFunc(r.events, func(e map[string]any) bool { return e["type"] == kind })
}

// gaps answers errWtobGap where one of the write's events has a destination beyond its owner topic
// and its project subject, the two subjects list v2 permits B's copies of these writes on (C004,
// C019). The others the outbox selects (selectEventDestinations, outbox/publisher.go:1351-1368 at
// B) are the routes of an event with Notify true, which a person actor's event has, among them the
// removed session's agent subject of a subscription.removed, and an ask's followers and an
// answer's parties; list v2 marks each as a gap.
func (r *wtobFxRefusedWrite) gaps() error {
	for _, e := range r.events {
		dests, _ := wtobFxDestinations(e["published_destinations"])
		_, project, _ := wtobFxProjectSubject(e, wtobFxIssueProjects(r.b))
		for i, dest := range dests {
			if i > 0 && dest != project {
				return fmt.Errorf("%w: event %s's destination %s", errWtobGap, wtobFxEventID(e), dest)
			}
		}
	}
	return nil
}

// ownTransactions reads the write's transaction ids: the xmin of each owner row its events advanced
// to their last seq (the append's own statement, events/broker.go:272-285 at B), and the xmin of
// each of its events rows, which is the appending transaction's until the outbox records the
// event's publish and that statement's after.
func (r *wtobFxRefusedWrite) ownTransactions() error {
	type owner struct{ table, column, value string }
	last := map[owner]int64{}
	for _, e := range r.events {
		seq, _ := wtobFxInt(e["seq"])
		for _, o := range []owner{{"issues", "key", wtobFxText(e["issue_key"])}, {"artifacts", "id", wtobFxText(e["artifact_id"])}} {
			if o.value != "" && seq > last[o] {
				last[o] = seq
			}
		}
	}
	read := 0
	for _, o := range slices.SortedFunc(maps.Keys(last), func(a, b owner) int { return strings.Compare(a.table+a.value, b.table+b.value) }) {
		rows, snapshotted := r.b.Tables[o.table]
		if !snapshotted {
			continue
		}
		i := slices.IndexFunc(rows, func(row r4TableRow) bool {
			after := wtobFxImage(row, "after")
			return after != nil && wtobFxText(after[o.column]) == o.value
		})
		if i < 0 {
			return fmt.Errorf("B's window holds no %s row its events advanced", o.table)
		}
		if seq, _ := wtobFxInt(wtobFxImage(rows[i], "after")["last_seq"]); seq != last[o] {
			return fmt.Errorf("B's %s row's last_seq is %d, not its last event's seq %d", o.table, seq, last[o])
		}
		xid := r.xmin(o.table, rows[i].Key)
		if xid == "" {
			return fmt.Errorf("B's window holds no transaction id of its %s row", o.table)
		}
		r.xids[xid] = true
		read++
	}
	if len(r.events) > 0 && read == 0 {
		return fmt.Errorf("B's window holds no owner row of the write's events, so the write's own transaction is not readable")
	}
	for _, key := range r.keys {
		xid := r.xmin("events", key)
		if xid == "" {
			return fmt.Errorf("B's window holds no transaction id of an events row of the write")
		}
		r.xids[xid] = true
	}
	return nil
}

// permits names the tables whose rows the entry lets a write of r's kind change beside its events,
// its request key, its document's deletion mark and the owner rows its events advance.
func (r *wtobFxRefusedWrite) permits(table string) bool {
	switch table {
	case "issues", "artifacts", "issue_sessions":
		return true
	}
	switch r.kind {
	case wtobFxRename:
		return table == "search_items"
	case wtobFxDecision:
		switch {
		case table == "comments" || table == "comment_watermarks":
			return true
		case table == "doc_updates":
			return r.hasType("suggestion.accepted") || r.hasType("suggestion.rejected")
		}
		return r.hasType("suggestion.accepted") && slices.Contains(wtobFxSuggestionTables, table)
	case wtobFxRestore:
		return table == "question_document_revisions" || table == "doc_settlements_pending"
	case wtobFxDelete:
		return table == "question_document_revisions"
	}
	return false
}

func (r *wtobFxRefusedWrite) eventIDs() map[string]bool {
	ids := map[string]bool{}
	for _, e := range r.events {
		ids[wtobFxEventID(e)] = true
	}
	return ids
}

// checkRow holds a row of the write's transaction to what its table's clause names.
func (r *wtobFxRefusedWrite) checkRow(table string, row r4TableRow) error {
	after, before := wtobFxImage(row, "after"), wtobFxImage(row, "before")
	changed := func() []string {
		var cols []string
		for _, col := range sortedMapKeys(before, after) {
			if !jsonEqualExact(before[col], after[col]) {
				cols = append(cols, col)
			}
		}
		return cols
	}
	within := func(allowed ...string) error {
		for _, col := range changed() {
			if !slices.Contains(allowed, col) {
				return fmt.Errorf("B's %s row change of the write changes %s", table, col)
			}
		}
		return nil
	}
	if column, ok := wtobFxEventIDColumns[table]; ok && after[column] != nil && !r.eventIDs()[wtobFxText(after[column])] &&
		(table != "search_text_versions" || !r.replacedVersion(row)) {
		return fmt.Errorf("B's %s row names an event that is not the write's", table)
	}
	switch table {
	case "issues":
		if wtobFxOperation(row) != "changed" {
			return fmt.Errorf("B's window added an issues row for the write")
		}
		cols := changed()
		versioned := slices.Contains(cols, "search") || slices.Contains(cols, "tasks_version")
		allowed := []string{"last_seq", "last_event_at", "last_event_at_seq", "updated_at"}
		if versioned {
			allowed = append(allowed, "search", "tasks_version")
		}
		if err := within(allowed...); err != nil {
			return err
		}
		if versioned {
			if err := r.primaryVersion(before, after); err != nil {
				return err
			}
		}
		return r.advance(before, after)
	case "artifacts":
		if wtobFxOperation(row) != "changed" {
			return fmt.Errorf("B's window added an artifacts row for the write")
		}
		if r.kind == wtobFxRename {
			return within("name", "last_seq")
		}
		return within("last_seq")
	case "issue_sessions":
		if r.session == "" || wtobFxText(after["session_id"]) != r.session || wtobFxText(after["issue_key"]) == "" ||
			!slices.ContainsFunc(r.events, func(e map[string]any) bool { return e["issue_key"] == after["issue_key"] }) {
			return fmt.Errorf("B's issue_sessions pair is not the write's issue and acting session")
		}
	case "comments":
		if id, _ := wtobFxParam(r.c.Request, "id"); wtobFxText(after["id"]) != id {
			return fmt.Errorf("B's comments row of the write is not the decided comment")
		}
	case "artifact_versions":
		if v, _ := wtobFxInt(after["renderer_version"]); v != wtobWB19RendererB {
			return fmt.Errorf("B's new document version carries renderer_version %d, not %d", v, wtobWB19RendererB)
		}
	case "text_trees":
		if v, _ := wtobFxInt(after["version"]); v != 10 {
			return fmt.Errorf("B's new text tree carries version %d, not 10", v)
		}
	}
	return nil
}

// advance holds an issues row to the advance the append of its last event of the write wrote
// (events/broker.go:278-279 at B): last_seq and last_event_at_seq to that event's seq,
// last_event_at to its created_at, and updated_at to the greater of its old value and that
// created_at.
func (r *wtobFxRefusedWrite) advance(before, after map[string]any) error {
	var last map[string]any
	var seq int64
	for _, e := range r.events {
		if s, _ := wtobFxInt(e["seq"]); wtobFxText(e["issue_key"]) == wtobFxText(after["key"]) && s > seq {
			last, seq = e, s
		}
	}
	if last == nil {
		return fmt.Errorf("B's issues row advanced for no event of the write")
	}
	for _, col := range []string{"last_seq", "last_event_at_seq"} {
		if v, has := after[col]; has {
			if n, _ := wtobFxInt(v); n != seq {
				return fmt.Errorf("B's issues row's %s is %d, not its last event's seq %d", col, n, seq)
			}
		}
	}
	_, hasAt := after["last_event_at"]
	_, hasUpdated := after["updated_at"]
	if !hasAt && !hasUpdated {
		return nil
	}
	at, ok := wtobFxTime(last["created_at"])
	if !ok {
		return fmt.Errorf("the write's last event of its issue holds no created_at")
	}
	if got, ok := wtobFxTime(after["last_event_at"]); hasAt && (!ok || !got.Equal(at)) {
		return fmt.Errorf("B's issues row's last_event_at is not its last event's created_at")
	}
	want := at
	if old, ok := wtobFxTime(before["updated_at"]); ok && old.After(at) {
		want = old
	}
	if got, ok := wtobFxTime(after["updated_at"]); hasUpdated && (!ok || !got.Equal(want)) {
		return fmt.Errorf("B's issues row's updated_at is not the greater of its old value and its last event's created_at")
	}
	return nil
}

// primaryVersion binds the search and tasks_version an issues row of the write changes to the one
// version of the issue's primary document that the write's own transaction added, which the
// window's closing snapshot must hold as that document's newest: tasks_version to its number
// (RecordTaskProgress, docs/task_progress.go:37,57-61 at B), and search to
// issue_search_vector(key, title, its markdown) (artifact_versions_issues_search,
// store/migrations/20261124034909_artifact_versions_issues_search_latest.up.sql:29-44 at B), which
// wtobFxIssueSearch derives. A snapshot that lacks a row either value derives from is an error.
func (r *wtobFxRefusedWrite) primaryVersion(before, after map[string]any) error {
	key := wtobFxText(after["key"])
	var version map[string]any
	for _, row := range r.b.Tables["artifact_versions"] {
		image := wtobFxImage(row, "after")
		if wtobFxOperation(row) != "added" || !r.xids[r.xmin("artifact_versions", row.Key)] {
			continue
		}
		artifact, err := wtobAfterRow(r.c, "artifacts", "id", image["artifact_id"])
		if err != nil {
			return fmt.Errorf("WB-11b binds B's issues row to the document the write versioned: %w", err)
		}
		if wtobFxText(artifact["issue_key"]) != key || artifact["is_primary"] != true {
			continue
		}
		if version != nil {
			return fmt.Errorf("the write added more than one version of its issue's primary document")
		}
		version = image
	}
	if version == nil {
		return fmt.Errorf("B's issues row changes search or tasks_version, but the write added no version of that issue's primary document")
	}
	number, _ := wtobFxInt(version["number"])
	versions, err := wtobAfterWhere(r.c, "artifact_versions", "artifact_id", version["artifact_id"])
	if err != nil {
		return fmt.Errorf("WB-11b binds B's issues row's tasks_version to its primary document's versions: %w", err)
	}
	if !slices.ContainsFunc(versions, func(v map[string]any) bool { n, _ := wtobRowInt(v, "number"); return n == number }) ||
		slices.ContainsFunc(versions, func(v map[string]any) bool { n, _ := wtobRowInt(v, "number"); return n > number }) {
		return fmt.Errorf("B's closing snapshot does not hold the write's version as its document's newest")
	}
	if got, _ := wtobFxInt(after["tasks_version"]); got != number {
		return fmt.Errorf("B's issues row's tasks_version %d is not its primary document's newest version %d", got, number)
	}
	want, err := wtobFxIssueSearch(before["search"], version)
	if err != nil {
		return err
	}
	got, err := wtobFxTSVector(after["search"])
	if err != nil {
		return fmt.Errorf("B's issues row's search: %w", err)
	}
	if !wtobFxSameVector(got, want) {
		return fmt.Errorf("B's issues row's search is not issue_search_vector of its primary document's new version")
	}
	return nil
}

// wtobFxPosition is one position of a tsvector's lexeme, with its weight, A to D.
type wtobFxPosition struct {
	at     int
	weight byte
}

// Postgres clamps a lexeme's position past wtobFxMaxPosition and keeps at most wtobFxMaxPositions
// positions of one lexeme (MAXENTRYPOS and MAXNUMPOS, tsearch/ts_type.h), and halves a text whose
// vector passes its size limit (search_vector and issue_search_vector,
// store/migrations/0087_search_vector_bound.up.sql at B), which no markdown of
// wtobFxSearchMarkdownBound bytes reaches; wtobFxIssueSearch refuses a vector past any of them
// rather than guess how Postgres cut it.
const (
	wtobFxMaxPosition         = 16383
	wtobFxMaxPositions        = 256
	wtobFxSearchMarkdownBound = 1 << 18
)

// wtobFxTSVector is a tsvector's text as Postgres writes it (tsvectorout): by lexeme, its positions
// in order. Text in any other form is an error.
func wtobFxTSVector(v any) (map[string][]wtobFxPosition, error) {
	text, ok := v.(string)
	if !ok {
		return nil, fmt.Errorf("a search vector of %T, not a tsvector's text", v)
	}
	out := map[string][]wtobFxPosition{}
	for i := 0; i < len(text); {
		if text[i] == ' ' {
			i++
			continue
		}
		if text[i] != '\'' {
			return nil, fmt.Errorf("a tsvector's text with an unquoted lexeme at byte %d", i)
		}
		var lexeme strings.Builder
		closed := false
		i++
		for i < len(text) && !closed {
			switch {
			case text[i] == '\\' && i+1 < len(text):
				lexeme.WriteByte(text[i+1])
				i += 2
			case text[i] == '\'' && i+1 < len(text) && text[i+1] == '\'':
				lexeme.WriteByte('\'')
				i += 2
			case text[i] == '\'':
				closed = true
				i++
			default:
				lexeme.WriteByte(text[i])
				i++
			}
		}
		if !closed {
			return nil, fmt.Errorf("a tsvector's text with an unterminated lexeme")
		}
		var positions []wtobFxPosition
		if i < len(text) && text[i] == ':' {
			for {
				i++
				start := i
				for i < len(text) && text[i] >= '0' && text[i] <= '9' {
					i++
				}
				at, err := strconv.Atoi(text[start:i])
				if err != nil {
					return nil, fmt.Errorf("a tsvector's text with a position that is no number at byte %d", start)
				}
				weight := byte('D')
				if i < len(text) && text[i] >= 'A' && text[i] <= 'D' {
					weight = text[i]
					i++
				}
				positions = append(positions, wtobFxPosition{at: at, weight: weight})
				if i >= len(text) || text[i] != ',' {
					break
				}
			}
		}
		if i < len(text) && text[i] != ' ' {
			return nil, fmt.Errorf("a tsvector's text with a lexeme not ended by a space at byte %d", i)
		}
		if _, twice := out[lexeme.String()]; twice {
			return nil, fmt.Errorf("a tsvector's text that holds a lexeme twice")
		}
		out[lexeme.String()] = positions
	}
	return out, nil
}

// wtobFxIssueSearch is issue_search_vector's value, the key and title's vector weighted A followed
// by the spec's weighted C, for an issue whose key and title the write left as they were, after
// version, a new version of its primary document. The function is immutable, so the A part is the
// A-weighted positions of the row's search before the write; the C part is the version's own
// search, which artifact_versions_search builds from the same text
// (store/migrations/20261121060636_search_document_text.up.sql at B).
func wtobFxIssueSearch(before any, version map[string]any) (map[string][]wtobFxPosition, error) {
	if markdown, ok := version["markdown"].(string); !ok || len(markdown) > wtobFxSearchMarkdownBound {
		return nil, fmt.Errorf("the write's version holds no markdown of at most %d bytes to derive its issue's search from", wtobFxSearchMarkdownBound)
	}
	head, last, err := wtobFxHead(before)
	if err != nil {
		return nil, fmt.Errorf("B's issues row's search before the write: %w", err)
	}
	spec, err := wtobFxTSVector(version["search"])
	if err != nil {
		return nil, fmt.Errorf("the write's version's search: %w", err)
	}
	return wtobFxWhole(head, last, spec)
}

// wtobFxHead is the key and title's part of an issue's whole search vector, its A-weighted
// positions (ts_filter(search, '{a}')), and the last of them. A whole vector holds weights A and C
// alone and a position for each lexeme; any other vector is an error.
func wtobFxHead(search any) (map[string][]wtobFxPosition, int, error) {
	whole, err := wtobFxTSVector(search)
	if err != nil {
		return nil, 0, err
	}
	head := map[string][]wtobFxPosition{}
	last := 0
	for lexeme, positions := range whole {
		if len(positions) == 0 {
			return nil, 0, fmt.Errorf("an issue's search holds a lexeme with no position")
		}
		for _, p := range positions {
			switch p.weight {
			case 'A':
				head[lexeme] = append(head[lexeme], p)
				last = max(last, p.at)
			case 'C':
			default:
				return nil, 0, fmt.Errorf("an issue's search holds weight %c, which issue_search_vector does not write", p.weight)
			}
		}
	}
	return head, last, nil
}

// wtobFxWhole is head || setweight(spec, 'C'), spec's positions moved past head's last as tsvector
// concatenation moves its right operand's.
func wtobFxWhole(head map[string][]wtobFxPosition, last int, spec map[string][]wtobFxPosition) (map[string][]wtobFxPosition, error) {
	out := make(map[string][]wtobFxPosition, len(head)+len(spec))
	for lexeme, positions := range head {
		out[lexeme] = slices.Clone(positions)
	}
	for lexeme, positions := range spec {
		if len(positions) == 0 {
			return nil, fmt.Errorf("a version's search holds a lexeme with no position")
		}
		for _, p := range positions {
			if p.weight != 'D' || p.at+last > wtobFxMaxPosition {
				return nil, fmt.Errorf("a version's search holds a weight or a position its issue's search cannot be derived from")
			}
			out[lexeme] = append(out[lexeme], wtobFxPosition{at: p.at + last, weight: 'C'})
		}
		if len(out[lexeme]) > wtobFxMaxPositions {
			return nil, fmt.Errorf("the issue's search would hold more positions of one lexeme than Postgres keeps")
		}
	}
	return out, nil
}

// wtobFxStripped is head || strip(spec): each lexeme of spec that head lacks, with no position.
func wtobFxStripped(head, spec map[string][]wtobFxPosition) map[string][]wtobFxPosition {
	out := make(map[string][]wtobFxPosition, len(head)+len(spec))
	for lexeme, positions := range head {
		out[lexeme] = slices.Clone(positions)
	}
	for lexeme := range spec {
		if _, held := out[lexeme]; !held {
			out[lexeme] = nil
		}
	}
	return out
}

func wtobFxSameVector(a, b map[string][]wtobFxPosition) bool {
	return maps.EqualFunc(a, b, func(x, y []wtobFxPosition) bool { return slices.Equal(x, y) })
}

// bound reports whether a row change of a table the entry names for the write is the write's. A
// table whose background rows list v2 permits under the entry, rows a worker writes for the write
// after it commits in a transaction of its own and so with no transaction id of the write
// (search_items D031 and D055, search_text_versions D032, document_block_versions D057, embeddings
// D061, search_coverage_counts D065, search_coverage_issues D066, search_text_versions_spec D069,
// and the accepted version's text_trees rows of D023 under WB-19), binds its rows outside the
// own-transaction check, to the write's document (writtenDocument) as the closing snapshot's image
// of the row names it. Every other table's row binds by its transaction id alone, so a background
// row of a table or a value no key records stays a difference. A deletion is neither.
func (r *wtobFxRefusedWrite) bound(table string, row r4TableRow) bool {
	after := wtobFxImage(row, "after")
	if after == nil {
		return false
	}
	doc := r.writtenDocument()
	switch table {
	case "search_items":
		version, issue, primary, known := r.acceptedPrimary()
		switch {
		case !known:
			return false
		case primary:
			return r.primarySearchItem(row, version, issue)
		}
		return doc != "" && after["kind"] == "document" && wtobFxText(after["id"]) == doc
	case "search_text_versions":
		return r.ofWriteEvent(after) || r.replacedVersion(row)
	case "search_text_versions_spec":
		return slices.ContainsFunc(r.b.Tables["search_text_versions"], func(text r4TableRow) bool {
			image := wtobFxImage(text, "after")
			return r.bound("search_text_versions", text) && wtobFxText(image["id"]) == wtobFxText(after["id"]) &&
				wtobFxText(image["event_seq"]) == wtobFxText(after["event_seq"])
		})
	case "document_block_versions":
		return doc != "" && wtobFxText(after["artifact_id"]) == doc
	case "embeddings":
		version, issue, primary, known := r.acceptedPrimary()
		switch {
		case !known:
			return false
		case primary:
			return r.issueEmbedding(row, version, issue)
		}
		owner, _, _ := strings.Cut(wtobFxText(after["id"]), "#")
		return doc != "" && after["kind"] == "document_block" && owner == doc
	case "search_coverage_counts":
		// The one row D065 records: the document_version class, moved by the write's one version.
		was, _ := wtobFxInt(wtobFxImage(row, "before")["items"])
		now, _ := wtobFxInt(after["items"])
		return after["kind"] == "document_version" && after["model"] == "" && after["matched"] == false && after["dead"] == false &&
			now-was == 1 && len(r.ownVersions(doc)) == 1
	case "search_coverage_issues":
		issue := r.documentIssue()
		return issue != "" && wtobFxText(after["key"]) == issue
	case "text_trees":
		// A display tree is keyed by its markdown's sum (texttrees/texttrees.go:153 at B).
		sum, ok := identifierByteaHex(wtobFxText(after["sum"]))
		return ok && slices.ContainsFunc(r.ownVersions(doc), func(version map[string]any) bool {
			markdown, ok := version["markdown"].(string)
			digest := pmdoc.TextSum(markdown)
			return ok && bytes.Equal(sum, digest[:])
		})
	}
	return r.xids[r.xmin(table, row.Key)]
}

// acceptedPrimary is, for an accepted suggestion, the one version its own transaction added of the
// written document, and that document's issue, where B's closing snapshot holds the document as
// its issue's primary document and the version as its newest (primary). known is false where the
// snapshot lacks the rows that decide it, or holds a newer version, and true with primary false for
// any other write.
func (r *wtobFxRefusedWrite) acceptedPrimary() (version map[string]any, issue string, primary, known bool) {
	doc := r.writtenDocument()
	own := r.ownVersions(doc)
	if !r.hasType("suggestion.accepted") || len(own) == 0 {
		return nil, "", false, true
	}
	artifact, err := wtobAfterRow(r.c, "artifacts", "id", doc)
	if err != nil || len(own) != 1 {
		return nil, "", false, false
	}
	if artifact["is_primary"] != true || wtobFxText(artifact["issue_key"]) == "" {
		return nil, "", false, true
	}
	number, _ := wtobFxInt(own[0]["number"])
	versions, err := wtobAfterWhere(r.c, "artifact_versions", "artifact_id", doc)
	if err != nil || slices.ContainsFunc(versions, func(v map[string]any) bool { n, _ := wtobRowInt(v, "number"); return n > number }) {
		return nil, "", false, false
	}
	return own[0], wtobFxText(artifact["issue_key"]), true, true
}

// primarySearchItem reports whether row is one of the two search_items rows the search index
// rewrites for an accepted suggestion's new version of its issue's primary document, each changed
// in the columns list v2 names alone, each to what its source statement (searchItemSources,
// store/search_items.go:144-176 at B) reads from the closing snapshot. The document's row takes
// its search and written_at from its document_search row, which the version's insert writes as
// the version's own search and created_at
// (store/migrations/20261101182454_artifact_versions_document_search_trigger.up.sql:49-59 at B),
// and its text from its name, its slug and the version's markdown; the issue's row takes its
// search from the issues row and its text from its key, its title and that markdown.
func (r *wtobFxRefusedWrite) primarySearchItem(row r4TableRow, version map[string]any, issue string) bool {
	after, before := wtobFxImage(row, "after"), wtobFxImage(row, "before")
	markdown, ok := version["markdown"].(string)
	if wtobFxOperation(row) != "changed" || before == nil || !ok {
		return false
	}
	doc := wtobFxText(version["artifact_id"])
	switch after["kind"] {
	case "document":
		artifact, err := wtobAfterRow(r.c, "artifacts", "id", doc)
		if wtobFxText(after["id"]) != doc || err != nil || !wtobFxOnlyChanged(before, after, "search", "text", "written_at") {
			return false
		}
		written, wOK := wtobFxTime(after["written_at"])
		created, cOK := wtobFxTime(version["created_at"])
		text := wtobFxSearchText(wtobFxText(artifact["name"])) + " " + wtobFxSearchText(wtobFxText(artifact["slug"])) + "\n" + wtobFxSearchDocumentText(markdown)
		return wOK && cOK && written.Equal(created) && wtobFxText(after["search"]) == wtobFxText(version["search"]) && after["text"] == text
	case "issue":
		issued, ok := r.issueAfter(issue)
		if wtobFxText(after["id"]) != issue || !ok || !wtobFxOnlyChanged(before, after, "search", "text") {
			return false
		}
		text := wtobFxSearchText(issue) + " " + wtobFxSearchText(wtobFxText(issued["title"])) + "\n" + wtobFxSearchDocumentText(markdown)
		return wtobFxText(after["search"]) == wtobFxText(issued["search"]) && after["text"] == text
	}
	return false
}

// issueEmbedding reports whether row is the issue's embedding that an accepted suggestion's new
// version of its primary document queues again, through embeddings_enqueue_issue_spec and
// embeddings_enqueue (store/migrations/20261209083726_primary_version_issue_lock_order.up.sql and
// 20261109120000_embeddings_project_key.up.sql:150-173 at B), changed in the columns list v2 names
// alone: text_snapshot issue_embedding_text(title, the version's markdown)
// (store/migrations/0140_issue_embedding_spec.up.sql:30-33), content_hash the hex SHA-256 of it,
// and pending_since and next_attempt_at the transaction's now(), equal and inside B's window.
func (r *wtobFxRefusedWrite) issueEmbedding(row r4TableRow, version map[string]any, issue string) bool {
	after, before := wtobFxImage(row, "after"), wtobFxImage(row, "before")
	markdown, ok := version["markdown"].(string)
	issued, held := r.issueAfter(issue)
	if wtobFxOperation(row) != "changed" || before == nil || !ok || !held || after["kind"] != "issue" || wtobFxText(after["id"]) != issue ||
		!wtobFxOnlyChanged(before, after, "content_hash", "text_snapshot", "pending_since", "next_attempt_at") {
		return false
	}
	text, decided := wtobFxIssueEmbeddingText(wtobFxText(issued["title"]), markdown)
	sum := sha256.Sum256([]byte(text))
	pending, pOK := wtobFxTime(after["pending_since"])
	next, nOK := wtobFxTime(after["next_attempt_at"])
	return decided && after["text_snapshot"] == text && after["content_hash"] == hex.EncodeToString(sum[:]) &&
		pOK && nOK && pending.Equal(next) && r.b.Window.contains(pending)
}

// issueAfter is the after image of issue's issues row in B's window.
func (r *wtobFxRefusedWrite) issueAfter(issue string) (map[string]any, bool) {
	for _, row := range r.b.Tables["issues"] {
		if image := wtobFxImage(row, "after"); image != nil && wtobFxText(image["key"]) == issue {
			return image, true
		}
	}
	return nil, false
}

// wtobFxOnlyChanged reports whether after differs from before in allowed columns alone.
func wtobFxOnlyChanged(before, after map[string]any, allowed ...string) bool {
	for _, col := range sortedMapKeys(before, after) {
		if !jsonEqualExact(before[col], after[col]) && !slices.Contains(allowed, col) {
			return false
		}
	}
	return true
}

var (
	wtobFxSearchTextRun = regexp.MustCompile(`((?:[A-Za-z0-9.-]+_){16})`)
	wtobFxAskBlock      = regexp.MustCompile(`(?s):::ask\{.*?:::`)
)

// wtobFxSearchText is search_text (store/migrations/0056_search_text.up.sql at B): a space after
// each run of sixteen underscore-joined segments. Each segment ends at its underscore, which the
// class excludes, so RE2's leftmost match is the one Postgres's regexp_replace takes.
func wtobFxSearchText(body string) string {
	return wtobFxSearchTextRun.ReplaceAllString(body, "${1} ")
}

// wtobFxSearchDocumentText is search_document_text (store/migrations/20261121060636_search_document_text.up.sql
// at B): search_text of the markdown with its ask blocks removed, each the shortest run from
// `:::ask{` to the next `:::`.
func wtobFxSearchDocumentText(markdown string) string {
	return wtobFxSearchText(wtobFxAskBlock.ReplaceAllString(markdown, ""))
}

// wtobFxIssueEmbeddingText is issue_embedding_text: the title alone where the spec holds only white
// space, else the title, a blank line and the spec. Postgres's [:space:] class beyond ASCII follows
// the database's locale, so a spec whose only characters outside ASCII white space lie beyond ASCII
// is undecided (false).
func wtobFxIssueEmbeddingText(title, spec string) (string, bool) {
	const space = " \t\n\v\f\r"
	switch {
	case strings.Trim(spec, space) == "":
		return title, true
	case strings.IndexFunc(spec, func(c rune) bool { return c < utf8.RuneSelf && !strings.ContainsRune(space, c) }) >= 0:
		return title + "\n\n" + spec, true
	}
	return "", false
}

// ofWriteEvent reports whether a keyword table row names, by its event_id and event_seq, one of the
// write's events.
func (r *wtobFxRefusedWrite) ofWriteEvent(image map[string]any) bool {
	id, _ := wtobFxInt(image["event_id"])
	seq, _ := wtobFxInt(image["event_seq"])
	return slices.ContainsFunc(r.events, func(e map[string]any) bool {
		eventID, _ := wtobFxInt(e["id"])
		eventSeq, _ := wtobFxInt(e["seq"])
		return id == eventID && seq == eventSeq
	})
}

// replacedVersion reports whether row is the issue version of the keyword table that the write's
// new version replaced, as the spec-vector pass narrows it (textversions/specvectors.go:21-32,
// :112-133 and sweepNarrowQuery at B): a row of the written document's issue that an added row of
// the write's event follows, whose spec names a version of the written document older than the
// write's own one, which B's closing snapshot holds, with markdown of at most
// wtobFxSearchMarkdownBound bytes and a search that holds a lexeme; and that changed its search
// alone, from the whole vector, the key and title weighted A followed by that version's search
// weighted C, to the key and title followed by that version's lexemes with no position. Every
// other member is the one it held before, its event_id among them: the closing snapshot's events
// rows outside the write's reach no builder.
func (r *wtobFxRefusedWrite) replacedVersion(row r4TableRow) bool {
	after, before := wtobFxImage(row, "after"), wtobFxImage(row, "before")
	doc, issue := r.writtenDocument(), r.documentIssue()
	if wtobFxOperation(row) != "changed" || before == nil || issue == "" || after["kind"] != "issue" ||
		wtobFxText(after["id"]) != issue || wtobFxText(after["spec_artifact_id"]) != doc {
		return false
	}
	for _, col := range sortedMapKeys(before, after) {
		if col != "search" && !jsonEqualExact(before[col], after[col]) {
			return false
		}
	}
	seq, _ := wtobFxInt(after["event_seq"])
	if !slices.ContainsFunc(r.b.Tables["search_text_versions"], func(text r4TableRow) bool {
		image := wtobFxImage(text, "after")
		later, _ := wtobFxInt(image["event_seq"])
		return wtobFxOperation(text) == "added" && image["kind"] == "issue" && wtobFxText(image["id"]) == issue && later > seq && r.ofWriteEvent(image)
	}) {
		return false
	}
	own := r.ownVersions(doc)
	if len(own) != 1 {
		return false
	}
	newest, _ := wtobFxInt(own[0]["number"])
	spec, _ := wtobFxInt(after["spec_version"])
	versions, err := wtobAfterWhere(r.c, "artifact_versions", "artifact_id", doc)
	i := slices.IndexFunc(versions, func(v map[string]any) bool { n, _ := wtobRowInt(v, "number"); return n == spec })
	if err != nil || i < 0 || spec >= newest {
		return false
	}
	if markdown, ok := versions[i]["markdown"].(string); !ok || len(markdown) > wtobFxSearchMarkdownBound {
		return false
	}
	replaced, err := wtobFxTSVector(versions[i]["search"])
	if err != nil || len(replaced) == 0 {
		return false
	}
	head, last, err := wtobFxHead(before["search"])
	if err != nil {
		return false
	}
	whole, err := wtobFxWhole(head, last, replaced)
	was, wasErr := wtobFxTSVector(before["search"])
	now, nowErr := wtobFxTSVector(after["search"])
	return err == nil && wasErr == nil && nowErr == nil && wtobFxSameVector(was, whole) && wtobFxSameVector(now, wtobFxStripped(head, replaced))
}

// ownVersions are the after images of the artifact_versions rows of document doc the write's own
// transaction added.
func (r *wtobFxRefusedWrite) ownVersions(doc string) []map[string]any {
	var out []map[string]any
	for _, row := range r.b.Tables["artifact_versions"] {
		after := wtobFxImage(row, "after")
		if doc != "" && wtobFxOperation(row) == "added" && r.xids[r.xmin("artifact_versions", row.Key)] && wtobFxText(after["artifact_id"]) == doc {
			out = append(out, after)
		}
	}
	return out
}

// documentIssue is the issue of the write's document (writtenDocument), as the window's artifacts
// row of it holds it.
func (r *wtobFxRefusedWrite) documentIssue() string {
	doc := r.writtenDocument()
	for _, image := range wtobFxImages(r.b.Tables, "artifacts") {
		if doc != "" && wtobFxText(image["id"]) == doc && wtobFxText(image["issue_key"]) != "" {
			return wtobFxText(image["issue_key"])
		}
	}
	for _, row := range r.c.RightAfter["artifacts"].Rows {
		var id, issue string
		_ = json.Unmarshal(row["id"], &id)
		_ = json.Unmarshal(row["issue_key"], &issue)
		if doc != "" && id == doc && issue != "" {
			return issue
		}
	}
	return ""
}

// rows takes out each row change bound to the write (bound) in a table the entry names for it, the
// old image of each keyless comment_watermarks row whose new image it takes, the fold of the
// written document's question-map revisions (fold) and a restore's deletion of its document's
// pending settlement (settledRestore).
func (r *wtobFxRefusedWrite) rows() error {
	if len(r.keys) > 0 {
		r.out.TakeOuts = append(r.out.TakeOuts, identifierWToBTakeOut{Entry: "WB-11b", Source: "the write's events", Side: 1, Table: "events", Rows: slices.Clone(r.keys)})
	}
	for _, table := range slices.Sorted(maps.Keys(r.b.Tables)) {
		switch table {
		case "events", "request_keys", "artifact_deletions":
			continue
		}
		if !r.permits(table) {
			continue
		}
		if table == "question_document_revisions" {
			taken, err := r.fold(r.b.Tables[table])
			if err != nil {
				return err
			}
			if len(taken) > 0 {
				r.out.TakeOuts = append(r.out.TakeOuts, identifierWToBTakeOut{Entry: "WB-11b", Source: "the fold of the document's question-map revisions", Side: 1, Table: table, Rows: taken})
			}
			continue
		}
		if table == "doc_settlements_pending" {
			if key, ok := r.settledRestore(r.b.Tables[table]); ok {
				r.out.TakeOuts = append(r.out.TakeOuts, identifierWToBTakeOut{Entry: "WB-11b", Source: "the restored document's settled pending row", Side: 1, Table: table, Rows: []string{key}})
			}
			continue
		}
		var taken []string
		var owners [][2]string
		for _, row := range r.b.Tables[table] {
			if !r.bound(table, row) {
				continue
			}
			if err := r.checkRow(table, row); err != nil {
				return err
			}
			taken = append(taken, row.Key)
			after := wtobFxImage(row, "after")
			owners = append(owners, [2]string{wtobFxText(after["issue_key"]), wtobFxText(after["artifact_id"])})
		}
		if table == "comment_watermarks" {
			for _, row := range r.b.Tables[table] {
				before := wtobFxImage(row, "before")
				if wtobFxOperation(row) == "deleted" && slices.Contains(owners, [2]string{wtobFxText(before["issue_key"]), wtobFxText(before["artifact_id"])}) {
					taken = append(taken, row.Key)
				}
			}
		}
		if len(taken) > 0 {
			r.out.TakeOuts = append(r.out.TakeOuts, identifierWToBTakeOut{Entry: "WB-11b", Source: "a row of the write's transaction", Side: 1, Table: table, Rows: taken})
		}
	}
	return nil
}

// settledRestore is the key of the restored document's doc_settlements_pending row that a 2xx
// restore deletes: the restore marks the row again in its transaction (SettleRestoredDocument,
// docs/ask_lifecycle.go:278 at B, through docs/pending_authors.go:600), and the settlement it arms
// deletes it after the commit (clearSettlementPending and clearSettlementPendingRow,
// docs/persistence.go:519,534). List v2 permits that one deletion, of a row in the opening
// snapshot, only where the table holds no other change: no added row and no row of another
// document; false otherwise, and every row of the table stays a difference.
func (r *wtobFxRefusedWrite) settledRestore(rows []r4TableRow) (string, bool) {
	if r.kind != wtobFxRestore || !wtobFxSucceeded(r.c.B) || r.doc == "" || len(rows) != 1 || wtobFxOperation(rows[0]) != "deleted" {
		return "", false
	}
	before := wtobFxImage(rows[0], "before")
	return rows[0].Key, before != nil && wtobFxText(before["artifact_id"]) == r.doc
}

// writtenDocument is the document whose question-map revisions the write bumps: the document of its
// path or its comment, else, for a decision on an issue's comment, the document of the version its
// own transaction added; "" where it names none.
func (r *wtobFxRefusedWrite) writtenDocument() string {
	if r.doc != "" {
		return r.doc
	}
	doc := ""
	for _, row := range r.b.Tables["artifact_versions"] {
		if wtobFxOperation(row) != "added" || !r.xids[r.xmin("artifact_versions", row.Key)] {
			continue
		}
		id := wtobFxText(wtobFxImage(row, "after")["artifact_id"])
		if doc != "" && id != doc {
			return ""
		}
		doc = id
	}
	return doc
}

// fold is the keys of question_document_bump's fold of the written document's question-map
// revisions (store/migrations/20261203165018_question_map_revisions.up.sql:194-219 at B): the one
// row the write's own transaction inserted for the document, whose weight is 1 plus the deleted
// rows' weights, and the rows it deleted, at most 16, each in the opening snapshot and none newer
// by xid than a row of the document the closing snapshot keeps, since B deletes the oldest
// (order by r.xid limit 16, :208). An inserted row of the write naming another document, or a fold
// that breaks those bounds, is an error; deleted rows with no inserted row are no fold and stay
// differences.
func (r *wtobFxRefusedWrite) fold(rows []r4TableRow) ([]string, error) {
	const table = "question_document_revisions"
	doc := r.writtenDocument()
	var inserted map[string]any
	var taken []string
	var deleted []map[string]any
	var deletedKeys []string
	added := map[uint64]bool{}
	for _, row := range rows {
		switch wtobFxOperation(row) {
		case "added":
			after := wtobFxImage(row, "after")
			if xid, ok := wtobFxXid(after["xid"]); ok && doc != "" && wtobFxText(after["artifact_id"]) == doc {
				added[xid] = true
			}
			if !r.xids[r.xmin(table, row.Key)] {
				continue
			}
			if doc == "" || wtobFxText(after["artifact_id"]) != doc {
				return nil, fmt.Errorf("B's %s row of the write names another document", table)
			}
			if inserted != nil {
				return nil, fmt.Errorf("B's write inserted more than one %s row of its document", table)
			}
			inserted = after
			taken = append(taken, row.Key)
		case "deleted":
			if before := wtobFxImage(row, "before"); doc != "" && before != nil && wtobFxText(before["artifact_id"]) == doc {
				deleted = append(deleted, before)
				deletedKeys = append(deletedKeys, row.Key)
			}
		}
	}
	if inserted == nil {
		return nil, nil
	}
	if len(deleted) > 16 {
		return nil, fmt.Errorf("B's fold deleted %d %s rows of its document, where B deletes at most 16", len(deleted), table)
	}
	weight := int64(1)
	var newest uint64
	for _, image := range deleted {
		w, wOK := wtobFxInt(image["weight"])
		xid, xidOK := wtobFxXid(image["xid"])
		if !wOK || !xidOK {
			return nil, fmt.Errorf("B's deleted %s row holds no weight or xid", table)
		}
		weight += w
		newest = max(newest, xid)
	}
	if got, _ := wtobFxInt(inserted["weight"]); got != weight {
		return nil, fmt.Errorf("B's fold inserted weight %d, not 1 plus the deleted rows' weights, %d", got, weight)
	}
	if len(deleted) > 0 {
		kept, err := wtobAfterWhere(r.c, table, "artifact_id", doc)
		if err != nil {
			return nil, fmt.Errorf("WB-11b binds the fold's deletions to its document's oldest rows: %w", err)
		}
		for _, row := range kept {
			xid, ok := wtobFxXid(row["xid"])
			if !ok {
				return nil, fmt.Errorf("B's closing %s row holds no xid", table)
			}
			if !added[xid] && xid < newest {
				return nil, fmt.Errorf("B's fold deleted a %s row of its document newer by xid than one it kept", table)
			}
		}
	}
	return append(taken, deletedKeys...), nil
}

// wtobFxXid is a transaction id an image holds, as its text.
func wtobFxXid(v any) (uint64, bool) {
	xid, err := strconv.ParseUint(wtobFxText(v), 10, 64)
	return xid, err == nil
}

// deletionMarks takes out a delete's or a restore's artifact_deletions rows, each held to the mark
// WB-14c states, with the whole table where W's schema lacks it.
func (r *wtobFxRefusedWrite) deletionMarks() error {
	rows, present := r.b.Tables["artifact_deletions"]
	if !present || r.kind != wtobFxRestore && r.kind != wtobFxDelete {
		return nil
	}
	actor := any(nil)
	for _, e := range r.events {
		if e["type"] == "artifact.removed" {
			actor = e["actor"]
		}
	}
	var keys []string
	for _, row := range rows {
		if !r.xids[r.xmin("artifact_deletions", row.Key)] {
			return fmt.Errorf("B's artifact_deletions row is not the write's")
		}
		if err := wtobFxDeletionMark(row, r.doc, r.kind == wtobFxRestore, actor, r.b.Window); err != nil {
			return err
		}
		keys = append(keys, row.Key)
	}
	take := identifierWToBTakeOut{Entry: "WB-11b", Source: "the document's deletion mark", Side: 1, Table: "artifact_deletions"}
	if _, wHas := r.c.W.RequestEffects.Tables["artifact_deletions"]; wHas {
		take.Rows = keys
	} else {
		take.WholeTable = true
	}
	if take.WholeTable || len(keys) > 0 {
		r.out.TakeOuts = append(r.out.TakeOuts, take)
	}
	return nil
}

// requestKey takes out the new request_keys row of a keyed write, holding B's answer as its stored
// status and response, and WB-4a's headers: Vary as WB-4c's one line and the private recipients
// header beside them where the answer is a 204, which B stores through writeRecipientWriter
// (api/write_recipients.go:132-135, api/request_keys.go:1764-1773 at B). It also permits the answer's
// echo of the request's key. List v2 marks a keyed document delete's stored row and answer as a gap:
// the row stays a difference, while the delete's other effects keep the entry.
func (r *wtobFxRefusedWrite) requestKey() error {
	key := r.c.Request.IdempotencyKey
	if key == "" || r.kind == wtobFxDelete {
		return nil
	}
	var rows []r4TableRow
	for _, row := range wtobFxAdded(r.b, "request_keys") {
		if wtobFxText(wtobFxImage(row, "after")["idempotency_key"]) == key {
			rows = append(rows, row)
		}
	}
	if len(rows) != 1 {
		return fmt.Errorf("B stored %d request_keys rows for the request's key", len(rows))
	}
	after := wtobFxImage(rows[0], "after")
	if status, _ := wtobFxInt(after["status"]); int(status) != r.c.B.Status {
		return fmt.Errorf("B's stored status %d is not its answer's %d", status, r.c.B.Status)
	}
	response, _ := after["response"].(map[string]any)
	if raw, ok := identifierEffectBytes(response["raw"]); !ok || !bytes.Equal(raw, r.c.B.Body) {
		return fmt.Errorf("B's stored response is not its answer's body")
	}
	headers, _ := after["headers"].(map[string]any)
	if err := wtobFxStoredHeaders(headers, r.c); err != nil {
		return err
	}
	r.out.TakeOuts = append(r.out.TakeOuts, identifierWToBTakeOut{Entry: "WB-11b", Source: "the write's request key", Side: 1, Table: "request_keys", Rows: []string{rows[0].Key}})
	r.out.Answer = append(r.out.Answer, identifierCompatibilityRule{ID: "WB-11b", HeaderChecks: map[string]identifierCompatHeaderCheck{
		"Idempotency-Key": func(_ []string, lPresent bool, rVals []string, rPresent bool, _ *identifierComparisonResult) bool {
			return !lPresent && rPresent && slices.Equal(rVals, []string{key})
		},
	}})
	return nil
}

// wtobFxStoredHeaders holds a stored request_keys row's headers to WB-4a's copied members, with the
// answer's own Content-Type where it has one, and on a 204 WB-4c's merged Vary and the private
// recipients header, one line holding the recipient snapshot of the positive value contract
// (api/write_recipients.go:197-198, api/request_keys.go:1772 at B). The only 204 it meets is
// WB-12b's own removal, since requestKey leaves a delete's row a gap, so the snapshot is the
// own-removal pattern (wtobOwnRemoval), which never names the removal's unpublished
// subscription.remove_requested (wtobContractWant). A kept refusal stores no private header.
func wtobFxStoredHeaders(headers map[string]any, c *identifierWToBCase) error {
	noContent := c.B.Status == http.StatusNoContent
	want := map[string][]string{"Idempotency-Key": {c.Request.IdempotencyKey}, "X-Content-Type-Options": {"nosniff"}, "Vary": strings.Split(wtobFxVaryTwoLines, "\x00")}
	if strings.HasPrefix(c.Request.Path, "/api/v1/") {
		want["Link"] = []string{`</api/v2>; rel="successor-version"`}
		want["Deprecation"] = []string{"@1795824000"}
	} else {
		want["Link"] = []string{`</api/v2/openapi>; rel="service-desc"`}
	}
	if noContent {
		want["Vary"] = []string{wtobFxVaryMerged}
	}
	if contentType, ok := headerValuesCanonical(c.B.Header, "Content-Type"); ok {
		want["Content-Type"] = contentType
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if got, _ := wtobFxStrings(headers[name]); !slices.Equal(got, want[name]) {
			return fmt.Errorf("B's stored header %s is not the one WB-4a names", name)
		}
	}
	private, hasPrivate := headers[wtobFxStoredRecipients]
	switch lines, _ := wtobFxStrings(private); {
	case noContent && !hasPrivate:
		return fmt.Errorf("B's stored 204 lacks the private recipients header")
	case noContent && len(lines) != 1:
		return fmt.Errorf("B's private recipients header is not one line")
	case noContent:
		snapshot, err := decodeStrictJSON([]byte(lines[0]))
		if err != nil {
			return fmt.Errorf("B's private recipients header holds no JSON: %w", err)
		}
		want, _, err := wtobContractWant(c, wtobCensus10Patterns)
		if err == nil && !wtobOwnRemoval(c, want) {
			err = errors.New("the write's recipients are no own removal's")
		}
		if err == nil {
			err = validateWriteRecipients(snapshot, want, nil)
		}
		if err != nil {
			return fmt.Errorf("B's private recipients header is not the write's recipients under the positive value contract: %w", err)
		}
	case hasPrivate:
		return fmt.Errorf("B stored the private recipients header beside an answer that is no 204")
	}
	for name := range headers {
		if _, named := want[name]; !named && name != wtobFxStoredRecipients {
			return fmt.Errorf("B stored header %s, which WB-4a does not name", name)
		}
	}
	return nil
}

// allowedSubject reports whether the outbox selects subject for the write's event e: its owner
// topic or WB-10a's project-keyed subject.
func (r *wtobFxRefusedWrite) allowedSubject(e map[string]any, subject string) bool {
	dests, _ := wtobFxDestinations(e["published_destinations"])
	if !slices.Contains(dests, subject) {
		return false
	}
	_, project, _ := wtobFxProjectSubject(e, wtobFxIssueProjects(r.b))
	return subject == dests[0] || subject == project
}

// copies takes out each NATS copy of the write's events, once per event and subject.
func (r *wtobFxRefusedWrite) copies() error {
	byID := map[string]map[string]any{}
	for _, e := range r.events {
		byID[wtobFxEventID(e)] = e
	}
	seen := map[[2]string]bool{}
	var taken []int
	for i, call := range r.b.Calls["nats"] {
		id := wtobFxCallEvent(call)
		e, ok := byID[id]
		subject, _ := call["subject"].(string)
		if !ok || seen[[2]string{id, subject}] || !r.allowedSubject(e, subject) {
			continue
		}
		if msgID, _ := wtobFxHeader(call, "Nats-Msg-Id"); !slices.Equal(msgID, []string{bus.ForwardMsgID("dispatch-"+id, subject)}) {
			return fmt.Errorf("B's copy of event %s carries a Nats-Msg-Id that is not dispatch-<id>:<subject>", id)
		}
		if stream, _ := wtobFxHeader(call, "Nats-Expected-Stream"); !slices.Equal(stream, []string{wtobFxNotificationStream}) {
			return fmt.Errorf("B's copy of event %s does not require the notification stream", id)
		}
		seen[[2]string{id, subject}] = true
		taken = append(taken, i)
	}
	if len(taken) > 0 {
		r.out.TakeOuts = append(r.out.TakeOuts, wtobFxTakeCalls("WB-11b", "a copy of the write's events", 1, "nats", taken, r.b, "nats_stream_head"))
	}
	return nil
}

// topicSubjects are, by subject, how many of the write's events carry it as a topic subject: every
// destination but an agent's, and for an event not yet published its issue's own subjects.
func (r *wtobFxRefusedWrite) topicSubjects() map[string]int {
	out := map[string]int{}
	for _, e := range r.events {
		dests, _ := wtobFxDestinations(e["published_destinations"])
		if len(dests) == 0 {
			if keyOnly, project, ok := wtobFxProjectSubject(e, wtobFxIssueProjects(r.b)); ok {
				dests = []string{keyOnly, project}
			} else if key := wtobFxText(e["issue_key"]); key != "" && e["artifact_id"] == nil {
				dests = []string{contracts.LegacyDispatchIssueSubject(key, wtobFxText(e["type"]))}
			}
		}
		for _, s := range dests {
			if !strings.HasPrefix(s, contracts.AgentTopicPrefix) {
				out[s]++
			}
		}
	}
	return out
}

// listener takes out the write's listener calls: one interests read per topic subject of each of
// its events, and for a removal its read of the removed session's interests
// (api/subscribers.go:621 at B) and, where B went on to remove, having recorded the removal's
// request, its unsubscribe (:650-665); a removal the interest no longer holds completes without one
// (finishPendingRemoval, :574-593).
func (r *wtobFxRefusedWrite) listener() error {
	budget := r.topicSubjects()
	removed := r.kind == wtobFxRemoval && wtobFxSucceeded(r.c.B) && r.hasType("subscription.remove_requested")
	var taken []int
	interest, unsubscribe := 0, 0
	for i, call := range r.b.Calls["listener"] {
		if s, ok := wtobFxInterestRead(call); ok && budget[s] > 0 {
			budget[s]--
			taken = append(taken, i)
			continue
		}
		if !r.readsInterest {
			continue
		}
		escaped, _ := call["escaped_path"].(string)
		switch {
		case call["method"] == http.MethodGet && (call["path"] == "/v1/interests/"+r.session || escaped == "/v1/interests/"+url.PathEscape(r.session)):
			interest++
			if interest == 1 {
				taken = append(taken, i)
			}
		case removed && call["method"] == http.MethodPost && escaped == "/v1/interests/unsubscribe":
			unsubscribe++
			if unsubscribe == 1 {
				taken = append(taken, i)
			}
		}
	}
	if r.readsInterest && interest != 1 {
		return fmt.Errorf("B's removal read the removed session's interests %d times, where the entry permits one", interest)
	}
	if removed && unsubscribe != 1 {
		return fmt.Errorf("B's removal unsubscribed %d times, where the entry permits one", unsubscribe)
	}
	if len(taken) > 0 {
		slices.Sort(taken)
		r.out.TakeOuts = append(r.out.TakeOuts, wtobFxTakeCalls("WB-11b", "a listener call of the write", 1, "listener", taken, r.b, "listener_requests"))
	}
	return nil
}

func wtobWB11bObservation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// wtobWB11cAnswer permits the rename's artifact.renamed event to record the body's session as its
// writer where W's actingPerson recorded the person (correctionActor, api/artifact_rename.go:46 at
// B), its notify false under the broker's rule for a session actor (events/broker.go:644 at B), in
// the events row and in the outbox envelope's payload copy, and the envelope's source_session.
func wtobWB11cAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !identifierWToBRoute(c, http.MethodPatch, "/api/v1/artifacts/{id}", "/api/v2/artifacts/{id}") || c.Request.Credential != credPersonalPerson ||
		!wtobFxSucceeded(c.W) || !wtobFxSucceeded(c.B) {
		return nil
	}
	session := wtobFxBodySession(c.Request.Body)
	w, b, ok := wtobFxObserved(c)
	if session == "" || !ok {
		return nil
	}
	renamed := func(d *identifierRequestEffectDelta) bool {
		return slices.ContainsFunc(wtobFxAdded(d, "events"), func(row r4TableRow) bool { return wtobFxImage(row, "after")["type"] == "artifact.renamed" })
	}
	if renamed(w) && renamed(b) {
		out.Paths = append(out.Paths, wtobFxPath("WB-11c", "table:events[*].after", func(left, right any) (any, any, bool, error) {
			l, _ := left.(map[string]any)
			r, _ := right.(map[string]any)
			if l["type"] != "artifact.renamed" || r["type"] != "artifact.renamed" || jsonEqualExact(l["actor"], r["actor"]) {
				return left, right, false, nil
			}
			if err := wtobFxRenameActor(l["actor"], r["actor"], l["notify"], r["notify"], session); err != nil {
				return nil, nil, false, err
			}
			o := maps.Clone(r)
			o["actor"], o["notify"] = l["actor"], l["notify"]
			return left, o, false, nil
		}))
	}
	renamedCall := func(d *identifierRequestEffectDelta) bool {
		return slices.ContainsFunc(d.Calls["nats"], func(call map[string]any) bool {
			return wtobFxEnvelopeEventOf(call)["type"] == "artifact.renamed"
		})
	}
	if renamedCall(w) && renamedCall(b) {
		out.Paths = append(out.Paths, wtobFxPath("WB-11c", "effect:nats-calls[*].data", func(left, right any) (any, any, bool, error) {
			lData, lok := wtobFxOpenData(left)
			rData, rok := wtobFxOpenData(right)
			if !lok || !rok {
				return left, right, false, nil
			}
			lEvent, lText, lok := lData.event()
			rEvent, rText, rok := rData.event()
			if !lok || !rok || lEvent["type"] != "artifact.renamed" || rEvent["type"] != "artifact.renamed" {
				return left, right, false, nil
			}
			if _, has := lData.env["source_session"]; has || rData.env["source_session"] != session {
				return nil, nil, false, fmt.Errorf("B's envelope's source_session is not the body's session, or W's carries one")
			}
			if err := wtobFxRenameActor(lEvent["actor"], rEvent["actor"], lEvent["notify"], rEvent["notify"], session); err != nil {
				return nil, nil, false, err
			}
			text := rText
			for _, member := range []string{"actor", "notify"} {
				value, err := wtobFxMemberBytes(lText, member)
				if err == nil {
					text, err = wtobFxSetMemberBytes(text, member, value)
				}
				if err != nil {
					return nil, nil, false, err
				}
			}
			if err := rData.set("payload", string(text)); err != nil {
				return nil, nil, false, err
			}
			if err := rData.cut("source_session"); err != nil {
				return nil, nil, false, err
			}
			return left, rData.value(), false, nil
		}))
	}
	return nil
}

// wtobFxRenameActor holds W's and B's actor and notify of one rename to the entry's: W's user actor
// proven with its act, notify true; B's exactly the body's session with the person as owner,
// notify false.
func wtobFxRenameActor(lActor, rActor, lNotify, rNotify any, session string) error {
	l, _ := lActor.(map[string]any)
	r, _ := rActor.(map[string]any)
	login, _ := l["id"].(string)
	if l["kind"] != "user" || l["proven"] != true || l["act"] == nil || login == "" || lNotify != true {
		return fmt.Errorf("W's renamed event does not record the person as actingPerson does")
	}
	if len(r) != 3 || r["kind"] != "session" || r["id"] != session || r["owner"] != login || rNotify != false {
		return fmt.Errorf("B's renamed event's actor is not exactly the body's session owned by W's person, with notify false")
	}
	return nil
}

func wtobWB11cObservation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// wtobWB11dAnswer takes out the project_role_holder_marks row W inserts in a role-holder
// publication's transaction and B no longer writes (api/issue_role_holders.go:719 at W, :47-50 at B).
func wtobWB11dAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !identifierWToBRoute(c, http.MethodPut, "/api/v1/issues/{key}/role-holders", "/api/v2/issues/{key}/role-holder-set", "/api/v2/issues/{key}/role-holder-session-set") {
		return nil
	}
	w, b, ok := wtobFxObserved(c)
	if !ok || len(w.Tables["project_role_holder_marks"]) == 0 {
		return nil
	}
	rows := w.Tables["project_role_holder_marks"]
	if len(rows) != 1 || wtobFxOperation(rows[0]) != "added" {
		return fmt.Errorf("W's window changed %d project_role_holder_marks rows, where the publication adds the project's one", len(rows))
	}
	if n := len(b.Tables["project_role_holder_marks"]); n > 0 {
		return fmt.Errorf("B's window changed %d project_role_holder_marks rows", n)
	}
	key, _ := wtobFxParam(c.Request, "key")
	if project := w.Projects[key]; project != "" {
		if mark := wtobFxText(wtobFxImage(rows[0], "after")["project_key"]); mark != "" && mark != project {
			return fmt.Errorf("W's project_role_holder_marks row names another project than the issue's")
		}
	}
	out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-11d", Source: "W's project role-holder mark", Side: 0, Table: "project_role_holder_marks", Rows: []string{rows[0].Key}})
	return nil
}

func wtobWB11dObservation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

var wtobFxSubscriberRemovals = []string{
	"/api/v1/artifacts/{id}/subscribers/{session_id}", "/api/v2/artifacts/{id}/subscribers/{session_id}",
	"/api/v1/issues/{key}/subscribers/{session_id}", "/api/v2/issues/{key}/subscribers/{session_id}",
}

// wtobFxCutActSession is event, an events row's image or the event an envelope carries, without
// act.session in its actor and in its payload's by, each of which must be the session sessions
// names for its place where W's lacks it; the edited text too where text is the envelope's payload
// text.
func wtobFxCutActSession(l, r map[string]any, text []byte, sessions map[string]string) (map[string]any, []byte, bool, error) {
	out := maps.Clone(r)
	cut := false
	for _, place := range []string{"actor", "payload.by"} {
		at := func(e map[string]any) map[string]any {
			for _, step := range strings.Split(place, ".") {
				e, _ = e[step].(map[string]any)
			}
			act, _ := e["act"].(map[string]any)
			return act
		}
		lAct, rAct := at(l), at(r)
		value, has := rAct["session"]
		if _, wHas := lAct["session"]; !has || wHas {
			continue
		}
		if value != sessions[place] {
			return nil, nil, false, fmt.Errorf("B's %s.act.session is not the session of the request whose actor it records", place)
		}
		if text != nil {
			var err error
			if text, _, err = identifierCutMember(text, "$."+place+".act.session"); err != nil {
				return nil, nil, false, err
			}
		}
		var into func(m map[string]any, steps []string) map[string]any
		into = func(m map[string]any, steps []string) map[string]any {
			o := maps.Clone(m)
			if len(steps) == 0 {
				act := maps.Clone(rAct)
				delete(act, "session")
				o["act"] = act
				return o
			}
			child, _ := m[steps[0]].(map[string]any)
			o[steps[0]] = into(child, steps[1:])
			return o
		}
		out = into(out, strings.Split(place, "."))
		cut = true
	}
	return out, text, cut, nil
}

// wtobFxRemovalSessions is, by place, the session act.session holds in a subscription event B
// appends: in its actor, session, the session the removal's body names; in its payload's by, the
// session of the request whose actor by copies (subscriptionRemovedPayload,
// api/subscribers.go:452-458,667 at B), the removal's own unless the event completes an earlier
// pending request, whose payload it copies (:568-574,588-598 at B), and then the act.session of that
// request's subscription.remove_requested actor among requested, B's window's events of that type.
func wtobFxRemovalSessions(event map[string]any, session string, requested []map[string]any) (map[string]string, error) {
	out := map[string]string{"actor": session, "payload.by": session}
	actor, _ := event["actor"].(map[string]any)
	payload, _ := event["payload"].(map[string]any)
	by, _ := payload["by"].(map[string]any)
	if by == nil || jsonEqualExact(wtobFxWithoutActSession(actor), wtobFxWithoutActSession(by)) {
		return out, nil
	}
	for _, e := range requested {
		if earlier, _ := e["actor"].(map[string]any); jsonEqualExact(earlier, by) {
			act, _ := earlier["act"].(map[string]any)
			out["payload.by"] = wtobFxText(act["session"])
			return out, nil
		}
	}
	return nil, fmt.Errorf("the request whose actor a subscription event's payload.by copies is in no row of B's window")
}

func wtobFxWithoutActSession(actor map[string]any) map[string]any {
	out := maps.Clone(actor)
	if act, ok := out["act"].(map[string]any); ok {
		act = maps.Clone(act)
		delete(act, "session")
		out["act"] = act
	}
	return out
}

// wtobWB12dAnswer permits B's act.session of a subscription removal's events both builds write
// (subscriptionRemover, api/subscribers.go:403-435 at B), in the actor and in the payload's by, each
// the session of the request whose actor it records (wtobFxRemovalSessions), in the events row and
// in the outbox envelope's payload copy. The session a removal's body names is its actor's id with
// the white space at either end trimmed, as actSessionFromBody reads it (api/server.go:2693-2697 at
// B).
func wtobWB12dAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !identifierWToBRoute(c, http.MethodDelete, wtobFxSubscriberRemovals...) || !wtobFxSucceeded(c.W) || !wtobFxSucceeded(c.B) {
		return nil
	}
	session := strings.TrimSpace(wtobFxBodySession(c.Request.Body))
	w, b, ok := wtobFxObserved(c)
	if session == "" || !ok {
		return nil
	}
	subscription := func(kind any) bool { s, _ := kind.(string); return strings.HasPrefix(s, "subscription.") }
	var requested []map[string]any
	for _, row := range wtobFxAdded(b, "events") {
		if after := wtobFxImage(row, "after"); after["type"] == "subscription.remove_requested" {
			requested = append(requested, after)
		}
	}
	cut := func(l, r map[string]any, text []byte) (map[string]any, []byte, bool, error) {
		sessions, err := wtobFxRemovalSessions(r, session, requested)
		if err != nil {
			return nil, nil, false, err
		}
		return wtobFxCutActSession(l, r, text, sessions)
	}
	rows := func(d *identifierRequestEffectDelta) bool {
		return slices.ContainsFunc(wtobFxAdded(d, "events"), func(row r4TableRow) bool { return subscription(wtobFxImage(row, "after")["type"]) })
	}
	if rows(w) && rows(b) {
		out.Paths = append(out.Paths, wtobFxPath("WB-12d", "table:events[*].after", func(left, right any) (any, any, bool, error) {
			l, _ := left.(map[string]any)
			r, _ := right.(map[string]any)
			if !subscription(r["type"]) {
				return left, right, false, nil
			}
			o, _, _, err := cut(l, r, nil)
			if err != nil {
				return nil, nil, false, err
			}
			return left, o, false, nil
		}))
	}
	calls := func(d *identifierRequestEffectDelta) bool {
		return slices.ContainsFunc(d.Calls["nats"], func(call map[string]any) bool { return subscription(wtobFxEnvelopeEventOf(call)["type"]) })
	}
	if calls(w) && calls(b) {
		out.Paths = append(out.Paths, wtobFxPath("WB-12d", "effect:nats-calls[*].data", func(left, right any) (any, any, bool, error) {
			lData, lok := wtobFxOpenData(left)
			rData, rok := wtobFxOpenData(right)
			if !lok || !rok {
				return left, right, false, nil
			}
			lEvent, _, lok := lData.event()
			rEvent, rText, rok := rData.event()
			if !lok || !rok || !subscription(rEvent["type"]) {
				return left, right, false, nil
			}
			_, text, trimmed, err := cut(lEvent, rEvent, rText)
			if err != nil || !trimmed {
				return left, right, false, err
			}
			if err := rData.set("payload", string(text)); err != nil {
				return nil, nil, false, err
			}
			return left, rData.value(), false, nil
		}))
	}
	return nil
}

func wtobWB12dObservation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// wtobWB13Answer permits Nats-Expected-Stream: ENVOY_NOTIFICATIONS, and nothing else, added to each
// outbox publish B makes (expectNotificationStream, envoy/internal/bus/async.go:392-408 at B), on
// calls whose envelope names an events row (identifierPublishSource's outbox form).
func wtobWB13Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	outbox := func(call map[string]any) bool { return wtobFxCallEvent(call) != "" }
	headed := func(call map[string]any) bool {
		_, has := wtobFxHeader(call, "Nats-Expected-Stream")
		return outbox(call) && has
	}
	if !slices.ContainsFunc(w.Calls["nats"], outbox) || !slices.ContainsFunc(b.Calls["nats"], headed) {
		return nil
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-13", "effect:nats-calls[*]", func(left, right any) (any, any, bool, error) {
		l, _ := left.(map[string]any)
		r, _ := right.(map[string]any)
		if !outbox(r) {
			return left, right, false, nil
		}
		if _, wHas := wtobFxHeader(l, "Nats-Expected-Stream"); wHas {
			return left, right, false, nil
		}
		stream, has := wtobFxHeader(r, "Nats-Expected-Stream")
		switch {
		case !has:
			return nil, nil, false, fmt.Errorf("B's outbox publish does not require the notification stream")
		case !slices.Equal(stream, []string{wtobFxNotificationStream}):
			return nil, nil, false, fmt.Errorf("B's Nats-Expected-Stream is not exactly %s", wtobFxNotificationStream)
		}
		o := maps.Clone(r)
		headers, _ := r["headers"].(map[string]any)
		headers = maps.Clone(headers)
		delete(headers, "Nats-Expected-Stream")
		o["headers"] = headers
		return left, o, false, nil
	}))
	return nil
}

// wtobWB13Observation permits WB-13's header where an R4 observation keeps the headers of an
// envelope B's outbox published, beside its wire send: B's published rows (table published) and
// the envelopes B's stream stored of the case's event (wtobFxStoredEnvelopes). Each carries
// Nats-Expected-Stream: ENVOY_NOTIFICATIONS on B (expectNotificationStream,
// envoy/internal/bus/async.go:392-396 at B) and none on W (wtobFxExpectedStream).
func wtobWB13Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	for _, table := range []string{"published", wtobFxStoredEnvelopes} {
		if len(c.W.Tables[table]) > 0 && slices.ContainsFunc(c.B.Tables[table], func(row r4TableRow) bool {
			_, recorded := row.Columns["headers"]
			return recorded
		}) {
			out.Paths = append(out.Paths, wtobFxPath("WB-13", "table:"+table+"[*].headers", wtobFxExpectedStream))
		}
	}
	return nil
}

// wtobFxExpectedStream judges the headers of an envelope B's outbox published: B's carry
// Nats-Expected-Stream exactly [wtobFxNotificationStream], W's carry none, and the member goes from
// B's. B's headers with no such member, or another value, fail, named, as W's with one do.
func wtobFxExpectedStream(left, right any) (any, any, bool, error) {
	l, lok := left.(map[string]any)
	r, rok := right.(map[string]any)
	if !lok || !rok {
		return left, right, false, nil
	}
	if _, wHas := l["Nats-Expected-Stream"]; wHas {
		return nil, nil, false, fmt.Errorf("W's envelope carries Nats-Expected-Stream, which WB-13 permits on B alone")
	}
	v, has := r["Nats-Expected-Stream"]
	if !has {
		return nil, nil, false, fmt.Errorf("B's envelope carries no Nats-Expected-Stream, where every outbox publish of B's requires the notification stream")
	}
	if text, _ := json.Marshal(v); string(text) != `["`+wtobFxNotificationStream+`"]` {
		return nil, nil, false, fmt.Errorf("B's envelope's Nats-Expected-Stream is %s, where WB-13 permits only [%q]", text, wtobFxNotificationStream)
	}
	o := maps.Clone(r)
	delete(o, "Nats-Expected-Stream")
	return left, o, false, nil
}

// wtobFxDocumentOwners is, by table W's delete removes or rewrites rows of, the columns its catalog
// (store/migrations) names a row's document by: a column holding the document's id, beside a kind
// column holding its document kind where the table holds rows of other kinds too, but for
// search_term_queue, whose rows of every kind W deletes by artifact_id (api/artifact_removal.go:505
// at W); and for the graph store the document's node address, its ref_key (graphstore.ArtifactNode).
var wtobFxDocumentOwners = map[string]struct {
	kindColumn, kind, idColumn string
	byRefKey                   bool
}{
	"artifacts":                   {idColumn: "id"},
	"question_version_revisions":  {idColumn: "artifact_id"},
	"doc_updates":                 {idColumn: "artifact_id"},
	"document_block_versions":     {idColumn: "artifact_id"},
	"document_indexed_versions":   {idColumn: "artifact_id"},
	"document_search":             {idColumn: "artifact_id"},
	"reference_excerpt_freshness": {idColumn: "artifact_id"},
	"artifact_versions":           {idColumn: "artifact_id"},
	"search_term_queue":           {idColumn: "artifact_id"},
	"refs_grammar_owed":           {kindColumn: "kind", kind: "scope", idColumn: "id"},
	"search_items":                {kindColumn: "kind", kind: "document", idColumn: "id"},
	"graph_nodes":                 {kindColumn: "kind", kind: "artifact", idColumn: "id", byRefKey: true},
	"graph_tuples":                {kindColumn: "from_kind", kind: "artifact", idColumn: "from_id", byRefKey: true},
}

// wtobFxOfDocument reports whether image, a row of table, is the document's through the table's own
// owner columns: its id doc, or for a graph row its ref_key refKey.
func wtobFxOfDocument(table string, image map[string]any, doc, refKey string) bool {
	owner, ok := wtobFxDocumentOwners[table]
	want := doc
	if owner.byRefKey {
		want = refKey
	}
	return ok && want != "" && (owner.kindColumn == "" || image[owner.kindColumn] == owner.kind) && wtobFxText(image[owner.idColumn]) == want
}

// wtobFxDeletionMark holds an artifact_deletions row to the mark a delete or a restore writes: on a
// delete the document, the delete's time inside its window, the acting actor and a count of 1 or
// one more than the row's (api/artifact_removal.go:219-223 at B); on a restore the time and actor
// cleared and the count kept (:344).
func wtobFxDeletionMark(row r4TableRow, doc string, restore bool, actor any, window identifierTimeWindow) error {
	after, before := wtobFxImage(row, "after"), wtobFxImage(row, "before")
	op := wtobFxOperation(row)
	if after == nil || wtobFxText(after["artifact_id"]) != doc {
		return fmt.Errorf("B's artifact_deletions row does not mark the document")
	}
	count, _ := wtobFxInt(after["delete_count"])
	prior, _ := wtobFxInt(before["delete_count"])
	if restore {
		if op != "changed" || after["deleted_at"] != nil || after["deleted_by"] != nil || count != prior {
			return fmt.Errorf("B's restore did not clear its document's deletion mark and keep its count")
		}
		return nil
	}
	at, ok := wtobFxTime(after["deleted_at"])
	switch {
	case !ok || !window.contains(at):
		return fmt.Errorf("B's deletion mark's deleted_at is not inside the delete's window")
	case actor == nil || !jsonEqualExact(after["deleted_by"], actor):
		return fmt.Errorf("B's deletion mark's deleted_by is not the delete's actor")
	case op == "added" && count != 1, op == "changed" && (before["deleted_at"] != nil || count != prior+1), op != "added" && op != "changed":
		return fmt.Errorf("B's deletion mark's delete_count is not 1 or one more than its last")
	}
	return nil
}

// wtobFxDeletedOnW are the tables whose rows of the deleted document W's delete removes.
var wtobFxDeletedOnW = []string{
	"artifacts", "doc_updates", "document_block_versions", "document_indexed_versions", "document_search",
	"reference_excerpt_freshness", "refs_grammar_owed", "search_items", "search_term_queue", "artifact_versions",
}

// wtobWB14cAnswer takes out what a document delete both builds accept leaves different where B's
// delete marks the document: on W the document's rows its removal deletes or rewrites
// (api/artifact_removal.go:118,238 at W), on B the deletion mark it inserts in its own table and the
// question_document_revisions row the mark's trigger writes (api/artifact_removal.go:114-116,219-223
// at b91375c6). The mark's deleted_by is the actor of the artifact.removed event the delete appends
// to its document's owner (wtobFxDocumentEvent), whose issue B's closing artifacts row of the
// document names. Each build seeds a document of its own, so W's rows are bound to the document W's
// own request deleted. B's revision row is B's alone only where W's window added no
// question_document_revisions row of its document; otherwise the two builds' revision folds are
// compared row for row. A B whose window wrote no mark removed the document as W does
// (removeArtifact, api/artifact_removal.go:226,343 at afce0e52, a1356b078d), so nothing is taken out
// and both sides' deleted rows compare row for row.
func wtobWB14cAnswer(c *identifierWToBCase, out *identifierWToBRules) error {
	if !identifierWToBRoute(c, http.MethodDelete, "/api/v1/artifacts/{id}", "/api/v2/artifacts/{id}") || !wtobFxSucceeded(c.W) || !wtobFxSucceeded(c.B) {
		return nil
	}
	w, b, ok := wtobFxObserved(c)
	doc, _ := wtobFxParam(c.Request, "id")
	if !ok || doc == "" || len(b.Tables["artifact_deletions"]) == 0 {
		return nil
	}
	var wDoc string
	if c.W.Sent != nil {
		wDoc, _ = wtobFxParam(identifierWToBRequest{Pattern: c.W.Sent.Pattern, Path: c.W.Sent.Path}, "id")
	}
	refKey := ""
	for _, row := range w.Tables["artifacts"] {
		if before := wtobFxImage(row, "before"); wtobFxOperation(row) == "deleted" && wDoc != "" && wtobFxText(before["id"]) == wDoc {
			refKey = wtobFxText(before["ref_key"])
		}
	}
	for _, table := range slices.Sorted(maps.Keys(w.Tables)) {
		var taken []string
		for _, row := range w.Tables[table] {
			op, after, before := wtobFxOperation(row), wtobFxImage(row, "after"), wtobFxImage(row, "before")
			var of bool
			switch {
			case slices.Contains(wtobFxDeletedOnW, table):
				of = op == "deleted" && wtobFxOfDocument(table, before, wDoc, refKey)
			case table == "question_version_revisions":
				of = (op == "deleted" && wtobFxOfDocument(table, before, wDoc, refKey)) || (op == "added" && wtobFxOfDocument(table, after, wDoc, refKey))
			case table == "graph_nodes":
				of = op == "changed" && after["state"] == "gone" && wtobFxOfDocument(table, after, wDoc, refKey)
			case table == "graph_tuples":
				of = op == "added" && after["kind"] == "state" && after["to_kind"] == "value" && after["to_id"] == "gone" && wtobFxOfDocument(table, after, wDoc, refKey)
			case table == "search_coverage_counts":
				items, _ := wtobFxInt(after["items"])
				was, _ := wtobFxInt(before["items"])
				of = op == "changed" && after["kind"] == "document_version" && items == was-1
			}
			if of {
				taken = append(taken, row.Key)
			}
		}
		if table == "refs_grammar_owed" && len(taken) != 1 {
			// The delete forgets the document's one owed scope (refs.ForgetDocument,
			// refs/documents.go:47-56 at W); any other count stays a difference.
			continue
		}
		if len(taken) > 0 {
			out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-14c", Source: "a row W's delete removes", Side: 0, Table: table, Rows: taken})
		}
	}
	if rows, present := b.Tables["artifact_deletions"]; present {
		issue := ""
		if artifact, err := wtobAfterRow(c, "artifacts", "id", doc); err == nil {
			issue = wtobFxText(artifact["issue_key"])
		}
		var actor any
		for _, row := range wtobFxAdded(b, "events") {
			if after := wtobFxImage(row, "after"); after["type"] == "artifact.removed" && wtobFxDocumentEvent(after, doc, issue) {
				actor = after["actor"]
			}
		}
		var keys []string
		for _, row := range rows {
			if err := wtobFxDeletionMark(row, doc, false, actor, b.Window); err != nil {
				return err
			}
			keys = append(keys, row.Key)
		}
		take := identifierWToBTakeOut{Entry: "WB-14c", Source: "the document's deletion mark", Side: 1, Table: "artifact_deletions"}
		if _, wHas := w.Tables["artifact_deletions"]; wHas {
			take.Rows = keys
		} else {
			take.WholeTable = true
		}
		if take.WholeTable || len(keys) > 0 {
			out.TakeOuts = append(out.TakeOuts, take)
		}
	}
	wRevised := slices.ContainsFunc(wtobFxAdded(w, "question_document_revisions"), func(row r4TableRow) bool {
		return wDoc != "" && wtobFxText(wtobFxImage(row, "after")["artifact_id"]) == wDoc
	})
	var revisions []string
	for _, row := range wtobFxAdded(b, "question_document_revisions") {
		if !wRevised && wtobFxText(wtobFxImage(row, "after")["artifact_id"]) == doc {
			revisions = append(revisions, row.Key)
		}
	}
	if len(revisions) > 0 {
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-14c", Source: "the deletion mark's question_document_revisions row", Side: 1, Table: "question_document_revisions", Rows: revisions})
	}
	return nil
}

func wtobWB14cObservation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

func wtobFxWake(call map[string]any) bool {
	subject, _ := call["subject"].(string)
	return bus.IsLegionWakeSubject(subject)
}

// wtobFxWakeReport is the report a wake envelope carries as its payload text (wakeReport,
// envoy/cmd/listener/wake.go:174-181 at B).
func wtobFxWakeReport(env map[string]any) map[string]any {
	text, _ := env["payload"].(string)
	report, _ := decodeStrictJSON([]byte(text))
	out, _ := report.(map[string]any)
	return out
}

// wtobFxWakeRule permits a wake report's ids on B to be the keyed ones of its dedupe key
// (agentWakeID, keyedEventID, envoy/cmd/listener/wake.go:476,562 at B) where W's are a fresh draw:
// an agent wake keyed by its session and the dedupe key of the message's own notification on that
// session's agent subject in B's window, or a route's role wake keyed by a fresh id; and B's
// Nats-Msg-Id the key. Once each side's three ids hold its own form, they leave the comparison on
// both sides, in the decoded envelope and in its raw bytes: a W-to-B comparison binds no wake
// report's ids (bindKeyedWake), so a value of W's put in B's report would stand as an id B never
// drew, and the binder would refuse it. Every other member is compared as it is.
func wtobFxWakeRule(bCalls []map[string]any) func(left, right any) (any, any, bool, error) {
	messageKey := func(session, key string) bool {
		return slices.ContainsFunc(bCalls, func(call map[string]any) bool {
			subject, _ := call["subject"].(string)
			env := identifierPublishEnvelope(call)
			return strings.HasPrefix(subject, contracts.AgentTopicPrefix) &&
				(subject == contracts.LegacyAgentSubject(session) || strings.HasSuffix(subject, "."+session)) &&
				env["dedupe_key"] == key
		})
	}
	return func(left, right any) (any, any, bool, error) {
		l, _ := left.(map[string]any)
		r, _ := right.(map[string]any)
		if !wtobFxWake(l) || !wtobFxWake(r) {
			return left, right, false, nil
		}
		lEnv, rEnv := identifierPublishEnvelope(l), identifierPublishEnvelope(r)
		wEvent, _ := lEnv["event_id"].(string)
		if _, msgID := wtobFxHeader(l, "Nats-Msg-Id"); msgID || !identifierEnvelopeDraw(wEvent) || lEnv["source_event_id"] != wEvent || lEnv["dedupe_key"] != "legion.wake."+wEvent {
			return nil, nil, false, fmt.Errorf("W's wake report is not a fresh draw keyed by its own event id")
		}
		key, _ := rEnv["dedupe_key"].(string)
		report := wtobFxWakeReport(rEnv)
		switch session := wtobFxText(report["session"]); {
		case session != "" && strings.HasPrefix(key, "legion.wake.agent."+session+"."):
			if !messageKey(session, strings.TrimPrefix(key, "legion.wake.agent."+session+".")) {
				return nil, nil, false, fmt.Errorf("B's agent wake key names no message notification of its session in B's window")
			}
		case identifierEnvelopeDraw(strings.TrimPrefix(key, "legion.wake.")):
		default:
			return nil, nil, false, fmt.Errorf("B's wake report's dedupe key is neither an agent wake's nor a fresh id's")
		}
		if msgID, _ := wtobFxHeader(r, "Nats-Msg-Id"); rEnv["event_id"] != identifierKeyedEventID(key) || rEnv["source_event_id"] != rEnv["event_id"] || !slices.Equal(msgID, []string{key}) {
			return nil, nil, false, fmt.Errorf("B's wake report's ids or Nats-Msg-Id are not those of its dedupe key")
		}
		lData, lok := wtobFxOpenData(l["data"])
		rData, rok := wtobFxOpenData(r["data"])
		if !lok || !rok {
			return nil, nil, false, fmt.Errorf("a wake report holds no envelope")
		}
		for _, member := range []string{"event_id", "source_event_id", "dedupe_key"} {
			if err := lData.cut(member); err != nil {
				return nil, nil, false, err
			}
			if err := rData.cut(member); err != nil {
				return nil, nil, false, err
			}
		}
		lo := maps.Clone(l)
		lo["data"] = lData.value()
		o := maps.Clone(r)
		o["data"] = rData.value()
		headers, _ := r["headers"].(map[string]any)
		headers = maps.Clone(headers)
		delete(headers, "Nats-Msg-Id")
		o["headers"] = headers
		return lo, o, false, nil
	}
}

// wtobWB15Answer permits B's keyed wake reports and takes out W's extra stored reports of one
// message: the send route's and the durable's, or a re-send under the same key, which B's stream
// stores once under the report's one Nats-Msg-Id. A W report is extra only beside a B report of
// the same wake, but for a Retry of a delivery (wtobWB15DeliveryRetry), whose one copy on B is
// stored before the window.
func wtobWB15Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	if !slices.ContainsFunc(b.Calls["nats"], wtobFxWake) {
		if identifierWToBRoute(c, http.MethodPost, wtobWB15DeliveryRoutes...) {
			return wtobWB15DeliveryRetry(c, w, b, out)
		}
		return nil
	}
	if !slices.ContainsFunc(w.Calls["nats"], wtobFxWake) {
		return nil
	}
	out.Paths = append(out.Paths, wtobFxPath("WB-15", "effect:nats-calls[*]", wtobFxWakeRule(b.Calls["nats"])))
	wake := func(call map[string]any) string {
		report := wtobFxWakeReport(identifierPublishEnvelope(call))
		return wtobFxText(report["kind"]) + "\x00" + wtobFxText(report["session"]) + "\x00" + wtobFxText(report["role"]) + "\x00" + wtobFxText(report["topic"])
	}
	stored := map[string]int{}
	for _, call := range b.Calls["nats"] {
		if wtobFxWake(call) {
			stored[wake(call)]++
		}
	}
	var extra []int
	seen := map[string]int{}
	for i, call := range w.Calls["nats"] {
		if !wtobFxWake(call) {
			continue
		}
		key := wake(call)
		if seen[key]++; stored[key] > 0 && seen[key] > stored[key] {
			extra = append(extra, i)
		}
	}
	if len(extra) > 0 {
		out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-15", "W's extra stored wake report", 0, "nats", extra, w, "nats_stream_head"))
	}
	return nil
}

// wtobWB15DeliveryRoutes are the routes whose Retry of a delivery sends the delivery's message
// again under the key of its first send, so a target that has no entry owes the same agent wake
// at both sends (identifierSendOwesWake): W stores a fresh report at each, and B's stream keeps
// only the first under its one key (agentWakeID, envoy/cmd/listener/wake.go:561-563 at B).
var wtobWB15DeliveryRoutes = []string{"/api/v2/messages/{id}/deliveries", "/api/v2/comments/{id}/deliveries"}

// wtobWB15DeliveryRetry takes out the one agent wake report W stored in the window of a delivery's
// Retry, where B's window stored none, only where B's stream held, at the window's close, exactly
// one report on the shared wake subject under the key of that delivery's wake
// (wtobWB15DeliveryKey), at or below B's stream head at the window's opening: B's listener
// published it again in the window and the stream answered it a duplicate of the copy the first
// send stored. W's stream head counts one message fewer.
func wtobWB15DeliveryRetry(c *identifierWToBCase, w, b *identifierRequestEffectDelta, out *identifierWToBRules) error {
	var wakes []int
	for i, call := range w.Calls["nats"] {
		if wtobFxWake(call) {
			wakes = append(wakes, i)
		}
	}
	if len(wakes) == 0 {
		return nil
	}
	session, key, err := wtobWB15DeliveryKey(c, b)
	if err != nil {
		return err
	}
	if len(wakes) != 1 {
		return fmt.Errorf("W's window holds %d wake reports where B's holds none, want the delivery target's one", len(wakes))
	}
	if report := wtobFxWakeReport(identifierPublishEnvelope(w.Calls["nats"][wakes[0]])); report["kind"] != identifierAgentWakeKind || report["session"] != session {
		return fmt.Errorf("W's wake report is not the agent wake of the delivery's target")
	}
	var copies []identifierStoredWake
	for _, stored := range b.StoredWakes {
		if stored.Subject == bus.LegionWakeTopic && stored.MsgID == key {
			copies = append(copies, stored)
		}
	}
	if len(copies) != 1 {
		return fmt.Errorf("B's stream held %d wake reports under the delivery's wake key at the window's close, want the one its first send stored", len(copies))
	}
	if b.StreamHead < 0 || copies[0].Sequence > uint64(b.StreamHead) {
		return fmt.Errorf("B's wake report under the delivery's wake key is at stream sequence %d, past the stream head %d of the window's opening", copies[0].Sequence, b.StreamHead)
	}
	out.TakeOuts = append(out.TakeOuts, wtobFxTakeCalls("WB-15", "W's wake report of a delivery whose wake B's stream stored before the window", 0, "nats", wakes, w, "nats_stream_head"))
	return nil
}

// wtobWB15DeliveryKey is the target session of the delivery B's window added an attempt of, and
// the key B's listener stores that target's agent wake under, built from B's own rows and never
// from W's: legion.wake.agent.<session>.<the send's dedupe key> (agentWakeID,
// envoy/cmd/listener/wake.go:561-563 at B), the send's dedupe key being agent.<session>.<Dispatch's
// idempotency key> (contracts.AgentSendDedupeKey, envoy/internal/contracts/dedupe.go:20-22 at B).
// Dispatch keys a message's send by the message and the attempt's mode
// (api/message_delivery.go:959 at B), and a comment's by the comment, the mention's target and the
// mode the comment recorded on that mention, never the attempt's (model.CommentMentionIdempotencyKey,
// api/comment_delivery.go:1204 at B), which only the mention's comment_mentions row holds.
func wtobWB15DeliveryKey(c *identifierWToBCase, b *identifierRequestEffectDelta) (session, key string, err error) {
	table := "message_deliveries"
	if identifierWToBRoute(c, http.MethodPost, "/api/v2/comments/{id}/deliveries") {
		table = "comment_deliveries"
	}
	rows := wtobFxAdded(b, table)
	if len(rows) != 1 {
		return "", "", fmt.Errorf("B's window added %d %s rows, want the Retry's one attempt", len(rows), table)
	}
	attempt := wtobFxImage(rows[0], "after")
	session = wtobFxText(attempt["session_id"])
	var idempotency string
	switch table {
	case "message_deliveries":
		idempotency = wtobFxText(attempt["message_id"]) + ":" + wtobFxText(attempt["delivery"])
	default:
		comment, target := wtobFxText(attempt["comment_id"]), wtobFxText(attempt["target"])
		if target != "session:"+session {
			return "", "", fmt.Errorf("B's comment delivery attempt targets no session of its own row")
		}
		mentions, err := wtobAfterWhere(c, "comment_mentions", "comment_id", comment)
		if err != nil {
			return "", "", err
		}
		mentions = slices.DeleteFunc(mentions, func(row map[string]any) bool { return row["target"] != target })
		if len(mentions) != 1 {
			return "", "", fmt.Errorf("B's after snapshot holds %d comment_mentions rows of the delivery's mention, want one", len(mentions))
		}
		idempotency = comment + ":" + target + ":" + wtobFxText(mentions[0]["delivery"])
	}
	if session == "" || strings.HasPrefix(idempotency, ":") || strings.HasSuffix(idempotency, ":") {
		return "", "", fmt.Errorf("B's %s row names no session, no message or comment, or no mode", table)
	}
	return session, "legion.wake.agent." + session + ".agent." + session + "." + idempotency, nil
}

// identifierStoredWake is a wake report the notification stream held at a window's close on the
// shared wake subject under the agent wake key of a target a send of the window owed its wake: its
// stream sequence, subject and Nats-Msg-Id.
type identifierStoredWake struct {
	Sequence uint64 `json:"sequence"`
	Subject  string `json:"subject"`
	MsgID    string `json:"msg_id"`
}

// identifierAgentWakeKind is the kind an agent wake report's payload names: each build names so its
// report of a message sent to a session that has no record (wakeKindAgent,
// envoy/cmd/listener/wake.go:37 at W 6cece6d2, :44 at B da72fb0f).
const identifierAgentWakeKind = "agent_message"

// identifierWakePublish is a wake report publish the stack's listener sent through its NATS proxy:
// the subject, the Nats-Msg-Id, the report's kind and session, and the stream's reply, which
// either stored it (Seq), named it a duplicate of a copy already stored under its Nats-Msg-Id
// (Duplicate) or refused it (Error).
type identifierWakePublish struct {
	Subject   string `json:"subject"`
	MsgID     string `json:"msg_id,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Session   string `json:"session,omitempty"`
	Replied   bool   `json:"replied"`
	Stream    string `json:"stream,omitempty"`
	Seq       uint64 `json:"seq,omitempty"`
	Duplicate bool   `json:"duplicate,omitempty"`
	Error     string `json:"error,omitempty"`
}

// acked reports whether the stream's reply acknowledged the publish, as stored or as a duplicate.
func (p identifierWakePublish) acked() bool { return p.Replied && p.Error == "" && p.Seq > 0 }

// identifierSendOwesWake reports whether the listener's answer to one of Dispatch's sends (POST
// /v1/messages/send) owes the target's agent wake. Both builds owe it for a target with no entry
// within the gone horizon that no Legion daemon took (cmd/listener/api.go:1142-1194 at W 6cece6d2,
// :1222-1275 at B), and answer such a send in one of two shapes: the 404 "no live session" where no
// known-session record stands (contracts.NoLiveSession; :1194 at W, :1273 at B), and otherwise the
// 200 that stores the message, with state stopped and recipient_state gone (:1236,1265 at W,
// :1316,1362 at B). A send handed to a Legion daemon is a 200 with no state (handedOffSendResponse,
// cmd/listener/legion_handoff.go:270 at W, :277 at B), and owes none here. A 200 or 404 whose body
// reads as neither listener shape is an error; any other status owes none.
func identifierSendOwesWake(status int, answer []byte) (bool, error) {
	switch status {
	case http.StatusNotFound:
		var refusal struct {
			Error *string `json:"error"`
		}
		if json.Unmarshal(answer, &refusal) != nil || refusal.Error == nil {
			return false, errors.New("the listener answered a send 404 with no refusal")
		}
		return strings.HasPrefix(*refusal.Error, contracts.NoLiveSession+" "), nil
	case http.StatusOK:
		var sent struct {
			State          *string `json:"state"`
			RecipientState string  `json:"recipient_state"`
		}
		if json.Unmarshal(answer, &sent) != nil || sent.State == nil {
			return false, errors.New("the listener answered a send 200 with no state")
		}
		return *sent.State == "stopped" && sent.RecipientState == "gone", nil
	}
	return false, nil
}

// identifierTargetStep is what a case does to its delivery target's listener registration before
// its window (identifierDeliveryTargetStep).
type identifierTargetStep int

const (
	// identifierTargetUntouched leaves the registration as the case's seeds made it.
	identifierTargetUntouched identifierTargetStep = iota
	// identifierTargetRegistered registers the target again right before the window, so it reads
	// live and its send owes no wake.
	identifierTargetRegistered
	// identifierTargetLapsed has the listener reap the target before the case's seeds, so the
	// seeded send and the window's send each owe its agent wake.
	identifierTargetLapsed
)

// identifierDeliveryTargetStep is the step a case of route method pattern takes on its delivery
// target. The fixture registers that target once per stack, and the listener holds it only for its
// gone horizon (an hour) after, so without a step of its own a delivery's send would owe a wake by
// how long the stack had run. A v1 delivery case registers the target again, so its send owes none,
// and a v2 delivery case lapses it, so its send owes the wake WB-15's delivery take-out reads
// (wtobWB15DeliveryRetry): the states the list's W-to-B entries hold for those routes.
func identifierDeliveryTargetStep(method, pattern string) identifierTargetStep {
	if method != http.MethodPost {
		return identifierTargetUntouched
	}
	switch {
	case pattern == "/api/v1/messages/{id}/deliveries", pattern == "/api/v1/comments/{id}/deliveries":
		return identifierTargetRegistered
	case slices.Contains(wtobWB15DeliveryRoutes, pattern):
		return identifierTargetLapsed
	}
	return identifierTargetUntouched
}

func wtobWB15Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

// wtobFxStamped is a member B's issues (and for rank_revision its projects) carry that W's lack,
// with the values the entry permits: value judges the member's value where event is the events
// row or the envelope's event that carries it, nil for an object of an answer, and judge, where
// set, takes its place, given the event or the object that carries the member, the other nil, and
// names what fails. holder names the side whose copy carries the member in a failure, B where it
// is empty: a member only W's copy carries is judged on the two sides swapped (wtobFxSwapped).
type wtobFxStamped struct {
	entry, member, want, holder string
	value                       func(event map[string]any, v any) bool
	judge                       func(event, object map[string]any, v any) error
	object                      func(obj map[string]any) bool
	event                       func(kind string) bool
}

var (
	wtobFxNeeds = wtobFxStamped{
		entry: "WB-16", member: "needs", want: "[]",
		value:  func(_ map[string]any, v any) bool { a, ok := v.([]any); return ok && len(a) == 0 },
		object: func(obj map[string]any) bool { _, issue := obj["blocked_by"]; return issue },
		event:  func(kind string) bool { return strings.HasPrefix(kind, "issue.") },
	}
	wtobFxRankRevision = wtobFxStamped{
		entry: "WB-17", member: "rank_revision", want: "0, or 1 bound to the project's revision row",
		value:  func(_ map[string]any, v any) bool { n, ok := wtobFxInt(v); return ok && n == 0 },
		object: func(obj map[string]any) bool { _, keyed := obj["key"]; return keyed },
		event: func(kind string) bool {
			return strings.HasPrefix(kind, "issue.") || strings.HasPrefix(kind, "project.")
		},
	}
	// wtobFxIssuePlaces are where an answer holds issue and project objects: a write's own object,
	// a status change's issue and changed issues, and the rows of a list and of a bare array.
	wtobFxIssuePlaces = []string{"$", "$.issue", "$.changed[*].issue", "$.items[*]", "$[*]"}
	// wtobFxStoredIssues are the rows a keyed status change stores its answer's issue in: the key's
	// recovery point (markStatusChangeFinished, api/status_change_recovery.go:164,168-171 at B) and
	// its step's entry (queueStatusChangeStep, :200,223).
	wtobFxStoredIssues = []struct{ table, place string }{
		{"request_keys", "$.recovery.issue"},
		{"request_key_steps", "$.entry.issue"},
	}
)

func (s wtobFxStamped) invalid(v any) error {
	holder := s.holder
	if holder == "" {
		holder = "B"
	}
	return fmt.Errorf("%s's %s is %v, where the entry permits only %s", holder, s.member, v, s.want)
}

func (s wtobFxStamped) check(event, object map[string]any, v any) error {
	if s.judge != nil {
		return s.judge(event, object, v)
	}
	if !s.value(event, v) {
		return s.invalid(v)
	}
	return nil
}

// cutObject is a rule at an object that B's copy carries the member on and W's lacks.
func (s wtobFxStamped) cutObject(left, right any) (any, any, bool, error) {
	l, lok := left.(map[string]any)
	r, rok := right.(map[string]any)
	if !lok || !rok {
		return left, right, false, nil
	}
	v, has := r[s.member]
	if _, wHas := l[s.member]; !has || wHas || !s.object(r) {
		return left, right, false, nil
	}
	if err := s.check(nil, r, v); err != nil {
		return nil, nil, false, err
	}
	o := maps.Clone(r)
	delete(o, s.member)
	return left, o, false, nil
}

// cutEvent is a rule at an events row (its image, or an R4 snapshot row's columns), whose payload
// B's broker stamps on the event types the entry names.
func (s wtobFxStamped) cutEvent(left, right any) (any, any, bool, error) {
	l, _ := left.(map[string]any)
	r, _ := right.(map[string]any)
	lp, _ := l["payload"].(map[string]any)
	rp, _ := r["payload"].(map[string]any)
	v, has := rp[s.member]
	if _, wHas := lp[s.member]; lp == nil || !has || wHas || !s.event(wtobFxText(r["type"])) {
		return left, right, false, nil
	}
	if err := s.check(r, nil, v); err != nil {
		return nil, nil, false, err
	}
	o, payload := maps.Clone(r), maps.Clone(rp)
	delete(payload, s.member)
	o["payload"] = payload
	return left, o, false, nil
}

// cutEnvelope is a rule at a notification's data, whose envelope's payload text is the event.
func (s wtobFxStamped) cutEnvelope(left, right any) (any, any, bool, error) {
	lData, lok := wtobFxOpenData(left)
	rData, rok := wtobFxOpenData(right)
	if !lok || !rok {
		return left, right, false, nil
	}
	lEvent, _, lok := lData.event()
	rEvent, rText, rok := rData.event()
	if !lok || !rok {
		return left, right, false, nil
	}
	lp, _ := lEvent["payload"].(map[string]any)
	rp, _ := rEvent["payload"].(map[string]any)
	v, has := rp[s.member]
	if _, wHas := lp[s.member]; !has || wHas || !s.event(wtobFxText(rEvent["type"])) {
		return left, right, false, nil
	}
	if err := s.check(rEvent, nil, v); err != nil {
		return nil, nil, false, err
	}
	text, _, err := identifierCutMember(rText, "$.payload."+s.member)
	if err == nil {
		err = rData.set("payload", string(text))
	}
	if err != nil {
		return nil, nil, false, err
	}
	return left, rData.value(), false, nil
}

// cutStored is a rule at a stored answer, {raw, json}: the member goes from each issue or project
// object of B's answer whose counterpart in W's lacks it, from the JSON and from the raw bytes.
func (s wtobFxStamped) cutStored(left, right any) (any, any, bool, error) {
	l, _ := left.(map[string]any)
	r, _ := right.(map[string]any)
	rRaw, isRaw := identifierEffectBytes(r["raw"])
	if l == nil || !isRaw {
		return left, right, false, nil
	}
	o, _ := wtobFxClone(r).(map[string]any)
	raw := slices.Clone(rRaw)
	cut := false
	for _, pattern := range wtobFxIssuePlaces {
		lObjects := wtobFxObjectsAt(l["json"], pattern)
		objects := wtobFxObjectsAt(o["json"], pattern)
		for _, path := range slices.Sorted(maps.Keys(objects)) {
			obj := objects[path]
			v, has := obj[s.member]
			lObj, paired := lObjects[path]
			if _, wHas := lObj[s.member]; !has || !paired || wHas || !s.object(obj) {
				continue
			}
			if err := s.check(nil, obj, v); err != nil {
				return nil, nil, false, err
			}
			var err error
			if raw, _, err = identifierCutMember(raw, path+"."+s.member); err != nil {
				return nil, nil, false, err
			}
			delete(obj, s.member)
			cut = true
		}
	}
	if !cut {
		return left, right, false, nil
	}
	o["raw"] = identifierRawJSONBytes(raw)
	return left, o, false, nil
}

// differsAt reports whether some object of b at pattern carries the member where the object of w
// at the same path lacks it.
func (s wtobFxStamped) differsAt(w, b any, pattern string) bool {
	wObjects := wtobFxObjectsAt(w, pattern)
	for path, obj := range wtobFxObjectsAt(b, pattern) {
		wObj, paired := wObjects[path]
		_, has := obj[s.member]
		_, wHas := wObj[s.member]
		if has && paired && !wHas && s.object(obj) {
			return true
		}
	}
	return false
}

// answer gives the member's rule at every surface of c where B carries it and W does not: the
// answer and its paired GET, stored answers, events rows and the outbox envelope's payload copy.
func (s wtobFxStamped) answer(c *identifierWToBCase, out *identifierWToBRules) error {
	pairs := [][2]identifierObservedAnswer{{c.W, c.B}}
	if c.W.PairedGET != nil && c.B.PairedGET != nil {
		pairs = append(pairs, [2]identifierObservedAnswer{*c.W.PairedGET, *c.B.PairedGET})
	}
	for _, pattern := range wtobFxIssuePlaces {
		if slices.ContainsFunc(pairs, func(p [2]identifierObservedAnswer) bool {
			return s.differsAt(identifierDecodedBody(p[0]), identifierDecodedBody(p[1]), pattern)
		}) {
			out.Paths = append(out.Paths, wtobFxPath(s.entry, pattern, s.cutObject))
		}
	}
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	stored := func(d *identifierRequestEffectDelta) []any {
		var answers []any
		for _, row := range wtobFxAdded(d, "request_keys") {
			response, _ := wtobFxImage(row, "after")["response"].(map[string]any)
			if response["json"] != nil {
				answers = append(answers, response["json"])
			}
		}
		return answers
	}
	if wStored := stored(w); len(wStored) > 0 && slices.ContainsFunc(stored(b), func(answer any) bool {
		return slices.ContainsFunc(wtobFxIssuePlaces, func(pattern string) bool { return s.differsAt(wStored[0], answer, pattern) })
	}) {
		out.Paths = append(out.Paths, wtobFxPath(s.entry, "table:request_keys[*].after.response", s.cutStored))
	}
	for _, row := range wtobFxStoredIssues {
		wRows := wtobFxAdded(w, row.table)
		if slices.ContainsFunc(wtobFxAdded(b, row.table), func(bRow r4TableRow) bool {
			return slices.ContainsFunc(wRows, func(wRow r4TableRow) bool {
				return s.differsAt(wtobFxImage(wRow, "after"), wtobFxImage(bRow, "after"), row.place)
			})
		}) {
			out.Paths = append(out.Paths, wtobFxPath(s.entry, "table:"+row.table+"[*].after"+strings.TrimPrefix(row.place, "$"), s.cutObject))
		}
	}
	eventTypes := func(d *identifierRequestEffectDelta, stamped bool) map[string]bool {
		types := map[string]bool{}
		for _, row := range wtobFxAdded(d, "events") {
			after := wtobFxImage(row, "after")
			payload, _ := after["payload"].(map[string]any)
			if _, has := payload[s.member]; (!stamped || has) && s.event(wtobFxText(after["type"])) {
				types[wtobFxText(after["type"])] = true
			}
		}
		return types
	}
	wTypes := eventTypes(w, false)
	for kind := range eventTypes(b, true) {
		if wTypes[kind] {
			out.Paths = append(out.Paths, wtobFxPath(s.entry, "table:events[*].after", s.cutEvent))
			break
		}
	}
	envelopeTypes := func(d *identifierRequestEffectDelta, stamped bool) map[string]bool {
		types := map[string]bool{}
		for _, call := range d.Calls["nats"] {
			event := wtobFxEnvelopeEventOf(call)
			payload, _ := event["payload"].(map[string]any)
			if _, has := payload[s.member]; event != nil && (!stamped || has) && s.event(wtobFxText(event["type"])) {
				types[wtobFxText(event["type"])] = true
			}
		}
		return types
	}
	wEnvelopes := envelopeTypes(w, false)
	for kind := range envelopeTypes(b, true) {
		if wEnvelopes[kind] {
			out.Paths = append(out.Paths, wtobFxPath(s.entry, "effect:nats-calls[*].data", s.cutEnvelope))
			break
		}
	}
	return nil
}

// observation gives the member's rule at an R4 observation's own events rows.
func (s wtobFxStamped) observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	if len(c.W.Tables["events"]) == 0 || !slices.ContainsFunc(c.B.Tables["events"], func(row r4TableRow) bool {
		payload, _ := row.Columns["payload"].(map[string]any)
		_, has := payload[s.member]
		return has
	}) {
		return nil
	}
	out.Paths = append(out.Paths, wtobFxPath(s.entry, "table:events[*]", s.cutEvent))
	return nil
}

// wtobWB16Answer permits B's needs, beside blocked_by on every issue (model/model.go:1025,1146 at
// B), at each surface the entry lists, among them the issue a keyed status change stores in its
// recovery point and its step's entry (wtobFxStoredIssues); a value other than [] fails.
func wtobWB16Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	return wtobFxNeeds.answer(c, out)
}

func wtobWB16Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	return wtobFxNeeds.observation(c, out)
}

// wtobWB17Answer permits B's rank_revision on issues and projects (model/model.go:574,1066,1173
// at B), in the payload of issue.* and project.* events its broker stamps (events/broker.go:253-261
// at B), in each issue or project object of an answer and in the issue a keyed status change
// stores (wtobFxStoredIssues): 0, or 1 bound to the project's delivery_rank_project_revisions row
// (wtobFxRankRevisionJudge). Any other value fails.
func wtobWB17Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, _ := wtobFxObserved(c)
	s := wtobFxRankRevision
	s.judge = wtobFxRankRevisionJudge(wtobFxRankSideOf(c.RightAfter, b), wtobFxRankSideOf(c.LeftAfter, w), false)
	return s.answer(c, out)
}

// wtobWB17Observation permits the same values at an R4 observation's own events rows.
func wtobWB17Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	s := wtobFxRankRevision
	s.judge = wtobFxRankRevisionJudge(wtobFxRankSideOf(c.RightAfter, wtobFxWindowDeltas(c.B)...),
		wtobFxRankSideOf(c.LeftAfter, wtobFxWindowDeltas(c.W)...), true)
	return s.observation(c, out)
}

// wtobFxRankRevisionJudge judges B's rank_revision on an event or on an object of an answer by b's
// and w's rows: 0 anywhere, and 1 only on a project's own serialization, bound to its project's
// delivery_rank_project_revisions row.
//   - On the project's project.created, and on the object of a project the window created, the
//     window must have added the row at revision 1; on an R4 observation's own events row (own),
//     the rows after its windows must hold the row at revision 1.
//   - Anywhere else, the rows after the window must hold the row at revision 1, the window must not
//     have written it, and B's project must have W's last_seq before the window: B's delivery rank
//     cutover appends one project.updated to every project it finds (api/delivery_rank_cutover.go:
//     97-102,166 at B), so a project B created before its cutover has one event more than W's.
//     The fixture creates its projects after the cutover (ensureSeedProject,
//     r4PreparedAwaitRankCutover), and this check holds each case to that.
func wtobFxRankRevisionJudge(b, w wtobFxRankSide, own bool) func(event, object map[string]any, v any) error {
	return func(event, object map[string]any, v any) error {
		n, ok := wtobFxInt(v)
		switch {
		case ok && n == 0:
			return nil
		case !ok || n != 1:
			return wtobFxRankRevision.invalid(v)
		}
		kind := "project object of an answer"
		if event != nil {
			kind = wtobFxText(event["type"])
			if !strings.HasPrefix(kind, "project.") {
				return fmt.Errorf("B's rank_revision is 1 on a %s, where the entry permits 1 only on a project's own serialization", kind)
			}
		} else if _, project := object["gated_steps"]; !project {
			return fmt.Errorf("B's rank_revision is 1 on an object of an answer that is no project")
		}
		project := wtobFxProjectOf(event, object)
		standing, hasRow := b.standing[project]
		if kind == "project.created" || event == nil && b.created[project] {
			added, wasAdded := b.added[project]
			switch {
			case own && !hasRow:
				return fmt.Errorf("B's rank_revision is 1 on a %s whose project has no revision row after the case's windows", kind)
			case own && standing != 1:
				return fmt.Errorf("B's rank_revision is 1 on a %s whose project's revision row is at %d after the case's windows", kind, standing)
			case own:
				return nil
			case !wasAdded:
				return fmt.Errorf("B's rank_revision is 1 on the %s of a project whose revision row the window did not add", kind)
			case added != 1:
				return fmt.Errorf("B's rank_revision is 1 on the %s of a project whose revision row the window added at %d", kind, added)
			}
			return nil
		}
		bSeq, bKnown := b.lastSeq[project]
		wSeq, wKnown := w.lastSeq[project]
		switch {
		case b.written[project]:
			return fmt.Errorf("B's rank_revision is 1 on a %s of a project whose revision row the window wrote", kind)
		case !hasRow:
			return fmt.Errorf("B's rank_revision is 1 on a %s of a project with no revision row", kind)
		case standing != 1:
			return fmt.Errorf("B's rank_revision is 1 on a %s of a project whose revision row is at %d", kind, standing)
		case !bKnown || !wKnown:
			return fmt.Errorf("B's rank_revision is 1 on a %s of a project whose last_seq the rows do not give on both sides, so nothing shows B created it after its cutover", kind)
		case bSeq != wSeq:
			return fmt.Errorf("B's rank_revision is 1 on a %s of a project whose last_seq before the window is %d on B and %d on W: B's cutover appended its project.updated, so B created the project before the cutover", kind, bSeq, wSeq)
		}
		return nil
	}
}

var wtobFxBOnlyTables = []string{"text_tree_builds", "comment_list_marks", "issue_task_progress_rules", "meaning_vectors_owner_repairs",
	"server_process_rank_lock_order", "artifact_version_counts"}

// wtobFxImages is each image of each row of table: before and after of a request-effect row, or an
// R4 snapshot row's columns.
func wtobFxImages(tables map[string][]r4TableRow, table string) []map[string]any {
	var out []map[string]any
	for _, row := range tables[table] {
		if _, delta := row.Columns["operation"]; !delta {
			out = append(out, row.Columns)
			continue
		}
		for _, name := range []string{"before", "after"} {
			if image := wtobFxImage(row, name); image != nil {
				out = append(out, image)
			}
		}
	}
	return out
}

// wtobFxBOnlyFacts is what WB-18's rows bind to on B's side: its own build, its window and its
// tables, each side's rows after the window (identifierWToBCase.LeftAfter and RightAfter), nil
// where a side kept none, where the window is a write W refused and B accepted, WB-11b's walk of
// it with the write's own transactions read (refused), nil otherwise, and where each side's own
// request names its document (wtobFxRequestDocument), B's document's W counterpart (requested).
type wtobFxBOnlyFacts struct {
	own           string
	window        identifierTimeWindow
	tables        map[string][]r4TableRow
	wAfter, after map[string]identifierSnapshotTable
	refused       *wtobFxRefusedWrite
	requested     map[string]string
}

// wtobFxBOnly takes out each table of WB-18 that B holds and W's schema lacks, every row held to
// the writer the entry names for it.
func wtobFxBOnly(wTables map[string][]r4TableRow, facts wtobFxBOnlyFacts, out *identifierWToBRules) error {
	for _, table := range wtobFxBOnlyTables {
		rows, present := facts.tables[table]
		if _, wHas := wTables[table]; !present || wHas {
			continue
		}
		var err error
		switch table {
		case "text_tree_builds":
			err = wtobFxTextTreeBuilds(rows, facts)
		case "comment_list_marks":
			err = wtobFxCommentListMarks(rows, facts.tables)
		case "issue_task_progress_rules":
			err = wtobFxTaskProgressRules(rows, facts.tables)
		case "meaning_vectors_owner_repairs":
			err = wtobFxOwnerRepairs(rows, facts)
		case "server_process_rank_lock_order":
			err = wtobFxRankLockOrders(rows, facts.tables)
		case "artifact_version_counts":
			err = wtobFxArtifactVersionCounts(rows, facts, wTables)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-18", Source: "table W's schema lacks", Side: 1, Table: table, WholeTable: true})
	}
	return nil
}

// wtobFxRankLockOrder is the rank lock order census 21 recorded on each B process's row: the
// entry's value, never read from B's source, so another order needs its own entry.
const wtobFxRankLockOrder = 1

// wtobFxRankLockOrders holds each row to the registration that writes it, in the statement that
// inserts the server_processes row (processes/processes.go:577-579 at B), or the removal that
// deletes it (:811,:845): a row added with the launched process's registry row inserted in the
// window, a row deleted with the stopped process's registry row deleted, each naming an instance
// whose server_process_keyword_spec_vectors row, which every build's registration writes and
// removal deletes, the window added or deleted the same way, and each holding exactly instance and
// rank_lock_order 1.
func wtobFxRankLockOrders(rows []r4TableRow, tables map[string][]r4TableRow) error {
	changed := map[string]bool{}
	for _, row := range tables[identifierProcessChangesTable] {
		changed[row.Key] = true
	}
	registry := map[string]string{
		"added":   "server_processes registry: the launched process's row inserted",
		"deleted": "server_processes registry: the stopped process's row deleted",
	}
	for _, row := range rows {
		op := wtobFxOperation(row)
		image := wtobFxRowImage(row)
		order, _ := wtobFxInt(image["rank_lock_order"])
		instance := wtobFxText(image["instance"])
		switch {
		case registry[op] == "":
			return fmt.Errorf("a row was %s, where registration adds it and removal deletes it", op)
		case len(image) != 2 || order != wtobFxRankLockOrder:
			return fmt.Errorf("a row is not exactly instance and rank_lock_order %d", wtobFxRankLockOrder)
		case !changed[registry[op]]:
			return fmt.Errorf("a row was %s in a window whose registry changes hold no %q", op, registry[op])
		case !slices.ContainsFunc(tables["server_process_keyword_spec_vectors"], func(process r4TableRow) bool {
			return wtobFxOperation(process) == op && wtobFxText(wtobFxRowImage(process)["instance"]) == instance
		}):
			return fmt.Errorf("a row's instance has no server_process_keyword_spec_vectors row %s in the same window", op)
		}
	}
	return nil
}

// wtobFxArtifactVersionCounts holds each row to the artifact_versions insert trigger that keeps it
// (store/migrations/20261203071001_artifact_versions_version_count_triggers.up.sql:27 at B):
//   - a row added for a document the window created, whose version_count is the number of that
//     document's artifact_versions rows the window added;
//   - a row changed for a document the window added versions to, with version_count alone moved,
//     by exactly those versions, to the number of the document's versions in B's rows after the
//     window, where W's window added as many versions to W's document of the same issue and slug,
//     or, where B's rows after the window do not hold the document, to the document W's own request
//     names where B's own request names B's (facts.requested); or, where the window is a
//     write W refused and B accepted, by the versions that write's own transaction added
//     (wtobFxRefusedWriteCount);
//   - a row deleted with its document, whose artifacts row the same window deleted
//     (artifact_version_counts.artifact_id references artifacts on delete cascade,
//     store/migrations/20261203071000_artifact_version_counts.up.sql:56 at B), with its last
//     version_count the number of the document's artifact_versions rows the window deleted, and
//     none of them left in B's rows after the window.
//
// A count of any other document, another column, or any other deleted count is a gap.
func wtobFxArtifactVersionCounts(rows []r4TableRow, facts wtobFxBOnlyFacts, wTables map[string][]r4TableRow) error {
	created := map[string]bool{}
	for _, row := range facts.tables["artifacts"] {
		if wtobFxOperation(row) == "added" {
			created[wtobFxText(wtobFxImage(row, "after")["id"])] = true
		}
	}
	added := func(tables map[string][]r4TableRow) map[string]int64 {
		out := map[string]int64{}
		for _, row := range tables["artifact_versions"] {
			if wtobFxOperation(row) == "added" {
				out[wtobFxText(wtobFxImage(row, "after")["artifact_id"])]++
			}
		}
		return out
	}
	versions, wVersions := added(facts.tables), added(wTables)
	deletedDocuments, deletedVersions := map[string]bool{}, map[string]int64{}
	for _, row := range facts.tables["artifacts"] {
		if wtobFxOperation(row) == "deleted" {
			deletedDocuments[wtobFxText(wtobFxImage(row, "before")["id"])] = true
		}
	}
	for _, row := range facts.tables["artifact_versions"] {
		if wtobFxOperation(row) == "deleted" {
			deletedVersions[wtobFxText(wtobFxImage(row, "before")["artifact_id"])]++
		}
	}
	stored := map[string]int64{}
	for _, row := range facts.after["artifact_versions"].Rows {
		stored[wtobFxSnapshotText(row, "artifact_id")]++
	}
	places, wDocuments := wtobFxDocumentPlaces(facts.after), map[string]string{}
	for id, place := range wtobFxDocumentPlaces(facts.wAfter) {
		wDocuments[place] = id
	}
	for _, row := range rows {
		after := wtobFxImage(row, "after")
		artifact := wtobFxText(after["artifact_id"])
		count, _ := wtobFxInt(after["version_count"])
		switch op := wtobFxOperation(row); op {
		case "added":
			switch {
			case len(after) != 2:
				return fmt.Errorf("a row is not one the window added with artifact_id and version_count alone")
			case !created[artifact]:
				return fmt.Errorf("a count names a document the window did not create")
			case count != versions[artifact]:
				return fmt.Errorf("a count of %d is not the %d versions the window added to its document", count, versions[artifact])
			}
		case "changed":
			before := wtobFxImage(row, "before")
			prior, _ := wtobFxInt(before["version_count"])
			if len(after) != 2 || len(before) != 2 || wtobFxText(before["artifact_id"]) != artifact {
				return fmt.Errorf("a changed count changes a column other than version_count")
			}
			if facts.refused != nil {
				if err := wtobFxRefusedWriteCount(row, artifact, prior, count, facts, stored, wVersions); err != nil {
					return err
				}
				continue
			}
			place, placed := places[artifact]
			wDocument, paired := wDocuments[place]
			if requested, named := facts.requested[artifact]; !placed && named {
				wDocument, placed, paired = requested, true, true
			}
			switch {
			case versions[artifact] == 0:
				return fmt.Errorf("a count changed in a window that added no version to its document")
			case count != prior+versions[artifact]:
				return fmt.Errorf("a count moved from %d to %d, where the window added %d versions to its document", prior, count, versions[artifact])
			case facts.after["artifact_versions"].Rows == nil:
				return fmt.Errorf("B's rows after the window hold no artifact_versions, so nothing shows a count is its document's")
			case count != stored[artifact]:
				return fmt.Errorf("a count of %d is not the %d versions of its document in B's rows after the window", count, stored[artifact])
			case !placed || !paired:
				return fmt.Errorf("a count's document has no document of the same issue and slug in W's rows after the window")
			case wVersions[wDocument] != versions[artifact]:
				return fmt.Errorf("W's window added %d versions to the document, where B's added %d", wVersions[wDocument], versions[artifact])
			}
		case "deleted":
			before := wtobFxImage(row, "before")
			document := wtobFxText(before["artifact_id"])
			prior, _ := wtobFxInt(before["version_count"])
			switch {
			case len(before) != 2:
				return fmt.Errorf("a deleted count's last image holds more than artifact_id and version_count")
			case !deletedDocuments[document]:
				return fmt.Errorf("a deleted count whose document's artifacts row the window did not delete")
			case prior != deletedVersions[document]:
				return fmt.Errorf("a deleted count of %d is not the %d versions of its document the window deleted", prior, deletedVersions[document])
			case stored[document] != 0:
				return fmt.Errorf("B's rows after the window still hold %d versions of a deleted count's document", stored[document])
			}
		default:
			return fmt.Errorf("a row was %s, where the entry permits a count added for a created document, moved by the versions the window added, or deleted with its document", op)
		}
	}
	return nil
}

// wtobFxRefusedWriteCount holds a count that a write W refused and B accepted changed
// (facts.refused, WB-11b) to that write: the change is in the write's own transaction
// (wtobFxRefusedWrite.ownTransactions), as the insert trigger that moves it runs in the statement
// that adds the version; the count moved by exactly the versions of its document that transaction
// added, to the number of the document's versions in B's rows after the window; and W's window,
// which holds nothing of a write W refused, added no version.
func wtobFxRefusedWriteCount(row r4TableRow, artifact string, prior, count int64, facts wtobFxBOnlyFacts, stored, wVersions map[string]int64) error {
	r := facts.refused
	own := int64(len(r.ownVersions(artifact)))
	var wAdded int64
	for _, n := range wVersions {
		wAdded += n
	}
	switch {
	case wAdded > 0:
		return fmt.Errorf("W's window added %d versions, where a write W refused adds none", wAdded)
	case !r.xids[r.xmin("artifact_version_counts", row.Key)]:
		return fmt.Errorf("a count's change is not in the transaction of the write W refused and B accepted")
	case own == 0:
		return fmt.Errorf("a count changed in a window whose write added no version to its document")
	case count != prior+own:
		return fmt.Errorf("a count moved from %d to %d, where the write added %d versions to its document", prior, count, own)
	case facts.after["artifact_versions"].Rows == nil:
		return fmt.Errorf("B's rows after the window hold no artifact_versions, so nothing shows a count is its document's")
	case count != stored[artifact]:
		return fmt.Errorf("a count of %d is not the %d versions of its document in B's rows after the window", count, stored[artifact])
	}
	return nil
}

// wtobFxSnapshotText is column of a snapshot row as text, "" where it holds no JSON string.
func wtobFxSnapshotText(row map[string]json.RawMessage, column string) string {
	var text string
	if json.Unmarshal(row[column], &text) != nil {
		return ""
	}
	return text
}

// wtobFxDocumentPlaces is, by document id, the issue and slug of each document in rows after a
// window, which pair a document of one side with the other side's.
func wtobFxDocumentPlaces(after map[string]identifierSnapshotTable) map[string]string {
	out := map[string]string{}
	for _, row := range after["artifacts"].Rows {
		out[wtobFxSnapshotText(row, "id")] = wtobFxSnapshotText(row, "issue_key") + "/" + wtobFxSnapshotText(row, "slug")
	}
	return out
}

// wtobFxTextTreeBuilds holds each row to one of its two writers: RecordBuild, B's own build commit
// at version 10 started inside the window (texttreefill/texttreefill.go:311-315 at B), or
// recordUnknownBuilds, a commit B's window announced or ran a process of, with no version
// (:316,337-347).
func wtobFxTextTreeBuilds(rows []r4TableRow, facts wtobFxBOnlyFacts) error {
	announced := map[string]bool{}
	for _, table := range []string{"server_build_announcements", "server_processes"} {
		for _, image := range wtobFxImages(facts.tables, table) {
			if commit := wtobFxText(image["commit"]); commit != "" {
				announced[commit] = true
			}
		}
	}
	for _, row := range rows {
		image := wtobFxRowImage(row)
		commit := wtobFxText(image["build_commit"])
		started, startedOK := wtobFxTime(image["last_started"])
		switch version, versioned := wtobFxInt(image["version"]); {
		case image["version"] == nil:
			if commit == facts.own || !announced[commit] {
				return fmt.Errorf("a row with no version names a commit B's window did not announce")
			}
		case !versioned || version != 10:
			return fmt.Errorf("a row's version is not 10")
		case commit == "" || commit != facts.own:
			return fmt.Errorf("a versioned row names a commit other than B's own build")
		case !startedOK || !facts.window.Start.IsZero() && !facts.window.contains(started):
			return fmt.Errorf("B's own build's last_started is not inside the window")
		}
	}
	return nil
}

// wtobFxCommentListMarks holds each mark to the comment_list_mark call that wrote it
// (store/migrations/20261213074229_comment_list_marks.up.sql:65-124 at B): one owner, a comment
// the window's writes touched of that owner, and per list marks that are distinct values above the
// list's watermark before the window, the greatest of them the watermark after it. A mark the
// window replaced is the old image of a comment it marked again higher.
func wtobFxCommentListMarks(rows []r4TableRow, tables map[string][]r4TableRow) error {
	type list struct{ issue, doc string }
	listOf := func(image map[string]any) (list, bool) {
		l := list{wtobFxText(image["issue_key"]), wtobFxText(image["artifact_id"])}
		return l, (l.issue == "") != (l.doc == "")
	}
	after, before := map[list]int64{}, map[list]int64{}
	for _, row := range tables["comment_watermarks"] {
		op := wtobFxOperation(row)
		image := wtobFxRowImage(row)
		l, ok := listOf(image)
		seq, _ := wtobFxInt(image["seq"])
		switch {
		case !ok:
		case op == "deleted":
			before[l] = seq
		default:
			after[l] = seq
			if prior := wtobFxImage(row, "before"); prior != nil {
				before[l], _ = wtobFxInt(prior["seq"])
			}
		}
	}
	touched := map[string]list{}
	for _, image := range wtobFxImages(tables, "comments") {
		if l, ok := listOf(image); ok {
			touched[wtobFxText(image["id"])] = l
		}
	}
	for _, table := range []string{"comment_mentions", "comment_deliveries"} {
		for _, image := range wtobFxImages(tables, table) {
			if id := wtobFxText(image["comment_id"]); id != "" {
				if _, known := touched[id]; !known {
					touched[id] = list{}
				}
			}
		}
	}
	marks := map[list][]int64{}
	written := map[[2]any]int64{}
	for _, row := range rows {
		if wtobFxOperation(row) == "deleted" {
			continue
		}
		image := wtobFxRowImage(row)
		l, ok := listOf(image)
		comment := wtobFxText(image["comment_id"])
		owner, known := touched[comment]
		switch {
		case !ok:
			return fmt.Errorf("a mark names both or neither of issue_key and artifact_id")
		case !known:
			return fmt.Errorf("a mark names a comment no write of the window touched")
		case owner != (list{}) && owner != l:
			return fmt.Errorf("a mark names another list than its comment's")
		}
		seq, _ := wtobFxInt(image["seq"])
		marks[l] = append(marks[l], seq)
		written[[2]any{l, comment}] = seq
	}
	for _, row := range rows {
		if wtobFxOperation(row) != "deleted" {
			continue
		}
		image := wtobFxImage(row, "before")
		l, _ := listOf(image)
		seq, _ := wtobFxInt(image["seq"])
		if next, ok := written[[2]any{l, wtobFxText(image["comment_id"])}]; !ok || next <= seq {
			return fmt.Errorf("a mark the window removed was not replaced by a higher mark of its comment")
		}
	}
	for l, seqs := range marks {
		final, ok := after[l]
		switch {
		case !ok:
			return fmt.Errorf("a list's marks have no watermark row in the window")
		case len(slices.Compact(slices.Sorted(slices.Values(seqs)))) != len(seqs):
			return fmt.Errorf("two marks of one list hold one value")
		case slices.Max(seqs) != final:
			return fmt.Errorf("a list's last mark is not its watermark after the window")
		case slices.Min(seqs) <= before[l]:
			return fmt.Errorf("a list's mark is not above its watermark before the window")
		}
	}
	return nil
}

// wtobFxTaskProgressRules holds each stamp to the count stampTaskProgress wrote beside it
// (docs/task_progress.go:57-73 at B): the rule's label, and the tasks_version the same statement
// wrote on the issue, the largest version number of its primary document.
func wtobFxTaskProgressRules(rows []r4TableRow, tables map[string][]r4TableRow) error {
	for _, row := range rows {
		image := wtobFxRowImage(row)
		key := wtobFxText(image["issue_key"])
		counted, _ := wtobFxInt(image["counted_version"])
		if image["rule"] != wtobFxTaskProgressRule {
			return fmt.Errorf("a stamp names another rule than %s", wtobFxTaskProgressRule)
		}
		want, known := int64(0), false
		for _, issue := range tables["issues"] {
			if after := wtobFxRowImage(issue); wtobFxText(after["key"]) == key && after["tasks_version"] != nil {
				want, known = wtobFxInt(after["tasks_version"])
			}
		}
		if !known {
			primary := map[string]bool{}
			for _, doc := range wtobFxImages(tables, "artifacts") {
				if wtobFxText(doc["issue_key"]) == key && doc["is_primary"] == true {
					primary[wtobFxText(doc["id"])] = true
				}
			}
			for _, version := range wtobFxImages(tables, "artifact_versions") {
				if number, ok := wtobFxInt(version["number"]); ok && primary[wtobFxText(version["artifact_id"])] && number >= want {
					want, known = number, true
				}
			}
		}
		switch {
		case !known:
			return fmt.Errorf("B's window holds neither the issue's tasks_version nor its primary document's versions")
		case counted != want:
			return fmt.Errorf("a stamp's counted_version is not the version its count read")
		}
	}
	return nil
}

var wtobFxRepairKinds = []string{"issue", "document_block", "comment_block", "message_block", "ask_part"}

// wtobFxOwnerRepairs holds each queued repair to an owner a row of B's window names
// (meaning_vectors_sync_owner and its callers, store/migrations/20261212052520_meaning_vectors.up.sql
// at B): its kind one of the five sources, queued inside the window, and seen by no repair pass or
// by one, whose one writer runs inside B's window (observeMeaningVectorOwnerRepairs,
// store/meaning_vectors_owner_repair.go:172-176), so seen_at lies between the window's opening and
// closing snapshot times, the delta's Window.
func wtobFxOwnerRepairs(rows []r4TableRow, facts wtobFxBOnlyFacts) error {
	touched := map[string]bool{}
	for table := range facts.tables {
		for _, image := range wtobFxImages(facts.tables, table) {
			for column, prefix := range map[string]string{"issue_key": "", "comment_id": "comment/", "message_id": "message/", "ask_id": "ask/", "artifact_id": ""} {
				if v := wtobFxText(image[column]); v != "" {
					touched[prefix+v] = true
				}
			}
			if id := wtobFxText(image["id"]); id != "" {
				switch table {
				case "issues":
				case "comments":
					touched["comment/"+id] = true
				case "messages":
					touched["message/"+id] = true
				case "asks":
					touched["ask/"+id] = true
				case "artifacts":
					touched[id] = true
				}
			}
			if table == "issues" {
				touched[wtobFxText(image["key"])] = true
			}
		}
	}
	for _, row := range rows {
		image := wtobFxRowImage(row)
		kind, owner := wtobFxText(image["kind"]), wtobFxText(image["owner_id"])
		queued, ok := wtobFxTime(image["queued_at"])
		seenAt, seen := wtobFxTime(image["seen_at"])
		switch {
		case !slices.Contains(wtobFxRepairKinds, kind):
			return fmt.Errorf("a repair names kind %q", kind)
		case !touched[owner]:
			return fmt.Errorf("a repair names an owner no row of the window names")
		case !ok || !facts.window.Start.IsZero() && !facts.window.contains(queued):
			return fmt.Errorf("a repair's queued_at is not inside the window")
		case image["seen_at"] != nil && (!seen || facts.window.Start.IsZero() || facts.window.End.IsZero() || !facts.window.contains(seenAt)):
			return fmt.Errorf("a repair's seen_at is not between B's window's opening and closing snapshots")
		}
	}
	return nil
}

// wtobWB18Answer takes out each of the six tables B's schema adds that a window's delta holds. Where
// the window is a write W refused and B accepted, WB-11b's walk of it, with the write's own
// transactions read, binds the counts it changed (wtobFxRefusedWriteCount); a walk WB-11b refuses or
// marks a gap binds none, and WB-11b's own rule names why. Where each side's own request names its
// document, B's document is paired with W's through them (wtobFxRequestDocument).
func wtobWB18Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	own := c.B.BuildCommit
	if own == "" {
		own = b.BuildCommit
	}
	facts := wtobFxBOnlyFacts{own: own, window: b.Window, tables: b.Tables, wAfter: c.LeftAfter, after: c.RightAfter}
	if walk, err := wtobFxRefusedWriteOf(c); err == nil && walk != nil && wtobFxSucceeded(c.B) && walk.gaps() == nil && walk.ownTransactions() == nil {
		facts.refused = walk
	}
	if bDoc, wDoc := wtobFxRequestDocument(c.B.Sent), wtobFxRequestDocument(c.W.Sent); bDoc != "" && wDoc != "" && c.B.Sent.Pattern == c.W.Sent.Pattern {
		facts.requested = map[string]string{bDoc: wDoc}
	}
	return wtobFxBOnly(w.Tables, facts, out)
}

// wtobFxRequestDocument is the document a request to a route under /api/v1/artifacts/{id} or
// /api/v2/artifacts/{id} names in its path, "" for any other request: each build seeds a document
// of its own, and each side's own request names that side's.
func wtobFxRequestDocument(sent *identifierSentRequest) string {
	if sent == nil {
		return ""
	}
	for _, prefix := range []string{"/api/v1/artifacts/{id}", "/api/v2/artifacts/{id}"} {
		if sent.Pattern == prefix || strings.HasPrefix(sent.Pattern, prefix+"/") {
			doc, _ := wtobFxParam(identifierWToBRequest{Pattern: sent.Pattern, Path: sent.Path}, "id")
			return doc
		}
	}
	return ""
}

func wtobWB18Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	own := ""
	for _, name := range slices.Sorted(maps.Keys(c.B.Answers)) {
		if own = c.B.Answers[name].BuildCommit; own != "" {
			break
		}
	}
	return wtobFxBOnly(c.W.Tables, wtobFxBOnlyFacts{own: own, window: c.B.Window, tables: c.B.Tables, wAfter: c.LeftAfter, after: c.RightAfter}, out)
}

// wtobFxVersionRule permits a version column that W stamps w and B stamps b; equal values pass on.
func wtobFxVersionRule(w, b int64) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		if jsonEqualExact(left, right) {
			return left, right, false, nil
		}
		l, lok := wtobFxInt(left)
		r, rok := wtobFxInt(right)
		if !lok || !rok || l != w || r != b {
			return nil, nil, false, fmt.Errorf("the version is %v on W and %v on B, where the entry permits %d and %d", left, right, w, b)
		}
		return nil, nil, true, nil
	}
}

// wtobFxStampedRows reports whether rows hold a written image whose column is value, or any written
// image where value is negative.
func wtobFxStampedRows(rows []r4TableRow, column string, value int64) bool {
	return slices.ContainsFunc(rows, func(row r4TableRow) bool {
		if wtobFxOperation(row) == "deleted" {
			return false
		}
		v, ok := wtobFxInt(wtobFxRowImage(row)[column])
		return ok && (value < 0 || v == value)
	})
}

// WB-19's renderer_version on each side: the approved entry's values, never read from B's source,
// since a raise of B's pmdoc.RendererVersion needs an entry of its own.
const (
	wtobWB19RendererW = 9
	wtobWB19RendererB = 12
)

// wtobWB19Answer permits renderer_version W 9 / B 12 on paired artifact_versions rows
// (pmdoc/render.go:53 at W, :66 at B) and the text_trees version W 8 / B 10 the pairing resolves
// their keys across (pmdoc/display_tree_version.go:30), and binds such a text_trees row's
// created_at to its side's own window (wtobFxOwnTime).
func wtobWB19Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	if wtobFxStampedRows(b.Tables["artifact_versions"], "renderer_version", wtobWB19RendererB) && wtobFxStampedRows(w.Tables["artifact_versions"], "renderer_version", -1) {
		out.Paths = append(out.Paths, wtobFxPath("WB-19", "table:artifact_versions[*].after.renderer_version", wtobFxVersionRule(wtobWB19RendererW, wtobWB19RendererB)))
	}
	if wtobFxStampedRows(b.Tables["text_trees"], "version", 10) && wtobFxStampedRows(w.Tables["text_trees"], "version", -1) {
		out.Paths = append(out.Paths, wtobFxPath("WB-19", "table:text_trees[*].after.version", wtobFxVersionRule(8, 10)))
		if wtobFxImagesHold(w.Tables["text_trees"], "created_at") && wtobFxImagesHold(b.Tables["text_trees"], "created_at") &&
			!w.Window.Start.IsZero() && !w.Window.End.IsZero() && !b.Window.Start.IsZero() && !b.Window.End.IsZero() {
			out.Paths = append(out.Paths, wtobFxPath("WB-19", "table:text_trees[*].after.created_at", wtobFxOwnTime(w.Window, b.Window)))
		}
	}
	return nil
}

// wtobFxImagesHold reports whether a written image of rows holds column.
func wtobFxImagesHold(rows []r4TableRow, column string) bool {
	return slices.ContainsFunc(rows, func(row r4TableRow) bool {
		_, held := wtobFxRowImage(row)[column]
		return wtobFxOperation(row) != "deleted" && held
	})
}

// wtobFxOwnTime binds two differing times as the comparator binds the own time of a row a window
// added (compareTimestampValue): each side's value inside its own side's capture window, where
// text_trees.created_at is the inserting transaction's now()
// (store/migrations/20261105121325_text_trees.up.sql:63). Text trees alike but for their generated
// values, which nothing orders (identifierSortAlike), pair only by their key across the version
// (identifierListedKeyRow), after the row bindings that give every other pair this binding, so
// the entry binds it. A value outside its side's window is left to the comparison.
func wtobFxOwnTime(lWin, rWin identifierTimeWindow) func(left, right any) (any, any, bool, error) {
	inside := func(v any, win identifierTimeWindow) bool {
		text, ok := v.(string)
		at, err := time.Parse(time.RFC3339Nano, text)
		return ok && err == nil && win.contains(at)
	}
	return func(left, right any) (any, any, bool, error) {
		if jsonEqualExact(left, right) || !inside(left, lWin) || !inside(right, rWin) {
			return left, right, false, nil
		}
		return nil, nil, true, nil
	}
}

func wtobWB19Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	if wtobFxStampedRows(c.B.Tables["artifact_versions"], "renderer_version", wtobWB19RendererB) && wtobFxStampedRows(c.W.Tables["artifact_versions"], "renderer_version", -1) {
		out.Paths = append(out.Paths, wtobFxPath("WB-19", "table:artifact_versions[*].renderer_version", wtobFxVersionRule(wtobWB19RendererW, wtobWB19RendererB)))
	}
	if wtobFxStampedRows(c.B.Tables["text_trees"], "version", 10) && wtobFxStampedRows(c.W.Tables["text_trees"], "version", -1) {
		out.Paths = append(out.Paths, wtobFxPath("WB-19", "table:text_trees[*].version", wtobFxVersionRule(8, 10)))
	}
	return nil
}

// wtobFxPullRequestHeadAdded are the members B's pull_request_heads rows carry that W's lack, with
// the one value each takes in the entry's window.
var wtobFxPullRequestHeadAdded = map[string]any{
	"attribution_complete": true, "ci_gave_up_sha": nil, "ci_record_expires_at": nil, "closed_at": nil, "head_before_sha": nil, "opened_at": nil,
}

// wtobFxPullRequestHead permits a pull_request_heads image's added members (D104 and D106 to D116)
// and, in the after image alone, attribution_rule W 12 / B 14 (D105): list v2 marks a rule
// difference in a before image as a gap.
func wtobFxPullRequestHead(image string) func(left, right any) (any, any, bool, error) {
	return func(left, right any) (any, any, bool, error) {
		l, lok := left.(map[string]any)
		r, rok := right.(map[string]any)
		if !lok || !rok {
			return left, right, false, nil
		}
		o := maps.Clone(r)
		for member, want := range wtobFxPullRequestHeadAdded {
			v, has := r[member]
			if _, wHas := l[member]; wHas || !has || v != want {
				return nil, nil, false, fmt.Errorf("pull_request_heads.%s is not absent on W and %v on B", member, want)
			}
			delete(o, member)
		}
		if !jsonEqualExact(l["attribution_rule"], r["attribution_rule"]) {
			wRule, _ := wtobFxInt(l["attribution_rule"])
			bRule, _ := wtobFxInt(r["attribution_rule"])
			if image != "after" || wRule != 12 || bRule != 14 {
				return nil, nil, false, fmt.Errorf("pull_request_heads.%s.attribution_rule is not W 12 / B 14 in an after image", image)
			}
			o["attribution_rule"] = l["attribution_rule"]
		}
		return left, o, false, nil
	}
}

// wtobWB20Answer permits B's handoffs.check_states_serial only as the null list v2 permits at this
// B, on handoffs of every phase but test (D071): list v2 marks a test-phase handoff's serial as a
// gap, though B 9021eea7 stores none on a handoff of any phase (recordHandoff,
// api/handoffs.go:164-194 at B). It takes out the harness's own process-change row of a stopped B
// process releasing its CI record watch (delivery/ci_record_marks.go:36,345-353 at B), and permits
// B's pull_request_heads columns in the prclose window of
// r4/listener-reason/recognized-prefixes-and-opaque, which compares its windows as the case
// r4/listener-reason/windows.
func wtobWB20Answer(c *identifierWToBCase, out *identifierWToBRules) error {
	w, b, ok := wtobFxObserved(c)
	if !ok {
		return nil
	}
	if handoffs := wtobFxAdded(b, "handoffs"); len(handoffs) > 0 && len(wtobFxAdded(w, "handoffs")) > 0 &&
		slices.ContainsFunc(handoffs, func(row r4TableRow) bool { _, has := wtobFxImage(row, "after")["check_states_serial"]; return has }) {
		out.Paths = append(out.Paths, wtobFxPath("WB-20", "table:handoffs[*].after", func(left, right any) (any, any, bool, error) {
			l, _ := left.(map[string]any)
			r, _ := right.(map[string]any)
			v, has := r["check_states_serial"]
			if _, wHas := l["check_states_serial"]; !has || wHas {
				return left, right, false, nil
			}
			if r["phase"] == "test" || v != nil {
				return nil, nil, false, fmt.Errorf("a %v handoff's check_states_serial %v is not the recorded null of a handoff of another phase than test", r["phase"], v)
			}
			o := maps.Clone(r)
			delete(o, "check_states_serial")
			return left, o, false, nil
		}))
	}
	want := identifierProcessChangeRows([]string{wtobFxCIWatchRelease})[0]
	if !slices.ContainsFunc(w.Tables[identifierProcessChangesTable], func(row r4TableRow) bool { return row.Key == want.Key }) {
		for _, row := range b.Tables[identifierProcessChangesTable] {
			if row.Key != want.Key {
				continue
			}
			if !jsonEqualExact(row.Columns, want.Columns) {
				return fmt.Errorf("B's process change row of the CI record watch is not the harness's own row of it")
			}
			out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-20", Source: "a stopped B process released its CI record watch", Side: 1, Table: identifierProcessChangesTable, Rows: []string{row.Key}})
		}
	}
	if c.CaseID == "r4/listener-reason/windows" && c.Answer == "window:prclose" {
		for _, image := range []string{"after", "before"} {
			held := func(d *identifierRequestEffectDelta) bool {
				return slices.ContainsFunc(d.Tables["pull_request_heads"], func(row r4TableRow) bool { return wtobFxImage(row, image) != nil })
			}
			if held(w) && held(b) {
				out.Paths = append(out.Paths, wtobFxPath("WB-20", "table:pull_request_heads[*]."+image, wtobFxPullRequestHead(image)))
			}
		}
	}
	return nil
}

func wtobWB20Observation(*identifierWToBObservationCase, *identifierWToBRules) error { return nil }

func wtobWB21Answer(*identifierWToBCase, *identifierWToBRules) error { return nil }

// wtobWB21Observation takes out the one INFO line each process's webhook redelivery sweep logs for
// an answer that names no App budget (redeliver/listing.go:152-160 at B), permits the reworded
// expiry notice (outbox/role_expiry_notices.go:209 at W, :257 at B), and takes out the sweep
// failure's cost attributes B appends (redeliver/sweep.go:173-189,325 at B, :334 at W) in the
// windows wtobFxSweepFailedWindows names. The sweep line is found where B's other lines of the
// stream are W's lines in order by level and text; their attributes are left to the comparison, so
// any other change of theirs stays a difference of its own. A window's loop log can span two
// streams, its own process's and, for a case's first window, the booting process's
// ("<window>|boot|loop-log"), so the one failure line each side logs is counted across them.
func wtobWB21Observation(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	for _, stream := range wtobFxStreams(c.W.Logs, c.B.Logs, "loop-log") {
		w, b := c.W.Logs[stream], c.B.Logs[stream]
		if slices.ContainsFunc(w, func(e r4LogEntry) bool { return e.Attrs["msg"] == wtobFxSweepText }) || len(b) <= len(w) {
			continue
		}
		var lines []int
		var rest []r4LogEntry
		for j, e := range b {
			_, status := e.Attrs["status"]
			_, path := e.Attrs["path"]
			if wtobFxLine(e, "INFO", wtobFxSweepText) && status && path {
				lines = append(lines, j)
				continue
			}
			rest = append(rest, e)
		}
		if len(lines) != 1 {
			return fmt.Errorf("log:%s holds %d sweep lines, where a process logs one", stream, len(lines))
		}
		if !slices.EqualFunc(rest, w, func(r, l r4LogEntry) bool {
			return wtobFxLine(r, wtobFxText(l.Attrs["level"]), wtobFxText(l.Attrs["msg"]))
		}) {
			return fmt.Errorf("log:%s: B's lines but the sweep line are not W's lines in order", stream)
		}
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-21", Source: "the redelivery sweep's no-budget line", Side: 1, Stream: stream, Lines: lines})
	}
	for _, stream := range wtobFxStreams(c.W.Logs, c.B.Logs, "expiry") {
		w, b := c.W.Logs[stream], c.B.Logs[stream]
		reworded := false
		for i := range min(len(w), len(b)) {
			reworded = reworded || w[i].Attrs["msg"] == wtobFxExpiryTextW && b[i].Attrs["msg"] == wtobFxExpiryTextB
		}
		if !reworded {
			continue
		}
		out.Paths = append(out.Paths, wtobFxPath("WB-21", "log:"+stream+"[*].msg", func(left, right any) (any, any, bool, error) {
			if left == wtobFxExpiryTextW && right == wtobFxExpiryTextB {
				return nil, nil, true, nil
			}
			return left, right, false, nil
		}))
	}
	failure := func(e r4LogEntry) bool { return wtobFxLine(e, "WARN", wtobFxSweepFailedText) }
	type sweepFailure struct {
		stream string
		line   int
	}
	failures := func(logs map[string][]r4LogEntry, window string) []sweepFailure {
		var found []sweepFailure
		for _, stream := range wtobFxStreams(c.W.Logs, c.B.Logs, "loop-log") {
			if name, _, _ := strings.Cut(stream, "|"); name != window {
				continue
			}
			for j, e := range logs[stream] {
				if failure(e) {
					found = append(found, sweepFailure{stream, j})
				}
			}
		}
		return found
	}
	for _, window := range wtobFxSweepFailedWindows[c.CaseID] {
		w, b := failures(c.W.Logs, window), failures(c.B.Logs, window)
		if len(w) == 0 && len(b) == 0 {
			continue
		}
		if len(w) != 1 || len(b) != 1 || w[0].stream != b[0].stream {
			return fmt.Errorf("window %s holds %d sweep failure lines on W and %d on B, where each side logs one in the same stream", window, len(w), len(b))
		}
		stream, index := b[0].stream, b[0].line
		line := c.B.Logs[stream][index]
		for _, attr := range slices.Sorted(maps.Keys(wtobFxSweepFailedCosts)) {
			if got, has := line.Attrs[attr]; !has || got != wtobFxSweepFailedCosts[attr] {
				return fmt.Errorf("log:%s line %d: B's sweep failure carries %s=%v (present %t), where the entry permits %s", stream, index, attr, got, has, wtobFxSweepFailedCosts[attr])
			}
		}
		out.TakeOuts = append(out.TakeOuts, identifierWToBTakeOut{Entry: "WB-21", Source: "the sweep failure's cost attributes", Side: 1,
			Stream: stream, Lines: []int{index}, Attrs: slices.Sorted(maps.Keys(wtobFxSweepFailedCosts))})
	}
	return nil
}

// wtobFxSweepFailedWindows is, by case, each window whose loop log holds the sweep failure line
// whose cost attributes the list permits, and wtobFxSweepFailedCosts those attributes' values: the
// values of a sweep that made one listing request and found no delivery in its window. A hook or
// rate attribute on that line is left to the comparison.
var (
	wtobFxSweepFailedWindows = map[string][]string{
		"r4/cause/webhook_redelivery/cut":      {"cut-clean", "cut-crlf"},
		"r4/cause/webhook_redelivery/short":    {"short-crlf", "short-lf", "short-literal", "short-lone-cr", "short-mixed", "short-nul", "short-nul-lone-cr", "short-ordinary"},
		"r4/cause/webhook_redelivery/shutdown": {"failed"},
	}
	wtobFxSweepFailedCosts = map[string]string{"listing_requests": "1", "deliveries_in_window": "0", "app_calls": "1", "budget_stop": "false"}
)

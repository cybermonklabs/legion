package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var (
	wtobFxStart = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	wtobFxLWin  = identifierTimeWindow{Start: wtobFxStart, End: wtobFxStart.Add(2 * time.Second)}
	wtobFxRWin  = identifierTimeWindow{Start: wtobFxStart.Add(time.Minute), End: wtobFxStart.Add(time.Minute + 2*time.Second)}
)

type wtobFxBuilder func(*identifierWToBCase, *identifierWToBRules) error

type wtobFxObservationBuilder func(*identifierWToBObservationCase, *identifierWToBRules) error

func wtobFxNum(n int64) json.Number { return json.Number(strconv.FormatInt(n, 10)) }

func wtobFxRow(key, op string, before, after map[string]any) r4TableRow {
	columns := map[string]any{"operation": op}
	if before != nil {
		columns["before"] = before
	}
	if after != nil {
		columns["after"] = after
	}
	return r4TableRow{Key: key, Columns: columns}
}

func wtobFxDelta(win identifierTimeWindow, tables map[string][]r4TableRow, calls map[string][]map[string]any, probes map[string]int64) *identifierRequestEffectDelta {
	if tables == nil {
		tables = map[string][]r4TableRow{}
	}
	if calls == nil {
		calls = map[string][]map[string]any{}
	}
	if probes == nil {
		probes = map[string]int64{}
	}
	return &identifierRequestEffectDelta{Tables: tables, Calls: calls, Probes: probes, Window: win}
}

func wtobFxHeaders(pairs ...string) map[string]any {
	out := map[string]any{}
	for i := 0; i+1 < len(pairs); i += 2 {
		out[pairs[i]] = []any{pairs[i+1]}
	}
	return out
}

// wtobFxNote is a notification as a window captures it: its stream place, subject, headers and
// the envelope's bytes.
func wtobFxNote(seq int64, subject string, envelope map[string]any, headers map[string]any) map[string]any {
	raw, err := json.Marshal(envelope)
	if err != nil {
		panic(err)
	}
	if headers == nil {
		headers = map[string]any{}
	}
	return map[string]any{"stream": "S", "sequence": wtobFxNum(seq), "subject": subject, "headers": headers, "data": identifierEffectPayload(raw)}
}

// wtobFxOutbox is the envelope the outbox builds for events row id, whose payload text is text.
func wtobFxOutbox(id int64, topic, text string) map[string]any {
	event := fmt.Sprintf("dispatch-%d", id)
	return map[string]any{"event_id": event, "source": "dispatch", "source_event_id": strconv.FormatInt(id, 10), "topic": topic, "dedupe_key": event, "trace_id": event, "payload": text}
}

// wtobFxOutboxNote is an outbox publish of event id on subject, with WB-13's header.
func wtobFxOutboxNote(seq, id int64, subject, topic, text string) map[string]any {
	return wtobFxNote(seq, subject, wtobFxOutbox(id, topic, text), wtobFxHeaders(
		"Nats-Msg-Id", bus.ForwardMsgID(fmt.Sprintf("dispatch-%d", id), subject), "Nats-Expected-Stream", wtobFxNotificationStream))
}

func wtobFxListenerCall(method, escapedPath string, query map[string]any) map[string]any {
	if query == nil {
		query = map[string]any{}
	}
	return identifierProbeCall(method, escapedPath, http.StatusOK, &identifierCapturedRequest{Host: "listener", EscapedPath: escapedPath, RequestURI: escapedPath, Query: query, Header: map[string]any{}})
}

func wtobFxInterestCall(subject string) map[string]any {
	return wtobFxListenerCall(http.MethodGet, "/v1/interests/", map[string]any{"subject": []any{subject}})
}

func wtobFxAnswer(method string, status int, body string, header http.Header, d *identifierRequestEffectDelta, sent *identifierSentRequest) identifierObservedAnswer {
	if header == nil {
		header = http.Header{}
	}
	a := identifierObservedAnswer{Method: method, Status: status, Header: header, Body: []byte(body), RequestEffects: d, Sent: sent}
	if d != nil {
		a.Window = d.Window
	}
	return a
}

// wtobFxRules is the union of the rules builders give c once the registry has set c's coordinates
// in the keyed-answer table, and their errors.
func wtobFxRules(c identifierWToBCase, builders ...wtobFxBuilder) (identifierWToBRules, []string) {
	_ = identifierWToBClassify(&c)
	var out identifierWToBRules
	var errs []string
	for _, build := range builders {
		entryCase := c
		var rules identifierWToBRules
		if err := build(&entryCase, &rules); err != nil {
			errs = append(errs, "compat rule: "+err.Error())
		}
		out.Answer = append(out.Answer, rules.Answer...)
		out.Paths = append(out.Paths, rules.Paths...)
		out.TakeOuts = append(out.TakeOuts, rules.TakeOuts...)
	}
	return out, errs
}

func wtobFxCompare(mode identifierComparisonMode, w, b identifierObservedAnswer, rules identifierWToBRules, errs []string) identifierComparisonResult {
	cfg := identifierComparisonConfig{Mode: mode}
	identifierWToBApply(&cfg, rules, errs)
	return compareIdentifierAnswersUnrecorded(w, b, cfg)
}

// wtobFxNeutral is an answer that carries d and header alone, so a comparison of two such answers
// sees their request effects and nothing of the answers the case's builders chose by.
func wtobFxNeutral(d *identifierRequestEffectDelta, header http.Header) identifierObservedAnswer {
	return wtobFxAnswer(http.MethodPost, http.StatusOK, "{}", header, d, nil)
}

// wtobFxEffects is the comparison of c's two request effects, B's answer's key echo beside them,
// under the rules builders give c, in mode.
func wtobFxEffects(mode identifierComparisonMode, c identifierWToBCase, builders ...wtobFxBuilder) identifierComparisonResult {
	rules, errs := wtobFxRules(c, builders...)
	header := http.Header{}
	if key, ok := headerValuesCanonical(c.B.Header, "Idempotency-Key"); ok {
		header["Idempotency-Key"] = key
	}
	return wtobFxCompare(mode, wtobFxNeutral(c.W.RequestEffects, nil), wtobFxNeutral(c.B.RequestEffects, header), rules, errs)
}

// wtobFxAnswers is the comparison of c's own two answers under the rules builders give c.
func wtobFxAnswers(mode identifierComparisonMode, c identifierWToBCase, builders ...wtobFxBuilder) identifierComparisonResult {
	rules, errs := wtobFxRules(c, builders...)
	return wtobFxCompare(mode, c.W, c.B, rules, errs)
}

// wtobFxR4 is the comparison of an R4 observation's own tables, logs and probes under the rules
// build gives c, in mode; the answers c holds choose the rules and are not compared.
func wtobFxR4(mode identifierComparisonMode, c identifierWToBObservationCase, build wtobFxObservationBuilder) identifierComparisonResult {
	var rules identifierWToBRules
	var errs []string
	if err := build(&c, &rules); err != nil {
		errs = append(errs, "compat rule: "+err.Error())
	}
	cfg := r4ComparisonConfig{Mode: mode}
	identifierWToBApplyR4(&cfg, identifierWToBObservationRules{Observation: rules}, errs)
	strip := func(o r4Observation) r4Observation {
		o.Answers = map[string]identifierObservedAnswer{}
		if o.Tables == nil {
			o.Tables = map[string][]r4TableRow{}
		}
		if o.Logs == nil {
			o.Logs = map[string][]r4LogEntry{}
		}
		if o.Probes == nil {
			o.Probes = map[string]int64{}
		}
		return o
	}
	return compareR4ObservationsUnrecorded(strip(c.W), strip(c.B), cfg)
}

func wtobFxExpect(t *testing.T, name string, pass bool, res identifierComparisonResult) {
	t.Helper()
	if res.Equal != pass {
		t.Errorf("%s: the comparison passed=%v, want %v: %v", name, res.Equal, pass, res.Differences)
	}
}

// wtobFxLogLine is a log line of one process.
func wtobFxLogLine(level, msg string, attrs ...string) r4LogEntry {
	out := r4LogEntry{Attrs: map[string]any{"level": level, "msg": msg}}
	for i := 0; i+1 < len(attrs); i += 2 {
		out.Attrs[attrs[i]] = attrs[i+1]
	}
	return out
}

func wtobFxClonedTables(tables map[string][]r4TableRow) map[string][]r4TableRow {
	out := make(map[string][]r4TableRow, len(tables))
	for k, v := range tables {
		out[k] = slices.Clone(v)
	}
	return out
}

// TestIdentifierWToBListV2Effects holds each effect, storage, schema and log entry of the W-to-B
// compatibility list to its own text: the difference the entry names passes under its builder's
// rules alone, the same rules in a B-to-H comparison fail, and each variant the entry does not
// name still fails.
func TestIdentifierWToBListV2Effects(t *testing.T) {
	t.Parallel()
	t.Run("WB-6e", wtobFxTestWB6e)
	t.Run("WB-9c", wtobFxTestWB9c)
	t.Run("WB-10a", wtobFxTestWB10a)
	t.Run("WB-10b", wtobFxTestWB10b)
	t.Run("WB-10c", wtobFxTestWB10c)
	t.Run("WB-11b", wtobFxTestWB11b)
	t.Run("WB-11c", wtobFxTestWB11c)
	t.Run("WB-11d", wtobFxTestWB11d)
	t.Run("WB-12d", wtobFxTestWB12d)
	t.Run("WB-13", wtobFxTestWB13)
	t.Run("WB-14c", wtobFxTestWB14c)
	t.Run("WB-15", wtobFxTestWB15)
	t.Run("WB-15-delivery-retry", wtobFxTestWB15DeliveryRetry)
	t.Run("WB-16-17", wtobFxTestWB16WB17)
	t.Run("WB-18", wtobFxTestWB18)
	t.Run("WB-19", wtobFxTestWB19)
	t.Run("WB-20", wtobFxTestWB20)
	t.Run("WB-21", wtobFxTestWB21)
	t.Run("listed-members", func(t *testing.T) {
		want := map[string][]string{
			"WB-10a": {"events.published_destinations"}, "WB-12d": {"events.actor.act.session", "events.payload.by.act.session"},
			"WB-16": {"events.payload.needs"}, "WB-17": {"events.payload.rank_revision"},
			"WB-19": {"artifact_versions.renderer_version", "text_trees.version"},
			"WB-34": {"events.payload.rank_order"}, "WB-35": {"events.payload.visibility"},
		}
		got := map[string][]string{}
		for _, m := range identifierWToBListedMembers {
			got[m.Entry] = append(got[m.Entry], m.Table+"."+m.Member)
		}
		if !maps.EqualFunc(got, want, slices.Equal[[]string]) {
			t.Errorf("listed members %v, want %v", got, want)
		}
	})
}

func wtobFxTestWB6e(t *testing.T) {
	const project = "AR1"
	subject := "notifications.dispatch.project." + project + ".architecture.sync_failed"
	sent := func(pattern, path string, replay identifierWToBReplay, body string, prefer bool, reads ...string) identifierWToBCase {
		var calls []map[string]any
		for _, s := range reads {
			calls = append(calls, wtobFxInterestCall(s))
		}
		w := wtobFxDelta(wtobFxLWin, nil, map[string][]map[string]any{"listener": {}}, map[string]int64{"listener_requests": 0})
		b := wtobFxDelta(wtobFxRWin, nil, map[string][]map[string]any{"listener": calls}, map[string]int64{"listener_requests": int64(len(calls))})
		return identifierWToBCase{
			Mode: compareWToB, CaseID: "r4/architecture-failure/keyed", Answer: "window:replay",
			W: wtobFxAnswer(http.MethodPost, http.StatusOK, body, nil, w, nil), B: wtobFxAnswer(http.MethodPost, http.StatusOK, body, nil, b, nil),
			Request: identifierWToBRequest{Method: http.MethodPost, Pattern: pattern, Path: path, IdempotencyKey: "k", Prefer: prefer, Replay: replay},
		}
	}
	build := func(replay identifierWToBReplay, body string, prefer bool, reads ...string) identifierWToBCase {
		return sent("/api/v2/projects/{key}/architecture-syncs", "/api/v2/projects/"+project+"/architecture-syncs", replay, body, prefer, reads...)
	}
	object := `{"state":"failed"}`
	wtobFxExpect(t, "a stored object's replay reads its event's interests once", true, wtobFxEffects(compareWToB, build(wtobReplayBCreated, object, false, subject), wtobWB6eAnswer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, build(wtobReplayBCreated, object, false, subject), wtobWB6eAnswer))
	wtobFxExpect(t, "two reads in one replay", false, wtobFxEffects(compareWToB, build(wtobReplayBCreated, object, false, subject, subject), wtobWB6eAnswer))
	wtobFxExpect(t, "a read of another subject", false, wtobFxEffects(compareWToB, build(wtobReplayBCreated, object, false, "notifications.dispatch.project.AR2.architecture.sync_failed"), wtobWB6eAnswer))
	wtobFxExpect(t, "a read in the first answer", false, wtobFxEffects(compareWToB, build(wtobReplayFresh, object, false, subject), wtobWB6eAnswer))
	wtobFxExpect(t, "a stored array's repeat without the preference", false, wtobFxEffects(compareWToB, build(wtobReplayBCreated, "[]", false, subject), wtobWB6eAnswer))
	wtobFxExpect(t, "a stored array's repeat with the preference", true, wtobFxEffects(compareWToB, build(wtobReplayBCreated, "[]", true, subject), wtobWB6eAnswer))
	v1 := sent("/api/v1/projects/{key}/architecture-sources/sync", "/api/v1/projects/"+project+"/architecture-sources/sync", wtobReplayBCreated, object, false, subject)
	wtobFxExpect(t, "a replay of another sync route", false, wtobFxEffects(compareWToB, v1, wtobWB6eAnswer))
}

func wtobFxTestWB9c(t *testing.T) {
	notFound := func(version, path string) identifierObservedAnswer {
		code := map[string]string{"v1": "NOT_FOUND", "v2": "NO_ROUTE"}[version]
		body := fmt.Sprintf(`{"code":%q,"error":"no route for GET %s","hint":"GET /api/%s lists every route"}`, code, path, version)
		return wtobFxAnswer(http.MethodGet, http.StatusNotFound, body, nil, wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"dpop_proofs": {}},
			map[string][]map[string]any{"listener": {}, "broker-introspection": {}}, map[string]int64{"listener_requests": 0}),
			&identifierSentRequest{Method: http.MethodGet, Pattern: path, Path: path})
	}
	t.Run("asks-routes", func(t *testing.T) {
		const path = "/api/v1/me/asks/by-session"
		proof := func(key, htu string) r4TableRow {
			return wtobFxRow(key, "added", nil, map[string]any{"jti": key, "htu": htu})
		}
		build := func(pattern string, proofs []r4TableRow, introspections int) identifierWToBCase {
			var calls []map[string]any
			for range introspections {
				calls = append(calls, identifierProbeCall(http.MethodPost, "/v1/oauth/introspect", http.StatusOK, &identifierCapturedRequest{Host: "broker", EscapedPath: "/v1/oauth/introspect", RequestURI: "/v1/oauth/introspect", Header: map[string]any{}}))
			}
			b := wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"dpop_proofs": proofs}, map[string][]map[string]any{"listener": {}, "broker-introspection": calls}, map[string]int64{"listener_requests": 0})
			return identifierWToBCase{Mode: compareWToB, W: notFound("v1", pattern), B: wtobFxAnswer(http.MethodGet, http.StatusOK, `{"sessions":[]}`, nil, b, nil),
				Request: identifierWToBRequest{Method: http.MethodGet, Pattern: pattern, Path: pattern, Credential: credBrokerPerson}}
		}
		own := []r4TableRow{proof("jti=1", "http://127.0.0.1:9/"+strings.TrimPrefix(path, "/"))}
		wtobFxExpect(t, "the request's own proof and introspection", true, wtobFxEffects(compareWToB, build(path, own, 1), wtobWB9cAnswer))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, build(path, own, 1), wtobWB9cAnswer))
		wtobFxExpect(t, "two proof rows", false, wtobFxEffects(compareWToB, build(path, append(slices.Clone(own), proof("jti=2", "http://127.0.0.1:9"+path)), 1), wtobWB9cAnswer))
		wtobFxExpect(t, "a proof of another request", false, wtobFxEffects(compareWToB, build(path, []r4TableRow{proof("jti=1", "http://127.0.0.1:9/api/v1/me/asks/waiting-count")}, 1), wtobWB9cAnswer))
		wtobFxExpect(t, "two introspections", false, wtobFxEffects(compareWToB, build(path, own, 2), wtobWB9cAnswer))
		states := build("/api/v1/agents/states", []r4TableRow{proof("jti=1", "http://127.0.0.1:9/api/v1/agents/states")}, 1)
		wtobFxExpect(t, "a proof row on agents/states", false, wtobFxEffects(compareWToB, states, wtobWB9cAnswer))
		head := func(get identifierObservedAnswer) identifierWToBCase {
			c := build(path, own, 1)
			c.Request.Method = http.MethodHead
			w := wtobFxAnswer(http.MethodHead, http.StatusNotFound, "", nil, c.W.RequestEffects, &identifierSentRequest{Method: http.MethodHead, Pattern: path, Path: path})
			get.Sent, get.RequestEffects = nil, nil
			w.PairedGET = &get
			c.W = w
			return c
		}
		wtobFxExpect(t, "a HEAD whose paired GET W's router refused", true, wtobFxEffects(compareWToB, head(notFound("v1", path)), wtobWB9cAnswer))
		wtobFxExpect(t, "a HEAD whose paired GET is no router refusal", false, wtobFxEffects(compareWToB,
			head(wtobFxAnswer(http.MethodGet, http.StatusNotFound, `{"code":"NOT_FOUND","error":"no such session"}`+"\n", nil, nil, nil)), wtobWB9cAnswer))
	})
	t.Run("agents-states-session-read", func(t *testing.T) {
		const path = "/api/v2/agents/states"
		build := func(reads int) identifierWToBCase {
			var calls []map[string]any
			for range reads {
				calls = append(calls, wtobFxListenerCall(http.MethodGet, "/v1/sessions", map[string]any{"include": []any{"unresponsive"}}))
			}
			b := wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"dpop_proofs": {}}, map[string][]map[string]any{"listener": calls, "broker-introspection": {}}, map[string]int64{"listener_requests": int64(reads)})
			return identifierWToBCase{Mode: compareWToB, W: notFound("v2", path), B: wtobFxAnswer(http.MethodGet, http.StatusOK, `{"items":[]}`, nil, b, nil),
				Request: identifierWToBRequest{Method: http.MethodGet, Pattern: path, Path: path, Credential: credPersonalPerson}}
		}
		wtobFxExpect(t, "one session read", true, wtobFxEffects(compareWToB, build(1), wtobWB9cAnswer))
		wtobFxExpect(t, "no session read", true, wtobFxEffects(compareWToB, build(0), wtobWB9cAnswer))
		wtobFxExpect(t, "two session reads in one answer", false, wtobFxEffects(compareWToB, build(2), wtobWB9cAnswer))
	})
	t.Run("observation", func(t *testing.T) {
		store := wtobFxLogLine("WARN", wtobFxRosterStoreText, "error", "store refused")
		build := func(reads int64, bLines []r4LogEntry) identifierWToBObservationCase {
			answers := map[string]identifierObservedAnswer{"uncached|v1": {}, "uncached|v2": {}}
			requests := map[string]identifierWToBRequest{"uncached|v1": {Pattern: "/api/v1/agents/states"}, "uncached|v2": {Pattern: "/api/v2/agents/states"}}
			return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/roster/store-failure", Requests: requests,
				W: r4Observation{Answers: answers, Probes: map[string]int64{"uncached|v1|listener_session_reads": 0}, Logs: map[string][]r4LogEntry{"second|roster-store": {store, store}}},
				B: r4Observation{Answers: answers, Probes: map[string]int64{"uncached|v1|listener_session_reads": reads}, Logs: map[string][]r4LogEntry{"second|roster-store": bLines}}}
		}
		four := []r4LogEntry{store, store, store, store}
		wtobFxExpect(t, "one session read and one store line per agents/states read", true, wtobFxR4(compareWToB, build(1, four), wtobWB9cObservation))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxR4(compareBToH, build(1, four), wtobWB9cObservation))
		wtobFxExpect(t, "two session reads in one step", false, wtobFxR4(compareWToB, build(2, four), wtobWB9cObservation))
		wtobFxExpect(t, "a line of another text", false, wtobFxR4(compareWToB, build(1, []r4LogEntry{store, store, store, wtobFxLogLine("WARN", "dispatch: routes read unknown")}), wtobWB9cObservation))
		wtobFxExpect(t, "a store line at INFO", false, wtobFxR4(compareWToB, build(1, []r4LogEntry{store, store, store, wtobFxLogLine("INFO", wtobFxRosterStoreText, "error", "store refused")}), wtobWB9cObservation))
		wtobFxExpect(t, "more store lines than agents/states reads", false, wtobFxR4(compareWToB, build(1, append(slices.Clone(four), store)), wtobWB9cObservation))
		unnamed := func(bLines []r4LogEntry) identifierWToBObservationCase {
			refusal := func(version, path string) identifierObservedAnswer {
				a := notFound(version, path)
				a.Sent = nil
				return a
			}
			return identifierWToBObservationCase{Mode: compareWToB, CaseID: "r4/roster/store-failure",
				W: r4Observation{Answers: map[string]identifierObservedAnswer{"refused|states": refusal("v2", "/api/v2/agents/states"), "refused|states-v1": refusal("v1", "/api/v1/agents/states")},
					Logs: map[string][]r4LogEntry{"other|roster-store": {store, store}}},
				B: r4Observation{Answers: map[string]identifierObservedAnswer{"refused|states": {Status: http.StatusOK}, "refused|states-v1": {Status: http.StatusOK}},
					Logs: map[string][]r4LogEntry{"other|roster-store": bLines}}}
		}
		wtobFxExpect(t, "agents/states answers named by W's router refusal alone, one store line each", true, wtobFxR4(compareWToB, unnamed(four), wtobWB9cObservation))
		wtobFxExpect(t, "more store lines than the agents/states answers W's router refused", false, wtobFxR4(compareWToB, unnamed(append(slices.Clone(four), store)), wtobWB9cObservation))
	})
}

// wtobFxIssueEvent is an events row the window added for an issue event.
func wtobFxIssueEvent(id, seq int64, issue, project, kind string, destinations ...string) r4TableRow {
	after := map[string]any{"id": wtobFxNum(id), "issue_key": issue, "artifact_id": nil, "seq": wtobFxNum(seq), "type": kind,
		"actor": map[string]any{"kind": "session", "id": "sess-a"}, "payload": map[string]any{"key": issue}, "notify": false}
	if project != "" {
		after["project_key"] = project
	}
	dests := make([]any, len(destinations))
	for i, d := range destinations {
		dests[i] = d
	}
	after["published_destinations"] = dests
	return wtobFxRow(fmt.Sprintf("id=%d", id), "added", nil, after)
}

func wtobFxTestWB10a(t *testing.T) {
	const issue, project, kind = "K-1", "P", "issue.updated"
	keyOnly, projectSubject := contracts.LegacyDispatchIssueSubject(issue, kind), contracts.DispatchIssueSubject(project, issue, kind)
	text := `{"id":3,"type":"issue.updated"}`
	docTopic := "notifications.dispatch.document.P.plan.artifact.renamed"
	docEvent := wtobFxRow("id=4", "added", nil, map[string]any{"id": wtobFxNum(4), "artifact_id": "doc-1", "project_key": project, "seq": wtobFxNum(2),
		"type": "artifact.renamed", "published_destinations": []any{docTopic}})
	docNote := func(seq int64) map[string]any {
		return wtobFxOutboxNote(seq, 4, docTopic, docTopic, `{"id":4,"type":"artifact.renamed"}`)
	}
	build := func(wRows, bRows []r4TableRow, wNotes, bNotes []map[string]any) identifierWToBCase {
		w := wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"events": wRows}, map[string][]map[string]any{"nats": wNotes}, map[string]int64{"nats_stream_head": int64(len(wNotes))})
		b := wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"events": bRows}, map[string][]map[string]any{"nats": bNotes}, map[string]int64{"nats_stream_head": int64(len(bNotes))})
		return identifierWToBCase{Mode: compareWToB, W: wtobFxNeutral(w, nil), B: wtobFxNeutral(b, nil),
			Request: identifierWToBRequest{Method: http.MethodPatch, Pattern: "/api/v1/issues/{key}", Path: "/api/v1/issues/" + issue}}
	}
	wRow := wtobFxIssueEvent(3, 1, issue, project, kind, keyOnly)
	bRow := wtobFxIssueEvent(3, 1, issue, project, kind, keyOnly, projectSubject)
	owner := wtobFxOutboxNote(1, 3, keyOnly, keyOnly, text)
	copied := wtobFxOutboxNote(2, 3, projectSubject, projectSubject, text)
	good := build([]r4TableRow{wRow, docEvent}, []r4TableRow{bRow, docEvent}, []map[string]any{owner, docNote(2)}, []map[string]any{owner, copied, docNote(3)})
	wtobFxExpect(t, "the project-keyed destination and its marked copy, a later publish one place later", true, wtobFxEffects(compareWToB, good, wtobWB10aAnswer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, good, wtobWB10aAnswer))
	first := build([]r4TableRow{wRow}, []r4TableRow{wtobFxIssueEvent(3, 1, issue, project, kind, projectSubject, keyOnly)}, []map[string]any{owner}, []map[string]any{owner, copied})
	wtobFxExpect(t, "the project subject first", false, wtobFxEffects(compareWToB, first, wtobWB10aAnswer))
	other := contracts.DispatchIssueSubject("Q", issue, kind)
	wrong := build([]r4TableRow{wRow}, []r4TableRow{wtobFxIssueEvent(3, 1, issue, project, kind, keyOnly, other)}, []map[string]any{owner}, []map[string]any{owner, wtobFxOutboxNote(2, 3, other, other, text)})
	wtobFxExpect(t, "the wrong project", false, wtobFxEffects(compareWToB, wrong, wtobWB10aAnswer))
	unprojected := build([]r4TableRow{wtobFxIssueEvent(3, 1, issue, "", kind, keyOnly)}, []r4TableRow{wtobFxIssueEvent(3, 1, issue, "", kind, keyOnly, projectSubject)}, []map[string]any{owner}, []map[string]any{owner, copied})
	wtobFxExpect(t, "a copy for an issue with no stored project", false, wtobFxEffects(compareWToB, unprojected, wtobWB10aAnswer))
	// An issue the window created is in no snapshot before it; the window's own issues row names its
	// project.
	created := func(rowProject string) identifierWToBCase {
		c := build([]r4TableRow{wtobFxIssueEvent(3, 1, issue, "", kind, keyOnly)}, []r4TableRow{wtobFxIssueEvent(3, 1, issue, "", kind, keyOnly, projectSubject)}, []map[string]any{owner}, []map[string]any{owner, copied})
		for _, d := range []*identifierRequestEffectDelta{c.W.RequestEffects, c.B.RequestEffects} {
			d.Tables["issues"] = []r4TableRow{wtobFxRow("key="+issue, "added", nil, map[string]any{"key": issue, "project_key": rowProject})}
		}
		return c
	}
	wtobFxExpect(t, "a copy for an issue the window created in that project", true, wtobFxEffects(compareWToB, created(project), wtobWB10aAnswer))
	wtobFxExpect(t, "a copy for an issue the window created in another project", false, wtobFxEffects(compareWToB, created("Q"), wtobWB10aAnswer))
	shifted := build([]r4TableRow{wRow}, []r4TableRow{wtobFxIssueEvent(3, 2, issue, project, kind, keyOnly, projectSubject)}, []map[string]any{owner}, []map[string]any{owner, copied})
	wtobFxExpect(t, "a B row whose seq is not W's row's of its type and owner: unpaired", false, wtobFxEffects(compareWToB, shifted, wtobWB10aAnswer))
	text5 := `{"id":5,"type":"issue.updated"}`
	two := build([]r4TableRow{wRow, wtobFxIssueEvent(5, 2, issue, project, kind, keyOnly)},
		[]r4TableRow{wtobFxIssueEvent(5, 2, issue, project, kind, keyOnly, projectSubject), bRow},
		[]map[string]any{owner, wtobFxOutboxNote(2, 5, keyOnly, keyOnly, text5)},
		[]map[string]any{owner, copied, wtobFxOutboxNote(3, 5, keyOnly, keyOnly, text5), wtobFxOutboxNote(4, 5, projectSubject, projectSubject, text5)})
	wtobFxExpect(t, "two rows of one type, each paired by owner and seq", true, wtobFxEffects(compareWToB, two, wtobWB10aAnswer))
	projectTopic := "notifications.dispatch.project.P.project.updated"
	projectEvent := func(dests ...any) r4TableRow {
		return wtobFxRow("id=3", "added", nil, map[string]any{"id": wtobFxNum(3), "project_key": project, "seq": wtobFxNum(1), "type": "project.updated", "published_destinations": dests})
	}
	onProject := build([]r4TableRow{projectEvent(projectTopic)}, []r4TableRow{projectEvent(projectTopic, "notifications.dispatch.project.P.P.project.updated")},
		[]map[string]any{wtobFxOutboxNote(1, 3, projectTopic, projectTopic, text)}, []map[string]any{wtobFxOutboxNote(1, 3, projectTopic, projectTopic, text)})
	wtobFxExpect(t, "a second destination on a project event", false, wtobFxEffects(compareWToB, onProject, wtobWB10aAnswer))
	twice := build([]r4TableRow{wRow}, []r4TableRow{bRow}, []map[string]any{owner}, []map[string]any{owner, copied, wtobFxOutboxNote(3, 3, projectSubject, projectSubject, text)})
	wtobFxExpect(t, "two copies of one event", false, wtobFxEffects(compareWToB, twice, wtobWB10aAnswer))
	changed := build([]r4TableRow{wRow}, []r4TableRow{bRow}, []map[string]any{owner}, []map[string]any{owner, wtobFxOutboxNote(2, 3, projectSubject, projectSubject, `{"id":3,"type":"issue.closed"}`)})
	wtobFxExpect(t, "a copy whose payload differs", false, wtobFxEffects(compareWToB, changed, wtobWB10aAnswer))
	keyTopic := build([]r4TableRow{wRow}, []r4TableRow{bRow}, []map[string]any{owner}, []map[string]any{owner, wtobFxOutboxNote(2, 3, projectSubject, keyOnly, text)})
	wtobFxExpect(t, "a copy whose envelope topic is not its own subject", false, wtobFxEffects(compareWToB, keyTopic, wtobWB10aAnswer))
	stamped := func(note map[string]any, at time.Time) map[string]any {
		out := maps.Clone(note)
		out["stored_at"] = at.Format(time.RFC3339Nano)
		return out
	}
	at := wtobFxRWin.Start.Add(time.Second)
	if err := wtobFxSameCopy(stamped(owner, at), stamped(copied, at.Add(time.Millisecond)), "dispatch-3", projectSubject); err != nil {
		t.Errorf("a copy stored after the key-only publish it follows in the stream: %v", err)
	}
	if err := wtobFxSameCopy(stamped(owner, at), stamped(copied, at.Add(-time.Millisecond)), "dispatch-3", projectSubject); err == nil {
		t.Errorf("a copy stored before the key-only publish it follows in the stream must fail")
	}
	bOnly := build(nil, []r4TableRow{bRow}, nil, []map[string]any{owner, copied})
	wtobFxExpect(t, "a copy of an event only B wrote", false, wtobFxEffects(compareWToB, bOnly, wtobWB10aAnswer))

	t.Run("observation", func(t *testing.T) {
		row := func(dests any) r4TableRow {
			return r4TableRow{Key: "event=comment.created", Columns: map[string]any{"publish_error": nil, "published_destinations": dests}}
		}
		key, proj := "notifications.dispatch.issue.K-1.comment.created", "notifications.dispatch.issue.P.K-1.comment.created"
		build := func(bDests any, dests, copies int64) identifierWToBObservationCase {
			return identifierWToBObservationCase{Mode: compareWToB,
				W: r4Observation{Tables: map[string][]r4TableRow{"events": {row([]any{key})}}, Probes: map[string]int64{"published_dest_count": 1, "stored_event_copies": 1}},
				B: r4Observation{Tables: map[string][]r4TableRow{"events": {row(bDests)}}, Probes: map[string]int64{"published_dest_count": dests, "stored_event_copies": copies}}}
		}
		wtobFxExpect(t, "the observation's destination and counts", true, wtobFxR4(compareWToB, build([]any{key, proj}, 2, 2), wtobWB10aObservation))
		wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxR4(compareBToH, build([]any{key, proj}, 2, 2), wtobWB10aObservation))
		wtobFxExpect(t, "the project subject first", false, wtobFxR4(compareWToB, build([]any{proj, key}, 2, 2), wtobWB10aObservation))
		wtobFxExpect(t, "a count two higher", false, wtobFxR4(compareWToB, build([]any{key, proj}, 3, 2), wtobWB10aObservation))
		texts := identifierWToBObservationCase{Mode: compareWToB,
			W: r4Observation{Tables: map[string][]r4TableRow{"events": {row(`["notifications.dispatch.issue.<issue>.comment.created"]`)}}},
			B: r4Observation{Tables: map[string][]r4TableRow{"events": {row(`["notifications.dispatch.issue.<issue>.comment.created","notifications.dispatch.issue.P.<issue>.comment.created"]`)}}}}
		wtobFxExpect(t, "destinations held as JSON texts", true, wtobFxR4(compareWToB, texts, wtobWB10aObservation))

		const delivery, deliveryProject = "notifications.dispatch.issue.K-1.message.delivery", "notifications.dispatch.issue.P.K-1.message.delivery"
		receipt := func(table string, bDests any) identifierWToBObservationCase {
			row := func(dests any) r4TableRow {
				return r4TableRow{Key: "receipt=1", Columns: map[string]any{"type": "message.delivery", "published_destinations": dests}}
			}
			return identifierWToBObservationCase{Mode: compareWToB,
				W: r4Observation{Tables: map[string][]r4TableRow{table: {row([]any{delivery})}}},
				B: r4Observation{Tables: map[string][]r4TableRow{table: {row(bDests)}}}}
		}
		recorded := receipt("message.delivery", []any{delivery, deliveryProject})
		wtobFxExpect(t, "a receipt's destination", true, wtobFxR4(compareWToB, recorded, wtobWB10aObservation))
		wtobFxExpect(t, "a receipt's destination under a case's prefix", true,
			wtobFxR4(compareWToB, receipt("holder-bucket-open|comment.delivery", []any{delivery, deliveryProject}), wtobWB10aObservation))
		wtobFxExpect(t, "a receipt's destination in B-to-H", false, wtobFxR4(compareBToH, recorded, wtobWB10aObservation))
		wtobFxExpect(t, "a receipt's project subject first", false,
			wtobFxR4(compareWToB, receipt("message.delivery", []any{deliveryProject, delivery}), wtobWB10aObservation))
		wtobFxExpect(t, "a receipt's destination on another project's subject of another event", false,
			wtobFxR4(compareWToB, receipt("message.delivery", []any{delivery, "notifications.dispatch.issue.P.K-2.message.delivery"}), wtobWB10aObservation))
		wtobFxExpect(t, "the same destinations in a table of no receipts", false,
			wtobFxR4(compareWToB, receipt("message_deliveries", []any{delivery, deliveryProject}), wtobWB10aObservation))
	})
}

func wtobFxTestWB10b(t *testing.T) {
	const issue, project, kind = "K-1", "P", "issue.updated"
	keyOnly, projectSubject := contracts.LegacyDispatchIssueSubject(issue, kind), contracts.DispatchIssueSubject(project, issue, kind)
	tuple := func(source int64) r4TableRow {
		return wtobFxRow("seq=1", "added", nil, map[string]any{"seq": wtobFxNum(1), "from_kind": "issue", "from_id": issue, "kind": "state",
			"to_kind": "value", "to_id": "open", "source_event": wtobFxNum(source)})
	}
	build := func(bSource int64) identifierWToBCase {
		w := wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"events": {wtobFxIssueEvent(3, 1, issue, project, kind, keyOnly)}, "graph_tuples": {tuple(3)}},
			map[string][]map[string]any{"nats": {wtobFxOutboxNote(1, 3, keyOnly, keyOnly, `{"id":3}`)}}, nil)
		b := wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"events": {wtobFxIssueEvent(9, 1, issue, project, kind, keyOnly, projectSubject)}, "graph_tuples": {tuple(bSource)}},
			map[string][]map[string]any{"nats": {wtobFxOutboxNote(1, 9, keyOnly, keyOnly, `{"id":9}`), wtobFxOutboxNote(2, 9, projectSubject, projectSubject, `{"id":9}`)}}, nil)
		return identifierWToBCase{Mode: compareWToB, W: wtobFxNeutral(w, nil), B: wtobFxNeutral(b, nil)}
	}
	wtobFxExpect(t, "an event id column naming the paired row on each side", true, wtobFxEffects(compareWToB, build(9), wtobWB10aAnswer, wtobWB10bAnswer))
	wtobFxExpect(t, "a source_event naming another events row", false, wtobFxEffects(compareWToB, build(8), wtobWB10aAnswer, wtobWB10bAnswer))
}

func wtobFxTestWB10c(t *testing.T) {
	const issue, project = "K-1", "P"
	keyOnly := contracts.LegacyDispatchIssueSubject(issue, "marker")
	projectRead := contracts.DispatchIssueSubject(project, issue, "marker")
	sessions := wtobFxListenerCall(http.MethodGet, "/v1/sessions", map[string]any{"include": []any{"unresponsive"}})
	build := func(bCalls ...map[string]any) identifierWToBCase {
		w := wtobFxDelta(wtobFxLWin, nil, map[string][]map[string]any{"listener": {wtobFxInterestCall(keyOnly), sessions}}, map[string]int64{"listener_requests": 2})
		b := wtobFxDelta(wtobFxRWin, nil, map[string][]map[string]any{"listener": bCalls}, map[string]int64{"listener_requests": int64(len(bCalls))})
		b.Projects = map[string]string{issue: project}
		return identifierWToBCase{Mode: compareWToB, CaseID: "r4/roster/transient-subscriber", Answer: "subscribers|v1",
			W: wtobFxNeutral(w, nil), B: wtobFxNeutral(b, nil),
			Request: identifierWToBRequest{Method: http.MethodGet, Pattern: "/api/v1/issues/{key}/subscribers", Path: "/api/v1/issues/" + issue + "/subscribers"}}
	}
	good := build(wtobFxInterestCall(keyOnly), wtobFxInterestCall(projectRead), sessions)
	wtobFxExpect(t, "one added project-keyed read, the rest paired by position", true, wtobFxEffects(compareWToB, good, wtobWB10cAnswer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, good, wtobWB10cAnswer))
	wtobFxExpect(t, "a second project read", false, wtobFxEffects(compareWToB, build(wtobFxInterestCall(keyOnly), wtobFxInterestCall(projectRead), wtobFxInterestCall(projectRead), sessions), wtobWB10cAnswer))
	wtobFxExpect(t, "a read for another issue", false, wtobFxEffects(compareWToB, build(wtobFxInterestCall(keyOnly), wtobFxInterestCall(contracts.DispatchIssueSubject(project, "K-2", "marker")), sessions), wtobWB10cAnswer))
	wtobFxExpect(t, "B lacking W's sessions call", false, wtobFxEffects(compareWToB, build(wtobFxInterestCall(keyOnly), wtobFxInterestCall(projectRead)), wtobWB10cAnswer))
}

// wtobFxRefused is a write W's scope gate refused and B handled, as WB-11b's tests vary it.
type wtobFxRefused struct {
	method, pattern, path string
	credential            identifierCredentialKind
	body, key, query      string
	proved                string
	prefer                bool
	wAnswer, bAnswer      identifierObservedAnswer
	bTables               map[string][]r4TableRow
	xmins                 map[string]map[string]map[string]string
	bCalls                map[string][]map[string]any
	bProbes               map[string]int64
	wTables               map[string][]r4TableRow
	tokens                []identifierWindowToken
	projects              map[string]string
	after                 map[string]identifierSnapshotTable
	fixture               identifierWToBFixture
}

func (f wtobFxRefused) build() identifierWToBCase {
	wTables := map[string][]r4TableRow{}
	for table := range f.bTables {
		if table != "artifact_deletions" {
			wTables[table] = []r4TableRow{}
		}
	}
	maps.Copy(wTables, f.wTables)
	wCalls := map[string][]map[string]any{}
	for log := range f.bCalls {
		wCalls[log] = []map[string]any{}
	}
	wProbes := map[string]int64{}
	for probe := range f.bProbes {
		wProbes[probe] = 0
	}
	w := wtobFxDelta(wtobFxLWin, wTables, wCalls, wProbes)
	b := wtobFxDelta(wtobFxRWin, f.bTables, f.bCalls, f.bProbes)
	b.XMins, b.Tokens, b.Projects = f.xmins, f.tokens, f.projects
	wAnswer, bAnswer := f.wAnswer, f.bAnswer
	wAnswer.RequestEffects, wAnswer.Window = w, w.Window
	bAnswer.RequestEffects, bAnswer.Window = b, b.Window
	if wAnswer.Sent == nil {
		wAnswer.Sent = &identifierSentRequest{Method: f.method, Pattern: f.pattern, Path: f.path}
	}
	return identifierWToBCase{Mode: compareWToB, W: wAnswer, B: bAnswer, RightAfter: f.after, Fixture: f.fixture,
		Request: identifierWToBRequest{Method: f.method, Pattern: f.pattern, Path: f.path, RawQuery: f.query, Body: []byte(f.body),
			IdempotencyKey: f.key, Prefer: f.prefer, Credential: f.credential, ProvedSession: f.proved}}
}

func wtobFxScopeRefusal() identifierObservedAnswer {
	return wtobFxAnswer("", http.StatusForbidden, `{"code":"OAUTH_SCOPE_REQUIRED","error":"`+identifierWToBScopeRefusalText+`"}`+"\n",
		http.Header{"Www-Authenticate": {`Bearer error="insufficient_scope", scope="person"`}, "Content-Type": {"application/json"}}, nil, nil)
}

// wtobFxRename is a session's rename of document doc-1 W refused and B made: its artifact.renamed
// event, the document's row advanced by it and the search row the search items worker wrote for
// it, one publish of the event and its interests read. The write's own transaction is 800, the
// outbox's statement 900 and the worker's 850.
func wtobFxRenameCase() wtobFxRefused {
	const docTopic = "notifications.dispatch.document.P.plan.artifact.renamed"
	event := wtobFxRow("id=7", "added", nil, map[string]any{"id": wtobFxNum(7), "artifact_id": "doc-1", "issue_key": nil, "project_key": "P",
		"seq": wtobFxNum(5), "type": "artifact.renamed", "actor": map[string]any{"kind": "session", "id": "sess-a"}, "published_destinations": []any{docTopic}})
	return wtobFxRefused{
		method: http.MethodPatch, pattern: "/api/v1/artifacts/{id}", path: "/api/v1/artifacts/doc-1", credential: credSharedAgent,
		body:    `{"actor":{"kind":"session","id":"sess-a"},"name":"New"}`,
		wAnswer: wtobFxScopeRefusal(),
		bAnswer: wtobFxAnswer(http.MethodPatch, http.StatusOK, `{"id":"doc-1","name":"New"}`+"\n", http.Header{"Content-Type": {"application/json"}}, nil, nil),
		bTables: map[string][]r4TableRow{
			"events":       {event},
			"artifacts":    {wtobFxRow("id=doc-1", "changed", map[string]any{"id": "doc-1", "name": "Old", "last_seq": wtobFxNum(4)}, map[string]any{"id": "doc-1", "name": "New", "last_seq": wtobFxNum(5)})},
			"search_items": {wtobFxRow("kind=document,id=doc-1", "added", nil, map[string]any{"kind": "document", "id": "doc-1", "name": "New"})},
		},
		xmins: map[string]map[string]map[string]string{
			"events": {"id=7": {"after": "900"}}, "artifacts": {"id=doc-1": {"before": "700", "after": "800"}}, "search_items": {"kind=document,id=doc-1": {"after": "850"}},
		},
		bCalls: map[string][]map[string]any{
			"nats":     {wtobFxOutboxNote(1, 7, docTopic, docTopic, `{"id":7,"type":"artifact.renamed"}`)},
			"listener": {wtobFxInterestCall(docTopic)},
		},
		bProbes: map[string]int64{"nats_stream_head": 1, "listener_requests": 1},
	}
}

// keyed is f sent under key k, with B's echo and the request_keys row B stores for it.
func (f wtobFxRefused) keyed(headers map[string]any) wtobFxRefused {
	f.key = "k"
	f.bAnswer.Header = f.bAnswer.Header.Clone()
	f.bAnswer.Header.Set("Idempotency-Key", "k")
	f.bTables = wtobFxClonedTables(f.bTables)
	f.bTables["request_keys"] = []r4TableRow{wtobFxRow("idempotency_key=k,login=agent", "added", nil, map[string]any{
		"idempotency_key": "k", "login": "agent", "status": wtobFxNum(int64(f.bAnswer.Status)), "response": identifierEffectPayload(f.bAnswer.Body), "headers": headers,
	})}
	return f
}

func wtobFxStoredHeadersOf(v1 bool, vary []any, extra map[string]any) map[string]any {
	out := map[string]any{"Idempotency-Key": []any{"k"}, "X-Content-Type-Options": []any{"nosniff"}, "Vary": vary}
	if v1 {
		out["Link"], out["Deprecation"] = []any{`</api/v2>; rel="successor-version"`}, []any{"@1795824000"}
	} else {
		out["Link"] = []any{`</api/v2/openapi>; rel="service-desc"`}
	}
	maps.Copy(out, extra)
	return out
}

func wtobFxTestWB11b(t *testing.T) {
	twoLines := []any{"Accept-Encoding", "Dispatch-Trees"}
	rename := wtobFxRenameCase()
	expect := func(name string, pass bool, f wtobFxRefused) {
		t.Helper()
		wtobFxExpect(t, name, pass, wtobFxEffects(compareWToB, f.build(), wtobWB11bAnswer))
	}
	expect("rename/every effect of the write", true, rename)
	wtobFxExpect(t, "rename/the same rules in B-to-H", false, wtobFxEffects(compareBToH, rename.build(), wtobWB11bAnswer))
	jsonType := map[string]any{"Content-Type": []any{"application/json"}}
	expect("rename/keyed: the echo and the stored answer", true, rename.keyed(wtobFxStoredHeadersOf(true, twoLines, jsonType)))
	withPreference := rename
	withPreference.prefer = true
	expect("rename/an object write sent with the preference", true, withPreference)
	expect("rename/keyed: a stored header WB-4a does not name", false, rename.keyed(wtobFxStoredHeadersOf(true, twoLines, map[string]any{"Content-Type": []any{"application/json"}, "Etag": []any{`"x"`}})))
	expect("rename/keyed: the private recipients header beside an object", false, rename.keyed(wtobFxStoredHeadersOf(true, twoLines, map[string]any{"Content-Type": []any{"application/json"}, wtobFxStoredRecipients: []any{`{"known":true,"items":[],"event_ids":[7]}`}})))

	otherDoc := rename
	otherDoc.bTables = wtobFxClonedTables(rename.bTables)
	otherDoc.bTables["search_items"] = append(otherDoc.bTables["search_items"], wtobFxRow("kind=document,id=doc-2", "added", nil, map[string]any{"kind": "document", "id": "doc-2"}))
	expect("rename/a search row of another document", false, otherDoc)
	commentRow := rename
	commentRow.bTables = wtobFxClonedTables(rename.bTables)
	commentRow.bTables["search_items"] = append(commentRow.bTables["search_items"], wtobFxRow("kind=comment,id=doc-1", "added", nil, map[string]any{"kind": "comment", "id": "doc-1"}))
	expect("rename/a search row of a kind no key records", false, commentRow)
	unrecorded := rename
	unrecorded.bTables = wtobFxClonedTables(rename.bTables)
	unrecorded.bTables["document_blocks"] = []r4TableRow{wtobFxRow("artifact_id=doc-1,block=b1", "added", nil, map[string]any{"artifact_id": "doc-1", "block": "b1"})}
	expect("rename/a worker's row of a table no key records for it", false, unrecorded)
	deleted := rename
	deleted.bTables = wtobFxClonedTables(rename.bTables)
	deleted.bTables["search_items"] = append(deleted.bTables["search_items"], wtobFxRow("kind=document,id=doc-1", "deleted", map[string]any{"kind": "document", "id": "doc-1"}, nil))
	expect("rename/a deletion, whose transaction no image holds", false, deleted)
	unadvanced := rename
	unadvanced.xmins = map[string]map[string]map[string]string{"events": rename.xmins["events"], "search_items": rename.xmins["search_items"]}
	expect("rename/no transaction id of the owner row", false, unadvanced)

	withCalls := func(nats, listener []map[string]any, listenerRequests int64) wtobFxRefused {
		f := rename
		f.bCalls = map[string][]map[string]any{"nats": nats, "listener": listener}
		f.bProbes = map[string]int64{"nats_stream_head": int64(len(nats)), "listener_requests": listenerRequests}
		return f
	}
	docTopic := "notifications.dispatch.document.P.plan.artifact.renamed"
	publish := rename.bCalls["nats"][0]
	read := rename.bCalls["listener"][0]
	expect("rename/a publish of an event outside the write's", false, withCalls([]map[string]any{publish, wtobFxOutboxNote(2, 8, docTopic, docTopic, `{"id":8}`)}, []map[string]any{read}, 1))
	expect("rename/a second copy of one publish", false, withCalls([]map[string]any{publish, wtobFxOutboxNote(2, 7, docTopic, docTopic, `{"id":7,"type":"artifact.renamed"}`)}, []map[string]any{read}, 1))
	expect("rename/an interests read of a subject no publish of the write carries", false, withCalls([]map[string]any{publish}, []map[string]any{read, wtobFxInterestCall("notifications.dispatch.issue.K-9.issue.updated")}, 2))
	expect("rename/a listener request count above the write's calls", false, withCalls([]map[string]any{publish}, []map[string]any{read}, 2))
	unheaded := wtobFxOutboxNote(1, 7, docTopic, docTopic, `{"id":7,"type":"artifact.renamed"}`)
	delete(unheaded["headers"].(map[string]any), "Nats-Expected-Stream")
	expect("rename/a copy without the stream requirement", false, withCalls([]map[string]any{unheaded}, []map[string]any{read}, 1))

	accepted := rename
	accepted.wAnswer = wtobFxAnswer(http.MethodPatch, http.StatusOK, `{"id":"doc-1"}`+"\n", nil, nil, nil)
	expect("rename/W answered 2xx: the entry is not chosen", false, accepted)
	wEvent := rename
	wEvent.wTables = map[string][]r4TableRow{"events": rename.bTables["events"]}
	expect("rename/W's window holds an events row", false, wEvent)
	otherActor := rename
	otherActor.body = `{"actor":{"kind":"session","id":"sess-b"},"name":"New"}`
	expect("rename/an events row whose actor is not the request's", false, otherActor)
	ownedByShared := rename
	ownedByShared.bTables = wtobFxClonedTables(rename.bTables)
	ownedEvent := wtobFxRow("id=7", "added", nil, maps.Clone(wtobFxImage(rename.bTables["events"][0], "after")))
	ownedEvent.Columns["after"].(map[string]any)["actor"] = map[string]any{"kind": "session", "id": "sess-a", "owner": "ada@example.test"}
	ownedByShared.bTables["events"] = []r4TableRow{ownedEvent}
	expect("rename/a shared token's session actor that carries an owner", false, ownedByShared)
	readToken := func(owner string) wtobFxRefused {
		f := rename
		f.credential = credPersonalRead
		f.tokens = []identifierWindowToken{{ID: "tok-r", Owner: "ada@example.test", Name: "idref-read", Scopes: []string{"read", "write"}, ReadOnly: true}}
		f.bTables = wtobFxClonedTables(rename.bTables)
		event := wtobFxRow("id=7", "added", nil, maps.Clone(wtobFxImage(rename.bTables["events"][0], "after")))
		event.Columns["after"].(map[string]any)["actor"] = map[string]any{"kind": "session", "id": "sess-a", "owner": owner}
		f.bTables["events"] = []r4TableRow{event}
		return f
	}
	expect("rename/a read token's session actor owned by the token's owner", true, readToken("ada@example.test"))
	expect("rename/a read token's session actor owned by another person", false, readToken("bob@example.test"))
	actorCase := func(credential identifierCredentialKind, proved, body string, actor map[string]any) wtobFxRefused {
		f := rename
		f.credential, f.proved, f.body = credential, proved, body
		f.bTables = wtobFxClonedTables(rename.bTables)
		event := wtobFxRow("id=7", "added", nil, maps.Clone(wtobFxImage(rename.bTables["events"][0], "after")))
		event.Columns["after"].(map[string]any)["actor"] = actor
		f.bTables["events"] = []r4TableRow{event}
		return f
	}
	originBody := `{"actor":{"kind":"session","id":"sess-a","origin":{"host":"h1","cwd":"/w"}},"name":"New"}`
	expect("rename/the body's origin", true, actorCase(credSharedAgent, "", originBody,
		map[string]any{"kind": "session", "id": "sess-a", "origin": map[string]any{"host": "h1", "cwd": "/w"}}))
	crBody := `{"actor":{"kind":"session","id":"sess-a","origin":{"host":"h\r1","cwd":"/w"}},"name":"New"}`
	expect("rename/an origin holding a carriage return, even rewritten with a line feed: a gap", false, actorCase(credSharedAgent, "", crBody,
		map[string]any{"kind": "session", "id": "sess-a", "origin": map[string]any{"host": "h\n1", "cwd": "/w"}}))
	expect("rename/an origin the body did not send", false, actorCase(credSharedAgent, "", rename.body,
		map[string]any{"kind": "session", "id": "sess-a", "origin": map[string]any{"host": "h"}}))
	expect("rename/a session actor with a service", false, actorCase(credSharedAgent, "", rename.body,
		map[string]any{"kind": "session", "id": "sess-a", "service": "system:serviceaccount:e2e:other"}))
	expect("rename/a broker token's write: a gap", false, actorCase(credBrokerPerson, "sess-a", `{"name":"New"}`,
		map[string]any{"kind": "session", "id": "sess-a", "owner": "ada@example.test", "proven": true,
			"act": map[string]any{"session": "sess-a", "session_proven": true, "scopes": []any{"person"}}}))
	expect("rename/a shared token whose body names no session actor: a gap", false, actorCase(credSharedAgent, "sess-a", `{"name":"New"}`,
		map[string]any{"kind": "session", "id": "sess-a"}))

	t.Run("person-token-restore", func(t *testing.T) {
		token := identifierWindowToken{ID: "tok-1", Owner: "ada@example.test", Name: "idref-person", Scopes: []string{"person"}}
		person := map[string]any{"kind": "user", "id": "ada@example.test", "proven": true, "act": map[string]any{"scopes": []any{"person"}, "token_id": "tok-1", "token_name": "idref-person"}}
		mark := wtobFxRow("artifact_id=doc-1", "changed",
			map[string]any{"artifact_id": "doc-1", "deleted_at": wtobFxLWin.Start.Format(time.RFC3339Nano), "deleted_by": person, "delete_count": wtobFxNum(1)},
			map[string]any{"artifact_id": "doc-1", "deleted_at": nil, "deleted_by": nil, "delete_count": wtobFxNum(1)})
		restore := func(actor map[string]any) wtobFxRefused {
			return wtobFxRefused{
				method: http.MethodPost, pattern: "/api/v1/artifacts/{id}/restores", path: "/api/v1/artifacts/doc-1/restores", credential: credPersonalPerson,
				wAnswer: wtobFxAnswer(http.MethodPost, http.StatusNotFound, `{"code":"NOT_FOUND","error":"no route for POST /api/v1/artifacts/doc-1/restores","hint":"GET /api/v1 lists every route"}`+"\n", nil, nil, nil),
				bAnswer: wtobFxAnswer(http.MethodPost, http.StatusOK, `{"id":"doc-1"}`+"\n", http.Header{"Content-Type": {"application/json"}}, nil, nil),
				bTables: map[string][]r4TableRow{
					"events": {wtobFxRow("id=7", "added", nil, map[string]any{"id": wtobFxNum(7), "artifact_id": "doc-1", "project_key": "P", "seq": wtobFxNum(5),
						"type": "artifact.restored", "actor": actor, "published_destinations": []any{}})},
					"artifacts":          {wtobFxRow("id=doc-1", "changed", map[string]any{"id": "doc-1", "last_seq": wtobFxNum(4)}, map[string]any{"id": "doc-1", "last_seq": wtobFxNum(5)})},
					"artifact_deletions": {mark},
				},
				xmins: map[string]map[string]map[string]string{"events": {"id=7": {"after": "800"}}, "artifacts": {"id=doc-1": {"after": "800"}},
					"artifact_deletions": {"artifact_id=doc-1": {"after": "800"}}},
				tokens: []identifierWindowToken{token},
			}
		}
		wtobFxExpect(t, "the person behind a personal token, its deletion mark cleared", true, wtobFxEffects(compareWToB, restore(person).build(), wtobWB11bAnswer))
		notified := func(dests ...any) wtobFxRefused {
			f := restore(person)
			f.bTables = wtobFxClonedTables(f.bTables)
			after := maps.Clone(wtobFxImage(f.bTables["events"][0], "after"))
			after["notify"], after["published_destinations"] = true, dests
			f.bTables["events"] = []r4TableRow{wtobFxRow("id=7", "added", nil, after)}
			return f
		}
		const restoredTopic = "notifications.dispatch.document.P.plan.artifact.restored"
		wtobFxExpect(t, "a person's notifying event on its owner topic alone", true, wtobFxEffects(compareWToB, notified(restoredTopic).build(), wtobWB11bAnswer))
		wtobFxExpect(t, "a person's notifying event with a Notify route: a gap", false, wtobFxEffects(compareWToB,
			notified(restoredTopic, contracts.LegacyAgentSubject("sess-z")).build(), wtobWB11bAnswer))
		cookie := restore(map[string]any{"kind": "user", "id": "ada@example.test", "proven": true})
		cookie.credential = credPersonCookie
		wtobFxExpect(t, "a person cookie's restore: no entry", false, wtobFxEffects(compareWToB, cookie.build(), wtobWB11bAnswer))
		wtobFxExpect(t, "a session actor where the token proves no session", false, wtobFxEffects(compareWToB, restore(map[string]any{"kind": "session", "id": "sess-a"}).build(), wtobWB11bAnswer))
		kept := restore(person)
		kept.bTables = wtobFxClonedTables(kept.bTables)
		kept.bTables["artifact_deletions"] = []r4TableRow{wtobFxRow("artifact_id=doc-1", "changed", mark.Columns["before"].(map[string]any),
			map[string]any{"artifact_id": "doc-1", "deleted_at": nil, "deleted_by": nil, "delete_count": wtobFxNum(2)})}
		wtobFxExpect(t, "a restore that changes the delete count", false, wtobFxEffects(compareWToB, kept.build(), wtobWB11bAnswer))

		pendingImage := func(doc string) map[string]any {
			return map[string]any{"artifact_id": doc, "last_actor": map[string]any{"kind": "session", "id": "sess-c"}, "last_person": nil,
				"marked_at": wtobFxLWin.Start.Format(time.RFC3339Nano), "tried_at": nil}
		}
		// pending is the person's restore whose B window holds rows as its doc_settlements_pending
		// changes, each of the write's transaction where it has an after image.
		pending := func(rows ...r4TableRow) wtobFxRefused {
			f := restore(person)
			f.bTables = wtobFxClonedTables(f.bTables)
			f.bTables["doc_settlements_pending"] = rows
			f.xmins = maps.Clone(f.xmins)
			f.xmins["doc_settlements_pending"] = map[string]map[string]string{}
			for _, row := range rows {
				f.xmins["doc_settlements_pending"][row.Key] = map[string]string{"after": "800"}
			}
			return f
		}
		settled := wtobFxRow("artifact_id=doc-1", "deleted", pendingImage("doc-1"), nil)
		expect := func(name string, pass bool, f wtobFxRefused) {
			t.Helper()
			wtobFxExpect(t, name, pass, wtobFxEffects(compareWToB, f.build(), wtobWB11bAnswer))
		}
		expect("the restored document's pending row, settled", true, pending(settled))
		expect("a deleted pending row of another document", false, pending(wtobFxRow("artifact_id=doc-2", "deleted", pendingImage("doc-2"), nil)))
		expect("an added pending row of the restored document", false, pending(wtobFxRow("artifact_id=doc-1", "added", nil, pendingImage("doc-1"))))
		expect("the settled row beside another document's added pending row", false, pending(settled, wtobFxRow("artifact_id=doc-2", "added", nil, pendingImage("doc-2"))))
		marked := pendingImage("doc-1")
		marked["marked_at"] = wtobFxRWin.Start.Add(time.Second).Format(time.RFC3339Nano)
		expect("the restored document's pending row marked again and kept", false, pending(wtobFxRow("artifact_id=doc-1", "changed", pendingImage("doc-1"), marked)))
		refused := pending(settled)
		refused.bAnswer = wtobFxAnswer(http.MethodPost, http.StatusBadRequest, `{"code":"ACTOR_KIND","error":"bearer callers require actor.kind session"}`+"\n",
			http.Header{"Content-Type": {"application/json"}}, nil, nil)
		refused.bTables = map[string][]r4TableRow{"doc_settlements_pending": {settled}}
		expect("the settled row on a restore B refused", false, refused)

		queried := func(query, recorded string) wtobFxRefused {
			act := map[string]any{"scopes": []any{"person"}, "token_id": "tok-1", "token_name": "idref-person"}
			if recorded != "" {
				act["session"] = recorded
			}
			f := restore(map[string]any{"kind": "user", "id": "ada@example.test", "proven": true, "act": act})
			f.query = query
			return f
		}
		expect("the session parameter's session", true, queried("session=sess-a", "sess-a"))
		expect("a leading lone CR in the session parameter, recorded trimmed", true, queried("session=%0Dsess-a", "sess-a"))
		expect("a trailing lone CR in the session parameter, recorded trimmed", true, queried("session=sess-a%0D", "sess-a"))
		expect("an interior lone CR in the session parameter, recorded as sent", true, queried("session=sess%0Da", "sess\ra"))
		expect("a session parameter that is a lone CR alone, recorded as no session", true, queried("session=%0D", ""))
		expect("a leading lone CR in the session parameter, recorded as sent", false, queried("session=%0Dsess-a", "\rsess-a"))
		expect("a trailing lone CR in the session parameter, recorded as sent", false, queried("session=sess-a%0D", "sess-a\r"))
		expect("a session parameter that is a lone CR alone, recorded as a session", false, queried("session=%0D", "\r"))
		expect("a session other than the parameter's", false, queried("session=sess-a", "sess-b"))
		expect("a session where the request names none", false, queried("", "sess-a"))
	})

	t.Run("own-removal", func(t *testing.T) {
		const issue = "K-1"
		keyOnly := contracts.LegacyDispatchIssueSubject(issue, "subscription.removed")
		agent := contracts.LegacyAgentSubject("sess-a")
		actor := map[string]any{"kind": "session", "id": "sess-a"}
		removal := func(status int, body string) wtobFxRefused {
			f := wtobFxRefused{
				method: http.MethodDelete, pattern: "/api/v2/issues/{key}/subscribers/{session_id}", path: "/api/v2/issues/" + issue + "/subscribers/sess-a",
				credential: credSharedAgent, proved: "sess-a", body: `{"actor":{"kind":"session","id":"sess-a"}}`,
				wAnswer: wtobFxScopeRefusal(), bAnswer: wtobFxAnswer(http.MethodDelete, status, body, nil, nil, nil),
				bTables: map[string][]r4TableRow{"events": {}, "issues": {}},
				bCalls:  map[string][]map[string]any{"nats": {}, "listener": {wtobFxListenerCall(http.MethodGet, "/v1/interests/sess-a", nil)}},
				bProbes: map[string]int64{"nats_stream_head": 0, "listener_requests": 1},
			}
			if status == http.StatusNotFound {
				f.bAnswer.Header = http.Header{"Content-Type": {"application/json"}}
			}
			return f
		}
		notSubscribed := `{"code":"SUBSCRIBER_NOT_FOUND","error":"session is not subscribed"}` + "\n"
		wtobFxExpect(t, "a 404 removal's interest read and no event", true, wtobFxEffects(compareWToB, removal(http.StatusNotFound, notSubscribed).build(), wtobWB11bAnswer))
		another := removal(http.StatusNotFound, notSubscribed)
		another.body = `{"actor":{"kind":"session","id":"sess-b"}}`
		wtobFxExpect(t, "a removal of a session other than the one the body's actor names", false, wtobFxEffects(compareWToB, another.build(), wtobWB11bAnswer))
		minted := removal(http.StatusNotFound, notSubscribed)
		minted.proved = "sess-minted"
		wtobFxExpect(t, "an own removal by an agent token the harness minted for another session", true, wtobFxEffects(compareWToB, minted.build(), wtobWB11bAnswer))
		twoReads := removal(http.StatusNotFound, notSubscribed)
		twoReads.bCalls = map[string][]map[string]any{"nats": {}, "listener": {twoReads.bCalls["listener"][0], twoReads.bCalls["listener"][0]}}
		twoReads.bProbes = map[string]int64{"nats_stream_head": 0, "listener_requests": 2}
		wtobFxExpect(t, "a 404 removal that read the interests twice", false, wtobFxEffects(compareWToB, twoReads.build(), wtobWB11bAnswer))
		keptRefusal := removal(http.StatusNotFound, notSubscribed).keyed(wtobFxStoredHeadersOf(false, twoLines, map[string]any{"Content-Type": []any{"application/json"}}))
		wtobFxExpect(t, "a kept 404 with WB-4a's headers", true, wtobFxEffects(compareWToB, keptRefusal.build(), wtobWB11bAnswer))
		privateRefusal := removal(http.StatusNotFound, notSubscribed).keyed(wtobFxStoredHeadersOf(false, twoLines,
			map[string]any{"Content-Type": []any{"application/json"}, wtobFxStoredRecipients: []any{`{"known":true,"items":[],"event_ids":[]}`}}))
		wtobFxExpect(t, "a kept 404 with the private recipients header", false, wtobFxEffects(compareWToB, privateRefusal.build(), wtobWB11bAnswer))

		completed := func() wtobFxRefused {
			f := removal(http.StatusNoContent, "")
			payload := map[string]any{"session_id": "sess-a", "by": actor, "topics": []any{"notifications.dispatch.issue.K-1.>"}}
			f.bTables = map[string][]r4TableRow{
				"events": {
					wtobFxRow("id=11", "added", nil, map[string]any{"id": wtobFxNum(11), "issue_key": issue, "artifact_id": nil, "seq": wtobFxNum(6),
						"type": "subscription.remove_requested", "actor": actor, "payload": payload, "published_destinations": []any{}}),
					wtobFxRow("id=12", "added", nil, map[string]any{"id": wtobFxNum(12), "issue_key": issue, "artifact_id": nil, "seq": wtobFxNum(7),
						"type": "subscription.removed", "actor": actor, "payload": payload, "published_destinations": []any{keyOnly}}),
				},
				"issues": {wtobFxRow("key=K-1", "changed", map[string]any{"key": issue, "last_seq": wtobFxNum(5)}, map[string]any{"key": issue, "last_seq": wtobFxNum(7)})},
			}
			f.xmins = map[string]map[string]map[string]string{"events": {"id=11": {"after": "801"}, "id=12": {"after": "900"}}, "issues": {"key=K-1": {"after": "802"}}}
			f.bCalls = map[string][]map[string]any{
				"nats": {wtobFxOutboxNote(1, 12, keyOnly, keyOnly, `{"id":12}`)},
				"listener": {wtobFxListenerCall(http.MethodGet, "/v1/interests/sess-a", nil), wtobFxListenerCall(http.MethodPost, "/v1/interests/unsubscribe", nil),
					wtobFxInterestCall(keyOnly)},
			}
			f.bProbes = map[string]int64{"nats_stream_head": 1, "listener_requests": 3}
			// The removal publishes subscription.removed alone; its request event goes unpublished
			// (unsubscribeSession, api/subscribers.go:695-706 at B), so the case predicts the one.
			f.fixture = identifierWToBFixture{Predicted: map[string]identifierWToBPrediction{"": wtobPredictEvents(wtobPredictedEventOf("subscription.removed"))}}
			return f
		}
		wtobFxExpect(t, "a removal's two transactions, its copies and its listener calls", true, wtobFxEffects(compareWToB, completed().build(), wtobWB11bAnswer))
		toAgent := completed()
		toAgent.bTables = wtobFxClonedTables(toAgent.bTables)
		removedRow := maps.Clone(wtobFxImage(toAgent.bTables["events"][1], "after"))
		removedRow["published_destinations"] = []any{keyOnly, agent}
		toAgent.bTables["events"] = []r4TableRow{toAgent.bTables["events"][0], wtobFxRow("id=12", "added", nil, removedRow)}
		toAgent.bCalls = map[string][]map[string]any{"nats": {toAgent.bCalls["nats"][0], wtobFxOutboxNote(2, 12, agent, keyOnly, `{"id":12}`)}, "listener": toAgent.bCalls["listener"]}
		toAgent.bProbes = map[string]int64{"nats_stream_head": 2, "listener_requests": 3}
		wtobFxExpect(t, "a removal's copy on the removed session's agent subject: a gap", false, wtobFxEffects(compareWToB, toAgent.build(), wtobWB11bAnswer))
		noUnsubscribe := completed()
		noUnsubscribe.bCalls = map[string][]map[string]any{"nats": noUnsubscribe.bCalls["nats"], "listener": {noUnsubscribe.bCalls["listener"][0], noUnsubscribe.bCalls["listener"][2]}}
		noUnsubscribe.bProbes = map[string]int64{"nats_stream_head": 1, "listener_requests": 2}
		wtobFxExpect(t, "a removal that recorded its request but did not unsubscribe", false, wtobFxEffects(compareWToB, noUnsubscribe.build(), wtobWB11bAnswer))
		preferred := completed()
		preferred.prefer = true
		wtobFxExpect(t, "a 204 removal sent with the preference: no entry", false, wtobFxEffects(compareWToB, preferred.build(), wtobWB11bAnswer))
		untrimmed := completed()
		untrimmed.body = `{"actor":{"kind":"session","id":"sess-a\r"}}`
		untrimmed.bTables = wtobFxClonedTables(untrimmed.bTables)
		for i, row := range untrimmed.bTables["events"] {
			after := maps.Clone(wtobFxImage(row, "after"))
			after["actor"] = map[string]any{"kind": "session", "id": "sess-a\r"}
			untrimmed.bTables["events"][i] = wtobFxRow(row.Key, "added", nil, after)
		}
		wtobFxExpect(t, "an own removal whose events carry the body's session untrimmed", false, wtobFxEffects(compareWToB, untrimmed.build(), wtobWB11bAnswer))

		snapshot := `{"known":true,"items":[],"event_ids":[12]}`
		kept := func(vary []any, private any) wtobFxRefused {
			extra := map[string]any{}
			if private != nil {
				extra[wtobFxStoredRecipients] = private
			}
			return completed().keyed(wtobFxStoredHeadersOf(false, vary, extra))
		}
		merged := []any{wtobFxVaryMerged}
		wtobFxExpect(t, "a kept 204 with the merged Vary and the snapshot naming the subscription.removed event alone", true, wtobFxEffects(compareWToB, kept(merged, []any{snapshot}).build(), wtobWB11bAnswer))
		wtobFxExpect(t, "a kept 204 without the private recipients header", false, wtobFxEffects(compareWToB, kept(merged, nil).build(), wtobWB11bAnswer))
		for _, tc := range []struct{ name, snapshot string }{
			{"a kept 204 whose snapshot names the removal's request", `{"known":true,"items":[],"event_ids":[11,12]}`},
			{"a kept 204 whose snapshot names the request alone", `{"known":true,"items":[],"event_ids":[11]}`},
			{"a kept 204 whose snapshot names no event", `{"known":true,"items":[],"event_ids":[]}`},
			{"a kept 204 whose snapshot calls its audience unknown", `{"known":false,"items":[],"event_ids":[12]}`},
			{"a kept 204 whose snapshot routes to the removed session", `{"known":true,"items":[{"kind":"session","id":"sess-a","state":"routed"}],"event_ids":[12]}`},
			{"a kept 204 whose snapshot names another item", `{"known":true,"items":[{"kind":"session","id":"sess-b","state":"routed"}],"event_ids":[12]}`},
		} {
			wtobFxExpect(t, tc.name, false, wtobFxEffects(compareWToB, kept(merged, []any{tc.snapshot}).build(), wtobWB11bAnswer))
		}
		wtobFxExpect(t, "a kept 204 whose snapshot is two lines", false, wtobFxEffects(compareWToB, kept(merged, []any{snapshot, snapshot}).build(), wtobWB11bAnswer))
		wtobFxExpect(t, "a kept 204 whose Vary is two lines", false, wtobFxEffects(compareWToB, kept(twoLines, []any{snapshot}).build(), wtobWB11bAnswer))
	})

	t.Run("document-delete", func(t *testing.T) {
		const docTopic = "notifications.dispatch.document.P.plan.artifact.removed"
		actor := map[string]any{"kind": "session", "id": "sess-a"}
		del := wtobFxRefused{
			method: http.MethodDelete, pattern: "/api/v1/artifacts/{id}", path: "/api/v1/artifacts/doc-1", credential: credSharedAgent,
			body:    `{"actor":{"kind":"session","id":"sess-a"}}`,
			wAnswer: wtobFxScopeRefusal(),
			bAnswer: wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, nil, nil),
			bTables: map[string][]r4TableRow{
				"events": {wtobFxRow("id=7", "added", nil, map[string]any{"id": wtobFxNum(7), "artifact_id": "doc-1", "project_key": "P", "seq": wtobFxNum(5),
					"type": "artifact.removed", "actor": actor, "published_destinations": []any{docTopic}})},
				"artifacts": {wtobFxRow("id=doc-1", "changed", map[string]any{"id": "doc-1", "last_seq": wtobFxNum(4)}, map[string]any{"id": "doc-1", "last_seq": wtobFxNum(5)})},
				"artifact_deletions": {wtobFxRow("artifact_id=doc-1", "added", nil, map[string]any{"artifact_id": "doc-1",
					"deleted_at": wtobFxRWin.Start.Add(time.Second).Format(time.RFC3339Nano), "deleted_by": actor, "delete_count": wtobFxNum(1)})},
				"question_document_revisions": {wtobFxRow("q1", "added", nil, map[string]any{"artifact_id": "doc-1", "weight": wtobFxNum(1)})},
			},
			xmins: map[string]map[string]map[string]string{"events": {"id=7": {"after": "900"}}, "artifacts": {"id=doc-1": {"after": "800"}},
				"artifact_deletions": {"artifact_id=doc-1": {"after": "800"}}, "question_document_revisions": {"q1": {"after": "800"}}},
			bCalls: map[string][]map[string]any{
				"nats":     {wtobFxOutboxNote(1, 7, docTopic, docTopic, `{"id":7,"type":"artifact.removed"}`)},
				"listener": {wtobFxInterestCall(docTopic)},
			},
			bProbes: map[string]int64{"nats_stream_head": 1, "listener_requests": 1},
		}
		wtobFxExpect(t, "an unkeyed delete's effects", true, wtobFxEffects(compareWToB, del.build(), wtobWB11bAnswer))
		ownRemovalValue := expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{7}}
		for _, version := range []string{"v1", "v2"} {
			f := del
			f.pattern, f.path = "/api/"+version+"/artifacts/{id}", "/api/"+version+"/artifacts/doc-1"
			keyed := f.keyed(wtobFxStoredHeadersOf(version == "v1", []any{wtobFxVaryMerged}, map[string]any{wtobFxStoredRecipients: []any{`{"known":true,"items":[],"event_ids":[7]}`}}))
			c := keyed.build()
			c.Shape = wtobShapeRefusedWrite
			var rules identifierWToBRules
			if err := wtobWB11bAnswer(&c, &rules); err != nil {
				t.Fatalf("%s: a keyed delete's effects: %v", version, err)
			}
			var tables []string
			for _, take := range rules.TakeOuts {
				tables = append(tables, take.Table)
			}
			keyPath := slices.ContainsFunc(rules.Paths, func(p identifierWToBPathRule) bool { return strings.Contains(p.At, "request_keys") })
			if slices.Contains(tables, "request_keys") || keyPath || !slices.Contains(tables, "events") || !slices.Contains(tables, "artifact_deletions") || len(rules.Answer) > 0 {
				t.Errorf("%s: a keyed delete must leave its request_keys row and its answer to the strict comparison and keep its other effects; take-outs %v, request_keys path rule %v, answer rules %d",
					version, tables, keyPath, len(rules.Answer))
			}
			if pattern, _ := wtobContractPattern(&c, ownRemovalValue, wtobCensus10Patterns); pattern == "own removal" {
				t.Errorf("%s: a document delete's snapshot is no own removal", version)
			}
			wtobFxExpect(t, version+": a keyed delete whose kept 204 holds the own-removal value: no header rule, its stored row stays a difference", false,
				wtobFxEffects(compareWToB, keyed.build(), wtobWB11bAnswer))
		}

		const issue = "K-1"
		issueTopic := contracts.LegacyDispatchIssueSubject(issue, "artifact.removed")
		snapshotOf := func(issueKey string) map[string]identifierSnapshotTable {
			return wtobTestSnapshot(t, map[string][]map[string]any{"artifacts": {{"id": "doc-1", "issue_key": issueKey}}})
		}
		// onIssue is the delete of doc-1, a document of issue K-1, by the session the body names as
		// bodyID, which B records as recorded, with the document payloadDoc in its event's payload.
		onIssue := func(bodyID, recorded, payloadDoc string) wtobFxRefused {
			actor := map[string]any{"kind": "session", "id": recorded}
			pair := "issue_key=" + issue + ",session_id=" + recorded
			return wtobFxRefused{
				method: http.MethodDelete, pattern: "/api/v1/artifacts/{id}", path: "/api/v1/artifacts/doc-1", credential: credSharedAgent,
				body:    `{"actor":{"kind":"session","id":` + strconv.Quote(bodyID) + `}}`,
				wAnswer: wtobFxScopeRefusal(),
				bAnswer: wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, nil, nil),
				bTables: map[string][]r4TableRow{
					"events": {wtobFxRow("id=7", "added", nil, map[string]any{"id": wtobFxNum(7), "issue_key": issue, "artifact_id": nil, "seq": wtobFxNum(3),
						"type": "artifact.removed", "actor": actor, "payload": map[string]any{"artifact": map[string]any{"id": payloadDoc, "issue_key": issue}},
						"published_destinations": []any{issueTopic}})},
					"issues":         {wtobFxRow("key="+issue, "changed", map[string]any{"key": issue, "last_seq": wtobFxNum(2)}, map[string]any{"key": issue, "last_seq": wtobFxNum(3)})},
					"issue_sessions": {wtobFxRow(pair, "added", nil, map[string]any{"issue_key": issue, "session_id": recorded})},
					"artifact_deletions": {wtobFxRow("artifact_id=doc-1", "added", nil, map[string]any{"artifact_id": "doc-1",
						"deleted_at": wtobFxRWin.Start.Add(time.Second).Format(time.RFC3339Nano), "deleted_by": actor, "delete_count": wtobFxNum(1)})},
					"question_document_revisions": {wtobFxRow("q-new", "added", nil, map[string]any{"artifact_id": "doc-1", "weight": wtobFxNum(1), "xid": "800"})},
				},
				xmins: map[string]map[string]map[string]string{"events": {"id=7": {"after": "900"}}, "issues": {"key=" + issue: {"after": "800"}},
					"issue_sessions": {pair: {"after": "800"}}, "artifact_deletions": {"artifact_id=doc-1": {"after": "800"}}, "question_document_revisions": {"q-new": {"after": "800"}}},
				bCalls: map[string][]map[string]any{
					"nats":     {wtobFxOutboxNote(1, 7, issueTopic, issueTopic, `{"id":7,"type":"artifact.removed"}`)},
					"listener": {wtobFxInterestCall(issueTopic)},
				},
				bProbes: map[string]int64{"nats_stream_head": 1, "listener_requests": 1},
				after:   snapshotOf(issue),
			}
		}
		expect := func(name string, pass bool, f wtobFxRefused) {
			t.Helper()
			wtobFxExpect(t, name, pass, wtobFxEffects(compareWToB, f.build(), wtobWB11bAnswer))
		}
		expect("an issue's document: its event names the issue alone and carries the document", true, onIssue("sess-a", "sess-a", "doc-1"))
		expect("a leading lone CR in the body's session, recorded as sent", true, onIssue("\rsess-a", "\rsess-a", "doc-1"))
		expect("a trailing lone CR in the body's session, recorded as sent", true, onIssue("sess-a\r", "sess-a\r", "doc-1"))
		expect("a leading lone CR in the body's session, recorded trimmed", false, onIssue("\rsess-a", "sess-a", "doc-1"))
		expect("a trailing lone CR in the body's session, recorded trimmed", false, onIssue("sess-a\r", "sess-a", "doc-1"))
		expect("an issue event that carries another document", false, onIssue("sess-a", "sess-a", "doc-2"))
		otherIssue := onIssue("sess-a", "sess-a", "doc-1")
		otherIssue.after = snapshotOf("K-2")
		expect("an event of an issue other than the document's", false, otherIssue)
		unread := onIssue("sess-a", "sess-a", "doc-1")
		unread.after = nil
		expect("an issue event where B's snapshot holds no row of the document", false, unread)

		revision := func(weight int64, xid string) map[string]any {
			return map[string]any{"artifact_id": "doc-1", "weight": wtobFxNum(weight), "xid": xid}
		}
		// folded is the issue document's delete whose transaction, 800, folds the deleted revision
		// rows into one row of weight, beside the rows of the document the closing snapshot keeps.
		folded := func(weight int64, deleted []map[string]any, kept ...map[string]any) wtobFxRefused {
			f := onIssue("sess-a", "sess-a", "doc-1")
			f.bTables = wtobFxClonedTables(f.bTables)
			inserted := revision(weight, "800")
			rows := []r4TableRow{wtobFxRow("q-new", "added", nil, inserted)}
			for i, image := range deleted {
				rows = append(rows, wtobFxRow(fmt.Sprintf("q-old-%d", i), "deleted", image, nil))
			}
			f.bTables["question_document_revisions"] = rows
			f.after = wtobTestSnapshot(t, map[string][]map[string]any{
				"artifacts":                   {{"id": "doc-1", "issue_key": issue}},
				"question_document_revisions": append([]map[string]any{inserted}, kept...),
			})
			return f
		}
		expect("the fold of the document's one revision row", true, folded(2, []map[string]any{revision(1, "700")}))
		expect("the fold of the document's two oldest revision rows beside a newer one", true,
			folded(4, []map[string]any{revision(1, "700"), revision(2, "710")}, revision(5, "720")))
		expect("a newer revision row folded while an older one stays", false, folded(3, []map[string]any{revision(2, "720")}, revision(1, "700")))
		expect("a folded weight other than 1 plus the deleted rows'", false, folded(3, []map[string]any{revision(1, "700")}))
		seventeen := make([]map[string]any, 17)
		for i := range seventeen {
			seventeen[i] = revision(1, strconv.Itoa(700+i))
		}
		expect("a fold of 17 revision rows", false, folded(18, seventeen))
		unkept := folded(2, []map[string]any{revision(1, "700")})
		unkept.after = snapshotOf(issue)
		expect("a fold whose kept rows B's closing snapshot does not hold", false, unkept)
		otherDocument := folded(1, nil)
		otherDocument.bTables["question_document_revisions"] = append(otherDocument.bTables["question_document_revisions"],
			wtobFxRow("q-other", "deleted", map[string]any{"artifact_id": "doc-2", "weight": wtobFxNum(1), "xid": "700"}, nil))
		expect("a deleted revision row of another document", false, otherDocument)
	})

	t.Run("accepted-suggestion-on-an-issue-s-primary-document", func(t *testing.T) {
		const issue, v1Markdown, v2Markdown = "K-1", "alpha beta\n", "omega\n\ngamma delta\n"
		const v1Search, v2Search = "'alpha':1 'beta':2", "'delta':3 'gamma':2 'omega':1"
		const whole1, derived = "'alpha':4C 'beta':5C 'issu':3A 'k-1':1A 'seed':2A", "'delta':6C 'gamma':5C 'issu':3A 'k-1':1A 'omega':4C 'seed':2A"
		earlier, now := wtobFxLWin.Start.Format(time.RFC3339Nano), wtobFxRWin.Start.Add(time.Second).Format(time.RFC3339Nano)
		before := map[string]any{"key": issue, "title": "Seed issue", "last_seq": wtobFxNum(2), "tasks_version": wtobFxNum(1), "tasks_done": wtobFxNum(0),
			"tasks_total": wtobFxNum(0), "search": whole1}
		event := func(id, seq int64, kind string) r4TableRow {
			return wtobFxRow(fmt.Sprintf("id=%d", id), "added", nil, map[string]any{"id": wtobFxNum(id), "issue_key": issue, "artifact_id": nil, "seq": wtobFxNum(seq),
				"type": kind, "actor": map[string]any{"kind": "session", "id": "sess-a"}, "published_destinations": []any{}})
		}
		hash := func(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }
		embedding := func(text, at string) map[string]any {
			return map[string]any{"kind": "issue", "id": issue, "text_snapshot": text, "content_hash": hash(text), "pending_since": at, "next_attempt_at": at, "attempt_count": wtobFxNum(0)}
		}
		keywords := func(seq, eventID, specVersion int64, search string) map[string]any {
			return map[string]any{"kind": "issue", "id": issue, "issue_key": issue, "event_id": wtobFxNum(eventID), "event_seq": wtobFxNum(seq),
				"spec_artifact_id": "doc-1", "spec_version": wtobFxNum(specVersion), "search": search}
		}
		// accepted is the accept of suggestion c1 on doc-1, issue K-1's primary document, whose
		// version 2, of the write's transaction 800, moves the issue's search and tasks_version and
		// the rows the search index, the embedding queue, the keyword fill and the spec-vector pass
		// derive from it; edit changes the issues row's after image, and snapshot is B's closing
		// snapshot.
		accepted := func(edit func(after map[string]any), snapshot map[string][]map[string]any) wtobFxRefused {
			after := maps.Clone(before)
			after["last_seq"], after["tasks_version"], after["search"] = wtobFxNum(4), wtobFxNum(2), derived
			if edit != nil {
				edit(after)
			}
			return wtobFxRefused{
				method: http.MethodPost, pattern: "/api/v1/comments/{id}/accept", path: "/api/v1/comments/c1/accept", credential: credSharedAgent,
				body:    `{"actor":{"kind":"session","id":"sess-a"}}`,
				wAnswer: wtobFxScopeRefusal(),
				bAnswer: wtobFxAnswer(http.MethodPost, http.StatusOK, `{"id":"c1","resolved":true}`+"\n", http.Header{"Content-Type": {"application/json"}}, nil, nil),
				bTables: map[string][]r4TableRow{
					"events": {event(13, 3, "artifact.version"), event(14, 4, "suggestion.accepted")},
					"comments": {wtobFxRow("id=c1", "changed", map[string]any{"id": "c1", "issue_key": issue, "artifact_id": nil, "resolved": false},
						map[string]any{"id": "c1", "issue_key": issue, "artifact_id": nil, "resolved": true})},
					"issues": {wtobFxRow("key="+issue, "changed", before, after)},
					"artifact_versions": {wtobFxRow("id=v2", "added", nil, map[string]any{"artifact_id": "doc-1", "number": wtobFxNum(2), "renderer_version": wtobFxNum(wtobWB19RendererB),
						"markdown": v2Markdown, "search": v2Search, "created_at": now})},
					"question_document_revisions": {wtobFxRow("q-new", "added", nil, map[string]any{"artifact_id": "doc-1", "weight": wtobFxNum(1), "xid": "800"})},
					"document_search": {wtobFxRow("artifact_id=doc-1", "changed", map[string]any{"artifact_id": "doc-1", "number": wtobFxNum(1), "search": v1Search, "created_at": earlier},
						map[string]any{"artifact_id": "doc-1", "number": wtobFxNum(2), "search": v2Search, "created_at": now})},
					"search_items": {
						wtobFxRow("kind=document,id=doc-1", "changed",
							map[string]any{"kind": "document", "id": "doc-1", "name": "spec", "search": v1Search, "text": "spec.md spec\n" + v1Markdown, "written_at": earlier},
							map[string]any{"kind": "document", "id": "doc-1", "name": "spec", "search": v2Search, "text": "spec.md spec\n" + v2Markdown, "written_at": now}),
						wtobFxRow("kind=issue,id="+issue, "changed",
							map[string]any{"kind": "issue", "id": issue, "name": "k 1 seed issue", "search": whole1, "text": "K-1 Seed issue\n" + v1Markdown, "written_at": earlier},
							map[string]any{"kind": "issue", "id": issue, "name": "k 1 seed issue", "search": derived, "text": "K-1 Seed issue\n" + v2Markdown, "written_at": earlier}),
					},
					"embeddings": {wtobFxRow("kind=issue,id="+issue, "changed", embedding("Seed issue\n\n"+v1Markdown, earlier), embedding("Seed issue\n\n"+v2Markdown, now))},
					"search_text_versions": {
						wtobFxRow("kind=issue,id=K-1,event_seq=1", "changed", keywords(1, 11, 1, whole1), keywords(1, 11, 1, "'alpha' 'beta' 'issu':3A 'k-1':1A 'seed':2A")),
						wtobFxRow("kind=issue,id=K-1,event_seq=3", "added", nil, keywords(3, 13, 2, derived)),
					},
					"search_text_versions_spec": {wtobFxRow("id=K-1,event_seq=1", "added", nil, map[string]any{"id": issue, "event_seq": wtobFxNum(1), "spec_vector": "version"})},
					"document_block_versions": {wtobFxRow("artifact_id=doc-1", "changed", map[string]any{"artifact_id": "doc-1", "version": wtobFxNum(1)},
						map[string]any{"artifact_id": "doc-1", "version": wtobFxNum(2)})},
					"search_coverage_counts": {wtobFxRow("kind=document_version,model=,matched=false,dead=false", "changed",
						map[string]any{"kind": "document_version", "model": "", "matched": false, "dead": false, "items": wtobFxNum(4)},
						map[string]any{"kind": "document_version", "model": "", "matched": false, "dead": false, "items": wtobFxNum(5)})},
					"search_coverage_issues": {wtobFxRow("key="+issue, "changed", map[string]any{"key": issue, "matched": false}, map[string]any{"key": issue, "matched": true})},
					"text_trees":             {wtobFxRow("sum=s2,mode=0,version=10", "added", nil, map[string]any{"sum": `\x` + hash(v2Markdown), "mode": wtobFxNum(0), "version": wtobFxNum(10)})},
				},
				xmins: map[string]map[string]map[string]string{"events": {"id=13": {"after": "900"}, "id=14": {"after": "900"}}, "issues": {"key=" + issue: {"after": "800"}},
					"comments": {"id=c1": {"after": "800"}}, "artifact_versions": {"id=v2": {"after": "800"}}, "question_document_revisions": {"q-new": {"after": "800"}},
					"document_search": {"artifact_id=doc-1": {"after": "800"}}},
				after: wtobTestSnapshot(t, snapshot),
			}
		}
		primary := func(isPrimary bool, numbers ...int64) map[string][]map[string]any {
			versions := make([]map[string]any, len(numbers))
			for i, n := range numbers {
				markdown, search := v1Markdown, v1Search
				if n > 1 {
					markdown, search = v2Markdown, v2Search
				}
				versions[i] = map[string]any{"artifact_id": "doc-1", "number": n, "markdown": markdown, "search": search}
			}
			return map[string][]map[string]any{
				"artifacts":         {{"id": "doc-1", "issue_key": issue, "is_primary": isPrimary, "name": "spec.md", "slug": "spec"}},
				"artifact_versions": versions,
			}
		}
		set := func(column string, value any) func(map[string]any) {
			return func(after map[string]any) { after[column] = value }
		}
		base := func() wtobFxRefused { return accepted(nil, primary(true, 1, 2)) }
		// edited is f with the after image of its table's row key edited, or with row added where
		// key names none.
		edited := func(f wtobFxRefused, table, key string, edit func(after map[string]any), row ...r4TableRow) wtobFxRefused {
			f.bTables = wtobFxClonedTables(f.bTables)
			f.bTables[table] = append(f.bTables[table], row...)
			for i, r := range f.bTables[table] {
				if r.Key == key && edit != nil {
					after := maps.Clone(wtobFxImage(r, "after"))
					edit(after)
					f.bTables[table][i] = wtobFxRow(key, wtobFxOperation(r), wtobFxImage(r, "before"), after)
				}
			}
			return f
		}
		expect := func(name string, pass bool, f wtobFxRefused) {
			t.Helper()
			wtobFxExpect(t, name, pass, wtobFxEffects(compareWToB, f.build(), wtobWB11bAnswer))
		}
		expect("the issue row, the search, embedding, keyword and document rows of the primary document's new version", true, base())
		expect("a search value off by one character", false, accepted(set("search", strings.Replace(derived, "omega", "omegb", 1)), primary(true, 1, 2)))
		expect("a search with the new version's position moved by one", false, accepted(set("search", strings.Replace(derived, "'omega':4C", "'omega':5C", 1)), primary(true, 1, 2)))
		expect("a changed search on an issue whose primary document the write did not version", false, accepted(nil, primary(false, 1, 2)))
		expect("tasks_done changed beside them", false, accepted(set("tasks_done", wtobFxNum(1)), primary(true, 1, 2)))
		expect("tasks_total changed beside them", false, accepted(set("tasks_total", wtobFxNum(1)), primary(true, 1, 2)))
		expect("a title changed beside them", false, accepted(set("title", "Other issue"), primary(true, 1, 2)))
		expect("a tasks_version other than the new version's number", false, accepted(set("tasks_version", wtobFxNum(3)), primary(true, 1, 2)))
		expect("a newer version of the document in the closing snapshot", false, accepted(nil, primary(true, 1, 2, 3)))
		noVersions := primary(true)
		delete(noVersions, "artifact_versions")
		expect("a closing snapshot without the document's versions", false, accepted(nil, noVersions))
		expect("a closing snapshot without the document's row", false, accepted(nil, map[string][]map[string]any{"artifact_versions": primary(true, 1, 2)["artifact_versions"]}))

		expect("a search row of another document", false, edited(base(), "search_items", "", nil,
			wtobFxRow("kind=document,id=doc-2", "changed", map[string]any{"kind": "document", "id": "doc-2", "text": "a"}, map[string]any{"kind": "document", "id": "doc-2", "text": "b"})))
		expect("the document's search row with a text off by one character", false, edited(base(), "search_items", "kind=document,id=doc-1", set("text", "spec.md spec\nomegb\n\ngamma delta\n")))
		expect("the document's search row written at another time than its version", false, edited(base(), "search_items", "kind=document,id=doc-1", set("written_at", earlier)))
		expect("the document's search row with a search other than its version's", false, edited(base(), "search_items", "kind=document,id=doc-1", set("search", v1Search)))
		expect("the document's search row changing a fourth column", false, edited(base(), "search_items", "kind=document,id=doc-1", set("name", "plan")))
		expect("the issue's search row with a text off by one character", false, edited(base(), "search_items", "kind=issue,id=K-1", set("text", "K-1 Seed issue\nomegb\n\ngamma delta\n")))
		expect("the issue's search row with a search other than the issue's", false, edited(base(), "search_items", "kind=issue,id=K-1", set("search", whole1)))
		expect("the issue's search row changing written_at", false, edited(base(), "search_items", "kind=issue,id=K-1", set("written_at", now)))
		expect("a document-kind embedding change on the accept", false, edited(base(), "embeddings", "", nil,
			wtobFxRow("kind=document_block,id=doc-1#w1", "added", nil, map[string]any{"kind": "document_block", "id": "doc-1#w1", "text_snapshot": "omega"})))
		expect("a fifth embedding column changed", false, edited(base(), "embeddings", "kind=issue,id=K-1", set("attempt_count", wtobFxNum(1))))
		expect("the embedding's two times differ", false, edited(base(), "embeddings", "kind=issue,id=K-1", set("next_attempt_at", wtobFxRWin.Start.Add(time.Second+time.Microsecond).Format(time.RFC3339Nano))))
		expect("the embedding's times outside the window", false, edited(base(), "embeddings", "kind=issue,id=K-1", func(after map[string]any) {
			after["pending_since"], after["next_attempt_at"] = earlier, earlier
		}))
		expect("an embedding text off by one character", false, edited(base(), "embeddings", "kind=issue,id=K-1", func(after map[string]any) {
			after["text_snapshot"], after["content_hash"] = "Seed issue\n\nomegb\n\ngamma delta\n", hash("Seed issue\n\nomegb\n\ngamma delta\n")
		}))
		expect("an embedding hash other than its text's", false, edited(base(), "embeddings", "kind=issue,id=K-1", set("content_hash", hash(v1Markdown))))
		expect("block versions of another document", false, edited(base(), "document_block_versions", "", nil,
			wtobFxRow("artifact_id=doc-2", "changed", map[string]any{"artifact_id": "doc-2", "version": wtobFxNum(1)}, map[string]any{"artifact_id": "doc-2", "version": wtobFxNum(2)})))
		expect("a coverage row of another issue", false, edited(base(), "search_coverage_issues", "", nil,
			wtobFxRow("key=K-2", "changed", map[string]any{"key": "K-2", "matched": false}, map[string]any{"key": "K-2", "matched": true})))
		expect("a display tree of other markdown", false, edited(base(), "text_trees", "", nil,
			wtobFxRow("sum=s1,mode=0,version=10", "added", nil, map[string]any{"sum": `\x` + hash(v1Markdown), "mode": wtobFxNum(0), "version": wtobFxNum(10)})))
		expect("the replaced keyword row keeping a spec lexeme's position", false, edited(base(), "search_text_versions", "kind=issue,id=K-1,event_seq=1",
			set("search", "'alpha':4C 'beta' 'issu':3A 'k-1':1A 'seed':2A")))
		expect("the replaced keyword row changing its event_id", false, edited(base(), "search_text_versions", "kind=issue,id=K-1,event_seq=1", set("event_id", wtobFxNum(12))))
		withoutNew := base()
		withoutNew.bTables = wtobFxClonedTables(withoutNew.bTables)
		withoutNew.bTables["search_text_versions"] = withoutNew.bTables["search_text_versions"][:1]
		expect("a keyword row of the issue's first event with no later version of the write", false, withoutNew)
	})

	t.Run("accepted-suggestion", func(t *testing.T) {
		const docTopic = "notifications.dispatch.document.P.plan.suggestion.accepted"
		const markdown = "# Plan\n\nomega\n"
		tree := func(text string) r4TableRow {
			return wtobFxRow("sum=s,mode=1,version=10", "added", nil, map[string]any{"sum": fmt.Sprintf(`\x%x`, sha256.Sum256([]byte(text))), "mode": wtobFxNum(1), "version": wtobFxNum(10)})
		}
		counts := func(matched bool, was, now int64) r4TableRow {
			image := func(items int64) map[string]any {
				return map[string]any{"kind": "document_version", "model": "", "matched": matched, "dead": false, "items": wtobFxNum(items)}
			}
			return wtobFxRow(fmt.Sprintf("kind=document_version,model=,matched=%t,dead=false", matched), "changed", image(was), image(now))
		}
		keyword := func(event int64) r4TableRow {
			return wtobFxRow("kind=comment,id=c1,event_seq=5", "added", nil, map[string]any{"kind": "comment", "id": "c1", "event_id": wtobFxNum(event), "event_seq": wtobFxNum(5)})
		}
		// The write's own transaction is 800 and the outbox's statement 900; the background rows
		// carry their workers' transactions, which the window does not name.
		accept := wtobFxRefused{
			method: http.MethodPost, pattern: "/api/v1/comments/{id}/accept", path: "/api/v1/comments/c1/accept", credential: credSharedAgent,
			body:    `{"actor":{"kind":"session","id":"sess-a"}}`,
			wAnswer: wtobFxScopeRefusal(),
			bAnswer: wtobFxAnswer(http.MethodPost, http.StatusOK, `{"id":"c1","resolved":true}`+"\n", http.Header{"Content-Type": {"application/json"}}, nil, nil),
			bTables: map[string][]r4TableRow{
				"events": {wtobFxRow("id=7", "added", nil, map[string]any{"id": wtobFxNum(7), "artifact_id": "doc-1", "issue_key": nil, "project_key": "P",
					"seq": wtobFxNum(5), "type": "suggestion.accepted", "actor": map[string]any{"kind": "session", "id": "sess-a"}, "published_destinations": []any{docTopic}})},
				"artifacts": {wtobFxRow("id=doc-1", "changed", map[string]any{"id": "doc-1", "issue_key": "K-1", "last_seq": wtobFxNum(4)},
					map[string]any{"id": "doc-1", "issue_key": "K-1", "last_seq": wtobFxNum(5)})},
				"comments": {wtobFxRow("id=c1", "changed", map[string]any{"id": "c1", "artifact_id": "doc-1", "resolved": false}, map[string]any{"id": "c1", "artifact_id": "doc-1", "resolved": true})},
				"artifact_versions": {wtobFxRow("artifact_id=doc-1,number=2", "added", nil,
					map[string]any{"artifact_id": "doc-1", "number": wtobFxNum(2), "renderer_version": wtobFxNum(wtobWB19RendererB), "markdown": markdown})},
				"text_trees": {tree(markdown)},
				"search_items": {wtobFxRow("kind=document,id=doc-1", "changed", map[string]any{"kind": "document", "id": "doc-1", "text": "alpha"},
					map[string]any{"kind": "document", "id": "doc-1", "text": "omega"})},
				"search_text_versions":      {keyword(7)},
				"search_text_versions_spec": {wtobFxRow("id=c1,event_seq=5", "added", nil, map[string]any{"id": "c1", "event_seq": wtobFxNum(5), "spec_vector": "version"})},
				"document_block_versions": {wtobFxRow("artifact_id=doc-1", "changed", map[string]any{"artifact_id": "doc-1", "version": wtobFxNum(1), "windows_owed_at": nil},
					map[string]any{"artifact_id": "doc-1", "version": wtobFxNum(2), "windows_owed_at": nil})},
				"embeddings":             {wtobFxRow("kind=document_block,id=doc-1#w1", "added", nil, map[string]any{"kind": "document_block", "id": "doc-1#w1", "text_snapshot": "omega"})},
				"search_coverage_counts": {counts(false, 4, 5)},
				"search_coverage_issues": {wtobFxRow("key=K-1", "changed", map[string]any{"key": "K-1", "matched": false}, map[string]any{"key": "K-1", "matched": true})},
			},
			xmins: map[string]map[string]map[string]string{
				"events": {"id=7": {"after": "900"}}, "artifacts": {"id=doc-1": {"after": "800"}}, "comments": {"id=c1": {"after": "800"}},
				"artifact_versions": {"artifact_id=doc-1,number=2": {"after": "800"}},
			},
			bCalls: map[string][]map[string]any{
				"nats":     {wtobFxOutboxNote(1, 7, docTopic, docTopic, `{"id":7,"type":"suggestion.accepted"}`)},
				"listener": {wtobFxInterestCall(docTopic)},
			},
			bProbes: map[string]int64{"nats_stream_head": 1, "listener_requests": 1},
			after:   wtobTestSnapshot(t, map[string][]map[string]any{"artifacts": {{"id": "doc-1", "issue_key": "K-1", "is_primary": false}}}),
		}
		with := func(table string, rows ...r4TableRow) wtobFxRefused {
			f := accept
			f.bTables = wtobFxClonedTables(accept.bTables)
			f.bTables[table] = rows
			return f
		}
		expect := func(name string, pass bool, f wtobFxRefused) {
			t.Helper()
			wtobFxExpect(t, name, pass, wtobFxEffects(compareWToB, f.build(), wtobWB11bAnswer))
		}
		expect("the version, its derived rows and the recorded background rows", true, accept)
		expect("a coverage count moved by two", false, with("search_coverage_counts", counts(false, 4, 6)))
		expect("a coverage count of a class no key records", false, with("search_coverage_counts", counts(true, 4, 5)))
		expect("a keyword row of another event", false, with("search_text_versions", keyword(8)))
		expect("a display tree of other markdown", false, with("text_trees", tree("# Plan\n\nalpha\n")))
		expect("a window of another document", false, with("embeddings",
			wtobFxRow("kind=document_block,id=doc-2#w1", "added", nil, map[string]any{"kind": "document_block", "id": "doc-2#w1", "text_snapshot": "omega"})))
		expect("a worker's row of a table no key records", false, with("embedding_window_states",
			wtobFxRow("kind=document_block,owner_key=doc-1", "added", nil, map[string]any{"kind": "document_block", "owner_key": "doc-1"})))
		unknown := accept
		unknown.after = nil
		expect("an accept whose closing snapshot does not say whether its document is its issue's primary", false, unknown)
	})
}

func wtobFxTestWB11c(t *testing.T) {
	const docTopic = "notifications.dispatch.document.P.plan.artifact.renamed"
	person := `{"kind":"user","id":"ada@example.test","proven":true,"act":{"token_id":"tok-1","token_name":"idref-person"}}`
	session := `{"kind":"session","id":"sess-a","owner":"ada@example.test"}`
	text := func(kind, actor string, notify bool) string {
		return fmt.Sprintf(`{"id":7,"artifact_id":"doc-1","type":%q,"actor":%s,"payload":{},"notify":%t,"quiet":false}`, kind, actor, notify)
	}
	row := func(kind, actor string, notify bool) r4TableRow {
		var a map[string]any
		if err := json.Unmarshal([]byte(actor), &a); err != nil {
			panic(err)
		}
		return wtobFxRow("id=7", "added", nil, map[string]any{"id": wtobFxNum(7), "artifact_id": "doc-1", "type": kind, "actor": a, "payload": map[string]any{}, "notify": notify})
	}
	note := func(kind, actor string, notify bool, source string) map[string]any {
		envelope := wtobFxOutbox(7, docTopic, text(kind, actor, notify))
		if source != "" {
			envelope["source_session"] = source
		}
		return wtobFxNote(1, docTopic, envelope, wtobFxHeaders("Nats-Msg-Id", bus.ForwardMsgID("dispatch-7", docTopic), "Nats-Expected-Stream", wtobFxNotificationStream))
	}
	build := func(kind, bActor string, source string) identifierWToBCase {
		w := wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"events": {row(kind, person, true)}}, map[string][]map[string]any{"nats": {note(kind, person, true, "")}}, nil)
		b := wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"events": {row(kind, bActor, false)}}, map[string][]map[string]any{"nats": {note(kind, bActor, false, source)}}, nil)
		return identifierWToBCase{Mode: compareWToB,
			W: wtobFxAnswer(http.MethodPatch, http.StatusOK, "{}", nil, w, nil), B: wtobFxAnswer(http.MethodPatch, http.StatusOK, "{}", nil, b, nil),
			Request: identifierWToBRequest{Method: http.MethodPatch, Pattern: "/api/v1/artifacts/{id}", Path: "/api/v1/artifacts/doc-1",
				Body: []byte(`{"actor":{"kind":"session","id":"sess-a"},"name":"New"}`), Credential: credPersonalPerson}}
	}
	good := build("artifact.renamed", session, "sess-a")
	wtobFxExpect(t, "the body's session as writer, in the row and the envelope", true, wtobFxEffects(compareWToB, good, wtobWB11cAnswer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, good, wtobWB11cAnswer))
	wtobFxExpect(t, "an owner other than the login", false, wtobFxEffects(compareWToB, build("artifact.renamed", `{"kind":"session","id":"sess-a","owner":"bob@example.test"}`, "sess-a"), wtobWB11cAnswer))
	wtobFxExpect(t, "another event type", false, wtobFxEffects(compareWToB, build("artifact.updated", session, "sess-a"), wtobWB11cAnswer))
	wtobFxExpect(t, "another actor member", false, wtobFxEffects(compareWToB, build("artifact.renamed", `{"kind":"session","id":"sess-a","owner":"ada@example.test","proven":true}`, "sess-a"), wtobWB11cAnswer))
	wtobFxExpect(t, "a source_session other than the body's session", false, wtobFxEffects(compareWToB, build("artifact.renamed", session, "sess-b"), wtobWB11cAnswer))
}

func wtobFxTestWB11d(t *testing.T) {
	mark := func(key string) r4TableRow {
		return wtobFxRow(key, "added", nil, map[string]any{"project_key": "P", "marked_at": wtobFxLWin.Start.Format(time.RFC3339Nano)})
	}
	build := func(wRows, bRows []r4TableRow, route ...string) identifierWToBCase {
		w := wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"project_role_holder_marks": wRows}, nil, nil)
		w.Projects = map[string]string{"K-1": "P"}
		b := wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"project_role_holder_marks": bRows}, nil, nil)
		pattern, path := "/api/v1/issues/{key}/role-holders", "/api/v1/issues/K-1/role-holders"
		if len(route) == 2 {
			pattern, path = route[0], route[1]
		}
		return identifierWToBCase{Mode: compareWToB, W: wtobFxNeutral(w, nil), B: wtobFxNeutral(b, nil),
			Request: identifierWToBRequest{Method: http.MethodPut, Pattern: pattern, Path: path}}
	}
	wtobFxExpect(t, "W's one project mark", true, wtobFxEffects(compareWToB, build([]r4TableRow{mark("project_key=P")}, []r4TableRow{}), wtobWB11dAnswer))
	for _, route := range [][2]string{
		{"/api/v2/issues/{key}/role-holder-set", "/api/v2/issues/K-1/role-holder-set"},
		{"/api/v2/issues/{key}/role-holder-session-set", "/api/v2/issues/K-1/role-holder-session-set"},
	} {
		wtobFxExpect(t, "W's one project mark on "+route[0], true, wtobFxEffects(compareWToB, build([]r4TableRow{mark("project_key=P")}, []r4TableRow{}, route[0], route[1]), wtobWB11dAnswer))
	}
	wtobFxExpect(t, "W's mark on another route", false, wtobFxEffects(compareWToB,
		build([]r4TableRow{mark("project_key=P")}, []r4TableRow{}, "/api/v2/issues/{key}/subscribers", "/api/v2/issues/K-1/subscribers"), wtobWB11dAnswer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, build([]r4TableRow{mark("project_key=P")}, []r4TableRow{}), wtobWB11dAnswer))
	wtobFxExpect(t, "two W rows", false, wtobFxEffects(compareWToB, build([]r4TableRow{mark("project_key=P"), mark("project_key=Q")}, []r4TableRow{}), wtobWB11dAnswer))
	wtobFxExpect(t, "a B row", false, wtobFxEffects(compareWToB, build([]r4TableRow{mark("project_key=P")}, []r4TableRow{mark("project_key=P")}), wtobWB11dAnswer))
}

func wtobFxTestWB12d(t *testing.T) {
	const issue = "K-1"
	topic := contracts.LegacyDispatchIssueSubject(issue, "subscription.removed")
	actor := func(session string) string {
		if session == "" {
			return `{"kind":"user","id":"ada@example.test","proven":true,"act":{"token_id":"tok-1"}}`
		}
		return fmt.Sprintf(`{"kind":"user","id":"ada@example.test","proven":true,"act":{"session":%q,"token_id":"tok-1"}}`, session)
	}
	text := func(kind, session string) string {
		return fmt.Sprintf(`{"id":5,"issue_key":"K-1","type":%q,"actor":%s,"payload":{"session_id":"sess-b","by":%s},"notify":true}`, kind, actor(session), actor(session))
	}
	build := func(kind, session string) identifierWToBCase {
		side := func(win identifierTimeWindow, s string) *identifierRequestEffectDelta {
			event, err := decodeStrictJSON([]byte(text(kind, s)))
			if err != nil {
				panic(err)
			}
			return wtobFxDelta(win, map[string][]r4TableRow{"events": {wtobFxRow("id=5", "added", nil, event.(map[string]any))}},
				map[string][]map[string]any{"nats": {wtobFxOutboxNote(1, 5, topic, topic, text(kind, s))}}, nil)
		}
		return identifierWToBCase{Mode: compareWToB,
			W: wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, side(wtobFxLWin, ""), nil),
			B: wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, side(wtobFxRWin, session), nil),
			Request: identifierWToBRequest{Method: http.MethodDelete, Pattern: "/api/v1/issues/{key}/subscribers/{session_id}", Path: "/api/v1/issues/K-1/subscribers/sess-b",
				Body: []byte(`{"actor":{"kind":"session","id":"sess-a"}}`), Credential: credBrokerPerson}}
	}
	wtobFxExpect(t, "the body's session in the row and the envelope", true, wtobFxEffects(compareWToB, build("subscription.removed", "sess-a"), wtobWB12dAnswer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, build("subscription.removed", "sess-a"), wtobWB12dAnswer))
	wtobFxExpect(t, "a session other than the body's", false, wtobFxEffects(compareWToB, build("subscription.removed", "sess-c"), wtobWB12dAnswer))
	wtobFxExpect(t, "the member on another event type", false, wtobFxEffects(compareWToB, build("issue.updated", "sess-a"), wtobWB12dAnswer))
	completion := func(bBy, wBy string) identifierWToBCase {
		side := func(win identifierTimeWindow, actorJSON, by string) *identifierRequestEffectDelta {
			text := fmt.Sprintf(`{"id":5,"issue_key":"K-1","type":"subscription.removed","actor":%s,"payload":{"session_id":"sess-b","by":%s},"notify":true}`, actorJSON, by)
			event, err := decodeStrictJSON([]byte(text))
			if err != nil {
				panic(err)
			}
			return wtobFxDelta(win, map[string][]r4TableRow{"events": {wtobFxRow("id=5", "added", nil, event.(map[string]any))}},
				map[string][]map[string]any{"nats": {wtobFxOutboxNote(1, 5, topic, topic, text)}}, nil)
		}
		c := build("subscription.removed", "sess-a")
		c.W = wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, side(wtobFxLWin, actor(""), wBy), nil)
		c.B = wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, side(wtobFxRWin, actor("sess-a"), bBy), nil)
		return c
	}
	wtobFxExpect(t, "payload.by of the removal's own actor under another session", false, wtobFxEffects(compareWToB, completion(actor("sess-c"), actor("")), wtobWB12dAnswer))
	wtobFxExpect(t, "payload.by of an earlier request no row of B's window holds", false, wtobFxEffects(compareWToB,
		completion(`{"kind":"session","id":"sess-e","act":{"session":"sess-e"}}`, `{"kind":"session","id":"sess-e"}`), wtobWB12dAnswer))
	formed := func(body, recorded string) identifierWToBCase {
		c := build("subscription.removed", recorded)
		c.Request.Body = []byte(`{"actor":{"kind":"session","id":` + body + `}}`)
		return c
	}
	wtobFxExpect(t, "a leading lone CR in the body's session, recorded trimmed", true, wtobFxEffects(compareWToB, formed(`"\rsess-a"`, "sess-a"), wtobWB12dAnswer))
	wtobFxExpect(t, "a trailing lone CR in the body's session, recorded trimmed", true, wtobFxEffects(compareWToB, formed(`"sess-a\r"`, "sess-a"), wtobWB12dAnswer))
	wtobFxExpect(t, "an interior lone CR in the body's session, recorded as sent", true, wtobFxEffects(compareWToB, formed(`"sess\ra"`, "sess\ra"), wtobWB12dAnswer))
	wtobFxExpect(t, "a leading lone CR in the body's session, recorded as sent", false, wtobFxEffects(compareWToB, formed(`"\rsess-a"`, "\rsess-a"), wtobWB12dAnswer))
	wtobFxExpect(t, "a trailing lone CR in the body's session, recorded as sent", false, wtobFxEffects(compareWToB, formed(`"sess-a\r"`, "sess-a\r"), wtobWB12dAnswer))
	wtobFxExpect(t, "an interior lone CR in the body's session, recorded without it", false, wtobFxEffects(compareWToB, formed(`"sess\ra"`, "sessa"), wtobWB12dAnswer))
	wtobFxExpect(t, "a body whose session is a lone CR alone, with a session recorded", false, wtobFxEffects(compareWToB, formed(`"\r"`, "sess-a"), wtobWB12dAnswer))
}

func wtobFxTestWB13(t *testing.T) {
	topic := contracts.LegacyDispatchIssueSubject("K-1", "issue.updated")
	text := `{"id":3,"type":"issue.updated"}`
	plain := wtobFxNote(1, topic, wtobFxOutbox(3, topic, text), wtobFxHeaders("Nats-Msg-Id", bus.ForwardMsgID("dispatch-3", topic)))
	with := func(extra map[string]any) map[string]any {
		note := wtobFxNote(1, topic, wtobFxOutbox(3, topic, text), wtobFxHeaders("Nats-Msg-Id", bus.ForwardMsgID("dispatch-3", topic)))
		maps.Copy(note["headers"].(map[string]any), extra)
		return note
	}
	build := func(w, b map[string]any) identifierWToBCase {
		return identifierWToBCase{Mode: compareWToB,
			W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, nil, map[string][]map[string]any{"nats": {w}}, nil), nil),
			B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, nil, map[string][]map[string]any{"nats": {b}}, nil), nil)}
	}
	good := build(plain, with(map[string]any{"Nats-Expected-Stream": []any{wtobFxNotificationStream}}))
	wtobFxExpect(t, "the stream requirement on an outbox publish", true, wtobFxEffects(compareWToB, good, wtobWB13Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, good, wtobWB13Answer))
	wtobFxExpect(t, "another value", false, wtobFxEffects(compareWToB, build(plain, with(map[string]any{"Nats-Expected-Stream": []any{"OTHER"}})), wtobWB13Answer))
	wtobFxExpect(t, "two values", false, wtobFxEffects(compareWToB, build(plain, with(map[string]any{"Nats-Expected-Stream": []any{wtobFxNotificationStream, wtobFxNotificationStream}})), wtobWB13Answer))
	wtobFxExpect(t, "another added header", false, wtobFxEffects(compareWToB, build(plain, with(map[string]any{"Nats-Expected-Stream": []any{wtobFxNotificationStream}, "Nats-Rollup": []any{"sub"}})), wtobWB13Answer))
	wake := func(stream bool) map[string]any {
		const event = "0123456789abcdef0123456789abcdef"
		headers := map[string]any{}
		if stream {
			headers["Nats-Expected-Stream"] = []any{wtobFxNotificationStream}
		}
		return wtobFxNote(2, bus.LegionWakeTopic, map[string]any{"event_id": event, "source": "listener", "source_event_id": event, "topic": bus.LegionWakeTopic,
			"dedupe_key": "legion.wake." + event, "trace_id": event, "payload": `{"kind":"agent","session":"sess-a","at":1}`}, headers)
	}
	onWake := identifierWToBCase{Mode: compareWToB,
		W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, nil, map[string][]map[string]any{"nats": {plain, wake(false)}}, nil), nil),
		B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, nil, map[string][]map[string]any{"nats": {with(map[string]any{"Nats-Expected-Stream": []any{wtobFxNotificationStream}}), wake(true)}}, nil), nil)}
	wtobFxExpect(t, "the header on a wake report", false, wtobFxEffects(compareWToB, onWake, wtobWB13Answer))
}

func wtobFxTestWB14c(t *testing.T) {
	const doc, wDoc = "0195d1a0-3242-7000-8000-0000000000d1", "0195d1a0-3242-7000-8000-0000000000e1"
	actor := map[string]any{"kind": "session", "id": "sess-a"}
	removed := wtobFxRow("id=7", "added", nil, map[string]any{"id": wtobFxNum(7), "artifact_id": doc, "type": "artifact.removed", "actor": actor})
	wRows := map[string][]r4TableRow{
		"artifacts":   {wtobFxRow("id="+wDoc, "deleted", map[string]any{"id": wDoc, "name": "Plan", "ref_key": "plan-ref"}, nil)},
		"doc_updates": {wtobFxRow("artifact_id="+wDoc+",version=1", "deleted", map[string]any{"artifact_id": wDoc, "version": wtobFxNum(1)}, nil)},
		"graph_nodes": {wtobFxRow("kind=artifact,id=plan-ref", "changed", map[string]any{"kind": "artifact", "id": "plan-ref", "state": "live"}, map[string]any{"kind": "artifact", "id": "plan-ref", "state": "gone"})},
		"graph_tuples": {wtobFxRow("seq=4", "added", nil, map[string]any{"seq": wtobFxNum(4), "from_kind": "artifact", "from_id": "plan-ref", "kind": "state",
			"to_kind": "value", "to_id": "gone", "source_event": wtobFxNum(7)})},
		"search_coverage_counts":      {wtobFxRow("kind=document_version", "changed", map[string]any{"kind": "document_version", "items": wtobFxNum(5)}, map[string]any{"kind": "document_version", "items": wtobFxNum(4)})},
		"artifact_versions":           {wtobFxRow("artifact_id="+wDoc+",number=1", "deleted", map[string]any{"artifact_id": wDoc, "number": wtobFxNum(1), "renderer_version": wtobFxNum(9)}, nil)},
		"events":                      {removed},
		"question_document_revisions": {},
	}
	mark := func(count int64, at time.Time, by any) r4TableRow {
		return wtobFxRow("artifact_id="+doc, "added", nil, map[string]any{"artifact_id": doc, "deleted_at": at.Format(time.RFC3339Nano), "deleted_by": by, "delete_count": wtobFxNum(count)})
	}
	build := func(wExtra map[string][]r4TableRow, marks []r4TableRow, bExtra map[string][]r4TableRow) identifierWToBCase {
		w := wtobFxClonedTables(wRows)
		maps.Copy(w, wExtra)
		b := map[string][]r4TableRow{"events": {removed}, "artifact_deletions": marks,
			"question_document_revisions": {wtobFxRow("q1", "added", nil, map[string]any{"artifact_id": doc, "weight": wtobFxNum(1)})}}
		for table := range w {
			if _, ok := b[table]; !ok {
				b[table] = []r4TableRow{}
			}
		}
		maps.Copy(b, bExtra)
		for table := range b {
			if _, ok := w[table]; !ok && table != "artifact_deletions" {
				w[table] = []r4TableRow{}
			}
		}
		return identifierWToBCase{Mode: compareWToB,
			W: wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, wtobFxDelta(wtobFxLWin, w, nil, nil),
				&identifierSentRequest{Method: http.MethodDelete, Pattern: "/api/v1/artifacts/{id}", Path: "/api/v1/artifacts/" + wDoc}),
			B:       wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, wtobFxDelta(wtobFxRWin, b, nil, nil), nil),
			Request: identifierWToBRequest{Method: http.MethodDelete, Pattern: "/api/v1/artifacts/{id}", Path: "/api/v1/artifacts/" + doc}}
	}
	inWindow := wtobFxRWin.Start.Add(time.Second)
	good := build(nil, []r4TableRow{mark(1, inWindow, actor)}, nil)
	wtobFxExpect(t, "W's removed rows, B's mark and its revision row", true, wtobFxEffects(compareWToB, good, wtobWB14cAnswer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, good, wtobWB14cAnswer))
	wtobFxExpect(t, "a W-only row in an unnamed table", false, wtobFxEffects(compareWToB,
		build(map[string][]r4TableRow{"comments": {wtobFxRow("id=c1", "deleted", map[string]any{"id": "c1", "artifact_id": wDoc}, nil)}}, []r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	wtobFxExpect(t, "a W row naming the document outside its table's owner column", false, wtobFxEffects(compareWToB,
		build(map[string][]r4TableRow{"search_items": {wtobFxRow("kind=comment,id=c1", "deleted", map[string]any{"kind": "comment", "id": "c1", "node_id": wDoc}, nil)}}, []r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	wtobFxExpect(t, "a graph node addressed by the document's id rather than its ref_key", false, wtobFxEffects(compareWToB,
		build(map[string][]r4TableRow{"graph_nodes": {wtobFxRow("kind=artifact,id="+wDoc, "changed", map[string]any{"kind": "artifact", "id": wDoc, "state": "live"}, map[string]any{"kind": "artifact", "id": wDoc, "state": "gone"})}},
			[]r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	queue := func(artifact string) map[string][]r4TableRow {
		return map[string][]r4TableRow{"search_term_queue": {wtobFxRow("id=9", "deleted", map[string]any{"id": wtobFxNum(9), "kind": "comment", "artifact_id": artifact}, nil)}}
	}
	wtobFxExpect(t, "a deleted search_term_queue row of the document, of another kind", true, wtobFxEffects(compareWToB, build(queue(wDoc), []r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	wtobFxExpect(t, "a deleted search_term_queue row of another document", false, wtobFxEffects(compareWToB, build(queue("other"), []r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	second := mark(1, inWindow, actor)
	second.Key = "artifact_id=other"
	second.Columns["after"].(map[string]any)["artifact_id"] = "other"
	wtobFxExpect(t, "two marks", false, wtobFxEffects(compareWToB, build(nil, []r4TableRow{mark(1, inWindow, actor), second}, nil), wtobWB14cAnswer))
	owed := func(rows ...r4TableRow) map[string][]r4TableRow {
		return map[string][]r4TableRow{"refs_grammar_owed": rows}
	}
	owedRow := func(op, kind, id string) r4TableRow {
		image := map[string]any{"kind": kind, "id": id, "enqueued_at": wtobFxLWin.Start.Format(time.RFC3339Nano)}
		if op == "added" {
			return wtobFxRow("kind="+kind+",id="+id, op, nil, image)
		}
		return wtobFxRow("kind="+kind+",id="+id, op, image, nil)
	}
	wtobFxExpect(t, "the document's one owed scope W's delete forgets", true, wtobFxEffects(compareWToB,
		build(owed(owedRow("deleted", "scope", wDoc)), []r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	wtobFxExpect(t, "a deleted owed row of kind artifact", false, wtobFxEffects(compareWToB,
		build(owed(owedRow("deleted", "artifact", wDoc)), []r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	wtobFxExpect(t, "a deleted owed scope of another document", false, wtobFxEffects(compareWToB,
		build(owed(owedRow("deleted", "scope", doc)), []r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	wtobFxExpect(t, "an added owed scope of the document", false, wtobFxEffects(compareWToB,
		build(owed(owedRow("added", "scope", wDoc)), []r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	wtobFxExpect(t, "a second deleted owed scope row", false, wtobFxEffects(compareWToB,
		build(owed(owedRow("deleted", "scope", wDoc), wtobFxRow("kind=scope,id="+wDoc+",2", "deleted", map[string]any{"kind": "scope", "id": wDoc}, nil)),
			[]r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	wtobFxExpect(t, "a B-only row in an unnamed table", false, wtobFxEffects(compareWToB,
		build(nil, []r4TableRow{mark(1, inWindow, actor)}, map[string][]r4TableRow{"doc_settlements_pending": {wtobFxRow("artifact_id="+doc, "added", nil, map[string]any{"artifact_id": doc})}}), wtobWB14cAnswer))
	wtobFxExpect(t, "a mark's deleted_by other than the delete's actor", false, wtobFxEffects(compareWToB, build(nil, []r4TableRow{mark(1, inWindow, map[string]any{"kind": "session", "id": "sess-b"})}, nil), wtobWB14cAnswer))
	wtobFxExpect(t, "a mark's deleted_at outside the window", false, wtobFxEffects(compareWToB, build(nil, []r4TableRow{mark(1, wtobFxLWin.Start, actor)}, nil), wtobWB14cAnswer))
	wtobFxExpect(t, "a first mark whose count is not 1", false, wtobFxEffects(compareWToB, build(nil, []r4TableRow{mark(2, inWindow, actor)}, nil), wtobWB14cAnswer))
	keptVersions := build(map[string][]r4TableRow{"artifact_versions": {wtobFxRow("artifact_id="+wDoc+",number=1", "changed",
		map[string]any{"artifact_id": wDoc, "number": wtobFxNum(1), "renderer_version": wtobFxNum(9)}, map[string]any{"artifact_id": wDoc, "number": wtobFxNum(1), "renderer_version": wtobFxNum(10)})}},
		[]r4TableRow{mark(1, inWindow, actor)}, nil)
	wtobFxExpect(t, "a W version row the delete changed rather than removed", false, wtobFxEffects(compareWToB, keptVersions, wtobWB14cAnswer))
	wtobFxExpect(t, "a W row of B's document rather than of the one W deleted", false, wtobFxEffects(compareWToB,
		build(map[string][]r4TableRow{"doc_updates": {wtobFxRow("artifact_id="+doc+",version=1", "deleted", map[string]any{"artifact_id": doc, "version": wtobFxNum(1)}, nil)}},
			[]r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	unsent := build(nil, []r4TableRow{mark(1, inWindow, actor)}, nil)
	unsent.W.Sent = nil
	wtobFxExpect(t, "W's removed rows where W's answer records no request", false, wtobFxEffects(compareWToB, unsent, wtobWB14cAnswer))
	versionRevision := func(key, op, artifact string, weight int64) r4TableRow {
		image := map[string]any{"artifact_id": artifact, "number": wtobFxNum(1), "weight": wtobFxNum(weight), "xid": "900"}
		if op == "deleted" {
			return wtobFxRow(key, op, image, nil)
		}
		return wtobFxRow(key, op, nil, image)
	}
	versionFold := func(rows ...r4TableRow) map[string][]r4TableRow {
		return map[string][]r4TableRow{"question_version_revisions": rows}
	}
	wtobFxExpect(t, "W's version revisions of its document, one added and one deleted", true, wtobFxEffects(compareWToB,
		build(versionFold(versionRevision("qv-old", "deleted", wDoc, 1), versionRevision("qv-new", "added", wDoc, 2)), []r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	wtobFxExpect(t, "an added version revision of another document", false, wtobFxEffects(compareWToB,
		build(versionFold(versionRevision("qv-old", "deleted", wDoc, 1), versionRevision("qv-new", "added", "other", 2)), []r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	wtobFxExpect(t, "a version revision of the document W changed rather than added or deleted", false, wtobFxEffects(compareWToB,
		build(versionFold(wtobFxRow("qv-old", "changed", map[string]any{"artifact_id": wDoc, "number": wtobFxNum(1), "weight": wtobFxNum(1)},
			map[string]any{"artifact_id": wDoc, "number": wtobFxNum(1), "weight": wtobFxNum(2)})), []r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	revisionTakenOut := func(c identifierWToBCase) bool {
		t.Helper()
		rules, errs := wtobFxRules(c, wtobWB14cAnswer)
		if len(errs) > 0 {
			t.Fatalf("WB-14c failed: %v", errs)
		}
		return slices.ContainsFunc(rules.TakeOuts, func(o identifierWToBTakeOut) bool { return o.Side == 1 && o.Table == "question_document_revisions" })
	}
	wFold := map[string][]r4TableRow{"question_document_revisions": {wtobFxRow("q-w", "added", nil, map[string]any{"artifact_id": wDoc, "weight": wtobFxNum(2)})}}
	if !revisionTakenOut(good) {
		t.Error("B's revision row must be taken out where W's window added no revision row of its document")
	}
	if revisionTakenOut(build(wFold, []r4TableRow{mark(1, inWindow, actor)}, nil)) {
		t.Error("B's revision row must be compared with W's where W's window added a revision row of its document")
	}
	otherFold := map[string][]r4TableRow{"question_document_revisions": {wtobFxRow("q-w", "added", nil, map[string]any{"artifact_id": "other", "weight": wtobFxNum(2)})}}
	if !revisionTakenOut(build(otherFold, []r4TableRow{mark(1, inWindow, actor)}, nil)) {
		t.Error("a W revision row of another document must leave B's revision row taken out")
	}
	wtobFxExpect(t, "W's added revision row beside B's that differs from it", false, wtobFxEffects(compareWToB,
		build(wFold, []r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	wtobFxExpect(t, "a W revision row of another document", false, wtobFxEffects(compareWToB,
		build(otherFold, []r4TableRow{mark(1, inWindow, actor)}, nil), wtobWB14cAnswer))
	const issue = "K-1"
	issueEvent := func(key, carried, kind string) r4TableRow {
		return wtobFxRow("id=7", "added", nil, map[string]any{"id": wtobFxNum(7), "issue_key": key, "artifact_id": nil, "type": kind, "actor": actor,
			"payload": map[string]any{"artifact": map[string]any{"id": carried, "issue_key": issue}}})
	}
	onIssue := func(event r4TableRow, by any, closing bool) identifierWToBCase {
		events := map[string][]r4TableRow{"events": {event}}
		c := build(events, []r4TableRow{mark(1, inWindow, by)}, events)
		if closing {
			c.RightAfter = wtobTestSnapshot(t, map[string][]map[string]any{"artifacts": {{"id": doc, "issue_key": issue}}})
		}
		return c
	}
	wtobFxExpect(t, "an issue's document's mark naming the actor of the issue event that carries the document", true, wtobFxEffects(compareWToB,
		onIssue(issueEvent(issue, doc, "artifact.removed"), actor, true), wtobWB14cAnswer))
	wtobFxExpect(t, "an issue's document's mark beside an issue event that carries another document", false, wtobFxEffects(compareWToB,
		onIssue(issueEvent(issue, "other", "artifact.removed"), actor, true), wtobWB14cAnswer))
	wtobFxExpect(t, "an issue's document's mark beside an event of another issue", false, wtobFxEffects(compareWToB,
		onIssue(issueEvent("K-2", doc, "artifact.removed"), actor, true), wtobWB14cAnswer))
	wtobFxExpect(t, "an issue's document's mark beside an issue event of another type", false, wtobFxEffects(compareWToB,
		onIssue(issueEvent(issue, doc, "artifact.renamed"), actor, true), wtobWB14cAnswer))
	wtobFxExpect(t, "an issue's document's mark with no closing artifacts row of the document", false, wtobFxEffects(compareWToB,
		onIssue(issueEvent(issue, doc, "artifact.removed"), actor, false), wtobWB14cAnswer))
	wtobFxExpect(t, "an issue's document's mark naming an actor other than its event's", false, wtobFxEffects(compareWToB,
		onIssue(issueEvent(issue, doc, "artifact.removed"), map[string]any{"kind": "session", "id": "sess-b"}, true), wtobWB14cAnswer))
	// A B at afce0e52 removes the document as W does and writes no mark (a1356b078d), as the pairing
	// census's r01-other-1 shard recorded refusal-build's r01-delete-api-v{1,2}-artifacts-id-actor-id:
	// nothing is taken out, and the two sides' deleted rows compare row for row.
	removal := func(bDeleted map[string][]r4TableRow) identifierWToBCase {
		b := wtobFxClonedTables(wRows)
		b["question_document_revisions"] = []r4TableRow{}
		maps.Copy(b, bDeleted)
		c := build(nil, nil, b)
		delete(c.B.RequestEffects.Tables, "artifact_deletions")
		return c
	}
	wtobFxExpect(t, "B's removal of the same rows, with no mark", true, wtobFxEffects(compareWToB, removal(nil), wtobWB14cAnswer))
	if rules, errs := wtobFxRules(removal(nil), wtobWB14cAnswer); len(errs) > 0 || len(rules.TakeOuts) > 0 {
		t.Errorf("a delete with no mark must take nothing out: take-outs %+v errors %v", rules.TakeOuts, errs)
	}
	kept := build(nil, nil, map[string][]r4TableRow{"question_document_revisions": {}})
	delete(kept.B.RequestEffects.Tables, "artifact_deletions")
	wtobFxExpect(t, "a take-out with no mark: W's removed rows beside a B that removed none", false, wtobFxEffects(compareWToB, kept, wtobWB14cAnswer))
	wtobFxExpect(t, "a deleted row that differs", false, wtobFxEffects(compareWToB, removal(map[string][]r4TableRow{
		"doc_updates": {wtobFxRow("artifact_id="+wDoc+",version=1", "deleted", map[string]any{"artifact_id": wDoc, "version": wtobFxNum(2)}, nil)},
	}), wtobWB14cAnswer))
}

func wtobFxTestWB15(t *testing.T) {
	const wEvent, wEvent2, wEvent3 = "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210", "00112233445566778899aabbccddeeff"
	agentSubject := contracts.LegacyAgentSubject("sess-a")
	message := wtobFxOutboxNote(1, 5, agentSubject, agentSubject, `{"id":5,"type":"message.created"}`)
	report := func(session string) string {
		return fmt.Sprintf(`{"kind":"agent","session":%q,"at":1765972800000}`, session)
	}
	wWake := func(seq int64, event, session string) map[string]any {
		return wtobFxNote(seq, bus.LegionWakeTopic, map[string]any{"event_id": event, "source": "listener", "source_event_id": event, "topic": bus.LegionWakeTopic,
			"dedupe_key": "legion.wake." + event, "trace_id": "trace-1", "payload": report(session)}, nil)
	}
	bWake := func(seq int64, key, event, session string, msgID bool) map[string]any {
		headers := map[string]any{}
		if msgID {
			headers["Nats-Msg-Id"] = []any{key}
		}
		return wtobFxNote(seq, bus.LegionWakeTopic, map[string]any{"event_id": event, "source": "listener", "source_event_id": event, "topic": bus.LegionWakeTopic,
			"dedupe_key": key, "trace_id": "trace-1", "payload": report(session)}, headers)
	}
	key := "legion.wake.agent.sess-a.dispatch-5"
	build := func(w, b []map[string]any) identifierWToBCase {
		return identifierWToBCase{Mode: compareWToB,
			W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, nil, map[string][]map[string]any{"nats": w}, map[string]int64{"nats_stream_head": int64(len(w))}), nil),
			B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, nil, map[string][]map[string]any{"nats": b}, map[string]int64{"nats_stream_head": int64(len(b))}), nil)}
	}
	wSide := []map[string]any{message, wWake(2, wEvent, "sess-a"), wWake(3, wEvent2, "sess-a")}
	good := build(wSide, []map[string]any{message, bWake(2, key, identifierKeyedEventID(key), "sess-a", true)})
	wtobFxExpect(t, "B's keyed report stored once where W stored the send route's and the durable's", true, wtobFxEffects(compareWToB, good, wtobWB15Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, good, wtobWB15Answer))
	wtobFxExpect(t, "B's event id not the key's digest", false, wtobFxEffects(compareWToB, build(wSide, []map[string]any{message, bWake(2, key, wEvent3, "sess-a", true)}), wtobWB15Answer))
	other := "legion.wake.agent.sess-b.dispatch-5"
	wtobFxExpect(t, "a dedupe key naming another session", false, wtobFxEffects(compareWToB, build(wSide, []map[string]any{message, bWake(2, other, identifierKeyedEventID(other), "sess-a", true)}), wtobWB15Answer))
	unknown := "legion.wake.agent.sess-a.dispatch-6"
	wtobFxExpect(t, "a dedupe key naming no message of the window", false, wtobFxEffects(compareWToB, build(wSide, []map[string]any{message, bWake(2, unknown, identifierKeyedEventID(unknown), "sess-a", true)}), wtobWB15Answer))
	wtobFxExpect(t, "a W extra report of a different message", false, wtobFxEffects(compareWToB,
		build([]map[string]any{message, wWake(2, wEvent, "sess-a"), wWake(3, wEvent2, "sess-c")}, []map[string]any{message, bWake(2, key, identifierKeyedEventID(key), "sess-a", true)}), wtobWB15Answer))
	msgIDOnW := wWake(2, wEvent, "sess-a")
	msgIDOnW["headers"] = map[string]any{"Nats-Msg-Id": []any{"legion.wake." + wEvent}}
	wtobFxExpect(t, "Nats-Msg-Id on W", false, wtobFxEffects(compareWToB, build([]map[string]any{message, msgIDOnW, wWake(3, wEvent2, "sess-a")}, []map[string]any{message, bWake(2, key, identifierKeyedEventID(key), "sess-a", true)}), wtobWB15Answer))
	wtobFxExpect(t, "no Nats-Msg-Id on B", false, wtobFxEffects(compareWToB, build(wSide, []map[string]any{message, bWake(2, key, identifierKeyedEventID(key), "sess-a", false)}), wtobWB15Answer))
	keyed := bWake(2, key, identifierKeyedEventID(key), "sess-a", true)
	l, r, done, err := wtobFxWakeRule([]map[string]any{message, keyed})(wWake(2, wEvent, "sess-a"), keyed)
	if err != nil || done {
		t.Fatalf("a keyed report beside W's fresh draw: done=%v err=%v", done, err)
	}
	for side, call := range map[string]any{"W": l, "B": r} {
		data, _ := call.(map[string]any)["data"].(map[string]any)
		env, _ := data["json"].(map[string]any)
		raw, _ := identifierEffectBytes(data["raw"])
		for _, member := range []string{"event_id", "source_event_id", "dedupe_key"} {
			if _, has := env[member]; has || bytes.Contains(raw, []byte(`"`+member+`"`)) {
				t.Errorf("%s's report still holds %s, an id no W-to-B binding pairs", side, member)
			}
		}
	}
	if !jsonEqualExact(l, r) {
		t.Errorf("the two reports differ beyond their ids and B's Nats-Msg-Id: %v %v", l, r)
	}
}

func wtobFxTestWB15DeliveryRetry(t *testing.T) {
	const session, wEvent, wEvent2 = "sess-a", "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"
	receiptSubject := contracts.LegacyDispatchIssueSubject("K-1", "message.delivery")
	receipt := wtobFxOutboxNote(1, 9, receiptSubject, receiptSubject, `{"id":9,"type":"message.delivery"}`)
	// B's window opens at stream head 40, so its one notification is sequence 41.
	bReceipt := wtobFxOutboxNote(41, 9, receiptSubject, receiptSubject, `{"id":9,"type":"message.delivery"}`)
	wWake := func(seq int64, event, kind, target string) map[string]any {
		return wtobFxNote(seq, bus.LegionWakeTopic, map[string]any{"event_id": event, "source": "listener", "source_event_id": event, "topic": bus.LegionWakeTopic,
			"dedupe_key": "legion.wake." + event, "trace_id": "trace-1", "payload": fmt.Sprintf(`{"kind":%q,"session":%q,"at":1765972800000}`, kind, target)}, nil)
	}
	messages := map[string][]r4TableRow{"message_deliveries": {wtobFxRow("message_id=msg-1,attempt=2", "added", nil,
		map[string]any{"message_id": "msg-1", "attempt": wtobFxNum(2), "delivery": "steer", "session_id": session, "state": "queued"})}}
	comments := map[string][]r4TableRow{"comment_deliveries": {wtobFxRow("comment_id=cmt-1,target=session:sess-a,attempt=2", "added", nil,
		map[string]any{"comment_id": "cmt-1", "target": "session:" + session, "attempt": wtobFxNum(2), "delivery": "steer", "session_id": session, "state": "queued"})}}
	mentions := wtobTestSnapshot(t, map[string][]map[string]any{"comment_mentions": {{"comment_id": "cmt-1", "target": "session:" + session, "delivery": "aside"}}})
	messageKey := "legion.wake.agent.sess-a.agent.sess-a.msg-1:steer"
	commentKey := "legion.wake.agent.sess-a.agent.sess-a.cmt-1:session:sess-a:aside"
	stored := func(seq uint64, key string) []identifierStoredWake {
		return []identifierStoredWake{{Sequence: seq, Subject: bus.LegionWakeTopic, MsgID: key}}
	}
	build := func(pattern string, tables map[string][]r4TableRow, wakes []map[string]any, copies []identifierStoredWake) identifierWToBCase {
		wCalls := append([]map[string]any{receipt}, wakes...)
		w := wtobFxDelta(wtobFxLWin, wtobFxClonedTables(tables), map[string][]map[string]any{"nats": wCalls}, map[string]int64{"nats_stream_head": int64(len(wCalls))})
		b := wtobFxDelta(wtobFxRWin, wtobFxClonedTables(tables), map[string][]map[string]any{"nats": {bReceipt}}, map[string]int64{"nats_stream_head": 1})
		b.StreamHead, b.StoredWakes = 40, copies
		return identifierWToBCase{Mode: compareWToB, W: wtobFxNeutral(w, nil), B: wtobFxNeutral(b, nil), RightAfter: mentions,
			Request: identifierWToBRequest{Method: http.MethodPost, Pattern: pattern, Path: strings.Replace(pattern, "{id}", "x-1", 1)}}
	}
	one := []map[string]any{wWake(2, wEvent, identifierAgentWakeKind, session)}
	message := build("/api/v2/messages/{id}/deliveries", messages, one, stored(37, messageKey))
	wtobFxExpect(t, "a message delivery's Retry whose wake B's stream stored before the window", true, wtobFxEffects(compareWToB, message, wtobWB15Answer))
	wtobFxExpect(t, "a comment delivery's Retry keyed by the mode the comment recorded on its mention", true,
		wtobFxEffects(compareWToB, build("/api/v2/comments/{id}/deliveries", comments, one, stored(37, commentKey)), wtobWB15Answer))
	wtobFxExpect(t, "at the window's opening head itself", true, wtobFxEffects(compareWToB, build("/api/v2/messages/{id}/deliveries", messages, one, stored(40, messageKey)), wtobWB15Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, message, wtobWB15Answer))
	wtobFxExpect(t, "no prior copy on B", false, wtobFxEffects(compareWToB, build("/api/v2/messages/{id}/deliveries", messages, one, nil), wtobWB15Answer))
	wtobFxExpect(t, "a prior copy stored after the window's opening", false, wtobFxEffects(compareWToB, build("/api/v2/messages/{id}/deliveries", messages, one, stored(41, messageKey)), wtobWB15Answer))
	wtobFxExpect(t, "two copies under the key", false, wtobFxEffects(compareWToB,
		build("/api/v2/messages/{id}/deliveries", messages, one, append(stored(36, messageKey), stored(37, messageKey)...)), wtobWB15Answer))
	wtobFxExpect(t, "a copy keyed by the attempt's mode rather than the mention's", false,
		wtobFxEffects(compareWToB, build("/api/v2/comments/{id}/deliveries", comments, one, stored(37, "legion.wake.agent.sess-a.agent.sess-a.cmt-1:session:sess-a:steer")), wtobWB15Answer))
	wtobFxExpect(t, "a W wake for another session", false, wtobFxEffects(compareWToB,
		build("/api/v2/messages/{id}/deliveries", messages, []map[string]any{wWake(2, wEvent, identifierAgentWakeKind, "sess-b")}, stored(37, messageKey)), wtobWB15Answer))
	wtobFxExpect(t, "a W wake of another kind for the target, a followed topic's", false, wtobFxEffects(compareWToB,
		build("/api/v2/messages/{id}/deliveries", messages, []map[string]any{wWake(2, wEvent, "followed_topic", session)}, stored(37, messageKey)), wtobWB15Answer))
	wtobFxExpect(t, "a W wake of the kind agent, which no build publishes", false, wtobFxEffects(compareWToB,
		build("/api/v2/messages/{id}/deliveries", messages, []map[string]any{wWake(2, wEvent, "agent", session)}, stored(37, messageKey)), wtobWB15Answer))
	wtobFxExpect(t, "two W wakes", false, wtobFxEffects(compareWToB,
		build("/api/v2/messages/{id}/deliveries", messages, []map[string]any{wWake(2, wEvent, identifierAgentWakeKind, session), wWake(3, wEvent2, identifierAgentWakeKind, session)}, stored(37, messageKey)), wtobWB15Answer))
	wtobFxExpect(t, "the rule on a v1 deliveries route", false, wtobFxEffects(compareWToB, build("/api/v1/messages/{id}/deliveries", messages, one, stored(37, messageKey)), wtobWB15Answer))
}

// TestIdentifierDeliveryTargetWakes holds the two judgments the deliveries cases' wakes rest on: which
// listener answers to Dispatch's send owe the target's agent wake (identifierSendOwesWake), an
// answer of no listener shape failing, and which step a case takes on its delivery target before
// its window (identifierDeliveryTargetStep), no route but the four delivery routes taking either.
func TestIdentifierDeliveryTargetWakes(t *testing.T) {
	t.Parallel()
	t.Run("send-answers", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			answer string
			owes   bool
			fails  bool
		}{
			{"a 404 no live session", http.StatusNotFound, `{"error":"no live session sess-a","state":"gone","last_seen":1765972800000}`, true, false},
			{"a 200 stored for a stopped target that is gone", http.StatusOK, `{"event_id":"e","recipient":"sess-a","recipient_state":"gone","state":"stopped","last_seen":1765972800000}`, true, false},
			{"an ordinary 200", http.StatusOK, `{"event_id":"e","recipient":"sess-a","recipient_state":"live","state":"connected"}`, false, false},
			{"a 200 handed to a Legion daemon", http.StatusOK, `{"event_id":"e","recipient":"sess-a","recipient_state":"gone","state":""}`, false, false},
			{"a 404 of another refusal", http.StatusNotFound, `{"error":"unknown session sess-a"}`, false, false},
			{"a 409 for a stopped target", http.StatusConflict, `{"error":"the session is stopped"}`, false, false},
			{"a 200 of an unknown shape", http.StatusOK, `{"event_id":"e"}`, false, true},
			{"a 404 that is no refusal", http.StatusNotFound, `not found`, false, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				owes, err := identifierSendOwesWake(tc.status, []byte(tc.answer))
				if (err != nil) != tc.fails || owes != tc.owes {
					t.Fatalf("owes=%t err=%v, want owes=%t failing=%t", owes, err, tc.owes, tc.fails)
				}
			})
		}
	})
	t.Run("target-steps", func(t *testing.T) {
		for _, tc := range []struct {
			method, pattern string
			want            identifierTargetStep
		}{
			{http.MethodPost, "/api/v1/messages/{id}/deliveries", identifierTargetRegistered},
			{http.MethodPost, "/api/v1/comments/{id}/deliveries", identifierTargetRegistered},
			{http.MethodPost, "/api/v2/messages/{id}/deliveries", identifierTargetLapsed},
			{http.MethodPost, "/api/v2/comments/{id}/deliveries", identifierTargetLapsed},
			{http.MethodGet, "/api/v2/messages/{id}/deliveries", identifierTargetUntouched},
			{http.MethodPost, "/api/v1/messages/{id}/deliveries/{attempt}/accept", identifierTargetUntouched},
			{http.MethodPut, "/api/v2/messages/{id}/deliveries/{attempt}/state", identifierTargetUntouched},
			{http.MethodPost, "/api/v2/issues/{key}/messages", identifierTargetUntouched},
			{http.MethodPost, "/api/v2/comments/{id}/replies", identifierTargetUntouched},
			{http.MethodPost, "/api/v2/agents/{session_id}/messages", identifierTargetUntouched},
		} {
			if got := identifierDeliveryTargetStep(tc.method, tc.pattern); got != tc.want {
				t.Errorf("%s %s takes step %d, want %d", tc.method, tc.pattern, got, tc.want)
			}
		}
	})
}

func wtobFxTestWB16WB17(t *testing.T) {
	both := []wtobFxBuilder{wtobWB16Answer, wtobWB17Answer}
	body := func(c identifierWToBCase, w, b string) identifierWToBCase {
		c.W = wtobFxAnswer(http.MethodGet, http.StatusOK, w+"\n", nil, nil, nil)
		c.B = wtobFxAnswer(http.MethodGet, http.StatusOK, b+"\n", nil, nil, nil)
		return c
	}
	base := identifierWToBCase{Mode: compareWToB, Request: identifierWToBRequest{Method: http.MethodGet, Pattern: "/api/v2/issues", Path: "/api/v2/issues"}}
	issue := `{"key":"K-1","blocked_by":[]}`
	stamped := `{"key":"K-1","blocked_by":[],"needs":[],"rank_revision":0}`
	wtobFxExpect(t, "answers/an issue's needs and rank_revision", true, wtobFxAnswers(compareWToB, body(base, issue, stamped), both...))
	wtobFxExpect(t, "answers/the same rules in B-to-H", false, wtobFxAnswers(compareBToH, body(base, issue, stamped), both...))
	wtobFxExpect(t, "answers/needs without WB-16", false, wtobFxAnswers(compareWToB, body(base, issue, stamped), wtobWB17Answer))
	wtobFxExpect(t, "answers/rank_revision without WB-17", false, wtobFxAnswers(compareWToB, body(base, issue, stamped), wtobWB16Answer))
	wtobFxExpect(t, "answers/list rows", true, wtobFxAnswers(compareWToB, body(base, `{"items":[`+issue+`,`+issue+`]}`, `{"items":[`+stamped+`,`+stamped+`]}`), both...))
	wtobFxExpect(t, "answers/a status change's issue and changed issues", true, wtobFxAnswers(compareWToB,
		body(base, `{"issue":`+issue+`,"changed":[{"issue":`+issue+`}]}`, `{"issue":`+stamped+`,"changed":[{"issue":`+stamped+`}]}`), both...))
	wtobFxExpect(t, "answers/needs holding an issue", false, wtobFxAnswers(compareWToB, body(base, issue, `{"key":"K-1","blocked_by":[],"needs":["X-1"],"rank_revision":0}`), both...))
	wtobFxExpect(t, "answers/rank_revision 1", false, wtobFxAnswers(compareWToB, body(base, issue, `{"key":"K-1","blocked_by":[],"needs":[],"rank_revision":1}`), both...))
	wtobFxExpect(t, "answers/needs on an object that is no issue", false, wtobFxAnswers(compareWToB, body(base, `{"key":"P"}`, `{"key":"P","needs":[]}`), both...))
	wtobFxExpect(t, "answers/a project's rank_revision", true, wtobFxAnswers(compareWToB, body(base, `{"key":"P"}`, `{"key":"P","rank_revision":0}`), both...))

	effects := func(kind string, wPayload, bPayload string, keyed bool) identifierWToBCase {
		row := func(payload string) r4TableRow {
			var p map[string]any
			if err := json.Unmarshal([]byte(payload), &p); err != nil {
				panic(err)
			}
			return wtobFxRow("id=3", "added", nil, map[string]any{"id": wtobFxNum(3), "type": kind, "payload": p})
		}
		topic := contracts.LegacyDispatchIssueSubject("K-1", kind)
		note := func(payload string) map[string]any {
			return wtobFxOutboxNote(1, 3, topic, topic, fmt.Sprintf(`{"id":3,"type":%q,"payload":%s,"notify":true}`, kind, payload))
		}
		side := func(win identifierTimeWindow, payload string) *identifierRequestEffectDelta {
			tables := map[string][]r4TableRow{"events": {row(payload)}}
			if keyed {
				tables["request_keys"] = []r4TableRow{wtobFxRow("idempotency_key=k,login=ada", "added", nil, map[string]any{
					"idempotency_key": "k", "login": "ada", "status": wtobFxNum(200), "response": identifierEffectPayload([]byte(payload + "\n"))})}
			}
			return wtobFxDelta(win, tables, map[string][]map[string]any{"nats": {note(payload)}}, nil)
		}
		return identifierWToBCase{Mode: compareWToB, W: wtobFxNeutral(side(wtobFxLWin, wPayload), nil), B: wtobFxNeutral(side(wtobFxRWin, bPayload), nil)}
	}
	wtobFxExpect(t, "effects/events rows, envelopes and stored answers", true, wtobFxEffects(compareWToB, effects("issue.updated", issue, stamped, true), both...))
	wtobFxExpect(t, "effects/the same rules in B-to-H", false, wtobFxEffects(compareBToH, effects("issue.updated", issue, stamped, true), both...))
	wtobFxExpect(t, "effects/rank_revision on another event type", false, wtobFxEffects(compareWToB, effects("comment.created", `{"key":"K-1"}`, `{"key":"K-1","rank_revision":0}`, false), wtobWB17Answer))
	wtobFxExpect(t, "effects/needs on another event type", false, wtobFxEffects(compareWToB, effects("project.updated", `{"key":"P","blocked_by":[]}`, `{"key":"P","blocked_by":[],"needs":[]}`, false), wtobWB16Answer))
	wtobFxExpect(t, "effects/a stored rank_revision of 1", false, wtobFxEffects(compareWToB, effects("issue.updated", issue, `{"key":"K-1","blocked_by":[],"needs":[],"rank_revision":1}`, true), both...))

	t.Run("observation", func(t *testing.T) {
		build := func(payload map[string]any) identifierWToBObservationCase {
			row := func(p map[string]any) r4TableRow {
				return r4TableRow{Key: "event=issue.updated", Columns: map[string]any{"type": "issue.updated", "payload": p}}
			}
			return identifierWToBObservationCase{Mode: compareWToB,
				W: r4Observation{Tables: map[string][]r4TableRow{"events": {row(map[string]any{"key": "K-1", "blocked_by": []any{}})}}},
				B: r4Observation{Tables: map[string][]r4TableRow{"events": {row(payload)}}}}
		}
		wtobFxExpect(t, "an R4 events row's needs", true, wtobFxR4(compareWToB, build(map[string]any{"key": "K-1", "blocked_by": []any{}, "needs": []any{}}), wtobWB16Observation))
		wtobFxExpect(t, "an R4 events row's needs holding an issue", false, wtobFxR4(compareWToB, build(map[string]any{"key": "K-1", "blocked_by": []any{}, "needs": []any{"X-1"}}), wtobWB16Observation))
		stored := func(member string, value any) identifierWToBObservationCase {
			payload := map[string]any{"key": "K-1", "blocked_by": []any{}, member: value}
			c := build(payload)
			c.W.Tables["request_keys"] = []r4TableRow{{Key: "idempotency_key=k", Columns: map[string]any{"response": map[string]any{"key": "K-1", "blocked_by": []any{}}}}}
			c.B.Tables["request_keys"] = []r4TableRow{{Key: "idempotency_key=k", Columns: map[string]any{"response": maps.Clone(payload)}}}
			return c
		}
		wtobFxExpect(t, "needs in an R4 snapshot table's stored answer: a gap", false, wtobFxR4(compareWToB, stored("needs", []any{}), wtobWB16Observation))
		wtobFxExpect(t, "rank_revision in an R4 snapshot table's stored answer: a gap", false, wtobFxR4(compareWToB, stored("rank_revision", wtobFxNum(0)), wtobWB17Observation))
	})
}

func wtobFxTestWB18(t *testing.T) {
	const own = "b8d5819464c5977c9f4d0c0fa59c2c2935afe957"
	inWindow := wtobFxRWin.Start.Add(time.Second).Format(time.RFC3339Nano)
	build := func(bTables map[string][]r4TableRow) identifierWToBCase {
		w := map[string][]r4TableRow{}
		for table := range bTables {
			if !slices.Contains(wtobFxBOnlyTables, table) && table != "fifth_table" {
				w[table] = slices.Clone(bTables[table])
			}
		}
		b := wtobFxDelta(wtobFxRWin, bTables, nil, nil)
		b.BuildCommit = own
		return identifierWToBCase{Mode: compareWToB, W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, w, nil, nil), nil), B: wtobFxNeutral(b, nil)}
	}
	expect := func(name string, pass bool, tables map[string][]r4TableRow) {
		t.Helper()
		wtobFxExpect(t, name, pass, wtobFxEffects(compareWToB, build(tables), wtobWB18Answer))
	}
	build1 := func(commit string, version any) map[string][]r4TableRow {
		return map[string][]r4TableRow{"text_tree_builds": {wtobFxRow("build_commit="+commit, "added", nil, map[string]any{"build_commit": commit, "version": version, "last_started": inWindow})}}
	}
	expect("text_tree_builds/B's own build at version 10", true, build1(own, wtobFxNum(10)))
	wtobFxExpect(t, "text_tree_builds/the same rules in B-to-H", false, wtobFxEffects(compareBToH, build(build1(own, wtobFxNum(10))), wtobWB18Answer))
	expect("text_tree_builds/a commit nothing announced", false, build1("cccc", nil))
	// A window's announcement names its side's own build (identifierWToBBuildColumns), so another
	// build reaches recordUnknownBuilds through a live process row of that build.
	unknown := build1("cccc", nil)
	unknown["server_processes"] = []r4TableRow{wtobFxRow("instance=p2", "added", nil, map[string]any{"instance": "p2", "commit": "cccc"})}
	expect("text_tree_builds/a commit a live process of the window runs, with no version", true, unknown)
	expect("text_tree_builds/another build at version 10", false, build1("cccc", wtobFxNum(10)))

	marks := func(comments []string, seqs ...int64) map[string][]r4TableRow {
		tables := map[string][]r4TableRow{
			"comment_watermarks": {
				wtobFxRow("w-old", "deleted", map[string]any{"issue_key": "K-1", "artifact_id": nil, "seq": wtobFxNum(3)}, nil),
				wtobFxRow("w-new", "added", nil, map[string]any{"issue_key": "K-1", "artifact_id": nil, "seq": wtobFxNum(5)}),
			},
			"comments": {
				wtobFxRow("id=c1", "added", nil, map[string]any{"id": "c1", "issue_key": "K-1", "artifact_id": nil}),
				wtobFxRow("id=c2", "changed", map[string]any{"id": "c2", "issue_key": "K-1", "artifact_id": nil}, map[string]any{"id": "c2", "issue_key": "K-1", "artifact_id": nil, "body": "x"}),
			},
		}
		for i, seq := range seqs {
			comment := comments[i]
			tables["comment_list_marks"] = append(tables["comment_list_marks"], wtobFxRow("m-"+comment, "added", nil,
				map[string]any{"issue_key": "K-1", "artifact_id": nil, "comment_id": comment, "seq": wtobFxNum(seq)}))
		}
		return tables
	}
	expect("comment_list_marks/consecutive marks, the last the list's watermark", true, marks([]string{"c1", "c2"}, 4, 5))
	expect("comment_list_marks/a mark that is not the watermark", false, marks([]string{"c1", "c2"}, 4, 6))
	expect("comment_list_marks/a mark at the watermark before the window", false, marks([]string{"c1", "c2"}, 3, 5))
	expect("comment_list_marks/two marks of one value", false, marks([]string{"c1", "c2"}, 5, 5))
	expect("comment_list_marks/a mark of a comment no write touched", false, marks([]string{"c1", "c9"}, 4, 5))

	progress := func(counted int64) map[string][]r4TableRow {
		return map[string][]r4TableRow{
			"issue_task_progress_rules": {wtobFxRow("issue_key=K-1", "added", nil, map[string]any{"issue_key": "K-1", "counted_version": wtobFxNum(counted), "rule": wtobFxTaskProgressRule})},
			"issues":                    {wtobFxRow("key=K-1", "changed", map[string]any{"key": "K-1", "tasks_version": wtobFxNum(1)}, map[string]any{"key": "K-1", "tasks_version": wtobFxNum(2)})},
		}
	}
	expect("issue_task_progress_rules/the version the count wrote", true, progress(2))
	expect("issue_task_progress_rules/another version", false, progress(1))

	repairs := func(owner string) map[string][]r4TableRow {
		return map[string][]r4TableRow{
			"meaning_vectors_owner_repairs": {wtobFxRow("id=1", "added", nil, map[string]any{"id": wtobFxNum(1), "kind": "comment_block", "owner_id": owner, "queued_at": inWindow, "seen_at": nil})},
			"comments":                      {wtobFxRow("id=c1", "added", nil, map[string]any{"id": "c1", "issue_key": "K-1"})},
		}
	}
	expect("meaning_vectors_owner_repairs/an owner the window's write touched", true, repairs("comment/c1"))
	expect("meaning_vectors_owner_repairs/an owner no write touched", false, repairs("comment/c9"))
	seen := func(at time.Time) map[string][]r4TableRow {
		tables := repairs("comment/c1")
		tables["meaning_vectors_owner_repairs"] = []r4TableRow{wtobFxRow("id=1", "added", nil,
			map[string]any{"id": wtobFxNum(1), "kind": "comment_block", "owner_id": "comment/c1", "queued_at": inWindow, "seen_at": at.Format(time.RFC3339Nano)})}
		return tables
	}
	expect("meaning_vectors_owner_repairs/seen by a repair pass inside B's window", true, seen(wtobFxRWin.End))
	expect("meaning_vectors_owner_repairs/seen after B's window closed", false, seen(wtobFxRWin.End.Add(time.Second)))
	expect("a fifth table W's schema lacks", false, map[string][]r4TableRow{"fifth_table": {wtobFxRow("id=1", "added", nil, map[string]any{"id": wtobFxNum(1)})}})

	t.Run("observation", func(t *testing.T) {
		build := func(commit string) identifierWToBObservationCase {
			return identifierWToBObservationCase{Mode: compareWToB,
				W: r4Observation{Tables: map[string][]r4TableRow{}},
				B: r4Observation{Tables: map[string][]r4TableRow{"text_tree_builds": {{Key: "build_commit=" + commit, Columns: map[string]any{"build_commit": commit, "version": wtobFxNum(10), "last_started": inWindow}}}},
					Answers: map[string]identifierObservedAnswer{"window:start": {BuildCommit: own}}, Window: wtobFxRWin}}
		}
		wtobFxExpect(t, "an R4 window's text tree build", true, wtobFxR4(compareWToB, build(own), wtobWB18Observation))
		wtobFxExpect(t, "an R4 window's text tree build of another commit", false, wtobFxR4(compareWToB, build("cccc"), wtobWB18Observation))
	})
}

func wtobFxTestWB19(t *testing.T) {
	t.Run("B's renderer version is the entry's", func(t *testing.T) {
		if pmdoc.RendererVersion != wtobWB19RendererB {
			t.Fatalf("pmdoc.RendererVersion is %d, and WB-19 permits renderer_version B %d: a raise of B's renderer version needs its own approved W-to-B list entry before WB-19 pairs these rows",
				pmdoc.RendererVersion, wtobWB19RendererB)
		}
	})
	version := func(key string, renderer int64, extra string) r4TableRow {
		return wtobFxRow(key, "added", nil, map[string]any{"artifact_id": "doc-1", "number": wtobFxNum(2), "renderer_version": wtobFxNum(renderer), "body": extra})
	}
	tree := func(v int64, content string) r4TableRow {
		return wtobFxRow(fmt.Sprintf("artifact_id=doc-1,number=2,version=%d", v), "added", nil, map[string]any{"artifact_id": "doc-1", "number": wtobFxNum(2), "version": wtobFxNum(v), "tree": content})
	}
	build := func(w, b map[string][]r4TableRow) identifierWToBCase {
		return identifierWToBCase{Mode: compareWToB, W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, w, nil, nil), nil), B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, b, nil, nil), nil)}
	}
	versions := func(b int64, extra string) identifierWToBCase {
		return build(map[string][]r4TableRow{"artifact_versions": {version("artifact_id=doc-1,number=2", 9, "x")}}, map[string][]r4TableRow{"artifact_versions": {version("artifact_id=doc-1,number=2", b, extra)}})
	}
	wtobFxExpect(t, "renderer_version 9 to 12", true, wtobFxEffects(compareWToB, versions(12, "x"), wtobWB19Answer))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxEffects(compareBToH, versions(12, "x"), wtobWB19Answer))
	wtobFxExpect(t, "renderer_version 9 to 10, B's before #9919", false, wtobFxEffects(compareWToB, versions(10, "x"), wtobWB19Answer))
	wtobFxExpect(t, "renderer_version 9 to 11", false, wtobFxEffects(compareWToB, versions(11, "x"), wtobWB19Answer))
	wtobFxExpect(t, "a version row that differs beyond renderer_version", false, wtobFxEffects(compareWToB, versions(12, "y"), wtobWB19Answer))
	trees := func(content string) identifierWToBCase {
		return build(map[string][]r4TableRow{"text_trees": {tree(8, "t")}}, map[string][]r4TableRow{"text_trees": {tree(10, content)}})
	}
	wtobFxExpect(t, "a text tree keyed by version 8 on W and 10 on B", true, wtobFxEffects(compareWToB, trees("t"), wtobWB19Answer))
	wtobFxExpect(t, "a text tree whose content differs beyond its version", false, wtobFxEffects(compareWToB, trees("u"), wtobWB19Answer))
	// Two trees alike but for their bytes, which nothing orders, pair only by their key across the
	// version, as each side's own rows of one render do.
	sum := func(b byte) string { return `\x` + strings.Repeat(fmt.Sprintf("%02x", b), 32) }
	stored := func(v int64, digest byte, created time.Time) r4TableRow {
		return wtobFxRow(fmt.Sprintf("sum=%s,mode=0,version=%d", sum(digest), v), "added", nil, map[string]any{
			"sum": sum(digest), "mode": wtobFxNum(0), "version": wtobFxNum(v), "tree": sum(digest + 1), "created_at": created.Format(time.RFC3339Nano)})
	}
	created := func(wAt, bAt time.Time) identifierWToBCase {
		return build(map[string][]r4TableRow{"text_trees": {stored(8, 0xa0, wAt), stored(8, 0xb0, wAt)}}, map[string][]r4TableRow{"text_trees": {stored(10, 0xa0, bAt), stored(10, 0xb0, bAt)}})
	}
	wIn, bIn := wtobFxLWin.Start.Add(time.Second), wtobFxRWin.Start.Add(time.Second)
	wtobFxExpect(t, "text trees paired by key, each created inside its side's window", true, wtobFxEffects(compareWToB, created(wIn, bIn), wtobWB19Answer))
	wtobFxExpect(t, "a W tree created before W's window", false, wtobFxEffects(compareWToB, created(wtobFxLWin.Start.Add(-time.Hour), bIn), wtobWB19Answer))
	wtobFxExpect(t, "a B tree created after B's window", false, wtobFxEffects(compareWToB, created(wIn, wtobFxRWin.End.Add(time.Second)), wtobWB19Answer))
}

func wtobFxTestWB20(t *testing.T) {
	handoff := func(phase string, serial any, withSerial bool) r4TableRow {
		after := map[string]any{"id": wtobFxNum(1), "issue_key": "K-1", "phase": phase, "version": wtobFxNum(1)}
		if withSerial {
			after["check_states_serial"] = serial
		}
		return wtobFxRow("id=1", "added", nil, after)
	}
	build := func(w, b map[string][]r4TableRow, caseID, answer string) identifierWToBCase {
		return identifierWToBCase{Mode: compareWToB, CaseID: caseID, Answer: answer,
			W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, w, nil, nil), nil), B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, b, nil, nil), nil)}
	}
	handoffs := func(phase string, serial any, serialRows ...r4TableRow) identifierWToBCase {
		b := map[string][]r4TableRow{"handoffs": {handoff(phase, serial, true)}}
		w := map[string][]r4TableRow{"handoffs": {handoff(phase, nil, false)}}
		if len(serialRows) > 0 {
			b["check_state_serials"] = serialRows
			w["check_state_serials"] = slices.Clone(serialRows)
		}
		return build(w, b, "", "")
	}
	wtobFxExpect(t, "handoffs/null on a review handoff", true, wtobFxEffects(compareWToB, handoffs("review", nil), wtobWB20Answer))
	wtobFxExpect(t, "handoffs/the same rules in B-to-H", false, wtobFxEffects(compareBToH, handoffs("review", nil), wtobWB20Answer))
	wtobFxExpect(t, "handoffs/non-null on a review handoff", false, wtobFxEffects(compareWToB, handoffs("review", wtobFxNum(3)), wtobWB20Answer))
	serial := wtobFxRow("issue_key=K-1", "changed", map[string]any{"issue_key": "K-1", "serial": wtobFxNum(3)}, map[string]any{"issue_key": "K-1", "serial": wtobFxNum(4)})
	wtobFxExpect(t, "handoffs/a test handoff's serial, even its issue's: a gap", false, wtobFxEffects(compareWToB, handoffs("test", wtobFxNum(4), serial), wtobWB20Answer))
	wtobFxExpect(t, "handoffs/a test handoff with null: a gap", false, wtobFxEffects(compareWToB, handoffs("test", nil), wtobWB20Answer))

	process := func(changes ...string) identifierWToBCase {
		return build(map[string][]r4TableRow{identifierProcessChangesTable: {}}, map[string][]r4TableRow{identifierProcessChangesTable: identifierProcessChangeRows(changes)}, "r4/ci/watch", "window:restart")
	}
	wtobFxExpect(t, "own_process_changes/the stopped process's CI record watch release", true, wtobFxEffects(compareWToB, process(wtobFxCIWatchRelease), wtobWB20Answer))
	wtobFxExpect(t, "own_process_changes/a second row", false, wtobFxEffects(compareWToB, process(wtobFxCIWatchRelease, "duty_holds dispatch-other: released by the stopped process"), wtobWB20Answer))

	head := func(rule int64, extra map[string]any) map[string]any {
		out := map[string]any{"repo": "r", "number": wtobFxNum(1), "state": "closed", "attribution_rule": wtobFxNum(rule)}
		maps.Copy(out, extra)
		return out
	}
	added := map[string]any{"attribution_complete": true, "ci_gave_up_sha": nil, "ci_record_expires_at": nil, "closed_at": nil, "head_before_sha": nil, "opened_at": nil}
	headsIn := func(answer string, bBeforeRule, bRule int64, bExtra map[string]any) identifierWToBCase {
		bAdded := maps.Clone(added)
		maps.Copy(bAdded, bExtra)
		return build(map[string][]r4TableRow{"pull_request_heads": {wtobFxRow("repo=r,number=1", "changed", head(12, nil), head(12, nil))}},
			map[string][]r4TableRow{"pull_request_heads": {wtobFxRow("repo=r,number=1", "changed", head(bBeforeRule, bAdded), head(bRule, bAdded))}},
			"r4/listener-reason/windows", answer)
	}
	heads := func(bBeforeRule, bRule int64, bExtra map[string]any) identifierWToBCase {
		return headsIn("window:prclose", bBeforeRule, bRule, bExtra)
	}
	wtobFxExpect(t, "pull_request_heads/B's columns and rule in the prclose window", true, wtobFxEffects(compareWToB, heads(12, 14, nil), wtobWB20Answer))
	wtobFxExpect(t, "pull_request_heads/the same rows in another window", false, wtobFxEffects(compareWToB, headsIn("window:resumed", 12, 14, nil), wtobWB20Answer))
	wtobFxExpect(t, "pull_request_heads/attribution_rule 13", false, wtobFxEffects(compareWToB, heads(12, 13, nil), wtobWB20Answer))
	wtobFxExpect(t, "pull_request_heads/a non-null new column", false, wtobFxEffects(compareWToB, heads(12, 14, map[string]any{"closed_at": wtobFxRWin.Start.Format(time.RFC3339Nano)}), wtobWB20Answer))
	wtobFxExpect(t, "pull_request_heads/attribution_rule 14 in a before image: a gap", false, wtobFxEffects(compareWToB, heads(14, 14, nil), wtobWB20Answer))
}

func wtobFxTestWB21(t *testing.T) {
	read := wtobFxLogLine("INFO", "webhook redelivery sweep read a page", "status", "200")
	sweep := wtobFxLogLine("INFO", wtobFxSweepText, "status", "200", "path", "/app/hook/deliveries")
	build := func(bLoop []r4LogEntry, bExpiry string) identifierWToBObservationCase {
		return identifierWToBObservationCase{Mode: compareWToB,
			W: r4Observation{Logs: map[string][]r4LogEntry{"first|loop-log": {read, read}, "expiry": {wtobFxLogLine("WARN", wtobFxExpiryTextW, "role", "deploy")}}},
			B: r4Observation{Logs: map[string][]r4LogEntry{"first|loop-log": bLoop, "expiry": {wtobFxLogLine("WARN", bExpiry, "role", "deploy")}}}}
	}
	good := build([]r4LogEntry{read, sweep, read}, wtobFxExpiryTextB)
	wtobFxExpect(t, "one sweep line per process and the reworded expiry notice", true, wtobFxR4(compareWToB, good, wtobWB21Observation))
	wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxR4(compareBToH, good, wtobWB21Observation))
	wtobFxExpect(t, "two sweep lines from one process", false, wtobFxR4(compareWToB, build([]r4LogEntry{read, sweep, sweep, read}, wtobFxExpiryTextB), wtobWB21Observation))
	warn := wtobFxLogLine("WARN", wtobFxSweepText, "status", "200", "path", "/app/hook/deliveries")
	wtobFxExpect(t, "the sweep line at WARN", false, wtobFxR4(compareWToB, build([]r4LogEntry{read, warn, read}, wtobFxExpiryTextB), wtobWB21Observation))
	wtobFxExpect(t, "another reworded line", false, wtobFxR4(compareWToB, build([]r4LogEntry{read, sweep, read}, "dispatch outbox: an expiry notice names nothing; it is passed over"), wtobWB21Observation))
	failed := wtobFxLogLine("WARN", "webhook redelivery sweep failed", "error", "status 503")
	withFailure := func(bFailure r4LogEntry) identifierWToBObservationCase {
		return identifierWToBObservationCase{Mode: compareWToB,
			W: r4Observation{Logs: map[string][]r4LogEntry{"cut-clean|loop-log": {read, failed}}},
			B: r4Observation{Logs: map[string][]r4LogEntry{"cut-clean|loop-log": {read, sweep, bFailure}}}}
	}
	wtobFxExpect(t, "the sweep line before a failure line W logs too", true, wtobFxR4(compareWToB, withFailure(failed), wtobWB21Observation))
	counted := withFailure(wtobFxLogLine("WARN", "webhook redelivery sweep failed", "error", "status 503", "listing_requests", "1"))
	var rules identifierWToBRules
	if err := wtobWB21Observation(&counted, &rules); err != nil || len(rules.TakeOuts) != 1 || !slices.Equal(rules.TakeOuts[0].Lines, []int{1}) {
		t.Errorf("a failure line with an added attribute must leave the sweep line taken out: err=%v take-outs=%+v", err, rules.TakeOuts)
	}
	wtobFxExpect(t, "a failure line with an attribute W's lacks stays a difference", false, wtobFxR4(compareWToB, counted, wtobWB21Observation))
	const cut = "r4/cause/webhook_redelivery/cut"
	costed := func(errorText string, extra ...string) r4LogEntry {
		attrs := []string{"error", errorText, "listing_requests", "1", "deliveries_in_window", "0", "app_calls", "1", "budget_stop", "false"}
		return wtobFxLogLine("WARN", wtobFxSweepFailedText, append(attrs, extra...)...)
	}
	inCase := func(caseID string, bFailure r4LogEntry) identifierWToBObservationCase {
		c := withFailure(bFailure)
		c.CaseID = caseID
		return c
	}
	wtobFxExpect(t, "the sweep failure's cost attributes in a named window", true, wtobFxR4(compareWToB, inCase(cut, costed("status 503")), wtobWB21Observation))
	wtobFxExpect(t, "the cost attributes in B-to-H", false, wtobFxR4(compareBToH, inCase(cut, costed("status 503")), wtobWB21Observation))
	wtobFxExpect(t, "a fifth attribute, the hook's", false, wtobFxR4(compareWToB, inCase(cut, costed("status 503", "hook", "h-1")), wtobWB21Observation))
	wtobFxExpect(t, "a rate attribute", false, wtobFxR4(compareWToB, inCase(cut, costed("status 503", "rate_remaining", "4999")), wtobWB21Observation))
	changed := wtobFxLogLine("WARN", wtobFxSweepFailedText, "error", "status 503", "listing_requests", "2", "deliveries_in_window", "0", "app_calls", "1", "budget_stop", "false")
	wtobFxExpect(t, "a changed cost value", false, wtobFxR4(compareWToB, inCase(cut, changed), wtobWB21Observation))
	wtobFxExpect(t, "an error that differs", false, wtobFxR4(compareWToB, inCase(cut, costed("status 500")), wtobWB21Observation))
	wtobFxExpect(t, "the cost attributes in a window the case does not name", false, wtobFxR4(compareWToB, inCase("r4/cause/webhook_redelivery/short", costed("status 503")), wtobWB21Observation))
	booted := func(wBoot, wOwn, bBoot, bOwn []r4LogEntry) identifierWToBObservationCase {
		return identifierWToBObservationCase{Mode: compareWToB, CaseID: cut,
			W: r4Observation{Logs: map[string][]r4LogEntry{"cut-crlf|boot|loop-log": wBoot, "cut-crlf|loop-log": wOwn}},
			B: r4Observation{Logs: map[string][]r4LogEntry{"cut-crlf|boot|loop-log": bBoot, "cut-crlf|loop-log": bOwn}}}
	}
	wtobFxExpect(t, "a window whose boot stream holds no failure line on either side", true,
		wtobFxR4(compareWToB, booted([]r4LogEntry{read}, []r4LogEntry{read, failed}, []r4LogEntry{read}, []r4LogEntry{read, costed("status 503")}), wtobWB21Observation))
	wtobFxExpect(t, "B's failure line in the boot stream where W's is in the window's own", false,
		wtobFxR4(compareWToB, booted([]r4LogEntry{read}, []r4LogEntry{read, failed}, []r4LogEntry{costed("status 503")}, []r4LogEntry{read, read}), wtobWB21Observation))
	wtobFxExpect(t, "a second failure line on B in the window's boot stream", false,
		wtobFxR4(compareWToB, booted([]r4LogEntry{read}, []r4LogEntry{read, failed}, []r4LogEntry{costed("status 503")}, []r4LogEntry{read, costed("status 503")}), wtobWB21Observation))
}

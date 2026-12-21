package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

var wtobTestStart = time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)

var wtobTestWindows = [2]identifierTimeWindow{
	{Start: wtobTestStart, End: wtobTestStart.Add(2 * time.Second)},
	{Start: wtobTestStart.Add(5 * time.Second), End: wtobTestStart.Add(7 * time.Second)},
}

const (
	wtobTestSubjectKey     = "notifications.dispatch.issue.K-1.issue.updated"
	wtobTestSubjectProject = "notifications.dispatch.issue.P1.K-1.issue.updated"
	wtobTestKnownEmpty     = `{"known":true,"items":[],"event_ids":[]}`
	wtobTestUnknown        = `{"known":false,"items":[],"event_ids":[]}`
	wtobTestScopeChallenge = `Bearer error="insufficient_scope", scope="person"`
)

// wtobTestSubjectBound is the bus's bound on a subject, 4 KiB less 64 bytes (maxSubjectBytes,
// internal/bus/nats.go:3697 at B), stated apart from the harness's own copy.
const wtobTestSubjectBound = 4<<10 - 64

// wtobTestAnswer is one side's answer (0 W, 1 B): Date at the side's server time, and for a body
// its Content-Type and Content-Length, then headers, where a nil value removes a header.
func wtobTestAnswer(side, status int, body string, headers map[string][]string) identifierObservedAnswer {
	at := wtobTestWindows[side].Start.Add(time.Second)
	h := http.Header{"Date": {at.Format(http.TimeFormat)}}
	if body != "" {
		h.Set("Content-Type", "application/json")
		h.Set("Content-Length", strconv.Itoa(len(body)))
	}
	for name, values := range headers {
		if values == nil {
			delete(h, http.CanonicalHeaderKey(name))
			delete(h, name)
			continue
		}
		h[http.CanonicalHeaderKey(name)] = slices.Clone(values)
	}
	return identifierObservedAnswer{Status: status, Header: h, Body: []byte(body), Window: wtobTestWindows[side], ServerTime: at}
}

func wtobTestHeaders(pairs ...any) map[string][]string {
	out := map[string][]string{}
	for i := 0; i < len(pairs); i += 2 {
		values, _ := pairs[i+1].([]string)
		out[pairs[i].(string)] = values
	}
	return out
}

type wtobTestRequest struct {
	method, pattern, path, query, body, key string
	prefer                                  bool
	cred                                    identifierCredentialKind
	proved                                  string
	replay, origin                          identifierWToBReplay
}

func wtobTestUnkeyed(method, pattern, path string) wtobTestRequest {
	return wtobTestRequest{method: method, pattern: pattern, path: path, replay: wtobReplayNone, origin: wtobReplayNone}
}

func wtobTestKeyed(method, pattern, path, key string) wtobTestRequest {
	r := wtobTestUnkeyed(method, pattern, path)
	r.key, r.replay = key, wtobReplayFresh
	return r
}

func (r wtobTestRequest) with(edit func(*wtobTestRequest)) wtobTestRequest {
	edit(&r)
	return r
}

func wtobTestCase(r wtobTestRequest, w, b identifierObservedAnswer, fixture identifierWToBFixture) identifierWToBCase {
	sent := &identifierSentRequest{Method: r.method, Pattern: r.pattern, Path: r.path, RawQuery: r.query, Body: []byte(r.body),
		IdempotencyKey: r.key, Prefer: r.prefer, Credential: r.cred}
	if r.body != "" {
		sent.ContentType = "application/json"
	}
	w.Method, b.Method, w.Sent, b.Sent = r.method, r.method, sent, sent
	return identifierWToBCase{
		Mode: compareWToB, W: w, B: b, Fixture: fixture,
		Request: identifierWToBRequest{
			Method: r.method, Pattern: r.pattern, Path: r.path, RawQuery: r.query, Body: []byte(r.body),
			IdempotencyKey: r.key, Prefer: r.prefer, Credential: r.cred, ProvedSession: r.proved,
			Replay: r.replay, KeyOrigin: r.origin,
		},
	}
}

func wtobTestDelta(side int, tables map[string][]r4TableRow, calls map[string][]map[string]any) *identifierRequestEffectDelta {
	if tables == nil {
		tables = map[string][]r4TableRow{}
	}
	if calls == nil {
		calls = map[string][]map[string]any{}
	}
	return &identifierRequestEffectDelta{Tables: tables, Probes: map[string]int64{}, Calls: calls, Window: wtobTestWindows[side]}
}

func wtobTestEvent(id int64, kind string, payload map[string]any, destinations ...string) r4TableRow {
	if payload == nil {
		payload = map[string]any{}
	}
	dest := make([]any, len(destinations))
	for i, d := range destinations {
		dest[i] = d
	}
	return r4TableRow{Key: fmt.Sprintf("id=%d", id), Columns: map[string]any{"operation": "added", "after": map[string]any{
		"id": json.Number(strconv.FormatInt(id, 10)), "type": kind, "payload": payload, "published_destinations": dest,
	}}}
}

func wtobTestRead(subject string) map[string]any {
	query := "subject=" + url.QueryEscape(subject)
	return identifierProbeCall(http.MethodGet, "/v1/interests/", http.StatusOK, &identifierCapturedRequest{
		Host: "127.0.0.1:2002", EscapedPath: "/v1/interests/", RawQuery: query, RequestURI: "/v1/interests/?" + query,
		Query: map[string]any{"subject": []any{subject}}, Header: map[string]any{},
	})
}

func wtobTestCall(method, path string, status int) map[string]any {
	return identifierProbeCall(method, path, status, &identifierCapturedRequest{
		Host: "127.0.0.1:2002", EscapedPath: path, RequestURI: path, Query: map[string]any{}, Header: map[string]any{},
	})
}

func wtobTestPublish(subject string, eventID int64) map[string]any {
	return map[string]any{"subject": subject, "headers": map[string]any{},
		"data": identifierEffectPayload([]byte(fmt.Sprintf(`{"event_id":"dispatch-%d"}`, eventID)))}
}

func wtobTestKeyRow(key string, after map[string]any) r4TableRow {
	after["idempotency_key"] = key
	return r4TableRow{Key: "login=alice,idempotency_key=" + key, Columns: map[string]any{"operation": "added", "after": after}}
}

func wtobTestLines(lines ...string) []any {
	out := make([]any, len(lines))
	for i, line := range lines {
		out[i] = line
	}
	return out
}

// wtobTestFramed frames a as net/http does, chunked with no Content-Length where its body passes
// the 2,048-byte buffer.
func wtobTestFramed(a identifierObservedAnswer) identifierObservedAnswer {
	if len(a.Body) > identifierBufferBeforeChunkingLength {
		a.Header = a.Header.Clone()
		a.Header.Del("Content-Length")
		a.TransferEncoding = []string{"chunked"}
	}
	return a
}

func wtobTestDecode(t *testing.T, raw string) any {
	t.Helper()
	v, err := decodeStrictJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// wtobTestSnapshot is an after snapshot of tables, each row's columns as row_to_json writes them.
// A table with no rows is one the snapshot read and found empty.
func wtobTestSnapshot(t *testing.T, tables map[string][]map[string]any) map[string]identifierSnapshotTable {
	t.Helper()
	out := make(map[string]identifierSnapshotTable, len(tables))
	for table, rows := range tables {
		snapshot := identifierSnapshotTable{Rows: map[string]map[string]json.RawMessage{}}
		for index, row := range rows {
			columns := make(map[string]json.RawMessage, len(row))
			for column, value := range row {
				raw, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				columns[column] = raw
			}
			snapshot.Rows[fmt.Sprintf(`{"row":%d}`, index)] = columns
		}
		out[table] = snapshot
	}
	return out
}

func wtobTestAfter(t *testing.T, c identifierWToBCase, tables map[string][]map[string]any) identifierWToBCase {
	t.Helper()
	c.RightAfter = wtobTestSnapshot(t, tables)
	return c
}

func wtobTestClassify(t *testing.T, c *identifierWToBCase, shape identifierWToBShape) {
	t.Helper()
	if err := identifierWToBClassify(c); err != nil {
		t.Fatalf("classify: %v", err)
	}
	if c.Shape != shape {
		t.Fatalf("the classifier gave shape %v, want %v", c.Shape, shape)
	}
}

// wtobTestCompare compares the two answers under the answer rules alone: path rules and take-outs
// act on request effects, which their own subtests hold the builders to.
func wtobTestCompare(w, b identifierObservedAnswer, rules identifierWToBRules, mode identifierComparisonMode) identifierComparisonResult {
	cfg := identifierComparisonConfig{Mode: mode, IDBinder: newIdentifierIDBinder()}
	identifierWToBApply(&cfg, identifierWToBRules{Answer: rules.Answer}, nil)
	w.RequestEffects, b.RequestEffects = nil, nil
	return compareIdentifierAnswersUnrecorded(w, b, cfg)
}

type wtobTestOutcome int

const (
	wtobTestPasses wtobTestOutcome = iota
	wtobTestFails
	wtobTestNoRule
	wtobTestRefused
)

type wtobTestBuilder func(*identifierWToBCase, *identifierWToBRules) error

func wtobTestBuilders(builders ...wtobTestBuilder) wtobTestBuilder {
	return func(c *identifierWToBCase, out *identifierWToBRules) error {
		for _, build := range builders {
			if err := build(c, out); err != nil {
				return err
			}
		}
		return nil
	}
}

type wtobTestAnswerCase struct {
	name  string
	c     identifierWToBCase
	shape identifierWToBShape
	build wtobTestBuilder
	want  wtobTestOutcome
}

// wtobTestRunAnswers classifies each case, runs its builder and compares its answers. A passing
// case also fails in B-to-H and where W stands for B; a failing case fails with the builder's rule
// chosen, so the rule's own clause is what fails it; a no-rule case is a cell no entry names, so
// its difference fails, and it keeps at most the take-out of its write's interests reads, which
// WB-1 judges apart from the value; a refused case is one the builder cannot account for.
func wtobTestRunAnswers(t *testing.T, cases []wtobTestAnswerCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.c
			wtobTestClassify(t, &c, tc.shape)
			var rules identifierWToBRules
			err := tc.build(&c, &rules)
			if tc.want == wtobTestRefused {
				if err == nil {
					t.Fatalf("the builder must refuse this case, got %d answer rules", len(rules.Answer))
				}
				return
			}
			if err != nil {
				t.Fatalf("builder: %v", err)
			}
			res := wtobTestCompare(c.W, c.B, rules, compareWToB)
			switch tc.want {
			case wtobTestNoRule:
				if len(rules.Answer)+len(rules.Paths) != 0 || !wtobTestOnlyInterestReads(rules.TakeOuts) {
					t.Fatalf("no entry names this cell, got %d answer rules, %d path rules, take-outs %+v", len(rules.Answer), len(rules.Paths), rules.TakeOuts)
				}
				if res.Equal {
					t.Fatal("a difference no entry names must fail")
				}
			case wtobTestFails:
				if len(rules.Answer) == 0 {
					t.Fatal("the entry's rule must be chosen for its clause to fail")
				}
				if res.Equal {
					t.Fatal("the difference outside the entry's clauses must fail")
				}
			case wtobTestPasses:
				if !res.Equal {
					t.Fatalf("the entry's exact difference must pass: %v", res.Differences)
				}
				if res := wtobTestCompare(c.W, c.B, rules, compareBToH); res.Equal {
					t.Fatal("B-to-H must refuse the entry's rules")
				}
				if len(rules.Answer) > 0 {
					if res := wtobTestCompare(c.W, c.W, rules, compareWToB); res.Equal {
						t.Fatal("B answering as W must fail where the entry says B differs")
					}
				}
			}
		})
	}
}

// wtobTestOnlyInterestReads reports whether each take-out is a write's interests reads: calls of
// B's listener log, lowering listener_requests by exactly their count, and nothing else.
func wtobTestOnlyInterestReads(takeOuts []identifierWToBTakeOut) bool {
	for _, o := range takeOuts {
		if o.Side != 1 || o.Log != "listener" || len(o.Calls) == 0 || o.Table != "" || len(o.Rows) != 0 || o.WholeTable || o.Stream != "" || len(o.Lines) != 0 {
			return false
		}
		if len(o.Probes) != 1 || o.Probes["listener_requests"] != int64(len(o.Calls)) {
			return false
		}
	}
	return true
}

// wtobTestApplyPaths runs, in order, each path rule at at on left and right, as the comparator runs
// the rules of one path, and reports whether the strict comparison after them sees the two equal.
func wtobTestApplyPaths(t *testing.T, rules identifierWToBRules, at string, left, right any) (bool, error) {
	t.Helper()
	matched := false
	for _, p := range rules.Paths {
		if p.At != at {
			continue
		}
		matched = true
		var res identifierComparisonResult
		var done bool
		var err error
		left, right, done, err = p.Rule.UnwrapBody(left, right, identifierComparisonConfig{Mode: compareWToB, IDBinder: newIdentifierIDBinder()}, &res)
		if err != nil {
			return false, err
		}
		if done {
			return true, nil
		}
	}
	if !matched {
		t.Fatalf("no path rule at %s among %d", at, len(rules.Paths))
	}
	return reflect.DeepEqual(left, right), nil
}

func wtobTestBuild(t *testing.T, c identifierWToBCase, shape identifierWToBShape, build wtobTestBuilder) identifierWToBRules {
	t.Helper()
	wtobTestClassify(t, &c, shape)
	var rules identifierWToBRules
	if err := build(&c, &rules); err != nil {
		t.Fatalf("builder: %v", err)
	}
	return rules
}

// wtobTestTakenCalls is each call index the take-outs of side take out of log.
func wtobTestTakenCalls(rules identifierWToBRules, side int, log string) ([]int, int64) {
	var calls []int
	var requests int64
	for _, takeOut := range rules.TakeOuts {
		if takeOut.Side == side && takeOut.Log == log {
			calls = append(calls, takeOut.Calls...)
			requests += takeOut.Probes["listener_requests"]
		}
	}
	return calls, requests
}

var wtobTestAllAnswerBuilders = []wtobTestBuilder{
	wtobWB1Answer, wtobWB2Answer, wtobWB3Answer, wtobWB4aAnswer, wtobWB4bAnswer, wtobWB4cAnswer, wtobWB4dAnswer, wtobWB5Answer,
	wtobWB6aAnswer, wtobWB6bAnswer, wtobWB6cAnswer, wtobWB6dAnswer, wtobWB6fAnswer, wtobWB7Answer, wtobWB8Answer, wtobWB9aAnswer,
	wtobWB9bAnswer, wtobWB11aAnswer, wtobWB12aAnswer, wtobWB12bAnswer, wtobWB12cAnswer, wtobWB14aAnswer, wtobWB14bAnswer, wtobWB30Answer,
	wtobWB31Answer, wtobWB32Answer, wtobWB38Answer,
}

func TestIdentifierWToBListV2Answers(t *testing.T) {
	t.Parallel()
	vary := []string{"Accept-Encoding", "Dispatch-Trees"}
	merged := []string{"Accept-Encoding, Dispatch-Trees"}
	mergedPrefer := []string{"Accept-Encoding, Dispatch-Trees, Prefer"}
	replayed := []string{"?1"}
	preferApplied := []string{`return=representation; include="dispatch-recipients"`}

	t.Run("contract", func(t *testing.T) {
		c := wtobTestCase(wtobTestUnkeyed(http.MethodPost, "/api/v1/issues", "/api/v1/issues"), wtobTestAnswer(0, 201, "{}\n", nil), wtobTestAnswer(1, 201, "{}\n", nil), identifierWToBFixture{})
		session := "ses-a"
		attempted := func(state, delivery string, kept bool) expectedWriteRecipients {
			return expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{{Kind: "session", ID: session, State: "attempted",
				Attempts: []expectedRecipientAttempt{{ItemID: "m-1", Target: "session:" + session, State: state, Delivery: delivery, Kept: kept, Attempt: 1}}}}}
		}
		routed := expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{{Kind: "session", ID: session, State: "routed"}}}
		person := expectedRecipientItem{Kind: "person", ID: "alice", State: "inbox"}
		bob := expectedRecipientItem{Kind: "person", ID: "bob", State: "inbox"}
		otherAttempt := expectedRecipientItem{Kind: "session", ID: "ses-b", State: "attempted",
			Attempts: []expectedRecipientAttempt{{ItemID: "m-1", Target: "session:ses-b", State: "pending", Delivery: "aside", Attempt: 1}}}
		with := func(base expectedWriteRecipients, items ...expectedRecipientItem) expectedWriteRecipients {
			base.Items = slices.Concat(base.Items, items)
			return base
		}
		known := expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{}}
		all, v1, wb4c := wtobCensus10Patterns, wtobV1Patterns, wtobWB4cHeaderPatterns
		for _, tc := range []struct {
			name   string
			want   expectedWriteRecipients
			admits wtobPatterns
			ok     bool
		}{
			{"attempted-pending", attempted("pending", "aside", false), all, true},
			{"attempted-queued-kept", attempted("queued", "steer", true), all, true},
			{"attempted-pending-kept", attempted("pending", "aside", true), all, false},
			{"attempted-queued-aside", attempted("queued", "aside", true), all, false},
			{"routed-session", routed, all, true},
			{"routed-session-outside-wb1", routed, v1, false},
			{"routed-then-person", expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{routed.Items[0], person}}, all, true},
			{"person-then-routed", expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{person, routed.Items[0]}}, all, false},
			{"two-routed", expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{routed.Items[0], {Kind: "session", ID: "ses-b", State: "routed"}}}, all, false},
			{"role", expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{{Kind: "role", ID: "reviewer", State: "routed"}}}, all, false},
			{"unknown-off-its-routes", wtobUnknownAudience(), all, false},
			{"known-event-outside-wb1", expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{}}, v1, true},
			{"two-attempted-sessions", with(attempted("pending", "aside", false), otherAttempt), all, false},
			{"two-attempted-sessions-outside-wb1", with(attempted("pending", "aside", false), otherAttempt), v1, false},
			{"attempted-then-routed", with(attempted("pending", "aside", false), expectedRecipientItem{Kind: "session", ID: "ses-b", State: "routed"}), all, false},
			{"two-person-inboxes", with(known, person, bob), all, false},
			{"two-person-inboxes-outside-wb1", with(known, person, bob), v1, false},
			{"routed-then-two-person-inboxes", with(routed, person, bob), all, false},
			{"routed-then-person-inbox", with(routed, person), all, true},
			{"person-then-attempted", with(known, person, otherAttempt), all, false},
			{"wb4c-header-routed-session", routed, wb4c, true},
			{"wb4c-header-known-event", known, wb4c, true},
			{"wb4c-header-person-inbox", with(known, person), wb4c, false},
			{"wb4c-header-attempted-session", attempted("pending", "aside", false), wb4c, false},
			{"wb4c-header-routed-then-person-inbox", with(routed, person), wb4c, false},
			{"wb4c-header-two-routed", with(routed, expectedRecipientItem{Kind: "session", ID: "ses-b", State: "routed"}), wb4c, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := wtobContractPattern(&c, tc.want, tc.admits)
				if (err == nil) != tc.ok {
					t.Fatalf("pattern error = %v, want accepted %v", err, tc.ok)
				}
			})
		}
		t.Run("own-removal", func(t *testing.T) {
			removal := func(pattern, path string) identifierWToBCase {
				b := wtobTestAnswer(1, http.StatusNoContent, "", nil)
				b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": {
					wtobTestEvent(11, "subscription.remove_requested", map[string]any{"session_id": "ses-a"}),
					wtobTestEvent(12, "subscription.removed", map[string]any{"session_id": "ses-a"}, wtobTestSubjectKey),
				}}, nil)
				removed := wtobTestCase(wtobTestKeyed(http.MethodDelete, pattern, path, "k-r"), wtobTestAnswer(0, http.StatusForbidden, "", nil), b, identifierWToBFixture{})
				removed.Shape = wtobShapeRefusedWrite
				return removed
			}
			own := removal("/api/v2/issues/{key}/subscribers/{session_id}", "/api/v2/issues/K-1/subscribers/ses-a")
			events := func(ids ...int64) expectedWriteRecipients {
				return expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: ids}
			}
			for _, tc := range []struct {
				name   string
				c      identifierWToBCase
				want   expectedWriteRecipients
				admits wtobPatterns
				own    bool
			}{
				{"the-published-removal", own, events(12), all, true},
				{"the-request-event", own, events(11), all, false},
				{"both-events", own, events(11, 12), all, false},
				{"outside-its-surfaces", own, events(12), wb4c, false},
				{"a-document-delete", removal("/api/v2/artifacts/{id}", "/api/v2/artifacts/doc-1"), events(12), all, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if pattern, _ := wtobContractPattern(&tc.c, tc.want, tc.admits); (pattern == "own removal") != tc.own {
						t.Fatalf("pattern %q, want the own-removal pattern %v", pattern, tc.own)
					}
				})
			}
		})
	})

	t.Run("WB-1", func(t *testing.T) {
		write := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues", "/api/v1/issues")
		w := wtobTestAnswer(0, 201, `{"key":"K-1"}`+"\n", nil)
		answer := func(recipients string, edit func(*identifierObservedAnswer)) identifierObservedAnswer {
			b := wtobTestAnswer(1, 201, `{"key":"K-1","write_recipients":`+recipients+`}`+"\n", nil)
			if edit != nil {
				edit(&b)
			}
			return b
		}
		withEffects := func(a identifierObservedAnswer, events ...r4TableRow) identifierObservedAnswer {
			a.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": events}, map[string][]map[string]any{
				"listener": {wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectProject)},
			})
			return a
		}
		wEffects := w
		wEffects.RequestEffects = wtobTestDelta(0, nil, nil)
		issueEvent := wtobTestEvent(7, "issue.created", nil, wtobTestSubjectKey, wtobTestSubjectProject)
		routedEvent := wtobTestEvent(7, "issue.created", nil, wtobTestSubjectKey, "notifications.agent.ses-a")
		commentEvent := wtobTestEvent(7, "comment.created", map[string]any{"id": "c-1"}, wtobTestSubjectKey, "notifications.agent.ses-a")
		known := `{"known":true,"items":[],"event_ids":[7]}`
		routed := `{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[7]}`
		personThenRouted := `{"known":true,"items":[{"kind":"person","id":"alice","state":"inbox"},{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[7]}`
		routedPerson := `{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"},{"kind":"person","id":"alice","state":"inbox"}],"event_ids":[7]}`
		subscriber := `{"known":true,"items":[{"kind":"session","id":"ses-sub","state":"subscribed"}],"event_ids":[7]}`
		inbox := identifierWToBFixture{InboxPerson: map[int64][]string{7: {"alice"}}}
		subscriberFixture := identifierWToBFixture{Recipients: &expectedWriteRecipients{Known: true, EventIDs: []int64{7},
			Items: []expectedRecipientItem{{Kind: "session", ID: "ses-sub", State: "subscribed"}}}}
		interrupt := wtobTestUnkeyed(http.MethodPost, "/api/v2/agents/{session_id}/interrupts", "/api/v2/agents/ses-a/interrupts")
		interruptW := wtobTestAnswer(0, 200, `{"withdrawn":0}`+"\n", nil)
		interruptB := withEffects(wtobTestAnswer(1, 200, `{"withdrawn":0,"write_recipients":`+wtobTestUnknown+`}`+"\n", nil))
		interruptV1 := wtobTestUnkeyed(http.MethodPost, "/api/v1/agents/{session_id}/interrupts", "/api/v1/agents/ses-a/interrupts")
		deployV1 := wtobTestUnkeyed(http.MethodPost, "/api/v1/deploys", "/api/v1/deploys")
		deployV2 := wtobTestUnkeyed(http.MethodPost, "/api/v2/deploys", "/api/v2/deploys")
		deployW := func(status int) identifierObservedAnswer { return wtobTestAnswer(0, status, `{"id":1}`+"\n", nil) }
		deployB := func(status int, recipients string, events ...r4TableRow) identifierObservedAnswer {
			return withEffects(wtobTestAnswer(1, status, `{"id":1,"write_recipients":`+recipients+`}`+"\n", nil), events...)
		}
		rewriteV1 := wtobTestUnkeyed(http.MethodPost, "/api/v1/asks/{id}/rewrites", "/api/v1/asks/a-1/rewrites")
		rewriteW := func(started bool) identifierObservedAnswer {
			return wtobTestAnswer(0, 202, fmt.Sprintf(`{"ask_id":"a-1","started":%t}`, started)+"\n", nil)
		}
		rewriteB := func(started bool, recipients string, events ...r4TableRow) identifierObservedAnswer {
			return withEffects(wtobTestAnswer(1, 202, fmt.Sprintf(`{"ask_id":"a-1","started":%t,"write_recipients":%s}`, started, recipients)+"\n", nil), events...)
		}
		rewriting := wtobTestEvent(7, "ask.rewriting", map[string]any{"id": "a-1"}, wtobTestSubjectKey)
		rewriteFailed := func(id int64, ask string) r4TableRow {
			return wtobTestEvent(id, "ask.rewrite_failed", map[string]any{"id": ask}, wtobTestSubjectKey)
		}
		rewriteV2Queried := wtobTestUnkeyed(http.MethodPost, "/api/v2/asks/{id}/rewrites", "/api/v2/asks/a-1/rewrites").with(func(r *wtobTestRequest) {
			r.query, r.cred = "session=ses-a", credPersonalPerson
		})
		startedInbox := func(login string, events string) string {
			return `{"known":false,"items":[{"kind":"person","id":"` + login + `","state":"inbox"}],"event_ids":` + events + `}`
		}
		definition := wtobTestUnkeyed(http.MethodPost, "/api/v2/definitions", "/api/v2/definitions")
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"known-event", wtobTestCase(write, wEffects, withEffects(answer(known, nil), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"routed-session", wtobTestCase(write, wEffects, withEffects(answer(routed, nil), routedEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"routed-session-no-subject-names", wtobTestCase(write, wEffects, withEffects(answer(strings.ReplaceAll(routed, "ses-a", "ses-b"), nil), routedEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"person-inbox", wtobTestCase(write, wEffects, withEffects(answer(`{"known":true,"items":[{"kind":"person","id":"alice","state":"inbox"}],"event_ids":[7]}`, nil), wtobTestEvent(7, "comment.created", map[string]any{"id": "c-1"}, wtobTestSubjectKey)), inbox), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"routed-session-and-person-inbox", wtobTestCase(write, wEffects, withEffects(answer(routedPerson, nil), commentEvent), inbox), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"person-inbox-before-routed-session", wtobTestCase(write, wEffects, withEffects(answer(personThenRouted, nil), commentEvent), inbox), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"person-inbox-on-a-withdrawn-message", wtobTestCase(write, wEffects, withEffects(answer(known, nil), wtobTestEvent(7, "message.withdrawn", nil, wtobTestSubjectKey)), inbox), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"role-recipient", wtobTestCase(write, wEffects, func() identifierObservedAnswer {
				b := withEffects(answer(known, nil), wtobTestEvent(7, "comment.created", map[string]any{"id": "c-1"}, wtobTestSubjectKey))
				b.RequestEffects.Tables["comment_deliveries"] = []r4TableRow{{Key: "comment_id=c-1", Columns: map[string]any{"operation": "added", "after": map[string]any{
					"comment_id": "c-1", "target": "role:reviewer", "state": "pending", "delivery": "aside", "attempt": json.Number("1"),
				}}}}
				return b
			}(), identifierWToBFixture{InboxPerson: map[int64][]string{7: {}}}), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"subscriber-without-fixture", wtobTestCase(write, wEffects, withEffects(answer(subscriber, nil), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"subscriber-from-fixture", wtobTestCase(write, wEffects, withEffects(answer(subscriber, nil), issueEvent), subscriberFixture), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"not-final", wtobTestCase(write, wEffects, withEffects(wtobTestAnswer(1, 201, `{"write_recipients":`+known+`,"key":"K-1"}`+"\n", nil), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"missing-lf", wtobTestCase(write, wEffects, withEffects(wtobTestAnswer(1, 201, `{"key":"K-1","write_recipients":`+known+`}`, nil), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"extra-member", wtobTestCase(write, wEffects, withEffects(wtobTestAnswer(1, 201, `{"key":"K-1","x":1,"write_recipients":`+known+`}`+"\n", nil), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"status-change", wtobTestCase(write, wEffects, withEffects(answer(known, func(b *identifierObservedAnswer) { b.Status = 200 }), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"pref-applied", wtobTestCase(write, wEffects, withEffects(answer(known, func(b *identifierObservedAnswer) { b.Header.Set("Preference-Applied", preferApplied[0]) }), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"unkeyed-vary", wtobTestCase(write, wtobTestAnswer(0, 201, `{"key":"K-1"}`+"\n", wtobTestHeaders("Vary", vary)), withEffects(answer(known, func(b *identifierObservedAnswer) { b.Header["Vary"] = merged }), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"unknown-audience-of-an-interrupt", wtobTestCase(interrupt, interruptW, interruptB, identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"unknown-audience-of-an-interrupt-that-withdrew", wtobTestCase(interrupt, interruptW,
				withEffects(wtobTestAnswer(1, 200, `{"withdrawn":1,"write_recipients":{"known":false,"items":[],"event_ids":[7]}}`+"\n", nil), wtobTestEvent(7, "message.withdrawn", nil, wtobTestSubjectKey)),
				identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestNoRule},
			{"unknown-audience-elsewhere", wtobTestCase(write, wEffects, withEffects(answer(wtobTestUnknown, nil)), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"unknown-audience-of-a-v1-interrupt", wtobTestCase(interruptV1, interruptW, interruptB, identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"unknown-audience-of-a-new-v1-deploy", wtobTestCase(deployV1, deployW(201), deployB(201, wtobTestUnknown), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"unknown-audience-of-a-new-v2-deploy", wtobTestCase(deployV2, deployW(201), deployB(201, wtobTestUnknown), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"known-audience-of-a-new-deploy", wtobTestCase(deployV1, deployW(201), deployB(201, wtobTestKnownEmpty), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"unknown-audience-of-a-deploy-named-again", wtobTestCase(deployV1, deployW(200), deployB(200, wtobTestUnknown), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"unknown-audience-of-a-new-deploy-with-an-event", wtobTestCase(deployV2, deployW(201),
				deployB(201, `{"known":false,"items":[],"event_ids":[7]}`, wtobTestEvent(7, "deploy.recorded", nil, wtobTestSubjectKey)),
				identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestNoRule},
			{"unknown-audience-of-a-started-v1-rewrite", wtobTestCase(rewriteV1, rewriteW(true),
				rewriteB(true, `{"known":false,"items":[{"kind":"person","id":"alice","state":"inbox"}],"event_ids":[7]}`, rewriting), inbox),
				wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"unknown-audience-of-a-started-v1-rewrite-whose-run-failed-in-its-window", wtobTestCase(rewriteV1, rewriteW(true),
				rewriteB(true, startedInbox("alice", "[7]"), rewriting, rewriteFailed(8, "a-1")), inbox),
				wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"unknown-audience-of-a-started-v2-rewrite-under-a-session-parameter-whose-run-failed", wtobTestCase(rewriteV2Queried, rewriteW(true),
				rewriteB(true, startedInbox("alice", "[7]"), rewriting, rewriteFailed(8, "a-1")), inbox),
				wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"a-started-rewrite's-event-ids-naming-its-run's-failure", wtobTestCase(rewriteV1, rewriteW(true),
				rewriteB(true, startedInbox("alice", "[8]"), rewriting, rewriteFailed(8, "a-1")), inbox),
				wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"a-started-rewrite's-event-ids-naming-its-run's-failure-too", wtobTestCase(rewriteV1, rewriteW(true),
				rewriteB(true, startedInbox("alice", "[7,8]"), rewriting, rewriteFailed(8, "a-1")), inbox),
				wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"a-started-rewrite's-known-audience", wtobTestCase(rewriteV1, rewriteW(true),
				rewriteB(true, `{"known":true,"items":[{"kind":"person","id":"alice","state":"inbox"}],"event_ids":[7]}`, rewriting, rewriteFailed(8, "a-1")), inbox),
				wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"a-started-rewrite's-inbox-item-for-another-login", wtobTestCase(rewriteV1, rewriteW(true),
				rewriteB(true, startedInbox("bob", "[7]"), rewriting, rewriteFailed(8, "a-1")), inbox),
				wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"a-started-rewrite-beside-a-failure-of-another-ask", wtobTestCase(rewriteV1, rewriteW(true),
				rewriteB(true, startedInbox("alice", "[7]"), rewriting, rewriteFailed(8, "a-2")), identifierWToBFixture{InboxPerson: map[int64][]string{7: {"alice"}, 8: {"alice"}}}),
				wtobShapeObject, wtobWB1Answer, wtobTestNoRule},
			{"a-started-rewrite-after-a-failure-of-its-ask", wtobTestCase(rewriteV1, rewriteW(true),
				rewriteB(true, startedInbox("alice", "[7]"), rewriteFailed(6, "a-1"), rewriting), identifierWToBFixture{InboxPerson: map[int64][]string{6: {"alice"}, 7: {"alice"}}}),
				wtobShapeObject, wtobWB1Answer, wtobTestNoRule},
			{"unknown-audience-of-a-rewrite-its-running-run-answered", wtobTestCase(rewriteV1, rewriteW(false), rewriteB(false, wtobTestUnknown), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestNoRule},
			{"known-audience-of-a-rewrite-its-running-run-answered", wtobTestCase(rewriteV1, rewriteW(false), rewriteB(false, wtobTestKnownEmpty), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestNoRule},
			{"unknown-audience-of-a-definition", wtobTestCase(definition, wtobTestAnswer(0, 201, `{"id":"d-1"}`+"\n", nil),
				withEffects(wtobTestAnswer(1, 201, `{"id":"d-1","write_recipients":`+wtobTestUnknown+`}`+"\n", nil)), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"w-created-key", wtobTestCase(write.with(func(r *wtobTestRequest) { r.key, r.replay = "k-1", wtobReplayWCreated }), wEffects, withEffects(answer(known, nil), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestNoRule},
		})

		persons := func(logins ...string) string {
			items := make([]string, len(logins))
			for i, login := range logins {
				items[i] = `{"kind":"person","id":"` + login + `","state":"inbox"}`
			}
			return `{"known":true,"items":[` + strings.Join(items, ",") + `],"event_ids":[7]}`
		}

		t.Run("person-inbox-read-1", func(t *testing.T) {
			replied := "2026-12-17T08:00:05+00:00"
			thread := func(login, threadID string, repliedAt, dismissedAt any) map[string]any {
				return map[string]any{"login": login, "thread_id": threadID, "kind": "comment", "replied_at": repliedAt, "dismissed_at": dismissedAt}
			}
			threads := []map[string]any{
				thread("alice", "c-1", replied, nil), thread("carol", "c-1", replied, nil), thread("dave", "c-1", nil, nil),
				thread("erin", "c-1", replied, replied), thread("frank", "c-2", replied, nil),
			}
			event := func(kind string, payload map[string]any) r4TableRow {
				row := wtobTestEvent(7, kind, payload, wtobTestSubjectKey)
				row.Columns["after"].(map[string]any)["actor"] = map[string]any{"kind": "user", "id": " Carol "}
				return row
			}
			created := event("comment.created", map[string]any{"id": "c-1"})
			reply := event("comment.created", map[string]any{"id": "c-3", "reply_to": "c-1"})
			answered := event("message.answered", map[string]any{"id": "m-2"})
			commentThreads := map[string][]map[string]any{"user_threads": threads}
			twoRepliers := map[string][]map[string]any{"user_threads": append(slices.Clone(threads), thread("bob", "c-1", replied, nil))}
			messageThreads := map[string][]map[string]any{
				"user_threads": {thread("alice", "m-1", replied, nil), thread("bob", "m-2", replied, nil)},
				"messages":     {{"id": "m-1", "in_reply_to": nil}, {"id": "m-2", "in_reply_to": "m-1"}},
			}
			fixture := func(logins ...string) identifierWToBFixture {
				return identifierWToBFixture{InboxPerson: map[int64][]string{7: logins}}
			}
			written := func(recipients string, ev r4TableRow, fixture identifierWToBFixture) identifierWToBCase {
				return wtobTestCase(write, wEffects, withEffects(answer(recipients, nil), ev), fixture)
			}
			wtobTestRunAnswers(t, []wtobTestAnswerCase{
				{"the-replier", wtobTestAfter(t, written(persons("alice"), created, identifierWToBFixture{}), commentThreads), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"the-replier-of-the-thread-a-reply-names", wtobTestAfter(t, written(persons("alice"), reply, identifierWToBFixture{}), commentThreads), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"the-replier-left-out", wtobTestAfter(t, written(persons(), created, identifierWToBFixture{}), commentThreads), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"two-repliers", wtobTestAfter(t, written(persons("alice", "bob"), created, identifierWToBFixture{}), twoRepliers), wtobShapeObject, wtobWB1Answer, wtobTestNoRule},
				{"the-writer", wtobTestAfter(t, written(persons("alice", "carol"), created, identifierWToBFixture{}), commentThreads), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"a-dismissed-replier", wtobTestAfter(t, written(persons("alice", "erin"), created, identifierWToBFixture{}), commentThreads), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"a-thread-with-no-reply", wtobTestAfter(t, written(persons("alice", "dave"), created, identifierWToBFixture{}), commentThreads), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"message-thread-root", wtobTestAfter(t, written(persons("alice"), answered, identifierWToBFixture{}), messageThreads), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"message-thread-without-messages", wtobTestAfter(t, written(persons("alice"), answered, identifierWToBFixture{}), map[string][]map[string]any{"user_threads": messageThreads["user_threads"]}), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
				{"fixture-names-a-read-1-login", wtobTestAfter(t, written(persons("alice"), created, fixture("alice")), commentThreads), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
				{"neither-user-threads-nor-fixture", written(persons("alice"), created, identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
				{"fixture-in-place-of-user-threads", written(persons("alice"), created, fixture("alice")), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			})
		})

		t.Run("person-inbox-read-3", func(t *testing.T) {
			put := wtobTestUnkeyed(http.MethodPut, "/api/v1/asks/{id}/asked-of", "/api/v1/asks/a-1/asked-of")
			wPut := wtobTestAnswer(0, 200, `{"id":"a-1"}`+"\n", nil)
			wPut.RequestEffects = wtobTestDelta(0, nil, nil)
			askedOf := wtobTestEvent(7, "ask.asked_of", map[string]any{"id": "a-1"}, wtobTestSubjectKey)
			reply := wtobTestEvent(7, "comment.created", map[string]any{"id": "c-1", "ask_id": "a-1"}, wtobTestSubjectKey)
			reply.Columns["after"].(map[string]any)["actor"] = map[string]any{"kind": "user", "id": "carol"}
			ask := func(edit func(map[string]any)) map[string][]map[string]any {
				row := map[string]any{"id": "a-1", "state": "open", "asked_of": nil, "issue_key": "K-1", "artifact_id": nil}
				if edit != nil {
					edit(row)
				}
				return map[string][]map[string]any{"asks": {row}, "projects": {{"key": "P1", "default_assignee": "erin"}}}
			}
			issue := func(edit func(map[string]any)) []r4TableRow {
				after := map[string]any{"key": "K-1", "project_key": "P1", "assignee": "ada", "closed_at": nil}
				if edit != nil {
					edit(after)
				}
				return []r4TableRow{{Key: "key=K-1", Columns: map[string]any{"operation": "changed", "after": after}}}
			}
			written := func(c identifierWToBCase, issues []r4TableRow, tables map[string][]map[string]any) identifierWToBCase {
				if issues != nil {
					c.B.RequestEffects.Tables["issues"] = issues
				}
				if tables != nil {
					c = wtobTestAfter(t, c, tables)
				}
				return c
			}
			asked := func(recipients string, issues []r4TableRow, tables map[string][]map[string]any, fixture identifierWToBFixture) identifierWToBCase {
				b := withEffects(wtobTestAnswer(1, 200, `{"id":"a-1","write_recipients":`+recipients+`}`+"\n", nil), askedOf)
				return written(wtobTestCase(put, wPut, b, fixture), issues, tables)
			}
			replied := func(recipients string) identifierWToBCase {
				tables := ask(nil)
				tables["user_threads"] = []map[string]any{{"login": "ada", "thread_id": "a-1", "kind": "comment", "replied_at": "2026-12-17T08:00:05+00:00", "dismissed_at": nil}}
				return written(wtobTestCase(write, wEffects, withEffects(answer(recipients, nil), reply), identifierWToBFixture{}), issue(nil), tables)
			}
			closedAsk := func(row map[string]any) { row["state"] = "answered" }
			ownRecipient := func(row map[string]any) { row["asked_of"] = "carol" }
			unassigned := func(row map[string]any) { row["assignee"] = nil }
			closedIssue := func(row map[string]any) { row["closed_at"] = "2026-12-17T07:30:00+00:00" }
			documentAsk := ask(func(row map[string]any) { row["issue_key"], row["artifact_id"] = nil, "d-1" })
			documentAsk["artifacts"] = []map[string]any{{"id": "d-1", "project_key": "P1"}}
			noProjects := ask(nil)
			delete(noProjects, "projects")
			none := identifierWToBFixture{}
			inboxFixture := identifierWToBFixture{InboxPerson: map[int64][]string{7: {"ada"}}}
			wtobTestRunAnswers(t, []wtobTestAnswerCase{
				{"the-issue-assignee", asked(persons("ada"), issue(nil), ask(nil), none), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"another-person", asked(persons("bob"), issue(nil), ask(nil), none), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"the-person-left-out", asked(persons(), issue(nil), ask(nil), none), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"the-ask-s-own-recipient", asked(persons("carol"), issue(nil), ask(ownRecipient), none), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"the-issue-assignee-in-place-of-the-ask-s-own-recipient", asked(persons("ada"), issue(nil), ask(ownRecipient), none), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"the-project-default", asked(persons("erin"), issue(unassigned), ask(nil), none), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"a-document-ask", asked(persons("erin"), nil, documentAsk, none), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"a-closed-ask", asked(persons("ada"), issue(nil), ask(closedAsk), none), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"a-closed-ask-reaches-nobody", asked(persons(), issue(nil), ask(closedAsk), none), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"a-closed-issue", asked(persons("ada"), issue(closedIssue), ask(nil), none), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"a-closed-issue-reaches-nobody", asked(persons(), issue(closedIssue), ask(nil), none), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"named-once-by-read-1-and-read-3", replied(persons("ada")), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"named-again-after-read-1", replied(persons("ada", "ada")), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"asks-not-in-the-snapshot", asked(persons("ada"), issue(nil), nil, none), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
				{"fixture-in-place-of-asks", asked(persons("ada"), issue(nil), nil, inboxFixture), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"fixture-beside-asks", asked(persons("ada"), issue(nil), ask(nil), inboxFixture), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
				{"the-issue-not-in-the-window", asked(persons("ada"), nil, ask(nil), none), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
				{"projects-not-in-the-snapshot", asked(persons("erin"), issue(unassigned), noProjects, none), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			})
		})

		t.Run("gap-routes", func(t *testing.T) {
			event := func(kind string, notify bool, actor map[string]any, payload map[string]any, session string) r4TableRow {
				row := wtobTestEvent(7, kind, payload, wtobTestSubjectKey, "notifications.agent."+session)
				after := row.Columns["after"].(map[string]any)
				after["notify"], after["actor"] = notify, actor
				return row
			}
			person := map[string]any{"kind": "user", "id": "alice"}
			agent := func(id string) map[string]any { return map[string]any{"kind": "session", "id": id} }
			routedTo := func(session string) string {
				return `{"known":true,"items":[{"kind":"session","id":"` + session + `","state":"routed"}],"event_ids":[7]}`
			}
			followers := func(sessions ...string) map[string][]map[string]any {
				rows := make([]map[string]any, len(sessions))
				for i, session := range sessions {
					rows[i] = map[string]any{"ask_id": "a-1", "session_id": session, "since": "2026-12-17T07:00:00+00:00"}
				}
				return map[string][]map[string]any{"ask_followers": rows}
			}
			answered := func(actor map[string]any, payload map[string]any, session string) identifierWToBCase {
				return wtobTestCase(write, wEffects, withEffects(answer(routedTo(session), nil), event("ask.answered", true, actor, payload, session)),
					identifierWToBFixture{InboxPerson: map[int64][]string{7: {}}})
			}
			asked := map[string]any{"id": "a-1"}
			followerPut := wtobTestUnkeyed(http.MethodPut, "/api/v2/asks/{id}/followers/{session_id}", "/api/v2/asks/a-1/followers/ses-f")
			followed := wtobTestAfter(t, wtobTestCase(followerPut, wtobTestAnswer(0, 200, `{"ask_id":"a-1","session_id":"ses-f"}`+"\n", nil),
				withEffects(wtobTestAnswer(1, 200, `{"ask_id":"a-1","session_id":"ses-f","write_recipients":`+routedTo("ses-f")+`}`+"\n", nil),
					event("ask.follower_added", true, person, map[string]any{"ask_id": "a-1", "session_id": "ses-f"}, "ses-f")), identifierWToBFixture{}), followers("ses-f"))
			personCopy := wtobTestCase(write, wEffects, withEffects(answer(routedTo("ses-r"), nil), event("issue.updated", true, person, nil, "ses-r")), identifierWToBFixture{})
			sessionCopy := wtobTestCase(write, wEffects, withEffects(answer(routedTo("ses-r"), nil), event("issue.updated", true, agent("ses-w"), nil, "ses-r")), identifierWToBFixture{})
			quietPerson := wtobTestCase(write, wEffects, withEffects(answer(routedTo("ses-r"), nil), event("issue.updated", false, person, nil, "ses-r")), identifierWToBFixture{})
			follower := wtobTestAfter(t, answered(agent("ses-w"), asked, "ses-f"), followers("ses-f"))
			noFollower := wtobTestAfter(t, answered(agent("ses-w"), asked, "ses-f"), followers("ses-g"))
			followerWrote := wtobTestAfter(t, answered(agent("ses-f"), asked, "ses-f"), followers("ses-f"))
			noFollowers := answered(agent("ses-w"), asked, "ses-f")
			answerParty := wtobTestAfter(t, answered(agent("ses-w"), map[string]any{"id": "a-1", "named_targets": []any{"session:ses-p"}}, "ses-p"), followers())
			// The publisher refuses an agent subject NATS does not accept, so these events record only
			// their dispatch subjects; B names the follower all the same.
			unrecorded := func(kind, session string, notify bool, actor map[string]any) identifierWToBCase {
				row := wtobTestEvent(7, kind, map[string]any{"ask_id": "a-1", "session_id": session}, wtobTestSubjectKey, wtobTestSubjectProject)
				after := row.Columns["after"].(map[string]any)
				after["notify"], after["actor"] = notify, actor
				id, _ := json.Marshal(session)
				recipients := `{"known":true,"items":[{"kind":"session","id":` + string(id) + `,"state":"routed"}],"event_ids":[7]}`
				put := followerPut.with(func(r *wtobTestRequest) { r.path = "/api/v2/asks/a-1/followers/" + url.PathEscape(session) })
				return wtobTestCase(put, wtobTestAnswer(0, 200, `{"ask_id":"a-1"}`+"\n", nil),
					withEffects(wtobTestFramed(wtobTestAnswer(1, 200, `{"ask_id":"a-1","write_recipients":`+recipients+`}`+"\n", nil)), row), identifierWToBFixture{InboxPerson: map[int64][]string{7: {}}})
			}
			wtobTestRunAnswers(t, []wtobTestAnswerCase{
				{"follower-put", followed, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"person-notify-copy", personCopy, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"session-notify-copy", sessionCopy, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"quiet-person-event", quietPerson, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"follower-route", follower, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"route-of-a-session-no-follower", noFollower, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"follower-who-wrote-it", followerWrote, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"followers-not-in-the-snapshot", noFollowers, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"answer-party", answerParty, wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"follower-put-of-a-session-holding-an-lf", unrecorded("ask.follower_added", "ses\nf", true, person), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"follower-put-of-a-session-holding-a-crlf", unrecorded("ask.follower_added", "ses\r\nf", true, person), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"follower-put-of-a-session-holding-a-lone-cr", unrecorded("ask.follower_added", "ses\rf", true, person), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"thread-follower-of-a-session-holding-an-lf", unrecorded("thread.follower_removed", "ses\nf", true, person), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"subscription-removal-of-a-session-holding-an-lf", unrecorded("subscription.removed", "ses\nf", true, person), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"follower-put-of-a-session-whose-subject-is-a-byte-past-the-bound", unrecorded("ask.follower_added", strings.Repeat("s", wtobTestSubjectBound-len(contracts.AgentTopicPrefix)+1), true, person), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"an-unrecorded-subject-at-the-bound", unrecorded("ask.follower_added", strings.Repeat("s", wtobTestSubjectBound-len(contracts.AgentTopicPrefix)), true, person), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"an-unrecorded-subject-nats-accepts", unrecorded("ask.follower_added", "ses-f", true, person), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"an-unrecorded-subject-without-notify", unrecorded("ask.follower_added", "ses\nf", false, person), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"an-unrecorded-subject-of-the-actor-s-own-session", unrecorded("ask.follower_added", "ses\nf", true, agent("ses\nf")), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"an-unrecorded-subject-of-another-event-type", unrecorded("ask.updated", "ses\nf", true, person), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			})

			t.Run("in-wb-11b-s-state", func(t *testing.T) {
				accept := wtobTestUnkeyed(http.MethodPost, "/api/v1/comments/{id}/accept", "/api/v1/comments/c-1/accept").with(func(r *wtobTestRequest) {
					r.cred, r.proved, r.body = credSharedAgent, "ses-a", `{"actor":{"kind":"session","id":"ses-a"}}`
				})
				wRefused := wtobTestAnswer(0, 403, wtobScopeRefusalBytes, wtobTestHeaders("Vary", vary, "Www-Authenticate", []string{wtobTestScopeChallenge}))
				refused := func(c identifierWToBCase) identifierWToBCase {
					r := wtobTestCase(accept, wRefused, c.B, c.Fixture)
					r.RightAfter = c.RightAfter
					return r
				}
				for _, tc := range []struct {
					name string
					c    identifierWToBCase
					gap  bool
				}{
					{"follower-put", followed, true},
					{"person-notify-copy", personCopy, true},
					{"session-notify-copy", sessionCopy, false},
					{"quiet-person-event", quietPerson, false},
					{"follower-route", follower, true},
					{"route-of-a-session-no-follower", noFollower, false},
					{"follower-who-wrote-it", followerWrote, false},
					{"answer-party", answerParty, true},
					{"follower-put-of-a-session-holding-an-lf", unrecorded("ask.follower_added", "ses\nf", true, person), true},
				} {
					t.Run(tc.name, func(t *testing.T) {
						c := refused(tc.c)
						wtobTestClassify(t, &c, wtobShapeRefusedWrite)
						_, pattern, err := wtobContractWant(&c, wtobCensus10Patterns)
						if tc.gap && !errors.Is(err, errWtobGap) || !tc.gap && (err != nil || pattern != "routed session") {
							t.Fatalf("pattern %q err %v, want gap %v", pattern, err, tc.gap)
						}
					})
				}
				t.Run("followers-not-in-the-snapshot", func(t *testing.T) {
					c := refused(noFollowers)
					wtobTestClassify(t, &c, wtobShapeRefusedWrite)
					if _, _, err := wtobContractWant(&c, wtobCensus10Patterns); err == nil || errors.Is(err, errWtobGap) {
						t.Fatalf("a follower route on a refused write needs B's ask_followers rows, got %v", err)
					}
				})
				wtobTestRunAnswers(t, []wtobTestAnswerCase{
					{"wb-11a-gives-a-follower-put-s-copy-no-rule", refused(followed), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestNoRule},
				})
			})
		})

		t.Run("comment-delivery-event", func(t *testing.T) {
			delivery := func(commentID, target string, attempt int) r4TableRow {
				return r4TableRow{Key: fmt.Sprintf(`{"attempt":%d,"comment_id":%q,"target":%q}`, attempt, commentID, target), Columns: map[string]any{"operation": "added",
					"after": map[string]any{"comment_id": commentID, "target": target, "attempt": json.Number(strconv.Itoa(attempt)), "state": "pending", "delivery": "aside", "session_id": nil}}}
			}
			rows := []r4TableRow{delivery("c-1", "session:ses-a", 1), delivery("c-1", "session:ses-b", 1)}
			contract := func(t *testing.T, event r4TableRow) (expectedWriteRecipients, string, error) {
				b := answer(known, nil)
				b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": {event}, "comment_deliveries": rows}, nil)
				c := wtobTestCase(write, wEffects, b, identifierWToBFixture{InboxPerson: map[int64][]string{7: {}}})
				return wtobContractWant(&c, wtobCensus10Patterns)
			}
			t.Run("names-one-attempt", func(t *testing.T) {
				want, pattern, err := contract(t, wtobTestEvent(7, "comment.delivery", map[string]any{"comment_id": "c-1", "target": "session:ses-b", "attempt": json.Number("1")}, wtobTestSubjectKey))
				if err != nil || pattern != "attempted session" || len(want.Items) != 1 || want.Items[0].ID != "ses-b" {
					t.Fatalf("items %+v pattern %q err %v, want the one attempt the event names", want.Items, pattern, err)
				}
			})
			t.Run("two-attempted-sessions", func(t *testing.T) {
				if _, _, err := contract(t, wtobTestEvent(7, "comment.created", map[string]any{"id": "c-1"}, wtobTestSubjectKey)); !errors.Is(err, errWtobGap) {
					t.Fatalf("two attempted sessions must be a gap, got %v", err)
				}
			})
		})

		t.Run("broadcast-create", func(t *testing.T) {
			send := wtobTestUnkeyed(http.MethodPost, "/api/v1/broadcasts", "/api/v1/broadcasts")
			wSent := wtobTestAnswer(0, 201, `{"id":"bc-1"}`+"\n", nil)
			wSent.RequestEffects = wtobTestDelta(0, nil, nil)
			added := func(key string, after map[string]any) r4TableRow {
				return r4TableRow{Key: key, Columns: map[string]any{"operation": "added", "after": after}}
			}
			// The window ends after the detached delivery claimed and settled the attempt and
			// appended its receipt, event 8.
			sent := func(recipients string, broadcast any) identifierObservedAnswer {
				b := wtobTestAnswer(1, 201, `{"id":"bc-1","write_recipients":`+recipients+`}`+"\n", nil)
				b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{
					"events": {
						wtobTestEvent(7, "message.created", map[string]any{"id": "m-1"}),
						wtobTestEvent(8, "message.delivery", map[string]any{"message_id": "m-1", "attempt": json.Number("1")}),
					},
					"messages": {added("id=m-1", map[string]any{"id": "m-1", "target": "session:ses-a", "broadcast_id": broadcast})},
					"message_deliveries": {added("message_id=m-1,attempt=1", map[string]any{
						"message_id": "m-1", "attempt": json.Number("1"), "state": "queued", "delivery": "aside", "session_id": "ses-a",
					})},
				}, nil)
				return b
			}
			audience := func(state string, kept bool, events string) string {
				return fmt.Sprintf(`{"known":true,"items":[{"kind":"session","id":"ses-a","state":"attempted","attempts":[`+
					`{"item_id":"m-1","target":"session:ses-a","session_id":"ses-a","state":%q,"kept":%t,"attempt":1,"delivery":"aside"}]}],"event_ids":[%s]}`, state, kept, events)
			}
			noInbox := identifierWToBFixture{InboxPerson: map[int64][]string{7: {}}}
			wtobTestRunAnswers(t, []wtobTestAnswerCase{
				{"the-attempt-the-write-opened", wtobTestCase(send, wSent, sent(audience("pending", false, "7"), "bc-1"), noInbox), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"the-delivery-s-later-state", wtobTestCase(send, wSent, sent(audience("queued", true, "7"), "bc-1"), noInbox), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"the-delivery-s-receipt", wtobTestCase(send, wSent, sent(audience("pending", false, "7,8"), "bc-1"), noInbox), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"a-message-of-no-broadcast", wtobTestCase(send, wSent, sent(audience("pending", false, "7"), nil), noInbox), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			})
		})

		t.Run("retry-of-an-earlier-message", func(t *testing.T) {
			wRetried := wtobTestAnswer(0, 201, `{"message_id":"m-1","attempt":2,"state":"queued"}`+"\n", nil)
			receipt := func(edit func(map[string]any)) map[string]any {
				payload := map[string]any{"message_id": "m-1", "attempt": json.Number("2"), "target": "session:ses-a", "session_id": "ses-a", "state": "queued", "delivery": "steer"}
				if edit != nil {
					edit(payload)
				}
				return payload
			}
			retried := func(recipients string, payload map[string]any) identifierObservedAnswer {
				b := wtobTestAnswer(1, 201, `{"message_id":"m-1","attempt":2,"state":"queued","write_recipients":`+recipients+`}`+"\n", nil)
				b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{
					"events": {wtobTestEvent(9, "message.delivery", payload, wtobTestSubjectKey)},
					"message_deliveries": {{Key: "message_id=m-1,attempt=2", Columns: map[string]any{"operation": "added", "after": map[string]any{
						"message_id": "m-1", "attempt": json.Number("2"), "state": "queued", "delivery": "steer", "session_id": "ses-a",
					}}}},
				}, map[string][]map[string]any{"listener": {wtobTestRead(wtobTestSubjectKey)}})
				return b
			}
			attempted := func(session string) string {
				return `{"known":true,"items":[{"kind":"session","id":"` + session + `","state":"attempted","attempts":[` +
					`{"item_id":"m-1","target":"session:` + session + `","session_id":"ses-a","state":"queued","kept":true,"attempt":2,"delivery":"steer"}]}],"event_ids":[9]}`
			}
			for _, version := range []string{"v1", "v2"} {
				retry := wtobTestUnkeyed(http.MethodPost, "/api/"+version+"/messages/{id}/deliveries", "/api/"+version+"/messages/m-1/deliveries")
				t.Run(version, func(t *testing.T) {
					wtobTestRunAnswers(t, []wtobTestAnswerCase{
						{"the-retry-s-queued-attempt", wtobTestCase(retry, wRetried, retried(attempted("ses-a"), receipt(nil)), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
						{"a-session-other-than-the-message-s-target", wtobTestCase(retry, wRetried, retried(attempted("ses-b"), receipt(nil)), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
						{"the-attempt-left-out", wtobTestCase(retry, wRetried, retried(`{"known":true,"items":[],"event_ids":[9]}`, receipt(nil)), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
						{"a-receipt-with-no-target", wtobTestCase(retry, wRetried, retried(attempted("ses-a"), receipt(func(p map[string]any) { delete(p, "target") })), identifierWToBFixture{}),
							wtobShapeObject, wtobWB1Answer, wtobTestRefused},
						{"a-receipt-of-an-attempt-no-row-holds", wtobTestCase(retry, wRetried, retried(attempted("ses-a"), receipt(func(p map[string]any) { p["attempt"] = json.Number("3") })), identifierWToBFixture{}),
							wtobShapeObject, wtobWB1Answer, wtobTestRefused},
					})
				})
			}
		})

		t.Run("attempted-role", func(t *testing.T) {
			retry := wtobTestUnkeyed(http.MethodPost, "/api/v2/messages/{id}/deliveries", "/api/v2/messages/m-1/deliveries")
			roleItem := func(role, session string) expectedRecipientItem {
				holder, same := session, session
				return expectedRecipientItem{Kind: "role", ID: role, State: "attempted", SessionID: &holder,
					Attempts: []expectedRecipientAttempt{{ItemID: "m-1", Target: "role:" + role, SessionID: &same, State: "failed", Delivery: "aside", Attempt: 1}}}
			}
			retried := func(edit func(*expectedWriteRecipients)) expectedWriteRecipients {
				want := expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{roleItem("reviewer", "ses-h")}}
				if edit != nil {
					edit(&want)
				}
				return want
			}
			attempt := func(edit func(*expectedRecipientAttempt)) func(*expectedWriteRecipients) {
				return func(w *expectedWriteRecipients) { edit(&w.Items[0].Attempts[0]) }
			}
			other := "ses-x"
			sendRoute := wtobTestUnkeyed(http.MethodPost, "/api/v1/issues/{key}/messages", "/api/v1/issues/K-1/messages")
			all := wtobCensus10Patterns
			for _, tc := range []struct {
				name   string
				answer string
				r      wtobTestRequest
				want   expectedWriteRecipients
				admits wtobPatterns
				ok     bool
			}{
				{"aged-retry", "aged_retry", retry, retried(nil), all, true},
				{"rnk-bare-retry", "rnk_bare_retry", retry, retried(nil), all, true},
				{"rnk-pref-retry", "rnk_pref_retry", retry, retried(nil), all, true},
				{"an-answer-outside-the-three", "retry", retry, retried(nil), all, false},
				{"an-unnamed-answer", "", retry, retried(nil), all, false},
				{"another-route", "aged_retry", sendRoute, retried(nil), all, false},
				{"outside-wb1-s-patterns", "aged_retry", retry, retried(nil), wtobV1Patterns, false},
				{"outside-wb4c-s-header-patterns", "aged_retry", retry, retried(nil), wtobWB4cHeaderPatterns, false},
				{"a-second-attempt", "aged_retry", retry, retried(func(w *expectedWriteRecipients) {
					second := w.Items[0].Attempts[0]
					second.Attempt = 2
					w.Items[0].Attempts = append(w.Items[0].Attempts, second)
				}), all, false},
				{"pending", "aged_retry", retry, retried(attempt(func(a *expectedRecipientAttempt) { a.State = "pending" })), all, false},
				{"queued-and-kept", "aged_retry", retry, retried(attempt(func(a *expectedRecipientAttempt) { a.State, a.Kept = "queued", true })), all, false},
				{"kept", "aged_retry", retry, retried(attempt(func(a *expectedRecipientAttempt) { a.Kept = true })), all, false},
				{"two-role-items", "aged_retry", retry, retried(func(w *expectedWriteRecipients) { w.Items = append(w.Items, roleItem("approver", "ses-a")) }), all, false},
				{"no-item-session", "aged_retry", retry, retried(func(w *expectedWriteRecipients) { w.Items[0].SessionID = nil }), all, false},
				{"the-attempt-of-another-session", "aged_retry", retry, retried(attempt(func(a *expectedRecipientAttempt) { a.SessionID = &other })), all, false},
				{"the-target-of-another-role", "aged_retry", retry, retried(attempt(func(a *expectedRecipientAttempt) { a.Target = "role:approver" })), all, false},
				{"another-message", "aged_retry", retry, retried(attempt(func(a *expectedRecipientAttempt) { a.ItemID = "m-2" })), all, false},
				{"attempt-2", "aged_retry", retry, retried(attempt(func(a *expectedRecipientAttempt) { a.Attempt = 2 })), all, false},
				{"steer", "aged_retry", retry, retried(attempt(func(a *expectedRecipientAttempt) { a.Delivery = "steer" })), all, false},
				{"two-events", "aged_retry", retry, retried(func(w *expectedWriteRecipients) { w.EventIDs = []int64{7, 8} }), all, false},
				{"unknown", "aged_retry", retry, retried(func(w *expectedWriteRecipients) { w.Known = false }), all, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					c := wtobTestCase(tc.r, wtobTestAnswer(0, 201, "{}\n", nil), wtobTestAnswer(1, 201, "{}\n", nil), identifierWToBFixture{})
					c.Answer = tc.answer
					pattern, err := wtobContractPattern(&c, tc.want, tc.admits)
					if (err == nil) != tc.ok || tc.ok && pattern != "attempted role" {
						t.Fatalf("pattern %q error %v, want accepted %v", pattern, err, tc.ok)
					}
				})
			}

			recipients := `{"known":true,"items":[{"kind":"role","id":"reviewer","state":"attempted","session_id":"ses-h","attempts":[` +
				`{"item_id":"m-1","target":"role:reviewer","session_id":"ses-h","state":"failed","kept":false,"attempt":1,"delivery":"aside"}]}],"event_ids":[7]}`
			answered := func(name, value string, fixed expectedWriteRecipients) identifierWToBCase {
				c := wtobTestCase(retry, wtobTestAnswer(0, 201, `{"message_id":"m-1","state":"failed"}`+"\n", nil),
					wtobTestAnswer(1, 201, `{"message_id":"m-1","state":"failed","write_recipients":`+value+`}`+"\n", nil),
					identifierWToBFixture{AnswerRecipients: map[string]expectedWriteRecipients{name: fixed}})
				c.Answer = name
				return c
			}
			kept := retried(attempt(func(a *expectedRecipientAttempt) { a.Kept = true }))
			wtobTestRunAnswers(t, []wtobTestAnswerCase{
				{"the-recorded-retry", answered("aged_retry", recipients, retried(nil)), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
				{"b-s-attempt-other-than-the-fixture-s", answered("rnk_bare_retry", strings.Replace(recipients, `"state":"failed","kept"`, `"state":"pending","kept"`, 1), retried(nil)), wtobShapeObject, wtobWB1Answer, wtobTestFails},
				{"an-answer-outside-the-three", answered("retry", recipients, retried(nil)), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
				{"a-kept-failed-attempt", answered("aged_retry", strings.Replace(recipients, `"kept":false`, `"kept":true`, 1), kept), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			})

			t.Run("from-the-window-s-rows", func(t *testing.T) {
				changed := func(key string, after map[string]any) r4TableRow {
					return r4TableRow{Key: key, Columns: map[string]any{"operation": "changed", "after": after}}
				}
				contract := func(name string) (expectedWriteRecipients, string, error) {
					b := wtobTestAnswer(1, 201, "{}\n", nil)
					b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{
						"events":   {wtobTestEvent(7, "message.delivery", map[string]any{"message_id": "m-1", "attempt": json.Number("1")})},
						"messages": {changed("id=m-1", map[string]any{"id": "m-1", "target": "role:reviewer", "broadcast_id": nil})},
						"message_deliveries": {changed("message_id=m-1,attempt=1", map[string]any{
							"message_id": "m-1", "attempt": json.Number("1"), "state": "failed", "delivery": "aside", "session_id": "ses-h",
						})},
					}, nil)
					c := wtobTestCase(retry, wtobTestAnswer(0, 201, "{}\n", nil), b, identifierWToBFixture{})
					c.Answer = name
					return wtobContractWant(&c, wtobCensus10Patterns)
				}
				if want, pattern, err := contract("rnk_pref_retry"); err != nil || pattern != "attempted role" || !reflect.DeepEqual(want, retried(nil)) {
					t.Fatalf("recipients %+v pattern %q err %v, want the role item B builds from the delivery row", want, pattern, err)
				}
				if _, _, err := contract("send"); err == nil {
					t.Fatal("a role item outside the recorded Retry answers is outside the contract")
				}
			})
		})

		reads := func(t *testing.T, events []r4TableRow, calls ...map[string]any) identifierWToBRules {
			b := answer(known, nil)
			b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": events}, map[string][]map[string]any{"listener": calls})
			return wtobTestBuild(t, wtobTestCase(write, wEffects, b, identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer)
		}
		t.Run("reads", func(t *testing.T) {
			rules := reads(t, []r4TableRow{issueEvent}, wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectProject))
			if calls, requests := wtobTestTakenCalls(rules, 1, "listener"); !slices.Equal(calls, []int{0, 1}) || requests != 2 {
				t.Fatalf("WB-1 must take one read per topic subject of its event: calls %v, requests %d", calls, requests)
			}
		})
		t.Run("reads-of-a-subject-b-did-not-publish", func(t *testing.T) {
			rules := reads(t, []r4TableRow{issueEvent}, wtobTestRead(wtobTestSubjectKey), wtobTestRead("notifications.dispatch.issue.K-2.issue.updated"))
			if calls, _ := wtobTestTakenCalls(rules, 1, "listener"); !slices.Equal(calls, []int{0}) {
				t.Fatalf("a read of a subject no event of the write names must stay: %v", calls)
			}
		})
		t.Run("reads-a-second-time", func(t *testing.T) {
			rules := reads(t, []r4TableRow{issueEvent}, wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectKey))
			if calls, _ := wtobTestTakenCalls(rules, 1, "listener"); !slices.Equal(calls, []int{0}) {
				t.Fatalf("a second read of one subject must stay: %v", calls)
			}
		})
		t.Run("reads-on-an-eventless-write", func(t *testing.T) {
			b := answer(wtobTestKnownEmpty, nil)
			b.RequestEffects = wtobTestDelta(1, nil, map[string][]map[string]any{"listener": {wtobTestRead(wtobTestSubjectKey)}})
			rules := wtobTestBuild(t, wtobTestCase(write, wEffects, b, identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer)
			if len(rules.TakeOuts) != 0 {
				t.Fatalf("an eventless write makes no read WB-1 permits: %+v", rules.TakeOuts)
			}
		})
		t.Run("reads-of-a-subject-two-events-hold", func(t *testing.T) {
			rules := reads(t, []r4TableRow{issueEvent, wtobTestEvent(8, "issue.updated", nil, wtobTestSubjectKey)},
				wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectKey))
			if calls, requests := wtobTestTakenCalls(rules, 1, "listener"); !slices.Equal(calls, []int{0, 1}) || requests != 2 {
				t.Fatalf("B reads a subject once for each event that holds it, and no more: calls %v, requests %d", calls, requests)
			}
		})
		t.Run("reads-in-a-window-two-answers-share", func(t *testing.T) {
			listener := func(side, reads int) *identifierRequestEffectDelta {
				calls := []map[string]any{}
				for range reads {
					calls = append(calls, wtobTestRead(wtobTestSubjectKey))
				}
				d := wtobTestDelta(side, nil, map[string][]map[string]any{"listener": calls})
				d.Probes["listener_requests"] = int64(reads)
				return d
			}
			// W reads no interests, so the listener effects compare equal only where WB-1's take-out
			// leaves none of B's reads.
			compare := func(windowAnswers, reads int) identifierComparisonResult {
				b := answer(known, nil)
				b.RequestEffects = listener(1, reads)
				b.RequestEffects.Tables["events"] = []r4TableRow{wtobTestEvent(7, "issue.created", nil, wtobTestSubjectKey)}
				c := wtobTestCase(write, wEffects, b, identifierWToBFixture{})
				c.Request.WindowAnswers = windowAnswers
				rules := wtobTestBuild(t, c, wtobShapeObject, wtobWB1Answer)
				return wtobFxCompare(compareWToB, wtobFxNeutral(listener(0, 0), nil), wtobFxNeutral(listener(1, reads), nil), identifierWToBRules{TakeOuts: rules.TakeOuts}, nil)
			}
			wtobFxExpect(t, "a read of the subject for each of two answers sharing a window", true, compare(2, 2))
			wtobFxExpect(t, "three reads in a window two answers share", false, compare(2, 3))
			wtobFxExpect(t, "two reads in an answer's own window", false, compare(0, 2))
			wtobFxExpect(t, "two reads in a window of one answer", false, compare(1, 2))
		})
		t.Run("reads-of-a-refused-value", func(t *testing.T) {
			role := expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{{Kind: "role", ID: "r-1", State: "attempted"}}}
			b := withEffects(answer(known, nil), issueEvent)
			c := wtobTestCase(write, wEffects, b, identifierWToBFixture{Recipients: &role})
			wtobTestClassify(t, &c, wtobShapeObject)
			var rules identifierWToBRules
			if err := wtobWB1Answer(&c, &rules); err == nil {
				t.Fatal("a role recipient is no pattern of the positive value contract, so the builder must refuse it")
			}
			if calls, requests := wtobTestTakenCalls(rules, 1, "listener"); !slices.Equal(calls, []int{0, 1}) || requests != 2 {
				t.Fatalf("the write's reads are a clause of their own and stay taken: calls %v, requests %d", calls, requests)
			}
		})
		t.Run("window", func(t *testing.T) {
			window := func(t *testing.T, name string, events []r4TableRow, calls ...map[string]any) identifierWToBRules {
				t.Helper()
				c := identifierWToBCase{Mode: compareWToB, CaseID: "r4/native/slot-d/read/ordinary", Answer: name,
					W: identifierObservedAnswer{Window: wtobTestWindows[0], RequestEffects: wtobTestDelta(0, nil, nil)},
					B: identifierObservedAnswer{Window: wtobTestWindows[1], RequestEffects: wtobTestDelta(1, map[string][]r4TableRow{"events": events}, map[string][]map[string]any{"listener": calls})}}
				wtobTestClassify(t, &c, wtobShapeNone)
				var rules identifierWToBRules
				if err := wtobWB1Answer(&c, &rules); err != nil {
					t.Fatal(err)
				}
				if len(rules.Answer)+len(rules.Paths) != 0 {
					t.Fatalf("a window answer has no answer of its own, so WB-1 gives it only a take-out: %+v", rules)
				}
				return rules
			}
			created := wtobTestEvent(7, "comment.created", map[string]any{"id": "c-1"}, wtobTestSubjectKey, wtobTestSubjectProject)
			receipt := wtobTestEvent(8, "comment.delivery", map[string]any{"comment_id": "c-1"}, "notifications.dispatch.issue.K-1.comment.delivery")
			t.Run("one-read-per-subject-of-each-event", func(t *testing.T) {
				rules := window(t, "window:comment", []r4TableRow{created, receipt},
					wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectProject), wtobTestRead("notifications.dispatch.issue.K-1.comment.delivery"))
				if calls, requests := wtobTestTakenCalls(rules, 1, "listener"); !slices.Equal(calls, []int{0, 1, 2}) || requests != 3 {
					t.Fatalf("WB-1 must take the window's reads of its events' subjects: calls %v, requests %d", calls, requests)
				}
			})
			t.Run("one-more-read", func(t *testing.T) {
				rules := window(t, "window:comment", []r4TableRow{created}, wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectKey))
				if calls, _ := wtobTestTakenCalls(rules, 1, "listener"); !slices.Equal(calls, []int{0}) {
					t.Fatalf("a second read of a subject one event holds must stay: %v", calls)
				}
			})
			t.Run("reads-of-subjects-no-appended-event-holds", func(t *testing.T) {
				rules := window(t, "window:replay", nil, wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectProject))
				if len(rules.TakeOuts) != 0 {
					t.Fatalf("a window that appended no event makes no read WB-1 permits: %+v", rules.TakeOuts)
				}
			})
			t.Run("answer-named-as-a-window-with-a-status", func(t *testing.T) {
				c := identifierWToBCase{Mode: compareWToB, Answer: "window:comment",
					W: wtobTestAnswer(0, 200, "", nil), B: wtobTestAnswer(1, 200, "", nil)}
				c.B.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": {created}}, map[string][]map[string]any{"listener": {wtobTestRead(wtobTestSubjectKey)}})
				var rules identifierWToBRules
				if err := wtobWB1Answer(&c, &rules); err != nil || len(rules.TakeOuts) != 0 {
					t.Fatalf("an answer with a status is no window: %+v %v", rules.TakeOuts, err)
				}
			})
		})
		t.Run("stored-answer", func(t *testing.T) {
			keyed := wtobTestKeyed(http.MethodPost, "/api/v1/issues", "/api/v1/issues", "k-1")
			stored := func(side int, body string) *identifierRequestEffectDelta {
				d := wtobTestDelta(side, map[string][]r4TableRow{"request_keys": {wtobTestKeyRow("k-1", map[string]any{"response": identifierEffectPayload([]byte(body))})}}, nil)
				if side == 1 {
					d.Tables["events"] = []r4TableRow{issueEvent}
				}
				return d
			}
			wKept := w
			wKept.RequestEffects = stored(0, `{"key":"K-1"}`)
			at := r4TableLocation("request_keys", "login=alice,idempotency_key=k-1", "after.response").canonicalPath()
			for _, tc := range []struct {
				name, bStored string
				pass          bool
			}{
				{"final-member", `{"key":"K-1","write_recipients":` + known + `}`, true},
				{"raw-extra", `{"key":"K-2","write_recipients":` + known + `}`, false},
				{"not-final", `{"write_recipients":` + known + `,"key":"K-1"}`, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					b := answer(known, nil)
					b.RequestEffects = stored(1, tc.bStored)
					c := wtobTestCase(keyed, wKept, b, identifierWToBFixture{})
					rules := wtobTestBuild(t, c, wtobShapeObject, wtobWB1Answer)
					equal, err := wtobTestApplyPaths(t, rules, at, wKept.RequestEffects.Tables["request_keys"][0].Columns["after"].(map[string]any)["response"],
						b.RequestEffects.Tables["request_keys"][0].Columns["after"].(map[string]any)["response"])
					if (err == nil && equal) != tc.pass {
						t.Fatalf("stored answer equal=%v err=%v, want pass %v", equal, err, tc.pass)
					}
				})
			}
		})
		t.Run("stored-answer-observation", func(t *testing.T) {
			table, rowKey := "v0|request_keys", "idempotency_key=k-1"
			row := func(response string) r4TableRow {
				return r4TableRow{Key: rowKey, Columns: map[string]any{"path": "/api/v1/broadcasts", "status": json.Number("201"), "response": wtobTestDecode(t, response)}}
			}
			fresh := wtobTestAnswer(1, 201, `{"id":"bc-1","write_recipients":`+known+`}`+"\n", nil)
			fresh.Sent = &identifierSentRequest{Method: http.MethodPost, Pattern: "/api/v1/broadcasts", Path: "/api/v1/broadcasts", IdempotencyKey: "k-1"}
			for _, tc := range []struct {
				name, stored string
				pass         bool
			}{
				{"answered-member", `{"id":"bc-1","write_recipients":` + known + `}`, true},
				{"other-member", `{"id":"bc-1","write_recipients":` + wtobTestKnownEmpty + `}`, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					c := identifierWToBObservationCase{Mode: compareWToB,
						W: r4Observation{Role: "W", Tables: map[string][]r4TableRow{table: {row(`{"id":"bc-1"}`)}}},
						B: r4Observation{Role: "B", Tables: map[string][]r4TableRow{table: {row(tc.stored)}}, Answers: map[string]identifierObservedAnswer{"v0|create": fresh}}}
					var rules identifierWToBRules
					if err := wtobWB1Observation(&c, &rules); err != nil {
						t.Fatal(err)
					}
					equal, err := wtobTestApplyPaths(t, rules, r4TableLocation(table, rowKey, "response").canonicalPath(), c.W.Tables[table][0].Columns["response"], c.B.Tables[table][0].Columns["response"])
					if (err == nil && equal) != tc.pass {
						t.Fatalf("stored write_recipients equal=%v err=%v, want pass %v", equal, err, tc.pass)
					}
				})
			}
		})
	})

	follower := wtobTestUnkeyed(http.MethodDelete, "/api/v1/asks/{id}/followers/{session_id}", "/api/v1/asks/a-1/followers/ses-f")
	sync := wtobTestUnkeyed(http.MethodPost, "/api/v1/projects/{key}/architecture-sources/sync", "/api/v1/projects/P1/architecture-sources/sync")
	array := `[{"repo":"acme/widgets"}]` + "\n"

	t.Run("WB-2", func(t *testing.T) {
		w204 := wtobTestAnswer(0, 204, "", wtobTestHeaders("Vary", vary))
		b204 := func(lines []string) identifierObservedAnswer {
			return wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", lines))
		}
		removal := wtobTestUnkeyed(http.MethodDelete, "/api/v1/issues/{key}/subscribers/{session_id}", "/api/v1/issues/K-1/subscribers/ses-b").with(func(r *wtobTestRequest) {
			r.cred, r.proved, r.body = credBrokerPerson, "ses-a", `{"actor":{"kind":"session","id":"ses-b"}}`
		})
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"204", wtobTestCase(follower, w204, b204(mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB2Answer, wtobTestPasses},
			{"array", wtobTestCase(sync, wtobTestAnswer(0, 200, array, wtobTestHeaders("Vary", vary)), wtobTestAnswer(1, 200, array, wtobTestHeaders("Vary", mergedPrefer)), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB2Answer, wtobTestPasses},
			{"v1-three-lines", wtobTestCase(follower, w204, b204([]string{"Accept-Encoding", "Dispatch-Trees", "Prefer"}), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB2Answer, wtobTestFails},
			{"reordered", wtobTestCase(follower, w204, b204([]string{"Dispatch-Trees, Accept-Encoding, Prefer"}), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB2Answer, wtobTestFails},
			{"member-dropped", wtobTestCase(follower, w204, b204([]string{"Accept-Encoding, Prefer"}), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB2Answer, wtobTestFails},
			{"preference-applied", wtobTestCase(follower, w204, wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer, "Preference-Applied", preferApplied)), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB2Answer, wtobTestFails},
			{"w-204-b-refusal", wtobTestCase(removal, w204, wtobTestAnswer(1, 403, wtobActorMismatchBody, wtobTestHeaders("Vary", vary)), identifierWToBFixture{}), wtobShapeRefusal, wtobWB2Answer, wtobTestNoRule},
		})
	})

	t.Run("WB-3", func(t *testing.T) {
		preferred := follower.with(func(r *wtobTestRequest) { r.prefer = true })
		preferredSync := sync.with(func(r *wtobTestRequest) { r.prefer = true })
		w204 := wtobTestAnswer(0, 204, "", wtobTestHeaders("Vary", vary))
		wArray := wtobTestAnswer(0, 200, array, wtobTestHeaders("Vary", vary))
		envelope := func(body string, lines []string, effects ...r4TableRow) identifierObservedAnswer {
			b := wtobTestAnswer(1, 200, body, wtobTestHeaders("Vary", lines, "Preference-Applied", preferApplied))
			b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": effects}, nil)
			return b
		}
		arrayEnvelope := func(recipients, extra string) string {
			return `{"value":[{"repo":"acme/widgets"}],"write_recipients":` + recipients + extra + `}` + "\n"
		}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"array-envelope", wtobTestCase(preferredSync, wArray, envelope(arrayEnvelope(wtobTestKnownEmpty, ""), mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB3Answer, wtobTestPasses},
			{"v1-separate-prefer-line", wtobTestCase(preferredSync, wArray, envelope(arrayEnvelope(wtobTestKnownEmpty, ""), []string{"Accept-Encoding", "Dispatch-Trees", "Prefer"}), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB3Answer, wtobTestFails},
			{"third-member", wtobTestCase(preferredSync, wArray, envelope(arrayEnvelope(wtobTestKnownEmpty, `,"x":1`), mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB3Answer, wtobTestFails},
			{"null-value-for-an-array", wtobTestCase(preferredSync, wArray, envelope(`{"value":null,"write_recipients":`+wtobTestKnownEmpty+`}`+"\n", mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB3Answer, wtobTestFails},
			{"204-envelope", wtobTestCase(preferred, w204, envelope(`{"value":null,"write_recipients":`+wtobTestKnownEmpty+`}`+"\n", mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB3Answer, wtobTestNoRule},
			{"routed-session-is-wb1-alone", wtobTestCase(preferredSync, wArray, envelope(arrayEnvelope(`{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[7]}`, ""), mergedPrefer,
				wtobTestEvent(7, "ask.updated", nil, wtobTestSubjectKey, "notifications.agent.ses-a")), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB3Answer, wtobTestRefused},
		})
	})

	t.Run("WB-4a", func(t *testing.T) {
		key := "login=alice,idempotency_key=k-1"
		headers := func(pairs ...string) map[string]any {
			out := map[string]any{"Content-Type": wtobTestLines("application/json")}
			for i := 0; i < len(pairs); i += 2 {
				out[pairs[i]] = wtobTestLines(strings.Split(pairs[i+1], "|")...)
			}
			return out
		}
		v1Headers := []string{"Idempotency-Key", "k-1", "Link", `</api/v2>; rel="successor-version"`, "Vary", "Accept-Encoding|Dispatch-Trees",
			"X-Content-Type-Options", "nosniff", "Deprecation", "@1795824000"}
		v2Headers := []string{"Idempotency-Key", "k-1", "Link", `</api/v2/openapi>; rel="service-desc"`, "Vary", "Accept-Encoding|Dispatch-Trees",
			"X-Content-Type-Options", "nosniff"}
		run := func(t *testing.T, path string, bHeaders map[string]any, pass bool) {
			t.Helper()
			r := wtobTestKeyed(http.MethodPost, path, path, "k-1")
			w := wtobTestAnswer(0, 201, `{"key":"K-1"}`+"\n", nil)
			b := wtobTestAnswer(1, 201, `{"key":"K-1"}`+"\n", nil)
			w.RequestEffects = wtobTestDelta(0, map[string][]r4TableRow{"request_keys": {wtobTestKeyRow("k-1", map[string]any{"headers": headers()})}}, nil)
			b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"request_keys": {wtobTestKeyRow("k-1", map[string]any{"headers": bHeaders})}}, nil)
			rules := wtobTestBuild(t, wtobTestCase(r, w, b, identifierWToBFixture{}), wtobShapeObject, wtobWB4aAnswer)
			equal, err := wtobTestApplyPaths(t, rules, r4TableLocation("request_keys", key, "after.headers").canonicalPath(), headers(), bHeaders)
			if (err == nil && equal) != pass {
				t.Fatalf("stored headers equal=%v err=%v, want pass %v", equal, err, pass)
			}
		}
		t.Run("v1", func(t *testing.T) { run(t, "/api/v1/issues", headers(v1Headers...), true) })
		t.Run("v2", func(t *testing.T) { run(t, "/api/v2/issues", headers(v2Headers...), true) })
		t.Run("deprecation-on-v2", func(t *testing.T) {
			run(t, "/api/v2/issues", headers(append(slices.Clone(v2Headers), "Deprecation", "@1795824000")...), false)
		})
		t.Run("sixth-copied-header", func(t *testing.T) {
			run(t, "/api/v1/issues", headers(append(slices.Clone(v1Headers), "Cache-Control", "no-store")...), false)
		})
		t.Run("other-idempotency-key", func(t *testing.T) {
			other := slices.Clone(v1Headers)
			other[1] = "k-2"
			run(t, "/api/v1/issues", headers(other...), false)
		})
		t.Run("changed-handler-header", func(t *testing.T) {
			changed := headers(v1Headers...)
			changed["Content-Type"] = wtobTestLines("text/plain")
			run(t, "/api/v1/issues", changed, false)
		})
		t.Run("unkeyed", func(t *testing.T) {
			w := wtobTestAnswer(0, 201, `{"key":"K-1"}`+"\n", nil)
			b := wtobTestAnswer(1, 201, `{"key":"K-1"}`+"\n", nil)
			b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"request_keys": {wtobTestKeyRow("k-1", map[string]any{"headers": headers(v1Headers...)})}}, nil)
			rules := wtobTestBuild(t, wtobTestCase(wtobTestUnkeyed(http.MethodPost, "/api/v1/issues", "/api/v1/issues"), w, b, identifierWToBFixture{}), wtobShapeObject, wtobWB4aAnswer)
			if len(rules.Paths) != 0 {
				t.Fatal("an unkeyed request keeps no answer, so WB-4a names no stored header")
			}
		})
		t.Run("observation", func(t *testing.T) {
			table := "v0|request_keys"
			keyed := func(h map[string]any) r4TableRow {
				return r4TableRow{Key: "idempotency_key=k-1", Columns: map[string]any{"path": "/api/v1/broadcasts", "status": json.Number("201"), "headers": h}}
			}
			labelled := func(h map[string]any) r4TableRow {
				return r4TableRow{Key: "key=fresh", Columns: map[string]any{"idempotency_key": "k-1", "path": "/api/v1/broadcasts", "status": json.Number("201"), "headers": h}}
			}
			otherKey := slices.Clone(v1Headers)
			otherKey[1] = "k-2"
			observe := func(row func(map[string]any) r4TableRow, b map[string]any) (identifierWToBRules, error) {
				c := identifierWToBObservationCase{Mode: compareWToB,
					W: r4Observation{Role: "W", Tables: map[string][]r4TableRow{table: {row(headers())}}},
					B: r4Observation{Role: "B", Tables: map[string][]r4TableRow{table: {row(b)}}}}
				var rules identifierWToBRules
				err := wtobWB4aObservation(&c, &rules)
				return rules, err
			}
			for _, tc := range []struct {
				name string
				row  func(map[string]any) r4TableRow
				b    map[string]any
				pass bool
			}{
				{"copied-headers", keyed, headers(v1Headers...), true},
				{"no-deprecation-on-v1", keyed, headers(v1Headers[:8]...), false},
				{"row-named-by-a-label", labelled, headers(v1Headers...), true},
				{"row-named-by-a-label-other-key", labelled, headers(otherKey...), false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					rules, err := observe(tc.row, tc.b)
					if err != nil {
						t.Fatal(err)
					}
					equal, err := wtobTestApplyPaths(t, rules, r4TableLocation(table, tc.row(tc.b).Key, "headers").canonicalPath(), headers(), tc.b)
					if (err == nil && equal) != tc.pass {
						t.Fatalf("stored headers equal=%v err=%v, want pass %v", equal, err, tc.pass)
					}
				})
			}
			t.Run("row-holding-no-key", func(t *testing.T) {
				unnamed := func(h map[string]any) r4TableRow {
					return r4TableRow{Key: "key=fresh", Columns: map[string]any{"path": "/api/v1/broadcasts", "status": json.Number("201"), "headers": h}}
				}
				if _, err := observe(unnamed, headers(v1Headers...)); err == nil {
					t.Fatal("a row whose key and columns name no idempotency key must be a builder error")
				}
			})
		})
	})

	t.Run("WB-4b", func(t *testing.T) {
		keyed := wtobTestKeyed(http.MethodPost, "/api/v1/issues", "/api/v1/issues", "k-1")
		object := `{"key":"K-1"}` + "\n"
		refusal := `{"code":"CONFLICT","error":"taken"}` + "\n"
		repeat := keyed.with(func(r *wtobTestRequest) { r.replay = wtobReplayBCreated })
		wReplay := wtobTestAnswer(0, 409, refusal, wtobTestHeaders("Vary", vary, "Idempotency-Replayed", replayed))
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"object-fresh", wtobTestCase(keyed, wtobTestAnswer(0, 201, object, wtobTestHeaders("Vary", vary)), wtobTestAnswer(1, 201, object, wtobTestHeaders("Vary", merged)), identifierWToBFixture{}), wtobShapeObject, wtobWB4bAnswer, wtobTestPasses},
			{"refusal-b-created", wtobTestCase(repeat, wReplay, wtobTestAnswer(1, 409, refusal, wtobTestHeaders("Vary", merged, "Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeRefusal, wtobWB4bAnswer, wtobTestPasses},
			{"prefer-in-the-line", wtobTestCase(keyed, wtobTestAnswer(0, 201, object, wtobTestHeaders("Vary", vary)), wtobTestAnswer(1, 201, object, wtobTestHeaders("Vary", mergedPrefer)), identifierWToBFixture{}), wtobShapeObject, wtobWB4bAnswer, wtobTestFails},
			{"two-lines-on-b", wtobTestCase(keyed, wtobTestAnswer(0, 201, object, wtobTestHeaders("Vary", vary)), wtobTestAnswer(1, 201, object, wtobTestHeaders("Vary", vary)), identifierWToBFixture{}), wtobShapeObject, wtobWB4bAnswer, wtobTestFails},
			{"replay-header-missing", wtobTestCase(repeat, wReplay, wtobTestAnswer(1, 409, refusal, wtobTestHeaders("Vary", merged)), identifierWToBFixture{}), wtobShapeRefusal, wtobWB4bAnswer, wtobTestFails},
			{"unkeyed", wtobTestCase(wtobTestUnkeyed(http.MethodPost, "/api/v1/issues", "/api/v1/issues"), wtobTestAnswer(0, 201, object, wtobTestHeaders("Vary", vary)), wtobTestAnswer(1, 201, object, wtobTestHeaders("Vary", merged)), identifierWToBFixture{}), wtobShapeObject, wtobWB4bAnswer, wtobTestNoRule},
			{"w-created", wtobTestCase(keyed.with(func(r *wtobTestRequest) { r.replay = wtobReplayWCreated }), wReplay, wtobTestAnswer(1, 409, refusal, wtobTestHeaders("Vary", merged, "Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeRefusal, wtobWB4bAnswer, wtobTestNoRule},
		})
	})

	keyedFollower := wtobTestKeyed(http.MethodDelete, "/api/v2/asks/{id}/followers/{session_id}", "/api/v2/asks/a-1/followers/ses-f", "k-f")
	keyedSync := wtobTestKeyed(http.MethodPost, "/api/v1/projects/{key}/architecture-sources/sync", "/api/v1/projects/P1/architecture-sources/sync", "k-s")

	t.Run("WB-4c", func(t *testing.T) {
		w204 := wtobTestAnswer(0, 204, "", wtobTestHeaders("Vary", vary))
		withRead := func(a identifierObservedAnswer, events ...r4TableRow) identifierObservedAnswer {
			a.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": events}, map[string][]map[string]any{"listener": {wtobTestRead(wtobTestSubjectKey)}})
			return a
		}
		event := wtobTestEvent(7, "ask.updated", nil, wtobTestSubjectKey)
		knownEvent := `{"known":true,"items":[],"event_ids":[7]}`
		preferred := keyedFollower.with(func(r *wtobTestRequest) { r.prefer = true })
		envelope := func(body string, extra ...any) identifierObservedAnswer {
			return wtobTestAnswer(1, 200, body, wtobTestHeaders(append([]any{"Vary", mergedPrefer, "Preference-Applied", preferApplied}, extra...)...))
		}
		repeat := keyedFollower.with(func(r *wtobTestRequest) { r.replay = wtobReplayBCreated })
		wRepeat := wtobTestAnswer(0, 204, "", wtobTestHeaders("Vary", vary, "Idempotency-Replayed", replayed))
		// A person's removal of a follower routes the follower's copy, recorded or, for a session id
		// NATS takes no subject for, refused by the publisher; B's private header names it either way,
		// as the routed-session pattern the list extends to WB-4c's private header.
		removed := func(session string, destinations ...string) r4TableRow {
			row := wtobTestEvent(7, "ask.follower_removed", map[string]any{"ask_id": "a-1", "session_id": session}, destinations...)
			after := row.Columns["after"].(map[string]any)
			after["notify"], after["actor"] = true, map[string]any{"kind": "user", "id": "alice"}
			return row
		}
		removal := func(session string, destinations ...string) identifierObservedAnswer {
			return withRead(wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer)), removed(session, destinations...))
		}
		session := "ses-a"
		personAudience := expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{{Kind: "person", ID: "alice", State: "inbox"}}}
		attemptedAudience := expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{{Kind: "session", ID: session, State: "attempted",
			Attempts: []expectedRecipientAttempt{{ItemID: "m-1", Target: "session:" + session, SessionID: &session, State: "pending", Delivery: "aside", Attempt: 1}}}}}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"wire-plain", wtobTestCase(keyedFollower, w204, withRead(wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer)), event), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestPasses},
			{"wire-plain-prefer-prefer", wtobTestCase(keyedFollower, w204, withRead(wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", []string{"Prefer", "Prefer"})), event), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestFails},
			{"wire-plain-array", wtobTestCase(keyedSync, wtobTestAnswer(0, 200, array, wtobTestHeaders("Vary", vary)), withRead(wtobTestAnswer(1, 200, array, wtobTestHeaders("Vary", mergedPrefer)), event), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestNoRule},
			{"wire-preferred", wtobTestCase(preferred, w204, withRead(envelope(`{"value":null,"write_recipients":`+knownEvent+`}`+"\n"), event), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestNoRule},
			{"repeat-plain", wtobTestCase(repeat, wRepeat, wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer, "Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestNoRule},
			{"routed-session", wtobTestCase(keyedFollower, w204, removal("ses-f", wtobTestSubjectKey, wtobTestSubjectProject, "notifications.agent.ses-f"), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestPasses},
			{"routed-session-of-a-refused-subject", wtobTestCase(keyedFollower, w204, removal("ses\nf", wtobTestSubjectKey, wtobTestSubjectProject), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestPasses},
			{"person-inbox-outside-its-header-patterns", wtobTestCase(keyedFollower, w204, withRead(wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer)), event), identifierWToBFixture{Recipients: &personAudience}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestRefused},
			{"attempted-session-outside-its-header-patterns", wtobTestCase(keyedFollower, w204, withRead(wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer)), event), identifierWToBFixture{Recipients: &attemptedAudience}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestRefused},
		})
		t.Run("reads", func(t *testing.T) {
			fresh := wtobTestBuild(t, wtobTestCase(keyedFollower, w204, withRead(wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer)), event), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer)
			if calls, _ := wtobTestTakenCalls(fresh, 1, "listener"); !slices.Equal(calls, []int{0}) {
				t.Fatalf("a fresh keyed 204 reads each topic subject of its events: %v", calls)
			}
		})
		t.Run("stored-headers", func(t *testing.T) {
			key := "login=alice,idempotency_key=k-f"
			at := r4TableLocation("request_keys", key, "after.headers").canonicalPath()
			copied := func(extra map[string]any) map[string]any {
				h := map[string]any{"Idempotency-Key": wtobTestLines("k-f"), "Link": wtobTestLines(`</api/v2/openapi>; rel="service-desc"`),
					"X-Content-Type-Options": wtobTestLines("nosniff"), "Vary": wtobTestLines(mergedPrefer...),
					"successor value write recipients": wtobTestLines(`{"known":true,"items":[],"event_ids":[7]}`)}
				for k, v := range extra {
					h[k] = v
				}
				return h
			}
			check := func(t *testing.T, r wtobTestRequest, h map[string]any, pass bool, events ...r4TableRow) {
				t.Helper()
				w := w204
				w.RequestEffects = wtobTestDelta(0, map[string][]r4TableRow{"request_keys": {wtobTestKeyRow("k-f", map[string]any{"status": json.Number("204"), "headers": map[string]any{}})}}, nil)
				b := withRead(wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer)), events...)
				b.RequestEffects.Tables["request_keys"] = []r4TableRow{wtobTestKeyRow("k-f", map[string]any{"status": json.Number("204"), "headers": h})}
				rules := wtobTestBuild(t, wtobTestCase(r, w, b, identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobTestBuilders(wtobWB4aAnswer, wtobWB4cAnswer))
				if slices.ContainsFunc(rules.Paths, func(p identifierWToBPathRule) bool { return strings.HasSuffix(p.At, ".after.status") }) {
					t.Fatal("B stores W's status, so no entry names the stored status")
				}
				equal, err := wtobTestApplyPaths(t, rules, at, map[string]any{}, h)
				if (err == nil && equal) != pass {
					t.Fatalf("stored headers equal=%v err=%v, want pass %v", equal, err, pass)
				}
			}
			for _, tc := range []struct {
				name string
				b    map[string]any
				pass bool
			}{
				{"private-header", copied(nil), true},
				{"canonical-header", copied(map[string]any{"Dispatch-Canonical-Write-Value": wtobTestLines("No Content")}), false},
				{"private-header-two-lines", copied(map[string]any{"successor value write recipients": wtobTestLines(knownEvent, knownEvent)}), false},
				{"private-header-off-contract", copied(map[string]any{"successor value write recipients": wtobTestLines(`{"known":false,"items":[],"event_ids":[7]}`)}), false},
				{"vary-two-lines", copied(map[string]any{"Vary": wtobTestLines(vary...)}), false},
			} {
				t.Run(tc.name, func(t *testing.T) { check(t, keyedFollower, tc.b, tc.pass, event) })
			}
			routedTo := func(session string) map[string]any {
				id, _ := json.Marshal(session)
				return copied(map[string]any{"successor value write recipients": wtobTestLines(`{"known":true,"items":[{"kind":"session","id":` + string(id) + `,"state":"routed"}],"event_ids":[7]}`)})
			}
			recorded := removed("ses-f", wtobTestSubjectKey, wtobTestSubjectProject, "notifications.agent.ses-f")
			refused := removed("ses\nf", wtobTestSubjectKey, wtobTestSubjectProject)
			otherType := removed("ses\nf", wtobTestSubjectKey, wtobTestSubjectProject)
			otherType.Columns["after"].(map[string]any)["type"] = "ask.updated"
			for _, tc := range []struct {
				name string
				ev   r4TableRow
				b    map[string]any
				pass bool
			}{
				{"private-header-routed-session", recorded, routedTo("ses-f"), true},
				{"private-header-routed-session-of-a-refused-subject", refused, routedTo("ses\nf"), true},
				{"private-header-another-routed-session", recorded, routedTo("ses-g"), false},
				{"private-header-routed-session-no-event-routes", event, routedTo("ses-f"), false},
				{"private-header-refused-subject-on-another-event-type", otherType, routedTo("ses\nf"), false},
			} {
				t.Run(tc.name, func(t *testing.T) { check(t, keyedFollower, tc.b, tc.pass, tc.ev) })
			}
			keyedRemoval := wtobTestKeyed(http.MethodDelete, "/api/v2/issues/{key}/subscribers/{session_id}", "/api/v2/issues/K-1/subscribers/ses-f", "k-f")
			requested := wtobTestEvent(11, "subscription.remove_requested", map[string]any{"session_id": "ses-f"})
			subscriptionRemoved := wtobTestEvent(12, "subscription.removed", map[string]any{"session_id": "ses-f", "request_event_id": json.Number("11")},
				wtobTestSubjectKey, "notifications.agent.ses-f")
			removalHeader := func(eventIDs string) map[string]any {
				return copied(map[string]any{"successor value write recipients": wtobTestLines(`{"known":true,"items":[{"kind":"session","id":"ses-f","state":"routed"}],"event_ids":[` + eventIDs + `]}`)})
			}
			for _, tc := range []struct {
				name string
				b    map[string]any
				pass bool
			}{
				{"private-header-of-another-session-s-removal", removalHeader("12"), true},
				{"private-header-naming-the-removal-s-request", removalHeader("11,12"), false},
				{"private-header-naming-the-request-alone", removalHeader("11"), false},
			} {
				t.Run(tc.name, func(t *testing.T) { check(t, keyedRemoval, tc.b, tc.pass, requested, subscriptionRemoved) })
			}
		})
		t.Run("stored-headers-observation", func(t *testing.T) {
			table := "v0|request_keys"
			follower := func(h map[string]any) r4TableRow {
				return r4TableRow{Key: "idempotency_key=k-f", Columns: map[string]any{"path": "/api/v1/asks/a-1/followers/ses-f", "status": json.Number("204"), "headers": h}}
			}
			syncArray := func(h map[string]any) r4TableRow {
				return r4TableRow{Key: "idempotency_key=k-s", Columns: map[string]any{"path": "/api/v1/projects/P1/architecture-sources/sync", "status": json.Number("200"),
					"response": []any{map[string]any{"repo": "acme/widgets"}}, "headers": h}}
			}
			bHeaders := map[string]any{"Vary": wtobTestLines(mergedPrefer...), "successor value write recipients": wtobTestLines(knownEvent)}
			observation := func(row func(map[string]any) r4TableRow, fixture identifierWToBFixture) identifierWToBObservationCase {
				return identifierWToBObservationCase{Mode: compareWToB, Fixture: fixture,
					W: r4Observation{Role: "W", Tables: map[string][]r4TableRow{table: {row(map[string]any{})}}},
					B: r4Observation{Role: "B", Tables: map[string][]r4TableRow{table: {row(bHeaders)}}}}
			}
			audience := identifierWToBFixture{Recipients: &expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{7}}}
			for _, tc := range []struct {
				name    string
				fixture identifierWToBFixture
				pass    bool
			}{
				{"fixture-audience", audience, true},
				{"other-audience", identifierWToBFixture{Recipients: &expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{8}}}, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					c := observation(follower, tc.fixture)
					var rules identifierWToBRules
					if err := wtobWB4cObservation(&c, &rules); err != nil {
						t.Fatal(err)
					}
					equal, err := wtobTestApplyPaths(t, rules, r4TableLocation(table, follower(nil).Key, "headers").canonicalPath(), map[string]any{}, bHeaders)
					if (err == nil && equal) != tc.pass {
						t.Fatalf("stored headers equal=%v err=%v, want pass %v", equal, err, tc.pass)
					}
				})
			}
			t.Run("without-fixture", func(t *testing.T) {
				c := observation(follower, identifierWToBFixture{})
				var rules identifierWToBRules
				if err := wtobWB4cObservation(&c, &rules); err == nil {
					t.Fatal("a stored audience binds to the fixture's recipients, which this case does not hold")
				}
			})
			t.Run("keyed-plural-sync-array-row-is-a-gap", func(t *testing.T) {
				c := observation(syncArray, audience)
				var rules identifierWToBRules
				if err := wtobWB4cObservation(&c, &rules); err != nil {
					t.Fatal(err)
				}
				if len(rules.Paths)+len(rules.Answer)+len(rules.TakeOuts) != 0 {
					t.Fatalf("a keyed plural sync's stored array row got WB-4c rules: %d paths, %d answer rules, %d take-outs", len(rules.Paths), len(rules.Answer), len(rules.TakeOuts))
				}
			})
		})
	})

	t.Run("WB-4d", func(t *testing.T) {
		legacy := keyedFollower.with(func(r *wtobTestRequest) { r.replay = wtobReplayWCreated })
		preferred := legacy.with(func(r *wtobTestRequest) { r.prefer = true })
		w := wtobTestAnswer(0, 204, "", wtobTestHeaders("Vary", vary, "Idempotency-Replayed", replayed))
		envelope := func(recipients string, lines []string) identifierObservedAnswer {
			return wtobTestAnswer(1, 200, `{"value":null,"write_recipients":`+recipients+`}`+"\n", wtobTestHeaders("Vary", lines, "Preference-Applied", preferApplied, "Idempotency-Replayed", replayed))
		}
		plain := func(lines []string) identifierObservedAnswer {
			return wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", lines, "Idempotency-Replayed", replayed))
		}
		knownFixture := identifierWToBFixture{Recipients: &expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{}}}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"plain", wtobTestCase(legacy, w, plain(mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4dAnswer, wtobTestPasses},
			{"preferred", wtobTestCase(preferred, w, envelope(wtobTestUnknown, mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4dAnswer, wtobTestPasses},
			{"preferred-known", wtobTestCase(preferred, w, envelope(wtobTestKnownEmpty, mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4dAnswer, wtobTestFails},
			{"preferred-event-ids", wtobTestCase(preferred, w, envelope(`{"known":false,"items":[],"event_ids":[7]}`, mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4dAnswer, wtobTestFails},
			{"envelope-without-preference", wtobTestCase(legacy, w, envelope(wtobTestUnknown, mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4dAnswer, wtobTestFails},
			{"prefer-prefer", wtobTestCase(legacy, w, plain([]string{"Prefer", "Prefer"}), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4dAnswer, wtobTestFails},
			{"separate-prefer-line", wtobTestCase(legacy, w, plain([]string{"Accept-Encoding", "Dispatch-Trees", "Prefer"}), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4dAnswer, wtobTestFails},
			{"marked-b-created", wtobTestCase(preferred.with(func(r *wtobTestRequest) { r.replay = wtobReplayBCreated }), w, envelope(wtobTestUnknown, mergedPrefer), knownFixture), wtobShapeEmptyOrArray, wtobTestBuilders(wtobWB4cAnswer, wtobWB4dAnswer), wtobTestNoRule},
		})
		t.Run("no-read", func(t *testing.T) {
			b := envelope(wtobTestUnknown, mergedPrefer)
			b.RequestEffects = wtobTestDelta(1, nil, map[string][]map[string]any{"listener": {wtobTestRead(wtobTestSubjectKey)}})
			rules := wtobTestBuild(t, wtobTestCase(preferred, w, b, identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4dAnswer)
			if len(rules.TakeOuts) != 0 || len(rules.Paths) != 0 {
				t.Fatal("WB-4d permits no read and no rewrite of the W-created row")
			}
		})
	})

	patchIssue := wtobTestKeyed(http.MethodPatch, "/api/v1/issues/{key}", "/api/v1/issues/K-1", "k-1")
	subscriberJSON := `{"known":true,"items":[{"kind":"session","id":"ses-sub","state":"subscribed"}],"event_ids":[42]}`
	subscriberAudience := expectedWriteRecipients{Known: true, EventIDs: []int64{42}, Items: []expectedRecipientItem{{Kind: "session", ID: "ses-sub", State: "subscribed"}}}

	t.Run("WB-5", func(t *testing.T) {
		repeat := patchIssue.with(func(r *wtobTestRequest) { r.replay = wtobReplayBCreated })
		w := wtobTestAnswer(0, 200, `{"key":"K-1"}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed))
		b := func(body string, headers map[string][]string) identifierObservedAnswer {
			a := wtobTestAnswer(1, 200, body, headers)
			a.RequestEffects = wtobTestDelta(1, nil, map[string][]map[string]any{"listener": {wtobTestRead(wtobTestSubjectKey)}})
			return a
		}
		fixture := identifierWToBFixture{Recipients: &subscriberAudience, EventSubjects: map[int64][]string{42: {wtobTestSubjectKey}}}
		routedFixture := identifierWToBFixture{Recipients: &expectedWriteRecipients{Known: true, EventIDs: []int64{42}, Items: []expectedRecipientItem{{Kind: "session", ID: "ses-a", State: "routed"}}}}
		changedRouting := identifierWToBFixture{Recipients: &subscriberAudience, AnswerRecipients: map[string]expectedWriteRecipients{
			"fresh": {Known: true, EventIDs: []int64{42}, Items: []expectedRecipientItem{{Kind: "session", ID: "ses-old", State: "subscribed"}}}}}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"refreshed-recipients", wtobTestCase(repeat, w, b(`{"key":"K-1","write_recipients":`+subscriberJSON+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), fixture), wtobShapeObject, wtobWB5Answer, wtobTestPasses},
			{"changed-member", wtobTestCase(repeat, w, b(`{"key":"K-2","write_recipients":`+subscriberJSON+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), fixture), wtobShapeObject, wtobWB5Answer, wtobTestFails},
			{"replay-header-missing", wtobTestCase(repeat, w, b(`{"key":"K-1","write_recipients":`+subscriberJSON+`}`+"\n", nil), fixture), wtobShapeObject, wtobWB5Answer, wtobTestFails},
			{"no-fixture", wtobTestCase(repeat, w, b(`{"key":"K-1","write_recipients":`+subscriberJSON+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeObject, wtobWB5Answer, wtobTestRefused},
			{"routed-session-is-wb1-alone", wtobTestCase(repeat, w, b(`{"key":"K-1","write_recipients":{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[42]}}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), routedFixture), wtobShapeObject, wtobWB5Answer, wtobTestRefused},
			{"after-a-routing-change", wtobTestCase(repeat, w, b(`{"key":"K-1","write_recipients":`+subscriberJSON+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), changedRouting), wtobShapeObject, wtobWB5Answer, wtobTestNoRule},
		})
		t.Run("reads", func(t *testing.T) {
			rules := wtobTestBuild(t, wtobTestCase(repeat, w, b(`{"key":"K-1","write_recipients":`+subscriberJSON+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), fixture), wtobShapeObject, wtobWB5Answer)
			if len(rules.TakeOuts) != 0 {
				t.Fatalf("WB-5 takes out no read; the repeat's read is WB-6e's or a difference: %+v", rules.TakeOuts)
			}
		})
	})

	commentCreate := wtobTestKeyed(http.MethodPost, "/api/v1/issues/{key}/comments", "/api/v1/issues/K-1/comments", "k-c")
	statusChange := wtobTestKeyed(http.MethodPost, "/api/v1/issues/{key}/status-change", "/api/v1/issues/K-1/status-change", "k-s")
	recovered := func(r wtobTestRequest, origin identifierWToBReplay) wtobTestRequest {
		return r.with(func(r *wtobTestRequest) { r.replay, r.origin = wtobReplayRecovered, origin })
	}
	statusW := `{"issue":{"key":"K-1"},"changed":true}`

	t.Run("WB-6a-to-WB-6d", func(t *testing.T) {
		comment := wtobTestAnswer(0, 201, `{"id":"c-1"}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed))
		commentB := wtobTestAnswer(1, 201, `{"id":"c-1","write_recipients":`+subscriberJSON+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed))
		status := wtobTestAnswer(0, 200, statusW+"\n", wtobTestHeaders("Idempotency-Replayed", replayed))
		statusB := func(recipients string) identifierObservedAnswer {
			b := wtobTestAnswer(1, 200, `{"issue":{"key":"K-1"},"changed":true,"write_recipients":`+recipients+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed))
			b.RequestEffects = wtobTestDelta(1, nil, map[string][]map[string]any{"listener": {wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectProject)}})
			return b
		}
		fixture := identifierWToBFixture{Recipients: &subscriberAudience, EventSubjects: map[int64][]string{42: {wtobTestSubjectKey, wtobTestSubjectProject}}}
		lost := statusChange.with(func(r *wtobTestRequest) { r.replay, r.origin = wtobReplayLostAnswer, wtobReplayBCreated })
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"WB-6a-comment-recovery", wtobTestCase(recovered(commentCreate, wtobReplayBCreated), comment, commentB, fixture), wtobShapeRecovered, wtobWB6aAnswer, wtobTestNoRule},
			{"WB-6a-status-change-replay", wtobTestCase(recovered(statusChange, wtobReplayBCreated), status, statusB(`{"known":true,"items":[],"event_ids":[42]}`), fixture), wtobShapeRecovered, wtobWB6aAnswer, wtobTestNoRule},
			{"WB-6b-lost-answer", wtobTestCase(lost, status, statusB(wtobTestUnknown), identifierWToBFixture{}), wtobShapeLostOrResumed, wtobWB6bAnswer, wtobTestNoRule},
			{"WB-6c-legacy-recovery", wtobTestCase(recovered(commentCreate, wtobReplayWCreated), comment, commentB, fixture), wtobShapeRecovered, wtobWB6cAnswer, wtobTestNoRule},
			{"WB-6d-legacy-status-change", wtobTestCase(recovered(statusChange, wtobReplayWCreated), status, statusB(wtobTestUnknown), identifierWToBFixture{}), wtobShapeRecovered, wtobWB6dAnswer, wtobTestNoRule},
		})
	})

	t.Run("WB-6a-at-this-b", func(t *testing.T) {
		const caseID = "r4/refusal/structured-exceptions/status-change"
		stored := func(events ...int64) identifierWToBFixture {
			return identifierWToBFixture{
				AnswerRecipients: map[string]expectedWriteRecipients{"window:replay": {Known: true, Items: []expectedRecipientItem{}, EventIDs: events}},
				EventSubjects:    map[int64][]string{42: {wtobTestSubjectKey, wtobTestSubjectProject}, 43: {}},
			}
		}
		window := func(caseID, answer string, r wtobTestRequest, fixture identifierWToBFixture, reads ...string) identifierWToBCase {
			calls := make([]map[string]any, len(reads))
			for i, subject := range reads {
				calls[i] = wtobTestRead(subject)
			}
			w := wtobFxDelta(wtobTestWindows[0], nil, map[string][]map[string]any{"listener": {}}, map[string]int64{"listener_requests": 0})
			b := wtobFxDelta(wtobTestWindows[1], nil, map[string][]map[string]any{"listener": calls}, map[string]int64{"listener_requests": int64(len(calls))})
			return identifierWToBCase{Mode: compareWToB, CaseID: caseID, Answer: answer, Fixture: fixture,
				W: identifierObservedAnswer{Window: w.Window, RequestEffects: w}, B: identifierObservedAnswer{Window: b.Window, RequestEffects: b},
				Request: identifierWToBRequest{Method: r.method, Pattern: r.pattern, Path: r.path, IdempotencyKey: r.key, Replay: r.replay, KeyOrigin: r.origin}}
		}
		replay := recovered(statusChange, wtobReplayBCreated)
		storedAnswer := statusChange.with(func(r *wtobTestRequest) { r.replay = wtobReplayBCreated })
		both := []string{wtobTestSubjectKey, wtobTestSubjectProject}
		for _, tc := range []struct {
			name string
			mode identifierComparisonMode
			c    identifierWToBCase
			pass bool
		}{
			{"one-read-per-topic-subject-of-the-stored-event", compareWToB, window(caseID, "window:replay", replay, stored(42), both...), true},
			{"the-same-rules-in-b-to-h", compareBToH, window(caseID, "window:replay", replay, stored(42), both...), false},
			{"a-second-read-on-the-replay", compareWToB, window(caseID, "window:replay", replay, stored(42), wtobTestSubjectKey, wtobTestSubjectProject, wtobTestSubjectKey), false},
			{"a-read-of-another-subject", compareWToB, window(caseID, "window:replay", replay, stored(42), wtobTestSubjectKey, "notifications.dispatch.issue.K-2.issue.updated"), false},
			{"another-case-s-status-change-replay", compareWToB, window("r4/other/status-change", "window:replay", replay, stored(42), both...), false},
			{"the-case-s-other-window", compareWToB, window(caseID, "window:in_flight", replay, stored(42), both...), false},
			{"a-repeat-answered-from-its-stored-answer", compareWToB, window(caseID, "window:replay", storedAnswer, stored(42), both...), false},
			{"a-stored-event-the-fixture-records-no-subjects-for", compareWToB, window(caseID, "window:replay", replay, stored(44), both...), false},
			{"two-stored-events", compareWToB, window(caseID, "window:replay", replay, stored(42, 43), both...), false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				wtobFxExpect(t, tc.name, tc.pass, wtobFxEffects(tc.mode, tc.c, wtobWB6aAnswer))
			})
		}
	})

	t.Run("WB-6f", func(t *testing.T) {
		r := recovered(wtobTestKeyed(http.MethodPost, "/api/v1/broadcasts", "/api/v1/broadcasts", "k-b"), wtobReplayBCreated)
		w := wtobTestAnswer(0, 201, `{"id":"bc-1","messages":[]}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed))
		b := func(body string, headers map[string][]string) identifierObservedAnswer {
			return wtobTestAnswer(1, 201, body, headers)
		}
		exact := `{"id":"bc-1","messages":[],"write_recipients":` + wtobTestUnknown + `}` + "\n"
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"unknown-audience", wtobTestCase(r, w, b(exact, wtobTestHeaders("Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeRecovered, wtobWB6fAnswer, wtobTestPasses},
			{"member-bytes", wtobTestCase(r, w, b(`{"id":"bc-1","messages":[],"write_recipients":{"known": false, "items": [], "event_ids": []}}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeRecovered, wtobWB6fAnswer, wtobTestFails},
			{"second-added-member", wtobTestCase(r, w, b(`{"id":"bc-1","messages":[],"x":1,"write_recipients":`+wtobTestUnknown+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeRecovered, wtobWB6fAnswer, wtobTestFails},
			{"known-audience", wtobTestCase(r, w, b(`{"id":"bc-1","messages":[],"write_recipients":`+wtobTestKnownEmpty+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeRecovered, wtobWB6fAnswer, wtobTestFails},
			{"vary", wtobTestCase(r, wtobTestAnswer(0, 201, `{"id":"bc-1","messages":[]}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed, "Vary", vary)), b(exact, wtobTestHeaders("Idempotency-Replayed", replayed, "Vary", merged)), identifierWToBFixture{}), wtobShapeRecovered, wtobWB6fAnswer, wtobTestFails},
			{"status-change-route", wtobTestCase(recovered(statusChange, wtobReplayBCreated), wtobTestAnswer(0, 200, statusW+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), b(`{"issue":{"key":"K-1"},"changed":true,"write_recipients":`+wtobTestUnknown+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeRecovered, wtobWB6fAnswer, wtobTestNoRule},
		})
	})

	t.Run("WB-7", func(t *testing.T) {
		step := wtobTestUnkeyed(http.MethodPut, "/api/v1/issues/{key}/steps/{id}", "/api/v1/issues/K-1/steps/s-1")
		w := wtobTestAnswer(0, 200, `{"id":"s-1","answers":{},"generation":1}`+"\n", nil)
		b := func(body string) identifierObservedAnswer { return wtobTestAnswer(1, 200, body, nil) }
		supplied := func(profile string) wtobTestRequest {
			return step.with(func(r *wtobTestRequest) { r.body = `{"profile":"` + profile + `"}` })
		}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"omitted", wtobTestCase(step, w, b(`{"id":"s-1","answers":{},"profile":null,"generation":1}`+"\n"), identifierWToBFixture{}), wtobShapeObject, wtobWB7Answer, wtobTestPasses},
			{"omitted-not-null", wtobTestCase(step, w, b(`{"id":"s-1","answers":{},"profile":"x","generation":1}`+"\n"), identifierWToBFixture{}), wtobShapeObject, wtobWB7Answer, wtobTestFails},
			{"other-position", wtobTestCase(step, w, b(`{"id":"s-1","profile":null,"answers":{},"generation":1}`+"\n"), identifierWToBFixture{}), wtobShapeObject, wtobWB7Answer, wtobTestFails},
			{"valid-supplied-profile", wtobTestCase(supplied("rebuilt"), w, b(`{"id":"s-1","answers":{},"profile":"rebuilt","generation":1}`+"\n"), identifierWToBFixture{}), wtobShapeObject, wtobWB7Answer, wtobTestNoRule},
			{"invalid-supplied-profile", wtobTestCase(supplied("has space"), w, wtobTestAnswer(1, 400, `{"code":"STEP_INPUT","error":"step input: profile \"has space\" is not an agent's text: printable ASCII with no space, from 1 to 128 characters"}`+"\n", nil), identifierWToBFixture{}), wtobShapeRefusal, wtobWB7Answer, wtobTestNoRule},
			{"non-step-route", wtobTestCase(wtobTestUnkeyed(http.MethodPut, "/api/v1/issues/{key}", "/api/v1/issues/K-1"), w, b(`{"id":"s-1","answers":{},"profile":null,"generation":1}`+"\n"), identifierWToBFixture{}), wtobShapeObject, wtobWB7Answer, wtobTestNoRule},
			{"step-list-read", wtobTestCase(wtobTestUnkeyed(http.MethodGet, "/api/v1/issues/{key}/steps", "/api/v1/issues/K-1/steps"), wtobTestAnswer(0, 200, `[{"id":"s-1","answers":{},"generation":1}]`+"\n", nil),
				wtobTestAnswer(1, 200, `[{"id":"s-1","answers":{},"profile":null,"generation":1}]`+"\n", nil), identifierWToBFixture{}), wtobShapeNone, wtobWB7Answer, wtobTestNoRule},
			{"rating-route", wtobTestCase(wtobTestUnkeyed(http.MethodPut, "/api/v1/issues/{key}/steps/{id}/rating", "/api/v1/issues/K-1/steps/s-1/rating"), w, b(`{"id":"s-1","answers":{},"profile":null,"generation":1}`+"\n"), identifierWToBFixture{}), wtobShapeObject, wtobWB7Answer, wtobTestPasses},
			{"experiment-route", wtobTestCase(wtobTestUnkeyed(http.MethodPut, "/api/v2/issues/{key}/steps/{id}/experiment", "/api/v2/issues/K-1/steps/s-1/experiment"), w, b(`{"id":"s-1","answers":{},"profile":null,"generation":1}`+"\n"), identifierWToBFixture{}), wtobShapeObject, wtobWB7Answer, wtobTestPasses},
			{"commit-set-route", wtobTestCase(wtobTestUnkeyed(http.MethodPut, "/api/v2/issues/{key}/steps/{id}/commit-set", "/api/v2/issues/K-1/steps/s-1/commit-set"), w, b(`{"id":"s-1","answers":{},"profile":null,"generation":1}`+"\n"), identifierWToBFixture{}), wtobShapeObject, wtobWB7Answer, wtobTestPasses},
			{"step-tasks-read", wtobTestCase(wtobTestUnkeyed(http.MethodGet, "/api/v2/issues/{key}/step-tasks", "/api/v2/issues/K-1/step-tasks"), wtobTestAnswer(0, 200, `{"items":[{"runs":[{"id":"s-1","answers":{},"generation":1}]}]}`+"\n", nil),
				wtobTestAnswer(1, 200, `{"items":[{"runs":[{"id":"s-1","answers":{},"profile":null,"generation":1}]}]}`+"\n", nil), identifierWToBFixture{}), wtobShapeNone, wtobWB7Answer, wtobTestNoRule},
		})
		t.Run("stored-answer", func(t *testing.T) {
			keyed := step.with(func(r *wtobTestRequest) { r.key, r.replay = "k-7", wtobReplayFresh })
			for _, tc := range []struct {
				name, stored string
				pass         bool
			}{
				{"between-answers-and-generation", `{"id":"s-1","answers":{},"profile":null,"generation":1,"write_recipients":` + wtobTestKnownEmpty + `}`, true},
				{"other-position", `{"id":"s-1","profile":null,"answers":{},"generation":1,"write_recipients":` + wtobTestKnownEmpty + `}`, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					wKept := w
					wKept.RequestEffects = wtobTestDelta(0, map[string][]r4TableRow{"request_keys": {wtobTestKeyRow("k-7", map[string]any{"response": identifierEffectPayload([]byte(`{"id":"s-1","answers":{},"generation":1}`))})}}, nil)
					bKept := b(`{"id":"s-1","answers":{},"profile":null,"generation":1,"write_recipients":` + wtobTestKnownEmpty + `}` + "\n")
					bKept.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"request_keys": {wtobTestKeyRow("k-7", map[string]any{"response": identifierEffectPayload([]byte(tc.stored))})}}, nil)
					rules := wtobTestBuild(t, wtobTestCase(keyed, wKept, bKept, identifierWToBFixture{}), wtobShapeObject, wtobTestBuilders(wtobWB1Answer, wtobWB7Answer))
					at := r4TableLocation("request_keys", "login=alice,idempotency_key=k-7", "after.response").canonicalPath()
					equal, err := wtobTestApplyPaths(t, rules, at, wKept.RequestEffects.Tables["request_keys"][0].Columns["after"].(map[string]any)["response"],
						bKept.RequestEffects.Tables["request_keys"][0].Columns["after"].(map[string]any)["response"])
					if (err == nil && equal) != tc.pass {
						t.Fatalf("stored step equal=%v err=%v, want pass %v", equal, err, tc.pass)
					}
				})
			}
		})
	})

	t.Run("WB-8", func(t *testing.T) {
		read := wtobTestUnkeyed(http.MethodGet, "/api/v1/messages/{id}", "/api/v1/messages/m-1").with(func(r *wtobTestRequest) { r.query = "session=ses-caller" })
		w := wtobTestAnswer(0, 403, `{"code":"THREAD_FORBIDDEN","error":"session ses-caller is not in this direct conversation: its root targets another session and it has not replied in it"}`+"\n", nil)
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"no-replacement", wtobTestCase(read, w, wtobTestAnswer(1, 403, `{"code":"THREAD_FORBIDDEN","error":"session ses-caller is not in this direct conversation and did not replace its original recipient"}`+"\n", nil), identifierWToBFixture{}), wtobShapeNone, wtobWB8Answer, wtobTestNoRule},
			{"confirmed-replacement", wtobTestCase(read, w, wtobTestAnswer(1, 200, `{"message":{"id":"m-1"},"replies":[],"replaced_session":"ses-orig"}`+"\n", nil), identifierWToBFixture{}), wtobShapeNone, wtobWB8Answer, wtobTestNoRule},
		})
	})

	newRead := func(pattern, path, query string) wtobTestRequest {
		return wtobTestUnkeyed(http.MethodGet, pattern, path).with(func(r *wtobTestRequest) { r.query, r.cred = query, credSharedAgent })
	}
	noRoute := func(path string) identifierObservedAnswer {
		return wtobTestAnswer(0, 404, `{"code":"NOT_FOUND","error":"no route for GET `+path+`","hint":"GET /api/v1 lists every route"}`+"\n",
			wtobTestHeaders("Link", []string{`</api/v2>; rel="successor-version"`}))
	}

	t.Run("WB-9a", func(t *testing.T) {
		states := newRead("/api/v1/agents/states", "/api/v1/agents/states", "id=ses-a")
		w := noRoute("/api/v1/agents/states")
		link := []string{`</api/v2/agents/states>; rel="successor-version"`}
		roster := identifierWToBFixture{RetryAfter: "7", Roster: []map[string]any{
			{"session_id": "ses-b", "title": "B", "dir": "/b", "machine_id": "m2", "host": "h2", "roles": []any{}, "capabilities": []any{}, "state": "live", "last_seen": json.Number("5")},
			{"session_id": "ses-a", "title": "A", "dir": "/a", "machine_id": "m1", "host": "", "roles": []any{"r1"}, "capabilities": []any{"btw"}, "state": "live", "last_seen": json.Number("4")},
		}}
		row := `{"session_id":"ses-a","title":"A","dir":"/a","machine_id":"m1","host":"m1","roles":["r1"],"capabilities":["btw"],"state":"live","last_seen":null}`
		b := func(status int, body string, extra ...any) identifierObservedAnswer {
			a := wtobTestAnswer(1, status, body, wtobTestHeaders(append([]any{"Vary", vary, "Link", link}, extra...)...))
			a.RequestEffects = wtobTestDelta(1, nil, nil)
			return a
		}
		page := func(items string, limit int) string {
			return fmt.Sprintf(`{"items":[%s],"total":1,"limit":%d,"offset":0}`, items, limit) + "\n"
		}
		bySession := newRead("/api/v1/me/asks/by-session", "/api/v1/me/asks/by-session", "")
		waiting := newRead("/api/v1/me/asks/waiting-count", "/api/v1/me/asks/waiting-count", "")
		count := int64(1)
		asks := identifierWToBFixture{AsksBySession: []map[string]any{{"session_id": "ses-a", "waiting_on_you": 1, "waiting_on_agent": 0, "issue_keys": []string{"K-1"}}}, WaitingCount: &count}
		projectWaiting := newRead("/api/v1/projects/{key}/asks/waiting-count", "/api/v1/projects/a%2cb/asks/waiting-count", "")
		silent := roster
		silent.SessionListStatus = http.StatusBadGateway
		unavailable := func(text string, extra ...any) identifierObservedAnswer {
			return b(503, `{"code":"ENVOY_UNAVAILABLE","error":"`+text+`"}`+"\n", extra...)
		}
		freshText := "envoy listener unavailable: GET /v1/sessions returned 502"
		storedText := "envoy listener unavailable: the listener did not answer Dispatch's last read of its sessions"
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"agents-states", wtobTestCase(states, w, b(200, page(row, 100)), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestPasses},
			{"limit-50", wtobTestCase(states, w, b(200, page(row, 50)), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
			{"session-missing", wtobTestCase(states, w, b(200, `{"items":[],"total":0,"limit":100,"offset":0}`+"\n"), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
			{"extra-member", wtobTestCase(states, w, b(200, `{"items":[`+row+`],"total":1,"limit":100,"offset":0,"hint":"x"}`+"\n"), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
			{"without-roster", wtobTestCase(states, w, b(200, page(row, 100)), identifierWToBFixture{}), wtobShapeNone, wtobWB9aAnswer, wtobTestRefused},
			{"other-route", wtobTestCase(newRead("/api/v1/agents", "/api/v1/agents", ""), noRoute("/api/v1/agents"), b(200, page(row, 100)), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestNoRule},
			{"w-404-other-text", wtobTestCase(states, noRoute("/api/v1/agents/other"), b(200, page(row, 100)), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestNoRule},
			{"404-to-500", wtobTestCase(states, w, b(500, `{"code":"INTERNAL","error":"x"}`+"\n"), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestNoRule},
			{"session-mismatch", wtobTestCase(states, w, b(403, `{"code":"ACTOR_SESSION_MISMATCH","error":"`+wtobSessionParamText+`"}`+"\n"), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestPasses},
			{"refilling", wtobTestCase(states, w, b(503, `{"code":"ENVOY_REFILLING","error":"`+wtobRefillingText+`"}`+"\n", "Retry-After", []string{"7"}), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestPasses},
			{"refilling-other-retry-after", wtobTestCase(states, w, b(503, `{"code":"ENVOY_REFILLING","error":"`+wtobRefillingText+`"}`+"\n", "Retry-After", []string{"5"}), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
			{"unavailable-fresh-read", wtobTestCase(states, w, unavailable(freshText), silent), wtobShapeNone, wtobWB9aAnswer, wtobTestPasses},
			{"unavailable-fresh-read-other-status", wtobTestCase(states, w, unavailable("envoy listener unavailable: GET /v1/sessions returned 503"), silent), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
			{"unavailable-fresh-read-with-reason", wtobTestCase(states, w, unavailable(freshText+": x"), silent), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
			{"unavailable-fresh-read-with-retry-after", wtobTestCase(states, w, unavailable(freshText, "Retry-After", []string{"5"}), silent), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
			{"unavailable-stored-text", wtobTestCase(states, w, unavailable(storedText), silent), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
			{"unavailable-without-stand-in-refusal", wtobTestCase(states, w, unavailable(freshText), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestNoRule},
			{"unavailable-on-another-new-read", wtobTestCase(bySession, noRoute("/api/v1/me/asks/by-session"), unavailable(freshText), silent), wtobShapeNone, wtobWB9aAnswer, wtobTestNoRule},
			{"by-session", wtobTestCase(bySession, noRoute("/api/v1/me/asks/by-session"), func() identifierObservedAnswer {
				a := wtobTestAnswer(1, 200, `{"sessions":[{"session_id":"ses-a","waiting_on_you":1,"waiting_on_agent":0,"issue_keys":["K-1"]}]}`+"\n",
					wtobTestHeaders("Vary", vary, "Link", []string{`</api/v2/me/asks/by-session>; rel="successor-version"`}))
				return a
			}(), asks), wtobShapeNone, wtobWB9aAnswer, wtobTestPasses},
			{"by-session-without-asks", wtobTestCase(bySession, noRoute("/api/v1/me/asks/by-session"), wtobTestAnswer(1, 200, `{"sessions":[]}`+"\n", wtobTestHeaders("Vary", vary)), identifierWToBFixture{}), wtobShapeNone, wtobWB9aAnswer, wtobTestRefused},
			{"waiting-count", wtobTestCase(waiting, noRoute("/api/v1/me/asks/waiting-count"), wtobTestAnswer(1, 200, `{"count":1}`+"\n",
				wtobTestHeaders("Vary", vary, "Link", []string{`</api/v2/me/asks/waiting-count>; rel="successor-version"`})), asks), wtobShapeNone, wtobWB9aAnswer, wtobTestPasses},
			{"waiting-count-other-count", wtobTestCase(waiting, noRoute("/api/v1/me/asks/waiting-count"), wtobTestAnswer(1, 200, `{"count":2}`+"\n",
				wtobTestHeaders("Vary", vary, "Link", []string{`</api/v2/me/asks/waiting-count>; rel="successor-version"`})), asks), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
			{"index-link-on-b", wtobTestCase(states, w, wtobTestAnswer(1, 200, page(row, 100), wtobTestHeaders("Vary", vary, "Link", []string{`</api/v2>; rel="successor-version"`})), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
			{"no-vary-on-b", wtobTestCase(states, w, wtobTestAnswer(1, 200, page(row, 100), wtobTestHeaders("Link", link)), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
			{"successor-link-in-path-escape-spelling", wtobTestCase(projectWaiting, noRoute("/api/v1/projects/a,b/asks/waiting-count"), wtobTestAnswer(1, 200, `{"count":1}`+"\n",
				wtobTestHeaders("Vary", vary, "Link", []string{`</api/v2/projects/a%2Cb/asks/waiting-count>; rel="successor-version"`})), asks), wtobShapeNone, wtobWB9aAnswer, wtobTestPasses},
			{"successor-link-copied-from-the-request-path", wtobTestCase(projectWaiting, noRoute("/api/v1/projects/a,b/asks/waiting-count"), wtobTestAnswer(1, 200, `{"count":1}`+"\n",
				wtobTestHeaders("Vary", vary, "Link", []string{`</api/v2/projects/a%2cb/asks/waiting-count>; rel="successor-version"`})), asks), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
		})
	})

	t.Run("WB-9b", func(t *testing.T) {
		inbox := wtobTestUnkeyed(http.MethodGet, "/api/v1/inbox", "/api/v1/inbox")
		body := `[{"id":"i-1"}]` + "\n"
		tagged := func(etag string) identifierObservedAnswer {
			return wtobTestAnswer(1, 200, body, wtobTestHeaders("Etag", []string{etag}, "Cache-Control", []string{"private, no-cache"}))
		}
		states := newRead("/api/v1/me/asks/waiting-count", "/api/v1/me/asks/waiting-count", "")
		count := int64(1)
		wNoRoute := noRoute("/api/v1/me/asks/waiting-count")
		countBody := `{"count":1}` + "\n"
		countAnswer := func(etag string) identifierObservedAnswer {
			return wtobTestAnswer(1, 200, countBody, wtobTestHeaders("Vary", vary, "Link", []string{`</api/v2/me/asks/waiting-count>; rel="successor-version"`},
				"Etag", []string{etag}, "Cache-Control", []string{"private, no-cache"}))
		}
		both := wtobTestBuilders(wtobWB9aAnswer, wtobWB9bAnswer)
		agents := wtobTestUnkeyed(http.MethodGet, "/api/v1/agents", "/api/v1/agents")
		untagged := wtobTestUnkeyed(http.MethodGet, "/api/v1/issues", "/api/v1/issues")
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"inbox", wtobTestCase(inbox, wtobTestAnswer(0, 200, body, nil), tagged(computeBodyETag([]byte(body))), identifierWToBFixture{}), wtobShapeNone, wtobWB9bAnswer, wtobTestPasses},
			{"weak-tag", wtobTestCase(inbox, wtobTestAnswer(0, 200, body, nil), tagged("W/"+computeBodyETag([]byte(body))), identifierWToBFixture{}), wtobShapeNone, wtobWB9bAnswer, wtobTestFails},
			{"v1-agents", wtobTestCase(agents, wtobTestAnswer(0, 200, body, nil), tagged(computeBodyETag([]byte(body))), identifierWToBFixture{}), wtobShapeNone, wtobWB9bAnswer, wtobTestPasses},
			{"untagged-v1-read", wtobTestCase(untagged, wtobTestAnswer(0, 200, body, nil), tagged(computeBodyETag([]byte(body))), identifierWToBFixture{}), wtobShapeNone, wtobWB9bAnswer, wtobTestNoRule},
			{"new-route", wtobTestCase(states, wNoRoute, countAnswer(computeBodyETag([]byte(countBody))), identifierWToBFixture{WaitingCount: &count}), wtobShapeNone, both, wtobTestPasses},
			{"tag-of-w-body", wtobTestCase(states, wNoRoute, countAnswer(computeBodyETag(wNoRoute.Body)), identifierWToBFixture{WaitingCount: &count}), wtobShapeNone, both, wtobTestFails},
			{"cache-control-on-a-403", wtobTestCase(inbox, wtobTestAnswer(0, 403, `{"code":"X","error":"y"}`+"\n", nil), wtobTestAnswer(1, 403, `{"code":"X","error":"y"}`+"\n", wtobTestHeaders("Cache-Control", []string{"private, no-cache"})), identifierWToBFixture{}), wtobShapeNone, wtobWB9bAnswer, wtobTestNoRule},
		})

		t.Run("head", func(t *testing.T) {
			head := states.with(func(r *wtobTestRequest) { r.method = http.MethodHead })
			// A paired GET records no request of its own, as the harness keeps it.
			headOf := func(get identifierObservedAnswer, length int) identifierObservedAnswer {
				h := get
				h.Body, h.Header, h.PairedGET = nil, get.Header.Clone(), &get
				h.Header.Set("Content-Length", strconv.Itoa(length))
				return h
			}
			// The router's 404 names the request's method, so W's HEAD body is one byte longer.
			wHead := headOf(wNoRoute, len(wNoRoute.Body)+1)
			otherBody := `{"count":2}` + "\n"
			otherCount := wtobTestAnswer(1, 200, otherBody, wtobTestHeaders("Vary", vary, "Link", []string{`</api/v2/me/asks/waiting-count>; rel="successor-version"`},
				"Etag", []string{computeBodyETag([]byte(otherBody))}, "Cache-Control", []string{"private, no-cache"}))
			fixture := identifierWToBFixture{WaitingCount: &count}
			wtobTestRunAnswers(t, []wtobTestAnswerCase{
				{"paired-gets", wtobTestCase(head, wHead, headOf(countAnswer(computeBodyETag([]byte(countBody))), len(countBody)), fixture), wtobShapeNone, both, wtobTestPasses},
				{"paired-get-other-count", wtobTestCase(head, wHead, headOf(otherCount, len(otherBody)), fixture), wtobShapeNone, both, wtobTestFails},
				{"tag-of-w-paired-get", wtobTestCase(head, wHead, headOf(countAnswer(computeBodyETag(wNoRoute.Body)), len(countBody)), fixture), wtobShapeNone, both, wtobTestFails},
				{"w-paired-get-not-the-router-404", wtobTestCase(head, headOf(noRoute("/api/v1/me/asks/other"), len(noRoute("/api/v1/me/asks/other").Body)+1),
					headOf(countAnswer(computeBodyETag([]byte(countBody))), len(countBody)), fixture), wtobShapeNone, both, wtobTestNoRule},
			})
		})
	})

	scopeRefusal := func(status int) identifierObservedAnswer {
		return wtobTestAnswer(0, status, wtobScopeRefusalBytes, wtobTestHeaders("Vary", vary, "Www-Authenticate", []string{wtobTestScopeChallenge}))
	}
	agentWrite := func(method, pattern, path, actor string) wtobTestRequest {
		return wtobTestUnkeyed(method, pattern, path).with(func(r *wtobTestRequest) {
			r.cred, r.proved, r.body = credSharedAgent, "ses-a", `{"actor":{"kind":"session","id":`+strconv.Quote(actor)+`}}`
		})
	}
	writeEvent := func(a identifierObservedAnswer) identifierObservedAnswer {
		a.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": {wtobTestEvent(7, "suggestion.accepted", nil, wtobTestSubjectKey)}}, nil)
		return a
	}
	knownEvent := `{"known":true,"items":[],"event_ids":[7]}`
	documentRow := func(name string) map[string]any {
		return map[string]any{"id": "d-1", "issue_key": "K-1", "project_key": "P1", "session_id": nil, "ref_key": "K-1/doc", "slug": "doc", "name": name,
			"kind": "doc", "is_primary": false, "role": nil, "created_by": map[string]any{"kind": "user", "id": "alice"}, "created_at": "2026-12-17T07:00:00+00:00"}
	}
	documentTables := func(document map[string]any, edits ...func(map[string][]map[string]any)) map[string][]map[string]any {
		tables := map[string][]map[string]any{
			"artifacts": {document}, "artifact_deletions": nil, "artifact_reviews": nil, "artifact_retirements": nil, "asks": nil,
			"artifact_versions": {{"id": "v-1", "artifact_id": "d-1", "number": 1, "markdown": strings.Repeat("x", 28), "content": nil, "mime": nil,
				"size": nil, "sha256": nil, "authors": []any{}, "named": false, "summary": nil, "created_at": "2026-12-17T07:00:00+00:00"}},
		}
		for _, edit := range edits {
			edit(tables)
		}
		return tables
	}
	without := func(table string) func(map[string][]map[string]any) {
		return func(tables map[string][]map[string]any) { delete(tables, table) }
	}
	versionsJSON := `[{"number":1,"named":false,"summary":null,"authors":[],"created_at":"2026-12-17T07:00:00Z","size":28}]`
	draftJSON := `{"carries_version":null,"latest_version":1,"state":"draft"}`

	t.Run("WB-11a", func(t *testing.T) {
		accept := agentWrite(http.MethodPost, "/api/v1/comments/{id}/accept", "/api/v1/comments/c-1/accept", "ses-a")
		reopen := agentWrite(http.MethodPost, "/api/v1/comments/{id}/reopen", "/api/v1/comments/c-1/reopen", "ses-a")
		only := agentWrite(http.MethodPost, "/api/v1/comments/{id}/accept", "/api/v1/comments/c-1/accept", "\r")
		actor := map[string]any{"kind": "session", "id": "ses-a"}
		commentTables := func(decided bool, edits ...func(map[string][]map[string]any)) map[string][]map[string]any {
			row := map[string]any{"id": "c-1", "issue_key": "K-1", "artifact_id": nil, "author": map[string]any{"kind": "user", "id": "alice"}, "body": "b",
				"anchor": nil, "reply_to": nil, "answers": nil, "ask_id": nil, "turn": nil, "resolved": false, "resolved_by": nil, "resolved_at": nil,
				"edited_at": nil, "deleted_at": nil, "deleted_by": nil, "suggestion": map[string]any{"kind": "replace", "accepted": true, "replace_with": "omega"},
				"created_at": "2026-12-17T07:00:00+00:00", "replies_to_block": nil, "node_kind": "comment"}
			if decided {
				row["anchor"], row["resolved"], row["resolved_by"], row["resolved_at"] = map[string]any{"artifact_id": "d-1", "block_id": "b-1"}, true, actor, "2026-12-17T08:00:06.5+00:00"
			}
			tables := map[string][]map[string]any{"comments": {row}, "comment_mentions": nil, "comment_deliveries": nil,
				"artifact_versions": {{"artifact_id": "d-1", "number": 1, "accepted_from": nil}, {"artifact_id": "d-1", "number": 2, "accepted_from": "c-1"}}}
			for _, edit := range edits {
				edit(tables)
			}
			return tables
		}
		comment := func(decided bool, extra string) string {
			anchor, resolved, by, at, lost := "null", "false", "null", "null", ""
			if decided {
				anchor, resolved, by, at, lost = `{"artifact_id":"d-1","block_id":"b-1"}`, "true", `{"kind":"session","id":"ses-a"}`, `"2026-12-17T08:00:06.5Z"`, `,"lost":false`
			}
			return `{"id":"c-1","issue_key":"K-1","artifact_id":null,"author":{"kind":"user","id":"alice"},"body":"b","anchor":` + anchor +
				`,"reply_to":null,"answers":null,"ask_id":null,"turn":null,"resolved":` + resolved + `,"resolved_by":` + by + `,"resolved_at":` + at +
				`,"edited_at":null,"deleted_at":null,"deleted_by":null,"suggestion":{"accepted":true,"replace_with":"omega"},"created_at":"2026-12-17T07:00:00Z"` +
				`,"mentions":[],"deliveries":[],"reply_block":null` + lost + extra + `,"write_recipients":` + knownEvent + `}` + "\n"
		}
		decision := func(r wtobTestRequest, body string, headers map[string][]string, tables map[string][]map[string]any) identifierWToBCase {
			return wtobTestAfter(t, wtobTestCase(r, scopeRefusal(403), writeEvent(wtobTestAnswer(1, 200, body, headers)), identifierWToBFixture{}), tables)
		}
		withSides := func(tables map[string][]map[string]any) {
			tables["comment_mentions"] = []map[string]any{{"comment_id": "c-1", "target": "session:ses-b", "delivery": "aside", "resolved_session_id": "ses-b"}}
			tables["comment_deliveries"] = []map[string]any{{"comment_id": "c-1", "target": "session:ses-b", "attempt": 1, "delivery": "aside", "session_id": "ses-b",
				"envelope_id": nil, "duplicate": false, "state": "sent", "error": nil, "resolve_error": nil, "reply_id": nil, "created_at": "2026-12-17T07:00:01+00:00"}}
		}
		sides := strings.Replace(comment(true, ""), `"mentions":[],"deliveries":[]`, `"mentions":[{"target":"session:ses-b","delivery":"aside","session_id":"ses-b"}],`+
			`"deliveries":[{"comment_id":"c-1","target":"session:ses-b","attempt":1,"delivery":"aside","session_id":"ses-b","envelope_id":null,`+
			`"duplicate":false,"state":"sent","error":null,"resolve_error":null,"reply_id":null,"created_at":"2026-12-17T07:00:01Z"}]`, 1)
		replyToBlock := func(tables map[string][]map[string]any) { tables["comments"][0]["replies_to_block"] = "b-9" }
		laterVersion := func(tables map[string][]map[string]any) {
			tables["artifact_versions"] = append(tables["artifact_versions"], map[string]any{"artifact_id": "d-1", "number": 3, "accepted_from": nil})
		}
		unnamedVersion := func(tables map[string][]map[string]any) { tables["artifact_versions"][1]["accepted_from"] = nil }
		emptyReplacement := func(tables map[string][]map[string]any) {
			tables["comments"][0]["suggestion"] = map[string]any{"kind": "replace", "accepted": true, "replace_with": ""}
		}
		emptyReplaced := strings.Replace(comment(true, ""), `"replace_with":"omega"`, `"replace_with":""`, 1)
		reopened := func(c identifierWToBCase, anchorBefore any) identifierWToBCase {
			c.B.RequestEffects.Tables["comments"] = []r4TableRow{{Key: `{"id":"c-1"}`, Columns: map[string]any{"operation": "changed",
				"before": map[string]any{"id": "c-1", "anchor": anchorBefore, "resolved": true}, "after": map[string]any{"id": "c-1", "anchor": nil, "resolved": false}}}}
			return c
		}
		hdr := wtobTestHeaders("Vary", vary)

		renameV2 := agentWrite(http.MethodPatch, "/api/v2/artifacts/{id}", "/api/v2/artifacts/d-1", "ses-a")
		renameV1 := agentWrite(http.MethodPatch, "/api/v1/artifacts/{id}", "/api/v1/artifacts/d-1", "ses-a")
		documentMembers := `"id":"d-1","issue_key":"K-1","project":"P1","session_id":null,"ref_key":"K-1/doc","slug":"doc","name":"New","kind":"doc",` +
			`"primary":false,"created_by":{"kind":"user","id":"alice"},"created_at":"2026-12-17T07:00:00Z"`
		v2Document := func(approval string, versionCount int, extra string) string {
			return `{` + documentMembers + `,"approval":` + approval + `,"latest_version":1,"latest_version_at":"2026-12-17T07:00:00Z",` +
				`"latest_version_size":28,"unsettled":null,"version_count":` + strconv.Itoa(versionCount) + extra + `,"write_recipients":` + knownEvent + `}` + "\n"
		}
		v1Document := `{` + documentMembers + `,"versions":` + versionsJSON + `,"approval":` + draftJSON + `,"write_recipients":` + knownEvent + `}` + "\n"
		renamed := func(r wtobTestRequest, body string, tables map[string][]map[string]any) identifierWToBCase {
			return wtobTestAfter(t, wtobTestCase(r, scopeRefusal(403), writeEvent(wtobTestAnswer(1, 200, body, hdr)), identifierWToBFixture{}), tables)
		}
		reviewed := func(tables map[string][]map[string]any) {
			tables["artifact_reviews"] = []map[string]any{{"id": "r-1", "artifact_id": "d-1", "version": 1, "state": "approved", "kind": nil, "carries_version": nil,
				"actor": map[string]any{"kind": "user", "id": "bob"}, "reason": nil, "ask_id": nil, "created_at": "2026-12-17T07:30:00+00:00", "event_seq": 5}}
		}
		openRequest := func(tables map[string][]map[string]any) {
			tables["asks"] = []map[string]any{{"id": "a-1", "kind": "approval", "state": "open",
				"approval": map[string]any{"documents": []any{map[string]any{"artifact_id": "d-1"}}}}}
		}
		primaryDocument := func(tables map[string][]map[string]any) { tables["artifacts"][0]["is_primary"] = true }
		askThread := func(tables map[string][]map[string]any) { tables["comments"][0]["ask_id"] = "a-9" }
		approved := `{"state":"approved","latest_version":1,"version":1,"by":{"kind":"user","id":"bob"},"at":"2026-12-17T07:30:00Z","seq":5,"carries_version":null}`
		preferred := accept.with(func(r *wtobTestRequest) { r.prefer = true })
		keyedOnly := only.with(func(r *wtobTestRequest) { r.key, r.replay = "k-o", wtobReplayFresh })
		actorKind := wtobTestAnswer(1, 400, `{"code":"ACTOR_KIND","error":"`+wtobActorKindText+`"}`+"\n", wtobTestHeaders("Vary", vary))
		plainComment := func(tables map[string][]map[string]any) { tables["comments"][0]["suggestion"] = nil }
		plain := func(decided bool) string {
			return strings.Replace(comment(decided, ""), `"suggestion":{"accepted":true,"replace_with":"omega"}`, `"suggestion":null`, 1)
		}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"accept", decision(accept, comment(true, ""), hdr, commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
			{"accept-preferred", decision(preferred, comment(true, ""), hdr, commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
			{"reopen", reopened(decision(reopen, comment(false, ""), hdr, commentTables(false)), nil), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
			{"reopen-of-a-comment-with-no-suggestion", reopened(decision(reopen, plain(false), hdr, commentTables(false, plainComment)), nil), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
			{"reopen-of-a-comment-with-no-suggestion-answering-one", reopened(decision(reopen, comment(false, ""), hdr, commentTables(false, plainComment)), nil), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"accept-of-a-comment-with-no-suggestion", decision(accept, plain(true), hdr, commentTables(true, plainComment)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestNoRule},
			{"reopen-of-an-anchored-comment", reopened(decision(reopen, strings.Replace(comment(false, ""), `"anchor":null`, `"anchor":{"artifact_id":"d-1","block_id":"b-1"}`, 1), hdr, commentTables(false)), map[string]any{"artifact_id": "d-1", "block_id": "b-1"}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestNoRule},
			{"reopen-without-its-change", decision(reopen, comment(false, ""), hdr, commentTables(false)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestRefused},
			{"comment-with-mentions-and-deliveries", decision(accept, sides, hdr, commentTables(true, withSides)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestNoRule},
			{"comment-in-an-ask-thread", decision(accept, strings.Replace(comment(true, ""), `"ask_id":null`, `"ask_id":"a-9"`, 1), hdr, commentTables(true, askThread)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestNoRule},
			{"mentions-and-deliveries-no-row-holds", decision(accept, sides, hdr, commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"lost-null", decision(accept, strings.Replace(comment(true, ""), `"lost":false`, `"lost":null`, 1), hdr, commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"lost-true", decision(accept, strings.Replace(comment(true, ""), `"lost":false`, `"lost":true`, 1), hdr, commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"lost-not-a-verdict", decision(accept, strings.Replace(comment(true, ""), `"lost":false`, `"lost":"no"`, 1), hdr, commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"accepted-version-not-the-newest", decision(accept, comment(true, ""), hdr, commentTables(true, laterVersion)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestRefused},
			{"no-version-names-the-accept", decision(accept, comment(true, ""), hdr, commentTables(true, unnamedVersion)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestRefused},
			{"versions-not-in-the-snapshot", decision(accept, comment(true, ""), hdr, commentTables(true, without("artifact_versions"))), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestRefused},
			{"empty-replacement-before-a-later-version", decision(accept, emptyReplaced, hdr, commentTables(true, emptyReplacement, laterVersion)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
			{"suggestion-with-its-stored-kind", decision(accept, strings.Replace(comment(true, ""), `"suggestion":{"accepted":true,`, `"suggestion":{"accepted":true,"kind":"replace",`, 1), hdr, commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"member-not-its-row", decision(accept, strings.Replace(comment(true, ""), `"body":"b"`, `"body":"c"`, 1), hdr, commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"resolution-not-its-row", decision(accept, strings.Replace(comment(true, ""), `"2026-12-17T08:00:06.5Z"`, `"2026-12-17T08:00:06.6Z"`, 1), hdr, commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"member-outside-the-object", decision(accept, comment(true, `,"x":1`), hdr, commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"reopen-with-resolution", reopened(decision(reopen, strings.Replace(comment(true, ""), `,"lost":false`, "", 1), hdr, commentTables(true)), nil), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"recipient-item", decision(accept, strings.Replace(comment(true, ""), knownEvent, `{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[7]}`, 1), hdr, commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"challenge-on-b", decision(accept, comment(true, ""), wtobTestHeaders("Vary", vary, "Www-Authenticate", []string{wtobTestScopeChallenge}), commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"comments-not-in-the-snapshot", decision(accept, comment(true, ""), hdr, commentTables(true, without("comments"))), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestRefused},
			{"deliveries-not-in-the-snapshot", decision(accept, comment(true, ""), hdr, commentTables(true, without("comment_deliveries"))), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestRefused},
			{"reply-to-a-block", decision(accept, comment(true, ""), hdr, commentTables(true, replyToBlock)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestNoRule},
			{"rename", renamed(renameV2, v2Document(draftJSON, 1, ""), documentTables(documentRow("New"))), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
			{"rename-version-count", renamed(renameV2, v2Document(draftJSON, 2, ""), documentTables(documentRow("New"))), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"rename-v2-with-versions", renamed(renameV2, v2Document(draftJSON, 1, `,"versions":`+versionsJSON), documentTables(documentRow("New"))), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"rename-v1", renamed(renameV1, v1Document, documentTables(documentRow("New"))), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
			{"rename-v1-without-versions", renamed(renameV1, strings.Replace(v1Document, `"versions":`+versionsJSON+`,`, "", 1), documentTables(documentRow("New"))), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"rename-name-not-its-row", renamed(renameV2, v2Document(draftJSON, 1, ""), documentTables(documentRow("Old"))), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"rename-reviewed", renamed(renameV2, v2Document(approved, 1, ""), documentTables(documentRow("New"), reviewed)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestNoRule},
			{"rename-open-approval-request", renamed(renameV2, v2Document(draftJSON, 1, ""), documentTables(documentRow("New"), openRequest)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestNoRule},
			{"rename-of-a-primary-document", renamed(renameV2, strings.Replace(v2Document(draftJSON, 1, ""), `"primary":false`, `"primary":true`, 1), documentTables(documentRow("New"), primaryDocument)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestNoRule},
			{"rename-artifacts-not-in-the-snapshot", renamed(renameV2, v2Document(draftJSON, 1, ""), documentTables(documentRow("New"), without("artifacts"))), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestRefused},
			{"only-form", wtobTestCase(only, scopeRefusal(403), actorKind, identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
			{"actor-kind-on-a-session-actor", wtobTestCase(accept, scopeRefusal(403), actorKind, identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestNoRule},
			{"keyed-only-form", wtobTestCase(keyedOnly, scopeRefusal(403), wtobTestAnswer(1, 400, `{"code":"ACTOR_KIND","error":"`+wtobActorKindText+`"}`+"\n", wtobTestHeaders("Vary", merged)), identifierWToBFixture{}), wtobShapeGap, wtobWB11aAnswer, wtobTestNoRule},
		})
		t.Run("state-route", func(t *testing.T) {
			stateWrite := func(state, actor string) wtobTestRequest {
				return agentWrite(http.MethodPut, "/api/v2/comments/{id}/state", "/api/v2/comments/c-1/state", actor).with(func(r *wtobTestRequest) {
					r.body = `{"actor":{"kind":"session","id":` + strconv.Quote(actor) + `},"state":"` + state + `"}`
				})
			}
			stateRefusal := func(body string) identifierObservedAnswer {
				return wtobTestAnswer(0, 403, body, wtobTestHeaders("Vary", vary, "Www-Authenticate", []string{wtobTestScopeChallenge}))
			}
			refusalOf := func(text string) string { return `{"code":"OAUTH_SCOPE_REQUIRED","error":"` + text + `"}` + "\n" }
			stateDecision := func(state, wBody, bBody string, tables map[string][]map[string]any) identifierWToBCase {
				return wtobTestAfter(t, wtobTestCase(stateWrite(state, "ses-a"), stateRefusal(wBody), writeEvent(wtobTestAnswer(1, 200, bBody, hdr)), identifierWToBFixture{}), tables)
			}
			opened := func(wBody string) identifierWToBCase {
				return reopened(stateDecision("open", wBody, plain(false), commentTables(false, plainComment)), nil)
			}
			rejected := strings.Replace(comment(true, ""), `,"lost":false`, "", 1)
			wtobTestRunAnswers(t, []wtobTestAnswerCase{
				{"accepted", stateDecision("accepted", refusalOf(identifierWToBStateScopeText("accepted")), comment(true, ""), commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
				{"open", opened(refusalOf(identifierWToBStateScopeText("open"))), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
				{"rejected", stateDecision("rejected", refusalOf(identifierWToBStateScopeText("rejected")), rejected, commentTables(true)), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
				{"rejected-only-form", wtobTestCase(stateWrite("rejected", "\r"), stateRefusal(refusalOf(identifierWToBStateScopeText("rejected"))), actorKind, identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
				{"open-under-the-route-wide-text", opened(refusalOf(wtobScopeText)), wtobShapeNone, wtobWB11aAnswer, wtobTestNoRule},
				{"open-under-another-state-s-text", opened(refusalOf(identifierWToBStateScopeText("accepted"))), wtobShapeNone, wtobWB11aAnswer, wtobTestNoRule},
				{"open-refusal-with-a-member-more", opened(`{"code":"OAUTH_SCOPE_REQUIRED","error":"` + identifierWToBStateScopeText("open") + `","hint":"h"}` + "\n"), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			})
			for _, state := range []string{"accepted", "open", "rejected", "resolved", "closed"} {
				c := wtobTestCase(stateWrite(state, "ses-a"), stateRefusal(refusalOf(identifierWToBStateScopeText(state))), wtobTestAnswer(1, 200, "{}\n", nil), identifierWToBFixture{})
				text, named := wtobWB11aRefusalText(&c)
				if want := state == "accepted" || state == "open" || state == "rejected"; named != want || text != identifierWToBStateScopeText(state) {
					t.Errorf("state %q: W's text %q, named %v; want the state's text, named %v", state, text, named, want)
				}
			}
		})
		t.Run("caller-states", func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				cred   identifierCredentialKind
				body   string
				caller bool
				err    bool
			}{
				{"shared-agent-session", credSharedAgent, `{"actor":{"kind":"session","id":"ses-a"}}`, true, false},
				{"personal-read-session", credPersonalRead, `{"actor":{"kind":"session","id":"ses-a"}}`, true, false},
				{"shared-agent-no-actor", credSharedAgent, `{}`, false, false},
				{"broker-token", credBrokerPerson, `{"actor":{"kind":"session","id":"ses-a"}}`, false, false},
				{"person-cookie", credPersonCookie, `{"actor":{"kind":"session","id":"ses-a"}}`, false, false},
				{"no-credential", "", `{"actor":{"kind":"session","id":"ses-a"}}`, false, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					r := accept.with(func(r *wtobTestRequest) { r.cred, r.body = tc.cred, tc.body })
					c := wtobTestCase(r, scopeRefusal(403), wtobTestAnswer(1, 200, "{}\n", nil), identifierWToBFixture{})
					caller, err := wtobDecisionCaller(&c)
					if caller != tc.caller || (err != nil) != tc.err {
						t.Fatalf("caller = %v, err = %v; want caller %v, error %v", caller, err, tc.caller, tc.err)
					}
				})
			}
		})
	})

	t.Run("WB-12a", func(t *testing.T) {
		removal := func(version string) wtobTestRequest {
			return wtobTestUnkeyed(http.MethodDelete, "/api/"+version+"/issues/{key}/subscribers/{session_id}", "/api/"+version+"/issues/K-1/subscribers/ses-b").with(func(r *wtobTestRequest) {
				r.cred, r.proved, r.body = credBrokerPerson, "ses-a", `{"actor":{"kind":"session","id":"ses-b"}}`
			})
		}
		wRemoval := func(calls ...map[string]any) identifierObservedAnswer {
			w := wtobTestAnswer(0, 204, "", wtobTestHeaders("Vary", vary))
			w.RequestEffects = wtobTestDelta(0, map[string][]r4TableRow{
				"events": {wtobTestEvent(11, "subscription.remove_requested", nil), wtobTestEvent(12, "subscription.removed", nil)},
				"issues": {{Key: "key=K-1", Columns: map[string]any{"operation": "changed", "after": map[string]any{"key": "K-1", "last_seq": json.Number("9")}}}},
			}, map[string][]map[string]any{
				"nats":     {wtobTestPublish("notifications.dispatch.issue.K-1.subscription.removed", 12), wtobTestPublish("notifications.agent.ses-b", 12)},
				"listener": calls,
			})
			return w
		}
		listenerCalls := []map[string]any{wtobTestCall(http.MethodGet, "/v1/interests/ses-b", 200), wtobTestCall(http.MethodPost, "/v1/interests/unsubscribe", 200)}
		bRefusal := func(body string) identifierObservedAnswer {
			b := wtobTestAnswer(1, 403, body, wtobTestHeaders("Vary", vary))
			b.RequestEffects = wtobTestDelta(1, nil, nil)
			return b
		}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"actor-session-mismatch", wtobTestCase(removal("v1"), wRemoval(listenerCalls...), bRefusal(wtobActorMismatchBody), identifierWToBFixture{}), wtobShapeRefusal, wtobWB12aAnswer, wtobTestPasses},
			{"other-text", wtobTestCase(removal("v1"), wRemoval(listenerCalls...), bRefusal(`{"code":"ACTOR_SESSION_MISMATCH","error":"no"}`+"\n"), identifierWToBFixture{}), wtobShapeRefusal, wtobWB12aAnswer, wtobTestFails},
			{"no-unsubscribe-on-w", wtobTestCase(removal("v1"), wRemoval(listenerCalls[0]), bRefusal(wtobActorMismatchBody), identifierWToBFixture{}), wtobShapeRefusal, wtobWB12aAnswer, wtobTestRefused},
			{"repeat", wtobTestCase(removal("v2").with(func(r *wtobTestRequest) { r.key, r.replay = "k-r", wtobReplayBCreated }), wRemoval(listenerCalls...), bRefusal(wtobActorMismatchBody), identifierWToBFixture{}), wtobShapeRefusal, wtobWB12aAnswer, wtobTestNoRule},
		})
		t.Run("take-outs", func(t *testing.T) {
			rules := wtobTestBuild(t, wtobTestCase(removal("v1"), wRemoval(listenerCalls...), bRefusal(wtobActorMismatchBody), identifierWToBFixture{}), wtobShapeRefusal, wtobWB12aAnswer)
			if calls, requests := wtobTestTakenCalls(rules, 0, "listener"); !slices.Equal(calls, []int{0, 1}) || requests != 2 {
				t.Fatalf("W's interests read and unsubscribe leave W, listener_requests by 2: %v %d", calls, requests)
			}
			var events, issues, publishes []string
			for _, takeOut := range rules.TakeOuts {
				if takeOut.Side != 0 {
					t.Fatalf("B makes none of W's effects, so nothing leaves B: %+v", takeOut)
				}
				switch {
				case takeOut.Table == "events":
					events = append(events, takeOut.Rows...)
				case takeOut.Table == "issues":
					issues = append(issues, takeOut.Rows...)
				case takeOut.Log == "nats":
					for _, i := range takeOut.Calls {
						publishes = append(publishes, strconv.Itoa(i))
					}
					if takeOut.Probes["nats_stream_head"] != 2 {
						t.Fatalf("W's stream holds the removal's two publishes: %+v", takeOut.Probes)
					}
				}
			}
			if !slices.Equal(events, []string{"id=11", "id=12"}) || !slices.Equal(issues, []string{"key=K-1"}) || !slices.Equal(publishes, []string{"0", "1"}) {
				t.Fatalf("W's removal events %v, issues rows %v, publishes %v", events, issues, publishes)
			}
		})
		t.Run("stored-refusal", func(t *testing.T) {
			keyed := removal("v2").with(func(r *wtobTestRequest) { r.key, r.replay = "k-r", wtobReplayFresh })
			at := r4TableLocation("request_keys", "login=alice,idempotency_key=k-r", "after").canonicalPath()
			wRow := map[string]any{"status": json.Number("204"), "response": identifierEffectPayload(nil), "committed_at": "2026-12-17T08:00:01Z", "headers": map[string]any{}}
			bRow := func(committed any) map[string]any {
				return map[string]any{"status": json.Number("403"), "response": identifierEffectPayload([]byte(wtobActorMismatchBody)), "committed_at": committed,
					"headers": map[string]any{"Content-Type": wtobTestLines("application/json")}}
			}
			for _, tc := range []struct {
				name string
				b    map[string]any
				pass bool
			}{
				{"kept-refusal", bRow(nil), true},
				{"committed-on-b", bRow("2026-12-17T08:00:06Z"), false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					w := wRemoval(listenerCalls...)
					w.RequestEffects.Tables["request_keys"] = []r4TableRow{wtobTestKeyRow("k-r", wRow)}
					b := bRefusal(wtobActorMismatchBody)
					b.RequestEffects.Tables["request_keys"] = []r4TableRow{wtobTestKeyRow("k-r", tc.b)}
					rules := wtobTestBuild(t, wtobTestCase(keyed, w, b, identifierWToBFixture{}), wtobShapeRefusal, wtobWB12aAnswer)
					left := w.RequestEffects.Tables["request_keys"][0].Columns["after"]
					right := b.RequestEffects.Tables["request_keys"][0].Columns["after"]
					equal, err := wtobTestApplyPaths(t, rules, at, left, right)
					if (err == nil && equal) != tc.pass {
						t.Fatalf("stored row equal=%v err=%v, want pass %v", equal, err, tc.pass)
					}
				})
			}
		})
	})

	t.Run("WB-12b", func(t *testing.T) {
		own := func(path string) wtobTestRequest {
			return agentWrite(http.MethodDelete, "/api/v1/artifacts/{id}/subscribers/{session_id}", path, "ses-a")
		}
		removed := wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer))
		notSubscribed := func(lines []string) identifierObservedAnswer {
			return wtobTestAnswer(1, 404, `{"code":"SUBSCRIBER_NOT_FOUND","error":"`+wtobNotSubscribedText+`"}`+"\n", wtobTestHeaders("Vary", lines))
		}
		crForm := own("/api/v1/artifacts/d-1/subscribers/ses-a%0D")
		keyedCR := crForm.with(func(r *wtobTestRequest) { r.key, r.replay = "k-n", wtobReplayFresh })
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"own-removal", wtobTestCase(own("/api/v1/artifacts/d-1/subscribers/ses-a"), scopeRefusal(403), removed, identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB12bAnswer, wtobTestPasses},
			{"another-sessions-removal", wtobTestCase(own("/api/v1/artifacts/d-1/subscribers/ses-b"), scopeRefusal(403), removed, identifierWToBFixture{}), wtobShapeGap, wtobWB12bAnswer, wtobTestNoRule},
			{"not-subscribed", wtobTestCase(crForm, scopeRefusal(403), notSubscribed(vary), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB12bAnswer, wtobTestPasses},
			{"not-subscribed-preferred", wtobTestCase(crForm.with(func(r *wtobTestRequest) { r.prefer = true }), scopeRefusal(403), notSubscribed(vary), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB12bAnswer, wtobTestPasses},
			{"keyed-not-subscribed", wtobTestCase(keyedCR, scopeRefusal(403), notSubscribed(merged), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB12bAnswer, wtobTestPasses},
			{"keyed-not-subscribed-with-wb2s-line", wtobTestCase(keyedCR, scopeRefusal(403), notSubscribed(mergedPrefer), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB12bAnswer, wtobTestFails},
			{"actor-kind", wtobTestCase(agentWrite(http.MethodDelete, "/api/v1/artifacts/{id}/subscribers/{session_id}", "/api/v1/artifacts/d-1/subscribers/ses-a", "\r"), scopeRefusal(403), wtobTestAnswer(1, 400, `{"code":"ACTOR_KIND","error":"`+wtobActorKindText+`"}`+"\n", wtobTestHeaders("Vary", vary)), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB12bAnswer, wtobTestPasses},
			{"challenge-on-b", wtobTestCase(own("/api/v1/artifacts/d-1/subscribers/ses-a"), scopeRefusal(403), wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer, "Www-Authenticate", []string{wtobTestScopeChallenge})), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB12bAnswer, wtobTestFails},
			{"preferred-removal", wtobTestCase(own("/api/v1/artifacts/d-1/subscribers/ses-a").with(func(r *wtobTestRequest) { r.prefer = true }), scopeRefusal(403),
				wtobTestAnswer(1, 200, `{"value":null,"write_recipients":`+wtobTestKnownEmpty+`}`+"\n", wtobTestHeaders("Vary", mergedPrefer, "Preference-Applied", preferApplied)), identifierWToBFixture{}), wtobShapeGap, wtobWB12bAnswer, wtobTestNoRule},
		})
	})

	t.Run("WB-12c", func(t *testing.T) {
		other := agentWrite(http.MethodDelete, "/api/v1/issues/{key}/subscribers/{session_id}", "/api/v1/issues/K-1/subscribers/ses-b", "ses-a")
		refusal := func(text string) identifierObservedAnswer {
			return wtobTestAnswer(1, 403, `{"code":"OAUTH_SCOPE_REQUIRED","error":"`+text+`"}`+"\n", wtobTestHeaders("Vary", vary, "Www-Authenticate", []string{wtobTestScopeChallenge}))
		}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"own-subscription-text", wtobTestCase(other, scopeRefusal(403), refusal("a session may remove only its own subscription; removing session ses-b's needs the person scope"), identifierWToBFixture{}), wtobShapeRefusal, wtobWB12cAnswer, wtobTestPasses},
			{"another-sessions-id", wtobTestCase(other, scopeRefusal(403), refusal("a session may remove only its own subscription; removing session ses-c's needs the person scope"), identifierWToBFixture{}), wtobShapeRefusal, wtobWB12cAnswer, wtobTestFails},
			{"another-text", wtobTestCase(other, scopeRefusal(403), refusal("removal refused"), identifierWToBFixture{}), wtobShapeRefusal, wtobWB12cAnswer, wtobTestFails},
		})
	})

	t.Run("WB-14a", func(t *testing.T) {
		restore := agentWrite(http.MethodPost, "/api/v1/artifacts/{id}/restores", "/api/v1/artifacts/d-1/restores", "ses-a")
		wNoRoute := wtobTestAnswer(0, 404, `{"code":"NOT_FOUND","error":"no route for POST /api/v1/artifacts/d-1/restores","hint":"GET /api/v1 lists every route"}`+"\n",
			wtobTestHeaders("Link", []string{`</api/v2>; rel="successor-version"`}))
		link := []string{`</api/v2/artifacts/d-1/restores>; rel="successor-version"`}
		document := func(id, extra string) string {
			return `{"approval":` + draftJSON + `,"kind":"doc","name":"Doc","primary":false,"project":"P1",` +
				`"ref_key":"K-1/doc","session_id":null,"slug":"doc","versions":` + versionsJSON + `,"created_by":{"kind":"user","id":"alice"},` +
				`"created_at":"2026-12-17T07:00:00Z","id":"` + id + `","issue_key":"K-1"` + extra + `,"write_recipients":` + knownEvent + `}` + "\n"
		}
		liveMark := func(tables map[string][]map[string]any) {
			tables["artifact_deletions"] = []map[string]any{{"artifact_id": "d-1", "deleted_at": nil, "deleted_by": nil}}
		}
		restored := func(r wtobTestRequest, body string, lines []string, edits ...func(map[string][]map[string]any)) identifierWToBCase {
			b := writeEvent(wtobTestAnswer(1, 200, body, wtobTestHeaders("Vary", lines, "Link", link)))
			return wtobTestAfter(t, wtobTestCase(r, wNoRoute, b, identifierWToBFixture{}), documentTables(documentRow("Doc"), append([]func(map[string][]map[string]any){liveMark}, edits...)...))
		}
		roleDocument := func(tables map[string][]map[string]any) { tables["artifacts"][0]["role"] = "spec" }
		stillDeleted := func(tables map[string][]map[string]any) {
			tables["artifact_deletions"][0]["deleted_at"], tables["artifact_deletions"][0]["deleted_by"] = "2026-12-17T07:10:00+00:00", map[string]any{"kind": "user", "id": "alice"}
		}
		keyed := restore.with(func(r *wtobTestRequest) { r.key, r.replay = "k-r", wtobReplayFresh })
		personToken := wtobTestUnkeyed(http.MethodPost, "/api/v1/artifacts/{id}/restores", "/api/v1/artifacts/d-1/restores").with(func(r *wtobTestRequest) {
			r.cred, r.body = credPersonalPerson, `{}`
		})
		personTokenNamingAWriter := personToken.with(func(r *wtobTestRequest) { r.body = `{"actor":{"kind":"session","id":"ses-a"}}` })
		only := agentWrite(http.MethodPost, "/api/v1/artifacts/{id}/restores", "/api/v1/artifacts/d-1/restores", "\r")
		actorKind := func(lines []string) identifierObservedAnswer {
			return wtobTestAnswer(1, 400, `{"code":"ACTOR_KIND","error":"`+wtobActorKindText+`"}`+"\n", wtobTestHeaders("Vary", lines, "Link", link))
		}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"restore", restored(restore, document("d-1", ""), vary), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestPasses},
			{"restore-preferred", restored(restore.with(func(r *wtobTestRequest) { r.prefer = true }), document("d-1", ""), vary), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestPasses},
			{"keyed-restore", restored(keyed, document("d-1", ""), merged), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestPasses},
			{"person-token", restored(personToken, document("d-1", ""), vary), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestPasses},
			{"member-outside-the-set", restored(restore, document("d-1", `,"role":"spec"`), vary), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestFails},
			{"another-document", restored(restore, document("d-2", ""), vary), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestFails},
			{"versions-not-its-rows", restored(restore, strings.Replace(document("d-1", ""), `"size":28`, `"size":27`, 1), vary), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestFails},
			{"approval-not-its-rows", restored(restore, strings.Replace(document("d-1", ""), `"state":"draft"`, `"state":"approved"`, 1), vary), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestFails},
			{"unkeyed-merged-vary", restored(restore, document("d-1", ""), merged), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestFails},
			{"role-document", restored(restore, document("d-1", `,"role":"spec"`), vary, roleDocument), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestNoRule},
			{"person-token-naming-a-writer", restored(personTokenNamingAWriter, document("d-1", ""), vary), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestNoRule},
			{"still-deleted", restored(restore, document("d-1", ""), vary, stillDeleted), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestNoRule},
			{"artifacts-not-in-the-snapshot", restored(restore, document("d-1", ""), vary, without("artifacts")), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestRefused},
			{"versions-not-in-the-snapshot", restored(restore, document("d-1", ""), vary, without("artifact_versions")), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestRefused},
			{"only-form", wtobTestCase(only, wNoRoute, actorKind(vary), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestPasses},
			{"keyed-only-form", wtobTestCase(only.with(func(r *wtobTestRequest) { r.key, r.replay = "k-o", wtobReplayFresh }), wNoRoute, actorKind(merged), identifierWToBFixture{}), wtobShapeGap, wtobWB14aAnswer, wtobTestNoRule},
		})
		t.Run("refused-restore", func(t *testing.T) {
			// B's restore since a1356b078d (#9655), as the pairing census's r01-post-3 shard recorded
			// refusal-build's r01-post-api-v2-artifacts-id-restores-actor-id: 409 RESTORE_NOT_AVAILABLE
			// naming the document's slug and name, with no row, event or call of its own.
			refusalBody := func(code, slug, name string) string {
				return `{"code":"` + code + `","error":"artifact ` + slug + ` (` + name + `) is not restored: this Dispatch does not restore documents yet"}` + "\n"
			}
			refused := func(r wtobTestRequest, status int, body string, lines []string, tables map[string][]r4TableRow, calls map[string][]map[string]any) identifierWToBCase {
				b := wtobTestAnswer(1, status, body, wtobTestHeaders("Vary", lines, "Link", link))
				b.RequestEffects = wtobTestDelta(1, tables, calls)
				return wtobTestAfter(t, wtobTestCase(r, wNoRoute, b, identifierWToBFixture{}), documentTables(documentRow("Doc")))
			}
			recorded := refused(restore, http.StatusConflict, refusalBody("RESTORE_NOT_AVAILABLE", "doc", "Doc"), vary, nil, nil)
			event := map[string][]r4TableRow{"events": {wtobTestEvent(7, "artifact.restored", nil, wtobTestSubjectKey)}}
			wtobTestRunAnswers(t, []wtobTestAnswerCase{
				{"the-recorded-refusal", recorded, wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestPasses},
				{"another-code", refused(restore, http.StatusConflict, refusalBody("RESTORE_FAILED", "doc", "Doc"), vary, nil, nil), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestFails},
				{"another-document's-slug-and-name", refused(restore, http.StatusConflict, refusalBody("RESTORE_NOT_AVAILABLE", "other", "Other"), vary, nil, nil), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestFails},
				{"another-status", refused(restore, http.StatusGone, refusalBody("RESTORE_NOT_AVAILABLE", "doc", "Doc"), vary, nil, nil), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestNoRule},
				{"an-event", refused(restore, http.StatusConflict, refusalBody("RESTORE_NOT_AVAILABLE", "doc", "Doc"), vary, event, nil), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestRefused},
				{"a-call", refused(restore, http.StatusConflict, refusalBody("RESTORE_NOT_AVAILABLE", "doc", "Doc"), vary, nil,
					map[string][]map[string]any{"listener": {wtobTestRead(wtobTestSubjectKey)}}), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestRefused},
			})
			keyRow := map[string][]r4TableRow{"request_keys": {wtobTestKeyRow("k-r", map[string]any{"status": json.Number("409")})}}
			keyedCase := refused(keyed, http.StatusConflict, refusalBody("RESTORE_NOT_AVAILABLE", "doc", "Doc"), merged, keyRow, nil)
			wtobTestClassify(t, &keyedCase, wtobShapeRefusedWrite)
			var rules identifierWToBRules
			if err := wtobWB14aAnswer(&keyedCase, &rules); err != nil || len(rules.Answer) != 1 {
				t.Errorf("a keyed refusal whose only row is the keyed layer's copy under its own key must get WB-14a's rule: err=%v rules=%d", err, len(rules.Answer))
			}
			otherKey := refused(keyed, http.StatusConflict, refusalBody("RESTORE_NOT_AVAILABLE", "doc", "Doc"), merged,
				map[string][]r4TableRow{"request_keys": {wtobTestKeyRow("k-other", map[string]any{"status": json.Number("409")})}}, nil)
			wtobTestClassify(t, &otherKey, wtobShapeRefusedWrite)
			if err := wtobWB14aAnswer(&otherKey, &identifierWToBRules{}); err == nil || !strings.Contains(err.Error(), "changed request_keys row") {
				t.Errorf("a key row under another key must fail naming it, got %v", err)
			}
			// WB-11b's own rule judges the keyed layer's row: it must hold the 409 B sent and be the
			// only row under the request's key (wtobFxRefusedWrite.requestKey).
			storedRow := func(login, body string) r4TableRow {
				row := wtobTestKeyRow("k-r", map[string]any{"status": json.Number("409"), "response": map[string]any{"raw": []byte(body)}})
				row.Key = "login=" + login + ",idempotency_key=k-r"
				return row
			}
			requestKey := func(rows ...r4TableRow) error {
				c := refused(keyed, http.StatusConflict, refusalBody("RESTORE_NOT_AVAILABLE", "doc", "Doc"), merged, map[string][]r4TableRow{"request_keys": rows}, nil)
				c.W.RequestEffects = wtobTestDelta(0, nil, nil)
				wtobTestClassify(t, &c, wtobShapeRefusedWrite)
				walk, err := wtobFxRefusedWriteOf(&c)
				if err != nil || walk == nil {
					return fmt.Errorf("WB-11b holds no walk of the keyed refusal: %v", err)
				}
				walk.out = &identifierWToBRules{}
				return walk.requestKey()
			}
			if err := requestKey(storedRow("alice", refusalBody("RESTORE_NOT_AVAILABLE", "other", "Other"))); err == nil || !strings.Contains(err.Error(), "B's stored response is not its answer's body") {
				t.Errorf("a stored answer that differs from the 409 B sent must fail naming it, got %v", err)
			}
			sent := refusalBody("RESTORE_NOT_AVAILABLE", "doc", "Doc")
			if err := requestKey(storedRow("alice", sent), storedRow("bob", sent)); err == nil || !strings.Contains(err.Error(), "B stored 2 request_keys rows") {
				t.Errorf("a second row under the request's key must fail naming it, got %v", err)
			}
			wtobFxExpect(t, "the same rules in B-to-H", false, wtobFxAnswers(compareBToH, recorded, wtobWB14aAnswer))
			wtobFxExpect(t, "no rule", false, wtobFxAnswers(compareWToB, recorded))
		})
		t.Run("caller-states", func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				cred   identifierCredentialKind
				body   string
				caller bool
				err    bool
			}{
				{"shared-agent-session", credSharedAgent, `{"actor":{"kind":"session","id":"ses-a"}}`, true, false},
				{"personal-read-session", credPersonalRead, `{"actor":{"kind":"session","id":"ses-a"}}`, true, false},
				{"shared-agent-no-actor", credSharedAgent, `{}`, false, false},
				{"person-token-no-writer", credPersonalPerson, `{}`, true, false},
				{"person-token-naming-a-writer", credPersonalPerson, `{"actor":{"kind":"session","id":"ses-a"}}`, false, false},
				{"broker-token", credBrokerPerson, `{"actor":{"kind":"session","id":"ses-a"}}`, false, false},
				{"no-credential", "", `{"actor":{"kind":"session","id":"ses-a"}}`, false, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					r := restore.with(func(r *wtobTestRequest) { r.cred, r.body = tc.cred, tc.body })
					c := wtobTestCase(r, wNoRoute, wtobTestAnswer(1, 200, "{}\n", nil), identifierWToBFixture{})
					caller, err := wtobRestoreCaller(&c)
					if caller != tc.caller || (err != nil) != tc.err {
						t.Fatalf("caller = %v, err = %v; want caller %v, error %v", caller, err, tc.caller, tc.err)
					}
				})
			}
		})
	})

	t.Run("WB-14b", func(t *testing.T) {
		deletion := agentWrite(http.MethodDelete, "/api/v1/artifacts/{id}", "/api/v1/artifacts/d-1", "ses-a")
		only := agentWrite(http.MethodDelete, "/api/v1/artifacts/{id}", "/api/v1/artifacts/d-1", "\r")
		deleted := wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer))
		actorKind := func(lines []string) identifierObservedAnswer {
			return wtobTestAnswer(1, 400, `{"code":"ACTOR_KIND","error":"`+wtobActorKindText+`"}`+"\n", wtobTestHeaders("Vary", lines))
		}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"delete", wtobTestCase(deletion, scopeRefusal(403), deleted, identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB14bAnswer, wtobTestPasses},
			{"keyed-delete", wtobTestCase(deletion.with(func(r *wtobTestRequest) { r.key, r.replay = "k-d", wtobReplayFresh }), scopeRefusal(403), deleted, identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB14bAnswer, wtobTestNoRule},
			{"keyed-delete-merged-vary", wtobTestCase(deletion.with(func(r *wtobTestRequest) { r.key, r.replay = "k-d", wtobReplayFresh }), scopeRefusal(403),
				wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", merged, "Idempotency-Key", []string{"k-d"})), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB14bAnswer, wtobTestNoRule},
			{"delete-with-a-body", wtobTestCase(deletion, scopeRefusal(403), wtobTestAnswer(1, 204, `{}`, wtobTestHeaders("Vary", mergedPrefer, "Content-Type", nil, "Content-Length", nil)), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB14bAnswer, wtobTestFails},
			{"challenge-on-b", wtobTestCase(deletion, scopeRefusal(403), wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer, "Www-Authenticate", []string{wtobTestScopeChallenge})), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB14bAnswer, wtobTestFails},
			{"only-form", wtobTestCase(only, scopeRefusal(403), actorKind(vary), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB14bAnswer, wtobTestPasses},
			{"only-form-preferred", wtobTestCase(only.with(func(r *wtobTestRequest) { r.prefer = true }), scopeRefusal(403), actorKind(vary), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB14bAnswer, wtobTestPasses},
			{"keyed-only-form", wtobTestCase(only.with(func(r *wtobTestRequest) { r.key, r.replay = "k-o", wtobReplayFresh }), scopeRefusal(403), actorKind(merged), identifierWToBFixture{}), wtobShapeGap, wtobWB14bAnswer, wtobTestNoRule},
			{"preferred-delete", wtobTestCase(deletion.with(func(r *wtobTestRequest) { r.prefer = true }), scopeRefusal(403),
				wtobTestAnswer(1, 200, `{"value":null,"write_recipients":`+wtobTestKnownEmpty+`}`+"\n", wtobTestHeaders("Vary", mergedPrefer, "Preference-Applied", preferApplied)), identifierWToBFixture{}), wtobShapeGap, wtobWB14bAnswer, wtobTestNoRule},
		})
	})

	t.Run("legacy-boundary", func(t *testing.T) {
		every := wtobTestBuilders(wtobTestAllAnswerBuilders...)
		legacy := patchIssue.with(func(r *wtobTestRequest) { r.replay = wtobReplayWCreated })
		refusal := `{"code":"CONFLICT","error":"taken"}` + "\n"
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"kept-object", wtobTestCase(legacy, wtobTestAnswer(0, 200, `{"key":"K-1"}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)),
				wtobTestAnswer(1, 200, `{"key":"K-1","write_recipients":`+wtobTestKnownEmpty+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeObject, every, wtobTestNoRule},
			{"kept-object-preferred", wtobTestCase(legacy.with(func(r *wtobTestRequest) { r.prefer = true }), wtobTestAnswer(0, 200, `{"key":"K-1"}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed, "Vary", vary)),
				wtobTestAnswer(1, 200, `{"key":"K-1"}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed, "Vary", merged)), identifierWToBFixture{}), wtobShapeObject, every, wtobTestNoRule},
			{"kept-refusal", wtobTestCase(legacy, wtobTestAnswer(0, 409, refusal, wtobTestHeaders("Idempotency-Replayed", replayed, "Vary", vary)),
				wtobTestAnswer(1, 409, refusal, wtobTestHeaders("Idempotency-Replayed", replayed, "Vary", merged)), identifierWToBFixture{}), wtobShapeRefusal, every, wtobTestNoRule},
		})
	})
}

// wtobTestAcceptReplay is a v1 delivery accept's request, under its key, and W's and B's answers to
// a repeat of that key, each build answering from the row it stored for the accept: W's object, and
// B's with write_recipients refreshed from event, the one event its accept appended, both marked
// replayed and each with the Vary its build writes, in windows that append nothing.
func wtobTestAcceptReplay(event int64) (wtobTestRequest, identifierObservedAnswer, identifierObservedAnswer) {
	r := wtobTestKeyed(http.MethodPost, "/api/v1/messages/{id}/deliveries/{attempt}/accept", "/api/v1/messages/m-1/deliveries/1/accept", "ar1-ac-accept-v1-1-first")
	r.cred, r.body = credSharedAgent, `{"actor":{"kind":"session","id":"ac-owner"}}`
	accepted := `{"message_id":"m-1","attempt":1,"delivery":"aside","session_id":"ac-owner","state":"sent","accepted_as":"user_turn","body":"A direct message its session accepts as its turn."`
	w := wtobTestAnswer(0, http.StatusOK, accepted+"}\n", wtobTestHeaders("Vary", wtobVaryLines, "Idempotency-Replayed", wtobReplayedLine))
	b := wtobTestAnswer(1, http.StatusOK, accepted+fmt.Sprintf(`,"write_recipients":{"known":true,"items":[],"event_ids":[%d]}}`, event)+"\n",
		wtobTestHeaders("Vary", wtobVaryMerged, "Idempotency-Replayed", wtobReplayedLine))
	w.RequestEffects, b.RequestEffects = wtobTestDelta(0, nil, nil), wtobTestDelta(1, nil, nil)
	return r, w, b
}

// TestIdentifierWToBSameKeyReplayIsABCreatedRepeat holds the list's reading of a step that sends
// again an earlier step's key, which each build answers from the row it stored for that step, as
// the delivery-acceptance and reply families' replays do. As a repeat of a key B created whose
// fixture recipients are the audience B's earlier write stored, B's refreshed write_recipients, the
// replay header on both builds and B's merged Vary pass (WB-5, WB-4b). The controls: read as a
// fresh write, WB-1 holds B's member to the events the repeat's own window appended, none, and
// fails it; and a fixture whose audience is not the one B refreshed fails WB-5.
func TestIdentifierWToBSameKeyReplayIsABCreatedRepeat(t *testing.T) {
	t.Parallel()
	const event = 57
	r, w, b := wtobTestAcceptReplay(event)
	audience := func(events ...int64) identifierWToBFixture {
		return identifierWToBFixture{Recipients: &expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: events}}
	}
	compare := func(replay identifierWToBReplay, fixture identifierWToBFixture) identifierComparisonResult {
		c := wtobTestCase(r.with(func(r *wtobTestRequest) { r.replay, r.origin = replay, replay }), w, b, fixture)
		c.CaseID = "delivery-acceptance-controls/accept-v1/replay"
		return compareIdentifierAnswers(c.W, c.B, identifierRefusalBuildWToBConfig(c.W, c.B, identifierRefusalBuildWToB{Mode: compareWToB, WToB: &c}))
	}
	if res := compare(wtobReplayBCreated, audience(event)); !res.Equal {
		t.Fatalf("a repeat of a key B created, under the audience its earlier write stored, must pass: %v", res.Differences)
	}
	for _, tc := range []struct {
		name    string
		replay  identifierWToBReplay
		fixture identifierWToBFixture
		want    string
	}{
		{"read-as-a-fresh-write", wtobReplayFresh, identifierWToBFixture{}, "compat rule WB-1 body unwrap failed: WB-1 positive contract at $.write_recipients: event_ids len=1 want=0"},
		{"another-audience", wtobReplayBCreated, audience(event + 1), "compat rule WB-5 body unwrap failed: WB-5 positive contract at $.write_recipients: event_ids[0]=57 want=58"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := compare(tc.replay, tc.fixture)
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, tc.want) }) {
				t.Fatalf("the control must fail with %q: %v", tc.want, res.Differences)
			}
		})
	}
}

// wtobTestCommit is a commit id of 40 hexadecimal digits that repeats digit.
func wtobTestCommit(digit string) string { return strings.Repeat(digit, 40) }

// wtobTestRun is a run's workflow rows as B's window holds them: its node (added, or changed from
// before where before is set), one value tuple of each written attribute and, for a made node, its
// part_of tuple into the issue, each the maker's at made, all in one transaction.
type wtobTestRun struct {
	kind, id, issue, made string
	maker                 map[string]any
	attrs, before         map[string]any
	written               []string
	who                   map[string]any
}

func (r wtobTestRun) tables() (map[string][]r4TableRow, map[string]map[string]map[string]string) {
	node := map[string]any{"attributes": r.attrs, "id": r.id, "kind": r.kind, "made_at": r.made, "made_by": r.maker,
		"source_event": json.Number("0"), "state": "live", "supertag": r.kind, "visibility": "project"}
	nodeKey := "kind=" + r.kind + ",id=" + r.id
	columns := map[string]any{"operation": "added", "after": node}
	if r.before != nil {
		prior := map[string]any{}
		for name, value := range node {
			prior[name] = value
		}
		prior["attributes"] = r.before
		columns = map[string]any{"operation": "changed", "after": node, "before": prior}
	}
	xmins := map[string]map[string]map[string]string{"workflow_nodes": {nodeKey: {"after": "900"}}, "workflow_tuples": {}}
	who := r.who
	if who == nil {
		who = r.maker
	}
	var tuples []r4TableRow
	add := func(kind, toKind string, to any) {
		seq := len(tuples) + 1
		key := fmt.Sprintf("seq=%d", seq)
		tuples = append(tuples, r4TableRow{Key: key, Columns: map[string]any{"operation": "added", "after": map[string]any{
			"asserted": true, "at": r.made, "from_id": r.id, "from_kind": r.kind, "kind": kind, "seq": json.Number(strconv.Itoa(seq)),
			"source_event": json.Number("0"), "to_id": wtobFxText(to), "to_kind": toKind, "who": who,
		}}})
		xmins["workflow_tuples"][key] = map[string]string{"after": "900"}
	}
	for _, name := range r.written {
		add(name, "value", r.attrs[name])
	}
	if r.before == nil {
		add("part_of", "issue", r.issue)
	}
	return map[string][]r4TableRow{"workflow_nodes": {{Key: nodeKey, Columns: columns}}, "workflow_tuples": tuples}, xmins
}

// wtobTestRunDelta is B's window holding run's rows.
func wtobTestRunDelta(run wtobTestRun) *identifierRequestEffectDelta {
	tables, xmins := run.tables()
	d := wtobTestDelta(1, tables, nil)
	d.XMins = xmins
	return d
}

// TestIdentifierWToBListV3StepWriters holds WB-30 and WB-31 to their cells. WB-30: W refuses a
// person's acceptance on the step and commit-set routes (403 STEP_WRITER naming the issue's daemon,
// 400 ACTOR_KIND, or its ACTOR_SESSION_MISMATCH text), and B either writes it, its record and its
// key row held to the run's node and tuples, which are taken out of B's window, or refuses another
// session with its own text. WB-31: W's router 404 on the attestation routes, and B's attestation,
// its daemon refusal or its ACTOR_KIND. WB-38: B's step record carries repo, pull_request and
// plan_document null, where W's carries none of them; a named plan document, one absent on B and
// one on W each fail naming WB-38. Each passing cell has controls:
// another member, fact, maker, text or caller fails, or leaves the case to no entry.
func TestIdentifierWToBListV3StepWriters(t *testing.T) {
	t.Parallel()
	const (
		key   = "K7-1"
		runID = "8c1e5f8a-1b2c-4d3e-8f40-5a6b7c8d9e0f"
		made  = "2026-12-17T08:00:06Z"
	)
	vary := []string{"Accept-Encoding", "Dispatch-Trees"}
	merged := []string{"Accept-Encoding, Dispatch-Trees"}
	refusalOf := func(code, text string) string {
		raw, err := json.Marshal(map[string]string{"code": code, "error": text})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	daemonOnly := refusalOf("STEP_WRITER", wtobDaemonOnlyText("a step record", key))
	facts := `"task":"default","step":4,"kind":"step","role":"acceptance","generation":1,"result":"passed","ended_at":"2026-01-02T03:04:05Z","repo":"acme/widgets","pull_request":12`
	stepPattern, commitsPattern := "/api/v2/issues/{key}/steps/{id}", "/api/v2/issues/{key}/steps/{id}/commit-set"
	stepPath := "/api/v2/issues/" + key + "/steps/" + runID
	acceptance := wtobTestUnkeyed(http.MethodPut, stepPattern, stepPath).with(func(r *wtobTestRequest) {
		r.cred, r.body = credPersonalPerson, `{`+facts+`,"actor":{"kind":"session","id":"ses-a"}}`
	})
	record := func(endCommit string) string {
		return `{"plan_document":null,"id":"` + runID + `","issue":"` + key + `","task":"default","step":4,"kind":"step","role":"acceptance","type":"","agent":"","session":"",` +
			`"model":"","set_model":"","answers":null,"profile":null,"generation":1,"attempt":1,"started_at":null,"ended_at":"2026-01-02T03:04:05Z",` +
			`"result":"passed","returned_to":null,"report":null,"rating":null,"rating_reason":null,"experiment":null,"variant":null,` +
			`"start_commit":null,"end_commit":` + endCommit + `,"fix_check":null,"repo":"acme/widgets","pull_request":12,"write_recipients":` + wtobTestKnownEmpty + `}` + "\n"
	}
	// planDocument is record with its plan_document, WB-38's member, written as value, or gone
	// where value is empty.
	planDocument := func(record, value string) string {
		if value == "" {
			return strings.Replace(record, `"plan_document":null,`, "", 1)
		}
		return strings.Replace(record, `"plan_document":null`, `"plan_document":`+value, 1)
	}
	const namedPlan = `{"artifact_id":"0b6f1e52-7c3a-4d8e-9f10-2a3b4c5d6e7f","version":2}`
	attrs := func() map[string]any {
		return map[string]any{"issue": key, "project": "K7", "task": "default", "step": json.Number("4"), "kind": "step", "role": "acceptance",
			"generation": json.Number("1"), "result": "passed", "ended_at": "2026-01-02T03:04:05Z", "repo": "acme/widgets", "pull_request": json.Number("12")}
	}
	person := map[string]any{"kind": "user", "id": "alice", "proven": true, "act": map[string]any{"session": "ses-a", "scopes": []any{"person"}}}
	madeRun := func() wtobTestRun {
		return wtobTestRun{kind: "step", id: runID, issue: key, made: made, maker: person, attrs: attrs(),
			written: []string{"issue", "project", "task", "step", "kind", "role", "generation", "result", "ended_at", "repo", "pull_request"}}
	}
	accepted := func(r wtobTestRequest, w identifierObservedAnswer, body string, lines []string, run wtobTestRun) identifierWToBCase {
		b := wtobTestAnswer(1, http.StatusOK, body, wtobTestHeaders("Vary", lines))
		w.RequestEffects, b.RequestEffects = wtobTestDelta(0, nil, nil), wtobTestRunDelta(run)
		return wtobTestCase(r, w, b, identifierWToBFixture{})
	}
	wRefusal := func(status int, body string) identifierObservedAnswer {
		return wtobTestAnswer(0, status, body, wtobTestHeaders("Vary", vary))
	}
	withRun := func(edit func(*wtobTestRun)) wtobTestRun {
		run := madeRun()
		edit(&run)
		return run
	}

	t.Run("WB-30", func(t *testing.T) {
		sessionParameter := wtobTestUnkeyed(http.MethodPut, stepPattern, stepPath).with(func(r *wtobTestRequest) {
			r.cred, r.query, r.body = credPersonalPerson, "session=ses-a", `{`+facts+`}`
		})
		agent := acceptance.with(func(r *wtobTestRequest) { r.cred = credSharedAgent })
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"acceptance", accepted(acceptance, wRefusal(403, daemonOnly), record("null"), vary, madeRun()), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestPasses},
			{"acceptance-w-actor-kind", accepted(sessionParameter, wRefusal(400, refusalOf("ACTOR_KIND", wtobActorKindText)), record("null"), vary, madeRun()), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestPasses},
			{"acceptance-w-mismatch", accepted(acceptance.with(func(r *wtobTestRequest) { r.cred = credBrokerPerson }), wRefusal(403, refusalOf("ACTOR_SESSION_MISMATCH", wtobWB30WMismatchText)), record("null"), vary, madeRun()), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestPasses},
			{"another-result", accepted(acceptance, wRefusal(403, daemonOnly), strings.Replace(record("null"), `"passed"`, `"failed"`, 1), vary, madeRun()), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestFails},
			{"another-run", accepted(acceptance, wRefusal(403, daemonOnly), strings.Replace(record("null"), runID, "9d2f6a9b-2c3d-4e4f-9a51-6b7c8d9e0f1a", 1), vary, madeRun()), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestFails},
			{"another-daemon-text", accepted(acceptance, wRefusal(403, refusalOf("STEP_WRITER", wtobDaemonOnlyText("a step record", "K8-1"))), record("null"), vary, madeRun()), wtobShapeNone, wtobWB30Answer, wtobTestNoRule},
			{"agent-caller", accepted(agent, wRefusal(403, daemonOnly), record("null"), vary, madeRun()), wtobShapeNone, wtobWB30Answer, wtobTestNoRule},
			{"node-with-another-fact", accepted(acceptance, wRefusal(403, daemonOnly), record("null"), vary, withRun(func(r *wtobTestRun) {
				r.attrs["rating"] = json.Number("4")
				r.written = append(r.written, "rating")
			})), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestRefused},
			{"tuple-of-another-writer", accepted(acceptance, wRefusal(403, daemonOnly), record("null"), vary, withRun(func(r *wtobTestRun) {
				r.who = map[string]any{"kind": "user", "id": "bob", "proven": true}
			})), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestRefused},
			{"fact-with-no-tuple", accepted(acceptance, wRefusal(403, daemonOnly), record("null"), vary, withRun(func(r *wtobTestRun) {
				r.written = r.written[1:]
			})), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestRefused},
			{"node-made-by-a-session", accepted(acceptance, wRefusal(403, daemonOnly), record("null"), vary, withRun(func(r *wtobTestRun) {
				r.maker = map[string]any{"kind": "session", "id": "ses-a"}
			})), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestRefused},
			{"plan-document-named", accepted(acceptance, wRefusal(403, daemonOnly), planDocument(record("null"), namedPlan), vary, madeRun()), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestFails},
			{"plan-document-absent", accepted(acceptance, wRefusal(403, daemonOnly), planDocument(record("null"), ""), vary, madeRun()), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestFails},
		})

		t.Run("plan-document-fails-by-name", func(t *testing.T) {
			for _, tc := range []struct{ name, body, want string }{
				{"named", planDocument(record("null"), namedPlan), "WB-38 permits B's step record plan_document null alone"},
				{"absent", planDocument(record("null"), ""), "WB-38 requires B's step record to carry plan_document"},
			} {
				c := accepted(acceptance, wRefusal(403, daemonOnly), tc.body, vary, madeRun())
				rules := wtobTestBuild(t, c, wtobShapeRefusedWrite, wtobWB30Answer)
				res := wtobTestCompare(c.W, c.B, rules, compareWToB)
				if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, tc.want) }) {
					t.Fatalf("%s: B's record must fail naming %q: %v", tc.name, tc.want, res.Differences)
				}
			}
		})

		t.Run("takes-out-the-run", func(t *testing.T) {
			rules := wtobTestBuild(t, accepted(acceptance, wRefusal(403, daemonOnly), record("null"), vary, madeRun()), wtobShapeRefusedWrite, wtobWB30Answer)
			tables, _ := madeRun().tables()
			var tuples []string
			for _, row := range tables["workflow_tuples"] {
				tuples = append(tuples, row.Key)
			}
			want := []identifierWToBTakeOut{
				{Entry: "WB-30", Source: "the run's node", Side: 1, Table: "workflow_nodes", Rows: []string{"kind=step,id=" + runID}},
				{Entry: "WB-30", Source: "the tuples of the write", Side: 1, Table: "workflow_tuples", Rows: tuples},
			}
			if !reflect.DeepEqual(rules.TakeOuts, want) {
				t.Fatalf("take-outs %+v, want the run's node and its %d tuples", rules.TakeOuts, len(tuples))
			}
		})

		t.Run("commits", func(t *testing.T) {
			commits := wtobTestUnkeyed(http.MethodPut, commitsPattern, stepPath+"/commit-set").with(func(r *wtobTestRequest) {
				r.cred, r.body = credPersonalPerson, `{"end_commit":"`+wtobTestCommit("e")+`","actor":{"kind":"session","id":"ses-a"}}`
			})
			changed := func(edit func(*wtobTestRun)) wtobTestRun {
				run := madeRun()
				run.before = attrs()
				run.attrs["end_commit"] = wtobTestCommit("e")
				run.written = []string{"end_commit"}
				run.maker = map[string]any{"kind": "user", "id": "alice", "proven": true}
				run.who = person
				edit(&run)
				return run
			}
			wtobTestRunAnswers(t, []wtobTestAnswerCase{
				{"end-commit", accepted(commits, wRefusal(403, daemonOnly), record(`"`+wtobTestCommit("e")+`"`), vary, changed(func(*wtobTestRun) {})), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestPasses},
				{"another-end-commit", accepted(commits, wRefusal(403, daemonOnly), record(`"`+wtobTestCommit("f")+`"`), vary, changed(func(*wtobTestRun) {})), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestFails},
				{"another-fact-changed", accepted(commits, wRefusal(403, daemonOnly), record(`"`+wtobTestCommit("e")+`"`), vary, changed(func(r *wtobTestRun) {
					r.attrs["result"] = "failed"
				})), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestRefused},
				{"a-run-another-person-made", accepted(commits, wRefusal(403, daemonOnly), record(`"`+wtobTestCommit("e")+`"`), vary, changed(func(r *wtobTestRun) {
					r.maker = map[string]any{"kind": "user", "id": "bob", "proven": true}
				})), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestRefused},
			})
		})

		t.Run("keyed", func(t *testing.T) {
			keyed := acceptance.with(func(r *wtobTestRequest) { r.key, r.replay = "k-a", wtobReplayFresh })
			c := accepted(keyed, wRefusal(403, daemonOnly), record("null"), merged, madeRun())
			c.W.Header.Set("Idempotency-Key", "k-a")
			c.B.Header.Set("Idempotency-Key", "k-a")
			wRow := map[string]any{"status": json.Number("403"), "response": identifierEffectPayload([]byte(daemonOnly)), "committed_at": nil,
				"headers": map[string]any{"Content-Type": []any{"application/json"}}}
			bRow := map[string]any{"status": json.Number("200"), "response": identifierEffectPayload(c.B.Body), "committed_at": "2026-12-17T08:00:06.5Z",
				"headers": map[string]any{"Content-Type": []any{"application/json"}, "Idempotency-Key": []any{"k-a"}, "Link": []any{wtobLinkV2ServiceDesc},
					"Vary": []any{"Accept-Encoding", "Dispatch-Trees"}, "X-Content-Type-Options": []any{"nosniff"}}}
			c.W.RequestEffects.Tables["request_keys"] = []r4TableRow{wtobTestKeyRow("k-a", wRow)}
			c.B.RequestEffects.Tables["request_keys"] = []r4TableRow{wtobTestKeyRow("k-a", bRow)}
			wtobTestRunAnswers(t, []wtobTestAnswerCase{
				{"acceptance", c, wtobShapeRefusedWrite, wtobWB30Answer, wtobTestPasses},
				{"unmerged-vary", accepted(keyed, wRefusal(403, daemonOnly), record("null"), vary, madeRun()), wtobShapeRefusedWrite, wtobWB30Answer, wtobTestFails},
			})
			rules := wtobTestBuild(t, c, wtobShapeRefusedWrite, wtobWB30Answer)
			at := r4TableLocation("request_keys", "login=alice,idempotency_key=k-a", "after").canonicalPath()
			for _, tc := range []struct {
				name  string
				right map[string]any
				pass  bool
			}{
				{"kept-answers", bRow, true},
				{"another-body-kept", wtobWithout(bRow, "response"), false},
				{"not-committed", wtobWithout(bRow, "committed_at"), false},
				{"a-header-wb4a-does-not-name", func() map[string]any {
					row := wtobWithout(bRow)
					headers := wtobWithout(bRow["headers"].(map[string]any))
					headers["Retry-After"] = []any{"1"}
					row["headers"] = headers
					return row
				}(), false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					left := wtobWithout(wRow)
					left["idempotency_key"] = "k-a"
					right := wtobWithout(tc.right)
					right["idempotency_key"] = "k-a"
					if _, has := tc.right["committed_at"]; !has {
						right["committed_at"] = nil
					}
					equal, err := wtobTestApplyPaths(t, rules, at, left, right)
					if (err == nil && equal) != tc.pass {
						t.Fatalf("key row equal=%v err=%v, want pass %v", equal, err, tc.pass)
					}
				})
			}
		})

		t.Run("another-session", func(t *testing.T) {
			broker := acceptance.with(func(r *wtobTestRequest) { r.cred, r.proved = credBrokerPerson, "ses-own" })
			brokerQuery := sessionParameter.with(func(r *wtobTestRequest) { r.cred, r.proved = credBrokerPerson, "ses-own" })
			bActor := wtobTestAnswer(1, 403, wtobActorMismatchBody, wtobTestHeaders("Vary", vary))
			bSession := wtobTestAnswer(1, 403, refusalOf("ACTOR_SESSION_MISMATCH", wtobWB30BSessionMismatchText), wtobTestHeaders("Vary", vary))
			refused := func(r wtobTestRequest, w, b identifierObservedAnswer) identifierWToBCase {
				w.RequestEffects, b.RequestEffects = wtobTestDelta(0, nil, nil), wtobTestDelta(1, nil, nil)
				return wtobTestCase(r, w, b, identifierWToBFixture{})
			}
			wtobTestRunAnswers(t, []wtobTestAnswerCase{
				{"actor", refused(broker, wRefusal(403, refusalOf("ACTOR_SESSION_MISMATCH", wtobWB30WMismatchText)), bActor), wtobShapeRefusal, wtobWB30Answer, wtobTestPasses},
				{"session-parameter", refused(brokerQuery, wRefusal(403, daemonOnly), bSession), wtobShapeRefusal, wtobWB30Answer, wtobTestPasses},
				{"session-parameter-with-the-actor-text", refused(brokerQuery, wRefusal(403, daemonOnly), bActor), wtobShapeRefusal, wtobWB30Answer, wtobTestFails},
				{"actor-with-the-session-text", refused(broker, wRefusal(403, refusalOf("ACTOR_SESSION_MISMATCH", wtobWB30WMismatchText)), bSession), wtobShapeRefusal, wtobWB30Answer, wtobTestFails},
				{"personal-token", refused(acceptance, wRefusal(403, daemonOnly), bActor), wtobShapeRefusal, wtobWB30Answer, wtobTestNoRule},
			})

			t.Run("kept-refusals", func(t *testing.T) {
				keyedBroker := broker.with(func(r *wtobTestRequest) { r.key, r.replay = "k-m", wtobReplayFresh })
				wBody := refusalOf("ACTOR_SESSION_MISMATCH", wtobWB30WMismatchText)
				c := refused(keyedBroker, wRefusal(403, wBody), bActor)
				wRow := map[string]any{"status": json.Number("403"), "response": identifierEffectPayload([]byte(wBody)), "committed_at": nil,
					"headers": map[string]any{"Content-Type": []any{"application/json"}}}
				bHeaders := map[string]any{"Content-Type": []any{"application/json"}, "Idempotency-Key": []any{"k-m"}, "Link": []any{wtobLinkV2ServiceDesc},
					"Vary": []any{"Accept-Encoding", "Dispatch-Trees"}, "X-Content-Type-Options": []any{"nosniff"}}
				bRow := map[string]any{"status": json.Number("403"), "response": identifierEffectPayload([]byte(wtobActorMismatchBody)), "committed_at": nil, "headers": bHeaders}
				c.W.RequestEffects.Tables["request_keys"] = []r4TableRow{wtobTestKeyRow("k-m", wRow)}
				c.B.RequestEffects.Tables["request_keys"] = []r4TableRow{wtobTestKeyRow("k-m", bRow)}
				rules := wtobTestBuild(t, c, wtobShapeRefusal, wtobWB30Answer)
				at := r4TableLocation("request_keys", "login=alice,idempotency_key=k-m", "after").canonicalPath()
				var rule *identifierCompatibilityRule
				for i := range rules.Paths {
					if rules.Paths[i].At == at {
						rule = &rules.Paths[i].Rule
					}
				}
				if rule == nil {
					t.Fatalf("no key row rule at %s among %+v", at, rules.Paths)
				}
				var res identifierComparisonResult
				left, right, _, err := rule.UnwrapBody(wtobWithout(wRow), wtobWithout(bRow), identifierComparisonConfig{Mode: compareWToB}, &res)
				if err != nil {
					t.Fatalf("the kept refusals must hold: %v", err)
				}
				l, r := left.(map[string]any), right.(map[string]any)
				if !reflect.DeepEqual(wtobWithout(l, "headers"), wtobWithout(r, "headers")) || !reflect.DeepEqual(r["headers"], bHeaders) {
					t.Fatalf("the rule must make B's row W's but for its headers, which WB-4a judges: left=%v right=%v", l, r)
				}
				another := wtobWithout(bRow)
				another["response"] = identifierEffectPayload([]byte(refusalOf("ACTOR_SESSION_MISMATCH", wtobWB30BSessionMismatchText)))
				if _, _, _, err := rule.UnwrapBody(wtobWithout(wRow), another, identifierComparisonConfig{Mode: compareWToB}, &res); err == nil {
					t.Fatal("B's row keeping another refusal than its answer must fail")
				}
			})
		})
	})

	t.Run("WB-31", func(t *testing.T) {
		const report = "5e2a7c1d-3f4b-4a5c-8d6e-7f8091a2b3c4"
		pattern := "/api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"
		path := "/api/v1/issues/" + key + "/attestations/1/t1/t2/1"
		daemon := map[string]any{"kind": "session", "id": "legion-daemon:K7"}
		write := wtobTestUnkeyed(http.MethodPut, pattern, path).with(func(r *wtobTestRequest) {
			r.cred, r.body = credSharedAgent, `{"actor":{"kind":"session","id":"legion-daemon:K7"},"step":"`+runID+`","entry":0,"attempt":0,`+
				`"source_head":"`+wtobTestCommit("a")+`","read_head":"`+wtobTestCommit("c")+`","verdict":"pass","report":"`+report+`"}`
		})
		wNoRoute := wtobTestAnswer(0, 404, `{"code":"NOT_FOUND","error":"no route for PUT `+path+`","hint":"GET /api/v1 lists every route"}`+"\n",
			wtobTestHeaders("Link", []string{wtobLinkV1Index}))
		link := []string{`</api/v2/issues/` + key + `/attestations/1/t1/t2/1>; rel="successor-version"`}
		attestation := func(writer string) string {
			return `{"issue":"` + key + `","generation":1,"task":"t1","attester":"t2","place":1,"step":"` + runID + `","entry":0,"attempt":0,` +
				`"source_head":"` + wtobTestCommit("a") + `","read_head":"` + wtobTestCommit("c") + `","verdict":"pass","report":"` + report + `",` +
				`"writer":{"kind":"session","id":"` + writer + `"},"written_at":"` + made + `","write_recipients":` + wtobTestKnownEmpty + `}` + "\n"
		}
		node := func(edit func(*wtobTestRun)) wtobTestRun {
			run := wtobTestRun{kind: "attestation", id: key + "/1/t1/t2/1", issue: key, made: made, maker: daemon, attrs: map[string]any{
				"issue": key, "project": "K7", "generation": json.Number("1"), "task": "t1", "attester": "t2", "place": json.Number("1"),
				"run": runID, "entry": json.Number("0"), "attempt": json.Number("0"), "source_head": wtobTestCommit("a"), "read_head": wtobTestCommit("c"),
				"verdict": "pass", "report": report,
			}}
			run.written = slices.Sorted(maps.Keys(run.attrs))
			edit(&run)
			return run
		}
		written := func(r wtobTestRequest, b identifierObservedAnswer, run wtobTestRun) identifierWToBCase {
			w := wNoRoute
			w.RequestEffects, b.RequestEffects = wtobTestDelta(0, nil, nil), wtobTestRunDelta(run)
			return wtobTestCase(r, w, b, identifierWToBFixture{})
		}
		refused := func(r wtobTestRequest, b identifierObservedAnswer) identifierWToBCase {
			w := wNoRoute
			w.RequestEffects, b.RequestEffects = wtobTestDelta(0, nil, nil), wtobTestDelta(1, nil, nil)
			return wtobTestCase(r, w, b, identifierWToBFixture{})
		}
		b := func(status int, body string) identifierObservedAnswer {
			return wtobTestAnswer(1, status, body, wtobTestHeaders("Vary", vary, "Link", link))
		}
		loneCR := write.with(func(r *wtobTestRequest) {
			r.body = strings.Replace(r.body, `"legion-daemon:K7"`, `"legion-daemon:K7\r"`, 1)
		})
		only := write.with(func(r *wtobTestRequest) { r.body = strings.Replace(r.body, `"legion-daemon:K7"`, `"\r"`, 1) })
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"attestation", written(write, b(200, attestation("legion-daemon:K7")), node(func(*wtobTestRun) {})), wtobShapeRefusedWrite, wtobWB31Answer, wtobTestPasses},
			{"another-writer", written(write, b(200, attestation("legion-daemon:K8")), node(func(*wtobTestRun) {})), wtobShapeRefusedWrite, wtobWB31Answer, wtobTestFails},
			{"index-link-on-b", written(write, wtobTestAnswer(1, 200, attestation("legion-daemon:K7"), wtobTestHeaders("Vary", vary, "Link", []string{wtobLinkV1Index})), node(func(*wtobTestRun) {})), wtobShapeRefusedWrite, wtobWB31Answer, wtobTestFails},
			{"report-not-kept", written(write, b(200, attestation("legion-daemon:K7")), node(func(r *wtobTestRun) { r.attrs["report"] = "" })), wtobShapeRefusedWrite, wtobWB31Answer, wtobTestRefused},
			{"node-of-another-maker", written(write, b(200, attestation("legion-daemon:K7")), node(func(r *wtobTestRun) {
				r.maker = map[string]any{"kind": "session", "id": "legion-daemon:K8"}
			})), wtobShapeRefusedWrite, wtobWB31Answer, wtobTestRefused},
			{"daemon-refusal", refused(loneCR, b(403, refusalOf("STEP_WRITER", wtobDaemonOnlyText("an attestation record", key)))), wtobShapeRefusedWrite, wtobWB31Answer, wtobTestPasses},
			{"step-record-text", refused(loneCR, b(403, refusalOf("STEP_WRITER", wtobDaemonOnlyText("a step record", key)))), wtobShapeRefusedWrite, wtobWB31Answer, wtobTestFails},
			{"only-form", refused(only, b(400, refusalOf("ACTOR_KIND", wtobActorKindText))), wtobShapeRefusedWrite, wtobWB31Answer, wtobTestPasses},
			{"another-route", written(write.with(func(r *wtobTestRequest) {
				r.pattern = "/api/v1/issues/{key}/attestations/{generation}/{task}/{attester}"
			}),
				b(200, attestation("legion-daemon:K7")), node(func(*wtobTestRun) {})), wtobShapeGap, wtobWB31Answer, wtobTestNoRule},
		})
	})

	t.Run("WB-32", func(t *testing.T) {
		agentStep := acceptance.with(func(r *wtobTestRequest) {
			r.cred, r.body = credSharedAgent, `{`+facts+`,"actor":{"kind":"session","id":"ses-a\r"}}`
		})
		agentCommits := agentStep.with(func(r *wtobTestRequest) { r.pattern, r.path = commitsPattern, stepPath+"/commit-set" })
		agentRating := agentStep.with(func(r *wtobTestRequest) { r.pattern, r.path = stepPattern+"/rating", stepPath+"/rating" })
		withSentence := refusalOf("STEP_WRITER", wtobDaemonOnlyText("a step record", key)+wtobWB32AssigneeText)
		refused := func(r wtobTestRequest, wBody, bBody string) identifierWToBCase {
			w, b := wRefusal(403, wBody), wtobTestAnswer(1, 403, bBody, wtobTestHeaders("Vary", vary))
			w.RequestEffects, b.RequestEffects = wtobTestDelta(0, nil, nil), wtobTestDelta(1, nil, nil)
			return wtobTestCase(r, w, b, identifierWToBFixture{})
		}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"daemon-then-assignee", refused(agentStep, daemonOnly, withSentence), wtobShapeRefusal, wtobWB32Answer, wtobTestPasses},
			{"commits", refused(agentCommits, daemonOnly, withSentence), wtobShapeRefusal, wtobWB32Answer, wtobTestPasses},
			{"another-sentence", refused(agentStep, daemonOnly, refusalOf("STEP_WRITER", wtobDaemonOnlyText("a step record", key)+"; or the issue's assignee")), wtobShapeRefusal, wtobWB32Answer, wtobTestFails},
			{"daemon-alone-on-b", refused(agentStep, daemonOnly, refusalOf("STEP_WRITER", wtobDaemonOnlyText("a step record", "K8-1"))), wtobShapeRefusal, wtobWB32Answer, wtobTestFails},
			{"rating-route", refused(agentRating, daemonOnly, withSentence), wtobShapeRefusal, wtobWB32Answer, wtobTestNoRule},
			{"another-issues-daemon-on-w", refused(agentStep, refusalOf("STEP_WRITER", wtobDaemonOnlyText("a step record", "K8-1")), withSentence), wtobShapeRefusal, wtobWB32Answer, wtobTestNoRule},
			{"b-refuses-another-session", refused(agentStep, daemonOnly, refusalOf("ACTOR_SESSION_MISMATCH", wtobWB30BSessionMismatchText)), wtobShapeRefusal, wtobWB32Answer, wtobTestNoRule},
		})
	})

	t.Run("WB-38", func(t *testing.T) {
		daemonStep := wtobTestUnkeyed(http.MethodPut, stepPattern, stepPath).with(func(r *wtobTestRequest) {
			r.cred, r.body = credSharedAgent, `{"task":"default","step":1,"kind":"step","role":"plan","generation":1,"actor":{"kind":"session","id":"legion-daemon:K7"}}`
		})
		base := `{"id":"` + runID + `","issue":"` + key + `","task":"default","step":1,"kind":"step","role":"plan"`
		wRecord := base + "}\n"
		// planned is base with B's plan_document first, null as a write answers it.
		planned := `{"plan_document":null,` + strings.TrimPrefix(base, "{")
		nulls := `,"repo":null,"pull_request":null`
		named := `,"repo":"acme/widgets","pull_request":12`
		written := func(r wtobTestRequest, wBody, bBody string) identifierWToBCase {
			w, b := wtobTestAnswer(0, 200, wBody, wtobTestHeaders("Vary", vary)), wtobTestAnswer(1, 200, bBody, wtobTestHeaders("Vary", vary))
			w.RequestEffects, b.RequestEffects = wtobTestDelta(0, nil, nil), wtobTestDelta(1, nil, nil)
			return wtobTestCase(r, w, b, identifierWToBFixture{})
		}
		plans := daemonStep.with(func(r *wtobTestRequest) {
			r.pattern, r.path = "/api/v2/issues/{key}/plans/{id}", "/api/v2/issues/"+key+"/plans/"+runID
		})
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"null-members", written(daemonStep, wRecord, planned+nulls+"}\n"), wtobShapeObject, wtobWB38Answer, wtobTestPasses},
			{"commits", written(daemonStep.with(func(r *wtobTestRequest) { r.pattern, r.path = commitsPattern, stepPath+"/commit-set" }), wRecord, planned+nulls+"}\n"), wtobShapeObject, wtobWB38Answer, wtobTestPasses},
			{"a-named-pull-request", written(daemonStep, wRecord, planned+named+"}\n"), wtobShapeObject, wtobWB38Answer, wtobTestFails},
			{"one-member", written(daemonStep, wRecord, planned+`,"repo":null}`+"\n"), wtobShapeObject, wtobWB38Answer, wtobTestFails},
			{"members-on-w", written(daemonStep, base+nulls+"}\n", planned+nulls+"}\n"), wtobShapeObject, wtobWB38Answer, wtobTestFails},
			{"another-member", written(daemonStep, wRecord, strings.Replace(planned, `"plan"`, `"retro"`, 1)+nulls+"}\n"), wtobShapeObject, wtobWB38Answer, wtobTestFails},
			{"another-route", written(plans, wRecord, planned+nulls+"}\n"), wtobShapeObject, wtobWB38Answer, wtobTestNoRule},
			{"plan-document-named", written(daemonStep, wRecord, planDocument(planned+nulls+"}\n", namedPlan)), wtobShapeObject, wtobWB38Answer, wtobTestFails},
			{"plan-document-absent-on-b", written(daemonStep, wRecord, base+nulls+"}\n"), wtobShapeObject, wtobWB38Answer, wtobTestFails},
			{"plan-document-on-w", written(daemonStep, planned+"}\n", planned+nulls+"}\n"), wtobShapeObject, wtobWB38Answer, wtobTestFails},
		})

		t.Run("plan-document-fails-by-name", func(t *testing.T) {
			for _, tc := range []struct{ name, wBody, bBody, want string }{
				{"named", wRecord, planDocument(planned+nulls+"}\n", namedPlan), "WB-38 permits B's step record plan_document null alone"},
				{"absent-on-b", wRecord, base + nulls + "}\n", "WB-38 requires B's step record to carry plan_document"},
				{"on-w", planned + "}\n", planned + nulls + "}\n", "WB-38 requires W's step record to lack plan_document"},
			} {
				c := written(daemonStep, tc.wBody, tc.bBody)
				rules := wtobTestBuild(t, c, wtobShapeObject, wtobWB38Answer)
				res := wtobTestCompare(c.W, c.B, rules, compareWToB)
				if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, tc.want) }) {
					t.Fatalf("%s: the step record must fail naming %q: %v", tc.name, tc.want, res.Differences)
				}
			}
		})

		t.Run("a-named-pull-request-fails-by-name", func(t *testing.T) {
			c := written(daemonStep, wRecord, planned+named+"}\n")
			rules := wtobTestBuild(t, c, wtobShapeObject, wtobWB38Answer)
			res := wtobTestCompare(c.W, c.B, rules, compareWToB)
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool {
				return strings.Contains(d, "compat rule WB-38") && strings.Contains(d, "a run that names a pull request is outside the entry")
			}) {
				t.Fatalf("a record that names a pull request must fail naming WB-38's scope: %v", res.Differences)
			}
		})

		t.Run("kept-answer", func(t *testing.T) {
			keyed := daemonStep.with(func(r *wtobTestRequest) { r.key, r.replay = "k-r", wtobReplayFresh })
			stored := func(body string) map[string]any {
				return map[string]any{"status": json.Number("200"), "response": identifierEffectPayload([]byte(body))}
			}
			for _, tc := range []struct {
				name, bBody string
				pass        bool
			}{
				{"null-members", planned + nulls + "}\n", true},
				{"a-named-pull-request", planned + named + "}\n", false},
				{"another-member", strings.Replace(planned, `"plan"`, `"retro"`, 1) + nulls + "}\n", false},
				{"plan-document-absent", base + nulls + "}\n", false},
				{"plan-document-named", planDocument(planned+nulls+"}\n", namedPlan), false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					c := written(keyed, wRecord, tc.bBody)
					c.W.RequestEffects.Tables["request_keys"] = []r4TableRow{wtobTestKeyRow("k-r", stored(wRecord))}
					c.B.RequestEffects.Tables["request_keys"] = []r4TableRow{wtobTestKeyRow("k-r", stored(tc.bBody))}
					rules := wtobTestBuild(t, c, wtobShapeObject, wtobWB38Answer)
					at := wtobKeyPath("login=alice,idempotency_key=k-r", "response")
					equal, err := wtobTestApplyPaths(t, rules, at, identifierEffectPayload([]byte(wRecord)), identifierEffectPayload([]byte(tc.bBody)))
					if (err == nil && equal) != tc.pass {
						t.Fatalf("kept answer equal=%v err=%v, want pass %v", equal, err, tc.pass)
					}
				})
			}
		})
	})
}

// TestIdentifierWToBWB1BindsARefusedFollowerOfAnAnswer holds list v3's WB-1 amendment, pending its
// approval, to census 21's r4/outputs/destination answers: B's answer to POST
// /api/v1/asks/{id}/answer names as its routed session a follower of the ask whose agent subject
// the publisher refused, which the ask.answered event's published_destinations leave out. A
// follower the snapshot before the window held passes, for a session holding a lone CR, an LF or an
// empty token and for one whose subject is past maxSubjectBytes. Each near miss fails by name at
// $.write_recipients: a refused item that no pre-window follower row of that ask names, a follower
// row the window added, the actor's own session, one row given as two items, a snapshot that read
// no ask_followers, and a refused follower of another event that takes follower routes.
func TestIdentifierWToBWB1BindsARefusedFollowerOfAnAnswer(t *testing.T) {
	t.Parallel()
	const event = 7
	route := wtobTestUnkeyed(http.MethodPost, "/api/v1/asks/{id}/answer", "/api/v1/asks/a-1/answer")
	w := wtobTestAnswer(0, 200, `{"id":"a-1"}`+"\n", nil)
	w.RequestEffects = wtobTestDelta(0, nil, nil)
	person := map[string]any{"kind": "user", "id": "ada@example.test"}
	follower := func(ask, session string) map[string]any {
		return map[string]any{"ask_id": ask, "session_id": session, "since": "2026-12-17T07:59:00+00:00"}
	}
	type answered struct {
		kind    string
		payload map[string]any
		actor   map[string]any
		items   []string
		before  []map[string]any
		added   []map[string]any
		unread  bool
	}
	build := func(a answered) identifierWToBCase {
		kind, payload, actor := a.kind, a.payload, a.actor
		if kind == "" {
			kind = "ask.answered"
		}
		if payload == nil {
			payload = map[string]any{"id": "a-1"}
		}
		if actor == nil {
			actor = person
		}
		row := wtobTestEvent(event, kind, payload, wtobTestSubjectKey, wtobTestSubjectProject)
		after := row.Columns["after"].(map[string]any)
		after["notify"], after["actor"] = true, actor
		items := make([]string, len(a.items))
		for i, session := range a.items {
			id, _ := json.Marshal(session)
			items[i] = `{"kind":"session","id":` + string(id) + `,"state":"routed"}`
		}
		recipients := fmt.Sprintf(`{"known":true,"items":[%s],"event_ids":[%d]}`, strings.Join(items, ","), event)
		b := wtobTestFramed(wtobTestAnswer(1, 200, `{"id":"a-1","write_recipients":`+recipients+`}`+"\n", nil))
		tables := map[string][]r4TableRow{"events": {row}, "ask_followers": {}}
		for _, added := range a.added {
			tables["ask_followers"] = append(tables["ask_followers"], r4TableRow{
				Key: fmt.Sprintf("ask_id=%v,session_id=%v", added["ask_id"], added["session_id"]), Columns: map[string]any{"operation": "added", "after": added},
			})
		}
		b.RequestEffects = wtobTestDelta(1, tables, map[string][]map[string]any{
			"listener": {wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectProject)},
		})
		c := wtobTestCase(route, w, b, identifierWToBFixture{InboxPerson: map[int64][]string{event: {}}})
		if a.unread {
			return c
		}
		return wtobTestAfter(t, c, map[string][]map[string]any{"ask_followers": slices.Concat(a.before, a.added)})
	}
	refusedFollower := func(session string) answered {
		return answered{items: []string{session}, before: []map[string]any{follower("a-1", session)}}
	}
	pastBound := strings.Repeat("s", 5000)
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"a-follower-holding-a-lone-cr", build(refusedFollower("DESTREFAA\rDESTREFBB")), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"a-follower-holding-an-lf", build(refusedFollower("DESTCTRL..LFAA\nDESTCTRL..LFBB")), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"a-follower-holding-an-empty-token", build(refusedFollower("DESTCTRL..ORDAA-clean-DESTCTRL..ORDBB")), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"a-follower-whose-subject-is-past-the-bound", build(refusedFollower(pastBound)), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
		{"a-follower-beside-another-ask-s-follower", build(answered{items: []string{"ses\rf"}, before: []map[string]any{follower("a-2", "ses\rg"), follower("a-1", "ses\rf")}}), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
	})
	const unbound = "compat rule WB-1 body unwrap failed: WB-1 positive contract at $.write_recipients: items len=1 want=0"
	for _, tc := range []struct {
		name string
		a    answered
		want string
	}{
		{"a-refused-item-no-pre-window-follower-row-names", answered{items: []string{"ses\rf"}, before: []map[string]any{follower("a-2", "ses\rf")}}, unbound},
		{"a-follower-row-the-window-added", answered{items: []string{"ses\rf"}, added: []map[string]any{follower("a-1", "ses\rf")}}, unbound},
		{"the-actor-s-own-session", answered{actor: map[string]any{"kind": "session", "id": "ses\rf"}, items: []string{"ses\rf"}, before: []map[string]any{follower("a-1", "ses\rf")}}, unbound},
		{"one-row-given-as-two-items", answered{items: []string{"ses\rf", "ses\rf"}, before: []map[string]any{follower("a-1", "ses\rf")}}, "compat rule WB-1 body unwrap failed: WB-1 positive contract at $.write_recipients: items len=2 want=1"},
		{"a-refused-follower-of-a-hand-back", answered{kind: "ask.handed_back", items: []string{"ses\rf"}, before: []map[string]any{follower("a-1", "ses\rf")}}, unbound},
		{"a-refused-follower-of-an-edit", answered{kind: "ask.edited", items: []string{"ses\rf"}, before: []map[string]any{follower("a-1", "ses\rf")}}, unbound},
		{"a-refused-follower-of-a-resolution", answered{kind: "ask.resolved", items: []string{"ses\rf"}, before: []map[string]any{follower("a-1", "ses\rf")}}, unbound},
		{"a-refused-follower-of-a-reply", answered{kind: "comment.created", payload: map[string]any{"id": "c-1", "ask_id": "a-1"}, items: []string{"ses\rf"}, before: []map[string]any{follower("a-1", "ses\rf")}}, unbound},
		{"a-snapshot-that-read-no-followers", answered{items: []string{"ses\rf"}, unread: true}, unbound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := build(tc.a)
			wtobTestClassify(t, &c, wtobShapeObject)
			var rules identifierWToBRules
			if err := wtobWB1Answer(&c, &rules); err != nil {
				t.Fatalf("builder: %v", err)
			}
			res := wtobTestCompare(c.W, c.B, rules, compareWToB)
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, tc.want) }) {
				t.Fatalf("the near miss must fail with %q: %v", tc.want, res.Differences)
			}
		})
	}
}

// TestIdentifierWToBWB1AnswersFrameEachSideByItsOwnBytes holds an answer whose body difference
// WB-1 explains to the framing WB-23's framing rule gives each side's own written bytes
// (verifyWrittenFramings): W's short answer with its Content-Length beside B's answer of 2,049
// bytes or more, chunked with none, as census 21's r4/outputs/destination/other-refusal-too-large
// recorded, passes, as does B's answer of 2,048 bytes with its Content-Length. Each control fails by
// the side it names: B chunked at 2,048 bytes, B with a Content-Length past 2,048, W chunked though
// its body fits, and B's plain answer of 1,024 bytes or more where its exchange accepted gzip. A
// framing difference no entry explains keeps the exact comparison.
func TestIdentifierWToBWB1AnswersFrameEachSideByItsOwnBytes(t *testing.T) {
	t.Parallel()
	const event = 7
	route := wtobTestUnkeyed(http.MethodPost, "/api/v1/asks/{id}/answer", "/api/v1/asks/a-1/answer")
	bBody := func(session string) string {
		id, _ := json.Marshal(session)
		return fmt.Sprintf(`{"id":"a-1","write_recipients":{"known":true,"items":[{"kind":"session","id":%s,"state":"routed"}],"event_ids":[%d]}}`, id, event) + "\n"
	}
	ruled := func(t *testing.T, session string) (identifierObservedAnswer, identifierObservedAnswer, identifierWToBRules) {
		t.Helper()
		w := wtobTestAnswer(0, 200, `{"id":"a-1"}`+"\n", nil)
		w.RequestEffects = wtobTestDelta(0, nil, nil)
		row := wtobTestEvent(event, "ask.answered", map[string]any{"id": "a-1"}, wtobTestSubjectKey, wtobTestSubjectProject)
		after := row.Columns["after"].(map[string]any)
		after["notify"], after["actor"] = true, map[string]any{"kind": "user", "id": "ada@example.test"}
		b := wtobTestAnswer(1, 200, bBody(session), nil)
		b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": {row}, "ask_followers": {}}, map[string][]map[string]any{
			"listener": {wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectProject)},
		})
		c := wtobTestAfter(t, wtobTestCase(route, w, b, identifierWToBFixture{InboxPerson: map[int64][]string{event: {}}}),
			map[string][]map[string]any{"ask_followers": {{"ask_id": "a-1", "session_id": session, "since": "2026-12-17T07:59:00+00:00"}}})
		wtobTestClassify(t, &c, wtobShapeObject)
		var rules identifierWToBRules
		if err := wtobWB1Answer(&c, &rules); err != nil {
			t.Fatalf("builder: %v", err)
		}
		return c.W, c.B, rules
	}
	chunked := func(a identifierObservedAnswer) identifierObservedAnswer {
		a.Header = a.Header.Clone()
		a.Header.Del("Content-Length")
		a.TransferEncoding = []string{"chunked"}
		return a
	}
	failsBecause := func(t *testing.T, res identifierComparisonResult, reasons ...string) {
		t.Helper()
		for _, reason := range reasons {
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, reason) }) {
				t.Fatalf("want a failure naming %q: %v", reason, res.Differences)
			}
		}
	}
	// A session holding a CR is refused, so WB-1 binds it to its follower row; n more bytes of it
	// put B's answer at 2,048 bytes, past which net/http chunks it.
	padded := func(n int) string { return "s\r" + strings.Repeat("s", n) }
	n := identifierBufferBeforeChunkingLength - len(bBody(padded(0)))
	if len(bBody(padded(n))) != identifierBufferBeforeChunkingLength {
		t.Fatalf("the boundary answer is %d bytes, want 2,048", len(bBody(padded(n))))
	}
	t.Run("b-chunked-past-2048-bytes", func(t *testing.T) {
		w, b, rules := ruled(t, strings.Repeat("s", 5000))
		res := wtobTestCompare(w, chunked(b), rules, compareWToB)
		if !res.Equal {
			t.Fatalf("W's short answer and B's chunked one past 2,048 bytes, each framed as its own bytes give it, must pass: %v", res.Differences)
		}
		for _, side := range []string{"left", "right"} {
			if !slices.ContainsFunc(res.Bindings, func(r identifierBindingRecord) bool {
				return r.Path == "header:Content-Length" && r.Kind == "derived-written-framing" && strings.HasPrefix(r.Source, side+" WB-1 ")
			}) {
				t.Fatalf("the %s side's framing must be audited as derived from its written bytes: %+v", side, res.Bindings)
			}
		}
	})
	t.Run("b-chunked-at-2049-bytes", func(t *testing.T) {
		w, b, rules := ruled(t, padded(n+1))
		if res := wtobTestCompare(w, chunked(b), rules, compareWToB); !res.Equal {
			t.Fatalf("B's chunked answer of 2,049 bytes must pass: %v", res.Differences)
		}
	})
	t.Run("b-with-its-length-at-2048-bytes", func(t *testing.T) {
		w, b, rules := ruled(t, padded(n))
		if res := wtobTestCompare(w, b, rules, compareWToB); !res.Equal {
			t.Fatalf("B's answer of 2,048 bytes with its Content-Length must pass: %v", res.Differences)
		}
	})
	t.Run("b-chunked-at-2048-bytes", func(t *testing.T) {
		w, b, rules := ruled(t, padded(n))
		failsBecause(t, wtobTestCompare(w, chunked(b), rules, compareWToB), `right framing Content-Encoding="" Content-Length="" Transfer-Encoding="chunked" is not the ""/"2048"/""`)
	})
	t.Run("b-with-a-length-past-2048-bytes", func(t *testing.T) {
		w, b, rules := ruled(t, padded(n+1))
		failsBecause(t, wtobTestCompare(w, b, rules, compareWToB), `right framing Content-Encoding="" Content-Length="2049" Transfer-Encoding="" is not the ""/""/"chunked"`)
	})
	t.Run("w-chunked-though-its-body-fits", func(t *testing.T) {
		w, b, rules := ruled(t, strings.Repeat("s", 5000))
		failsBecause(t, wtobTestCompare(chunked(w), chunked(b), rules, compareWToB), `left framing Content-Encoding="" Content-Length="" Transfer-Encoding="chunked" is not the ""/"13"/""`)
	})
	t.Run("b-plain-where-its-exchange-accepted-gzip", func(t *testing.T) {
		w, b, rules := ruled(t, strings.Repeat("s", 5000))
		b = chunked(b)
		b.Exchange = &identifierWitnessedExchange{AcceptEncoding: "gzip", GoVersion: identifierFramingServerGo}
		failsBecause(t, wtobTestCompare(w, b, rules, compareWToB), `right framing Content-Encoding="" Content-Length="" Transfer-Encoding="chunked" is not the "gzip"/""/"chunked"`)
	})
	t.Run("a-framing-difference-no-entry-explains", func(t *testing.T) {
		w, b, _ := ruled(t, strings.Repeat("s", 5000))
		failsBecause(t, wtobTestCompare(w, chunked(b), identifierWToBRules{}, compareWToB), "Transfer-Encoding mismatch: left=[] right=[chunked]", "header:Content-Length presence mismatch")
	})
}

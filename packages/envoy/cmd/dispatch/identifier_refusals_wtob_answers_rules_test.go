package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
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

func wtobTestDecode(t *testing.T, raw string) any {
	t.Helper()
	v, err := decodeStrictJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return v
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
// its difference fails; a refused case is one the builder cannot account for.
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
				if len(rules.Answer)+len(rules.Paths)+len(rules.TakeOuts) != 0 {
					t.Fatalf("no entry names this cell, got %d answer rules, %d path rules, %d take-outs", len(rules.Answer), len(rules.Paths), len(rules.TakeOuts))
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
	wtobWB9bAnswer, wtobWB11aAnswer, wtobWB12aAnswer, wtobWB12bAnswer, wtobWB12cAnswer, wtobWB14aAnswer, wtobWB14bAnswer,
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
		for _, tc := range []struct {
			name     string
			want     expectedWriteRecipients
			extended bool
			ok       bool
		}{
			{"attempted-pending", attempted("pending", "aside", false), true, true},
			{"attempted-queued-kept", attempted("queued", "steer", true), true, true},
			{"attempted-pending-kept", attempted("pending", "aside", true), true, false},
			{"attempted-queued-aside", attempted("queued", "aside", true), true, false},
			{"routed-session", routed, true, true},
			{"routed-session-outside-wb1", routed, false, false},
			{"routed-then-person", expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{routed.Items[0], person}}, true, true},
			{"person-then-routed", expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{person, routed.Items[0]}}, true, false},
			{"two-routed", expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{routed.Items[0], {Kind: "session", ID: "ses-b", State: "routed"}}}, true, false},
			{"role", expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{{Kind: "role", ID: "reviewer", State: "routed"}}}, true, false},
			{"unknown-off-its-routes", wtobUnknownAudience(), true, false},
			{"known-event-outside-wb1", expectedWriteRecipients{Known: true, EventIDs: []int64{7}, Items: []expectedRecipientItem{}}, false, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := wtobContractPattern(&c, tc.want, tc.extended)
				if (err == nil) != tc.ok {
					t.Fatalf("pattern error = %v, want accepted %v", err, tc.ok)
				}
			})
		}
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
		commentEvent := wtobTestEvent(7, "comment.created", nil, wtobTestSubjectKey, "notifications.agent.ses-a")
		known := `{"known":true,"items":[],"event_ids":[7]}`
		routed := `{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[7]}`
		personThenRouted := `{"known":true,"items":[{"kind":"person","id":"alice","state":"inbox"},{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[7]}`
		routedPerson := `{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"},{"kind":"person","id":"alice","state":"inbox"}],"event_ids":[7]}`
		subscriber := `{"known":true,"items":[{"kind":"session","id":"ses-sub","state":"subscribed"}],"event_ids":[7]}`
		inbox := identifierWToBFixture{InboxPerson: map[int64]string{7: "alice"}}
		subscriberFixture := identifierWToBFixture{Recipients: &expectedWriteRecipients{Known: true, EventIDs: []int64{7},
			Items: []expectedRecipientItem{{Kind: "session", ID: "ses-sub", State: "subscribed"}}}}
		interrupt := wtobTestUnkeyed(http.MethodPost, "/api/v2/agents/{session_id}/interrupts", "/api/v2/agents/ses-a/interrupts")
		interruptW := wtobTestAnswer(0, 200, `{"withdrawn":0}`+"\n", nil)
		interruptB := withEffects(wtobTestAnswer(1, 200, `{"withdrawn":0,"write_recipients":`+wtobTestUnknown+`}`+"\n", nil))
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"known-event", wtobTestCase(write, wEffects, withEffects(answer(known, nil), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"routed-session", wtobTestCase(write, wEffects, withEffects(answer(routed, nil), routedEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"routed-session-no-subject-names", wtobTestCase(write, wEffects, withEffects(answer(strings.ReplaceAll(routed, "ses-a", "ses-b"), nil), routedEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"person-inbox", wtobTestCase(write, wEffects, withEffects(answer(`{"known":true,"items":[{"kind":"person","id":"alice","state":"inbox"}],"event_ids":[7]}`, nil), wtobTestEvent(7, "comment.created", nil, wtobTestSubjectKey)), inbox), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"routed-session-and-person-inbox", wtobTestCase(write, wEffects, withEffects(answer(routedPerson, nil), commentEvent), inbox), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"person-inbox-before-routed-session", wtobTestCase(write, wEffects, withEffects(answer(personThenRouted, nil), commentEvent), inbox), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"person-inbox-on-a-withdrawn-message", wtobTestCase(write, wEffects, withEffects(answer(known, nil), wtobTestEvent(7, "message.withdrawn", nil, wtobTestSubjectKey)), inbox), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"role-recipient", wtobTestCase(write, wEffects, func() identifierObservedAnswer {
				b := withEffects(answer(known, nil), wtobTestEvent(7, "comment.created", map[string]any{"id": "c-1"}, wtobTestSubjectKey))
				b.RequestEffects.Tables["comment_deliveries"] = []r4TableRow{{Key: "comment_id=c-1", Columns: map[string]any{"operation": "added", "after": map[string]any{
					"comment_id": "c-1", "target": "role:reviewer", "state": "pending", "delivery": "aside", "attempt": json.Number("1"),
				}}}}
				return b
			}(), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestRefused},
			{"subscriber-without-fixture", wtobTestCase(write, wEffects, withEffects(answer(subscriber, nil), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"subscriber-from-fixture", wtobTestCase(write, wEffects, withEffects(answer(subscriber, nil), issueEvent), subscriberFixture), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"not-final", wtobTestCase(write, wEffects, withEffects(wtobTestAnswer(1, 201, `{"write_recipients":`+known+`,"key":"K-1"}`+"\n", nil), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"missing-lf", wtobTestCase(write, wEffects, withEffects(wtobTestAnswer(1, 201, `{"key":"K-1","write_recipients":`+known+`}`, nil), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"extra-member", wtobTestCase(write, wEffects, withEffects(wtobTestAnswer(1, 201, `{"key":"K-1","x":1,"write_recipients":`+known+`}`+"\n", nil), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"status-change", wtobTestCase(write, wEffects, withEffects(answer(known, func(b *identifierObservedAnswer) { b.Status = 200 }), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"pref-applied", wtobTestCase(write, wEffects, withEffects(answer(known, func(b *identifierObservedAnswer) { b.Header.Set("Preference-Applied", preferApplied[0]) }), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"unkeyed-vary", wtobTestCase(write, wtobTestAnswer(0, 201, `{"key":"K-1"}`+"\n", wtobTestHeaders("Vary", vary)), withEffects(answer(known, func(b *identifierObservedAnswer) { b.Header["Vary"] = merged }), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"unknown-audience-of-an-interrupt", wtobTestCase(interrupt, interruptW, interruptB, identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestPasses},
			{"unknown-audience-elsewhere", wtobTestCase(write, wEffects, withEffects(answer(wtobTestUnknown, nil)), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestFails},
			{"w-created-key", wtobTestCase(write.with(func(r *wtobTestRequest) { r.key, r.replay = "k-1", wtobReplayWCreated }), wEffects, withEffects(answer(known, nil), issueEvent), identifierWToBFixture{}), wtobShapeObject, wtobWB1Answer, wtobTestNoRule},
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
		envelope := func(body string, lines []string, effects ...r4TableRow) identifierObservedAnswer {
			b := wtobTestAnswer(1, 200, body, wtobTestHeaders("Vary", lines, "Preference-Applied", preferApplied))
			b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"events": effects}, nil)
			return b
		}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"204-envelope", wtobTestCase(preferred, w204, envelope(`{"value":null,"write_recipients":`+wtobTestKnownEmpty+`}`+"\n", mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB3Answer, wtobTestPasses},
			{"array-envelope", wtobTestCase(preferredSync, wtobTestAnswer(0, 200, array, wtobTestHeaders("Vary", vary)), envelope(`{"value":[{"repo":"acme/widgets"}],"write_recipients":`+wtobTestKnownEmpty+`}`+"\n", mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB3Answer, wtobTestPasses},
			{"v1-separate-prefer-line", wtobTestCase(preferred, w204, envelope(`{"value":null,"write_recipients":`+wtobTestKnownEmpty+`}`+"\n", []string{"Accept-Encoding", "Dispatch-Trees", "Prefer"}), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB3Answer, wtobTestFails},
			{"third-member", wtobTestCase(preferred, w204, envelope(`{"value":null,"write_recipients":`+wtobTestKnownEmpty+`,"x":1}`+"\n", mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB3Answer, wtobTestFails},
			{"value-on-204", wtobTestCase(preferred, w204, envelope(`{"value":[],"write_recipients":`+wtobTestKnownEmpty+`}`+"\n", mergedPrefer), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB3Answer, wtobTestFails},
			{"routed-session-is-wb1-alone", wtobTestCase(preferred, w204, envelope(`{"value":null,"write_recipients":{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[7]}}`+"\n", mergedPrefer,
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
			table, rowKey := "v0|request_keys", "idempotency_key=k-1"
			row := func(h map[string]any) r4TableRow {
				return r4TableRow{Key: rowKey, Columns: map[string]any{"path": "/api/v1/broadcasts", "status": json.Number("201"), "headers": h}}
			}
			for _, tc := range []struct {
				name string
				b    map[string]any
				pass bool
			}{
				{"copied-headers", headers(v1Headers...), true},
				{"no-deprecation-on-v1", headers(v1Headers[:8]...), false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					c := identifierWToBObservationCase{Mode: compareWToB,
						W: r4Observation{Role: "W", Tables: map[string][]r4TableRow{table: {row(headers())}}},
						B: r4Observation{Role: "B", Tables: map[string][]r4TableRow{table: {row(tc.b)}}}}
					var rules identifierWToBRules
					if err := wtobWB4aObservation(&c, &rules); err != nil {
						t.Fatal(err)
					}
					equal, err := wtobTestApplyPaths(t, rules, r4TableLocation(table, rowKey, "headers").canonicalPath(), headers(), tc.b)
					if (err == nil && equal) != tc.pass {
						t.Fatalf("stored headers equal=%v err=%v, want pass %v", equal, err, tc.pass)
					}
				})
			}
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
		preferredRepeat := repeat.with(func(r *wtobTestRequest) { r.prefer = true })
		wRepeat := wtobTestAnswer(0, 204, "", wtobTestHeaders("Vary", vary, "Idempotency-Replayed", replayed))
		storedAudience := identifierWToBFixture{Recipients: &expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{7}},
			EventSubjects: map[int64][]string{7: {wtobTestSubjectKey}}}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"wire-plain", wtobTestCase(keyedFollower, w204, withRead(wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer)), event), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestPasses},
			{"wire-plain-prefer-prefer", wtobTestCase(keyedFollower, w204, withRead(wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", []string{"Prefer", "Prefer"})), event), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestFails},
			{"wire-plain-array-without-lf", wtobTestCase(keyedSync, wtobTestAnswer(0, 200, array, wtobTestHeaders("Vary", vary)), withRead(wtobTestAnswer(1, 200, strings.TrimSuffix(array, "\n"), wtobTestHeaders("Vary", mergedPrefer)), event), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestFails},
			{"wire-preferred", wtobTestCase(preferred, w204, withRead(envelope(`{"value":null,"write_recipients":`+knownEvent+`}`+"\n"), event), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestPasses},
			{"wire-preferred-without-lf", wtobTestCase(preferred, w204, withRead(envelope(`{"value":null,"write_recipients":`+knownEvent+`}`), event), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestFails},
			{"wire-preferred-private-header", wtobTestCase(preferred, w204, withRead(envelope(`{"value":null,"write_recipients":`+knownEvent+`}`+"\n", "successor value write recipients", []string{knownEvent}), event), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestFails},
			{"repeat-plain", wtobTestCase(repeat, wRepeat, wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer, "Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestPasses},
			{"repeat-preferred-without-fixture", wtobTestCase(preferredRepeat, wRepeat, envelope(`{"value":null,"write_recipients":`+knownEvent+`}`+"\n", "Idempotency-Replayed", replayed), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestRefused},
			{"repeat-preferred", wtobTestCase(preferredRepeat, wRepeat, withRead(envelope(`{"value":null,"write_recipients":`+knownEvent+`}`+"\n", "Idempotency-Replayed", replayed)), storedAudience), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestPasses},
		})
		t.Run("reads", func(t *testing.T) {
			fresh := wtobTestBuild(t, wtobTestCase(keyedFollower, w204, withRead(wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer)), event), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer)
			if calls, _ := wtobTestTakenCalls(fresh, 1, "listener"); !slices.Equal(calls, []int{0}) {
				t.Fatalf("a fresh keyed 204 reads each topic subject of its events, either preference: %v", calls)
			}
			plain := wtobTestBuild(t, wtobTestCase(repeat, wRepeat, withRead(wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer, "Idempotency-Replayed", replayed))), storedAudience), wtobShapeEmptyOrArray, wtobWB4cAnswer)
			if len(plain.TakeOuts) != 0 {
				t.Fatalf("a repeat without the preference makes no read: %+v", plain.TakeOuts)
			}
			preferredRules := wtobTestBuild(t, wtobTestCase(preferredRepeat, wRepeat, withRead(envelope(`{"value":null,"write_recipients":`+knownEvent+`}`+"\n", "Idempotency-Replayed", replayed)), storedAudience), wtobShapeEmptyOrArray, wtobWB4cAnswer)
			if calls, _ := wtobTestTakenCalls(preferredRules, 1, "listener"); !slices.Equal(calls, []int{0}) {
				t.Fatalf("a preferred repeat reads each topic subject of its stored events: %v", calls)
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
				t.Run(tc.name, func(t *testing.T) {
					w := w204
					w.RequestEffects = wtobTestDelta(0, map[string][]r4TableRow{"request_keys": {wtobTestKeyRow("k-f", map[string]any{"status": json.Number("204"), "headers": map[string]any{}})}}, nil)
					b := withRead(wtobTestAnswer(1, 204, "", wtobTestHeaders("Vary", mergedPrefer)), event)
					b.RequestEffects.Tables["request_keys"] = []r4TableRow{wtobTestKeyRow("k-f", map[string]any{"status": json.Number("204"), "headers": tc.b})}
					rules := wtobTestBuild(t, wtobTestCase(keyedFollower, w, b, identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobTestBuilders(wtobWB4aAnswer, wtobWB4cAnswer))
					if slices.ContainsFunc(rules.Paths, func(p identifierWToBPathRule) bool { return strings.HasSuffix(p.At, ".after.status") }) {
						t.Fatal("B stores W's status, so no entry names the stored status")
					}
					equal, err := wtobTestApplyPaths(t, rules, at, map[string]any{}, tc.b)
					if (err == nil && equal) != tc.pass {
						t.Fatalf("stored headers equal=%v err=%v, want pass %v", equal, err, tc.pass)
					}
				})
			}
		})
		t.Run("stored-headers-observation", func(t *testing.T) {
			table, rowKey := "v0|request_keys", "idempotency_key=k-s"
			row := func(h map[string]any) r4TableRow {
				return r4TableRow{Key: rowKey, Columns: map[string]any{"path": "/api/v1/projects/P1/architecture-sources/sync", "status": json.Number("200"),
					"response": []any{map[string]any{"repo": "acme/widgets"}}, "headers": h}}
			}
			bHeaders := map[string]any{"Vary": wtobTestLines(mergedPrefer...), "successor value write recipients": wtobTestLines(knownEvent)}
			observation := func(fixture identifierWToBFixture) identifierWToBObservationCase {
				return identifierWToBObservationCase{Mode: compareWToB, Fixture: fixture,
					W: r4Observation{Role: "W", Tables: map[string][]r4TableRow{table: {row(map[string]any{})}}},
					B: r4Observation{Role: "B", Tables: map[string][]r4TableRow{table: {row(bHeaders)}}}}
			}
			for _, tc := range []struct {
				name    string
				fixture identifierWToBFixture
				pass    bool
			}{
				{"fixture-audience", identifierWToBFixture{Recipients: &expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{7}}}, true},
				{"other-audience", identifierWToBFixture{Recipients: &expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{8}}}, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					c := observation(tc.fixture)
					var rules identifierWToBRules
					if err := wtobWB4cObservation(&c, &rules); err != nil {
						t.Fatal(err)
					}
					equal, err := wtobTestApplyPaths(t, rules, r4TableLocation(table, rowKey, "headers").canonicalPath(), map[string]any{}, bHeaders)
					if (err == nil && equal) != tc.pass {
						t.Fatalf("stored headers equal=%v err=%v, want pass %v", equal, err, tc.pass)
					}
				})
			}
			t.Run("without-fixture", func(t *testing.T) {
				c := observation(identifierWToBFixture{})
				var rules identifierWToBRules
				if err := wtobWB4cObservation(&c, &rules); err == nil {
					t.Fatal("a stored audience binds to the fixture's recipients, which this case does not hold")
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
			{"marked-b-created", wtobTestCase(preferred.with(func(r *wtobTestRequest) { r.replay = wtobReplayBCreated }), w, envelope(wtobTestUnknown, mergedPrefer), knownFixture), wtobShapeEmptyOrArray, wtobTestBuilders(wtobWB4cAnswer, wtobWB4dAnswer), wtobTestFails},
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
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"refreshed-recipients", wtobTestCase(repeat, w, b(`{"key":"K-1","write_recipients":`+subscriberJSON+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), fixture), wtobShapeObject, wtobWB5Answer, wtobTestPasses},
			{"changed-member", wtobTestCase(repeat, w, b(`{"key":"K-2","write_recipients":`+subscriberJSON+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), fixture), wtobShapeObject, wtobWB5Answer, wtobTestFails},
			{"replay-header-missing", wtobTestCase(repeat, w, b(`{"key":"K-1","write_recipients":`+subscriberJSON+`}`+"\n", nil), fixture), wtobShapeObject, wtobWB5Answer, wtobTestFails},
			{"no-fixture", wtobTestCase(repeat, w, b(`{"key":"K-1","write_recipients":`+subscriberJSON+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeObject, wtobWB5Answer, wtobTestRefused},
			{"routed-session-is-wb1-alone", wtobTestCase(repeat, w, b(`{"key":"K-1","write_recipients":{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[42]}}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), routedFixture), wtobShapeObject, wtobWB5Answer, wtobTestRefused},
		})
		t.Run("reads", func(t *testing.T) {
			rules := wtobTestBuild(t, wtobTestCase(repeat, w, b(`{"key":"K-1","write_recipients":`+subscriberJSON+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), fixture), wtobShapeObject, wtobWB5Answer)
			if calls, requests := wtobTestTakenCalls(rules, 1, "listener"); !slices.Equal(calls, []int{0}) || requests != 1 {
				t.Fatalf("WB-5's refresh reads each topic subject of its stored events once: %v %d", calls, requests)
			}
		})
	})

	commentCreate := wtobTestKeyed(http.MethodPost, "/api/v1/issues/{key}/comments", "/api/v1/issues/K-1/comments", "k-c")
	statusChange := wtobTestKeyed(http.MethodPost, "/api/v1/issues/{key}/status-change", "/api/v1/issues/K-1/status-change", "k-s")
	recovered := func(r wtobTestRequest, origin identifierWToBReplay) wtobTestRequest {
		return r.with(func(r *wtobTestRequest) { r.replay, r.origin = wtobReplayRecovered, origin })
	}
	statusW := `{"issue":{"key":"K-1"},"changed":true}`
	twoSubjects := map[int64][]string{42: {wtobTestSubjectKey, wtobTestSubjectProject}}

	knownReplay := func(t *testing.T, id string, build wtobTestBuilder, origin identifierWToBReplay) {
		r := recovered(commentCreate, origin)
		w := wtobTestAnswer(0, 201, `{"id":"c-1"}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed))
		b := func(body string, headers map[string][]string, reads ...map[string]any) identifierObservedAnswer {
			a := wtobTestAnswer(1, 201, body, headers)
			a.RequestEffects = wtobTestDelta(1, nil, map[string][]map[string]any{"listener": reads})
			return a
		}
		body := `{"id":"c-1","write_recipients":` + subscriberJSON + `}` + "\n"
		fixture := identifierWToBFixture{Recipients: &subscriberAudience, EventSubjects: twoSubjects}
		unknownFixture := identifierWToBFixture{Recipients: &expectedWriteRecipients{Known: false, Items: []expectedRecipientItem{}, EventIDs: []int64{}}}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"recovered", wtobTestCase(r, w, b(body, wtobTestHeaders("Idempotency-Replayed", replayed)), fixture), wtobShapeRecovered, build, wtobTestPasses},
			{"replay-header-missing", wtobTestCase(r, w, b(body, nil), fixture), wtobShapeRecovered, build, wtobTestFails},
			{"merged-vary", wtobTestCase(r, wtobTestAnswer(0, 201, `{"id":"c-1"}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed, "Vary", vary)), b(body, wtobTestHeaders("Idempotency-Replayed", replayed, "Vary", merged)), fixture), wtobShapeRecovered, build, wtobTestFails},
			{"unknown-audience", wtobTestCase(r, w, b(`{"id":"c-1","write_recipients":`+wtobTestUnknown+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), unknownFixture), wtobShapeRecovered, build, wtobTestRefused},
			{"reads-without-subjects", wtobTestCase(r, w, b(body, wtobTestHeaders("Idempotency-Replayed", replayed), wtobTestRead(wtobTestSubjectKey)), identifierWToBFixture{Recipients: &subscriberAudience}), wtobShapeRecovered, build, wtobTestRefused},
		})
		t.Run("reads", func(t *testing.T) {
			for _, tc := range []struct {
				name  string
				reads []map[string]any
				taken []int
			}{
				{"one-per-topic-subject", []map[string]any{wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectProject)}, []int{0, 1}},
				{"a-third-read", []map[string]any{wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectProject), wtobTestRead(wtobTestSubjectKey)}, []int{0, 1}},
				{"another-subject", []map[string]any{wtobTestRead("notifications.dispatch.issue.K-2.issue.updated")}, nil},
			} {
				t.Run(tc.name, func(t *testing.T) {
					rules := wtobTestBuild(t, wtobTestCase(r, w, b(body, wtobTestHeaders("Idempotency-Replayed", replayed), tc.reads...), fixture), wtobShapeRecovered, build)
					if calls, requests := wtobTestTakenCalls(rules, 1, "listener"); !slices.Equal(calls, tc.taken) || requests != int64(len(tc.taken)) {
						t.Fatalf("%s takes one read per topic subject of each event: calls %v requests %d, want %v", id, calls, requests, tc.taken)
					}
				})
			}
		})
	}

	t.Run("WB-6a", func(t *testing.T) {
		knownReplay(t, "WB-6a", wtobWB6aAnswer, wtobReplayBCreated)
		t.Run("structured-exceptions-status-change", func(t *testing.T) {
			r := recovered(statusChange, wtobReplayBCreated)
			w := wtobTestAnswer(0, 200, statusW+"\n", wtobTestHeaders("Idempotency-Replayed", replayed))
			b := wtobTestAnswer(1, 200, `{"issue":{"key":"K-1"},"changed":true,"write_recipients":{"known":true,"items":[],"event_ids":[42]}}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed))
			b.RequestEffects = wtobTestDelta(1, nil, map[string][]map[string]any{"listener": {wtobTestRead(wtobTestSubjectKey), wtobTestRead(wtobTestSubjectProject)}})
			c := wtobTestCase(r, w, b, identifierWToBFixture{
				AnswerRecipients: map[string]expectedWriteRecipients{"window:replay": {Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{42}}},
				EventSubjects:    twoSubjects,
			})
			c.Answer = "window:replay"
			wtobTestRunAnswers(t, []wtobTestAnswerCase{{"known-event", c, wtobShapeRecovered, wtobWB6aAnswer, wtobTestPasses}})
			rules := wtobTestBuild(t, c, wtobShapeRecovered, wtobWB6aAnswer)
			if calls, requests := wtobTestTakenCalls(rules, 1, "listener"); !slices.Equal(calls, []int{0, 1}) || requests != 2 {
				t.Fatalf("the replay reads the key-only and the project-keyed subject once each: %v %d", calls, requests)
			}
		})
	})

	t.Run("WB-6b", func(t *testing.T) {
		lost := statusChange.with(func(r *wtobTestRequest) { r.replay, r.origin = wtobReplayLostAnswer, wtobReplayBCreated })
		resumed := statusChange.with(func(r *wtobTestRequest) { r.replay, r.origin = wtobReplayResumed, wtobReplayBCreated })
		unknownBody := `{"issue":{"key":"K-1"},"changed":true,"write_recipients":` + wtobTestUnknown + `}` + "\n"
		knownBody := `{"issue":{"key":"K-1"},"changed":true,"write_recipients":{"known":true,"items":[],"event_ids":[42]}}` + "\n"
		wLost := wtobTestAnswer(0, 200, statusW+"\n", wtobTestHeaders("Idempotency-Replayed", replayed))
		wResumed := wtobTestAnswer(0, 200, statusW+"\n", nil)
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"lost-answer", wtobTestCase(lost, wLost, wtobTestAnswer(1, 200, unknownBody, wtobTestHeaders("Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeLostOrResumed, wtobWB6bAnswer, wtobTestPasses},
			{"resumed", wtobTestCase(resumed, wResumed, wtobTestAnswer(1, 200, unknownBody, nil), identifierWToBFixture{}), wtobShapeLostOrResumed, wtobWB6bAnswer, wtobTestPasses},
			{"known-audience", wtobTestCase(lost, wLost, wtobTestAnswer(1, 200, knownBody, wtobTestHeaders("Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeLostOrResumed, wtobWB6bAnswer, wtobTestFails},
			{"lost-answer-without-replay-header", wtobTestCase(lost, wtobTestAnswer(0, 200, statusW+"\n", nil), wtobTestAnswer(1, 200, unknownBody, nil), identifierWToBFixture{}), wtobShapeLostOrResumed, wtobWB6bAnswer, wtobTestFails},
			{"resumed-with-replay-header", wtobTestCase(resumed, wtobTestAnswer(0, 200, statusW+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), wtobTestAnswer(1, 200, unknownBody, wtobTestHeaders("Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeLostOrResumed, wtobWB6bAnswer, wtobTestFails},
		})
		t.Run("stored-answer", func(t *testing.T) {
			w := wResumed
			w.RequestEffects = wtobTestDelta(0, map[string][]r4TableRow{"request_keys": {wtobTestKeyRow("k-s", map[string]any{"response": identifierEffectPayload([]byte(statusW))})}}, nil)
			b := wtobTestAnswer(1, 200, unknownBody, nil)
			b.RequestEffects = wtobTestDelta(1, map[string][]r4TableRow{"request_keys": {wtobTestKeyRow("k-s", map[string]any{"response": identifierEffectPayload([]byte(strings.TrimSuffix(unknownBody, "\n")))})}}, nil)
			rules := wtobTestBuild(t, wtobTestCase(resumed, w, b, identifierWToBFixture{}), wtobShapeLostOrResumed, wtobWB6bAnswer)
			at := r4TableLocation("request_keys", "login=alice,idempotency_key=k-s", "after.response").canonicalPath()
			if equal, err := wtobTestApplyPaths(t, rules, at, w.RequestEffects.Tables["request_keys"][0].Columns["after"].(map[string]any)["response"],
				b.RequestEffects.Tables["request_keys"][0].Columns["after"].(map[string]any)["response"]); err != nil || !equal {
				t.Fatalf("the resumed row's stored answer differs only by the unknown audience: equal=%v err=%v", equal, err)
			}
		})
	})

	t.Run("WB-6c", func(t *testing.T) {
		knownReplay(t, "WB-6c", wtobWB6cAnswer, wtobReplayWCreated)
	})

	t.Run("WB-6d", func(t *testing.T) {
		r := recovered(statusChange, wtobReplayWCreated)
		w := wtobTestAnswer(0, 200, statusW+"\n", wtobTestHeaders("Idempotency-Replayed", replayed))
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"unknown-audience", wtobTestCase(r, w, wtobTestAnswer(1, 200, `{"issue":{"key":"K-1"},"changed":true,"write_recipients":`+wtobTestUnknown+`}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeRecovered, wtobWB6dAnswer, wtobTestPasses},
			{"known-audience", wtobTestCase(r, w, wtobTestAnswer(1, 200, `{"issue":{"key":"K-1"},"changed":true,"write_recipients":{"known":true,"items":[],"event_ids":[42]}}`+"\n", wtobTestHeaders("Idempotency-Replayed", replayed)), identifierWToBFixture{}), wtobShapeRecovered, wtobWB6dAnswer, wtobTestFails},
			{"replay-header-missing", wtobTestCase(r, w, wtobTestAnswer(1, 200, `{"issue":{"key":"K-1"},"changed":true,"write_recipients":`+wtobTestUnknown+`}`+"\n", nil), identifierWToBFixture{}), wtobShapeRecovered, wtobWB6dAnswer, wtobTestFails},
		})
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
		read := wtobTestUnkeyed(http.MethodGet, "/api/v1/issues/{key}/steps", "/api/v1/issues/K-1/steps")
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"omitted", wtobTestCase(step, w, b(`{"id":"s-1","answers":{},"profile":null,"generation":1}`+"\n"), identifierWToBFixture{}), wtobShapeObject, wtobWB7Answer, wtobTestPasses},
			{"omitted-not-null", wtobTestCase(step, w, b(`{"id":"s-1","answers":{},"profile":"x","generation":1}`+"\n"), identifierWToBFixture{}), wtobShapeObject, wtobWB7Answer, wtobTestFails},
			{"other-position", wtobTestCase(step, w, b(`{"id":"s-1","profile":null,"answers":{},"generation":1}`+"\n"), identifierWToBFixture{}), wtobShapeObject, wtobWB7Answer, wtobTestFails},
			{"valid", wtobTestCase(supplied("rebuilt"), w, b(`{"id":"s-1","answers":{},"profile":"rebuilt","generation":1}`+"\n"), identifierWToBFixture{}), wtobShapeObject, wtobWB7Answer, wtobTestPasses},
			{"invalid", wtobTestCase(supplied("has space"), w, wtobTestAnswer(1, 400, `{"code":"STEP_INPUT","error":"step input: profile \"has space\" is not an agent's text: printable ASCII with no space, from 1 to 128 characters"}`+"\n", nil), identifierWToBFixture{}), wtobShapeRefusal, wtobWB7Answer, wtobTestPasses},
			{"non-step-route", wtobTestCase(wtobTestUnkeyed(http.MethodPut, "/api/v1/issues/{key}", "/api/v1/issues/K-1"), w, b(`{"id":"s-1","answers":{},"profile":null,"generation":1}`+"\n"), identifierWToBFixture{}), wtobShapeObject, wtobWB7Answer, wtobTestNoRule},
			{"read", wtobTestCase(read, wtobTestAnswer(0, 200, `[{"id":"s-1","answers":{},"generation":1}]`+"\n", nil), wtobTestAnswer(1, 200, `[{"id":"s-1","answers":{},"profile":null,"generation":1}]`+"\n", nil), identifierWToBFixture{}), wtobShapeNone, wtobWB7Answer, wtobTestPasses},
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
		b := func(status int, body string, original string) identifierObservedAnswer {
			a := wtobTestAnswer(1, status, body, nil)
			calls := map[string][]map[string]any{"listener": {}}
			if original != "" {
				calls["listener"] = []map[string]any{wtobTestCall(http.MethodGet, "/v1/sessions/"+original+"/successors", 200)}
			}
			a.RequestEffects = wtobTestDelta(1, nil, calls)
			return a
		}
		pending := `{"code":"ENVOY_UNAVAILABLE","error":"the Envoy listener cannot yet read which sessions replaced ses-orig, so Dispatch cannot tell whether this session may answer this delivery"}` + "\n"
		failed := `{"code":"ENVOY_UNAVAILABLE","error":"the Envoy listener did not say which sessions replaced ses-orig, so Dispatch cannot tell whether this session may answer this delivery: envoy listener unavailable: GET /v1/sessions/ses-orig/successors returned 503: envoy: the message bus did not answer"}` + "\n"
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"no-replacement", wtobTestCase(read, w, b(403, `{"code":"THREAD_FORBIDDEN","error":"session ses-caller is not in this direct conversation and did not replace its original recipient"}`+"\n", ""), identifierWToBFixture{}), wtobShapeNone, wtobWB8Answer, wtobTestPasses},
			{"no-replacement-other-text", wtobTestCase(read, w, b(403, `{"code":"THREAD_FORBIDDEN","error":"session ses-caller may not read this"}`+"\n", ""), identifierWToBFixture{}), wtobShapeNone, wtobWB8Answer, wtobTestFails},
			{"confirmed-replacement", wtobTestCase(read, w, b(200, `{"message":{"id":"m-1"},"replies":[],"replaced_session":"ses-orig"}`+"\n", "ses-orig"), identifierWToBFixture{}), wtobShapeNone, wtobWB8Answer, wtobTestPasses},
			{"confirmed-replacement-extra-member", wtobTestCase(read, w, b(200, `{"message":{"id":"m-1"},"replies":[],"replaced_session":"ses-orig","x":1}`+"\n", "ses-orig"), identifierWToBFixture{}), wtobShapeNone, wtobWB8Answer, wtobTestFails},
			{"pending-read", wtobTestCase(read, w, b(503, pending, "ses-orig"), identifierWToBFixture{}), wtobShapeNone, wtobWB8Answer, wtobTestPasses},
			{"listener-503", wtobTestCase(read, w, b(503, failed, "ses-orig"), identifierWToBFixture{}), wtobShapeNone, wtobWB8Answer, wtobTestPasses},
			{"pending-read-of-another-session", wtobTestCase(read, w, b(503, pending, "ses-other"), identifierWToBFixture{}), wtobShapeNone, wtobWB8Answer, wtobTestFails},
			{"no-successor-read", wtobTestCase(read, w, b(503, pending, ""), identifierWToBFixture{}), wtobShapeNone, wtobWB8Answer, wtobTestRefused},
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
		freshRead := b(503, `{"code":"ENVOY_UNAVAILABLE","error":"envoy listener unavailable: GET /v1/sessions?include=unresponsive returned 503: envoy: the message bus did not answer"}`+"\n")
		freshRead.RequestEffects = wtobTestDelta(1, nil, map[string][]map[string]any{"listener": {wtobTestCall(http.MethodGet, "/v1/sessions", 503)}})
		silenceOnFreshRead := b(503, `{"code":"ENVOY_UNAVAILABLE","error":"`+wtobListenerSilenceText+`"}`+"\n")
		silenceOnFreshRead.RequestEffects = freshRead.RequestEffects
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
			{"unavailable-stored-silence", wtobTestCase(states, w, b(503, `{"code":"ENVOY_UNAVAILABLE","error":"`+wtobListenerSilenceText+`"}`+"\n"), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestPasses},
			{"unavailable-fresh-read", wtobTestCase(states, w, freshRead, roster), wtobShapeNone, wtobWB9aAnswer, wtobTestPasses},
			{"unavailable-silence-on-a-fresh-read", wtobTestCase(states, w, silenceOnFreshRead, roster), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
			{"unavailable-request-ended", wtobTestCase(states, w, b(503, `{"code":"ENVOY_UNAVAILABLE","error":"envoy listener unavailable: context canceled"}`+"\n"), roster), wtobShapeNone, wtobWB9aAnswer, wtobTestFails},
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
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"inbox", wtobTestCase(inbox, wtobTestAnswer(0, 200, body, nil), tagged(computeBodyETag([]byte(body))), identifierWToBFixture{}), wtobShapeNone, wtobWB9bAnswer, wtobTestPasses},
			{"weak-tag", wtobTestCase(inbox, wtobTestAnswer(0, 200, body, nil), tagged("W/"+computeBodyETag([]byte(body))), identifierWToBFixture{}), wtobShapeNone, wtobWB9bAnswer, wtobTestFails},
			{"new-route", wtobTestCase(states, wNoRoute, countAnswer(computeBodyETag([]byte(countBody))), identifierWToBFixture{WaitingCount: &count}), wtobShapeNone, both, wtobTestPasses},
			{"tag-of-w-body", wtobTestCase(states, wNoRoute, countAnswer(computeBodyETag(wNoRoute.Body)), identifierWToBFixture{WaitingCount: &count}), wtobShapeNone, both, wtobTestFails},
			{"cache-control-on-a-403", wtobTestCase(inbox, wtobTestAnswer(0, 403, `{"code":"X","error":"y"}`+"\n", nil), wtobTestAnswer(1, 403, `{"code":"X","error":"y"}`+"\n", wtobTestHeaders("Cache-Control", []string{"private, no-cache"})), identifierWToBFixture{}), wtobShapeNone, wtobWB9bAnswer, wtobTestNoRule},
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
	writeEvent := func(a identifierObservedAnswer, rows map[string][]r4TableRow) identifierObservedAnswer {
		if rows == nil {
			rows = map[string][]r4TableRow{}
		}
		rows["events"] = []r4TableRow{wtobTestEvent(7, "suggestion.accepted", nil, wtobTestSubjectKey)}
		a.RequestEffects = wtobTestDelta(1, rows, nil)
		return a
	}
	knownEvent := `{"known":true,"items":[],"event_ids":[7]}`

	t.Run("WB-11a", func(t *testing.T) {
		accept := agentWrite(http.MethodPost, "/api/v1/comments/{id}/accept", "/api/v1/comments/c-1/accept", "ses-a")
		reopen := agentWrite(http.MethodPost, "/api/v1/comments/{id}/reopen", "/api/v1/comments/c-1/reopen", "ses-a")
		only := agentWrite(http.MethodPost, "/api/v1/comments/{id}/accept", "/api/v1/comments/c-1/accept", "\r")
		actor := map[string]any{"kind": "session", "id": "ses-a"}
		commentRow := func(decided bool) map[string][]r4TableRow {
			after := map[string]any{"id": "c-1", "issue_key": "K-1", "artifact_id": nil, "author": map[string]any{"kind": "user", "id": "alice"}, "body": "b",
				"anchor": nil, "reply_to": nil, "answers": nil, "ask_id": nil, "turn": nil, "resolved": false, "resolved_by": nil, "resolved_at": nil,
				"edited_at": nil, "deleted_at": nil, "deleted_by": nil, "suggestion": map[string]any{"accepted": true, "replace_with": "omega"},
				"created_at": "2026-12-17T07:00:00+00:00", "replies_to_block": nil}
			if decided {
				after["anchor"], after["resolved"], after["resolved_by"], after["resolved_at"] = map[string]any{"block": "b-1"}, true, actor, "2026-12-17T08:00:06.5+00:00"
			}
			return map[string][]r4TableRow{"comments": {{Key: "id=c-1", Columns: map[string]any{"operation": "changed", "after": after}}}}
		}
		comment := func(decided bool, extra string) string {
			anchor, resolved, by, at, lost := "null", "false", "null", "null", ""
			if decided {
				anchor, resolved, by, at, lost = `{"block":"b-1"}`, "true", `{"kind":"session","id":"ses-a"}`, `"2026-12-17T08:00:06.5Z"`, `,"lost":false`
			}
			return `{"id":"c-1","issue_key":"K-1","artifact_id":null,"author":{"kind":"user","id":"alice"},"body":"b","anchor":` + anchor +
				`,"reply_to":null,"answers":null,"ask_id":null,"turn":null,"resolved":` + resolved + `,"resolved_by":` + by + `,"resolved_at":` + at +
				`,"edited_at":null,"deleted_at":null,"deleted_by":null,"suggestion":{"accepted":true,"replace_with":"omega"},"created_at":"2026-12-17T07:00:00Z"` +
				`,"mentions":[],"deliveries":[],"reply_block":null` + lost + extra + `,"write_recipients":` + knownEvent + `}` + "\n"
		}
		decided := func(body string, decidedRow bool, headers map[string][]string) identifierObservedAnswer {
			return writeEvent(wtobTestAnswer(1, 200, body, headers), commentRow(decidedRow))
		}
		rename := agentWrite(http.MethodPatch, "/api/v2/artifacts/{id}", "/api/v2/artifacts/d-1", "ses-a")
		artifactRow := map[string][]r4TableRow{"artifacts": {{Key: "id=d-1", Columns: map[string]any{"operation": "changed", "after": map[string]any{
			"id": "d-1", "issue_key": "K-1", "project_key": "P1", "session_id": nil, "ref_key": "K-1/doc", "slug": "doc", "name": "New", "kind": "doc",
			"is_primary": false, "created_by": map[string]any{"kind": "user", "id": "alice"}, "created_at": "2026-12-17T07:00:00+00:00",
		}}}}}
		document := func(versionCount int) string {
			return `{"id":"d-1","issue_key":"K-1","project":"P1","session_id":null,"ref_key":"K-1/doc","slug":"doc","name":"New","kind":"doc","primary":false,` +
				`"created_by":{"kind":"user","id":"alice"},"created_at":"2026-12-17T07:00:00Z","versions":[{"number":1}],` +
				`"approval":{"carries_version":null,"latest_version":1,"state":"draft"},"latest_version":1,"latest_version_at":"2026-12-17T07:00:00Z",` +
				`"latest_version_size":28,"unsettled":null,"version_count":` + strconv.Itoa(versionCount) + `,"write_recipients":` + knownEvent + `}` + "\n"
		}
		preferred := accept.with(func(r *wtobTestRequest) { r.prefer = true })
		keyedOnly := only.with(func(r *wtobTestRequest) { r.key, r.replay = "k-o", wtobReplayFresh })
		actorKind := wtobTestAnswer(1, 400, `{"code":"ACTOR_KIND","error":"`+wtobActorKindText+`"}`+"\n", wtobTestHeaders("Vary", vary))
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"accept", wtobTestCase(accept, scopeRefusal(403), decided(comment(true, ""), true, wtobTestHeaders("Vary", vary)), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
			{"accept-preferred", wtobTestCase(preferred, scopeRefusal(403), decided(comment(true, ""), true, wtobTestHeaders("Vary", vary)), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
			{"reopen", wtobTestCase(reopen, scopeRefusal(403), decided(comment(false, ""), false, wtobTestHeaders("Vary", vary)), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
			{"member-not-its-row", wtobTestCase(accept, scopeRefusal(403), decided(strings.Replace(comment(true, ""), `"body":"b"`, `"body":"c"`, 1), true, wtobTestHeaders("Vary", vary)), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"member-outside-the-object", wtobTestCase(accept, scopeRefusal(403), decided(comment(true, `,"x":1`), true, wtobTestHeaders("Vary", vary)), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"reopen-with-resolution", wtobTestCase(reopen, scopeRefusal(403), decided(strings.Replace(comment(true, ""), `,"lost":false`, "", 1), true, wtobTestHeaders("Vary", vary)), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"recipient-item", wtobTestCase(accept, scopeRefusal(403), decided(strings.Replace(comment(true, ""), knownEvent, `{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[7]}`, 1), true, wtobTestHeaders("Vary", vary)), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"challenge-on-b", wtobTestCase(accept, scopeRefusal(403), decided(comment(true, ""), true, wtobTestHeaders("Vary", vary, "Www-Authenticate", []string{wtobTestScopeChallenge})), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"rename", wtobTestCase(rename, scopeRefusal(403), writeEvent(wtobTestAnswer(1, 200, document(1), wtobTestHeaders("Vary", vary)), artifactRow), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
			{"rename-version-count", wtobTestCase(rename, scopeRefusal(403), writeEvent(wtobTestAnswer(1, 200, document(2), wtobTestHeaders("Vary", vary)), artifactRow), identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestFails},
			{"only-form", wtobTestCase(only, scopeRefusal(403), actorKind, identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestPasses},
			{"actor-kind-on-a-session-actor", wtobTestCase(accept, scopeRefusal(403), actorKind, identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB11aAnswer, wtobTestNoRule},
			{"keyed-only-form", wtobTestCase(keyedOnly, scopeRefusal(403), wtobTestAnswer(1, 400, `{"code":"ACTOR_KIND","error":"`+wtobActorKindText+`"}`+"\n", wtobTestHeaders("Vary", merged)), identifierWToBFixture{}), wtobShapeGap, wtobWB11aAnswer, wtobTestNoRule},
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
			return `{"approval":{"carries_version":null,"latest_version":1,"state":"draft"},"kind":"doc","name":"Doc","primary":false,"project":"P1",` +
				`"ref_key":"K-1/doc","session_id":null,"slug":"doc","versions":[{"number":1}],"created_by":{"kind":"user","id":"alice"},` +
				`"created_at":"2026-12-17T07:00:00Z","id":"` + id + `","issue_key":"K-1"` + extra + `,"write_recipients":` + knownEvent + `}` + "\n"
		}
		restored := func(body string, lines []string) identifierObservedAnswer {
			return writeEvent(wtobTestAnswer(1, 200, body, wtobTestHeaders("Vary", lines, "Link", link)), nil)
		}
		fixture := identifierWToBFixture{Project: "P1"}
		keyed := restore.with(func(r *wtobTestRequest) { r.key, r.replay = "k-r", wtobReplayFresh })
		only := agentWrite(http.MethodPost, "/api/v1/artifacts/{id}/restores", "/api/v1/artifacts/d-1/restores", "\r")
		actorKind := func(lines []string) identifierObservedAnswer {
			return wtobTestAnswer(1, 400, `{"code":"ACTOR_KIND","error":"`+wtobActorKindText+`"}`+"\n", wtobTestHeaders("Vary", lines, "Link", link))
		}
		wtobTestRunAnswers(t, []wtobTestAnswerCase{
			{"restore", wtobTestCase(restore, wNoRoute, restored(document("d-1", ""), vary), fixture), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestPasses},
			{"restore-preferred", wtobTestCase(restore.with(func(r *wtobTestRequest) { r.prefer = true }), wNoRoute, restored(document("d-1", ""), vary), fixture), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestPasses},
			{"keyed-restore", wtobTestCase(keyed, wNoRoute, restored(document("d-1", ""), merged), fixture), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestPasses},
			{"member-outside-the-set", wtobTestCase(restore, wNoRoute, restored(document("d-1", `,"role":"spec"`), vary), fixture), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestFails},
			{"another-document", wtobTestCase(restore, wNoRoute, restored(document("d-2", ""), vary), fixture), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestFails},
			{"unkeyed-merged-vary", wtobTestCase(restore, wNoRoute, restored(document("d-1", ""), merged), fixture), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestFails},
			{"only-form", wtobTestCase(only, wNoRoute, actorKind(vary), fixture), wtobShapeRefusedWrite, wtobWB14aAnswer, wtobTestPasses},
			{"keyed-only-form", wtobTestCase(only.with(func(r *wtobTestRequest) { r.key, r.replay = "k-o", wtobReplayFresh }), wNoRoute, actorKind(merged), fixture), wtobShapeGap, wtobWB14aAnswer, wtobTestNoRule},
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
			{"keyed-delete", wtobTestCase(deletion.with(func(r *wtobTestRequest) { r.key, r.replay = "k-d", wtobReplayFresh }), scopeRefusal(403), deleted, identifierWToBFixture{}), wtobShapeRefusedWrite, wtobWB14bAnswer, wtobTestPasses},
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

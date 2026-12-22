package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The own-session removal of own-session-subscriber-controls/v1-issues/person-scope's ordinary step
// as census 21 recorded it (r02-get, run 20261220T191643Z-eaff8cee8ce5-0002, private request effects
// b7ed98c7cc45ed8e): the issue, its project, the removed session, W's person actor and B's session
// actor, each as its side's outbox wrote it in the envelope.
const (
	wtobV3OwnIssue        = "ARB4C0C76E-1"
	wtobV3OwnProject      = "ARB4C0C76E"
	wtobV3OwnSession      = "ar1os-1-person-scope-ordinary"
	wtobV3OwnPerson       = `{"kind":"user","id":"ada@example.test","act":{"token_id":"e3861fc3-d631-48cb-aff6-a8bb7c15ba0c","token_name":"idref-person","scopes":["person"]},"proven":true}`
	wtobV3OwnSessionActor = `{"kind":"session","id":"ar1os-1-person-scope-ordinary","owner":"ada@example.test"}`
	wtobV3OwnDocument     = "224e5631-783d-4cc1-9172-e2359597642d"
	wtobV3OwnDocTopic     = "notifications.dispatch.document.ARC9DF59B6.own-3a5e97aa-md"
)

// wtobV3OwnSide is one build's removal: its events' actor and notify, their ids, the destinations
// of its subscription.removed, the subjects it publishes that event on, its envelope's
// source_session ("" for none), whether its publishes require the notification stream (WB-13), and
// the issue_sessions rows its window changed. win is its window.
type wtobV3OwnSide struct {
	win      identifierTimeWindow
	actor    string
	notify   bool
	ids      [2]int64
	dests    []string
	subjects []string
	source   string
	stream   bool
	sessions []r4TableRow
}

// wtobV3OwnRemoval is a subscriber removal of the session on route pattern at path, sent with cred,
// as each side recorded it; document is the removed document's id, "" on an issue route.
type wtobV3OwnRemoval struct {
	pattern, path, document, session string
	cred                             identifierCredentialKind
	w, b                             wtobV3OwnSide
}

// delta is one side's window: the removal's two events, its subscription.removed's publishes, and
// the issue_sessions table each side's capture reads, holding the rows its window changed; the
// events are created 100 and 110 ms into the window.
func (o wtobV3OwnRemoval) delta(side wtobV3OwnSide) *identifierRequestEffectDelta {
	created := [2]string{side.win.Start.Add(100 * time.Millisecond).Format(time.RFC3339Nano), side.win.Start.Add(110 * time.Millisecond).Format(time.RFC3339Nano)}
	topic, owners, project := "notifications.dispatch.issue."+wtobV3OwnIssue+".>", fmt.Sprintf(`"issue_key":%q,"artifact_id":null`, wtobV3OwnIssue), wtobV3OwnProject
	if o.document != "" {
		topic, owners, project = wtobV3OwnDocTopic+".>", fmt.Sprintf(`"issue_key":null,"artifact_id":%q`, o.document), "ARC9DF59B6"
	}
	var actor map[string]any
	if err := json.Unmarshal([]byte(side.actor), &actor); err != nil {
		panic(err)
	}
	by, err := json.Marshal(actor)
	if err != nil {
		panic(err)
	}
	payload := func(pending bool) string {
		extra := ""
		if !pending {
			extra = fmt.Sprintf(`,"request_event_id":%d`, side.ids[0])
		}
		return fmt.Sprintf(`{"by":%s,"pending":%t%s,"session_id":%q,"topics":[%q]}`, by, pending, extra, o.session, topic)
	}
	event := func(i int, kind string, pending bool, dests []string) string {
		published, err := json.Marshal(dests)
		if err != nil {
			panic(err)
		}
		return fmt.Sprintf(`{"id":%d,%s,"project_key":null,"seq":%d,"type":%q,"actor":%s,"notify":%t,"created_at":%q,"payload":%s,"published_destinations":%s}`,
			side.ids[i], owners, i+2, kind, side.actor, side.notify, created[i], payload(pending), published)
	}
	row := func(text string, id int64) r4TableRow {
		image, err := decodeStrictJSON([]byte(text))
		if err != nil {
			panic(err)
		}
		return wtobFxRow(fmt.Sprintf("id=%d", id), "added", nil, image.(map[string]any))
	}
	rows := []r4TableRow{row(event(0, "subscription.remove_requested", true, []string{}), side.ids[0]), row(event(1, "subscription.removed", false, side.dests), side.ids[1])}
	text := fmt.Sprintf(`{"id":%d,%s,"project":%q,"seq":3,"type":"subscription.removed","actor":%s,"notify":%t,"created_at":%q,"payload":%s,"quiet":false}`,
		side.ids[1], owners, project, side.actor, side.notify, created[1], payload(false))
	var notes []map[string]any
	for i, subject := range side.subjects {
		envelope := wtobFxOutbox(side.ids[1], subject, text)
		if side.source != "" {
			envelope["source_session"] = side.source
		}
		event := fmt.Sprintf("dispatch-%d", side.ids[1])
		headers := wtobFxHeaders("Nats-Msg-Id", bus.ForwardMsgID(event, subject))
		if side.stream {
			headers["Nats-Expected-Stream"] = []any{wtobFxNotificationStream}
		}
		notes = append(notes, wtobFxNote(int64(i+1), subject, envelope, headers))
	}
	tables := map[string][]r4TableRow{"events": rows, "issue_sessions": append([]r4TableRow{}, side.sessions...)}
	d := wtobFxDelta(side.win, tables, map[string][]map[string]any{"nats": notes}, map[string]int64{"nats_stream_head": int64(len(notes))})
	d.Projects = map[string]string{wtobV3OwnIssue: wtobV3OwnProject}
	return d
}

func (o wtobV3OwnRemoval) build() identifierWToBCase {
	return identifierWToBCase{Mode: compareWToB, CaseID: "own-session-subscriber-controls/v1-issues/person-scope/ordinary",
		W: wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, o.delta(o.w), nil),
		B: wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, o.delta(o.b), nil),
		Request: identifierWToBRequest{Method: http.MethodDelete, Pattern: o.pattern, Path: o.path,
			Body: []byte(fmt.Sprintf(`{"actor":{"id":%q,"kind":"session"}}`, o.session)), Credential: o.cred}}
}

// wtobV3OwnSessionRow is B's issue_sessions row of the removing session at at, as its window added it.
func wtobV3OwnSessionRow(issue, session string, at time.Time) r4TableRow {
	return wtobFxRow("issue_key="+issue+",session_id="+session, "added", nil,
		map[string]any{"first_at": at.Format(time.RFC3339Nano), "issue_key": issue, "session_id": session})
}

// wtobV3RecordedOwnRemoval is the recorded issue removal: W's events 6 and 7, published on the
// issue's key-only subject and the removed session's agent subject; B's 8 and 9, on the key-only and
// the project-keyed subject, with source_session and B's issue_sessions row at its first event.
func wtobV3RecordedOwnRemoval() wtobV3OwnRemoval {
	keyOnly := contracts.LegacyDispatchIssueSubject(wtobV3OwnIssue, "subscription.removed")
	project := contracts.DispatchIssueSubject(wtobV3OwnProject, wtobV3OwnIssue, "subscription.removed")
	agent := "notifications.agent." + wtobV3OwnSession
	return wtobV3OwnRemoval{
		pattern: "/api/v1/issues/{key}/subscribers/{session_id}", path: "/api/v1/issues/" + wtobV3OwnIssue + "/subscribers/" + wtobV3OwnSession,
		session: wtobV3OwnSession, cred: credPersonalPerson,
		w: wtobV3OwnSide{win: wtobFxLWin, actor: wtobV3OwnPerson, notify: true, ids: [2]int64{6, 7}, dests: []string{keyOnly, agent}, subjects: []string{keyOnly, agent}},
		b: wtobV3OwnSide{win: wtobFxRWin, actor: wtobV3OwnSessionActor, notify: false, ids: [2]int64{8, 9}, dests: []string{keyOnly, project}, subjects: []string{keyOnly, project},
			source: wtobV3OwnSession, stream: true,
			sessions: []r4TableRow{wtobV3OwnSessionRow(wtobV3OwnIssue, wtobV3OwnSession, wtobFxRWin.Start.Add(100*time.Millisecond))}},
	}
}

// wtobV3TestWB12e holds WB-12e to the own-session removals of own-session-subscriber-controls'
// person-scope steps as census 21 recorded them: the issue removal passes under WB-10a, WB-12d, WB-13
// and WB-12e, as does the document removal, which publishes on the document's subject alone; the
// same rules fail in B-to-H and without WB-12e; and each near miss fails by name.
func wtobV3TestWB12e(t *testing.T) {
	builders := []wtobFxBuilder{wtobWB10aAnswer, wtobWB12dAnswer, wtobWB12eAnswer, wtobWB13Answer}
	without := []wtobFxBuilder{wtobWB10aAnswer, wtobWB12dAnswer, wtobWB13Answer}
	recorded := wtobV3RecordedOwnRemoval()
	wtobFxExpect(t, "the recorded issue removal", true, wtobFxEffects(compareWToB, recorded.build(), builders...))
	wtobFxExpect(t, "the recorded issue removal in B-to-H", false, wtobFxEffects(compareBToH, recorded.build(), builders...))
	wtobV3ExpectNamed(t, "the recorded issue removal without WB-12e", "table:events", wtobFxEffects(compareWToB, recorded.build(), without...))

	document := recorded
	document.pattern, document.path, document.document = "/api/v1/artifacts/{id}/subscribers/{session_id}", "/api/v1/artifacts/"+wtobV3OwnDocument+"/subscribers/"+wtobV3OwnSession, wtobV3OwnDocument
	docSubject := wtobV3OwnDocTopic + ".subscription.removed"
	agent := "notifications.agent." + wtobV3OwnSession
	document.w.dests, document.w.subjects = []string{docSubject, agent}, []string{docSubject, agent}
	document.b.dests, document.b.subjects, document.b.sessions = []string{docSubject}, []string{docSubject}, nil
	wtobFxExpect(t, "the recorded document removal", true, wtobFxEffects(compareWToB, document.build(), builders...))
	wtobFxExpect(t, "the recorded document removal without WB-12e", false, wtobFxEffects(compareWToB, document.build(), without...))

	named := func(name string, edit func(o *wtobV3OwnRemoval)) {
		t.Helper()
		o := wtobV3RecordedOwnRemoval()
		edit(&o)
		wtobV3ExpectNamed(t, name, "WB-12e", wtobFxEffects(compareWToB, o.build(), builders...))
	}
	named("B's actor naming another session", func(o *wtobV3OwnRemoval) {
		o.b.actor = `{"kind":"session","id":"ar1os-1-person-scope-other","owner":"ada@example.test"}`
	})
	named("B's actor the person", func(o *wtobV3OwnRemoval) { o.b.actor = wtobV3OwnPerson })
	named("B's actor carrying an act", func(o *wtobV3OwnRemoval) {
		o.b.actor = `{"kind":"session","id":"ar1os-1-person-scope-ordinary","owner":"ada@example.test","act":{"session":"ar1os-1-person-scope-ordinary"}}`
	})
	named("B's actor carrying the proven mark", func(o *wtobV3OwnRemoval) {
		o.b.actor = `{"kind":"session","id":"ar1os-1-person-scope-ordinary","owner":"ada@example.test","proven":true}`
	})
	named("B's actor owned by another person", func(o *wtobV3OwnRemoval) {
		o.b.actor = `{"kind":"session","id":"ar1os-1-person-scope-ordinary","owner":"bob@example.test"}`
	})
	named("W's actor not the person", func(o *wtobV3OwnRemoval) { o.w.actor, o.w.notify = wtobV3OwnSessionActor, false })
	named("B's notify true", func(o *wtobV3OwnRemoval) { o.b.notify = true })
	named("a B copy on the agent subject", func(o *wtobV3OwnRemoval) {
		o.b.subjects = append(slices.Clone(o.b.subjects), "notifications.agent."+o.session)
	})
	named("no W copy on the agent subject", func(o *wtobV3OwnRemoval) { o.w.subjects = o.w.subjects[:1] })
	named("the agent subject in B's destinations", func(o *wtobV3OwnRemoval) {
		o.b.dests = append(slices.Clone(o.b.dests), "notifications.agent."+o.session)
	})
	named("an issue_sessions row of another issue", func(o *wtobV3OwnRemoval) {
		o.b.sessions = []r4TableRow{wtobV3OwnSessionRow("ARB4C0C76E-2", o.session, wtobFxRWin.Start.Add(100*time.Millisecond))}
	})
	named("an issue_sessions row of another session", func(o *wtobV3OwnRemoval) {
		o.b.sessions = []r4TableRow{wtobV3OwnSessionRow(wtobV3OwnIssue, "ar1os-1-person-scope-other", wtobFxRWin.Start.Add(100*time.Millisecond))}
	})
	named("an issue_sessions row at the removed event's time", func(o *wtobV3OwnRemoval) {
		o.b.sessions = []r4TableRow{wtobV3OwnSessionRow(wtobV3OwnIssue, o.session, wtobFxRWin.Start.Add(110*time.Millisecond))}
	})
	named("two issue_sessions rows", func(o *wtobV3OwnRemoval) {
		o.b.sessions = append(slices.Clone(o.b.sessions), wtobV3OwnSessionRow("ARB4C0C76E-2", o.session, wtobFxRWin.Start.Add(100*time.Millisecond)))
	})
	named("an issue_sessions row on W", func(o *wtobV3OwnRemoval) {
		o.w.sessions = []r4TableRow{wtobV3OwnSessionRow(wtobV3OwnIssue, o.session, wtobFxLWin.Start.Add(100*time.Millisecond))}
	})
	named("a source_session other than the path's session", func(o *wtobV3OwnRemoval) { o.b.source = "ar1os-1-person-scope-other" })
	named("a source_session on W", func(o *wtobV3OwnRemoval) { o.w.source = o.session })
	named("a changed issue_sessions row", func(o *wtobV3OwnRemoval) {
		at := wtobFxRWin.Start.Add(100 * time.Millisecond).Format(time.RFC3339Nano)
		o.b.sessions = []r4TableRow{wtobFxRow("issue_key="+wtobV3OwnIssue+",session_id="+o.session, "changed",
			map[string]any{"first_at": wtobFxRWin.End.Format(time.RFC3339Nano), "issue_key": wtobV3OwnIssue, "session_id": o.session},
			map[string]any{"first_at": at, "issue_key": wtobV3OwnIssue, "session_id": o.session})}
	})

	unnamed := func(name, at string, edit func(o *wtobV3OwnRemoval), after func(c *identifierWToBCase)) {
		t.Helper()
		o := wtobV3RecordedOwnRemoval()
		edit(&o)
		c := o.build()
		if after != nil {
			after(&c)
		}
		wtobV3ExpectNamed(t, name, at, wtobFxEffects(compareWToB, c, builders...))
	}
	keep := func(*wtobV3OwnRemoval) {}
	unnamed("another member of B's event", "table:events", keep, func(c *identifierWToBCase) {
		row := c.B.RequestEffects.Tables["events"][1]
		after := maps.Clone(wtobFxImage(row, "after"))
		payload := maps.Clone(after["payload"].(map[string]any))
		payload["pending"] = true
		after["payload"] = payload
		c.B.RequestEffects.Tables["events"][1] = wtobFxRow(row.Key, "added", nil, after)
	})
	unnamed("a browser's cookie", "table:events", func(o *wtobV3OwnRemoval) { o.cred = credPersonCookie }, nil)
	unnamed("a token without the person scope", "table:events", func(o *wtobV3OwnRemoval) { o.cred = credSharedAgent }, nil)
	unnamed("a body actor other than the path's session", "table:events", func(o *wtobV3OwnRemoval) {
		o.path = "/api/v1/issues/" + wtobV3OwnIssue + "/subscribers/ar1os-1-person-scope-other"
	}, nil)
	unnamed("the same difference on an ask's follower removal", "table:events", func(o *wtobV3OwnRemoval) {
		o.pattern, o.path = "/api/v1/asks/{id}/followers/{session_id}", "/api/v1/asks/a-1/followers/"+o.session
	}, nil)
	unnamed("B's row in another table", "graph_tuples", func(o *wtobV3OwnRemoval) { o.b.sessions = nil }, func(c *identifierWToBCase) {
		c.B.RequestEffects.Tables["graph_tuples"] = []r4TableRow{wtobV3OwnSessionRow(wtobV3OwnIssue, wtobV3OwnSession, wtobFxRWin.Start.Add(100*time.Millisecond))}
	})
}

// wtobV3OwnRepeatRequest is the keyed own removal of own-session-subscriber-controls/v2-issues and
// its same-key replay, as the case sends it: cred's token, the path's session as the body's actor,
// and the key B created on the case's ordinary-keyed step (run 20261220T191643Z-eaff8cee8ce5-0002).
func wtobV3OwnRepeatRequest(cred identifierCredentialKind, session, key string) wtobTestRequest {
	r := wtobTestKeyed(http.MethodDelete, "/api/v2/issues/{key}/subscribers/{session_id}", "/api/v2/issues/AR226B2AAF-1/subscribers/"+session, key)
	r.body, r.cred, r.replay, r.origin = fmt.Sprintf(`{"actor":{"id":%q,"kind":"session"}}`, session), cred, wtobReplayBCreated, wtobReplayBCreated
	return r
}

const wtobV3OwnLink = `</api/v2/openapi>; rel="service-desc"`

// wtobV3TestWB12bRepeat holds the WB-12b amendment to the replay of
// own-session-subscriber-controls/v2-issues/no-person-scope as census 21 recorded it (private
// answers 64cd30d7cfa91ef1): W's gate refuses the repeat 403 as it refused the first send, and B
// replays the 204 its key stored. Neither window holds an effect.
func wtobV3TestWB12bRepeat(t *testing.T) {
	const session, key = "ar1os-2-no-person-scope-keyed", "ar1os-2-no-person-scope-2184-keyed"
	repeat := wtobV3OwnRepeatRequest(credSharedAgent, session, key)
	w := wtobTestAnswer(0, 403, wtobScopeRefusalBytes, wtobTestHeaders("Vary", wtobVaryLines, "Www-Authenticate", []string{wtobTestScopeChallenge}, "Link", []string{wtobV3OwnLink}))
	b := func(headers ...any) identifierObservedAnswer {
		base := []any{"Vary", wtobVaryMergedPrefer, "Idempotency-Key", []string{key}, "Idempotency-Replayed", wtobReplayedLine, "Link", []string{wtobV3OwnLink}}
		return wtobTestAnswer(1, 204, "", wtobTestHeaders(append(base, headers...)...))
	}
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"the-recorded-replay", wtobTestCase(repeat, w, b(), identifierWToBFixture{}), wtobShapeRefusedWriteRepeat, wtobWB12bAnswer, wtobTestPasses},
		{"no-replay-mark-on-b", wtobTestCase(repeat, w, b("Idempotency-Replayed", nil), identifierWToBFixture{}), wtobShapeRefusedWriteRepeat, wtobWB12bAnswer, wtobTestFails},
		{"another-key-on-b", wtobTestCase(repeat, w, b("Idempotency-Key", []string{"ar1os-2-other"}), identifierWToBFixture{}), wtobShapeRefusedWriteRepeat, wtobWB12bAnswer, wtobTestFails},
		{"two-vary-lines-on-b", wtobTestCase(repeat, w, b("Vary", wtobVaryLines), identifierWToBFixture{}), wtobShapeRefusedWriteRepeat, wtobWB12bAnswer, wtobTestFails},
		{"wb-4b's-vary-on-b", wtobTestCase(repeat, w, b("Vary", wtobVaryMerged), identifierWToBFixture{}), wtobShapeRefusedWriteRepeat, wtobWB12bAnswer, wtobTestFails},
		{"the-challenge-on-b", wtobTestCase(repeat, w, b("Www-Authenticate", []string{wtobTestScopeChallenge}), identifierWToBFixture{}), wtobShapeRefusedWriteRepeat, wtobWB12bAnswer, wtobTestFails},
		{"another-w-refusal-text", wtobTestCase(repeat, wtobTestAnswer(0, 403, `{"code":"OAUTH_SCOPE_REQUIRED","error":"refused"}`+"\n", wtobTestHeaders("Vary", wtobVaryLines, "Www-Authenticate", []string{wtobTestScopeChallenge})), b(), identifierWToBFixture{}),
			wtobShapeNone, wtobWB12bAnswer, wtobTestNoRule},
		{"b's-stored-refusal-replayed", wtobTestCase(repeat, w, wtobTestAnswer(1, 404, `{"code":"SUBSCRIBER_NOT_FOUND","error":"`+wtobNotSubscribedText+`"}`+"\n",
			wtobTestHeaders("Vary", wtobVaryMerged, "Idempotency-Key", []string{key}, "Idempotency-Replayed", wtobReplayedLine)), identifierWToBFixture{}), wtobShapeGap, wtobWB12bAnswer, wtobTestNoRule},
		{"the-repeat-with-the-preference", wtobTestCase(repeat.with(func(r *wtobTestRequest) { r.prefer = true }), w, b(), identifierWToBFixture{}), wtobShapeGap, wtobWB12bAnswer, wtobTestNoRule},
		{"another-session's-removal", wtobTestCase(wtobV3OwnRepeatRequest(credSharedAgent, session, key).with(func(r *wtobTestRequest) {
			r.path = "/api/v2/issues/AR226B2AAF-1/subscribers/ar1os-2-other"
		}), w, b(), identifierWToBFixture{}), wtobShapeGap, wtobWB12bAnswer, wtobTestNoRule},
		{"a-repeat-of-wb-11a's-rename", wtobTestCase(wtobTestKeyed(http.MethodPatch, "/api/v2/artifacts/{id}", "/api/v2/artifacts/d-1", key).with(func(r *wtobTestRequest) {
			r.body, r.cred, r.replay, r.origin = `{"actor":{"id":"ses-a","kind":"session"},"name":"N"}`, credSharedAgent, wtobReplayBCreated, wtobReplayBCreated
		}), w, b(), identifierWToBFixture{}), wtobShapeGap, wtobWB12bAnswer, wtobTestNoRule},
	})
	wtobV3ExpectNoEffects(t, wtobTestCase(repeat, w, b(), identifierWToBFixture{}), wtobTestBuilders(wtobWB12bAnswer, wtobWB11bAnswer))
	if res := wtobTestCompare(w, b(), identifierWToBRules{}, compareWToB); res.Equal {
		t.Error("the recorded replay with no rule must fail")
	}
}

// wtobV3ExpectNoEffects holds a replay to the windows its entry states, none on either side: build
// gives c no path rule, take-out or error, so two empty windows compare equal, and an event, an
// interests read or a rewritten key row in B's window each fails, named.
func wtobV3ExpectNoEffects(t *testing.T, c identifierWToBCase, build wtobTestBuilder) {
	t.Helper()
	if rules, errs := wtobFxRules(c, wtobFxBuilder(build)); len(rules.Paths)+len(rules.TakeOuts)+len(errs) != 0 {
		t.Errorf("the replay's entry must state no effect: %d path rules, take-outs %+v, errors %v", len(rules.Paths), rules.TakeOuts, errs)
	}
	compare := func(edit func(d *identifierRequestEffectDelta)) identifierComparisonResult {
		w, b := wtobFxDelta(wtobFxLWin, nil, nil, nil), wtobFxDelta(wtobFxRWin, nil, nil, nil)
		if edit != nil {
			edit(b)
		}
		return wtobFxCompare(compareWToB, wtobFxNeutral(w, nil), wtobFxNeutral(b, nil), identifierWToBRules{}, nil)
	}
	wtobFxExpect(t, "two empty windows", true, compare(nil))
	wtobV3ExpectNamed(t, "an event in B's window", "table:events", compare(func(d *identifierRequestEffectDelta) {
		d.Tables["events"] = []r4TableRow{wtobFxRow("id=9", "added", nil, map[string]any{"id": wtobFxNum(9), "type": "subscription.removed"})}
	}))
	wtobV3ExpectNamed(t, "an interests read in B's window", "listener", compare(func(d *identifierRequestEffectDelta) {
		d.Calls["listener"] = []map[string]any{wtobFxInterestCall(contracts.LegacyDispatchIssueSubject("AR1574C85B-1", "subscription.removed"))}
		d.Probes["listener_requests"] = 1
	}))
	wtobV3ExpectNamed(t, "B's key row rewritten", "table:request_keys", compare(func(d *identifierRequestEffectDelta) {
		d.Tables["request_keys"] = []r4TableRow{wtobFxRow("login=ada,idempotency_key=k", "changed", map[string]any{"status": wtobFxNum(204)},
			map[string]any{"status": wtobFxNum(204), "committed_at": wtobFxRWin.Start.Format(time.RFC3339Nano)})}
	}))
}

// wtobV3TestWB4cReplay holds the WB-4c amendment to the replay of
// own-session-subscriber-controls/v2-issues/person-scope as census 21 recorded it (private answers
// d4d67152b46e3cbe): both builds replay their own keyed 204, and only Vary differs, W's two lines and
// B's one merged with Prefer. Neither window holds an effect.
func wtobV3TestWB4cReplay(t *testing.T) {
	const session, key = "ar1os-2-person-scope-keyed", "ar1os-2-person-scope-2320-keyed"
	repeat := wtobV3OwnRepeatRequest(credPersonalPerson, session, key)
	answer := func(side int, headers ...any) identifierObservedAnswer {
		vary := wtobVaryLines
		if side == 1 {
			vary = wtobVaryMergedPrefer
		}
		base := []any{"Vary", vary, "Idempotency-Key", []string{key}, "Idempotency-Replayed", wtobReplayedLine, "Link", []string{wtobV3OwnLink}}
		return wtobTestAnswer(side, 204, "", wtobTestHeaders(append(base, headers...)...))
	}
	w, b := answer(0), answer(1)
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"the-recorded-replay", wtobTestCase(repeat, w, b, identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestPasses},
		{"wb-4b's-vary-on-b", wtobTestCase(repeat, w, answer(1, "Vary", wtobVaryMerged), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestFails},
		{"two-vary-lines-on-b", wtobTestCase(repeat, w, answer(1, "Vary", wtobVaryLines), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestFails},
		{"prefer-on-a-line-of-its-own", wtobTestCase(repeat, w, answer(1, "Vary", []string{"Accept-Encoding", "Dispatch-Trees", "Prefer"}), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestFails},
		{"no-replay-mark-on-b", wtobTestCase(repeat, w, answer(1, "Idempotency-Replayed", nil), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestFails},
		{"no-replay-mark-on-w", wtobTestCase(repeat, answer(0, "Idempotency-Replayed", nil), b, identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestFails},
		{"a-content-type-on-b", wtobTestCase(repeat, w, answer(1, "Content-Type", []string{"application/json"}), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestFails},
		{"the-replay-with-the-preference", wtobTestCase(repeat.with(func(r *wtobTestRequest) { r.prefer = true }), w,
			wtobTestAnswer(1, 200, `{"value":null,"write_recipients":`+wtobTestKnownEmpty+`}`+"\n", wtobTestHeaders("Vary", wtobVaryMergedPrefer, "Idempotency-Replayed", wtobReplayedLine)),
			identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestNoRule},
		{"the-replay-of-a-bare-array", wtobTestCase(wtobTestKeyed(http.MethodPost, "/api/v1/projects/{key}/architecture-sources/sync", "/api/v1/projects/P/architecture-sources/sync", key).with(func(r *wtobTestRequest) {
			r.replay, r.origin = wtobReplayBCreated, wtobReplayBCreated
		}), wtobTestAnswer(0, 200, "[]\n", wtobTestHeaders("Vary", wtobVaryLines, "Idempotency-Replayed", wtobReplayedLine)),
			wtobTestAnswer(1, 200, "[]\n", wtobTestHeaders("Vary", wtobVaryMergedPrefer, "Idempotency-Replayed", wtobReplayedLine)), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestNoRule},
	})
	wtobV3ExpectNoEffects(t, wtobTestCase(repeat, w, b, identifierWToBFixture{}), wtobWB4cAnswer)
	if res := wtobTestCompare(w, b, identifierWToBRules{}, compareWToB); res.Equal {
		t.Error("the recorded replay with no rule must fail")
	}
}

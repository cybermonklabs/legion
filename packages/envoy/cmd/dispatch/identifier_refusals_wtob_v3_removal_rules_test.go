package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	wtobV3OwnIssue        = "ARB4C0C76E-1"
	wtobV3OwnProject      = "ARB4C0C76E"
	wtobV3OwnSession      = "ar1os-1-person-scope-ordinary"
	wtobV3OwnPerson       = `{"kind":"user","id":"ada@example.test","act":{"token_id":"e3861fc3-d631-48cb-aff6-a8bb7c15ba0c","token_name":"idref-person","scopes":["person"]},"proven":true}`
	wtobV3OwnSessionActor = `{"kind":"session","id":"ar1os-1-person-scope-ordinary","owner":"ada@example.test"}`
)

type wtobV3OwnSide struct {
	win      identifierTimeWindow
	actor    string
	notify   bool
	by       string
	document string
	ids      [2]int64
	dests    []string
	subjects []string
	source   string
	stream   bool
	sessions []r4TableRow
}

type wtobV3OwnRemoval struct {
	caseID, pattern, path, issue, project, docTopic, session string
	seq                                                      int
	cred                                                     identifierCredentialKind
	w, b                                                     wtobV3OwnSide
}

func (o wtobV3OwnRemoval) delta(side wtobV3OwnSide) *identifierRequestEffectDelta {
	created := [2]string{side.win.Start.Add(100 * time.Millisecond).Format(time.RFC3339Nano), side.win.Start.Add(110 * time.Millisecond).Format(time.RFC3339Nano)}
	topic, owners := "notifications.dispatch.issue."+o.issue+".>", fmt.Sprintf(`"issue_key":%q,"artifact_id":null`, o.issue)
	if o.docTopic != "" {
		topic, owners = o.docTopic+".>", fmt.Sprintf(`"issue_key":null,"artifact_id":%q`, side.document)
	}
	by := side.by
	if by == "" {
		by = side.actor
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
			side.ids[i], owners, o.seq+i, kind, side.actor, side.notify, created[i], payload(pending), published)
	}
	row := func(text string, id int64) r4TableRow {
		image, err := decodeStrictJSON([]byte(text))
		if err != nil {
			panic(err)
		}
		return wtobFxRow(fmt.Sprintf("id=%d", id), "added", nil, image.(map[string]any))
	}
	rows := []r4TableRow{row(event(0, "subscription.remove_requested", true, []string{}), side.ids[0]), row(event(1, "subscription.removed", false, side.dests), side.ids[1])}
	text := fmt.Sprintf(`{"id":%d,%s,"project":%q,"seq":%d,"type":"subscription.removed","actor":%s,"notify":%t,"created_at":%q,"payload":%s,"quiet":false}`,
		side.ids[1], owners, o.project, o.seq+1, side.actor, side.notify, created[1], payload(false))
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
	d.Projects = map[string]string{}
	if o.issue != "" {
		d.Projects[o.issue] = o.project
	}
	return d
}

func (o wtobV3OwnRemoval) build() identifierWToBCase {
	return identifierWToBCase{Mode: compareWToB, CaseID: o.caseID,
		W: wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, o.delta(o.w), nil),
		B: wtobFxAnswer(http.MethodDelete, http.StatusNoContent, "", nil, o.delta(o.b), nil),
		Request: identifierWToBRequest{Method: http.MethodDelete, Pattern: o.pattern, Path: o.path,
			Body: []byte(fmt.Sprintf(`{"actor":{"id":%q,"kind":"session"}}`, o.session)), Credential: o.cred}}
}

func (o wtobV3OwnRemoval) compare(t *testing.T, mode identifierComparisonMode, c identifierWToBCase, answers bool, builders ...wtobFxBuilder) identifierComparisonResult {
	t.Helper()
	rules, errs := wtobFxRules(c, builders...)
	cfg := identifierComparisonConfig{Mode: mode, IDBinder: newIdentifierIDBinder()}
	if o.docTopic != "" {
		if err := cfg.IDBinder.BindPair(o.w.document, o.b.document, "artifacts.id"); err != nil {
			t.Fatal(err)
		}
	}
	identifierWToBApply(&cfg, rules, errs)
	w, b := c.W, c.B
	if !answers {
		header := http.Header{}
		if key, ok := headerValuesCanonical(c.B.Header, "Idempotency-Key"); ok {
			header["Idempotency-Key"] = key
		}
		w, b = wtobFxNeutral(c.W.RequestEffects, nil), wtobFxNeutral(c.B.RequestEffects, header)
	}
	return compareIdentifierAnswersUnrecorded(w, b, cfg)
}

func wtobV3OwnSessionRow(issue, session string, at time.Time) r4TableRow {
	return wtobFxRow("issue_key="+issue+",session_id="+session, "added", nil,
		map[string]any{"first_at": at.Format(time.RFC3339Nano), "issue_key": issue, "session_id": session})
}

func wtobV3RecordedOwnRemoval() wtobV3OwnRemoval {
	return wtobV3IssueOwnRemoval("own-session-subscriber-controls/v1-issues/person-scope/ordinary", "/api/v1/issues/{key}/subscribers/{session_id}",
		wtobV3OwnIssue, wtobV3OwnProject, wtobV3OwnSession, 2, [2]int64{6, 7}, [2]int64{8, 9})
}

func wtobV3IssueOwnRemoval(caseID, pattern, issue, project, session string, seq int, wIDs, bIDs [2]int64) wtobV3OwnRemoval {
	keyOnly := contracts.LegacyDispatchIssueSubject(issue, "subscription.removed")
	projectKeyed := contracts.DispatchIssueSubject(project, issue, "subscription.removed")
	agent := "notifications.agent." + session
	return wtobV3OwnRemoval{
		caseID: caseID, pattern: pattern, path: strings.NewReplacer("{key}", issue, "{session_id}", session).Replace(pattern),
		issue: issue, project: project, session: session, seq: seq, cred: credPersonalPerson,
		w: wtobV3OwnSide{win: wtobFxLWin, actor: wtobV3OwnPerson, notify: true, ids: wIDs, dests: []string{keyOnly, agent}, subjects: []string{keyOnly, agent}},
		b: wtobV3OwnSide{win: wtobFxRWin, actor: fmt.Sprintf(`{"kind":"session","id":%q,"owner":"ada@example.test"}`, session), notify: false, ids: bIDs,
			dests: []string{keyOnly, projectKeyed}, subjects: []string{keyOnly, projectKeyed}, source: session, stream: true,
			sessions: []r4TableRow{wtobV3OwnSessionRow(issue, session, wtobFxRWin.Start.Add(100*time.Millisecond))}},
	}
}

func wtobV3DocumentOwnRemoval(caseID, pattern, project, docTopic, session, wDoc, bDoc string, seq int, wIDs, bIDs [2]int64) wtobV3OwnRemoval {
	docSubject := docTopic + ".subscription.removed"
	agent := "notifications.agent." + session
	return wtobV3OwnRemoval{
		caseID: caseID, pattern: pattern, path: strings.NewReplacer("{id}", wDoc, "{session_id}", session).Replace(pattern),
		project: project, docTopic: docTopic, session: session, seq: seq, cred: credPersonalPerson,
		w: wtobV3OwnSide{win: wtobFxLWin, actor: wtobV3OwnPerson, notify: true, document: wDoc, ids: wIDs, dests: []string{docSubject, agent}, subjects: []string{docSubject, agent}},
		b: wtobV3OwnSide{win: wtobFxRWin, actor: fmt.Sprintf(`{"kind":"session","id":%q,"owner":"ada@example.test"}`, session), notify: false, document: bDoc, ids: bIDs,
			dests: []string{docSubject}, subjects: []string{docSubject}, source: session, stream: true},
	}
}

func wtobV3KeyedOwnRemoval(o wtobV3OwnRemoval, key string) identifierWToBCase {
	c := o.build()
	c.Request.IdempotencyKey = key
	keyRow := func(headers map[string]any) r4TableRow {
		return wtobFxRow("login=ada@example.test,idempotency_key="+key, "added", nil, map[string]any{"idempotency_key": key, "status": wtobFxNum(204), "headers": headers})
	}
	c.W.RequestEffects.Tables["request_keys"] = []r4TableRow{keyRow(map[string]any{})}
	c.B.RequestEffects.Tables["request_keys"] = []r4TableRow{keyRow(map[string]any{
		"Idempotency-Key": wtobTestLines(key), "Link": wtobTestLines(wtobLinkV2ServiceDesc), "Vary": wtobTestLines(wtobVaryMergedPrefer...),
		"X-Content-Type-Options": wtobTestLines("nosniff"), wtobPrivateRecipients: wtobTestLines(fmt.Sprintf(`{"known":true,"items":[],"event_ids":[%d]}`, o.b.ids[1])),
	})}
	removal := func() []map[string]any {
		return []map[string]any{wtobFxListenerCall(http.MethodGet, "/v1/interests/"+o.session, nil), wtobFxListenerCall(http.MethodPost, "/v1/interests/unsubscribe", nil)}
	}
	c.W.RequestEffects.Calls["listener"] = removal()
	c.W.RequestEffects.Probes["listener_requests"] = 2
	reads := removal()
	for _, subject := range o.b.dests {
		if strings.HasPrefix(subject, "notifications.dispatch.") {
			reads = append(reads, wtobFxInterestCall(subject))
		}
	}
	c.B.RequestEffects.Calls["listener"] = reads
	c.B.RequestEffects.Probes["listener_requests"] = int64(len(reads))
	header := func(vary []string) http.Header {
		return http.Header{"Vary": vary, "Idempotency-Key": {key}, "Link": {wtobLinkV2ServiceDesc}, "X-Content-Type-Options": {"nosniff"}}
	}
	c.W.Header, c.B.Header = header(wtobVaryLines), header(wtobVaryMergedPrefer)
	c.Fixture = identifierWToBFixture{Predicted: map[string]identifierWToBPrediction{"": wtobPredictEvents(wtobPredictedEventOf("subscription.removed"))}}
	return c
}

func wtobV3TestWB12e(t *testing.T) {
	builders := []wtobFxBuilder{wtobWB10aAnswer, wtobWB12dAnswer, wtobWB12eAnswer, wtobWB13Answer}
	type rule struct {
		id    string
		build wtobFxBuilder
	}
	wb4a, wb4c, wb10a, wb12d, wb12e, wb13 := rule{"WB-4a", wtobWB4aAnswer}, rule{"WB-4c", wtobWB4cAnswer}, rule{"WB-10a", wtobWB10aAnswer},
		rule{"WB-12d", wtobWB12dAnswer}, rule{"WB-12e", wtobWB12eAnswer}, rule{"WB-13", wtobWB13Answer}
	all := []rule{wb4a, wb4c, wb10a, wb12d, wb12e, wb13}
	without := func(rules []rule, id string) []wtobFxBuilder {
		var out []wtobFxBuilder
		for _, r := range rules {
			if r.id != id {
				out = append(out, r.build)
			}
		}
		return out
	}
	recorded := wtobV3RecordedOwnRemoval()
	const v2Issue, v2Project = "AR1574C85B-1", "AR1574C85B"
	const v2Doc, v2DocW, v2DocB = "notifications.dispatch.document.AR01C3EAAF.own-de2efdb2-md", "d5d56251-8dfb-45c3-860f-6d481489501a", "d1288586-5451-4b5f-bcac-0891238e65cf"
	issueKeyed := wtobV3IssueOwnRemoval("own-session-subscriber-controls/v2-issues/person-scope/ordinary-keyed",
		"/api/v2/issues/{key}/subscribers/{session_id}", v2Issue, v2Project, "ar1os-2-person-scope-keyed", 4, [2]int64{14, 15}, [2]int64{20, 21})
	documentKeyed := wtobV3DocumentOwnRemoval("own-session-subscriber-controls/v2-artifacts/person-scope/ordinary-keyed",
		"/api/v2/artifacts/{id}/subscribers/{session_id}", "AR01C3EAAF", v2Doc, "ar1os-4-person-scope-keyed", v2DocW, v2DocB, 4, [2]int64{28, 29}, [2]int64{40, 41})
	for _, tc := range []struct {
		name    string
		o       wtobV3OwnRemoval
		c       identifierWToBCase
		answers bool
		needs   []rule
	}{
		{name: "the recorded v1 issue removal (b7ed98c7cc45ed8e)", o: recorded, needs: []rule{wb10a, wb12e, wb13}},
		{name: "the recorded v1 document removal (fa3f20e660223987)", o: wtobV3DocumentOwnRemoval("own-session-subscriber-controls/v1-artifacts/person-scope/ordinary",
			"/api/v1/artifacts/{id}/subscribers/{session_id}", "ARC9DF59B6", "notifications.dispatch.document.ARC9DF59B6.own-3a5e97aa-md", "ar1os-3-person-scope-ordinary",
			"224e5631-783d-4cc1-9172-e2359597642d", "dd58a410-668a-4f2c-b348-cefb4f6d9b56", 2, [2]int64{20, 21}, [2]int64{28, 29}), needs: []rule{wb12e, wb13}},
		{name: "the recorded v2 issue removal (ccf0d65312554a1f)", o: wtobV3IssueOwnRemoval("own-session-subscriber-controls/v2-issues/person-scope/ordinary",
			"/api/v2/issues/{key}/subscribers/{session_id}", v2Issue, v2Project, "ar1os-2-person-scope-ordinary", 2, [2]int64{12, 13}, [2]int64{18, 19}), needs: []rule{wb10a, wb12e, wb13}},
		{name: "the recorded v2 document removal (6a838565492e9ee5)", o: wtobV3DocumentOwnRemoval("own-session-subscriber-controls/v2-artifacts/person-scope/ordinary",
			"/api/v2/artifacts/{id}/subscribers/{session_id}", "AR01C3EAAF", v2Doc, "ar1os-4-person-scope-ordinary", v2DocW, v2DocB, 2, [2]int64{26, 27}, [2]int64{38, 39}), needs: []rule{wb12e, wb13}},
		{name: "the recorded keyed v2 issue removal (11d8304cc0f8f50a)", o: issueKeyed, c: wtobV3KeyedOwnRemoval(issueKeyed, "ar1os-2-person-scope-2320-keyed"), answers: true,
			needs: []rule{wb4a, wb4c, wb10a, wb12e, wb13}},
		{name: "the recorded keyed v2 document removal (df5438bd2c4ec66e)", o: documentKeyed, c: wtobV3KeyedOwnRemoval(documentKeyed, "ar1os-4-person-scope-2834-keyed"), answers: true,
			needs: []rule{wb4a, wb4c, wb12e, wb13}},
	} {
		c := tc.c
		if !tc.answers {
			c = tc.o.build()
		}
		wtobFxExpect(t, tc.name, true, tc.o.compare(t, compareWToB, c, tc.answers, without(tc.needs, "")...))
		wtobFxExpect(t, tc.name+" beside the rules it does not need", true, tc.o.compare(t, compareWToB, c, tc.answers, without(all, "")...))
		wtobFxExpect(t, tc.name+" in B-to-H", false, tc.o.compare(t, compareBToH, c, tc.answers, without(tc.needs, "")...))
		for _, r := range tc.needs {
			res := tc.o.compare(t, compareWToB, c, tc.answers, without(tc.needs, r.id)...)
			if r.id == "WB-12e" {
				wtobV3ExpectNamed(t, tc.name+" without WB-12e", "table:events", res)
				continue
			}
			wtobFxExpect(t, tc.name+" without "+r.id, false, res)
		}
	}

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
	named("W's act naming a session, as a session parameter gives it", func(o *wtobV3OwnRemoval) {
		o.w.actor = `{"kind":"user","id":"ada@example.test","act":{"token_id":"e3861fc3-d631-48cb-aff6-a8bb7c15ba0c","token_name":"idref-person","scopes":["person"],"session":"ar1os-1-person-scope-ordinary"},"proven":true}`
	})
	named("B's notify true", func(o *wtobV3OwnRemoval) { o.b.notify = true })
	named("B's payload.by another session", func(o *wtobV3OwnRemoval) {
		o.b.by = `{"kind":"session","id":"ar1os-1-person-scope-other","owner":"ada@example.test"}`
	})
	named("W's payload.by the session", func(o *wtobV3OwnRemoval) { o.w.by = wtobV3OwnSessionActor })
	named("a B copy on the agent subject", func(o *wtobV3OwnRemoval) {
		o.b.subjects = append(slices.Clone(o.b.subjects), "notifications.agent."+o.session)
	})
	named("no W copy on the agent subject", func(o *wtobV3OwnRemoval) { o.w.subjects = o.w.subjects[:1] })
	named("the agent subject in B's destinations", func(o *wtobV3OwnRemoval) {
		o.b.dests = append(slices.Clone(o.b.dests), "notifications.agent."+o.session)
	})
	copied := func(name string, edit func(owner, call map[string]any)) {
		t.Helper()
		c := wtobV3RecordedOwnRemoval().build()
		calls := c.W.RequestEffects.Calls["nats"]
		owner, call := maps.Clone(calls[0]), maps.Clone(calls[1])
		edit(owner, call)
		calls[0], calls[1] = owner, call
		wtobV3ExpectNamed(t, name, "WB-12e", wtobFxEffects(compareWToB, c, builders...))
	}
	copied("W's agent copy on another stream", func(_, call map[string]any) { call["stream"] = "T" })
	copied("W's agent copy with another header", func(_, call map[string]any) {
		headers := maps.Clone(call["headers"].(map[string]any))
		headers["Nats-Expected-Stream"] = []any{wtobFxNotificationStream}
		call["headers"] = headers
	})
	copied("W's agent copy stored before its owner publish", func(owner, call map[string]any) {
		owner["stored_at"] = wtobFxLWin.Start.Add(time.Second).Format(time.RFC3339Nano)
		call["stored_at"] = wtobFxLWin.Start.Format(time.RFC3339Nano)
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

func wtobV3OwnRepeatRequest(cred identifierCredentialKind, session, key string) wtobTestRequest {
	r := wtobTestKeyed(http.MethodDelete, "/api/v2/issues/{key}/subscribers/{session_id}", "/api/v2/issues/AR226B2AAF-1/subscribers/"+session, key)
	r.body, r.cred, r.replay, r.origin = fmt.Sprintf(`{"actor":{"id":%q,"kind":"session"}}`, session), cred, wtobReplayBCreated, wtobReplayBCreated
	return r
}

type wtobV3NamedFail struct {
	name, named string
	c           identifierWToBCase
}

func wtobV3RunNamedFails(t *testing.T, shape identifierWToBShape, build wtobTestBuilder, fails []wtobV3NamedFail) {
	t.Helper()
	cases := make([]wtobTestAnswerCase, len(fails))
	for i, f := range fails {
		cases[i] = wtobTestAnswerCase{f.name, f.c, shape, build, wtobTestFails}
	}
	wtobTestRunAnswers(t, cases)
	for _, f := range fails {
		c := f.c
		if err := identifierWToBClassify(&c); err != nil {
			t.Fatalf("%s: classify: %v", f.name, err)
		}
		var rules identifierWToBRules
		if err := build(&c, &rules); err != nil {
			t.Fatalf("%s: builder: %v", f.name, err)
		}
		wtobV3ExpectNamed(t, f.name, f.named, wtobTestCompare(c.W, c.B, rules, compareWToB))
	}
}

func wtobV3TestWB12bRepeat(t *testing.T) {
	const session, key = "ar1os-2-no-person-scope-keyed", "ar1os-2-no-person-scope-2184-keyed"
	repeat := wtobV3OwnRepeatRequest(credSharedAgent, session, key)
	w := wtobTestAnswer(0, 403, wtobScopeRefusalBytes, wtobTestHeaders("Vary", wtobVaryLines, "Www-Authenticate", []string{wtobTestScopeChallenge}, "Link", []string{wtobLinkV2ServiceDesc}))
	b := func(headers ...any) identifierObservedAnswer {
		base := []any{"Vary", wtobVaryMergedPrefer, "Idempotency-Key", []string{key}, "Idempotency-Replayed", wtobReplayedLine, "Link", []string{wtobLinkV2ServiceDesc}}
		return wtobTestAnswer(1, 204, "", wtobTestHeaders(append(base, headers...)...))
	}
	withBody := b()
	withBody.Body = []byte("{}")
	wtobTestRunAnswers(t, []wtobTestAnswerCase{
		{"the-recorded-replay", wtobTestCase(repeat, w, b(), identifierWToBFixture{}), wtobShapeRefusedWriteRepeat, wtobWB12bAnswer, wtobTestPasses},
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
	wtobV3RunNamedFails(t, wtobShapeRefusedWriteRepeat, wtobWB12bAnswer, []wtobV3NamedFail{
		{"no-replay-mark-on-b", "compat rule WB-12b header:Idempotency-Replayed", wtobTestCase(repeat, w, b("Idempotency-Replayed", nil), identifierWToBFixture{})},
		{"another-key-on-b", "compat rule WB-12b header:Idempotency-Key", wtobTestCase(repeat, w, b("Idempotency-Key", []string{"ar1os-2-other"}), identifierWToBFixture{})},
		{"two-vary-lines-on-b", "compat rule WB-12b header:Vary", wtobTestCase(repeat, w, b("Vary", wtobVaryLines), identifierWToBFixture{})},
		{"wb-4b's-vary-on-b", "compat rule WB-12b header:Vary", wtobTestCase(repeat, w, b("Vary", wtobVaryMerged), identifierWToBFixture{})},
		{"the-challenge-on-b", "compat rule WB-12b header:Www-Authenticate", wtobTestCase(repeat, w, b("Www-Authenticate", []string{wtobTestScopeChallenge}), identifierWToBFixture{})},
		{"a-body-on-b", "compat rule WB-12b wire check failed: WB-12b requires B's 204 to be empty", wtobTestCase(repeat, w, withBody, identifierWToBFixture{})},
	})
	wtobV3ExpectNoEffects(t, wtobTestCase(repeat, w, b(), identifierWToBFixture{}), wtobTestBuilders(wtobWB12bAnswer, wtobWB11bAnswer))
	if res := wtobTestCompare(w, b(), identifierWToBRules{}, compareWToB); res.Equal {
		t.Error("the recorded replay with no rule must fail")
	}
}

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

var wtobWB4cReplayRoutes = [][3]string{
	{http.MethodDelete, "/api/v2/artifacts/{id}", "/api/v2/artifacts/d-1"},
	{http.MethodDelete, "/api/v2/artifacts/{id}/subscribers/{session_id}", "/api/v2/artifacts/d-1/subscribers/ses-a"},
	{http.MethodDelete, "/api/v2/asks/{id}/followers/{session_id}", "/api/v2/asks/a-1/followers/ses-f"},
	{http.MethodDelete, "/api/v2/credential-grants/{id}", "/api/v2/credential-grants/g-1"},
	{http.MethodDelete, "/api/v2/issues/{key}/subscribers/{session_id}", "/api/v2/issues/K-1/subscribers/ses-a"},
	{http.MethodDelete, "/api/v2/machine-logins/{id}", "/api/v2/machine-logins/m-1"},
	{http.MethodDelete, "/api/v2/me/agent-tokens/{id}", "/api/v2/me/agent-tokens/t-1"},
	{http.MethodDelete, "/api/v2/priorities/{id}", "/api/v2/priorities/p-1"},
	{http.MethodDelete, "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}", "/api/v2/projects/P/architecture-sources/acme/r"},
	{http.MethodDelete, "/api/v2/session-groups/{id}", "/api/v2/session-groups/g-1"},
	{http.MethodPost, "/api/v1/artifacts/{id}/_test/emptied-task", "/api/v1/artifacts/d-1/_test/emptied-task"},
	{http.MethodPost, "/api/v1/artifacts/{id}/_test/hold-persistence", "/api/v1/artifacts/d-1/_test/hold-persistence"},
	{http.MethodPost, "/api/v1/artifacts/{id}/_test/newer-content", "/api/v1/artifacts/d-1/_test/newer-content"},
	{http.MethodPost, "/api/v1/artifacts/{id}/_test/outside-schema", "/api/v1/artifacts/d-1/_test/outside-schema"},
	{http.MethodPost, "/api/v2/_test/artifacts/{id}/emptied-task", "/api/v2/_test/artifacts/d-1/emptied-task"},
	{http.MethodPost, "/api/v2/_test/artifacts/{id}/hold-persistence", "/api/v2/_test/artifacts/d-1/hold-persistence"},
	{http.MethodPost, "/api/v2/_test/artifacts/{id}/newer-content", "/api/v2/_test/artifacts/d-1/newer-content"},
	{http.MethodPost, "/api/v2/_test/artifacts/{id}/outside-schema", "/api/v2/_test/artifacts/d-1/outside-schema"},
}

func wtobV3TestWB4cReplay(t *testing.T) {
	const session, key = "ar1os-2-person-scope-keyed", "ar1os-2-person-scope-2320-keyed"
	repeat := wtobV3OwnRepeatRequest(credPersonalPerson, session, key)
	answer := func(side int, headers ...any) identifierObservedAnswer {
		vary := wtobVaryLines
		if side == 1 {
			vary = wtobVaryMergedPrefer
		}
		base := []any{"Vary", vary, "Idempotency-Key", []string{key}, "Idempotency-Replayed", wtobReplayedLine, "Link", []string{wtobLinkV2ServiceDesc}}
		return wtobTestAnswer(side, 204, "", wtobTestHeaders(append(base, headers...)...))
	}
	w, b := answer(0), answer(1)
	cases := []wtobTestAnswerCase{
		{"the-recorded-replay", wtobTestCase(repeat, w, b, identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestPasses},
		{"the-replay-with-the-preference", wtobTestCase(repeat.with(func(r *wtobTestRequest) { r.prefer = true }), w,
			wtobTestAnswer(1, 200, `{"value":null,"write_recipients":`+wtobTestKnownEmpty+`}`+"\n", wtobTestHeaders("Vary", wtobVaryMergedPrefer, "Idempotency-Replayed", wtobReplayedLine)),
			identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestNoRule},
		{"the-replay-of-a-bare-array", wtobTestCase(wtobTestKeyed(http.MethodPost, "/api/v1/projects/{key}/architecture-sources/sync", "/api/v1/projects/P/architecture-sources/sync", key).with(func(r *wtobTestRequest) {
			r.replay, r.origin = wtobReplayBCreated, wtobReplayBCreated
		}), wtobTestAnswer(0, 200, "[]\n", wtobTestHeaders("Vary", wtobVaryLines, "Idempotency-Replayed", wtobReplayedLine)),
			wtobTestAnswer(1, 200, "[]\n", wtobTestHeaders("Vary", wtobVaryMergedPrefer, "Idempotency-Replayed", wtobReplayedLine)), identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestNoRule},
	}
	for _, route := range wtobWB4cReplayRoutes {
		r := wtobTestKeyed(route[0], route[1], route[2], key)
		r.cred, r.replay, r.origin = credPersonalPerson, wtobReplayBCreated, wtobReplayBCreated
		name := strings.Trim(strings.NewReplacer("/", "-", "{", "", "}", "").Replace(route[1]), "-")
		cases = append(cases, wtobTestAnswerCase{"the-replay-of-" + strings.ToLower(route[0]) + "-" + name, wtobTestCase(r, w, b, identifierWToBFixture{}), wtobShapeEmptyOrArray, wtobWB4cAnswer, wtobTestPasses})
	}
	wtobTestRunAnswers(t, cases)
	vary := func(name string, side int, lines []string) wtobV3NamedFail {
		l, r := w, b
		if side == 0 {
			l = answer(0, "Vary", lines)
		} else {
			r = answer(1, "Vary", lines)
		}
		return wtobV3NamedFail{name, "compat rule WB-4c header:Vary", wtobTestCase(repeat, l, r, identifierWToBFixture{})}
	}
	wtobV3RunNamedFails(t, wtobShapeEmptyOrArray, wtobWB4cAnswer, []wtobV3NamedFail{
		vary("wb-4b's-vary-on-b", 1, wtobVaryMerged),
		vary("two-vary-lines-on-b", 1, wtobVaryLines),
		vary("prefer-on-a-line-of-its-own", 1, []string{"Accept-Encoding", "Dispatch-Trees", "Prefer"}),
		vary("another-member-in-b's-line", 1, []string{"Accept-Encoding, Dispatch-Trees, Prefer, Origin"}),
		vary("no-vary-on-b", 1, nil),
		vary("w's-vary-on-one-line", 0, wtobVaryMerged),
		vary("prefer-in-w's-vary", 0, []string{"Accept-Encoding", "Dispatch-Trees", "Prefer"}),
		{"no-replay-mark-on-b", "compat rule WB-4c header:Idempotency-Replayed", wtobTestCase(repeat, w, answer(1, "Idempotency-Replayed", nil), identifierWToBFixture{})},
		{"no-replay-mark-on-w", "compat rule WB-4c header:Idempotency-Replayed", wtobTestCase(repeat, answer(0, "Idempotency-Replayed", nil), b, identifierWToBFixture{})},
		{"a-content-type-on-b", "compat rule WB-4c header:Content-Type", wtobTestCase(repeat, w, answer(1, "Content-Type", []string{"application/json"}), identifierWToBFixture{})},
	})
	wtobV3ExpectNoEffects(t, wtobTestCase(repeat, w, b, identifierWToBFixture{}), wtobWB4cAnswer)
	if res := wtobTestCompare(w, b, identifierWToBRules{}, compareWToB); res.Equal {
		t.Error("the recorded replay with no rule must fail")
	}
}

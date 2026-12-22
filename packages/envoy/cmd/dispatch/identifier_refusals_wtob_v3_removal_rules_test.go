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
)

// wtobV3OwnSide is one build's removal: its events' actor and notify, their payload's by where it
// is not the actor ("" for the actor), the removed document's id on this side ("" on an issue
// route), the events' ids, the destinations of its subscription.removed, the subjects it publishes
// that event on, its envelope's source_session ("" for none), whether its publishes require the
// notification stream (WB-13), and the issue_sessions rows its window changed. win is its window.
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

// wtobV3OwnRemoval is a subscriber removal of the session on route pattern at path, sent with cred,
// as each side recorded it under caseID: issue names the removal's issue ("" on a document route),
// project its project, docTopic the removed document's subject prefix ("" on an issue route), and
// seq the removal request's events.seq, its completion's the next.
type wtobV3OwnRemoval struct {
	caseID, pattern, path, issue, project, docTopic, session string
	seq                                                      int
	cred                                                     identifierCredentialKind
	w, b                                                     wtobV3OwnSide
}

// delta is one side's window: the removal's two events, its subscription.removed's publishes, and
// the issue_sessions table each side's capture reads, holding the rows its window changed; the
// events are created 100 and 110 ms into the window.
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

// compare is the comparison in mode of c, a case o builds, under builders: of its request effects
// beside B's key echo as wtobFxEffects compares them, or with answers of its own answers, with W's
// and B's document ids bound as the harness binds the ids each side's request path names
// (artifacts.id).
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

// wtobV3OwnSessionRow is B's issue_sessions row of the removing session at at, as its window added it.
func wtobV3OwnSessionRow(issue, session string, at time.Time) r4TableRow {
	return wtobFxRow("issue_key="+issue+",session_id="+session, "added", nil,
		map[string]any{"first_at": at.Format(time.RFC3339Nano), "issue_key": issue, "session_id": session})
}

// wtobV3RecordedOwnRemoval is the recorded v1 issue removal: W's events 6 and 7, published on the
// issue's key-only subject and the removed session's agent subject; B's 8 and 9, on the key-only and
// the project-keyed subject, with source_session and B's issue_sessions row at its first event.
func wtobV3RecordedOwnRemoval() wtobV3OwnRemoval {
	return wtobV3IssueOwnRemoval("own-session-subscriber-controls/v1-issues/person-scope/ordinary", "/api/v1/issues/{key}/subscribers/{session_id}",
		wtobV3OwnIssue, wtobV3OwnProject, wtobV3OwnSession, 2, [2]int64{6, 7}, [2]int64{8, 9})
}

// wtobV3IssueOwnRemoval is a person token's removal of session's subscription to issue of project
// on the issue route pattern, as census 21 recorded each such removal: W's events wIDs, published on
// the issue's key-only subject and the removed session's agent subject; B's bIDs, on the key-only
// and the project-keyed subject, with source_session and B's issue_sessions row at its first event.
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

// wtobV3DocumentOwnRemoval is a person token's removal of session's subscription to a document of
// project, whose subject prefix is docTopic, on the document route pattern, as census 21 recorded
// each such removal: W's document wDoc and events wIDs, published on the document's subject and the
// removed session's agent subject; B's document bDoc and events bIDs, on the document's subject
// alone, with source_session. The path names W's document. No issue_sessions row is written.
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

// wtobV3KeyedOwnRemoval is o sent under key, as census 21 recorded each keyed own removal: both
// builds stored the key, W with no header and B with WB-4a's copied headers, WB-4c's Vary and the
// private recipients header naming its subscription.removed; each side read the removed session's
// interests and unsubscribed it, and B then read the interests of each owner topic subject of that
// event; each side's 204 carries the Vary it sent, W's two lines from the writers outside its keyed
// layer and B's one line merged with Prefer.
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

// wtobV3TestWB12e holds WB-12e to the six own-session removals of own-session-subscriber-controls'
// person-scope steps, each with its recorded values (r02-get, run
// 20261220T191643Z-eaff8cee8ce5-0002). Each case passes under the rules it needs and beside the
// others of WB-4a, WB-4c, WB-10a and WB-12d, and fails in B-to-H and without each rule it needs:
// WB-12e and WB-13 everywhere, WB-10a on an issue, whose event B also publishes on its
// project-keyed subject, and WB-4a and WB-4c under a key. WB-12d adds nothing to any of them: it
// cuts B's act.session, and B's session actor carries no act. WB-10a adds nothing to a document
// removal, whose event names no issue (wtobFxProjectSubject). Each near miss fails by name.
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

// wtobV3OwnRepeatRequest is the keyed own removal of own-session-subscriber-controls/v2-issues and
// its same-key replay, as the case sends it: cred's token, the path's session as the body's actor,
// and the key B created on the case's ordinary-keyed step (run 20261220T191643Z-eaff8cee8ce5-0002).
func wtobV3OwnRepeatRequest(cred identifierCredentialKind, session, key string) wtobTestRequest {
	r := wtobTestKeyed(http.MethodDelete, "/api/v2/issues/{key}/subscribers/{session_id}", "/api/v2/issues/AR226B2AAF-1/subscribers/"+session, key)
	r.body, r.cred, r.replay, r.origin = fmt.Sprintf(`{"actor":{"id":%q,"kind":"session"}}`, session), cred, wtobReplayBCreated, wtobReplayBCreated
	return r
}

// wtobV3NamedFail is a near miss of an answer rule: a case its builder chooses the rule for, whose
// comparison must fail with a difference that names named.
type wtobV3NamedFail struct {
	name, named string
	c           identifierWToBCase
}

// wtobV3RunNamedFails runs each near miss of shape under build as wtobTestRunAnswers runs a failing
// case, then holds its comparison to a difference that names the near miss's clause.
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

// wtobV3TestWB12bRepeat holds the WB-12b amendment to the replay of
// own-session-subscriber-controls/v2-issues/no-person-scope as census 21 recorded it (private
// answers 64cd30d7cfa91ef1): W's gate refuses the repeat 403 as it refused the first send, and B
// replays the 204 its key stored. Neither window holds an effect.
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

// wtobWB4cReplayRoutes are the keyed write routes of both builds whose row answers 204 (Shape
// Status 204 in api/route_api_*.go at B and W), each as method, pattern and the path a case below
// sends: every /api/v2 DELETE row so declared that /api/v2's rules bind, and every such POST, which
// is a test hook here, at its /api/v1 path and at the /api/v2/_test path a hook also answers
// (testHookRoutes and testHookV2Pattern, api/routes_versions.go:696-702,141-145 at B and
// :661-667,141-145 at W). keyedMethod keys both (api/request_keys.go:365-376 and
// api/decode_v2.go:295-297 at B, api/request_keys.go:349-360 at W), so B replays a B-created 204 of
// each through replayStoredAnswer and deliverWriteAnswer. The daemon setting's row
// (route_api_v2_projects_{key}_legion_daemon+delete.go) is of the INFRA-979 tree, which takes no key;
// a PUT or DELETE takes none at /api/v1 or at a hook's /api/v2/_test path, which is not decoded (only
// a row's mount is, api/routes_versions.go:683 at B, :648 at W); and the GitHub age hook is B's alone.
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

// wtobV3TestWB4cReplay holds the WB-4c amendment to the replay of
// own-session-subscriber-controls/v2-issues/person-scope as census 21 recorded it (private answers
// d4d67152b46e3cbe): both builds replay their own keyed 204, and only Vary differs, W's two lines and
// B's one merged with Prefer. Neither window holds an effect. The same replay passes on every route
// of wtobWB4cReplayRoutes, the ask follower's among them, and a Vary on either side other than the
// stated two fails, named.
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

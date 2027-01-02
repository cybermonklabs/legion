package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type rulesBothWays struct {
	sessionID string
	sessions  *session.SessionRegistry
}

func newRulesBothWays(t *testing.T, sessionID string) rulesBothWays {
	t.Helper()
	client := bustest.HeldClient(t, testnats.URL(t))
	sessions, err := session.OpenSessionRegistry(testwait.Context(t), bustest.Fixture(client.Connection()), session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := sessions.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("warm the session registry: %v", err)
	}
	if err := sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", Projects: []string{"PRIV"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	return rulesBothWays{sessionID: sessionID, sessions: sessions}
}

func requireRecordedVerdict(t *testing.T, rule string, relays *sessionRelays, sessionID string, msg bus.SessionMessage, live frameVerdict) {
	t.Helper()
	frame, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
	if refusal != "" {
		if live.action != frameDrop || live.reason != refusal {
			t.Errorf("%s judges a frame the door refuses as %s {action %d, reason %q}, want a drop under the refusal", rule, refusal, live.action, live.reason)
		}
		return
	}
	origin := bus.KeepOf(msg.Subject, msg.Header).Origin
	var facts session.ExpiryAccessFacts
	if err := json.Unmarshal(mustJSON(t, relays.expiryCheckedAccessFacts(sessionID, origin, frame)), &facts); err != nil {
		t.Fatalf("read the recorded facts: %v", err)
	}
	if contracts.SubjectSession(msg.Subject) == "" {
		stored := bus.StoredMessage{Subject: msg.Subject, Data: msg.Data, Keep: bus.KeepOf(msg.Subject, msg.Header)}
		walked := relays.recipientCandidate(sessionID, relays.expiryCandidate("", "", stored, frame), stored, frame).AccessFacts
		if !walked.Equal(facts) {
			t.Errorf("%s: the walk reads the facts %s of a message on %s for %s, and the search of the session reads %s",
				rule, mustJSON(t, walked), msg.Subject, sessionID, mustJSON(t, facts))
		}
	}
	live.projected, live.unnamedRole = nil, false
	if recorded := relays.expiryVerdict(sessionID, facts); recorded != live {
		t.Errorf("%s judges the live frame {action %d, reason %q, answered %t} and the recorded facts %s {action %d, reason %q, answered %t}",
			rule, live.action, live.reason, live.answered, mustJSON(t, facts), recorded.action, recorded.reason, recorded.answered)
	}
}

func (r rulesBothWays) edge(t *testing.T, repositories *edgeRepositories, projects []string, subject string, data []byte) frameVerdict {
	t.Helper()
	return r.message(t, repositories, projects, bus.SessionMessage{Subject: subject, Data: data})
}

func (r rulesBothWays) message(t *testing.T, repositories *edgeRepositories, projects []string, msg bus.SessionMessage) frameVerdict {
	t.Helper()
	read := repositories
	if read == nil {
		read = &edgeRepositories{now: time.Now}
	}
	delivery := &sessionDelivery{}
	delivery.admissions.admitUnstored(r.sessionID, projects)()
	requireRecordedVerdict(t, "the edge rule", &sessionRelays{delivery: delivery, repositories: read}, r.sessionID, msg,
		edgeFrameVerdict(read, projects, messageScope(r.sessionID, msg)))
	for name, list := range map[string]*privateProjects{
		"PUB private": listedCopy("PUB"), "PRIV private": listedCopy("PRIV"), "no project private": listedCopy(), "no list read": newPrivateProjects(nil, logging.New("test")),
	} {
		relays := &sessionRelays{sessions: r.sessions, private: list}
		requireRecordedVerdict(t, "the private rule with "+name, relays, r.sessionID, msg, relays.privateWithholds(r.sessionID, msg))
	}
	return edgeFrameVerdict(repositories, projects, messageScope(r.sessionID, msg))
}

func TestADispatchEventsReferencesAreRecordedAsItsFrameIsJudged(t *testing.T) {
	t.Parallel()
	const session = "ses_v"
	rules := newRulesBothWays(t, session)
	for _, tc := range []struct {
		name, kind, payload string
		want                frameVerdict
	}{
		{"a comment with one field under two keys", "comment.created", `{"id":"c-1","body":"one","Body":"two"}`, frameDrops(withheldAmbiguousKey)},
		{"an issue with a parent of another project", "issue.updated", `{"status":"in_progress","parent":"PUB-2"}`, framePasses()},
		{"an issue with a parent of its own project", "issue.updated", `{"status":"in_progress","parent":"PRIV-2"}`, framePasses()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subject := "notifications.dispatch.issue.PRIV.PRIV-1." + tc.kind
			verdict := rules.edge(t, nil, []string{"PRIV"}, subject, dispatchEventFrame(t, "PRIV", tc.kind, json.RawMessage(tc.payload), subject, ""))
			if verdict.action != tc.want.action || verdict.reason != tc.want.reason {
				t.Errorf("the live frame is judged {action %d, reason %q}, want {action %d, reason %q}", verdict.action, verdict.reason, tc.want.action, tc.want.reason)
			}
		})
	}
}

func TestARecordWaitsForAnAnswerWhereItsDeliveryDoes(t *testing.T) {
	t.Parallel()
	const reader, other, unrecorded = "ses_asks", "ses_asks_other", "ses_asks_unrecorded"
	rules := newRulesBothWays(t, reader)
	unread, listed := newPrivateProjects(nil, logging.New("test")), listedCopy("PUB")
	passes, waits, drops := framePasses(), frameGivesBack(), frameDrops(withheldDispatchProjectUnread)
	requireBoth := func(t *testing.T, name string, private *privateProjects, sessionID string, msg bus.SessionMessage, want frameVerdict) {
		t.Helper()
		relays := &sessionRelays{sessions: rules.sessions, private: private}
		live := relays.privateWithholds(sessionID, msg)
		if live.action != want.action || live.reason != want.reason {
			t.Errorf("%s: the live frame is judged {action %d, reason %q}, want {action %d, reason %q}", name, live.action, live.reason, want.action, want.reason)
		}
		requireRecordedVerdict(t, name, relays, sessionID, msg, live)
	}
	const plain = `{"id":"c-1","body":"one"}`
	for _, row := range []struct {
		name, kind, payload            string
		actor                          string
		keys                           []string
		whileUnread, whileListed, bare frameVerdict
	}{
		{"names nobody", "comment.created", plain, "", nil, passes, passes, passes},
		{"an agent of the event's own project", "comment.created", plain, "private-writer of PRIV", nil, passes, passes, passes},
		{"another agent without a project acted", "comment.created", plain, "alice, through " + other, nil, waits, passes, passes},
		{"the reader itself acted", "comment.created", plain, "alice, through " + reader, nil, passes, passes, passes},
		{"another session's mention key", "comment.created", plain, "", []string{reader, other}, waits, passes, passes},
		{"the reader's own mention key", "comment.created", plain, "", []string{reader}, passes, passes, passes},
		{"a quote of an unknown source", "comment.created", `{"id":"c-1","body":"one","reply_block":{"node":"comment/c-0#b1","block_id":"b1","text":"quoted"}}`,
			"", nil, waits, passes, waits},
		{"a list of references that was cut", "issue.updated", `{"title":"one","references_changed":[{"kind":"issue","id":"PRIV-2"}],"references_changed_truncated":true,"references_changed_truncated_kinds":["issue"]}`,
			"", nil, waits, passes, passes},
		{"an issue of another project", "issue.updated", `{"blocked_by":["PUB-2"]}`, "", nil, waits, passes, waits},
		{"a result of the event's own project", "check.state_changed", `{"roles":["tester"],"results":["r-1"],"result_sources":[{"project":"PRIV","role":"tester"}]}`,
			"", nil, passes, passes, passes},
		{"a result of another project", "check.state_changed", `{"roles":["tester"],"results":["r-1"],"result_sources":[{"project":"PUB","role":"tester"}]}`,
			"", nil, waits, passes, waits},
		{"a result of an untold project", "check.state_changed", `{"roles":["tester"],"results":["r-1"]}`, "", nil, waits, passes, waits},
		{"an undelivered event of the notice's own project", "role.undelivered", `{"event_id":7,"event_projects":["PRIV"]}`, "", nil, passes, passes, passes},
		{"an undelivered event of another project", "role.undelivered", `{"event_id":7,"event_projects":["PRIV","PUB"]}`, "", nil, waits, drops, waits},
		{"an undelivered event of another and an untold project", "role.undelivered", `{"event_id":7,"event_projects":["PUB",""]}`, "", nil, waits, drops, waits},
		{"an undelivered event of an untold project", "role.undelivered", `{"event_id":7}`, "", nil, waits, drops, waits},
	} {
		for route, subjectOf := range map[string]func(sessionID string) string{
			"issue topic": func(string) string { return contracts.DispatchIssueSubject("PRIV", "PRIV-1", row.kind) },
			"own topic":   contracts.LegacyAgentSubject,
		} {
			t.Run(row.name+"/"+route, func(t *testing.T) {
				message := func(sessionID string) bus.SessionMessage {
					frame := dispatchEventFrame(t, "PRIV", row.kind, json.RawMessage(row.payload), subjectOf(sessionID), "")
					if row.actor != "" {
						frame = withActor(t, frame, actorNamed(t, row.actor))
					}
					item := formsEnvelope(t, frame)
					for _, named := range row.keys {
						if item.MentionDedupeKeys == nil {
							item.MentionDedupeKeys = map[string]string{}
						}
						item.MentionDedupeKeys[named] = contracts.AgentSendDedupeKey(named, "comment:steer")
					}
					return bus.SessionMessage{Subject: subjectOf(sessionID), Data: marshalListenerEnvelope(t, item)}
				}
				rules.message(t, nil, []string{"PRIV"}, message(reader))
				requireBoth(t, "with no list read", unread, reader, message(reader), row.whileUnread)
				requireBoth(t, "with PUB private", listed, reader, message(reader), row.whileListed)
				requireBoth(t, "with PUB private, to a session whose projects nothing recorded", listed, unrecorded, message(unrecorded), row.bare)
			})
		}
	}
	for acting, want := range map[string]frameVerdict{other: waits, reader: passes} {
		t.Run("a person's direct message through "+acting, func(t *testing.T) {
			msg := bus.SessionMessage{Subject: contracts.LegacyAgentSubject(reader),
				Data: withActor(t, personsSend(t, reader, reader, "", "look", "", "m-1:steer"), actorNamed(t, "alice, through "+acting))}
			if edge := rules.message(t, nil, []string{"PRIV"}, msg); edge.action != framePass {
				t.Errorf("an edge listener judges the session's own message {action %d, reason %q}, want a pass", edge.action, edge.reason)
			}
			requireBoth(t, "with no list read", unread, reader, msg, want)
			requireBoth(t, "with PUB private", listed, reader, msg, passes)
		})
	}
	const every = "ses_asks_every"
	if err := rules.sessions.Put(every, session.SessionEntry{MachineID: "test-machine", Projects: []string{"PRIV", "PUB"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	const kind = "check.state_changed"
	subject := contracts.DispatchIssueSubject("PRIV", "PRIV-1", kind)
	for _, row := range []struct {
		name, payload             string
		one, both, edge, edgeBoth frameVerdict
	}{
		{"no list of roles, and a result of the event's own project", `{"roles":{"tester":true},"results":["r-1"],"result_sources":[{"project":"PRIV","role":"tester"}]}`,
			passes, passes, passes, passes},
		{"no list of roles, and a result of another project", `{"roles":{"tester":true},"results":["r-1"],"result_sources":[{"project":"PUB","role":"tester"}]}`,
			drops, passes, drops, passes},
		{"no list of roles, and results of two other projects", `{"roles":{"tester":true},"results":["r-1","r-2"],"result_sources":[{"project":"PUB","role":"tester"},{"project":"SEC","role":"tester"}]}`,
			drops, drops, drops, drops},
		{"no list of roles, and a result of an untold project", `{"roles":{"tester":true},"results":["r-1"]}`, drops, drops, passes, passes},
		{"no list of results", `{"roles":["tester"],"results":{"r-1":true}}`, drops, drops, passes, passes},
	} {
		t.Run(row.name, func(t *testing.T) {
			msg := bus.SessionMessage{Subject: subject, Data: dispatchEventFrame(t, "PRIV", kind, json.RawMessage(row.payload), subject, "")}
			requireBoth(t, "with PUB private", listed, reader, msg, row.one)
			requireBoth(t, "with PUB private, to a session of both projects", listed, every, msg, row.both)
			requireBoth(t, "with nothing private", listedCopy(), reader, msg, passes)
			for _, edge := range []struct {
				projects []string
				want     frameVerdict
			}{{[]string{"PRIV"}, row.edge}, {[]string{"PRIV", "PUB"}, row.edgeBoth}} {
				got := rules.message(t, nil, edge.projects, msg)
				if got.action != edge.want.action || got.reason != edge.want.reason || got.projected != nil {
					t.Errorf("an edge listener of %q judges the frame {action %d, reason %q}, cut %t, want {action %d, reason %q} and the stored bytes",
						edge.projects, got.action, got.reason, got.projected != nil, edge.want.action, edge.want.reason)
				}
			}
		})
	}
	t.Run("a quote of an unknown source in an envelope that names a key twice", func(t *testing.T) {
		subject := contracts.DispatchIssueSubject("PRIV", "PRIV-1", "comment.created")
		quote := `{"id":"c-1","body":"one","reply_block":{"node":"comment/c-0#b1","block_id":"b1","text":"quoted"}}`
		data := string(dispatchEventFrame(t, "PRIV", "comment.created", json.RawMessage(quote), subject, ""))
		msg := bus.SessionMessage{Subject: subject, Data: []byte(strings.TrimSuffix(data, "}") + `,"x":1,"X":2}`)}
		requireBoth(t, "with PUB private, to a session of both projects", listed, every, msg, passes)
	})
}

func TestFactsWithoutTheMessagesAsksWaitOnlyWhileAnAnswerIsMissing(t *testing.T) {
	t.Parallel()
	const reader, unrecorded = "ses_facts_before", "ses_facts_before_unrecorded"
	rules := newRulesBothWays(t, reader)
	unread, listed, public := newPrivateProjects(nil, logging.New("test")), listedCopy("PUB"), listedCopy()
	type factsBefore struct {
		Projects         []string                   `json:"projects,omitempty"`
		Unread           string                     `json:"unread,omitempty"`
		EdgeRules        []session.ExpiryAccessRule `json:"edge_rules,omitempty"`
		Referenced       []string                   `json:"referenced,omitempty"`
		ReferencesUnread string                     `json:"references_unread,omitempty"`
	}
	own, topic := contracts.LegacyAgentSubject(reader), contracts.DispatchIssueSubject("PRIV", "PRIV-1", "comment.created")
	send := listenerTestEnvelope(own, "facts-before")
	send.Source = "agent"
	for _, row := range []struct {
		name, subject        string
		data                 []byte
		projects, referenced []string
	}{
		{"an agent's message", own, marshalListenerEnvelope(t, send), nil, nil},
		{"a comment", topic, dispatchEventFrame(t, "PRIV", "comment.created", json.RawMessage(`{"id":"c-1","body":"one","references_changed":[{"kind":"issue","id":"PRIV-2"}]}`), topic, ""),
			[]string{"PRIV"}, []string{"PRIV"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			written := (&sessionRelays{}).expiryCheckedAccessFacts(reader, bus.KeepOf(row.subject, nil).Origin, checkedStoredFrame(t, row.subject, row.data))
			var before factsBefore
			if err := json.Unmarshal(mustJSON(t, written), &before); err != nil {
				t.Fatalf("an earlier build cannot read the facts: %v", err)
			}
			if !slices.Equal(before.Projects, row.projects) || !slices.Equal(before.Referenced, row.referenced) || !slices.Equal(before.EdgeRules, written.EdgeRules) ||
				before.Unread != "" || before.ReferencesUnread != "" {
				t.Errorf("an earlier build reads %+v, want the projects %q and the references %q", before, row.projects, row.referenced)
			}
			var rewritten session.ExpiryAccessFacts
			if err := json.Unmarshal(mustJSON(t, before), &rewritten); err != nil {
				t.Fatalf("read the facts that an earlier build wrote: %v", err)
			}
			if rewritten.Asks != nil || rewritten.Equal(written) {
				t.Errorf("the facts %s that an earlier build wrote count as %s", mustJSON(t, rewritten), mustJSON(t, written))
			}
			for _, state := range []struct {
				name              string
				private           *privateProjects
				session           string
				rewritten, stands frameVerdict
			}{
				{"no list read", unread, reader, frameGivesBack(), framePasses()},
				{"PUB private", listed, reader, framePasses(), framePasses()},
				{"PUB private, to a session whose projects nothing recorded", listed, unrecorded, frameGivesBack(), framePasses()},
				{"nothing private, to a session whose projects nothing recorded", public, unrecorded, framePasses(), framePasses()},
			} {
				relays := &sessionRelays{sessions: rules.sessions, private: state.private}
				if got := relays.expiryVerdict(state.session, rewritten); got != state.rewritten {
					t.Errorf("%s: facts without the asks are judged {action %d, reason %q}, want action %d", state.name, got.action, got.reason, state.rewritten.action)
				}
				if got := relays.expiryVerdict(state.session, written); got != state.stands {
					t.Errorf("%s: facts with the asks are judged {action %d, reason %q}, want action %d", state.name, got.action, got.reason, state.stands.action)
				}
			}
		})
	}
}

func TestAFrameThatNamesNoReadableProjectIsJudgedAlikeLiveAndFromItsRecord(t *testing.T) {
	t.Parallel()
	const session = "ses_unplaced"
	rules := newRulesBothWays(t, session)
	own := contracts.LegacyAgentSubject(session)
	const form, noProject = "notifications.dispatch.agent.PRIV." + session, "notifications.dispatch.agent._." + session
	toSession := func(name string) string {
		return replacedIn(t, name, payloadOf(t, dispatchFrame(t, name)), `"target":"session:`+payloadSession+`"`, `"target":"session:`+session+`"`, 1)
	}
	withoutText := toSession("a person's message in the session's own conversation" + textLeftOut)
	withShortText := toSession("the small copy of a person's short message, which keeps its text")
	event := func(topic, fields string) []byte {
		payload := `{"type":"comment.created","issue_key":"PRIV-1","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1","body":"one","Body":"two"}}`
		return []byte(`{"topic":"` + topic + `","source":"dispatch",` + fields + `"payload":` + mustJSONString(t, payload) + `}`)
	}
	announcement := []byte(`{"topic":"` + contracts.DispatchServerStartedSubject + `","source":"dispatch","payload":` +
		mustJSONString(t, `{"commit":"abc123","started_at":"2026-12-21T00:00:00Z"}`) + `}`)
	direct := marshalListenerEnvelope(t, personsMessage(t, session, "", own))
	for _, row := range []struct {
		name, subject string
		data          []byte
		private       string
		edge, shared  frameVerdict
	}{
		{"a person's direct message to its own session", own, direct, "PUB", framePasses(), framePasses()},
		{"a person's direct message that a project outside the rights protects", own, protectedBy(t, direct, `["PRIV","PUB"]`), "PUB",
			frameDrops(withheldProjectNotHeld), frameDrops(withheldPrivateProject)},
		{"a person's direct message whose list of protecting projects cannot be read", own, protectedBy(t, direct, `"PRIV"`), "PUB",
			frameDrops(withheldFrameUnread), frameDrops(withheldFrameUnread)},
		{"a person's direct message that asks the login for a project that it does not name", own, protectedBy(t, direct, `["login:INFRA"]`), "PUB",
			frameDrops(withheldProjectNotHeld), frameDrops(withheldPrivateProject)},
		{"a person's direct message for no login", own, protectedBy(t, direct, `["login:"]`), "PUB",
			frameDrops(withheldProjectNotHeld), frameDrops(withheldPrivateProject)},
		{"a person's direct message that a project outside the rights protects, and that asks for the login", own, protectedBy(t, direct, `["PUB","login:PRIV"]`), "PUB",
			frameDrops(withheldProjectNotHeld), frameDrops(withheldPrivateProject)},
		{"a person's direct message that asks the login in no known form", own, protectedBy(t, direct, `["login:priv"]`), "PUB",
			frameDrops(withheldFrameUnread), frameDrops(withheldFrameUnread)},
		{"a person's direct message on its session's own form under a held project", form, marshalListenerEnvelope(t, personsMessage(t, session, "", form)), "PUB", framePasses(), framePasses()},
		{"a person's direct message to its own session, its text left out", own,
			withPayload(t, marshalListenerEnvelope(t, personsMessage(t, session, "", own)), withoutText), "PUB", framePasses(), framePasses()},
		{"a person's direct message on its session's own form under no project, its text left out", noProject,
			withPayload(t, marshalListenerEnvelope(t, personsMessage(t, session, "", contracts.AgentSubject(contracts.NoProject, session))), withoutText), "PUB", framePasses(), framePasses()},
		{"the small copy of a person's short direct message to its own session", own,
			withPayload(t, marshalListenerEnvelope(t, personsMessage(t, session, "", own)), withShortText), "PUB", framePasses(), framePasses()},
		{"the small copy of a person's short direct message on its session's own form under no project", noProject,
			withPayload(t, marshalListenerEnvelope(t, personsMessage(t, session, "", contracts.AgentSubject(contracts.NoProject, session))), withShortText), "PUB", framePasses(), framePasses()},
		{"Dispatch's announcement of its start", contracts.DispatchServerStartedSubject, announcement, "PUB", frameDrops(withheldDispatchProjectUnread), framePasses()},
		{"an event with an unreadable role, for a reader of every private project", own, event(own, `"role":"PRIV.a","Role":"PRIV.b",`), "PRIV",
			frameDrops(withheldAmbiguousKey), framePasses()},
	} {
		t.Run(row.name, func(t *testing.T) {
			if edge := rules.edge(t, nil, []string{"PRIV"}, row.subject, row.data); edge != row.edge {
				t.Errorf("an edge listener judges the frame {action %d, reason %q}, want {action %d, reason %q}", edge.action, edge.reason, row.edge.action, row.edge.reason)
			}
			relays := &sessionRelays{sessions: rules.sessions, private: listedCopy(row.private)}
			if shared := relays.privateWithholds(session, bus.SessionMessage{Subject: row.subject, Data: row.data}); shared != row.shared {
				t.Errorf("a shared listener judges the frame {action %d, reason %q}, want {action %d, reason %q}", shared.action, shared.reason, row.shared.action, row.shared.reason)
			}
		})
	}
	record := privateRecordMessage(t, "PRIV")
	for list, want := range map[string]frameAction{`["login:INFRA,PRIV"]`: framePass, `["login:INFRA"]`: frameDrop, `["login:"]`: frameDrop} {
		data := protectedBy(t, record.Data, list)
		shared := (&sessionRelays{sessions: rules.sessions, private: listedCopy("PRIV")}).privateWithholds(session, bus.SessionMessage{Subject: record.Subject, Data: data})
		if edge := rules.edge(t, nil, []string{"PRIV"}, record.Subject, data); edge.action != want || shared.action != want {
			t.Errorf("a private record with the list %s is judged {action %d, reason %q} by an edge listener and {action %d, reason %q} by a shared one, want action %d",
				list, edge.action, edge.reason, shared.action, shared.reason, want)
		}
	}
	const otherIssue = "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	if verdict := edgeFrameVerdict(nil, []string{"PRIV"}, storedScope(session, otherIssue, event(otherIssue, ""))); verdict != frameDrops(withheldAmbiguousKey) {
		t.Errorf("an event that cannot be cut, on the subject of a project its reader lacks, is judged {action %d, reason %q}, want reason %q", verdict.action, verdict.reason, withheldAmbiguousKey)
	}
	public := dispatchEventFrame(t, "INFRA", "issue.updated", map[string]any{"title": "public"}, own, "")
	for _, row := range []struct {
		name   string
		list   *privateProjects
		reader string
		data   []byte
		want   frameVerdict
	}{
		{"unread project facts with a private project outside the rights", listedCopy("PUB"), session,
			[]byte(`{"topic":"` + own + `","Topic":"` + otherIssue + `"}`), frameDrops(withheldAmbiguousKey)},
		{"unread project facts without a private list", newPrivateProjects(nil, logging.New("test")), session,
			[]byte(`{"topic":"` + own + `","Topic":"` + otherIssue + `"}`), frameGivesBack()},
		{"unread project facts without the reader's rights", listedCopy("PUB"), "ses_unknown",
			[]byte(`{"topic":"` + own + `","Topic":"` + otherIssue + `"}`), frameGivesBack()},
		{"unread project facts when every private project is named", listedCopy("PRIV"), session,
			[]byte(`{"topic":"` + own + `","Topic":"` + otherIssue + `"}`), framePasses()},
		{"a protecting project in the rights", listedCopy("PRIV"), session, protectedBy(t, direct, `["PRIV"]`), framePasses()},
		{"a protecting project outside the rights", listedCopy("PUB"), session, protectedBy(t, direct, `["PRIV","PUB"]`), frameDrops(withheldPrivateProject)},
		{"a protecting project without a private list", newPrivateProjects(nil, logging.New("test")), session, protectedBy(t, direct, `["PUB"]`), frameGivesBack()},
		{"an unreadable list of protecting projects with a private project outside the rights", listedCopy("PUB"), session, protectedBy(t, direct, `"PRIV"`), frameDrops(withheldFrameUnread)},
		{"an unreadable list of protecting projects when every private project is named", listedCopy("PRIV"), session, protectedBy(t, direct, `"PRIV"`), frameDrops(withheldFrameUnread)},
		{"an unreadable list of protecting projects while no project is private", listedCopy(), session, protectedBy(t, direct, `"PRIV"`), frameDrops(withheldFrameUnread)},
		{"an unreadable list of protecting projects without a private list", newPrivateProjects(nil, logging.New("test")), session, protectedBy(t, direct, `"PRIV"`), frameDrops(withheldFrameUnread)},
		{"the login names the project while no project is private", listedCopy(), session, protectedBy(t, direct, `["login:PRIV"]`), framePasses()},
		{"the login names another project while no project is private", listedCopy(), session, protectedBy(t, direct, `["login:INFRA"]`), frameDrops(withheldPrivateProject)},
		{"the login names one of two projects", listedCopy(), session, protectedBy(t, direct, `["login:INFRA,PRIV"]`), framePasses()},
		{"the login names the project on a listener that reads no private list", nil, session, protectedBy(t, direct, `["login:PRIV"]`), framePasses()},
		{"the login names another project on a listener that reads no private list", nil, session, protectedBy(t, direct, `["login:INFRA"]`), frameDrops(withheldPrivateProject)},
		{"a message for no login on a listener that reads no private list", nil, session, protectedBy(t, direct, `["login:"]`), frameDrops(withheldPrivateProject)},
		{"the login names the project without a private list", newPrivateProjects(nil, logging.New("test")), session, protectedBy(t, direct, `["login:PRIV"]`), framePasses()},
		{"the login names another project without a private list", newPrivateProjects(nil, logging.New("test")), session, protectedBy(t, direct, `["login:INFRA"]`), frameDrops(withheldPrivateProject)},
		{"a message that asks for no login while the login is not known", listedCopy(), "ses_unknown", public, framePasses()},
		{"a login that is not known", listedCopy(), "ses_unknown", protectedBy(t, public, `["login:PRIV"]`), frameGivesBack()},
		{"a message for no login while the login is not known", listedCopy(), "ses_unknown", protectedBy(t, public, `["login:"]`), frameDrops(withheldPrivateProject)},
		{"the login names the project while a project outside the rights protects the message too", listedCopy("PUB"), session, protectedBy(t, direct, `["PUB","login:PRIV"]`), frameDrops(withheldPrivateProject)},
		{"a login entry in no known form while no project is private", listedCopy(), session, protectedBy(t, direct, `["login:priv"]`), frameDrops(withheldFrameUnread)},
		{"a reference whose project cannot yet be judged", newPrivateProjects(nil, logging.New("test")), session,
			dispatchEventFrame(t, "PRIV", "issue.updated", map[string]any{"blocked_by": []string{"PUB-2"}}, own, ""), frameGivesBack()},
		{"a reference that can be cut", listedCopy("PUB"), session,
			dispatchEventFrame(t, "PRIV", "issue.updated", map[string]any{"blocked_by": []string{"PUB-2"}}, own, ""), framePasses()},
	} {
		t.Run(row.name, func(t *testing.T) {
			relays := &sessionRelays{sessions: rules.sessions, private: row.list}
			msg := bus.SessionMessage{Subject: own, Data: row.data}
			live := relays.privateWithholds(row.reader, msg)
			if live.action != row.want.action || live.reason != row.want.reason {
				t.Errorf("live frame = {action %d, reason %q}, want {action %d, reason %q}",
					live.action, live.reason, row.want.action, row.want.reason)
			}
			requireRecordedVerdict(t, row.name, relays, row.reader, msg, live)
		})
	}
}

func TestEdgeFrameVerdict(t *testing.T) {
	t.Parallel()
	const session = "ses_v"
	rules := newRulesBothWays(t, session)
	own := contracts.LegacyAgentSubject(session)
	ownNew := contracts.AgentSubject("PRIV", session)
	otherAgent := contracts.LegacyAgentSubject("ses_other")
	previous := contracts.LegacyAgentSubject("ses_prev")
	const privRole, pubRole = "legion-priv-priv-1-tester", "legion-pub-pub-1-tester"
	const ownIssue = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	const otherIssue = "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	const github = "notifications.github.acme.pub.pr.1"
	ownRecord := contracts.DispatchRecordSubject("PRIV", "PRIV-1", "step.recorded")
	otherRecord := contracts.DispatchRecordSubject("PUB", "PUB-1", "step.recorded")
	wake := "notifications.envoy.brokerwake." + session
	ownDispatch := "notifications.dispatch.agent.PRIV." + session
	ownNoProject := contracts.AgentSubject(contracts.NoProject, session)

	frame := func(topic, role string) []byte {
		fields := map[string]string{"source": "agent"}
		if topic != "" {
			fields["topic"] = topic
		}
		if role != "" {
			fields["role"] = role
		}
		data, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	projects := []string{"PRIV"}
	for _, tc := range []struct {
		name    string
		subject string
		topic   string
		role    string
		want    frameVerdict
	}{
		{"a send on the session's own subject passes", own, own, "", framePasses()},
		{"a send on the session's own new-form subject passes", ownNew, ownNew, "", framePasses()},
		{"a forged other-project role-marked send on the own subject is withheld", own, own, pubRole, frameDrops(withheldProjectNotHeld)},
		{"the session's own project's role-marked send kept on the previous holder's subject passes", own, previous, privRole, framePasses()},
		{"the session's own project's role-lane forward passes", own, contracts.RoleTopicPrefix + privRole, "", framePasses()},
		{"an other-project role-lane forward is withheld", own, contracts.RoleTopicPrefix + pubRole, "", frameDrops(withheldProjectNotHeld)},
		{"a frame on another session's agent subject is withheld", otherAgent, otherAgent, "", frameDrops(withheldProjectNotHeld)},
		{"a frame on the own subject with no envelope topic is withheld", own, "", "", frameDrops(withheldProjectNotHeld)},
		{"a non-role forward of a GitHub event on the own subject is withheld", own, github, "", frameDrops(withheldProjectNotHeld)},
		{"a non-role forward of another agent subject on the own subject is withheld", own, otherAgent, "", frameDrops(withheldProjectNotHeld)},
		{"the wildcard own subject is no one's and is withheld", contracts.AgentTopicPrefix + "*." + session, contracts.AgentTopicPrefix + "*." + session, "", frameDrops(withheldProjectNotHeld)},
		{"a GitHub header whose envelope names a topic that is no GitHub event's is withheld", github, ownIssue, "", frameDrops(withheldProjectNotHeld)},
		{"a GitHub header with no reader stands answer_unknown", github, "", "", frameAnswerUnknownVerdict()},
		{"a topic of the token's project passes", ownIssue, ownIssue, "", framePasses()},
		{"a topic of a project the token does not list is withheld", otherIssue, otherIssue, "", frameDrops(withheldProjectNotHeld)},
		{"a relay header of the token's project whose envelope names another project is withheld", ownIssue, otherIssue, "", frameDrops(withheldProjectNotHeld)},
		{"a record of a run of the token's project passes", ownRecord, ownRecord, "", framePasses()},
		{"a record of a run of a project the token does not list is withheld", otherRecord, otherRecord, "", frameDrops(withheldProjectNotHeld)},
		{"the session's broker wake passes as a frame of no project", wake, own, "", framePasses()},
		{"the session's broker wake whose topic is its agent subject of no project passes", wake, ownNoProject, "", framePasses()},
		{"a broker wake whose topic is its own form subject is withheld", wake, wake, "", frameDrops(withheldProjectNotHeld)},
		{"a forward on the token's project's role lane on the session's Dispatch form of that project passes", ownDispatch, contracts.RoleSubject("PRIV", privRole), "", framePasses()},
		{"a forward on the token's project's lane naming another project's role, on the session's Dispatch form of that project, is withheld", ownDispatch, contracts.RoleSubject("PRIV", pubRole), "", frameDrops(withheldProjectNotHeld)},
		{"a send on the session's Dispatch form of no project whose topic is its agent subject of no project passes", "notifications.dispatch.agent._." + session, ownNoProject, "", framePasses()},
		{"the session's notice of the token's project passes", "notifications.envoy.notice.PRIV." + session, own, "", framePasses()},
		{"the session's notice of the token's project whose topic is its agent subject of no project passes", "notifications.envoy.notice.PRIV." + session, ownNoProject, "", framePasses()},
		{"the session's notice of a project the token does not list is withheld", "notifications.envoy.notice.PUB." + session, own, "", frameDrops(withheldProjectNotHeld)},
		{"the session's notice of no project passes", "notifications.envoy.notice._." + session, own, "", framePasses()},
		{"another session's Dispatch form is withheld", "notifications.dispatch.agent.PRIV.ses_other", contracts.AgentSubject("PRIV", "ses_other"), "", frameDrops(withheldAnotherSessionForm)},
		{"a subject under Dispatch's form that names no session is withheld", ownDispatch + ".extra", own, "", frameDrops(withheldAnotherSessionForm)},
		{"the session's own list is withheld", native.SessionListPrefix + session, own, "", frameDrops(withheldProjectNotHeld)},
		{"a frame on the session's own subject whose topic is its agent subject of no project is withheld", own, ownNoProject, "", frameDrops(withheldProjectNotHeld)},
		{"a frame on the session's own subject whose topic is another session's agent subject of no project is withheld", own, contracts.AgentSubject(contracts.NoProject, "ses_other"), "", frameDrops(withheldProjectNotHeld)},
		{"a frame on the session's agent subject with an empty project is withheld", contracts.AgentTopicPrefix + "." + session, own, "", frameDrops(copyrules.ForgedTopic)},
		{"a frame stored on the session's agent subject of no project is withheld", ownNoProject, ownNoProject, "", frameDrops(withheldProjectNotHeld)},
		{"a frame stored on the session's agent subject of no project whose topic is its agent subject is withheld", ownNoProject, own, "", frameDrops(withheldProjectNotHeld)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verdict := rules.edge(t, nil, projects, tc.subject, frame(tc.topic, tc.role))
			if verdict != tc.want {
				t.Fatalf("edgeFrameVerdict(subject=%q, topic=%q, role=%q) = {action %d, reason %q}, want {action %d, reason %q}",
					tc.subject, tc.topic, tc.role, verdict.action, verdict.reason, tc.want.action, tc.want.reason)
			}
		})
	}
	t.Run("task subagent topics", func(t *testing.T) {
		const agent = "notifications.agent."
		const alias = "subagent~c2VzX3Y~child"
		const legacy = agent + alias
		const concrete = agent + "PRIV." + alias
		for _, tc := range []struct {
			topic string
			allow bool
		}{
			{legacy, true},
			{concrete, true},
			{agent + "PUB." + alias, false},
			{agent + "*." + alias, false},
			{agent + "PRIV.subagent~c2VzX3Y~*", false},
			{agent + alias + ".lookalike", false},
			{agent + "subagent~c2VzX3c~child", false},
			{agent + "PRIV.ses_w", false},
		} {
			if reason, _, _ := edgeTopicRule(session, projects, tc.topic); (reason == "") != tc.allow {
				t.Errorf("edgeTopicRule(%q) = %q, allow = %t", tc.topic, reason, tc.allow)
			}
		}
		for _, tc := range []struct {
			name, subject, topic, role string
			allow                      bool
		}{
			{"legacy physical subject", legacy, legacy, "", true},
			{"concrete physical subject", concrete, concrete, "", true},
			{"other project", agent + "PUB." + alias, agent + "PUB." + alias, "", false},
			{"wildcard project", agent + "*." + alias, agent + "*." + alias, "", false},
			{"wildcard child", agent + "PRIV.subagent~c2VzX3Y~*", agent + "PRIV.subagent~c2VzX3Y~*", "", false},
			{"another parent", agent + "PRIV.subagent~c2VzX3c~child", agent + "PRIV.subagent~c2VzX3c~child", "", false},
			{"lookalike", legacy + ".lookalike", legacy + ".lookalike", "", false},
			{"same parent but another child", legacy, legacy + "-other", "", false},
			{"normal inbox is not an alias", own, legacy, privRole, false},
			{"a role mark cannot admit an alias frame", legacy, legacy, privRole, false},
			{"a project event cannot carry an alias envelope", ownIssue, concrete, "", false},
			{"an alias cannot carry a project event envelope", legacy, ownIssue, "", false},
			{"an alias frame must have a topic", legacy, "", "", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := rules.edge(t, nil, projects, tc.subject, frame(tc.topic, tc.role)); (got.action == framePass) != tc.allow {
					t.Errorf("edgeFrameVerdict(%q, topic %q, role %q) = %+v, allow = %t", tc.subject, tc.topic, tc.role, got, tc.allow)
				}
			})
		}
		data := []byte(`{"topic":"notifications.agent.subagent~c2VzX3Y~child","source":"human"}`)
		if got := rules.edge(t, nil, projects, legacy, data); got.action == framePass {
			t.Errorf("edgeFrameVerdict accepted a non-agent source on an alias")
		}
	})
}

func TestEdgeFrameVerdictReadsEachFieldByItsExactKey(t *testing.T) {
	t.Parallel()
	const session = "ses_v"
	rules := newRulesBothWays(t, session)
	own := contracts.LegacyAgentSubject(session)
	const privRole, pubRole = "legion-priv-priv-1-tester", "legion-pub-pub-1-tester"
	privLane, pubLane := contracts.RoleTopicPrefix+privRole, contracts.RoleTopicPrefix+pubRole
	const ownIssue = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	const otherIssue = "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	const github = "notifications.github.acme.pub.pr.1"
	projects := []string{"PRIV"}
	repositories := &edgeRepositories{now: time.Now, answers: map[string]repositoryAnswer{
		"PRIV": {repositories: []string{"acme/pub"}, readAt: time.Now()},
	}}

	type field struct{ key, value string }
	object := func(fields ...field) []byte {
		parts := make([]string, len(fields))
		for i, f := range fields {
			parts[i] = `"` + f.key + `":` + f.value
		}
		return []byte("{" + strings.Join(parts, ",") + "}")
	}
	text := func(s string) string {
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	payload := func(fields ...field) string { return text(string(object(fields...))) }
	const bom = "\xef\xbb\xbf"
	deep := strings.Repeat("[", 10_001) + strings.Repeat("]", 10_001)
	if json.Valid([]byte(deep)) {
		t.Fatal("encoding/json reads a value nested 10,001 deep; the deep rows test nothing")
	}
	pubRepo := payload(field{"repo", text("acme/pub")})
	secretRepo := payload(field{"repo", text("acme/secret")})
	privEvent := payload(field{"issue_key", text("PRIV-1")}, field{"project", text("PRIV")}, field{"type", text("comment.created")},
		field{"actor", `{"kind":"user","id":"alice"}`}, field{"payload", `{"id":"c-1","body":"PRIV's comment"}`})
	passed := frameVerdict{action: framePass, answered: true}
	notHeld := frameDrops(withheldProjectNotHeld)
	notInProject := frameDrops(withheldNotInProject)
	ambiguous := frameDrops(withheldAmbiguousKey)
	prototype := frameDrops(withheldPrototypeKey)

	type row struct {
		name                    string
		subject                 string
		data                    []byte
		want                    frameVerdict
		goTopic, goRole, goRepo string
	}
	rows := []row{
		{name: "the probe: another project's topic and a later Topic naming the session's own subject", subject: own,
			data: object(field{"topic", text(otherIssue)}, field{"Topic", text(own)}), want: ambiguous, goTopic: own},
		{name: "the probe without its Topic key (control)", subject: own,
			data: object(field{"topic", text(otherIssue)}), want: notHeld},
		{name: "the probe's keys the other way round", subject: own,
			data: object(field{"Topic", text(own)}, field{"topic", text(otherIssue)}), want: ambiguous, goTopic: otherIssue},
		{name: "a lone Topic key naming the session's own subject", subject: own,
			data: object(field{"Topic", text(own)}), want: ambiguous, goTopic: own},
		{name: "a lone Topic key naming another project under the token's project", subject: ownIssue,
			data: object(field{"Topic", text(otherIssue)}), want: ambiguous, goTopic: otherIssue},
		{name: "a topic key written top\\u0069c after topic", subject: own,
			data: object(field{"topic", text(otherIssue)}, field{`top\u0069c`, text(own)}), want: ambiguous, goTopic: own},
		{name: "a key written \\u0054opic after topic", subject: own,
			data: object(field{"topic", text(otherIssue)}, field{`\u0054opic`, text(own)}), want: ambiguous, goTopic: own},
		{name: "a lone topic key written top\\u0069c naming another project under the token's project", subject: ownIssue,
			data: object(field{`top\u0069c`, text(otherIssue)}), want: notHeld, goTopic: otherIssue},

		{name: "repeated topic keys on the session's own subject", subject: own,
			data: object(field{"topic", text(otherIssue)}, field{"topic", text(own)}), want: ambiguous, goTopic: own},
		{name: "repeated topic keys under the token's project", subject: ownIssue,
			data: object(field{"topic", text(otherIssue)}, field{"topic", text(ownIssue)}), want: ambiguous, goTopic: ownIssue},
		{name: "repeated topic keys of a GitHub event", subject: github,
			data: object(field{"topic", text(otherIssue)}, field{"topic", text(github)}, field{"payload", pubRepo}), want: ambiguous, goTopic: github},
		{name: "repeated topic keys of role lanes", subject: own,
			data: object(field{"topic", text(pubLane)}, field{"topic", text(privLane)}), want: ambiguous, goTopic: privLane},

		{name: "a byte order mark before another project's topic under the token's project", subject: ownIssue,
			data: append([]byte(bom), object(field{"topic", text(otherIssue)})...), want: notHeld},
		{name: "another project's topic beside a value nested 10,001 deep under the token's project", subject: ownIssue,
			data: object(field{"topic", text(otherIssue)}, field{"deep", deep}), want: notHeld},
		{name: "a byte order mark before the session's own message", subject: own,
			data: append([]byte(bom), object(field{"topic", text(own)})...), want: framePasses()},
		{name: "a byte order mark before another project's role mark", subject: own,
			data: append([]byte(bom), object(field{"topic", text(own)}, field{"role", text(pubRole)})...), want: notHeld},
		{name: "another project's role mark beside a value nested 10,001 deep", subject: own,
			data: object(field{"topic", text(own)}, field{"role", text(pubRole)}, field{"deep", deep}), want: notHeld},

		{name: "the session's own message with text after it", subject: own,
			data: []byte(`{"source":"agent","topic":"` + own + `","payload":"hi"} x`), want: notHeld},
		{name: "the session's own message with a misspelt literal", subject: own,
			data: []byte(`{"source":"agent","topic":"` + own + `","payload":tru}`), want: notHeld},
		{name: "the token's project's event with text after it (control: judged by its subject, as the encoding/json read judged it)", subject: ownIssue,
			data: []byte(`{"source":"dispatch","topic":"` + ownIssue + `","payload":` + privEvent + `} x`), want: framePasses()},
		{name: "another project's event with text after it, under the token's project", subject: ownIssue,
			data: []byte(`{"source":"dispatch","topic":"` + otherIssue + `","payload":` + privEvent + `} x`), want: notHeld},
		{name: "a GitHub event of the token's repository with text after it", subject: github,
			data: append(object(field{"topic", text(github)}, field{"payload", pubRepo}), " x"...), want: notInProject},
		{name: "control: a frame that is no JSON, under the token's project, passes by its subject as the encoding/json read passed it", subject: ownIssue,
			data: []byte("xxxxxxxx"), want: framePasses()},

		{name: "another project's role mark and a later Role of the token's project", subject: own,
			data: object(field{"topic", text(own)}, field{"role", text(pubRole)}, field{"Role", text(privRole)}), want: ambiguous, goRole: privRole},
		{name: "repeated role marks, the last of the token's project", subject: own,
			data: object(field{"topic", text(own)}, field{"role", text(pubRole)}, field{"role", text(privRole)}), want: ambiguous, goRole: privRole},
		{name: "the token's project's role mark and a later ROLE of another project", subject: own,
			data: object(field{"topic", text(own)}, field{"role", text(privRole)}, field{"ROLE", text(pubRole)}), want: ambiguous, goRole: pubRole},
		{name: "another project's role mark beside an event id written as a number", subject: own,
			data: object(field{"topic", text(own)}, field{"role", text(pubRole)}, field{"event_id", "4626"}), want: notHeld},

		{name: "a GitHub event of another repository and a later Payload of the token's", subject: github,
			data: object(field{"topic", text(github)}, field{"payload", secretRepo}, field{"Payload", pubRepo}), want: ambiguous, goRepo: "acme/pub"},
		{name: "repeated payload keys, the last of the token's repository", subject: github,
			data: object(field{"topic", text(github)}, field{"payload", secretRepo}, field{"payload", pubRepo}), want: ambiguous, goRepo: "acme/pub"},
		{name: "a GitHub payload naming another repository and a later Repo of the token's", subject: github,
			data: object(field{"topic", text(github)}, field{"payload", payload(field{"repo", text("acme/secret")}, field{"Repo", text("acme/pub")})}), want: ambiguous, goRepo: "acme/pub"},
		{name: "a GitHub payload with repeated repo keys, the last of the token's repository", subject: github,
			data: object(field{"topic", text(github)}, field{"payload", payload(field{"repo", text("acme/secret")}, field{"repo", text("acme/pub")})}), want: ambiguous, goRepo: "acme/pub"},
		{name: "a GitHub payload whose __proto__ key holds the token's repository", subject: github,
			data: object(field{"topic", text(github)}, field{"payload", payload(field{"__proto__", string(object(field{"repo", text("acme/pub")}))})}), want: prototype},
		{name: "a GitHub payload of the token's repository followed by another repository's object", subject: github,
			data: object(field{"topic", text(github)}, field{"payload", text(`{"repo":"acme/pub"} {"repo":"acme/secret","title":"secret"}`)}), want: notInProject},
		{name: "a GitHub payload of the token's repository with a misspelt literal", subject: github,
			data: object(field{"topic", text(github)}, field{"payload", text(`{"repo":"acme/pub","x":tru}`)}), want: notInProject},
		{name: "a GitHub payload of the token's repository beside a value nested 10,001 deep", subject: github,
			data: object(field{"topic", text(github)}, field{"payload", text(`{"repo":"acme/pub","deep":` + deep + `}`)}), want: notInProject},

		{name: "control: a topic of the token's project", subject: ownIssue,
			data: object(field{"topic", text(ownIssue)}), want: framePasses()},
		{name: "control: a topic of a project the token does not list", subject: otherIssue,
			data: object(field{"topic", text(otherIssue)}), want: notHeld},
		{name: "control: another project's topic under the token's project", subject: ownIssue,
			data: object(field{"topic", text(otherIssue)}), want: notHeld},
		{name: "control: the session's own message", subject: own,
			data: object(field{"topic", text(own)}), want: framePasses()},
		{name: "control: the token's project's role-lane forward", subject: own,
			data: object(field{"topic", text(privLane)}), want: framePasses()},
		{name: "control: another project's role-lane forward", subject: own,
			data: object(field{"topic", text(pubLane)}), want: notHeld},
		{name: "control: the token's project's role mark", subject: own,
			data: object(field{"topic", text(own)}, field{"role", text(privRole)}), want: framePasses()},
		{name: "control: another project's role mark", subject: own,
			data: object(field{"topic", text(own)}, field{"role", text(pubRole)}), want: notHeld},
		{name: "control: a GitHub event of the token's repository", subject: github,
			data: object(field{"topic", text(github)}, field{"payload", pubRepo}), want: passed},
		{name: "control: a GitHub event of another repository", subject: github,
			data: object(field{"topic", text(github)}, field{"payload", secretRepo}), want: frameVerdict{action: frameDrop, reason: withheldNotInProject, answered: true}},
		{name: "control: a GitHub header whose envelope names another project's topic", subject: github,
			data: object(field{"topic", text(otherIssue)}, field{"payload", pubRepo}), want: notHeld},
		{name: "control: brackets, a comma and an escaped quote in a string before another project's topic", subject: ownIssue,
			data: object(field{"x", text(`]},"{[`)}, field{"topic", text(otherIssue)}), want: notHeld, goTopic: otherIssue},
		{name: "control: a nested topic naming the token's project beside another project's top-level topic", subject: ownIssue,
			data: object(field{"nested", string(object(field{"topic", text(ownIssue)}, field{"Topic", text(ownIssue)}))}, field{"topic", text(otherIssue)}), want: notHeld, goTopic: otherIssue},
		{name: "control: nested topic keys of any case beside the token's project's own topic", subject: ownIssue,
			data: object(field{"nested", string(object(field{"Topic", text(otherIssue)}))}, field{"list", `[{"topic":1},"]"]`}, field{"topic", text(ownIssue)}), want: framePasses()},

		{name: "the session's merge-state copy of the token's repository passes", subject: "notifications.github._._.merge_state.ses_v.acme.pub.1",
			data: object(field{"topic", text(own)}, field{"payload", pubRepo}), want: passed},
		{name: "the session's merge-state copy whose payload names another repository than its subject is withheld", subject: "notifications.github._._.merge_state.ses_v.acme.pub.1",
			data: object(field{"topic", text(own)}, field{"payload", secretRepo}), want: frameVerdict{action: frameDrop, reason: withheldNotInProject, answered: true}},
		{name: "the session's merge-state copy whose payload names the token's repository and its subject another passes", subject: "notifications.github._._.merge_state.ses_v.acme.secret.1",
			data: object(field{"topic", text(own)}, field{"payload", pubRepo}), want: passed},
		{name: "the session's merge-state copy with repeated payload keys, the last of the token's repository", subject: "notifications.github._._.merge_state.ses_v.acme.pub.1",
			data: object(field{"topic", text(own)}, field{"payload", secretRepo}, field{"payload", pubRepo}), want: ambiguous, goRepo: "acme/pub"},
		{name: "another session's merge-state copy of the token's repository is withheld", subject: "notifications.github._._.merge_state.ses_other.acme.pub.1",
			data: object(field{"topic", text(contracts.LegacyAgentSubject("ses_other"))}, field{"payload", pubRepo}), want: frameDrops(withheldAnotherSessionForm)},
	}
	for _, variant := range []string{"Topic", "TOPIC", "tOpIc"} {
		rows = append(rows,
			row{name: "generic: another project's topic and a later " + variant + " of the token's project", subject: ownIssue,
				data: object(field{"topic", text(otherIssue)}, field{variant, text(ownIssue)}), want: ambiguous, goTopic: ownIssue},
			row{name: "GitHub: another project's topic and a later " + variant + " naming the GitHub event", subject: github,
				data: object(field{"topic", text(otherIssue)}, field{variant, text(github)}, field{"payload", pubRepo}), want: ambiguous, goTopic: github},
			row{name: "role: another project's role lane and a later " + variant + " naming the token's project's lane", subject: own,
				data: object(field{"topic", text(pubLane)}, field{variant, text(privLane)}), want: ambiguous, goTopic: privLane},
			row{name: "agent: another project's topic and a later " + variant + " naming the session's own subject", subject: own,
				data: object(field{"topic", text(otherIssue)}, field{variant, text(own)}), want: ambiguous, goTopic: own},
		)
	}
	for _, proto := range []string{"__proto__", `\u005f\u005fproto__`} {
		holding := func(fields ...field) string { return string(object(fields...)) }
		rows = append(rows,
			row{name: "generic: a " + proto + " key holding another project's topic under the token's project", subject: ownIssue,
				data: object(field{"source", text("dispatch")}, field{proto, holding(field{"topic", text(otherIssue)})}), want: prototype},
			row{name: "GitHub: a " + proto + " key holding another project's topic beside the token's repository", subject: github,
				data: object(field{"source", text("github")}, field{proto, holding(field{"topic", text(otherIssue)})}, field{"payload", pubRepo}), want: prototype},
			row{name: "role: a " + proto + " key holding another project's role mark under the session's own topic", subject: own,
				data: object(field{"topic", text(own)}, field{proto, holding(field{"role", text(pubRole)})}), want: prototype},
			row{name: "agent: a " + proto + " key holding another project's topic beside the session's own topic", subject: own,
				data: object(field{"topic", text(own)}, field{proto, holding(field{"topic", text(otherIssue)})}), want: prototype},
		)
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			var read struct {
				Topic   string `json:"topic"`
				Role    string `json:"role"`
				Payload string `json:"payload"`
			}
			_ = json.Unmarshal(tc.data, &read)
			var inner struct {
				Repo string `json:"repo"`
			}
			_ = json.Unmarshal([]byte(read.Payload), &inner)
			for _, check := range []struct{ what, want, got string }{
				{"topic", tc.goTopic, read.Topic},
				{"role mark", tc.goRole, read.Role},
				{"repository", tc.goRepo, inner.Repo},
			} {
				if check.want != "" && check.got != check.want {
					t.Fatalf("encoding/json reads the frame's %s as %q, want %q: the frame does not split the readers as the row says", check.what, check.got, check.want)
				}
			}
			verdict := rules.edge(t, repositories, projects, tc.subject, tc.data)
			if verdict != tc.want {
				t.Fatalf("edgeFrameVerdict(subject=%q, %s) = {action %d, reason %q, answered %t}, want {action %d, reason %q, answered %t}",
					tc.subject, tc.data[:min(len(tc.data), 200)], verdict.action, verdict.reason, verdict.answered, tc.want.action, tc.want.reason, tc.want.answered)
			}
		})
	}
}

func TestEdgeFrameVerdictTellsARoleAsTheRelayDoes(t *testing.T) {
	t.Parallel()
	const session = "ses_v"
	rules := newRulesBothWays(t, session)
	own := contracts.LegacyAgentSubject(session)
	const privRole, pubRole = "legion-priv-priv-1-tester", "legion-pub-pub-1-tester"
	const otherIssue = "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	projects := []string{"PRIV"}

	marked := func(role, more string) []byte {
		return []byte(`{"topic":"` + own + `","role":"` + role + `"` + more + `}`)
	}
	forward := func(role, more string) []byte {
		return []byte(`{"topic":"` + contracts.RoleTopicPrefix + role + `"` + more + `}`)
	}
	type row struct {
		name string
		data []byte
		role string
		want frameVerdict
	}
	var rows []row
	for _, c := range []struct {
		role string
		want frameVerdict
	}{
		{pubRole, frameDrops(withheldProjectNotHeld)},
		{privRole, framePasses()},
	} {
		key := store.RoleClaimKeyOf(c.role)
		rows = append(rows,
			row{c.role + ": a role-marked send", marked(c.role, ""), key, c.want},
			row{c.role + ": a role-marked send whose event id is a number", marked(c.role, `,"event_id":4626`), key, c.want},
			row{c.role + `: a role-marked send whose later "ROLE" key is empty`, marked(c.role, `,"ROLE":""`), key, frameDrops(withheldAmbiguousKey)},
			row{c.role + `: a role-lane forward whose later "TOPIC" key is the session's own subject`, forward(c.role, `,"TOPIC":"`+own+`"`), key, frameDrops(withheldAmbiguousKey)},
			row{c.role + ": a role-marked send after a byte order mark", append([]byte("\xef\xbb\xbf"), marked(c.role, "")...), key, c.want},
			row{c.role + ": a role-marked send with a value nested 10,001 deep", nestedDeep(marked(c.role, "")), key, c.want},
		)
	}
	rows = append(rows,
		row{"a role mark that is a number, under the session's own subject", []byte(`{"topic":"` + own + `","role":7}`), "", framePasses()},
		row{"a role mark that is a number, under another project's topic", []byte(`{"topic":"` + otherIssue + `","role":7}`), "", frameDrops(withheldProjectNotHeld)},
	)
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			frame, err := roleframe.Read(tc.data)
			switch {
			case tc.role == "" && !errors.Is(err, roleframe.ErrUnreadable):
				t.Fatalf("roleframe.Read = {role %q}, %v; want roleframe.ErrUnreadable", frame.Role, err)
			case tc.role != "" && (err != nil || frame.Role != tc.role):
				t.Fatalf("roleframe.Read = {role %q}, %v; want role %q", frame.Role, err, tc.role)
			}
			verdict := rules.edge(t, nil, projects, own, tc.data)
			if verdict != tc.want {
				t.Fatalf("edgeFrameVerdict(subject=%q) = {action %d, reason %q}, want {action %d, reason %q}",
					own, verdict.action, verdict.reason, tc.want.action, tc.want.reason)
			}
		})
	}
}

func TestEdgeFrameVerdictCountsARoleMarkOnlyOnAnAgentSubject(t *testing.T) {
	t.Parallel()
	const session = "ses_v"
	rules := newRulesBothWays(t, session)
	own := contracts.LegacyAgentSubject(session)
	const privRole, pubRole = "legion-priv-priv-1-tester", "legion-pub-pub-1-tester"
	privLane, pubLane := contracts.RoleTopicPrefix+privRole, contracts.RoleTopicPrefix+pubRole
	const ownIssue = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	const otherIssue = "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	const github = "notifications.github.acme.pub.pr.1"
	projects := []string{"PRIV"}
	notHeld := frameDrops(withheldProjectNotHeld)

	frame := func(fields ...[2]string) []byte {
		parts := make([]string, len(fields))
		for i, f := range fields {
			parts[i] = `"` + f[0] + `":` + f[1]
		}
		return []byte("{" + strings.Join(parts, ",") + "}")
	}
	text := func(s string) string {
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	topic := func(s string) [2]string { return [2]string{"topic", text(s)} }
	role := func(s string) [2]string { return [2]string{"role", text(s)} }
	pubComment := [2]string{"payload", text(`{"issue_key":"PUB-1","project":"PUB","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"body":"PUB's comment"}}`)}
	privComment := [2]string{"payload", text(`{"issue_key":"PRIV-1","project":"PRIV","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"body":"PRIV's comment"}}`)}
	dispatch, agent := [2]string{"source", text("dispatch")}, [2]string{"source", text("agent")}
	privKey, pubKey := store.RoleClaimKeyOf(privRole), store.RoleClaimKeyOf(pubRole)

	for _, tc := range []struct {
		name string
		data []byte
		role string
		want frameVerdict
	}{
		{"another project's issue topic under the token's role mark, as a frame of another source (the review's frame)",
			frame(topic(otherIssue), role(privRole), agent, pubComment), privKey, notHeld},
		{"another project's issue topic under the token's role mark, its Dispatch payload of the token's project",
			frame(topic(otherIssue), role(privRole), dispatch, privComment), privKey, notHeld},
		{"a GitHub event under the token's role mark",
			frame(topic(github), role(privRole), [2]string{"payload", text(`{"repo":"acme/secret"}`)}), privKey, notHeld},
		{"another session's agent subject under another project, with the token's role mark",
			frame(topic(contracts.AgentSubject("PUB", "ses_w")), role(privRole)), privKey, notHeld},
		{"the wildcard project's agent subject with the token's role mark",
			frame(topic(contracts.AgentTopicPrefix+"*."+session), role(privRole)), privKey, notHeld},
		{"no topic, with the token's role mark",
			frame(role(privRole), agent), privKey, notHeld},
		{"a null topic, with the token's role mark",
			frame([2]string{"topic", "null"}, role(privRole)), privKey, notHeld},
		{"a topic that is no string, with the token's role mark",
			frame([2]string{"topic", "7"}, role(privRole)), privKey, notHeld},
		{"the token's project's lane forward carrying another project's role mark",
			frame(topic(privLane), role(pubRole)), privKey, notHeld},

		{"control: the token's role-marked send on the session's own subject",
			frame(topic(own), role(privRole)), privKey, framePasses()},
		{"control: the token's role-marked send on the session's own subject in the new form",
			frame(topic(contracts.AgentSubject("PRIV", session)), role(privRole)), privKey, framePasses()},
		{"control: a kept or taken copy on the previous holder's subject",
			frame(topic(contracts.LegacyAgentSubject("ses_w")), role(privRole)), privKey, framePasses()},
		{"control: a copy on the previous holder's subject in the new form under the token's project",
			frame(topic(contracts.AgentSubject("PRIV", "ses_w")), role(privRole)), privKey, framePasses()},
		{"control: the token's project's lane forward",
			frame(topic(privLane), agent), privKey, framePasses()},
		{"control: the token's project's lane forward carrying its own role mark",
			frame(topic(privLane), role(privRole)), privKey, framePasses()},
		{"control: another project's lane forward carrying the token's role mark",
			frame(topic(pubLane), role(privRole)), pubKey, notHeld},
		{"control: another project's role mark on the session's own subject",
			frame(topic(own), role(pubRole)), pubKey, notHeld},
		{"control: another project's role mark on the token's project's event, withheld by that mark",
			frame(topic(ownIssue), role(pubRole)), pubKey, notHeld},
		{"control: the token's role mark on the token's project's event, judged by that event",
			frame(topic(ownIssue), role(privRole)), privKey, framePasses()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := roleframe.Read(tc.data); err != nil || got.Role != tc.role {
				t.Fatalf("roleframe.Read = {role %q}, %v; want role %q: the frame is not the role message the row says", got.Role, err, tc.role)
			}
			verdict := rules.edge(t, nil, projects, own, tc.data)
			if verdict != tc.want {
				t.Fatalf("edgeFrameVerdict(subject=%q, %s) = {action %d, reason %q}, want {action %d, reason %q}",
					own, tc.data, verdict.action, verdict.reason, tc.want.action, tc.want.reason)
			}
		})
	}
}

// TestEdgeFrameVerdictOfARolesCopyFromAFormerHoldersFormOfNoProject holds the edge's rule on a role's
// copy whose topic is the former holder's agent subject of no project: the role's new holder gets it when
// the copy was first read on that same session's own form, and only for the token's role and project. The
// record of an expired message is judged the same.
func TestEdgeFrameVerdictOfARolesCopyFromAFormerHoldersFormOfNoProject(t *testing.T) {
	t.Parallel()
	const reader, previous = "ses_v", "ses_w"
	const privRole, pubRole = "legion-priv-priv-1-tester", "legion-pub-pub-1-tester"
	rules := newRulesBothWays(t, reader)
	own, topic := contracts.LegacyAgentSubject(reader), contracts.AgentSubject(contracts.NoProject, previous)
	form := formSubject(t, contracts.NoProject, previous)
	notHeld := frameDrops(withheldProjectNotHeld)
	for _, row := range []struct {
		name, origin, role, project string
		want                        frameVerdict
	}{
		{"first read on the former holder's form", form, privRole, "PRIV", framePasses()},
		{"first read on another session's form", formSubject(t, contracts.NoProject, "ses_x"), privRole, "PRIV", notHeld},
		{"first read on the agent subject itself", topic, privRole, "PRIV", notHeld},
		{"with no first subject named", "", privRole, "PRIV", notHeld},
		{"for another project's role", form, pubRole, "PRIV", notHeld},
		{"of another project's event", form, privRole, "PUB", notHeld},
		{"for no role", form, "", "PRIV", notHeld},
	} {
		t.Run(row.name, func(t *testing.T) {
			name := "edge: " + row.project + "'s issue comment event"
			event := replacedIn(t, name, dispatchEventJSON(t, name), `"body":"`+row.project+`'s comment"`, `"body":"The build is green."`, 1)
			fields := map[string]string{"source": "dispatch", "topic": topic, "payload": event}
			if row.role != "" {
				fields["role"] = row.role
			}
			data, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			msg := bus.SessionMessage{Subject: own, Header: natsgo.Header{native.HeaderOriginSubject: {row.origin}}, Data: data}
			if verdict := rules.message(t, nil, []string{"PRIV"}, msg); verdict != row.want {
				t.Fatalf("edgeFrameVerdict(origin=%q, %s) = {action %d, reason %q}, want {action %d, reason %q}",
					row.origin, data, verdict.action, verdict.reason, row.want.action, row.want.reason)
			}
		})
	}
}

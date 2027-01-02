package calls

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/search"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	pageReader = "ses_r"
	readLog    = "log-a.v1"
	readTopic  = "notifications.dispatch.issue.>"
	alphaIssue = "notifications.dispatch.issue.ALPHA.ALPHA-1.issue.updated"
	readNonce  = "0123456789abcdef0123456789abcdef"

	rateReport   = "notifications.envoy.github_rate._app.5341305"
	dispatchRate = "notifications.envoy.github_rate._none.dispatch"
	privIssue    = "notifications.dispatch.issue.PRIV.PRIV-1.issue.updated"
	oddSubject   = "notifications.deploy.a\u00a0b"
	aCIEvent     = "notifications.github.acme.widgets.ci.status.failure"

	privateRecord = "private.ALPHA.notifications.dispatch.record.ALPHA.ALPHA-7.plan.recorded"
)

var readStored = time.UnixMilli(1798387190000)

func readCallOf(mayFollow ...string) *readCall {
	return &readCall{
		Calls:   New(Settings{MayFollow: mayFollow}),
		caller:  Caller{Session: pageReader, Scope: fullScope},
		request: native.SessionReadRequest{RequestID: readNonce, Topic: readTopic, Limit: 50},
	}
}

func viewerFor(member visible.Member, state visible.ListState, private ...string) copies.Viewer {
	reader := visible.ReaderOf(pageReader, fullScope)
	reader.Member = member
	return copies.Viewer{
		Reader: reader, Private: visible.PrivateList{State: state, Projects: private}, MayFollow: []string{topics.EveryTopic},
	}
}

func issueText(t *testing.T, subject, project, payload string) []byte {
	t.Helper()
	return textFrom(t, "dispatch", subject, `{"type":"issue.updated","issue_key":"`+project+`-1","actor":{"kind":"user","id":"alice"},"payload":`+payload+`}`)
}

func recordText(t *testing.T) []byte {
	t.Helper()
	return textFrom(t, "dispatch", contracts.PublicForm(privateRecord), `{"project":"ALPHA","type":"plan.recorded","issue_key":"ALPHA-7","actor":{"kind":"user","id":"alice"},"payload":{}}`)
}

func fullMember() native.CanonicalScope {
	scope := fullScope
	scope.Member = native.TokenMemberFull
	return scope
}

func textFrom(t *testing.T, source, topic, payload string) []byte {
	t.Helper()
	text, err := json.Marshal(map[string]any{
		"event_id": "event-1", "source": source, "source_event_id": "s-1", "topic": topic, "dedupe_key": "key-1", "issued_at": 1798387100000,
		"payload_summary": "a summary", "payload": payload, "trace_id": "trace-1",
	})
	require.NoError(t, err)
	return text
}

func logMessage(seq uint64, subject string, data []byte) search.Message {
	return search.Message{Seq: seq, Subject: subject, Data: data, StoredAt: readStored}
}

func TestWhatTheSubjectOfAMessageDecides(t *testing.T) {
	t.Parallel()
	subagentOf := func(session string) string {
		return "notifications.agent.subagent~" + base64.RawURLEncoding.EncodeToString([]byte(session)) + "~child"
	}
	limited, full := viewerFor(visible.LimitedMember, visible.ListWhole, "PRIV"), viewerFor(visible.FullMember, visible.ListWhole, "PRIV")
	for _, row := range []struct {
		name    string
		viewer  copies.Viewer
		subject string
		want    search.Verdict
	}{
		{"an event of a project of the rights", limited, alphaIssue, search.Open},
		{"an event of another project for a limited member", limited, "notifications.dispatch.issue.BETA.BETA-1.issue.updated", search.Closed},
		{"an event of another public project for a full member", full, "notifications.dispatch.issue.BETA.BETA-1.issue.updated", search.Open},
		{"an event of a private project outside the rights", full, "notifications.dispatch.issue.PRIV.PRIV-1.issue.updated", search.Closed},
		{"an event of a project while the private ones are unread", viewerFor(visible.FullMember, visible.ListUnread), "notifications.dispatch.issue.BETA.BETA-1.issue.updated", search.Unknown},
		{"a private name of a project of the rights", limited, privateRecord, search.Open},
		{"a private name of another project", full, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-7.plan.recorded", search.Closed},
		{"the agent subject of the session", limited, "notifications.agent.ses_r", search.Open},
		{"the agent subject of the session under a project", limited, "notifications.agent.ALPHA.ses_r", search.Open},
		{"the agent subject of another session", full, "notifications.agent.ses_b", search.Closed},
		{"the agent subject of another session under a project", full, "notifications.agent.ALPHA.ses_b", search.Closed},
		{"a subagent of the session", limited, subagentOf("ses_r"), search.Open},
		{"a subagent of another session", full, subagentOf("ses_b"), search.Closed},
		{"the lane from Dispatch to the session", limited, "notifications.dispatch.agent.ALPHA.ses_r", search.Open},
		{"the lane from Dispatch to another session", full, "notifications.dispatch.agent.ALPHA.ses_b", search.Closed},
		{"the merge state for another session", full, "notifications.github._._.merge_state.ses_b.acme.widgets.7", search.Closed},
		{"a merge state that names no session", full, "notifications.github._._.merge_state.ses_b", search.Closed},
		{"the merge state for the session", full, "notifications.github._._.merge_state.ses_r.acme.widgets.7", search.Open},
		{"the merge state for the session of a limited member", limited, "notifications.github._._.merge_state.ses_r.acme.widgets.7", search.Closed},
		{"a role", full, "notifications.role.ALPHA.reviewer", search.Closed},
		{"a notice to the session", full, "notifications.envoy.notice.ALPHA.ses_r", search.Closed},
		{"a wake of the session", full, "notifications.envoy.brokerwake.ses_r", search.Closed},
		{"a rate report of the daemon", full, rateReport, search.Open},
		{"a topic beside the rate reports", full, "notifications.envoy.github_rates._none.dispatch", search.Closed},
		{"mail that was kept for a role", full, "notifications.envoy.kept.role.reviewer", search.Closed},
		{"a report on the mail of another session", full, "notifications.envoy.exceptions.notifications.agent.ses_b", search.Closed},
		{"a takeover by a listener", full, "notifications.envoy.takeover.role.reviewer", search.Closed},
		{"the list of another session", full, "notifications.envoy.list.ses_b", search.Closed},
		{"a status of the daemon", full, "notifications.legion.acme.ACME-1", search.Closed},
		{"an instruction of the daemon to the session", full, "notifications.legion.alpha.input.v1.ses_r.instruction", search.Closed},
		{"an event of GitHub for a full member", full, "notifications.github.acme.widgets.push", search.Open},
		{"an event of GitHub for a limited member", limited, "notifications.github.acme.widgets.push", search.Closed},
		{"an event of CI", full, "notifications.github.acme.widgets.ci.build", search.Closed},
		{"a raw event of CI", full, "notifications.ci.acme", search.Closed},
		{"a team, whose projects the subject does not show", limited, "notifications.team.alpha", search.Open},
		{"a subject with a space that is not ASCII", limited, oddSubject, search.Open},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, row.want, readCallOf(topics.EveryTopic).judgeSubject(row.viewer, row.subject))
		})
	}
	t.Run("a topic that the settings close", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, search.Closed, readCallOf("notifications.team.>").judgeSubject(limited, alphaIssue))
	})
}

func TestWhatBecomesOfEachStoredMessage(t *testing.T) {
	t.Parallel()
	const team, private = "notifications.team.alpha", "private.ALPHA." + alphaIssue
	limited, full := viewerFor(visible.LimitedMember, visible.ListWhole, "PRIV"), viewerFor(visible.FullMember, visible.ListWhole, "PRIV")
	every := viewerFor(visible.FullMember, visible.ListWhole, "ALPHA")
	also := func(text []byte, field string) []byte {
		return []byte(strings.TrimSuffix(string(text), "}") + "," + field + "}")
	}
	agent := "notifications.agent.ses_r"
	again := func(first string) search.Message {
		message := logMessage(7, agent, textFrom(t, "agent", agent, "hello"))
		message.Header = nats.Header{native.HeaderOriginSubject: {first}}
		return message
	}
	whole := issueText(t, alphaIssue, "ALPHA", `{"blocked_by":["ALPHA-2"]}`)
	forged := logMessage(7, alphaIssue, textFrom(t, "whatsapp", alphaIssue, "{}"))
	twoTopics := logMessage(7, alphaIssue, []byte(`{"source":"dispatch","topic":"`+alphaIssue+`","topic":"`+privIssue+`","payload":"{}"}`))
	handedOver := logMessage(7, agent, whole)
	handedOver.Header = nats.Header{nats.MsgIdHdr: {agent + bus.HandedOverMark + "evt-1"}}
	for _, row := range []struct {
		name    string
		viewer  copies.Viewer
		message search.Message
		left    LeftOut
		waits   bool
		kind    string
		project string
		keeps   string
		lacks   string
		unasked bool
	}{
		{name: "an event of a project of the rights", viewer: limited, message: logMessage(7, alphaIssue, whole), kind: "message", project: "ALPHA", keeps: string(whole)},
		{name: "an event that speaks of a hidden project", viewer: limited, message: logMessage(7, alphaIssue, issueText(t, alphaIssue, "ALPHA", `{"blocked_by":["PRIV-2","ALPHA-2"]}`)),
			kind: "message", project: "ALPHA", keeps: "ALPHA-2", lacks: "PRIV-2"},
		{name: "an event that a hidden project protects", viewer: full, message: logMessage(7, alphaIssue, issueText(t, alphaIssue, "ALPHA", `{},"protected_projects":["PRIV"]`)), left: LeftWithheld},
		{name: "an event that asks for a login of another project", viewer: full, message: logMessage(7, alphaIssue, issueText(t, alphaIssue, "ALPHA", `{},"protected_projects":["login:CORE"]`)), left: LeftWithheld},
		{name: "a message of a team for a limited member", viewer: limited, message: logMessage(7, team, textFrom(t, "agent", team, "hello")), left: LeftWithheld},
		{name: "an ordinary message of a team", viewer: full, message: logMessage(7, team, textFrom(t, "agent", team, "hello")), kind: "message", keeps: "hello"},
		{name: "a message of a team with a role", viewer: full, message: logMessage(7, team, also(textFrom(t, "agent", team, "hello"), `"role":"ALPHA.reviewer"`)), left: LeftForged},
		{name: "a message of a team whose text names another topic", viewer: full, message: logMessage(7, team, textFrom(t, "agent", alphaIssue, "hello")), left: LeftForged},
		{name: "a message of a team with a field that stands twice", viewer: full, message: logMessage(7, team, also(textFrom(t, "agent", team, "hello"), `"payload":"other"`)), left: LeftForged},
		{name: "an event of no record under a private name", viewer: limited, message: logMessage(7, private, whole), left: LeftForged},
		{name: "an event of no record under a private name while the setting is off", unasked: true, viewer: limited, message: logMessage(7, private, whole), left: LeftWithheld},
		{name: "a record of a private project", viewer: limited, message: logMessage(7, privateRecord, recordText(t)), kind: "message", project: "ALPHA", keeps: "plan.recorded"},
		{name: "a text that names no project", viewer: limited, message: logMessage(7, "notifications.deploy.finished", textFrom(t, "agent", "notifications.deploy.finished", "hello")), left: LeftWithheld},
		{name: "a text that names another project", viewer: limited, message: logMessage(7, "notifications.deploy.finished", textFrom(t, "agent", "notifications.dispatch.issue.BETA.BETA-1.issue.updated", "hello")), left: LeftWithheld},
		{name: "a text that names a project of the rights", viewer: limited, message: logMessage(7, "notifications.deploy.finished", textFrom(t, "agent", alphaIssue, "hello")),
			kind: "message", keeps: "hello"},
		{name: "an event of Dispatch on the subject of a team", viewer: limited, message: logMessage(7, "notifications.team.alpha", issueText(t, "notifications.team.alpha", "ALPHA", `{}`)), left: LeftForged},
		{name: "a source that may not stand on its subject", viewer: limited, message: forged, left: LeftForged},
		{name: "a source that may not stand on its subject while the setting is off", unasked: true, viewer: limited, message: forged,
			kind: "message", project: "ALPHA", keeps: `"source":"whatsapp"`},
		{name: "a forged source whose text has no form", viewer: every, message: logMessage(7, alphaIssue, []byte(`{"source":"whatsapp"}`)), left: LeftForged},
		{name: "a text that is no envelope", viewer: every, message: logMessage(7, alphaIssue, []byte("hello")), left: LeftUnreadable},
		{name: "a text that is no envelope while another project is hidden", viewer: full, message: logMessage(7, alphaIssue, []byte("hello")), left: LeftUnreadable},
		{name: "a text that is no envelope for a limited member", viewer: limited, message: logMessage(7, alphaIssue, []byte("hello")), left: LeftUnreadable},
		{name: "a text that is no envelope of a hidden project", viewer: full, message: logMessage(7, privIssue, []byte("hello")), left: LeftWithheld},
		{name: "a text that is no envelope while the private projects are unread", viewer: viewerFor(visible.FullMember, visible.ListUnread), message: logMessage(7, privIssue, []byte("hello")), waits: true},
		{name: "a text of a team that is no envelope", viewer: every, message: logMessage(7, team, []byte("hello")), left: LeftForged},
		{name: "a text of Dispatch with two topics and no event id", viewer: every, message: twoTopics, left: LeftUnreadable},
		{name: "a text of Dispatch with two topics and no event id while a project is hidden", viewer: full, message: twoTopics, left: LeftWithheld},
		{name: "a subject with a space that is not ASCII", viewer: every, message: logMessage(7, oddSubject, textFrom(t, "agent", alphaIssue, "hello")), left: LeftUnreadable},
		{name: "a subject with a space that is not ASCII and a hidden project", viewer: full, message: logMessage(7, oddSubject, textFrom(t, "agent", privIssue, "hello")), left: LeftWithheld},
		{name: "a reference to a CI event that names another topic", viewer: every, message: logMessage(7, aCIEvent, textFrom(t, "envoy", "notifications.github.acme.gadgets.ci.status.failure", "{}")), left: LeftForged},
		{name: "a text on the topic of a CI event that is no reference", viewer: every, message: logMessage(7, aCIEvent, textFrom(t, "github", aCIEvent, "{}")), left: LeftForged},
		{name: "a text that is too large", viewer: limited, message: logMessage(7, alphaIssue, issueText(t, alphaIssue, "ALPHA", `{"text":"`+strings.Repeat("x", 1_000_000)+`"}`)),
			kind: "too_large", project: "ALPHA", keeps: `\"reason\":\"too_large\"`},
		{name: "own mail with a first name of a project of the rights", viewer: limited, message: again(alphaIssue), kind: "message", project: "ALPHA", keeps: "hello"},
		{name: "own mail with a first name of a hidden project", viewer: limited, message: again(privIssue), left: LeftWithheld},
		{name: "own mail that was handed over without its first name while a project is hidden", viewer: full, message: handedOver, left: LeftWithheld},
		{name: "own mail that was handed over without its first name while a project is hidden and the setting is off", unasked: true, viewer: full, message: handedOver, left: LeftWithheld},
		{name: "own mail that was handed over without its first name while no project is hidden", viewer: viewerFor(visible.FullMember, visible.ListWhole), message: handedOver, kind: "message", keeps: string(whole)},
		{name: "a rate report of the daemon", viewer: viewerFor(visible.FullMember, visible.ListWhole, "PRIV"), message: logMessage(7, rateReport, textFrom(t, "legion-daemon", rateReport, `{"calls":3}`)),
			kind: "message", keeps: `{\"calls\":3}`},
		{name: "a rate report of the daemon for a limited member", viewer: limited, message: logMessage(7, rateReport, textFrom(t, "legion-daemon", rateReport, `{"calls":3}`)), left: LeftWithheld},
		{name: "a rate report of Dispatch while a project is hidden", viewer: viewerFor(visible.FullMember, visible.ListWhole, "PRIV"), message: logMessage(7, dispatchRate, textFrom(t, "dispatch", dispatchRate, `{"calls":3}`)), left: LeftWithheld},
		{name: "a rate report of Dispatch while no project is hidden", viewer: viewerFor(visible.FullMember, visible.ListWhole), message: logMessage(7, dispatchRate, textFrom(t, "dispatch", dispatchRate, `{"calls":3}`)),
			kind: "message", keeps: `{\"calls\":3}`},
		{name: "an event while the private projects are not synced", viewer: viewerFor(visible.LimitedMember, visible.ListPartial), message: logMessage(7, alphaIssue, whole), waits: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, known := New(Settings{SourceCheck: !row.unasked}).storedMessageFor(row.viewer, readLog, row.message)
			require.Equal(t, !row.waits, known)
			require.Equal(t, row.left, got.left)
			if row.kind == "" {
				require.Zero(t, got.copied)
				return
			}
			require.Equal(t, row.kind, got.copied.Kind)
			require.Equal(t, row.project, got.copied.OriginProject)
			require.Equal(t, row.message.Subject, got.copied.OriginSubject)
			require.Equal(t, uint64(7), got.copied.LogSeq)
			require.Equal(t, uint64(1798387190000), got.copied.FirstAt)
			require.Contains(t, got.copied.Body, row.keeps)
			if row.lacks != "" {
				require.NotContains(t, got.copied.Body, row.lacks)
			}
		})
	}
}

func TestAStoredMessageGivesOnlyTheMentionKeysOfItsReader(t *testing.T) {
	t.Parallel()
	text, err := json.Marshal(contracts.Envelope{
		EventID: "event-1", Source: "dispatch", SourceEventID: "s-1", Topic: alphaIssue, DedupeKey: "key-1", IssuedAt: 1798387100000,
		PayloadSummary: "a summary", Payload: `{"type":"issue.updated","issue_key":"ALPHA-1","actor":{"kind":"user","id":"alice"},"payload":{}}`, TraceID: "trace-1",
		MentionDedupeKeys: map[string]string{pageReader: "own", "ses_old": "older", "ses_b": "of a stranger"},
	})
	require.NoError(t, err)
	viewer := viewerFor(visible.FullMember, visible.ListWhole)
	viewer.Reader.Replaced = []string{"ses_old"}
	got, known := New(Settings{}).storedMessageFor(viewer, readLog, logMessage(7, alphaIssue, text))
	require.True(t, known)
	require.Empty(t, got.left)
	require.Equal(t, map[string]string{pageReader: "own", "ses_old": "older"}, got.copied.MentionDedupeKeys)
}

func TestAWildcardBringsNoMessageToAnother(t *testing.T) {
	t.Parallel()
	const own, older, stranger = "notifications.agent." + pageReader, "notifications.agent.ses_old", "notifications.agent.ses_b"
	hello := textFrom(t, "agent", own, "hello")
	event := issueText(t, alphaIssue, "ALPHA", `{}`)
	of := textFrom(t, "agent", alphaIssue, "hello")
	for _, row := range []struct {
		name          string
		subject       string
		first         string
		text          []byte
		full, limited bool
	}{
		{name: "the event on its own topic", subject: alphaIssue, text: event, full: true, limited: true},
		{name: "mail of the session itself", subject: own, text: hello, full: true, limited: true},
		{name: "own mail that was an event first", subject: own, first: alphaIssue, text: event, full: true, limited: true},
		{name: "mail to an older session", subject: older, text: hello},
		{name: "mail to an older session under a project", subject: "notifications.agent.ALPHA.ses_old", text: hello},
		{name: "mail to a stranger", subject: stranger, text: hello},
		{name: "mail to a stranger about a project of the rights", subject: stranger, text: of},
		{name: "mail to a subagent of a stranger", subject: "notifications.agent.subagent~" + base64.RawURLEncoding.EncodeToString([]byte("ses_b")) + "~child", text: of},
		{name: "an event that was stored for a stranger", subject: stranger, first: alphaIssue, text: event},
		{name: "own mail that was of a stranger first", subject: own, first: stranger, text: of},
		{name: "own mail that was of an older session first", subject: own, first: older, text: of},
		{name: "own mail that was of a role first", subject: own, first: "notifications.role.ALPHA.reviewer", text: of},
		{name: "own mail that was a wake first", subject: own, first: "notifications.envoy.brokerwake." + pageReader, text: of},
		{name: "own mail that was kept for a role first", subject: own, first: "notifications.envoy.kept.role.ALPHA.reviewer", text: of},
		{name: "own mail that was a list first", subject: own, first: "notifications.envoy.list.ses_b", text: of},
		{name: "own mail that was a receipt first", subject: own, first: "envoy.private.direct_send.receipt", text: of},
		{name: "own mail that was an instruction to a stranger first", subject: own, first: "notifications.legion.alpha.input.v1.ses_b.instruction", text: of},
		{name: "own mail that was an instruction of no session first", subject: own, first: "notifications.legion.alpha.input.v1", text: of},
		{name: "own mail that was an instruction to the session first", subject: own, first: "notifications.legion.alpha.input.v1.ses_r.instruction", text: of, full: true, limited: true},
		{name: "own mail that was of Dispatch to a stranger first", subject: own, first: "notifications.dispatch.agent.ALPHA.ses_b", text: of},
		{name: "own mail that was a merge state of a stranger first", subject: own, first: "notifications.github._._.merge_state.ses_b.acme.widgets.7", text: of},
		{name: "own mail that was a merge state of no session first", subject: own, first: "notifications.github._._.merge_state.ses_b", text: of},
		{name: "own mail that was a merge state of the session first", subject: own, first: "notifications.github._._.merge_state.ses_r.acme.widgets.7", text: of, full: true},
		{name: "own mail that was a rate report first", subject: own, first: rateReport, text: of, full: true, limited: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for member, comes := range map[visible.Member]bool{visible.FullMember: row.full, visible.LimitedMember: row.limited} {
				r, viewer := readCallOf(topics.EveryTopic), viewerFor(member, visible.ListWhole, "PRIV")
				r.request.Topic, viewer.Reader.Replaced = "notifications.>", []string{"ses_old"}
				message := logMessage(7, row.subject, row.text)
				if row.first != "" {
					message.Header = nats.Header{native.HeaderOriginSubject: {row.first}}
				}
				page := search.Page{LogID: readLog, Reached: 7}
				if r.judgeSubject(viewer, row.subject) == search.Open {
					page.Messages = []search.Message{message}
				}
				got, err := r.answer(viewer, page)
				require.NoError(t, err)
				require.Equal(t, comes, len(got.Result.Messages) == 1, "member %d", member)
			}
		})
	}
}

func TestWhatAReadSaysToATopic(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		topic  string
		member string
		want   string
		leaves string
	}{
		{"the lane of the rate reports", "notifications.envoy.github_rate.>", "full", "", "private_projects"},
		{"one topic of the rate reports", rateReport, "full", "", "private_projects"},
		{"the lane of the rate reports for a limited member", "notifications.envoy.github_rate.>", "limited", "limited_member", ""},
		{"a lane beside the rate reports", "notifications.envoy.github_rates.>", "full", "private_lane", ""},
		{"every lane of Envoy", "notifications.envoy.>", "full", "private_lane", ""},
		{"the own notices", "notifications.envoy.notice.ALPHA.ses_r", "full", "private_lane", ""},
		{"the merge states of another session", "notifications.github._._.merge_state.ses_b.>", "full", "private_lane", ""},
		{"the own merge states", "notifications.github._._.merge_state.ses_r.>", "full", "", ""},
		{"the own merge states for a limited member", "notifications.github._._.merge_state.ses_r.>", "limited", "limited_member", ""},
		{"the CI events of a repository", "notifications.github.acme.widgets.ci.>", "full", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			verdict := mailrules.JudgeTopic(row.topic, mailrules.TopicFacts{
				Session: pageReader, Allowed: []string{topics.EveryTopic}, Member: row.member, ProjectAccess: "open", NoProjectTopic: true, ReachesPrivateProjects: true,
			})
			require.Equal(t, row.want, reasonFor(verdict))
			require.NotContains(t, verdict.LeavesOut, "direct_mail")
			if row.leaves != "" {
				require.Contains(t, verdict.LeavesOut, row.leaves)
			}
		})
	}
}

func TestAPageSaysWhatItsTopicLeavesOut(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		topic string
		want  []string
	}{
		{"every topic", "notifications.>", []string{"private_projects", "github_events", "no_project", "ci_events", "direct_mail"}},
		{"a topic that reaches no event of CI", "notifications.dispatch.>", []string{"private_projects", "no_project", "direct_mail"}},
		{"a project of the rights", "notifications.dispatch.issue.ALPHA.>", nil},
		{"the name of the session", "notifications.agent." + pageReader, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := readCallOf(topics.EveryTopic)
			r.request.Topic = row.topic
			for _, after := range []*native.SessionLogPlace{nil, {LogID: readLog, LogSeq: 100}} {
				r.request.After = after
				page := search.Page{LogID: readLog, Stored: []string{topics.EveryTopic}, Reached: 120, More: true}
				got, err := r.answer(viewerFor(visible.LimitedMember, visible.ListWhole), page)
				require.NoError(t, err)
				require.Equal(t, row.want, got.Result.LeavesOut)
			}
		})
	}
}

func TestACutLeavesTheIDOfTheMessage(t *testing.T) {
	t.Parallel()
	message := logMessage(7, alphaIssue, issueText(t, alphaIssue, "ALPHA", `{"blocked_by":["PRIV-2","ALPHA-2"]}`))
	calls := New(Settings{})
	cut, _ := calls.storedMessageFor(viewerFor(visible.LimitedMember, visible.ListWhole, "PRIV"), readLog, message)
	whole, _ := calls.storedMessageFor(viewerFor(visible.FullMember, visible.ListWhole), readLog, message)
	require.NotEqual(t, whole.copied.Body, cut.copied.Body)
	require.Len(t, cut.copied.MessageID, 64)
	require.Equal(t, whole.copied.MessageID, cut.copied.MessageID)
}

func TestHowFarAnAnswerReaches(t *testing.T) {
	t.Parallel()
	event := issueText(t, alphaIssue, "ALPHA", `{}`)
	large := issueText(t, alphaIssue, "ALPHA", `{"text":"`+strings.Repeat("x", 400_000)+`"}`)
	limited := viewerFor(visible.LimitedMember, visible.ListWhole)
	every := viewerFor(visible.FullMember, visible.ListWhole, "ALPHA")
	notSynced := viewerFor(visible.LimitedMember, visible.ListPartial)
	broken := func(seq uint64) search.Message { return logMessage(seq, alphaIssue, []byte("no envelope")) }
	team := logMessage(104, "notifications.team.alpha", textFrom(t, "agent", "notifications.team.alpha", "hello"))
	page := func(more bool, messages ...search.Message) search.Page {
		return search.Page{LogID: readLog, Reached: 120, More: more, Messages: messages, Unreadable: []search.Range{{From: 102, To: 103}, {From: 119, To: 119}}, Withheld: []uint64{101, 118}}
	}
	for _, row := range []struct {
		name       string
		viewer     copies.Viewer
		page       search.Page
		numbers    []uint64
		reached    uint64
		more       bool
		unreadable []native.SessionLogRange
		left       map[LeftOut]int
		stands     bool
	}{
		{name: "all that the search saw", viewer: limited, page: page(false, team, logMessage(105, alphaIssue, event), logMessage(117, alphaIssue, event)),
			numbers: []uint64{105, 117}, reached: 120, unreadable: []native.SessionLogRange{{From: 102, To: 103}, {From: 119, To: 119}}, left: map[LeftOut]int{LeftWithheld: 3}},
		{name: "three texts of which two fit", viewer: limited, page: page(false, logMessage(105, alphaIssue, large), logMessage(106, alphaIssue, large), logMessage(117, alphaIssue, large)),
			numbers: []uint64{105, 106}, reached: 116, more: true, unreadable: []native.SessionLogRange{{From: 102, To: 103}}, left: map[LeftOut]int{LeftWithheld: 1}},
		{name: "texts that nobody can read between the numbers that the leader lacks", viewer: every, page: page(false, broken(104), logMessage(105, alphaIssue, event), broken(117)),
			numbers: []uint64{105}, reached: 120, unreadable: []native.SessionLogRange{{From: 102, To: 103}, {From: 104, To: 104}, {From: 117, To: 117}, {From: 119, To: 119}},
			left: map[LeftOut]int{LeftWithheld: 2, LeftUnreadable: 2}},
		{name: "a text that nobody can read behind the end of a cut page", viewer: every,
			page:    page(false, broken(104), logMessage(105, alphaIssue, large), logMessage(106, alphaIssue, large), logMessage(110, alphaIssue, large), broken(117)),
			numbers: []uint64{105, 106}, reached: 109, more: true, unreadable: []native.SessionLogRange{{From: 102, To: 103}, {From: 104, To: 104}}, left: map[LeftOut]int{LeftWithheld: 1, LeftUnreadable: 1}},
		{name: "a message whose right cannot be read", viewer: notSynced, page: page(false, logMessage(105, alphaIssue, event)),
			reached: 104, more: true, unreadable: []native.SessionLogRange{{From: 102, To: 103}}, left: map[LeftOut]int{LeftWithheld: 1}},
		{name: "a right that cannot be read at the first number", viewer: notSynced, page: search.Page{LogID: readLog, Reached: 120, Messages: []search.Message{logMessage(101, alphaIssue, event)}}, stands: true},
		{name: "a right that cannot be read at the first number behind expired ones", viewer: notSynced,
			page: search.Page{LogID: readLog, Reached: 120, Expired: &search.Range{From: 101, To: 110}, Messages: []search.Message{logMessage(111, alphaIssue, event)}}, stands: true},
		{name: "an empty page that has moved", viewer: limited, page: search.Page{LogID: readLog, Reached: 101, More: true}, reached: 101, more: true, left: map[LeftOut]int{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := readCallOf(topics.EveryTopic)
			r.request.After = &native.SessionLogPlace{LogID: readLog, LogSeq: 100}
			row.page.Stored = []string{topics.EveryTopic}
			got, err := r.answer(row.viewer, row.page)
			if row.stands {
				require.ErrorIs(t, err, search.ErrNotMoved)
				var again *lists.TryAgain
				require.ErrorAs(t, err, &again)
				require.Equal(t, lists.CausePrivateProjects, again.Cause)
				return
			}
			require.NoError(t, err)
			var numbers []uint64
			for _, message := range got.Result.Messages {
				numbers = append(numbers, message.LogSeq)
			}
			require.Equal(t, row.numbers, numbers)
			require.Equal(t, row.reached, got.Result.Reached)
			require.Equal(t, row.more, got.Result.More)
			require.Equal(t, row.unreadable, got.Result.Unreadable)
			require.Equal(t, row.left, got.LeftOut)
			require.Equal(t, []string{"private_projects", "no_project"}, got.Result.LeavesOut)
			raw, err := native.EncodeSessionReadPageAnswer(native.SessionCallAnswer[native.SessionReadPageResult]{RequestID: readNonce, Result: &got.Result})
			require.NoError(t, err)
			require.LessOrEqual(t, len(raw), 1<<20)
		})
	}
}

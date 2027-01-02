package copies

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	ownName   = contracts.AgentTopicPrefix + own
	slackLane = "notifications.slack.T1."
	teamLane  = "notifications.team.standup"
)

func whole(private ...string) visible.PrivateList {
	return visible.PrivateList{State: visible.ListWhole, Projects: private}
}

func viewer(projects ...string) Viewer {
	return Viewer{
		Reader: visible.Reader{
			Session: own, Addressed: []string{replaced}, Replaced: []string{replaced}, Projects: projects, RightsKnown: true, Member: visible.LimitedMember, ScopeOpensMail: true,
		},
		Private: whole("PRIV"), MayFollow: []string{"notifications.>"},
	}
}

func ofFullMember(v Viewer) Viewer {
	v.Reader.Member = visible.FullMember
	return v
}

func withList(v Viewer, private visible.PrivateList) Viewer {
	v.Private = private
	return v
}

func encoded(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return string(data)
}

func envelope(t *testing.T, topic, source, payload string) string {
	t.Helper()
	return encoded(t, map[string]string{"topic": topic, "source": source, "payload": payload})
}

func entryOf(kind string, body native.CopyBody) Entry {
	return Entry{Seq: 41, Session: own, Subject: "mailbox", Header: headerOf(kind), StoredAt: storedAt, Body: &body}
}

func message(t *testing.T, subject, source string) Entry {
	t.Helper()
	return entryOf(native.SessionMailCopyKindMessage, bodyOf(subject, envelope(t, subject, source, "a text")))
}

func issueEvent(t *testing.T, project, kind, payload string) Entry {
	t.Helper()
	subject := contracts.DispatchIssueSubject(project, project+"-1", kind)
	return entryOf(native.SessionMailCopyKindMessage, bodyOf(subject, envelope(t, subject, "dispatch",
		`{"type":"`+kind+`","issue_key":"`+project+`-1","actor":{"kind":"user","id":"alice"},"payload":`+payload+`}`)))
}

func tooLarge(t *testing.T, subject, project string) Entry {
	t.Helper()
	body := bodyOf(subject, envelope(t, subject, "envoy", "a message of 2000000 bytes"))
	body.OriginProject = project
	return entryOf(native.SessionMailCopyKindTooLarge, body)
}

func byName(e Entry) native.SessionMailCopy {
	return native.SessionMailCopy{
		Session: e.Session, Seq: e.Seq, Before: e.Header.MailboxBefore, LogID: e.Header.LogID, LogSeq: e.Header.LogSeq,
		ListSeq: e.Header.ListSeq, MessageID: e.Header.MessageID, Kind: e.Header.Kind,
	}
}

func inFull(e Entry) native.SessionMailCopy {
	out := byName(e)
	out.FirstAt, out.PublicationDigest, out.Publisher = e.Body.FirstAt, e.Body.PublicationDigest, e.Body.Publisher
	out.MentionDedupeKeys, out.OriginSubject, out.OriginProject = e.Body.MentionDedupeKeys, e.Body.OriginSubject, e.Body.OriginProject
	out.Body = e.Body.Body
	return out
}

func TestEachAnswerOfVisibleBecomesOneStep(t *testing.T) {
	t.Parallel()
	input, err := native.AgentInputSubject("infra", replaced, native.AgentInputInstruction)
	require.NoError(t, err)
	mentioning := issueEvent(t, "INFRA", "issue.updated", `{"blocked_by":["PUB-3","INFRA-2"]}`)
	shown := inFull(mentioning)
	shown.Body = strings.Replace(shown.Body, `\"PUB-3\",`, "", 1)
	require.NotEqual(t, mentioning.Body.Body, shown.Body)
	quoting := issueEvent(t, "INFRA", "comment.created",
		`{"id":"c1","author":{"kind":"user","id":"alice"},"body":"a plain reply","reply_block":{"node":"comment/1#b2","block_id":"b2","text":"a quoted secret"}}`)
	uncuttable := issueEvent(t, "PUB", "issue.updated", `{"blocked_by":["PRIV-2"]}`)
	uncuttable.Body.Body = strings.TrimSuffix(uncuttable.Body.Body, "}") + `,"x":1,"X":2}`

	damaged := Entry{Seq: 41, Session: own, Header: headerOf(native.SessionMailCopyKindMessage), Fault: errors.New("a damaged body")}
	unreadable := byName(damaged)
	unreadable.Fault = "a damaged body"
	later := damaged
	later.Header.Kind, later.Fault = "later_kind", errors.New("a later kind")
	unknown := byName(later)
	unknown.Fault = "a later kind"
	removed := Entry{Seq: 41, Session: own, Header: headerOf(native.SessionMailCopyKindProjectRemoved), Removed: &native.RemovalBody{FirstAt: firstAt, OriginProject: "PRIV"}}
	word := byName(removed)
	word.FirstAt, word.OriginProject = firstAt, "PRIV"
	inherited := removed
	inherited.Session = replaced
	recovered := message(t, ownName, "agent")
	recovered.Header.MailboxID = "mail-0"

	infra, unlisted, partial := viewer("INFRA"), visible.PrivateList{}, visible.PrivateList{State: visible.ListPartial}
	closed := viewer("INFRA")
	closed.Reader.ScopeOpensMail = false
	const plan = contracts.PrivatePrefix + "PRIV." + contracts.DispatchRecordTopicPrefix + "PRIV.PRIV-1.plan.recorded"
	private := entryOf(native.SessionMailCopyKindMessage, bodyOf(plan, envelope(t, contracts.PublicForm(plan), "dispatch",
		`{"type":"plan.recorded","project":"PRIV","issue_key":"PRIV-1","actor":{"kind":"user","id":"alice"},"payload":{}}`)))
	for _, row := range []struct {
		name  string
		v     Viewer
		entry Entry
		want  Judged
	}{
		{"whole", infra, issueEvent(t, "INFRA", "issue.updated", `{}`), Judged{Disposition: "copy", Copy: inFull(issueEvent(t, "INFRA", "issue.updated", `{}`))}},
		{"cut", infra, mentioning, Judged{Disposition: "copy", Copy: shown}},
		{"withheld", infra, issueEvent(t, "PRIV", "issue.updated", `{}`), Judged{Disposition: "hidden"}},
		{"no mail in the rights", closed, message(t, ownName, "agent"), Judged{Disposition: "hidden"}},
		{"instruction to a replaced session", infra, message(t, input, "legion-daemon"), Judged{Disposition: "daemon"}},
		{"not now", withList(infra, partial), issueEvent(t, "INFRA", "issue.updated", `{}`), Judged{}},
		{"not now with a text", withList(ofFullMember(infra), unlisted), quoting, Judged{}},
		{"not now with an error", withList(ofFullMember(viewer("PUB")), unlisted), uncuttable, Judged{}},
		{"cannot be cut", ofFullMember(viewer("PUB")), uncuttable, Judged{Disposition: "hidden"}},
		{"damaged", closed, damaged, Judged{Disposition: "copy", Copy: unreadable}},
		{"later kind", closed, later, Judged{Disposition: "copy", Copy: unknown}},
		{"project removed", infra, removed, Judged{Disposition: "copy", Copy: word}},
		{"project removed for a replaced session", infra, inherited, Judged{Disposition: RemovedForAnother}},
		{"project removed for a replaced session, and the reader has it", ofFullMember(viewer("PRIV")), inherited, Judged{Disposition: RemovedForAnother}},
		{"project removed for a replaced session, and no mail in the rights", closed, inherited, Judged{Disposition: RemovedForAnother}},
		{"from before a recovery", infra, recovered, Judged{Disposition: "copy", Copy: inFull(recovered)}},
		{"private name", viewer("PRIV"), private, Judged{Disposition: "copy", Copy: inFull(private)}},
		{"private name of a text too large", viewer("PRIV"), tooLarge(t, plan, "PRIV"), Judged{Disposition: "copy", Copy: inFull(tooLarge(t, plan, "PRIV"))}},
		{"gap", infra, Entry{Seq: 41, Session: own, Header: headerOf(native.SessionLiveGap), Gap: &native.FanoutGap{Since: firstAt}}, Judged{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := Judge(row.v, row.entry)
			require.Equal(t, row.want, got)
			if got.Disposition != "copy" {
				return
			}
			got.Copy.HandledElsewhere = native.SessionHandledElsewhereNo
			_, err := native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{
				RequestID: strings.Repeat("d", 32),
				Result: &native.SessionMailPage{
					MailboxID: "mail-1", LogID: "log-1", Through: map[string]native.SessionPlace{own: {Seq: 41, LogID: "log-1", LogSeq: 900}},
					Copies: []native.SessionMailCopy{got.Copy},
				},
			})
			require.NoError(t, err, "a page cannot hold this copy")
		})
	}
}

func TestAPrivateNameThatIsNoRecordStaysHidden(t *testing.T) {
	t.Parallel()
	v := ofFullMember(viewer("PRIV"))
	input, err := native.AgentInputSubject("priv", own, native.AgentInputInstruction)
	require.NoError(t, err)
	for name, first := range map[string]string{"instruction": input, "event of Slack": slackLane + "C3.message", "mail to the session": contracts.LegacyAgentSubject(own)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entry := message(t, ownName, "agent")
			entry.Header.FirstSubject = first
			require.Equal(t, "copy", Judge(v, entry).Disposition)
			entry.Header.FirstSubject = contracts.PrivateSubject("PRIV", first)
			require.Equal(t, Judged{Disposition: "hidden"}, Judge(v, entry),
				"visible.InputSession and visible.Copy.DirectTo compare names with their private prefix: they have to go by contracts.PublicForm before such a copy goes out")
		})
	}
}

func TestTheTextGoesOutByteForByte(t *testing.T) {
	t.Parallel()
	const odd = `"payload" :	"a\u0062 \/ <&> \ud83d\ude00 é" , "more":{ "github_body":1, "list":[1e2 ,1.0 ] }`
	for _, row := range []struct{ name, text, want string }{
		{"nothing to cut", "\n{ " + odd + " }\r\n", "\n{ " + odd + " }\r\n"},
		{"first", `{ "github_body" : "{\"n\":[1,2]}" , ` + odd + `}`, `{ ` + odd + `}`},
		{"between", `{"x":1 , "github_body":"a, \"b\"" , ` + odd + ` }`, `{"x":1 , ` + odd + ` }`},
		{"last", `{` + odd + `, "github_body":{"x":[]}}`, `{` + odd + `}`},
		{"alone", `{ "github_body":null }`, `{ }`},
		{"twice in front", `{"github_body":1,"github_body":2,"x":3}`, `{"x":3}`},
		{"twice behind", `{"x":3,"github_body":1,"github_body":2}`, `{"x":3}`},
		{"with an escape in its name", `{"x":3,"github\u005fbody":1}`, `{"x":3}`},
		{"the mark of one that was left out", `{"github_body_omitted":{"repository":"a/b"},"github_body":1}`, `{"github_body_omitted":{"repository":"a/b"}}`},
		{"no object", `["github_body",1]`, `["github_body",1]`},
		{"no JSON", `{"github_body":1,"x`, `{"github_body":1,"x`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			text := []byte(row.text)
			require.Equal(t, row.want, string(without(text, "github_body")))
			require.Equal(t, row.text, string(text), "the stored text was changed")
		})
	}

	sent := entryOf(native.SessionMailCopyKindMessage, bodyOf(ownName, `{ "topic" : "`+ownName+`" , `+odd+` ,"github_body":"{}"}`))
	require.Equal(t, `{ "topic" : "`+ownName+`" , `+odd+`}`, Judge(viewer(), sent).Copy.Body)
}

func TestACopyFromSlackIsOfNoProject(t *testing.T) {
	t.Parallel()
	limited := viewer("INFRA")
	full, unsaid := ofFullMember(limited), limited
	unsaid.Reader.Member = visible.Member(0)
	sent := message(t, slackLane+"C1.message", "slack")
	for _, row := range []struct {
		name  string
		v     Viewer
		entry Entry
		want  string
	}{
		{"a private project", limited, sent, "hidden"},
		{"a private project and a thread", limited, message(t, slackLane+"C1.thread.1798387100_000100.reply", "slack"), "hidden"},
		{"a private project and a text that was too large", limited, tooLarge(t, slackLane+"C1.message", ""), "hidden"},
		{"a private project and no word of the member", unsaid, sent, "hidden"},
		{"a private project and a full member", full, sent, "copy"},
		{"no private project", withList(limited, whole()), sent, "hidden"},
		{"no private project and a full member", withList(full, whole()), sent, "copy"},
		{"list unread", withList(limited, visible.PrivateList{}), sent, "hidden"},
		{"list partial", withList(limited, visible.PrivateList{State: visible.ListPartial}), sent, "hidden"},
		{"list unread and a full member", withList(full, visible.PrivateList{}), sent, ""},
		{"list partial and a full member", withList(full, visible.PrivateList{State: visible.ListPartial}), sent, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, row.want, Judge(row.v, row.entry).Disposition)
		})
	}
}

func TestACopyIsHiddenFromWhoDoesNotSeeAProjectThatProtectsIt(t *testing.T) {
	t.Parallel()
	for project, want := range map[string]string{"OWN": "copy", "PRIV": "hidden"} {
		entry := message(t, ownName, "agent")
		entry.Body.ProtectedProjects.Projects = []string{project}
		require.Equal(t, want, Judge(viewer("OWN"), entry).Disposition, project)
	}
}

func TestACopyIsHiddenFromALoginThatItDoesNotAskFor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		asked []string
		want  string
	}{{[]string{"OWN"}, "copy"}, {[]string{"OTHER", "OWN"}, "copy"}, {[]string{"OTHER"}, "hidden"}, {nil, "hidden"}} {
		for _, entry := range []Entry{message(t, ownName, "agent"), tooLarge(t, ownName, "")} {
			entry.Body.ProtectedProjects.Login = native.NewLoginEntry(row.asked, 0)
			for name, v := range map[string]Viewer{"limited": viewer("OWN"), "full": ofFullMember(viewer("OWN")), "full, no private project": withList(ofFullMember(viewer("OWN")), whole())} {
				require.Equal(t, row.want, Judge(v, entry).Disposition, "%s %s asks for %v", name, entry.Header.Kind, row.asked)
			}
		}
	}
}

func TestACopyThatWasTooLargeIsOfTheProjectBesideIt(t *testing.T) {
	t.Parallel()
	protected := func(project string, projects ...string) Entry {
		entry := tooLarge(t, ownName, project)
		entry.Body.ProtectedProjects.Projects = projects
		return entry
	}
	for _, row := range []struct {
		name  string
		v     Viewer
		entry Entry
		want  string
	}{
		{"an own project", viewer("OWN"), tooLarge(t, teamLane, "OWN"), "copy"},
		{"another project", viewer("OWN"), tooLarge(t, ownName, "PRIV"), "hidden"},
		{"another project, full member", ofFullMember(viewer("OWN")), tooLarge(t, teamLane, "PRIV"), "hidden"},
		{"none", viewer("OWN"), tooLarge(t, ownName, ""), "copy"},
		{"none, protected by an own project", viewer("OWN"), protected("", "OWN"), "copy"},
		{"none, protected by another project", viewer("OWN"), protected("", "OWN", "PRIV"), "hidden"},
		{"an own project, protected by another", viewer("OWN"), protected("OWN", "PRIV"), "hidden"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, row.want, Judge(row.v, row.entry).Disposition)
		})
	}
}

func TestAHandedOverMessageIsOfTheProjectOfItsFirstSubject(t *testing.T) {
	t.Parallel()
	const stranger = "ses_x"
	limited, full := viewer("INFRA"), ofFullMember(viewer("INFRA"))
	limitedToAll, fullToAll := viewer("INFRA", "PRIV"), ofFullMember(viewer("INFRA", "PRIV"))
	first := func(subject string, e Entry) Entry {
		e.Header.FirstSubject = subject
		return e
	}
	sent := message(t, ownName, "agent")
	toAnother := first(contracts.LegacyAgentSubject(stranger), sent)
	toRole := first(contracts.RoleTopicPrefix+"PRIV.reviewer", sent)
	unknown := first(native.FirstSubjectUnknown, sent)
	inputTo := func(session, subject string) Entry {
		input, err := native.AgentInputSubject("infra", session, native.AgentInputInstruction)
		require.NoError(t, err)
		return first(input, message(t, subject, "legion-daemon"))
	}
	fromPerson := personalMessage(t, stranger)
	fromSlack := first(slackLane+"C3.message", sent)
	for _, row := range []struct {
		name  string
		v     Viewer
		entry Entry
		want  string
	}{
		{"to another session", full, toAnother, "copy"},
		{"to another session as a limited member", limited, toAnother, "copy"},
		{"to a role of a private project", full, toRole, "hidden"},
		{"to a role of a private project as a limited member", limited, toRole, "hidden"},
		{"to a role of a private project with the right", limitedToAll, toRole, "copy"},
		{"not known", full, unknown, "hidden"},
		{"not known with every right", fullToAll, unknown, "copy"},
		{"not known as a limited member", limitedToAll, unknown, "hidden"},
		{"not known while the list is unread", withList(fullToAll, visible.PrivateList{}), unknown, ""},
		{"without a first subject", full, sent, "copy"},
		{"without a first subject as a limited member", limited, sent, "copy"},
		{"from a person to another session", full, first(contracts.LegacyAgentSubject(stranger), fromPerson), "copy"},
		{"from a person to another session as a limited member", limited, first(contracts.LegacyAgentSubject(stranger), fromPerson), "copy"},
		{"from a person to another session without a first subject", full, fromPerson, "hidden"},
		{"instruction to a session not known", full, inputTo(stranger, contracts.LegacyAgentSubject(replaced)), "daemon"},
		{"instruction to a session not known as a limited member", limited, inputTo(stranger, contracts.LegacyAgentSubject(replaced)), "daemon"},
		{"instruction to a session not known under the own name", full, inputTo(stranger, ownName), "daemon"},
		{"instruction to the session itself", full, inputTo(own, ownName), "copy"},
		{"from Slack", full, fromSlack, "copy"},
		{"from Slack as a limited member", limited, fromSlack, "hidden"},
		{"from Slack as a limited member with every right", limitedToAll, fromSlack, "hidden"},
		{"from Slack as a limited member while the list is unread", withList(limited, visible.PrivateList{}), fromSlack, "hidden"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			want := Judged{Disposition: row.want}
			if row.want == "copy" {
				want.Copy = inFull(row.entry)
			}
			require.Equal(t, want, Judge(row.v, row.entry))
		})
	}
}

func personalMessage(t *testing.T, to string) Entry {
	t.Helper()
	data, err := os.ReadFile("../../../cmd/listener/testdata/dispatch-frames.json")
	require.NoError(t, err)
	var written struct {
		Frames map[string]string `json:"frames"`
	}
	require.NoError(t, json.Unmarshal(data, &written))
	const name = "a person's message in the session's own conversation"
	require.Contains(t, written.Frames, name)
	return entryOf(native.SessionMailCopyKindMessage, bodyOf(ownName, strings.ReplaceAll(written.Frames[name], "ses_v", to)))
}

func directMail(t *testing.T) map[string]Entry {
	t.Helper()
	const ofOwn, ofReplaced = "subagent~c2VzX2M~child", "subagent~c2VzX2E~child"
	mail := map[string]Entry{"a person's message": personalMessage(t, own)}
	for name, subject := range map[string]string{
		"own name":                         ownName,
		"own name under a project":         contracts.AgentSubject("ACME", own),
		"name of a replaced session":       contracts.LegacyAgentSubject(replaced),
		"own subagent":                     contracts.LegacyAgentSubject(ofOwn),
		"own subagent under a project":     contracts.AgentSubject("ACME", ofOwn),
		"subagent of a replaced session":   contracts.LegacyAgentSubject(ofReplaced),
		"role":                             contracts.RoleTopicPrefix + "lead-reviewer",
		"notice of an undelivered message": native.NoticePrefix + "_." + own,
	} {
		mail[name] = message(t, subject, "agent")
	}
	return mail
}

func TestDirectMailGoesOutWhileTheListCannotBeRead(t *testing.T) {
	t.Parallel()
	for state, v := range map[string]Viewer{
		"list unread":  withList(viewer("INFRA"), visible.PrivateList{}),
		"list partial": withList(viewer("INFRA"), visible.PrivateList{State: visible.ListPartial}),
	} {
		for name, entry := range directMail(t) {
			t.Run(state+"/"+name, func(t *testing.T) {
				t.Parallel()
				require.Equal(t, Judged{Disposition: "copy", Copy: inFull(entry)}, Judge(v, entry))
			})
		}
		t.Run(state+"/subagent of another session", func(t *testing.T) {
			t.Parallel()
			require.Equal(t, Judged{Disposition: "hidden"}, Judge(v, message(t, contracts.LegacyAgentSubject("subagent~c2VzX3g~child"), "agent")))
		})
	}
}

func TestOnlyTheSessionThatDirectMailNamesSeesMoreOfItsSenderThanTheID(t *testing.T) {
	t.Parallel()
	const ofOwn, ofReplaced = "subagent~c2VzX2M~child", "subagent~c2VzX2E~child"
	sender := map[string]any{"session_id": "ses_x", "title": "a title", "roles": []string{"legion-priv-priv-7-implementer"}}
	for name, c := range map[string]struct {
		mailbox, subject string
		byID             bool
	}{
		"own name":                        {own, ownName, false},
		"own subagent":                    {own, contracts.LegacyAgentSubject(ofOwn), false},
		"role":                            {own, contracts.RoleTopicPrefix + "lead-reviewer", false},
		"role, before the handover":       {replaced, contracts.RoleTopicPrefix + "lead-reviewer", false},
		"team, before the handover":       {replaced, teamLane, false},
		"replaced session":                {replaced, contracts.LegacyAgentSubject(replaced), true},
		"replaced session, by project":    {replaced, contracts.AgentSubject("ACME", replaced), true},
		"subagent of a replaced session":  {replaced, contracts.LegacyAgentSubject(ofReplaced), true},
		"notice for the replaced session": {replaced, native.NoticePrefix + "_." + replaced, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entry := entryOf(native.SessionMailCopyKindMessage, bodyOf(c.subject, encoded(t, map[string]any{
				"topic": c.subject, "source": "agent", "payload": "a text", "sender": sender,
			})))
			entry.Session = c.mailbox
			want := inFull(entry)
			if c.byID {
				want.Body = strings.Replace(want.Body, encoded(t, sender), `{"session_id":"ses_x"}`, 1)
				require.NotEqual(t, entry.Body.Body, want.Body)
			}
			require.Equal(t, Judged{Disposition: "copy", Copy: want}, Judge(ofFullMember(viewer("ACME")), entry))
		})
	}
}

func TestACopyOfAClosedTopicIsWithheld(t *testing.T) {
	t.Parallel()
	event := issueEvent(t, "INFRA", "issue.updated", `{}`)
	following := func(patterns ...string) Viewer {
		v := viewer("INFRA")
		v.MayFollow = patterns
		return v
	}
	listed := func(v Viewer, topics ...string) Viewer {
		v.Listed = topics
		return v
	}
	family := contracts.DispatchIssueTopicPrefix + "INFRA.>"
	noProject := listed(following("notifications.slack.>"), family)
	noProject.Reader = viewer("ACME").Reader
	for _, row := range []struct {
		name string
		v    Viewer
		want string
	}{
		{"every topic", following("notifications.>"), "copy"},
		{"its family", following("notifications.slack.>", contracts.DispatchIssueTopicPrefix+"INFRA.>"), "copy"},
		{"another family", following("notifications.slack.>"), "hidden"},
		{"no topic", following(), "hidden"},
		{"its issue", following(contracts.DispatchIssueTopicPrefix + "INFRA.INFRA-1.>"), "copy"},
		{"its issue in the short form", following(contracts.DispatchIssueTopicPrefix + "INFRA-1.>"), "copy"},
		{"another issue in the short form", following(contracts.DispatchIssueTopicPrefix + "INFRA-2.>"), "hidden"},
		{"what is below it", following(event.Body.OriginSubject + ".>"), "hidden"},
		{"its family, on the list too", listed(following(family), family), "copy"},
		{"another family, with its own on the list", listed(following("notifications.slack.>"), family), ""},
		{"another family, with its issue in the short form on the list", listed(following("notifications.slack.>"), contracts.DispatchIssueTopicPrefix+"INFRA-1.>"), ""},
		{"another family, with a third on the list", listed(following("notifications.slack.>"), "notifications.team.>"), "hidden"},
		{"another family, with its own on the list, of a project that the session does not see", noProject, "hidden"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, row.want, Judge(row.v, event).Disposition)
		})
	}
	mail := directMail(t)
	mail["notice to a controller"] = message(t, contracts.LegionNoticeTopicPrefix+"infra"+contracts.ControllerNoticeSuffix, "legion-daemon")
	for name, entry := range mail {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, "copy", Judge(following("notifications.slack.>"), entry).Disposition)
		})
	}
}

func TestACopyFromBeforeTheMoveIsPassed(t *testing.T) {
	t.Parallel()
	hidden, damaged := issueEvent(t, "PRIV", "issue.updated", `{}`), message(t, ownName, "agent")
	damaged.Body, damaged.Fault = nil, errors.New("a damaged body")
	for name, entry := range map[string]Entry{"message": message(t, ownName, "agent"), "hidden": hidden, "damaged": damaged} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := viewer("INFRA")
			stays := Judge(v, entry).Disposition
			require.NotEmpty(t, stays)
			var got []string
			for _, v.Move = range []uint64{1, 2, 3} {
				got = append(got, Judge(v, entry).Disposition)
			}
			require.Equal(t, append(slices.Repeat([]string{stays}, 2), "before_move"), got)
		})
	}
}

func TestAPageGivesOnlyTheMentionKeysOfItsReader(t *testing.T) {
	t.Parallel()
	const stranger = "ses_stranger"
	of := func(names ...string) map[string]string {
		keys := map[string]string{}
		for _, name := range names {
			keys[name] = "mention of " + name
		}
		return keys
	}
	limited := viewer("INFRA")
	unproved := limited
	unproved.Reader.Replaced = nil
	for _, row := range []struct {
		name        string
		v           Viewer
		keys, given map[string]string
	}{
		{"a limited member", limited, of(own, stranger), of(own)},
		{"a full member", ofFullMember(limited), of(own, stranger), of(own)},
		{"a full member where no project is private", withList(ofFullMember(limited), whole()), of(own, stranger), of(own)},
		{"a session that it replaced", limited, of(own, replaced, stranger), of(own, replaced)},
		{"a session that a host alone names", unproved, of(own, replaced), of(own)},
		{"names that are no session of the reader", limited, of("", "subagent~c2VzX3g~child", stranger), of()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			entry := issueEvent(t, "INFRA", "issue.updated", `{}`)
			entry.Body.MentionDedupeKeys = row.keys
			judged := Judge(row.v, entry)
			require.Equal(t, "copy", judged.Disposition)
			require.Equal(t, row.given, judged.Copy.MentionDedupeKeys)
			require.Len(t, entry.Body.MentionDedupeKeys, len(row.keys), "the stored copy was changed")
		})
	}
}

package main

import (
	"bytes"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	natsgo "github.com/nats-io/nats.go"
)

func copyScopeOf(reader, subject, origin string, data []byte) copyScope {
	frame, refusal := copyrules.ReadStoredFrame(subject, data)
	if refusal != "" {
		return copyScope{reader: reader, subject: subject, origin: origin, refusal: refusal}
	}
	return checkedCopyScope(reader, origin, frame)
}

func messageScope(reader string, msg bus.SessionMessage) copyScope {
	return copyScopeOf(reader, msg.Subject, bus.KeepOf(msg.Subject, msg.Header).Origin, msg.Data)
}

func (m *sessionRelays) privateWithholds(sessionID string, msg bus.SessionMessage) frameVerdict {
	frame, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
	if refusal != "" {
		return frameDrops(refusal)
	}
	return m.privateCheckedWithholds(sessionID, bus.KeepOf(msg.Subject, msg.Header).Origin, frame)
}

func (m *sessionRelays) edgeWithholds(sessionID string, msg bus.SessionMessage) frameVerdict {
	frame, refusal := copyrules.ReadStoredFrame(msg.Subject, msg.Data)
	if refusal != "" {
		return frameDrops(refusal)
	}
	return m.edgeCheckedWithholds(sessionID, msg, frame)
}

func storedScope(reader, subject string, data []byte) copyScope {
	return copyScopeOf(reader, subject, subject, data)
}

func TestEveryJudgeReadsTheScopeTheFunctionDerives(t *testing.T) {
	t.Parallel()
	const with, without, previous = "ses_scope_judge_with", "ses_scope_judge_without", "ses_scope_judge_previous"
	projects := map[string][]string{with: {"ALPHA", "INFRA", "PRIV"}, without: {"ALPHA", "INFRA"}}
	private := newPrivateProjects(nil, nil)
	private.view.Store(&privateProjectsView{projects: []string{"PRIV"}, readAt: private.now(), known: true})
	rig := newPrivateRig(t)
	for sessionID, named := range projects {
		if err := rig.deps.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", Projects: named, BrokerToken: true, ProjectsCheckedAt: private.now().UnixMilli()}); err != nil {
			t.Fatal(err)
		}
	}
	relays := &sessionRelays{sessions: rig.deps.sessions, private: private}
	at := time.Now()
	repositories := &edgeRepositories{now: func() time.Time { return at }, answers: map[string]repositoryAnswer{
		"ALPHA": {repositories: []string{"acme/alpha"}, readAt: at},
		"INFRA": {repositories: []string{"acme/pub"}, readAt: at},
		"PRIV":  {repositories: []string{"acme/priv"}, readAt: at},
	}}
	envelope := func(topic, source string) []byte {
		item := listenerTestEnvelope(topic, "scope-judge-"+topic)
		item.Source = source
		return marshalListenerEnvelope(t, item)
	}
	role := func(topic, role string) []byte {
		item := listenerTestEnvelope(topic, "scope-judge-role-"+role)
		item.Role = role
		return marshalListenerEnvelope(t, item)
	}
	statusSubject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "comment.created")
	status := withTopic(t, dispatchFrame(t, "the outbox's copy of a status comment on ALPHA-1 naming PRIV-2 in its summary"), statusSubject)
	origin := func(subject string) natsgo.Header { return natsgo.Header{native.HeaderOriginSubject: {subject}} }
	for _, row := range []struct {
		name           string
		copyOf         func(reader string) (subject string, header natsgo.Header, data []byte)
		withoutPasses  bool
		withoutChanges bool
		privatePasses  bool
	}{
		{"Dispatch's form", func(reader string) (string, natsgo.Header, []byte) {
			return formSubject(t, "PRIV", reader), nil, dispatchComment(t, "PRIV", "private", contracts.AgentSubject("PRIV", reader), "")
		}, false, false, false},
		{"the merge-state form", func(reader string) (string, natsgo.Header, []byte) {
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(reader), "scope-judge-merge-state")
			item.Source, item.Payload = "github", `{"kind":"merge_state","repo":"acme/pub"}`
			return native.GithubMergeStatePrefix + reader + ".acme.pub.1", nil, marshalListenerEnvelope(t, item)
		}, true, false, false},
		{"the broker's wake", func(reader string) (string, natsgo.Header, []byte) {
			return native.BrokerWakePrefix + reader, nil, envelope(contracts.LegacyAgentSubject(reader), "envoy")
		}, true, false, false},
		{"the listener's notice", func(reader string) (string, natsgo.Header, []byte) {
			return native.NoticePrefix + "PRIV." + reader, nil, envelope(contracts.LegacyAgentSubject(reader), "envoy")
		}, false, false, false},
		{"a role-marked copy on Dispatch's form", func(reader string) (string, natsgo.Header, []byte) {
			return formSubject(t, "INFRA", reader), nil, role(contracts.AgentSubject("INFRA", reader), "PRIV.reviewer")
		}, false, false, false},
		{"a role-marked copy on the merge-state form", func(reader string) (string, natsgo.Header, []byte) {
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(reader), "scope-judge-merge-state-role")
			item.Source, item.Payload, item.Role = "github", `{"kind":"merge_state","repo":"acme/pub"}`, "PRIV.reviewer"
			return native.GithubMergeStatePrefix + reader + ".acme.pub.1", nil, marshalListenerEnvelope(t, item)
		}, false, false, false},
		{"a role-marked copy on the broker's wake", func(reader string) (string, natsgo.Header, []byte) {
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(reader), "scope-judge-wake-role")
			item.Source, item.Role = "envoy", "PRIV.reviewer"
			return native.BrokerWakePrefix + reader, nil, marshalListenerEnvelope(t, item)
		}, false, false, false},
		{"a role-marked copy on the listener's notice", func(reader string) (string, natsgo.Header, []byte) {
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(reader), "scope-judge-notice-role")
			item.Source, item.Role = "envoy", "PRIV.reviewer"
			return native.NoticePrefix + "INFRA." + reader, nil, marshalListenerEnvelope(t, item)
		}, false, false, false},
		{"the three-token agent subject", func(reader string) (string, natsgo.Header, []byte) {
			own := contracts.LegacyAgentSubject(reader)
			return own, nil, envelope(own, "agent")
		}, true, false, false},
		{"the three-token agent subject with an origin naming no project", func(reader string) (string, natsgo.Header, []byte) {
			own := contracts.LegacyAgentSubject(reader)
			return own, origin(contracts.LegacyAgentSubject(previous)), envelope(own, "agent")
		}, true, false, false},
		{"a project agent subject", func(reader string) (string, natsgo.Header, []byte) {
			stored := contracts.AgentSubject("PRIV", reader)
			return stored, nil, envelope(stored, "agent")
		}, false, false, true},
		{"a role forward, its origin the role subject", func(reader string) (string, natsgo.Header, []byte) {
			lane := contracts.RoleTopicPrefix + "PRIV.reviewer"
			return contracts.LegacyAgentSubject(reader), origin(lane), role(lane, "PRIV.reviewer")
		}, false, false, false},
		{"a kept-lane copy drained with the lane as its origin", func(reader string) (string, natsgo.Header, []byte) {
			return contracts.LegacyAgentSubject(reader), origin(bus.KeptRoleSubject("PRIV.reviewer")), role(contracts.RoleTopicPrefix+"INFRA.reviewer", "INFRA.reviewer")
		}, false, false, false},
		{"a hand-over copy whose origin is a predecessor's notice form", func(reader string) (string, natsgo.Header, []byte) {
			own := contracts.LegacyAgentSubject(reader)
			return own, origin(native.NoticePrefix + "PRIV." + previous), envelope(own, "envoy")
		}, false, false, false},
		{"a hand-over copy whose origin is a predecessor's project agent subject", func(reader string) (string, natsgo.Header, []byte) {
			own := contracts.LegacyAgentSubject(reader)
			return own, origin(contracts.AgentSubject("PRIV", previous)), envelope(own, "agent")
		}, false, false, false},
		{"a hand-over copy whose origin is a predecessor's merge-state form", func(reader string) (string, natsgo.Header, []byte) {
			own := contracts.LegacyAgentSubject(reader)
			item := listenerTestEnvelope(own, "scope-judge-merge-state-origin")
			item.Source, item.Payload = "github", `{"kind":"merge_state","repo":"acme/priv"}`
			return own, origin(native.GithubMergeStatePrefix + previous + ".acme.priv.1"), marshalListenerEnvelope(t, item)
		}, false, false, true},
		{"a copy on a project agent subject whose origin header names another project's form", func(reader string) (string, natsgo.Header, []byte) {
			stored := contracts.AgentSubject("PRIV", reader)
			return stored, origin(native.NoticePrefix + "INFRA." + previous), envelope(stored, "agent")
		}, false, false, true},
		{"a Dispatch status comment that names a private project", func(string) (string, natsgo.Header, []byte) {
			return statusSubject, nil, status
		}, true, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, reader := range []string{with, without} {
				subject, header, data := row.copyOf(reader)
				msg := bus.SessionMessage{Subject: subject, Header: header, Data: data}
				privately := relays.privateWithholds(reader, msg)
				edge := edgeFrameVerdict(repositories, projects[reader], messageScope(reader, msg))
				requireRecordedVerdict(t, "the private rule", relays, reader, msg, privately)
				delivery := &sessionDelivery{}
				delivery.admissions.admitUnstored(reader, projects[reader])()
				requireRecordedVerdict(t, "the edge rule", &sessionRelays{delivery: delivery, repositories: repositories}, reader, msg, edge)
				wantPass := reader == with || row.withoutPasses
				if (privately.action == framePass) != (wantPass || row.privatePasses) || (edge.action == framePass) != wantPass {
					t.Errorf("%s: the private rule's action is %d (%q) and the edge rule's %d (%q), want the private rule to pass %t and the edge rule %t",
						reader, privately.action, privately.reason, edge.action, edge.reason, wantPass || row.privatePasses, wantPass)
				}
				if !bytes.Equal(privately.data(data), edge.data(data)) {
					t.Errorf("%s: the private rule shows %.300s and the edge rule %.300s, want the same bytes", reader, privately.data(data), edge.data(data))
				}
				if changed := !bytes.Equal(edge.data(data), data); changed != (reader == without && row.withoutChanges) {
					t.Errorf("%s: the edge rule's bytes changed %t, want %t", reader, changed, reader == without && row.withoutChanges)
				}
			}
		})
	}
}

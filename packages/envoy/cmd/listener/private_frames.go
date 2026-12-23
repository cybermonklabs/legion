package main

// private_frames.go is the relay's half of the private rule (private_projects.go) on every
// listener but an edge one: a frame of a private project reaches a session registered with a broker
// token only where that token names the project, so a topic the session stored before the project
// became private, a wildcard such as notifications.dispatch.issue.> among them, and a role it
// claimed then hand it nothing of the project from that moment, not from its next registration. A
// session registered with no broker token is a service's and is relayed every frame.
//
// The token's projects are read from the session's replicated entry (session.SessionEntry.Projects,
// BrokerToken and CredentialAt), which every registration and every role claim that lands with a
// broker token writes, never from memory of this replica: one task relays every session consumer of
// a machine id, and the registration may have reached another replica, or this one before a
// restart. The replica reads that entry from its session cache, so a credential another replica
// writes takes effect here once the cache's watcher delivers it.

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
)

const withheldPrivateProject = "private_project_not_named"

const withheldFrameUnread = "frame_unread"

func newPrivateWithheldCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_private_frames_withheld_total",
		"Frames the listener acknowledged undelivered to a session, by reason: private_project_not_named, a frame of a private project the token the session registered with does not name; ambiguous_key, prototype_key, frame_unread and dispatch_project_unread, a frame the listener cannot place in a project while a private project is one that token does not name")
}

func (m *sessionRelays) privateWithholds(sessionID string, msg bus.SessionMessage) frameVerdict {
	if m.private == nil {
		return framePasses()
	}
	var scope sessionScope
	if entry, err := m.sessions.Get(sessionID); err == nil {
		scope = entryScope(entry)
		if scope.known && !entry.BrokerToken && len(entry.Projects) == 0 {
			return framePasses()
		}
	}
	named, unread := privateFrameProjects(sessionID, msg)
	if len(named) == 0 && unread == "" {
		return framePasses()
	}
	private, readable := m.private.current()
	if unread != "" {
		unnamed := slices.ContainsFunc(private, func(project string) bool { return !slices.Contains(scope.projects, project) })
		switch {
		case !readable:
			return frameGivesBack()
		case !unnamed:
			return framePasses()
		case !scope.known:
			return frameGivesBack()
		}
		return frameDrops(unread)
	}
	for _, project := range named {
		switch {
		case scope.known && slices.Contains(scope.projects, project):
		case !readable:
			return frameGivesBack()
		case !slices.Contains(private, project):
		case !scope.known:
			return frameGivesBack()
		default:
			return frameDrops(withheldPrivateProject)
		}
	}
	return framePasses()
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// privateFrameProjects is the projects msg is a frame of, read with the readers the edge's frame
// rule uses (edgeFrameVerdict), or, for a frame they cannot place, the reason the edge withholds it
// under. The projects are those its subject names (topicNamedProjects) - the listener's own lanes
// among them, a failed delivery's report being the project's of the subject it reports on - those
// its envelope's topic names, and, for a Dispatch frame, the project of the event its payload
// carries (dispatchFrameEvent, dispatchEventProject), on any subject, since Dispatch routes an
// issue's event to a session or a role under a topic that names no project. A frame on an agent
// subject is a message to the session, which its subject says nothing about: a role forward, a
// role-marked send, a kept or a taken copy and a targeted Dispatch event all arrive there. It is
// judged by what its envelope carries instead: the projects its topic names, unless the topic is an
// agent subject, a message to a session, and the project the claim of its role works for, the role
// the relay reads (readRoleFrame) and the role its role mark names (store.RoleClaimKeyOf), as
// roleFrameVerdict reads them. A person's message in the session's own conversation, a send from
// another session, Dispatch's announcement of its fleet's build (dispatchAnnouncement) and a frame
// of no project name none.
//
// The readers cannot place, as the edge cannot: a frame whose topic, role mark, source, payload or
// event key readers disagree on (frameKeyWithheld's ambiguous_key and prototype_key); a frame on an
// agent subject whose topic or role mark no read can tell (withheldFrameUnread); and a Dispatch
// frame whose payload is no event and no announcement (dispatchAnnouncement), whose event's project
// and issue key disagree, or whose event names neither and is no person's message in the session's
// own conversation on its own agent subject (withheldDispatchProjectUnread).
=======
// privateFrameProjects is the projects msg is a frame of, read with the readers the edge's frame
// rule uses (edgeFrameVerdict), or, for a frame they cannot place, the reason the edge withholds it
// under. The projects are those its subject names (topicNamedProjects) - the listener's own lanes
// among them, a failed delivery's report being the project's of the subject it reports on - those
// its envelope's topic names, and, for a Dispatch frame, the projects of the event its payload
// carries (dispatchFrameEvent, dispatchEventProjects), on any subject, since Dispatch routes an
// issue's event to a session or a role under a topic that names no project. A frame on an agent
// subject is a message to the session, which its subject says nothing about: a role forward, a
// role-marked send, a kept or a taken copy and a targeted Dispatch event all arrive there. It is
// judged by what its envelope carries instead: the projects its topic names, unless the topic is an
// agent subject, a message to a session, and the project the claim of its role works for, the role
// the relay reads (readRoleFrame) and the role its role mark names (store.RoleClaimKeyOf), as
// roleFrameVerdict reads them. A person's message in the session's own conversation, a send from
// another session, Dispatch's announcement of its fleet's build (dispatchAnnouncement) and a frame
// of no project name none.
//
// The readers cannot place, as the edge cannot: a frame whose topic, role mark, source, payload or
// event key readers disagree on (frameKeyWithheld's ambiguous_key and prototype_key); a frame on an
// agent subject whose topic or role mark no read can tell (withheldFrameUnread); and a Dispatch
// frame whose payload is no event and no announcement (dispatchAnnouncement), whose event's project
// and issue key disagree, or whose event names neither and is no person's message in the session's
// own conversation on its own agent subject (withheldDispatchProjectUnread).
>>>>>>> f18118e6
func privateFrameProjects(sessionID string, msg bus.SessionMessage) (named []string, unread string) {
	topic, _, err := exactFrameTopic(msg.Data)
	if err != nil {
		return nil, frameKeyWithheld(err).reason
	}
	if strings.HasPrefix(msg.Subject, contracts.AgentTopicPrefix) {
		if _, _, err := exactFrameField(msg.Data, "role"); err != nil {
			return nil, frameKeyWithheld(err).reason
		}
		frame, err := readRoleFrame(msg.Data)
		if err != nil {
			return nil, withheldFrameUnread
		}
		topic, topicErr := fieldText("topic", frame.topic)
		mark, markErr := fieldText("role", frame.mark)
		if topicErr != nil || markErr != nil {
			return nil, withheldFrameUnread
		}
		if !strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
			named = topicNamedProjects(topic)
		}
		roles := []string{frame.role}
		if mark != "" {
			roles = append(roles, store.RoleClaimKeyOf(mark))
		}
		for _, role := range roles {
			if project, _ := contracts.ParseRoleClaimKey(role); project != "" && project != contracts.NoProject {
				named = append(named, project)
			}
		}
	} else {
		named = append(topicNamedProjects(msg.Subject), topicNamedProjects(topic)...)
	}
	source, _, err := exactFrameField(msg.Data, "source")
	if err != nil {
		return nil, frameKeyWithheld(err).reason
	}
	if source != "dispatch" {
		return named, ""
	}
	event, delivery, err := dispatchFrameEvent(msg.Data)
	switch {
	case err != nil:
		return nil, frameKeyWithheld(err).reason
	case event == nil:
		if dispatchAnnouncement(msg.Subject, topic, msg.Data) {
			return named, ""
		}
		return nil, withheldDispatchProjectUnread
	}
	project, child, placed, err := dispatchEventProjects(event)
	if err != nil {
		return nil, frameKeyWithheld(err).reason
	}
	switch {
	case project != "":
		if project != contracts.NoProject {
			named = append(named, project)
		}
		if child != "" {
			named = append(named, child)
		}
		return named, ""
	case placed || delivery == nil:
		return nil, withheldDispatchProjectUnread
	}
	direct, err := dispatchDirectMessage(event, delivery, sessionID)
	switch {
	case err != nil:
		return nil, frameKeyWithheld(err).reason
	case !direct || !sessionsOwnAgentSubject(sessionID, msg.Subject):
		return nil, withheldDispatchProjectUnread
	}
	return named, ""
}

func dispatchAnnouncement(subject, topic string, data []byte) bool {
	if subject != dispatchStartedSubject || topic != dispatchStartedSubject {
		return false
	}
	raw, present, err := exactFrameField(data, "payload")
	if err != nil || !present || !json.Valid([]byte(raw)) {
		return false
	}
	fields, err := exactJSONObject(json.RawMessage(raw))
	if err != nil || len(fields) != 2 {
		return false
	}
	for _, key := range []string{"commit", "started_at"} {
		var text string
		if json.Unmarshal(fields[key], &text) != nil {
			return false
		}
	}
	return true
}

const dispatchStartedSubject = "notifications.dispatch.server.started"

func sessionsOwnAgentSubject(sessionID, subject string) bool {
	if subject == contracts.LegacyAgentSubject(sessionID) {
		return true
	}
	rest, found := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	_, target, cut := strings.Cut(rest, ".")
	return found && cut && target == sessionID
}

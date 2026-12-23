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

// withheldPrivateProject is the reason envoy_private_frames_withheld_total counts a frame under
// that is of a private project the session's token does not name.
const withheldPrivateProject = "private_project_not_named"

// withheldFrameUnread is the reason envoy_private_frames_withheld_total counts a frame under, on a
// session's agent subject, whose topic or role mark no read can tell (readRoleFrame's
// errRoleFrameUnreadable, fieldText): it cannot be placed in a project.
const withheldFrameUnread = "frame_unread"

// newPrivateWithheldCounter is envoy_private_frames_withheld_total, the frames the relay of a
// listener that is not an edge dropped from a session, by reason.
func newPrivateWithheldCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_private_frames_withheld_total",
		"Frames the listener acknowledged undelivered to a session, by reason: private_project_not_named, a frame of a private project the token the session registered with does not name; ambiguous_key, prototype_key, frame_unread and dispatch_project_unread, a frame the listener cannot place in a project while a private project is one that token does not name")
}

// privateWithholds is the relay's verdict on msg for sessionID on a listener that is not an edge.
// A frame passes when it names no project and the readers place it (privateFrameProjects), when
// the session's entry records a registration with no broker token (a service's), and when each
// project it names is the token's own or public. A frame naming a private project the token does
// not name is dropped, and so is a frame the readers cannot place while some private project is
// one the token does not name, under the edge's reason for it: no read shows it to be of no such
// project. A frame the relay cannot judge yet is given back with the relay's nak delay and judged
// again at its redelivery (frameGivesBack): one naming a project the token does not name, or one
// the readers cannot place, while the list cannot be read; and one naming a private project, or one
// the readers cannot place while any project is private, of a session whose scope is unknown - an
// entry the cache does not hold yet, or one an earlier build wrote naming no project, whose
// credential nothing recorded (entryScope) - until a registration rewrites the entry. An entry
// that names projects is a broker token's whatever it records of the token: only a broker token
// lists projects. With no copy of the private projects every frame passes.
//
// The entry is this replica's session cache's (session.SessionRegistry.Get), fed by the bucket's
// watcher: a registration or a claim another replica writes takes effect here once the watcher
// delivers it, and a frame judged a moment before that is judged by the credential the cache held.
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
	project, placed := dispatchEventProject(event)
	switch {
	case project != "":
		if project != contracts.NoProject {
			named = append(named, project)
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

// registeredFrameProjects inventories the original stored frame, never the
// shortened oversized notice. The target's projects come from verified records.
func registeredFrameProjects(sessionID string, msg bus.SessionMessage, targetProjects ...[]string) ([]string, bool) {
	projects, unread := privateFrameProjects(sessionID, msg)
	if unread != "" {
		return nil, false
	}
	projects = append(projects, topicNamedProjects(msg.Subject)...)
	for _, known := range targetProjects {
		projects = append(projects, known...)
	}
	payload, named, err := exactFramePayload(msg.Data)
	if err != nil {
		return nil, false
	}
	if named && !appendPayloadProjects(&projects, payload, 0) {
		return nil, false
	}
	if len(projects) == 0 {
		topic, _, _ := exactFrameTopic(msg.Data)
		return nil, dispatchAnnouncement(msg.Subject, topic, msg.Data)
	}
	slices.Sort(projects)
	return slices.Compact(projects), true
}

// appendPayloadProjects follows structured project and issue references in the
// payload, including the nested event of a targeted Dispatch wrapper. A malformed
// reference is unknown; it is never evidence that the other projects are all public.
func appendPayloadProjects(projects *[]string, raw json.RawMessage, depth int) bool {
	if depth > 32 {
		return false
	}
	value := strings.TrimSpace(string(raw))
	if value == "" {
		return true
	}
	switch value[0] {
	case '{':
		fields, err := exactJSONObject(raw)
		if err != nil || fields == nil {
			return false
		}
		for name, field := range fields {
			switch strings.ToLower(name) {
			case "project", "project_key", "issue_key":
				if string(field) == "null" {
					continue
				}
				var key string
				if json.Unmarshal(field, &key) != nil {
					return false
				}
				if key == "" || key == contracts.NoProject {
					continue
				}
				if strings.EqualFold(name, "issue_key") {
					var ok bool
					if key, ok = contracts.IssueProject(key); !ok {
						return false
					}
				}
				*projects = append(*projects, key)
			case "projects":
				var keys []string
				if json.Unmarshal(field, &keys) != nil {
					return false
				}
				for _, key := range keys {
					if key != "" && key != contracts.NoProject {
						*projects = append(*projects, key)
					}
				}
			default:
				if !appendPayloadProjects(projects, field, depth+1) {
					return false
				}
			}
		}
	case '[':
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return false
		}
		for _, item := range items {
			if !appendPayloadProjects(projects, item, depth+1) {
				return false
			}
		}
	}
	return true
}

// dispatchAnnouncement reports whether a Dispatch frame whose payload the plugin shows as no event
// (dispatchFrameEvent's nil event) is one of the announcements Dispatch makes for no project, which
// alone such a frame passes as: stored on Dispatch's server.started subject (startup.Subject), its
// envelope's topic that subject too, and its payload exactly the announcement's shape
// (startup.Payload): an object of two keys, "commit" and "started_at", each a string. Every other
// payload that is no event - one naming a project in any spelling or any type, one of other keys,
// one missing, one that is no JSON object - is one no read can place, and is withheld as such.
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

// dispatchStartedSubject is the subject and topic of Dispatch's announcement of the build its
// server fleet serves (internal/dispatch/startup's Subject), a frame of no project.
const dispatchStartedSubject = "notifications.dispatch.server.started"

// sessionsOwnAgentSubject reports whether subject is sessionID's own agent subject, in the old
// form or the new one under any project token: the subject a person's message in the session's own
// conversation is stored on.
func sessionsOwnAgentSubject(sessionID, subject string) bool {
	if subject == contracts.LegacyAgentSubject(sessionID) {
		return true
	}
	rest, found := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	_, target, cut := strings.Cut(rest, ".")
	return found && cut && target == sessionID
}

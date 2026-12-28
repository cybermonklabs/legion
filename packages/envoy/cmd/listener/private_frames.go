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
// broker token writes, and which a registration refused for a private project's topic over a
// missing interest row narrows to the projects its token names (dropRefusedStored), never from
// memory of this replica: one task relays every session consumer of a machine id, and the
// registration may have reached another replica, or this one before a restart. The replica reads
// that entry from its session cache, so a credential another replica writes takes effect here once
// the cache's watcher delivers it.

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/store"
)

const withheldPrivateProject = "private_project_not_named"

const withheldFrameUnread = "frame_unread"

func newPrivateWithheldCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_private_frames_withheld_total",
		"Frames the listener acknowledged undelivered to a session, by reason: private_project_not_named, a frame of a private project the token the session registered with does not name; ambiguous_key, prototype_key, frame_unread and dispatch_project_unread, a frame the listener cannot place in a project while a private project is one that token does not name; dispatch_project_unread too, a role.undelivered of an event whose projects it does not say or that token does not name")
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
	named, unread, issue := privateFrameProjects(sessionID, msg)
	if len(named) == 0 && unread == "" && issue.event == nil {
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
	if issue.event == nil {
		return framePasses()
	}
	pending := false
	// These two events say which projects they are of while anything may be hidden, also from a limited person with every project
	// public. The listener does not know who is limited, so every session that a token holds to projects sees what is of the event's
	// own project or of one that its token names. The marker decides only for an event that does not say it: Dispatch writes the
	// marker after a person is limited, and an event that says it is itself the proof.
	names := func(project string) bool {
		if m.private.hidesNothing() || project != "" && (project == issue.owner || slices.Contains(scope.projects, project)) {
			return true
		}
		if !scope.known || project == "" && !readable {
			pending = true
		}
		return false
	}
	kind, unsaidStays := jsonText(issue.event["type"]), m.private.hidesNothing()
	if kind == undeliveredEventType {
		of := issue.others
		if len(of) == 0 && !unsaidStays {
			of = []string{""}
		}
		if slices.ContainsFunc(of, func(project string) bool { return !names(project) }) {
			if pending {
				return frameGivesBack()
			}
			return frameDrops(withheldDispatchProjectUnread)
		}
	}
	public := m.private.public()
	if public && kind != checkStateEventType {
		return framePasses()
	}
	issue.seesResult, issue.keepsUnsourced = names, unsaidStays
	verdict := issue.project(msg.Data, func(project string) bool {
		if public {
			return true
		}
		if project == "" {
			return false
		}
		if slices.Contains(scope.projects, project) {
			return true
		}
		if readable && !slices.Contains(private, project) {
			return true
		}
		if !readable || !scope.known {
			pending = true
		}
		return false
	}, func() bool {
		if !readable {
			pending = true
		}
		return public
	}, func() bool {
		if !readable {
			pending = true
			return false
		}
		return scope.known && !slices.ContainsFunc(private, func(project string) bool {
			return !slices.Contains(scope.projects, project)
		})
	})
	if pending && verdict.action == framePass {
		return frameGivesBack()
	}
	return verdict
}

func privateFrameProjects(sessionID string, msg bus.SessionMessage) (named []string, unread string, issue dispatchProjectableFrame) {
	topic, _, err := exactFrameTopic(msg.Data)
	if err != nil {
		return nil, frameKeyWithheld(err).reason, issue
	}
	if strings.HasPrefix(msg.Subject, contracts.AgentTopicPrefix) {
		if _, _, err := exactFrameField(msg.Data, "role"); err != nil {
			return nil, frameKeyWithheld(err).reason, issue
		}
		frame, err := roleframe.Read(msg.Data)
		if err != nil {
			return nil, withheldFrameUnread, issue
		}
		topic, topicErr := roleframe.FieldText("topic", frame.Topic)
		mark, markErr := roleframe.FieldText("role", frame.Mark)
		if topicErr != nil || markErr != nil {
			return nil, withheldFrameUnread, issue
		}
		if !strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
			named = topicNamedProjects(topic)
		}
		roles := []string{frame.Role}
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
		return nil, frameKeyWithheld(err).reason, issue
	}
	if source != "dispatch" {
		return named, "", issue
	}
	event, delivery, err := dispatchFrameEvent(msg.Data)
	switch {
	case err != nil:
		return nil, frameKeyWithheld(err).reason, issue
	case event == nil:
		if dispatchAnnouncement(msg.Subject, topic, msg.Data) {
			return named, "", issue
		}
		return nil, withheldDispatchProjectUnread, issue
	}
	project, others, placed, err := dispatchEventProjects(event)
	if err != nil {
		return nil, frameKeyWithheld(err).reason, issue
	}
	projectable := dispatchProjectableFrame{event: event, delivery: delivery, session: sessionID, owner: project}
	switch {
	case project != "":
		if project != contracts.NoProject {
			named = append(named, project)
		}
		if jsonText(event["type"]) == undeliveredEventType {
			projectable.others = others
			return named, "", projectable
		}
		return append(named, others...), "", projectable
	case placed || delivery == nil:
		return nil, withheldDispatchProjectUnread, issue
	}
	direct, err := dispatchDirectMessage(event, delivery, sessionID)
	switch {
	case err != nil:
		return nil, frameKeyWithheld(err).reason, issue
	case !direct || !sessionsOwnAgentSubject(sessionID, msg.Subject):
		return nil, withheldDispatchProjectUnread, issue
	}
	return named, "", projectable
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
	if err != nil || !jsonKeysAmong(fields, "commit", "started_at", "emits", "emits_fields") {
		return false
	}
	for _, key := range []string{"commit", "started_at"} {
		var text string
		if value := fields[key]; len(value) == 0 || value[0] != '"' || json.Unmarshal(value, &text) != nil {
			return false
		}
	}
	for _, key := range []string{"emits", "emits_fields"} {
		value, present := fields[key]
		if !present {
			continue
		}
		var entries []string
		if json.Unmarshal(value, &entries) != nil {
			return false
		}
		for _, entry := range entries {
			if entry == "" {
				return false
			}
			if key == "emits_fields" {
				event, field, found := strings.Cut(entry, ":")
				if !found || event == "" || field == "" || strings.Contains(field, ":") ||
					strings.ContainsAny(entry, "\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff") {
					return false
				}
			}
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

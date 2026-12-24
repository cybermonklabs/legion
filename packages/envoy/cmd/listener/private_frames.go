package main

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
const withheldEngineFeed = "engine_feed"

const withheldFrameUnread = "frame_unread"

func newPrivateWithheldCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_private_frames_withheld_total",
		"Frames the listener acknowledged undelivered to a session, by reason: engine_feed, a notification for the project daemon; private_project_not_named, a frame of a private project the token the session registered with does not name; ambiguous_key, prototype_key, frame_unread and dispatch_project_unread, a frame the listener cannot place in a project while a private project is one that token does not name")
}

func (m *sessionRelays) privateWithholds(sessionID string, msg bus.SessionMessage) frameVerdict {
	if contracts.IsDispatchEngineTopic(msg.Subject) {
		return frameDrops(withheldEngineFeed)
	}
	if topic, _, err := exactFrameTopic(msg.Data); err == nil && contracts.IsDispatchEngineTopic(topic) {
		return frameDrops(withheldEngineFeed)
	}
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

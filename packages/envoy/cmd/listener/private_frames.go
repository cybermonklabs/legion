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
		"Frames the listener acknowledged undelivered to a session, by reason: private_project_not_named, a frame of a private project the token the session registered with does not name; ambiguous_key, prototype_key, frame_unread and dispatch_project_unread, a frame the listener cannot place in a project while a private project is one that token does not name; another_session_form, a copy on a per-session form that names another session or none")
}

func (m *sessionRelays) privateWithholds(sessionID string, msg bus.SessionMessage) frameVerdict {
	if m.private == nil {
		return framePasses()
	}
	held, service := m.privateScope(sessionID)
	if service {
		return framePasses()
	}
	return privateFrameVerdict(held, m.private.current, messageScope(sessionID, msg))
}

func (m *sessionRelays) privateScope(sessionID string) (scope sessionScope, service bool) {
	entry, err := m.sessions.Get(sessionID)
	if err != nil {
		return sessionScope{}, false
	}
	scope = entryScope(entry)
	return scope, scope.known && !entry.BrokerToken && len(entry.Projects) == 0
}

func privateFrameVerdict(held sessionScope, current func() (private []string, readable bool), scope copyScope) frameVerdict {
	named, unread, issue := privateFrameProjects(scope)
	return privateAccessVerdict(held, current, named, unread, func(private []string, readable bool) frameVerdict {
		if issue.event == nil {
			return framePasses()
		}
		pending := false
		verdict := issue.project(scope.data, func(project string) bool {
			if slices.Contains(held.projects, project) {
				return true
			}
			if readable && !slices.Contains(private, project) {
				return true
			}
			if !readable || !held.known {
				pending = true
			}
			return false
		}, func() bool {
			return readable && held.known && !slices.ContainsFunc(private, func(project string) bool {
				return !slices.Contains(held.projects, project)
			})
		})
		if pending && verdict.action == framePass {
			return frameGivesBack()
		}
		return verdict
	})
}

func privateAccessVerdict(held sessionScope, current func() (private []string, readable bool), named []string, unread string, checkReferences func(private []string, readable bool) frameVerdict) frameVerdict {
	if len(named) == 0 && unread == "" {
		return framePasses()
	}
	private, readable := current()
	if verdict := privateProjectsVerdict(private, readable, held, named, unread); verdict.action != framePass {
		return verdict
	}
	if readable && len(private) == 0 {
		return framePasses()
	}
	return checkReferences(private, readable)
}

func privateProjectsVerdict(private []string, readable bool, scope sessionScope, named []string, unread string) frameVerdict {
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

func privateFrameProjects(scope copyScope) (named []string, unread string, issue dispatchProjectableFrame) {
	if scope.topicErr != nil {
		return nil, frameKeyWithheld(scope.topicErr).reason, issue
	}
	agent := strings.HasPrefix(scope.subject, contracts.AgentTopicPrefix)
	if !agent {
		named = contracts.SubjectProjects(scope.subject)
	}
	if scope.origin != scope.subject {
		named = append(named, contracts.SubjectProjects(scope.origin)...)
	}
	if agent || scope.isForm {
		if scope.roleErr != nil {
			return nil, frameKeyWithheld(scope.roleErr).reason, issue
		}
		if scope.frameErr != nil {
			return nil, withheldFrameUnread, issue
		}
		topic, topicErr := roleframe.FieldText("topic", scope.frame.Topic)
		mark, markErr := roleframe.FieldText("role", scope.frame.Mark)
		if topicErr != nil || markErr != nil {
			return nil, withheldFrameUnread, issue
		}
		if scope.isForm || !strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
			named = append(named, contracts.SubjectProjects(topic)...)
		}
		roles := []string{scope.frame.Role}
		if mark != "" {
			roles = append(roles, store.RoleClaimKeyOf(mark))
		}
		for _, role := range roles {
			if project, _ := contracts.ParseRoleClaimKey(role); project != "" && project != contracts.NoProject {
				named = append(named, project)
			}
		}
	} else {
		named = append(named, contracts.SubjectProjects(scope.topic)...)
	}
	if scope.sourceErr != nil {
		return nil, frameKeyWithheld(scope.sourceErr).reason, issue
	}
	if scope.source != "dispatch" {
		return named, "", issue
	}
	switch {
	case scope.eventErr != nil:
		return nil, frameKeyWithheld(scope.eventErr).reason, issue
	case scope.event == nil:
		if dispatchAnnouncement(scope.subject, scope.topic, scope.data) {
			return named, "", issue
		}
		return nil, withheldDispatchProjectUnread, issue
	case scope.projectsErr != nil:
		return nil, frameKeyWithheld(scope.projectsErr).reason, issue
	}
	switch {
	case scope.owner != "":
		if scope.owner != contracts.NoProject {
			named = append(named, scope.owner)
		}
		if scope.child != "" {
			named = append(named, scope.child)
		}
		return named, "", scope.projection()
	case scope.placed || scope.delivery == nil:
		return nil, withheldDispatchProjectUnread, issue
	}
	switch {
	case scope.directErr != nil:
		return nil, frameKeyWithheld(scope.directErr).reason, issue
	case !scope.direct || !scope.ownSubject():
		return nil, withheldDispatchProjectUnread, issue
	}
	return named, "", issue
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

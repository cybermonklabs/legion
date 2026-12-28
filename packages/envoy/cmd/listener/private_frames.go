package main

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
		"Frames the listener acknowledged undelivered to a session, by reason: private_project_not_named, a frame of a private project the token the session registered with does not name; project_not_held, a frame under a private subject that is no record of its project; ambiguous_key, prototype_key, frame_unread and dispatch_project_unread, a frame the listener cannot place in a project while a private project is one that token does not name; another_session_form, a copy on a per-session form that names another session or none")
}

func (m *sessionRelays) privateWithholds(sessionID string, msg bus.SessionMessage) frameVerdict {
	origin := bus.KeepOf(msg.Subject, msg.Header).Origin
	record := privateSubject(msg.Subject, origin) != ""
	if m.private == nil && !record {
		return framePasses()
	}
	var held sessionScope
	service := false
	if m.sessions != nil {
		if entry, err := m.sessions.Get(sessionID); err == nil {
			held = entryScope(entry)
			service = held.known && !entry.BrokerToken && len(entry.Projects) == 0
		}
	}
	if service && !record {
		return framePasses()
	}
	scope := copyScopeOf(sessionID, msg.Subject, origin, msg.Data)
	if verdict, record := privateRecordVerdict(scope, held.projects); record {
		switch {
		case verdict.reason != withheldPrivateProject:
			return verdict
		case service:
			return framePasses()
		case !held.known:
			return frameGivesBack()
		}
		return verdict
	}
	return privateFrameVerdict(held, m.private.current, scope)
}

func privateFrameVerdict(held sessionScope, current func() (private []string, readable bool), scope copyScope) frameVerdict {
	named, unread, issue := privateFrameProjects(scope)
	if len(named) == 0 && unread == "" {
		return framePasses()
	}
	private, readable := current()
	if unread != "" {
		unnamed := slices.ContainsFunc(private, func(project string) bool { return !slices.Contains(held.projects, project) })
		switch {
		case !readable:
			return frameGivesBack()
		case !unnamed:
			return framePasses()
		case !held.known:
			return frameGivesBack()
		}
		return frameDrops(unread)
	}
	for _, project := range named {
		switch {
		case held.known && slices.Contains(held.projects, project):
		case !readable:
			return frameGivesBack()
		case !slices.Contains(private, project):
		case !held.known:
			return frameGivesBack()
		default:
			return frameDrops(withheldPrivateProject)
		}
	}
	if issue.event == nil || (readable && len(private) == 0) {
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
}

func privateRecordVerdict(scope copyScope, projects []string) (frameVerdict, bool) {
	project, verdict, record := privateRecordFrame(scope)
	if record && verdict.action == framePass && !slices.Contains(projects, project) {
		verdict = frameDrops(withheldPrivateProject)
	}
	return verdict, record
}

func privateSubject(subject, origin string) string {
	for _, named := range [...]string{subject, origin} {
		if strings.HasPrefix(named, contracts.PrivatePrefix) {
			return named
		}
	}
	return ""
}

func privateRecordFrame(scope copyScope) (string, frameVerdict, bool) {
	private := privateSubject(scope.subject, scope.origin)
	if private == "" {
		return "", framePasses(), false
	}
	project, issue, typ, valid := contracts.DispatchRecordSubjectParts(private)
	if !valid {
		return "", frameDrops(withheldProjectNotHeld), true
	}
	for _, err := range []error{scope.topicErr, scope.sourceErr, scope.roleErr} {
		if err != nil {
			return "", frameKeyWithheld(err), true
		}
	}
	if !scope.topicNamed || (scope.topic != private && scope.topic != contracts.PublicForm(private)) ||
		scope.source != "dispatch" || scope.roleMark != "" {
		return "", frameDrops(withheldDispatchProjectUnread), true
	}
	if scope.eventErr != nil {
		return "", frameKeyWithheld(scope.eventErr), true
	}
	if scope.event == nil || scope.delivery != nil || jsonText(scope.event["project"]) != project ||
		jsonText(scope.event["issue_key"]) != issue || jsonText(scope.event["type"]) != typ {
		return "", frameDrops(withheldDispatchProjectUnread), true
	}
	return project, framePasses(), true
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

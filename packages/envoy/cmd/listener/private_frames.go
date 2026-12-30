package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleframe"
)

const withheldPrivateProject = "private_project_not_named"

const withheldFrameUnread = "frame_unread"

func newPrivateWithheldCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_private_frames_withheld_total",
		"Frames the listener acknowledged undelivered to a session, by reason: private_project_not_named, a frame of a private project the token the session registered with does not name; project_not_held, a frame under a private subject that is no record's subject; ambiguous_key, prototype_key, frame_unread and dispatch_project_unread, a frame the listener cannot place in a project while a private project is one that token does not name, and at any time a frame under a private subject that is no valid record of its project; another_session_form, a copy on a per-session form that names another session or none; session_list, a session's list of topics and rights, the session's own included")
}

func (m *sessionRelays) privateWithholds(sessionID string, msg bus.SessionMessage) frameVerdict {
	origin := bus.KeepOf(msg.Subject, msg.Header).Origin
	record := privateSubject(msg.Subject, origin) != ""
	if m.private == nil && !record {
		return framePasses()
	}
	held, service := m.privateScope(sessionID)
	if service && !record {
		return framePasses()
	}
	scope := copyScopeOf(sessionID, msg.Subject, origin, msg.Data)
	if verdict, record := privateRecordVerdict(scope, held.projects); record {
		return privateRecordAccess(held, service, verdict)
	}
	return privateFrameVerdict(held, m.private.current, scope)
}

func (m *sessionRelays) privateScope(sessionID string) (scope sessionScope, service bool) {
	if m.sessions == nil {
		return sessionScope{}, false
	}
	entry, err := m.sessions.Get(sessionID)
	if err != nil {
		return sessionScope{}, false
	}
	scope = entryScope(entry)
	return scope, scope.known && !entry.BrokerToken && len(entry.Projects) == 0
}

func privateRecordAccess(held sessionScope, service bool, verdict frameVerdict) frameVerdict {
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

func privateFrameVerdict(held sessionScope, current func() (private []string, readable bool), scope copyScope) frameVerdict {
	named, unread := privateFrameProjects(scope)
	return privateAccessVerdict(held, current, named, unread, func(private []string, readable bool) frameVerdict {
		if scope.text.Owner == "" {
			return framePasses()
		}
		pending := false
		verdict := cutFrame(scope.text, func(project string) bool {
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
	if unread != "" || (readable && len(private) == 0) {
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
	text := scope.text
	for _, err := range []error{text.TopicErr, text.SourceErr, text.RoleErr} {
		if err != nil {
			return "", frameUnread(err), true
		}
	}
	if (text.Topic != private && text.Topic != contracts.PublicForm(private)) || text.Source != "dispatch" || text.RoleMark != "" {
		return "", frameDrops(withheldDispatchProjectUnread), true
	}
	if text.EventErr != nil && !errors.Is(text.EventErr, frameprojects.ErrDispatchProjectUnread) {
		return "", frameUnread(text.EventErr), true
	}
	if text.Delivery != nil || roleframe.JSONText(text.Event["project"]) != project ||
		roleframe.JSONText(text.Event["issue_key"]) != issue || roleframe.JSONText(text.Event["type"]) != typ {
		return "", frameDrops(withheldDispatchProjectUnread), true
	}
	return project, framePasses(), true
}

func privateFrameProjects(scope copyScope) (named []string, unread string) {
	text := scope.text
	if errors.Is(text.EventErr, frameprojects.ErrDispatchProjectUnread) &&
		(scope.direct && scope.ownSubject() || text.Event == nil && dispatchAnnouncement(scope.subject, text.Topic, text.Data)) {
		text.EventErr = nil
	}
	agent := strings.HasPrefix(scope.subject, contracts.AgentTopicPrefix)
	projects := unmarkedFrameProjects
	if agent || scope.isForm {
		projects = frameprojects.Text.Projects
	}
	named, err := projects(text)
	if err != nil {
		return nil, frameUnread(err).reason
	}
	if scope.isForm {
		named = append(named, contracts.SubjectProjects(text.Topic)...)
	}
	if !agent {
		named = append(named, contracts.SubjectProjects(scope.subject)...)
	}
	if scope.origin != scope.subject {
		named = append(named, contracts.SubjectProjects(scope.origin)...)
	}
	return named, ""
}

func unmarkedFrameProjects(text frameprojects.Text) ([]string, error) {
	if text.TopicErr != nil {
		return nil, text.TopicErr
	}
	event, err := text.EventProjects()
	if err != nil {
		return nil, err
	}
	return append(contracts.SubjectProjects(text.Topic), event...), nil
}

func dispatchAnnouncement(subject, topic string, data []byte) bool {
	if subject != dispatchStartedSubject || topic != dispatchStartedSubject {
		return false
	}
	raw, present, err := roleframe.Field(data, "payload")
	if err != nil || !present || !json.Valid([]byte(raw)) {
		return false
	}
	fields, err := roleframe.JSONObject(json.RawMessage(raw))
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

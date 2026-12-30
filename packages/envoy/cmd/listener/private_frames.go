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
		"Frames the listener acknowledged undelivered to a session, by reason: private_project_not_named, a frame of a private project the token the session registered with does not name; ambiguous_key, prototype_key, frame_unread and dispatch_project_unread, a frame the listener cannot place in a project while a private project is one that token does not name; another_session_form, a copy on a per-session form that names another session or none; session_list, a session's list of topics and rights, the session's own included; dispatch_project_unread too, a role.undelivered of an event whose projects it does not say or that token does not name; program_topic_mismatch, a message on a program's topic whose envelope names another topic")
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
	return privateCutVerdict(held, current, scope, func(reader *privateReader) frameprojects.Reader {
		return frameprojects.Reader{
			Session: scope.reader, Sees: reader.sees, SeesResult: reader.seesResult,
			SeesUnplaced: reader.seesUnplaced, SeesUnknownQuote: reader.seesUnknownQuote,
		}
	})
}

// handOffVerdict judges a message that a Legion daemon would get whole: it passes unless it holds
// something of a private project. What a cut hides from every session but one, such as the other
// session that a comment names, keeps nothing from the daemon.
func (p *privateProjects) handOffVerdict(scope copyScope) frameVerdict {
	current := func() ([]string, bool) { return nil, false }
	if p != nil {
		current = p.current
	}
	verdict := privateCutVerdict(sessionScope{known: true}, current, scope, func(reader *privateReader) frameprojects.Reader {
		return frameprojects.Reader{
			Sees: reader.sees, SeesUnplaced: func() bool { return true }, SeesUnknownQuote: reader.seesUnknownQuote,
		}
	})
	if verdict.projected != nil {
		return frameDrops(withheldPrivateProject)
	}
	return verdict
}

func privateCutVerdict(held sessionScope, current func() (private []string, readable bool), scope copyScope, readerOf func(*privateReader) frameprojects.Reader) frameVerdict {
	named, text, err := privateFrameProjects(scope)
	unread := ""
	if err != nil {
		unread = frameUnread(err).reason
	}
	if text.Event == nil {
		return privateAccessVerdict(held, current, named, unread, nil)
	}
	return privateAccessVerdict(held, current, named, unread, func(reader *privateReader) frameVerdict {
		reader.owner = text.Owner
		cut := readerOf(reader)
		sees := cut.SeesResult
		if sees == nil {
			sees = func(project string) bool { return cut.Sees(project) || project == "" && reader.seesResult(project) }
		}
		if verdict := reader.undeliveredVerdict(undeliveredProjects(text), sees); verdict.action != framePass {
			return verdict
		}
		return reader.settled(cutFrame(text, cut))
	})
}

func privateAccessVerdict(held sessionScope, current func() (private []string, readable bool), named []string, unread string, checkEvent func(*privateReader) frameVerdict) frameVerdict {
	if len(named) == 0 && unread == "" && checkEvent == nil {
		return framePasses()
	}
	private, readable := current()
	if verdict := privateProjectsVerdict(private, readable, held, named, unread); verdict.action != framePass {
		return verdict
	}
	if unread != "" || checkEvent == nil || readable && len(private) == 0 {
		return framePasses()
	}
	return checkEvent(&privateReader{held: held, private: private, readable: readable})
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

type privateReader struct {
	held     sessionScope
	private  []string
	readable bool
	owner    string
	pending  bool
}

func (r *privateReader) sees(project string) bool {
	if project == "" {
		return false
	}
	if slices.Contains(r.held.projects, project) || r.readable && !slices.Contains(r.private, project) {
		return true
	}
	if !r.readable || !r.held.known {
		r.pending = true
	}
	return false
}

func (r *privateReader) seesResult(project string) bool {
	if project != "" && (project == r.owner || slices.Contains(r.held.projects, project)) {
		return true
	}
	if !r.held.known || project == "" && !r.readable {
		r.pending = true
	}
	return false
}

func (r *privateReader) seesUnplaced() bool {
	if !r.readable {
		r.pending = true
	}
	return false
}

func (r *privateReader) seesUnknownQuote() bool {
	if !r.readable {
		r.pending = true
		return false
	}
	return r.held.known && !slices.ContainsFunc(r.private, func(project string) bool { return !slices.Contains(r.held.projects, project) })
}

func (r *privateReader) undeliveredVerdict(projects []string, sees func(project string) bool) frameVerdict {
	switch {
	case !slices.ContainsFunc(projects, func(project string) bool { return !sees(project) }):
		return framePasses()
	case r.pending:
		return frameGivesBack()
	}
	return frameDrops(withheldDispatchProjectUnread)
}

func (r *privateReader) settled(verdict frameVerdict) frameVerdict {
	if r.pending && verdict.action == framePass {
		return frameGivesBack()
	}
	return verdict
}

func undeliveredProjects(text frameprojects.Text) []string {
	if roleframe.JSONText(text.Event["type"]) != frameprojects.UndeliveredEventType {
		return nil
	}
	if len(text.Undelivered) == 0 {
		return []string{""}
	}
	return text.Undelivered
}

func privateFrameProjects(scope copyScope) ([]string, frameprojects.Text, error) {
	text := scope.readableText()
	if text.Event == nil && errors.Is(text.EventErr, frameprojects.ErrDispatchProjectUnread) && dispatchAnnouncement(scope.subject, text.Topic, text.Data) {
		text.EventErr = nil
	}
	agent := strings.HasPrefix(scope.subject, contracts.AgentTopicPrefix)
	projects := unmarkedFrameProjects
	if agent || scope.isForm {
		projects = frameprojects.Text.Projects
	}
	named, err := projects(text)
	if err != nil {
		return nil, text, err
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
	return named, text, nil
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

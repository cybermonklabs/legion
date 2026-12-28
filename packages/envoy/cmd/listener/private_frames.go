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
		"Frames the listener acknowledged undelivered to a session, by reason: private_project_not_named, a frame of a private project the token the session registered with does not name; ambiguous_key, prototype_key, frame_unread and dispatch_project_unread, a frame the listener cannot place in a project while a private project is one that token does not name; another_session_form, a copy on a per-session form that names another session or none; dispatch_project_unread too, a role.undelivered of an event whose projects it does not say or that token does not name; recipient_refused, an event on a followed topic that Dispatch refuses to the session's credential")
}

func (m *sessionRelays) privateWithholds(sessionID string, msg bus.SessionMessage) frameVerdict {
	if m.private == nil {
		return framePasses()
	}
	var held sessionScope
	if entry, err := m.sessions.Get(sessionID); err == nil {
		held = entryScope(entry)
		if held.known && !entry.BrokerToken && len(entry.Projects) == 0 {
			return framePasses()
		}
	}
	return privateFrameVerdict(held, m.private.placed, m.private.hidesNothing, m.scopeOf(sessionID, msg))
}

func privateFrameVerdict(held sessionScope, current func() (private []string, readable bool), hidesNothing func() bool, scope copyScope) frameVerdict {
	named, text, err := privateFrameProjects(scope)
	if len(named) == 0 && text.Event == nil && err == nil {
		return framePasses()
	}
	private, readable := current()
	if err != nil {
		unnamed := slices.ContainsFunc(private, func(project string) bool { return !slices.Contains(held.projects, project) })
		switch {
		case !readable:
			return frameGivesBack()
		case !unnamed:
			return framePasses()
		case !held.known:
			return frameGivesBack()
		}
		return frameUnread(err)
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
	if text.Event == nil {
		return framePasses()
	}
	pending := false
	public := readable && len(private) == 0
	sees := func(project string) bool {
		switch {
		case public:
			return true
		case project == "":
			return false
		case slices.Contains(held.projects, project), readable && !slices.Contains(private, project):
			return true
		}
		if !readable || !held.known {
			pending = true
		}
		return false
	}
	// These two events say which projects they are of while anything may be hidden, also from a limited person with every project
	// public. The listener does not know who is limited, so where Dispatch does not judge next, every session that a token holds to
	// projects sees what is of the event's own project or of one that its token names. The marker decides only for an event that does
	// not say it: Dispatch writes the marker after a person is limited, and an event that says it is itself the proof.
	names := func(project string) bool {
		if scope.dispatchJudges {
			return project == "" || sees(project)
		}
		if project != "" && (project == text.Owner || slices.Contains(held.projects, project)) {
			return true
		}
		if !held.known || project == "" && !readable {
			pending = true
		}
		return false
	}
	kind, unsaidStays := roleframe.JSONText(text.Event["type"]), scope.dispatchJudges || hidesNothing()
	if kind == frameprojects.UndeliveredEventType {
		of := text.Undelivered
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
	if public && kind != frameprojects.CheckStateEventType {
		return framePasses()
	}
	verdict := cutFrame(text, frameprojects.Reader{
		Session:        scope.reader,
		SeesResult:     names,
		KeepsUnsourced: unsaidStays,
		Sees:           sees,
		SeesUnplaced: func() bool {
			if !readable {
				pending = true
			}
			return public
		},
		SeesUnknownQuote: func() bool {
			if scope.dispatchJudges {
				return true
			}
			if !readable {
				pending = true
				return false
			}
			return held.known && !slices.ContainsFunc(private, func(project string) bool {
				return !slices.Contains(held.projects, project)
			})
		},
	})
	if pending && verdict.action == framePass {
		return frameGivesBack()
	}
	return verdict
}

func privateFrameProjects(scope copyScope) ([]string, frameprojects.Text, error) {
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

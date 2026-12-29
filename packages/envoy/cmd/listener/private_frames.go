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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/visible"
)

const withheldPrivateProject = "private_project_not_named"

const withheldFrameUnread = "frame_unread"

func newPrivateWithheldCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_private_frames_withheld_total",
		"Frames the listener acknowledged undelivered to a session, by reason: private_project_not_named, a frame of a private project the token the session registered with does not name; ambiguous_key, prototype_key, frame_unread and dispatch_project_unread, a frame the listener cannot place in a project while a private project is one that token does not name; another_session_form, a copy on a per-session form that names another session or none; session_list, a session's list of topics and rights, the session's own included")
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
	return privateFrameVerdict(held, m.private.current, messageScope(sessionID, msg))
}

func privateFrameVerdict(held sessionScope, current func() (private []string, readable bool), scope copyScope) frameVerdict {
	var private visible.PrivateList
	if projects, readable := current(); readable {
		private = visible.PrivateList{State: visible.ListWhole, Projects: projects}
	}
	reader := visible.Reader{Session: scope.reader, Projects: held.projects, RightsKnown: held.known, Member: visible.FullMember, ScopeOpensMail: true}
	verdict := visible.Judge(reader, private, scope.copied())
	switch {
	case verdict.Answer == visible.Whole:
		return framePasses()
	case verdict.Answer == visible.Cut, verdict.Answer == visible.NotNow && verdict.Data != nil:
		projected := json.RawMessage(verdict.Data)
		return frameVerdict{action: framePass, projected: &projected}
	case verdict.Answer == visible.NotNow:
		return frameGivesBack()
	}
	if verdict.Err != nil {
		return frameUnread(verdict.Err)
	}
	return frameDrops(withheldPrivateProject)
}

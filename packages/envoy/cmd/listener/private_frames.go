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
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/metrics"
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
	named, event, err := frameprojects.Read(sessionID, msg.Subject, msg.Data)
	if len(named) == 0 && err == nil {
		return framePasses()
	}
	private, readable := m.private.current()
	if err != nil {
		unnamed := slices.ContainsFunc(private, func(project string) bool { return !slices.Contains(scope.projects, project) })
		switch {
		case !readable:
			return frameGivesBack()
		case !unnamed:
			return framePasses()
		case !scope.known:
			return frameGivesBack()
		}
		return frameUnread(err)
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
	if event.Project == "" || (readable && len(private) == 0) {
		return framePasses()
	}
	pending := false
	verdict := cutFrame(event, msg.Data, func(project string) bool {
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
		return readable && scope.known && !slices.ContainsFunc(private, func(project string) bool {
			return !slices.Contains(scope.projects, project)
		})
	})
	if pending && verdict.action == framePass {
		return frameGivesBack()
	}
	return verdict
}

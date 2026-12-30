package main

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
	return privateFrameVerdict(held, m.private.visibilityList(), messageScope(sessionID, msg))
}

func privateFrameVerdict(held sessionScope, private visible.PrivateList, scope copyScope) frameVerdict {
	verdict := visible.Judge(privateReader(scope.reader, held), private, scope.copied())
	if verdict.Answer == visible.Cut || verdict.Answer == visible.NotNow && verdict.Data != nil && private.State == visible.ListWhole {
		projected := json.RawMessage(verdict.Data)
		return frameVerdict{action: framePass, projected: &projected}
	}
	return privateAnswerVerdict(verdict.Answer, verdict.Err)
}

func privateReader(sessionID string, held sessionScope) visible.Reader {
	return visible.Reader{Session: sessionID, Projects: held.projects, RightsKnown: held.known, Member: visible.FullMember, ScopeOpensMail: true}
}

func privateAnswerVerdict(answer visible.Answer, err error) frameVerdict {
	switch {
	case answer == visible.Whole, answer == visible.Cut:
		return framePasses()
	case err != nil:
		return frameUnread(err)
	case answer == visible.NotNow:
		return frameGivesBack()
	}
	return frameDrops(withheldPrivateProject)
}

func (m *sessionRelays) privateScope(sessionID string) (scope sessionScope, service bool) {
	entry, err := m.sessions.Get(sessionID)
	if err != nil {
		return sessionScope{}, false
	}
	scope = entryScope(entry)
	return scope, scope.known && !entry.BrokerToken && len(entry.Projects) == 0
}

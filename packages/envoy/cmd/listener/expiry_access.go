package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

func (m *sessionRelays) expiryAccessFacts(sessionID string, stored bus.StoredMessage) session.ExpiryAccessFacts {
	named, unread, issue := privateFrameProjects(sessionID, bus.SessionMessage{Subject: stored.Subject, Data: stored.Data})
	facts := session.ExpiryAccessFacts{Projects: slices.Compact(slices.Sorted(slices.Values(named))), Unread: unread}
	facts.EdgeRules, _ = edgeFrameRules(sessionID, stored.Subject, stored.Data, m.cfg.repositoryRenames.CanonicalTopic)
	facts.Referenced, facts.ReferencesUnread = issue.references()
	return facts
}

func (m *sessionRelays) expiryVerdict(sessionID string, facts session.ExpiryAccessFacts) frameVerdict {
	if m.repositories != nil {
		projects, admitted := m.delivery.admissions.of(sessionID)
		if !admitted {
			return frameHolds()
		}
		if verdict := edgeRulesVerdict(m.repositories, projects, facts.EdgeRules); verdict.action != framePass {
			return verdict
		}
		if facts.ReferencesUnread != "" {
			return frameDrops(facts.ReferencesUnread)
		}
		return framePasses()
	}
	if m.private == nil {
		return framePasses()
	}
	scope, service := m.privateScope(sessionID)
	if service || (len(facts.Projects) == 0 && facts.Unread == "") {
		return framePasses()
	}
	private, readable := m.private.current()
	if verdict := privateProjectsVerdict(private, readable, scope, facts.Projects, facts.Unread); verdict.action != framePass {
		return verdict
	}
	if readable && len(private) == 0 {
		return framePasses()
	}
	if facts.ReferencesUnread != "" {
		return frameDrops(facts.ReferencesUnread)
	}
	for _, project := range facts.Referenced {
		if slices.Contains(scope.projects, project) || (readable && !slices.Contains(private, project)) {
			continue
		}
		if !readable || !scope.known {
			return frameGivesBack()
		}
	}
	return framePasses()
}

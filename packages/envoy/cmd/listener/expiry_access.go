package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

func (m *sessionRelays) expiryAccessFacts(sessionID string, stored bus.StoredMessage) session.ExpiryAccessFacts {
	named, unread, issue := privateFrameProjects(sessionID, bus.SessionMessage{Subject: stored.Subject, Data: stored.Data})
	facts := session.ExpiryAccessFacts{Projects: slices.Compact(slices.Sorted(slices.Values(named))), Unread: unread}
	var edgeIssue dispatchProjectableFrame
	facts.EdgeRules, edgeIssue = edgeFrameRules(sessionID, stored.Subject, stored.Data, m.cfg.repositoryRenames.CanonicalTopic)
	if _, edgeUnread := edgeIssue.references(); edgeUnread != "" {
		facts.EdgeRules = append(facts.EdgeRules, session.ExpiryAccessRule{Reason: edgeUnread})
	}
	facts.Referenced, facts.ReferencesUnread = issue.references()
	return facts
}

func (m *sessionRelays) expiryVerdict(sessionID string, facts session.ExpiryAccessFacts) frameVerdict {
	if m.repositories != nil {
		projects, admitted := m.delivery.admissions.of(sessionID)
		if !admitted {
			return frameHolds()
		}
		return edgeRulesVerdict(m.repositories, projects, facts.EdgeRules)
	}
	return m.privateAccessVerdict(sessionID, facts.Projects, facts.Unread, func(private []string, readable bool, scope sessionScope) frameVerdict {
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
	})
}

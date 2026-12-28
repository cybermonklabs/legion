package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

func (m *sessionRelays) expiryAccessFacts(sessionID string, stored bus.StoredMessage) session.ExpiryAccessFacts {
	scope := copyScopeOf(sessionID, stored.Subject, stored.Keep.Origin, stored.Data)
	named, unread, issue := privateFrameProjects(scope)
	facts := session.ExpiryAccessFacts{
		Projects: slices.Compact(slices.Sorted(slices.Values(named))), Unread: unread,
		EdgeRules: edgeFrameRules(scope, m.cfg.repositoryRenames.CanonicalTopic),
	}
	if _, edgeUnread := scope.projection().references(); edgeUnread != "" {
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
	if m.private == nil {
		return framePasses()
	}
	held, service := m.privateScope(sessionID)
	if service {
		return framePasses()
	}
	return privateAccessVerdict(held, m.private.current, facts.Projects, facts.Unread, func(private []string, readable bool) frameVerdict {
		if facts.ReferencesUnread != "" {
			return frameDrops(facts.ReferencesUnread)
		}
		for _, project := range facts.Referenced {
			if slices.Contains(held.projects, project) || (readable && !slices.Contains(private, project)) {
				continue
			}
			if !readable || !held.known {
				return frameGivesBack()
			}
		}
		return framePasses()
	})
}

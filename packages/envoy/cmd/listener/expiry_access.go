package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/session"
)

func (m *sessionRelays) expiryCheckedAccessFacts(sessionID, origin string, frame copyrules.StoredFrame) session.ExpiryAccessFacts {
	if refusal := frame.Refusal(); refusal != "" {
		return session.ExpiryAccessFacts{Unread: refusal, EdgeRules: []session.ExpiryAccessRule{{Reason: refusal}}}
	}
	scope := checkedCopyScope(sessionID, origin, frame)
	named, unread := privateFrameProjects(scope)
	event, place := edgeFrameRules(scope, m.cfg.repositoryRenames.CanonicalTopic)
	facts := session.ExpiryAccessFacts{
		Projects: slices.Compact(slices.Sorted(slices.Values(named))), Unread: unread,
		EdgeRules: slices.Concat(event, place), OriginFamily: privateOriginFamily(scope.origin),
	}
	referenced, referencesUnread := scope.references()
	if referencesUnread != "" {
		facts.EdgeRules = append(facts.EdgeRules, session.ExpiryAccessRule{Reason: referencesUnread})
	}
	if unread == "" {
		facts.Referenced, facts.ReferencesUnread = referenced, referencesUnread
	}
	return facts
}

func (s copyScope) references() (projects []string, unread string) {
	if s.text.Owner == "" {
		return nil, ""
	}
	if _, err := s.text.Cut(func(project string) bool {
		projects = append(projects, project)
		return true
	}, func() bool { return true }); err != nil {
		return nil, frameUnread(err).reason
	}
	return slices.Compact(slices.Sorted(slices.Values(projects))), ""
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
	if verdict := privateListVerdict(facts.OriginFamily, m.private.present); verdict.action != framePass {
		return verdict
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

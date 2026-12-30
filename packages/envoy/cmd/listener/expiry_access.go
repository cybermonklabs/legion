package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

func (m *sessionRelays) expiryAccessFacts(sessionID string, stored bus.StoredMessage) session.ExpiryAccessFacts {
	scope := copyScopeOf(sessionID, stored.Subject, stored.Keep.Origin, stored.Data)
	if project, verdict, record := privateRecordFrame(scope); record {
		return privateRecordFacts(project, verdict)
	}
	named, unread := privateFrameProjects(scope)
	event, place := edgeFrameRules(scope, m.cfg.repositoryRenames.CanonicalTopic)
	facts := session.ExpiryAccessFacts{
		Projects: slices.Compact(slices.Sorted(slices.Values(named))), Unread: unread,
		EdgeRules: slices.Concat(event, place),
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

func privateRecordFacts(project string, verdict frameVerdict) session.ExpiryAccessFacts {
	if verdict.action != framePass {
		return session.ExpiryAccessFacts{PrivateRecord: true, Unread: verdict.reason,
			EdgeRules: []session.ExpiryAccessRule{{Reason: verdict.reason}}}
	}
	return session.ExpiryAccessFacts{PrivateRecord: true, Projects: []string{project},
		EdgeRules: []session.ExpiryAccessRule{{Project: project}}}
}

func (m *sessionRelays) expiryVerdict(sessionID string, facts session.ExpiryAccessFacts) frameVerdict {
	if m.repositories != nil {
		projects, verdict := m.edgeProjects(sessionID)
		if verdict.action != framePass {
			return verdict
		}
		return edgeRulesVerdict(m.repositories, projects, facts.EdgeRules)
	}
	if m.private == nil && !facts.PrivateRecord {
		return framePasses()
	}
	held, service := m.privateScope(sessionID)
	if facts.PrivateRecord {
		verdict := framePasses()
		if facts.Unread != "" {
			verdict = frameDrops(facts.Unread)
		} else if !slices.ContainsFunc(facts.Projects, func(project string) bool { return slices.Contains(held.projects, project) }) {
			verdict = frameDrops(withheldPrivateProject)
		}
		return privateRecordAccess(held, service, verdict)
	}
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

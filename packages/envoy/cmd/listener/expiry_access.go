package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

func (m *sessionRelays) expiryAccessFacts(sessionID string, stored bus.StoredMessage) session.ExpiryAccessFacts {
	scope := copyScopeOf(sessionID, stored.Subject, stored.Keep.Origin, stored.Data)
	named, unread := privateFrameProjects(scope)
	event, place := edgeFrameRules(scope, m.cfg.repositoryRenames.CanonicalTopic)
	facts := session.ExpiryAccessFacts{
		Projects: slices.Compact(slices.Sorted(slices.Values(named))), Unread: unread,
		SlackChannels: scope.slackChannels(), EdgeRules: slices.Concat(event, place),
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
	held, view := m.privateScope(sessionID), m.private.fresh()
	verdict := privateAccessVerdict(held, view.current, facts.Projects, facts.Unread, func(private []string, readable bool) frameVerdict {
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
	if verdict.action != framePass {
		return verdict
	}
	if facts.SlackChannels == nil {
		if view == nil || slices.ContainsFunc(view.slack, func(project contracts.PrivateProject) bool {
			return (project.SlackChannels == nil || len(project.SlackChannels) > 0) &&
				(!held.known || !slices.Contains(held.projects, project.Project))
		}) {
			return frameGivesBack()
		}
	}
	return privateSlackVerdict(held, view, facts.SlackChannels)
}

package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/visible"
)

func (m *sessionRelays) expiryAccessFacts(sessionID string, stored bus.StoredMessage) session.ExpiryAccessFacts {
	scope := copyScopeOf(sessionID, stored.Subject, stored.Keep.Origin, stored.Data)
	named, err := scope.copied().ProjectFacts(visible.Reader{Session: sessionID})
	unread := ""
	if err != nil {
		unread = frameUnread(err).reason
	}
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
	reader := visible.Reader{Projects: held.projects, RightsKnown: held.known, Member: visible.FullMember, ScopeOpensMail: true}
	recorded := visible.RecordedFacts{Projects: facts.Projects, MentionedProjects: facts.Referenced}
	if facts.Unread != "" {
		recorded.ProjectErr = roleframe.ErrUnreadable
	}
	if facts.ReferencesUnread != "" {
		recorded.MentionErr = roleframe.ErrUnreadable
	}
	answer, err := visible.JudgeRecorded(reader, m.private.visibilityList(), recorded)
	switch {
	case err != nil:
		if recorded.ProjectErr != nil {
			return frameDrops(facts.Unread)
		}
		return frameDrops(facts.ReferencesUnread)
	case answer == visible.NotNow:
		return frameGivesBack()
	case answer == visible.Withheld:
		return frameDrops(withheldPrivateProject)
	}
	return framePasses()
}
